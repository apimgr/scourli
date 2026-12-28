package httputil

import (
	"context"
	"net"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
)

func TestCustomDomainVerifierCachesDNSAndEnforcesLimit(t *testing.T) {
	verifier := newCustomDomainVerifier()
	verifier.config = config.CustomDomainsConfig{Enabled: true, Max: 1}
	now := time.Now()
	verifier.now = func() time.Time { return now }
	verifier.public[netip.MustParseAddr("203.0.113.10")] = struct{}{}
	lookups := 0
	owned := true
	verifier.lookup = func(context.Context, string) ([]netip.Addr, error) {
		lookups++
		if owned {
			return []netip.Addr{netip.MustParseAddr("203.0.113.10")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("203.0.113.11")}, nil
	}
	if !verifier.accepts("one.example.org") {
		t.Fatal("first matching domain was rejected")
	}
	if !verifier.accepts("one.example.org") || lookups != 1 {
		t.Fatalf("positive DNS result was not cached: lookups=%d", lookups)
	}
	if verifier.accepts("two.example.org") || lookups != 2 {
		t.Fatal("domain over the configured acceptance limit was accepted")
	}
	owned = false
	now = now.Add(customDomainPositiveTTL + time.Second)
	if verifier.accepts("one.example.org") || lookups != 3 {
		t.Fatalf("expired positive result was not rechecked: accepted lookup count=%d", lookups)
	}
}

func TestValidCustomDomainName(t *testing.T) {
	for _, test := range []struct {
		host string
		want bool
	}{
		{host: "search.example.org", want: true},
		{host: "localhost", want: false},
		{host: "search.local", want: false},
		{host: "search.example", want: false},
		{host: "search.onion", want: false},
		{host: "192.0.2.10", want: false},
		{host: "bad..example.org", want: false},
	} {
		if got := validCustomDomainName(test.host); got != test.want {
			t.Errorf("validCustomDomainName(%q) = %t, want %t", test.host, got, test.want)
		}
	}
}

func TestGetHostFromRequestUsesCustomDomainDNSProof(t *testing.T) {
	t.Setenv("DOMAIN", "")
	previousVerifier := customDomains
	customDomains = newCustomDomainVerifier()
	t.Cleanup(func() { customDomains = previousVerifier })
	customDomains.config = config.CustomDomainsConfig{Enabled: true, Max: 5}
	customDomains.public[netip.MustParseAddr("203.0.113.20")] = struct{}{}
	customDomains.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("203.0.113.20")}, nil
	}
	request := httptest.NewRequest("GET", "http://alias.example.org/", nil)
	request.RemoteAddr = "198.51.100.4:1234"
	if got := GetHostFromRequest(request); got != "alias.example.org" {
		t.Fatalf("GetHostFromRequest() = %q, want verified custom host", got)
	}
}

func TestValidStartupHostname(t *testing.T) {
	tests := []struct {
		name        string
		host        string
		development bool
		want        string
	}{
		{name: "production domain", host: "Search.Example.com", want: "search.example.com"},
		{name: "development TLD", host: "search.local", development: true, want: "search.local"},
		{name: "production rejects development TLD", host: "search.local"},
		{name: "malformed label", host: "bad..example.com"},
		{name: "leading hyphen", host: "-bad.example.com"},
		{name: "port is not hostname", host: "search.example.com:8443"},
		{name: "localhost never displayed", host: "localhost", development: true},
		{name: "IP is not hostname", host: "192.0.2.10", development: true},
		{name: "overlay is app managed", host: "service.onion", development: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := validStartupHostname(test.host, test.development)
			if test.want == "" {
				if ok {
					t.Fatalf("validStartupHostname(%q) = %q, want rejection", test.host, got)
				}
				return
			}
			if !ok || got != test.want {
				t.Fatalf("validStartupHostname(%q) = (%q, %v), want (%q, true)", test.host, got, ok, test.want)
			}
		})
	}
}

func TestResolveStartupHostSkipsInvalidDomainAndFallsBack(t *testing.T) {
	got := resolveStartupHost("bad..example.com,good.example.com", "node.example.net", "", nil, false)
	if got != "node.example.net" {
		t.Fatalf("resolveStartupHost() = %q, want hostname fallback", got)
	}
	addresses := []net.Addr{&net.IPNet{IP: net.ParseIP("10.0.0.4")}, &net.IPNet{IP: net.ParseIP("2001:db8::5")}}
	got = resolveStartupHost("", "localhost", "singlelabel", addresses, false)
	if got != "2001:db8::5" {
		t.Fatalf("resolveStartupHost() = %q, want public IPv6 fallback", got)
	}
}

func TestBuildStartupURLUsesConfiguredHostAndPathPrefix(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.com")
	t.Setenv("HOSTNAME", "")
	oldHostname, oldAddresses := hostnameValue, interfaceAddresses
	hostnameValue = func() string { return "localhost" }
	interfaceAddresses = func() []net.Addr { return nil }
	t.Cleanup(func() {
		hostnameValue, interfaceAddresses = oldHostname, oldAddresses
		startupURLConfig.Store(nil)
	})
	cfg := config.DefaultServerConfig()
	cfg.Server.BaseURL = "/search/"
	cfg.Server.Port = 8080
	config.SetBaseURLOverride("")
	ConfigureStartupURLResolver(cfg)
	got, ok := BuildStartupURL("api/v1/homepage")
	if !ok || got != "http://search.example.com:8080/search/api/v1/homepage" {
		t.Fatalf("BuildStartupURL() = (%q, %v), want configured origin and prefix", got, ok)
	}
}

func TestBuildStartupURLUnresolvedReturnsFalse(t *testing.T) {
	t.Setenv("DOMAIN", "malformed..example.com")
	t.Setenv("HOSTNAME", "localhost")
	oldHostname, oldAddresses := hostnameValue, interfaceAddresses
	hostnameValue = func() string { return "node" }
	interfaceAddresses = func() []net.Addr { return nil }
	t.Cleanup(func() {
		hostnameValue, interfaceAddresses = oldHostname, oldAddresses
		startupURLConfig.Store(nil)
	})
	cfg := config.DefaultServerConfig()
	ConfigureStartupURLResolver(cfg)
	if got, ok := BuildStartupURL("/status"); ok || got != "" {
		t.Fatalf("BuildStartupURL() = (%q, %v), want unresolved", got, ok)
	}
}
