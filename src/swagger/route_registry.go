package swagger

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/apimgr/scourli/src/apiroute"
)

type routeMethodRouter interface {
	Method(method, pattern string, handler http.Handler)
}

var routeParameterPattern = regexp.MustCompile(`\{([A-Za-z][A-Za-z0-9_]*)\}`)
var routeOperationIDPattern = regexp.MustCompile(`^[a-z][A-Za-z0-9]*$`)

// Route is the shared route contract, defined independently of API consumers.
type Route = apiroute.Route

// RouteRegistry keeps one route per method and path and rejects duplicates.
type RouteRegistry struct {
	routes []Route
	keys   map[string]struct{}
	ids    map[string]string
}

// NewRouteRegistry creates an empty route registry.
func NewRouteRegistry() *RouteRegistry {
	return &RouteRegistry{keys: make(map[string]struct{}), ids: make(map[string]string)}
}

// Add adds one route to the registry.
func (registry *RouteRegistry) Add(route Route) error {
	if registry == nil {
		return fmt.Errorf("route registry is nil")
	}
	route.Method = strings.ToUpper(strings.TrimSpace(route.Method))
	if route.Method == "" || route.Path == "" {
		return fmt.Errorf("route method and path are required")
	}
	switch route.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return fmt.Errorf("route method %q is unsupported", route.Method)
	}
	if strings.ToLower(route.Path) != route.Path || (strings.HasSuffix(route.Path, "/") && route.Path != "/") {
		return fmt.Errorf("route path %q must be lowercase and have no trailing slash", route.Path)
	}
	if route.OperationID == "" || !routeOperationIDPattern.MatchString(route.OperationID) {
		return fmt.Errorf("route %s %s has invalid operationId %q", route.Method, route.Path, route.OperationID)
	}
	if route.Auth != "none" && route.Auth != "owner" && route.Auth != "operator" && route.Auth != "operator_or_owner" && route.Auth != "token" && route.Auth != "service" {
		return fmt.Errorf("route %s %s has invalid auth class %q", route.Method, route.Path, route.Auth)
	}
	if strings.TrimSpace(route.Summary) == "" {
		return fmt.Errorf("route %s %s has no summary", route.Method, route.Path)
	}
	if route.Listed && (route.Internal || route.Auth == "operator" || route.Auth == "service") {
		return fmt.Errorf("route %s %s has incompatible visibility flags", route.Method, route.Path)
	}
	if route.Primary != "" {
		responseSchema := ResponseSchema(route.Response)
		if responseSchema == nil {
			return fmt.Errorf("route %s %s primary field has no response schema", route.Method, route.Path)
		}
		dataSchema, ok := responseSchema.Properties["data"]
		if !ok {
			return fmt.Errorf("route %s %s primary field is absent from response data", route.Method, route.Path)
		}
		if _, exists := dataSchema.Properties[route.Primary]; !exists {
			return fmt.Errorf("route %s %s primary field %q is absent from its response", route.Method, route.Path, route.Primary)
		}
	}
	if err := validatePathParams(route); err != nil {
		return err
	}
	key := route.Method + " " + route.Path
	if registry.keys == nil {
		registry.keys = make(map[string]struct{})
	}
	if registry.ids == nil {
		registry.ids = make(map[string]string)
	}
	if _, exists := registry.keys[key]; exists {
		return fmt.Errorf("duplicate route %s", key)
	}
	if previous, exists := registry.ids[route.OperationID]; exists {
		return fmt.Errorf("duplicate operationId %q for %s and %s", route.OperationID, previous, key)
	}
	registry.ids[route.OperationID] = key
	registry.keys[key] = struct{}{}
	registry.routes = append(registry.routes, route)
	return nil
}

// AddAndMount records a route and mounts its handler on the supplied router.
func (registry *RouteRegistry) AddAndMount(router routeMethodRouter, route Route) error {
	route.Method = strings.ToUpper(strings.TrimSpace(route.Method))
	if route.Handler == nil {
		return fmt.Errorf("route %s %s has no handler", route.Method, route.Path)
	}
	if err := registry.Add(route); err != nil {
		return err
	}
	handler := route.Handler
	router.Method(route.Method, route.Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bound := bindPathModel(r, route.PathParams); bound != nil {
			r = r.WithContext(context.WithValue(r.Context(), boundPathParamsKey{}, bound))
		}
		handler.ServeHTTP(w, r)
	}))
	if route.Method == http.MethodGet {
		router.Method(http.MethodHead, route.Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if bound := bindPathModel(r, route.PathParams); bound != nil {
				r = r.WithContext(context.WithValue(r.Context(), boundPathParamsKey{}, bound))
			}
			r = AsHeadOnlyGET(r)
			capture := &headResponseWriter{header: make(http.Header)}
			handler.ServeHTTP(capture, r)
			for key, values := range capture.header {
				if strings.EqualFold(key, "Set-Cookie") {
					continue
				}
				for _, value := range values {
					w.Header().Add(key, value)
				}
			}
			if w.Header().Get("Content-Length") == "" && capture.status != http.StatusNoContent && capture.status != http.StatusNotModified {
				w.Header().Set("Content-Length", fmt.Sprint(capture.bytesWritten))
			}
			if capture.status != 0 {
				w.WriteHeader(capture.status)
			}
		}))
	}
	return nil
}

