package httputil

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
)

func resetDomainLearningForTest(t *testing.T) {
	t.Helper()
	clear := func() {
		domainLearning.Lock()
		domainLearning.items = nil
		domainLearning.lastHost = ""
		domainLearning.lastProto = ""
		domainLearning.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

func TestDomainLearningInfersWildcardAndPrimary(t *testing.T) {
	previousNow := domainLearningNow
	defer func() { domainLearningNow = previousNow }()
	current := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	domainLearningNow = func() time.Time { return current }
	t.Setenv("DOMAIN", "")
	resetDomainLearningForTest(t)
	configureDomainLearning(config.URLDetectionConfig{Learning: true, MinSamples: 3, SampleWindow: "5m", LogChanges: false, LiveReload: true}, false)

	observeTrustedProxyDomain("example.com", "https")
	observeTrustedProxyDomain("www.example.com", "https")
	if got := GetWildcardDomain(); got != "" {
		t.Fatalf("wildcard before sample threshold = %q, want empty", got)
	}
	observeTrustedProxyDomain("api.example.com", "https")
	if got := GetWildcardDomain(); got != "*.example.com" {
		t.Fatalf("GetWildcardDomain() = %q, want *.example.com", got)
	}
	if got := GetBaseDomain(); got != "example.com" {
		t.Fatalf("GetBaseDomain() = %q, want example.com", got)
	}
}

func TestDomainLearningExpiresOldSamples(t *testing.T) {
	previousNow := domainLearningNow
	defer func() { domainLearningNow = previousNow }()
	current := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	domainLearningNow = func() time.Time { return current }
	t.Setenv("DOMAIN", "")
	resetDomainLearningForTest(t)
	configureDomainLearning(config.URLDetectionConfig{Learning: true, MinSamples: 3, SampleWindow: "5m", LiveReload: true}, false)
	observeTrustedProxyDomain("example.com", "https")
	observeTrustedProxyDomain("www.example.com", "https")
	current = current.Add(6 * time.Minute)
	observeTrustedProxyDomain("api.example.com", "https")
	if got := GetWildcardDomain(); got != "" {
		t.Fatalf("wildcard after old samples expired = %q, want empty", got)
	}
}

func TestConfiguredDomainControlsLearnedWildcard(t *testing.T) {
	previousNow := domainLearningNow
	defer func() { domainLearningNow = previousNow }()
	current := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	domainLearningNow = func() time.Time { return current }
	resetDomainLearningForTest(t)
	configureDomainLearning(config.URLDetectionConfig{Learning: true, MinSamples: 3, SampleWindow: "5m", LiveReload: true}, false)
	t.Setenv("DOMAIN", "example.com")
	observeTrustedProxyDomain("example.com", "https")
	observeTrustedProxyDomain("www.example.com", "https")
	observeTrustedProxyDomain("api.example.com", "https")
	if got := GetWildcardDomain(); got != "*.example.com" {
		t.Fatalf("GetWildcardDomain() = %q, want *.example.com", got)
	}
	if !learnedHostAllowed("api.example.com", config.GetAllDomains()) {
		t.Fatal("learned subdomain was not accepted for the single configured domain")
	}
	if learnedHostAllowed("attacker.invalid", config.GetAllDomains()) {
		t.Fatal("unrelated host was accepted by the configured-domain wildcard")
	}
	t.Setenv("DOMAIN", "example.com,other.example.net")
	if got := GetWildcardDomain(); got != "" {
		t.Fatalf("mixed configured domains wildcard = %q, want empty", got)
	}
}

func TestDomainLearningIgnoresDisabledAndInvalidHosts(t *testing.T) {
	previousNow := domainLearningNow
	defer func() { domainLearningNow = previousNow }()
	domainLearningNow = func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
	t.Setenv("DOMAIN", "")
	resetDomainLearningForTest(t)
	configureDomainLearning(config.URLDetectionConfig{Learning: false, MinSamples: 3, SampleWindow: "5m", LiveReload: true}, false)
	observeTrustedProxyDomain("example.com", "https")
	observeTrustedProxyDomain("www.example.com", "https")
	observeTrustedProxyDomain("api.example.com", "https")
	if got := GetWildcardDomain(); got != "" {
		t.Fatalf("disabled learning wildcard = %q, want empty", got)
	}
	configureDomainLearning(config.URLDetectionConfig{Learning: true, MinSamples: 1, SampleWindow: "5m", LiveReload: true}, false)
	observeTrustedProxyDomain("localhost", "https")
	if got := GetBaseDomain(); got != "" {
		t.Fatalf("invalid host base domain = %q, want empty", got)
	}
}

func TestOnlyTrustedForwardedHostsAreLearned(t *testing.T) {
	previousNow := domainLearningNow
	defer func() { domainLearningNow = previousNow }()
	current := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	domainLearningNow = func() time.Time { return current }
	t.Setenv("DOMAIN", "")
	resetDomainLearningForTest(t)
	configureDomainLearning(config.URLDetectionConfig{Learning: true, MinSamples: 3, SampleWindow: "5m", LiveReload: true}, false)

	request := httptest.NewRequest(http.MethodGet, "http://origin.example.com/", nil)
	request.RemoteAddr = "203.0.113.7:1234"
	request.Header.Set("X-Forwarded-Host", "example.com")
	GetURLVars(request)
	if got := GetWildcardDomain(); got != "" {
		t.Fatalf("wildcard after untrusted host = %q, want empty", got)
	}

	for _, host := range []string{"example.com", "www.example.com", "api.example.com"} {
		request := httptest.NewRequest(http.MethodGet, "http://origin.example.com/", nil)
		request.RemoteAddr = "127.0.0.1:1234"
		request.Header.Set("X-Forwarded-Host", host)
		GetURLVars(request)
		current = current.Add(time.Second)
	}
	if got := GetWildcardDomain(); got != "*.example.com" {
		t.Fatalf("wildcard after trusted proxy observations = %q, want *.example.com", got)
	}
}
