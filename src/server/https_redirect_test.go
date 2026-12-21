package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
)

func TestDualPortHTTPHandlerRedirectsOnlyPublicRequests(t *testing.T) {
	server := &Server{config: config.DefaultServerConfig()}
	server.config.Server.FQDN = "search.example.com"
	called := 0
	application := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	})
	handler := server.dualPortHTTPHandler(application, 8443)
	tests := []struct {
		name       string
		request    *http.Request
		wantStatus int
		wantURL    string
	}{
		{
			name:       "public request uses safe 308 and preserves method path and query",
			request:    httptest.NewRequest(http.MethodPost, "http://forged.example.invalid/private?q=one", nil),
			wantStatus: http.StatusPermanentRedirect,
			wantURL:    "https://search.example.com:8443/private?q=one",
		},
		{
			name:       "loopback peer stays on HTTP",
			request:    httptest.NewRequest(http.MethodGet, "http://forged.example.invalid/healthz", nil),
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "ACME challenge stays on HTTP",
			request:    httptest.NewRequest(http.MethodGet, "http://forged.example.invalid/.well-known/acme-challenge/token", nil),
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "Tor overlay stays on HTTP",
			request:    withOverlayRequest(httptest.NewRequest(http.MethodGet, "http://exampleonionaddress.onion/search", nil), "exampleonionaddress.onion", "", false),
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "I2P overlay stays on HTTP",
			request:    withOverlayRequest(httptest.NewRequest(http.MethodGet, "http://example.i2p/search", nil), "", "example.i2p", true),
			wantStatus: http.StatusNoContent,
		},
	}
	for index := range tests {
		if tests[index].name == "loopback peer stays on HTTP" {
			tests[index].request.RemoteAddr = "127.0.0.1:12345"
		} else {
			tests[index].request.RemoteAddr = "198.51.100.10:12345"
		}
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, test.request)
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}
			if test.wantURL != "" && response.Header().Get("Location") != test.wantURL {
				t.Fatalf("redirect Location = %q, want %q", response.Header().Get("Location"), test.wantURL)
			}
			if test.wantURL == "" && response.Header().Get("Location") != "" {
				t.Fatalf("exception request unexpectedly redirected to %q", response.Header().Get("Location"))
			}
		})
	}
	if called != 4 {
		t.Fatalf("application handler called %d times, want four HTTP exceptions", called)
	}
}

func TestNormalizeHTTPSRedirectHostRejectsUnsafeValues(t *testing.T) {
	tests := []struct {
		raw  string
		want string
		ok   bool
	}{
		{raw: "example.com:8080", want: "example.com", ok: true},
		{raw: "[2001:db8::1]:8080", want: "2001:db8::1", ok: true},
		{raw: "[2001:db8::1]", want: "2001:db8::1", ok: true},
		{raw: "https://evil.test", ok: false},
		{raw: "user@evil.test", ok: false},
		{raw: "evil.test/path", ok: false},
		{raw: "evil.test:bad", ok: false},
	}
	for _, test := range tests {
		t.Run(test.raw, func(t *testing.T) {
			got, ok := normalizeHTTPSRedirectHost(test.raw)
			if got != test.want || ok != test.ok {
				t.Fatalf("normalizeHTTPSRedirectHost(%q) = %q, %v; want %q, %v", test.raw, got, ok, test.want, test.ok)
			}
		})
	}
}

func TestHSTSIsOmittedForTorAndI2POverlayRequests(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.Security.HSTS.Enabled = true
	middleware := NewMiddleware(cfg, nil)
	handler := middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, test := range []struct {
		name string
		req  *http.Request
	}{
		{name: "Tor", req: withOverlayRequest(httptest.NewRequest(http.MethodGet, "http://exampleonionaddress.onion/", nil), "exampleonionaddress.onion", "", false)},
		{name: "I2P", req: withOverlayRequest(httptest.NewRequest(http.MethodGet, "http://example.i2p/", nil), "", "example.i2p", true)},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, test.req)
			if value := response.Header().Get("Strict-Transport-Security"); value != "" {
				t.Fatalf("overlay response received HSTS %q", value)
			}
		})
	}
}

func withOverlayRequest(request *http.Request, torAddress, i2pAddress string, i2pEnabled bool) *http.Request {
	return httputil.WithOverlayURLContext(request, torAddress, i2pAddress, i2pEnabled)
}
