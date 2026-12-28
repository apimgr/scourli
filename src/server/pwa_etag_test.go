package server

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestSecurityHeadersExposeBuildStampOnAPIResponses(t *testing.T) {
	middleware := NewMiddleware(&config.ServerConfig{}, nil)
	handler := middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/search", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if got := response.Header().Get("X-Build"); got != buildAssetStamp() {
		t.Fatalf("X-Build = %q, want %q", got, buildAssetStamp())
	}
}

func TestPWAIconAssetsMatchManifest(t *testing.T) {
	t.Parallel()

	manifestData, err := GetStaticFile("manifest.json")
	if err != nil {
		t.Fatalf("GetStaticFile(manifest.json): %v", err)
	}
	var manifest struct {
		Icons []struct {
			Src     string `json:"src"`
			Sizes   string `json:"sizes"`
			Type    string `json:"type"`
			Purpose string `json:"purpose"`
		} `json:"icons"`
		Shortcuts []struct {
			Icons []struct {
				Src   string `json:"src"`
				Sizes string `json:"sizes"`
			} `json:"icons"`
		} `json:"shortcuts"`
	}
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if len(manifest.Icons) == 0 {
		t.Fatal("manifest has no app icons")
	}
	for _, icon := range manifest.Icons {
		path := strings.TrimPrefix(icon.Src, "/static/")
		data, err := GetStaticFile(path)
		if err != nil {
			t.Errorf("manifest icon %q is unavailable: %v", icon.Src, err)
			continue
		}
		switch icon.Type {
		case "image/png":
			config, err := png.DecodeConfig(bytes.NewReader(data))
			if err != nil {
				t.Errorf("decode %s: %v", icon.Src, err)
				continue
			}
			want := strings.Split(icon.Sizes, "x")
			if len(want) != 2 {
				t.Errorf("manifest PNG size %q is invalid", icon.Sizes)
				continue
			}
			width, widthErr := strconv.Atoi(want[0])
			height, heightErr := strconv.Atoi(want[1])
			if widthErr != nil || heightErr != nil || config.Width != width || config.Height != height {
				t.Errorf("%s dimensions = %dx%d, manifest says %s", icon.Src, config.Width, config.Height, icon.Sizes)
			}
		case "image/svg+xml":
			decoder := xml.NewDecoder(bytes.NewReader(data))
			foundViewBox := false
			for {
				token, err := decoder.Token()
				if err != nil {
					if err != io.EOF {
						t.Errorf("parse %s: %v", icon.Src, err)
					}
					break
				}
				start, ok := token.(xml.StartElement)
				if !ok {
					continue
				}
				if start.Name.Local == "image" || start.Name.Local == "script" {
					t.Errorf("%s contains forbidden <%s>", icon.Src, start.Name.Local)
				}
				for _, attr := range start.Attr {
					if start.Name.Local == "svg" && attr.Name.Local == "viewBox" && attr.Value == "0 0 512 512" {
						foundViewBox = true
					}
					if attr.Name.Local == "href" && !strings.HasPrefix(attr.Value, "#") {
						t.Errorf("%s contains an external href", icon.Src)
					}
				}
			}
			if !foundViewBox {
				t.Errorf("%s is missing the expected SVG viewBox", icon.Src)
			}
		default:
			t.Errorf("manifest icon %s has unsupported test type %s", icon.Src, icon.Type)
		}
		if icon.Purpose == "maskable" && !strings.Contains(icon.Src, "icon-maskable-") {
			t.Errorf("maskable icon points to non-maskable asset %s", icon.Src)
		}
	}
	if len(manifest.Shortcuts) == 0 || len(manifest.Shortcuts[0].Icons) == 0 {
		t.Fatal("manifest Preferences shortcut has no icon")
	}
	shortcutIcon := manifest.Shortcuts[0].Icons[0]
	shortcutData, err := GetStaticFile(strings.TrimPrefix(shortcutIcon.Src, "/static/"))
	if err != nil {
		t.Fatalf("Preferences shortcut icon %q is unavailable: %v", shortcutIcon.Src, err)
	}
	shortcutConfig, err := png.DecodeConfig(bytes.NewReader(shortcutData))
	if err != nil {
		t.Fatalf("decode Preferences shortcut icon: %v", err)
	}
	if shortcutConfig.Width != 96 || shortcutConfig.Height != 96 || shortcutIcon.Sizes != "96x96" {
		t.Errorf("Preferences shortcut icon is %dx%d with manifest size %s, want 96x96", shortcutConfig.Width, shortcutConfig.Height, shortcutIcon.Sizes)
	}

	ico, err := GetStaticFile("images/favicon.ico")
	if err != nil {
		t.Fatalf("GetStaticFile(images/favicon.ico): %v", err)
	}
	if len(ico) < 22 || binary.LittleEndian.Uint16(ico[0:2]) != 0 || binary.LittleEndian.Uint16(ico[2:4]) != 1 || binary.LittleEndian.Uint16(ico[4:6]) != 3 {
		t.Errorf("favicon.ico does not contain the expected three-size icon directory")
	}
	worker, err := GetStaticFile("sw.js")
	if err != nil {
		t.Fatalf("GetStaticFile(sw.js): %v", err)
	}
	if !strings.Contains(string(worker), "'/static/images/favicon.ico?v=__CACHE_VERSION__'") {
		t.Error("service worker does not precache favicon.ico")
	}
	if !strings.Contains(string(worker), "'/static/icons/shortcut-preferences.png?v=__CACHE_VERSION__'") {
		t.Error("service worker does not precache the Preferences shortcut icon")
	}
}

