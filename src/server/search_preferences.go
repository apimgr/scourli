package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/model"
)

type searchPreferences struct {
	Theme             string
	DefaultCategory   model.Category
	SafeSearch        int
	ResultsPerPage    int
	NewTab            bool
	KeyboardShortcuts bool
}

func parseSearchPreferences(raw string) searchPreferences {
	prefs := searchPreferences{
		Theme:             "",
		DefaultCategory:   model.CategoryGeneral,
		SafeSearch:        1,
		ResultsPerPage:    100,
		NewTab:            true,
		KeyboardShortcuts: true,
	}

	raw = strings.TrimSpace(raw)
	if raw == "" {
		return prefs
	}

	if decoded, err := base64.RawURLEncoding.DecodeString(raw); err == nil && len(decoded) > 0 {
		raw = strings.TrimSpace(string(decoded))
	}

	if strings.HasPrefix(raw, "{") {
		var payload map[string]interface{}
		if err := json.Unmarshal([]byte(raw), &payload); err == nil {
			if theme, ok := payload["theme"].(string); ok {
				prefs.Theme = normalizeThemePreference(theme)
			}
			if category, ok := payload["default_category"].(string); ok {
				prefs.DefaultCategory = model.ParseCategory(category)
			}
			if safeSearch, ok := payload["safe_search"].(float64); ok {
				prefs.SafeSearch = normalizeSafeSearch(int(safeSearch))
			}
			if resultsPerPage, ok := payload["results_per_page"].(float64); ok {
				prefs.ResultsPerPage = normalizeResultsPerPage(int(resultsPerPage))
			}
			if newTab, ok := parsePreferenceBoolean(payload["new_tab"], prefs.NewTab); ok {
				prefs.NewTab = newTab
			}
			if keyboardShortcuts, ok := parsePreferenceBoolean(payload["keyboard_shortcuts"], prefs.KeyboardShortcuts); ok {
				prefs.KeyboardShortcuts = keyboardShortcuts
			}
			return prefs
		}
	}

	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		key, value, found := strings.Cut(part, "=")
		if !found {
			continue
		}

		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)

		switch key {
		case "t":
			prefs.Theme = normalizeThemePreference(value)
		case "c":
			prefs.DefaultCategory = model.ParseCategory(value)
		case "s":
			prefs.SafeSearch = normalizeSafeSearchAlias(value)
		case "r":
			if parsed, err := strconv.Atoi(value); err == nil {
				prefs.ResultsPerPage = normalizeResultsPerPage(parsed)
			}
		case "n":
			if parsed, err := config.ParseBool(value, prefs.NewTab); err == nil {
				prefs.NewTab = parsed
			}
		case "k":
			if parsed, err := config.ParseBool(value, prefs.KeyboardShortcuts); err == nil {
				prefs.KeyboardShortcuts = parsed
			}
		}
	}

	return prefs
}

func validateSearchPreferenceBooleans(raw string) error {
	raw = strings.TrimSpace(raw)
	if decoded, err := base64.RawURLEncoding.DecodeString(raw); err == nil && len(decoded) > 0 {
		raw = strings.TrimSpace(string(decoded))
	}
	if strings.HasPrefix(raw, "{") {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return nil
		}
		for _, key := range []string{"new_tab", "keyboard_shortcuts"} {
			encoded, found := payload[key]
			if !found {
				continue
			}
			var booleanValue bool
			if json.Unmarshal(encoded, &booleanValue) == nil {
				continue
			}
			var stringValue string
			if json.Unmarshal(encoded, &stringValue) != nil {
				return fmt.Errorf("invalid boolean preference %q", key)
			}
			if _, err := config.ParseBool(stringValue, false); err != nil {
				return fmt.Errorf("invalid boolean preference %q", key)
			}
		}
		return nil
	}
	for _, part := range strings.Split(raw, ";") {
		key, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found || (strings.TrimSpace(key) != "n" && strings.TrimSpace(key) != "k") {
			continue
		}
		if _, err := config.ParseBool(strings.TrimSpace(value), false); err != nil {
			return fmt.Errorf("invalid boolean preference %q", strings.TrimSpace(key))
		}
	}
	return nil
}

func parsePreferenceBoolean(value any, defaultValue bool) (bool, bool) {
	var raw string
	switch typed := value.(type) {
	case bool:
		raw = strconv.FormatBool(typed)
	case string:
		raw = typed
	default:
		return defaultValue, false
	}
	parsed, err := config.ParseBool(raw, defaultValue)
	return parsed, err == nil
}

func normalizeThemePreference(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "d", "dark":
		return ThemeDark
	case "l", "light":
		return ThemeLight
	case "a", "auto", "system":
		return ThemeAuto
	default:
		return ""
	}
}

func normalizeSafeSearchAlias(value string) int {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "o", "off", "0":
		return 0
	case "m", "moderate", "1":
		return 1
	case "s", "strict", "2":
		return 2
	default:
		return 1
	}
}

func normalizeSafeSearch(value int) int {
	if value < 0 || value > 2 {
		return 1
	}
	return value
}

func normalizeResultsPerPage(value int) int {
	if value < 1 {
		return 100
	}
	if value > 100 {
		return 100
	}
	return value
}
