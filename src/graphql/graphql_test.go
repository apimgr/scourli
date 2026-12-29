package graphql

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/search/engine"
	gql "github.com/graphql-go/graphql"
)

type graphqlTestSecurityPages struct{}

func (graphqlTestSecurityPages) SecurityOverview(*http.Request) interface{} {
	return map[string]interface{}{
		"contacts":   []map[string]string{{"type": "email", "value": "security@example.test"}},
		"expires":    "",
		"pgp":        map[string]interface{}{"available": false, "url": nil, "fingerprint": nil},
		"policy_url": "https://example.test/policy",
		"thanks_url": "https://example.test/thanks",
	}
}

func (graphqlTestSecurityPages) SecurityPolicy(*http.Request) interface{} {
	return map[string]string{"policy": "public"}
}

func (graphqlTestSecurityPages) SecurityThanks(context.Context) (interface{}, error) {
	return []map[string]string{{"credit": "Researcher", "date": "2025-01-01", "severity": "low"}}, nil
}

// Tests for InitSchema

func TestInitSchema(t *testing.T) {
	err := InitSchema()
	if err != nil {
		t.Fatalf("InitSchema() error = %v", err)
	}

	// Schema should be initialized
	if Schema.QueryType() == nil {
		t.Error("Schema QueryType should not be nil after initialization")
	}
}

func TestGraphQLSchemaDescriptionsUseLocaleCatalog(t *testing.T) {
	for _, lang := range []string{"en", "fr", "de", "es", "ar", "fa", "he", "it", "ja", "nl", "pl", "pt", "ru", "ur", "zh"} {
		if got := graphQLDescription(lang, "Search query response"); strings.HasPrefix(got, "graphql.descriptions.") {
			t.Errorf("GraphQL description key is missing in locale %q: %q", lang, got)
		}
	}
	if strings.Contains(GeneratedSchemaSDL, "graphql.descriptions.") {
		t.Error("generated GraphQL SDL contains an untranslated description key")
	}
	for _, lang := range []string{"en", "fr"} {
		if schema := schemaForLanguage(lang); schema.QueryType() == nil {
			t.Errorf("GraphQL schema for %q has no query type", lang)
		}
	}
}

// Tests for resolvers

func TestResolveSearch(t *testing.T) {
	// Initialize schema first
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	params := testResolverParams(map[string]interface{}{"q": "test query"})

	result, err := resolveSearch(params)
	if err != nil {
		t.Fatalf("resolveSearch() error = %v", err)
	}

	resultMap, ok := result.(map[string]interface{})
	if !ok {
		t.Fatalf("resolveSearch() result type = %T, want map", result)
	}

	if resultMap["query"] != "test query" {
		t.Errorf("query = %v", resultMap["query"])
	}
}

func TestResolveSearchCustomDateRange(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	params := testResolverParams(map[string]interface{}{
		"q": "privacy", "timeRange": "custom", "timeFrom": "2025-01-01", "timeTo": "2025-01-31",
	})
	if _, err := resolveSearch(params); err != nil {
		t.Fatalf("resolveSearch() rejected valid custom date range: %v", err)
	}
	for _, args := range []map[string]interface{}{
		{"q": "privacy", "timeRange": "custom", "timeFrom": "2025-01-01"},
		{"q": "privacy", "timeFrom": "2025-02-30", "timeTo": "2025-03-01"},
		{"q": "privacy", "timeFrom": "2025-02-01", "timeTo": "2025-01-01"},
	} {
		if _, err := resolveSearch(testResolverParams(args)); err == nil {
			t.Errorf("resolveSearch(%#v) accepted an invalid date range", args)
		}
	}
}

func TestResolveAutocomplete(t *testing.T) {
	params := testResolverParams(map[string]interface{}{"q": "test"})

	result, err := resolveAutocomplete(params)
	if err != nil {
		t.Fatalf("resolveAutocomplete() error = %v", err)
	}

	suggestions, ok := result.([]string)
	if !ok {
		t.Fatalf("resolveAutocomplete() result type = %T, want []string", result)
	}

	// The resolver returns the configured provider suggestions.
	if len(suggestions) != 1 || suggestions[0] != "test fixture" {
		t.Errorf("suggestions = %v, want the configured fixture", suggestions)
	}
}

func TestResolveHealth(t *testing.T) {
	params := testResolverParams(nil)

	result, err := resolveHealth(params)
	if err != nil {
		t.Fatalf("resolveHealth() error = %v", err)
	}

	resultMap, ok := result.(map[string]interface{})
	if !ok {
		t.Fatalf("resolveHealth() result type = %T, want map", result)
	}

	if resultMap["status"] != "healthy" {
		t.Errorf("status = %v, want healthy", resultMap["status"])
	}
	if resultMap["mode"] != "production" {
		t.Errorf("mode = %v, want production", resultMap["mode"])
	}
}

// Tests for Handler

func TestHandlerPOST(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	// Create a GraphQL query request
	query := map[string]interface{}{
		"query": `{ health { status version } }`,
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store for POST health query", got)
	}

	contentType := rec.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}
	if !strings.Contains(rec.Body.String(), "\n  \"data\"") {
		t.Fatal("GraphQL response JSON is not indented with two spaces")
	}

	// Check response contains data
	var response map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if _, hasData := response["data"]; !hasData {
		t.Error("Response should contain 'data' field")
	}
}

func TestGraphQLExecutionErrorsIncludeMachineCode(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", nil)
	response := httptest.NewRecorder()
	result := executeGraphQLQuery(response, request, GraphQLRequest{Query: "{ fieldThatDoesNotExist }"})
	if len(result.Errors) == 0 {
		t.Fatal("invalid field query returned no GraphQL error")
	}
	if code := result.Errors[0].Extensions["code"]; code != "GRAPHQL_ERROR" {
		t.Errorf("GraphQL error code = %#v, want GRAPHQL_ERROR", code)
	}
}

