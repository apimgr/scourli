package httputil

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestOverlayURLResolutionOverridesTrustedProxyHeaders(t *testing.T) {
	for _, tc := range []struct {
		name        string
		host        string
		torAddress  string
		i2pAddress  string
		i2pEnabled  bool
		wantOverlay bool
		wantHost    string
	}{
		{name: "matched Tor", host: "node.onion:8080", torAddress: "node.onion", wantOverlay: true, wantHost: "node.onion"},
		{name: "matched enabled I2P", host: "node.b32.i2p:8080", i2pAddress: "node.b32.i2p", i2pEnabled: true, wantOverlay: true, wantHost: "node.b32.i2p"},
		{name: "disabled I2P", host: "node.b32.i2p:8080", i2pAddress: "node.b32.i2p", wantHost: "forwarded.example.test:9443"},
		{name: "unset I2P address", host: "node.b32.i2p:8080", i2pEnabled: true, wantHost: "forwarded.example.test:9443"},
		{name: "mismatched I2P host", host: "other.b32.i2p:8080", i2pAddress: "node.b32.i2p", i2pEnabled: true, wantHost: "forwarded.example.test:9443"},
		{name: "unset Tor address", host: "node.onion:8080", wantHost: "forwarded.example.test:9443"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "https://"+tc.host+"/path", nil)
			r.RemoteAddr = "127.0.0.1:12345"
			r.Header.Set("X-Forwarded-Host", "forwarded.example.test:9443")
			r.Header.Set("X-Forwarded-Proto", "https")
			r.Header.Set("X-Forwarded-Port", "9443")
			r.Header.Set("X-Forwarded-Prefix", "/spoofed")
			r = WithOverlayURLContext(r, tc.torAddress, tc.i2pAddress, tc.i2pEnabled)

			overlay, matched := OverlayURLFromRequest(r)
			if matched != tc.wantOverlay {
				t.Fatalf("overlay match = %v, want %v", matched, tc.wantOverlay)
			}
			if matched {
				if overlay.Host != tc.wantHost {
					t.Errorf("overlay host = %q, want %q", overlay.Host, tc.wantHost)
				}
				if overlay.Kind == "tor" || overlay.Kind == "i2p" {
					if proto := GetProtoFromRequest(r); proto != "http" {
						t.Errorf("overlay proto = %q, want http", proto)
					}
					if port := GetPortFromRequest(r); port != "" {
						t.Errorf("overlay port = %q, want empty", port)
					}
					proto, host, port := GetURLVars(r)
					if proto != "http" || host != tc.wantHost || port != "" {
						t.Errorf("overlay URL vars = (%q, %q, %q)", proto, host, port)
					}
					if got := GetBaseURLFromRequest(r); got != config.GetBaseURL() {
						t.Errorf("overlay base path = %q, want configured %q", got, config.GetBaseURL())
					}
					want := "http://" + tc.wantHost + strings.TrimRight(config.GetBaseURL(), "/") + "/resource"
					if config.GetBaseURL() == "/" {
						want = "http://" + tc.wantHost + "/resource"
					}
					if got := BuildURL(r, "/resource"); got != want {
						t.Errorf("overlay BuildURL() = %q, want %q", got, want)
					}
				}
			} else {
				if got := GetHostFromRequest(r); got != tc.wantHost {
					t.Errorf("ordinary host = %q, want %q", got, tc.wantHost)
				}
				if got := GetProtoFromRequest(r); got != "https" {
					t.Errorf("ordinary proto = %q, want https", got)
				}
				if got := GetPortFromRequest(r); got != "9443" {
					t.Errorf("ordinary port = %q, want 9443", got)
				}
			}
		})
	}
}
