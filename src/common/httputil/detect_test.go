package httputil

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/search/src/common/version"
	"github.com/apimgr/search/src/config"
)

func TestTrustedProxyDNSNamesResolveAndRefresh(t *testing.T) {
	oldLookup, oldNow := trustedProxyLookupIP, trustedProxyNow
	trustedProxyDNSMu.Lock()
	oldCache := trustedProxyDNSCache
	trustedProxyDNSCache = make(map[string]trustedProxyDNSResult)
	trustedProxyDNSMu.Unlock()
	defer func() {
		trustedProxyLookupIP, trustedProxyNow = oldLookup, oldNow
		trustedProxyDNSMu.Lock()
		trustedProxyDNSCache = oldCache
		trustedProxyDNSMu.Unlock()
		SetAdditionalTrustedProxies(nil)
	}()

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	trustedProxyNow = func() time.Time { return now }
	lookups := 0
	current := net.ParseIP("203.0.113.10")
	trustedProxyLookupIP = func(context.Context, string) ([]net.IP, error) {
		lookups++
		return []net.IP{current}, nil
	}
	SetAdditionalTrustedProxies([]string{"proxy.example.test"})
	if lookups != 1 {
		t.Fatalf("startup DNS lookups = %d, want 1", lookups)
	}
	if !isTrustedProxy("203.0.113.10:8443") {
		t.Fatal("startup-resolved proxy address was not trusted")
	}

	now = now.Add(trustedProxyDNSRefresh + time.Second)
	current = net.ParseIP("203.0.113.11")
	if isTrustedProxy("203.0.113.10:8443") {
		t.Fatal("stale DNS address remained trusted after refresh interval")
	}
	if !isTrustedProxy("203.0.113.11:8443") {
		t.Fatal("refreshed DNS address was not trusted")
	}
	if lookups != 2 {
		t.Fatalf("DNS lookups after refresh = %d, want 2", lookups)
	}

	trustedProxyLookupIP = func(context.Context, string) ([]net.IP, error) { return nil, errors.New("name unavailable") }
	SetAdditionalTrustedProxies([]string{"unavailable.example.test"})
	if isTrustedProxy("203.0.113.12:8443") {
		t.Fatal("unresolved DNS proxy name trusted an unrelated address")
	}
}

func TestProjectName(t *testing.T) {
	if ProjectName != "search" {
		t.Errorf("ProjectName = %q, want %q", ProjectName, "search")
	}
}