func TestGraphQLGETCachePolicy(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := QueryHandlerWithRenderer(&config.ServerConfig{}, testGraphQLDependencies(), nil)
	for _, test := range []struct {
		name       string
		query      string
		authorize  string
		cookie     bool
		wantPolicy string
	}{
		{name: "public read", query: `{ apiV1Root { name } }`, wantPolicy: "public, max-age=30"},
		{name: "health carries per-request values", query: `{ health { status } }`, wantPolicy: "private, no-store"},
		{name: "authorization", query: `{ apiV1Root { name } }`, authorize: "Bearer test", wantPolicy: "private, no-store"},
		{name: "cookie", query: `{ apiV1Root { name } }`, cookie: true, wantPolicy: "private, no-store"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql?query="+url.QueryEscape(test.query), nil)
			if test.authorize != "" {
				request.Header.Set("Authorization", test.authorize)
			}
			if test.cookie {
				request.AddCookie(&http.Cookie{Name: "owner_token", Value: "test"})
			}
			response := httptest.NewRecorder()
			handler(response, request)
			if got := response.Header().Get("Cache-Control"); got != test.wantPolicy {
				t.Errorf("Cache-Control = %q, want %q", got, test.wantPolicy)
			}
		})
	}
}

func TestQueryHandlerPOSTFormEncodedReadOnlyQueryRendersPage(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := QueryHandlerWithRenderer(&config.ServerConfig{}, testGraphQLDependencies(), func(w http.ResponseWriter, _ *http.Request, query, response string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<form action=\"/api/v1/server/graphql\">"+html.EscapeString(query)+"</form><pre>"+html.EscapeString(response)+"</pre>")
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader("query=%7B+health+%7B+status+version+%7D+%7D"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("form query status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("form query Cache-Control = %q, want private, no-store", got)
	}
	for _, value := range []string{`<form action="/api/v1/server/graphql">`, `&#34;data&#34;`, `&#34;status&#34;`, `&#34;version&#34;`} {
		if !strings.Contains(rec.Body.String(), value) {
			t.Errorf("form query page does not contain %q", value)
		}
	}

	mutation := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader("query=mutation+%7B+savePreferences+%7D"))
	mutation.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mutationResponse := httptest.NewRecorder()
	handler(mutationResponse, mutation)
	if mutationResponse.Code != http.StatusBadRequest {
		t.Fatalf("form mutation status = %d, want %d", mutationResponse.Code, http.StatusBadRequest)
	}
}

func TestHandlerGET(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	req := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	contentType := rec.Header().Get("Content-Type")
	if !strings.Contains(contentType, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", contentType)
	}

	// Should serve GraphiQL UI
	body := rec.Body.String()
	if !strings.Contains(body, "GraphiQL") {
		t.Error("Response should contain GraphiQL")
	}
	if !strings.Contains(body, "graphiql") {
		t.Error("Response should contain graphiql element")
	}
}

func TestGraphQLAPIGETWithoutQueryReturnsUsage(t *testing.T) {
	handler := QueryHandlerWithDependencies(&config.ServerConfig{}, testGraphQLDependencies())
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql", nil)
	response := httptest.NewRecorder()
	handler(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if response.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/plain", response.Header().Get("Content-Type"))
	}
	if !strings.Contains(response.Body.String(), "Usage: GET /api/v1/server/graphql?query=") {
		t.Fatalf("usage response = %q", response.Body.String())
	}
}

func TestHandlerMethodNotAllowed(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	req := httptest.NewRequest(http.MethodPut, "/graphql?lang=de", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal body: %v", err)
	}
	if ok, _ := resp["ok"].(bool); ok {
		t.Errorf("ok = %v, want false", resp["ok"])
	}
	if resp["error"] != "METHOD_NOT_ALLOWED" {
		t.Errorf("error = %q, want %q", resp["error"], "METHOD_NOT_ALLOWED")
	}
	if resp["message"] != "Methode nicht erlaubt" {
		t.Errorf("message = %q, want %q", resp["message"], "Methode nicht erlaubt")
	}
}

func TestGraphQLTransportErrorOmitsUnusedDetailsAndUsesTwoSpaceIndent(t *testing.T) {
	handler := UIHandlerWithRenderer(&config.ServerConfig{}, testGraphQLDependencies(), func(http.ResponseWriter, *http.Request, string, string) {})
	request := httptest.NewRequest(http.MethodPost, "/server/docs/graphql", nil)
	response := httptest.NewRecorder()
	handler(response, request)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode transport error: %v", err)
	}
	if _, exists := payload["details"]; exists {
		t.Fatal("unused details must be omitted")
	}
	if !strings.Contains(response.Body.String(), "\n  \"error\"") {
		t.Fatal("transport error JSON is not indented with two spaces")
	}
}

func TestHandlerInvalidJSON(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	req := httptest.NewRequest(http.MethodPost, "/graphql?lang=de", strings.NewReader("invalid json"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal body: %v", err)
	}
	if ok, _ := resp["ok"].(bool); ok {
		t.Errorf("ok = %v, want false", resp["ok"])
	}
	if resp["error"] != "BAD_REQUEST" {
		t.Errorf("error = %q, want %q", resp["error"], "BAD_REQUEST")
	}
	if resp["message"] != "Ungültige Anfrage" {
		t.Errorf("message = %q, want %q", resp["message"], "Ungültige Anfrage")
	}
}

func TestGraphQLQueryComplexityLimits(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := Handler(&config.ServerConfig{}, testGraphQLDependencies())
	t.Run("excessive field count", func(t *testing.T) {
		var query strings.Builder
		query.WriteString("query { ")
		for index := 0; index <= maxGraphQLQueryFields; index++ {
			fmt.Fprintf(&query, "field%d: health { status } ", index)
		}
		query.WriteString("}")
		recorder := httptest.NewRecorder()
		body := fmt.Sprintf(`{"query":%s}`, strconv.Quote(query.String()))
		handler(recorder, httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(body)))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
		}
	})
	t.Run("excessive nesting", func(t *testing.T) {
		query := "query { " + strings.Repeat("unknown { ", maxGraphQLQueryDepth) + "health" + strings.Repeat(" }", maxGraphQLQueryDepth) + " }"
		recorder := httptest.NewRecorder()
		handler(recorder, httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":`+strconv.Quote(query)+`}`)))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
		}
	})
	t.Run("oversized request", func(t *testing.T) {
		body := `{"query":"` + strings.Repeat("x", maxGraphQLRequestBytes) + `"}`
		recorder := httptest.NewRecorder()
		handler(recorder, httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(body)))
		if recorder.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusRequestEntityTooLarge)
		}
		var response map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response["error"] != "CONTENT_TOO_LARGE" {
			t.Fatalf("error = %v, want CONTENT_TOO_LARGE", response["error"])
		}
	})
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
			name: "forwarded both",
			host: "example.com:8080",
			headers: map[string]string{
				"X-Forwarded-Proto": "https",
				"X-Forwarded-Host":  "example.com",
			},
			wantProto: "https",
			wantHost:  "example.com",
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

