package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/mode"
)

func debugErrorBody(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return body
}

func enableDebugTestMode(t *testing.T) {
	t.Helper()
	previousMode := mode.GetCurrentAppMode()
	previousDebug := mode.IsDebugEnabled()
	mode.SetAppMode("debug")
	mode.SetDebugEnabled(true)
	t.Cleanup(func() {
		mode.SetAppMode(previousMode.String())
		mode.SetDebugEnabled(previousDebug)
	})
}

func TestCSRFErrorDebugContextIsGatedAndTokenFree(t *testing.T) {
	enableDebugTestMode(t)
	configValue := config.DefaultServerConfig()
	configValue.Server.Security.CSRF.Enabled = true
	csrf := NewCSRFMiddleware(configValue)
	request := httptest.NewRequest(http.MethodPost, "http://search.example.test/form", nil)
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: "submitted-secret-token"})
	request.Header.Set("X-CSRF-Token", "submitted-secret-token")
	request.Header.Set("Origin", "https://attacker.example/path")
	wrapped := csrf.Protect(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("invalid request reached handler")
	}))

	mode.SetDebugEnabled(true)
	debugRecorder := httptest.NewRecorder()
	wrapped.ServeHTTP(debugRecorder, request)
	debugBody := debugErrorBody(t, debugRecorder)
	debug, ok := debugBody["_debug"].(map[string]any)
	if !ok || debug["reason"] != "origin_mismatch" || debug["origin"] != "https://attacker.example" {
		t.Fatalf("CSRF debug context = %#v", debugBody["_debug"])
	}
	if strings.Contains(debugRecorder.Body.String(), "submitted-secret-token") {
		t.Fatal("CSRF response exposed a token")
	}

	mode.SetAppMode("production")
	mode.SetDebugEnabled(false)
	productionRecorder := httptest.NewRecorder()
	wrapped.ServeHTTP(productionRecorder, request)
	if _, exists := debugErrorBody(t, productionRecorder)["_debug"]; exists {
		t.Fatal("production CSRF response included _debug")
	}
}

func TestCORSRejectedOriginDebugContextIsGated(t *testing.T) {
	enableDebugTestMode(t)
	configValue := config.DefaultServerConfig()
	configValue.Server.CORS.AllowedOrigins = []string{"https://allowed.example"}
	configValue.Server.CORS.AllowCredentials = true
	middleware := NewMiddleware(configValue, nil)
	handler := middleware.CORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
	}))
	request := httptest.NewRequest(http.MethodGet, "http://search.example.test/api", nil)
	request.Header.Set("Origin", "https://attacker.example")

	mode.SetDebugEnabled(true)
	debugRecorder := httptest.NewRecorder()
	handler.ServeHTTP(debugRecorder, request)
	debug := debugErrorBody(t, debugRecorder)["_debug"].(map[string]any)
	if debug["check"] != "cors" || debug["origin"] != "https://attacker.example" || debug["origin_allowed"] != false || debug["resolution_tier"] != "no_match" {
		t.Fatalf("CORS debug context = %#v", debug)
	}
	if debug["computed_allow_list"] == nil {
		t.Fatal("CORS debug context omitted the resolved allow-list")
	}

	configValue.Server.CORS.AllowedOrigins = []string{"*"}
	wildcardRecorder := httptest.NewRecorder()
	handler.ServeHTTP(wildcardRecorder, request)
	wildcardDebug := debugErrorBody(t, wildcardRecorder)["_debug"].(map[string]any)
	if wildcardDebug["credentials_mismatch"] != true || wildcardDebug["credentials_allowed"] != false || wildcardDebug["resolution_tier"] != "default_wildcard" {
		t.Fatalf("CORS credential mismatch context = %#v", wildcardDebug)
	}

	mode.SetAppMode("production")
	mode.SetDebugEnabled(false)
	productionRecorder := httptest.NewRecorder()
	handler.ServeHTTP(productionRecorder, request)
	if _, exists := debugErrorBody(t, productionRecorder)["_debug"]; exists {
		t.Fatal("production CORS response included _debug")
	}
}

