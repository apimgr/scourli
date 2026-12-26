package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/cache"
	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/common/theme"
	"github.com/apimgr/scourli/src/common/timing"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/health"
	"github.com/apimgr/scourli/src/mode"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

//go:embed template/layout/*.tmpl template/partial/*.tmpl template/partial/public/*.tmpl template/component/*.tmpl template/page/*.tmpl static/*
var EmbeddedFS embed.FS

// TemplateRenderer handles template rendering
type TemplateRenderer struct {
	templates   map[string]map[string]*template.Template
	mu          sync.RWMutex
	config      *config.ServerConfig
	devMode     bool
	i18nManager *i18n.Manager
}

// NewTemplateRenderer creates a new template renderer
func NewTemplateRenderer(cfg *config.ServerConfig, i18nManager *i18n.Manager) *TemplateRenderer {
	tr := &TemplateRenderer{
		templates:   make(map[string]map[string]*template.Template),
		config:      cfg,
		devMode:     cfg.IsAppModeDevelopment(),
		i18nManager: i18nManager,
	}

	if err := tr.loadTemplates(); err != nil {
		slog.Error("failed to load embedded templates", "error", err)
	}
	return tr
}

func (tr *TemplateRenderer) newFuncMap(i18nFuncs template.FuncMap) template.FuncMap {
	resolvedLanguage := "en"
	if i18nFuncs != nil {
		if langFunc, ok := i18nFuncs["lang"].(func() string); ok {
			resolvedLanguage = langFunc()
		}
	}
	return template.FuncMap{
		"asset":      assetURL,
		"path":       func(value string) string { return value },
		"buildStamp": buildAssetStamp,
		"homepageComponent": func(value *string) string {
			if value == nil {
				return ""
			}
			return *value
		},
		// i18n functions - use provided funcs or fallback
		"t": func(key string) string {
			if i18nFuncs != nil {
				if tFunc, ok := i18nFuncs["t"].(func(string) string); ok {
					return tFunc(key)
				}
				if tFunc, ok := i18nFuncs["t"].(func(string, ...interface{}) string); ok {
					return tFunc(key)
				}
			}
			// Key not found in i18n; return key as-is
			return key
		},
		"tf": func(key string, args ...interface{}) string {
			if i18nFuncs != nil {
				if tfFunc, ok := i18nFuncs["tf"].(func(string, ...interface{}) string); ok {
					return tfFunc(key, args...)
				}
			}
			return key
		},
		"lang": func() string {
			if i18nFuncs != nil {
				if f, ok := i18nFuncs["lang"].(func() string); ok {
					return f()
				}
			}
			return "en"
		},
		"isRTL": func() bool {
			if i18nFuncs != nil {
				if f, ok := i18nFuncs["isRTL"].(func() bool); ok {
					return f()
				}
			}
			return false
		},
		"dir": func() string {
			if i18nFuncs != nil {
				if f, ok := i18nFuncs["dir"].(func() string); ok {
					return f()
				}
			}
			return "ltr"
		},
		"safe":           func(s string) template.HTML { return template.HTML(s) },
		"safeHTML":       func(s string) template.HTML { return template.HTML(s) },
		"safeURL":        func(s string) template.URL { return template.URL(s) },
		"noJSHref":       noJSSafeURL,
		"noJSImage":      noJSImageURL,
		"noJSTheme":      noJSTheme,
		"safeCSS":        func(s string) template.CSS { return template.CSS(s) },
		"safeJS":         func(s string) template.JS { return template.JS(s) },
		"lower":          strings.ToLower,
		"upper":          strings.ToUpper,
		"title":          func(s string) string { return cases.Title(language.Und, cases.NoLower).String(s) },
		"contains":       strings.Contains,
		"hasPrefix":      strings.HasPrefix,
		"hasSuffix":      strings.HasSuffix,
		"replace":        strings.ReplaceAll,
		"trim":           strings.TrimSpace,
		"join":           strings.Join,
		"markdownToHTML": markdownToHTML,
		"privacyRetentionPeriod": func(retention config.PrivacyRetention) string {
			period := retention.PeriodForLanguage(resolvedLanguage)
			if strings.TrimSpace(period) != "" {
				return period
			}
			if i18nFuncs != nil {
				if tFunc, ok := i18nFuncs["t"].(func(string) string); ok {
					return tFunc("privacy.retention.period")
				}
				if tFunc, ok := i18nFuncs["t"].(func(string, ...interface{}) string); ok {
					return tFunc("privacy.retention.period")
				}
			}
			return "privacy.retention.period"
		},
		"operatorHTML": func(name string, data interface{}) template.HTML {
			return loadOperatorHTML(name, resolvedLanguage, pageDataValue(data))
		},
		"operatorHTMLExists": func(name string, data interface{}) bool {
			return operatorHTMLExists(name, resolvedLanguage, pageDataValue(data))
		},
		"split": strings.Split,
		"default": func(def, val interface{}) interface{} {
			if val == nil || val == "" {
				return def
			}
			return val
		},
		"eq":  func(a, b interface{}) bool { return a == b },
		"ne":  func(a, b interface{}) bool { return a != b },
		"add": func(a, b int) int { return a + b },
		"sub": func(a, b int) int { return a - b },
		"mul": func(a, b int) int { return a * b },
		"div": func(a, b int) int {
			if b == 0 {
				return 0
			}
			return a / b
		},
		"mod": func(a, b int) int {
			if b == 0 {
				return 0
			}
			return a % b
		},
		"seq": func(start, end int) []int {
			var result []int
			for i := start; i <= end; i++ {
				result = append(result, i)
			}
			return result
		},
		"truncate": func(length int, s string) string {
			if len(s) <= length {
				return s
			}
			return s[:length] + "..."
		},
		"config":  func() *config.ServerConfig { return tr.config },
		"version": func() string { return config.Version },
		"year": func() int {
			return time.Now().Year()
		},
		"urlquery": func(s string) string {
			return url.QueryEscape(s)
		},
		// humanDuration formats a float64 seconds value as a human-readable duration.
		// Shows milliseconds for sub-second values, seconds for longer durations.
		"humanDuration": func(secs float64) string {
			return formatLocalizedSeconds(secs, resolvedLanguage, tr.i18nManager)
		},
		"formatVideoDuration": func(seconds int) string {
			return formatLocalizedSeconds(float64(seconds), resolvedLanguage, tr.i18nManager)
		},
		"formatViewCount": func(count int64) string {
			if count <= 0 {
				return ""
			}
			return formatLocalizedCount(count, resolvedLanguage)
		},
		"formatSearchFileSize": func(size int64) string {
			return formatLocalizedSize(size, resolvedLanguage, tr.i18nManager)
		},
		// Use a numeric date format so search results do not hardcode English month names.
		"formatSearchDate": func(value time.Time) string {
			if value.IsZero() {
				return ""
			}
			return localizedformat.FormatDateInZone(value, resolvedLanguage, localizedformat.ServerLocation())
		},
		"healthDuration": func(value string) string {
			return formatLocalizedHealthDuration(value, resolvedLanguage, tr.i18nManager)
		},
		"healthTimestamp": func(value string) string {
			return formatHealthTimestamp(nil, value, resolvedLanguage)
		},
		"healthTimeISO": healthTimeISO,
		"healthCount": func(value interface{}) string {
			return formatLocalizedCount(value, resolvedLanguage)
		},
		"healthLabel": func(kind, key string) string {
			if kind == "check" && i18nFuncs != nil {
				if tFunc, ok := i18nFuncs["t"].(func(string, ...interface{}) string); ok {
					return translatedHealthCheckLabel(key, tFunc)
				}
			}
			translationKey := "health." + kind + "." + key
			if i18nFuncs != nil {
				if tFunc, ok := i18nFuncs["t"].(func(string, ...interface{}) string); ok {
					if translated := tFunc(translationKey); translated != translationKey {
						return translated
					}
				}
			}
			return humanizeHealthKey(key)
		},
		// inSlice reports whether item is in the string slice.
		"inSlice": func(slice []string, item string) bool {
			for _, s := range slice {
				if s == item {
					return true
				}
			}
			return false
		},
		// widgetIcon returns the emoji icon for a widget type.
		"widgetIcon": widgetIconForType,
		// widgetName returns the translated display name for a widget type.
		"widgetName": func(widgetType string) string {
			key := widgetI18nKey(widgetType)
			if i18nFuncs != nil {
				if tFunc, ok := i18nFuncs["t"].(func(string) string); ok {
					return tFunc(key)
				}
				if tFunc, ok := i18nFuncs["t"].(func(string, ...interface{}) string); ok {
					return tFunc(key)
				}
			}
			return key
		},
	}
}

