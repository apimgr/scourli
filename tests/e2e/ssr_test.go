//go:build e2e

// Tier 1 — server-side rendering. No browser, no JavaScript: a plain
// net/http client asserts that the initial HTML response already contains the
// real page. Per AI.md PART 28 ("SSR Correctness (Tier 1)"), a 200 with an
// empty shell that client-side code fills in later is a failure, not a pass —
// so every test here asserts on domain content and document structure rather
// than on status alone.
package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// TestMain owns the lifetime of the dedicated child-process test server.
func TestMain(m *testing.M) {
	if os.Getenv("SCOURLI_E2E_SERVER_CHILD") == "1" {
		code := m.Run()
		shutdownTestSite()
		os.Exit(code)
	}
	code := m.Run()
	shutdownTestSite()
	os.Exit(code)
}

// publicPages are the server-rendered resource and policy pages. Each must
// return complete HTML in the initial response.
var publicPages = []struct {
	path     string
	contains string
}{
	{"/server/about", `class="container container-md"`},
	{"/server/privacy", `class="container container-md"`},
	{"/server/contact", `class="container container-md"`},
	{"/server/dpo", `class="container container-sm"`},
	{"/server/help", `class="container container-lg"`},
	{"/server/help/mcp", `class="container container-md"`},
	{"/server/terms", `class="container container-md"`},
	{"/server/security", `class="container container-md"`},
	{"/server/security/policy", `class="container container-md"`},
	{"/server/security/thanks", `class="container container-md"`},
	{"/server/preferences", `class="container container-sm"`},
	{"/server/preferences/tools", `class="container container-md"`},
	{"/server/preferences/sync", `class="container container-sm"`},
	{"/server/preferences/tokens", `class="container container-lg"`},
	{"/server/healthz", `class="container container-lg"`},
	{"/server/docs/swagger", `class="container container-lg"`},
	{"/server/docs/graphql", `class="container container-lg"`},
}

func TestSSRRetiredServerRoutesReturnNotFound(t *testing.T) {
	s := newSession(t)
	for _, path := range []string{
		"/server/preferences/export",
		"/server/preferences/import",
	} {
		resp, _ := s.get(path)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want %d", path, resp.StatusCode, http.StatusNotFound)
		}
	}
}

// TestSSRInteractivePagesCarryTheirForms asserts the two pages whose whole
// purpose is collecting input ship a native form, not a JS-driven widget. A
// contact or preferences page that renders without a <form> is a Tier 2
// failure waiting to happen.
func TestSSRInteractivePagesCarryTheirForms(t *testing.T) {
	s := newSession(t)

	for _, tc := range []struct{ path, formAction string }{
		{"/server/contact?type=privacy", `action="/server/contact"`},
		{"/server/preferences", `action="/server/preferences"`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			resp, body := s.get(tc.path)
			requireStatus(t, resp, http.StatusOK)
			requireContains(t, body, "<form", tc.path)
			requireContains(t, body, tc.formAction, tc.path)
			if strings.HasPrefix(tc.path, "/server/contact") {
				requireContains(t, body, `name="captcha_id"`, tc.path)
				requireContains(t, body, `name="captcha_answer"`, tc.path)
			}
			// The double-submit CSRF token must be in the rendered markup;
			// without it the no-JS POST cannot be made at all.
			requireContains(t, body, `name="csrf_token"`, tc.path)
		})
	}
}

// TestSSRServerRootRedirectsToAbout covers the "/server → /server/about"
// redirect. A 200 at /server would mean the alias outranks the canonical page.
func TestSSRServerRootRedirectsToAbout(t *testing.T) {
	s := newSession(t).withoutRedirects()

	requireRedirect(t, mustGet(s, "/server"), http.StatusMovedPermanently, "/server/about")
}

// mustGet performs a GET and returns the response, discarding the body.
func mustGet(s *session, path string) *http.Response {
	s.t.Helper()
	resp, _ := s.get(path)
	return resp
}

// TestSSRPublicPagesRender walks every public HTML page and asserts the full
// document scaffold plus page-specific content is present before any script
// runs.
func TestSSRPublicPagesRender(t *testing.T) {
	s := newSession(t)

	for _, tc := range publicPages {
		t.Run(tc.path, func(t *testing.T) {
			resp, body := s.get(tc.path)
			wantStatus := http.StatusOK
			requireStatus(t, resp, wantStatus)
			requireHTMLShell(t, body, tc.path)
			requireContains(t, body, `<meta charset="UTF-8">`, tc.path)
			requireContains(t, body, `name="viewport"`, tc.path)
			requireContains(t, body, `rel="manifest" href="/manifest.json"`, tc.path)
			requireContains(t, body, `apple-touch-startup-image`, tc.path)
			requireContains(t, body, tc.contains, tc.path)
			if count := strings.Count(body, `<h1 class="page-title`); count != 1 {
				t.Errorf("page %s has %d page-title headings, want exactly one", tc.path, count)
			}
			if strings.Contains(body, ` style=`) || strings.Contains(body, `<style`) {
				t.Errorf("page %s contains inline CSS", tc.path)
			}
			if strings.Contains(body, "<script>") {
				t.Errorf("page %s contains an inline executable script", tc.path)
			}
			if strings.Contains(body, ` onclick=`) || strings.Contains(body, ` onsubmit=`) {
				t.Errorf("page %s contains an inline event handler", tc.path)
			}
		})
	}
}

func TestSSRVisualPreferencesApplyToPageAndSettings(t *testing.T) {
	s := newSession(t)
	addPreferences := func(request *http.Request) {
		request.AddCookie(&http.Cookie{Name: "search_pref_font_size", Value: "large"})
		request.AddCookie(&http.Cookie{Name: "search_pref_results_density", Value: "compact"})
		request.AddCookie(&http.Cookie{Name: "search_pref_accent_color", Value: "#123abc"})
	}
	resp, home := s.get("/", addPreferences)
	requireStatus(t, resp, http.StatusOK)
	for _, marker := range []string{`font-size-large`, `results-density-compact`, `/static/css/runtime.css`} {
		requireContains(t, home, marker, "SSR visual preferences")
	}
	if strings.Contains(home, `style="--color-accent:`) {
		t.Fatal("SSR visual preferences: accent colors must come from the external stylesheet")
	}
	resp, settings := s.get("/server/preferences", addPreferences)
	requireStatus(t, resp, http.StatusOK)
	for _, marker := range []string{`value="large" selected`, `value="compact" selected`, `id="accent-color" name="search_pref_accent_color" value="#123abc"`} {
		requireContains(t, settings, marker, "SSR visual preferences settings")
	}
}

func TestSSRKeyboardShortcutGuideMatchesSupportedActions(t *testing.T) {
	s := newSession(t)
	resp, body := s.get("/server/help")
	requireStatus(t, resp, http.StatusOK)
	for _, marker := range []string{`id="keyboard-shortcuts"`, `<kbd>/</kbd>`, `<kbd>s</kbd>`, "Settings", `<kbd>Escape</kbd>`, `<kbd>?</kbd>`} {
		requireContains(t, body, marker, "keyboard shortcut guide")
	}
}

func TestSSRBangSearchRedirectsToSelectedEngine(t *testing.T) {
	s := newSession(t).withoutRedirects()
	resp, _ := s.get("/search?q=%21ddg+cats")
	requireStatus(t, resp, http.StatusFound)
	location := resp.Header.Get("Location")
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse bang redirect location %q: %v", location, err)
	}
	if parsed.Host != "duckduckgo.com" || parsed.Path != "/" || parsed.Query().Get("q") != "cats" {
		t.Fatalf("bang redirect location = %q, want DuckDuckGo search for cats", location)
	}
}

