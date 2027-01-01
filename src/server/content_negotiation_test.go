package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/go-chi/chi/v5"
)

var contentRequestSequence atomic.Uint32

func contentNegotiationRequest(method, target string, body io.Reader) *http.Request {
	request := httptest.NewRequest(method, target, body)
	sequence := contentRequestSequence.Add(1) % 0x00fffffe
	request.RemoteAddr = fmt.Sprintf("127.%d.%d.%d:1234", sequence>>16, (sequence>>8)&0xff, sequence&0xff)
	return request
}

func withoutRequestID(t *testing.T, body string) map[string]any {
	t.Helper()
	response := decodeJSONTestObject(t, body)
	if meta, ok := response["meta"].(map[string]any); ok {
		delete(meta, "request_id")
	}
	return response
}

func TestFrontendAPIPath(t *testing.T) {
	tests := []struct {
		path string
		want string
		ok   bool
	}{
		{path: "/", want: "/api/v1/homepage", ok: true},
		{path: "/search", want: "/api/v1/search", ok: true},
		{path: "/server/preferences/tools", want: "/api/v1/server/preferences/tools", ok: true},
		{path: "/server/preferences/tokens", ok: false},
		{path: "/server/security/policy", want: "/api/v1/server/security/policy", ok: true},
		{path: "/direct/math:2+2", want: "/api/v1/direct/math:2+2", ok: true},
		{path: "/server/security/report/sec_123", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			got, ok := frontendAPIPath(tt.path)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("frontendAPIPath(%q) = (%q, %t), want (%q, %t)", tt.path, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestPreferencesSyncJSONPostUsesPreferencesImportAPI(t *testing.T) {
	router := chi.NewRouter()
	router.Get("/api/v1/server/preferences/sync/import", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("API method = %q, want GET", r.Method)
		}
		if got := r.URL.Query().Get("code"); got != "prefs1" {
			t.Errorf("API code query = %q, want prefs1", got)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	server := &Server{router: router}
	page := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("JSON preference import reached the HTML page handler")
	})
	request := httptest.NewRequest(http.MethodPost, "/server/preferences/sync", strings.NewReader(`{"code":"prefs1"}`))
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.contentNegotiationMiddleware(page).ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != `{"ok":true}` {
		t.Fatalf("preference import JSON response = %d %q, want 200 JSON from GET /api/v1/server/preferences/sync/import", response.Code, response.Body.String())
	}
}

func TestPreferencesSyncJSONPostImportsCodeWithConsent(t *testing.T) {
	server := newTestServer(t)
	code := base64.RawURLEncoding.EncodeToString([]byte("lang=fr&theme=light"))
	request := contentNegotiationRequest(http.MethodPost, "/server/preferences/sync", strings.NewReader(`{"code":"`+code+`"}`))
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			Theme   string   `json:"theme"`
			Lang    string   `json:"lang"`
			Applied []string `json:"applied"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Data.Theme != "light" || payload.Data.Lang != "fr" || len(payload.Data.Applied) != 2 {
		t.Fatalf("import data = %#v, want theme=light, lang=fr, two applied", payload.Data)
	}
	cookies := map[string]string{}
	for _, cookie := range response.Result().Cookies() {
		cookies[cookie.Name] = cookie.Value
	}
	if cookies["theme"] != "light" || cookies["lang"] != "fr" {
		t.Fatalf("preference cookies = %#v, want theme=light and lang=fr", cookies)
	}
}

func TestHomepagePageJSONMatchesItsAPIEndpoint(t *testing.T) {
	server := newTestServer(t)
	handler := server.Handler()
	request := func(path string) *httptest.ResponseRecorder {
		req := contentNegotiationRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	page := request("/")
	api := request("/api/v1/homepage")
	if page.Code != api.Code || !reflect.DeepEqual(withoutRequestID(t, page.Body.String()), withoutRequestID(t, api.Body.String())) {
		t.Fatalf("homepage page JSON differs from its API endpoint: page=(%d, %q), API=(%d, %q)", page.Code, page.Body.String(), api.Code, api.Body.String())
	}
	for _, header := range []string{"Content-Type", "Cache-Control", "Vary"} {
		if got, want := page.Header().Get(header), api.Header().Get(header); got != want {
			t.Errorf("homepage page %s = %q, API %s = %q", header, got, header, want)
		}
	}
}

func TestFrontendContentNegotiation(t *testing.T) {
	router := chi.NewRouter()
	router.Get("/api/v1/server/about", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"title":"About"}}`))
	})
	s := &Server{router: router}
	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><body><h1>About</h1><p>Search service</p></body></html>"))
	})
	handler := s.contentNegotiationMiddleware(page)

	jsonRequest := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	jsonRequest.Header.Set("Accept", "application/json")
	jsonResponse := httptest.NewRecorder()
	handler.ServeHTTP(jsonResponse, jsonRequest)
	if jsonResponse.Code != http.StatusOK || jsonResponse.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("JSON negotiation response = %d %q", jsonResponse.Code, jsonResponse.Header().Get("Content-Type"))
	}

	textRequest := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	textRequest.Header.Set("Accept", "text/plain")
	textResponse := httptest.NewRecorder()
	handler.ServeHTTP(textResponse, textRequest)
	if textResponse.Code != http.StatusOK || textResponse.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("text negotiation response = %d %q", textResponse.Code, textResponse.Header().Get("Content-Type"))
	}
	if textResponse.Body.String() == "" || textResponse.Body.String()[0] == '<' {
		t.Fatalf("text negotiation returned HTML: %q", textResponse.Body.String())
	}
}

