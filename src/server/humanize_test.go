package server

import (
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/i18n"
)

func TestLocalizedHumanValues(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"english duration", formatLocalizedDuration(2*time.Minute+5*time.Second, "en", manager), "2 minutes 5 seconds"},
		{"french duration", formatLocalizedDuration(time.Second, "fr", manager), "1 seconde"},
		{"english size", formatLocalizedSize(2560, "en", manager), "2.5 kilobytes"},
		{"french size", formatLocalizedSize(1, "fr", manager), "1 octet"},
		{"english count", formatLocalizedCount(int64(12847), "en"), "12,847"},
		{"german count", formatLocalizedCount(int64(12847), "de"), "12.847"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.got != test.want {
				t.Errorf("got %q, want %q", test.got, test.want)
			}
		})
	}
}

func TestLocalizedHealthDurationKeepsTwoLargestUnits(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatal(err)
	}
	if got := formatLocalizedHealthDuration("3d 4h 5m", "en", manager); got != "3 days 4 hours" {
		t.Errorf("formatLocalizedHealthDuration() = %q, want %q", got, "3 days 4 hours")
	}
}
