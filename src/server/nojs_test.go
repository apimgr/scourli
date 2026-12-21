package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/instant"
	"github.com/apimgr/scourli/src/model"
)

// ---------- nojs.go: safeHref ----------

// TestSafeHref covers allowed schemes, disallowed schemes, and malformed input.
func TestSafeHref(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"http allowed", "http://example.com/page", "http://example.com/page"},
		{"https allowed", "https://example.com/page", "https://example.com/page"},
		{"ftp allowed", "ftp://example.com/file", "ftp://example.com/file"},
		{"ftps allowed", "ftps://example.com/file", "ftps://example.com/file"},
		{"mailto allowed", "mailto:test@example.com", "mailto:test@example.com"},
		{"javascript blocked", "javascript:alert(1)", "#"},
		{"data uri blocked", "data:text/html,<script>alert(1)</script>", "#"},
		{"empty string", "", "#"},
		{"whitespace trimmed", "  https://example.com  ", "https://example.com"},
		{"relative path blocked (no scheme)", "/relative/path", "#"},
		{"malformed url", "http://[::1", "#"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := safeHref(tt.input)
			if got != tt.want {
				t.Errorf("safeHref(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// TestSafeHref_EscapesHTML confirms the returned value is HTML-escaped.
func TestSafeHref_EscapesHTML(t *testing.T) {
	got := safeHref(`https://example.com/?a=1&b=2`)
	if !strings.Contains(got, "&amp;") {
		t.Errorf("safeHref() = %q, want escaped ampersand", got)
	}
}

// ---------- nojs.go: htmlQueryEscape / isUnreservedQueryChar / percentEncode ----------

// TestHtmlQueryEscape covers spaces, reserved characters, and unreserved characters.
func TestHtmlQueryEscape(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"empty", "", ""},
		{"plain word", "hello", "hello"},
		{"space becomes plus", "hello world", "hello+world"},
		{"unreserved chars kept", "abc-XYZ_012.~", "abc-XYZ_012.~"},
		{"ampersand percent-encoded", "a&b", "a%26b"},
		{"unicode percent-encoded", "café", "caf%C3%A9"},
		{"slash percent-encoded", "a/b", "a%2Fb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := htmlQueryEscape(tt.input)
			if got != tt.want {
				t.Errorf("htmlQueryEscape(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// TestIsUnreservedQueryChar covers letters, digits, marks, and punctuation.
func TestIsUnreservedQueryChar(t *testing.T) {
	tests := []struct {
		r    rune
		want bool
	}{
		{'a', true},
		{'Z', true},
		{'5', true},
		{'-', true},
		{'_', true},
		{'.', true},
		{'~', true},
		{' ', false},
		{'&', false},
		{'/', false},
		{'?', false},
	}
	for _, tt := range tests {
		t.Run(string(tt.r), func(t *testing.T) {
			got := isUnreservedQueryChar(tt.r)
			if got != tt.want {
				t.Errorf("isUnreservedQueryChar(%q) = %v, want %v", tt.r, got, tt.want)
			}
		})
	}
}

// TestPercentEncode covers ASCII and multi-byte UTF-8 runes.
func TestPercentEncode(t *testing.T) {
	tests := []struct {
		r    rune
		want string
	}{
		{'&', "%26"},
		{' ', "%20"},
		{'/', "%2F"},
		{'é', "%C3%A9"},
	}
	for _, tt := range tests {
		t.Run(string(tt.r), func(t *testing.T) {
			got := percentEncode(tt.r)
			if got != tt.want {
				t.Errorf("percentEncode(%q) = %q, want %q", tt.r, got, tt.want)
			}
		})
	}
}

// ---------- nojs.go: itoa ----------

// TestItoa covers zero, positive, negative, and multi-digit values.
func TestItoa(t *testing.T) {
	tests := []struct {
		n    int
		want string
	}{
		{0, "0"},
		{1, "1"},
		{-1, "-1"},
		{42, "42"},
		{-42, "-42"},
		{1000000, "1000000"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := itoa(tt.n)
			if got != tt.want {
				t.Errorf("itoa(%d) = %q, want %q", tt.n, got, tt.want)
			}
		})
	}
}

// ---------- nojs.go: noJSMinimalCSS ----------

// TestNoJSMinimalCSS confirms no-JS pages load the shared project stylesheets.
func TestNoJSMinimalCSS(t *testing.T) {
	stylesheet := noJSMinimalCSS()
	if strings.Count(stylesheet, `rel="stylesheet"`) != 3 ||
		!strings.Contains(stylesheet, `/static/css/common.css`) ||
		!strings.Contains(stylesheet, `/static/css/components.css`) ||
		!strings.Contains(stylesheet, `/static/css/public.css`) ||
		strings.Contains(stylesheet, `/static/css/nojs.css`) {
		t.Errorf("noJSMinimalCSS() missing external stylesheet link: %q", stylesheet)
	}
	for _, path := range []string{"common.css", "components.css", "public.css"} {
		if !strings.Contains(stylesheet, path+"?v="+buildAssetStamp()) {
			t.Errorf("noJSMinimalCSS() link for %s is missing the current asset stamp: %q", path, stylesheet)
		}
	}
	if strings.Contains(stylesheet, "<style") {
		t.Errorf("noJSMinimalCSS() returned inline CSS: %q", stylesheet)
	}
}

// ---------- nojs.go: renderJSONSearchResults ----------

// TestRenderJSONSearchResults confirms JSON body wraps results in the canonical envelope.
func TestRenderJSONSearchResults(t *testing.T) {
	s := newTestServer(t)
	results := &model.SearchResults{
		Query:        "golang",
		TotalResults: 2,
		Results: []model.SearchResult{
			{Title: "Go", URL: "https://go.dev"},
		},
	}
	rec := httptest.NewRecorder()
	s.renderJSONSearchResults(rec, results)

	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	body := rec.Body.String()
	if ok, _ := decodeJSONTestObject(t, body)["ok"].(bool); !ok {
		t.Errorf("body missing ok:true; got %s", body)
	}
	if !strings.Contains(body, "golang") {
		t.Errorf("body missing query; got %s", body)
	}
}

// ---------- nojs.go: renderNoJSSearch ----------

// TestRenderNoJSSearch_NoResults covers the empty results branch.
func TestRenderNoJSSearch_NoResults(t *testing.T) {
	s := newTestServer(t)
	s.Handler()
	csrfToken := setNoJSTestCSRFSecret(t, s)
	req := httptest.NewRequest(http.MethodGet, "/search?q=nothing", nil)
	rec := httptest.NewRecorder()

	data := &SearchPageData{
		PageData: PageData{Lang: "en", CSRFToken: csrfToken},
		Query:    "nothing",
		Category: "general",
		Results:  []model.SearchResult{},
	}
	s.renderNoJSSearch(rec, req, data)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	assertHTMLTagIndentation(t, body)
	assertServerPageConformance(t, "no-JS search", body, false)
	if !strings.Contains(body, "<!DOCTYPE html>") {
		t.Error("expected DOCTYPE html in no-js search output")
	}
	if !strings.Contains(body, `name="q"`) {
		t.Error("expected search input field")
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
}

// TestRenderNoJSSearch_WithResultsAndPagination covers the results and pagination branches.
func TestRenderNoJSSearch_WithResultsAndPagination(t *testing.T) {
	s := newTestServer(t)
	s.Handler()
	csrfToken := setNoJSTestCSRFSecret(t, s)
	req := httptest.NewRequest(http.MethodGet, "/search?q=go&page=2", nil)
	rec := httptest.NewRecorder()

	data := &SearchPageData{
		PageData:     PageData{Lang: "en", CSRFToken: csrfToken},
		Query:        "go",
		Category:     "general",
		TotalResults: 3,
		Results: []model.SearchResult{
			{Title: "Go Language", URL: "https://go.dev/path?full=destination", Domain: "go.dev", Content: "The Go programming language", Author: "Go team", Language: "en", Category: model.CategoryGeneral, DuplicateCount: 2},
		},
		Pagination: &Pagination{
			CurrentPage: 2,
			TotalPages:  3,
			HasPrev:     true,
			HasNext:     true,
			PrevPage:    1,
			NextPage:    3,
			Pages:       []int{1, 2, 3},
		},
	}
	s.renderNoJSSearch(rec, req, data)

	body := rec.Body.String()
	assertHTMLTagIndentation(t, body)
	if !strings.Contains(body, "Go Language") {
		t.Error("expected result title in output")
	}
	for _, detail := range []string{`<details class="result-details">`, "Go team", "go.dev", "2 sources", "https://go.dev/path?full=destination", "Show more", "Show less"} {
		if !strings.Contains(body, detail) {
			t.Errorf("no-JS search details are missing %q", detail)
		}
	}
	for _, required := range []string{
		`<h1 class="page-title">`,
		`<header class="site-header">`,
		`<div class="site-header-actions">`,
		`<form action="/server/preferences" method="POST" class="theme-toggle-form">`,
		`name="csrf_token"`,
		`class="site-header-link theme-button"`,
		`class="search-form"`,
		`class="search-form-input search-input input"`,
		`class="search-btn btn btn-primary"`,
		`href="#main-content" class="skip-link"`,
		`href="#navigation" class="skip-link"`,
		`<main id="main-content" class="site-main">`,
		`<body class="page-search">`,
		`class="result-item"`,
		`class="result-title"`,
		`href="/server/privacy"`,
	} {
		if !strings.Contains(body, required) {
			t.Errorf("no-JS search page is missing shared page markup %q", required)
		}
	}
	if !strings.Contains(body, `rel="prev"`) {
		t.Error("expected prev pagination link")
	}
	if !strings.Contains(body, `rel="next"`) {
		t.Error("expected next pagination link")
	}
	if !strings.Contains(body, `aria-current="page"`) {
		t.Error("expected current page marker")
	}
}

// TestRenderNoJSSearch_QueryTitleEscaped confirms the query is HTML-escaped in the title.
func TestRenderNoJSSearch_QueryTitleEscaped(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/search?q=%3Cscript%3E", nil)
	rec := httptest.NewRecorder()

	data := &SearchPageData{
		PageData: PageData{Lang: "en"},
		Query:    "<script>",
		Category: "general",
		Results:  []model.SearchResult{},
	}
	s.renderNoJSSearch(rec, req, data)

	body := rec.Body.String()
	if strings.Contains(body, "<script>alert") {
		t.Error("unescaped script tag present in output")
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Error("expected query to be HTML-escaped in title/body")
	}
	for _, required := range []string{`class="empty-state"`, `class="empty-state-icon"`, `class="empty-state-title"`, `class="empty-state-message"`, `class="btn btn-secondary"`} {
		if !strings.Contains(body, required) {
			t.Errorf("no-JavaScript empty search state is missing %q", required)
		}
	}
	if strings.Contains(body, `class="no-results"`) {
		t.Error("no-JavaScript empty search state retains the obsolete no-results class")
	}
}

func TestRenderNoJSSearchShowsInstantAnswerAndSameOriginThumbnail(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/search?q=wiki+test", nil)
	rec := httptest.NewRecorder()
	data := &SearchPageData{
		PageData: PageData{Lang: "en"},
		Query:    "wiki test",
		Category: "general",
		Results: []model.SearchResult{{
			Title: "Result", URL: "https://example.org", Thumbnail: "/image-proxy?url=https%3A%2F%2Fimages.example%2Fa.png",
		}},
		InstantAnswer: &instant.Answer{Type: instant.AnswerTypeWiki, Title: "Test article", Content: "Summary"},
	}
	s.renderNoJSSearch(rec, req, data)
	body := rec.Body.String()
	if !strings.Contains(body, `class="instant-answer-content">Summary`) || !strings.Contains(body, `src="/image-proxy?url=`) {
		t.Fatalf("no-JS page omitted the instant answer or proxied thumbnail: %s", body)
	}
}

func TestRenderNoJSSearchTemplateEscapesDynamicHTMLAndRejectsUnsafeURLs(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/search?q=%3Cscript%3E", nil)
	rec := httptest.NewRecorder()
	data := &SearchPageData{
		PageData: PageData{Lang: "en"},
		Query:    "<script>", Category: "general",
		Results:       []model.SearchResult{{Title: "<img src=x onerror=alert(1)>", URL: "javascript:alert(1)", Content: "<script>alert(1)</script>"}},
		InstantAnswer: &instant.Answer{Title: "<script>title</script>", Content: `<p>safe</p><script>alert(1)</script>`},
	}
	s.renderNoJSSearch(rec, req, data)
	body := rec.Body.String()
	if strings.Contains(body, "<script>alert(1)</script>") || strings.Contains(body, "<img src=x") {
		t.Fatalf("unescaped dynamic markup found in no-JS template output: %s", body)
	}
	if !strings.Contains(body, "&lt;img src=x onerror=alert(1)&gt;") {
		t.Errorf("expected result title to be HTML-escaped: %s", body)
	}
	if strings.Contains(body, `href="javascript:`) {
		t.Errorf("unsafe result URL was emitted: %s", body)
	}
	if strings.Contains(body, `href=""`) {
		t.Errorf("empty result URL was emitted as a relative link: %s", body)
	}
}

// ---------- nojs.go: renderNoJSHome ----------

// TestRenderNoJSHome_Basic confirms the home page renders with title and search form.
func TestRenderNoJSHome_Basic(t *testing.T) {
	s := newTestServer(t)
	s.Handler()
	csrfToken := setNoJSTestCSRFSecret(t, s)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	data := &PageData{
		Lang:      "en",
		CSRFToken: csrfToken,
		Homepage: api.HomepageResponse{
			Title:       "Scourli",
			Description: "Homepage description",
			Actions:     []api.HomepageAction{{ID: "search", Label: "Search now", URL: "/search", Primary: true}},
			Sections: []api.HomepageSection{{
				ID:        "search",
				Title:     "Search",
				Component: "Search form and suggestions",
			}, {
				ID:        "history",
				Title:     "Recent searches",
				Component: "Search history",
			}, {
				ID:    "resources",
				Title: "Resources",
				Items: []api.HomepageItem{{ID: "help", Label: "Help", URL: "/server/help"}},
			}},
		},
	}
	s.renderNoJSHome(rec, req, data)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	assertHTMLTagIndentation(t, body)
	assertServerPageConformance(t, "/", body, false)
	if !strings.Contains(body, "<!DOCTYPE html>") {
		t.Error("expected DOCTYPE html in no-js home output")
	}
	if !strings.Contains(body, `action="/search"`) {
		t.Error("expected search form action")
	}
	for _, value := range []string{"Search", "Homepage description", "Resources", `id="homepage-action-search" href="/search">Search now</a>`, `id="homepage-item-resources-help" href="/server/help"`} {
		if !strings.Contains(body, value) {
			t.Errorf("no-JS homepage is missing homepage model value %q", value)
		}
	}
	if strings.Contains(body, `id="homepage-section-history"`) {
		t.Error("no-JS homepage rendered the JavaScript-only search history component")
	}
	for _, required := range []string{
		`class="page-title"`,
		`<header class="site-header">`,
		`<div class="site-header-actions">`,
		`<form action="/server/preferences" method="POST" class="theme-toggle-form">`,
		`class="site-header-link theme-button"`,
		`<footer class="site-footer">`,
		`href="#main-content" class="skip-link"`,
		`href="#navigation" class="skip-link"`,
		`<main id="main-content" class="site-main page-home">`,
		`<body class="page-home">`,
		`id="navigation"`,
	} {
		if !strings.Contains(body, required) {
			t.Errorf("no-JS home is missing accessible shared markup %q", required)
		}
	}
	if !strings.Contains(body, `href="/server/about"`) {
		t.Error("expected about link in footer")
	}
	if !strings.Contains(body, `href="/server/privacy"`) {
		t.Error("expected canonical privacy link in footer")
	}
}

// TestRenderNoJSHome_TaglineRendered confirms the tagline appears when configured.
func TestRenderNoJSHome_TaglineRendered(t *testing.T) {
	s := newTestServer(t)
	s.Handler()
	csrfToken := setNoJSTestCSRFSecret(t, s)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	s.renderNoJSHome(rec, req, &PageData{Lang: "en", CSRFToken: csrfToken, Homepage: api.HomepageResponse{Title: "Search", Description: "Search without JavaScript"}})

	body := rec.Body.String()
	if !strings.Contains(body, "Search without JavaScript") {
		t.Error("expected tagline text in no-js home output")
	}
}

func setNoJSTestCSRFSecret(t *testing.T, server *Server) string {
	t.Helper()
	secret := server.csrf
	secret.secretMu.Lock()
	previous := append([]byte(nil), secret.secretKey...)
	secret.secretKey = bytes.Repeat([]byte{0x5a}, 32)
	secret.secretMu.Unlock()
	t.Cleanup(func() {
		secret.secretMu.Lock()
		secret.secretKey = previous
		secret.secretMu.Unlock()
	})
	return secret.GenerateToken()
}

// ---------- nojs.go: renderHTMLToText ----------

// TestRenderHTMLToText_UnknownTemplateFallsBack confirms a missing template produces
// a plain-text error body instead of panicking or leaving an empty response.
func TestRenderHTMLToText_UnknownTemplateFallsBack(t *testing.T) {
	s := newTestServer(t)
	rec := httptest.NewRecorder()
	s.renderHTMLToText(context.Background(), rec, "definitely-does-not-exist-template", nil)

	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
	if rec.Body.Len() == 0 {
		t.Error("expected non-empty fallback body for missing template")
	}
}