func TestServerHealthFrontendJSONNegotiation(t *testing.T) {
	server := newTestServer(t)
	request := contentNegotiationRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK && response.Code != http.StatusServiceUnavailable {
		t.Fatalf("frontend health JSON status = %d, want 200 or 503: %s", response.Code, response.Body.String())
	}
	if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("frontend health JSON content type = %q, want application/json", contentType)
	}
	if !json.Valid(response.Body.Bytes()) {
		t.Fatalf("frontend health response is not JSON: %q", response.Body.String())
	}
	var health struct {
		Checks map[string]string `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode frontend health response: %v", err)
	}
	for _, key := range []string{"database", "cache", "scheduler"} {
		if health.Checks[key] != "ok" {
			t.Errorf("startup health check %s = %q, want ok", key, health.Checks[key])
		}
	}
}

func TestHomeExplicitHTMLAcceptOverridesHTTPToolUserAgent(t *testing.T) {
	server := newTestServer(t)
	request := contentNegotiationRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "curl/8.14.1")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("home response status = %d, want %d", response.Code, http.StatusOK)
	}
	if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/html") {
		t.Fatalf("home Content-Type = %q, want HTML for explicit Accept", contentType)
	}
}

func TestURLNormalizationPrecedesFrontendContentNegotiation(t *testing.T) {
	server := newTestServer(t)
	request := contentNegotiationRequest(http.MethodGet, "/server/about//", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusMovedPermanently {
		t.Fatalf("noncanonical JSON page request status = %d, want redirect before negotiation", response.Code)
	}
	if got, want := response.Header().Get("Location"), "/server/about"; got != want {
		t.Fatalf("Location = %q, want %q", got, want)
	}
}

func TestTextBrowserContentNegotiationStripsScriptsAndIndentsHTML(t *testing.T) {
	server := &Server{}
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!DOCTYPE html>\n<html>\n<head>\n<meta charset=\"UTF-8\">\n</head>\n<body>\n<p>Content</p>\n<script>run()</script>\n</body>\n</html>\n"))
	})
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "lynx/2.9")
	response := httptest.NewRecorder()
	server.contentNegotiationMiddleware(next).ServeHTTP(response, request)
	body := response.Body.String()
	if strings.Contains(body, "<script") {
		t.Fatalf("text-browser response contains scripts: %s", body)
	}
	if !strings.Contains(body, "    <meta charset=\"UTF-8\">") {
		t.Fatalf("text-browser response is not indented by HTML depth: %s", body)
	}
}

func TestPreferencesToolsPageJSONMatchesItsAPIEndpoint(t *testing.T) {
	server := newTestServer(t)
	handler := server.Handler()
	request := func(path string) *httptest.ResponseRecorder {
		req := contentNegotiationRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	page := request("/server/preferences/tools")
	api := request("/api/v1/server/preferences/tools")
	if page.Code != api.Code || page.Body.String() != api.Body.String() {
		pageBody, apiBody := page.Body.String(), api.Body.String()
		if len(pageBody) > 160 {
			pageBody = pageBody[:160]
		}
		if len(apiBody) > 160 {
			apiBody = apiBody[:160]
		}
		t.Fatalf("tools page JSON differs from API endpoint: page=(%d, %q, %q), API=(%d, %q, %q)", page.Code, page.Header().Get("Content-Type"), pageBody, api.Code, api.Header().Get("Content-Type"), apiBody)
	}
	for _, header := range []string{"Content-Type", "Cache-Control", "Vary"} {
		if got, want := page.Header().Get(header), api.Header().Get(header); got != want {
			t.Errorf("tools page %s = %q, API %s = %q", header, got, header, want)
		}
	}
}

func TestTextBrowsersReceiveNoScriptHTMLAcrossFrontendRoutes(t *testing.T) {
	server := newTestServer(t)
	handler := server.Handler()
	for _, test := range []struct {
		path   string
		marker string
	}{
		{path: "/server/about", marker: "page-title"},
		{path: "/server/preferences/tools", marker: "custom-bangs-heading"},
		{path: "/server/docs/swagger", marker: "swagger-ui"},
		{path: "/server/docs/graphql", marker: "graphql-schema"},
	} {
		t.Run(test.path, func(t *testing.T) {
			request := contentNegotiationRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("User-Agent", "lynx/2.9")
			if !httputil.IsTextBrowser(request) || httputil.GetPreferredFormat(request) != "text/html" {
				t.Fatalf("test request is not detected as an HTML text browser: text_browser=%t format=%q", httputil.IsTextBrowser(request), httputil.GetPreferredFormat(request))
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("text-browser page status = %d, want 200", response.Code)
			}
			if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/html") {
				t.Fatalf("Content-Type = %q, want HTML", contentType)
			}
			body := response.Body.String()
			assertHTMLTagIndentation(t, body)
			if strings.Contains(strings.ToLower(body), "<script") {
				t.Errorf("text-browser variant contains a script element")
			}
			if !strings.Contains(body, test.marker) {
				t.Errorf("text-browser variant lost page content marker %q", test.marker)
			}
		})
	}

	request := contentNegotiationRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0 Chrome/123.0")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if !strings.Contains(strings.ToLower(response.Body.String()), "<script") {
		t.Error("regular browser response unexpectedly lost its standard page scripts")
	}
}

func TestMCPRootAliasSkipsFrontendContentNegotiation(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","result":{}}`))
	})
	request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	request.Header.Set("User-Agent", "curl/8.0")
	response := httptest.NewRecorder()
	(&Server{}).contentNegotiationMiddleware(next).ServeHTTP(response, request)
	if contentType := response.Header().Get("Content-Type"); contentType != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want unchanged JSON", contentType)
	}
	if got, want := response.Body.String(), `{"jsonrpc":"2.0","result":{}}`; got != want {
		t.Fatalf("body = %q, want unchanged JSON %q", got, want)
	}
}

