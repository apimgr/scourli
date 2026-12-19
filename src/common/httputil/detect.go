package httputil

import (
	"context"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/search/src/config"
	"golang.org/x/net/publicsuffix"
)

// ProjectName is the name of this project, used for CLI client detection
const ProjectName = "search"

// IsOurCliClient detects our own CLI client
// Our CLI is INTERACTIVE (TUI/GUI) - receives JSON, renders itself
// Per AI.md PART 14: Client Type Detection & Response
func IsOurCliClient(r *http.Request) bool {
	ua := r.Header.Get("User-Agent")
	return strings.HasPrefix(ua, ProjectName+"-cli/")
}

// IsTextBrowser detects text-mode browsers (lynx, w3m, links, etc.)
// Text browsers are INTERACTIVE but do NOT support JavaScript
// They receive no-JS HTML alternative (server-rendered, standard form POST)
// Per AI.md PART 14: Client Type Detection & Response
func IsTextBrowser(r *http.Request) bool {
	ua := strings.ToLower(r.Header.Get("User-Agent"))

	// Text browsers - INTERACTIVE, NO JavaScript support
	// Format: "browser/" or "browser " (links uses space)
	textBrowsers := []string{
		// Lynx - classic text browser
		"lynx/",
		// w3m - text browser with table support
		"w3m/",
		// Links - text browser (note: space after)
		"links ",
		// Links alternative format
		"links/",
		// ELinks - enhanced links
		"elinks/",
		// Browsh - modern text browser
		"browsh/",
		// Carbonyl - Chromium in terminal
		"carbonyl/",
		// NetSurf - lightweight browser (limited JS)
		"netsurf",
	}
	for _, browser := range textBrowsers {
		if strings.Contains(ua, browser) {
			return true
		}
	}
	return false
}

// IsHttpTool detects HTTP tools (curl, wget, httpie, etc.)
// HTTP tools are NON-INTERACTIVE - they just dump output
// Per AI.md PART 14: Client Type Detection & Response
func IsHttpTool(r *http.Request) bool {
	ua := strings.ToLower(r.Header.Get("User-Agent"))

	httpTools := []string{
		"curl/", "wget/", "httpie/", "xh/", "hurl/", "libcurl/",
		"python-requests/", "python-urllib/", "python-httpx/", "aiohttp/", "urllib3/",
		"go-http-client/", "go-resty/", "fasthttp", "reqwest/", "ureq/", "hyper/",
		"axios/", "node-fetch/", "undici", "superagent/", "deno/", "bun/",
		"okhttp/", "apache-httpclient/", "java/", "guzzlehttp/", "libwww-perl/", "lwp-trivial/", "faraday", "dart/", "windowspowershell/",
		"postmanruntime/", "insomnia/", "bruno-runtime/", "k6/",
	}
	for _, tool := range httpTools {
		if strings.Contains(ua, tool) {
			return true
		}
	}
	return false
}

// IsNonInteractiveClient detects non-interactive clients (HTTP tools)
// These clients just dump output and don't interact with forms
// Per AI.md PART 14: Non-interactive tools get pre-formatted text
func IsNonInteractiveClient(r *http.Request) bool {
	return IsHttpTool(r)
}

// IsBrowser detects if the request is from a regular browser
// Regular browsers get full HTML with JavaScript
// Per AI.md PART 14: Client Type Detection & Response
func IsBrowser(r *http.Request) bool {
	ua := strings.ToLower(r.Header.Get("User-Agent"))

	// Common browser signatures
	browserSignatures := []string{
		"mozilla/",
		"chrome/",
		"safari/",
		"firefox/",
		"edge/",
		"opera/",
		"msie",
		"trident/",
	}

	// Check if it's a known non-browser first
	if IsOurCliClient(r) || IsTextBrowser(r) || IsHttpTool(r) {
		return false
	}

	// Check for browser signatures
	for _, sig := range browserSignatures {
		if strings.Contains(ua, sig) {
			return true
		}
	}

	accept := r.Header.Get("Accept")
	if acceptsExplicitMediaType(accept, "application/json") || acceptsExplicitMediaType(accept, "text/plain") {
		return false
	}
	return true
}

// DetectClientType returns the type of client making the request
// Per AI.md PART 14: Client Type Detection & Response
type ClientType int