type headOnlyContextKey struct{}

// IsHeadOnlyRequest reports whether a GET handler is serving its synthesized HEAD representation.
func IsHeadOnlyRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	value, _ := r.Context().Value(headOnlyContextKey{}).(bool)
	return value
}

// AsHeadOnlyGET clones a HEAD request as GET while marking the context so handlers can avoid side effects.
func AsHeadOnlyGET(r *http.Request) *http.Request {
	if r == nil {
		return nil
	}
	request := r.Clone(context.WithValue(r.Context(), headOnlyContextKey{}, true))
	request.Method = http.MethodGet
	return request
}

type headResponseWriter struct {
	header       http.Header
	status       int
	bytesWritten int
}

func (writer *headResponseWriter) Header() http.Header {
	return writer.header
}

func (writer *headResponseWriter) WriteHeader(status int) {
	if writer.status == 0 {
		writer.status = status
	}
}

func (writer *headResponseWriter) Write(body []byte) (int, error) {
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	writer.bytesWritten += len(body)
	return len(body), nil
}

type boundPathParamsKey struct{}

func bindPathModel(r *http.Request, model any) any {
	if model == nil {
		return nil
	}
	typeOf := reflect.TypeOf(model)
	for typeOf.Kind() == reflect.Pointer {
		typeOf = typeOf.Elem()
	}
	if typeOf.Kind() != reflect.Struct {
		return nil
	}
	bound := reflect.New(typeOf)
	value := bound.Elem()
	for index := 0; index < typeOf.NumField(); index++ {
		field := typeOf.Field(index)
		name := strings.Split(field.Tag.Get("path"), ",")[0]
		if name == "" || field.Type.Kind() != reflect.String {
			continue
		}
		value.Field(index).SetString(chi.URLParam(r, name))
	}
	return bound.Elem().Interface()
}

// BoundPathParam reads a named path placeholder from the request model bound
// by AddAndMount.
func BoundPathParam(r *http.Request, name string) string {
	if r == nil {
		return ""
	}
	bound := r.Context().Value(boundPathParamsKey{})
	if bound == nil {
		return ""
	}
	typeOf := reflect.TypeOf(bound)
	value := reflect.ValueOf(bound)
	for value.Kind() == reflect.Pointer {
		value = value.Elem()
		typeOf = typeOf.Elem()
	}
	if value.Kind() != reflect.Struct {
		return ""
	}
	for index := 0; index < typeOf.NumField(); index++ {
		if strings.Split(typeOf.Field(index).Tag.Get("path"), ",")[0] == name && value.Field(index).Kind() == reflect.String {
			return value.Field(index).String()
		}
	}
	return ""
}

// Routes returns the registry entries in deterministic method/path order.
func (registry *RouteRegistry) Routes() []Route {
	if registry == nil {
		return nil
	}
	routes := append([]Route(nil), registry.routes...)
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Path == routes[j].Path {
			return routes[i].Method < routes[j].Method
		}
		return routes[i].Path < routes[j].Path
	})
	return routes
}

// Find returns the matching route for a concrete URL path. HEAD uses the GET route metadata.
func (registry *RouteRegistry) Find(method, path string) (Route, bool) {
	if registry == nil {
		return Route{}, false
	}
	if method == http.MethodHead {
		method = http.MethodGet
	}
	for _, route := range registry.routes {
		if route.Method == method && routePathMatches(route.Path, path) {
			return route, true
		}
	}
	return Route{}, false
}

// AllowedMethods returns the registered methods for a concrete URL path.
// Routes accepting GET also advertise their implicit HEAD representation.
func (registry *RouteRegistry) AllowedMethods(path string) []string {
	if registry == nil {
		return nil
	}
	methods := make(map[string]struct{})
	for _, route := range registry.routes {
		if !routePathMatches(route.Path, path) {
			continue
		}
		methods[route.Method] = struct{}{}
		if route.Method == http.MethodGet {
			methods[http.MethodHead] = struct{}{}
		}
	}
	allowed := make([]string, 0, len(methods))
	for method := range methods {
		allowed = append(allowed, method)
	}
	sort.Strings(allowed)
	return allowed
}

