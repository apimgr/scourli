package sourcehealth

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestWarningTrackerLogsOncePerSourcePerUTCDay(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelWarn}))
	tracker := NewWarningTracker()
	first := time.Date(2026, 12, 24, 23, 59, 0, 0, time.FixedZone("EST", -5*60*60))

	if !tracker.Warn(logger, "feed-a", 404, "https://example.test/feed", first) {
		t.Fatal("first permanent failure was not logged")
	}
	if tracker.Warn(logger, "feed-a", 410, "https://example.test/feed", first.Add(30*time.Minute)) {
		t.Fatal("second failure on the same UTC day was logged")
	}
	if !tracker.Warn(logger, "feed-a", 410, "https://example.test/feed", first.Add(20*time.Hour)) {
		t.Fatal("failure on the next UTC day was not logged")
	}
	if tracker.Warn(logger, "feed-b", 503, "https://example.test/feed", first) {
		t.Fatal("transient failure was logged as a permanent failure")
	}

	got := output.String()
	if strings.Count(got, "Data source feed-a is gone:") != 2 {
		t.Fatalf("warning output = %q, want two daily warnings", got)
	}
	if !strings.Contains(got, "HTTP 404 for https://example.test/feed") || !strings.Contains(got, "HTTP 410 for https://example.test/feed") {
		t.Fatalf("warning output omitted status or URL: %q", got)
	}
}

func TestWarningTrackerLogsConfigurationFailuresOncePerSourcePerUTCDay(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelWarn}))
	tracker := NewWarningTracker()
	first := time.Date(2026, 12, 24, 23, 59, 0, 0, time.FixedZone("EST", -5*60*60))

	if !tracker.WarnConfiguration(logger, "feed-a", 401, "https://example.test/feed", first) {
		t.Fatal("first configuration failure was not logged")
	}
	if tracker.WarnConfiguration(logger, "feed-a", 403, "https://example.test/feed", first.Add(30*time.Minute)) {
		t.Fatal("second configuration failure on the same UTC day was logged")
	}
	if !tracker.WarnConfiguration(logger, "feed-a", 405, "https://example.test/feed", first.Add(20*time.Hour)) {
		t.Fatal("configuration failure on the next UTC day was not logged")
	}
	if tracker.WarnConfiguration(logger, "feed-b", 503, "https://example.test/feed", first) {
		t.Fatal("transient failure was logged as a configuration failure")
	}

	got := output.String()
	if strings.Count(got, "has a configuration failure:") != 2 {
		t.Fatalf("warning output = %q, want two daily configuration warnings", got)
	}
	if !strings.Contains(got, "HTTP 401 for https://example.test/feed") || !strings.Contains(got, "HTTP 405 for https://example.test/feed") {
		t.Fatalf("warning output omitted status or URL: %q", got)
	}
}