const (
	ClientTypeUnknown ClientType = iota
	// Regular browser - gets full HTML with JS
	ClientTypeBrowser
	// Text browser (lynx, w3m) - gets HTML without JS
	ClientTypeTextBrowser
	// HTTP tool (curl, wget) - gets formatted text
	ClientTypeHttpTool
	// Our CLI client - gets JSON
	ClientTypeOurCLI
	// API client - gets JSON
	ClientTypeAPI
	// Explicit plain-text preference
	ClientTypePlainText
)

// String returns the string representation of ClientType
func (c ClientType) String() string {
	switch c {
	case ClientTypeBrowser:
		return "browser"
	case ClientTypeTextBrowser:
		return "text_browser"
	case ClientTypeHttpTool:
		return "http_tool"
	case ClientTypeOurCLI:
		return "our_cli"
	case ClientTypeAPI:
		return "api"
	case ClientTypePlainText:
		return "plain_text"
	default:
		return "unknown"
	}
}

// DetectClientType determines the type of client from the request
// Per AI.md PART 14: Client Type Detection & Response
func DetectClientType(r *http.Request) ClientType {
	accept := r.Header.Get("Accept")
	switch {
	case acceptsExplicitMediaType(accept, "application/json"):
		return ClientTypeAPI
	case acceptsExplicitMediaType(accept, "text/html"):
		return ClientTypeBrowser
	case acceptsExplicitMediaType(accept, "text/plain"):
		return ClientTypePlainText
	}

	// Check for our CLI client first
	if IsOurCliClient(r) {
		return ClientTypeOurCLI
	}

	// Check for text browsers
	if IsTextBrowser(r) {
		return ClientTypeTextBrowser
	}

	// Check for HTTP tools
	if IsHttpTool(r) {
		return ClientTypeHttpTool
	}

	// Check if it's a browser
	if IsBrowser(r) {
		return ClientTypeBrowser
	}

	return ClientTypeBrowser
}

// GetPreferredFormat returns the preferred response format based on client type
// Per AI.md PART 14: Content Negotiation Priority
func GetPreferredFormat(r *http.Request) string {
	if strings.HasSuffix(r.URL.Path, ".txt") {
		return "text/plain"
	}

	accept := r.Header.Get("Accept")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if acceptsExplicitMediaType(accept, "application/json") {
			return "application/json"
		}
		if acceptsExplicitMediaType(accept, "text/plain") {
			return "text/plain"
		}
		if IsNonInteractiveClient(r) || IsTextBrowser(r) {
			return "text/plain"
		}
		return "application/json"
	}

	switch {
	case acceptsExplicitMediaType(accept, "application/json"):
		return "application/json"
	case acceptsExplicitMediaType(accept, "text/html"):
		return "text/html"
	case acceptsExplicitMediaType(accept, "text/plain"):
		return "text/plain"
	}

	// 3. Detect client type and return appropriate format
	clientType := DetectClientType(r)

	switch clientType {
	case ClientTypeOurCLI, ClientTypeAPI:
		return "application/json"
	case ClientTypeHttpTool:
		return "text/plain"
	case ClientTypePlainText:
		return "text/plain"
	case ClientTypeTextBrowser, ClientTypeBrowser:
		return "text/html"
	default:
		// Default based on path
		if strings.HasPrefix(r.URL.Path, "/api/") {
			return "application/json"
		}
		return "text/html"
	}
}

func acceptsExplicitMediaType(accept, mediaType string) bool {
	for _, part := range strings.Split(accept, ",") {
		parsedType, params, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err != nil || !strings.EqualFold(parsedType, mediaType) {
			continue
		}
		if q, ok := params["q"]; ok {
			quality, err := strconv.ParseFloat(q, 64)
			if err != nil || quality <= 0 || quality > 1 {
				continue
			}
		}
		return true
	}
	return false
}

// additionalTrustedProxies holds extra IPs/CIDRs beyond always-trusted private ranges.
// Set once at startup via SetAdditionalTrustedProxies.
var (
	additionalTrustedProxies    []*net.IPNet
	additionalTrustedProxyNames []string
	listenTrustedProxies        []*net.IPNet
	clientIPHeader              = "auto"
	additionalTrustedProxiesMu  sync.RWMutex
	trustedProxyDNSMu           sync.Mutex
	trustedProxyDNSCache        = map[string]trustedProxyDNSResult{}
	trustedProxyLookupIP        = func(ctx context.Context, host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, "ip", host)
	}
	trustedProxyNow = time.Now
)