func TestRootFaviconServesEmbeddedIcon(t *testing.T) {
	want, err := GetStaticFile("images/favicon.ico")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(method, "/favicon.ico", nil)
		server.handleFavicon(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Errorf("%s /favicon.ico status = %d, want %d", method, recorder.Code, http.StatusOK)
		}
		if got := recorder.Header().Get("Content-Type"); got != "image/x-icon" {
			t.Errorf("%s /favicon.ico Content-Type = %q", method, got)
		}
		if got := recorder.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s /favicon.ico Cache-Control = %q, want no-cache", method, got)
		}
		if got := recorder.Header().Get("ETag"); got == "" {
			t.Errorf("%s /favicon.ico is missing an ETag", method)
		}
		if method == http.MethodGet && !bytes.Equal(recorder.Body.Bytes(), want) {
			t.Error("GET /favicon.ico did not serve the embedded favicon")
		}
		if method == http.MethodHead && recorder.Body.Len() != 0 {
			t.Error("HEAD /favicon.ico returned a response body")
		}
	}
	first := httptest.NewRecorder()
	server.handleFavicon(first, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
	conditional := httptest.NewRequest(http.MethodGet, "/favicon.ico", nil)
	conditional.Header.Set("If-None-Match", first.Header().Get("ETag"))
	second := httptest.NewRecorder()
	server.handleFavicon(second, conditional)
	if second.Code != http.StatusNotModified || second.Body.Len() != 0 {
		t.Errorf("conditional favicon response = %d with %d body bytes, want 304 without body", second.Code, second.Body.Len())
	}
}

func TestHTMLResponsesUseBuildScopedETagWithoutReplacingPrivatePolicy(t *testing.T) {
	for _, cacheControl := range []string{"", "private, no-store"} {
		render := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if cacheControl != "" {
				w.Header().Set("Cache-Control", cacheControl)
			}
			_, _ = w.Write([]byte("<html>page</html>"))
		})
		wrapped := HTMLCacheHeaders(render)
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept", "text/html")
		first := httptest.NewRecorder()
		wrapped.ServeHTTP(first, r)

		wantCacheControl := cacheControl
		if wantCacheControl == "" {
			wantCacheControl = "no-store"
		}
		if got := first.Header().Get("Cache-Control"); got != wantCacheControl {
			t.Errorf("Cache-Control = %q, want %q", got, wantCacheControl)
		}
		etag := first.Header().Get("ETag")
		if !strings.Contains(etag, buildAssetStamp()) {
			t.Fatalf("ETag %q does not include build stamp %q", etag, buildAssetStamp())
		}

		conditional := httptest.NewRequest(http.MethodGet, "/", nil)
		conditional.Header.Set("Accept", "text/html")
		conditional.Header.Set("If-None-Match", "W/"+etag)
		second := httptest.NewRecorder()
		wrapped.ServeHTTP(second, conditional)
		if second.Code != http.StatusNotModified || second.Body.Len() != 0 {
			t.Errorf("conditional response = %d with %d body bytes, want empty 304", second.Code, second.Body.Len())
		}
	}
}

