package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/client/clicfg"
)

func TestDomainServerAddress(t *testing.T) {
	tests := []struct {
		name   string
		domain string
		port   string
		want   string
	}{
		{name: "default secure", domain: "search.example", want: "https://search.example"},
		{name: "port 80 uses http", domain: "search.example", port: "80", want: "http://search.example:80"},
		{name: "other port uses https", domain: "search.example", port: "64584", want: "https://search.example:64584"},
		{name: "full URL ignores port", domain: "http://search.example:8080/base", port: "80", want: "http://search.example:8080/base"},
		{name: "IPv6 host", domain: "2001:db8::1", port: "8443", want: "https://[2001:db8::1]:8443"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := domainServerAddress(test.domain, test.port)
			if err != nil {
				t.Fatalf("domainServerAddress() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("domainServerAddress() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestServerAddressCandidatePriority(t *testing.T) {
	resetServerResolutionState(t)
	t.Setenv("SCOURLI_SERVER_PRIMARY", "https://environment.example")
	t.Setenv("DOMAIN", "domain.example")
	t.Setenv("PORT", "8080")
	clicfg.SetCLIConfigValue("server.primary", "https://config.example")
	OfficialSite = "https://official.example"

	candidates := serverAddressCandidates()
	if len(candidates) != 1 || candidates[0].source != "SCOURLI_SERVER_PRIMARY" || candidates[0].address != "https://environment.example" {
		t.Fatalf("serverAddressCandidates() = %#v, want only highest-priority environment candidate", candidates)
	}

	t.Setenv("SCOURLI_SERVER_PRIMARY", "")
	candidates = serverAddressCandidates()
	if len(candidates) != 1 || candidates[0].source != "DOMAIN" || candidates[0].address != "https://domain.example:8080" {
		t.Fatalf("serverAddressCandidates() = %#v, want DOMAIN candidate", candidates)
	}

	t.Setenv("DOMAIN", "")
	candidates = serverAddressCandidates()
	if len(candidates) != 2 || candidates[0].source != "server.primary" || candidates[1].source != "OfficialSite" {
		t.Fatalf("serverAddressCandidates() = %#v, want config then OfficialSite", candidates)
	}
}

func TestResolveVerifiedServerAddressSkipsWrongConfiguredServer(t *testing.T) {
	resetServerResolutionState(t)
	wrongServer := newDiscoveryFixture(t, "another-project")
	defer wrongServer.Close()
	projectServer := newDiscoveryFixture(t, "scourli")
	defer projectServer.Close()
	clicfg.SetCLIConfigValue("server.primary", wrongServer.URL)
	OfficialSite = projectServer.URL

	address, shouldSave, tried, err := resolveVerifiedServerAddress()
	if err != nil {
		t.Fatalf("resolveVerifiedServerAddress() error = %v", err)
	}
	if address != projectServer.URL || shouldSave {
		t.Fatalf("resolve result = %q, save=%t; want official candidate %q without save", address, shouldSave, projectServer.URL)
	}
	if len(tried) != 1 || !strings.Contains(tried[0], "server.primary") {
		t.Fatalf("tried = %#v, want rejected server.primary candidate", tried)
	}
}

func TestVerifiedFlagServerReplacesInvalidConfiguredPrimary(t *testing.T) {
	resetServerResolutionState(t)
	configuredServer := newDiscoveryFixture(t, "another-project")
	defer configuredServer.Close()
	flagServer := newDiscoveryFixture(t, "scourli")
	defer flagServer.Close()
	clicfg.SetCLIConfigValue("server.primary", configuredServer.URL)
	server = flagServer.URL

	address, shouldSave, _, err := resolveVerifiedServerAddress()
	if err != nil {
		t.Fatalf("resolveVerifiedServerAddress() error = %v", err)
	}
	if address != flagServer.URL || !shouldSave {
		t.Fatalf("resolve result = %q, save=%t; want checked flag server %q saved over wrong identity", address, shouldSave, flagServer.URL)
	}
}

func TestVerifiedFlagServerPreservesValidConfiguredPrimary(t *testing.T) {
	resetServerResolutionState(t)
	configuredServer := newDiscoveryFixture(t, "scourli")
	defer configuredServer.Close()
	flagServer := newDiscoveryFixture(t, "scourli")
	defer flagServer.Close()
	clicfg.SetCLIConfigValue("server.primary", configuredServer.URL)
	server = flagServer.URL

	address, shouldSave, _, err := resolveVerifiedServerAddress()
	if err != nil {
		t.Fatalf("resolveVerifiedServerAddress() error = %v", err)
	}
	if address != flagServer.URL || shouldSave {
		t.Fatalf("resolve result = %q, save=%t; want valid config preserved", address, shouldSave)
	}
}

func TestResolveVerifiedServerAddressRejectsExplicitMismatchWithoutFallback(t *testing.T) {
	resetServerResolutionState(t)
	wrongServer := newDiscoveryFixture(t, "another-project")
	defer wrongServer.Close()
	projectServer := newDiscoveryFixture(t, "scourli")
	defer projectServer.Close()
	server = wrongServer.URL
	OfficialSite = projectServer.URL

	_, _, _, err := resolveVerifiedServerAddress()
	if err == nil || !strings.Contains(err.Error(), "--server=") || !strings.Contains(err.Error(), wrongServer.URL) {
		t.Fatalf("resolveVerifiedServerAddress() error = %v, want explicit --server mismatch", err)
	}
}

func TestResolveVerifiedServerAddressRedactsExplicitURLCredentials(t *testing.T) {
	resetServerResolutionState(t)
	server = "operator:private-secret@example.invalid?token=private-token"

	_, _, _, err := resolveVerifiedServerAddress()
	if err == nil {
		t.Fatal("resolveVerifiedServerAddress() unexpectedly accepted an address with userinfo and a query")
	}
	for _, secret := range []string{"private-secret", "private-token"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error disclosed URL secret %q: %v", secret, err)
		}
	}
	if !strings.Contains(err.Error(), "--server=https://example.invalid") {
		t.Fatalf("error did not identify the sanitized --server address: %v", err)
	}
}

func TestResolveVerifiedServerAddressDoesNotSendToken(t *testing.T) {
	resetServerResolutionState(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if authorization := r.Header.Get("Authorization"); authorization != "" {
			t.Errorf("autodiscovery sent Authorization %q", authorization)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]string{"name": "scourli"}})
	}))
	defer server.Close()
	OfficialSite = server.URL

	address, _, _, err := resolveVerifiedServerAddress()
	if err != nil || address != server.URL {
		t.Fatalf("resolveVerifiedServerAddress() = %q, %v", address, err)
	}
}