// Tests for theme functions

func TestGetTheme(t *testing.T) {
	// Test default theme
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	theme := getTheme(req)

	if theme != "dark" && theme != "light" {
		t.Errorf("getTheme() = %q, want dark or light", theme)
	}

	// Test with cookie
	reqWithCookie := httptest.NewRequest(http.MethodGet, "/", nil)
	reqWithCookie.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	themeFromCookie := getTheme(reqWithCookie)

	if themeFromCookie != "light" {
		t.Errorf("getTheme() with cookie = %q, want light", themeFromCookie)
	}
}

func TestGetGraphiQLThemeCSS(t *testing.T) {
	// Test dark theme
	darkCSS := getGraphiQLThemeCSS("dark")
	if darkCSS == "" {
		t.Error("getGraphiQLThemeCSS('dark') returned empty")
	}
	for _, required := range []string{"block-size: auto", "min-block-size: 100dvh", "min-inline-size: 0", "max-inline-size: 100%"} {
		if !strings.Contains(darkCSS, required) {
			t.Errorf("GraphiQL theme is missing responsive layout rule %q", required)
		}
	}
	if strings.Contains(darkCSS, "100vh") {
		t.Error("GraphiQL theme uses a static viewport height")
	}

	// Test light theme
	lightCSS := getGraphiQLThemeCSS("light")
	if lightCSS == "" {
		t.Error("getGraphiQLThemeCSS('light') returned empty")
	}

	// Dark and light should be different
	if darkCSS == lightCSS {
		t.Error("Dark and light themes should be different")
	}
}

// Tests for search query via GraphQL

func TestGraphQLSearchQuery(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	query := map[string]interface{}{
		"query": `{
			search(q: "test query") {
				query
				searchTimeMs
			}
		}`,
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	// Check data is present
	data, ok := response["data"].(map[string]interface{})
	if !ok {
		t.Fatal("Response should contain 'data' map")
	}

	search, ok := data["search"].(map[string]interface{})
	if !ok {
		t.Fatal("Data should contain 'search' map")
	}

	if search["query"] != "test query" {
		t.Errorf("search.query = %v, want 'test query'", search["query"])
	}
}

func TestGraphQLSearchRewritesImageThumbnails(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	dependencies := testGraphQLDependencies()
	dependencies.ThumbnailRewriter = func(string) string { return "/image-proxy?url=signed" }
	dependencies.API.SetThumbnailRewriter(dependencies.ThumbnailRewriter)
	handler := Handler(&config.ServerConfig{}, dependencies)
	body, err := json.Marshal(map[string]interface{}{"query": `{ search(q: "test", category: "images") { results { thumbnail imageUrl imageWidth imageHeight imageFormat fileSize } } }`})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GraphQL status = %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			Search struct {
				Results []struct {
					Thumbnail   string `json:"thumbnail"`
					ImageURL    string `json:"imageUrl"`
					ImageWidth  int    `json:"imageWidth"`
					ImageHeight int    `json:"imageHeight"`
					ImageFormat string `json:"imageFormat"`
					FileSize    int    `json:"fileSize"`
				} `json:"results"`
			} `json:"search"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode GraphQL response: %v", err)
	}
	if len(payload.Data.Search.Results) != 1 || payload.Data.Search.Results[0].Thumbnail != "/image-proxy?url=signed" || payload.Data.Search.Results[0].ImageURL != "/image-proxy?url=signed" || payload.Data.Search.Results[0].ImageWidth != 800 || payload.Data.Search.Results[0].ImageHeight != 600 || payload.Data.Search.Results[0].ImageFormat != "jpg" || payload.Data.Search.Results[0].FileSize != 4096 {
		t.Fatalf("GraphQL thumbnail = %#v, want rewritten same-origin URL", payload.Data.Search.Results)
	}
}

// Tests for GraphQL autocomplete query via handler

func TestGraphQLAutocompleteQuery(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	query := map[string]interface{}{
		"query": `{
			autocomplete(q: "test")
		}`,
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	// Check data is present
	data, ok := response["data"].(map[string]interface{})
	if !ok {
		t.Fatal("Response should contain 'data' map")
	}

	// Autocomplete returns provider-backed suggestions
	autocomplete, ok := data["autocomplete"].([]interface{})
	if !ok {
		t.Fatal("Data should contain 'autocomplete' array")
	}

	if len(autocomplete) != 1 || autocomplete[0] != "test fixture" {
		t.Errorf("autocomplete = %v, want the provider fixture", autocomplete)
	}
}

// Tests for GraphQL query with variables and operationName

func TestGraphQLQueryWithVariablesAndOperationName(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	query := map[string]interface{}{
		"query": `query SearchQuery($q: String!) {
			search(q: $q) {
				query
				searchTimeMs
			}
		}`,
		"variables": map[string]interface{}{
			"q": "variable test",
		},
		"operationName": "SearchQuery",
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	data, ok := response["data"].(map[string]interface{})
	if !ok {
		t.Fatal("Response should contain 'data' map")
	}

	search, ok := data["search"].(map[string]interface{})
	if !ok {
		t.Fatal("Data should contain 'search' map")
	}

	if search["query"] != "variable test" {
		t.Errorf("search.query = %v, want 'variable test'", search["query"])
	}
}

// Tests for buildBaseURL with TLS

func TestBuildBaseURLWithTLS(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "example.com:8443"
	// Simulate TLS connection
	req.TLS = &tls.ConnectionState{}

	url := buildBaseURL(req)

	if !strings.HasPrefix(url, "https://") {
		t.Errorf("buildBaseURL() with TLS = %q, want https:// prefix", url)
	}
	if !strings.Contains(url, "example.com:8443") {
		t.Errorf("buildBaseURL() = %q, want host example.com:8443", url)
	}
}

func TestBuildBaseURLWithTLSAndForwardedProto(t *testing.T) {
	// When X-Forwarded-Proto is set, it should override TLS detection
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	// Loopback is always a trusted proxy — X-Forwarded-Proto is honored.
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "example.com:8443"
	req.TLS = &tls.ConnectionState{}
	// Override to http
	req.Header.Set("X-Forwarded-Proto", "http")

	url := buildBaseURL(req)

	// X-Forwarded-Proto should override TLS detection
	if !strings.HasPrefix(url, "http://") {
		t.Errorf("buildBaseURL() with X-Forwarded-Proto override = %q, want http:// prefix", url)
	}
}

// Additional tests for getTheme

func TestGetThemeWithDarkCookie(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "theme", Value: "dark"})

	theme := getTheme(req)
	if theme != "dark" {
		t.Errorf("getTheme() with dark cookie = %q, want dark", theme)
	}
}

func TestGetThemeWithAutoCookie(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "theme", Value: "auto"})

	theme := getTheme(req)
	if theme != "auto" {
		t.Errorf("getTheme() with auto cookie = %q, want auto", theme)
	}
}

func TestGetThemeWithInvalidCookie(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "theme", Value: "invalid"})

	theme := getTheme(req)
	if theme != "dark" {
		t.Errorf("getTheme() with invalid cookie = %q, want dark (default)", theme)
	}
}

func TestGetThemeDefault(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)

	theme := getTheme(req)
	if theme != "dark" {
		t.Errorf("getTheme() without cookie = %q, want dark (default)", theme)
	}
}

// Additional tests for getGraphiQLThemeCSS

func TestGetGraphiQLThemeCSSDefault(t *testing.T) {
	css := getGraphiQLThemeCSS("auto")
	if !strings.Contains(css, "@media (prefers-color-scheme: light)") || !strings.Contains(css, "--palette-background: #282a36") || !strings.Contains(css, "--palette-background: #ffffff") {
		t.Error("getGraphiQLThemeCSS('auto') should include dark defaults and light system overrides")
	}
}

func TestGetGraphiQLThemeCSSEmptyString(t *testing.T) {
	// Test with empty string - should return dark
	css := getGraphiQLThemeCSS("")
	if !strings.Contains(css, "--palette-background: #282a36") || !strings.Contains(css, "var(--palette-foreground)") {
		t.Error("getGraphiQLThemeCSS('') should return dark theme by default")
	}
}

// Tests for GraphiQL serving with different themes

func TestServeGraphiQLWithLightTheme(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	req := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	req.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	body := rec.Body.String()
	if !strings.Contains(body, `href="/static/css/graphql-theme.css?v=`) {
		t.Error("Light theme should load the self-hosted theme stylesheet")
	}
}

