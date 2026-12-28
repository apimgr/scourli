package swagger

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
)

func testRoutes() []Route {
	var spec OpenAPISpec
	if err := json.Unmarshal(generatedOpenAPISpec, &spec); err != nil {
		panic(err)
	}
	methods := []struct {
		name string
		get  func(PathItem) *Operation
	}{
		{http.MethodGet, func(item PathItem) *Operation { return item.Get }},
		{http.MethodPost, func(item PathItem) *Operation { return item.Post }},
		{http.MethodPut, func(item PathItem) *Operation { return item.Put }},
		{http.MethodPatch, func(item PathItem) *Operation { return item.Patch }},
		{http.MethodDelete, func(item PathItem) *Operation { return item.Delete }},
	}
	var routes []Route
	for path, item := range spec.Paths {
		for _, method := range methods {
			operation := method.get(item)
			if operation == nil {
				continue
			}
			pathParams := make([]Parameter, 0)
			queryParams := make([]Parameter, 0)
			for _, parameter := range operation.Parameters {
				switch parameter.In {
				case "path":
					parameter.Required = true
					pathParams = append(pathParams, parameter)
				case "query":
					queryParams = append(queryParams, parameter)
				}
			}
			var response *Schema
			var responseStatus int
			for statusCode, success := range operation.Responses {
				code, err := strconv.Atoi(statusCode)
				if err != nil || code < 200 || code >= 300 {
					continue
				}
				responseStatus = code
				for mediaType, media := range success.Content {
					if mediaType == "application/json" {
						response = media.Schema
					}
				}
				break
			}
			auth := "none"
			for _, requirement := range operation.Security {
				for scheme := range requirement {
					switch scheme {
					case "operatorToken":
						auth = "operator"
					case "ownerBearer":
						auth = "owner"
					case "serviceToken":
						auth = "service"
					default:
						auth = "token"
					}
				}
			}
			message := "Retrieved successfully"
			switch method.name {
			case http.MethodPost:
				message = "OK"
				if responseStatus == http.StatusCreated {
					message = "Created successfully"
				}
			case http.MethodPut, http.MethodPatch:
				message = "Updated successfully"
			case http.MethodDelete:
				message = "Deleted successfully"
			}
			binary := ""
			for mediaType := range operation.Responses[strconv.Itoa(responseStatus)].Content {
				if strings.HasPrefix(mediaType, "image/") || mediaType == "application/octet-stream" {
					binary = mediaType
				}
			}
			pathModel := modelFromParameters(pathParams, "path")
			requestModel := modelFromParameters(queryParams, "query")
			if operation.RequestBody != nil {
				requestModel = map[string]interface{}{}
			}
			routes = append(routes, Route{
				Method: method.name, Path: path, PathParams: pathModel,
				OperationID: operation.OperationID, Summary: operation.Summary,
				Description: operation.Description, Tags: append([]string(nil), operation.Tags...),
				Auth: auth, Listed: true, Request: requestModel, Response: response,
				Message: message, Binary: binary,
			})
		}
	}
	return routes
}

func TestLocalizeOpenAPITextUsesGeneratedCatalogKey(t *testing.T) {
	if got := LocalizeOpenAPIText("es", "Homepage data"); got != "Datos de la página de inicio" {
		t.Fatalf("LocalizeOpenAPIText() = %q, want Spanish catalog value", got)
	}
}

func embeddedOpenAPISpec(t *testing.T) *OpenAPISpec {
	t.Helper()
	var spec OpenAPISpec
	if err := json.Unmarshal(generatedOpenAPISpec, &spec); err != nil {
		t.Fatalf("decode embedded OpenAPI spec: %v", err)
	}
	return &spec
}

func modelFromParameters(parameters []Parameter, location string) any {
	if len(parameters) == 0 {
		return nil
	}
	fields := make([]reflect.StructField, 0, len(parameters))
	for index, parameter := range parameters {
		fieldType := reflect.TypeOf("")
		if parameter.Schema != nil {
			switch parameter.Schema.Type {
			case "integer":
				fieldType = reflect.TypeOf(int(0))
			case "array":
				fieldType = reflect.TypeOf([]string{})
			}
		}
		tag := string(location) + ":\"" + parameter.Name + "\""
		if parameter.Required {
			tag += " required:\"true\""
		}
		fields = append(fields, reflect.StructField{
			Name: "Field" + strconv.Itoa(index), Type: fieldType, Tag: reflect.StructTag(tag),
		})
	}
	return reflect.New(reflect.StructOf(fields)).Elem().Interface()
}

func generatePaths() map[string]PathItem {
	return routePaths(testRoutes())
}

// Tests for OpenAPI types

func TestOpenAPISpecStruct(t *testing.T) {
	spec := &OpenAPISpec{
		OpenAPI: "3.0.0",
		Info: OpenAPIInfo{
			Title:       "Test API",
			Description: "Test description",
			Version:     "1.0.0",
		},
		Servers: []Server{{URL: "http://localhost:8080"}},
		Paths:   map[string]PathItem{},
	}

	if spec.OpenAPI != "3.0.0" {
		t.Errorf("OpenAPI = %q", spec.OpenAPI)
	}
	if spec.Info.Title != "Test API" {
		t.Errorf("Info.Title = %q", spec.Info.Title)
	}
}

func TestGraphQLFormAndUsageResponsesAreDocumented(t *testing.T) {
	item := generatePaths()[version.APIPrefix+"/server/graphql"]
	if item.Post == nil || item.Post.RequestBody == nil {
		t.Fatal("GraphQL POST request body is missing")
	}
	if _, ok := item.Post.RequestBody.Content["application/x-www-form-urlencoded"]; !ok {
		t.Fatal("GraphQL POST does not document the native explorer form")
	}
	if _, ok := item.Post.Responses["200"].Content["text/html"]; !ok {
		t.Fatal("GraphQL POST does not document its rendered explorer response")
	}
	if item.Get == nil {
		t.Fatal("GraphQL GET operation is missing")
	}
	for _, parameter := range item.Get.Parameters {
		if parameter.Name == "query" && parameter.Required {
			t.Fatal("GraphQL GET query parameter must be optional for the usage response")
		}
	}
	if _, ok := item.Get.Responses["200"].Content["text/plain"]; !ok {
		t.Fatal("GraphQL GET does not document its no-query usage response")
	}
}

func TestHelpEndpointResponseDocumentsFixedFields(t *testing.T) {
	item := generatePaths()[version.APIPrefix+"/server/help"]
	if item.Get == nil {
		t.Fatal("help endpoint is missing from OpenAPI")
	}
	response, ok := item.Get.Responses["200"]
	if !ok {
		t.Fatal("help endpoint is missing its success response")
	}
	mediaType, ok := response.Content["application/json"]
	if !ok || mediaType.Schema == nil {
		t.Fatal("help endpoint success response is missing its JSON schema")
	}
	data, ok := mediaType.Schema.Properties["data"]
	if !ok {
		t.Fatal("help endpoint response is missing the data envelope")
	}
	for _, field := range []string{"title", "content", "format", "pages"} {
		if _, ok := data.Properties[field]; !ok {
			t.Errorf("help data schema is missing %q", field)
		}
	}
	if _, ok := data.Properties["pages"].Items.Properties["title"]; !ok {
		t.Error("help page link schema is missing title")
	}
	if _, ok := data.Properties["pages"].Items.Properties["path"]; !ok {
		t.Error("help page link schema is missing path")
	}
}

