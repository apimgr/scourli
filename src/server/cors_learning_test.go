package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
)

func TestInferredDomainWildcardDoesNotBroadenCORSOrigins(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultServerConfig()
	cfg.Server.CORS.AllowedOrigins = []string{"https://configured.example"}
	cfg.Server.URLDetection = config.URLDetectionConfig{
		Learning: true, MinSamples: 3, SampleWindow: "5m", LogChanges: false, LiveReload: true,
	}
	httputil.ConfigureStartupURLResolver(cfg)
	t.Cleanup(func() { httputil.ConfigureStartupURLResolver(nil) })

	for _, host := range []string{"example.com", "www.example.com", "api.example.com"} {
		request := httptest.NewRequest(http.MethodGet, "http://origin.example.com/", nil)
		request.RemoteAddr = "127.0.0.1:1234"
		request.Header.Set("X-Forwarded-Host", host)
		request.Header.Set("X-Forwarded-Proto", "https")
		httputil.GetURLVars(request)
	}
	if wildcard := httputil.GetWildcardDomain(); wildcard != "*.example.com" {
		t.Fatalf("GetWildcardDomain() = %q, want inferred wildcard", wildcard)
	}

	middleware := NewMiddleware(cfg, nil)
	origins, _, _ := middleware.resolvedCORSOrigins()
	if containsString(origins, "https://*.example.com") {
		t.Fatalf("CORS origins = %v, want no inferred wildcard origin", origins)
	}
	if !corsOriginAllowed("https://configured.example", origins) {
		t.Fatal("configured origin was not preserved")
	}
	if corsOriginAllowed("https://search.example.com", origins) {
		t.Fatal("inferred wildcard authorized an origin absent from the configured list")
	}
}

func TestCORSRemembersTrustedProxyOriginSchemeAndPort(t *testing.T) {
	t.Setenv("DOMAIN", "")
	for _, testCase := range []struct {
		name       string
		forwarded  string
		wantOrigin string
	}{
		{name: "reported HTTP", forwarded: "http", wantOrigin: "http://search.example:8443"},
		{name: "reported HTTPS", forwarded: "https", wantOrigin: "https://search.example:8443"},
		{name: "unknown defaults to HTTPS", wantOrigin: "https://search.example:8443"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := config.DefaultServerConfig()
			cfg.Server.CORS.AllowedOrigins = nil
			cfg.Web.CORS = "remote"
			middleware := NewMiddleware(cfg, nil)
			request := httptest.NewRequest(http.MethodGet, "http://internal.example/", nil)
			request.RemoteAddr = "127.0.0.1:1234"
			request.Header.Set("X-Forwarded-Host", "search.example:8443")
			if testCase.forwarded != "" {
				request.Header.Set("X-Forwarded-Proto", testCase.forwarded)
			}
			middleware.CORS(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), request)
			origins := middleware.domainAndLearnedOrigins()
			if !containsString(origins, testCase.wantOrigin) {
				t.Fatalf("learned CORS origins = %v, want %q", origins, testCase.wantOrigin)
			}
		})
	}
}
