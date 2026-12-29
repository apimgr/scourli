package server

import (
	"reflect"
	"strings"
	"testing"

	apiRoutes "github.com/apimgr/scourli/src/api"
	graphqlpkg "github.com/apimgr/scourli/src/graphql"
	"github.com/apimgr/scourli/src/swagger"
)

func TestServerRouteResponseModelsMatchRegisteredContracts(t *testing.T) {
	routes := CanonicalServerRouteDefinitions()
	registry := swagger.NewRouteRegistry()
	byPath := make(map[string]swagger.Route, len(routes))

	for _, route := range routes {
		if err := registry.Add(route); err != nil {
			t.Fatalf("register %s %s: %v", route.Method, route.Path, err)
		}
		byPath[route.Path] = route
		if isUnmodeledDynamicServerRoute(route) {
			continue
		}
		if _, genericMap := route.Response.(map[string]any); genericMap {
			t.Errorf("%s response is an unqualified map", route.Path)
			continue
		}
		if route.Response == nil && route.Binary == "" && !strings.Contains(route.Path, "/reports/") {
			t.Errorf("%s has no response model or binary contract", route.Path)
			continue
		}
		if strings.Contains(route.Path, "/server/reports/") {
			response := swagger.OpenAPIOperation(route).Responses["204"]
			if len(response.Content) != 0 {
				t.Errorf("%s 204 response unexpectedly declares a body", route.Path)
			}
			continue
		}
		operation := swagger.OpenAPIOperation(route)
		response := operation.Responses["200"]
		if route.Binary != "" {
			media, ok := response.Content[route.Binary]
			if !ok || media.Schema == nil || media.Schema.Format != "binary" {
				t.Errorf("%s binary contract missing from generated schema", route.Path)
			}
			continue
		}
		if swagger.ResponseSchema(route.Response) == nil {
			t.Errorf("%s response model has no schema", route.Path)
			continue
		}
		mediaType := "application/json"
		if _, isTextResponse := route.Response.(string); isTextResponse {
			mediaType = "text/plain"
		}
		if _, ok := response.Content[mediaType]; !ok {
			t.Errorf("%s response schema is missing %s", route.Path, mediaType)
		}
	}

	assertRouteResponseType[HealthResponse](t, byPath, "/server/healthz")
	assertRouteResponseType[string](t, byPath, "/readyz")
	assertRouteResponseType[string](t, byPath, "/livez")
	assertRouteResponseType[graphqlpkg.GraphQLResult](t, byPath, "/api/graphql")
	assertRouteResponseType[HealthResponse](t, byPath, "/server/healthz.txt")
	assertRouteResponseType[string](t, byPath, "/server/metrics/{service}")
	assertRouteResponseType[serverSuccessResponse[torStatusData]](t, byPath, "/server/tor/status")
	assertRouteResponseType[serverSuccessResponse[torValidationData]](t, byPath, "/server/tor/validate")

	assertSchemaProperties(t, byPath["/server/healthz"].Response, "status", "features", "checks", "stats")
	assertSchemaProperties(t, byPath["/server/tor/status"].Response, "ok", "data")
	assertSchemaProperties(t, serverSuccessResponse[torStatusData]{}.Data, "running", "vanity", "bootstrap_percent")
	assertSchemaProperties(t, byPath["/api/v1/alerts/new"].Response, "ok", "data")
	assertSchemaProperties(t, serverSuccessResponse[alertNewAPIData]{}.Data, "query", "category", "language", "region", "safe_search", "frequency", "email_enabled", "default_rss", "default_webhook", "available_engines")
	assertSchemaProperties(t, byPath["/api/v1/alerts/created"].Response, "ok", "data")
	assertSchemaProperties(t, serverSuccessResponse[alertCreatedAPIData]{}.Data, "manage_url", "rss_url", "webhook_secret")
	assertOpenAPIRouteModels(t)

	reportRoute, exists := byPath["/api/v1/server/reports/{name}"]
	if !exists {
		t.Fatal("parameterized browser report route is missing")
	}
	reportOperation := swagger.OpenAPIOperation(reportRoute)
	if len(reportOperation.Parameters) == 0 || !reflect.DeepEqual(reportOperation.Parameters[0].Schema.Enum, []interface{}{"csp", "nel", "default"}) {
		t.Errorf("browser report name parameter enum = %#v, want csp, nel, default", reportOperation.Parameters)
	}
	for _, mediaType := range []string{"application/csp-report", "application/reports+json"} {
		if _, ok := reportOperation.RequestBody.Content[mediaType]; !ok {
			t.Errorf("browser report request is missing %s", mediaType)
		}
	}
	for _, name := range []string{"csp", "nel", "default"} {
		if _, exists := byPath["/api/v1/server/reports/"+name]; exists {
			t.Errorf("browser report route %q should use the parameterized path", name)
		}
	}

	for _, route := range routes {
		if strings.Contains(route.Path, "/server/reports/") && route.Response != nil {
			t.Errorf("report route %s must declare no response body", route.Path)
		}
	}

	for _, route := range routes {
		if !strings.Contains(route.Path, "/metrics") {
			continue
		}
		want := responseContractFamily(route.Path)
		if want == "" {
			t.Errorf("metrics alias %s has no contract family", route.Path)
			continue
		}
		for _, alias := range routes {
			if strings.Contains(alias.Path, "/metrics") && responseContractFamily(alias.Path) == want && reflect.TypeOf(alias.Response) != reflect.TypeOf(route.Response) {
				t.Errorf("metrics aliases %s and %s have different response models", route.Path, alias.Path)
			}
		}
	}
}

func assertOpenAPIRouteModels(t *testing.T) {
	t.Helper()
	found := 0
	for _, route := range apiRoutes.CanonicalRouteDefinitions() {
		if !strings.Contains(route.Path, "swagger") {
			continue
		}
		found++
		if reflect.TypeOf(route.Response) != reflect.TypeOf(swagger.OpenAPISpec{}) {
			t.Errorf("%s response type = %T, want swagger.OpenAPISpec", route.Path, route.Response)
			continue
		}
		assertSchemaProperties(t, route.Response, "openapi", "info", "paths")
		if _, ok := swagger.OpenAPIOperation(route).Responses["200"].Content["application/json"]; !ok {
			t.Errorf("%s OpenAPI response schema is missing application/json", route.Path)
		}
	}
	if found != 2 {
		t.Errorf("OpenAPI routes found = %d, want 2", found)
	}
}

func isUnmodeledDynamicServerRoute(route swagger.Route) bool {
	return route.OperationID == "debugVars" || route.OperationID == "debugScheduler" || route.OperationID == "debugComponents" || strings.Contains(route.Path, "/metrics/{service}")
}

func responseContractFamily(path string) string {
	if strings.HasSuffix(path, "/grafana") {
		return "grafana"
	}
	return "prometheus"
}

func assertRouteResponseType[T any](t *testing.T, routes map[string]swagger.Route, path string) {
	t.Helper()
	route, ok := routes[path]
	if !ok {
		t.Errorf("route %s is missing", path)
		return
	}
	want := reflect.TypeOf((*T)(nil)).Elem()
	if got := reflect.TypeOf(route.Response); got != want {
		t.Errorf("%s response type = %v, want %v", path, got, want)
	}
}

func assertSchemaProperties(t *testing.T, model any, names ...string) {
	t.Helper()
	schema := swagger.ResponseSchema(model)
	if schema == nil {
		t.Errorf("%T has no response schema", model)
		return
	}
	for _, name := range names {
		if _, ok := schema.Properties[name]; !ok {
			t.Errorf("%T schema has no %q property", model, name)
		}
	}
}
