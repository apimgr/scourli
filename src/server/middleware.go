package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/common/requestid"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/email"
	"github.com/apimgr/scourli/src/geoip"
	"github.com/apimgr/scourli/src/health"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/mode"
	"github.com/apimgr/scourli/src/notify"
	"github.com/apimgr/scourli/src/security"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/rs/cors"
)

// contextKey is a package-local type for context keys to avoid collisions.
type contextKey string

// allowlistedCtxKey is the context key for the allowlisted flag.
// Set by AllowlistMiddleware; checked by BlocklistMiddleware, RateLimit, and GeoBlock.
type allowlistedCtxKey struct{}

type accessLogGeoIPContextKey struct{}

type accessLogGeoIPFields struct {
	country string
	asn     string
}

// isAllowlisted returns true if the request IP is in the configured allowlist.
// Per AI.md PART 5: the flag bypasses blocklist, rate-limit, and GeoIP — NOT auth.
func isAllowlisted(ctx context.Context) bool {
	v, _ := ctx.Value(allowlistedCtxKey{}).(bool)
	return v
}

func requestLogPath(r *http.Request) string {
	if r != nil {
		if routeContext := chi.RouteContext(r.Context()); routeContext != nil {
			if routePattern := routeContext.RoutePattern(); routePattern != "" {
				return routePattern
			}
		}
	}
	return "/<unmatched>"
}

// Middleware wraps an http.Handler to add common functionality
type Middleware struct {
	config           *config.ServerConfig
	activeRequests   *activeRequestLimiter
	maxBodySize      atomic.Int64
	renderer         *TemplateRenderer
	logManager       *logging.Manager
	blocklistManager *security.BlocklistManager
	notifyManager    *notify.Manager
	corsMu           sync.RWMutex
	learnedCORS      map[string]struct{}
	rateIdentity     func(*http.Request) string
	isI2PRelay       func(*http.Request) bool
	torAddress       func() string
}

// NewMiddleware creates a new middleware instance
func NewMiddleware(cfg *config.ServerConfig, logMgr *logging.Manager) *Middleware {
	limit := config.DefaultServerConfig().Server.Limits.GetMaxActiveRequests()
	if cfg != nil {
		limit = cfg.Server.Limits.GetMaxActiveRequests()
	}
	middleware := &Middleware{config: cfg, activeRequests: newActiveRequestLimiter(limit), logManager: logMgr, learnedCORS: make(map[string]struct{})}
	bodyLimit := int64(10 * 1024 * 1024)
	if cfg != nil {
		bodyLimit = cfg.Server.Limits.GetMaxBodySizeBytes()
	}
	middleware.SetMaxBodySize(bodyLimit)
	return middleware
}

func (m *Middleware) SetMaxBodySize(limit int64) {
	if m == nil {
		return
	}
	if limit <= 0 {
		limit = 10 * 1024 * 1024
	}
	m.maxBodySize.Store(limit)
}

func (m *Middleware) MaxBodySizeBytes() int64 {
	if m == nil {
		return 10 * 1024 * 1024
	}
	limit := m.maxBodySize.Load()
	if limit <= 0 {
		return 10 * 1024 * 1024
	}
	return limit
}

// SetMaxActiveRequests updates admission control without disturbing in-flight
// requests; a lower limit takes effect immediately for new requests.
func (m *Middleware) SetMaxActiveRequests(limit int) {
	if m != nil && m.activeRequests != nil {
		m.activeRequests.SetLimit(limit)
	}
}

// MaxActiveRequests rejects work at the configured cap without a waiting queue.
func (m *Middleware) MaxActiveRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.activeRequests == nil || !m.activeRequests.TryAcquire() {
			w.Header().Set("Retry-After", "1")
			w.Header().Set("Cache-Control", "no-store")
			localizedHTTPError(w, r, http.StatusServiceUnavailable, "errors.rate_limit")
			return
		}
		defer m.activeRequests.Release()
		next.ServeHTTP(w, r)
	})
}

func (m *Middleware) onionLocationForRequest(r *http.Request, isOverlay bool) string {
	if m == nil || m.config == nil || !m.config.Server.Tor.Expose || m.torAddress == nil || isOverlay {
		return ""
	}
	if r.Method != http.MethodGet {
		return ""
	}
	if destination := strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")); destination != "" {
		if !strings.EqualFold(destination, "document") {
			return ""
		}
	} else if !strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") {
		return ""
	}
	onionAddress := health.PublishedHostname(m.config.Server.Tor.Expose, m.torAddress())
	if onionAddress == "" {
		return ""
	}
	onionRequest := r.Clone(r.Context())
	onionRequest.Host = onionAddress
	onionRequest = httputil.WithOverlayURLContext(onionRequest, onionAddress, "", false)
	return httputil.BuildURL(onionRequest, r.URL.RequestURI())
}

type onionLocationWriter struct {
	http.ResponseWriter
	location    string
	wroteHeader bool
}

func (writer *onionLocationWriter) WriteHeader(status int) {
	if writer.wroteHeader {
		return
	}
	writer.wroteHeader = true
	contentType := strings.ToLower(writer.Header().Get("Content-Type"))
	if status >= http.StatusOK && status < http.StatusMultipleChoices && strings.HasPrefix(contentType, "text/html") {
		writer.Header().Set("Onion-Location", writer.location)
	}
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *onionLocationWriter) Write(body []byte) (int, error) {
	if !writer.wroteHeader {
		writer.WriteHeader(http.StatusOK)
	}
	return writer.ResponseWriter.Write(body)
}

func (writer *onionLocationWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}

func (m *Middleware) SetBlocklistManager(manager *security.BlocklistManager) {
	m.blocklistManager = manager
}

func (m *Middleware) SetTemplateRenderer(renderer *TemplateRenderer) {
	m.renderer = renderer
}

func (m *Middleware) SetNotificationManager(manager *notify.Manager) {
	m.notifyManager = manager
}

func (m *Middleware) SetRateIdentityResolver(resolve func(*http.Request) string) {
	m.rateIdentity = resolve
}

func (m *Middleware) SetI2PRelayResolver(resolve func(*http.Request) bool) {
	m.isI2PRelay = resolve
}

// SetTorAddressResolver supplies the active onion address used by PART 19
// request-country policy without resolving the Tor client's loopback address.
func (m *Middleware) SetTorAddressResolver(resolve func() string) {
	m.torAddress = resolve
}

// MaxBodySize limits request bodies using the configured server limit.
func (m *Middleware) MaxBodySize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, m.MaxBodySizeBytes())
		}
		next.ServeHTTP(w, r)
	})
}

// Chain chains multiple middleware handlers together
func Chain(h http.Handler, middlewares ...func(http.Handler) http.Handler) http.Handler {
	for i := len(middlewares) - 1; i >= 0; i-- {
		h = middlewares[i](h)
	}
	return h
}

// isOnionRequest reports whether the incoming request targets the Tor hidden
// service. Per AI.md PART 31: the hidden service only maps .onion:{virtual_port}
// to the plain HTTP server port — there is no HTTPS listener for .onion — so
// headers that force an HTTPS upgrade must never be sent on these responses.
func isOnionRequest(_ *config.ServerConfig, r *http.Request) bool {
	if overlay, ok := httputil.OverlayURLFromRequest(r); ok {
		return overlay.Kind == "tor"
	}
	return false
}

// projectPermissionsPolicy builds the fixed policy from PART 11's feature sets.
// Geolocation is enabled for this origin because IDEA.md declares the opt-in
// weather-widget location feature; all other locked features stay disabled.
func projectPermissionsPolicy() string {
	locked := []string{
		"accelerometer", "camera", "display-capture", "geolocation", "gyroscope", "hid",
		"idle-detection", "magnetometer", "microphone", "midi", "screen-wake-lock",
		"serial", "usb", "xr-spatial-tracking",
	}
	used := []string{"autoplay", "encrypted-media", "fullscreen", "payment", "picture-in-picture", "publickey-credentials-get", "storage-access"}
	entries := make([]string, 0, len(locked)+len(used))
	for _, feature := range locked {
		value := "()"
		if feature == "geolocation" {
			value = "(self)"
		}
		entries = append(entries, feature+"="+value)
	}
	for _, feature := range used {
		entries = append(entries, feature+"=(self)")
	}
	return strings.Join(entries, ", ")
}

