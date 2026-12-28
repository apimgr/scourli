package prefsync

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
)

const CookieMaxAge = 31536000

const (
	WidgetCookieName          = "search_widgets"
	WidgetCookieDisabledValue = "none"
)

var (
	keyPattern             = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	preferenceValuePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

var controlFields = map[string]bool{
	"csrf_token": true, "code": true, "redirect": true, "action": true,
	"consent_form": true, "consent_preferences": true, "consent_analytics": true,
	"ccpa_opt_out": true,
}

var preferenceEnums = map[string]map[string]bool{
	"category":         {"general": true, "images": true, "videos": true, "news": true, "maps": true, "files": true, "music": true, "science": true, "it": true, "social": true},
	"safe_search":      {"0": true, "1": true, "2": true},
	"results_per_page": {"10": true, "20": true, "30": true, "50": true, "100": true},
	"units":            {"metric": true, "imperial": true},
	"weather_units":    {"auto": true, "metric": true, "imperial": true},
	"font_size":        {"small": true, "medium": true, "large": true},
	"results_density":  {"compact": true, "comfortable": true, "spacious": true},
}

var booleanPreferences = map[string]bool{
	"new_tab": true, "keyboard_shortcuts": true, "save_history": true,
}

type PreferenceSyncState struct {
	Theme string            `json:"theme"`
	Lang  string            `json:"lang"`
	Prefs map[string]string `json:"prefs"`
}

type ImportResult struct {
	PreferenceSyncState PreferenceSyncState `json:"-"`
	Applied             []string            `json:"applied"`
	Ignored             []string            `json:"ignored"`
}

func Current(r *http.Request, projectName, defaultLang string, supported []string) PreferenceSyncState {
	state := PreferenceSyncState{Theme: "dark", Lang: canonicalLanguage(defaultLang, supported), Prefs: map[string]string{}}
	if cookie, err := r.Cookie("theme"); err == nil && validTheme(cookie.Value) {
		state.Theme = cookie.Value
	}
	if cookie, err := r.Cookie("lang"); err == nil {
		if value := canonicalLanguage(cookie.Value, supported); value != "" {
			state.Lang = value
		}
	}
	prefix := projectName + "_pref_"
	for _, cookie := range r.Cookies() {
		if !strings.HasPrefix(cookie.Name, prefix) {
			continue
		}
		key := strings.TrimPrefix(cookie.Name, prefix)
		if keyPattern.MatchString(key) && validPref(key, cookie.Value) {
			state.Prefs[key] = cookie.Value
		}
	}
	return state
}

// HasPreferenceConsent reports whether the request carries an explicit
// acceptance of the non-essential preference cookie category.
func HasPreferenceConsent(r *http.Request) bool {
	if r == nil {
		return false
	}
	cookie, err := r.Cookie("cookie_consent")
	if err != nil || cookie.Value == "" {
		return false
	}
	raw, err := url.PathUnescape(cookie.Value)
	if err != nil {
		raw = cookie.Value
	}
	var consent struct {
		Preferences bool `json:"preferences"`
	}
	return json.Unmarshal([]byte(raw), &consent) == nil && consent.Preferences
}

func Export(r *http.Request, projectName, defaultLang string, supported []string) (PreferenceSyncState, string, string) {
	state := Current(r, projectName, defaultLang, supported)
	values := url.Values{"theme": {state.Theme}, "lang": {state.Lang}}
	for key, value := range state.Prefs {
		values.Set(projectName+"_pref_"+key, value)
	}
	query := values.Encode()
	code := base64.RawURLEncoding.EncodeToString([]byte(query))
	base, err := url.Parse(httputil.BuildURL(r, "/server/preferences/sync/import"))
	if err != nil || !base.IsAbs() || base.Host == "" {
		return state, "", code
	}
	base.RawQuery = query
	return state, base.String(), code
}

func Import(r *http.Request, projectName, defaultLang string, supported []string) ImportResult {
	state := Current(r, projectName, defaultLang, supported)
	query := r.URL.Query()
	decoded := url.Values{}
	code := strings.TrimSpace(query.Get("code"))
	if len(code) <= 2048 && code != "" {
		if index := strings.Index(code, "?"); index >= 0 {
			code = code[index+1:]
		}
		var text string
		if strings.Contains(code, "=") {
			trimmed := strings.TrimRight(code, "=")
			if len(trimmed) > 0 && len(code)-len(trimmed) <= 2 && !strings.ContainsAny(trimmed, "&%") {
				if data, err := base64.URLEncoding.DecodeString(code); err == nil {
					text = string(data)
				}
			}
			if text == "" {
				text = code
			}
		} else {
			if data, err := base64.RawURLEncoding.DecodeString(code); err == nil {
				text = string(data)
			} else if data, err := base64.URLEncoding.DecodeString(code); err == nil {
				text = string(data)
			}
		}
		if text != "" && utf8.ValidString(text) {
			if values, err := url.ParseQuery(text); err == nil {
				decoded = values
			}
		}
	}
	keys := map[string]bool{}
	for key := range decoded {
		if !controlFields[key] {
			keys[key] = true
		}
	}
	for key := range query {
		if !controlFields[key] {
			keys[key] = true
		}
	}
	allKeys := make([]string, 0, len(keys))
	for key := range keys {
		allKeys = append(allKeys, key)
	}
	sort.Strings(allKeys)
	result := ImportResult{PreferenceSyncState: state, Applied: []string{}, Ignored: []string{}}
	for i, name := range allKeys {
		if i >= 32 {
			result.Ignored = append(result.Ignored, name)
			continue
		}
		if name == "code" {
			continue
		}
		values, direct := query[name]
		if !direct {
			values = decoded[name]
		}
		if len(values) == 0 {
			result.Ignored = append(result.Ignored, name)
			continue
		}
		value := values[0]
		if len(value) > 64 {
			result.Ignored = append(result.Ignored, name)
			continue
		}
		valid := false
		switch name {
		case "theme":
			valid = validTheme(value)
			if valid {
				result.PreferenceSyncState.Theme = value
			}
		case "lang":
			canonical := canonicalLanguage(value, supported)
			valid = canonical != ""
			if valid {
				result.PreferenceSyncState.Lang = canonical
			}
		default:
			prefix := projectName + "_pref_"
			if strings.HasPrefix(name, prefix) {
				key := strings.TrimPrefix(name, prefix)
				valid = keyPattern.MatchString(key) && validPref(key, value)
				if valid {
					result.PreferenceSyncState.Prefs[key] = value
				}
			}
		}
		if valid {
			result.Applied = append(result.Applied, name)
		} else {
			result.Ignored = append(result.Ignored, name)
		}
	}
	sort.Strings(result.Applied)
	sort.Strings(result.Ignored)
	return result
}

func Apply(w http.ResponseWriter, r *http.Request, projectName string, result ImportResult) {
	secure := strings.HasPrefix(strings.ToLower(httputil.BuildURL(r, "/")), "https://")
	set := func(name, value string) {
		http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: CookieMaxAge, SameSite: http.SameSiteLaxMode, Secure: secure, HttpOnly: true})
	}
	for _, name := range result.Applied {
		switch name {
		case "theme":
			set("theme", result.PreferenceSyncState.Theme)
		case "lang":
			set("lang", result.PreferenceSyncState.Lang)
		default:
			prefix := projectName + "_pref_"
			if strings.HasPrefix(name, prefix) {
				set(name, result.PreferenceSyncState.Prefs[strings.TrimPrefix(name, prefix)])
			}
		}
	}
}

