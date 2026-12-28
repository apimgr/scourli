package server

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

// coverage2_test.go targets functions that were at 0 % or low coverage after
// the initial coverage run: banner sub-variants, well-known catchall, llms.txt,
// server status/config handlers, mapHTTPStatusToCode, certFileMatchesFQDN,
// isTrustedProxy additional branches, and validateNotPrivateProxy.

// ---------- banner.go (sub-variants) ----------

// TestPrintBannerCompact calls printBannerCompact directly for
// the 60-79-column compact code path that PrintBanner delegates to.
// Verifies it does not panic under all BannerInfo combinations.
func TestPrintBannerCompact(t *testing.T) {
	tests := []struct {
		name string
		info *BannerInfo
	}{
		{
			"empty appname defaults to Search",
			&BannerInfo{Version: "1.0.0", Mode: "production", ListenAddr: "0.0.0.0:8080"},
		},
		{
			"https addr only",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "production",
				HTTPSAddr: "https://example.com", IsHTTPS: true, ListenAddr: "0.0.0.0:443",
			},
		},
		{
			"http addr only",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "development",
				HTTPAddr: "http://localhost:8080", ListenAddr: "0.0.0.0:8080",
			},
		},
		{
			"both https and http dual-port",
			&BannerInfo{
				AppName: "Scourli", Version: "2.0.0", Mode: "production",
				HTTPSAddr: "https://example.com", HTTPAddr: "http://example.com",
				HTTPSPort: 443, HTTPPort: 80, IsHTTPS: true, ListenAddr: "0.0.0.0:80",
			},
		},
		{
			"tor addr set",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "production",
				TorAddr: "http://abc.onion", ListenAddr: "0.0.0.0:8080",
			},
		},
		{
			"dev mode",
			&BannerInfo{
				AppName: "App", Version: "dev", Mode: "development",
				Debug: true, ListenAddr: "0.0.0.0:8080",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("printBannerCompact panicked: %v", r)
				}
			}()
			printBannerCompact(tt.info)
		})
	}
}

// TestPrintBannerMinimal calls printBannerMinimal directly for
// the 40-59-column minimal code path.
func TestPrintBannerMinimal(t *testing.T) {
	tests := []struct {
		name string
		info *BannerInfo
	}{
		{
			"no addr",
			&BannerInfo{AppName: "Scourli", Version: "1.0.0", Mode: "production", ListenAddr: "0.0.0.0:8080"},
		},
		{
			"https addr — primaryURLHost returns https",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "production",
				HTTPSAddr: "https://example.com", ListenAddr: "0.0.0.0:443",
			},
		},
		{
			"http addr only — primaryURLHost returns http",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "development",
				HTTPAddr: "http://localhost:8080", ListenAddr: "0.0.0.0:8080",
			},
		},
		{
			"empty appname",
			&BannerInfo{Version: "1.0.0", Mode: "production", ListenAddr: "0.0.0.0:8080"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("printBannerMinimal panicked: %v", r)
				}
			}()
			printBannerMinimal(tt.info)
		})
	}
}

// TestPrintBannerMicro calls printBannerMicro directly for
// the <40-column single-line path.
func TestPrintBannerMicro(t *testing.T) {
	tests := []struct {
		name string
		info *BannerInfo
	}{
		{
			"with https addr — prints addr",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "production",
				HTTPSAddr: "https://example.com", ListenAddr: "0.0.0.0:443",
			},
		},
		{
			"no addr — prints appname only",
			&BannerInfo{AppName: "Scourli", Version: "1.0.0", Mode: "production", ListenAddr: "0.0.0.0:8080"},
		},
		{
			"empty appname defaults to Search",
			&BannerInfo{Version: "1.0.0", Mode: "production", ListenAddr: "0.0.0.0:8080"},
		},
		{
			"http addr only",
			&BannerInfo{
				AppName: "App", Version: "dev", Mode: "development",
				HTTPAddr: "http://localhost:8080", ListenAddr: "0.0.0.0:8080",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("printBannerMicro panicked: %v", r)
				}
			}()
			printBannerMicro(tt.info)
		})
	}
}

