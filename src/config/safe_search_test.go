package config

import "testing"

func TestSafeSearchProviderCredentialsAreSecrets(t *testing.T) {
	for _, path := range []string{
		"search.safe.google_safe_browsing_api_key",
		"search.safe.phishtank_api_key",
		"search.widgets.tracking.api_key",
	} {
		if !configSecretPath(path) {
			t.Errorf("configSecretPath(%q) = false, want true", path)
		}
	}
}
