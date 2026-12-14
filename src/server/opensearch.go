package server

import (
	"encoding/xml"
	"fmt"
	"github.com/apimgr/search/src/common/requestid"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/apimgr/search/src/api"
	"github.com/apimgr/search/src/common/closeutil"
	localizedformat "github.com/apimgr/search/src/common/format"
	"github.com/apimgr/search/src/common/httputil"
	"github.com/apimgr/search/src/common/i18n"
	"github.com/apimgr/search/src/common/prefsync"
	"github.com/apimgr/search/src/common/version"
	"github.com/apimgr/search/src/config"
)

// OpenSearchDescription represents the OpenSearch XML format
type OpenSearchDescription struct {
	XMLName        xml.Name         `xml:"OpenSearchDescription"`
	XMLNS          string           `xml:"xmlns,attr"`
	ShortName      string           `xml:"ShortName"`
	Description    string           `xml:"Description"`
	Tags           string           `xml:"Tags,omitempty"`
	Contact        string           `xml:"Contact,omitempty"`
	LongName       string           `xml:"LongName,omitempty"`
	Image          *OpenSearchImage `xml:"Image,omitempty"`
	URLs           []OpenSearchURL  `xml:"Url"`
	InputEncoding  string           `xml:"InputEncoding"`
	OutputEncoding string           `xml:"OutputEncoding"`
}

// OpenSearchImage represents the search engine icon
type OpenSearchImage struct {
	Width  int    `xml:"width,attr"`
	Height int    `xml:"height,attr"`
	Type   string `xml:"type,attr"`
	URL    string `xml:",chardata"`
}

// OpenSearchURL represents a search URL template
type OpenSearchURL struct {
	Type     string `xml:"type,attr"`
	Method   string `xml:"method,attr,omitempty"`
	Template string `xml:"template,attr"`
	Rel      string `xml:"rel,attr,omitempty"`
}

// handleOpenSearch generates the OpenSearch XML description
func (s *Server) handleOpenSearch(w http.ResponseWriter, r *http.Request) {
	// Get custom name from query parameter if provided
	customName := r.URL.Query().Get("name")

	// Determine values
	shortName := s.config.Search.OpenSearch.ShortName
	if shortName == "" {
		shortName = s.config.Server.Title
	}
	if customName != "" {
		shortName = customName
	}

	description := s.config.Search.OpenSearch.Description
	if description == "" {
		description = s.config.Server.Description
	}

	longName := s.config.Search.OpenSearch.LongName
	if longName == "" {
		longName = shortName
	}

	contact := s.config.Search.OpenSearch.Contact
	if contact == "" && s.config.Server.Contact.General.Email != "" {
		contact = s.config.Server.Contact.General.Email
	}
	if contact == "" && s.config.Server.Contact.Admin.Email != "" {
		contact = s.config.Server.Contact.Admin.Email
	}

	// Build OpenSearch description
	urls := make([]OpenSearchURL, 0, 2)
	if searchURL, ok := httputil.BuildAbsoluteURL(r, "/search?q={searchTerms}"); ok {
		urls = append(urls, OpenSearchURL{Type: "text/html", Method: "get", Template: searchURL})
	}
	if suggestionsURL, ok := httputil.BuildAbsoluteURL(r, api.APIPrefix+"/autocomplete?q={searchTerms}"); ok {
		urls = append(urls, OpenSearchURL{Type: "application/x-suggestions+json", Template: suggestionsURL, Rel: "suggestions"})
	}
	osd := &OpenSearchDescription{
		XMLNS:          "http://a9.com/-/spec/opensearch/1.1/",
		ShortName:      shortName,
		Description:    description,
		Tags:           s.config.Search.OpenSearch.Tags,
		Contact:        contact,
		LongName:       longName,
		InputEncoding:  "UTF-8",
		OutputEncoding: "UTF-8",
		URLs:           urls,
	}

	// Add image if configured
	if s.config.Search.OpenSearch.Image != "" {
		imageURL := s.config.Search.OpenSearch.Image
		if !strings.HasPrefix(imageURL, "http") {
			imageURL = httputil.BuildURL(r, imageURL)
		}
		if imageURL != "" {
			osd.Image = &OpenSearchImage{
				Width:  64,
				Height: 64,
				Type:   "image/png",
				URL:    imageURL,
			}
		}
	}

	// Render XML
	w.Header().Set("Content-Type", "application/opensearchdescription+xml; charset=utf-8")

	// Write XML header
	if _, err := w.Write([]byte(xml.Header)); err != nil {
		slog.Debug("failed to write OpenSearch XML header", "error", err)
		return
	}

	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(osd); err != nil {
		localizedHTTPError(w, r, http.StatusInternalServerError, "errors.server_error")
		return
	}
}