// NormalizeWidgetOrder filters unknown and duplicate widget names while
// preserving the first occurrence of each supported name.
func NormalizeWidgetOrder(submitted []string, known map[string]bool) []string {
	ordered := make([]string, 0, len(submitted))
	seen := make(map[string]bool, len(submitted))
	for _, name := range submitted {
		name = strings.TrimSpace(name)
		if name == "" || !known[name] || seen[name] {
			continue
		}
		seen[name] = true
		ordered = append(ordered, name)
	}
	return ordered
}

// MoveWidgetOrder moves one enabled widget by one position when the direction
// is valid and the requested move stays within the current list.
func MoveWidgetOrder(widgets []string, name, direction string) ([]string, bool) {
	if direction != "up" && direction != "down" {
		return nil, false
	}
	ordered := append([]string(nil), widgets...)
	for index, candidate := range ordered {
		if candidate != name {
			continue
		}
		next := index - 1
		if direction == "down" {
			next = index + 1
		}
		if next < 0 || next >= len(ordered) {
			return nil, false
		}
		ordered[index], ordered[next] = ordered[next], ordered[index]
		return ordered, true
	}
	return nil, false
}

// WidgetOrderFromCookie returns the validated saved order or a copy of the
// supplied defaults when no usable cookie exists.
func WidgetOrderFromCookie(r *http.Request, defaults []string, known map[string]bool) []string {
	cookie, err := r.Cookie(WidgetCookieName)
	if err != nil || cookie.Value == "" {
		return append([]string(nil), defaults...)
	}
	if cookie.Value == WidgetCookieDisabledValue {
		return []string{}
	}
	return NormalizeWidgetOrder(strings.Split(cookie.Value, ","), known)
}