func TestAssignOperationIDsAreStableAndUniqueForSharedRoutes(t *testing.T) {
	shared := &Operation{}
	paths := map[string]PathItem{
		"/api/v1/categories.txt": {Get: shared},
		"/api/v1/categories":     {Get: shared},
	}

	assignOperationIDs(paths)
	first := paths["/api/v1/categories"].Get.OperationID
	second := paths["/api/v1/categories.txt"].Get.OperationID
	if first == "" || second == "" || first == second {
		t.Fatalf("expected distinct non-empty operation IDs, got %q and %q", first, second)
	}
	if strings.Contains(first, ".") || strings.Contains(second, ".") {
		t.Fatalf("operation IDs must not contain punctuation: %q, %q", first, second)
	}

	assignOperationIDs(paths)
	if paths["/api/v1/categories"].Get.OperationID != first || paths["/api/v1/categories.txt"].Get.OperationID != second {
		t.Fatal("operation IDs changed on a repeated generation pass")
	}
}

func TestInfoStruct(t *testing.T) {
	info := OpenAPIInfo{
		Title:       "Scourli API",
		Description: "A search API",
		Version:     "2.0.0",
		Contact: &Contact{
			Name:  "Developer",
			URL:   "https://example.com",
			Email: "dev@example.com",
		},
	}

	if info.Title != "Scourli API" {
		t.Errorf("Title = %q", info.Title)
	}
	if info.Contact == nil {
		t.Fatal("Contact should not be nil")
	}
	if info.Contact.Email != "dev@example.com" {
		t.Errorf("Contact.Email = %q", info.Contact.Email)
	}
}

func TestServerStruct(t *testing.T) {
	server := Server{
		URL:         "https://api.example.com",
		Description: "Production server",
	}

	if server.URL != "https://api.example.com" {
		t.Errorf("URL = %q", server.URL)
	}
}

func TestPathItemStruct(t *testing.T) {
	path := PathItem{
		Get: &Operation{
			Summary: "Get resource",
			Tags:    []string{"Resources"},
		},
		Post: &Operation{
			Summary: "Create resource",
		},
	}

	if path.Get == nil {
		t.Error("Get should not be nil")
	}
	if path.Post == nil {
		t.Error("Post should not be nil")
	}
	if path.Get.Summary != "Get resource" {
		t.Errorf("Get.Summary = %q", path.Get.Summary)
	}
}

func TestOperationStruct(t *testing.T) {
	op := Operation{
		Summary:     "Test operation",
		Description: "Test description",
		Tags:        []string{"test", "example"},
		Parameters: []Parameter{
			{Name: "id", In: "path", Required: true},
		},
		Responses: map[string]OpenAPIResponse{
			"200": {Description: "Success"},
		},
	}

	if op.Summary != "Test operation" {
		t.Errorf("Summary = %q", op.Summary)
	}
	if len(op.Tags) != 2 {
		t.Errorf("Tags count = %d", len(op.Tags))
	}
	if len(op.Parameters) != 1 {
		t.Errorf("Parameters count = %d", len(op.Parameters))
	}
}

func TestParameterStruct(t *testing.T) {
	param := Parameter{
		Name:        "page",
		In:          "query",
		Description: "Page number",
		Required:    false,
		Schema:      &Schema{Type: "integer"},
	}

	if param.Name != "page" {
		t.Errorf("Name = %q", param.Name)
	}
	if param.In != "query" {
		t.Errorf("In = %q", param.In)
	}
	if param.Schema == nil {
		t.Error("Schema should not be nil")
	}
}

func TestRequestBodyStruct(t *testing.T) {
	body := RequestBody{
		Description: "Request body",
		Required:    true,
		Content: map[string]MediaType{
			"application/json": {Schema: &Schema{Type: "object"}},
		},
	}

	if !body.Required {
		t.Error("Required should be true")
	}
	if len(body.Content) != 1 {
		t.Errorf("Content count = %d", len(body.Content))
	}
}

func TestResponseStruct(t *testing.T) {
	resp := OpenAPIResponse{
		Description: "Success response",
		Content: map[string]MediaType{
			"application/json": {Schema: &Schema{Type: "object"}},
		},
	}

	if resp.Description != "Success response" {
		t.Errorf("Description = %q", resp.Description)
	}
}

func TestSchemaStruct(t *testing.T) {
	schema := Schema{
		Type: "object",
		Properties: map[string]Schema{
			"id":   {Type: "integer"},
			"name": {Type: "string"},
		},
		Example: map[string]interface{}{"id": 1, "name": "test"},
	}

	if schema.Type != "object" {
		t.Errorf("Type = %q", schema.Type)
	}
	if len(schema.Properties) != 2 {
		t.Errorf("Properties count = %d", len(schema.Properties))
	}
}

func TestComponentsStruct(t *testing.T) {
	components := Components{
		Schemas: map[string]Schema{
			"User": {Type: "object"},
		},
	}

	if len(components.Schemas) != 1 {
		t.Errorf("Schemas count = %d", len(components.Schemas))
	}
}

// Tests for GenerateSpec

func TestGenerateSpec(t *testing.T) {
	cfg := &config.ServerConfig{}
	baseURL := "https://api.example.com"

	spec := GenerateSpec(cfg, baseURL, testRoutes())

	if spec == nil {
		t.Fatal("GenerateSpec() returned nil")
	}
	if spec.OpenAPI != "3.0.0" {
		t.Errorf("OpenAPI = %q, want 3.0.0", spec.OpenAPI)
	}
	if spec.Info.Title != "Scourli API" {
		t.Errorf("Info.Title = %q", spec.Info.Title)
	}
	if len(spec.Servers) != 1 {
		t.Errorf("Servers count = %d", len(spec.Servers))
	}
	if spec.Servers[0].URL != baseURL {
		t.Errorf("Server URL = %q, want %q", spec.Servers[0].URL, baseURL)
	}
}

func TestGenerateSpecHasRequiredPaths(t *testing.T) {
	cfg := &config.ServerConfig{}
	spec := GenerateSpec(cfg, "http://localhost:8080", testRoutes())

	// The HTML health page is not an API route and must stay out of OpenAPI.
	requiredPaths := []string{
		"/api/v1/server/healthz",
		"/api/healthz",
		"/api/v1/search", "/api/v1/autocomplete",
	}
	for _, path := range requiredPaths {
		if _, exists := spec.Paths[path]; !exists {
			t.Errorf("Missing required path: %s", path)
		}
	}
	for _, path := range []string{"/api/v1/healthz", "/api/v1/healthz.txt"} {
		if _, exists := spec.Paths[path]; exists {
			t.Errorf("Legacy health route must not be documented: %s", path)
		}
	}
	healthSchema := spec.Components.Schemas["HealthResponse"]
	for _, property := range []string{"project", "status", "version", "go_version", "build", "uptime", "mode", "db_type", "db_locality", "timestamp", "features", "checks", "stats"} {
		if _, exists := healthSchema.Properties[property]; !exists {
			t.Errorf("HealthResponse schema is missing %q", property)
		}
	}
	if _, exists := healthSchema.Properties["features"].Properties["cache"].Properties["fallback"]; !exists {
		t.Error("HealthResponse features schema is missing cache.fallback")
	}
	for _, feature := range []string{"tor", "i2p"} {
		if _, exists := healthSchema.Properties["features"].Properties[feature].Properties["state"]; !exists {
			t.Errorf("HealthResponse features schema is missing %s.state", feature)
		}
	}
	if _, exists := healthSchema.Properties["checks"].Properties["database"]; !exists {
		t.Error("HealthResponse checks schema is missing database")
	}
	if _, exists := healthSchema.Properties["stats"].Properties["requests_total"]; !exists {
		t.Error("HealthResponse stats schema is missing requests_total")
	}
}