// handleBangProxy handles proxied bang requests for privacy
func (s *Server) handleBangProxy(w http.ResponseWriter, r *http.Request) {
	targetURL := r.URL.Query().Get("url")
	if targetURL == "" {
		localizedHTTPError(w, r, http.StatusBadRequest, "opensearch.missing_url")
		return
	}

	// Validate URL
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		localizedHTTPError(w, r, http.StatusBadRequest, "opensearch.invalid_url")
		return
	}

	// Only allow HTTP/HTTPS
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		localizedHTTPError(w, r, http.StatusBadRequest, "opensearch.invalid_url_scheme")
		return
	}

	// SSRF prevention: reject localhost and private/internal IPs
	if err := validateNotPrivateProxy(parsedURL.Hostname()); err != nil {
		localizedHTTPError(w, r, http.StatusBadRequest, "opensearch.url_not_allowed")
		return
	}

	// Create HTTP client with timeout
	client := httputil.RetryingClient(&http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Follow up to 10 redirects
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			return nil
		},
	})

	// Note: Tor SOCKS proxy support can be added here if needed
	// For now, the proxy makes direct requests

	// Create request
	req, err := requestid.NewRequestWithContext(r.Context(), http.MethodGet, targetURL, nil)
	if err != nil {
		localizedHTTPError(w, r, http.StatusInternalServerError, "opensearch.request_create_failed")
		return
	}

	// Set headers to appear as a normal browser
	req.Header.Set("User-Agent", version.BrowserUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.5")
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	req.Header.Set("DNT", "1")
	req.Header.Set("Connection", "keep-alive")
	req.Header.Set("Upgrade-Insecure-Requests", "1")

	// Execute request
	resp, err := client.Do(req)
	if err != nil {
		// If proxy fails, fall back to redirect
		http.Redirect(w, r, targetURL, http.StatusFound)
		return
	}
	defer closeutil.Close(resp.Body)

	// Copy response headers (selective)
	for _, header := range []string{"Content-Type", "Content-Disposition", "Cache-Control"} {
		if val := resp.Header.Get(header); val != "" {
			w.Header().Set(header, val)
		}
	}

	// Remove tracking headers
	w.Header().Del("Set-Cookie")

	// Set status code
	w.WriteHeader(resp.StatusCode)

	// Copy body
	if _, err := io.Copy(w, resp.Body); err != nil {
		slog.Debug("failed to stream OpenSearch response", "error", err)
	}
}

// handlePreferences handles the user preferences page
func (s *Server) handlePreferences(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		s.handleGeneralPreferencesSave(w, r)
		return
	}

	s.renderPreferences(w, r, nil)
}