func TestHTMLCacheMiddlewareLeavesNonHTMLResponsesAlone(t *testing.T) {
	handler := HTMLCacheHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	r := httptest.NewRequest(http.MethodGet, "/api", nil)
	r.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Header().Get("Cache-Control") != "" || w.Header().Get("ETag") != "" {
		t.Errorf("non-HTML headers were changed: Cache-Control=%q ETag=%q", w.Header().Get("Cache-Control"), w.Header().Get("ETag"))
	}
}

func TestHTMLCacheMiddlewareAppliesWithoutHTMLAcceptHeader(t *testing.T) {
	handler := HTMLCacheHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><html><body>page</body></html>"))
	}))
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "*/*")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
	}
	if response.Header().Get("ETag") == "" {
		t.Error("HTML response without an HTML Accept value must still receive an ETag")
	}
}

func TestHTMLOfflineCacheHeaderOnlyMarksPublicInformationalPages(t *testing.T) {
	for _, tc := range []struct {
		name      string
		path      string
		cookie    *http.Cookie
		language  string
		variant   string
		wantCache bool
	}{
		{name: "public about page", path: "/server/about", wantCache: true},
		{name: "csrf cookie is permitted", path: "/server/about", cookie: &http.Cookie{Name: "csrf_token", Value: "csrf"}, wantCache: true},
		{name: "build marker is permitted", path: "/server/about", cookie: &http.Cookie{Name: "scourli_build", Value: "build"}, wantCache: true},
		{name: "language cookie uses a variant cache key", path: "/server/about", cookie: &http.Cookie{Name: "lang", Value: "fr"}, wantCache: true},
		{name: "theme cookie uses a variant cache key", path: "/server/about", cookie: &http.Cookie{Name: "theme", Value: "light"}, wantCache: true},
		{name: "font preference varies body", path: "/server/about", cookie: &http.Cookie{Name: "search_pref_font_size", Value: "large"}},
		{name: "consent cookie uses a variant cache key", path: "/server/about", cookie: &http.Cookie{Name: "cookie_consent", Value: "accepted"}, wantCache: true},
		{name: "ccpa cookie varies body", path: "/server/privacy", cookie: &http.Cookie{Name: "ccpa_opt_out", Value: "true"}},
		{name: "language header uses a variant cache key", path: "/server/about", language: "fr,en;q=0.8", wantCache: true},
		{name: "invalid variant cannot be cached", path: "/server/about", variant: "dark.en.invalid/variant"},
		{name: "search form page", path: "/search"},
		{name: "contact form page", path: "/server/contact"},
		{name: "owner token page", path: "/server/about", cookie: &http.Cookie{Name: ownerTokenCookie, Value: "owner-token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := HTMLCacheHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				variant := tc.variant
				if variant == "" {
					variant = "dark.en.unset"
				}
				w.Header().Set("X-Offline-Variant", variant)
				_, _ = w.Write([]byte("<!doctype html><html><head><meta name=\"offline-variant\" content=\"" + variant + "\"></head><body>page</body></html>"))
			}))
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Accept", "text/html")
			if tc.language != "" {
				req.Header.Set("Accept-Language", tc.language)
			}
			if tc.cookie != nil {
				req.AddCookie(tc.cookie)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			got := response.Header().Get("X-Offline-Cache") == "public"
			if got != tc.wantCache {
				t.Errorf("X-Offline-Cache public = %v, want %v", got, tc.wantCache)
			}
			wantVariant := ""
			if tc.wantCache {
				wantVariant = "dark.en.unset"
			}
			if tc.variant != "" && !tc.wantCache {
				wantVariant = ""
			}
			if got := response.Header().Get("X-Offline-Variant"); got != wantVariant {
				t.Errorf("X-Offline-Variant = %q, want %q", got, wantVariant)
			}
			if tc.wantCache {
				vary := strings.ToLower(response.Header().Get("Vary"))
				if !strings.Contains(vary, "cookie") || !strings.Contains(vary, "accept-language") {
					t.Errorf("Vary = %q, want Cookie and Accept-Language", response.Header().Get("Vary"))
				}
			} else if response.Header().Get("Vary") != "" {
				t.Errorf("private or uncacheable response has Vary = %q", response.Header().Get("Vary"))
			}
		})
	}
}

