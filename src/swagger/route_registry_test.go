package swagger

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/go-chi/chi/v5"
)

func TestRouteRegistryRejectsDuplicateMethodAndPath(t *testing.T) {
	registry := NewRouteRegistry()
	route := Route{
		Method: http.MethodGet, Path: "/api/v1/items", OperationID: "listItems",
		Summary: "List items", Auth: "none", Listed: true, Message: "Retrieved successfully",
	}
	if err := registry.Add(route); err != nil {
		t.Fatalf("Add first route: %v", err)
	}
	if err := registry.Add(route); err == nil {
		t.Fatal("Add duplicate route succeeded, want error")
	}
}

func TestAllowedMethodsIncludesHEADForGETRoutes(t *testing.T) {
	registry := NewRouteRegistry()
	type itemPath struct {
		ID string `path:"id" required:"true"`
	}
	if err := registry.Add(Route{
		Method: http.MethodGet, Path: "/api/v1/items/{id}.txt", PathParams: itemPath{}, OperationID: "getItemText",
		Summary: "Get item text", Auth: "none",
	}); err != nil {
		t.Fatalf("Add route: %v", err)
	}
	methods := registry.AllowedMethods("/api/v1/items/item-7.txt")
	if len(methods) != 2 || methods[0] != http.MethodGet || methods[1] != http.MethodHead {
		t.Fatalf("AllowedMethods() = %#v, want GET and HEAD", methods)
	}
}

func TestAddAndMountBindsNamedPathModelFields(t *testing.T) {
	type pathModel struct {
		ID string `path:"id" required:"true"`
	}
	registry := NewRouteRegistry()
	router := chi.NewRouter()
	var got string
	route := Route{
		Method: http.MethodGet, Path: "/api/v1/items/{id}", PathParams: pathModel{},
		OperationID: "getItem", Summary: "Get item", Auth: "none",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			got = BoundPathParam(r, "id")
			w.WriteHeader(http.StatusOK)
		},
	}
	if err := registry.AddAndMount(router, route); err != nil {
		t.Fatalf("AddAndMount: %v", err)
	}
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/items/item-7", nil))
	if got != "item-7" {
		t.Fatalf("bound path value = %q, want item-7", got)
	}
}