func (s *Server) handlePreferencesTools(w http.ResponseWriter, r *http.Request) {
	data := s.newPageData(w, r, "Preferences", "preferences_tools")
	data.Data = map[string]interface{}{
		"bangs":      s.bangManager.GetAll(),
		"categories": s.bangManager.GetCategories(),
	}
	if err := s.renderer.RenderContext(r.Context(), w, "preferences_tools", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

func (s *Server) renderPreferences(w http.ResponseWriter, r *http.Request, extra map[string]interface{}) {
	data := s.newPageData(w, r, "Preferences", "preferences")
	data.Prefs = resolveGeneralPrefs(r)

	data.EnabledWidgets = s.homepageWidgetOrder(r)

	// Get all available bangs for display
	data.Data = map[string]interface{}{
		"bangs":             s.bangManager.GetAll(),
		"categories":        s.bangManager.GetCategories(),
		"builtins":          s.bangManager.GetBuiltins(),
		"preferenceEngines": s.enginePreferenceRows(r),
		"cancelURL":         preferenceRedirect(r),
		"preferencesPages":  s.preferencesPages(),
	}
	pageValues := data.Data.(map[string]interface{})
	for key, value := range extra {
		pageValues[key] = value
	}

	if err := s.renderer.RenderContext(r.Context(), w, "preferences", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

func (s *Server) renderPreferencesSync(w http.ResponseWriter, r *http.Request, values map[string]interface{}) {
	data := s.newPageData(w, r, "Sync preferences", "preferences_sync")
	data.Data = map[string]interface{}{"syncURL": "", "syncCode": "", "cancelURL": "/server/preferences"}
	for key, value := range values {
		data.Data.(map[string]interface{})[key] = value
	}
	if err := s.renderer.RenderContext(r.Context(), w, "preferences_sync", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

func formatOwnerTime(request *http.Request, value *time.Time, lang string) string {
	if value == nil {
		return i18n.T(lang, "preferences.owner_tokens.never")
	}
	return localizedformat.FormatTime(request, *value, lang)
}

// handlePreferencesSave handles saving non-widget user preferences (acknowledged client-side).
func (s *Server) handlePreferencesSave(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]interface{}{
		"ok":   true,
		"data": map[string]string{},
	})
}

// generalPrefCookieMaxAge matches widgetCookieMaxAge / theme+units cookies in
// app.js (31536000 seconds = 1 year).
const generalPrefCookieMaxAge = 31536000

// validDefaultCategories mirrors the <option> values in preferences.tmpl's
// #default-category select.
var validDefaultCategories = map[string]bool{
	"general": true, "images": true, "videos": true, "news": true,
	"maps": true, "files": true, "music": true, "science": true,
	"it": true, "social": true,
}

// validResultsPerPage mirrors the <option> values in preferences.tmpl's
// #results-per-page select.
var validResultsPerPage = map[string]bool{
	"10": true, "20": true, "30": true, "50": true, "100": true,
}

// resolveGeneralPrefs reads the general-settings cookies set by
// handleGeneralPreferencesSave (or by app.js) and returns the values to
// pre-select on the preferences page, falling back to sane defaults when a
// cookie is missing or holds an invalid value.
func resolveGeneralPrefs(r *http.Request) GeneralPrefs {
	prefs := defaultGeneralPrefs()
	if isPrivacyOptOut(r) {
		return prefs
	}

	if c, err := r.Cookie("theme"); err == nil {
		switch c.Value {
		case "dark", "light", "auto":
			prefs.Theme = c.Value
		}
	}
	if c, err := r.Cookie("search_pref_font_size"); err == nil && (c.Value == "small" || c.Value == "medium" || c.Value == "large") {
		prefs.FontSize = c.Value
	}
	if c, err := r.Cookie("search_pref_results_density"); err == nil && (c.Value == "compact" || c.Value == "comfortable" || c.Value == "spacious") {
		prefs.ResultsDensity = c.Value
	}
	if c, err := r.Cookie("search_pref_accent_color"); err == nil && prefsync.ValidAccentColor(c.Value) {
		prefs.AccentColor = c.Value
	}
	if c, err := r.Cookie("search_pref_custom_css"); err == nil && prefsync.ValidCustomCSS(c.Value) {
		prefs.CustomCSS = c.Value
	}
	if c, err := r.Cookie("search_pref_units"); err == nil {
		if c.Value == "metric" || c.Value == "imperial" {
			prefs.Units = c.Value
		}
	}
	if c, err := r.Cookie("search_pref_weather_units"); err == nil {
		if c.Value == "auto" || c.Value == "metric" || c.Value == "imperial" {
			prefs.WeatherUnits = c.Value
		}
	}
	if c, err := r.Cookie("search_pref_category"); err == nil && validDefaultCategories[c.Value] {
		prefs.DefaultCategory = c.Value
	}
	if c, err := r.Cookie("search_pref_safe_search"); err == nil {
		switch c.Value {
		case "0", "1", "2":
			prefs.SafeSearch = c.Value
		}
	}
	if c, err := r.Cookie("search_pref_results_per_page"); err == nil && validResultsPerPage[c.Value] {
		prefs.ResultsPerPage = c.Value
	}
	if c, err := r.Cookie("search_pref_new_tab"); err == nil {
		prefs.NewTab = c.Value == "1"
	}
	if c, err := r.Cookie("search_pref_infinite_scroll"); err == nil {
		prefs.InfiniteScroll = c.Value == "1"
	}
	if c, err := r.Cookie("search_pref_keyboard_shortcuts"); err == nil {
		prefs.KeyboardShortcuts = c.Value == "1"
	}
	if c, err := r.Cookie("search_pref_save_history"); err == nil {
		prefs.SaveHistory = c.Value == "1"
	}
	if c, err := r.Cookie("search_pref_video_previews"); err == nil {
		switch c.Value {
		case "0":
			prefs.VideoPreviews = false
		case "1":
			prefs.VideoPreviews = true
		}
	}

	return prefs
}

func defaultGeneralPrefs() GeneralPrefs {
	return GeneralPrefs{
		Theme:             "dark",
		FontSize:          "medium",
		ResultsDensity:    "comfortable",
		DefaultCategory:   "general",
		SafeSearch:        "1",
		Units:             "imperial",
		WeatherUnits:      "auto",
		ResultsPerPage:    "100",
		NewTab:            true,
		InfiniteScroll:    true,
		KeyboardShortcuts: true,
		SaveHistory:       true,
		VideoPreviews:     true,
	}
}

// handleGeneralPreferencesSave handles preferences form POSTs for theme,
// units, default category, safe search, results per page, UI toggles, bounded
// custom CSS, and the homepage widget selection - the
// widget checkboxes use the HTML form="general-settings" attribute so they
// submit here too instead of needing a second form/button/route (see AI.md
// PART 16 "Reuse Before Creating" - one Save action, not two). It validates
// submitted values, persists them as server-side cookies (so the page
// pre-selects correctly on next load without JavaScript), and redirects back
// to /server/preferences. See AI.md PART 16 "No JavaScript-Disabled Broken
// State" - this is the no-JS fallback path; app.js's savePreferences()
// intercepts the same form submit for a faster, no-reload UX when JavaScript
// is available.
func (s *Server) handleGeneralPreferencesSave(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	values := r.Form
	if values.Get("action") == "reset" || values.Get("reset_preferences") == "true" {
		s.clearPreferenceCookies(w, r)
		http.SetCookie(w, &http.Cookie{Name: "cookie_consent", Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r)})
		http.SetCookie(w, &http.Cookie{Name: "ccpa_opt_out", Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r)})
		http.SetCookie(w, &http.Cookie{Name: "search_build", Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r)})
		http.SetCookie(w, &http.Cookie{Name: "dismissed_announcements", Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r)})
		http.SetCookie(w, &http.Cookie{Name: "contact_captcha_required", Value: "", Path: "/server/contact", MaxAge: -1, Expires: time.Unix(1, 0), HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Location", "/server/preferences")
		w.Header().Set("Clear-Site-Data", `"storage"`)
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	consentForm := values.Get("consent_form") == "1"
	canSetPreferences := CanSetPreferenceCookie(r)
	if consentForm {
		prefEnabled := values.Get("consent_preferences") == "on" || values.Get("consent_preferences") == "true"
		analyticsEnabled := values.Get("consent_analytics") == "on" || values.Get("consent_analytics") == "true"
		if isPrivacyOptOut(r) {
			prefEnabled = false
			analyticsEnabled = false
		}
		cookieVal := url.PathEscape(fmt.Sprintf(`{"essential":true,"preferences":%t,"analytics":%t,"timestamp":%d}`, prefEnabled, analyticsEnabled, time.Now().Unix()))
		http.SetCookie(w, &http.Cookie{Name: "cookie_consent", Value: cookieVal, Path: "/", MaxAge: 365 * 24 * 60 * 60, SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r)})
		canSetPreferences = prefEnabled
		if values.Get("ccpa_opt_out") == "on" || values.Get("ccpa_opt_out") == "true" {
			http.SetCookie(w, &http.Cookie{Name: "ccpa_opt_out", Value: "true", Path: "/", MaxAge: 365 * 24 * 60 * 60, SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r)})
		} else {
			http.SetCookie(w, &http.Cookie{Name: "ccpa_opt_out", Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r)})
		}
		if !prefEnabled {
			s.clearPreferenceCookies(w, r)
		}
	}
	if values.Has("theme") && canSetPreferences {
		SetTheme(w, r, values.Get("theme"))
	}
	if canSetPreferences {
		if values.Has("search_pref_custom_css") && values.Get("search_pref_custom_css") == "" {
			http.SetCookie(w, &http.Cookie{
				Name: "search_pref_custom_css", Value: "", Path: "/", MaxAge: -1,
				Expires: time.Unix(1, 0), SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r),
			})
			values.Del("search_pref_custom_css")
		} else if values.Has("search_pref_custom_css") && !prefsync.ValidCustomCSS(values.Get("search_pref_custom_css")) {
			values.Del("search_pref_custom_css")
		}
		if values.Has("lang") && values.Get("lang") == "" {
			http.SetCookie(w, &http.Cookie{Name: "lang", Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r)})
			values.Del("lang")
		}
		weatherUnits := values.Get("search_pref_weather_units")
		if weatherUnits != "auto" && weatherUnits != "metric" && weatherUnits != "imperial" {
			weatherUnits = "auto"
		}
		http.SetCookie(w, &http.Cookie{
			Name: "search_pref_weather_units", Value: weatherUnits, Path: "/",
			MaxAge: generalPrefCookieMaxAge, SameSite: http.SameSiteLaxMode,
		})
		for _, key := range []string{"new_tab", "infinite_scroll", "keyboard_shortcuts", "save_history"} {
			name := "search_pref_" + key
			if values.Has(name + "_present") {
				if values.Get(name) == "1" {
					values.Set(name, "1")
				} else {
					values.Set(name, "0")
				}
				values.Del(name + "_present")
			}
		}
		if values.Has("search_pref_video_previews_present") {
			videoPreviews := "0"
			if values.Get("search_pref_video_previews") == "1" {
				videoPreviews = "1"
			}
			secure := strings.HasPrefix(strings.ToLower(httputil.BuildURL(r, "/")), "https://")
			http.SetCookie(w, &http.Cookie{
				Name: "search_pref_video_previews", Value: videoPreviews, Path: "/",
				MaxAge: generalPrefCookieMaxAge, SameSite: http.SameSiteLaxMode, Secure: secure,
			})
			values.Del("search_pref_video_previews")
			values.Del("search_pref_video_previews_present")
		}
		if values.Has("search_pref_engines_present") {
			values.Set(enginePreferenceCookie, encodeEnginePreferenceMask(s.registry, values["search_pref_engine"]))
			values.Del("search_pref_engine")
			values.Del("search_pref_engines_present")
		}
		clone := r.Clone(r.Context())
		urlCopy := *r.URL
		urlCopy.RawQuery = values.Encode()
		clone.URL = &urlCopy
		mgr := s.getI18nManager()
		result := prefsync.Import(clone, "search", mgr.DetectLanguage(r), mgr.SupportedLanguageCodes())
		prefsync.Apply(w, r, "search", result)

		// Widget checkboxes use form="general-settings" so they submit in this
		// same request instead of needing their own form/button/route.
		setWidgetCookie(w, r.Form["widget"])
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", preferenceRedirect(r))
	w.WriteHeader(http.StatusSeeOther)
}