// SecurityHeaders adds security headers to all responses per AI.md PART 11.
func (m *Middleware) SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Build", buildAssetStamp())
		if m.config.SEO.NoIndex || !isPublicSEORoute(r.URL.Path) {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
		headers := m.config.Server.Security.Headers
		isOnion := isOnionRequest(m.config, r)
		_, isOverlay := httputil.OverlayURLFromRequest(r)

		// X-Frame-Options prevents clickjacking
		if headers.XFrameOptions != "" {
			w.Header().Set("X-Frame-Options", headers.XFrameOptions)
		}

		// X-Content-Type-Options prevents MIME sniffing
		if headers.XContentTypeOptions != "" {
			w.Header().Set("X-Content-Type-Options", headers.XContentTypeOptions)
		}

		// X-XSS-Protection enables browser XSS filter (legacy compat)
		if headers.XXSSProtection != "" {
			w.Header().Set("X-XSS-Protection", headers.XXSSProtection)
		}

		// Referrer-Policy controls referrer information
		if headers.ReferrerPolicy != "" {
			w.Header().Set("Referrer-Policy", headers.ReferrerPolicy)
		}

		// Content-Security-Policy prevents XSS and injection attacks.
		// Per AI.md PART 11: development mode uses Report-Only so violations are
		// logged without breaking the app; production enforces the policy.
		if headers.ContentSecurityPolicy != "" {
			cspHeader := "Content-Security-Policy"
			if m.config.Server.Mode == "development" {
				cspHeader = "Content-Security-Policy-Report-Only"
			}
			csp := headers.ContentSecurityPolicy
			if r.URL.Path == "/server/contact" && !isOnion {
				mode, siteKey, secretKey := contactCaptchaConfig(m.config)
				if siteKey != "" && secretKey != "" {
					csp = contactCaptchaCSP(csp, mode)
				}
			}
			if consent := consentFromRequest(r); consent != nil && consent.Analytics && !isOnion && !isConfiguredI2PRequest(m.config, r) {
				csp = trackingCSP(csp, m.config.Server.Tracking)
			}
			if isOnion {
				// Tor hidden service has no HTTPS listener — upgrading requests
				// would break every form submission and link on the .onion site.
				csp = strings.ReplaceAll(csp, "upgrade-insecure-requests;", "")
				csp = strings.ReplaceAll(csp, "upgrade-insecure-requests", "")
			}
			csp = appendCSPDirectiveSources(csp, "frame-src", m.config.Web.CSP.FrameSrcExtra)
			connectSources := m.resolvedCSPConnectOrigins()
			csp = appendCSPDirectiveSources(csp, "connect-src", strings.Join(connectSources, " "))
			w.Header().Set(cspHeader, csp)
		}

		// Permissions-Policy is project-owned and fixed; operators cannot change it.
		w.Header().Set("Permissions-Policy", projectPermissionsPolicy())

		// X-Permitted-Cross-Domain-Policies blocks Flash/PDF cross-domain embedding
		if headers.CrossDomainPolicies != "" {
			w.Header().Set("X-Permitted-Cross-Domain-Policies", headers.CrossDomainPolicies)
		}

		// Origin-Agent-Cluster: ?1 — security/perf isolation (always on per spec)
		if headers.OriginAgentCluster {
			w.Header().Set("Origin-Agent-Cluster", "?1")
		}

		// Cross-Origin-Opener-Policy (default: unsafe-none)
		if headers.COOP != "" {
			w.Header().Set("Cross-Origin-Opener-Policy", headers.COOP)
		}

		// Cross-Origin-Embedder-Policy (default: unsafe-none)
		if headers.COEP != "" {
			w.Header().Set("Cross-Origin-Embedder-Policy", headers.COEP)
		}

		// Cross-Origin-Resource-Policy (default: cross-origin)
		if headers.CORP != "" {
			w.Header().Set("Cross-Origin-Resource-Policy", headers.CORP)
		}

		// HSTS — only when SSL is enabled per AI.md PART 11 (max-age 2 years + preload)
		hsts := m.config.Server.Security.HSTS
		if m.config.Server.SSL.Enabled && hsts.Enabled && !isOverlay {
			maxAge := hsts.MaxAgeSeconds
			if maxAge <= 0 {
				maxAge = 63072000
			}
			hstsVal := fmt.Sprintf("max-age=%d", maxAge)
			if hsts.IncludeSubDomains {
				hstsVal += "; includeSubDomains"
			}
			if hsts.Preload {
				hstsVal += "; preload"
			}
			w.Header().Set("Strict-Transport-Security", hstsVal)
		}

		// NEL + Reporting-Endpoints + Report-To per AI.md PART 11
		nel := m.config.Server.Security.NEL
		if nel.Enabled {
			defaultURL := httputil.BuildURL(r, api.APIBasePath(m.config)+"/server/reports/default")
			nelURL := httputil.BuildURL(r, api.APIBasePath(m.config)+"/server/reports/nel")
			w.Header().Set("Reporting-Endpoints", fmt.Sprintf(`default="%s", nel="%s"`, defaultURL, nelURL))
			w.Header().Set("Report-To", fmt.Sprintf(
				`{"group":"default","max_age":%d,"endpoints":[{"url":"%s"}]}, {"group":"nel","max_age":%d,"endpoints":[{"url":"%s"}]}`,
				nel.MaxAgeSeconds, defaultURL, nel.MaxAgeSeconds, nelURL,
			))
			nelSubdomains := "false"
			if nel.IncludeSubDomains {
				nelSubdomains = "true"
			}
			w.Header().Set("NEL", fmt.Sprintf(
				`{"report_to":"nel","max_age":%d,"include_subdomains":%s,"failure_fraction":%.1f}`,
				nel.MaxAgeSeconds, nelSubdomains, nel.SampleRate,
			))
		}

		if onionLocation := m.onionLocationForRequest(r, isOverlay); onionLocation != "" {
			next.ServeHTTP(&onionLocationWriter{ResponseWriter: w, location: onionLocation}, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func appendCSPDirectiveSources(policy, directive, extra string) string {
	if strings.TrimSpace(extra) == "" || strings.ContainsAny(extra, ";\r\n") {
		return policy
	}

	sources := strings.Fields(extra)
	if len(sources) == 0 {
		return policy
	}
	parts := strings.Split(policy, ";")
	for index, part := range parts {
		fields := strings.Fields(part)
		if len(fields) == 0 || !strings.EqualFold(fields[0], directive) {
			continue
		}
		parts[index] = strings.TrimSpace(part) + " " + strings.Join(sources, " ")
		for partIndex := range parts {
			parts[partIndex] = strings.TrimSpace(parts[partIndex])
		}
		return strings.Join(parts, "; ")
	}
	return strings.TrimRight(policy, "; ") + "; " + directive + " " + strings.Join(sources, " ")
}

// CORS handles Cross-Origin Resource Sharing via github.com/rs/cors per AI.md PART 16.
// The operator config key is web.cors. The runtime CORS fields are derived
// from it; matching an explicit origin enables credentials, while "*" never does.
func (m *Middleware) CORS(next http.Handler) http.Handler {
	return m.cors(next, nil)
}

// CORSWithRouter resolves preflight methods from the routes registered on the
// server router, so each path advertises only its own methods.
func (m *Middleware) CORSWithRouter(router *chi.Mux) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return m.cors(next, func(request *http.Request) []string {
			methods := make([]string, 0, 7)
			for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
				if router.Match(chi.NewRouteContext(), method, request.URL.Path) {
					methods = append(methods, method)
				}
			}
			if containsString(methods, http.MethodGet) && !containsString(methods, http.MethodHead) {
				methods = append(methods, http.MethodHead)
			}
			return methods
		})
	}
}

func (m *Middleware) cors(next http.Handler, routeMethods func(*http.Request) []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// URL resolution observes only trusted reverse-proxy hosts and updates
		// the rolling learned-domain state before the CORS allow-list is built.
		httputil.GetURLVars(r)
		if host := trustedForwardedHost(r, m.config.Server.TrustedProxies.Additional); host != "" {
			scheme := httputil.GetProtoFromRequest(r)
			if scheme == "http" && r.TLS == nil && !hasForwardedScheme(r) {
				scheme = "https"
			}
			m.corsMu.Lock()
			if m.learnedCORS == nil {
				m.learnedCORS = make(map[string]struct{})
			}
			m.learnedCORS[scheme+"://"+host] = struct{}{}
			m.corsMu.Unlock()
		}

		allowed, legacyPolicy, disabled := m.resolvedCORSOrigins()
		if disabled {
			next.ServeHTTP(w, r)
			return
		}
		allowCredentials := m.config.Server.CORS.AllowCredentials || legacyPolicy && len(allowed) > 0
		for _, origin := range allowed {
			if origin == "*" {
				allowCredentials = false
				break
			}
		}
		requestOrigin := strings.TrimSpace(r.Header.Get("Origin"))
		if requestOrigin != "" {
			originAllowed := corsOriginAllowed(requestOrigin, allowed)
			resolutionTier := m.corsResolutionTier(requestOrigin)
			credentialsMismatch := m.config.Server.CORS.AllowCredentials && containsString(allowed, "*")
			debugValues := map[string]any{
				"check":                "cors",
				"origin":               safeDebugOrigin(requestOrigin),
				"computed_allow_list":  safeDebugOriginList(allowed),
				"resolution_tier":      resolutionTier,
				"origin_allowed":       originAllowed,
				"credentials_allowed":  allowCredentials,
				"credentials_mismatch": credentialsMismatch,
			}
			if credentialsMismatch {
				debugValues["credentials_mismatch_reason"] = "wildcard_origin_forces_credentials_off"
			}
			r = withErrorDebugContext(r, debugValues)
		}
		maxAge := m.config.Server.CORS.MaxAge
		if maxAge <= 0 {
			maxAge = 86400
		}
		if r.Method == http.MethodOptions {
			requested := r.Header.Get("Access-Control-Request-Headers")
			if requested != "" {
				names := strings.Split(requested, ",")
				for index := range names {
					names[index] = strings.ToLower(strings.TrimSpace(names[index]))
				}
				sort.Strings(names)
				r.Header.Set("Access-Control-Request-Headers", strings.Join(names, ","))
			}
		}
		allowedMethods := []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions}
		if routeMethods != nil && r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			allowedMethods = routeMethods(r)
			if len(allowedMethods) == 0 {
				next.ServeHTTP(w, r)
				return
			}
			if !containsString(allowedMethods, http.MethodOptions) {
				allowedMethods = append(allowedMethods, http.MethodOptions)
			}
		}
		if routeMethods != nil && r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			methodsHeader := strings.Join(allowedMethods, ", ")
			w = &corsMethodsWriter{ResponseWriter: w, methods: methodsHeader}
		}
		cors.New(cors.Options{
			AllowedOrigins:   allowed,
			AllowedMethods:   allowedMethods,
			AllowedHeaders:   []string{"Content-Type", "Accept", "X-Requested-With", "Authorization", "X-CSRF-Token", "X-XSRF-Token", "MCP-Protocol-Version", "Mcp-Method", "Mcp-Name"},
			AllowCredentials: allowCredentials, MaxAge: maxAge, OptionsSuccessStatus: http.StatusNoContent,
		}).Handler(next).ServeHTTP(w, r)
	})
}

func hasForwardedScheme(r *http.Request) bool {
	for _, header := range []string{"X-Forwarded-Proto", "X-Forwarded-Protocol", "X-Url-Scheme", "X-Scheme"} {
		value := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get(header), ",")[0]))
		if value == "http" || value == "https" {
			return true
		}
	}
	for _, header := range []string{"X-Forwarded-Ssl", "Front-End-Https"} {
		value := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get(header), ",")[0]))
		if value == "on" || value == "off" {
			return true
		}
	}
	for _, element := range strings.Split(r.Header.Get("Forwarded"), ",") {
		for _, parameter := range strings.Split(element, ";") {
			key, value, found := strings.Cut(strings.TrimSpace(parameter), "=")
			if found && strings.EqualFold(strings.TrimSpace(key), "proto") {
				value = strings.Trim(strings.TrimSpace(value), `"`)
				if strings.EqualFold(value, "http") || strings.EqualFold(value, "https") {
					return true
				}
			}
		}
	}
	return false
}

type corsMethodsWriter struct {
	http.ResponseWriter
	methods string
}

func (w *corsMethodsWriter) WriteHeader(status int) {
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		w.Header().Set("Access-Control-Allow-Methods", w.methods)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *corsMethodsWriter) Write(body []byte) (int, error) {
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		w.Header().Set("Access-Control-Allow-Methods", w.methods)
	}
	return w.ResponseWriter.Write(body)
}

func (m *Middleware) corsResolutionTier(origin string) string {
	policy, _, disabled := m.corsPolicy()
	if disabled {
		return "disabled"
	}
	if len(policy) == 1 && strings.EqualFold(strings.TrimSpace(policy[0]), "*") {
		return "default_wildcard"
	}
	explicitOrigins := make([]string, 0, len(policy))
	for _, candidate := range policy {
		candidate = strings.TrimSpace(candidate)
		if strings.EqualFold(candidate, "fqdn") || strings.EqualFold(candidate, "remote") || candidate == "" {
			continue
		}
		explicitOrigins = append(explicitOrigins, candidate)
	}
	if corsOriginAllowed(origin, explicitOrigins) {
		return "explicit_config"
	}
	if corsPolicyHasKeyword(policy, "fqdn") {
		if fqdnOrigin := corsFQDNOrigin(httputil.GetFQDN(config.ProjectName, mode.IsAppModeDev())); fqdnOrigin != "" && corsOriginAllowed(origin, []string{fqdnOrigin}) {
			return "fqdn_keyword"
		}
	}
	domainOrigins := make([]string, 0)
	for _, domain := range config.GetAllDomains() {
		domainOrigins = append(domainOrigins, "https://"+domain)
	}
	if corsOriginAllowed(origin, domainOrigins) {
		return "domain_env"
	}
	m.corsMu.RLock()
	learnedOrigins := make([]string, 0, len(m.learnedCORS))
	for learned := range m.learnedCORS {
		learnedOrigins = append(learnedOrigins, learned)
	}
	m.corsMu.RUnlock()
	if corsPolicyHasKeyword(policy, "remote") && corsOriginAllowed(origin, learnedOrigins) {
		return "remote_keyword"
	}
	if corsOriginAllowed(origin, learnedOrigins) {
		return "reverse_proxy_learned"
	}
	if containsString(policy, "*") {
		return "explicit_wildcard"
	}
	return "no_match"
}

func corsPolicyHasKeyword(policy []string, keyword string) bool {
	for _, candidate := range policy {
		if strings.EqualFold(strings.TrimSpace(candidate), keyword) {
			return true
		}
	}
	return false
}