func pageDataValue(value interface{}) PageData {
	reflected := reflect.ValueOf(value)
	if !reflected.IsValid() {
		return PageData{}
	}
	if reflected.Kind() == reflect.Pointer {
		if reflected.IsNil() {
			return PageData{}
		}
		reflected = reflected.Elem()
	}
	if reflected.Type() == reflect.TypeOf(PageData{}) {
		return reflected.Interface().(PageData)
	}
	if reflected.Kind() == reflect.Struct {
		field := reflected.FieldByName("PageData")
		if field.IsValid() && field.Type() == reflect.TypeOf(PageData{}) {
			return field.Interface().(PageData)
		}
	}
	return PageData{}
}

func assetURL(assetPath string) string {
	if !strings.HasPrefix(assetPath, "/static/") {
		return assetPath
	}
	parsed, err := url.Parse(assetPath)
	if err != nil {
		return assetPath
	}
	query := parsed.Query()
	query.Set("v", buildAssetStamp())
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func prefixPagePath(basePath, value string) string {
	if value == "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") {
		return value
	}
	basePath = strings.TrimRight(strings.TrimSpace(basePath), "/")
	if basePath == "" || basePath == "/" {
		return value
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.IsAbs() || parsed.Host != "" {
		return value
	}
	parsed.Path = basePath + parsed.Path
	return parsed.String()
}

func buildAssetStamp() string {
	commit := config.CommitID
	if len(commit) > 7 {
		commit = commit[:7]
	}
	return config.Version + "-" + commit
}

// loadTemplates loads all templates from embedded filesystem
func (tr *TemplateRenderer) loadTemplates() error {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.templates = make(map[string]map[string]*template.Template)

	layoutFiles := []string{"template/layout/base.tmpl", "template/layout/public.tmpl"}
	partialFiles := make([]string, 0)
	if err := fs.WalkDir(EmbeddedFS, "template/partial", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".tmpl") {
			partialFiles = append(partialFiles, path)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("walk template partials: %w", err)
	}
	if err := fs.WalkDir(EmbeddedFS, "template/component", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".tmpl") {
			partialFiles = append(partialFiles, path)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("walk template components: %w", err)
	}
	sort.Strings(partialFiles)

	for _, lang := range tr.supportedLanguages() {
		tr.templates[lang] = make(map[string]*template.Template)
		funcMap := tr.newFuncMap(tr.languageFuncMap(lang))
		tr.loadPagesRecursive("template/page", "", layoutFiles, partialFiles, tr.templates[lang], funcMap)
	}

	return nil
}

// loadPagesRecursive recursively loads page templates from a directory
func (tr *TemplateRenderer) loadPagesRecursive(dir, prefix string, layoutFiles, partialFiles []string, templateSet map[string]*template.Template, funcMap template.FuncMap) {
	entries, err := fs.ReadDir(EmbeddedFS, dir)
	if err != nil {
		return
	}

	for _, entry := range entries {
		path := dir + "/" + entry.Name()
		if entry.IsDir() {
			// Recurse into subdirectory with updated prefix
			subPrefix := entry.Name()
			if prefix != "" {
				subPrefix = prefix + "/" + entry.Name()
			}
			tr.loadPagesRecursive(path, subPrefix, layoutFiles, partialFiles, templateSet, funcMap)
		} else if strings.HasSuffix(entry.Name(), ".tmpl") {
			// Build template name with path prefix (e.g., "auth/login")
			baseName := strings.TrimSuffix(entry.Name(), ".tmpl")
			name := baseName
			if prefix != "" {
				name = prefix + "/" + baseName
			}

			sources := make([]string, 0, len(layoutFiles)+len(partialFiles)+1)
			sources = append(sources, layoutFiles...)
			sources = append(sources, partialFiles...)
			sources = append(sources, path)
			tmpl, err := template.New(name).Funcs(funcMap).ParseFS(EmbeddedFS, sources...)
			if err != nil {
				slog.Error("failed to parse embedded page template", "path", path, "error", err)
				continue
			}

			templateSet[name] = tmpl
		}
	}
}

// Render renders a template with the given data
func (tr *TemplateRenderer) Render(w io.Writer, name string, data interface{}) error {
	return tr.RenderContext(context.Background(), w, name, data)
}

// RenderContext renders a template and records its duration against the request context.
func (tr *TemplateRenderer) RenderContext(ctx context.Context, w io.Writer, name string, data interface{}) error {
	started := time.Now()
	defer func() { timing.AddRender(ctx, time.Since(started)) }()
	data = output.SanitizeTemplateData(data, mode.IsAppModeProd())
	// In dev mode, reload templates on each request
	if tr.devMode {
		if err := tr.loadTemplates(); err != nil {
			return fmt.Errorf("reload templates: %w", err)
		}
	}

	tr.mu.RLock()
	templateSet, ok := tr.templates[tr.resolveTemplateLanguage(data)]
	if !ok {
		templateSet = tr.templates[tr.defaultLanguage()]
	}
	tmpl, ok := templateSet[name]
	tr.mu.RUnlock()

	if !ok {
		return &TemplateNotFoundError{Name: name}
	}
	if requestTemplate, cloneErr := tmpl.Clone(); cloneErr == nil {
		lang := tr.resolveTemplateLanguage(data)
		page := pageDataValue(data)
		tmpl = requestTemplate.Funcs(template.FuncMap{
			"path": func(value string) string {
				return prefixPagePath(page.BasePath, value)
			},
			"asset": func(value string) string {
				return prefixPagePath(page.BasePath, assetURL(value))
			},
			"formatSearchDate": func(value time.Time) string {
				if value.IsZero() {
					return ""
				}
				return localizedformat.FormatDateInContext(ctx, value, lang)
			},
			"healthTimestamp": func(value string) string {
				return formatHealthTimestampContext(ctx, value, lang)
			},
		})
	}

	var rendered bytes.Buffer
	if err := tmpl.ExecuteTemplate(&rendered, "base", data); err != nil {
		return err
	}
	_, err := io.WriteString(w, indentHTMLResponse(rendered.String()))
	return err
}

func (tr *TemplateRenderer) supportedLanguages() []string {
	if tr.i18nManager == nil {
		return []string{"en"}
	}
	langs := tr.i18nManager.SupportedLanguageCodes()
	if len(langs) == 0 {
		return []string{tr.i18nManager.DefaultLanguage()}
	}
	return langs
}

func (tr *TemplateRenderer) defaultLanguage() string {
	if tr.i18nManager != nil && tr.i18nManager.DefaultLanguage() != "" {
		return tr.i18nManager.DefaultLanguage()
	}
	return "en"
}

func (tr *TemplateRenderer) languageFuncMap(lang string) template.FuncMap {
	if tr.i18nManager == nil {
		return nil
	}
	return tr.i18nManager.TemplateFuncs(lang)
}

func (tr *TemplateRenderer) resolveTemplateLanguage(data interface{}) string {
	if data == nil {
		return tr.defaultLanguage()
	}

	value := reflect.ValueOf(data)
	if !value.IsValid() {
		return tr.defaultLanguage()
	}
	if value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return tr.defaultLanguage()
		}
		value = value.Elem()
	}
	if value.Kind() != reflect.Struct {
		return tr.defaultLanguage()
	}

	if lang := getStringField(value, "Lang"); lang != "" {
		return lang
	}
	if pageData := value.FieldByName("PageData"); pageData.IsValid() && pageData.Kind() == reflect.Struct {
		if lang := getStringField(pageData, "Lang"); lang != "" {
			return lang
		}
	}

	return tr.defaultLanguage()
}