func TestIsOurCliClient(t *testing.T) {
	tests := []struct {
		userAgent string
		want      bool
	}{
		{"search-cli/1.0.0", true},
		{"search-cli/2.0.0 Linux", true},
		{"Mozilla/5.0 Chrome", false},
		{"curl/7.68.0", false},
		{"", false},
	}

	for _, tt := range tests {
		t.Run(tt.userAgent, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("User-Agent", tt.userAgent)
			got := IsOurCliClient(req)
			if got != tt.want {
				t.Errorf("IsOurCliClient() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsTextBrowser(t *testing.T) {
	tests := []struct {
		userAgent string
		want      bool
	}{
		{"Lynx/2.8.9rel.1", true},
		{"w3m/0.5.3", true},
		{"Links (2.21; Linux)", true},
		{"ELinks/0.13.1", true},
		{"Browsh/1.6.4", true},
		{"Mozilla/5.0 Chrome", false},
		{"curl/7.68.0", false},
		{"", false},
	}

	for _, tt := range tests {
		t.Run(tt.userAgent, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("User-Agent", tt.userAgent)
			got := IsTextBrowser(req)
			if got != tt.want {
				t.Errorf("IsTextBrowser() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsHttpTool(t *testing.T) {
	tests := []struct {
		userAgent string
		want      bool
	}{
		{"curl/7.68.0", true},
		{"xh/0.24.0", true},
		{"python-httpx/0.27.0", true},
		{"reqwest/0.12", true},
		{"undici", true},
		{"OkHttp/4.12", true},
		{"PostmanRuntime/7.0", true},
		{"wget/1.21", true},
		{"HTTPie/2.4.0", true},
		{"python-requests/2.25.1", true},
		{"Go-http-client/1.1", true},
		{"axios/0.21.1", true},
		{"node-fetch/2.6.1", true},
		{"insomnia/2021.3.0", true},
		{"Mozilla/5.0 Chrome", false},
		{"Lynx/2.8.9", false},
		{"", false},
	}

	for _, tt := range tests {
		t.Run(tt.userAgent, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("User-Agent", tt.userAgent)
			got := IsHttpTool(req)
			if got != tt.want {
				t.Errorf("IsHttpTool() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsNonInteractiveClient(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("User-Agent", "curl/7.68.0")
	if !IsNonInteractiveClient(req) {
		t.Error("curl should be non-interactive")
	}

	req.Header.Set("User-Agent", "Mozilla/5.0 Chrome")
	if IsNonInteractiveClient(req) {
		t.Error("Chrome should be interactive")
	}

	req.Header.Del("User-Agent")
	if IsNonInteractiveClient(req) {
		t.Error("an empty User-Agent should default to an interactive browser")
	}
}

func TestIsBrowser(t *testing.T) {
	tests := []struct {
		userAgent string
		accept    string
		want      bool
	}{
		{"", "", true},
		{"Mozilla/5.0 Chrome/91.0", "", true},
		{"Mozilla/5.0 Firefox/89.0", "", true},
		{"Mozilla/5.0 Safari/605.1", "", true},
		{"Mozilla/5.0 Edge/91.0", "", true},
		{"Opera/9.80", "", true},
		{"curl/7.68.0", "", false},
		{"search-cli/1.0.0", "", false},
		{"Lynx/2.8.9", "", false},
		{"Unknown Agent", "text/html", true},
		{"Unknown Agent", "application/json", false},
	}

	for _, tt := range tests {
		t.Run(tt.userAgent, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("User-Agent", tt.userAgent)
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			got := IsBrowser(req)
			if got != tt.want {
				t.Errorf("IsBrowser() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestClientTypeString(t *testing.T) {
	tests := []struct {
		ct   ClientType
		want string
	}{
		{ClientTypeUnknown, "unknown"},
		{ClientTypeBrowser, "browser"},
		{ClientTypeTextBrowser, "text_browser"},
		{ClientTypeHttpTool, "http_tool"},
		{ClientTypeOurCLI, "our_cli"},
		{ClientTypeAPI, "api"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := tt.ct.String()
			if got != tt.want {
				t.Errorf("ClientType(%d).String() = %q, want %q", tt.ct, got, tt.want)
			}
		})
	}
}

func TestDetectClientType(t *testing.T) {
	tests := []struct {
		name      string
		userAgent string
		accept    string
		want      ClientType
	}{
		{"our cli", "search-cli/1.0.0", "", ClientTypeOurCLI},
		{"text browser", "Lynx/2.8.9", "", ClientTypeTextBrowser},
		{"http tool", "curl/7.68.0", "", ClientTypeHttpTool},
		{"api client", "Custom Agent", "application/json", ClientTypeAPI},
		{"browser", "Mozilla/5.0 Chrome", "", ClientTypeBrowser},
		{"unknown defaults to browser", "Unknown", "", ClientTypeBrowser},
		{"JSON Accept overrides CLI", "search-cli/1.0.0", "application/json", ClientTypeAPI},
		{"HTML Accept overrides HTTP tool", "curl/7.68.0", "text/html", ClientTypeBrowser},
		{"plain Accept", "Mozilla/5.0", "text/plain", ClientTypePlainText},
		{"JSON sequence is not JSON", "curl/7.68.0", "application/json-seq", ClientTypeHttpTool},
		{"zero-quality JSON is absent", "curl/7.68.0", "application/json;q=0", ClientTypeHttpTool},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("User-Agent", tt.userAgent)
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			got := DetectClientType(req)
			if got != tt.want {
				t.Errorf("DetectClientType() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetPreferredFormat(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		userAgent string
		accept    string
		want      string
	}{
		{"txt extension", version.APIPrefix + "/status.txt", "", "", "text/plain"},
		{"json accept", version.APIPrefix + "/status", "", "application/json", "application/json"},
		{"plain accept", version.APIPrefix + "/status", "", "text/plain", "text/plain"},
		{"html accept", "/page", "", "text/html", "text/html"},
		{"html takes precedence over plain", "/page", "", "text/html, text/plain", "text/html"},
		{"JSON takes precedence over HTML", "/page", "curl/7.68.0", "application/json, text/html", "application/json"},
		{"our cli", version.APIPrefix + "/status", "search-cli/1.0.0", "", "application/json"},
		{"http tool", version.APIPrefix + "/status", "curl/7.68.0", "", "text/plain"},
		{"browser", "/page", "Mozilla/5.0 Chrome", "", "text/html"},
		{"api path without User-Agent", version.APIPrefix + "/status", "", "", "application/json"},
		{"API wildcard falls back to HTTP tool", version.APIPrefix + "/status", "curl/8.0", "*/*", "text/plain"},
		{"API HTML Accept falls back to HTTP tool", version.APIPrefix + "/status", "curl/8.0", "text/html", "text/plain"},
		{"API HTML Accept gives text browser plain text", version.APIPrefix + "/status", "lynx/2.9", "text/html", "text/plain"},
		{"API text browser without Accept gets plain text", version.APIPrefix + "/status", "w3m/0.5", "", "text/plain"},
		{"API JSONP is not JSON", version.APIPrefix + "/status", "curl/8.0", "application/jsonp", "text/plain"},
		{"API zero-quality JSON falls back to HTTP tool", version.APIPrefix + "/status", "curl/8.0", "application/json;q=0", "text/plain"},
		{"API unsupported Accept defaults to JSON for browser", version.APIPrefix + "/status", "Mozilla/5.0 Chrome", "application/json-seq", "application/json"},
		{"API zero-quality text defaults to JSON for browser", version.APIPrefix + "/status", "Mozilla/5.0 Chrome", "text/plain;q=0", "application/json"},
		{"frontend without User-Agent", "/page", "", "", "text/html"},
		{"frontend JSONP is not JSON", "/page", "Mozilla/5.0 Chrome", "application/jsonp", "text/html"},
		{"frontend zero-quality HTML is absent", "/page", "Mozilla/5.0 Chrome", "text/html;q=0", "text/html"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tt.path, nil)
			if tt.userAgent != "" {
				req.Header.Set("User-Agent", tt.userAgent)
			}
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			got := GetPreferredFormat(req)
			if got != tt.want {
				t.Errorf("GetPreferredFormat() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestClientTypeConstants(t *testing.T) {
	// Verify constants have expected values
	if ClientTypeUnknown != 0 {
		t.Errorf("ClientTypeUnknown = %d, want 0", ClientTypeUnknown)
	}
	if ClientTypeBrowser != 1 {
		t.Errorf("ClientTypeBrowser = %d, want 1", ClientTypeBrowser)
	}
}

func TestNormalizeBasePath(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"empty string", "", "/"},
		{"root slash", "/", "/"},
		{"simple path", "/app", "/app"},
		{"trailing slash stripped", "/app/", "/app"},
		{"no leading slash added", "app", "/app"},
		// double leading slash: already starts with "/" so no prefix added, trailing slash stripped
		{"double slash normalized", "//app/", "//app"},
		{"nested path trailing slash stripped", "/app/sub/", "/app/sub"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeBasePath(tt.input)
			if got != tt.want {
				t.Errorf("normalizeBasePath(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestGetProtoFromRequest(t *testing.T) {
	tests := []struct {
		name               string
		forwardedProto     string
		forwardedSsl       string
		tlsConnectionState bool
		want               string
	}{
		{"X-Forwarded-Proto https", "https", "", false, "https"},
		{"X-Forwarded-Proto http", "http", "", false, "http"},
		{"X-Forwarded-Proto uppercase HTTPS", "HTTPS", "", false, "https"},
		{"X-Forwarded-Ssl on", "", "on", false, "https"},
		{"X-Forwarded-Ssl off", "", "off", false, "http"},
		{"TLS connection state set", "", "", true, "https"},
		{"no headers no TLS", "", "", false, "http"},
		// X-Forwarded-Proto takes priority over X-Forwarded-Ssl
		{"X-Forwarded-Proto overrides Ssl", "http", "on", false, "http"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			// Loopback so the trust gate passes for X-Forwarded-* headers
			req.RemoteAddr = "127.0.0.1:1234"
			if tt.forwardedProto != "" {
				req.Header.Set("X-Forwarded-Proto", tt.forwardedProto)
			}
			if tt.forwardedSsl != "" {
				req.Header.Set("X-Forwarded-Ssl", tt.forwardedSsl)
			}
			if tt.tlsConnectionState {
				req.TLS = &tls.ConnectionState{}
			}
			got := GetProtoFromRequest(req)
			if got != tt.want {
				t.Errorf("GetProtoFromRequest() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProxyURLHeadersRejectMalformedValues(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "javascript")
	req.Header.Set("X-Forwarded-Port", "443;evil=1")
	req.Host = "example.com:8443"
	if got := GetProtoFromRequest(req); got != "http" {
		t.Errorf("GetProtoFromRequest() = %q, want http for invalid proxy protocol", got)
	}
	if got := GetPortFromRequest(req); got != "8443" {
		t.Errorf("GetPortFromRequest() = %q, want host port after invalid proxy port", got)
	}
}

func TestGetHostFromRequest(t *testing.T) {
	t.Setenv("DOMAIN", "")
	tests := []struct {
		name               string
		forwardedHost      string
		requestHost        string
		want               string
		wantStaticFallback bool
	}{
		{"X-Forwarded-Host single", "example.com", "", "example.com", false},
		{"X-Forwarded-Host multiple takes first", "example.com, proxy.internal", "", "example.com", false},
		{"X-Forwarded-Host with port", "example.com:8443", "", "example.com:8443", false},
		{name: "rejects loopback host", requestHost: "localhost:8080", wantStaticFallback: true},
		{name: "no headers no host", wantStaticFallback: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			// Loopback so the trust gate passes for X-Forwarded-* headers
			req.RemoteAddr = "127.0.0.1:1234"
			if tt.forwardedHost != "" {
				req.Header.Set("X-Forwarded-Host", tt.forwardedHost)
			}
			// httptest.NewRequest sets r.Host from the URL; override it explicitly
			req.Host = tt.requestHost
			got := GetHostFromRequest(req)
			want := tt.want
			if tt.wantStaticFallback {
				want = GetFQDN(config.ProjectName, learningDevelopmentMode())
			}
			if got != want {
				t.Errorf("GetHostFromRequest() = %q, want %q", got, want)
			}
		})
	}
}

func TestGetHostFromRequestFallsBackToStaticFQDN(t *testing.T) {
	t.Setenv("DOMAIN", "")
	originalHostname := fqdnOSHostname
	fqdnOSHostname = func() (string, error) { return "static.example.com", nil }
	t.Cleanup(func() { fqdnOSHostname = originalHostname })

	request := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
	request.RemoteAddr = "198.51.100.9:1234"
	request.Host = "localhost"
	request.Header.Set("X-Forwarded-Host", "attacker.example.net")
	if got, want := GetHostFromRequest(request), "static.example.com"; got != want {
		t.Fatalf("GetHostFromRequest() = %q, want static FQDN %q", got, want)
	}
}

func TestGetHostFromRequestEnforcesDomainAllowlist(t *testing.T) {
	t.Setenv("DOMAIN", "example.com,api.example.com")
	tests := []struct {
		name          string
		remoteAddr    string
		forwardedHost string
		requestHost   string
		want          string
	}{
		{
			name:        "exact configured host",
			remoteAddr:  "198.51.100.9:1234",
			requestHost: "api.example.com",
			want:        "api.example.com",
		},
		{
			name:        "inferred configured wildcard",
			remoteAddr:  "198.51.100.9:1234",
			requestHost: "assets.example.com",
			want:        "assets.example.com",
		},
		{
			name:        "unlisted host falls back to primary domain",
			remoteAddr:  "198.51.100.9:1234",
			requestHost: "attacker.example.net",
			want:        "example.com",
		},
		{
			name:          "untrusted proxy header is ignored",
			remoteAddr:    "198.51.100.9:1234",
			forwardedHost: "attacker.example.net",
			requestHost:   "api.example.com",
			want:          "api.example.com",
		},
		{
			name:          "trusted proxy host takes precedence",
			remoteAddr:    "127.0.0.1:1234",
			forwardedHost: "proxy.example.net:8443",
			requestHost:   "example.com",
			want:          "proxy.example.net:8443",
		},
		{
			name:          "invalid trusted host falls back to allowlisted request host",
			remoteAddr:    "127.0.0.1:1234",
			forwardedHost: "attacker.example.net/path",
			requestHost:   "api.example.com",
			want:          "api.example.com",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
			request.RemoteAddr = test.remoteAddr
			request.Host = test.requestHost
			if test.forwardedHost != "" {
				request.Header.Set("X-Forwarded-Host", test.forwardedHost)
			}
			if got := GetHostFromRequest(request); got != test.want {
				t.Errorf("GetHostFromRequest() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestGetHostFromRequestWildcardRequiresEveryDomainToShareBase(t *testing.T) {
	tests := []struct {
		name   string
		domain string
	}{
		{name: "mixed bases", domain: "example.com,other.net"},
		{name: "malformed configured entry", domain: "example.com,bad/path"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("DOMAIN", test.domain)
			request := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
			request.RemoteAddr = "198.51.100.9:1234"
			request.Host = "assets.example.com"
			if got, want := GetHostFromRequest(request), "example.com"; got != want {
				t.Errorf("GetHostFromRequest() = %q, want %q", got, want)
			}
		})
	}
}

func TestBuildURLUsesRelativePathWhenHostIsUnresolved(t *testing.T) {
	t.Setenv("DOMAIN", "")
	request := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
	request.Host = "localhost:8080"
	if got := BuildURL(request, "/resource"); got != "/resource" {
		t.Fatalf("BuildURL() = %q, want relative resource path", got)
	}
	if got, ok := BuildAbsoluteURL(request, "/resource"); ok || got != "" {
		t.Fatalf("BuildAbsoluteURL() = (%q, %t), want empty and false", got, ok)
	}
}

func TestBuildAbsoluteURLUsesResolvedHost(t *testing.T) {
	t.Setenv("DOMAIN", "search.example")
	request := httptest.NewRequest(http.MethodGet, "https://search.example/", nil)
	got, ok := BuildAbsoluteURL(request, "/resource")
	if !ok || got != "https://search.example/resource" {
		t.Fatalf("BuildAbsoluteURL() = (%q, %t), want absolute resolved URL", got, ok)
	}
}

func TestBuildURLBracketsIPv6Host(t *testing.T) {
	t.Setenv("DOMAIN", "")
	request := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
	request.Host = "[2001:db8::1]"
	if got, want := BuildURL(request, "/resource"), "http://[2001:db8::1]/resource"; got != want {
		t.Fatalf("BuildURL() = %q, want %q", got, want)
	}
}

func TestGetPortFromRequest(t *testing.T) {
	tests := []struct {
		name           string
		forwardedPort  string
		forwardedProto string
		forwardedHost  string
		requestHost    string
		want           string
	}{
		{"X-Forwarded-Port explicit", "8443", "", "", "", "8443"},
		{"port extracted from host header", "", "", "", "example.com:9090", "9090"},
		// no port in host, no TLS → proto defaults to http → port 80
		{"default port for http", "", "", "", "example.com", "80"},
		// no port in host, X-Forwarded-Proto https → port 443
		{"default port for https", "", "https", "", "example.com", "443"},
		// X-Forwarded-Port takes priority over everything
		{"forwarded port overrides host port", "8080", "", "", "example.com:9090", "8080"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			// Loopback so the trust gate passes for X-Forwarded-* headers
			req.RemoteAddr = "127.0.0.1:1234"
			if tt.forwardedPort != "" {
				req.Header.Set("X-Forwarded-Port", tt.forwardedPort)
			}
			if tt.forwardedProto != "" {
				req.Header.Set("X-Forwarded-Proto", tt.forwardedProto)
			}
			if tt.forwardedHost != "" {
				req.Header.Set("X-Forwarded-Host", tt.forwardedHost)
			}
			req.Host = tt.requestHost
			got := GetPortFromRequest(req)
			if got != tt.want {
				t.Errorf("GetPortFromRequest() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetURLVarsUsesForwardedPortBeforeForwardedHostPort(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://internal.example.test/path", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	request.Header.Set("X-Forwarded-Host", "public.example.test:9090")
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-Port", "8443")
	proto, host, port := GetURLVars(request)
	if proto != "https" || host != "public.example.test" || port != "8443" {
		t.Fatalf("GetURLVars() = (%q, %q, %q), want (https, public.example.test, 8443)", proto, host, port)
	}
}

func TestGetBaseURLFromRequest(t *testing.T) {
	tests := []struct {
		name            string
		forwardedPrefix string
		forwardedPath   string
		scriptName      string
		want            string
	}{
		{"X-Forwarded-Prefix used first", "/myapp", "/other", "/alt", "/myapp"},
		{"X-Forwarded-Path used when no prefix", "", "/myapp", "/alt", "/myapp"},
		{"X-Script-Name used as fallback", "", "", "/myapp", "/myapp"},
		// trailing slash on prefix is normalized away
		{"prefix trailing slash stripped", "/myapp/", "", "", "/myapp"},
		// no headers: falls back to config.GetBaseURL()
		{"no headers falls back to config", "", "", "", "/"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Reset config override to "/" so the fallback is predictable
			config.SetBaseURLOverride("/")
			req := httptest.NewRequest("GET", "/", nil)
			// Loopback so the trust gate passes for X-Forwarded-* headers
			req.RemoteAddr = "127.0.0.1:1234"
			if tt.forwardedPrefix != "" {
				req.Header.Set("X-Forwarded-Prefix", tt.forwardedPrefix)
			}
			if tt.forwardedPath != "" {
				req.Header.Set("X-Forwarded-Path", tt.forwardedPath)
			}
			if tt.scriptName != "" {
				req.Header.Set("X-Script-Name", tt.scriptName)
			}
			got := GetBaseURLFromRequest(req)
			if got != tt.want {
				t.Errorf("GetBaseURLFromRequest() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildFullURL(t *testing.T) {
	tests := []struct {
		name            string
		forwardedProto  string
		forwardedHost   string
		forwardedPort   string
		forwardedPrefix string
		requestHost     string
		path            string
		want            string
	}{
		{
			name:        "plain http localhost with port",
			requestHost: "localhost:8080",
			path:        "/search",
			want:        "/search",
		},
		{
			name:           "https via forwarded headers default port omitted",
			forwardedProto: "https",
			forwardedHost:  "example.com",
			forwardedPort:  "443",
			path:           "/search",
			want:           "https://example.com/search",
		},
		{
			name:           "http default port 80 omitted from host",
			forwardedProto: "http",
			forwardedHost:  "example.com",
			forwardedPort:  "80",
			path:           "/search",
			want:           "http://example.com/search",
		},
		{
			name:            "base path prepended to path",
			requestHost:     "host",
			forwardedPrefix: "/app",
			path:            "/results",
			want:            "http://host/app/results",
		},
		{
			name:           "non-default https port kept in host",
			forwardedProto: "https",
			forwardedHost:  "example.com:8443",
			forwardedPort:  "8443",
			path:           "/search",
			want:           "https://example.com:8443/search",
		},
		{
			name:        "path without leading slash gets one added",
			requestHost: "localhost:9000",
			path:        "search",
			want:        "/search",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Reset config base URL so no stored state bleeds between sub-tests
			config.SetBaseURLOverride("/")
			req := httptest.NewRequest("GET", "/", nil)
			// Loopback so the trust gate passes for X-Forwarded-* headers
			req.RemoteAddr = "127.0.0.1:1234"
			if tt.forwardedProto != "" {
				req.Header.Set("X-Forwarded-Proto", tt.forwardedProto)
			}
			if tt.forwardedHost != "" {
				req.Header.Set("X-Forwarded-Host", tt.forwardedHost)
			}
			if tt.forwardedPort != "" {
				req.Header.Set("X-Forwarded-Port", tt.forwardedPort)
			}
			if tt.forwardedPrefix != "" {
				req.Header.Set("X-Forwarded-Prefix", tt.forwardedPrefix)
			}
			if tt.requestHost != "" {
				req.Host = tt.requestHost
			}
			got := BuildFullURL(req, tt.path)
			if got != tt.want {
				t.Errorf("BuildFullURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

// isTrustedProxy: covers IP-without-port, invalid IP, untrusted public IP,
// and the additional-proxies path (via SetAdditionalTrustedProxies).

func TestIsTrustedProxy(t *testing.T) {
	SetAdditionalTrustedProxies(nil)
	defer SetAdditionalTrustedProxies(nil)

	tests := []struct {
		name       string
		remoteAddr string
		want       bool
	}{
		{"loopback with port", "127.0.0.1:1234", true},
		{"loopback without port", "127.0.0.1", true},
		{"RFC1918 10.x with port", "10.0.0.1:80", true},
		{"RFC1918 172.16.x with port", "172.16.5.1:443", true},
		{"RFC1918 192.168.x with port", "192.168.100.1:8080", true},
		{"IPv6 loopback bracketed", "[::1]:1234", true},
		{"public IP is untrusted", "8.8.8.8:1234", false},
		{"another public IP", "1.1.1.1:53", false},
		{"unparseable IP segment", "not-an-ip:9999", false},
		{"completely unparseable", "garbage", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isTrustedProxy(tt.remoteAddr)
			if got != tt.want {
				t.Errorf("isTrustedProxy(%q) = %v, want %v", tt.remoteAddr, got, tt.want)
			}
		})
	}
}

// SetAdditionalTrustedProxies: covers CIDR, plain IPv4, plain IPv6,
// empty-string skipping, invalid-entry skipping, and nil clearing.

func TestSetAdditionalTrustedProxies(t *testing.T) {
	defer SetAdditionalTrustedProxies(nil)

	tests := []struct {
		name       string
		additional []string
		checkAddr  string
		want       bool
	}{
		{
			name:       "plain IPv4 /32 expansion trusted",
			additional: []string{"198.51.100.1"},
			checkAddr:  "198.51.100.1:1234",
			want:       true,
		},
		{
			name:       "plain IPv4 not matching another IP",
			additional: []string{"198.51.100.1"},
			checkAddr:  "198.51.100.2:1234",
			want:       false,
		},
		{
			name:       "CIDR range trusted",
			additional: []string{"203.0.113.0/24"},
			checkAddr:  "203.0.113.42:1234",
			want:       true,
		},
		{
			name:       "CIDR range does not trust outside IP",
			additional: []string{"203.0.113.0/24"},
			checkAddr:  "203.0.114.1:1234",
			want:       false,
		},
		{
			name:       "plain IPv6 /128 expansion trusted",
			additional: []string{"2001:db8::1"},
			checkAddr:  "[2001:db8::1]:1234",
			want:       true,
		},
		{
			name:       "empty string in list skipped, valid entry still works",
			additional: []string{"", "203.0.113.0/24"},
			checkAddr:  "203.0.113.1:1234",
			want:       true,
		},
		{
			name:       "invalid entry ignored, valid entry still works",
			additional: []string{"not-valid-!!!", "203.0.113.0/24"},
			checkAddr:  "203.0.113.1:1234",
			want:       true,
		},
		{
			name:       "nil clears additional list",
			additional: nil,
			checkAddr:  "203.0.113.1:1234",
			want:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			SetAdditionalTrustedProxies(tt.additional)
			got := isTrustedProxy(tt.checkAddr)
			if got != tt.want {
				t.Errorf("isTrustedProxy(%q) with additional=%v = %v, want %v",
					tt.checkAddr, tt.additional, got, tt.want)
			}
		})
	}
}

// GetClientIP: covers all header-priority branches and the untrusted-proxy path.

func TestGetClientIP(t *testing.T) {
	SetTrustedProxySettings([]string{"203.0.113.0/24"}, "auto", "192.0.2.5:8080")
	defer SetTrustedProxySettings(nil, "auto", "")

	tests := []struct {
		name           string
		remoteAddr     string
		headers        map[string][]string
		clientIPHeader string
		want           string
	}{
		{name: "untrusted peer ignores headers", remoteAddr: "8.8.8.8:1234", headers: map[string][]string{"X-Real-IP": {"1.2.3.4"}}, want: "8.8.8.8"},
		{name: "configured listen subnet is trusted", remoteAddr: "192.0.2.9:1234", headers: map[string][]string{"CF-Connecting-IP": {"[2001:DB8::1]:443"}}, want: "2001:db8::1"},
		{name: "walks from nearest hop and skips trusted proxy", remoteAddr: "203.0.113.8:1234", headers: map[string][]string{"X-Forwarded-For": {"198.51.100.7, 203.0.113.9"}}, want: "198.51.100.7"},
		{name: "joins multiple XFF header fields in order", remoteAddr: "203.0.113.8:1234", headers: map[string][]string{"X-Forwarded-For": {"198.51.100.7", "203.0.113.9"}}, want: "198.51.100.7"},
		{name: "stops on invalid hop and uses nearest valid hop to its right", remoteAddr: "203.0.113.8:1234", headers: map[string][]string{"X-Forwarded-For": {"198.51.100.7, unknown, 203.0.113.9"}}, want: "203.0.113.9"},
		{name: "invalid rightmost hop falls back to TCP peer", remoteAddr: "203.0.113.8:1234", headers: map[string][]string{"X-Forwarded-For": {"_hidden"}}, want: "203.0.113.8"},
		{name: "all trusted hops return leftmost", remoteAddr: "203.0.113.8:1234", headers: map[string][]string{"X-Forwarded-For": {"10.0.0.1, 203.0.113.9"}}, want: "10.0.0.1"},
		{name: "Forwarded IPv6 chain", remoteAddr: "203.0.113.8:1234", headers: map[string][]string{"Forwarded": {`for="[2001:db8::1]:4711";proto=https, for=203.0.113.9`}}, want: "2001:db8::1"},
		{name: "auto prefers XFF over other present headers", remoteAddr: "127.0.0.1:1234", headers: map[string][]string{"X-Forwarded-For": {"198.51.100.7"}, "CF-Connecting-IP": {"198.51.100.8"}}, want: "198.51.100.7"},
		{name: "invalid single-value source falls through in auto mode", remoteAddr: "127.0.0.1:1234", headers: map[string][]string{"CF-Connecting-IP": {"unknown"}, "True-Client-IP": {"198.51.100.8"}}, want: "198.51.100.8"},
		{name: "mapped IPv4 peer is normalized before trust", remoteAddr: "[::ffff:127.0.0.1]:1234", headers: map[string][]string{"X-Real-IP": {"::ffff:192.0.2.4"}}, want: "192.0.2.4"},
		{name: "pinned header selects only configured source", remoteAddr: "127.0.0.1:1234", headers: map[string][]string{"X-Forwarded-For": {"198.51.100.7"}, "CF-Connecting-IP": {"198.51.100.8"}}, clientIPHeader: "cf-connecting-ip", want: "198.51.100.8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			header := tt.clientIPHeader
			if header == "" {
				header = "auto"
			}
			SetTrustedProxySettings([]string{"203.0.113.0/24"}, header, "192.0.2.5:8080")
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tt.remoteAddr
			for name, values := range tt.headers {
				for _, value := range values {
					req.Header.Add(name, value)
				}
			}
			if got := GetClientIP(req); got != tt.want {
				t.Errorf("GetClientIP() = %q, want %q", got, tt.want)
			}
		})
	}

	SetTrustedProxySettings([]string{"203.0.113.0/24"}, "auto", "")
	request := httptest.NewRequest("GET", "/", nil)
	request.RemoteAddr = "203.0.113.8:1234"
	request.Header.Set("X-Forwarded-For", "10.0.0.1,"+strings.Repeat("203.0.113.9,", 31)+"203.0.113.7")
	if got := GetClientIP(request); got != "203.0.113.9" {
		t.Errorf("GetClientIP() with capped chain = %q, want leftmost retained hop 203.0.113.9", got)
	}
}

// parseForwardedProto: covers RFC 7239 Forwarded header parsing.

func TestParseForwardedProto(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"https value", "for=10.0.0.1; proto=https", "https"},
		{"http value", "for=10.0.0.1; proto=http", "http"},
		{"quoted value", `for=10.0.0.1; proto="https"`, "https"},
		{"proto appears first", "proto=https; for=10.0.0.1", "https"},
		{"uppercase PROTO key", "for=10.0.0.1; PROTO=https", "https"},
		{"mixed-case Proto key", "for=10.0.0.1; Proto=https", "https"},
		{"no proto field", "for=10.0.0.1; host=example.com", ""},
		{"empty string", "", ""},
		{"for only no proto", "for=10.0.0.1", ""},
		{"whitespace around equals", "for=1.2.3.4; proto=https", "https"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseForwardedProto(tt.input)
			if got != tt.want {
				t.Errorf("parseForwardedProto(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// GetProtoFromRequest: covers X-Forwarded-Protocol, X-Url-Scheme, X-Scheme,
// and the RFC 7239 Forwarded header path (all from trusted proxy).
// Also covers the untrusted-proxy fallback (headers must be ignored).

func TestGetProtoFromRequestAlternateHeaders(t *testing.T) {
	tests := []struct {
		name               string
		xForwardedProtocol string
		xUrlScheme         string
		xScheme            string
		forwarded          string
		want               string
	}{
		{"X-Forwarded-Protocol https", "https", "", "", "", "https"},
		{"X-Forwarded-Protocol http", "http", "", "", "", "http"},
		{"X-Forwarded-Protocol uppercase HTTPS", "HTTPS", "", "", "", "https"},
		{"X-Url-Scheme https", "", "https", "", "", "https"},
		{"X-Scheme https", "", "", "https", "", "https"},
		{"Forwarded header proto=https", "", "", "", "for=10.0.0.1; proto=https", "https"},
		{"Forwarded header proto=http", "", "", "", "proto=http; for=10.0.0.1", "http"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			// Loopback: trusted proxy, so headers are honored
			req.RemoteAddr = "127.0.0.1:1234"
			if tt.xForwardedProtocol != "" {
				req.Header.Set("X-Forwarded-Protocol", tt.xForwardedProtocol)
			}
			if tt.xUrlScheme != "" {
				req.Header.Set("X-Url-Scheme", tt.xUrlScheme)
			}
			if tt.xScheme != "" {
				req.Header.Set("X-Scheme", tt.xScheme)
			}
			if tt.forwarded != "" {
				req.Header.Set("Forwarded", tt.forwarded)
			}
			got := GetProtoFromRequest(req)
			if got != tt.want {
				t.Errorf("GetProtoFromRequest() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetProtoFromRequestUntrustedProxyIgnored(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	// Public IP: untrusted — X-Forwarded-Proto must be ignored
	req.RemoteAddr = "8.8.8.8:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Protocol", "https")
	req.Header.Set("X-Forwarded-Ssl", "on")
	got := GetProtoFromRequest(req)
	if got != "http" {
		t.Errorf("GetProtoFromRequest() from untrusted proxy = %q, want 'http'", got)
	}
}

// GetHostFromRequest: covers X-Real-Host and X-Original-Host branches,
// plus untrusted-proxy suppression.

func TestGetHostFromRequestAdditionalHeaders(t *testing.T) {
	tests := []struct {
		name          string
		remoteAddr    string
		xRealHost     string
		xOriginalHost string
		requestHost   string
		want          string
	}{
		{
			name:       "trusted proxy — X-Real-Host used when no X-Forwarded-Host",
			remoteAddr: "127.0.0.1:1234",
			xRealHost:  "realhost.example.com",
			want:       "realhost.example.com",
		},
		{
			name:          "trusted proxy — X-Original-Host used as last-resort forwarded",
			remoteAddr:    "127.0.0.1:1234",
			xOriginalHost: "originalhost.example.com",
			want:          "originalhost.example.com",
		},
		{
			name:          "trusted proxy — X-Real-Host takes priority over X-Original-Host",
			remoteAddr:    "127.0.0.1:1234",
			xRealHost:     "realhost.example.com",
			xOriginalHost: "original.example.com",
			want:          "realhost.example.com",
		},
		{
			name:        "untrusted proxy — X-Real-Host ignored, falls back to r.Host",
			remoteAddr:  "8.8.8.8:1234",
			xRealHost:   "injected.evil.com",
			requestHost: "legitimate.example.com",
			want:        "legitimate.example.com",
		},
		{
			name:          "untrusted proxy — X-Original-Host ignored",
			remoteAddr:    "8.8.8.8:1234",
			xOriginalHost: "injected.evil.com",
			requestHost:   "real.example.com",
			want:          "real.example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tt.remoteAddr
			if tt.xRealHost != "" {
				req.Header.Set("X-Real-Host", tt.xRealHost)
			}
			if tt.xOriginalHost != "" {
				req.Header.Set("X-Original-Host", tt.xOriginalHost)
			}
			req.Host = tt.requestHost
			got := GetHostFromRequest(req)
			if got != tt.want {
				t.Errorf("GetHostFromRequest() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetProtoAndPortFromAdditionalTrustedProxyHeaders(t *testing.T) {
	tests := []struct {
		name       string
		remoteAddr string
		frontEnd   string
		realPort   string
		wantProto  string
		wantPort   string
	}{
		{
			name:       "trusted Microsoft HTTPS and nginx port",
			remoteAddr: "127.0.0.1:1234", frontEnd: "On", realPort: "8443",
			wantProto: "https", wantPort: "8443",
		},
		{
			name:       "untrusted forwarded compatibility headers ignored",
			remoteAddr: "8.8.8.8:1234", frontEnd: "on", realPort: "8443",
			wantProto: "http", wantPort: "80",
		},
		{
			name:       "trusted Front-End-Https off",
			remoteAddr: "127.0.0.1:1234", frontEnd: "off", wantProto: "http", wantPort: "80",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "http://example.test/path", nil)
			request.RemoteAddr = test.remoteAddr
			if test.frontEnd != "" {
				request.Header.Set("Front-End-Https", test.frontEnd)
			}
			if test.realPort != "" {
				request.Header.Set("X-Real-Port", test.realPort)
			}
			if got := GetProtoFromRequest(request); got != test.wantProto {
				t.Errorf("GetProtoFromRequest() = %q, want %q", got, test.wantProto)
			}
			if got := GetPortFromRequest(request); got != test.wantPort {
				t.Errorf("GetPortFromRequest() = %q, want %q", got, test.wantPort)
			}
		})
	}
}

// IsTextBrowser: covers the remaining browser tokens (carbonyl, netsurf).

func TestIsTextBrowserAdditionalAgents(t *testing.T) {
	tests := []struct {
		name      string
		userAgent string
		want      bool
	}{
		{"Carbonyl", "carbonyl/0.1.0", true},
		{"NetSurf", "NetSurf/3.10 (Linux; x86_64)", true},
		{"Links slash format", "Links/2.21 (Linux 5.4.0)", true},
		{"paw http tool is not text browser", "paw/3.4.0", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("User-Agent", tt.userAgent)
			got := IsTextBrowser(req)
			if got != tt.want {
				t.Errorf("IsTextBrowser(%q) = %v, want %v", tt.userAgent, got, tt.want)
			}
		})
	}
}

// GetClientIP: verify additional-proxy CIDR honors X-Forwarded-For.

func TestGetClientIPWithAdditionalTrustedProxy(t *testing.T) {
	SetAdditionalTrustedProxies([]string{"203.0.113.0/24"})
	defer SetAdditionalTrustedProxies(nil)

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "203.0.113.5:1234"
	req.Header.Set("X-Real-IP", "1.2.3.4")

	got := GetClientIP(req)
	if got != "1.2.3.4" {
		t.Errorf("GetClientIP() from configured additional proxy = %q, want '1.2.3.4'", got)
	}
}