// TestPrintBannerPlain calls printBannerPlain directly for the
// NO_COLOR / TERM=dumb plain-text path.
func TestPrintBannerPlain(t *testing.T) {
	tests := []struct {
		name string
		info *BannerInfo
	}{
		{
			"http only plain",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "production",
				HTTPAddr: "http://localhost:8080", ListenAddr: "0.0.0.0:8080",
			},
		},
		{
			"https only plain",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "production",
				HTTPSAddr: "https://example.com", IsHTTPS: true, ListenAddr: "0.0.0.0:443",
			},
		},
		{
			"dual-port plain",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "production",
				HTTPSAddr: "https://example.com", HTTPAddr: "http://example.com",
				HTTPSPort: 443, HTTPPort: 80, IsHTTPS: true, ListenAddr: "0.0.0.0:80",
			},
		},
		{
			"tor plain",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "production",
				TorAddr: "http://abc.onion", ListenAddr: "0.0.0.0:8080",
			},
		},
		{
			"empty appname defaults to Search",
			&BannerInfo{Version: "1.0.0", Mode: "production", ListenAddr: "0.0.0.0:8080"},
		},
		{
			"is-https sets proto in listen line",
			&BannerInfo{
				AppName: "Scourli", Version: "1.0.0", Mode: "production",
				IsHTTPS: true, ListenAddr: "0.0.0.0:443",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("printBannerPlain panicked: %v", r)
				}
			}()
			printBannerPlain(tt.info)
		})
	}
}

// ---------- banner.go – primaryURLHost ----------

// TestPrimaryURLHost verifies the HTTPS-over-HTTP preference logic and the
// fallback to empty string when neither address is set.
func TestPrimaryURLHost(t *testing.T) {
	tests := []struct {
		name      string
		httpsAddr string
		httpAddr  string
		want      string
	}{
		{"https preferred over http", "https://example.com", "http://example.com", "https://example.com"},
		{"http only", "", "http://localhost:8080", "http://localhost:8080"},
		{"neither set returns empty", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := &BannerInfo{HTTPSAddr: tt.httpsAddr, HTTPAddr: tt.httpAddr}
			got := primaryURLHost(info)
			if got != tt.want {
				t.Errorf("primaryURLHost() = %q, want %q", got, tt.want)
			}
		})
	}
}

// ---------- wellknown.go ----------

// TestHandleWellKnownCatchAll_Methods covers the method-gating logic:
// GET/HEAD receive 404; non-GET/HEAD methods receive 405 with Allow header.
func TestHandleWellKnownCatchAll_Methods(t *testing.T) {
	s := newTestServer(t)
	tests := []struct {
		name       string
		method     string
		wantStatus int
		wantAllow  bool
	}{
		{"GET returns 404", http.MethodGet, http.StatusNotFound, false},
		{"HEAD returns 404", http.MethodHead, http.StatusNotFound, false},
		{"POST returns 405", http.MethodPost, http.StatusMethodNotAllowed, true},
		{"PUT returns 405", http.MethodPut, http.StatusMethodNotAllowed, true},
		{"DELETE returns 405", http.MethodDelete, http.StatusMethodNotAllowed, true},
		{"PATCH returns 405", http.MethodPatch, http.StatusMethodNotAllowed, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/.well-known/some-resource", nil)
			rec := httptest.NewRecorder()
			s.handleWellKnownCatchAll(rec, req)
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			allow := rec.Header().Get("Allow")
			if tt.wantAllow && allow == "" {
				t.Error("expected Allow header for 405 response")
			}
			if !tt.wantAllow && allow != "" {
				t.Errorf("unexpected Allow header %q for non-405 response", allow)
			}
		})
	}
}

// ---------- wellknown.go – handleLlmsTxt ----------

