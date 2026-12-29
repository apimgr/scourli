package server

import (
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/search/engine"
	"github.com/apimgr/scourli/src/widget"
)

func TestCollectPrivacyThirdPartyServicesIncludesAvailableProviders(t *testing.T) {
	registry := engine.DefaultRegistry()
	applyEngineConfiguration(registry, nil)

	services := collectPrivacyThirdPartyServices(nil, registry.GetEnabled(), "simple", config.SafeSearchConfig{}, false)
	byName := make(map[string]config.PrivacyThirdPartyService, len(services))
	for _, service := range services {
		byName[normalizePrivacyServiceName(service.Name)] = service
	}
	for _, name := range []string{
		"google", "bing", "duckduckgo", "brave search", "yahoo", "yandex", "baidu",
		"wikipedia", "youtube", "peertube.tv", "stack exchange", "github",
		"algolia (hacker news search)", "arxiv", "pubmed", "openstreetmap nominatim",
		"open-meteo", "frankfurter", "free dictionary api", "lingva translate", "bbc news rss", "the new york times rss",
		"coingecko", "yahoo finance", "thesportsdb", "usda fooddata central", "open food facts", "ip-location-db", "ripestat data api", "rdap.org", "nvd",
		"datamuse api", "abc thesaurus", "wiktionary", "npm", "pypi", "go module proxy", "pkg.go.dev", "crates.io", "rubygems",
		"man.cx", "cheat.sh", "ietf datatracker", "urban dictionary", "wayback machine", "archive.today", "common crawl", "requested webpage", "crt.sh",
	} {
		if _, exists := byName[name]; !exists {
			t.Errorf("privacy disclosures omit enabled service %q", name)
		}
	}
	if _, exists := byName["reddit"]; exists {
		t.Fatal("privacy disclosures list Reddit without its OAuth prerequisites")
	}
	for name, service := range byName {
		if service.Purpose == "" || service.DataSent == "" {
			t.Errorf("service %q is missing disclosure fields: %#v", name, service)
		}
		if service.PolicyURL == "" && name != "man.cx" && name != "cheat.sh" && name != "archive.today" && name != "requested webpage" {
			t.Errorf("service %q is missing its provider policy URL: %#v", name, service)
		}
	}
	for _, name := range []string{"man.cx", "cheat.sh", "archive.today", "requested webpage"} {
		if service := byName[name]; service.PolicyURL != "" {
			t.Errorf("service %q has an unverified policy URL %q", name, service.PolicyURL)
		}
	}
	for name, wantURL := range map[string]string{
		"go module proxy": "https://policies.google.com/privacy",
		"rubygems":        "https://rubygems.org/policies/privacy?locale=en",
	} {
		if got := byName[name].PolicyURL; got != wantURL {
			t.Errorf("service %q policy URL = %q, want IDEA.md URL %q", name, got, wantURL)
		}
	}
}

func TestCollectPrivacyThirdPartyServicesPreservesOperatorRowsAndIncludesRedditWhenAvailable(t *testing.T) {
	registry := engine.DefaultRegistry()
	applyEngineConfiguration(registry, map[string]config.EngineConfig{
		"reddit": {
			ClientID:        "client-id",
			ClientSecret:    "client-secret",
			ContactUsername: "operator",
		},
	})
	existing := []config.PrivacyThirdPartyService{
		{Name: "Custom feed", Purpose: "Operator-selected feed", DataSent: "Search query", PolicyURL: "https://example.com/privacy"},
		{Name: "Google", Purpose: "Existing custom description", DataSent: "Existing data statement", PolicyURL: "https://example.com/google-policy"},
		{Name: "man.cx", Purpose: "Operator policy override", DataSent: "Command name", PolicyURL: "https://operator.example/man-cx-policy"},
	}
	services := collectPrivacyThirdPartyServices(existing, registry.GetEnabled(), "simple", config.SafeSearchConfig{}, false)
	counts := make(map[string]int)
	for _, service := range services {
		counts[normalizePrivacyServiceName(service.Name)]++
	}
	if counts["custom feed"] != 1 || counts["google"] != 1 || counts["reddit"] != 1 || counts["man.cx"] != 1 {
		t.Fatalf("privacy services = %#v, want custom row and one each for Google and Reddit", services)
	}
	for _, service := range services {
		if normalizePrivacyServiceName(service.Name) == "google" && service.Purpose != "Existing custom description" {
			t.Fatalf("existing Google disclosure was replaced: %#v", service)
		}
		if normalizePrivacyServiceName(service.Name) == "man.cx" && service.PolicyURL != "https://operator.example/man-cx-policy" {
			t.Fatalf("operator policy override was replaced: %#v", service)
		}
	}
}