func corsOriginAllowed(origin string, allowed []string) bool {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	for _, candidate := range allowed {
		if candidate == "*" {
			return true
		}
		allowedURL, parseErr := url.Parse(candidate)
		if parseErr != nil || !strings.EqualFold(parsed.Scheme, allowedURL.Scheme) {
			continue
		}
		allowedHost := strings.ToLower(allowedURL.Hostname())
		requestHost := strings.ToLower(parsed.Hostname())
		if strings.HasPrefix(allowedHost, "*.") {
			base := strings.TrimPrefix(allowedHost, "*.")
			if requestHost != base && strings.HasSuffix(requestHost, "."+base) {
				return true
			}
		} else if strings.EqualFold(parsed.Host, allowedURL.Host) {
			return true
		}
	}
	return false
}

func safeDebugOriginList(origins []string) []string {
	safeOrigins := make([]string, 0, len(origins))
	for _, origin := range origins {
		if len(safeOrigins) == 64 {
			break
		}
		if origin == "*" {
			safeOrigins = append(safeOrigins, origin)
			continue
		}
		parsed, err := url.Parse(origin)
		if err == nil && parsed.Scheme != "" && parsed.Host != "" && len(parsed.Host) <= 512 && parsed.User == nil {
			safeOrigins = append(safeOrigins, parsed.Scheme+"://"+parsed.Host)
		}
	}
	return safeOrigins
}

func safeDebugOrigin(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || len(parsed.Host) > 512 || parsed.User != nil {
		return "<invalid>"
	}
	return parsed.Scheme + "://" + parsed.Host
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func (m *Middleware) corsPolicy() (policy []string, legacyPolicy bool, disabled bool) {
	if m == nil || m.config == nil {
		return nil, false, true
	}
	configured := m.config.Server.CORS.AllowedOrigins
	if len(configured) == 1 && strings.TrimSpace(configured[0]) == "" {
		return nil, false, true
	}
	if len(configured) > 0 {
		policy = append(policy, configured...)
	} else {
		legacyPolicy = true
		legacyValue := strings.TrimSpace(m.config.Web.CORS)
		if legacyValue == "" {
			return nil, true, true
		}
		policy = strings.Split(legacyValue, ",")
	}
	for index := range policy {
		policy[index] = strings.TrimSpace(policy[index])
	}
	return policy, legacyPolicy, false
}

func (m *Middleware) resolvedCORSOrigins() (origins []string, legacyPolicy bool, disabled bool) {
	policy, legacyPolicy, disabled := m.corsPolicy()
	if disabled {
		return nil, legacyPolicy, true
	}
	if len(policy) == 1 && strings.EqualFold(strings.TrimSpace(policy[0]), "*") {
		return []string{"*"}, legacyPolicy, false
	}

	if corsPolicyHasKeyword(policy, "fqdn") {
		if fqdnOrigin := corsFQDNOrigin(httputil.GetFQDN(config.ProjectName, mode.IsAppModeDev())); fqdnOrigin != "" {
			origins = append(origins, fqdnOrigin)
		}
	}
	for _, candidate := range policy {
		candidate = strings.TrimSpace(candidate)
		if candidate != "" && !strings.EqualFold(candidate, "fqdn") && !strings.EqualFold(candidate, "remote") {
			origins = append(origins, candidate)
		}
	}
	origins = append(origins, m.domainAndLearnedOrigins()...)
	if len(origins) == 0 {
		return nil, legacyPolicy, true
	}
	return origins, legacyPolicy, false
}

func corsFQDNOrigin(fqdn string) string {
	fqdn = strings.TrimSpace(fqdn)
	if fqdn == "" {
		return ""
	}
	if address := net.ParseIP(fqdn); address != nil && strings.Contains(fqdn, ":") {
		fqdn = "[" + fqdn + "]"
	}
	return "https://" + fqdn
}

func (m *Middleware) domainAndLearnedOrigins() []string {
	origins := make([]string, 0)
	for _, domain := range config.GetAllDomains() {
		origins = append(origins, "https://"+domain)
	}
	m.corsMu.RLock()
	for origin := range m.learnedCORS {
		origins = append(origins, origin)
	}
	m.corsMu.RUnlock()
	sort.Strings(origins)
	return origins
}

func (m *Middleware) resolvedCSPConnectOrigins() []string {
	return m.domainAndLearnedOrigins()
}

func (m *Middleware) mcpOriginAllowed(r *http.Request, origin *url.URL) bool {
	if mcpOwnOriginAllowed(m.config, r, origin) {
		return true
	}
	origins, _, disabled := m.resolvedCORSOrigins()
	if disabled {
		return false
	}
	for _, value := range origins {
		value = strings.TrimSpace(value)
		if value == "" || value == "*" {
			continue
		}
		allowed, err := url.Parse(value)
		if err != nil || allowed.Scheme == "" || allowed.Host == "" || allowed.User != nil || allowed.Path != "" && allowed.Path != "/" || allowed.RawQuery != "" || allowed.Fragment != "" {
			continue
		}
		if strings.EqualFold(origin.Scheme, allowed.Scheme) && strings.EqualFold(origin.Host, allowed.Host) {
			return true
		}
	}
	return false
}

func mcpOwnOriginAllowed(cfg *config.ServerConfig, r *http.Request, origin *url.URL) bool {
	if cfg == nil || r == nil || origin == nil {
		return false
	}
	if host := trustedForwardedHost(r, cfg.Server.TrustedProxies.Additional); host != "" {
		if originMatchesHost(origin, host, httputil.GetProtoFromRequest(r), httputil.GetPortFromRequest(r)) {
			return true
		}
	}
	if host, _, ok := httputil.ParseRequestHostForOrigin(r.Host); ok && httputil.IsConfiguredOwnHost(host) {
		for scheme, ports := range configuredOriginPorts(cfg) {
			for _, port := range ports {
				if originMatchesHost(origin, host, scheme, port) {
					return true
				}
			}
		}
	}
	if host, _, ok := httputil.ParseRequestHostForOrigin(r.Host); ok && customDomainOwnOriginAllowed(cfg, r, origin, host, httputil.IsAcceptedCustomDomain(host)) {
		return true
	}
	for _, domain := range config.GetAllDomains() {
		if domain == "" || strings.HasSuffix(strings.ToLower(domain), ".onion") || strings.HasSuffix(strings.ToLower(domain), ".i2p") {
			continue
		}
		for scheme, ports := range configuredOriginPorts(cfg) {
			for _, port := range ports {
				if originMatchesHost(origin, domain, scheme, port) {
					return true
				}
			}
		}
	}
	if strings.TrimSpace(os.Getenv("DOMAIN")) != "" {
		return false
	}
	hosts := map[string]struct{}{"localhost": {}}
	if hostname, err := os.Hostname(); err == nil && hostname != "" {
		hosts[strings.ToLower(strings.TrimSuffix(hostname, "."))] = struct{}{}
	}
	for _, address := range []string{"127.0.0.1", "::1"} {
		hosts[address] = struct{}{}
	}
	if addresses, err := net.InterfaceAddrs(); err == nil {
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err == nil && ip != nil {
				hosts[ip.String()] = struct{}{}
			}
		}
	}
	for host := range hosts {
		for scheme, ports := range configuredOriginPorts(cfg) {
			for _, port := range ports {
				if originMatchesHost(origin, host, scheme, port) {
					return true
				}
			}
		}
	}
	return false
}

func customDomainOwnOriginAllowed(cfg *config.ServerConfig, r *http.Request, origin *url.URL, host string, accepted bool) bool {
	if cfg == nil || r == nil || origin == nil || !accepted || requestUsedPrivateLocalAddress(r) {
		return false
	}
	for scheme, ports := range configuredOriginPorts(cfg) {
		for _, port := range ports {
			if originMatchesHost(origin, host, scheme, port) {
				return true
			}
		}
	}
	return false
}

func requestUsedPrivateLocalAddress(r *http.Request) bool {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || local == nil {
		return false
	}
	host, _, err := net.SplitHostPort(local.String())
	if err != nil {
		host = local.String()
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified())
}

func configuredOriginPorts(cfg *config.ServerConfig) map[string][]string {
	ports := map[string][]string{}
	if cfg.Server.IsDualPortMode() {
		if httpPort := cfg.Server.GetHTTPPort(); httpPort > 0 {
			ports["http"] = []string{strconv.Itoa(httpPort)}
		}
		ports["https"] = []string{strconv.Itoa(cfg.Server.GetHTTPSPort())}
		return ports
	}
	port := cfg.Server.GetHTTPPort()
	if port == 443 {
		ports["https"] = []string{strconv.Itoa(port)}
	} else {
		ports["http"] = []string{strconv.Itoa(port)}
	}
	return ports
}

func originMatchesHost(origin *url.URL, host, scheme, port string) bool {
	parsed, err := url.Parse("//" + strings.TrimSpace(host))
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Path != "" {
		return false
	}
	wantHost := strings.ToLower(parsed.Hostname())
	gotHost := strings.ToLower(origin.Hostname())
	if wantHost == "" || gotHost != wantHost || !strings.EqualFold(origin.Scheme, scheme) {
		return false
	}
	wantPort := parsed.Port()
	if wantPort == "" {
		wantPort = port
	}
	gotPort := origin.Port()
	if gotPort == "" {
		switch origin.Scheme {
		case "https":
			gotPort = "443"
		case "http":
			gotPort = "80"
		}
	}
	return gotPort != "" && gotPort == wantPort
}

func trustedForwardedHost(r *http.Request, additional []string) string {
	remoteIP, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !isTrustedProxy(remoteIP, additional) {
		return ""
	}
	host := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	if host == "" {
		return ""
	}
	u, err := url.Parse("https://" + host)
	if err != nil || u.Host != host || u.Hostname() == "" || u.User != nil || u.Path != "" {
		return ""
	}
	return host
}