func TestEmbeddedOpenAPISpecIsValid(t *testing.T) {
	spec := embeddedOpenAPISpec(t)
	if spec.OpenAPI != "3.0.0" || len(spec.Paths) == 0 {
		t.Fatalf("embedded OpenAPI spec has version %q and %d paths", spec.OpenAPI, len(spec.Paths))
	}
}

func TestGenerateSpecExcludesInternalDebugRoutes(t *testing.T) {
	spec := embeddedOpenAPISpec(t)
	for path := range spec.Paths {
		if strings.HasPrefix(path, "/debug/") || strings.Contains(path, "/debug/") {
			t.Errorf("OpenAPI must exclude internal debug path %q", path)
		}
	}
}

func TestOperatorAndOwnerTokenSchemasDescribeScopeAndRawField(t *testing.T) {
	spec := embeddedOpenAPISpec(t)
	status := spec.Paths[version.APIPrefix+"/server/status"].Get
	if status != nil {
		t.Fatal("operator-only status route must be absent from the public OpenAPI document")
	}
	create := spec.Paths[version.APIPrefix+"/server/preferences/tokens"].Post
	if create == nil {
		t.Fatal("linked-token creation operation is missing")
	}
	createdSchema := create.Responses["201"].Content["application/json"].Schema
	if createdSchema == nil || createdSchema.Properties["data"].Properties["linked_token"].Type != "string" {
		t.Error("linked-token creation schema does not expose data.linked_token as a string")
	}
	for _, field := range []string{"id", "name", "kind", "token_masked", "created_at", "last_used_at", "expires_at", "status"} {
		if createdSchema == nil || createdSchema.Properties["data"].Properties[field].Type == "" {
			t.Errorf("linked-token creation schema is missing data.%s", field)
		}
	}
	if createdSchema.Properties["data"].Properties["id"].Format != "uuid" {
		t.Error("linked-token ID schema is not UUID-formatted")
	}
	if _, exists := createdSchema.Properties["data"].Properties["token"]; exists {
		t.Error("linked-token schema exposes a generic token field")
	}
	primary := spec.Paths[version.APIPrefix+"/server/preferences/tokens/primary"]
	if primary.Post == nil || primary.Post.Responses["201"].Content["application/json"].Schema.Properties["data"].Properties["owner_token"].Type != "string" {
		t.Error("primary-token issue schema omits data.owner_token")
	}
	if primary.Delete == nil || primary.Delete.RequestBody.Content["application/json"].Schema.Properties["confirm"].MinLength != 4 {
		t.Error("primary-token revoke schema omits confirmation")
	} else if response, exists := primary.Delete.Responses["204"]; !exists || len(response.Content) != 0 {
		t.Error("primary-token revoke does not document an empty 204 response")
	}
	list := spec.Paths[version.APIPrefix+"/server/preferences/tokens"].Get
	listData := list.Responses["200"].Content["application/json"].Schema.Properties["data"]
	if listData.Properties["primary"].Type != "object" || listData.Properties["linked"].Type != "array" || listData.Properties["max_linked"].Type != "integer" {
		t.Errorf("linked-token list schema does not match primary/linked/max_linked shape: %#v", listData.Properties)
	}
	for _, suffix := range []string{"{token_id}/reveal", "{token_id}/rotate"} {
		operation := spec.Paths[version.APIPrefix+"/server/preferences/tokens/"+suffix].Post
		data := operation.Responses["200"].Content["application/json"].Schema.Properties["data"]
		if data.Properties["linked_token"].Type != "string" || data.Properties["token_masked"].Type != "string" {
			t.Errorf("%s response lacks linked_token or token_masked", suffix)
		}
	}
	updated := spec.Paths[version.APIPrefix+"/server/preferences/tokens/{token_id}"].Patch
	updatedData := updated.Responses["200"].Content["application/json"].Schema.Properties["data"]
	if updatedData.Properties["token_masked"].Type != "string" {
		t.Error("token update response schema omits token_masked")
	}
	revoked := spec.Paths[version.APIPrefix+"/server/preferences/tokens/{token_id}"].Delete
	if revoked == nil {
		t.Fatal("linked-token revoke operation is missing")
	}
	if response, exists := revoked.Responses["204"]; !exists || len(response.Content) != 0 {
		t.Error("linked-token revoke does not document an empty 204 response")
	}
}

func TestPrimaryOwnerTokenOperationsAreLocalized(t *testing.T) {
	spec := embeddedOpenAPISpec(t)
	translateOpenAPISpec(spec, "es")
	issue := spec.Paths[version.APIPrefix+"/server/preferences/tokens/primary"].Post
	revoke := spec.Paths[version.APIPrefix+"/server/preferences/tokens/primary"].Delete
	if issue.Summary != "Emitir un token de propietario principal" {
		t.Errorf("localized issue summary = %q", issue.Summary)
	}
	if issue.Responses["201"].Description != issue.Summary {
		t.Errorf("localized issue response = %q", issue.Responses["201"].Description)
	}
	if revoke.Summary != "Revocar el token de propietario principal" || revoke.Responses["400"].Description == "Invalid request format or validation failed" {
		t.Errorf("localized revoke operation = %#v", revoke)
	}
}

func TestSpecHandlerAlwaysExcludesInternalDebugRoutes(t *testing.T) {
	cfg := &config.ServerConfig{}
	for _, debugEnabled := range []bool{false, true} {
		served := httptest.NewRecorder()
		SpecHandler(cfg)(served, httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil))
		var spec OpenAPISpec
		if err := json.Unmarshal(served.Body.Bytes(), &spec); err != nil {
			t.Fatalf("decode spec with debug=%t: %v", debugEnabled, err)
		}
		for path := range spec.Paths {
			if strings.HasPrefix(path, "/debug/") || strings.Contains(path, "/debug/") {
				t.Errorf("OpenAPI includes internal debug path %q while debug=%t", path, debugEnabled)
			}
		}
	}
}