type trustedProxyDNSResult struct {
	nets    []*net.IPNet
	updated time.Time
}

const trustedProxyDNSRefresh = 5 * time.Minute

// alwaysTrustedCIDRs lists private and loopback ranges that are always trusted.
// Per AI.md PART 12: loopback, RFC1918, fc00::/7, link-local always trusted.
var alwaysTrustedCIDRs = func() []*net.IPNet {
	cidrs := []string{
		// Loopback IPv4.
		"127.0.0.0/8",
		// Loopback IPv6.
		"::1/128",
		// RFC 1918.
		"10.0.0.0/8",
		// RFC 1918.
		"172.16.0.0/12",
		// RFC 1918.
		"192.168.0.0/16",
		// RFC 4193 unique-local.
		"fc00::/7",
		// Link-local IPv4.
		"169.254.0.0/16",
		// Link-local IPv6.
		"fe80::/10",
	}
	nets := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err == nil {
			nets = append(nets, ipNet)
		}
	}
	return nets
}()

// SetAdditionalTrustedProxies configures extra IPs/CIDRs beyond always-trusted private ranges.
// Call once at startup with server.trusted_proxies.additional from config.
// Plain IPs are auto-expanded to /32 (IPv4) or /128 (IPv6).
func SetAdditionalTrustedProxies(additional []string) {
	setTrustedProxySettings(additional, "auto", "")
}

// SetTrustedProxySettings configures the trusted proxy allow-list, client-IP
// header selection, and the subnet attached to the configured listen address.
func SetTrustedProxySettings(additional []string, header, listenAddress string) {
	setTrustedProxySettings(additional, header, listenAddress)
}

func setTrustedProxySettings(additional []string, header, listenAddress string) {
	parsed := make([]*net.IPNet, 0, len(additional))
	names := make([]string, 0, len(additional))
	for _, s := range additional {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		// Try parsing as CIDR first
		_, ipNet, err := net.ParseCIDR(s)
		if err == nil {
			parsed = append(parsed, ipNet)
			continue
		}
		// Try as plain IP, expand to /32 (IPv4) or /128 (IPv6)
		ip := net.ParseIP(s)
		if ip == nil {
			if strings.ContainsAny(s, "/:@[] \t\r\n") {
				continue
			}
			names = append(names, strings.TrimSuffix(strings.ToLower(s), "."))
			continue
		}
		cidr := s + "/32"
		if ip.To4() == nil {
			cidr = s + "/128"
		}
		_, ipNet, err = net.ParseCIDR(cidr)
		if err == nil {
			parsed = append(parsed, ipNet)
		}
	}
	listenNetworks := listenAddressNetworks(listenAddress)
	if strings.TrimSpace(header) == "" {
		header = "auto"
	}
	if !validClientIPHeader(header) {
		header = "auto"
	}
	additionalTrustedProxiesMu.Lock()
	additionalTrustedProxies = parsed
	additionalTrustedProxyNames = names
	listenTrustedProxies = listenNetworks
	clientIPHeader = strings.ToLower(strings.TrimSpace(header))
	additionalTrustedProxiesMu.Unlock()
	refreshTrustedProxyNames(names)
}

func validClientIPHeader(header string) bool {
	switch strings.ToLower(strings.TrimSpace(header)) {
	case "auto", "x-forwarded-for", "forwarded", "cf-connecting-ip", "true-client-ip", "x-real-ip", "x-client-ip":
		return true
	default:
		return false
	}
}

func listenAddressNetworks(listenAddress string) []*net.IPNet {
	host, _, err := net.SplitHostPort(strings.TrimSpace(listenAddress))
	if err != nil {
		host = strings.Trim(strings.TrimSpace(listenAddress), "[]")
	}
	address, err := netip.ParseAddr(host)
	if err != nil || address.IsUnspecified() {
		return nil
	}
	address = address.Unmap()
	bits := 64
	if address.Is4() {
		bits = 24
	}
	prefix := netip.PrefixFrom(address, bits).Masked()
	_, network, err := net.ParseCIDR(prefix.String())
	if err != nil {
		return nil
	}
	return []*net.IPNet{network}
}

