package config

import "testing"

func TestCookieKeyRotationHasRequiredSchedule(t *testing.T) {
	config := DefaultServerConfig()
	if config.Scheduler.CookieKeyRotation.Schedule != "20 3 * * *" {
		t.Fatalf("cookie key rotation schedule = %q, want daily at 03:20", config.Scheduler.CookieKeyRotation.Schedule)
	}
	if !config.Scheduler.CookieKeyRotation.Enabled {
		t.Fatal("cookie key rotation must be enabled by default")
	}
	if config.Scheduler.CookieKeyRotation.RetryOnFail {
		t.Fatal("cookie key rotation must retry at its next daily run, not within the same run")
	}
}