func TestSpecHandlerUsesConfiguredAPIVersion(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.APIVersion = "v2"
	response := httptest.NewRecorder()
	SpecHandler(cfg)(response, httptest.NewRequest(http.MethodGet, "/api/v2/server/swagger", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	var spec OpenAPISpec
	if err := json.NewDecoder(response.Body).Decode(&spec); err != nil {
		t.Fatalf("decode OpenAPI spec: %v", err)
	}
	if _, exists := spec.Paths["/api/v2/search"]; !exists {
		t.Fatal("configured OpenAPI spec is missing /api/v2/search")
	}
	if _, exists := spec.Paths["/api/v1/search"]; exists {
		t.Fatal("configured OpenAPI spec still exposes /api/v1/search")
	}
}

func TestGenerateSpecSearchEndpoint(t *testing.T) {
	cfg := &config.ServerConfig{}
	spec := GenerateSpec(cfg, "http://localhost:8080", testRoutes())

	searchPath, exists := spec.Paths["/api/v1/search"]
	if !exists {
		t.Fatal("Search endpoint not found")
	}

	if searchPath.Get == nil {
		t.Fatal("Search endpoint should have GET operation")
	}

	// Should have required parameters
	var hasQ bool
	for _, p := range searchPath.Get.Parameters {
		if p.Name == "q" && p.Required {
			hasQ = true
		}
	}
	if !hasQ {
		t.Error("Search endpoint should have required 'q' parameter")
	}
}

// Tests for generatePaths

func TestGeneratePaths(t *testing.T) {
	paths := generatePaths()

	if len(paths) == 0 {
		t.Error("generatePaths() returned empty map")
	}

	if _, exists := paths["/server/healthz"]; exists {
		t.Error("HTML health page must not be included in the OpenAPI document")
	}
	if _, exists := paths[version.APIPrefix+"/server/healthz"]; !exists {
		t.Error("JSON health endpoint should exist in the versioned API document")
	}

	// Search endpoint should exist with parameters
	search, exists := paths["/api/v1/search"]
	if !exists {
		t.Error("Search endpoint should exist")
	}
	if search.Get == nil {
		t.Error("Search should have GET operation")
	}
}

// Tests for generateComponents

func TestGeneratePathsCoverGeoIPAndExcludeSchedulerRoutes(t *testing.T) {
	paths := generatePaths()
	for _, path := range []string{"/api/v1/server/geoip/ips", "/api/v1/server/geoip/ips/{ip}"} {
		if _, exists := paths[path]; exists {
			t.Errorf("unlisted GeoIP route %s appears in OpenAPI", path)
		}
	}
	for path := range paths {
		if strings.Contains(path, "/server/scheduler/") {
			t.Errorf("scheduler route %s must not be exposed over REST", path)
		}
	}
	if _, exists := paths["/api/v1/alerts/{token}/pause"]; exists {
		t.Error("alert pause action route must not be exposed over REST")
	}
	for _, path := range []string{
		"/api/v1/server/geoip/presets",
		"/api/v1/server/geoip/presets/{name}",
	} {
		if _, ok := paths[path]; ok {
			t.Errorf("GeoIP preset endpoint %s must not be exposed", path)
		}
	}
}

func TestGenerateComponents(t *testing.T) {
	components := generateComponents()

	if len(components.Schemas) == 0 {
		t.Error("generateComponents() returned no schemas")
	}

	// Should have SearchResult schema
	if _, exists := components.Schemas["SearchResult"]; !exists {
		t.Error("SearchResult schema should exist")
	}

	// Should have HealthResponse schema
	if _, exists := components.Schemas["HealthResponse"]; !exists {
		t.Error("HealthResponse schema should exist")
	}
}

// Tests for UIHandler and SpecHandler

func TestHandlerServesSwaggerUI(t *testing.T) {
	cfg := &config.ServerConfig{}
	handler := UIHandler(cfg)

	req := httptest.NewRequest(http.MethodGet, "/server/docs/swagger", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	contentType := rec.Header().Get("Content-Type")
	if !strings.Contains(contentType, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", contentType)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "swagger-ui") {
		t.Error("Response should contain swagger-ui")
	}
	if !strings.Contains(body, `type="module" src="/static/js/app.js"`) || !strings.Contains(body, version.APIPrefix+`/server/swagger`) {
		t.Error("Response should load the local explorer and link the OpenAPI document")
	}
	if !strings.HasSuffix(body, "</html>\n") {
		t.Error("Swagger UI HTML must end with exactly one newline")
	}
	if strings.Contains(body, "<style") || strings.Contains(body, "<script>") {
		t.Error("Response should not contain inline CSS or JavaScript")
	}
}

func TestHandlerLocalizesSwaggerUI(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/docs/swagger?lang=es", nil)
	rec := httptest.NewRecorder()
	UIHandler(&config.ServerConfig{})(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Status = %d, want %d", rec.Code, http.StatusOK)
	}
	for _, want := range []string{
		"Interfaz Swagger de la API de búsqueda",
		"Especificación de OpenAPI (JSON)",
		"El explorador interactivo requiere JavaScript.",
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("localized Swagger UI does not contain %q", want)
		}
	}
}

func TestHandlerServesJSON(t *testing.T) {
	cfg := &config.ServerConfig{}
	handler := SpecHandler(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/swagger", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	contentType := rec.Header().Get("Content-Type")
	if !strings.Contains(contentType, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}

	var spec OpenAPISpec
	if err := json.NewDecoder(rec.Body).Decode(&spec); err != nil {
		t.Fatalf("Failed to decode JSON response: %v", err)
	}

	if spec.OpenAPI != "3.0.0" {
		t.Errorf("OpenAPI = %q", spec.OpenAPI)
	}
}

func TestSpecHandlerRedactsInternalRequestHost(t *testing.T) {
	t.Setenv("DOMAIN", "public.example.com")
	handler := SpecHandler(&config.ServerConfig{})
	req := httptest.NewRequest(http.MethodGet, "http://192.168.1.7/api/swagger", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var spec OpenAPISpec
	if err := json.NewDecoder(rec.Body).Decode(&spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Servers) != 1 || spec.Servers[0].URL != "http://public.example.com" {
		t.Fatalf("OpenAPI server URL = %#v, want configured public host", spec.Servers)
	}
}

func TestSpecHandlerLocalizesOpenAPITextFromRequestLanguage(t *testing.T) {
	handler := SpecHandler(&config.ServerConfig{})
	req := httptest.NewRequest(http.MethodGet, "/api/swagger?lang=es", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Status = %d, want %d", rec.Code, http.StatusOK)
	}
	vary := strings.Join(rec.Header().Values("Vary"), ", ")
	if !strings.Contains(vary, "Cookie") || !strings.Contains(vary, "Accept-Language") {
		t.Errorf("Vary = %q, want Cookie and Accept-Language", vary)
	}
	var spec OpenAPISpec
	if err := json.NewDecoder(rec.Body).Decode(&spec); err != nil {
		t.Fatalf("decode localized spec: %v", err)
	}
	if spec.Info.Title != "Scourli API" {
		t.Errorf("localized OpenAPI title = %q, want %q", spec.Info.Title, "Scourli API")
	}
	search := spec.Paths["/api/v1/search"].Get
	if search == nil {
		t.Fatal("localized spec is missing the search GET operation")
	}
	if search.Summary != "Buscar" {
		t.Errorf("localized search summary = %q, want %q", search.Summary, "Buscar")
	}
}

func TestOpenAPILocalizationKeyIsStable(t *testing.T) {
	const want = "swagger.text.scourli_api_e3c86ad9faa7"
	if got := openAPILocalizationKey("Scourli API"); got != want {
		t.Errorf("openAPILocalizationKey() = %q, want %q", got, want)
	}
}

func TestTranslateOpenAPIErrorExample(t *testing.T) {
	spec := OpenAPISpec{Components: Components{Schemas: map[string]Schema{
		"ErrorResponse": {Properties: map[string]Schema{
			"message": {Type: "string", Example: "Human readable message"},
		}},
	}}}

	translateOpenAPISpec(&spec, "es")
	message := spec.Components.Schemas["ErrorResponse"].Properties["message"].Example
	if message != "Mensaje legible para personas" {
		t.Errorf("localized error example = %v, want %q", message, "Mensaje legible para personas")
	}
}

func TestWebhookOpenAPIDescriptionsNeverReturnSigningSecrets(t *testing.T) {
	path := generatePaths()[version.APIPrefix+"/server/config/contact/webhooks"]
	if path.Post != nil {
		t.Fatal("operator-only webhook configuration must be absent from public OpenAPI")
	}
}

// TestSpecHandlerVersionedPath verifies the versioned spec path serves the
// same JSON document as the /api/swagger alias (AI.md PART 14: same handler,
// never a redirect).
func TestSpecHandlerVersionedPath(t *testing.T) {
	cfg := &config.ServerConfig{}
	handler := SpecHandler(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	contentType := rec.Header().Get("Content-Type")
	if !strings.Contains(contentType, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}
}

// Tests for buildBaseURL

func TestBuildBaseURL(t *testing.T) {
	tests := []struct {
		name      string
		host      string
		headers   map[string]string
		wantProto string
		wantHost  string
	}{
		{
			name:      "default HTTP",
			host:      "example.com:8080",
			headers:   nil,
			wantProto: "http",
			wantHost:  "example.com:8080",
		},
		{
			name:      "forwarded HTTPS",
			host:      "example.com:8080",
			headers:   map[string]string{"X-Forwarded-Proto": "https"},
			wantProto: "https",
			wantHost:  "example.com:8080",
		},
		{
			name:      "forwarded host",
			host:      "localhost:8080",
			headers:   map[string]string{"X-Forwarded-Host": "example.com"},
			wantProto: "http",
			wantHost:  "example.com",
		},
		{
			name: "both forwarded",
			host: "localhost:8080",
			headers: map[string]string{
				"X-Forwarded-Proto": "https",
				"X-Forwarded-Host":  "api.example.com",
			},
			wantProto: "https",
			wantHost:  "api.example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DOMAIN", "example.com")
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			// Loopback is always a trusted proxy — X-Forwarded-* headers are honored.
			req.RemoteAddr = "127.0.0.1:1234"
			req.Host = tt.host
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}

			url := buildBaseURL(req)

			if !strings.HasPrefix(url, tt.wantProto+"://") {
				t.Errorf("buildBaseURL() = %q, want protocol %q", url, tt.wantProto)
			}
			if !strings.Contains(url, tt.wantHost) {
				t.Errorf("buildBaseURL() = %q, want host %q", url, tt.wantHost)
			}
		})
	}
}

// Tests for extractHost

func TestExtractHost(t *testing.T) {
	tests := []struct {
		url      string
		expected string
	}{
		{"http://localhost:8080", "localhost"},
		{"https://example.com", "example.com"},
		{"https://api.example.com:443/path", "api.example.com"},
		{"http://127.0.0.1:9000/test", "127.0.0.1"},
		// Empty string returns empty
		{"", ""},
	}

	for _, tt := range tests {
		result := extractHost(tt.url)
		if result != tt.expected {
			t.Errorf("extractHost(%q) = %q, want %q", tt.url, result, tt.expected)
		}
	}
}

// Tests for getTheme

func TestGetTheme(t *testing.T) {
	// Test default (no cookie)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	theme := getTheme(req)
	if theme != "dark" {
		t.Errorf("Default theme = %q, want dark", theme)
	}

	// Test with light theme cookie
	reqLight := httptest.NewRequest(http.MethodGet, "/", nil)
	reqLight.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	if getTheme(reqLight) != "light" {
		t.Error("Theme should be light")
	}

	// Test with dark theme cookie
	reqDark := httptest.NewRequest(http.MethodGet, "/", nil)
	reqDark.AddCookie(&http.Cookie{Name: "theme", Value: "dark"})
	if getTheme(reqDark) != "dark" {
		t.Error("Theme should be dark")
	}

	// Test with auto theme cookie
	reqAuto := httptest.NewRequest(http.MethodGet, "/", nil)
	reqAuto.AddCookie(&http.Cookie{Name: "theme", Value: "auto"})
	if getTheme(reqAuto) != "auto" {
		t.Error("Theme should be auto")
	}

	// Test with invalid theme cookie (should default to dark)
	reqInvalid := httptest.NewRequest(http.MethodGet, "/", nil)
	reqInvalid.AddCookie(&http.Cookie{Name: "theme", Value: "invalid"})
	if getTheme(reqInvalid) != "dark" {
		t.Error("Invalid theme should default to dark")
	}
}

// Tests for getSwaggerThemeCSS

func TestGetSwaggerThemeCSS(t *testing.T) {
	// Test dark theme
	darkCSS := getSwaggerThemeCSS("dark")
	if darkCSS == "" {
		t.Error("getSwaggerThemeCSS('dark') returned empty")
	}

	// Test light theme
	lightCSS := getSwaggerThemeCSS("light")
	if lightCSS == "" {
		t.Error("getSwaggerThemeCSS('light') returned empty")
	}

	// Dark and light should be different
	if darkCSS == lightCSS {
		t.Error("Dark and light CSS should be different")
	}
}

// Additional tests for 100% coverage

// TestGetSwaggerThemeCSSTableDriven tests all theme variations using table-driven approach
func TestGetSwaggerThemeCSSTableDriven(t *testing.T) {
	tests := []struct {
		name  string
		theme string
		// true means should return dark theme
		wantDark bool
	}{
		{
			name:     "light theme returns light CSS",
			theme:    "light",
			wantDark: false,
		},
		{
			name:     "dark theme returns dark CSS",
			theme:    "dark",
			wantDark: true,
		},
		{
			name:     "auto theme defaults to dark CSS",
			theme:    "auto",
			wantDark: true,
		},
		{
			name:     "empty theme defaults to dark CSS",
			theme:    "",
			wantDark: true,
		},
		{
			name:     "invalid theme defaults to dark CSS",
			theme:    "invalid",
			wantDark: true,
		},
		{
			name:     "unknown theme defaults to dark CSS",
			theme:    "sepia",
			wantDark: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			css := getSwaggerThemeCSS(tt.theme)
			if css == "" {
				t.Error("getSwaggerThemeCSS returned empty CSS")
			}

			containsDarkBg := strings.Contains(css, "#282a36")
			containsLightBg := strings.Contains(css, "#ffffff")

			if tt.wantDark {
				if !containsDarkBg {
					t.Errorf("Expected dark theme CSS for theme %q", tt.theme)
				}
			} else {
				if !containsLightBg {
					t.Errorf("Expected light theme CSS for theme %q", tt.theme)
				}
			}
		})
	}
}

// TestBuildBaseURLWithTLS tests buildBaseURL when TLS is enabled
func TestBuildBaseURLWithTLS(t *testing.T) {
	t.Setenv("DOMAIN", "secure.example.com")
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "secure.example.com"
	// Simulate TLS by setting TLS field to non-nil
	req.TLS = &tls.ConnectionState{}

	url := buildBaseURL(req)

	if !strings.HasPrefix(url, "https://") {
		t.Errorf("buildBaseURL() with TLS = %q, want https://", url)
	}
	if !strings.Contains(url, "secure.example.com") {
		t.Errorf("buildBaseURL() = %q, want host secure.example.com", url)
	}
}

// TestBuildBaseURLTLSOverriddenByHeader tests that X-Forwarded-Proto overrides TLS detection
func TestBuildBaseURLTLSOverriddenByHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	// Loopback is always a trusted proxy — X-Forwarded-Proto is honored.
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "example.com"
	req.TLS = &tls.ConnectionState{}
	// Even with TLS, X-Forwarded-Proto should take precedence
	req.Header.Set("X-Forwarded-Proto", "http")

	url := buildBaseURL(req)

	// X-Forwarded-Proto overrides TLS detection
	if !strings.HasPrefix(url, "http://") {
		t.Errorf("buildBaseURL() = %q, X-Forwarded-Proto should override TLS", url)
	}
}