// SetWidgetOrderCookie writes an ordered widget selection. An explicit empty
// selection uses a sentinel so it remains distinct from an unset cookie.
func SetWidgetOrderCookie(w http.ResponseWriter, r *http.Request, submitted []string, known map[string]bool) []string {
	ordered := NormalizeWidgetOrder(submitted, known)
	value := strings.Join(ordered, ",")
	if value == "" {
		value = WidgetCookieDisabledValue
	}
	http.SetCookie(w, &http.Cookie{
		Name:     WidgetCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   CookieMaxAge,
		SameSite: http.SameSiteLaxMode,
		HttpOnly: true,
		Secure:   strings.HasPrefix(strings.ToLower(httputil.BuildURL(r, "/")), "https://"),
	})
	return ordered
}

func validTheme(value string) bool { return value == "dark" || value == "light" || value == "auto" }

func validPref(key, value string) bool {
	if key == "engine_order" {
		return false
	}
	if key == "custom_css" {
		return ValidCustomCSS(value)
	}
	if key == "accent_color" {
		return ValidAccentColor(value)
	}
	if key == "engines" {
		if len(value) == 0 || len(value) > 64 {
			return false
		}
		_, err := base64.RawURLEncoding.DecodeString(value)
		return err == nil
	}
	if booleanPreferences[key] {
		_, err := config.ParseBool(value, false)
		return err == nil
	}
	if options, ok := preferenceEnums[key]; ok {
		return options[value]
	}
	return preferenceValuePattern.MatchString(value)
}

func ValidCustomCSS(value string) bool {
	if len(value) == 0 || len(value) > 64 || strings.Contains(strings.ToLower(value), "url") {
		return false
	}
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') {
			continue
		}
		if strings.ContainsRune(" #{}:;.,()_%!*-", char) {
			continue
		}
		return false
	}
	return true
}

func ValidAccentColor(value string) bool {
	if len(value) != 7 || value[0] != '#' {
		return false
	}
	for _, digit := range value[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", digit) {
			return false
		}
	}
	return true
}

func canonicalLanguage(value string, supported []string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	for _, candidate := range supported {
		if strings.EqualFold(candidate, value) {
			return candidate
		}
	}
	if index := strings.IndexAny(value, "-_"); index >= 0 {
		base := value[:index]
		for _, candidate := range supported {
			if strings.EqualFold(candidate, base) {
				return candidate
			}
		}
	}
	return ""
}