// TestSSRHomePageIsFullyRendered guards the single most important Tier 1
// property: the landing page arrives complete. It checks the search form, the
// category selector, the navigation, and the footer — and explicitly rejects
// the empty-shell failure mode named in the spec.
func TestSSRHomePageIsFullyRendered(t *testing.T) {
	s := newSession(t)

	resp, body := s.get("/")
	requireStatus(t, resp, http.StatusOK)
	requireHTMLShell(t, body, "/")

	// The search form is a native GET form to /search, so it works with no
	// script at all. This is the app's primary surface.
	requireContains(t, body, `<form action="/search" method="GET"`, "/")
	requireContains(t, body, `name="q"`, "/")
	requireContains(t, body, `id="searchQuery"`, "/")
	requireContains(t, body, `type="submit"`, "/")
	requireContains(t, body, `name="category"`, "/")

	// Title and meta tags come from template/partial/head.tmpl and must name
	// the configured server title, not be left empty.
	requireContains(t, body, "<title>", "/")
	requireContains(t, body, s.title, "/")
	requireContains(t, body, `name="description"`, "/")
	requireContains(t, body, `property="og:title"`, "/")
	requireContains(t, body, `name="twitter:card"`, "/")

	// Real navigation, not a placeholder.
	requireContains(t, body, `href="/server/about"`, "/")
	requireContains(t, body, `href="/server/preferences"`, "/")

	// The empty-shell failure mode: a JS-only mount point standing in for the
	// page. A complete SSR page has substantial body copy already.
	if len(body) < 2000 {
		t.Errorf("/: response body is only %d bytes, looks like an empty shell rather than a rendered page", len(body))
	}
	requireNotContains(t, body, `<div id="app"></div>`, "/")
}

// TestSSRSearchPageRendersQueryAndCategories covers filters and navigation on
// the server-rendered search page.
func TestSSRSearchPageRendersQueryAndCategories(t *testing.T) {
	s := newSessionOnSite(t, newCoreSearchTestSite(t))

	resp, body := s.get("/search?q=core+search+fixture+filters&lang=de&region=fr&time_range=week")
	requireStatus(t, resp, http.StatusOK)
	requireHTMLShell(t, body, "/search?q=core+search+fixture+filters")

	// The query is echoed into the results container's data attributes alongside
	// the active filters.
	requireContains(t, body, `data-query="core search fixture filters"`, "search page")
	requireContains(t, body, `data-category="general"`, "search page")
	requireContains(t, body, `<meta name="referrer" content="no-referrer">`, "search page query privacy")
	for _, filter := range []string{`data-lang="de"`, `data-region="fr"`, `data-time-range="week"`} {
		requireContains(t, body, filter, "search page filters")
	}
	requireContains(t, body, `id="results-container"`, "search page")

	// Category switching is real anchors, not JS handlers, so it survives with
	// scripting off.
	for _, cat := range []string{"general", "images", "videos", "news", "maps", "files", "music", "science", "it", "social"} {
		requireContains(t, body, `href="/search?`, "search page category links")
		requireContains(t, body, `category=`+cat, "search page category "+cat)
	}

	// The alert-creation flow is reachable from the results page.
	requireContains(t, body, `href="/alerts/new?q=`, "search page")
}

func TestSSRSearchFiltersBlockedDomains(t *testing.T) {
	s := newSessionOnSite(t, newCoreSearchTestSite(t))
	resp, body := s.get("/search?q=core+search+fixture+blocked+domain&engines=duckduckgo")
	requireStatus(t, resp, http.StatusOK)
	requireContains(t, body, "Allowed domain fixture result", "domain-filtered search results")
	requireNotContains(t, body, "Blocked domain fixture result", "domain-filtered search results")
	requireNotContains(t, body, "blocked.example.test", "domain-filtered search results")
}

func TestSSRVideoSearchRendersPeerTubePreviewMetadata(t *testing.T) {
	s := newSessionOnSite(t, newCoreSearchTestSite(t))
	resp, body := s.get("/search?q=fixture+clip&category=videos")
	requireStatus(t, resp, http.StatusOK)
	requireContains(t, body, `class="video-result"`, "video search results")
	requireContains(t, body, `data-video-preview-url="/media/preview/peertube/fixture.mp4"`, "video preview URL")
	requireContains(t, body, `data-video-duration="120"`, "video duration")
	requireContains(t, body, "Fixture PeerTube clip", "video title")
	requireContains(t, body, "Fixture channel", "video channel")
}

func TestSSRAlertCreationPreservesFiltersAndUsesRelativeURLsWithoutOrigin(t *testing.T) {
	s := newSession(t).withoutRedirects()
	path := "/alerts/new?q=ssr+alert+fixture&category=files&language=de&region=ch&safe_search=2"
	resp, form := s.get(path)
	requireStatus(t, resp, http.StatusOK)
	for _, marker := range []string{`value="ssr alert fixture"`, `value="files" selected`, `value="de"`, `value="ch"`, `value="2"`, `name="deliver_rss"`} {
		requireContains(t, form, marker, "alert creation form context")
	}

	token, _ := s.csrfTokenFor(path)
	resp, _ = s.postForm("/alerts", url.Values{
		"csrf_token":      {token},
		"query":           {"ssr alert fixture"},
		"category":        {"files"},
		"language":        {"de"},
		"region":          {"ch"},
		"safe_search":     {"2"},
		"frequency":       {"daily"},
		"email":           {"alerts@example.test"},
		"deliver_rss":     {"1"},
		"deliver_webhook": {"1"},
		"webhook_url":     {"https://203.0.113.10/fixture"},
	})
	requireStatus(t, resp, http.StatusSeeOther)
	location := resp.Header.Get("Location")
	if location != "/alerts/created" {
		t.Fatalf("alert creation redirect = %q, want /alerts/created", location)
	}
	resp, created := s.get(location)
	requireStatus(t, resp, http.StatusOK)
	requireContains(t, created, "Your alert is active.", "created alert page")
	requireContains(t, created, `href="/alerts/manage/`, "relative alert management link")
	requireContains(t, created, `href="/alerts/`, "relative private RSS link")
}

func TestSSRCoreSearchAggregatesResultsWithEngineFailure(t *testing.T) {
	s := newSessionOnSite(t, newCoreSearchTestSite(t))
	resp, body := s.get("/search?q=core+search+fixture+ssr")
	requireStatus(t, resp, http.StatusOK)
	requireHTMLShell(t, body, "/search?q=core+search+fixture+ssr")
	if strings.Count(body, `<article class="result-item">`) != 3 || strings.Count(body, "Shared fixture result") != 1 {
		t.Errorf("SSR did not render three results with the cross-engine duplicate merged; %s", snippet(body, `id="results-container"`))
	}
	for _, result := range []string{"Shared fixture result", "Higher priority fixture result", "Lower priority fixture result", "DuckDuckGo", "Wikipedia"} {
		requireContains(t, body, result, "aggregated search results")
	}
	if strings.Index(body, "Higher priority fixture result") > strings.Index(body, "Lower priority fixture result") {
		t.Error("SSR result order does not reflect the configured source priority")
	}
}

