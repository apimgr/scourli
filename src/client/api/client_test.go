package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	searchapi "github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/version"
)

func TestAPIDiagnosticUsesCatalogAndPreservesCause(t *testing.T) {
	t.Setenv("LANG", "en")
	cause := errors.New("malformed JSON detail")
	err := apiDiagnostic("client.api.invalid_response", cause)
	if got, want := err.Error(), i18n.T("en", "client.api.invalid_response"); got != want {
		t.Fatalf("apiDiagnostic() = %q, want catalog message %q", got, want)
	}
	if !errors.Is(err, cause) {
		t.Fatal("apiDiagnostic() does not preserve its underlying cause")
	}
}

// Tests for NewClient

func TestNewClient(t *testing.T) {
	client := NewClient("https://api.example.com", "test-token", 30)

	if client == nil {
		t.Fatal("NewClient() returned nil")
	}
	if client.BaseURL != "https://api.example.com" {
		t.Errorf("BaseURL = %q, want %q", client.BaseURL, "https://api.example.com")
	}
	if client.Token != "test-token" {
		t.Errorf("Token = %q, want %q", client.Token, "test-token")
	}
	if client.HTTPClient == nil {
		t.Error("HTTPClient should be initialized")
	}
	if client.HTTPClient.Timeout != 30*time.Second {
		t.Errorf("HTTPClient.Timeout = %v, want %v", client.HTTPClient.Timeout, 30*time.Second)
	}
}

