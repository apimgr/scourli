package format

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
)

var englishMonths = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}

// FormatTimeInZone formats a user-facing time with the locale's datetime
// layout and an explicit time zone.
func FormatTimeInZone(value time.Time, lang string, zone *time.Location) string {
	if zone == nil {
		zone = time.UTC
	}
	layout := localeValue(lang, "format.datetime", "January 02, 2006 at 15:04:05 MST")
	formatted := value.In(zone).Format(layout)
	monthNames := strings.Split(localeValue(lang, "format.months", strings.Join(englishMonths, "|")), "|")
	if len(monthNames) == len(englishMonths) {
		for index, month := range englishMonths {
			formatted = strings.ReplaceAll(formatted, month, monthNames[index])
		}
	}
	formatted = strings.ReplaceAll(formatted, "AM", localeValue(lang, "format.am", "AM"))
	formatted = strings.ReplaceAll(formatted, "PM", localeValue(lang, "format.pm", "PM"))
	return localizeDigits(formatted, localeValue(lang, "format.digits", "0123456789"))
}

// FormatDateInZone formats a user-facing date with the locale's date layout.
func FormatDateInZone(value time.Time, lang string, zone *time.Location) string {
	if zone == nil {
		zone = time.UTC
	}
	formatted := value.In(zone).Format(localeValue(lang, "format.date", "01/02/2006"))
	return localizeDigits(formatted, localeValue(lang, "format.digits", "0123456789"))
}

// FormatMonthYearInZone formats a calendar heading with localized month and digits.
func FormatMonthYearInZone(value time.Time, lang string, zone *time.Location) string {
	if zone == nil {
		zone = time.UTC
	}
	value = value.In(zone)
	months := strings.Split(localeValue(lang, "format.months", strings.Join(englishMonths, "|")), "|")
	month := value.Month().String()
	if len(months) == len(englishMonths) {
		month = months[int(value.Month())-1]
	}
	return month + " " + localizeDigits(value.Format("2006"), localeValue(lang, "format.digits", "0123456789"))
}

// FormatClockInZone formats a user-facing time with the locale's time layout.
func FormatClockInZone(value time.Time, lang string, zone *time.Location) string {
	if zone == nil {
		zone = time.UTC
	}
	formatted := value.In(zone).Format(localeValue(lang, "format.time", "3:04 PM"))
	formatted = strings.ReplaceAll(formatted, "AM", localeValue(lang, "format.am", "AM"))
	formatted = strings.ReplaceAll(formatted, "PM", localeValue(lang, "format.pm", "PM"))
	return localizeDigits(formatted, localeValue(lang, "format.digits", "0123456789"))
}

// FormatTime selects UTC for a configured Tor overlay request and otherwise
// uses the configured TZ environment value or the server's specified default.
func FormatTime(request *http.Request, value time.Time, lang string) string {
	if request == nil {
		return FormatTimeInZone(value, lang, ServerLocation())
	}
	return FormatTimeInContext(request.Context(), value, lang)
}

// FormatTimeInContext formats a timestamp using URL context attached by the
// server request bridge.
func FormatTimeInContext(ctx context.Context, value time.Time, lang string) string {
	return FormatTimeInZone(value, lang, LocationInContext(ctx))
}

// FormatDateInContext formats a date using the request's overlay time zone.
func FormatDateInContext(ctx context.Context, value time.Time, lang string) string {
	return FormatDateInZone(value, lang, LocationInContext(ctx))
}

// LocationInContext returns UTC for Tor requests and the configured server
// zone for every other request.
func LocationInContext(ctx context.Context) *time.Location {
	if overlay, ok := httputil.OverlayURLFromContext(ctx); ok && overlay.Kind == "tor" {
		return time.UTC
	}
	return ServerLocation()
}

// ClientLocation returns the user's machine zone, honoring TZ when set.
func ClientLocation() *time.Location {
	if zone := strings.TrimSpace(os.Getenv("TZ")); zone != "" {
		if location, err := time.LoadLocation(zone); err == nil {
			return location
		}
	}
	if time.Local != nil {
		return time.Local
	}
	return time.UTC
}

// ServerLocation returns the configured server zone without consulting the
// host's implicit local zone.
func ServerLocation() *time.Location {
	zone := strings.TrimSpace(os.Getenv("TZ"))
	if zone == "" {
		zone = "America/New_York"
	}
	if location, err := time.LoadLocation(zone); err == nil {
		return location
	}
	return time.UTC
}

func localeValue(lang, key, fallback string) string {
	value := i18n.T(lang, key)
	if value == key || value == "" {
		return fallback
	}
	return value
}

func localizeDigits(value, digits string) string {
	target := []rune(digits)
	if len(target) != 10 {
		return value
	}
	var result strings.Builder
	for _, character := range value {
		if character >= '0' && character <= '9' {
			result.WriteRune(target[character-'0'])
		} else {
			result.WriteRune(character)
		}
	}
	return result.String()
}
