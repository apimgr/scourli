package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/instant"
	"github.com/apimgr/scourli/src/mode"
	"github.com/apimgr/scourli/src/model"
)

// renderJSONSearchResults encodes search results as a canonical JSON response
// for our CLI client (User-Agent: scourli-cli/*).
// Per AI.md PART 14: our client is INTERACTIVE, receives JSON, renders its own TUI/GUI.
func (s *Server) renderJSONSearchResults(w http.ResponseWriter, results *model.SearchResults) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	type jsonResponse struct {
		OK   bool                 `json:"ok"`
		Data *model.SearchResults `json:"data"`
	}
	resp := jsonResponse{OK: true, Data: results}
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(output.SanitizeJSON(resp, mode.IsAppModeProd())); err != nil {
		slog.Error("nojs: failed to encode JSON search results", "err", err)
	}
}

// renderNoJSSearch renders a complete, JavaScript-free HTML page for text browsers
// (lynx, w3m, links, elinks). All forms use standard GET/POST, all navigation
// via <a href>. No AJAX, no inline scripts, no framework dependencies.
// Per AI.md PART 14: text browsers are INTERACTIVE, receive server-rendered HTML.
func (s *Server) renderNoJSSearch(w http.ResponseWriter, r *http.Request, data *SearchPageData) {
	im := s.getI18nManager()
	view := noJSView{PageData: data.PageData, Title: im.T(data.Lang, "search.results_title"), Search: data, Labels: noJSLabels(im, data.Lang), ServerTitle: s.config.Server.Title}
	if data.Query != "" {
		view.Title = fmt.Sprintf("%s - %s", data.Query, s.config.Server.Title)
	}
	view.Results, _ = data.Results.([]model.SearchResult)
	if answer, ok := data.InstantAnswer.(*instant.Answer); ok && answer != nil {
		copy := *answer
		copy.Content = sanitizeAnswerHTML(answer.Content)
		view.Answer = &copy
	}
	view.Categories = []noJSCategory{
		{"general", im.T(data.Lang, "preferences.default_category_general")},
		{"images", im.T(data.Lang, "search.categories.images")},
		{"videos", im.T(data.Lang, "search.categories.videos")},
		{"news", im.T(data.Lang, "search.categories.news")},
		{"maps", im.T(data.Lang, "search.categories.maps")},
		{"files", im.T(data.Lang, "search.categories.files")},
		{"music", im.T(data.Lang, "preferences.default_category_music")},
		{"science", im.T(data.Lang, "search.categories.science")},
		{"it", im.T(data.Lang, "search.categories.it")},
		{"social", im.T(data.Lang, "search.categories.social")},
	}
	if data.TotalResults > 0 {
		view.ResultCount = im.Tf(data.Lang, "search.result_count_other", "count", itoa(data.TotalResults))
	}
	view.NoResults = im.Tf(data.Lang, "search.no_results_for", "query", data.Query)
	if data.Pagination != nil {
		view.Pagination = data.Pagination
	}
	s.renderNoJSHTML(r.Context(), w, "nojs_search", view)
}

func (s *Server) renderNoJSHome(w http.ResponseWriter, r *http.Request, data *PageData) {
	view := noJSView{PageData: *data, Title: data.Homepage.Title, ServerTitle: data.Homepage.Title, Labels: noJSLabels(s.getI18nManager(), data.Lang), Tagline: data.Homepage.Description}
	s.renderNoJSHTML(r.Context(), w, "nojs_home", view)
}

type noJSView struct {
	PageData
	Title       string
	ServerTitle string
	Tagline     string
	Labels      map[string]string
	Search      *SearchPageData
	Results     []model.SearchResult
	Answer      *instant.Answer
	Categories  []noJSCategory
	ResultCount string
	NoResults   string
	Pagination  *Pagination
}

type noJSCategory struct {
	Key   string
	Label string
}

func noJSSafeURL(value string) template.URL {
	if !safeAnswerLink(value) {
		return ""
	}
	return template.URL(value)
}

func noJSImageURL(value string) template.URL {
	if !safeAnswerImage(value) {
		return ""
	}
	return template.URL(value)
}