func TestAddAndMountGETProvidesBodylessHEADWithMatchingRepresentationHeaders(t *testing.T) {
	registry := NewRouteRegistry()
	router := chi.NewRouter()
	headOnlyObserved := false
	route := Route{
		Method: http.MethodGet, Path: "/api/v1/items", OperationID: "listItems",
		Summary: "List items", Auth: "none", Listed: true,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if IsHeadOnlyRequest(r) {
				headOnlyObserved = true
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=30")
			w.Header().Add("Set-Cookie", "preference=dark")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true,"data":[]}`))
		}),
	}
	if err := registry.AddAndMount(router, route); err != nil {
		t.Fatalf("AddAndMount: %v", err)
	}
	get := httptest.NewRecorder()
	router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, route.Path, nil))
	head := httptest.NewRecorder()
	router.ServeHTTP(head, httptest.NewRequest(http.MethodHead, route.Path, nil))
	if head.Code != get.Code {
		t.Errorf("HEAD status = %d, GET = %d", head.Code, get.Code)
	}
	for _, name := range []string{"Content-Type", "Cache-Control"} {
		if got, want := head.Header().Get(name), get.Header().Get(name); got != want {
			t.Errorf("HEAD %s = %q, GET = %q", name, got, want)
		}
	}
	if head.Body.Len() != 0 {
		t.Errorf("HEAD body = %q, want empty", head.Body.String())
	}
	if got, want := head.Header().Get("Content-Length"), fmt.Sprint(get.Body.Len()); got != want {
		t.Errorf("HEAD Content-Length = %q, want %q", got, want)
	}
	if head.Header().Get("Set-Cookie") != "" {
		t.Errorf("HEAD set a cookie: %q", head.Header().Get("Set-Cookie"))
	}
	if !headOnlyObserved {
		t.Error("synthesized HEAD request did not mark its GET handler context")
	}
}

func TestOpenAPIRouteStringResponseUsesPlainTextMedia(t *testing.T) {
	route := Route{
		Method: http.MethodGet, Path: "/api/v1/internal/text", OperationID: "internalText",
		Summary: "Internal text", Auth: "none", Response: "response text",
	}
	response := OpenAPIOperation(route).Responses["200"]
	if _, exists := response.Content["text/plain"]; !exists {
		t.Fatal("string response is missing text/plain media")
	}
	if _, exists := response.Content["application/json"]; exists {
		t.Fatal("string response is incorrectly documented as JSON")
	}
}

func TestOpenAPIMetricsServiceDocumentsLokiStatusContract(t *testing.T) {
	type servicePath struct {
		Service string `path:"service" required:"true" description:"Metrics service"`
	}
	route := Route{
		Method: http.MethodGet, Path: "/server/metrics/{service}", PathParams: servicePath{},
		OperationID: "getMetricsService", Summary: "Serve metrics service data", Auth: "service",
		Response: "",
	}
	operation := OpenAPIOperation(route)
	if len(operation.Parameters) != 1 || len(operation.Parameters[0].Schema.Enum) != 3 {
		t.Fatalf("metrics service parameter = %#v, want prometheus, grafana, and loki", operation.Parameters)
	}
	response := operation.Responses["200"]
	jsonResponse, exists := response.Content["application/json"]
	if !exists || len(jsonResponse.Schema.OneOf) != 2 {
		t.Fatalf("metrics JSON response schema = %#v, want Loki status and dashboard objects", jsonResponse.Schema)
	}
	lokiSchema := jsonResponse.Schema.OneOf[0]
	for _, field := range []string{"enabled", "state", "queue_depth", "last_success_at", "last_failure_code"} {
		if _, exists := lokiSchema.Properties[field]; !exists {
			t.Errorf("Loki status schema is missing %q", field)
		}
	}
	if _, exists := response.Content["text/plain"]; !exists {
		t.Fatal("metrics service response is missing Prometheus text representation")
	}
}

func TestOpenAPIOperatorOrOwnerAuthDocumentsEitherBearerToken(t *testing.T) {
	operation := OpenAPIOperation(Route{
		Method: http.MethodGet, Path: "/api/v1/alerts", OperationID: "getAlerts",
		Summary: "List alerts", Auth: "operator_or_owner",
	})
	if len(operation.Security) != 2 {
		t.Fatalf("security requirements = %#v, want operator and owner alternatives", operation.Security)
	}
	got := make(map[string]bool, len(operation.Security))
	for _, requirement := range operation.Security {
		for scheme := range requirement {
			got[scheme] = true
		}
	}
	if !got["operatorToken"] || !got["ownerBearer"] {
		t.Fatalf("security alternatives = %#v, want operatorToken and ownerBearer", got)
	}
}

func TestOpenAPIRoutesAreDerivedFromListedRegistryEntries(t *testing.T) {
	routes := testRoutes()
	spec := GenerateSpec(&config.ServerConfig{}, "http://localhost", routes)
	for _, route := range routes {
		item, exists := spec.Paths[route.Path]
		operation := operationForMethod(item, route.Method)
		if route.Listed && !route.Internal {
			if !exists || operation == nil {
				t.Errorf("listed route %s is missing from OpenAPI", route.Method+" "+route.Path)
				continue
			}
			if operation.OperationID != route.OperationID || operation.Summary != route.Summary {
				t.Errorf("OpenAPI metadata diverges for %s", route.Method+" "+route.Path)
			}
			continue
		}
		if operation != nil {
			t.Errorf("unlisted route %s is exposed in OpenAPI", route.Method+" "+route.Path)
		}
	}
}

func operationForMethod(item PathItem, method string) *Operation {
	switch method {
	case http.MethodGet:
		return item.Get
	case http.MethodPost:
		return item.Post
	case http.MethodPut:
		return item.Put
	case http.MethodPatch:
		return item.Patch
	case http.MethodDelete:
		return item.Delete
	default:
		return nil
	}
}

func TestRegisteredRoutesHaveUniqueOperationsAndRequiredPathParams(t *testing.T) {
	routes := testRoutes()
	if len(routes) == 0 {
		t.Fatal("RegisteredRoutes() is empty")
	}
	keys := make(map[string]struct{}, len(routes))
	operationIDs := make(map[string]string, len(routes))
	for _, route := range routes {
		key := route.Method + " " + route.Path
		if _, exists := keys[key]; exists {
			t.Errorf("duplicate registered route %s", key)
		}
		keys[key] = struct{}{}
		if route.OperationID == "" || route.Summary == "" {
			t.Errorf("%s has no API description", key)
			continue
		}
		if route.OperationID == "" {
			t.Errorf("%s has no operationId", key)
		}
		if route.OperationID != "" {
			if previous, exists := operationIDs[route.OperationID]; exists {
				t.Errorf("operationId %q is shared by %s and %s", route.OperationID, previous, key)
			}
			operationIDs[route.OperationID] = key
		}
		pathParams := ParametersFromModel(route.PathParams, "path")
		for _, parameter := range pathParams {
			if parameter.In != "path" || !parameter.Required || parameter.Name == "" || parameter.Schema == nil {
				t.Errorf("%s has invalid path parameter %#v", key, parameter)
			}
		}
		if route.Listed && (route.Internal || route.Auth == "operator" || route.Auth == "service") {
			t.Errorf("%s is listed despite restricted visibility", key)
		}
	}
}