// isTrustedProxy returns true if remoteAddr is in the always-trusted private ranges
// or in the configured additional trusted proxies list.
// remoteAddr should be in "IP:port" or "IP" format (from r.RemoteAddr).
func isTrustedProxy(remoteAddr string) bool {
	address, ok := normalizeClientAddress(remoteAddr)
	if !ok {
		return false
	}
	ip := net.ParseIP(address.String())
	// Check always-trusted private/loopback ranges
	for _, cidr := range alwaysTrustedCIDRs {
		if cidr.Contains(ip) {
			return true
		}
	}
	// Check additional configured proxies
	additionalTrustedProxiesMu.RLock()
	additional := additionalTrustedProxies
	additionalTrustedProxiesMu.RUnlock()
	for _, cidr := range additional {
		if cidr.Contains(ip) {
			return true
		}
	}
	additionalTrustedProxiesMu.RLock()
	listen := append([]*net.IPNet(nil), listenTrustedProxies...)
	additionalTrustedProxiesMu.RUnlock()
	for _, cidr := range listen {
		if cidr.Contains(ip) {
			return true
		}
	}
	additionalTrustedProxiesMu.RLock()
	names := append([]string(nil), additionalTrustedProxyNames...)
	additionalTrustedProxiesMu.RUnlock()
	return trustedProxyNameMatches(ip, names)
}

// IsTrustedProxyWithAdditional reports whether an address is in an always-
// trusted network or a configured IP, CIDR, or DNS-name proxy entry.
func IsTrustedProxyWithAdditional(ipAddress string, additional []string) bool {
	address, ok := normalizeClientAddress(ipAddress)
	if !ok {
		return false
	}
	ip := net.ParseIP(address.String())
	for _, cidr := range alwaysTrustedCIDRs {
		if cidr.Contains(ip) {
			return true
		}
	}
	additionalTrustedProxiesMu.RLock()
	listen := append([]*net.IPNet(nil), listenTrustedProxies...)
	additionalTrustedProxiesMu.RUnlock()
	for _, cidr := range listen {
		if cidr.Contains(ip) {
			return true
		}
	}
	var names []string
	for _, entry := range additional {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			if network.Contains(ip) {
				return true
			}
			continue
		}
		if parsed := net.ParseIP(entry); parsed != nil {
			if parsed.Equal(ip) {
				return true
			}
			continue
		}
		if !strings.ContainsAny(entry, "/:@[] \t\r\n") {
			names = append(names, strings.TrimSuffix(strings.ToLower(entry), "."))
		}
	}
	return trustedProxyNameMatches(ip, names)
}

func trustedProxyNameMatches(ip net.IP, names []string) bool {
	for _, name := range names {
		for _, network := range resolveTrustedProxyName(name) {
			if network.Contains(ip) {
				return true
			}
		}
	}
	return false
}

func resolveTrustedProxyName(name string) []*net.IPNet {
	trustedProxyDNSMu.Lock()
	entry, exists := trustedProxyDNSCache[name]
	if exists && trustedProxyNow().Sub(entry.updated) < trustedProxyDNSRefresh {
		trustedProxyDNSMu.Unlock()
		return entry.nets
	}
	trustedProxyDNSMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	addresses, err := trustedProxyLookupIP(ctx, name)
	var networks []*net.IPNet
	if err == nil {
		for _, ip := range addresses {
			bits := 128
			if ip.To4() != nil {
				bits = 32
			}
			mask := net.CIDRMask(bits, bits)
			networks = append(networks, &net.IPNet{IP: ip, Mask: mask})
		}
	}
	trustedProxyDNSMu.Lock()
	trustedProxyDNSCache[name] = trustedProxyDNSResult{nets: networks, updated: trustedProxyNow()}
	trustedProxyDNSMu.Unlock()
	if err != nil {
		return nil
	}
	return networks
}

func refreshTrustedProxyNames(names []string) {
	for _, name := range names {
		_ = resolveTrustedProxyName(name)
	}
}

// GetClientIP extracts the canonical client IP using configured proxy trust.
// Forwarded headers are ignored unless the immediate peer is trusted.
func GetClientIP(r *http.Request) string {
	return resolveClientIP(r, nil, "")
}

// GetClientIPWithAdditional resolves a request IP using an explicit proxy list.
func GetClientIPWithAdditional(r *http.Request, additional []string) string {
	return resolveClientIP(r, additional, "")
}

