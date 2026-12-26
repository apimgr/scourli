package sourcehealth

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestFailureRegistryStoresSanitizedOperatorDetails(t *testing.T) {
	now := time.Date(2026, 12, 25, 21, 30, 0, 0, time.FixedZone("EST", -5*60*60))
	registry := NewFailureRegistry()
	sourceURL := (&url.URL{
		Scheme: "https", User: url.UserPassword("operator", "password"), Host: "feeds.example.test",
		Path: "/data", RawQuery: url.Values{"api_key": {"private"}, "limit": {"1"}}.Encode(), Fragment: "secret",
	}).String()
	registry.Record("feed_a", "gone", 410, sourceURL, now)

	failure, ok := registry.Get("feed_a")
	if !ok {
		t.Fatal("recorded source failure was not returned")
	}
	if failure.SourceID != "feed_a" || failure.Kind != "gone" || failure.Status != 410 || failure.Reason != "HTTP 410" {
		t.Fatalf("failure metadata = %#v, want the permanent HTTP status and reason", failure)
	}
	if failure.URL != "https://xxxxx@feeds.example.test/data?api_key=xxxxx&limit=1" {
		t.Fatalf("sanitized source URL = %q, want userinfo, secret query and fragment removed", failure.URL)
	}
	if failure.DetectedAt.Location() != time.UTC || !failure.DetectedAt.Equal(now) {
		t.Fatalf("failure timestamp = %s, want the supplied UTC instant", failure.DetectedAt)
	}
	if strings.Contains(failure.URL, "password") || strings.Contains(failure.URL, "private") || strings.Contains(failure.URL, "secret") {
		t.Fatal("failure details retained credential material")
	}
}

func TestFailureRegistryReturnsSortedSnapshotAndClearsRecovery(t *testing.T) {
	var registry FailureRegistry
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	registry.Record("source_b", "configuration", 403, "https://source.example.test/b", now)
	registry.Record("source_a", "gone", 404, "https://source.example.test/a", now)

	failures := registry.All()
	if len(failures) != 2 || failures[0].SourceID != "source_a" || failures[1].SourceID != "source_b" {
		t.Fatalf("failure snapshot order = %#v, want stable source id order", failures)
	}
	registry.Clear("source_b")
	if _, ok := registry.Get("source_b"); ok {
		t.Fatal("recovered source failure remains registered")
	}
	if failures = registry.All(); len(failures) != 1 || failures[0].SourceID != "source_a" {
		t.Fatalf("failure snapshot after recovery = %#v, want only source_a", failures)
	}
}

func TestFailureRegistryRejectsInvalidFailureKind(t *testing.T) {
	registry := NewFailureRegistry()
	registry.Record("source_a", "transient", 503, "https://source.example.test/a", time.Now())
	if failures := registry.All(); len(failures) != 0 {
		t.Fatalf("failure registry stored unsupported kind: %#v", failures)
	}
}