func TestClientUsesConfiguredAPIVersion(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/server/healthz" {
			t.Errorf("request path = %q, want /api/v2/server/healthz", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"status":"healthy"}}`))
	}))
	defer testServer.Close()

	client := NewClient(testServer.URL, "", 5)
	client.APIVersion = "v2"
	if _, err := client.Health(); err != nil {
		t.Fatalf("Health() error = %v", err)
	}
}

func TestNewClientZeroTimeout(t *testing.T) {
	client := NewClient("https://api.example.com", "", 0)

	if client.HTTPClient.Timeout != 0 {
		t.Errorf("HTTPClient.Timeout = %v, want 0", client.HTTPClient.Timeout)
	}
}

func TestNewClientWithRetryUsesConfiguredPolicy(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClientWithRetry(server.URL, "", 5, 1, time.Millisecond)
	response, err := client.HTTPClient.Get(server.URL)
	if err != nil {
		t.Fatalf("HTTP GET: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || requests != 2 {
		t.Fatalf("status=%d requests=%d; want 200 after two attempts", response.StatusCode, requests)
	}
}

// Tests for Client struct fields

func TestClientStruct(t *testing.T) {
	client := &Client{
		BaseURL:     "https://api.example.com",
		Token:       "test-token",
		UserContext: "testuser",
		HTTPClient:  http.DefaultClient,
	}

	if client.BaseURL != "https://api.example.com" {
		t.Errorf("BaseURL = %q", client.BaseURL)
	}
	if client.Token != "test-token" {
		t.Errorf("Token = %q", client.Token)
	}
	if client.UserContext != "testuser" {
		t.Errorf("UserContext = %q", client.UserContext)
	}
}

// Tests for SearchResult struct

func TestSearchResultStruct(t *testing.T) {
	result := SearchResult{
		Title:       "Test Title",
		URL:         "https://example.com",
		Description: "Test description",
		Engine:      "google",
		Score:       0.95,
		Category:    "general",
	}

	if result.Title != "Test Title" {
		t.Errorf("Title = %q", result.Title)
	}
	if result.URL != "https://example.com" {
		t.Errorf("URL = %q", result.URL)
	}
	if result.Description != "Test description" {
		t.Errorf("Description = %q", result.Description)
	}
	if result.Score != 0.95 {
		t.Errorf("Score = %f", result.Score)
	}
}

func TestSearchResultJSON(t *testing.T) {
	result := SearchResult{
		Title:       "Test",
		URL:         "https://example.com",
		Description: "Description",
		Engine:      "google",
		Score:       0.5,
		Category:    "general",
	}

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var decoded SearchResult
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	if decoded.Title != result.Title {
		t.Errorf("decoded.Title = %q, want %q", decoded.Title, result.Title)
	}
}

// Tests for SearchResponse struct per AI.md PART 14 pagination format

func TestSearchResponseStruct(t *testing.T) {
	response := SearchResponse{
		Query:    "test query",
		Category: "general",
		Results: []SearchResult{
			{Title: "Result 1", URL: "https://example.com/1"},
			{Title: "Result 2", URL: "https://example.com/2"},
		},
		Pagination: SearchPagination{
			Page:  1,
			Limit: 10,
			Total: 100,
			Pages: 10,
		},
		SearchTime: 100.5,
		Engines:    []string{"google"},
	}

	if len(response.Results) != 2 {
		t.Errorf("Results length = %d", len(response.Results))
	}
	if response.Pagination.Total != 100 {
		t.Errorf("Pagination.Total = %d", response.Pagination.Total)
	}
	if response.Query != "test query" {
		t.Errorf("Query = %q", response.Query)
	}
	if response.Pagination.Page != 1 {
		t.Errorf("Pagination.Page = %d", response.Pagination.Page)
	}
	if response.Pagination.Limit != 10 {
		t.Errorf("Pagination.Limit = %d", response.Pagination.Limit)
	}
}

// Tests for HealthResponse struct

func TestHealthResponseStruct(t *testing.T) {
	response := HealthResponse{
		Status:    "healthy",
		Version:   "1.0.0",
		Uptime:    "24h30m",
		Timestamp: "2024-01-01T00:00:00Z",
		Checks: map[string]interface{}{
			"database": "ok",
			"cache":    "ok",
		},
	}

	if response.Status != "healthy" {
		t.Errorf("Status = %q", response.Status)
	}
	if response.Version != "1.0.0" {
		t.Errorf("Version = %q", response.Version)
	}
	if response.Uptime != "24h30m" {
		t.Errorf("Uptime = %q", response.Uptime)
	}
	if len(response.Checks) != 2 {
		t.Errorf("Checks length = %d", len(response.Checks))
	}
}

func TestHealthResponseJSON(t *testing.T) {
	response := HealthResponse{
		Status:  "healthy",
		Version: "1.0.0",
	}

	data, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var decoded HealthResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	if decoded.Status != response.Status {
		t.Errorf("decoded.Status = %q, want %q", decoded.Status, response.Status)
	}
}

// Tests for AutodiscoverResponse struct

func TestAutodiscoverResponseStruct(t *testing.T) {
	response := AutodiscoverResponse{Name: "scourli", Version: "1.0.0", API: AutodiscoverAPIInfo{CurrentVersion: "v1"}, URLs: []string{"https://api.example.com"}}
	if response.Name != "scourli" || response.Version != "1.0.0" {
		t.Errorf("identity = %q/%q", response.Name, response.Version)
	}
	if response.API.CurrentVersion != "v1" || len(response.URLs) != 1 {
		t.Errorf("API/URLs = %#v/%#v", response.API, response.URLs)
	}
}

// Tests for SetUserContext

func TestSetUserContext(t *testing.T) {
	client := NewClient("https://api.example.com", "", 30)

	client.SetUserContext("testuser")
	if client.UserContext != "testuser" {
		t.Errorf("UserContext = %q, want 'testuser'", client.UserContext)
	}

	client.SetUserContext("@forced")
	if client.UserContext != "@forced" {
		t.Errorf("UserContext = %q, want '@forced'", client.UserContext)
	}

	client.SetUserContext("+orgname")
	if client.UserContext != "+orgname" {
		t.Errorf("UserContext = %q, want '+orgname'", client.UserContext)
	}
}

// Tests for Search

func TestSearch(t *testing.T) {
	// Create test server that returns wrapped API response per AI.md
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != version.APIPrefix+"/search" {
			t.Errorf("Expected path %s, got %s", version.APIPrefix+"/search", r.URL.Path)
		}
		if r.URL.Query().Get("q") != "test query" {
			t.Errorf("Expected q=test+query, got %s", r.URL.Query().Get("q"))
		}

		// Return wrapped response per AI.md API format
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true,"data":{"query":"test query","category":"general","results":[{"title":"Result 1","url":"https://example.com/1","description":"","engine":"google","score":0.9}],"pagination":{"page":1,"limit":10,"total":1,"pages":1},"search_time_ms":100,"engines_used":["google"]}}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "test-token", 30)
	result, err := client.Search("test query", 1, 10)
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}

	if result.Query != "test query" {
		t.Errorf("result.Query = %q", result.Query)
	}
	if len(result.Results) != 1 {
		t.Errorf("result.Results length = %d", len(result.Results))
	}
}

func TestSearchServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("Internal Server Error"))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	_, err := client.Search("test", 1, 10)
	if err == nil {
		t.Error("Search() should return error for 500 response")
	}
}

// Tests for Health

func TestHealth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantPath := searchapi.APIPrefix + "/server/healthz"
		if r.URL.Path != wantPath {
			t.Errorf("Health() path = %q, want %q", r.URL.Path, wantPath)
		}

		// Health probes return the bare health payload per AI.md PART 14.
		response := HealthResponse{
			Status:  "healthy",
			Version: "1.0.0",
			Features: map[string]interface{}{
				"tor": map[string]interface{}{"enabled": true, "status": "healthy"},
			},
			Checks: map[string]interface{}{"database": "ok"},
		}
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	result, err := client.Health()
	if err != nil {
		t.Fatalf("Health() error = %v", err)
	}

	if result.Status != "healthy" {
		t.Errorf("result.Status = %q", result.Status)
	}
	if result.Version != "1.0.0" {
		t.Errorf("result.Version = %q", result.Version)
	}
	tor, ok := result.Features["tor"].(map[string]interface{})
	if !ok || tor["enabled"] != true || tor["status"] != "healthy" {
		t.Errorf("result.Features[tor] = %#v, want the nested API health feature", result.Features["tor"])
	}
	if result.Checks["database"] != "ok" {
		t.Errorf("result.Checks[database] = %#v, want ok", result.Checks["database"])
	}
}

func TestSourceFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.Path, searchapi.APIPrefix+"/server/source-details"; got != want {
			t.Errorf("SourceFailures() path = %q, want %q", got, want)
		}
		if got, want := r.Header.Get("Authorization"), "Bearer operator-token"; got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":[{"source_id":"nvd","kind":"gone","status":404,"url":"https://example.test/feed","reason":"HTTP 404","detected_at":"2026-12-27T12:00:00Z"}]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "operator-token", 30)
	failures, err := client.SourceFailures()
	if err != nil {
		t.Fatalf("SourceFailures() error = %v", err)
	}
	if len(failures) != 1 {
		t.Fatalf("SourceFailures() returned %d failures, want 1", len(failures))
	}
	failure := failures[0]
	if failure.SourceID != "nvd" || failure.Kind != "gone" || failure.Status != http.StatusNotFound || failure.Reason != "HTTP 404" {
		t.Errorf("SourceFailures() returned unexpected failure: %#v", failure)
	}
	if got, want := failure.DetectedAt.Format(time.RFC3339), "2026-12-27T12:00:00Z"; got != want {
		t.Errorf("DetectedAt = %q, want %q", got, want)
	}
}

func TestSearchWithOptionsSendsSupportedFilters(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		want := map[string]string{
			"q": "privacy tools", "category": "news", "page": "3", "limit": "40",
			"safe_search": "2", "time_range": "custom", "time_from": "2026-12-01",
			"time_to": "2026-12-27", "region": "ca", "engines": "google,bing", "lang": "fr",
		}
		for key, value := range want {
			if got := query.Get(key); got != value {
				t.Errorf("query %s = %q, want %q", key, got, value)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"query":"privacy tools","results":[]}}`))
	}))
	defer server.Close()

	safeSearch := 2
	client := NewClient(server.URL, "", 30)
	_, err := client.SearchWithOptions(SearchOptions{
		Query: "privacy tools", Category: "news", Page: 3, Limit: 40,
		SafeSearch: &safeSearch, TimeRange: "custom", TimeFrom: "2026-12-01",
		TimeTo: "2026-12-27", Region: "ca", Engines: []string{"google", "bing"}, Language: "fr",
	})
	if err != nil {
		t.Fatalf("SearchWithOptions() error = %v", err)
	}
}