// TestHandleLlmsTxt confirms the handler returns 200, the correct content type,
// and the Cache-Control header.
func TestHandleLlmsTxt(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/llms.txt", nil)
	rec := httptest.NewRecorder()

	s.handleLlmsTxt(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("handleLlmsTxt status = %d, want 200", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
	cc := rec.Header().Get("Cache-Control")
	if cc == "" {
		t.Error("handleLlmsTxt: expected Cache-Control header")
	}
	body := rec.Body.String()
	if !strings.Contains(body, "## API") {
		t.Errorf("handleLlmsTxt: body does not contain '## API' section; got:\n%s", body)
	}
}

func TestHandleLlmsTxtUsesStaticFQDNFallback(t *testing.T) {
	t.Setenv("DOMAIN", "llms.example.com")
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/llms.txt", nil)
	request.Host = "localhost"
	response := httptest.NewRecorder()
	s.handleLlmsTxt(response, request)
	body := response.Body.String()
	if !strings.Contains(body, "Base URL: http://llms.example.com/api/v1") ||
		!strings.Contains(body, "MCP: http://llms.example.com/mcp") ||
		strings.Contains(body, "localhost") {
		t.Errorf("llms.txt did not use the static FQDN fallback: %s", body)
	}
	if strings.Contains(body, "Source:") {
		t.Error("llms.txt emitted an undocumented hardcoded source URL")
	}
}

// TestHandleLlmsTxt_WithTagline exercises the tagline branch (non-empty Tagline)
// by temporarily setting the shared server's Branding.Tagline field and
// restoring it after the test to avoid mutating global state permanently.
func TestHandleLlmsTxt_WithTagline(t *testing.T) {
	s := newTestServer(t)
	origTagline := s.config.Branding.Tagline
	t.Cleanup(func() { s.config.Branding.Tagline = origTagline })
	s.config.Branding.Tagline = "Privacy-first search"

	req := httptest.NewRequest(http.MethodGet, "/llms.txt", nil)
	rec := httptest.NewRecorder()
	s.handleLlmsTxt(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("handleLlmsTxt (tagline) status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Privacy-first search") {
		t.Error("handleLlmsTxt: tagline not present in output")
	}
}

func TestLlmsTxtUsesListedRouteRegistryEntries(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/llms.txt", nil)
	rec := httptest.NewRecorder()
	s.handleLlmsTxt(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "- GET /search - ") {
		t.Fatal("llms.txt is missing the public search route from the registry")
	}
	if strings.Contains(body, "- GET /server/config - ") {
		t.Fatal("llms.txt exposes an operator-only route")
	}
}

func TestLlmsTxtLocalizesRouteSummaries(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/llms.txt?lang=es", nil)
	rec := httptest.NewRecorder()
	s.handleLlmsTxt(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "- GET /search - ") || strings.Contains(body, "- GET /search - Search") {
		t.Fatalf("llms.txt did not localize the route summary: %s", body)
	}
}

func TestHandleLlmsTxtHonorsOptionsAndSanitizesCustomSections(t *testing.T) {
	s := newTestServer(t)
	s.config.Web.LLMS.IncludeEndpoints = false
	s.config.Web.LLMS.IncludeSchemas = true
	s.config.Web.LLMS.CustomSections = []config.LLMSCustomSection{{
		Title:   "Reference",
		Content: `Read [docs](https://example.test/docs), not [unsafe](javascript:alert(1)). <script>alert(1)</script>`,
	}}
	s.config.Server.Contact.General.Email = "api@example.test"
	s.config.Server.Contact.Security.Email = "security@example.test"
	req := httptest.NewRequest(http.MethodGet, "/llms.txt?lang=es", nil)
	rec := httptest.NewRecorder()
	s.handleLlmsTxt(rec, req)
	body := rec.Body.String()
	for _, expected := range []string{
		"## Esquemas", "## Reference", "api@example.test", "security@example.test",
		"[docs](https://example.test/docs)", "unsafe", "&lt;script&gt;alert(1)&lt;/script&gt;",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("llms.txt missing %q; body:\n%s", expected, body)
		}
	}
	if strings.Contains(body, "## Endpoints") {
		t.Errorf("llms.txt included endpoints when disabled: %s", body)
	}
	if strings.Contains(body, "javascript:") || strings.Contains(body, "<script>") {
		t.Errorf("llms.txt emitted unsafe custom content: %s", body)
	}
}

// ---------- response.go – mapHTTPStatusToCode ----------

// TestMapHTTPStatusToCode verifies every explicit switch case and the default.
func TestMapHTTPStatusToCode(t *testing.T) {
	tests := []struct {
		status int
		want   string
	}{
		{http.StatusBadRequest, "BAD_REQUEST"},
		{http.StatusRequestTimeout, "REQUEST_TIMEOUT"},
		{http.StatusRequestEntityTooLarge, "CONTENT_TOO_LARGE"},
		{http.StatusUnauthorized, "UNAUTHORIZED"},
		{http.StatusForbidden, "FORBIDDEN"},
		{http.StatusNotFound, "NOT_FOUND"},
		{http.StatusTooManyRequests, "RATE_LIMITED"},
		{http.StatusServiceUnavailable, "MAINTENANCE"},
		{http.StatusInternalServerError, "SERVER_ERROR"},
		{http.StatusTeapot, "SERVER_ERROR"},
		{http.StatusGatewayTimeout, "SERVER_ERROR"},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			got := mapHTTPStatusToCode(tt.status)
			if got != tt.want {
				t.Errorf("mapHTTPStatusToCode(%d) = %q, want %q", tt.status, got, tt.want)
			}
		})
	}
}