func TestSSRSearchAPIReturnsAggregatedFixtureResults(t *testing.T) {
	s := newSessionOnSite(t, newCoreSearchTestSite(t))
	resp, body := s.get("/api/v1/search?q=core+search+fixture+api&category=general&limit=10")
	requireStatus(t, resp, http.StatusOK)
	var response struct {
		OK   bool `json:"ok"`
		Data struct {
			Query    string `json:"query"`
			Category string `json:"category"`
			Results  []struct {
				Title string `json:"title"`
			} `json:"results"`
			Engines []string `json:"engines_used"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("decode search API response: %v (%s)", err, body)
	}
	if !response.OK || response.Data.Query != "core search fixture api" || response.Data.Category != "general" || len(response.Data.Results) != 3 {
		t.Fatalf("search API response = %#v, want successful general search with three deduplicated results", response)
	}
	titles := make(map[string]bool, len(response.Data.Results))
	for _, result := range response.Data.Results {
		titles[result.Title] = true
	}
	for _, title := range []string{"Shared fixture result", "Higher priority fixture result", "Lower priority fixture result"} {
		if !titles[title] {
			t.Errorf("search API results are missing %q: %#v", title, response.Data.Results)
		}
	}
	if len(response.Data.Engines) != 2 {
		t.Errorf("search API successful engines = %v, want DuckDuckGo and Wikipedia after Google failure", response.Data.Engines)
	}

	resp, body = s.get("/api/v1/categories")
	requireStatus(t, resp, http.StatusOK)
	var categories struct {
		OK   bool `json:"ok"`
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &categories); err != nil {
		t.Fatalf("decode category catalog: %v (%s)", err, body)
	}
	categoryIDs := make(map[string]bool, len(categories.Data))
	for _, category := range categories.Data {
		categoryIDs[category.ID] = true
	}
	for _, id := range []string{"general", "images", "videos", "news", "maps", "files", "music", "science", "it", "social"} {
		if !categoryIDs[id] {
			t.Errorf("category API catalog is missing %q", id)
		}
	}

	resp, body = s.get("/api/v1/engines")
	requireStatus(t, resp, http.StatusOK)
	var engines struct {
		OK   bool `json:"ok"`
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &engines); err != nil {
		t.Fatalf("decode engine catalog: %v (%s)", err, body)
	}
	engineIDs := make(map[string]bool, len(engines.Data))
	for _, engine := range engines.Data {
		engineIDs[engine.ID] = true
	}
	for _, id := range []string{"duckduckgo", "google", "wikipedia"} {
		if !engineIDs[id] {
			t.Errorf("engine API catalog is missing %q", id)
		}
	}

	resp, body = s.get("/api/autodiscover")
	requireStatus(t, resp, http.StatusOK)
	var discovery struct {
		OK   bool `json:"ok"`
		Data struct {
			Name    string `json:"name"`
			Version string `json:"version"`
			API     struct {
				CurrentVersion string `json:"current_version"`
			} `json:"api"`
			URLs          []string            `json:"urls"`
			CLIVersions   map[string]struct{} `json:"cli_versions"`
			CLIMinVersion string              `json:"cli_min_version"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &discovery); err != nil {
		t.Fatalf("decode API autodiscovery: %v (%s)", err, body)
	}
	if !discovery.OK || discovery.Data.Name != "scourli" || discovery.Data.Version == "" || discovery.Data.API.CurrentVersion != "v1" {
		t.Errorf("API autodiscovery = %#v, want project name, running version, and API version v1", discovery)
	}
	for _, origin := range discovery.Data.URLs {
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			t.Errorf("API autodiscovery URL %q is not a public origin", origin)
		}
	}
}

func TestSSRRelatedSearchSuggestions(t *testing.T) {
	s := newSession(t)
	query := "ssr related fixture"
	response, body := s.get("/api/v1/search/related?q=" + url.QueryEscape(query))
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("related-search status = %d, want 200: %s", response.StatusCode, body)
	}
	assertRelatedSuggestions(t, body, query)
}

func TestSSRAutocompleteSuggestions(t *testing.T) {
	s := newSession(t)
	query := "ssr autocomplete"
	response, body := s.get("/autocomplete?q=" + url.QueryEscape(query))
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("autocomplete status = %d, want 200: %s", response.StatusCode, body)
	}
	assertAutocompleteSuggestions(t, body, query)
}