func TestServeGraphiQLWithDarkTheme(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	req := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	req.AddCookie(&http.Cookie{Name: "theme", Value: "dark"})
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	body := rec.Body.String()
	if !strings.Contains(body, `href="/static/css/graphql-theme.css?v=`) {
		t.Error("Dark theme should load the self-hosted theme stylesheet")
	}
}

// Test GraphQL health query with all fields

func TestGraphQLHealthQueryAllFields(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	cfg.Server.Mode = "production"
	dependencies := testGraphQLDependencies()
	dependencies.API = newGraphQLTestAPI(cfg, dependencies)
	handler := Handler(cfg, dependencies)

	query := map[string]interface{}{
		"query": `{
			health {
				project { name tagline description }
				status pendingRestart restartReason
				version goVersion
				build { commit date }
				uptime mode dbType dbLocality timestamp
				features { geoip cache { fallback } tor { enabled running state status hostname } i2p { enabled running state status hostname provider } }
				checks { name status message }
				stats { name value }
			}
		}`,
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	data, ok := response["data"].(map[string]interface{})
	if !ok {
		t.Fatal("Response should contain 'data' map")
	}

	health, ok := data["health"].(map[string]interface{})
	if !ok {
		t.Fatal("Data should contain 'health' map")
	}

	if health["status"] != "healthy" {
		t.Errorf("health.status = %v, want healthy fixture response", health["status"])
	}
	if health["mode"] != "production" {
		t.Errorf("health.mode = %v, want production", health["mode"])
	}
	if health["dbType"] != "unknown" || health["dbLocality"] != "unknown" {
		t.Errorf("health database identity = (%v, %v), want (unknown, unknown)", health["dbType"], health["dbLocality"])
	}
	if health["uptime"] == "" {
		t.Error("health.uptime is empty")
	}
	if health["version"] != config.Version {
		t.Errorf("health.version = %v, want %s", health["version"], config.Version)
	}
	for _, field := range []string{"project", "build", "features"} {
		if _, ok := health[field].(map[string]interface{}); !ok {
			t.Errorf("health.%s = %T, want nested object; response=%v", field, health[field], response)
		}
	}
	for _, field := range []string{"checks", "stats"} {
		if _, ok := health[field].([]interface{}); !ok {
			t.Errorf("health.%s = %T, want dynamic entry list; response=%v", field, health[field], response)
		}
	}
	features := health["features"].(map[string]interface{})
	cacheFeature, ok := features["cache"].(map[string]interface{})
	if !ok {
		t.Fatalf("health.features.cache = %T, want object; response=%v", features["cache"], response)
	}
	if _, ok := cacheFeature["fallback"].(bool); !ok {
		t.Fatalf("health.features.cache.fallback = %T, want boolean; response=%v", cacheFeature["fallback"], response)
	}
	for _, feature := range []string{"tor", "i2p"} {
		featureInfo, ok := features[feature].(map[string]interface{})
		if !ok {
			t.Fatalf("health.features.%s = %T, want object; response=%v", feature, features[feature], response)
		}
		if _, ok := featureInfo["state"].(string); !ok {
			t.Fatalf("health.features.%s.state = %T, want string; response=%v", feature, featureInfo["state"], response)
		}
	}
}

func TestGraphQLPreferenceImportMutationIsDisabled(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := Handler(&config.ServerConfig{}, testGraphQLDependencies())
	request := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"mutation { importPreferences(theme: \"light\", lang: \"fr\") }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"errors"`) {
		t.Fatalf("mutation response = %d %s, want GraphQL validation error", response.Code, response.Body.String())
	}
	if len(response.Header().Values("Set-Cookie")) != 0 {
		t.Fatalf("disabled mutation set cookies: %v", response.Header().Values("Set-Cookie"))
	}
}