func resolveClientIP(r *http.Request, additional []string, overrideHeader string) string {
	peer, ok := normalizeClientAddress(r.RemoteAddr)
	if !ok {
		return ""
	}
	peerString := peer.String()
	if !isTrustedProxy(peerString) && !IsTrustedProxyWithAdditional(peerString, additional) {
		return peerString
	}
	additionalTrustedProxiesMu.RLock()
	headerMode := clientIPHeader
	additionalTrustedProxiesMu.RUnlock()
	if overrideHeader != "" {
		headerMode = strings.ToLower(strings.TrimSpace(overrideHeader))
	}
	if !validClientIPHeader(headerMode) {
		headerMode = "auto"
	}
	var headerModes []string
	if headerMode == "auto" {
		headerModes = []string{"x-forwarded-for", "forwarded", "cf-connecting-ip", "true-client-ip", "x-real-ip", "x-client-ip"}
	} else {
		headerModes = []string{headerMode}
	}
	for _, mode := range headerModes {
		values := r.Header.Values(http.CanonicalHeaderKey(mode))
		if len(values) == 0 {
			continue
		}
		if mode != "x-forwarded-for" && mode != "forwarded" {
			if len(values) != 1 {
				continue
			}
			if address, ok := normalizeClientAddress(strings.TrimSpace(values[0])); ok {
				return address.String()
			}
			continue
		}
		var hops []string
		for _, value := range values {
			if mode == "forwarded" {
				hops = append(hops, forwardedForValues(value)...)
			} else {
				hops = append(hops, strings.Split(value, ",")...)
			}
		}
		if len(hops) == 0 {
			continue
		}
		if len(hops) > 32 {
			hops = hops[len(hops)-32:]
		}
		nearest := peerString
		var leftmost string
		for index := len(hops) - 1; index >= 0; index-- {
			address, ok := normalizeClientAddress(strings.TrimSpace(hops[index]))
			if !ok {
				return nearest
			}
			current := address.String()
			leftmost = current
			nearest = current
			if !isTrustedProxy(current) && !IsTrustedProxyWithAdditional(current, additional) {
				return current
			}
		}
		if leftmost != "" {
			return leftmost
		}
	}
	return peerString
}

func forwardedForValues(value string) []string {
	var values []string
	for _, element := range strings.Split(value, ",") {
		for _, parameter := range strings.Split(element, ";") {
			name, value, ok := strings.Cut(strings.TrimSpace(parameter), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(name), "for") {
				continue
			}
			value = strings.TrimSpace(value)
			if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
				value = value[1 : len(value)-1]
			}
			values = append(values, value)
			break
		}
	}
	return values
}

func normalizeClientAddress(value string) (netip.Addr, bool) {
	value = strings.TrimSpace(value)
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	} else if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		value = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
	}
	if zone := strings.LastIndexByte(value, '%'); zone >= 0 {
		value = value[:zone]
	}
	address, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Addr{}, false
	}
	return address.Unmap(), true
}

// GetBaseURLFromRequest returns the base URL path prefix from the request.
// Per AI.md PART 12: X-Forwarded headers only honored from trusted proxies.
// Priority: X-Forwarded-Prefix → X-Forwarded-Path → X-Script-Name → config → "/"
func GetBaseURLFromRequest(r *http.Request) string {
	if _, ok := OverlayURLFromRequest(r); ok {
		if baseURL, configured := serverBaseURLFromRequest(r); configured {
			return normalizeBasePath(baseURL)
		}
		return config.GetBaseURL()
	}
	if isTrustedProxy(r.RemoteAddr) {
		if prefix := r.Header.Get("X-Forwarded-Prefix"); prefix != "" {
			return normalizeBasePath(prefix)
		}
		if path := r.Header.Get("X-Forwarded-Path"); path != "" {
			return normalizeBasePath(path)
		}
		if scriptName := r.Header.Get("X-Script-Name"); scriptName != "" {
			return normalizeBasePath(scriptName)
		}
	}
	if baseURL, ok := serverBaseURLFromRequest(r); ok {
		return normalizeBasePath(baseURL)
	}
	return config.GetBaseURL()
}