// ---------- ssl.go – certFileMatchesFQDN ----------

// TestCertFileMatchesFQDN covers the early-exit error branches where a valid
// TLS certificate is not required.
func TestCertFileMatchesFQDN(t *testing.T) {
	invalidCertPEM := []byte("-----BEGIN CERTIFICATE-----\nYWJj\n-----END CERTIFICATE-----\n")
	tests := []struct {
		name     string
		content  []byte
		fqdn     string
		wantBool bool
	}{
		{"nonexistent file returns false", nil, "example.com", false},
		{"empty file not valid PEM returns false", []byte(""), "example.com", false},
		{"garbage content not valid PEM returns false", []byte("not a pem block at all"), "example.com", false},
		{"valid PEM block but invalid cert bytes returns false", invalidCertPEM, "example.com", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := ""
			if tt.content != nil {
				f, err := os.CreateTemp(t.TempDir(), "cert-*.pem")
				if err != nil {
					t.Fatalf("CreateTemp: %v", err)
				}
				if _, err := f.Write(tt.content); err != nil {
					t.Fatalf("Write: %v", err)
				}
				f.Close()
				path = f.Name()
			} else {
				path = t.TempDir() + "/nonexistent-cert.pem"
			}
			got := certFileMatchesFQDN(path, tt.fqdn)
			if got != tt.wantBool {
				t.Errorf("certFileMatchesFQDN(%q, %q) = %v, want %v", path, tt.fqdn, got, tt.wantBool)
			}
		})
	}
}

// ---------- middleware.go – isTrustedProxy ----------

// TestIsTrustedProxy covers the additional-proxies path (CIDR and plain-IP
// entries in the configured list) as well as invalid input.
func TestIsTrustedProxy(t *testing.T) {
	tests := []struct {
		name       string
		ip         string
		additional []string
		want       bool
	}{
		{"loopback 127.0.0.1 always trusted", "127.0.0.1", nil, true},
		{"IPv6 loopback ::1 always trusted", "::1", nil, true},
		{"RFC-1918 10.x always trusted", "10.0.0.1", nil, true},
		{"RFC-1918 172.16.x always trusted", "172.16.0.1", nil, true},
		{"RFC-1918 192.168.x always trusted", "192.168.1.1", nil, true},
		{"link-local 169.254.x always trusted", "169.254.1.1", nil, true},
		{"public IP not trusted without additional", "8.8.8.8", nil, false},
		{"invalid string returns false", "not-an-ip", nil, false},
		{"public IP matched by additional CIDR", "203.0.113.5", []string{"203.0.113.0/24"}, true},
		{"public IP matched by additional plain IP", "203.0.113.5", []string{"203.0.113.5"}, true},
		{"public IP not in additional CIDR", "203.0.113.5", []string{"198.51.100.0/24"}, false},
		{"empty additional entry is skipped", "8.8.8.8", []string{""}, false},
		{"additional plain IP no match", "1.2.3.5", []string{"1.2.3.4"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isTrustedProxy(tt.ip, tt.additional)
			if got != tt.want {
				t.Errorf("isTrustedProxy(%q, %v) = %v, want %v", tt.ip, tt.additional, got, tt.want)
			}
		})
	}
}