// Allowlist is middleware step 5 per AI.md PART 5.
// Sets the allowlisted flag in the request context when the client IP is in
// server.security.allowlist. Allowlisted requests bypass blocklist, rate-limit,
// and GeoIP checks downstream — but NOT auth.
func (m *Middleware) Allowlist(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 12 line 16098: never apply clearnet IP allow/deny
		// lists to Tor requests — the TCP peer is the local Tor daemon, so a
		// match would be against loopback, not the client. A Tor request also
		// cannot be allowlisted by IP; downstream Tor-specific handling keys
		// on the circuit token instead.
		if m.isTorRelay(r) {
			next.ServeHTTP(w, r)
			return
		}
		ip := getClientIP(r, m.config.Server.TrustedProxies.Additional)
		parsedIP := net.ParseIP(ip)
		for _, entry := range m.config.Server.Security.Allowlist {
			_, ipNet, err := net.ParseCIDR(entry.CIDR)
			if err != nil {
				// Try plain IP comparison
				if entryIP := net.ParseIP(entry.CIDR); entryIP != nil && parsedIP != nil && entryIP.Equal(parsedIP) {
					ctx := context.WithValue(r.Context(), allowlistedCtxKey{}, true)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
				continue
			}
			if parsedIP != nil && ipNet.Contains(parsedIP) {
				ctx := context.WithValue(r.Context(), allowlistedCtxKey{}, true)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Blocklist is middleware step 6 per AI.md PART 5.
// Blocks configured IPs and downloaded IP/domain blocklist matches.
// Allowlisted clients and Tor relay requests skip this check.
func (m *Middleware) Blocklist(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAllowlisted(r.Context()) {
			next.ServeHTTP(w, r)
			return
		}
		// Per AI.md PART 12 line 16098: clearnet blocklists never apply to Tor
		// requests — the peer is loopback and the client is unknowable by
		// design. Abuse control over Tor is handled by circuit-keyed rate
		// limiting, not IP rules.
		if m.isTorRelay(r) {
			next.ServeHTTP(w, r)
			return
		}
		ip := m.clientIdentity(r)
		for _, blocked := range m.config.Server.Security.BlockedIPs {
			if matchBlockedIP(ip, blocked.CIDR) {
				// Security records retain the normalized client identity for abuse investigation.
				if m.logManager != nil {
					m.logManager.Security().LogBlocked(ip, requestLogPath(r), "blocked")
				}
				// Per AI.md PART 17 "Operator Notifications": IP block is a
				// security_alert email event.
				email.NotifySecurityAlert("ip_blocked", ip, "request from blocked IP")
				localizedHTTPError(w, r, http.StatusForbidden, "errors.forbidden")
				return
			}
		}
		if m.blocklistManager != nil {
			blockedIP := m.blocklistManager.IsBlocked(ip)
			blockedDomain := m.blocklistManager.IsBlockedDomain(r.Host)
			if blockedIP || blockedDomain {
				clientIdentity := m.clientIdentity(r)
				if m.logManager != nil {
					m.logManager.Security().LogBlocked(clientIdentity, requestLogPath(r), "blocked")
				}
				event := "domain_blocked"
				details := "request host matched a downloaded domain blocklist"
				if blockedIP {
					event = "ip_blocked"
					details = "request matched a downloaded IP blocklist"
				}
				email.NotifySecurityAlert(event, clientIdentity, details)
				localizedHTTPError(w, r, http.StatusForbidden, "errors.forbidden")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// matchBlockedIP reports whether the client IP matches one blocked_ips entry.
// Entries may be a plain IP (exact match) or a CIDR range. String-prefix
// matching is never used: HasPrefix("1.2.3.4") would also block 1.2.3.40 and
// every other address sharing the prefix.
func matchBlockedIP(ip, blocked string) bool {
	if ip == blocked {
		return true
	}
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return false
	}
	if entryIP := net.ParseIP(blocked); entryIP != nil {
		return entryIP.Equal(parsedIP)
	}
	// Not a plain IP — treat as CIDR (plain-IP entries were handled above).
	if _, ipNet, err := net.ParseCIDR(blocked); err == nil {
		return ipNet.Contains(parsedIP)
	}
	return false
}

// RateLimit is middleware step 7 per AI.md PART 5.
// Applies per-IP rate limiting. Allowlisted IPs (flag set by Allowlist middleware) skip this check.
func (m *Middleware) RateLimit(limiter *RateLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isAllowlisted(r.Context()) {
				if ip := m.clientIdentity(r); ip != "" {
					if err := limiter.ReleaseTemporaryIPBlock(r.Context(), ip); err != nil {
						slog.Error("failed to release allowlisted temporary IP block", "ip", ip, "error", err)
					}
				}
				next.ServeHTTP(w, r)
				return
			}
			ip := m.clientIdentity(r)
			rateConfig := limiter.currentConfig()
			if rateConfig == nil {
				rateConfig = &m.config.Server.RateLimit
			}
			class, limit, window := m.rateClass(r, rateConfig)
			if !m.isTorRelay(r) {
				if floodDetected, reason := limiter.RecordRequestFlood(ip, class, limit, window, rateConfig.GlobalBurst); floodDetected {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					blocked, err := limiter.BlockTemporaryIP(ctx, ip, "request flood", time.Hour)
					cancel()
					if err != nil {
						limiter.resetRequestFloodTrigger(ip)
						slog.Error("failed to persist request-flood IP block", "ip", ip, "error", err)
						setRateLimitRetryAfter(w, time.Second)
						localizedHTTPError(w, r, http.StatusServiceUnavailable, "errors.server_error")
						return
					}
					if blocked {
						if m.logManager != nil {
							if audit := m.logManager.Audit(); audit != nil {
								audit.LogEvent(logging.AuditAction("abuse.request_flood"), logging.AuditCategorySecurity, logging.AuditSeverityWarning,
									logging.AuditActor{Type: "system", IP: ip}, &logging.AuditTarget{Type: "ip", Name: ip}, "success",
									map[string]interface{}{"duration_seconds": int64(time.Hour.Seconds()), "reason": "request_flood"}, reason)
							}
						}
						email.NotifySecurityAlert(email.SecurityAlertAbuseDetection, ip, reason)
					}
				}
			}
			if limiter.IsTemporaryIPBlocked(ip) {
				if m.logManager != nil {
					m.logManager.Security().LogBlocked(ip, requestLogPath(r), "request flood")
				}
				localizedHTTPError(w, r, http.StatusForbidden, "errors.forbidden")
				return
			}
			if isBrowserReportPath(r.URL.Path) {
				ratePerMinute := m.config.Web.Reports.RateLimitPerMinute
				burst := m.config.Web.Reports.RateLimitPerIPBurst
				allowed, retry, debugValues := limiter.AllowBrowserReport("ip:"+ip, ratePerMinute, burst)
				if !allowed {
					setRateLimitRetryAfter(w, retry)
					if m.logManager != nil {
						m.logManager.Security().LogRateLimited(ip, requestLogPath(r))
					}
					writeRateLimitResponse(w, withErrorDebugContext(r, debugValues))
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			if locked, retry := limiter.AuthLocked("ip:" + ip); locked {
				setRateLimitRetryAfter(w, retry)
				rateConfig := limiter.currentConfig()
				if rateConfig == nil {
					rateConfig = &m.config.Server.RateLimit
				}
				debugValues := limiter.debugContext("ip:"+ip, "auth_failures", rateConfig.AuthFailures.Requests, rateConfig.AuthFailures.Window, retry)
				writeRateLimitResponse(w, withErrorDebugContext(r, debugValues))
				return
			}
			identity := "ip:" + ip
			if m.rateIdentity != nil {
				if resolved := m.rateIdentity(r); resolved != "" {
					identity = resolved
				}
			}
			allowed, retry := limiter.CheckClass(identity, class, limit, window)
			globalAllowed, globalRetry := limiter.CheckClass(identity, "global_burst", rateConfig.GlobalBurst, 60)
			if !allowed || !globalAllowed {
				// Security records retain the normalized client identity for abuse investigation.
				if m.logManager != nil {
					m.logManager.Security().LogRateLimited(ip, requestLogPath(r))
				}
				// Ordinary rate-limit responses are log-only. Request-flood detection
				// sends its alert once when it creates a temporary IP block.
				if globalRetry > retry {
					retry = globalRetry
				}
				setRateLimitRetryAfter(w, retry)
				debugValues := limiter.debugContext(identity, class, limit, window, retry)
				if !globalAllowed {
					for key, value := range limiter.debugContext(identity, "global_burst", rateConfig.GlobalBurst, 60, globalRetry) {
						debugValues["global_"+key] = value
					}
				}
				writeRateLimitResponse(w, withErrorDebugContext(r, debugValues))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func isBrowserReportPath(path string) bool {
	return strings.Contains(path, "/server/reports/")
}

func (m *Middleware) rateClass(r *http.Request, cfg *config.RateLimitConfig) (string, int, int) {
	path := strings.TrimSuffix(r.URL.Path, "/")
	for _, suffix := range []string{"/healthz", "/server/healthz", "/api/healthz", api.APIBasePath(m.config) + "/health", api.APIBasePath(m.config) + "/healthz", api.APIBasePath(m.config) + "/server/healthz"} {
		if path == suffix || strings.HasSuffix(path, suffix) {
			return "health", cfg.Health.Requests, cfg.Health.Window
		}
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return "read", cfg.Read.Requests, cfg.Read.Window
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
		return "write", cfg.Write.Requests, cfg.Write.Window
	}
	return "other", 0, 0
}

func setRateLimitRetryAfter(w http.ResponseWriter, delay time.Duration) {
	seconds := int64(math.Ceil(delay.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
}

func writeRateLimitResponse(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, "/server/reports/") {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	localizedHTTPError(w, r, http.StatusTooManyRequests, "errors.rate_limit")
}

// isTorRelay reports whether the request was relayed from the Tor hidden
// service: its local address is the dedicated PROXY-protocol backend listener
// (AI.md PART 12 lines 16097-16098, PART 31 backend-listener rules). The port
// pointer is installed by NewServer after Tor starts; nil before that.
var middlewareTorBackendPort atomic.Pointer[atomic.Int64]

// setMiddlewareTorBackendPort shares the server's live backend-port state with
// the middleware without coupling Middleware to TorService.
func setMiddlewareTorBackendPort(port *atomic.Int64) {
	middlewareTorBackendPort.Store(port)
}

func (m *Middleware) isTorRelay(r *http.Request) bool {
	portPtr := middlewareTorBackendPort.Load()
	if portPtr == nil {
		return false
	}
	port := portPtr.Load()
	if port == 0 {
		return false
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	_, p, err := net.SplitHostPort(local.String())
	return err == nil && p == strconv.FormatInt(port, 10)
}

// clientIdentity is the Tor-aware replacement for getClientIP wherever the
// value is used as a bucket key (rate limiting) or a recorded identifier. Per
// AI.md PART 12 line 16098/16109 a hidden-service request keys on its
// "tor:{circuit_id}" token — never the loopback address.
func (m *Middleware) clientIdentity(r *http.Request) string {
	if m.isTorRelay(r) {
		return m.circuitIdentity(r)
	}
	if m.isI2PRelay != nil && m.isI2PRelay(r) {
		return "i2p"
	}
	return getClientIP(r, m.config.Server.TrustedProxies.Additional)
}

// circuitIdentity resolves the tor:{circuit_id} token for a relayed request.
// The resolver is installed by NewServer (see tor_identity.go) — the
// middleware holds no TorService reference.
var middlewareCircuitResolver atomic.Pointer[func(*http.Request) string]

// setMiddlewareCircuitResolver installs the TorService-backed circuit resolver.
func setMiddlewareCircuitResolver(resolve func(*http.Request) string) {
	if resolve == nil {
		middlewareCircuitResolver.Store(nil)
		return
	}
	middlewareCircuitResolver.Store(&resolve)
}

func (m *Middleware) circuitIdentity(r *http.Request) string {
	if resolve := middlewareCircuitResolver.Load(); resolve != nil {
		if token := (*resolve)(r); token != "" {
			return token
		}
	}
	// Circuit-ID export unavailable — per AI.md PART 12 line 16109 use the
	// literal sentinel "tor" instead of an IP.
	return "tor"
}

// getClientIP resolves the canonical client IP through the shared proxy resolver.
func getClientIP(r *http.Request, additionalTrustedProxies []string) string {
	return httputil.GetClientIPWithAdditional(r, additionalTrustedProxies)
}

// isTrustedProxy checks if the given IP string is a trusted proxy.
// Trust includes built-in ranges, the configured listener subnet, and additions.
func isTrustedProxy(ipStr string, additional []string) bool {
	return httputil.IsTrustedProxyWithAdditional(ipStr, additional)
}

// CSRF middleware handles Cross-Site Request Forgery protection.
// Per AI.md PART 16 this uses the STATELESS double-submit cookie pattern: the
// token is never stored server-side, so there is no token map here. Validation
// compares the cookie value against the submitted header/form value in constant
// time.
type CSRFMiddleware struct {
	config     *config.ServerConfig
	logManager *logging.Manager
	database   *database.DB
	secretMu   sync.RWMutex
	secretKey  []byte
}

// NewCSRFMiddleware creates a new CSRF middleware
func NewCSRFMiddleware(cfg *config.ServerConfig) *CSRFMiddleware {
	return &CSRFMiddleware{config: cfg}
}

// SetLogManager sets the logging manager for security events
func (c *CSRFMiddleware) SetLogManager(logMgr *logging.Manager) {
	c.logManager = logMgr
}

// SetDatabase supplies the persistent application-secret store used by CSRF.
func (c *CSRFMiddleware) SetDatabase(db *database.DB) {
	c.secretMu.Lock()
	c.database = db
	c.secretMu.Unlock()
}

// GenerateToken generates a signed double-submit token for an unauthenticated
// request context. Page handlers use generateToken with the request's owner
// cookie so the token cannot cross owner contexts.
func (c *CSRFMiddleware) GenerateToken() string {
	key, err := c.csrfSecret(context.Background(), true)
	if err != nil {
		slog.Error("CSRF secret unavailable", "error", err)
		return ""
	}
	token, err := generateSignedCSRFToken(key, "")
	if err != nil {
		slog.Error("CSRF token generation failed", "error", err)
		return ""
	}
	return token
}

func (c *CSRFMiddleware) csrfSecret(ctx context.Context, create bool) ([]byte, error) {
	c.secretMu.RLock()
	db := c.database
	if len(c.secretKey) == 32 {
		key := append([]byte(nil), c.secretKey...)
		c.secretMu.RUnlock()
		return key, nil
	}
	c.secretMu.RUnlock()
	if db == nil {
		return nil, fmt.Errorf("CSRF secret database is unavailable")
	}
	var secret *database.AppSecret
	var err error
	if create {
		secret, err = database.EnsureCSRFSecret(ctx, db, time.Now().UTC(), false)
	} else {
		secret, err = database.GetSecret(ctx, db, database.SecretCSRFToken)
	}
	if err != nil {
		return nil, fmt.Errorf("load CSRF secret: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(secret.Value)
	if err != nil || len(key) != sha256.Size {
		return nil, fmt.Errorf("stored CSRF secret is invalid")
	}
	return key, nil
}

func generateSignedCSRFToken(key []byte, ownerToken string) (string, error) {
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate CSRF nonce: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("csrf-v1\x00"))
	writeCSRFLengthPrefixed(mac, []byte(ownerToken))
	writeCSRFLengthPrefixed(mac, nonce)
	encoded := make([]byte, 64)
	copy(encoded, nonce)
	copy(encoded[32:], mac.Sum(nil))
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func writeCSRFLengthPrefixed(mac io.Writer, value []byte) {
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(value)))
	_, _ = mac.Write(length[:])
	_, _ = mac.Write(value)
}

func validSignedCSRFToken(key []byte, token, ownerToken string) bool {
	encoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(encoded) != 64 || base64.RawURLEncoding.EncodeToString(encoded) != token {
		return false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("csrf-v1\x00"))
	writeCSRFLengthPrefixed(mac, []byte(ownerToken))
	writeCSRFLengthPrefixed(mac, encoded[:32])
	return subtle.ConstantTimeCompare(encoded[32:], mac.Sum(nil)) == 1
}

func ownerTokenForCSRF(r *http.Request) string {
	if cookie, err := r.Cookie(ownerTokenCookie); err == nil {
		return cookie.Value
	}
	return ""
}

// cookieSecure resolves the csrf.secure setting ("auto" | "true" | "false")
// against the request per AI.md PART 16: "auto" sets Secure when the request is
// served over HTTPS.
func (c *CSRFMiddleware) cookieSecure(r *http.Request) bool {
	if isConfiguredI2PRequest(c.config, r) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(c.config.Server.Security.CSRF.Secure)) {
	case "true":
		return true
	case "false":
		return false
	default:
		if r != nil && r.TLS != nil {
			return true
		}
		return c.config.Server.SSL.Enabled
	}
}

// IssueToken returns the request's CSRF token, reusing the existing csrf_token
// cookie value when present and otherwise minting a fresh token and setting the
// cookie. Per AI.md PART 16 the cookie is SameSite=Strict, NOT HttpOnly (the
// form/JS must read it), and Secure per csrf.secure. The returned value is what
// server-rendered templates echo into the hidden csrf_token field.
func (c *CSRFMiddleware) IssueToken(w http.ResponseWriter, r *http.Request) string {
	csrf := c.config.Server.Security.CSRF
	cookieName := csrf.CookieName
	if cookieName == "" {
		cookieName = "csrf_token"
	}

	key, err := c.csrfSecret(r.Context(), true)
	if err != nil {
		slog.Error("CSRF secret unavailable", "error", err)
		return ""
	}
	ownerToken := ownerTokenForCSRF(r)
	if cookie, cookieErr := r.Cookie(cookieName); cookieErr == nil &&
		validSignedCSRFToken(key, cookie.Value, ownerToken) {
		return cookie.Value
	}

	token, err := generateSignedCSRFToken(key, ownerToken)
	if err != nil {
		slog.Error("CSRF token generation failed", "error", err)
		return ""
	}
	cookie := &http.Cookie{
		Name:     cookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: false,
		Secure:   c.cookieSecure(r),
		SameSite: http.SameSiteStrictMode,
	}
	http.SetCookie(w, cookie)
	// Keep later IssueToken calls in the same handler response on this token.
	// Some page renderers prepare a feature form before building shared page data.
	requestCookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, existing := range requestCookies {
		if existing.Name != cookieName {
			r.AddCookie(existing)
		}
	}
	r.AddCookie(cookie)
	return token
}

// hasBearerCredential reports whether the request carries the Bearer
// credential that browsers cannot auto-attach. Such requests bypass CSRF per
// AI.md PART 16.
func hasBearerCredential(r *http.Request) bool {
	return strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer ")
}

// shouldValidate reports whether the CSRF token must be validated for this
// request, per the "When CSRF Validation Runs" / bypass tables in AI.md PART 16.
func (c *CSRFMiddleware) shouldValidate(r *http.Request) bool {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return false
	}
	if hasBearerCredential(r) {
		return false
	}
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	if c.isExempt(r.URL.Path) {
		return false
	}
	return true
}

// isExempt reports whether path is in the CSRF exempt_paths allow-list. Glob
// suffixes ("/prefix/*") and exact matches are supported per AI.md PART 16.
func (c *CSRFMiddleware) isExempt(path string) bool {
	for _, p := range c.config.Server.Security.CSRF.ExemptPaths {
		if p == "" {
			continue
		}
		if strings.HasSuffix(p, "/*") {
			if strings.HasPrefix(path, strings.TrimSuffix(p, "*")) {
				return true
			}
			continue
		}
		if path == p || strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/") {
			return true
		}
	}
	return false
}

// ValidateToken validates the CSRF token using the stateless double-submit
// cookie pattern per AI.md PART 16: it compares the csrf_token cookie against
// the X-CSRF-Token header (or csrf_token form field) in constant time. Requests
// that bypass validation (safe methods, bearer auth, websockets, exempt paths)
// return true. Returns false when the cookie is absent or the values mismatch.
func (c *CSRFMiddleware) ValidateToken(r *http.Request) bool {
	valid, _ := c.validateToken(r)
	return valid
}

func (c *CSRFMiddleware) validateToken(r *http.Request) (bool, string) {
	csrf := c.config.Server.Security.CSRF

	if !csrf.Enabled {
		return true, ""
	}
	if !c.shouldValidate(r) {
		return true, ""
	}
	if !csrfOriginMatchesRequest(r) {
		return false, "origin_mismatch"
	}

	cookieName := csrf.CookieName
	if cookieName == "" {
		cookieName = "csrf_token"
	}
	headerName := csrf.HeaderName
	if headerName == "" {
		headerName = "X-CSRF-Token"
	}
	fieldName := csrf.FieldName
	if fieldName == "" {
		fieldName = "csrf_token"
	}

	cookie, err := r.Cookie(cookieName)
	if err != nil || cookie.Value == "" {
		return false, "token_absent"
	}

	token := r.Header.Get(headerName)
	if token == "" {
		if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
			if err := r.ParseMultipartForm(2 << 20); err != nil {
				return false, "token_absent"
			}
		}
		token = r.FormValue(fieldName)
	}
	if token == "" {
		return false, "token_absent"
	}

	if len(token) != len(cookie.Value) || subtle.ConstantTimeCompare([]byte(token), []byte(cookie.Value)) != 1 {
		return false, "token_mismatch"
	}
	key, err := c.csrfSecret(r.Context(), false)
	if err != nil {
		return false, "secret_unavailable"
	}
	if !validSignedCSRFToken(key, cookie.Value, ownerTokenForCSRF(r)) {
		return false, "token_invalid"
	}
	return true, ""
}

func csrfOriginMatchesRequest(r *http.Request) bool {
	resolvedOrigin, absolute := httputil.BuildAbsoluteURL(r, "/")
	if loopbackOrigin := loopbackRequestOrigin(r); loopbackOrigin != "" {
		resolvedOrigin = loopbackOrigin
	} else if !absolute {
		resolvedOrigin = ""
	}
	wantURL, err := url.Parse(resolvedOrigin)
	if err != nil || wantURL.Scheme == "" || wantURL.Host == "" {
		return false
	}
	want := strings.ToLower(wantURL.Scheme + "://" + wantURL.Host)
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	referer := strings.TrimSpace(r.Header.Get("Referer"))
	if strings.EqualFold(origin, "null") {
		origin = ""
	}
	if origin != "" && !sameContactOrigin(origin, want) {
		return false
	}
	if origin == "" && referer != "" && !sameContactOrigin(referer, want) {
		return false
	}
	fetchSite := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))
	return fetchSite == "" || strings.EqualFold(fetchSite, "same-origin")
}

func loopbackRequestOrigin(r *http.Request) string {
	if r == nil {
		return ""
	}
	remoteHost, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		return ""
	}
	remoteIP := net.ParseIP(remoteHost)
	if remoteIP == nil || !remoteIP.IsLoopback() {
		return ""
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(r.Host))
	if err != nil {
		host = strings.TrimSpace(r.Host)
		port = ""
	}
	host = strings.Trim(host, "[]")
	requestIP := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (requestIP == nil || !requestIP.IsLoopback()) {
		return ""
	}
	if port != "" {
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 1 || portNumber > 65535 {
			return ""
		}
		host = net.JoinHostPort(host, port)
	} else if requestIP != nil && requestIP.To4() == nil {
		host = "[" + host + "]"
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + host
}

// Protect applies CSRF protection to handlers. Safe/bypassed requests get a
// freshly issued token cookie (so subsequent forms can echo it); mutating
// browser requests are validated and rejected with the canonical 403 body on
// failure.
func (c *CSRFMiddleware) Protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.config.Server.Security.CSRF.Enabled {
			next.ServeHTTP(w, r)
			return
		}

		if !c.shouldValidate(r) {
			// Ensure a token cookie exists for the page so its forms can submit.
			c.IssueToken(w, r)
			next.ServeHTTP(w, r)
			return
		}

		if valid, reason := c.validateToken(r); !valid {
			if c.logManager != nil {
				ip := getClientIP(r, c.config.Server.TrustedProxies.Additional)
				details := reason
				if reason == "origin_mismatch" && mode.IsDebugEnabled() {
					details = fmt.Sprintf("%s expected=%s got=%s referer=%s fetch_site=%s", reason,
						safeDebugOrigin(httputil.BuildURL(r, "/")),
						safeDebugOriginHeader(r.Header.Get("Origin")),
						safeDebugRefererOrigin(r.Header.Get("Referer")),
						safeDebugToken(r.Header.Get("Sec-Fetch-Site")),
					)
				}
				c.logManager.Security().LogCSRFViolation(ip, requestLogPath(r), details)
			}
			debugValues := map[string]any{
				"check":           "csrf",
				"reason":          reason,
				"expected_origin": safeDebugOrigin(httputil.BuildURL(r, "/")),
				"origin":          safeDebugOriginHeader(r.Header.Get("Origin")),
				"referer_origin":  safeDebugRefererOrigin(r.Header.Get("Referer")),
				"fetch_site":      safeDebugToken(r.Header.Get("Sec-Fetch-Site")),
			}
			writeCSRFError(w, debugValues)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// writeCSRFError writes the canonical CSRF failure response per AI.md PART 16:
// 403 with body {"ok":false,"error":"CSRF_FAILED","message":"CSRF token validation failed"}.
func writeCSRFError(w http.ResponseWriter, values map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	body := struct {
		OK      bool           `json:"ok"`
		Error   string         `json:"error"`
		Message string         `json:"message"`
		Debug   map[string]any `json:"_debug,omitempty" dev_only:"true"`
	}{OK: false, Error: "CSRF_FAILED", Message: "CSRF token validation failed"}
	if mode.IsDebugEnabled() {
		debugContext := map[string]any{"error_code": "CSRF_FAILED", "http_status": http.StatusForbidden}
		for key, value := range values {
			debugContext[key] = value
		}
		body.Debug = debugContext
	}
	encoded, err := json.Marshal(output.SanitizeJSON(body, mode.IsAppModeProd()))
	if err != nil {
		slog.Debug("failed to encode CSRF error response", "error", err)
		return
	}
	if _, err := w.Write(encoded); err != nil {
		slog.Debug("failed to write CSRF error response", "error", err)
	}
}

func safeDebugOriginHeader(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "<absent>"
	}
	if strings.EqualFold(value, "null") {
		return "null"
	}
	return safeDebugOrigin(value)
}

func safeDebugRefererOrigin(value string) string {
	if strings.TrimSpace(value) == "" {
		return "<absent>"
	}
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || len(parsed.Host) > 512 || parsed.User != nil {
		return "<invalid>"
	}
	return parsed.Scheme + "://" + parsed.Host
}

func safeDebugToken(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "<absent>"
	}
	if len(value) > 32 {
		return "<invalid>"
	}
	for _, character := range value {
		if (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') && character != '-' {
			return "<invalid>"
		}
	}
	return value
}

// isCSRFExempt reports whether path is in the CSRF exempt_paths allow-list.
// Exempt paths bypass both the CSRF token check and the Sec-Fetch-Site
// cross-site rejection (webhooks, machine-to-machine callbacks) per AI.md PART 11.
func (m *Middleware) isCSRFExempt(path string) bool {
	for _, p := range m.config.Server.Security.CSRF.ExemptPaths {
		if p == "" {
			continue
		}
		if path == p || strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/") {
			return true
		}
	}
	return false
}

// SecFetch validates the Sec-Fetch-* request headers as a defense-in-depth CSRF
// and clickjacking layer per AI.md PART 11 "Sec-Fetch-* Request Validation".
// Validation is present-and-bad reject only — absence is legacy-browser
// pass-through and falls through to the CSRF token check. Gated by
// web.headers.sec_fetch_validation.
func (m *Middleware) SecFetch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.config.Server.Security.Headers.SecFetchValidation {
			next.ServeHTTP(w, r)
			return
		}

		site := r.Header.Get("Sec-Fetch-Site")
		mode := r.Header.Get("Sec-Fetch-Mode")
		dest := r.Header.Get("Sec-Fetch-Dest")

		stateChanging := r.Method == http.MethodPost || r.Method == http.MethodPut ||
			r.Method == http.MethodPatch || r.Method == http.MethodDelete

		// Sec-Fetch-Site: reject cross-site state-changers without a Bearer token
		// and not listed in CSRF exempt_paths.
		if stateChanging && site == "cross-site" {
			hasBearer := strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !hasBearer && !m.isCSRFExempt(r.URL.Path) {
				localizedHTTPError(w, r, http.StatusForbidden, "errors.sec_fetch_cross_site")
				return
			}
		}

		// Sec-Fetch-Mode: reject navigate on JSON API endpoints for state-changers.
		// GET/HEAD navigation is allowed (side-effect-free), so only guard state-changers.
		if stateChanging && mode == "navigate" && strings.HasPrefix(r.URL.Path, "/api/") {
			localizedHTTPError(w, r, http.StatusForbidden, "errors.sec_fetch_navigate")
			return
		}

		// Sec-Fetch-Dest: reject cross-site iframe/frame embedding — the default
		// frame-ancestors policy is 'self', so cross-origin framing is not allowed.
		if (dest == "iframe" || dest == "frame") && site == "cross-site" {
			localizedHTTPError(w, r, http.StatusForbidden, "errors.sec_fetch_frame")
			return
		}

		next.ServeHTTP(w, r)
	})
}

// isHealthPath reports whether the request path is a health-check endpoint.
// Covers the canonical routes and their aliases per AI.md PART 13.
func isHealthPath(path string) bool {
	return path == "/server/healthz" || strings.HasSuffix(path, "/server/healthz") ||
		path == "/healthz" ||
		path == "/api/healthz"
}

// Logger middleware logs all requests, except successful health checks.
// Per AI.md PART 13: a 10-second Docker healthcheck would write ~8,640
// identical access.log lines per day, so 2xx health responses are suppressed
// unless server.logs.access.log_health_checks is true or debug is enabled.
// Non-2xx health responses always log.
func (m *Middleware) Logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		method := requestMethodForLog(r)
		debugEnabled := mode.IsDebugEnabled()
		logBodies := debugEnabled && m.config.Server.Debug.LogBodies
		bodyLimit := m.config.Server.Debug.GetMaxBodyLogSizeBytes()
		var requestBody []byte
		requestBodyTruncated := false
		if logBodies && r.Body != nil {
			var consumed []byte
			requestBody, consumed, requestBodyTruncated = readBodyPreview(r.Body, bodyLimit)
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(consumed), r.Body))
		}

		// Wrap response writer to capture status code
		wrapped := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
		if logBodies {
			wrapped.captureLimit = bodyLimit
		}

		next.ServeHTTP(wrapped, r)

		duration := time.Since(start)

		// Suppress successful health checks in every request log; failures log.
		suppressHealth := isHealthPath(r.URL.Path) && wrapped.statusCode >= 200 && wrapped.statusCode < 300

		// Log to access log (Apache/Nginx combined format)
		if m.logManager != nil && !suppressHealth {
			loggedRequest := r.Clone(r.Context())
			loggedRequest.Method = method
			clientIP := getClientIP(r, m.config.Server.TrustedProxies.Additional)
			if m.isTorHost(r) {
				clientIP = m.circuitIdentity(r)
			}
			loggedRequest.RemoteAddr = clientIP
			loggedURL := *r.URL
			loggedURL.Path = requestLogPath(r)
			loggedURL.RawPath = ""
			loggedRequest.URL = &loggedURL
			bytesSent := wrapped.bytesWritten
			if isHEADOnlyRequest(r) {
				bytesSent = 0
			}
			geoIPFields, _ := r.Context().Value(accessLogGeoIPContextKey{}).(accessLogGeoIPFields)
			requestID := requestid.FromContext(r.Context())
			if requestID == "" {
				requestID = r.Header.Get(requestid.Header)
			}
			m.logManager.Access().LogRequestWithIDAndGeoIP(loggedRequest, wrapped.statusCode, int64(bytesSent), duration, requestID, geoIPFields.country, geoIPFields.asn)
		}

		// Debug-mode request log — never log client IP (privacy is the product)
		if (m.config.Server.Mode == "development" || debugEnabled) && !suppressHealth {
			fields := []any{
				"method", method,
				"path", requestLogPath(r),
				"proto", r.Proto,
				"status", wrapped.statusCode,
				"bytes", wrapped.bytesWritten,
				"duration_ms", float64(duration.Microseconds()) / 1000.0,
				"request_headers", safeDebugHeaders(r.Header, false, bodyLimit),
				"response_headers", safeDebugHeaders(wrapped.Header(), true, bodyLimit),
			}
			if logBodies {
				fields = append(fields,
					"request_body", safeDebugBody(requestBody, r.Header.Get("Content-Type")),
					"request_body_truncated", requestBodyTruncated,
					"response_body", safeDebugBody(wrapped.capturedBody, wrapped.Header().Get("Content-Type")),
					"response_body_truncated", wrapped.bodyTruncated,
				)
			}
			slog.Debug("request", fields...)
		}
	})
}