func TestSSRPreferenceSyncExportAndImport(t *testing.T) {
	s := newSession(t)
	grantSessionPreferenceConsent(t, s)
	response, body := s.get("/server/preferences/sync", func(request *http.Request) {
		request.Header.Set("Accept", "application/json")
		for _, cookie := range []*http.Cookie{
			{Name: "theme", Value: "light"},
			{Name: "lang", Value: "de"},
			{Name: "search_pref_category", Value: "images"},
			{Name: "search_pref_font_size", Value: "large"},
			{Name: "search_pref_results_density", Value: "compact"},
			{Name: "search_pref_accent_color", Value: "#123abc"},
		} {
			request.AddCookie(cookie)
		}
	})
	requireStatus(t, response, http.StatusOK)
	var envelope struct {
		Data struct {
			Theme string            `json:"theme"`
			Lang  string            `json:"lang"`
			Prefs map[string]string `json:"prefs"`
			URL   string            `json:"url"`
			Code  string            `json:"code"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatalf("decode preference export: %v", err)
	}
	if envelope.Data.Theme != "light" || envelope.Data.Lang != "de" || envelope.Data.Prefs["category"] != "images" || envelope.Data.Prefs["font_size"] != "large" || envelope.Data.Prefs["results_density"] != "compact" || envelope.Data.Prefs["accent_color"] != "#123abc" {
		t.Fatalf("preference export omitted allowed values: %#v", envelope.Data)
	}
	if envelope.Data.URL != "" || envelope.Data.Code == "" {
		t.Fatalf("preference export with unresolved origin must provide only a short code: %#v", envelope.Data)
	}
	response, _ = s.withoutRedirects().get("/server/preferences/sync/import?code=" + url.QueryEscape(envelope.Data.Code) + "&redirect=%2Fserver%2Fpreferences")
	importedCookies := response.Cookies()
	if len(importedCookies) == 0 {
		t.Fatal("preference import did not set cookies")
	}
	requireRedirect(t, response, http.StatusSeeOther, "/")
	pageResponse, preferences := s.get("/server/preferences")
	requireStatus(t, pageResponse, http.StatusOK)
	requireContains(t, preferences, `value="light" selected`, "imported theme")
	requireContains(t, preferences, `value="de" lang="de" selected`, "imported language")
	requireContains(t, preferences, `value="images" selected`, "imported category")
	requireContains(t, preferences, `value="large" selected`, "imported font size")
	requireContains(t, preferences, `value="compact" selected`, "imported results density")
	requireContains(t, preferences, `value="#123abc"`, "imported accent color")
}

// TestSSRDirectAnswers renders the direct-answer pages. Only pure-computation
// answer types are exercised so the assertions do not depend on outbound DNS,
// WHOIS, or HTTP to third parties.
//
// Terms are lowercase on purpose: PathSecurityMiddleware (PART 5) rejects any
// path segment containing an uppercase character, so "U+0041" is refused with
// a 400 before it reaches the direct handler. That rejection is asserted
// separately in TestSSRDirectAnswerRejectsUppercasePath.
func TestSSRDirectAnswers(t *testing.T) {
	s := newSession(t)

	t.Run("unicode character", func(t *testing.T) {
		resp, body := s.get("/direct/unicode/a")
		requireStatus(t, resp, http.StatusOK)
		requireHTMLShell(t, body, "/direct/unicode/a")
		requireContains(t, body, `<body class="page-direct"`, "direct page")
		requireContains(t, body, `data-type="unicode"`, "direct page")
	})

	t.Run("json pretty print", func(t *testing.T) {
		resp, body := s.get("/direct/json/%7B%22a%22%3A1%7D")
		requireStatus(t, resp, http.StatusOK)
		requireHTMLShell(t, body, "direct json page")
		requireContains(t, body, `data-type="json"`, "direct json page")
	})

	t.Run("QR code generator", func(t *testing.T) {
		resp, body := s.get("/direct/qr/hello%20world")
		requireStatus(t, resp, http.StatusOK)
		requireHTMLShell(t, body, "direct QR page")
		requireContains(t, body, `data-type="qr"`, "direct QR page")
		requireContains(t, body, `download="qr-1024.png"`, "direct QR page")
		requireContains(t, body, `data:image/svg+xml;base64,`, "direct QR page")
	})

	t.Run("missing term is a rendered 400", func(t *testing.T) {
		resp, body := s.get("/direct/unicode")
		requireStatus(t, resp, http.StatusBadRequest)
		requireHTMLShell(t, body, "/direct/unicode")
	})
}

// TestSSRDirectQRLogoUpload verifies the native multipart form, its CSRF
// protection, raster-logo sanitization, and logo embedding in PNG/SVG outputs.
func TestSSRDirectQRLogoUpload(t *testing.T) {
	s := newSession(t)
	_, page := s.get("/direct/qr/logo%20fixture")
	const tokenMarker = `name="csrf_token" value="`
	tokenStart := strings.Index(page, tokenMarker)
	if tokenStart < 0 {
		t.Fatal("QR page did not render its CSRF token")
	}
	tokenStart += len(tokenMarker)
	tokenEnd := strings.IndexByte(page[tokenStart:], '"')
	if tokenEnd < 0 {
		t.Fatal("QR page rendered an incomplete CSRF token")
	}
	token := page[tokenStart : tokenStart+tokenEnd]

	logo := image.NewRGBA(image.Rect(0, 0, 24, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 24; x++ {
			logo.SetRGBA(x, y, color.RGBA{R: 220, G: 30, B: 30, A: 255})
		}
	}
	var logoBytes bytes.Buffer
	if err := png.Encode(&logoBytes, logo); err != nil {
		t.Fatal(err)
	}

	submit := func(csrf string) (*http.Response, string) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for key, value := range map[string]string{"csrf_token": csrf, "size": "XL", "level": "L", "foreground": "#123456", "background": "#ABCDEF"} {
			if err := writer.WriteField(key, value); err != nil {
				t.Fatal(err)
			}
		}
		file, err := writer.CreateFormFile("logo", "logo.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(logoBytes.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, s.baseURL+"/direct/qr/logo%20fixture", &body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Set("User-Agent", browserUserAgent)
		resp, err := s.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		result, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(result)
	}

	resp, body := submit(token)
	requireStatus(t, resp, http.StatusOK)
	for _, marker := range []string{`value="XL" selected`, `value="H" selected`, `width="1024" height="1024"`, `data:image/png;base64,`, `data:image/svg+xml;base64,`} {
		if !strings.Contains(body, marker) {
			t.Errorf("logo QR result missing %q", marker)
		}
	}
	linkStart := strings.Index(body, `href="data:image/svg+xml;base64,`)
	if linkStart < 0 {
		t.Fatal("logo SVG download link is missing")
	}
	encodedStart := linkStart + len(`href="data:image/svg+xml;base64,`)
	encodedEnd := strings.IndexByte(body[encodedStart:], '"')
	vector, err := base64.StdEncoding.DecodeString(body[encodedStart : encodedStart+encodedEnd])
	if err != nil {
		t.Fatalf("decode generated SVG link: %v", err)
	}
	if !strings.Contains(string(vector), `<image `) || !strings.Contains(string(vector), `data:image/png;base64,`) {
		t.Fatal("generated SVG did not embed the sanitized raster logo")
	}

	resp, body = submit("")
	requireStatus(t, resp, http.StatusForbidden)
	requireContains(t, body, `"error":"CSRF_FAILED"`, "QR logo upload CSRF")
}

// TestSSRLocalInstantAnswerFeatures verifies every deterministic instant
// answer is returned with the expected type in the initial HTML response.
func TestSSRLocalInstantAnswerFeatures(t *testing.T) {
	s := newSession(t)
	for _, tc := range localInstantAnswerPages {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := s.get("/search?q=" + url.QueryEscape(tc.query))
			requireStatus(t, resp, http.StatusOK)
			requireContains(t, body, `class="instant-answer-box" data-type="`+tc.typeName+`"`, tc.name)
			if !strings.Contains(body, `class="instant-answer-content"`) {
				t.Errorf("%s SSR output has no answer content", tc.name)
			}
			assertInstantAnswerFixture(t, tc.typeName, body)
		})
	}
}

// TestSSRLocalDirectAnswerFeatures asserts every deterministic direct-answer
// tool renders its feature page and nonempty domain content in the first response.
func TestSSRLocalDirectAnswerFeatures(t *testing.T) {
	s := newSession(t)
	for _, tc := range localDirectAnswerPages {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := s.get(tc.path)
			requireStatus(t, resp, http.StatusOK)
			requireContains(t, body, `<body class="page-direct"`, tc.name)
			requireContains(t, body, `data-type="`+tc.typeName+`"`, tc.name)
			content := strings.SplitN(body, `<section class="section-card direct-content`, 2)
			if len(content) != 2 || len(content[1]) < 100 {
				t.Errorf("%s SSR output has no substantial answer content", tc.name)
			}
			assertDirectAnswerFixture(t, tc.typeName, tc.path, body)
			assertFormatterHighlighting(t, tc.typeName, tc.path, body)
			if tc.typeName == "chmod" {
				for _, marker := range []string{`data-chmod-calculator`, `class="chmod-toggle"`, `action="/direct/chmod"`, `name="owner_read"`, `chmod-submit`, `data-chmod-octal`, `data-chmod-symbolic`, `data-chmod-command`} {
					if !strings.Contains(body, marker) {
						t.Errorf("%s SSR output missing chmod control %q", tc.name, marker)
					}
				}
			}
			if tc.typeName == "man" {
				assertManPageControls(t, body)
			}
			if strings.Contains(tc.name, "Wikipedia") {
				assertFullWikipediaFixture(t, body)
				if strings.Contains(tc.name, "localized") && !strings.Contains(body, `value="de" selected`) {
					t.Error("localized Wikipedia answer did not preserve the selected language")
				}
			}
			for _, forbidden := range []string{"onclick=", "onchange=", "oninput=", "onsubmit="} {
				if strings.Contains(body, forbidden) {
					t.Errorf("%s SSR output contains forbidden inline handler %q", tc.name, forbidden)
				}
			}
		})
	}
}

func TestSSRWikiSearchRedirectPreservesLanguage(t *testing.T) {
	s := newSession(t).withoutRedirects()
	resp, _ := s.get("/search?q=" + url.QueryEscape("wiki:Python") + "&lang=de")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("wiki search redirect status = %d, want %d", resp.StatusCode, http.StatusFound)
	}
	if got, want := resp.Header.Get("Location"), "/direct/wiki/Python?lang=de"; got != want {
		t.Fatalf("wiki search redirect Location = %q, want %q", got, want)
	}
}

func TestSSRArchiveTimelineSelectsIndexedCapture(t *testing.T) {
	s := newSession(t)
	resp, body := s.get("/direct/cache/8.8.8.8?snapshot_index=1")
	requireStatus(t, resp, http.StatusOK)
	requireContains(t, body, "Archived fixture page older capture", "archive timeline index")
	requireContains(t, body, `name="snapshot_id"`, "archive timeline control")
}

