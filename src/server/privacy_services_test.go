package server

import (
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/search/engine"
)

func TestCollectPrivacyThirdPartyServicesIncludesAvailableProviders(t *testing.T) {
	registry := engine.DefaultRegistry()
	applyEngineConfiguration(registry, nil)

	services := collectPrivacyThirdPartyServices(nil, registry.GetEnabled(), "simple")
	byName := make(map[string]config.PrivacyThirdPartyService, len(services))
	for _, service := range services {
		byName[normalizePrivacyServiceName(service.Name)] = service
	}
	for _, name := range []string{
		"google", "bing", "duckduckgo", "brave search", "yahoo", "yandex", "baidu",
		"wikipedia", "youtube", "peertube.tv", "stack exchange", "github",
		"algolia (hacker news search)", "arxiv", "pubmed", "openstreetmap nominatim",
		"open-meteo", "frankfurter", "free dictionary api", "lingva translate", "bbc news rss", "the new york times rss",
		"coingecko", "yahoo finance", "thesportsdb", "usda fooddata central", "open food facts", "ip-location-db", "ripestat data api", "nvd",
	} {
		if _, exists := byName[name]; !exists {
			t.Errorf("privacy disclosures omit enabled service %q", name)
		}
	}
	if _, exists := byName["reddit"]; exists {
		t.Fatal("privacy disclosures list Reddit without its OAuth prerequisites")
	}
	for name, service := range byName {
		if service.Purpose == "" || service.DataSent == "" || service.PolicyURL == "" {
			t.Errorf("service %q is missing disclosure fields: %#v", name, service)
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
	}
	services := collectPrivacyThirdPartyServices(existing, registry.GetEnabled(), "simple")
	counts := make(map[string]int)
	for _, service := range services {
		counts[normalizePrivacyServiceName(service.Name)]++
	}
	if counts["custom feed"] != 1 || counts["google"] != 1 || counts["reddit"] != 1 {
		t.Fatalf("privacy services = %#v, want custom row and one each for Google and Reddit", services)
	}
	for _, service := range services {
		if normalizePrivacyServiceName(service.Name) == "google" && service.Purpose != "Existing custom description" {
			t.Fatalf("existing Google disclosure was replaced: %#v", service)
		}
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
			services := collectPrivacyThirdPartyServices(nil, nil, test.provider)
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
