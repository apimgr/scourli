package server

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/search/src/common/httputil"
	"github.com/apimgr/search/src/common/output"
	"github.com/apimgr/search/src/common/prefsync"
)

func (s *Server) handlePreferencesImport(w http.ResponseWriter, r *http.Request) {
	mgr := s.getI18nManager()
	result := prefsync.Import(r, "search", mgr.DefaultLanguage(), mgr.SupportedLanguageCodes())
	if CanSetPreferenceCookie(r) && r.Method != http.MethodHead && !isHEADOnlyRequest(r) {
		prefsync.Apply(w, r, "search", result)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", preferenceRedirect(r))
	w.WriteHeader(http.StatusSeeOther)
}

func (s *Server) handlePreferencesSync(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, preferenceRedirect(r), http.StatusSeeOther)
			return
		}
		clone := r.Clone(r.Context())
		urlCopy := *r.URL
		urlCopy.RawQuery = r.Form.Encode()
		clone.URL = &urlCopy
		mgr := s.getI18nManager()
		result := prefsync.Import(clone, "search", mgr.DetectLanguage(r), mgr.SupportedLanguageCodes())
		if CanSetPreferenceCookie(r) {
			prefsync.Apply(w, r, "search", result)
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Location", preferenceRedirect(r))
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	if r.URL.Path != "/server/preferences/sync" {
		http.NotFound(w, r)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "text/plain") {
		mgr := s.getI18nManager()
		_, fullURL, code := prefsync.Export(r, "search", mgr.DetectLanguage(r), mgr.SupportedLanguageCodes())
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		response := "Code: " + code + "\n"
		if fullURL != "" {
			response = "URL: " + fullURL + "\n" + response
		}
		_, _ = w.Write([]byte(response))
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		mgr := s.getI18nManager()
		state, fullURL, code := prefsync.Export(r, "search", mgr.DetectLanguage(r), mgr.SupportedLanguageCodes())
		w.Header().Set("Cache-Control", "no-store")
		preferenceValues := make(map[string]any, len(state.Prefs))
		for key, value := range state.Prefs {
			preferenceValues[key] = value
		}
		prefs := output.AllowFields(preferenceValues,
			"category", "safe_search", "results_per_page", "units", "weather_units", "new_tab",
			"infinite_scroll", "keyboard_shortcuts", "save_history", "font_size", "results_density")
		data := output.AllowFields(map[string]any{"theme": state.Theme, "lang": state.Lang, "prefs": prefs, "url": fullURL, "code": code}, "theme", "lang", "prefs", "url", "code")
		respondJSON(w, http.StatusOK, output.AllowFields(map[string]any{"ok": true, "data": data}, "ok", "data"))
		return
	}
	mgr := s.getI18nManager()
	_, fullURL, code := prefsync.Export(r, "search", mgr.DetectLanguage(r), mgr.SupportedLanguageCodes())
	w.Header().Set("Cache-Control", "no-store")
	s.renderPreferencesSync(w, r, map[string]interface{}{"syncURL": fullURL, "syncCode": code})
}

func preferenceRedirect(r *http.Request) string {
	target := r.URL.Query().Get("redirect")
	if target == "" {
		target = r.FormValue("redirect")
	}
	if validPreferenceRedirect(target) && !preferenceRedirectLoop(target) {
		return target
	}
	if referer := r.Referer(); referer != "" {
		candidate, err := url.Parse(referer)
		current, currentErr := url.Parse(httputil.BuildURL(r, "/"))
		if err == nil && currentErr == nil && candidate.IsAbs() && samePreferenceOrigin(candidate, current) {
			target := candidate.RequestURI()
			if validPreferenceRedirect(target) && !preferenceRedirectLoop(target) {
				return target
			}
		}
	}
	if r.URL.Path == "/server/preferences/sync" {
		return "/server/preferences/sync"
	}
	return "/"
}

func validPreferenceRedirect(target string) bool {
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.HasPrefix(target, "/\\") || strings.ContainsAny(target, "\\\r\n") {
		return false
	}
	parsed, err := url.Parse(target)
	return err == nil && parsed.Scheme == "" && parsed.Host == "" && parsed.User == nil
}

func preferenceRedirectLoop(target string) bool {
	path := strings.SplitN(target, "?", 2)[0]
	return strings.HasPrefix(path, "/server/preferences/sync/import") || path == "/server/preferences" || path == "/server/preferences/sync"
}

func samePreferenceOrigin(a, b *url.URL) bool {
	return a != nil && b != nil && strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}