func TestGraphQLInformationalRoutesAndBinaryDescriptor(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.ServerConfig{}
	cfg.Server.Title = "Search"
	cfg.Server.Pages.Contact.Enabled = true
	cfg.Server.Contact.General.Email = "contact@example.test"
	dependencies := testGraphQLDependencies()
	dependencies.API = newGraphQLTestAPI(cfg, dependencies)
	handler := Handler(cfg, dependencies)
	query := map[string]interface{}{"query": `{ about: aboutPage { title } dpo: dpoContact { email } security: security { contacts { type value } } securityPolicy: securityPolicy { policy } securityThanks: securityThanks { credit } preferenceTools { localTools { key value } } }`}
	body, _ := json.Marshal(query)
	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Prefix", "/search")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var response struct {
		Data   map[string]interface{} `json:"data"`
		Errors []interface{}          `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Errors) != 0 {
		t.Fatalf("GraphQL errors: %v", response.Errors)
	}
	page, ok := response.Data["about"].(map[string]interface{})
	if !ok || page["title"] == "" {
		t.Errorf("aboutPage = %v, want REST about-page data", response.Data["about"])
	}
	if dpo, ok := response.Data["dpo"].(map[string]interface{}); !ok || dpo["email"] != "contact@example.test" {
		t.Errorf("DPO page = %v, want public contact fallback", response.Data["dpo"])
	}
	tools, toolsOK := response.Data["preferenceTools"].(map[string]interface{})
	localTools, localToolsOK := tools["localTools"].([]interface{})
	if !toolsOK || !localToolsOK || len(localTools) == 0 {
		t.Errorf("preferenceTools = %v, want the REST tools descriptor", response.Data["preferenceTools"])
	}
	security, ok := response.Data["security"].(map[string]interface{})
	contacts, contactsOK := security["contacts"].([]interface{})
	if !ok || !contactsOK || len(contacts) == 0 {
		t.Errorf("security = %v, want REST security contacts", response.Data["security"])
	}
	if policy, ok := response.Data["securityPolicy"].(map[string]interface{}); !ok || policy["policy"] != "public" {
		t.Errorf("security policy = %v, want REST policy data", response.Data["securityPolicy"])
	}
	if thanks, ok := response.Data["securityThanks"].([]interface{}); !ok || len(thanks) == 0 {
		t.Errorf("security thanks = %v, want REST acknowledgements", response.Data["securityThanks"])
	}
}

// Test search query with all optional arguments

func TestGraphQLSearchQueryWithAllArgs(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	query := map[string]interface{}{
		"query": `{
			search(q: "test", category: "images", page: 2, lang: "en") {
				query
				results {
					title
					url
					description
					engine
					score
					imageUrl
					thumbnail
					date
				}
				searchTimeMs
				enginesUsed
			}
		}`,
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	// Should not have errors
	if errors, ok := response["errors"]; ok {
		t.Errorf("Unexpected errors: %v", errors)
	}

	data, ok := response["data"].(map[string]interface{})
	if !ok {
		t.Fatal("Response should contain 'data' map")
	}

	search, ok := data["search"].(map[string]interface{})
	if !ok {
		t.Fatal("Data should contain 'search' map")
	}

	if search["query"] != "test" {
		t.Errorf("search.query = %v, want 'test'", search["query"])
	}
}

// Test DELETE method (another method not allowed case)

func TestHandlerDELETEMethodNotAllowed(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	req := httptest.NewRequest(http.MethodDelete, "/graphql", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

// Test PATCH method not allowed

func TestHandlerPATCHMethodNotAllowed(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	req := httptest.NewRequest(http.MethodPatch, "/graphql", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

// Test GraphQL introspection query

func TestGraphQLIntrospectionQuery(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	// Basic introspection query
	query := map[string]interface{}{
		"query": `{
			__schema {
				queryType {
					name
				}
			}
		}`,
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	data, ok := response["data"].(map[string]interface{})
	if !ok {
		t.Fatal("Response should contain 'data' map")
	}

	schema, ok := data["__schema"].(map[string]interface{})
	if !ok {
		t.Fatal("Data should contain '__schema' map")
	}

	queryType, ok := schema["queryType"].(map[string]interface{})
	if !ok {
		t.Fatal("Schema should contain 'queryType' map")
	}

	if queryType["name"] != "Query" {
		t.Errorf("queryType.name = %v, want Query", queryType["name"])
	}
}

// Test resolvers with additional edge cases

func TestResolveSearchResultFields(t *testing.T) {
	params := testResolverParams(map[string]interface{}{"q": "edge case test"})

	result, err := resolveSearch(params)
	if err != nil {
		t.Fatalf("resolveSearch() error = %v", err)
	}

	resultMap, ok := result.(map[string]interface{})
	if !ok {
		t.Fatalf("resolveSearch() result type = %T, want map", result)
	}

	// Check all fields are present
	if resultMap["query"] != "edge case test" {
		t.Errorf("query = %v, want 'edge case test'", resultMap["query"])
	}
	if resultMap["totalResults"] != 1 {
		t.Errorf("totalResults = %v, want one fixture result", resultMap["totalResults"])
	}
	if resultMap["searchTime"].(float64) <= 0 {
		t.Errorf("searchTime = %v, want a measured duration", resultMap["searchTime"])
	}

	results, ok := resultMap["results"].([]map[string]interface{})
	if !ok {
		t.Fatalf("results type = %T, want []map[string]interface{}", resultMap["results"])
	}
	if len(results) != 1 || results[0]["title"] != "Fixture result" {
		t.Errorf("results = %#v, want the fixture result", results)
	}
	if results[0]["duration"] != 634 || results[0]["viewCount"] != float64(1000) || results[0]["author"] != "Fixture Channel" || results[0]["embedUrl"] != "https://www.youtube-nocookie.com/embed/fixture" {
		t.Errorf("video result fields = %#v", results[0])
	}

	engines, ok := resultMap["engines"].([]string)
	if !ok {
		t.Fatalf("engines type = %T, want []string", resultMap["engines"])
	}
	if len(engines) != 1 || engines[0] != "fixture" {
		t.Errorf("engines = %v, want [fixture]", engines)
	}
}

// Test empty query body

func TestHandlerEmptyQuery(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	query := map[string]interface{}{
		"query": "",
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	// GraphQL should still return 200 OK even for empty query (but with errors in response)
	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}
}

// Test GraphQL syntax error in query

func TestHandlerGraphQLSyntaxError(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	query := map[string]interface{}{
		"query": `{ invalid syntax here {{`,
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	// GraphQL returns 200 OK even for syntax errors (errors are in the response body)
	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	// Should have errors
	if _, hasErrors := response["errors"]; !hasErrors {
		t.Error("Response should contain 'errors' field for syntax error")
	}
}

// Table-driven tests for getTheme

func TestGetThemeTableDriven(t *testing.T) {
	tests := []struct {
		name      string
		cookie    *http.Cookie
		wantTheme string
	}{
		{
			name:      "no cookie - defaults to dark",
			cookie:    nil,
			wantTheme: "dark",
		},
		{
			name:      "light theme cookie",
			cookie:    &http.Cookie{Name: "theme", Value: "light"},
			wantTheme: "light",
		},
		{
			name:      "dark theme cookie",
			cookie:    &http.Cookie{Name: "theme", Value: "dark"},
			wantTheme: "dark",
		},
		{
			name:      "auto theme cookie",
			cookie:    &http.Cookie{Name: "theme", Value: "auto"},
			wantTheme: "auto",
		},
		{
			name:      "invalid theme cookie - defaults to dark",
			cookie:    &http.Cookie{Name: "theme", Value: "blue"},
			wantTheme: "dark",
		},
		{
			name:      "empty theme cookie - defaults to dark",
			cookie:    &http.Cookie{Name: "theme", Value: ""},
			wantTheme: "dark",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.cookie != nil {
				req.AddCookie(tt.cookie)
			}

			theme := getTheme(req)
			if theme != tt.wantTheme {
				t.Errorf("getTheme() = %q, want %q", theme, tt.wantTheme)
			}
		})
	}
}

// Table-driven tests for getGraphiQLThemeCSS

func TestGetGraphiQLThemeCSSTableDriven(t *testing.T) {
	tests := []struct {
		name      string
		theme     string
		wantCSS   string
		wantDark  bool
		wantLight bool
	}{
		{
			name:     "dark theme",
			theme:    "dark",
			wantDark: true,
		},
		{
			name:      "light theme",
			theme:     "light",
			wantLight: true,
		},
		{
			name:     "auto theme - defaults to dark",
			theme:    "auto",
			wantDark: true,
		},
		{
			name:     "empty string - defaults to dark",
			theme:    "",
			wantDark: true,
		},
		{
			name:     "unknown value - defaults to dark",
			theme:    "unknown",
			wantDark: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			css := getGraphiQLThemeCSS(tt.theme)

			if tt.wantDark && !strings.Contains(css, "--palette-background: #282a36") {
				t.Error("Expected dark theme CSS")
			}
			if tt.wantLight && !strings.Contains(css, "--palette-background: #ffffff") {
				t.Error("Expected light theme CSS")
			}
		})
	}
}

// Test resolveHealth returns correct version from config

func TestResolveHealthVersion(t *testing.T) {
	params := gql.ResolveParams{}

	result, err := resolveHealth(params)
	if err != nil {
		t.Fatalf("resolveHealth() error = %v", err)
	}

	resultMap, ok := result.(map[string]interface{})
	if !ok {
		t.Fatalf("resolveHealth() result type = %T, want map", result)
	}

	// Version should match config.Version
	if resultMap["version"] != config.Version {
		t.Errorf("version = %v, want %s", resultMap["version"], config.Version)
	}

	// All expected fields should be present
	expectedFields := []string{"status", "version", "uptime", "mode"}
	for _, field := range expectedFields {
		if _, ok := resultMap[field]; !ok {
			t.Errorf("Missing expected field: %s", field)
		}
	}
}

// Test schema has all expected query fields

func TestSchemaQueryFields(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	queryType := Schema.QueryType()
	if queryType == nil {
		t.Fatal("Schema.QueryType() should not be nil")
	}

	// Check expected query fields exist
	expectedFields := []string{"search", "autocomplete", "health"}
	for _, fieldName := range expectedFields {
		field := queryType.Fields()[fieldName]
		if field == nil {
			t.Errorf("Schema missing expected query field: %s", fieldName)
		}
	}
}

// Test Handler returns same handler for subsequent calls (schema already initialized)

func TestHandlerReusesSchema(t *testing.T) {
	// Initialize schema first
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}

	// Get handler twice
	handler1 := Handler(cfg, testGraphQLDependencies())
	handler2 := Handler(cfg, testGraphQLDependencies())

	// Both should work correctly (schema should be initialized once)
	for i, handler := range []http.HandlerFunc{handler1, handler2} {
		req := httptest.NewRequest(http.MethodGet, "/graphql", nil)
		rec := httptest.NewRecorder()

		handler(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Handler %d: Status = %d, want %d", i+1, rec.Code, http.StatusOK)
		}
	}
}

// Test GraphQL query with nil variables

func TestGraphQLQueryWithNilVariables(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	query := map[string]interface{}{
		"query":     `{ health { status } }`,
		"variables": nil,
	}
	body, _ := json.Marshal(query)

	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if _, hasData := response["data"]; !hasData {
		t.Error("Response should contain 'data' field")
	}
}

// Test multiple GraphQL queries in sequence

func TestMultipleGraphQLQueries(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	queries := []string{
		`{ health { status } }`,
		`{ autocomplete(q: "test") }`,
		`{ search(q: "query") { query } }`,
	}

	for i, q := range queries {
		query := map[string]interface{}{
			"query": q,
		}
		body, _ := json.Marshal(query)

		req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Query %d: Status = %d, want %d", i+1, rec.Code, http.StatusOK)
		}

		var response map[string]interface{}
		if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
			t.Fatalf("Query %d: Failed to decode response: %v", i+1, err)
		}

		if _, hasData := response["data"]; !hasData {
			t.Errorf("Query %d: Response should contain 'data' field", i+1)
		}
	}
}

// Test GraphiQL HTML structure

func TestGraphiQLHTMLStructure(t *testing.T) {
	// Initialize schema
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.ServerConfig{}
	handler := Handler(cfg, testGraphQLDependencies())

	req := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	body := rec.Body.String()

	// Check essential HTML elements. Per frontend rules, GraphiQL is a
	// self-contained server-rendered vanilla-JS explorer — no CDN frameworks.
	requiredElements := []string{
		"<!DOCTYPE html>",
		"<html",
		"<head>",
		"<title>Scourli GraphQL API</title>",
		`href="/static/css/common.css"`,
		`href="/static/css/components.css"`,
		`href="/static/css/graphql-theme.css?v=`,
		"<body>",
		`<textarea id="query"`,
		`<form id="query-form" method="post" action="/api/v1/server/graphql">`,
		`name="query"`,
		`<pre id="response">`,
		`<summary>GraphQL schema</summary>`,
		`id="graphiql"`,
		`src="/static/vendor/graphiql/graphiql.js"`,
		`type="module" src="/static/js/app.js"`,
		"Run</button>",
		"</html>",
	}

	for _, element := range requiredElements {
		if !strings.Contains(body, element) {
			t.Errorf("GraphiQL HTML should contain %q", element)
		}
	}
	if !strings.Contains(body, "type Query {") {
		t.Error("GraphiQL HTML should include the generated GraphQL schema")
	}
	if !strings.HasSuffix(body, "</html>\n") {
		t.Error("GraphiQL HTML must end with exactly one newline")
	}
}

func TestServeGraphiQLLanguageAttributes(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/graphql?lang=de", nil)
	rec := httptest.NewRecorder()

	serveGraphiQL(rec, req, "Run a query to see results.")

	body := rec.Body.String()
	if !strings.Contains(body, `<html lang="de" dir="ltr"`) {
		t.Fatalf("GraphiQL should use request locale, got body: %s", body)
	}
	if !strings.Contains(body, "GraphiQL-API-Explorer") {
		t.Fatalf("GraphiQL should translate its heading, got body: %s", body)
	}
}

// Test buildBaseURL constructs correct URL format

func TestBuildBaseURLFormat(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	req := httptest.NewRequest(http.MethodGet, "/some/path", nil)
	req.Host = "example.com:8080"

	url := buildBaseURL(req)

	// Should be a valid URL format
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		t.Errorf("buildBaseURL() = %q, should start with http:// or https://", url)
	}

	// Should contain the host
	if !strings.Contains(url, "example.com:8080") {
		t.Errorf("buildBaseURL() = %q, should contain host example.com:8080", url)
	}

	// Should NOT contain the path
	if strings.Contains(url, "/some/path") {
		t.Errorf("buildBaseURL() = %q, should not contain request path", url)
	}
}

func TestGraphQLPublicCatalogsUseRESTSources(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := Handler(config.DefaultServerConfig(), testGraphQLDependencies())
	requestBody := `{"query":"{ categories { id } engines { id enabled } bangs(search: \"google\") { bangs { shortcut name } } }"}`
	req := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(requestBody))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("GraphQL status = %d, want 200", response.Code)
	}
	var payload struct {
		Data struct {
			Categories []struct {
				ID string `json:"id"`
			} `json:"categories"`
			Engines []struct {
				ID      string `json:"id"`
				Enabled bool   `json:"enabled"`
			} `json:"engines"`
			Bangs struct {
				Bangs []struct {
					Shortcut string `json:"shortcut"`
					Name     string `json:"name"`
				} `json:"bangs"`
			} `json:"bangs"`
		} `json:"data"`
		Errors []interface{} `json:"errors"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Errors) != 0 {
		t.Fatalf("GraphQL returned errors: %v", payload.Errors)
	}
	if len(payload.Data.Categories) != len(api.AvailableCategories()) {
		t.Errorf("categories = %d, want REST catalog size %d", len(payload.Data.Categories), len(api.AvailableCategories()))
	}
	fixtureEngineFound := false
	for _, item := range payload.Data.Engines {
		fixtureEngineFound = fixtureEngineFound || item.ID == "fixture" && item.Enabled
	}
	if !fixtureEngineFound {
		t.Errorf("engines = %#v, want the enabled fixture engine", payload.Data.Engines)
	}
	if len(payload.Data.Bangs.Bangs) == 0 {
		t.Error("bangs(search: google) returned no matches")
	}
}

func TestGraphQLRelatedSearchesUsesSharedProvider(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := Handler(config.DefaultServerConfig(), testGraphQLDependencies())
	requestBody := `{"query":"{ relatedSearches(q: \"rust\", limit: 1) { query suggestions count } }"}`
	req := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(requestBody))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, req)
	var payload struct {
		Data struct {
			Related struct {
				Query       string   `json:"query"`
				Suggestions []string `json:"suggestions"`
				Count       int      `json:"count"`
			} `json:"relatedSearches"`
		} `json:"data"`
		Errors []interface{} `json:"errors"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Errors) != 0 {
		t.Fatalf("GraphQL errors: %v", payload.Errors)
	}
	if payload.Data.Related.Query != "rust" || len(payload.Data.Related.Suggestions) != 1 || payload.Data.Related.Suggestions[0] != "rust guide" {
		t.Fatalf("relatedSearches = %v, want one REST-backed suggestion", payload.Data.Related)
	}
}