// ---------- opensearch.go – validateNotPrivateProxy ----------

// TestValidateNotPrivateProxy_Extra adds the uppercase case and the DNS
// lookup failure branch not covered by the existing TestValidateNotPrivateProxy.
//
// The resolver is stubbed so the lookup-failure path is exercised in every
// environment; relying on a real .invalid lookup is unreliable because some
// resolvers hijack NXDOMAIN with a wildcard A record.
func TestValidateNotPrivateProxy_Extra(t *testing.T) {
	origLookup := lookupProxyHostIP
	t.Cleanup(func() { lookupProxyHostIP = origLookup })

	lookupProxyHostIP = func(host string) ([]net.IP, error) {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}

	tests := []struct {
		name    string
		host    string
		wantErr bool
	}{
		{"localhost rejected", "localhost", true},
		{"127.0.0.1 rejected", "127.0.0.1", true},
		{"::1 rejected", "::1", true},
		{".local suffix rejected", "myservice.local", true},
		{".internal suffix rejected", "myservice.internal", true},
		{".localhost suffix rejected", "foo.localhost", true},
		{"uppercase LOCALHOST also rejected", "LOCALHOST", true},
		{"DNS lookup fails for nonexistent host", "this-host-definitely-does-not-exist.invalid", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateNotPrivateProxy(tt.host)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateNotPrivateProxy(%q) error = %v, wantErr %v", tt.host, err, tt.wantErr)
			}
		})
	}
}

// ---------- resolveUnits (global unit-system resolution) ----------