func TestCollectPrivacyThirdPartyServicesPreservesKnownPolicyForOperatorOverride(t *testing.T) {
	services := collectPrivacyThirdPartyServices([]config.PrivacyThirdPartyService{
		{Name: "Google", Purpose: "Operator purpose", DataSent: "Operator data"},
		{Name: "man.cx", Purpose: "Operator purpose", DataSent: "Operator data"},
	}, nil, "simple", config.SafeSearchConfig{}, false)
	byName := make(map[string]config.PrivacyThirdPartyService, len(services))
	for _, service := range services {
		byName[normalizePrivacyServiceName(service.Name)] = service
	}
	if google := byName["google"]; google.PolicyURL != "https://policies.google.com/privacy" || google.Purpose != "Operator purpose" || google.DataSent != "Operator data" {
		t.Fatalf("Google override = %#v, want operator disclosure with the known policy URL", google)
	}
	if manCX := byName["man.cx"]; manCX.PolicyURL != "" {
		t.Fatalf("man.cx policy URL = %q, want unavailable", manCX.PolicyURL)
	}
}

func TestCollectPrivacyThirdPartyServicesIncludesConfiguredCaptchaProvider(t *testing.T) {
	for _, test := range []struct {
		provider string
		name     string
	}{
		{provider: "recaptcha", name: "Google reCAPTCHA"},
		{provider: "hcaptcha", name: "hCaptcha"},
	} {
		t.Run(test.provider, func(t *testing.T) {
			services := collectPrivacyThirdPartyServices(nil, nil, test.provider, config.SafeSearchConfig{}, false)
			for _, service := range services {
				if service.Name == test.name {
					if service.PolicyURL == "" || !strings.Contains(service.DataSent, "IP address") {
						t.Fatalf("captcha disclosure omits policy or data: %#v", service)
					}
					return
				}
			}
			t.Fatalf("configured provider %q missing from disclosures", test.name)
		})
	}
}

func TestCollectPrivacyThirdPartyServicesIncludesConfiguredSafeSearchProviders(t *testing.T) {
	services := collectPrivacyThirdPartyServices(nil, nil, "simple", config.SafeSearchConfig{
		GoogleSafeBrowsingAPIKey: "google-key",
		PhishTankAPIKey:          "phishtank-key",
	}, false)
	byName := make(map[string]config.PrivacyThirdPartyService, len(services))
	for _, service := range services {
		byName[normalizePrivacyServiceName(service.Name)] = service
	}
	for _, name := range []string{"google safe browsing", "phishtank"} {
		service, exists := byName[name]
		if !exists || service.Purpose == "" || service.DataSent == "" || service.PolicyURL == "" {
			t.Errorf("configured safe-search provider %q is missing a complete disclosure: %#v", name, service)
		}
	}
	if _, exists := byName["google safe browsing"]; !exists {
		t.Fatal("Google Safe Browsing disclosure missing")
	}
	withoutKeys := collectPrivacyThirdPartyServices(nil, nil, "simple", config.SafeSearchConfig{}, false)
	for _, service := range withoutKeys {
		if service.Name == "Google Safe Browsing" || service.Name == "PhishTank" {
			t.Errorf("unconfigured provider %q was disclosed", service.Name)
		}
	}
}

func TestCollectPrivacyThirdPartyServicesIncludes17TrackOnlyWhenConfigured(t *testing.T) {
	for _, test := range []struct {
		name    string
		enabled bool
	}{
		{name: "disabled by default"},
		{name: "configured", enabled: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			services := collectPrivacyThirdPartyServices(nil, nil, "simple", config.SafeSearchConfig{}, test.enabled)
			for _, service := range services {
				if normalizePrivacyServiceName(service.Name) != "17track" {
					continue
				}
				if !test.enabled {
					t.Fatal("17TRACK was disclosed while API tracking is disabled")
				}
				if service.PolicyURL != "https://www.17track.net/en/about/privacy" || service.Purpose == "" || service.DataSent == "" {
					t.Fatalf("17TRACK disclosure is incomplete: %#v", service)
				}
				return
			}
			if test.enabled {
				t.Fatal("configured 17TRACK service is missing from privacy disclosures")
			}
		})
	}
}

func TestUpdateConfigReloadsTrackingCredentialAndPrivacyDisclosure(t *testing.T) {
	fetcher := widget.NewTrackingFetcher()
	cfg := config.DefaultServerConfig()
	cfg.Search.Widgets.Tracking.APIKey = "updated-api-key"
	server := &Server{trackingFetcher: fetcher}
	server.UpdateConfig(cfg)
	if !fetcher.HasAPIEnabled() {
		t.Fatal("tracking fetcher did not receive the reloaded API key")
	}
	for _, service := range cfg.Privacy.ThirdParty.Services {
		if normalizePrivacyServiceName(service.Name) == "17track" {
			return
		}
	}
	t.Fatal("reloaded API key did not add the 17TRACK privacy disclosure")
}