func TestGraphQLWidgetsExposeRESTCatalogAndData(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := Handler(config.DefaultServerConfig(), testGraphQLDependencies())
	requestBody := `{"query":"{ widgets(category: \"data\") { enabled widgets { type category } defaults } }"}`
	req := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(requestBody))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, req)
	var payload struct {
		Data struct {
			Widgets struct {
				Enabled bool `json:"enabled"`
				Widgets []struct {
					Type     string `json:"type"`
					Category string `json:"category"`
				} `json:"widgets"`
				Defaults []string `json:"defaults"`
			} `json:"widgets"`
		} `json:"data"`
		Errors []interface{} `json:"errors"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Errors) != 0 {
		t.Fatalf("GraphQL errors: %v", payload.Errors)
	}
	if !payload.Data.Widgets.Enabled || len(payload.Data.Widgets.Defaults) == 0 {
		t.Fatalf("widget catalog = %#v, expected enabled catalog with default widgets", payload.Data.Widgets)
	}
}

func TestGraphQLUnlistedServerInfoFieldIsUnavailable(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := Handler(config.DefaultServerConfig(), testGraphQLDependencies())
	req := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(`{"query":"{ serverInfo }"}`))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, req)
	var payload struct {
		Errors []interface{} `json:"errors"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Errors) == 0 {
		t.Fatal("unlisted serverInfo field is still exposed")
	}
}