func TestOfflineVariantEncodesRenderedThemeLanguageAndConsent(t *testing.T) {
	tests := []struct {
		name                               string
		theme, language                    string
		hasConsent, preferences, analytics bool
		want                               string
	}{
		{name: "default rendering", theme: "dark", language: "en", want: "dark.en.unset"},
		{name: "consented preferences", theme: "light", language: "fr", hasConsent: true, preferences: true, want: "light.fr.p1a0"},
		{name: "consented analytics", theme: "auto", language: "zh", hasConsent: true, analytics: true, want: "auto.zh.p0a1"},
		{name: "unsafe components are removed", theme: "Light / auto", language: "fr-CA;q=1", want: "lightauto.fr-caq1.unset"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := offlineVariant(test.theme, test.language, test.hasConsent, test.preferences, test.analytics)
			if got != test.want {
				t.Errorf("offlineVariant() = %q, want %q", got, test.want)
			}
			if !validOfflineVariant(got) {
				t.Errorf("offlineVariant() returned unsafe value %q", got)
			}
		})
	}
}

func TestHTMLBuildStampCookiePurgesOnlyTopLevelStaleNavigation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		destination string
		mode        string
		status      int
		wantPurge   bool
		wantCookie  bool
	}{
		{name: "legacy browser", status: http.StatusOK, wantPurge: true, wantCookie: true},
		{name: "top level navigation", destination: "document", mode: "navigate", status: http.StatusOK, wantPurge: true, wantCookie: true},
		{name: "iframe", destination: "iframe", mode: "navigate", status: http.StatusOK},
		{name: "fetch", destination: "empty", mode: "cors", status: http.StatusOK},
		{name: "not found", destination: "document", mode: "navigate", status: http.StatusNotFound},
		{name: "not modified", destination: "document", mode: "navigate", status: http.StatusNotModified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := HTMLCacheHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("<html>page</html>"))
			}))
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Accept", "text/html")
			r.AddCookie(&http.Cookie{Name: "scourli_build", Value: "old-build"})
			if tc.destination != "" {
				r.Header.Set("Sec-Fetch-Dest", tc.destination)
				r.Header.Set("Sec-Fetch-Mode", tc.mode)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if got := w.Header().Get("Clear-Site-Data"); (got != "") != tc.wantPurge {
				t.Errorf("Clear-Site-Data = %q, want purge %v", got, tc.wantPurge)
			}
			cookies := w.Result().Cookies()
			if tc.wantCookie {
				if len(cookies) == 0 || cookies[0].Name != "scourli_build" || cookies[0].Value != buildAssetStamp() || !cookies[0].Secure {
					t.Errorf("build stamp cookie = %#v, want secure current-build cookie", cookies)
				}
			} else if len(cookies) != 0 {
				t.Errorf("build stamp cookies = %#v, want none outside successful top-level navigation", cookies)
			}
		})
	}
}

func TestHTMLCacheMiddlewareRetainsHeadersWhenResponseExceedsBufferLimit(t *testing.T) {
	handler := HTMLCacheHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html>" + strings.Repeat("x", maxHTMLResponseBuffer)))
	}))
	r := httptest.NewRequest(http.MethodGet, "/large", nil)
	r.Header.Set("Accept", "text/html")
	r.Header.Set("If-None-Match", `"html-`+buildAssetStamp()+`"`)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("large conditional response status = %d, want 200 because the streaming validator cannot prove body equality", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("large HTML Cache-Control = %q, want no-store", got)
	}
	if got := w.Header().Get("ETag"); got != `"html-`+buildAssetStamp()+`"` {
		t.Errorf("large HTML ETag = %q, want build-scoped validator", got)
	}
}

