package prefsync

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

var testLanguages = []string{"en", "fr", "de"}

func TestImportDirectValuesWinAndRemainAdditive(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/preferences/sync/import?code=theme%3Dlight%26lang%3Dfr%26search_pref_units%3Dmetric&theme=dark&cookie_consent=no&search_owner_token=secret&search_pref_video_previews=0", nil)
	req.AddCookie(&http.Cookie{Name: "search_pref_category", Value: "news"})
	result := Import(req, "search", "en", testLanguages)
	if result.PreferenceSyncState.Theme != "dark" || result.PreferenceSyncState.Lang != "fr" || result.PreferenceSyncState.Prefs["units"] != "metric" || result.PreferenceSyncState.Prefs["category"] != "news" {
		t.Fatalf("unexpected merged state: %#v", result.PreferenceSyncState)
	}
	if !contains(result.Applied, "theme") || !contains(result.Applied, "lang") || !contains(result.Applied, "search_pref_units") {
		t.Fatalf("applied=%v", result.Applied)
	}
	if !contains(result.Ignored, "cookie_consent") || contains(result.Ignored, "code") || !contains(result.Ignored, "search_owner_token") || contains(result.Ignored, "search_pref_video_previews") {
		t.Fatalf("ignored=%v", result.Ignored)
	}
	w := httptest.NewRecorder()
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	Apply(w, req, "search", result)
	if len(w.Result().Cookies()) != 4 {
		t.Fatalf("set cookies=%v", w.Result().Cookies())
	}
	for _, cookie := range w.Result().Cookies() {
		if !cookie.Secure || cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.MaxAge != CookieMaxAge {
			t.Errorf("cookie attributes: %#v", cookie)
		}
	}
	if !strings.Contains(strings.Join(w.Header().Values("Set-Cookie"), ";"), "search_pref_units") {
		t.Fatal("app preference cookie not set")
	}
}

func TestImportPaddedCodeAndUnsupportedRegionFallback(t *testing.T) {
	encoded := base64.URLEncoding.EncodeToString([]byte("lang=fr-CA&search_pref_safe_search=2"))
	req := httptest.NewRequest(http.MethodGet, "/server/preferences/sync/import?code="+url.QueryEscape(encoded), nil)
	result := Import(req, "search", "en", testLanguages)
	if result.PreferenceSyncState.Lang != "fr" || result.PreferenceSyncState.Prefs["safe_search"] != "2" {
		t.Fatalf("state=%#v", result.PreferenceSyncState)
	}
}

func TestImportInvalidAndOversizedValuesAreIgnored(t *testing.T) {
	oversized := strings.Repeat("x", 2049)
	req := httptest.NewRequest(http.MethodGet, "/server/preferences/sync/import?theme=neon&lang=zz&search_pref_units=stones&search_pref_private=not+safe&code="+oversized, nil)
	result := Import(req, "search", "en", testLanguages)
	if result.PreferenceSyncState.Theme != "dark" || result.PreferenceSyncState.Lang != "en" || len(result.PreferenceSyncState.Prefs) != 0 {
		t.Fatalf("state=%#v", result.PreferenceSyncState)
	}
	for _, name := range []string{"theme", "lang", "search_pref_units", "search_pref_private"} {
		if !contains(result.Ignored, name) {
			t.Errorf("ignored list missing %s: %v", name, result.Ignored)
		}
	}
	if contains(result.Ignored, "code") {
		t.Errorf("control field code was reported as ignored: %v", result.Ignored)
	}
}

func TestImportControlFieldsAreNotReportedAsPreferences(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/preferences/sync/import?csrf_token=x&code=bad&redirect=%2Fsearch&action=save&consent_form=1&consent_preferences=on&consent_analytics=on&ccpa_opt_out=on", nil)
	result := Import(req, "search", "en", testLanguages)
	if len(result.Applied) != 0 || len(result.Ignored) != 0 {
		t.Fatalf("control fields affected result: applied=%v ignored=%v", result.Applied, result.Ignored)
	}
}