// Tests for GetVersion

func TestGetVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Health probes return the bare health payload per AI.md PART 14.
		response := HealthResponse{Status: "healthy", Version: "2.0.0"}
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	version, err := client.GetVersion()
	if err != nil {
		t.Fatalf("GetVersion() error = %v", err)
	}

	if version != "2.0.0" {
		t.Errorf("GetVersion() = %q, want '2.0.0'", version)
	}
}

// Tests for Autodiscover

func TestAutodiscover(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/autodiscover" {
			t.Errorf("Expected path /api/autodiscover, got %s", r.URL.Path)
		}

		response := AutodiscoverResponse{Name: "scourli", Version: "1.0.0", API: AutodiscoverAPIInfo{CurrentVersion: "v1"}}
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": response})
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	result, err := client.Autodiscover()
	if err != nil {
		t.Fatalf("Autodiscover() error = %v", err)
	}

	if result.Name != "scourli" {
		t.Errorf("result.Name = %q", result.Name)
	}
}

func TestNormalizeServerURL(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "host defaults to https", input: "example.com", want: "https://example.com"},
		{name: "host with port defaults to https", input: "localhost:8080", want: "https://localhost:8080"},
		{name: "trailing slash removed", input: "https://example.com/", want: "https://example.com"},
		{name: "base path retained", input: "https://example.com/search/", want: "https://example.com/search"},
		{name: "empty", wantErr: true},
		{name: "unsupported scheme", input: "ftp://example.com", wantErr: true},
		{name: "userinfo", input: "https://user:pass@example.com", wantErr: true},
		{name: "query", input: "https://example.com/?token=secret", wantErr: true},
		{name: "fragment", input: "https://example.com/#section", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := NormalizeServerURL(test.input)
			if test.wantErr {
				if !errors.Is(err, ErrInvalidServerURL) {
					t.Fatalf("NormalizeServerURL() error = %v, want ErrInvalidServerURL", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeServerURL() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("NormalizeServerURL() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestVerifyProjectServerOmitsTokenAndChecksIdentity(t *testing.T) {
	previousName := ProjectName
	ProjectName = "scourli"
	t.Cleanup(func() { ProjectName = previousName })

	identity := "scourli"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("autodiscovery leaked Authorization header %q", got)
		}
		if r.URL.Path != "/api/autodiscover" {
			t.Errorf("request path = %q, want /api/autodiscover", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":   true,
			"data": map[string]string{"name": identity},
		})
	}))
	defer server.Close()

	client := NewClient(server.URL, "must-not-be-sent", 5)
	if _, err := client.VerifyProjectServer(); err != nil {
		t.Fatalf("VerifyProjectServer() error = %v", err)
	}
	identity = "another-project"
	if _, err := client.VerifyProjectServer(); !errors.Is(err, ErrWrongServer) {
		t.Fatalf("VerifyProjectServer() error = %v, want ErrWrongServer", err)
	}
}