// TestPWAAssetsAreRevalidatedNotCached pins AI.md line 13270: /sw.js and
// /manifest.json are "no-cache + ETag", never long-cached. The failure this
// catches is a browser holding a day-old manifest after a release changed the
// app name or icon set - the app installs, but looks like the previous build.
func TestPWAAssetsAreRevalidatedNotCached(t *testing.T) {
	s := &Server{}

	tests := []struct {
		name        string
		handler     http.HandlerFunc
		path        string
		contentType string
	}{
		{"service worker", s.handleServiceWorker, "/sw.js", "application/javascript"},
		{"manifest", s.handleManifest, "/manifest.json", "application/manifest+json"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := serveOnce(tt.handler, tt.path)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", w.Code)
			}
			if got := w.Header().Get("Cache-Control"); got != "no-cache" {
				t.Errorf("Cache-Control = %q, want %q", got, "no-cache")
			}
			if w.Header().Get("ETag") == "" {
				t.Error("ETag is empty; the client has nothing to revalidate against")
			}
			if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, tt.contentType) {
				t.Errorf("Content-Type = %q, want it to mention %q", ct, tt.contentType)
			}
		})
	}
}

func TestManifestETagIncludesShortCommit(t *testing.T) {
	previousCommit := config.CommitID
	t.Cleanup(func() { config.CommitID = previousCommit })

	s := &Server{}
	config.CommitID = "abcdef0123456789"
	first := serveOnce(s.handleManifest, "/manifest.json")
	wantFirst := `"manifest-` + config.Version + "-abcdef0" + `"`
	if got := first.Header().Get("ETag"); got != wantFirst {
		t.Fatalf("manifest ETag = %q, want %q", got, wantFirst)
	}

	config.CommitID = "1234567890abcdef"
	second := serveOnce(s.handleManifest, "/manifest.json")
	if got := second.Header().Get("ETag"); got == first.Header().Get("ETag") {
		t.Fatalf("manifest ETag did not change with commit: %q", got)
	}
}

// TestPWAConditionalGETReturns304 is the reason the ETag exists. Sending the
// ETag back must produce a bodiless 304 rather than a fresh copy of the asset;
// a 200 here means every service-worker update check re-downloads the script.
func TestPWAConditionalGETReturns304(t *testing.T) {
	s := &Server{}

	tests := []struct {
		name    string
		handler http.HandlerFunc
		path    string
	}{
		{"service worker", s.handleServiceWorker, "/sw.js"},
		{"manifest", s.handleManifest, "/manifest.json"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := serveOnce(tt.handler, tt.path)
			etag := first.Header().Get("ETag")
			if etag == "" {
				t.Fatal("first response has no ETag")
			}

			// Send it back the way a browser would, with a weak validator:
			// RFC 7232 requires weak comparison for If-None-Match.
			r := httptest.NewRequest(http.MethodGet, tt.path, nil)
			r.Header.Set("If-None-Match", "W/"+etag)
			w := httptest.NewRecorder()
			tt.handler(w, r)

			if w.Code != http.StatusNotModified {
				t.Errorf("status = %d, want 304 (If-None-Match: W/%s)", w.Code, etag)
			}
			if body := w.Body.Len(); body != 0 {
				t.Errorf("304 body is %d bytes, want 0", body)
			}
		})
	}
}

// TestPWAConditionalGETStaleETagServesBody is the other direction: an ETag
// from a previous release must NOT short-circuit, or a client would keep the
// old asset forever and updates would never land.
func TestPWAConditionalGETStaleETagServesBody(t *testing.T) {
	s := &Server{}

	for _, path := range []string{"/sw.js", "/manifest.json"} {
		t.Run(path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Header.Set("If-None-Match", `"sw-0.0.0-previous-release"`)

			w := httptest.NewRecorder()
			if path == "/sw.js" {
				s.handleServiceWorker(w, r)
			} else {
				s.handleManifest(w, r)
			}

			if w.Code != http.StatusOK {
				t.Errorf("status = %d, want 200 for a stale validator", w.Code)
			}
			if w.Body.Len() == 0 {
				t.Error("body is empty; the client would be left with the stale asset")
			}
		})
	}
}