// TestSSRMixedCaseDirectAnswerTerm verifies path filtering preserves case-sensitive
// user data while still allowing the lower-case direct-answer route to match.
func TestSSRMixedCaseDirectAnswerTerm(t *testing.T) {
	s := newSession(t)

	resp, body := s.get("/direct/unicode/U%2B0041")
	requireStatus(t, resp, http.StatusOK)
	requireContains(t, body, `<body class="page-direct"`, "mixed-case direct-answer term")
	requireContains(t, body, `data-type="unicode"`, "mixed-case direct-answer term")
	requireContains(t, body, "U+0041", "Unicode code point")
}

// TestSSRNotFoundRendersErrorPage asserts an unknown path returns 404 with a
// complete server-rendered error page, not a bare body.
func TestSSRNotFoundRendersErrorPage(t *testing.T) {
	s := newSession(t)

	resp, body := s.get("/this-page-does-not-exist")
	requireStatus(t, resp, http.StatusNotFound)
	requireHTMLShell(t, body, "404")
	requireContains(t, body, `href="/"`, "404 page")
}

func TestSSRRecoveredPanicUsesLastResortHTMLAndJSON(t *testing.T) {
	site := newPanicTestSite(t)
	response, err := http.Get(site.URL + "/__e2e/panic")
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if response.StatusCode != http.StatusInternalServerError || !strings.Contains(response.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("browser panic response = %d %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	for _, marker := range []string{`<html lang="en">`, `<title>500 Internal Server Error</title>`, `<main><h1>500 Internal Server Error</h1>`, `href="/"`} {
		if !strings.Contains(string(body), marker) {
			t.Errorf("recovered HTML error is missing %q", marker)
		}
	}
	if strings.Contains(string(body), "e2e panic sentinel") || strings.Contains(string(body), "goroutine ") {
		t.Fatal("recovered HTML error leaked panic details or a stack trace")
	}
	request, err := http.NewRequest(http.MethodGet, site.URL+"/__e2e/panic", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "application/json")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusInternalServerError || !strings.Contains(response.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("API panic response = %d %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
}

func TestSSRInternalLinkCrawlHasNoDeadLinksOrServerErrors(t *testing.T) {
	s := newSession(t)
	queue := []string{"/"}
	visited := make(map[string]bool)
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if visited[path] {
			continue
		}
		visited[path] = true
		resp, body := s.get(path)
		healthUnavailable := (path == "/server/healthz" || path == "/server/healthz.txt" || path == "/readyz") && resp.StatusCode == http.StatusServiceUnavailable
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode >= http.StatusInternalServerError && !healthUnavailable {
			t.Errorf("internal link %q returned HTTP %d", path, resp.StatusCode)
		}
		if !strings.Contains(resp.Header.Get("Content-Type"), "text/html") || resp.StatusCode >= 400 {
			continue
		}
		base, baseErr := url.Parse(path)
		if baseErr != nil {
			t.Errorf("parse crawl base %q: %v", path, baseErr)
			continue
		}
		doc, err := html.Parse(strings.NewReader(body))
		if err != nil {
			t.Errorf("parse %q: %v", path, err)
			continue
		}
		var collect func(*html.Node)
		collect = func(node *html.Node) {
			if node.Type == html.ElementNode && node.Data == "a" {
				for _, attr := range node.Attr {
					if attr.Key != "href" || attr.Val == "" {
						continue
					}
					ref, err := url.Parse(attr.Val)
					if err != nil || ref.Scheme != "" || ref.Host != "" || ref.Fragment != "" && ref.Path == "" {
						continue
					}
					resolved := base.ResolveReference(ref)
					resolved.Fragment = ""
					target := resolved.RequestURI()
					if resolved.Path == "" {
						target = "/" + resolved.RawQuery
					}
					if strings.HasPrefix(target, "/") && !visited[target] {
						queue = append(queue, target)
					}
				}
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				collect(child)
			}
		}
		collect(doc)
		if len(visited)+len(queue) > 500 {
			t.Fatal("internal link crawl exceeded 500 unique routes; possible unbounded query-link expansion")
		}
	}
	t.Logf("crawled %d internal routes", len(visited))
}

// TestSSRUnknownWellKnownIs404 checks the RFC 8615 catch-all only answers
// 404 for resources this project does not define, and never invents a page.
func TestSSRUnknownWellKnownIs404(t *testing.T) {
	s := newSession(t)

	resp, _ := s.get("/.well-known/nonexistent-resource")
	requireStatus(t, resp, http.StatusNotFound)
}

// TestSSRPWAAndWellKnownAssets asserts the machine-readable surface is served
// with the right content type and non-empty payload. These are consumed by
// browsers, crawlers, and AI agents, so an empty or wrong-typed response is a
// real defect.
func TestSSRPWAAndWellKnownAssets(t *testing.T) {
	s := newSession(t)
	pngSizes := map[string]image.Point{
		"/static/images/favicon-16.png":       {X: 16, Y: 16},
		"/static/images/favicon-32.png":       {X: 32, Y: 32},
		"/static/images/favicon-48.png":       {X: 48, Y: 48},
		"/static/icons/icon-72.png":           {X: 72, Y: 72},
		"/static/icons/icon-96.png":           {X: 96, Y: 96},
		"/static/icons/icon-128.png":          {X: 128, Y: 128},
		"/static/icons/icon-144.png":          {X: 144, Y: 144},
		"/static/icons/icon-152.png":          {X: 152, Y: 152},
		"/static/icons/icon-180.png":          {X: 180, Y: 180},
		"/static/icons/icon-192.png":          {X: 192, Y: 192},
		"/static/icons/icon-384.png":          {X: 384, Y: 384},
		"/static/icons/icon-512.png":          {X: 512, Y: 512},
		"/static/icons/icon-maskable-192.png": {X: 192, Y: 192},
		"/static/icons/icon-maskable-512.png": {X: 512, Y: 512},
		"/static/splash/iphone-1179x2556.png": {X: 1179, Y: 2556},
		"/static/splash/iphone-1284x2778.png": {X: 1284, Y: 2778},
		"/static/screenshots/desktop.png":     {X: 1280, Y: 720},
		"/static/screenshots/mobile.png":      {X: 750, Y: 1334},
	}

	cases := []struct {
		path        string
		contentType string
		contains    string
	}{
		// The manifest content type is the spec-mandated
		// application/manifest+json, not application/json; a browser refuses
		// to install the PWA when it is wrong.
		{"/manifest.json", "application/manifest+json", `"/static/icons/icon-maskable-512.png"`},
		{"/favicon.ico", "image/x-icon", ""},
		{"/static/splash/iphone-1179x2556.png", "image/png", ""},
		{"/static/splash/iphone-1284x2778.png", "image/png", ""},
		{"/static/screenshots/desktop.png", "image/png", ""},
		{"/static/screenshots/mobile.png", "image/png", ""},
		{"/static/images/favicon-16.png", "image/png", ""},
		{"/static/images/favicon-32.png", "image/png", ""},
		{"/static/images/favicon-48.png", "image/png", ""},
		{"/static/icons/icon-72.png", "image/png", ""},
		{"/static/icons/icon-96.png", "image/png", ""},
		{"/static/icons/icon-128.png", "image/png", ""},
		{"/static/icons/icon-144.png", "image/png", ""},
		{"/static/icons/icon-152.png", "image/png", ""},
		{"/static/icons/icon-180.png", "image/png", ""},
		{"/static/icons/icon-192.png", "image/png", ""},
		{"/static/icons/icon-384.png", "image/png", ""},
		{"/static/icons/icon-512.png", "image/png", ""},
		{"/static/icons/icon-maskable-192.png", "image/png", ""},
		{"/static/icons/icon-maskable-512.png", "image/png", ""},
		{"/static/icons/shortcut-preferences.png", "image/png", ""},
		{"/sw.js", "javascript", ""},
		{"/robots.txt", "text/plain", "User-agent:"},
		{"/sitemap.xml", "xml", "<urlset"},
		{"/llms.txt", "text/plain", ""},
		{"/opensearch.xml", "xml", "<OpenSearchDescription"},
		{"/.well-known/security.txt", "text/plain", "Contact:"},
	}

	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			resp, body := s.get(tc.path)
			requireStatus(t, resp, http.StatusOK)
			if tc.contentType != "" {
				got := resp.Header.Get("Content-Type")
				if !strings.Contains(got, tc.contentType) {
					t.Errorf("GET %s Content-Type = %q, want it to contain %q", tc.path, got, tc.contentType)
				}
			}
			if tc.contains != "" {
				requireContains(t, body, tc.contains, tc.path)
			}
			if expected, ok := pngSizes[tc.path]; ok {
				config, err := png.DecodeConfig(bytes.NewReader([]byte(body)))
				if err != nil {
					t.Fatalf("GET %s is not a decodable PNG: %v", tc.path, err)
				}
				if config.Width != expected.X || config.Height != expected.Y {
					t.Errorf("GET %s image size = %dx%d, want %dx%d", tc.path, config.Width, config.Height, expected.X, expected.Y)
				}
			}
			if len(body) == 0 {
				t.Errorf("GET %s returned an empty body", tc.path)
			}
		})
	}
}