// GetProtoFromRequest returns the protocol from the request.
// Per AI.md PART 12: X-Forwarded headers only honored from trusted proxies.
// Priority: X-Forwarded-Proto → X-Forwarded-Protocol → X-Forwarded-Ssl → X-Url-Scheme → X-Scheme → Forwarded → TLS → "http"
func GetProtoFromRequest(r *http.Request) string {
	if _, ok := OverlayURLFromRequest(r); ok {
		return "http"
	}
	if isTrustedProxy(r.RemoteAddr) {
		for _, header := range []string{"X-Forwarded-Proto", "X-Forwarded-Protocol", "X-Url-Scheme", "X-Scheme"} {
			if proto := normalizeProxyProtocol(firstHeaderValue(r.Header.Values(header))); proto != "" {
				return proto
			}
		}
		if ssl := strings.ToLower(strings.TrimSpace(firstHeaderValue(r.Header.Values("X-Forwarded-Ssl")))); ssl == "on" {
			return "https"
		} else if ssl == "off" {
			return "http"
		}
		if frontEndHTTPS := strings.ToLower(strings.TrimSpace(firstHeaderValue(r.Header.Values("Front-End-Https")))); frontEndHTTPS == "on" {
			return "https"
		} else if frontEndHTTPS == "off" {
			return "http"
		}
		if proto := normalizeProxyProtocol(parseForwardedProto(firstHeaderValue(r.Header.Values("Forwarded")))); proto != "" {
			return proto
		}
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func normalizeProxyProtocol(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "http":
		return "http"
	case "https":
		return "https"
	default:
		return ""
	}
}

// parseForwardedProto extracts the proto value from an RFC 7239 Forwarded header.
// Example: "for=10.0.0.1; proto=https" → "https"
func parseForwardedProto(fwd string) string {
	for _, part := range strings.Split(fwd, ";") {
		part = strings.TrimSpace(part)
		if after, ok := strings.CutPrefix(strings.ToLower(part), "proto="); ok {
			return strings.Trim(strings.TrimSpace(after), `"`)
		}
	}
	return ""
}

// GetHostFromRequest returns the host from the request.
// Per AI.md PART 12: X-Forwarded headers only honored from trusted proxies.
// Priority: X-Forwarded-Host → X-Real-Host → X-Original-Host → Host header
func GetHostFromRequest(r *http.Request) string {
	return GetHostFromRequestFor(r, config.ProjectName, learningDevelopmentMode())
}

// GetHostFromRequestFor resolves a request host using the configured project identity.
func GetHostFromRequestFor(r *http.Request, projectName string, devMode bool) string {
	if overlay, ok := OverlayURLFromRequest(r); ok {
		return overlay.Host
	}
	if isTrustedProxy(r.RemoteAddr) {
		for _, header := range []string{"X-Forwarded-Host", "X-Real-Host", "X-Original-Host"} {
			if value := firstHeaderValue(r.Header.Values(header)); value != "" {
				if host, port, ok := parseRequestHost(value); ok {
					observeTrustedProxyDomain(host, GetProtoFromRequest(r))
					return formatRequestHost(host, port)
				}
			}
		}
	}
	domains := config.GetAllDomains()
	if host, port, ok := parseRequestHost(r.Host); ok && (requestHostAllowed(host, domains) || learnedHostAllowed(host, domains)) {
		return formatRequestHost(host, port)
	}
	return GetFQDN(projectName, devMode)
}

func firstHeaderValue(values []string) string {
	for _, value := range values {
		if index := strings.IndexByte(value, ','); index >= 0 {
			value = value[:index]
		}
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func parseRequestHost(raw string) (string, string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "/?#@ \t\r\n") {
		return "", "", false
	}

	host, port := raw, ""
	if strings.HasPrefix(raw, "[") {
		if parsedHost, parsedPort, err := net.SplitHostPort(raw); err == nil {
			host, port = parsedHost, parsedPort
		} else if strings.HasSuffix(raw, "]") {
			host = raw[1 : len(raw)-1]
		} else {
			return "", "", false
		}
	} else if ip := net.ParseIP(raw); ip != nil {
		host = raw
	} else if strings.Contains(raw, ":") {
		parsedHost, parsedPort, err := net.SplitHostPort(raw)
		if err != nil {
			return "", "", false
		}
		host, port = parsedHost, parsedPort
	}

	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsLoopback() {
			return "", "", false
		}
	} else if !validRequestHostname(host) {
		return "", "", false
	}
	if port != "" {
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 1 || portNumber > 65535 {
			return "", "", false
		}
	}
	return host, port, true
}

func validRequestHostname(host string) bool {
	if host == "" || host == "localhost" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
				return false
			}
		}
	}
	return true
}