// setWidgetCookie validates submitted widget types and persists their order as
// the preference cookie shared by homepage and preferences-page forms.
func setWidgetCookie(w http.ResponseWriter, submitted []string) {
	var valid []string
	seen := make(map[string]bool)
	for _, wt := range submitted {
		wt = strings.TrimSpace(wt)
		if wt != "" && knownWidgetTypes[wt] && !seen[wt] {
			valid = append(valid, wt)
			seen[wt] = true
		}
	}

	// Build cookie value. An explicit empty selection is stored as the
	// "none" sentinel so parseWidgetCookie can distinguish "user disabled
	// all widgets" from "cookie never set, use defaults" (both would
	// otherwise decode as an empty string).
	cookieVal := strings.Join(valid, ",")
	if cookieVal == "" {
		cookieVal = widgetCookieDisabledValue
	}

	http.SetCookie(w, &http.Cookie{
		Name:     widgetCookieName,
		Value:    cookieVal,
		Path:     "/",
		MaxAge:   widgetCookieMaxAge,
		SameSite: http.SameSiteLaxMode,
		HttpOnly: false,
	})
}

func moveWidgetOrder(widgets []string, widget, direction string) ([]string, bool) {
	if direction != "up" && direction != "down" {
		return nil, false
	}
	ordered := append([]string{}, widgets...)
	for index, candidate := range ordered {
		if candidate != widget {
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

// handleWidgetOrderSave serves native directional forms and the optional
// homepage reorder enhancement through the same preference cookie.
func (s *Server) handleWidgetOrderSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.RequestString(r, "errors.bad_request"), http.StatusBadRequest)
		return
	}

	if CanSetPreferenceCookie(r) {
		if direction := r.Form.Get("direction"); direction != "" {
			if ordered, ok := moveWidgetOrder(s.homepageWidgetOrder(r), r.Form.Get("widget"), direction); ok {
				setWidgetCookie(w, ordered)
			}
		} else if len(r.Form["widget"]) > 1 {
			setWidgetCookie(w, r.Form["widget"])
		}
	}
	http.Redirect(w, r, httputil.BuildURL(r, "/"), http.StatusSeeOther)
}