// TestSSRPGPKeyIsAbsentWithoutAKeypair covers the documented precondition on
// /.well-known/pgp-key.asc (src/server/wellknown.go): the route answers 404
// until a keypair has actually been generated, even though publishing is
// enabled by default. Serving a placeholder or an empty body here would be
// worse than a 404 — a client would pin a key that does not exist.
func TestSSRPGPKeyIsAbsentWithoutAKeypair(t *testing.T) {
	s := newSession(t)

	resp, body := s.get("/.well-known/pgp-key.asc")
	requireStatus(t, resp, http.StatusNotFound)
	if strings.Contains(body, "BEGIN PGP PUBLIC KEY BLOCK") {
		t.Error("/.well-known/pgp-key.asc served a key block with no keypair configured")
	}
}

// TestSSRChangePasswordIsNotFound confirms the project advertises no accounts:
// RFC 8615 expects a 404 there, and a 200 would falsely imply a login flow.
func TestSSRChangePasswordIsNotFound(t *testing.T) {
	s := newSession(t)

	resp, _ := s.get("/.well-known/change-password")
	requireStatus(t, resp, http.StatusNotFound)
}

// TestSSRHealthEndpoints covers the PART 13 health surface in both its
// content-negotiated HTML form and its plain-text form.
func TestSSRHealthEndpoints(t *testing.T) {
	s := newSession(t)

	t.Run("browser gets HTML", func(t *testing.T) {
		resp, body := s.get("/server/healthz")
		requireStatus(t, resp, http.StatusOK)
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Errorf("/server/healthz Content-Type = %q, want text/html for a browser", ct)
		}
		requireHTMLShell(t, body, "/server/healthz")
	})

	t.Run("text form is available", func(t *testing.T) {
		resp, body := s.get("/server/healthz.txt")
		requireStatus(t, resp, http.StatusOK)
		if len(body) == 0 {
			t.Error("/server/healthz.txt returned an empty body")
		}
	})

	t.Run("liveness and readiness answer", func(t *testing.T) {
		for _, path := range []string{"/livez", "/readyz"} {
			resp, _ := s.get(path)
			wantStatus := http.StatusOK
			requireStatus(t, resp, wantStatus)
		}
	})
}

// TestSSRThemeRendersDarkByDefault asserts the PART 16 theme contract: the
// server renders the theme class onto <html> and dark is the default, so no
// flash of the wrong theme occurs before CSS loads.
func TestSSRThemeRendersDarkByDefault(t *testing.T) {
	s := newSession(t)

	resp, body := s.get("/")
	requireStatus(t, resp, http.StatusOK)
	requireContains(t, body, `class="theme-dark `, "default theme")
	requireContains(t, body, `data-theme-mode="dark"`, "default theme")
}

func TestSSRLanguageQueryChangesRenderedStrings(t *testing.T) {
	s := newSession(t)

	resp, body := s.get("/?lang=de")
	requireStatus(t, resp, http.StatusOK)
	requireContains(t, body, `<html lang="de"`, "German document language")
	requireContains(t, body, `aria-label="Suchen"`, "German search label")
}

// TestSSRThemePersistsAcrossRequest exercises the no-JS theme toggle: the
// shared /server/preferences POST stores the theme in a cookie and redirects
// back, and the next render reflects it. This is the fallback path for
// browsers with scripting disabled, so it must work with a plain POST and
// the redirect must be a 303 so the browser replays as GET.
func TestSSRThemePersistsAcrossRequest(t *testing.T) {
	s := newSession(t).withoutRedirects()
	grantSessionPreferenceConsent(t, s)

	token, _ := s.csrfTokenFor("/")

	requireRedirect(t, mustPost(s, "/server/preferences", url.Values{
		"csrf_token": {token},
		"theme":      {"light"},
		"redirect":   {"/"},
	}), http.StatusSeeOther, "/")

	// The session jar must now hold the theme cookie, and the next render
	// must come back light.
	_, body := s.get("/")
	requireContains(t, body, `class="theme-light `, "theme after POST /server/preferences")
}

// mustPost performs a form POST and returns the response, discarding the body.
func mustPost(s *session, path string, form url.Values) *http.Response {
	s.t.Helper()
	resp, _ := s.postForm(path, form)
	return resp
}

// TestSSRThemeRedirectRejectsExternalTarget asserts the open-redirect guard:
// the shared preferences handler only honours a safe single-slash relative
// redirect, so an attacker-supplied URL cannot bounce a visitor off-site.
func TestSSRThemeRedirectRejectsExternalTarget(t *testing.T) {
	s := newSession(t).withoutRedirects()

	token, _ := s.csrfTokenFor("/")

	for _, target := range []string{"https://evil.example/", "//evil.example/"} {
		requireRedirect(t, mustPost(s, "/server/preferences", url.Values{
			"csrf_token": {token},
			"theme":      {"dark"},
			"redirect":   {target},
		}), http.StatusSeeOther, "/")
	}
}

// TestSSRAPIDocsPagesRender covers the PART 14 documentation pages and their
// shared server-rendered shell.
func TestSSRAPIDocsPagesRender(t *testing.T) {
	s := newSession(t)

	t.Run("swagger ui", func(t *testing.T) {
		resp, body := s.get("/server/docs/swagger")
		requireStatus(t, resp, http.StatusOK)
		requireHTMLShell(t, body, "/server/docs/swagger")
		requireContains(t, body, `class="page-title"`, "/server/docs/swagger")
		requireContains(t, body, "swagger-ui", "/server/docs/swagger")
		requireContains(t, body, "/api/v1/server/swagger", "/server/docs/swagger")
	})

	t.Run("graphiql", func(t *testing.T) {
		resp, body := s.get("/server/docs/graphql")
		requireStatus(t, resp, http.StatusOK)
		requireHTMLShell(t, body, "/server/docs/graphql")
		requireContains(t, body, "/api/graphql", "/server/docs/graphql")
	})
}