func TestGetTokenEnvironmentPriorityDoesNotPersist(t *testing.T) {
	resetServerResolutionState(t)
	oldToken, oldTokenFile := token, tokenFile
	token, tokenFile = "", ""
	t.Cleanup(func() { token, tokenFile = oldToken, oldTokenFile })
	clicfg.SetCLIConfigValue("auth.token", "")
	t.Setenv("SCOURLI_TOKEN", "")
	t.Setenv("TOKEN", "container-token")

	got, err := getToken()
	if err != nil {
		t.Fatalf("getToken() error = %v", err)
	}
	if got != "container-token" {
		t.Fatalf("getToken() = %q, want TOKEN value", got)
	}
	if saved := clicfg.GetString("auth.token"); saved != "" {
		t.Fatalf("getToken() persisted TOKEN as auth.token = %q", saved)
	}

	t.Setenv("SCOURLI_TOKEN", "search-token")
	got, err = getToken()
	if err != nil || got != "search-token" {
		t.Fatalf("getToken() with SCOURLI_TOKEN = %q, %v; want SCOURLI_TOKEN", got, err)
	}
}

func resetServerResolutionState(t *testing.T) {
	t.Helper()
	oldServer, oldSite := server, OfficialSite
	server, OfficialSite = "", ""
	clicfg.Reset()
	t.Setenv("SCOURLI_SERVER_PRIMARY", "")
	t.Setenv("DOMAIN", "")
	t.Setenv("PORT", "")
	t.Cleanup(func() {
		server, OfficialSite = oldServer, oldSite
		clicfg.Reset()
	})
}

func newDiscoveryFixture(t *testing.T, name string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/autodiscover" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":   true,
			"data": map[string]string{"name": name, "version": "1.0.0"},
		})
	}))
}

func projectDiscoveryHandler(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/autodiscover" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"data": map[string]string{"name": "scourli", "version": "1.0.0"},
			})
			return
		}
		next.ServeHTTP(w, r)
	}
}