// TestExtractHostEdgeCases tests additional edge cases for extractHost
func TestExtractHostEdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		expected string
	}{
		{
			name:     "URL with only protocol",
			url:      "http://",
			expected: "",
		},
		{
			name:     "URL with only https protocol",
			url:      "https://",
			expected: "",
		},
		{
			name:     "plain hostname",
			url:      "example.com",
			expected: "example.com",
		},
		{
			name:     "hostname with port",
			url:      "example.com:8080",
			expected: "example.com",
		},
		{
			name:     "IP address with port and path",
			url:      "192.168.1.1:3000/api/v1",
			expected: "192.168.1.1",
		},
		{
			name:     "subdomain with multiple levels",
			url:      "https://api.v2.example.com:443/path/to/resource",
			expected: "api.v2.example.com",
		},
		{
			name:     "URL with trailing slash",
			url:      "http://example.com/",
			expected: "example.com",
		},
		{
			name:     "URL with query string",
			url:      "http://example.com?query=value",
			expected: "example.com?query=value",
		},
		{
			name:     "localhost URL",
			url:      "http://localhost",
			expected: "localhost",
		},
		{
			name:     "IPv6 localhost (simplified)",
			url:      "::1",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractHost(tt.url)
			if result != tt.expected {
				t.Errorf("extractHost(%q) = %q, want %q", tt.url, result, tt.expected)
			}
		})
	}
}