// TestStaticAssetsReturn304 covers the same contract for /static/*. A CSS file
// is re-fetched on every page load; without a 304 the server re-sends the whole
// file to a browser that already has byte-identical content.
func TestStaticAssetsReturn304(t *testing.T) {
	handler := StaticFileServer()

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/css/common.css", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", w.Code)
	}
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("static asset has no ETag")
	}

	r := httptest.NewRequest(http.MethodGet, "/css/common.css", nil)
	r.Header.Set("If-None-Match", etag)
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, r)

	if w2.Code != http.StatusNotModified {
		t.Errorf("status = %d, want 304", w2.Code)
	}
	if body := w2.Body.Len(); body != 0 {
		t.Errorf("304 body is %d bytes, want 0", body)
	}
}

func TestAssetURLAddsBuildStamp(t *testing.T) {
	got := assetURL("/static/css/common.css")
	req, err := url.Parse(got)
	if err != nil {
		t.Fatalf("assetURL() returned invalid URL %q: %v", got, err)
	}
	if req.Path != "/static/css/common.css" || req.Query().Get("v") != buildAssetStamp() {
		t.Errorf("assetURL() = %q, want static path with build stamp %q", got, buildAssetStamp())
	}
}

func TestStaticAssetImmutableCacheRequiresMatchingBuildStamp(t *testing.T) {
	handler := StaticFileServer()
	for _, tc := range []struct {
		name, query, want string
	}{
		{"missing stamp", "", "no-cache"},
		{"stale stamp", "?v=old", "no-cache"},
		{"matching stamp", "?v=" + buildAssetStamp(), "public, max-age=31536000, immutable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/css/common.css"+tc.query, nil))
			if got := w.Header().Get("Cache-Control"); got != tc.want {
				t.Errorf("Cache-Control = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStaticAssetETagIsContentDerived checks that two different assets get
// different validators. A single per-build value for every file would let a
// client's app.css request be answered by an app.js validation.
func TestStaticAssetETagIsContentDerived(t *testing.T) {
	handler := StaticFileServer()

	seen := make(map[string]string)
	for _, path := range []string{"/css/common.css", "/css/components.css", "/js/app.js"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", path, w.Code)
			continue
		}
		etag := w.Header().Get("ETag")
		if other, dup := seen[etag]; dup {
			t.Errorf("%s and %s share ETag %q; the validator does not identify the content", path, other, etag)
		}
		seen[etag] = path
	}
}

// TestStaticETagRejectsTraversal guards the path handling added for the ETag
// lookup: the URL path is attacker-controlled and is joined onto the embedded
// filesystem to read the bytes being hashed.
func TestStaticETagRejectsTraversal(t *testing.T) {
	for _, p := range []string{
		"/../../etc/passwd",
		"/css/../../go.mod",
		"/..",
		"/",
		"",
	} {
		t.Run(p, func(t *testing.T) {
			if _, ok := staticETag(p); ok {
				t.Errorf("staticETag(%q) produced a validator for a non-asset path", p)
			}
		})
	}
}

// TestEtagMatches covers the If-None-Match parsing rules the 304 path depends
// on. Each case is a distinct way a real client can be turned away from a body
// it does not have, or handed a 304 it should not get.
func TestEtagMatches(t *testing.T) {
	const etag = `"abc123"`

	tests := []struct {
		name   string
		header string
		want   bool
	}{
		{"empty header", "", false},
		{"exact strong match", `"abc123"`, true},
		{"weak match", `W/"abc123"`, true},
		{"star", "*", true},
		{"different tag", `"def456"`, false},
		{"weak different tag", `W/"def456"`, false},
		{"prefix is not a match", `"abc"`, false},
		{"match in a list", `"other", "abc123"`, true},
		{"weak match in a list", `"other", W/"abc123"`, true},
		{"no match in a list", `"other", "another"`, false},
		{"trailing comma tolerated", `"abc123",`, true},
		{"surrounding whitespace", `  "abc123"  `, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := etagMatches(tt.header, etag); got != tt.want {
				t.Errorf("etagMatches(%q, %q) = %v, want %v", tt.header, etag, got, tt.want)
			}
		})
	}
}

// serveOnce performs a plain GET against a handler and returns the recorder.
func serveOnce(h http.HandlerFunc, reqPath string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodGet, reqPath, nil))
	return w
}
