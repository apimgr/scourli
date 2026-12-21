package format

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
)

func TestDuration(t *testing.T) {
	translate := func(key string, count int) string {
		unit := key[len("plurals.duration."):]
		if count == 1 {
			return unit[:len(unit)-1]
		}
		return unit
	}
	tests := []struct {
		value time.Duration
		want  string
	}{
		{time.Second, "1 second"},
		{45 * time.Second, "45 seconds"},
		{3 * time.Minute, "3 minutes"},
		{2*time.Minute + 5*time.Second, "2 minutes 5 seconds"},
		{2 * time.Hour, "2 hours"},
		{time.Hour + 30*time.Minute, "1 hour 30 minutes"},
		{3*24*time.Hour + 4*time.Hour, "3 days 4 hours"},
	}
	for _, test := range tests {
		if got := Duration(test.value, "en", translate); got != test.want {
			t.Errorf("Duration(%s) = %q, want %q", test.value, got, test.want)
		}
	}
}

func TestSize(t *testing.T) {
	translate := func(key string, count int) string {
		unit := key[len("plurals.size."):]
		if count == 1 && unit != "bytes" {
			return unit[:len(unit)-1]
		}
		if count == 1 && unit == "bytes" {
			return "byte"
		}
		return unit
	}
	tests := []struct {
		value uint64
		want  string
	}{
		{1, "1 byte"},
		{512, "512 bytes"},
		{1024, "1 kilobyte"},
		{2560, "2.5 kilobytes"},
		{5 * 1024 * 1024 * 1024, "5 gigabytes"},
		{1319413953331, "1.2 terabytes"},
	}
	for _, test := range tests {
		if got := Size(test.value, "en", translate); got != test.want {
			t.Errorf("Size(%d) = %q, want %q", test.value, got, test.want)
		}
	}
}

func TestCount(t *testing.T) {
	if got := Count(12847, "en"); got != "12,847" {
		t.Errorf("Count() = %q, want %q", got, "12,847")
	}
	if got := Count(12847, "de"); got != "12.847" {
		t.Errorf("Count() = %q, want %q", got, "12.847")
	}
}

func TestFormatTimeInZoneUsesLocaleAndExplicitZone(t *testing.T) {
	value := time.Date(2026, time.March, 4, 17, 6, 7, 0, time.UTC)
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := FormatTimeInZone(value, "en", newYork), "March 04, 2026 at 12:06:07 EST"; got != want {
		t.Fatalf("English timestamp = %q, want %q", got, want)
	}
	if got, want := FormatTimeInZone(value, "de", time.UTC), "04.03.2026 17:06:07 UTC"; got != want {
		t.Fatalf("German timestamp = %q, want %q", got, want)
	}
	if got, want := FormatDateInZone(value, "de", time.UTC), "04.03.2026"; got != want {
		t.Fatalf("German date = %q, want %q", got, want)
	}
	if got, want := FormatClockInZone(value, "de", time.UTC), "17:06"; got != want {
		t.Fatalf("German clock = %q, want %q", got, want)
	}
	if got := FormatTimeInZone(value, "ar", time.UTC); got == "March 04, 2026 at 17:06:07 UTC" {
		t.Fatalf("Arabic timestamp was not localized: %q", got)
	}
}

func TestFormatTimeUsesTorUTCAndConfiguredServerZone(t *testing.T) {
	t.Setenv("TZ", "America/Los_Angeles")
	value := time.Date(2026, time.March, 4, 17, 6, 7, 0, time.UTC)
	request := httptest.NewRequest("GET", "http://search.example.test/", nil)
	if got, want := FormatTime(request, value, "en"), "March 04, 2026 at 09:06:07 PST"; got != want {
		t.Fatalf("server-zone timestamp = %q, want %q", got, want)
	}
	torRequest := httputil.WithOverlayURLContext(httptest.NewRequest("GET", "http://search.onion/", nil), "search.onion", "", false)
	if got, want := FormatTime(torRequest, value, "en"), "March 04, 2026 at 17:06:07 UTC"; got != want {
		t.Fatalf("Tor timestamp = %q, want %q", got, want)
	}
}