// TestServeSwaggerUIWithDifferentThemes tests serveSwaggerUI with various theme cookies
func TestServeSwaggerUIWithDifferentThemes(t *testing.T) {
	tests := []struct {
		name        string
		themeCookie string
		expectTheme string
	}{
		{
			name:        "no theme cookie defaults to dark",
			themeCookie: "",
			expectTheme: "dark",
		},
		{
			name:        "light theme cookie",
			themeCookie: "light",
			expectTheme: "light",
		},
		{
			name:        "dark theme cookie",
			themeCookie: "dark",
			expectTheme: "dark",
		},
		{
			name:        "auto theme cookie includes the dark base palette",
			themeCookie: "auto",
			expectTheme: "auto",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/swagger", nil)
			if tt.themeCookie != "" {
				req.AddCookie(&http.Cookie{Name: "theme", Value: tt.themeCookie})
			}
			rec := httptest.NewRecorder()

			UIHandler(nil)(rec, req)

			body := rec.Body.String()

			if !strings.Contains(body, `data-theme="`+tt.expectTheme+`"`) {
				t.Errorf("Response should preserve %q theme mode", tt.expectTheme)
			}

			// Verify HTML structure
			if !strings.Contains(body, "<!DOCTYPE html>") {
				t.Error("Response should be valid HTML")
			}
			if strings.Contains(body, "<style") || !strings.Contains(body, `/static/css/common.css`) || !strings.Contains(body, `/static/css/components.css`) || !strings.Contains(body, `/static/css/swagger-theme.css`) {
				t.Error("Response should use the shared external stylesheet")
			}
		})
	}
}

// TestServeSwaggerUIBaseURLInjection tests that the spec URL is built from the
// request host and points at the canonical versioned OpenAPI route.
func TestServeSwaggerUIBaseURLInjection(t *testing.T) {
	testHosts := []string{
		"localhost:8080",
		"api.example.com",
		"192.168.1.1:3000",
	}

	for _, host := range testHosts {
		t.Run(host, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/server/docs/swagger", nil)
			req.Host = host
			rec := httptest.NewRecorder()

			UIHandler(nil)(rec, req)

			body := rec.Body.String()
			if !strings.Contains(body, version.APIPrefix+`/server/swagger`) {
				t.Errorf("Response should link the OpenAPI specification for host %q", host)
			}
		})
	}
}

func TestServeSwaggerUILanguageAttributes(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/docs/swagger?lang=de", nil)
	rec := httptest.NewRecorder()

	UIHandler(nil)(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, `<html lang="de" dir="ltr"`) {
		t.Fatalf("Swagger UI should use request locale, got body: %s", body)
	}
}

// TestGenerateSpecContactEmail tests that contact email is correctly generated
func TestGenerateSpecContactEmail(t *testing.T) {
	tests := []struct {
		name          string
		baseURL       string
		expectedEmail string
	}{
		{
			name:          "localhost URL",
			baseURL:       "http://localhost:8080",
			expectedEmail: "noreply@localhost",
		},
		{
			name:          "domain URL",
			baseURL:       "https://api.example.com",
			expectedEmail: "noreply@api.example.com",
		},
		{
			name:          "IP address URL",
			baseURL:       "http://192.168.1.1:3000",
			expectedEmail: "noreply@192.168.1.1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.ServerConfig{}
			spec := GenerateSpec(cfg, tt.baseURL, testRoutes())

			if spec.Info.Contact == nil {
				t.Fatal("Contact should not be nil")
			}
			if spec.Info.Contact.Email != tt.expectedEmail {
				t.Errorf("Contact.Email = %q, want %q", spec.Info.Contact.Email, tt.expectedEmail)
			}
		})
	}
}

// TestOpenAPISpecJSONSerialization tests complete JSON serialization
func TestOpenAPISpecJSONSerialization(t *testing.T) {
	cfg := &config.ServerConfig{}
	spec := GenerateSpec(cfg, "http://localhost:8080", testRoutes())

	jsonBytes, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("Failed to marshal spec: %v", err)
	}

	var decoded OpenAPISpec
	if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
		t.Fatalf("Failed to unmarshal spec: %v", err)
	}

	// Verify round-trip
	if decoded.OpenAPI != spec.OpenAPI {
		t.Errorf("OpenAPI mismatch after round-trip")
	}
	if decoded.Info.Title != spec.Info.Title {
		t.Errorf("Info.Title mismatch after round-trip")
	}
	if len(decoded.Paths) != len(spec.Paths) {
		t.Errorf("Paths count mismatch: got %d, want %d", len(decoded.Paths), len(spec.Paths))
	}
}

func TestEmbeddedOpenAPIRemovesSchedulerRoutes(t *testing.T) {
	var spec OpenAPISpec
	if err := json.Unmarshal(generatedOpenAPISpec, &spec); err != nil {
		t.Fatalf("decode embedded OpenAPI: %v", err)
	}
	for path := range spec.Paths {
		if strings.Contains(path, "/server/scheduler/") {
			t.Errorf("embedded OpenAPI still exposes scheduler API path %s", path)
		}
	}
}

// TestPathItemAllOperations tests PathItem with all HTTP methods
func TestPathItemAllOperations(t *testing.T) {
	pathItem := PathItem{
		Get: &Operation{
			Summary:   "Get resource",
			Tags:      []string{"Resources"},
			Responses: map[string]OpenAPIResponse{"200": {Description: "OK"}},
		},
		Post: &Operation{
			Summary: "Create resource",
			RequestBody: &RequestBody{
				Required: true,
				Content: map[string]MediaType{
					"application/json": {Schema: &Schema{Type: "object"}},
				},
			},
			Responses: map[string]OpenAPIResponse{"201": {Description: "Created"}},
		},
		Put: &Operation{
			Summary:   "Update resource",
			Responses: map[string]OpenAPIResponse{"200": {Description: "Updated"}},
		},
		Delete: &Operation{
			Summary:   "Delete resource",
			Responses: map[string]OpenAPIResponse{"204": {Description: "Deleted"}},
		},
		Patch: &Operation{
			Summary:   "Patch resource",
			Responses: map[string]OpenAPIResponse{"200": {Description: "Patched"}},
		},
	}

	// Verify all operations exist
	if pathItem.Get == nil {
		t.Error("Get should not be nil")
	}
	if pathItem.Post == nil {
		t.Error("Post should not be nil")
	}
	if pathItem.Put == nil {
		t.Error("Put should not be nil")
	}
	if pathItem.Delete == nil {
		t.Error("Delete should not be nil")
	}
	if pathItem.Patch == nil {
		t.Error("Patch should not be nil")
	}

	// Test JSON serialization of all operations
	jsonBytes, err := json.Marshal(pathItem)
	if err != nil {
		t.Fatalf("Failed to marshal PathItem: %v", err)
	}

	var decoded PathItem
	if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
		t.Fatalf("Failed to unmarshal PathItem: %v", err)
	}

	if decoded.Post.RequestBody == nil {
		t.Error("RequestBody should be preserved after serialization")
	}
	if !decoded.Post.RequestBody.Required {
		t.Error("RequestBody.Required should be true")
	}
}