func readBodyPreview(body io.Reader, limit int) ([]byte, []byte, bool) {
	consumed, err := io.ReadAll(io.LimitReader(body, int64(limit)+1))
	if err != nil {
		return []byte("[unavailable]"), consumed, false
	}
	truncated := len(consumed) > limit
	preview := consumed
	if truncated {
		preview = preview[:limit]
	}
	return preview, consumed, truncated
}

func safeDebugHeaders(headers http.Header, _ bool, limit int) map[string][]string {
	result := make(map[string][]string)
	for name, values := range headers {
		canonical := http.CanonicalHeaderKey(name)
		lower := strings.ToLower(canonical)
		if sensitiveDebugField(canonical) || strings.Contains(lower, "forwarded") ||
			strings.Contains(lower, "real-ip") || strings.Contains(lower, "client-ip") ||
			canonical == "Referer" || canonical == "Location" {
			continue
		}
		for _, value := range values {
			if len(value) > limit {
				value = value[:limit] + "[truncated]"
			}
			result[canonical] = append(result[canonical], value)
		}
	}
	return result
}

func safeDebugBody(body []byte, contentType string) string {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	var value any
	switch mediaType {
	case "application/json", "application/problem+json":
		if json.Unmarshal(body, &value) != nil {
			return "[invalid JSON omitted]"
		}
		redactDebugValue(value)
		encoded, err := json.Marshal(value)
		if err != nil {
			return "[unavailable]"
		}
		return string(encoded)
	case "application/x-www-form-urlencoded":
		values, err := url.ParseQuery(string(body))
		if err != nil {
			return "[invalid form omitted]"
		}
		for key := range values {
			if sensitiveDebugField(key) {
				values[key] = []string{"[redacted]"}
			}
		}
		return values.Encode()
	default:
		return "[unsupported content type omitted]"
	}
}