func noJSLabels(im interface {
	T(string, string) string
}, lang string) map[string]string {
	keys := []string{"accessibility.skip_to_main_content", "accessibility.skip_to_navigation", "accessibility.keyboard_navigation_heading", "preferences.title", "nav.preferences", "nav.toggle_theme", "nav.about", "nav.privacy", "nav.help", "footer.last_update", "search.placeholder", "search.button", "search.source_label", "search.categories_label", "search.pagination_label", "search.prev_page", "search.next_page", "search.no_results_hint", "search.show_more", "search.show_less", "search.author_label", "search.domain_label", "search.destination_url", "search.duplicate_count_label", "search.file_type_label", "search.file_size_label", "search.image_format_label", "search.video_duration", "search.views_label", "search.category", "search.language", "search.image_dimensions", "search.views_count", "search.related_title", "common.clear", "common.apply"}
	keys = append(keys,
		"search.categories.general", "search.categories.images", "search.categories.videos",
		"search.categories.news", "search.categories.maps", "search.categories.files",
		"search.categories.music", "search.categories.science", "search.categories.it",
		"search.categories.social",
	)
	labels := make(map[string]string, len(keys))
	for _, key := range keys {
		labels[key] = im.T(lang, key)
	}
	return labels
}

func (s *Server) renderNoJSHTML(ctx context.Context, w http.ResponseWriter, name string, data noJSView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if data.Config == nil {
		data.Config = config.DefaultServerConfig()
	}
	if data.APIBasePath == "" {
		data.APIBasePath = api.APIBasePath(data.Config)
	}
	if data.Lang == "" {
		data.Lang = "en"
	}
	if data.Dir == "" {
		data.Dir = "ltr"
	}
	if data.Theme == "" {
		data.Theme = "dark"
	}
	if data.ThemeMode == "" {
		data.ThemeMode = data.Theme
	}
	if data.NextTheme == "" {
		data.NextTheme = "light"
		switch data.Theme {
		case "light":
			data.NextTheme = "auto"
		case "auto":
			data.NextTheme = "dark"
		}
	}
	if data.Page == "" {
		if name == "nojs_home" {
			data.Page = "home"
		} else {
			data.Page = "search"
		}
	}
	if data.NavigationLinks == nil {
		data.NavigationLinks = publicNavigationLinks(data.Page)
	}
	if s.renderer == nil {
		http.Error(w, s.getI18nManager().T(data.Lang, "errors.server_error_message"), http.StatusInternalServerError)
		return
	}
	if err := s.renderer.RenderContext(ctx, w, name, data); err != nil {
		slog.Error("nojs: failed to render HTML template", "template", name, "err", err)
		http.Error(w, s.getI18nManager().T(data.Lang, "errors.server_error_message"), http.StatusInternalServerError)
	}
}

func noJSTheme(theme string) string {
	switch theme {
	case "dark", "light", "auto":
		return theme
	default:
		return "dark"
	}
}

// renderHTMLToText renders a named template to a buffer and converts the HTML
// to terminal-formatted plain text using HTML2TextConverter.
// Per AI.md PART 14: HTTP tools (curl, wget) receive formatted text, not HTML.
func (s *Server) renderHTMLToText(ctx context.Context, w http.ResponseWriter, name string, data interface{}) {
	var buf bytes.Buffer
	if err := s.renderer.RenderContext(ctx, &buf, name, data); err != nil {
		slog.Warn("nojs: template render failed, using fallback plain text", "template", name, "err", err)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		lang := "en"
		switch page := data.(type) {
		case *PageData:
			if page.Lang != "" {
				lang = page.Lang
			}
		case *SearchPageData:
			if page.Lang != "" {
				lang = page.Lang
			}
		}
		if _, writeErr := fmt.Fprintln(w, s.getI18nManager().T(lang, "errors.server_error_message")); writeErr != nil {
			slog.Debug("failed to write no-JS render error", "error", writeErr)
		}
		return
	}
	text := httputil.HTML2TextConverter(buf.String(), 80)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if _, err := fmt.Fprint(w, text); err != nil {
		slog.Error("nojs: failed to write plain text response", "err", err)
	}
}

// noJSMinimalCSS links the shared stylesheets used by JavaScript-free pages.
func noJSMinimalCSS() string {
	return `<link rel="stylesheet" href="` + assetURL("/static/css/common.css") + `">` + "\n" +
		`<link rel="stylesheet" href="` + assetURL("/static/css/components.css") + `">` + "\n" +
		`<link rel="stylesheet" href="` + assetURL("/static/css/public.css") + `">` + "\n"
}