func routePathMatches(pattern, path string) bool {
	matches := routeParameterPattern.FindAllStringIndex(pattern, -1)
	var expression strings.Builder
	position := 0
	for _, match := range matches {
		expression.WriteString(regexp.QuoteMeta(pattern[position:match[0]]))
		expression.WriteString("[^/]+")
		position = match[1]
	}
	expression.WriteString(regexp.QuoteMeta(pattern[position:]))
	matched, err := regexp.MatchString("^"+expression.String()+"$", path)
	return err == nil && matched
}

func validatePathParams(route Route) error {
	parameters := ParametersFromModel(route.PathParams, "path")
	if route.PathParams == nil {
		if !routeParameterPattern.MatchString(route.Path) {
			return nil
		}
		return fmt.Errorf("route %s %s has placeholders but no PathParams model", route.Method, route.Path)
	}
	if len(parameters) == 0 && routeParameterPattern.MatchString(route.Path) {
		return fmt.Errorf("route %s %s PathParams must be a model with path tags", route.Method, route.Path)
	}
	wanted := make(map[string]struct{})
	for _, match := range routeParameterPattern.FindAllStringSubmatch(route.Path, -1) {
		wanted[match[1]] = struct{}{}
	}
	seen := make(map[string]struct{}, len(parameters))
	for _, parameter := range parameters {
		if parameter.In != "path" || !parameter.Required || parameter.Schema == nil {
			return fmt.Errorf("route %s %s has an invalid path parameter %q", route.Method, route.Path, parameter.Name)
		}
		if _, exists := wanted[parameter.Name]; !exists {
			return fmt.Errorf("route %s %s has unmatched path parameter %q", route.Method, route.Path, parameter.Name)
		}
		if _, exists := seen[parameter.Name]; exists {
			return fmt.Errorf("route %s %s repeats path parameter %q", route.Method, route.Path, parameter.Name)
		}
		seen[parameter.Name] = struct{}{}
	}
	if len(seen) != len(wanted) {
		return fmt.Errorf("route %s %s does not declare every path placeholder", route.Method, route.Path)
	}
	return nil
}

func routePaths(routes []Route) map[string]PathItem {
	paths := make(map[string]PathItem)
	for _, route := range routes {
		item := paths[route.Path]
		operation := OpenAPIOperation(route)
		switch route.Method {
		case http.MethodGet:
			item.Get = operation
		case http.MethodPost:
			item.Post = operation
		case http.MethodPut:
			item.Put = operation
		case http.MethodPatch:
			item.Patch = operation
		case http.MethodDelete:
			item.Delete = operation
		}
		paths[route.Path] = item
	}
	return paths
}