func redactDebugValue(value any) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if sensitiveDebugField(key) {
				typed[key] = "[redacted]"
			} else {
				redactDebugValue(child)
			}
		}
	case []any:
		for _, child := range typed {
			redactDebugValue(child)
		}
	}
}

func sensitiveDebugField(key string) bool {
	key = strings.ToLower(key)
	for _, marker := range []string{"secret", "key", "password", "token", "credential", "authorization", "cookie"} {
		if strings.Contains(key, marker) {
			return true
		}
	}
	return false
}

func requestMethodForLog(r *http.Request) string {
	if isHEADOnlyRequest(r) {
		return http.MethodHead
	}
	return r.Method
}

// responseWriter wraps http.ResponseWriter to capture status code
type responseWriter struct {
	http.ResponseWriter
	statusCode    int
	bytesWritten  int
	captureLimit  int
	capturedBody  []byte
	bodyTruncated bool
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	n, err := rw.ResponseWriter.Write(b)
	if rw.captureLimit > 0 && len(rw.capturedBody) < rw.captureLimit {
		remaining := rw.captureLimit - len(rw.capturedBody)
		if n > remaining {
			rw.capturedBody = append(rw.capturedBody, b[:remaining]...)
			rw.bodyTruncated = true
		} else {
			rw.capturedBody = append(rw.capturedBody, b[:n]...)
		}
	} else if rw.captureLimit > 0 && n > 0 {
		rw.bodyTruncated = true
	}
	rw.bytesWritten += n
	return n, err
}