func TestOperationalAPIAliasesMatchCanonicalResponses(t *testing.T) {
	server := newTestServer(t)
	const lokiToken = "loki-alias-parity-token"
	server.config.Server.Metrics.Auth.Tokens.Loki = lokiToken
	handler := server.Handler()
	csrfResponse := httptest.NewRecorder()
	csrfRequest := contentNegotiationRequest(http.MethodGet, "/", nil)
	csrfToken := server.getCSRFToken(csrfResponse, csrfRequest)
	csrfCookies := csrfResponse.Result().Cookies()
	request := func(method, path, body, contentType, bearerToken string) *httptest.ResponseRecorder {
		req := contentNegotiationRequest(method, path, strings.NewReader(body))
		if bearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if contentType == "application/x-www-form-urlencoded" {
			req.Header.Set("X-CSRF-Token", csrfToken)
			for _, cookie := range csrfCookies {
				req.AddCookie(cookie)
			}
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	for _, pair := range []struct {
		name        string
		canonical   string
		alias       string
		method      string
		body        string
		contentType string
		bearerToken string
	}{
		{name: "swagger", canonical: "/api/v1/server/swagger", alias: "/api/swagger", method: http.MethodGet},
		{name: "healthz", canonical: "/api/v1/server/healthz", alias: "/api/healthz", method: http.MethodGet},
		{name: "metrics", canonical: "/api/v1/server/metrics", alias: "/api/metrics", method: http.MethodGet},
		{name: "metrics-prometheus", canonical: "/api/v1/server/metrics/prometheus", alias: "/api/metrics/prometheus", method: http.MethodGet},
		{name: "metrics-grafana", canonical: "/api/v1/server/metrics/grafana", alias: "/api/metrics/grafana", method: http.MethodGet},
		{name: "metrics-loki", canonical: "/api/v1/server/metrics/loki", alias: "/api/metrics/loki", method: http.MethodGet, bearerToken: lokiToken},
		{name: "graphql-post", canonical: "/api/v1/server/graphql", alias: "/api/graphql", method: http.MethodPost, body: `{"query":"{ __typename }"}`},
		{name: "graphql-form-post", canonical: "/api/v1/server/graphql", alias: "/api/graphql", method: http.MethodPost, body: "query=%7B+__typename+%7D", contentType: "application/x-www-form-urlencoded"},
		{name: "graphql-get", canonical: "/api/v1/server/graphql?query=%7B__typename%7D", alias: "/api/graphql?query=%7B__typename%7D", method: http.MethodGet},
		{name: "graphql-get-usage", canonical: "/api/v1/server/graphql", alias: "/api/graphql", method: http.MethodGet},
	} {
		t.Run(pair.name, func(t *testing.T) {
			canonical := request(pair.method, pair.canonical, pair.body, pair.contentType, pair.bearerToken)
			alias := request(pair.method, pair.alias, pair.body, pair.contentType, pair.bearerToken)
			if alias.Code != canonical.Code {
				t.Fatalf("alias status = %d, canonical status = %d", alias.Code, canonical.Code)
			}
			if pair.name != "graphql-form-post" && alias.Body.String() != canonical.Body.String() {
				t.Fatalf("alias body differs: canonical status/content type (%d, %q); alias (%d, %q)", canonical.Code, canonical.Header().Get("Content-Type"), alias.Code, alias.Header().Get("Content-Type"))
			}
			for _, header := range []string{"Content-Type", "Cache-Control", "Vary", "WWW-Authenticate", "Allow"} {
				if got, want := alias.Header().Get(header), canonical.Header().Get(header); got != want {
					t.Errorf("alias header %s = %q, canonical = %q", header, got, want)
				}
			}
		})
	}

	for _, aliasPath := range []string{"/api/mcp", "/mcp"} {
		canonical := request(http.MethodPost, "/api/v1/server/mcp", `{}`, "application/json", "")
		alias := request(http.MethodPost, aliasPath, `{}`, "application/json", "")
		if alias.Code != canonical.Code || !reflect.DeepEqual(withoutRequestID(t, alias.Body.String()), withoutRequestID(t, canonical.Body.String())) {
			t.Errorf("MCP alias %s response differs from canonical response after removing per-request IDs", aliasPath)
		}
		for _, header := range []string{"Content-Type", "Cache-Control", "Vary", "WWW-Authenticate", "Allow"} {
			if got, want := alias.Header().Get(header), canonical.Header().Get(header); got != want {
				t.Errorf("MCP alias %s header %s = %q, canonical = %q", aliasPath, header, got, want)
			}
		}
	}
}

func TestRootOperationalAliasesMatchCanonicalHandlers(t *testing.T) {
	server := newTestServer(t)
	previousHealthAlias := server.config.Server.Healthz.Root.Enabled
	previousMetricsAlias := server.config.Server.Metrics.Root.Enabled
	server.config.Server.Healthz.Root.Enabled = true
	server.config.Server.Metrics.Root.Enabled = true
	handler := server.rebuildHTTPHandler()
	t.Cleanup(func() {
		server.config.Server.Healthz.Root.Enabled = previousHealthAlias
		server.config.Server.Metrics.Root.Enabled = previousMetricsAlias
		server.rebuildHTTPHandler()
	})
	request := func(path string) *httptest.ResponseRecorder {
		req := contentNegotiationRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	for _, pair := range []struct{ canonical, alias string }{
		{canonical: "/server/healthz", alias: "/healthz"},
		{canonical: "/server/metrics", alias: "/metrics"},
		{canonical: "/server/metrics/prometheus", alias: "/metrics/prometheus"},
		{canonical: "/server/metrics/grafana", alias: "/metrics/grafana"},
	} {
		canonical := request(pair.canonical)
		alias := request(pair.alias)
		if alias.Code != canonical.Code || alias.Body.String() != canonical.Body.String() {
			t.Errorf("root alias %s differs from %s: alias (%d, %q), canonical (%d, %q)", pair.alias, pair.canonical, alias.Code, alias.Body.String(), canonical.Code, canonical.Body.String())
		}
		for _, header := range []string{"Content-Type", "Cache-Control", "Vary", "WWW-Authenticate", "Allow"} {
			if got, want := alias.Header().Get(header), canonical.Header().Get(header); got != want {
				t.Errorf("root alias %s header %s = %q, canonical = %q", pair.alias, header, got, want)
			}
		}
	}
}
