package httputil

import (
	"net"
	"os"
	"strings"
	"sync"

	"github.com/apimgr/scourli/src/config"
)

var resolvedPublicIPs = struct {
	sync.RWMutex
	ipv4 string
	ipv6 string
}{}

var fqdnOSHostname = os.Hostname

// SetDiscoveredPublicIPs shares refreshed public addresses with host resolution.
func SetDiscoveredPublicIPs(ipv4, ipv6 string) {
	resolvedPublicIPs.Lock()
	resolvedPublicIPs.ipv4 = ipv4
	resolvedPublicIPs.ipv6 = ipv6
	resolvedPublicIPs.Unlock()
}

// GetFQDN resolves the static host fallback used when a request has no allowed host.
func GetFQDN(projectName string, devMode bool) string {
	if os.Getenv("DOMAIN") != "" {
		for _, candidate := range config.GetAllDomains() {
			if IsOverlayAddress(candidate) {
				continue
			}
			if hostname, ok := ValidResolvedHostname(candidate, devMode, projectName); ok {
				return hostname
			}
		}
	}

	if hostname, err := fqdnOSHostname(); err == nil {
		if resolved, ok := ValidResolvedHostname(hostname, devMode, projectName); ok {
			return resolved
		}
	}

	if hostname := os.Getenv("HOSTNAME"); hostname != "" {
		if resolved, ok := ValidResolvedHostname(hostname, devMode, projectName); ok {
			return resolved
		}
	}

	if ipv6 := GetGlobalIPv6(); ipv6 != "" {
		return ipv6
	}
	return GetGlobalIPv4()
}

// IsOverlayAddress reports whether host belongs to an overlay network.
func IsOverlayAddress(host string) bool {
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, suffix := range []string{".onion", ".i2p", ".exit"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// GetGlobalIPv6 returns a discovered or locally assigned public IPv6 address.
func GetGlobalIPv6() string {
	resolvedPublicIPs.RLock()
	cached := resolvedPublicIPs.ipv6
	resolvedPublicIPs.RUnlock()
	if cached != "" {
		return cached
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, address := range addresses {
		if ipNet, ok := address.(*net.IPNet); ok {
			ip := ipNet.IP
			if ip.To4() == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() {
				return ip.String()
			}
		}
	}
	return ""
}

// GetGlobalIPv4 returns a discovered or locally assigned public IPv4 address.
func GetGlobalIPv4() string {
	resolvedPublicIPs.RLock()
	cached := resolvedPublicIPs.ipv4
	resolvedPublicIPs.RUnlock()
	if cached != "" {
		return cached
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, address := range addresses {
		if ipNet, ok := address.(*net.IPNet); ok {
			ip := ipNet.IP
			if ip4 := ip.To4(); ip4 != nil && ip.IsGlobalUnicast() && !ip.IsPrivate() {
				return ip4.String()
			}
		}
	}
	return ""
}

// ValidResolvedHostname normalizes and validates a static hostname candidate.
func ValidResolvedHostname(value string, devMode bool, projectName string) (string, bool) {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	if host == "" || host == "localhost" || net.ParseIP(host) != nil || IsOverlayAddress(host) ||
		!validDNSLabels(host) || !config.IsValidHost(host, devMode, projectName) {
		return "", false
	}
	return host, true
}

func validDNSLabels(host string) bool {
	if len(host) > 253 {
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
