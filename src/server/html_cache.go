package server

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
)

const maxHTMLResponseBuffer = 8 << 20

// HTMLCacheHeaders marks HTML documents as non-cacheable and gives the exact
// rendered response a build-scoped validator. The body hash keeps dynamic or
// authenticated pages from sharing a validator when their content changes.
func HTMLCacheHeaders(next http.Handler) http.Handler {
	return HTMLCacheHeadersWithCSRF("csrf_token")(next)
}

// HTMLCacheHeadersWithCSRF applies HTML validators and the service-worker
// public-copy eligibility rules with the configured CSRF cookie name.
func HTMLCacheHeadersWithCSRF(csrfCookieName string, i2pRequestMatchers ...func(*http.Request) bool) func(http.Handler) http.Handler {
	if csrfCookieName == "" {
		csrfCookieName = "csrf_token"
	}
	var isI2PRequest func(*http.Request) bool
	if len(i2pRequestMatchers) > 0 {
		isI2PRequest = i2pRequestMatchers[0]
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			capture := &htmlResponseCapture{header: make(http.Header), writer: w, request: r, csrfCookieName: csrfCookieName, isI2PRequest: isI2PRequest}
			next.ServeHTTP(capture, r)
			if capture.passthrough {
				return
			}

			contentType := capture.header.Get("Content-Type")
			if contentType == "" && capture.body.Len() > 0 {
				probe := capture.body.Bytes()
				if len(probe) > 512 {
					probe = probe[:512]
				}
				contentType = http.DetectContentType(probe)
				capture.header.Set("Content-Type", contentType)
			}
			if !strings.HasPrefix(strings.ToLower(contentType), "text/html") {
				capture.header.Del("X-Offline-Cache")
				capture.header.Del("X-Offline-Variant")
				copyHeader(w.Header(), capture.header)
				if capture.status != 0 {
					w.WriteHeader(capture.status)
				}
				if r.Method != http.MethodHead {
					if _, err := w.Write(capture.body.Bytes()); err != nil {
						slog.Debug("failed to write non-HTML response through HTML cache middleware", "error", err)
					}
				}
				return
			}
			cacheControl := capture.header.Get("Cache-Control")
			if !hasCacheDirective(cacheControl, "no-store") {
				if hasCacheDirective(cacheControl, "private") {
					capture.header.Set("Cache-Control", cacheControl+", no-store")
				} else {
					capture.header.Set("Cache-Control", "no-store")
				}
			}
			if capture.header.Get("ETag") == "" {
				body := bytes.Clone(capture.body.Bytes())
				csrfValues := make(map[string]struct{})
				if cookie, err := r.Cookie(csrfCookieName); err == nil && cookie.Value != "" {
					csrfValues[cookie.Value] = struct{}{}
				}
				response := &http.Response{Header: capture.header}
				for _, cookie := range response.Cookies() {
					if cookie.Name == csrfCookieName && cookie.Value != "" {
						csrfValues[cookie.Value] = struct{}{}
					}
				}
				for value := range csrfValues {
					body = bytes.ReplaceAll(body, []byte(value), []byte("csrf-token"))
				}
				hash := sha256.Sum256(append([]byte(buildAssetStamp()+"\x00"), body...))
				capture.header.Set("ETag", fmt.Sprintf("\"html-%s-%x\"", buildAssetStamp(), hash[:12]))
			}
			status := capture.status
			if status == 0 {
				status = http.StatusOK
			}
			capture.header.Del("X-Offline-Cache")
			variant := capture.header.Get("X-Offline-Variant")
			capture.header.Del("X-Offline-Variant")
			if isOfflineCachePublicPage(r, status, csrfCookieName) && validOfflineVariant(variant) {
				capture.header.Set("X-Offline-Cache", "public")
				capture.header.Set("X-Offline-Variant", variant)
				addVaryHeaders(capture.header, "Cookie", "Accept-Language")
			}
			if status == http.StatusOK && htmlETagMatches(r.Header.Values("If-None-Match"), capture.header.Get("ETag")) {
				copyHeader(w.Header(), capture.header)
				w.Header().Del("Content-Length")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			applyBuildStampCookie(capture.header, r, status, capture.isI2PRequest)
			copyHeader(w.Header(), capture.header)
			w.WriteHeader(status)
			if r.Method != http.MethodHead {
				if _, err := w.Write(capture.body.Bytes()); err != nil {
					slog.Debug("failed to write HTML response through cache middleware", "error", err)
				}
			}
		})
	}
}

type htmlResponseCapture struct {
	header         http.Header
	body           bytes.Buffer
	status         int
	passthrough    bool
	writer         http.ResponseWriter
	request        *http.Request
	csrfCookieName string
	isI2PRequest   func(*http.Request) bool
}

func (c *htmlResponseCapture) Header() http.Header { return c.header }

func (c *htmlResponseCapture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

func (c *htmlResponseCapture) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if c.passthrough {
		return c.writer.Write(p)
	}
	if c.body.Len()+len(p) > maxHTMLResponseBuffer {
		c.flushToWriter()
		return c.writer.Write(p)
	}
	return c.body.Write(p)
}

