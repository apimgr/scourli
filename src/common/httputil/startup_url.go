package httputil

import (
	"log/slog"
	"net"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/apimgr/scourli/src/config"
)

type startupURLSettings struct {
	host      string
	basePath  string
	httpPort  int
	httpsPort int
	tls       bool
}

var (
	startupURLConfig         atomic.Pointer[startupURLSettings]
	invalidDomainWarnings    sync.Map
	unresolvedStartupWarning sync.Once
)

// ConfigureStartupURLResolver replaces the immutable settings used to build
// absolute URLs without a request. Readers see either the old or new snapshot.
func ConfigureStartupURLResolver(cfg *config.ServerConfig) {
	configureStartupURLResolver(cfg, nil)
}

// EnsureStartupURLResolver initializes the resolver only when startup has not
// already installed the live server snapshot.
func EnsureStartupURLResolver(cfg *config.ServerConfig) {
	if startupURLConfig.Load() == nil {
		ConfigureStartupURLResolver(cfg)
	}
}

// ConfigureStartupURLResolverForPorts uses ports already resolved by the
// listener setup, avoiding a second random-port selection for the banner.
func ConfigureStartupURLResolverForPorts(cfg *config.ServerConfig, httpPort, httpsPort int) {
	ports := [2]int{httpPort, httpsPort}
	configureStartupURLResolver(cfg, &ports)
}

func configureStartupURLResolver(cfg *config.ServerConfig, ports *[2]int) {
	if cfg == nil {
		startupURLConfig.Store(nil)
		ConfigureCustomDomains(config.CustomDomainsConfig{})
		ConfigureCustomDomainHosts("")
		configureDomainLearning(config.URLDetectionConfig{MinSamples: 3, SampleWindow: "5m"}, false)
		resetDomainLearningState()
		return
	}
	baseURL, appMode, httpPort, httpsPort, tlsEnabled := cfg.URLResolverSettings()
	ConfigureCustomDomains(cfg.Web.CustomDomains)
	ConfigureCustomDomainHosts(cfg.Server.FQDN)
	configureDomainLearning(cfg.URLDetectionSettings(), isDevelopmentMode(appMode))
	if ports != nil {
		httpPort, httpsPort = ports[0], ports[1]
	} else if previous := startupURLConfig.Load(); previous != nil {
		if httpPort == 0 {
			httpPort = previous.httpPort
		}
		if httpsPort == 0 {
			httpsPort = previous.httpsPort
		}
	}
	if override, ok := config.GetBaseURLOverride(); ok {
		baseURL = override
	}
	basePath, valid := safeStartupBasePath(baseURL)
	if !valid {
		slog.Warn("invalid configured URL path prefix; using root path")
		basePath = "/"
	}
	host := resolveStartupHost(os.Getenv("DOMAIN"), hostnameValue(), os.Getenv("HOSTNAME"), interfaceAddresses(), isDevelopmentMode(appMode))
	if host == "" {
		unresolvedStartupWarning.Do(func() {
			slog.Warn("public URL origin is unresolved; absolute URLs will be omitted")
		})
	}
	startupURLConfig.Store(&startupURLSettings{
		host: host, basePath: basePath, httpPort: httpPort,
		httpsPort: httpsPort, tls: tlsEnabled,
	})
}

// BuildStartupURL builds an absolute URL from the current configured resolver.
// It never consults request headers, Host, or server.fqdn.
func BuildStartupURL(pathValue string) (string, bool) {
	settings := startupURLConfig.Load()
	if settings == nil || settings.host == "" {
		return "", false
	}
	useHTTPS := settings.tls || settings.httpsPort > 0 || settings.httpPort == 443
	return buildStartupURL(settings, pathValue, useHTTPS)
}

// BuildStartupURLForListener builds the configured URL for one listener.
func BuildStartupURLForListener(pathValue string, https bool) (string, bool) {
	settings := startupURLConfig.Load()
	if settings == nil || settings.host == "" {
		return "", false
	}
	return buildStartupURL(settings, pathValue, https)
}

func buildStartupURL(settings *startupURLSettings, pathValue string, https bool) (string, bool) {
	scheme := "http"
	port := settings.httpPort
	if !https && port == 0 {
		return "", false
	}
	if https {
		scheme = "https"
		if settings.httpsPort > 0 {
			port = settings.httpsPort
		}
	}
	if (scheme == "http" && port == 443) || (scheme == "https" && port == 80) {
		return "", false
	}
	host := settings.host
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		host = "[" + host + "]"
	}
	if port > 0 && (scheme != "http" || port != 80) && (scheme != "https" || port != 443) {
		host = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
	}
	requestPath := strings.TrimSpace(pathValue)
	if requestPath != "" && !strings.HasPrefix(requestPath, "/") {
		requestPath = "/" + requestPath
	}
	fullPath := settings.basePath
	if requestPath != "" {
		fullPath = strings.TrimRight(fullPath, "/") + requestPath
		if fullPath == "" {
			fullPath = "/"
		}
	}
	parsed := url.URL{Scheme: scheme, Host: host, Path: fullPath}
	return parsed.String(), true
}

func safeStartupBasePath(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "/", true
	}
	if strings.ContainsAny(value, "\\?#") || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	if !strings.HasPrefix(value, "/") {
		value = "/" + value
	}
	clean := path.Clean(value)
	if clean == "." {
		clean = "/"
	}
	if clean == "/" {
		return clean, true
	}
	return strings.TrimRight(clean, "/"), true
}

func resolveStartupHost(domain, systemHostname, hostEnv string, addresses []net.Addr, development bool) string {
	if strings.TrimSpace(domain) != "" {
		primary := strings.TrimSpace(strings.Split(domain, ",")[0])
		if normalized, valid := config.NormalizeDomainEntry(primary); valid {
			primary = normalized
		}
		if host, ok := validStartupHostname(primary, development); ok {
			return host
		}
		if _, loaded := invalidDomainWarnings.LoadOrStore(primary, struct{}{}); !loaded {
			slog.Warn("invalid DOMAIN hostname; continuing URL detection")
		}
	}
	for _, candidate := range []string{systemHostname, hostEnv} {
		if host, ok := validStartupHostname(candidate, development); ok {
			return host
		}
	}
	for _, family := range []bool{true, false} {
		for _, address := range addresses {
			ip := addressIP(address)
			if ip == nil || (ip.To4() == nil) != family || !ip.IsGlobalUnicast() || ip.IsPrivate() {
				continue
			}
			return ip.String()
		}
	}
	return ""
}

func validStartupHostname(value string, development bool) (string, bool) {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	if host == "" || host == "localhost" || net.ParseIP(host) != nil ||
		strings.HasSuffix(host, ".onion") || strings.HasSuffix(host, ".i2p") || strings.HasSuffix(host, ".exit") ||
		!validRequestHostname(host) || !config.IsValidHost(host, development, config.ProjectName) {
		return "", false
	}
	return host, true
}

func addressIP(address net.Addr) net.IP {
	switch value := address.(type) {
	case *net.IPNet:
		return value.IP
	case *net.IPAddr:
		return value.IP
	default:
		return nil
	}
}

var (
	hostnameValue = func() string {
		value, _ := os.Hostname()
		return value
	}
	interfaceAddresses = func() []net.Addr {
		addresses, err := net.InterfaceAddrs()
		if err != nil {
			return nil
		}
		return addresses
	}
)

func isDevelopmentMode(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "dev", "devel", "development":
		return true
	default:
		return false
	}
}