// Recovery middleware recovers from panics
// Per AI.md PART 9: All panics must be safely recovered and logged with context
func (m *Middleware) Recovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				if m.notifyManager != nil && m.notifyManager.HasWebhook("admin") {
					_ = m.notifyManager.Dispatch(context.Background(), notify.Event{Role: "admin", Name: "server.panic", Subject: "Server recovered from a panic", Body: "A request handler panic was recovered. Review server logs for diagnostic details.", Severity: "critical"})
				}
				// Safely convert panic value to string (handles all types)
				var errMsg string
				switch v := err.(type) {
				case string:
					errMsg = v
				case error:
					errMsg = v.Error()
				default:
					errMsg = fmt.Sprintf("%v", v)
				}

				// Get RequestID if available
				requestID := r.Header.Get("X-Request-ID")

				// Per AI.md PART 7-9: Structured logging for recovery middleware
				// Privacy: never log remote_addr (IPs) or user-agent in production.
				// Privacy is the product per CLAUDE.md rule #10 — no server-side
				// logs of IPs or user identifiers. Stack/UA only when --debug is on.
				attrs := []slog.Attr{
					slog.String("error", errMsg),
					slog.String("method", r.Method),
					slog.String("path", requestLogPath(r)),
				}
				if requestID != "" {
					attrs = append(attrs, slog.String("request_id", requestID))
				}

				// Include stack trace and user-agent in development/debug mode only
				if m.config.Server.Mode == "development" || mode.IsDebugEnabled() {
					attrs = append(attrs, slog.String("user_agent", r.UserAgent()))
					attrs = append(attrs, slog.String("stack", string(debug.Stack())))
				}

				slog.LogAttrs(r.Context(), slog.LevelError, "PANIC recovered", attrs...)

				writeRecoveryHTML(w, r)
			}
		}()

		next.ServeHTTP(w, r)
	})
}

func acceptsJSONError(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")
}

func writeRecoveryHTML(w http.ResponseWriter, r *http.Request) {
	writeRecoveryHTMLStatus(w, r, http.StatusInternalServerError)
}

func writeRecoveryHTMLStatus(w http.ResponseWriter, r *http.Request, status int) {
	message := i18n.RequestString(r, "errors.server_error")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Build", buildAssetStamp())
	if acceptsJSONError(r) {
		respondJSON(w, status, map[string]any{
			"ok":      false,
			"error":   "SERVER_ERROR",
			"message": message,
		})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	lang, dir := recoveryErrorLanguage(r)
	escapedMessage := html.EscapeString(message)
	page := fmt.Sprintf("<!doctype html><html lang=\"%s\" dir=\"%s\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"><title>%d %s</title></head><body><main><h1>%d</h1><p>%s</p></main></body></html>\n", lang, dir, status, escapedMessage, status, escapedMessage)
	if _, err := io.WriteString(w, page); err != nil {
		slog.Warn("failed to write recovery response", "error", err)
	}
}

// RequestID middleware adds a unique request ID (UUID v4 per AI.md)
func (m *Middleware) RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		incoming := r.Header.Get("X-Request-ID")
		if incoming == "" {
			incoming = r.Header.Get("X-Correlation-ID")
		}
		if incoming == "" {
			incoming = r.Header.Get("X-Trace-ID")
		}
		requestID := ""
		if incoming != "" {
			parsed, err := uuid.Parse(incoming)
			if err == nil && parsed.Version() == 4 {
				requestID = parsed.String()
			} else {
				slog.Warn("invalid request ID; generated a new request ID")
			}
		}
		if requestID == "" {
			requestID = uuid.NewString()
		}

		// Add to request context for logging
		r.Header.Set("X-Request-ID", requestID)
		r = r.WithContext(requestid.WithID(r.Context(), requestID))

		// Add to response headers
		w.Header().Set("X-Request-ID", requestID)

		next.ServeHTTP(w, r)
	})
}

// gzipResponseWriter delays the decision until it knows the response MIME type
// and whether the body exceeds the configured minimum size.
type gzipResponseWriter struct {
	underlying  http.ResponseWriter
	request     *http.Request
	level       int
	minSize     int
	types       map[string]struct{}
	buffer      bytes.Buffer
	compressor  *gzip.Writer
	status      int
	passthrough bool
}

func (w *gzipResponseWriter) Header() http.Header { return w.underlying.Header() }

func (w *gzipResponseWriter) Unwrap() http.ResponseWriter { return w.underlying }

func (w *gzipResponseWriter) WriteHeader(status int) {
	if w.status != 0 || w.passthrough {
		return
	}
	w.status = status
}

func (w *gzipResponseWriter) Write(body []byte) (int, error) {
	if w.compressor != nil {
		return w.compressor.Write(body)
	}
	if w.passthrough {
		return w.underlying.Write(body)
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if _, err := w.buffer.Write(body); err != nil {
		return 0, err
	}
	if w.buffer.Len() > w.minSize {
		if w.shouldCompress() {
			if err := w.startCompression(); err != nil {
				slog.Debug("failed to start compressed response", "error", err)
				if flushErr := w.flushUncompressed(); flushErr != nil {
					return 0, flushErr
				}
			}
		} else if err := w.flushUncompressed(); err != nil {
			return 0, err
		}
	}
	return len(body), nil
}

func (w *gzipResponseWriter) shouldCompress() bool {
	status := w.status
	if status < http.StatusOK || status == http.StatusNoContent || status == http.StatusNotModified || status == http.StatusPartialContent {
		return false
	}
	if w.underlying.Header().Get("Content-Encoding") != "" || w.underlying.Header().Get("Content-Range") != "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(w.underlying.Header().Get("Content-Type"))
	if err != nil && w.buffer.Len() > 0 {
		mediaType = strings.Split(http.DetectContentType(w.buffer.Bytes()), ";")[0]
	}
	if _, ok := w.types[strings.ToLower(mediaType)]; !ok {
		return false
	}
	return acceptsGzip(w.request.Header.Get("Accept-Encoding"))
}

func (w *gzipResponseWriter) startCompression() error {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	gzipWriter, err := gzip.NewWriterLevel(w.underlying, w.level)
	if err != nil {
		return fmt.Errorf("create gzip response writer: %w", err)
	}
	header := w.underlying.Header()
	header.Set("Content-Encoding", "gzip")
	header.Del("Content-Length")
	addVaryHeader(header, "Accept-Encoding")
	w.compressor = gzipWriter
	w.underlying.WriteHeader(w.status)
	if _, err := w.compressor.Write(w.buffer.Bytes()); err != nil {
		return fmt.Errorf("write compressed response: %w", err)
	}
	w.buffer.Reset()
	w.passthrough = true
	return nil
}

func (w *gzipResponseWriter) flushUncompressed() error {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.underlying.WriteHeader(w.status)
	if _, err := w.underlying.Write(w.buffer.Bytes()); err != nil {
		return fmt.Errorf("write response: %w", err)
	}
	w.buffer.Reset()
	w.passthrough = true
	return nil
}

func (w *gzipResponseWriter) Flush() {
	if !w.passthrough {
		if w.buffer.Len() > w.minSize && w.shouldCompress() {
			if err := w.startCompression(); err != nil {
				slog.Debug("failed to start compressed response stream", "error", err)
				if flushErr := w.flushUncompressed(); flushErr != nil {
					slog.Debug("failed to flush uncompressed response stream", "error", flushErr)
					return
				}
			}
		} else if err := w.flushUncompressed(); err != nil {
			slog.Debug("failed to flush response stream", "error", err)
			return
		}
	}
	if w.compressor != nil {
		if err := w.compressor.Flush(); err != nil {
			slog.Debug("failed to flush compressed response stream", "error", err)
		}
	}
	if flusher, ok := w.underlying.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *gzipResponseWriter) close() error {
	if w.compressor != nil {
		closeutil.Close(w.compressor)
		return nil
	}
	if !w.passthrough {
		return w.flushUncompressed()
	}
	return nil
}

func acceptsGzip(value string) bool {
	wildcardAllowed := false
	for _, item := range strings.Split(value, ",") {
		parts := strings.Split(strings.TrimSpace(item), ";")
		encoding := strings.TrimSpace(parts[0])
		quality := 1.0
		for _, parameter := range parts[1:] {
			name, rawValue, found := strings.Cut(strings.TrimSpace(parameter), "=")
			if found && strings.EqualFold(name, "q") {
				parsed, err := strconv.ParseFloat(rawValue, 64)
				if err != nil || parsed < 0 || parsed > 1 {
					quality = 0
				} else {
					quality = parsed
				}
			}
		}
		if strings.EqualFold(encoding, "gzip") {
			return quality > 0
		}
		if encoding == "*" {
			wildcardAllowed = quality > 0
		}
	}
	return wildcardAllowed
}

func addVaryHeader(header http.Header, value string) {
	for _, item := range header.Values("Vary") {
		for _, existing := range strings.Split(item, ",") {
			if strings.EqualFold(strings.TrimSpace(existing), value) {
				return
			}
		}
	}
	header.Add("Vary", value)
}

// Compress applies the configured gzip level, MIME allow-list, and minimum
// body size when the client accepts gzip.
func (m *Middleware) Compress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.config == nil || !m.config.Server.Compression.Enabled || !m.config.Server.Compression.Gzip || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		settings := m.config.Server.Compression
		level := settings.Level
		if level < gzip.HuffmanOnly || level > gzip.BestCompression {
			level = gzip.DefaultCompression
		}
		minimum := settings.MinSize
		if minimum < 0 {
			minimum = 0
		}
		allowedTypes := make(map[string]struct{}, len(settings.MimeTypes))
		for _, value := range settings.MimeTypes {
			mediaType, _, err := mime.ParseMediaType(value)
			if err == nil {
				allowedTypes[strings.ToLower(mediaType)] = struct{}{}
			}
		}
		writer := &gzipResponseWriter{underlying: w, request: r, level: level, minSize: minimum, types: allowedTypes}
		next.ServeHTTP(writer, r)
		if err := writer.close(); err != nil {
			slog.Debug("failed to finish compressed response", "error", err)
		}
	})
}

// GeoBlock middleware blocks requests based on GeoIP location
func (m *Middleware) GeoBlock(lookup *geoip.Lookup) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if m.isTorHost(r) {
				if m.config.Server.GeoIP.TorBehavior == "block" {
					m.logGeoIPBlock(r, "TOR")
					localizedHTTPError(w, r, http.StatusForbidden, "errors.forbidden")
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			// Tor's backend listener exposes only the local daemon address. The
			// public onion Host is classified separately above; never geolocate
			// this loopback address.
			if isAllowlisted(r.Context()) || lookup == nil || !lookup.IsLoaded() {
				next.ServeHTTP(w, r)
				return
			}

			// Get client IP
			ip := getClientIP(r, m.config.Server.TrustedProxies.Additional)
			result := lookup.Lookup(ip)
			countryAvailable := lookup.HasCountryDatabase()
			if !result.Private && geoIPCountryDenied(result.CountryCode, result.Found, result.LookupFailed, countryAvailable, m.config.Server.GeoIP) {
				country := result.CountryCode
				if country == "" {
					country = "UNKNOWN"
				}
				m.logGeoIPBlock(r, country)
				localizedHTTPError(w, r, http.StatusForbidden, "errors.forbidden")
				return
			}
			fields := accessLogGeoIPFields{country: result.CountryCode}
			if result.ASN > 0 {
				fields.asn = strconv.FormatUint(uint64(result.ASN), 10)
			}
			ctx := context.WithValue(r.Context(), accessLogGeoIPContextKey{}, fields)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func (m *Middleware) isTorHost(r *http.Request) bool {
	if m == nil || m.torAddress == nil {
		return false
	}
	address := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(m.torAddress())), ".")
	host := strings.TrimSpace(r.Host)
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return address != "" && host == address
}