func TestGraphQLUnlistedGeoIPLookupFieldIsUnavailable(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := Handler(config.DefaultServerConfig(), testGraphQLDependencies())
	req := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(`{"query":"{ geoIPLookup(ip: \"8.8.8.8\") }"}`))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, req)
	var payload struct {
		Errors []interface{} `json:"errors"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Errors) == 0 {
		t.Fatal("unlisted geoIPLookup field is still exposed")
	}
}

func TestGraphQLGeoIPLookupDefaultsToCallerIP(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := Handler(config.DefaultServerConfig(), testGraphQLDependencies())
	req := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(`{"query":"{ geoIPLookup }"}`))
	req.RemoteAddr = "203.0.113.9:4242"
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, req)
	var payload struct {
		Errors []interface{} `json:"errors"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Errors) == 0 {
		t.Fatal("unlisted geoIPLookup field is still exposed")
	}
}

func TestGraphQLOperatorFieldsAreNotExposed(t *testing.T) {
	cfg := &config.ServerConfig{Server: config.ServerSettings{Token: "fixture-operator-token"}}
	dependencies := testGraphQLDependencies()
	handler := Handler(cfg, dependencies)
	query := `{"query":"{ serverStatus serverConfig }"}`

	unauthorized := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(query))
	unauthorized.Header.Set("Content-Type", "application/json")
	unauthorizedResponse := httptest.NewRecorder()
	handler(unauthorizedResponse, unauthorized)
	var rejected struct {
		Errors []interface{} `json:"errors"`
	}
	if err := json.NewDecoder(unauthorizedResponse.Body).Decode(&rejected); err != nil {
		t.Fatal(err)
	}
	if len(rejected.Errors) != 2 {
		t.Fatalf("operator fields errors = %v, want both fields rejected by the schema", rejected.Errors)
	}
}