func TestExportCanonicalIncludesOnlyPreferences(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://search.example/server/preferences/sync", nil)
	req.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	req.AddCookie(&http.Cookie{Name: "lang", Value: "de"})
	req.AddCookie(&http.Cookie{Name: "search_pref_units", Value: "metric"})
	req.AddCookie(&http.Cookie{Name: "search_pref_save_history", Value: "0"})
	req.AddCookie(&http.Cookie{Name: "search_pref_font_size", Value: "large"})
	req.AddCookie(&http.Cookie{Name: "search_pref_results_density", Value: "compact"})
	req.AddCookie(&http.Cookie{Name: "search_pref_accent_color", Value: "#a1b2c3"})
	req.AddCookie(&http.Cookie{Name: "search_pref_custom_css", Value: "html{color:red}"})
	req.AddCookie(&http.Cookie{Name: "search_pref_video_previews", Value: "0"})
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: "secret"})
	state, fullURL, code := Export(req, "search", "en", testLanguages)
	if state.Theme != "light" || state.Lang != "de" || state.Prefs["units"] != "metric" || state.Prefs["save_history"] != "0" || state.Prefs["font_size"] != "large" || state.Prefs["results_density"] != "compact" || state.Prefs["accent_color"] != "#a1b2c3" || state.Prefs["custom_css"] != "html{color:red}" {
		t.Fatalf("state=%#v", state)
	}
	parsed, err := url.Parse(fullURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("search_pref_units") != "metric" || parsed.Query().Get("search_pref_save_history") != "0" || parsed.Query().Get("search_pref_font_size") != "large" || parsed.Query().Get("search_pref_results_density") != "compact" || parsed.Query().Get("search_pref_accent_color") != "#a1b2c3" || parsed.Query().Get("search_pref_custom_css") != "html{color:red}" || parsed.Query().Get("search_pref_video_previews") != "0" || parsed.Query().Get("cookie_consent") != "" {
		t.Fatalf("query=%s", parsed.RawQuery)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil || string(decoded) != parsed.RawQuery {
		t.Fatalf("code decode=%q err=%v query=%q", decoded, err, parsed.RawQuery)
	}
}

func TestExportOmitsURLWhenRequestOriginIsUnresolved(t *testing.T) {
	t.Setenv("DOMAIN", "")
	request := httptest.NewRequest(http.MethodGet, "http://localhost/server/preferences/sync", nil)
	_, fullURL, code := Export(request, "search", "en", testLanguages)
	if fullURL != "" {
		t.Fatalf("unresolved-origin export URL = %q, want empty", fullURL)
	}
	if code == "" {
		t.Fatal("preference code should remain available when the public origin is unresolved")
	}
}

func TestEnginePreferenceCookieCanBeExportedAndImported(t *testing.T) {
	value := "AQIDBA"
	request := httptest.NewRequest(http.MethodGet, "/server/preferences/sync", nil)
	request.AddCookie(&http.Cookie{Name: "search_pref_engines", Value: value})
	state, fullURL, code := Export(request, "search", "en", []string{"en"})
	if state.Prefs["engines"] != value || fullURL == "" || code == "" {
		t.Fatalf("exported engine preference state=%#v url=%q code=%q", state.Prefs, fullURL, code)
	}
	parsed, err := url.Parse(fullURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("search_pref_engines") != value {
		t.Fatalf("engine preferences missing from sync URL: %s", parsed.RawQuery)
	}
	importRequest := httptest.NewRequest(http.MethodGet, "/server/preferences/sync/import?search_pref_engines=AQIDBA&search_pref_engine_order=AQIDBA", nil)
	result := Import(importRequest, "search", "en", []string{"en"})
	if result.PreferenceSyncState.Prefs["engines"] != value {
		t.Fatalf("engine preference cookies did not round-trip through sync: %#v", result.PreferenceSyncState.Prefs)
	}
	if _, ok := result.PreferenceSyncState.Prefs["engine_order"]; ok {
		t.Fatal("sync import accepted the unsupported engine order preference")
	}
}

func TestImportValidatesVisualPreferences(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/preferences/sync/import?search_pref_font_size=large&search_pref_results_density=spacious&search_pref_accent_color=%23ABCDEF&search_pref_weather_units=metric&search_pref_custom_css=html%7Bcolor%3Ared%7D", nil)
	result := Import(req, "search", "en", testLanguages)
	if result.PreferenceSyncState.Prefs["font_size"] != "large" || result.PreferenceSyncState.Prefs["results_density"] != "spacious" || result.PreferenceSyncState.Prefs["accent_color"] != "#ABCDEF" || result.PreferenceSyncState.Prefs["weather_units"] != "metric" || result.PreferenceSyncState.Prefs["custom_css"] != "html{color:red}" {
		t.Fatalf("valid values not imported: %#v", result.PreferenceSyncState.Prefs)
	}
	invalid := httptest.NewRequest(http.MethodGet, "/server/preferences/sync/import?search_pref_font_size=huge&search_pref_results_density=tight&search_pref_accent_color=red&search_pref_weather_units=kelvin&search_pref_custom_css=html%7Bbackground%3Aurl%28x%29%7D", nil)
	result = Import(invalid, "search", "en", testLanguages)
	if len(result.PreferenceSyncState.Prefs) != 0 || !contains(result.Ignored, "search_pref_font_size") || !contains(result.Ignored, "search_pref_results_density") || !contains(result.Ignored, "search_pref_accent_color") || !contains(result.Ignored, "search_pref_weather_units") || !contains(result.Ignored, "search_pref_custom_css") {
		t.Fatalf("invalid visual values were not rejected: %#v", result)
	}
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}