// getBaseURL returns the base URL for the server.
// Honors reverse-proxy headers only from trusted proxies (per AI.md PART 12).
func (s *Server) getBaseURL(r *http.Request) string {
	if s.config != nil {
		r = httputil.WithServerBaseURLContext(r, effectiveBaseURL(s.config.Server.BaseURL))
	}
	return httputil.BuildURL(r, "")
}

func effectiveBaseURL(configured string) string {
	if override, ok := config.GetBaseURLOverride(); ok {
		return override
	}
	return configured
}

// lookupProxyHostIP resolves a hostname for the SSRF guard. It is a variable so
// tests can drive the DNS-failure branch deterministically instead of depending
// on whether the surrounding resolver honors RFC 2606 reserved names.
var lookupProxyHostIP = net.LookupIP

// validateNotPrivateProxy rejects hostnames that resolve to private, loopback,
// or link-local addresses, preventing SSRF attacks via the bang proxy endpoint.
func validateNotPrivateProxy(hostname string) error {
	lower := strings.ToLower(hostname)
	if lower == "localhost" || lower == "127.0.0.1" || lower == "::1" {
		return fmt.Errorf("localhost not allowed")
	}
	if strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") || strings.HasSuffix(lower, ".localhost") {
		return fmt.Errorf("internal hostname not allowed")
	}
	ips, err := lookupProxyHostIP(hostname)
	if err != nil {
		return fmt.Errorf("DNS lookup failed: %w", err)
	}
	for _, ip := range ips {
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("private/local IP not allowed")
		}
	}
	return nil
}