var htmlIndentTagPattern = regexp.MustCompile(`<\s*(/)?\s*([A-Za-z][A-Za-z0-9:-]*)\b[^>]*>`)

// indentHTMLResponse formats complete HTML documents by element depth. Literal
// contents of raw-text and preformatted elements are preserved as data.
func indentHTMLResponse(source string) string {
	voidElements := map[string]bool{
		"area": true, "base": true, "br": true, "col": true, "embed": true,
		"hr": true, "img": true, "input": true, "link": true, "meta": true,
		"param": true, "source": true, "track": true, "wbr": true,
	}
	lines := strings.Split(source, "\n")
	stack := make([]string, 0, 16)
	var rawElement string
	inComment := false
	for index, line := range lines {
		lowerLine := strings.ToLower(line)
		if inComment {
			if strings.Contains(line, "-->") {
				inComment = false
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "<!--") {
			if !strings.Contains(trimmed, "-->") {
				inComment = true
			}
			continue
		}
		if rawElement != "" {
			if offset := strings.Index(lowerLine, "</"+rawElement); offset >= 0 {
				for _, match := range htmlIndentTagPattern.FindAllStringSubmatch(line[offset:], -1) {
					if match[1] == "/" {
						for position := len(stack) - 1; position >= 0; position-- {
							if stack[position] == strings.ToLower(match[2]) {
								stack = stack[:position]
								break
							}
						}
					}
				}
				rawElement = ""
			}
			continue
		}
		matches := htmlIndentTagPattern.FindAllStringSubmatch(line, -1)
		if len(matches) == 0 {
			if trimmed != "" {
				indent := len(line) - len(strings.TrimLeft(line, " \t"))
				lines[index] = strings.Repeat(" ", len(stack)*2) + line[indent:]
			}
			continue
		}
		expectedDepth := len(stack)
		if matches[0][1] == "/" && expectedDepth > 0 {
			expectedDepth--
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		lines[index] = strings.Repeat(" ", expectedDepth*2) + line[indent:]
		for _, match := range htmlIndentTagPattern.FindAllStringSubmatch(lines[index], -1) {
			closing := match[1] == "/"
			name := strings.ToLower(match[2])
			tag := match[0]
			if closing {
				for position := len(stack) - 1; position >= 0; position-- {
					if stack[position] == name {
						stack = stack[:position]
						break
					}
				}
				if rawElement == name {
					rawElement = ""
				}
				continue
			}
			if voidElements[name] || strings.HasSuffix(strings.TrimSpace(tag), "/>") {
				continue
			}
			stack = append(stack, name)
			if name == "pre" || name == "code" || name == "script" || name == "style" || name == "textarea" {
				rawElement = name
			}
		}
	}
	return strings.Join(lines, "\n")
}

// safeHref validates that a URL uses a safe scheme before use in an href attribute.
// html.EscapeString alone cannot prevent javascript: URI injection; this blocks it.
// Only http, https, ftp, ftps, and mailto are permitted; anything else becomes "#".
func safeHref(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "#"
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ftp", "ftps", "mailto":
		return html.EscapeString(u.String())
	default:
		return "#"
	}
}

// htmlQueryEscape percent-encodes a string for use in an HTML attribute
// query string, using standard URL encoding with HTML entity for &.
func htmlQueryEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ':
			b.WriteByte('+')
		case isUnreservedQueryChar(r):
			b.WriteRune(r)
		default:
			b.WriteString(percentEncode(r))
		}
	}
	return b.String()
}

// isUnreservedQueryChar returns true for characters that need no encoding in query strings.
func isUnreservedQueryChar(r rune) bool {
	return (r >= 'A' && r <= 'Z') ||
		(r >= 'a' && r <= 'z') ||
		(r >= '0' && r <= '9') ||
		r == '-' || r == '_' || r == '.' || r == '~'
}

// percentEncode hex-encodes a single rune for URL query encoding.
func percentEncode(r rune) string {
	b := []byte(string(r))
	var sb strings.Builder
	for _, by := range b {
		fmt.Fprintf(&sb, "%%%02X", by)
	}
	return sb.String()
}

// itoa converts an integer to a decimal string without importing strconv.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	digits := make([]byte, 0, 10)
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}