func formatRequestHost(host, port string) string {
	if port != "" {
		return net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

func requestHostAllowed(host string, domains []string) bool {
	if len(domains) == 0 {
		return true
	}
	for _, domain := range domains {
		configuredHost, _, ok := parseRequestHost(domain)
		if !ok {
			continue
		}
		if host == configuredHost {
			return true
		}
	}
	if len(domains) < 2 {
		return false
	}
	var inferredBase string
	for index, domain := range domains {
		configuredHost, _, ok := parseRequestHost(domain)
		if !ok {
			return false
		}
		base, err := publicsuffix.EffectiveTLDPlusOne(configuredHost)
		if err != nil {
			return false
		}
		if index == 0 {
			inferredBase = base
		} else if !strings.EqualFold(inferredBase, base) {
			return false
		}
	}
	return inferredBase != "" && host != inferredBase && strings.HasSuffix(host, "."+inferredBase)
}

// GetPortFromRequest returns the port from the request.
// Per AI.md PART 12: X-Forwarded headers only honored from trusted proxies.
// Priority: X-Forwarded-Port → Host header → Proto default
func GetPortFromRequest(r *http.Request) string {
	if _, ok := OverlayURLFromRequest(r); ok {
		return ""
	}
	if isTrustedProxy(r.RemoteAddr) {
		if port := validProxyPort(firstHeaderValue(r.Header.Values("X-Forwarded-Port"))); port != "" {
			return port
		}
		if port := validProxyPort(firstHeaderValue(r.Header.Values("X-Real-Port"))); port != "" {
			return port
		}
	}
	if _, port, ok := parseRequestHost(GetHostFromRequest(r)); ok && port != "" {
		return port
	}
	if port := serverPortFromRequest(r, GetProtoFromRequest(r)); port != "" {
		return port
	}
	// Default based on protocol
	if GetProtoFromRequest(r) == "https" {
		return "443"
	}
	return "80"
}

func validProxyPort(value string) string {
	port := strings.TrimSpace(value)
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return ""
	}
	return port
}

// GetURLVars returns the resolved proto, fqdn, and port from the request.
// Port is the empty string when it is the default for the protocol (80/443).
// Per AI.md PART 12: reverse-proxy headers honored only from trusted proxies.
func GetURLVars(r *http.Request) (proto, fqdn, port string) {
	if overlay, ok := OverlayURLFromRequest(r); ok {
		return "http", overlay.Host, ""
	}
	proto = GetProtoFromRequest(r)
	fqdn = GetHostFromRequest(r)
	port = GetPortFromRequest(r)
	if host, _, ok := parseRequestHost(fqdn); ok {
		fqdn = host
	}
	// Suppress default ports (80 for http, 443 for https)
	if (proto == "http" && port == "80") || (proto == "https" && port == "443") {
		port = ""
	}
	return proto, fqdn, port
}

// BuildURL constructs a full URL from request context.
// Default ports (:80 and :443) are never included in the output.
// Per AI.md PART 12: reverse-proxy headers honored only from trusted proxies.
func BuildURL(r *http.Request, path string) string {
	proto, fqdn, port := GetURLVars(r)
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if fqdn == "" {
		return path
	}
	baseURL := GetBaseURLFromRequest(r)
	var fullPath string
	if path == "" {
		fullPath = strings.TrimRight(baseURL, "/")
	} else if baseURL == "/" {
		fullPath = path
	} else {
		fullPath = strings.TrimRight(baseURL, "/") + path
	}
	urlHost := fqdn
	if ip := net.ParseIP(fqdn); ip != nil && ip.To4() == nil {
		urlHost = "[" + fqdn + "]"
	}
	if port == "" {
		return proto + "://" + urlHost + fullPath
	}
	return proto + "://" + urlHost + ":" + port + fullPath
}

// BuildAbsoluteURL returns an absolute URL when a safe host resolves.
func BuildAbsoluteURL(r *http.Request, path string) (string, bool) {
	value := BuildURL(r, path)
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", false
	}
	return value, true
}

// BuildFullURL is a backward-compatible alias for BuildURL.
// Deprecated: use BuildURL instead.
func BuildFullURL(r *http.Request, path string) string {
	return BuildURL(r, path)
}

// normalizeBasePath normalizes a base path
func normalizeBasePath(path string) string {
	if path == "" {
		return "/"
	}
	// Ensure it starts with /
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	// Remove trailing slash unless it's just "/"
	if len(path) > 1 && strings.HasSuffix(path, "/") {
		path = path[:len(path)-1]
	}
	return path
}