func geoIPCountryDenied(country string, found, lookupFailed, countryAvailable bool, cfg config.GeoIPConfig) bool {
	if lookupFailed || !countryAvailable {
		return false
	}
	if !found || country == "" {
		return cfg.UnknownBehavior == "block"
	}
	for _, denied := range cfg.DenyCountries {
		if strings.EqualFold(country, denied) {
			return true
		}
	}
	if len(cfg.AllowedCountries) == 0 {
		return false
	}
	for _, allowed := range cfg.AllowedCountries {
		if strings.EqualFold(country, allowed) {
			return false
		}
	}
	return true
}

func (m *Middleware) logGeoIPBlock(r *http.Request, country string) {
	if m != nil && m.logManager != nil {
		clientIP := getClientIP(r, m.config.Server.TrustedProxies.Additional)
		if m.isTorHost(r) {
			clientIP = m.circuitIdentity(r)
		}
		m.logManager.Security().LogBlocked(clientIP, requestLogPath(r), "country:"+country)
	}
}

// MaintenanceHandler is a function that checks maintenance mode
type MaintenanceHandler interface {
	IsMaintenanceModeActive() bool
	GetMaintenanceMode() int
	GetMessage() string
}

// MaintenanceMode middleware handles maintenance mode per AI.md PART 6
// - Allows admin routes even during maintenance
// - Shows maintenance page to regular users
// - Allows health checks for monitoring
func (m *Middleware) MaintenanceMode(handler MaintenanceHandler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Skip if not in maintenance mode
			if !handler.IsMaintenanceModeActive() {
				next.ServeHTTP(w, r)
				return
			}

			path := r.URL.Path

			// Always allow health checks - canonical: /server/healthz per AI.md PART 13
			if path == "/server/healthz" || strings.HasSuffix(path, "/server/healthz") ||
				path == "/healthz" || path == "/api/healthz" {
				next.ServeHTTP(w, r)
				return
			}

			// Always allow API maintenance status endpoint
			if strings.HasSuffix(path, "/maintenance") || strings.HasSuffix(path, "/status") {
				next.ServeHTTP(w, r)
				return
			}

			// Always allow static assets and PWA root files (service worker and
			// manifest) so the installed app keeps working.
			if strings.HasPrefix(path, "/static/") ||
				path == "/sw.js" || path == "/manifest.json" {
				next.ServeHTTP(w, r)
				return
			}

			// Security records retain the normalized client identity for abuse investigation.
			if m.logManager != nil {
				m.logManager.Security().LogBlocked(m.clientIdentity(r), path, "maintenance")
			}

			// Preserve the maintenance response headers while rendering through the
			// shared public error page, including its theme and locale handling.
			w.Header().Set("Retry-After", "30")
			w.Header().Set("X-Maintenance-Mode", "true")
			w.Header().Set("X-Maintenance-Reason", "maintenance")

			if m.config == nil || m.renderer == nil {
				writeRecoveryHTMLStatus(w, r, http.StatusServiceUnavailable)
				return
			}

			server := &Server{config: m.config, renderer: m.renderer}
			if m.renderer.i18nManager != nil {
				server.i18nManager = m.renderer.i18nManager
			}
			data := server.newPageData(w, r, server.getI18nManager().T(i18n.RequestLanguage(r), "admin.maintenance_page.title"), "error")
			message := handler.GetMessage()
			if message == "" {
				message = server.getI18nManager().T(data.Lang, "errors.server_error_message")
			}
			page := ErrorPageData{
				PageData:   *data,
				StatusCode: http.StatusServiceUnavailable,
				StatusText: server.getI18nManager().T(data.Lang, "admin.maintenance_page.title"),
				Message:    message,
			}
			var body bytes.Buffer
			if err := m.renderer.RenderContext(r.Context(), &body, "error", page); err != nil {
				slog.Error("failed to render maintenance page", "error", err)
				server.renderTemplateFailure(w, r, http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			if _, err := w.Write(body.Bytes()); err != nil {
				slog.Debug("failed to write maintenance response", "error", err)
			}
		})
	}
}

// DegradedMode middleware handles degraded mode per AI.md PART 6
// Shows warnings to users when system is in degraded state
func (m *Middleware) DegradedMode(handler MaintenanceHandler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Check if in degraded mode (mode == 1)
			if handler.GetMaintenanceMode() == 1 {
				// Add header to indicate degraded state
				w.Header().Set("X-System-Status", "degraded")
			}

			next.ServeHTTP(w, r)
		})
	}
}

// URLNormalizeMiddleware normalizes URLs for consistent routing
// Per AI.md PART 16: collapses repeated slashes and removes trailing slashes
// (except for root "/"), redirecting only for the trailing-slash change.
// This middleware MUST be FIRST in the chain - before PathSecurityMiddleware
var repeatedPathSlashes = regexp.MustCompile(`/{2,}`)

func URLNormalizeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := repeatedPathSlashes.ReplaceAllString(r.URL.Path, "/")
		if p != r.URL.Path {
			r.URL.Path = p
			// The normalized path remains safely escaped by net/url.
			r.URL.RawPath = ""
		}

		// Root path "/" stays as-is
		if p == "/" {
			next.ServeHTTP(w, r)
			return
		}

		// Remove trailing slash (canonical form: no trailing slash)
		if strings.HasSuffix(p, "/") {
			// Exception: explicit file requests (e.g., /dir/index.html)
			filePath := strings.TrimSuffix(p, "/")
			lastSlash := strings.LastIndex(filePath, "/")
			if lastSlash >= 0 && !strings.Contains(filePath[lastSlash+1:], ".") {
				canonical := strings.TrimSuffix(p, "/")
				// Preserve query string
				if r.URL.RawQuery != "" {
					canonical += "?" + r.URL.RawQuery
				}
				status := http.StatusMovedPermanently
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					status = http.StatusPermanentRedirect
				}
				http.Redirect(w, r, canonical, status)
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

// TargetType represents the context type extracted from URL path.
// Per AI.md PART 11: this project has no admin UI, no user accounts,
// no organizations. The only valid context types are public routes and
// server pages (/server/*). All other paths are public.
type TargetType int

const (
	// TargetUnknown is an unknown/invalid target type
	TargetUnknown TargetType = iota
	// TargetPublic covers all public routes: /, /search, /api/{api_version}/*, /alerts/*, etc.
	TargetPublic
	// TargetServerPages covers /server/* operator-info pages (about, privacy, contact, etc.)
	TargetServerPages
)

// String returns the string representation of TargetType
func (t TargetType) String() string {
	switch t {
	case TargetPublic:
		return "public"
	case TargetServerPages:
		return "server"
	default:
		return "unknown"
	}
}

// RequestContext holds context extracted from URL path.
// Per AI.md PART 11: context is determined from URL path, not headers.
type RequestContext struct {
	Type TargetType
}

// extractContextFromPath determines context from URL path.
// Per AI.md PART 1: this project has two route families — /server/* pages and
// everything else (public). No admin UI, no user accounts, no org routes.
func extractContextFromPath(urlPath string) *RequestContext {
	p := strings.TrimPrefix(urlPath, "/")

	// API routes: strip /api/{version}/ and re-classify the sub-path
	if strings.HasPrefix(p, "api/") {
		parts := strings.SplitN(p, "/", 4)
		if len(parts) >= 3 {
			// parts[0]="api" parts[1]="v1" parts[2]=sub-resource
			p = strings.Join(parts[2:], "/")
		} else {
			return &RequestContext{Type: TargetPublic}
		}
	}

	// /server/* routes are operator-info pages
	if p == "server" || strings.HasPrefix(p, "server/") {
		return &RequestContext{Type: TargetServerPages}
	}

	return &RequestContext{Type: TargetPublic}
}

// GetRequestContext retrieves the request context from the request.
func GetRequestContext(r *http.Request) *RequestContext {
	if ctx := r.Context().Value("target_context"); ctx != nil {
		if rc, ok := ctx.(*RequestContext); ok {
			return rc
		}
	}
	return &RequestContext{Type: TargetUnknown}
}

// PathSecurityMiddleware normalizes paths and blocks traversal attempts.
// Per AI.md PART 5: blocks .., %2e%2e, and encoded traversal variants.
// MUST be middleware step 3 — after URLNormalize and RequestID, before all others.
func PathSecurityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		original := r.URL.Path

		// Check both raw path and URL-decoded for traversal
		// Note: r.URL.Path is already decoded by net/http, but check RawPath too
		rawPath := r.URL.RawPath
		if rawPath == "" {
			rawPath = r.URL.Path
		}

		// Block path traversal attempts (encoded and decoded); %2e = . so %2e%2e = ..
		if strings.Contains(original, "..") ||
			strings.Contains(rawPath, "..") ||
			strings.Contains(strings.ToLower(rawPath), "%2e") {
			localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
			return
		}

		// Normalize the path
		cleaned := path.Clean(original)

		// Ensure leading slash
		if !strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		}

		// Preserve trailing slash for directory paths
		if original != "/" && strings.HasSuffix(original, "/") && !strings.HasSuffix(cleaned, "/") {
			cleaned += "/"
		}

		// Update request
		r.URL.Path = cleaned

		next.ServeHTTP(w, r)
	})
}

// SecGPC handles the Sec-GPC (Global Privacy Control) request header per AI.md PART 11.
// When the browser signals GPC opt-out, the spec requires: set a request context flag,
// audit-log the signal, and skip any non-essential processing. This project has no
// personalization or behavioral analytics, so the flag is primarily a compliance hook.
func (m *Middleware) SecGPC(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signal := ""
		if strings.TrimSpace(r.Header.Get("Sec-GPC")) == "1" {
			signal = "gpc"
		} else if m.config != nil && m.config.Web.Headers.HonorDNT && strings.TrimSpace(r.Header.Get("DNT")) == "1" {
			signal = "dnt"
		}
		if signal != "" {
			ctx := context.WithValue(r.Context(), contextKey("gpc_opt_out"), true)
			ctx = context.WithValue(ctx, contextKey("privacy_signal"), signal)
			r = r.WithContext(ctx)
			// Keep a structured diagnostic and a compliance audit record without user content.
			slog.LogAttrs(r.Context(), slog.LevelInfo, "privacy signal opt-out honored",
				slog.String("signal", signal),
			)
			if m.logManager != nil && m.logManager.Audit() != nil {
				m.logManager.Audit().LogEvent(
					logging.AuditAction("compliance.gpc_honored"),
					logging.AuditCategoryCompliance,
					logging.AuditSeverityInfo,
					logging.AuditActor{Type: "anonymous"}, nil, "success",
					map[string]interface{}{"signal": signal}, "",
				)
			}
		}
		next.ServeHTTP(w, r)
	})
}

func privacySignalFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if signal, _ := r.Context().Value(contextKey("privacy_signal")).(string); signal != "" {
		return signal
	}
	if strings.TrimSpace(r.Header.Get("Sec-GPC")) == "1" {
		return "gpc"
	}
	return ""
}

func isPrivacyOptOut(r *http.Request) bool {
	return privacySignalFromRequest(r) != "" || (r != nil && strings.TrimSpace(r.Header.Get("Sec-GPC")) == "1")
}