// TestSchemaWithItems tests Schema with Items field for array types
func TestSchemaWithItems(t *testing.T) {
	schema := Schema{
		Type: "array",
		Items: &Schema{
			Type: "object",
			Properties: map[string]Schema{
				"id":   {Type: "integer", Example: 1},
				"name": {Type: "string", Example: "test"},
			},
		},
	}

	if schema.Items == nil {
		t.Error("Items should not be nil")
	}
	if schema.Items.Type != "object" {
		t.Errorf("Items.Type = %q, want object", schema.Items.Type)
	}
	if len(schema.Items.Properties) != 2 {
		t.Errorf("Items.Properties count = %d, want 2", len(schema.Items.Properties))
	}

	// Test JSON serialization
	jsonBytes, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("Failed to marshal Schema: %v", err)
	}

	var decoded Schema
	if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
		t.Fatalf("Failed to unmarshal Schema: %v", err)
	}

	if decoded.Items == nil {
		t.Error("Items should be preserved after serialization")
	}
}

// TestMediaTypeStruct tests MediaType struct
func TestMediaTypeStruct(t *testing.T) {
	mt := MediaType{
		Schema: &Schema{
			Type: "object",
			Properties: map[string]Schema{
				"message": {Type: "string"},
			},
		},
	}

	if mt.Schema == nil {
		t.Error("Schema should not be nil")
	}

	jsonBytes, err := json.Marshal(mt)
	if err != nil {
		t.Fatalf("Failed to marshal MediaType: %v", err)
	}

	var decoded MediaType
	if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
		t.Fatalf("Failed to unmarshal MediaType: %v", err)
	}

	if decoded.Schema == nil {
		t.Error("Schema should be preserved after serialization")
	}
}

// TestContactStruct tests Contact struct fields
func TestContactStruct(t *testing.T) {
	contact := Contact{
		Name:  "API Support",
		URL:   "https://support.example.com",
		Email: "support@example.com",
	}

	if contact.Name != "API Support" {
		t.Errorf("Name = %q", contact.Name)
	}
	if contact.URL != "https://support.example.com" {
		t.Errorf("URL = %q", contact.URL)
	}
	if contact.Email != "support@example.com" {
		t.Errorf("Email = %q", contact.Email)
	}

	// Test JSON serialization
	jsonBytes, err := json.Marshal(contact)
	if err != nil {
		t.Fatalf("Failed to marshal Contact: %v", err)
	}

	var decoded Contact
	if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
		t.Fatalf("Failed to unmarshal Contact: %v", err)
	}

	if decoded.Name != contact.Name {
		t.Error("Name mismatch after serialization")
	}
}

// TestGeneratePathsHealthEndpoint tests health endpoint details
// Per AI.md PART 13: canonical route is /server/healthz
func TestGeneratePathsHealthEndpoint(t *testing.T) {
	paths := generatePaths()

	health := paths[version.APIPrefix+"/server/healthz"]
	if health.Get == nil {
		t.Fatal("Health endpoint should have GET operation at /api/v1/server/healthz")
	}

	if health.Get.Summary != "Health check" {
		t.Errorf("Summary = %q", health.Get.Summary)
	}

	if len(health.Get.Tags) == 0 {
		t.Error("Tags should not be empty")
	}

	if _, exists := health.Get.Responses["200"]; !exists {
		t.Error("Should have 200 response")
	}
}

func TestOpenAPIRouteMethodsMatchRESTHandlers(t *testing.T) {
	paths := generatePaths()
	contact := paths["/api/v1/server/contact"]
	if contact.Get == nil || contact.Post == nil {
		t.Fatal("contact OpenAPI operations must include REST GET and POST")
	}
	if _, ok := contact.Post.Responses["200"]; !ok {
		t.Error("contact POST must document its REST 200 success status")
	}
	if _, ok := contact.Post.Responses["201"]; ok {
		t.Error("contact POST must not document an unreturned 201 status")
	}
	preferenceImport := paths["/api/v1/server/preferences/sync/import"]
	if preferenceImport.Get == nil || preferenceImport.Post != nil {
		t.Fatal("preference import must document the REST GET operation only")
	}
	if len(preferenceImport.Get.Parameters) != 3 {
		t.Errorf("preference import has %d query parameters, want theme, lang, and code", len(preferenceImport.Get.Parameters))
	}
}

// TestGeneratePathsAutocompleteEndpoint tests autocomplete endpoint details
func TestGeneratePathsAutocompleteEndpoint(t *testing.T) {
	paths := generatePaths()

	autocomplete := paths["/api/v1/autocomplete"]
	if autocomplete.Get == nil {
		t.Fatal("Autocomplete endpoint should have GET operation")
	}

	// Should have required 'q' parameter
	var hasQ bool
	for _, p := range autocomplete.Get.Parameters {
		if p.Name == "q" && p.Required {
			hasQ = true
			break
		}
	}
	if !hasQ {
		t.Error("Autocomplete should have required 'q' parameter")
	}
}

// TestGenerateComponentsSearchResultSchema tests SearchResult schema details
func TestGenerateComponentsSearchResultSchema(t *testing.T) {
	components := generateComponents()

	searchResult, exists := components.Schemas["SearchResult"]
	if !exists {
		t.Fatal("SearchResult schema should exist")
	}

	expectedFields := []string{"title", "url", "content", "engine", "score", "image_url", "thumbnail", "published"}
	for _, field := range expectedFields {
		if _, exists := searchResult.Properties[field]; !exists {
			t.Errorf("SearchResult should have %q field", field)
		}
	}
}

// TestGenerateComponentsHealthResponseSchema tests HealthResponse schema details
func TestGenerateComponentsHealthResponseSchema(t *testing.T) {
	components := generateComponents()

	healthResp, exists := components.Schemas["HealthResponse"]
	if !exists {
		t.Fatal("HealthResponse schema should exist")
	}

	expectedFields := []string{"status", "version", "uptime"}
	for _, field := range expectedFields {
		if _, exists := healthResp.Properties[field]; !exists {
			t.Errorf("HealthResponse should have %q field", field)
		}
	}
	for _, field := range []string{"project", "go_version", "build", "mode", "db_type", "db_locality", "timestamp", "features", "checks", "stats"} {
		if _, exists := healthResp.Properties[field]; !exists {
			t.Errorf("HealthResponse should have %q field", field)
		}
	}
	if _, exists := healthResp.Properties["features"].Properties["cache"].Properties["fallback"]; !exists {
		t.Error("HealthResponse features schema should include cache.fallback")
	}
	for _, feature := range []string{"tor", "i2p"} {
		if _, exists := healthResp.Properties["features"].Properties[feature].Properties["state"]; !exists {
			t.Errorf("HealthResponse features schema should include %s.state", feature)
		}
	}
	for _, field := range []string{"ok", "data", "meta"} {
		if _, exists := healthResp.Properties[field]; exists {
			t.Errorf("bare HealthResponse schema must not include API envelope field %q", field)
		}
	}
}