// TestResolveUnitsCookieOverride confirms an explicit "units" cookie wins
// over the operator's configured default.
func TestResolveUnitsCookieOverride(t *testing.T) {
	s := newTestServer(t)

	tests := []struct {
		name   string
		cookie string
		want   string
	}{
		{"metric cookie", "search_pref_units=metric", "metric"},
		{"imperial cookie", "search_pref_units=imperial", "imperial"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			name, value, _ := strings.Cut(tt.cookie, "=")
			req.AddCookie(&http.Cookie{Name: name, Value: value})
			got := s.resolveUnits(req)
			if got != tt.want {
				t.Errorf("resolveUnits() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestResolveUnitsInvalidCookieFallsBackToConfig confirms a bogus cookie
// value is ignored in favor of the configured default.
func TestResolveUnitsInvalidCookieFallsBackToConfig(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Search.Widgets.Weather.Units = "metric"
	s := &Server{config: cfg}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "search_pref_units", Value: "bogus"})
	got := s.resolveUnits(req)
	if got != "metric" {
		t.Errorf("resolveUnits() = %q, want %q", got, "metric")
	}
}

func TestResolveGeneralPrefsSaveHistoryCookie(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	req.AddCookie(&http.Cookie{Name: "search_pref_save_history", Value: "0"})
	prefs := resolveGeneralPrefs(req)
	if prefs.SaveHistory {
		t.Fatal("SaveHistory = true, want false from the preference cookie")
	}
}

func TestResolveGeneralPrefsIgnoresCookiesWithGPC(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	req.AddCookie(&http.Cookie{Name: "search_pref_save_history", Value: "0"})
	req.Header.Set("Sec-GPC", "1")
	if prefs := resolveGeneralPrefs(req); !prefs.SaveHistory {
		t.Fatal("GPC request used a stored personalization cookie")
	}
}

func TestResolveGeneralPrefsAppearanceCookies(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	defaults := resolveGeneralPrefs(req)
	if defaults.FontSize != "medium" || defaults.ResultsDensity != "comfortable" || defaults.AccentColor != "" {
		t.Fatalf("appearance defaults = %#v", defaults)
	}
	req.AddCookie(&http.Cookie{Name: "search_pref_font_size", Value: "large"})
	req.AddCookie(&http.Cookie{Name: "search_pref_results_density", Value: "compact"})
	req.AddCookie(&http.Cookie{Name: "search_pref_accent_color", Value: "#12aBcF"})
	prefs := resolveGeneralPrefs(req)
	if prefs.FontSize != "large" || prefs.ResultsDensity != "compact" || prefs.AccentColor != "#12aBcF" {
		t.Fatalf("appearance cookies were not resolved: %#v", prefs)
	}
	invalid := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	invalid.AddCookie(&http.Cookie{Name: "search_pref_font_size", Value: "giant"})
	invalid.AddCookie(&http.Cookie{Name: "search_pref_results_density", Value: "tight"})
	invalid.AddCookie(&http.Cookie{Name: "search_pref_accent_color", Value: "red; color: blue"})
	prefs = resolveGeneralPrefs(invalid)
	if prefs.FontSize != "medium" || prefs.ResultsDensity != "comfortable" || prefs.AccentColor != "" {
		t.Fatalf("invalid appearance cookies were accepted: %#v", prefs)
	}
}

func TestResolveGeneralPrefsVideoPreviewCookie(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  bool
	}{
		{name: "default enabled", want: true},
		{name: "enabled", value: "1", want: true},
		{name: "shared truthy word", value: "always", want: true},
		{name: "disabled", value: "0", want: false},
		{name: "shared falsy word", value: "never", want: false},
		{name: "invalid defaults enabled", value: "maybe", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
			if tc.value != "" {
				req.AddCookie(&http.Cookie{Name: "search_pref_video_previews", Value: tc.value})
			}
			if got := resolveGeneralPrefs(req).VideoPreviews; got != tc.want {
				t.Errorf("VideoPreviews = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestResolveGeneralPrefsWeatherUnits(t *testing.T) {
	for _, tc := range []struct {
		cookie string
		want   string
	}{
		{"auto", "auto"},
		{"metric", "metric"},
		{"imperial", "imperial"},
		{"invalid", "auto"},
	} {
		t.Run(tc.cookie, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
			req.AddCookie(&http.Cookie{Name: "search_pref_weather_units", Value: tc.cookie})
			if got := resolveGeneralPrefs(req).WeatherUnits; got != tc.want {
				t.Errorf("WeatherUnits = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestResolveUnitsNoCookieUsesConfigDefault confirms the operator-configured
// server.yml default is used when no cookie is present.
func TestResolveUnitsNoCookieUsesConfigDefault(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Search.Widgets.Weather.Units = "metric"
	s := &Server{config: cfg}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	got := s.resolveUnits(req)
	if got != "metric" {
		t.Errorf("resolveUnits() = %q, want %q", got, "metric")
	}
}

// TestResolveUnitsDefaultsToImperial confirms the hardcoded fallback is
// imperial when config is nil and no cookie is set.
func TestResolveUnitsDefaultsToImperial(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	got := s.resolveUnits(req)
	if got != "imperial" {
		t.Errorf("resolveUnits() with nil config = %q, want %q", got, "imperial")
	}
}

// TestResolveUnitsConfigDefaultIsImperial confirms DefaultConfig() itself
// defaults the weather widget's unit system to imperial.
func TestResolveUnitsConfigDefaultIsImperial(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	got := s.resolveUnits(req)
	if got != "imperial" {
		t.Errorf("resolveUnits() with default config = %q, want %q", got, "imperial")
	}
}