func TestSSRMCPCallsKeepOwnerCredentialsNonPrivileged(t *testing.T) {
	s := newSession(t)
	requestJSON := func(method, path, body, token string) ([]byte, int) {
		t.Helper()
		req, err := http.NewRequest(method, s.baseURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("create %s request: %v", path, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			t.Fatalf("request %s: %v", path, err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s response: %v", path, err)
		}
		return data, resp.StatusCode
	}

	created, status := requestJSON(http.MethodPost, "/api/v1/alerts", `{"query":"MCP credential fixture","category":"general","language":"en","frequency":"daily","email":"mcp@example.test","deliver_rss":"true"}`, "")
	if status != http.StatusCreated {
		t.Fatalf("create fixture alert: status=%d", status)
	}
	var createdResponse struct {
		Data struct {
			OwnerToken  string `json:"owner_token"`
			ManageToken string `json:"manage_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(created, &createdResponse); err != nil || createdResponse.Data.OwnerToken == "" || createdResponse.Data.ManageToken == "" {
		t.Fatalf("create fixture alert did not issue owner and manage tokens: err=%v", err)
	}
	t.Cleanup(func() {
		_, status := requestJSON(http.MethodDelete, "/api/v1/alerts/"+url.PathEscape(createdResponse.Data.ManageToken), "", "")
		if status != http.StatusOK && status != http.StatusNoContent {
			t.Errorf("delete MCP fixture alert: status=%d", status)
		}
	})

	linkedBody, status := requestJSON(http.MethodPost, "/api/v1/server/preferences/tokens", `{"name":"mcp-linked","expires":"7d"}`, createdResponse.Data.OwnerToken)
	if status != http.StatusCreated {
		t.Fatalf("create linked token: status=%d", status)
	}
	var linkedResponse struct {
		Data struct {
			ID    string `json:"id"`
			Token string `json:"linked_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(linkedBody, &linkedResponse); err != nil || linkedResponse.Data.ID == "" || linkedResponse.Data.Token == "" {
		t.Fatalf("create linked token response is invalid: err=%v", err)
	}
	t.Cleanup(func() {
		_, status := requestJSON(http.MethodDelete, "/api/v1/server/preferences/tokens/"+linkedResponse.Data.ID, "", createdResponse.Data.OwnerToken)
		if status != http.StatusOK && status != http.StatusNoContent {
			t.Errorf("revoke MCP fixture linked token: status=%d", status)
		}
	})

	callMCP := func(tool, token string) struct {
		Result struct {
			IsError           bool                   `json:"isError"`
			StructuredContent map[string]interface{} `json:"structuredContent"`
		} `json:"result"`
	} {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
		request, err := http.NewRequest(http.MethodPost, s.baseURL+"/api/v1/server/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatalf("create MCP request: %v", err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json")
		request.Header.Set("MCP-Protocol-Version", "2026-07-28")
		request.Header.Set("Mcp-Method", "tools/call")
		request.Header.Set("Mcp-Name", tool)
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := s.client.Do(request)
		if err != nil {
			t.Fatalf("request MCP tool %s: %v", tool, err)
		}
		responseBody, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatalf("read MCP response: %v", err)
		}
		status := response.StatusCode
		if status != http.StatusOK {
			t.Fatalf("MCP call %s: status=%d body=%s", tool, status, responseBody)
		}
		var payload struct {
			Result struct {
				IsError           bool                   `json:"isError"`
				StructuredContent map[string]interface{} `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(responseBody, &payload); err != nil {
			t.Fatalf("decode MCP call %s: %v body=%s", tool, err, responseBody)
		}
		return payload
	}

	for _, credential := range []struct {
		name  string
		token string
	}{
		{name: "primary owner", token: createdResponse.Data.OwnerToken},
		{name: "linked owner", token: linkedResponse.Data.Token},
		{name: "no token"},
	} {
		t.Run(credential.name, func(t *testing.T) {
			if credential.token == "" {
				previousTimeout := s.client.Timeout
				s.client.Timeout = 3 * time.Second
				defer func() { s.client.Timeout = previousTimeout }()
				request := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
				for _, path := range []string{"/api/v1/server/mcp", "/api/mcp", "/mcp"} {
					_, status := requestJSON(http.MethodPost, path, request, "")
					if status != http.StatusUnauthorized {
						t.Errorf("MCP call to %s without a token status=%d, want %d", path, status, http.StatusUnauthorized)
					}
				}
				return
			}
			public := callMCP("getAboutPage", credential.token)
			if public.Result.IsError || public.Result.StructuredContent["ok"] != true {
				t.Fatalf("public MCP call failed: %#v", public.Result)
			}
			privileged := callMCP("getApiV1Alerts", credential.token)
			if !privileged.Result.IsError {
				t.Fatalf("operator-only MCP tool was callable with %s credentials: %#v", credential.name, privileged.Result)
			}
		})
	}

	operator := callMCP("getApiV1Alerts", e2eOperatorToken)
	if operator.Result.IsError || operator.Result.StructuredContent["ok"] != true {
		t.Fatalf("operator token could not call the protected MCP tool: %#v", operator.Result)
	}
}

// TestSSRConsentFormSetsCookie exercises POST /server/consent, which is a
// POST-only endpoint (src/server/pages.go). The banner forms in
// template/partial/cookie_consent.tmpl post here with zero JavaScript, so the
// whole flow is: read the CSRF token out of the rendered page, post choice,
// receive a 303 back, and carry the cookie on the next request. An accept
// followed by a decline must be observable on the server, not just in the
// client's storage.
func TestSSRConsentFormSetsCookie(t *testing.T) {
	for _, choice := range []string{"accept", "decline"} {
		t.Run(choice, func(t *testing.T) {
			// withoutRedirects: the 303 is the assertion. A following client
			// would report the 200 of the redirect target and hide it.
			s := newSession(t).withoutRedirects()

			token, _ := s.csrfTokenFor("/")
			resp, _ := s.postForm("/server/consent", url.Values{
				"csrf_token": {token},
				"choice":     {choice},
			})

			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("POST /server/consent status = %d, want %d", resp.StatusCode, http.StatusSeeOther)
			}

			// The cookie value is percent-encoded JSON (AI.md PART 16), so it
			// survives net/http's cookie sanitization intact and the client's
			// decodeURIComponent + JSON.parse round-trips it. Assert on the
			// decoded value: that is exactly what app.js readConsentCookie
			// does, so a regression here is a real client-side break.
			var raw string
			for _, c := range resp.Cookies() {
				if c.Name == "cookie_consent" {
					raw = c.Value
				}
			}
			if raw == "" {
				t.Fatalf("no cookie_consent in Set-Cookie: %v", resp.Header.Values("Set-Cookie"))
			}
			decoded, err := url.PathUnescape(raw)
			if err != nil {
				t.Fatalf("cookie_consent is not percent-encoded: %v (value %q)", err, raw)
			}
			var consent struct {
				Essential   bool  `json:"essential"`
				Preferences bool  `json:"preferences"`
				Analytics   bool  `json:"analytics"`
				Timestamp   int64 `json:"timestamp"`
			}
			if err := json.Unmarshal([]byte(decoded), &consent); err != nil {
				t.Fatalf("cookie_consent does not round-trip as JSON: %v (value %q)", err, decoded)
			}
			if !consent.Essential {
				t.Errorf("cookie_consent essential = false, want true (%q)", decoded)
			}
			if consent.Timestamp == 0 {
				t.Errorf("cookie_consent timestamp = 0, want a unix time (%q)", decoded)
			}

			analyticsOn := choice == "accept"
			if got := consent.Analytics; got != analyticsOn {
				t.Errorf("cookie_consent analytics = %v, want %v (value %q)", got, analyticsOn, decoded)
			}

			// The jar must replay it, so the next page render sees consent.
			_, body := s.get("/")
			if strings.Contains(body, `id="cookie-consent"`) {
				t.Errorf("/ still renders the cookie banner after choice=%s", choice)
			}
		})
	}
}

// TestSSRConsentGatesTracking is the full round trip of the AI.md PART 16
// consent contract against a site that actually has an analytics provider
// configured: a first visit must render no third-party script, "I Agree" must
// start injecting it on the next request, and "Decline" must keep it out even
// though the provider is configured.
//
// Without this the gate is only proven at the unit level, and a template that
// stopped rendering {{.TrackingHTML}} — or one that rendered it unconditionally
// — would pass every other test in the suite.
func TestSSRConsentGatesTracking(t *testing.T) {
	t.Run("no consent", func(t *testing.T) {
		s := newTrackedSession(t)
		_, body := s.get("/")
		if strings.Contains(body, trackingMarker) {
			t.Error("analytics script was injected before any consent was given")
		}
	})

	for _, tt := range []struct {
		choice    string
		wantTrack bool
	}{
		{choice: "accept", wantTrack: true},
		{choice: "decline", wantTrack: false},
	} {
		t.Run(tt.choice, func(t *testing.T) {
			s := newTrackedSession(t)

			token, _ := s.csrfTokenFor("/")
			s.postForm("/server/consent", url.Values{
				"csrf_token": {token},
				"choice":     {tt.choice},
			})

			// The jar replays cookie_consent, so this render is the one the
			// spec describes as "later requests".
			_, body := s.get("/")
			got := strings.Contains(body, trackingMarker)
			if got != tt.wantTrack {
				t.Errorf("after choice=%s the analytics script is present = %v, want %v", tt.choice, got, tt.wantTrack)
			}
		})
	}
}

// TestSSRConsentRejectsBadCSRF is the negative half of the double-submit
// contract from PART 11: a POST whose token does not match the cookie must be
// refused, or the consent endpoint is an open cross-site form target.
func TestSSRConsentRejectsBadCSRF(t *testing.T) {
	s := newSession(t)

	// Prime a session so a csrf_token cookie exists, then send a mismatched one.
	s.csrfTokenFor("/")

	resp, _ := s.postForm("/server/consent", url.Values{
		"csrf_token": {"not-the-real-token"},
		"choice":     {"accept"},
	})

	if resp.StatusCode == http.StatusSeeOther {
		t.Errorf("POST /server/consent with a bad CSRF token returned %d, want a refusal", resp.StatusCode)
	}
}

// TestSSRCCPAPostRoundTrip covers POST /server/ccpa: opt-out sets the cookie,
// opt-in clears it, and both redirect back. The cookie must be observable in
// the session jar afterwards, not merely in the redirect response.
func TestSSRCCPAPostRoundTrip(t *testing.T) {
	// withoutRedirects: both 303s are under assertion, and the opt-in branch
	// must be observed as an expiring Set-Cookie on the 303 itself.
	s := newSession(t).withoutRedirects()

	token, _ := s.csrfTokenFor("/")

	resp, _ := s.postForm("/server/ccpa", url.Values{
		"csrf_token": {token},
		"action":     {"opt-out"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /server/ccpa opt-out status = %d, want %d", resp.StatusCode, http.StatusSeeOther)
	}

	var optOut *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "ccpa_opt_out" {
			optOut = c
		}
	}
	if optOut == nil {
		t.Fatal("POST /server/ccpa opt-out set no ccpa_opt_out cookie")
	}
	if optOut.Value != "true" {
		t.Errorf("ccpa_opt_out = %q, want %q", optOut.Value, "true")
	}

	// Opt back in: the handler must actively expire the cookie, not just skip
	// setting it, so an already-opted-out client is really cleared.
	token2, _ := s.csrfTokenFor("/")
	resp2, _ := s.postForm("/server/ccpa", url.Values{
		"csrf_token": {token2},
		"action":     {"opt-in"},
	})
	if resp2.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /server/ccpa opt-in status = %d, want %d", resp2.StatusCode, http.StatusSeeOther)
	}

	cleared := false
	for _, c := range resp2.Cookies() {
		if c.Name == "ccpa_opt_out" {
			if c.Value != "" || c.MaxAge >= 0 {
				t.Errorf("ccpa_opt_out opt-in = value %q maxAge %d, want it cleared with a negative MaxAge", c.Value, c.MaxAge)
			}
			cleared = true
		}
	}
	if !cleared {
		t.Error("POST /server/ccpa opt-in sent no ccpa_opt_out cookie at all; an already-set cookie would survive")
	}
}

// TestSSRTextBrowserGetsNoJSRender checks PART 14 content negotiation: a text
// browser is interactive but cannot run script, so the server serves the
// dedicated minimal renderers in src/server/nojs.go rather than the full
// templates. That renderer emits its own minimal document — no theme class, no
// skip link — so it is asserted on its own markers: a native GET form to
// /search, a real title, and zero <script> tags.
func TestSSRTextBrowserGetsNoJSRender(t *testing.T) {
	s := newSession(t).withUserAgent(textBrowserUserAgent)

	resp, body := s.get("/")
	requireStatus(t, resp, http.StatusOK)
	requireContains(t, body, "<!DOCTYPE html>", "text-browser home")
	requireContains(t, body, "<title>", "text-browser home")
	requireContains(t, body, `<form class="search-form home-search"`, "text-browser home form")
	requireContains(t, body, `method="get"`, "text-browser home form")
	requireContains(t, body, `action="/search"`, "text-browser home form")
	requireContains(t, body, `name="q"`, "text-browser home form")
	requireNotContains(t, body, "<script", "text-browser home")

	// The search results page must offer a way back, or a text-browser user
	// navigates into a dead end.
	resp2, body2 := s.get("/search?q=golang")
	requireStatus(t, resp2, http.StatusOK)
	requireContains(t, body2, `href="/"`, "text-browser results")
	requireNotContains(t, body2, "<script", "text-browser results")
}

// TestSSRHTTPToolGetsPlainText checks the other half of the negotiation: an
// HTTP tool is non-interactive and receives the page converted to text, never
// raw markup.
func TestSSRHTTPToolGetsPlainText(t *testing.T) {
	s := newSession(t).withUserAgent(httpToolUserAgent)

	resp, body := s.get("/", func(request *http.Request) {
		request.Header.Set("Accept", "*/*")
	})
	requireStatus(t, resp, http.StatusOK)
	requireNotContains(t, body, "<html", "http tool response")
	if len(strings.TrimSpace(body)) == 0 {
		t.Error("HTTP tool response was empty")
	}
}

// TestSSRSecurityHeaders pins the PART 11 response headers on a page
// response. A regression here is invisible to the DOM but is a real
// vulnerability, so it is asserted at the transport layer.
func TestSSRSecurityHeaders(t *testing.T) {
	s := newSession(t)

	resp, _ := s.get("/")

	want := map[string]string{
		"X-Frame-Options":        "SAMEORIGIN",
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
	}
	for header, value := range want {
		if got := resp.Header.Get(header); got != value {
			t.Errorf("GET / %s = %q, want %q", header, got, value)
		}
	}

	csp := resp.Header.Get("Content-Security-Policy")
	if csp == "" {
		t.Error("GET / returned no Content-Security-Policy header")
	}
}