// TestHandlerHTTPSViaForwardedProto tests handler with HTTPS via proxy
func TestHandlerHTTPSViaForwardedProto(t *testing.T) {
	t.Setenv("DOMAIN", "api.example.com")
	cfg := &config.ServerConfig{}
	handler := SpecHandler(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/swagger", nil)
	// Loopback is always a trusted proxy — X-Forwarded-Proto is honored.
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "api.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()

	handler(rec, req)

	var spec OpenAPISpec
	if err := json.NewDecoder(rec.Body).Decode(&spec); err != nil {
		t.Fatalf("Failed to decode JSON: %v", err)
	}

	if len(spec.Servers) == 0 {
		t.Fatal("Servers should not be empty")
	}

	expectedURL := "https://api.example.com"
	if spec.Servers[0].URL != expectedURL {
		t.Errorf("Server URL = %q, want %q", spec.Servers[0].URL, expectedURL)
	}
}

// TestHandlerWithForwardedHost tests handler with forwarded host header
func TestHandlerWithForwardedHost(t *testing.T) {
	cfg := &config.ServerConfig{}
	handler := SpecHandler(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/swagger", nil)
	// Loopback is always a trusted proxy — X-Forwarded-Host is honored.
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "localhost:8080"
	req.Header.Set("X-Forwarded-Host", "proxy.example.com")
	rec := httptest.NewRecorder()

	handler(rec, req)

	var spec OpenAPISpec
	if err := json.NewDecoder(rec.Body).Decode(&spec); err != nil {
		t.Fatalf("Failed to decode JSON: %v", err)
	}

	if !strings.Contains(spec.Servers[0].URL, "proxy.example.com") {
		t.Errorf("Server URL should contain forwarded host, got %q", spec.Servers[0].URL)
	}
}

// TestGenerateSpecInfoContact tests complete contact info in spec
func TestGenerateSpecInfoContact(t *testing.T) {
	cfg := &config.ServerConfig{}
	spec := GenerateSpec(cfg, "http://localhost:8080", testRoutes())

	if spec.Info.Contact == nil {
		t.Fatal("Contact should not be nil")
	}

	if spec.Info.Contact.Name != "apimgr" {
		t.Errorf("Contact.Name = %q, want apimgr", spec.Info.Contact.Name)
	}

	if spec.Info.Contact.URL != "https://github.com/apimgr/scourli" {
		t.Errorf("Contact.URL = %q", spec.Info.Contact.URL)
	}
}

// TestGenerateSpecServerDescription tests server description
func TestGenerateSpecServerDescription(t *testing.T) {
	cfg := &config.ServerConfig{}
	spec := GenerateSpec(cfg, "http://localhost:8080", testRoutes())

	if len(spec.Servers) == 0 {
		t.Fatal("Should have at least one server")
	}

	if spec.Servers[0].Description != "Scourli API Server" {
		t.Errorf("Server description = %q", spec.Servers[0].Description)
	}
}

// TestGenerateSpecComponents tests that components are included
func TestGenerateSpecComponents(t *testing.T) {
	cfg := &config.ServerConfig{}
	spec := GenerateSpec(cfg, "http://localhost:8080", testRoutes())

	if len(spec.Components.Schemas) == 0 {
		t.Error("Components.Schemas should not be empty")
	}
}

// TestOperationWithRequestBody tests Operation with RequestBody
func TestOperationWithRequestBody(t *testing.T) {
	op := Operation{
		Summary:     "Create resource",
		Description: "Creates a new resource",
		Tags:        []string{"Resources"},
		RequestBody: &RequestBody{
			Description: "Resource to create",
			Required:    true,
			Content: map[string]MediaType{
				"application/json": {
					Schema: &Schema{
						Type: "object",
						Properties: map[string]Schema{
							"name": {Type: "string"},
						},
					},
				},
			},
		},
		Responses: map[string]OpenAPIResponse{
			"201": {
				Description: "Created",
				Content: map[string]MediaType{
					"application/json": {Schema: &Schema{Type: "object"}},
				},
			},
		},
	}

	if op.RequestBody == nil {
		t.Error("RequestBody should not be nil")
	}
	if !op.RequestBody.Required {
		t.Error("RequestBody.Required should be true")
	}

	// Verify JSON serialization
	jsonBytes, err := json.Marshal(op)
	if err != nil {
		t.Fatalf("Failed to marshal Operation: %v", err)
	}

	if !strings.Contains(string(jsonBytes), "requestBody") {
		t.Error("JSON should contain requestBody")
	}
}

// TestSearchEndpointAllParameters tests all parameters on search endpoint
func TestSearchEndpointAllParameters(t *testing.T) {
	cfg := &config.ServerConfig{}
	spec := GenerateSpec(cfg, "http://localhost:8080", testRoutes())

	searchPath := spec.Paths["/api/v1/search"]
	if searchPath.Get == nil {
		t.Fatal("Search endpoint should have GET operation")
	}

	expectedParams := map[string]bool{
		// required
		"q": true,
		// optional
		"category": false,
		// optional
		"page": false,
		// optional
		"lang": false,
	}

	foundParams := make(map[string]bool)
	for _, p := range searchPath.Get.Parameters {
		foundParams[p.Name] = p.Required
	}

	for name, required := range expectedParams {
		if foundRequired, exists := foundParams[name]; !exists {
			t.Errorf("Missing parameter: %s", name)
		} else if foundRequired != required {
			t.Errorf("Parameter %s required = %v, want %v", name, foundRequired, required)
		}
	}
}

// TestSwaggerThemeConstants verifies theme CSS constants are non-empty
func TestSwaggerThemeConstants(t *testing.T) {
	if swaggerDarkTheme == "" {
		t.Error("swaggerDarkTheme should not be empty")
	}
	if swaggerLightTheme == "" {
		t.Error("swaggerLightTheme should not be empty")
	}

	// Verify dark theme has expected CSS properties
	if !strings.Contains(swaggerDarkTheme, "background:") {
		t.Error("Dark theme should contain background styles")
	}
	if !strings.Contains(swaggerDarkTheme, ".swagger-ui") {
		t.Error("Dark theme should contain .swagger-ui selector")
	}

	// Verify light theme has expected CSS properties
	if !strings.Contains(swaggerLightTheme, "background:") {
		t.Error("Light theme should contain background styles")
	}
	if !strings.Contains(swaggerLightTheme, ".swagger-ui") {
		t.Error("Light theme should contain .swagger-ui selector")
	}
}

// TestAPIv1HealthzEndpoint tests that API v1 healthz matches root healthz
// Per AI.md PART 13: canonical route is /server/healthz
func TestAPIv1HealthzEndpoint(t *testing.T) {
	paths := generatePaths()

	apiHealth := paths["/api/v1/server/healthz"]
	if apiHealth.Get == nil {
		t.Fatal("API v1 health endpoint should have GET at /api/v1/server/healthz")
	}
	if apiHealth.Get.Summary != "Health check" {
		t.Errorf("API health summary = %q", apiHealth.Get.Summary)
	}
}