func (c *htmlResponseCapture) flushToWriter() {
	status := c.status
	if status == 0 {
		status = http.StatusOK
	}
	contentType := c.header.Get("Content-Type")
	if contentType == "" && c.body.Len() > 0 {
		probe := c.body.Bytes()
		if len(probe) > 512 {
			probe = probe[:512]
		}
		contentType = http.DetectContentType(probe)
		c.header.Set("Content-Type", contentType)
	}
	if strings.HasPrefix(strings.ToLower(contentType), "text/html") {
		cacheControl := c.header.Get("Cache-Control")
		if !hasCacheDirective(cacheControl, "no-store") {
			if hasCacheDirective(cacheControl, "private") {
				c.header.Set("Cache-Control", cacheControl+", no-store")
			} else {
				c.header.Set("Cache-Control", "no-store")
			}
		}
		if c.header.Get("ETag") == "" {
			c.header.Set("ETag", fmt.Sprintf("\"html-%s\"", buildAssetStamp()))
		}
		c.header.Del("X-Offline-Cache")
		variant := c.header.Get("X-Offline-Variant")
		c.header.Del("X-Offline-Variant")
		if isOfflineCachePublicPage(c.request, status, c.csrfCookieName) && validOfflineVariant(variant) {
			c.header.Set("X-Offline-Cache", "public")
			c.header.Set("X-Offline-Variant", variant)
			addVaryHeaders(c.header, "Cookie", "Accept-Language")
		}
		applyBuildStampCookie(c.header, c.request, status, c.isI2PRequest)
	}
	copyHeader(c.writer.Header(), c.header)
	c.writer.WriteHeader(status)
	if _, err := c.writer.Write(c.body.Bytes()); err != nil {
		slog.Debug("failed to flush buffered HTML response", "error", err)
	}
	c.body.Reset()
	c.passthrough = true
}

func offlineVariant(theme, language string, hasConsent, preferences, analytics bool) string {
	component := func(value, fallback string) string {
		var sanitized strings.Builder
		for _, character := range strings.ToLower(value) {
			if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-' || character == '_' {
				sanitized.WriteRune(character)
			}
		}
		if sanitized.Len() == 0 {
			return fallback
		}
		return sanitized.String()
	}
	consent := "unset"
	if hasConsent {
		preferencesValue, analyticsValue := "0", "0"
		if preferences {
			preferencesValue = "1"
		}
		if analytics {
			analyticsValue = "1"
		}
		consent = "p" + preferencesValue + "a" + analyticsValue
	}
	return strings.Join([]string{component(theme, "dark"), component(language, "en"), consent}, ".")
}

func validOfflineVariant(variant string) bool {
	parts := strings.Split(variant, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, character := range part {
			if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-' || character == '_' {
				continue
			}
			return false
		}
	}
	return true
}

func addVaryHeaders(header http.Header, names ...string) {
	seen := make(map[string]struct{})
	values := make([]string, 0, len(names))
	for _, value := range header.Values("Vary") {
		for _, part := range strings.Split(value, ",") {
			name := strings.TrimSpace(part)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			values = append(values, name)
		}
	}
	for _, name := range names {
		key := strings.ToLower(name)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		values = append(values, name)
	}
	header.Set("Vary", strings.Join(values, ", "))
}

// isOfflineCachePublicPage limits offline copies to static informational pages
// with no page-owned forms or visitor-specific state. Shared theme and consent
// forms in the common shell are intentionally excluded from this test.
func isOfflineCachePublicPage(r *http.Request, status int, csrfCookieName string) bool {
	if r == nil || r.Method != http.MethodGet || status != http.StatusOK || r.Header.Get("Authorization") != "" {
		return false
	}
	allowedCookies := map[string]struct{}{
		csrfCookieName:   {},
		"scourli_build":  {},
		"theme":          {},
		"lang":           {},
		"cookie_consent": {},
	}
	for _, cookie := range r.Cookies() {
		if _, allowed := allowedCookies[cookie.Name]; !allowed {
			return false
		}
	}
	switch r.URL.Path {
	case "/server/about", "/server/privacy", "/server/help", "/server/help/mcp", "/server/terms", "/server/security/policy":
		return true
	default:
		return false
	}
}

func htmlETagMatches(values []string, etag string) bool {
	for _, value := range values {
		for _, candidate := range strings.Split(value, ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" || candidate == etag || strings.TrimPrefix(candidate, "W/") == etag {
				return true
			}
		}
	}
	return false
}

func hasCacheDirective(value, directive string) bool {
	for _, item := range strings.Split(value, ",") {
		if strings.EqualFold(strings.TrimSpace(item), directive) {
			return true
		}
	}
	return false
}

// applyBuildStampCookie refreshes the browser's build marker on HTML responses
// and purges stale browser storage only for successful top-level navigations.
func applyBuildStampCookie(header http.Header, r *http.Request, status int, isI2PRequest func(*http.Request) bool) {
	const cookieName = "scourli_build"
	if !isTopLevelHTMLNavigation(r, status) {
		return
	}
	stamp := buildAssetStamp()
	if cookie, err := r.Cookie(cookieName); err == nil && cookie.Value != stamp {
		header.Set("Clear-Site-Data", `"cache", "storage"`)
	}
	isI2P := isI2PRequest != nil && isI2PRequest(r)
	cookie := (&http.Cookie{
		Name:     cookieName,
		Value:    stamp,
		Path:     "/",
		MaxAge:   31536000,
		Secure:   !isI2P,
		SameSite: http.SameSiteLaxMode,
	}).String()
	header.Add("Set-Cookie", cookie)
}

func isTopLevelHTMLNavigation(r *http.Request, status int) bool {
	if r == nil || r.Method != http.MethodGet || status < http.StatusOK || status >= http.StatusMultipleChoices {
		return false
	}
	destination := r.Header.Get("Sec-Fetch-Dest")
	mode := r.Header.Get("Sec-Fetch-Mode")
	return (destination == "document" && mode == "navigate") || (destination == "" && mode == "")
}

func copyHeader(dst, src http.Header) {
	for key, values := range src {
		dst[key] = append([]string(nil), values...)
	}
}