// OpenAPIOperation derives the OpenAPI operation from the canonical Route.
func OpenAPIOperation(route Route) *Operation {
	pathParams := ParametersFromModel(route.PathParams, "path")
	responseSchema := ResponseSchema(route.Response)
	operation := &Operation{
		OperationID: route.OperationID,
		Summary:     route.Summary,
		Description: route.Description,
		Tags:        append([]string(nil), route.Tags...),
		Parameters:  append([]Parameter(nil), pathParams...),
		Responses:   make(map[string]OpenAPIResponse),
	}
	if operation.Description == "" {
		operation.Description = route.Summary
	}
	operation.Parameters = append(operation.Parameters, ParametersFromModel(route.Request, "query")...)
	if route.Request != nil && !isQueryModel(route.Request) {
		operation.RequestBody = RequestBodyFromModel(route.Request, true)
	}
	for index := range operation.Parameters {
		parameter := &operation.Parameters[index]
		if parameter.In == "path" {
			parameter.Required = true
			if parameter.Name == "service" && strings.Contains(route.Path, "/metrics/{service}") && parameter.Schema != nil {
				parameter.Schema.Enum = []interface{}{"prometheus", "grafana", "loki"}
			}
			if strings.HasSuffix(route.Path, "/server/reports/{name}") && parameter.Name == "name" && parameter.Schema != nil {
				parameter.Schema.Enum = []interface{}{"csp", "nel", "default"}
			}
		}
		if parameter.In == "query" && parameter.Name == "query" && strings.HasSuffix(route.Path, "/server/graphql") {
			parameter.Required = false
		}
	}
	if route.Method == http.MethodPost && strings.HasSuffix(route.Path, "/server/graphql") && operation.RequestBody != nil {
		operation.RequestBody.Content["application/x-www-form-urlencoded"] = MediaType{Schema: &Schema{
			Type: "object",
			Properties: map[string]Schema{
				"query":         {Type: "string"},
				"variables":     {Type: "string", Description: "JSON object"},
				"operationName": {Type: "string"},
			},
		}}
	}
	if route.Method == http.MethodPost && strings.HasSuffix(route.Path, "/server/reports/{name}") {
		operation.RequestBody = &RequestBody{Content: map[string]MediaType{
			"application/csp-report":   {Schema: &Schema{Type: "object"}},
			"application/reports+json": {Schema: &Schema{Type: "array", Items: &Schema{Type: "object"}}},
		}}
	}
	status := routeSuccessStatus(route)
	content := make(map[string]MediaType)
	if status == "204" {
		content = nil
	} else if route.Binary != "" {
		content[route.Binary] = MediaType{Schema: &Schema{Type: "string", Format: "binary"}}
	} else if strings.Contains(route.Path, "/metrics/{service}") {
		content["text/plain"] = MediaType{Schema: &Schema{Type: "string"}}
		content["application/json"] = MediaType{Schema: &Schema{OneOf: []Schema{
			lokiDeliveryStatusSchema(),
			{Type: "object"},
		}}}
	} else if responseSchema != nil {
		mediaTypes := []string{"application/json"}
		if responseSchema.Type == "string" {
			mediaTypes = []string{"text/plain"}
		} else if strings.HasPrefix(route.Path, "/api/") {
			mediaTypes = append(mediaTypes, "text/plain")
		}
		for _, mediaType := range mediaTypes {
			mediaSchema := responseSchema
			if mediaType == "text/plain" || mediaType == "text/html" {
				mediaSchema = &Schema{Type: "string"}
			}
			content[mediaType] = MediaType{Schema: mediaSchema}
		}
	}
	responseDescription := route.ResponseDescription
	if responseDescription == "" {
		responseDescription = route.Summary
	}
	if route.Method == http.MethodPost && strings.HasSuffix(route.Path, "/server/graphql") {
		content["text/html"] = MediaType{Schema: &Schema{Type: "string"}}
	}
	operation.Responses[status] = OpenAPIResponse{Description: responseDescription, Content: content}
	for code, response := range standardErrorResponses() {
		operation.Responses[code] = response
	}
	switch route.Auth {
	case "owner":
		operation.Security = ownerSecurity()
	case "operator":
		operation.Security = operatorSecurity()
	case "operator_or_owner":
		operation.Security = append(operatorSecurity(), ownerSecurity()...)
	case "token":
		operation.Security = []map[string][]string{{"bearerToken": {}}}
	case "service":
		operation.Security = []map[string][]string{{"serviceToken": {}}}
	}
	return operation
}

func lokiDeliveryStatusSchema() Schema {
	return Schema{
		Type:     "object",
		Required: []string{"enabled", "state", "queue_depth", "last_success_at", "last_failure_code"},
		Properties: map[string]Schema{
			"enabled":           {Type: "boolean"},
			"state":             {Type: "string", Enum: []interface{}{"disabled", "idle", "sending", "error"}},
			"queue_depth":       {Type: "integer", Format: "int64"},
			"last_success_at":   {Type: "string", Format: "date-time", Nullable: true},
			"last_failure_code": {Type: "string", Nullable: true},
		},
	}
}

func routeSuccessStatus(route Route) string {
	_, hasResponse := route.Response.(*Schema)
	if route.Response != nil && !hasResponse {
		hasResponse = true
	}
	switch route.Method {
	case http.MethodGet:
		return "200"
	case http.MethodPost:
		if route.Message == "Created successfully" {
			return "201"
		}
		if route.Binary != "" || hasResponse {
			return "200"
		}
		return "204"
	case http.MethodDelete:
		return "204"
	case http.MethodPut, http.MethodPatch:
		if !hasResponse || route.Method == http.MethodPut {
			return "204"
		}
		return "200"
	default:
		return "200"
	}
}

// ResponseSchema returns the schema carried by a route's response model.
func ResponseSchema(response any) *Schema {
	switch typed := response.(type) {
	case *Schema:
		return typed
	default:
		return SchemaFromModel(response)
	}
}

func isQueryModel(model any) bool {
	return len(ParametersFromModel(model, "query")) > 0
}

func standardErrorResponses() map[string]OpenAPIResponse {
	return map[string]OpenAPIResponse{
		"400": errorResponse("Invalid request format or validation failed"),
		"401": errorResponse("Authentication required"),
		"403": errorResponse("Permission denied"),
		"404": errorResponse("Resource not found"),
		"405": errorResponse("Method not allowed"),
		"409": errorResponse("Resource already exists"),
		"415": errorResponse("Unsupported media type"),
		"422": errorResponse("Semantic validation failed"),
		"429": errorResponse("Too many requests"),
		"500": errorResponse("Internal server error"),
		"502": errorResponse("Upstream service failure"),
		"503": errorResponse("Service unavailable"),
	}
}
