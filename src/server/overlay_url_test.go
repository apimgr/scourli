package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/scourli/src/common/httputil"
)

func TestOverlayURLContextMiddlewarePassesRuntimeAddresses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		host       string
		torAddress string
		i2pAddress string
		i2pEnabled bool
		wantKind   string
		wantHost   string
		wantProto  string
		wantPort   string
	}{
		{name: "Tor", host: "tor.example.onion:8080", torAddress: "tor.example.onion", wantKind: "tor", wantHost: "tor.example.onion", wantProto: "http"},
		{name: "I2P", host: "i2p.example.b32.i2p:8080", i2pAddress: "i2p.example.b32.i2p", i2pEnabled: true, wantKind: "i2p", wantHost: "i2p.example.b32.i2p", wantProto: "http"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := overlayURLContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				overlay, ok := httputil.OverlayURLFromRequest(r)
				if !ok {
					t.Error("request has no matched overlay context")
					return
				}
				if overlay.Kind != tc.wantKind || overlay.Host != tc.wantHost {
					t.Errorf("overlay = %#v, want kind %q and host %q", overlay, tc.wantKind, tc.wantHost)
				}
				proto, host, port := httputil.GetURLVars(r)
				if proto != tc.wantProto || host != tc.wantHost || port != tc.wantPort {
					t.Errorf("URL vars = (%q, %q, %q), want (%q, %q, %q)", proto, host, port, tc.wantProto, tc.wantHost, tc.wantPort)
				}
				if got, want := httputil.BuildURL(r, "/status"), "http://"+tc.wantHost+"/configured/status"; got != want {
					t.Errorf("overlay BuildURL() = %q, want %q", got, want)
				}
			}), func() (string, string, bool, int, int, string) {
				return tc.torAddress, tc.i2pAddress, tc.i2pEnabled, 8080, 8443, "/configured"
			})
			r := httptest.NewRequest(http.MethodGet, "https://"+tc.host+"/path", nil)
			r.RemoteAddr = "127.0.0.1:12345"
			r.Header.Set("X-Forwarded-Host", "spoof.example.test:9443")
			r.Header.Set("X-Forwarded-Proto", "https")
			r.Header.Set("X-Forwarded-Port", "9443")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
		})
	}
}

func TestServerURLContextProvidesConfiguredListenerPorts(t *testing.T) {
	handler := overlayURLContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, port := httputil.GetURLVars(r)
		if r.TLS != nil && port != "8443" {
			t.Errorf("HTTPS listener port = %q, want 8443", port)
		}
		if r.TLS == nil && port != "8080" {
			t.Errorf("HTTP listener port = %q, want 8080", port)
		}
	}), func() (string, string, bool, int, int, string) {
		return "", "", false, 8080, 8443, "/"
	})
	for _, target := range []string{"http://search.example.test/path", "https://search.example.test/path"} {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Host = "search.example.test"
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
	}
}

func TestServerURLContextAppliesConfiguredBasePath(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.test")
	handler := overlayURLContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := httputil.BuildURL(r, "/api/v1/search"), "http://search.example.test:8080/prefix/api/v1/search"; got != want {
			t.Errorf("BuildURL() = %q, want %q", got, want)
		}
		if got, want := httputil.BuildURL(r, ""), "http://search.example.test:8080/prefix"; got != want {
			t.Errorf("BuildURL() with empty path = %q, want %q", got, want)
		}
	}), func() (string, string, bool, int, int, string) {
		return "", "", false, 8080, 8443, "/prefix/"
	})
	request := httptest.NewRequest(http.MethodGet, "http://search.example.test/path", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
}