func TestRateLimitDebugContextContainsOnlyBoundedCounters(t *testing.T) {
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	defer limiter.Close()
	limiter.now = func() time.Time { return time.Unix(120, 0) }
	limiter.CheckClass("private-client-identity", "read", 1, 60)
	_, retry := limiter.CheckClass("private-client-identity", "read", 1, 60)
	values := limiter.debugContext("private-client-identity", "read", 1, 60, retry)
	for key, want := range map[string]any{"rate_limit_class": "read", "rate_limit_threshold": 1, "rate_limit_window_seconds": 60, "rate_limit_count": int64(2)} {
		if values[key] != want {
			t.Fatalf("debug context %s = %#v, want %#v", key, values[key], want)
		}
	}
	if _, exists := values["identity"]; exists {
		t.Fatal("rate-limit debug context exposed identity")
	}
	enableDebugTestMode(t)
	request := httptest.NewRequest(http.MethodGet, "http://search.example.test/api/search", nil)
	response := httptest.NewRecorder()
	localizedHTTPError(response, withErrorDebugContext(request, values), http.StatusTooManyRequests, "errors.rate_limit")
	debug := debugErrorBody(t, response)["_debug"].(map[string]any)
	if debug["rate_limit_count"] != float64(2) || debug["rate_limit_threshold"] != float64(1) || strings.Contains(response.Body.String(), "private-client-identity") {
		t.Fatalf("unsafe or incomplete rate-limit debug response: %s", response.Body.String())
	}
}

func TestRateLimitMiddlewareAddsDebugCountersOnlyWhenEnabled(t *testing.T) {
	enableDebugTestMode(t)
	configValue := config.DefaultServerConfig()
	configValue.Server.RateLimit.Read = config.RateLimitEndpointConfig{Requests: 1, Window: 60}
	configValue.Server.RateLimit.GlobalBurst = 100
	limiter := NewRateLimiter(&configValue.Server.RateLimit)
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	limiter.now = func() time.Time { return time.Unix(120, 0) }
	middleware := NewMiddleware(configValue, nil)
	handler := middleware.RateLimit(limiter)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
	}))
	request := httptest.NewRequest(http.MethodGet, "http://search.example.test/search", nil)
	request.RemoteAddr = "192.0.2.10:1234"
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, request)
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, request)
	debug := debugErrorBody(t, second)["_debug"].(map[string]any)
	if debug["check"] != "rate_limit" || debug["rate_limit_class"] != "read" || debug["rate_limit_count"] != float64(2) || debug["rate_limit_threshold"] != float64(1) {
		t.Fatalf("middleware rate-limit context = %#v", debug)
	}
}

func TestOperatorAuthDebugContextOmitsCredential(t *testing.T) {
	enableDebugTestMode(t)
	serverConfig := config.DefaultServerConfig()
	serverConfig.UpdateServerSettings(func(settings *config.ServerSettings) { settings.Token = "operator-secret-value" })
	server := &Server{config: serverConfig, middleware: NewMiddleware(serverConfig, nil)}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://search.example.test/api/private", nil)
	server.RequireOperator(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("unauthenticated request reached handler")
	})).ServeHTTP(response, request)
	debug := debugErrorBody(t, response)["_debug"].(map[string]any)
	if debug["check"] != "authentication" || debug["reason"] != "bearer_token_missing_or_malformed" {
		t.Fatalf("auth debug context = %#v", debug)
	}
	if strings.Contains(response.Body.String(), "operator-secret-value") {
		t.Fatal("auth debug response exposed the operator token")
	}
}

func TestCSPReportDebugModePreservesBodylessSuccessContract(t *testing.T) {
	enableDebugTestMode(t)
	server := &Server{}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/csp", strings.NewReader(`{"csp-report":{"violated-directive":"script-src"}}`))
	request.Header.Set("Content-Type", "application/csp-report")
	response := httptest.NewRecorder()
	server.handleBrowserReport(response, request)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("CSP report response = %d %q, want 204 with no body", response.Code, response.Body.String())
	}
}

func TestCanonicalServerErrorDebugContextIsDebugOnly(t *testing.T) {
	enableDebugTestMode(t)
	debugRecorder := httptest.NewRecorder()
	respondError(debugRecorder, http.StatusBadGateway, "upstream unavailable")
	debug := debugErrorBody(t, debugRecorder)["_debug"].(map[string]any)
	if debug["error_code"] != "UPSTREAM_ERROR" || debug["http_status"] != float64(http.StatusBadGateway) {
		t.Fatalf("server error debug context = %#v", debug)
	}
	mode.SetAppMode("production")
	mode.SetDebugEnabled(false)
	productionRecorder := httptest.NewRecorder()
	respondError(productionRecorder, http.StatusBadGateway, "upstream unavailable")
	if _, exists := debugErrorBody(t, productionRecorder)["_debug"]; exists {
		t.Fatal("production server error included _debug")
	}
}