func TestGraphQLOwnerTokenFieldsRequirePrimaryAuthorization(t *testing.T) {
	cfg := config.DefaultServerConfig()
	dependencies := testGraphQLDependencies()
	dependencies.API = api.NewHandler(cfg, engine.NewRegistry(), nil)
	handler := Handler(cfg, dependencies)
	for _, body := range []string{`{"query":"{ ownerTokens }"}`, `{"query":"mutation { revealPrimaryToken }"}`} {
		request := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler(response, request)
		var result struct {
			Errors []interface{} `json:"errors"`
		}
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		if len(result.Errors) != 1 {
			t.Fatalf("owner token field errors = %v, want field rejected by the public GraphQL schema", result.Errors)
		}
	}
}

func TestGraphQLAlertInventoryIsNotExposed(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.ServerConfig{Server: config.ServerSettings{Token: "fixture-operator-token"}}
	apiHandler := api.NewHandler(cfg, engine.NewRegistry(), nil)
	dependencies := testGraphQLDependencies()
	dependencies.API = apiHandler
	handler := Handler(cfg, dependencies)
	query := `{"query":"{ alerts }"}`
	request := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(query))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer fixture-operator-token")
	response := httptest.NewRecorder()
	handler(response, request)
	var payload struct {
		Errors []interface{} `json:"errors"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Errors) != 1 {
		t.Fatalf("alerts field errors = %v, want field rejected by the public GraphQL schema", payload.Errors)
	}
}

func TestGraphQLDoesNotExposeSchedulerOperatorFields(t *testing.T) {
	cfg := &config.ServerConfig{Server: config.ServerSettings{Token: "fixture-operator-token"}}
	dependencies := testGraphQLDependencies()
	dependencies.API = api.NewHandler(cfg, engine.NewRegistry(), nil)
	handler := Handler(cfg, dependencies)
	req := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(`{"query":"{ schedulerTasks }"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler(rec, req)
	var payload struct {
		Errors []map[string]interface{} `json:"errors"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Errors) != 1 {
		t.Fatalf("scheduler field errors = %v, want unknown field rejection", payload.Errors)
	}
	if message, _ := payload.Errors[0]["message"].(string); !strings.Contains(message, "Cannot query field") {
		t.Fatalf("scheduler field error = %q, want schema rejection", message)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(`{"query":"{ geoIPPresets }"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler(rec, req)
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Errors) != 1 {
		t.Fatalf("GeoIP presets remained queryable through GraphQL: %v", payload.Errors)
	}
	message, _ := payload.Errors[0]["message"].(string)
	if !strings.Contains(message, "geoIPPresets") {
		t.Fatalf("GeoIP presets remained queryable through GraphQL: %v", payload.Errors)
	}
}

func TestGraphQLRESTBridgeMutationIsDisabled(t *testing.T) {
	cfg := config.DefaultServerConfig()
	handler := Handler(cfg, testGraphQLDependencies())
	request := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(`{"query":"mutation { apiRequest(method: \"GET\", path: \"/api/v1/categories\") }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler(response, request)
	if !strings.Contains(response.Body.String(), `"errors"`) {
		t.Fatalf("GraphQL response = %s, want mutation validation error", response.Body.String())
	}
}

func TestGraphQLExcludesPersonalizedPreferences(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	handler := Handler(config.DefaultServerConfig(), testGraphQLDependencies())
	for _, query := range []string{`{"query":"{ preferences { theme lang } }"}`, `{"query":"{ preferencesExport { prefs { theme } } }"}`, `{"query":"mutation { savePreferences }"}`} {
		req := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(query))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler(response, req)
		var payload struct {
			Data   map[string]interface{} `json:"data"`
			Errors []interface{}          `json:"errors"`
		}
		if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Errors) == 0 {
			t.Fatalf("excluded operation %s was accepted", query)
		}
	}
}