func TestGet(t *testing.T) {
	requestCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		response := HealthResponse{Status: "healthy"}
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	resp, err := client.get(version.APIPrefix + "/healthz")
	if err != nil {
		t.Fatalf("get() error = %v", err)
	}
	resp.Body.Close()

	if requestCount != 1 {
		t.Errorf("Request count = %d, want 1", requestCount)
	}
}

// Tests for doRequest

func TestDoRequest(t *testing.T) {
	oldProjectName, oldVersion := ProjectName, Version
	ProjectName, Version = "scourli", "1.2.3"
	t.Cleanup(func() { ProjectName, Version = oldProjectName, oldVersion })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify headers
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("Accept header = %q", r.Header.Get("Accept"))
		}
		userAgent := r.Header.Get("User-Agent")
		if userAgent != "scourli-cli/1.2.3" {
			t.Errorf("User-Agent = %q, want fixed project identity", userAgent)
		}

		w.Write([]byte(`{"status": "ok"}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	resp, err := client.doRequest("GET", "/test", nil)
	if err != nil {
		t.Fatalf("doRequest() error = %v", err)
	}
	resp.Body.Close()
}

func TestSearchEncodesUserQueryAsSingleValue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != version.APIPrefix+"/search" {
			t.Errorf("path = %q, want %q", r.URL.Path, version.APIPrefix+"/search")
		}
		if got := r.URL.Query()["q"]; len(got) != 1 || got[0] != "tea & coffee + 50%? #tag=a/b" {
			t.Errorf("q values = %#v, want original query as one value", got)
		}
		if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("limit") != "7" {
			t.Errorf("query pagination = %q/%q, want 2/7", r.URL.Query().Get("page"), r.URL.Query().Get("limit"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"results":[],"pagination":{"page":2,"limit":7}}}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	if _, err := client.Search("tea & coffee + 50%? #tag=a/b", 2, 7); err != nil {
		t.Fatalf("Search() error = %v", err)
	}
}

func TestDoRequestWithToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer test-token" {
			t.Errorf("Authorization header = %q, want 'Bearer test-token'", auth)
		}
		w.Write([]byte(`{}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "test-token", 30)
	resp, err := client.doRequest("GET", "/test", nil)
	if err != nil {
		t.Fatalf("doRequest() error = %v", err)
	}
	resp.Body.Close()
}

func TestDoRequestWithBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		if contentType != "application/json" {
			t.Errorf("Content-Type header = %q, want 'application/json'", contentType)
		}
		w.Write([]byte(`{}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	body := map[string]string{"key": "value"}
	resp, err := client.doRequest("POST", "/test", body)
	if err != nil {
		t.Fatalf("doRequest() error = %v", err)
	}
	resp.Body.Close()
}

func TestDoRequest400Error(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error": "bad request"}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	_, err := client.doRequest("GET", "/test", nil)
	if err == nil {
		t.Error("doRequest() should return error for 400 response")
	}
}

func TestErrorMessageReturnsRawServerMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"VALIDATION_FAILED","message":"The server rejected this value."}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	_, err := client.doRequest("POST", "/test", map[string]string{"value": "invalid"})
	if err == nil {
		t.Fatal("doRequest() should return an error for a validation failure")
	}
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("doRequest() error = %v, want ErrInvalidInput", err)
	}
	if got, want := ErrorMessage(err), "The server rejected this value."; got != want {
		t.Fatalf("ErrorMessage() = %q, want raw server message %q", got, want)
	}
	if !strings.Contains(err.Error(), "The server rejected this value.") {
		t.Fatalf("CLI error %q no longer includes the server message", err)
	}
}

func TestErrorMessageFallsBackForErrorsWithoutServerMessage(t *testing.T) {
	err := errors.New("local validation failed")
	if got := ErrorMessage(err); got != err.Error() {
		t.Fatalf("ErrorMessage() = %q, want %q", got, err.Error())
	}
	if got := ErrorMessage(nil); got != "" {
		t.Fatalf("ErrorMessage(nil) = %q, want empty string", got)
	}
}

// Tests for package variables

func TestProjectName(t *testing.T) {
	if ProjectName == "" {
		t.Error("ProjectName should not be empty")
	}
}

func TestVersion(t *testing.T) {
	if Version == "" {
		t.Error("Version should not be empty")
	}
}

// Additional tests for 100% coverage

// Test Search with invalid JSON response
func TestSearchInvalidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("not valid json"))
	}))
	defer server.Close()

	client := NewClient(server.URL, "test-token", 30)
	_, err := client.Search("test query", 1, 10)
	if err == nil {
		t.Error("Search() should return error for invalid JSON response")
	}
	if !strings.Contains(err.Error(), "invalid response") {
		t.Errorf("error = %q, want to contain 'invalid response'", err.Error())
	}
}

// Test Health with invalid JSON response
func TestHealthInvalidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("invalid json"))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	_, err := client.Health()
	if err == nil {
		t.Error("Health() should return error for invalid JSON response")
	}
	if !strings.Contains(err.Error(), "invalid response") {
		t.Errorf("error = %q, want to contain 'invalid response'", err.Error())
	}
}

// Test Health with server error
func TestHealthServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("Internal Server Error"))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	_, err := client.Health()
	if err == nil {
		t.Error("Health() should return error for 500 response")
	}
}

// Test GetVersion with error from Health
func TestGetVersionError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	_, err := client.GetVersion()
	if err == nil {
		t.Error("GetVersion() should return error when Health() fails")
	}
}

// Test Autodiscover with invalid JSON response
func TestAutodiscoverInvalidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("not valid json"))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	_, err := client.Autodiscover()
	if err == nil {
		t.Error("Autodiscover() should return error for invalid JSON response")
	}
	if !strings.Contains(err.Error(), "invalid response") {
		t.Errorf("error = %q, want to contain 'invalid response'", err.Error())
	}
}

// Test Autodiscover with server error
func TestAutodiscoverServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	_, err := client.Autodiscover()
	if err == nil {
		t.Error("Autodiscover() should return error for 500 response")
	}
}

// Test doRequest with network connection refused
func TestDoRequestConnectionRefused(t *testing.T) {
	// Invalid port, connection refused
	client := NewClient("http://127.0.0.1:59999", "", 1)
	_, err := client.doRequest("GET", "/test", nil)
	if err == nil {
		t.Error("doRequest() should return error for connection refused")
	}
	if !errors.Is(err, ErrConnection) {
		t.Errorf("error = %q, want errors.Is(err, ErrConnection)", err.Error())
	}
}

func TestDoRequestValidationFailureSentinel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		if _, err := w.Write([]byte(`{"ok":false,"error":"VALIDATION_FAILED","message":"invalid value"}`)); err != nil {
			t.Errorf("write test response: %v", err)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	_, err := client.doRequest(http.MethodGet, "/test", nil)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("doRequest() error = %v, want ErrInvalidInput", err)
	}
}

// Test doRequest with body containing unmarshalable type
func TestDoRequestMarshalError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	// Create an unmarshalable body (channel cannot be marshaled to JSON)
	unmarshalableBody := make(chan int)
	_, err := client.doRequest("POST", "/test", unmarshalableBody)
	if err == nil {
		t.Error("doRequest() should return error for unmarshalable body")
	}
	if !strings.Contains(err.Error(), "create a valid request") {
		t.Errorf("error = %q, want to contain 'create a valid request'", err.Error())
	}
}

// Test Search with connection error
func TestSearchConnectionError(t *testing.T) {
	client := NewClient("http://127.0.0.1:59999", "", 1)
	_, err := client.Search("test", 1, 10)
	if err == nil {
		t.Error("Search() should return error for connection failure")
	}
}

// Test Health with connection error
func TestHealthConnectionError(t *testing.T) {
	client := NewClient("http://127.0.0.1:59999", "", 1)
	_, err := client.Health()
	if err == nil {
		t.Error("Health() should return error for connection failure")
	}
}

// Test GetVersion with empty version in response
func TestGetVersionEmptyVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Health probes return the bare health payload per AI.md PART 14.
		response := HealthResponse{Status: "healthy"}
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 30)
	version, err := client.GetVersion()
	if err != nil {
		t.Fatalf("GetVersion() error = %v", err)
	}
	if version != "" {
		t.Errorf("GetVersion() = %q, want empty string", version)
	}
}

// Test SetUserContext with empty string
func TestSetUserContextEmpty(t *testing.T) {
	client := NewClient("https://api.example.com", "", 30)

	client.SetUserContext("")
	if client.UserContext != "" {
		t.Errorf("UserContext = %q, want empty string", client.UserContext)
	}
}

// Test doRequest without token
func TestDoRequestNoToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "" {
			t.Errorf("Authorization header = %q, want empty", auth)
		}
		w.Write([]byte(`{}`))
	}))
	defer server.Close()

	// No token
	client := NewClient(server.URL, "", 30)
	resp, err := client.doRequest("GET", "/test", nil)
	if err != nil {
		t.Fatalf("doRequest() error = %v", err)
	}
	resp.Body.Close()
}

// Test search with different pagination values
// Per AI.md PART 14: Pagination format {page, limit, total, pages}
func TestSearchPagination(t *testing.T) {
	tests := []struct {
		name  string
		page  int
		limit int
	}{
		{"first page", 1, 10},
		{"second page", 2, 10},
		{"large limit", 1, 100},
		{"zero values", 0, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Per AI.md PART 14: Wrapped response format {"ok": true, "data": {...}}
				response := map[string]interface{}{
					"ok": true,
					"data": SearchResponse{
						Results: []SearchResult{},
						Query:   "test",
						Pagination: SearchPagination{
							Page:  tt.page,
							Limit: tt.limit,
							Total: 0,
							Pages: 0,
						},
					},
				}
				json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()

			client := NewClient(server.URL, "", 30)
			result, err := client.Search("test", tt.page, tt.limit)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if result.Pagination.Page != tt.page {
				t.Errorf("Pagination.Page = %d, want %d", result.Pagination.Page, tt.page)
			}
		})
	}
}

// Test AutodiscoverResponse JSON serialization
func TestAutodiscoverResponseJSON(t *testing.T) {
	response := AutodiscoverResponse{Name: "scourli", Version: "1.0.0", API: AutodiscoverAPIInfo{CurrentVersion: "v1"}, URLs: []string{"https://api.example.com"}, CLIVersions: map[string]CLIBinaryInfo{}}

	data, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var decoded AutodiscoverResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	if decoded.Name != response.Name || decoded.Version != response.Version {
		t.Errorf("identity = %q/%q, want %q/%q", decoded.Name, decoded.Version, response.Name, response.Version)
	}
	if decoded.API.CurrentVersion != response.API.CurrentVersion {
		t.Errorf("API.CurrentVersion = %q, want %q", decoded.API.CurrentVersion, response.API.CurrentVersion)
	}
	if !reflect.DeepEqual(decoded.URLs, response.URLs) {
		t.Errorf("URLs = %#v, want %#v", decoded.URLs, response.URLs)
	}
}

// Test SearchResponse JSON serialization
// Per AI.md PART 14: Pagination format {page, limit, total, pages}
func TestSearchResponseJSON(t *testing.T) {
	response := SearchResponse{
		Results: []SearchResult{
			{Title: "Result 1", URL: "https://example.com/1", Description: "snippet", Score: 0.9},
		},
		Query: "test",
		Pagination: SearchPagination{
			Page:  1,
			Limit: 10,
			Total: 1,
			Pages: 1,
		},
	}

	data, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var decoded SearchResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	if decoded.Pagination.Total != response.Pagination.Total {
		t.Errorf("Pagination.Total = %d, want %d", decoded.Pagination.Total, response.Pagination.Total)
	}
	if len(decoded.Results) != 1 {
		t.Errorf("Results length = %d, want 1", len(decoded.Results))
	}
}

// Test doRequest with invalid HTTP method (should fail at http.NewRequest)
func TestDoRequestInvalidMethod(t *testing.T) {
	client := NewClient("http://example.com", "", 30)
	// Invalid method with space should cause http.NewRequest to fail
	_, err := client.doRequest("INVALID METHOD", "/test", nil)
	if err == nil {
		t.Error("doRequest() should return error for invalid method")
	}
	if !strings.Contains(err.Error(), "create a valid request") {
		t.Errorf("error = %q, want to contain 'create a valid request'", err.Error())
	}
}