func getStringField(value reflect.Value, field string) string {
	result := value.FieldByName(field)
	if !result.IsValid() || result.Kind() != reflect.String {
		return ""
	}
	return strings.TrimSpace(result.String())
}

// TemplateNotFoundError is returned when a template is not found
type TemplateNotFoundError struct {
	Name string
}

func (e *TemplateNotFoundError) Error() string {
	return "template not found: " + e.Name
}

// StaticFileServer returns an http.Handler for serving static files
func StaticFileServer() http.Handler {
	staticFS, err := fs.Sub(EmbeddedFS, "static")
	if err != nil {
		return http.NotFoundHandler()
	}
	files := http.FileServer(http.FS(staticFS))
	return etagHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path.Clean("/"+r.URL.Path) == "/css/common.css" {
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			data, err := GetStaticFile("css/common.css")
			if err != nil {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
			return
		}
		files.ServeHTTP(w, r)
	}))
}

// staticETags memoizes the per-file ETag, keyed by the cleaned,
// prefix-stripped asset path. Assets are embedded in the binary and cannot
// change while the process runs, so the digest is computed once per path and
// never invalidated - no eviction logic is needed or wanted.
var staticETags sync.Map

// etagHandler adds a content-derived ETag and the 304 conditional-GET check
// that http.FileServer omits. FileServer only understands If-Modified-Since,
// and files reached through an embed.FS carry a zero modification time, so
// that path never fires - every repeat request re-downloads the full asset
// with nothing to revalidate against.
//
// A content hash rather than the build stamp is the correct validator here:
// the stamp would be one value for every file, so a client asking about
// app.css could not be told apart from one asking about app.js.
func etagHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The ETag must be known before delegating, since a 304 replaces the
		// body. Paths that are not readable files (missing assets, directory
		// listings) simply get no ETag and fall through to the normal
		// 404/listing behavior.
		etag, ok := staticETag(r.URL.Path)
		if ok {
			w.Header().Set("ETag", etag)
			if r.URL.Query().Get("v") == buildAssetStamp() {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			if etagMatches(r.Header.Get("If-None-Match"), etag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// staticETag returns the quoted ETag for a static path, computing it on the
// first request. The path is re-cleaned here so "/css/../css/public.css" and
// "/css/public.css" share a single cache entry.
func staticETag(urlPath string) (string, bool) {
	name := strings.TrimPrefix(path.Clean("/"+urlPath), "/")
	if name == "" || name == "." {
		return "", false
	}
	cacheKey := cache.Key("static:etag", name)
	if cached, ok := staticETags.Load(cacheKey); ok {
		return cached.(string), true
	}

	data, err := GetStaticFile(name)
	if err != nil || len(data) == 0 {
		return "", false
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	staticETags.Store(cacheKey, etag)
	return etag, true
}

// GetStaticFile returns the content of a static file
func GetStaticFile(path string) ([]byte, error) {
	data, err := fs.ReadFile(EmbeddedFS, filepath.Join("static", path))
	if err != nil || filepath.ToSlash(path) != "css/common.css" {
		return data, err
	}
	dark := theme.ThemePaletteDark
	light := theme.ThemePaletteLight
	replacer := strings.NewReplacer(
		"__DARK_BACKGROUND__", dark.Background, "__DARK_FOREGROUND__", dark.Foreground,
		"__DARK_PRIMARY__", dark.Primary, "__DARK_SECONDARY__", dark.Secondary,
		"__DARK_ACCENT__", dark.Accent, "__DARK_SUCCESS__", dark.Success,
		"__DARK_WARNING__", dark.Warning, "__DARK_ERROR__", dark.Error,
		"__DARK_INFO__", dark.Info, "__DARK_SURFACE__", dark.Surface,
		"__DARK_SURFACE_ALT__", dark.SurfaceAlt, "__DARK_BORDER__", dark.Border,
		"__DARK_MUTED__", dark.Muted,
		"__LIGHT_BACKGROUND__", light.Background, "__LIGHT_FOREGROUND__", light.Foreground,
		"__LIGHT_PRIMARY__", light.Primary, "__LIGHT_SECONDARY__", light.Secondary,
		"__LIGHT_ACCENT__", light.Accent, "__LIGHT_SUCCESS__", light.Success,
		"__LIGHT_WARNING__", light.Warning, "__LIGHT_ERROR__", light.Error,
		"__LIGHT_INFO__", light.Info, "__LIGHT_SURFACE__", light.Surface,
		"__LIGHT_SURFACE_ALT__", light.SurfaceAlt, "__LIGHT_BORDER__", light.Border,
		"__LIGHT_MUTED__", light.Muted,
	)
	return []byte(replacer.Replace(string(data))), nil
}

// PageData represents common data passed to all page templates.
// Theme is the resolved CSS class ("dark" or "light", never "auto").
// ThemeMode is the user preference ("dark", "light", or "auto").
// Lang and Dir are the html lang/dir attributes (defaults: "en" / "ltr").
type PageData struct {
	Title                   string
	Description             string
	BrandingLogo            string
	BrandingLogoMobile      string
	BrandingFavicon         string
	BrandingFaviconVariants []BrandingFaviconVariant
	APIBasePath             string
	BasePath                string
	Page                    string
	NavigationLinks         []NavigationLink
	// GalleryContexts contains the four explicit theme and direction samples on the debug gallery.
	GalleryContexts          []ComponentGalleryContext
	Theme                    string
	ThemeMode                string
	NextTheme                string
	Lang                     string
	LangName                 string
	LangPinned               bool
	Dir                      string
	AvailableLanguages       []i18n.Language
	Config                   *config.ServerConfig
	Homepage                 api.HomepageResponse
	User                     interface{}
	CSRF                     string
	CSRFToken                string
	Flash                    *FlashMessage
	Data                     interface{}
	Query                    string
	Category                 string
	InstantAnswerCompletions []string
	BuildDate                string
	Announcements            []Announcement
	TorEnabled               bool
	TorStatus                string
	OnionAddress             string
	I2PAddress               string
	OverlayURL               httputil.OverlayURL
	WidgetsEnabled           bool
	MCPEnabled               bool
	EnabledWidgets           []string
	HomepageDataWidgets      map[string]bool
	HomepageWidgetData       map[string]HomepageWidgetData
	CookieConsent            *CookieConsentData
	// DataSold reflects privacy.data.sold — drives dynamic privacy
	// messaging and gates the CCPA "Do Not Sell" opt-out toggle on the privacy
	// page (independent of whether the cookie-consent banner is enabled).
	DataSold bool
	// CCPAOptedOut reflects the ccpa_opt_out request cookie — true when the visitor
	// has opted out of the sale of personal information on this device, so the
	// privacy page renders the opt-in (re-enable) form instead of the opt-out form.
	// Only meaningful when DataSold is true.
	CCPAOptedOut bool
	// HasConsentCookie is true when the request carries a valid cookie_consent cookie
	// — when true the server skips rendering the cookie banner in the template.
	HasConsentCookie   bool
	ConsentPreferences bool
	ConsentAnalytics   bool
	PrivacySignal      string
	// TrackingHTML contains only external tracking tags for this request; inline
	// provider code is fetched from the same-origin /server/tracking.js endpoint.
	TrackingHTML template.HTML
	// TrackingNoscriptHTML is rendered after the toast region and dialogs and
	// before the single closing script when consented Simple Analytics is enabled.
	TrackingNoscriptHTML template.HTML
	OfflineVariant       string
	Extra                map[string]interface{}
	SEO                  SEOPageData
	ServerURL            string
	// RequestPath is the current request's path+query, used to redirect the browser
	// back to the same page after a no-JS form POST (e.g. the header theme-switch form).
	RequestPath string
	PrefsQuery  string
	Prefs       GeneralPrefs
}

type NavigationLink struct {
	URL            string
	TranslationKey string
	Current        bool
}

// ComponentGalleryContext describes one theme and direction sample in the debug gallery.
type ComponentGalleryContext struct {
	// Theme is the explicit theme applied to the sample wrapper.
	Theme string
	// Dir is the text direction applied to the sample wrapper.
	Dir string
	// IDPrefix keeps IDs and control names unique across rendered samples.
	IDPrefix string
}

type BrandingFaviconVariant struct {
	URL  string
	Size string
	Type string
}

// SEOMetaTag stores one additional configured name-based SEO meta tag.
type SEOMetaTag struct {
	Name    string
	Content string
}

// SEOVerificationMetaTag contains a validated site-verification meta tag.
type SEOVerificationMetaTag struct {
	Name     string
	Property string
	Content  string
}

type SEOPageData struct {
	Title             string
	Description       string
	Keywords          string
	Author            string
	Robots            string
	CanonicalURL      string
	TitleSeparator    string
	OpenGraphEnabled  bool
	RuntimeCSSEnabled bool
	RuntimeCSSVersion string
	ThemeCSSVersion   string
	CustomCSSEnabled  bool
	CustomCSSVersion  string
	OpenGraphType     string
	OpenGraphSiteName string
	OpenGraphImage    string
	TwitterEnabled    bool
	TwitterCard       string
	TwitterSite       string
	TwitterCreator    string
	MetaTags          []SEOMetaTag
	VerificationTags  []SEOVerificationMetaTag
	StructuredData    template.JS
}

// GeneralPrefs holds server-rendered appearance, search, and UI preferences,
// including the user's bounded custom stylesheet.
// resolved from server-side cookies, so the preferences page can render the
// correct selected/checked state without requiring JavaScript.
type GeneralPrefs struct {
	Theme             string
	FontSize          string
	ResultsDensity    string
	AccentColor       string
	CustomCSS         string
	DefaultCategory   string
	SafeSearch        string
	Units             string
	WeatherUnits      string
	ResultsPerPage    string
	NewTab            bool
	KeyboardShortcuts bool
	SaveHistory       bool
	VideoPreviews     bool
}

// ErrorPageData extends PageData with error-specific fields.
// ErrorDetails contains dev-only technical information; omitted in production.
type ErrorPageData struct {
	PageData
	StatusCode   int
	StatusText   string
	Message      string
	ErrorDetails string
}

// SearchPageData extends PageData with search-specific fields
type SearchPageData struct {
	PageData
	Query           string
	Category        string
	Results         interface{}
	TotalResults    int
	SearchTime      float64
	Engines         []string
	PerPage         int
	SafeSearch      int
	Language        string
	Region          string
	TimeRange       string
	TimeFrom        string
	TimeTo          string
	FilterQuery     string
	FilterFields    []SearchFilterField
	Pagination      *Pagination
	RelatedSearches []string
	Error           string
	InstantAnswer   interface{}
}

// SearchFilterField is one repeated or scalar filter preserved by a new query.
type SearchFilterField struct {
	Name  string
	Value string
}

// HealthPageData extends PageData with health-specific fields
type HealthPageData struct {
	PageData
	Health                        *HealthResponse
	MaintenanceSinceDisplay       string
	SelfHealingLastAttemptDisplay string
	SelfHealingNextAttemptDisplay string
	BuildDateDisplay              string
	TimestampDisplay              string
}

// HealthResponse represents health check information per AI.md PART 13.
// All fields use canonical order: project, status, version, build, runtime,
// features, checks, stats.
type HealthResponse struct {
	// 1. Project identification (PART 16: branding config)
	Project ProjectInfo `json:"project"`
	// 2. Overall status
	Status          string           `json:"status"`
	PendingRestart  bool             `json:"pending_restart,omitempty"`
	RestartReason   []string         `json:"restart_reason,omitempty"`
	DegradedReasons []string         `json:"degraded_reasons,omitempty"`
	Maintenance     *MaintenanceInfo `json:"maintenance,omitempty"`
	// 3. Version & build info (PART 7)
	Version   string    `json:"version"`
	GoVersion string    `json:"go_version"`
	Build     BuildInfo `json:"build"`
	// 4. Runtime info (PART 6)
	Uptime     string    `json:"uptime"`
	Mode       string    `json:"mode"`
	DBType     string    `json:"db_type"`
	DBLocality string    `json:"db_locality"`
	Timestamp  time.Time `json:"timestamp"`
	// 5. Features - PUBLIC only (PARTS 19, 31)
	Features FeaturesInfo `json:"features"`
	// 6. Component health checks
	Checks ChecksInfo `json:"checks"`
	// 7. Statistics (public-safe aggregates)
	Stats StatsInfo `json:"stats"`
}

// MaintenanceInfo is present only while the server status is maintenance.
type MaintenanceInfo struct {
	Reason      string          `json:"reason"`
	Message     string          `json:"message"`
	Since       string          `json:"since"`
	SelfHealing SelfHealingInfo `json:"self_healing"`
}

// SelfHealingInfo reports the state of automatic recovery attempts.
type SelfHealingInfo struct {
	Enabled     bool    `json:"enabled"`
	Exhausted   bool    `json:"exhausted"`
	Attempts    int     `json:"attempts"`
	LastAttempt *string `json:"last_attempt"`
	NextAttempt *string `json:"next_attempt"`
}

// MarshalJSON fixes health output to the canonical struct field order in PART 13.
func (health HealthResponse) MarshalJSON() ([]byte, error) {
	type orderedHealth HealthResponse
	return json.Marshal(orderedHealth(health))
}

// ProjectInfo represents project identification per AI.md PART 13.
// Name maps to branding.title; Tagline is the short slogan.
type ProjectInfo struct {
	Name        string `json:"name"`
	Tagline     string `json:"tagline"`
	Description string `json:"description"`
}

// BuildInfo represents build information per AI.md PART 13.
// Fields are "commit" and "date" per spec.
type BuildInfo struct {
	Commit string `json:"commit"`
	Date   string `json:"date"`
}

// FeaturesInfo represents PUBLIC feature status per AI.md PART 13.
type FeaturesInfo struct {
	Tor      TorInfo             `json:"tor"`
	I2P      I2PInfo             `json:"i2p"`
	GeoIP    string              `json:"geoip"`
	Cache    CacheFeatureInfo    `json:"cache"`
	Database DatabaseFeatureInfo `json:"database"`
}

type DatabaseFeatureInfo struct {
	Fallback bool `json:"fallback"`
}

// CacheFeatureInfo reports that rate counters are using the local fallback.
type CacheFeatureInfo struct {
	Fallback bool `json:"fallback"`
}

// TorInfo represents Tor hidden service status per AI.md PART 13.
type TorInfo struct {
	Enabled  bool   `json:"enabled"`
	Running  bool   `json:"running"`
	State    string `json:"state"`
	Status   string `json:"status"`
	Hostname string `json:"hostname"`
}

// I2PInfo represents I2P eepsite status per AI.md PART 13 / PART 31.2.
// OPT-IN feature; disabled by default.
type I2PInfo struct {
	Enabled  bool   `json:"enabled"`
	Running  bool   `json:"running"`
	Status   string `json:"status"`
	State    string `json:"state"`
	Hostname string `json:"hostname"`
	Provider string `json:"provider"`
}

// ChecksInfo represents component health per AI.md PART 13.
// Values are "ok" or "error" (or "disabled" when component not configured).
type ChecksInfo struct {
	Database  string         `json:"database"`
	Cache     string         `json:"cache"`
	Disk      string         `json:"disk"`
	Scheduler string         `json:"scheduler"`
	Tor       string         `json:"tor,omitempty"`
	I2P       string         `json:"i2p,omitempty"`
	Extra     []health.Check `json:"-"`
}

func (checks ChecksInfo) MarshalJSON() ([]byte, error) {
	type ordered ChecksInfo
	base, err := json.Marshal(ordered(checks))
	if err != nil {
		return nil, err
	}
	fields := make([]health.Field, 0, len(checks.Extra))
	for _, check := range checks.Extra {
		fields = append(fields, health.Field{Key: check.Key, Value: check.Status})
	}
	return health.AppendFields(base, fields)
}

// StatsInfo represents public-safe aggregate statistics per AI.md PART 13.
type StatsInfo struct {
	RequestsTotal int64         `json:"requests_total"`
	Requests24h   int64         `json:"requests_24h"`
	ActiveConns   int           `json:"active_connections"`
	Extra         []health.Stat `json:"-"`
}

func (stats StatsInfo) MarshalJSON() ([]byte, error) {
	type ordered StatsInfo
	base, err := json.Marshal(ordered(stats))
	if err != nil {
		return nil, err
	}
	fields := make([]health.Field, 0, len(stats.Extra))
	for _, stat := range stats.Extra {
		fields = append(fields, health.Field{Key: stat.Key, Value: stat.Value})
	}
	return health.AppendFields(base, fields)
}

// Pagination represents pagination information
type Pagination struct {
	CurrentPage int
	TotalPages  int
	HasPrev     bool
	HasNext     bool
	PrevPage    int
	NextPage    int
	Pages       []int
}

// ContactPageData extends PageData with contact form fields.
// SecurityMode and the fields below it support the coordinated-disclosure
// pipeline's "/server/contact?security_id={id}" mode switch per AI.md
// PART 11 — populated only when a valid rotating security_id was supplied.
type ContactPageData struct {
	PageData
	ContactType     string
	ContactChooser  bool
	ContactFQDN     string
	ContactSent     bool
	ContactError    string
	CaptchaID       string
	CaptchaQuestion string
	CaptchaRequired bool
	CaptchaExternal bool
	CaptchaLocal    bool
	CaptchaProvider string
	CaptchaSiteKey  string
	FormToken       string
	ReviewMode      bool
	ReviewType      string
	ReviewEmail     string
	ReviewSubject   string
	ReviewToken     string
	ConfirmAfter    int
	ReviewFields    map[string]string

	// SecurityMode is true when a valid security_id switched the form into
	// coordinated-disclosure (vulnerability report) mode.
	SecurityMode bool
	// SecurityID is the validated rotating token, echoed back as a hidden
	// field so the POST can re-validate it server-side.
	SecurityID string
	// TrackingID is shown on the post-submit confirmation in security mode.
	TrackingID string

	// Repopulation fields for the security-mode form, per AI.md PART 11
	// "Security-mode form fields" table.
	ResearcherGPG      string
	AffectedComponent  string
	AffectedEndpoint   string
	Severity           string
	Summary            string
	StepsToReproduce   string
	Impact             string
	SuggestedFix       string
	CVERequested       bool
	DisclosureDays     int
	CreditPreference   string
	CreditName         string
	CreditHandle       string
	AgreedToDisclosure bool

	// Hidden auto-filled fields, per AI.md PART 11 "Security-mode form
	// fields" table.
	AppVersion       string
	CommitHash       string
	Timestamp        string
	RequestUserAgent string
}

// FlashMessage represents a flash message
type FlashMessage struct {
	Type    string
	Message string
}

// Announcement represents a site announcement (local type for templates)
type Announcement struct {
	ID          string
	Type        string
	Title       string
	Message     string
	Dismissible bool
}

// CookieConsentData represents cookie consent popup data
type CookieConsentData struct {
	Enabled         bool
	Message         string
	PolicyText      string
	PolicyURL       string
	DeclineText     string
	AcceptText      string
	ShowPreferences bool
	PreferencesText string
	// DataSold reflects privacy.data.sold — true if user data may be sold
	DataSold bool

	// CCPAOptedOut reflects the ccpa_opt_out request cookie — true when the visitor
	// has exercised the CCPA "Do Not Sell" opt-out. Drives which toggle state the
	// privacy page renders. Only meaningful when DataSold is true.
	CCPAOptedOut bool
}

// NewPageData creates a new PageData with defaults
func NewPageData(cfg *config.ServerConfig, title, page string) *PageData {
	if cfg == nil {
		cfg = config.DefaultServerConfig()
	}
	pd := &PageData{
		Title:              title,
		Description:        cfg.Server.Description,
		BrandingLogo:       assetURL("/static/images/logo.svg"),
		BrandingLogoMobile: assetURL("/static/images/logo.svg"),
		APIBasePath:        api.APIBasePath(),
		Page:               page,
		NavigationLinks:    publicNavigationLinks(page),
		Theme:              "dark",
		Lang:               "en",
		Dir:                "ltr",
		Config:             cfg,
		BuildDate:          version.HealthBuildDate(),
	}

	// Populate active announcements from config
	if cfg.Web.Announcements.Enabled {
		active := cfg.Web.Announcements.ActiveAnnouncements()
		for _, a := range active {
			pd.Announcements = append(pd.Announcements, Announcement{
				ID:          a.ID,
				Type:        a.Type,
				Title:       a.Title,
				Message:     a.Message,
				Dismissible: a.Dismissible,
			})
		}
	}

	// privacy.data.sold drives dynamic privacy messaging and gates the
	// CCPA opt-out toggle; surfaced on PageData for the privacy page.
	dataSold := cfg.Privacy.Data.Sold
	pd.DataSold = dataSold

	// Cookie consent is always enabled per AI.md PART 16 and uses the canonical
	// privacy configuration for its message and policy link.
	consent := cfg.Privacy.Consent
	message := cfg.Privacy.ConsentMessage()
	pd.CookieConsent = &CookieConsentData{
		Enabled:         true,
		Message:         message,
		PolicyText:      consent.PolicyText,
		PolicyURL:       consent.PolicyURL,
		DeclineText:     consent.ButtonsDecline,
		AcceptText:      consent.ButtonsAccept,
		ShowPreferences: consent.ShowPreferences,
		PreferencesText: consent.PreferencesText,
		DataSold:        dataSold,
	}

	return pd
}

func publicNavigationLinks(page string) []NavigationLink {
	if page == "home" {
		return []NavigationLink{}
	}
	return []NavigationLink{{URL: "/", TranslationKey: "nav.home"}}
}

func formatSearchFileSize(size int64) string {
	if size <= 0 {
		return ""
	}
	return formatLocalizedSize(size, "en", nil)
}

func formatSearchDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02")
}

// knownWidgetTypes is the set of valid widget type identifiers.
var knownWidgetTypes = map[string]bool{
	"clock": true, "weather": true, "quicklinks": true, "calculator": true,
	"notes": true, "calendar": true, "converter": true, "news": true,
	"stocks": true, "crypto": true, "sports": true, "rss": true,
	"currency": true, "timezone": true, "translate": true, "wikipedia": true,
	"tracking": true, "nutrition": true, "qrcode": true, "timer": true,
	"lorem": true, "dictionary": true, "ipaddress": true, "colorpicker": true,
}

// widgetCookieName is the HTTP cookie that stores the user's enabled widget list.
const widgetCookieName = "search_widgets"

// widgetCookieMaxAge is the cookie lifetime in seconds (1 year).
const widgetCookieMaxAge = 31536000

// widgetI18nKey returns the i18n translation key for a widget type.
func widgetI18nKey(widgetType string) string {
	keys := map[string]string{
		"clock":       "widgets.clock",
		"calculator":  "widgets.calculator",
		"calendar":    "widgets.calendar",
		"converter":   "widgets.unit_converter",
		"weather":     "widgets.weather",
		"news":        "search.categories.news",
		"stocks":      "widgets_ui.widget_name_stocks",
		"crypto":      "widgets_ui.widget_name_crypto",
		"sports":      "widgets_ui.widget_name_sports",
		"rss":         "widgets_ui.widget_name_rss",
		"quicklinks":  "widgets_ui.widget_name_quicklinks",
		"notes":       "widgets_ui.widget_name_notes",
		"colorpicker": "widgets.color_picker",
		"currency":    "widgets.currency",
		"timer":       "widgets.timer",
		"dictionary":  "widgets.dictionary",
		"ipaddress":   "widgets.ip_address",
		"timezone":    "widgets_ui.widget_name_timezone",
		"translate":   "widgets_ui.widget_name_translate",
		"wikipedia":   "widgets_ui.widget_name_wikipedia",
		"tracking":    "widgets_ui.widget_name_tracking",
		"nutrition":   "widgets_ui.widget_name_nutrition",
		"qrcode":      "widgets_ui.widget_name_qrcode",
		"lorem":       "widgets_ui.widget_name_lorem",
	}
	if key, ok := keys[widgetType]; ok {
		return key
	}
	return "widgets." + widgetType
}

// widgetIconForType returns the emoji icon for a widget type.
func widgetIconForType(widgetType string) string {
	icons := map[string]string{
		"clock":       "🕐",
		"calculator":  "🔢",
		"calendar":    "📅",
		"converter":   "🔄",
		"weather":     "🌤️",
		"news":        "📰",
		"stocks":      "📈",
		"crypto":      "💰",
		"sports":      "⚽",
		"rss":         "📡",
		"quicklinks":  "🔗",
		"notes":       "📝",
		"colorpicker": "🎨",
		"currency":    "💱",
		"timezone":    "🕰️",
		"translate":   "🌐",
		"wikipedia":   "📚",
		"tracking":    "📦",
		"nutrition":   "🥗",
		"qrcode":      "🔲",
		"timer":       "⏱️",
		"lorem":       "📄",
		"dictionary":  "📖",
		"ipaddress":   "🌐",
	}
	if icon, ok := icons[widgetType]; ok {
		return icon
	}
	return "🔧"
}

// widgetCookieDisabledValue is the sentinel cookie value that means the user
// explicitly saved an empty widget selection (disable all widgets on the
// homepage). This is distinct from the cookie being absent entirely, which
// means the user has never configured widgets and defaults should apply.
const widgetCookieDisabledValue = "none"

// parseWidgetCookie reads the search_widgets cookie and returns validated widget types.
// Returns nil if the cookie is absent (caller should fall back to defaults).
// Returns a non-nil empty slice if the user explicitly disabled all widgets.
func parseWidgetCookie(r *http.Request) []string {
	if isPrivacyOptOut(r) {
		return nil
	}
	c, err := r.Cookie(widgetCookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	if c.Value == widgetCookieDisabledValue {
		return []string{}
	}
	var result []string
	for _, wt := range strings.Split(c.Value, ",") {
		wt = strings.TrimSpace(wt)
		if wt != "" && knownWidgetTypes[wt] {
			result = append(result, wt)
		}
	}
	if result == nil {
		return nil
	}
	return result
}

func markdownToHTML(source string) template.HTML {
	var rendered bytes.Buffer
	if err := goldmark.New(goldmark.WithExtensions(extension.Table)).Convert([]byte(source), &rendered); err != nil {
		return template.HTML(template.HTMLEscapeString(source))
	}
	safe := markdownHTMLPolicy.SanitizeBytes(rendered.Bytes())
	linked, err := addMarkdownLinkRel(safe)
	if err != nil {
		return template.HTML(template.HTMLEscapeString(source))
	}
	normalized, err := demoteDirectContentHeadings(string(linked), "")
	if err != nil {
		return template.HTML(string(safe))
	}
	return template.HTML(markdownHTMLPolicy.Sanitize(normalized))
}

var markdownHTMLPolicy = newMarkdownHTMLPolicy()

func newMarkdownHTMLPolicy() *bluemonday.Policy {
	policy := bluemonday.NewPolicy()
	policy.AllowElements(
		"a", "blockquote", "br", "code", "del", "em", "h1", "h2", "h3", "h4", "h5", "h6",
		"hr", "li", "ol", "p", "pre", "strong", "table", "tbody", "td", "th", "thead", "tr", "ul",
	)
	policy.AllowAttrs("href", "title", "rel").OnElements("a")
	policy.AllowAttrs("class").Matching(regexp.MustCompile(`^language-[A-Za-z0-9_+-]+$`)).OnElements("code")
	policy.RequireParseableURLs(true)
	policy.AllowRelativeURLs(true)
	policy.AllowURLSchemes("http", "https")
	return policy
}

func addMarkdownLinkRel(source []byte) ([]byte, error) {
	context := &xhtml.Node{Type: xhtml.ElementNode, DataAtom: atom.Div, Data: "div"}
	nodes, err := xhtml.ParseFragment(bytes.NewReader(source), context)
	if err != nil {
		return nil, err
	}
	var visit func(*xhtml.Node)
	visit = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode && node.Data == "a" {
			for index := range node.Attr {
				if node.Attr[index].Key != "href" {
					continue
				}
				parsed, parseErr := url.Parse(strings.TrimSpace(node.Attr[index].Val))
				if parseErr == nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https") {
					node.Attr = append(node.Attr, xhtml.Attribute{Key: "rel", Val: "noopener noreferrer nofollow ugc"})
				}
				break
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	var output bytes.Buffer
	for _, node := range nodes {
		visit(node)
		if err := xhtml.Render(&output, node); err != nil {
			return nil, err
		}
	}
	return output.Bytes(), nil
}
