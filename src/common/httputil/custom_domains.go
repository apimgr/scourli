package httputil

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/config"
)

const (
	customDomainPositiveTTL = time.Hour
	customDomainNegativeTTL = 5 * time.Minute
)

type customDomainRecord struct {
	accepted bool
	expires  time.Time
}

type customDomainVerifier struct {
	mu         sync.Mutex
	config     config.CustomDomainsConfig
	lookup     func(context.Context, string) ([]netip.Addr, error)
	now        func() time.Time
	entries    map[string]customDomainRecord
	warned     map[string]struct{}
	public     map[netip.Addr]struct{}
	ownHosts   map[string]struct{}
	generation uint64
}

var customDomains = newCustomDomainVerifier()

func newCustomDomainVerifier() *customDomainVerifier {
	return &customDomainVerifier{
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			return addresses, err
		},
		now: time.Now, entries: make(map[string]customDomainRecord), warned: make(map[string]struct{}), public: make(map[netip.Addr]struct{}), ownHosts: make(map[string]struct{}),
	}
}

// ConfigureCustomDomainHosts sets the FQDN values explicitly configured for this server.
func ConfigureCustomDomainHosts(values string) {
	customDomains.mu.Lock()
	customDomains.ownHosts = make(map[string]struct{})
	for _, value := range strings.Split(values, ",") {
		if host, _, ok := parseRequestHost(value); ok {
			customDomains.ownHosts[host] = struct{}{}
		}
	}
	customDomains.mu.Unlock()
}

// IsConfiguredOwnHost reports whether host is one of the server's configured FQDN values.
func IsConfiguredOwnHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	customDomains.mu.Lock()
	_, found := customDomains.ownHosts[host]
	customDomains.mu.Unlock()
	return found
}

// SetCustomDomainPublicIPs replaces the detected public addresses used by DNS proof.
func SetCustomDomainPublicIPs(values ...string) {
	customDomains.mu.Lock()
	customDomains.public = make(map[netip.Addr]struct{})
	for _, value := range values {
		if address, err := netip.ParseAddr(strings.TrimSpace(value)); err == nil {
			customDomains.public[address.Unmap()] = struct{}{}
		}
	}
	customDomains.mu.Unlock()
}

// ConfigureCustomDomains updates DNS-only host acceptance settings.
func ConfigureCustomDomains(settings config.CustomDomainsConfig) {
	customDomains.mu.Lock()
	customDomains.config = settings
	customDomains.generation++
	customDomains.entries = make(map[string]customDomainRecord)
	customDomains.warned = make(map[string]struct{})
	customDomains.mu.Unlock()
}

// IsAcceptedCustomDomain verifies that host currently resolves to an address
// owned by this server, using the PART 14 positive and negative cache windows.
func IsAcceptedCustomDomain(host string) bool {
	return customDomains.accepts(host)
}

// IsOwnInterfaceHost accepts an address or system hostname belonging to this node.
func IsOwnInterfaceHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if hostname, err := os.Hostname(); err == nil && strings.EqualFold(strings.TrimSuffix(hostname, "."), host) {
		return host != ""
	}
	address, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	address = address.Unmap()
	customDomains.mu.Lock()
	_, found := customDomains.public[address]
	customDomains.mu.Unlock()
	if found {
		return true
	}
	interfaces, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, value := range interfaces {
		if prefix, err := netip.ParsePrefix(value.String()); err == nil && prefix.Addr().Unmap() == address {
			return true
		}
	}
	return false
}

func (v *customDomainVerifier) accepts(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if !validCustomDomainName(host) {
		return false
	}
	now := v.now()
	v.mu.Lock()
	if record, ok := v.entries[host]; ok && now.Before(record.expires) {
		v.mu.Unlock()
		return record.accepted
	}
	settings := v.config
	generation := v.generation
	public := make(map[netip.Addr]struct{}, len(v.public))
	for address := range v.public {
		public[address] = struct{}{}
	}
	if !settings.Enabled {
		v.entries[host] = customDomainRecord{expires: now.Add(customDomainNegativeTTL)}
		v.mu.Unlock()
		return false
	}
	v.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	addresses, err := v.lookup(ctx, host)
	cancel()
	accepted := err == nil && intersectsOwnAddresses(addresses, public)

	v.mu.Lock()
	defer v.mu.Unlock()
	if generation != v.generation {
		return false
	}
	if accepted && settings.Max > 0 {
		count := 0
		for name, record := range v.entries {
			if !now.Before(record.expires) {
				delete(v.entries, name)
				continue
			}
			if record.accepted {
				count++
			}
		}
		if _, exists := v.entries[host]; !exists && count >= settings.Max {
			accepted = false
			if _, warned := v.warned[host]; !warned {
				v.warned[host] = struct{}{}
				slog.Warn("custom domain acceptance limit reached", "host", host)
			}
		}
	}
	ttl := customDomainNegativeTTL
	if accepted {
		ttl = customDomainPositiveTTL
	}
	v.entries[host] = customDomainRecord{accepted: accepted, expires: now.Add(ttl)}
	return accepted
}

func validCustomDomainName(host string) bool {
	if !validRequestHostname(host) || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return false
	}
	for _, suffix := range []string{".localhost", ".local", ".test", ".invalid", ".example", ".onion", ".i2p", ".internal", ".home", ".lan"} {
		if strings.HasSuffix(host, suffix) {
			return false
		}
	}
	return true
}

func intersectsOwnAddresses(addresses []netip.Addr, public map[netip.Addr]struct{}) bool {
	own := make(map[netip.Addr]struct{}, len(public))
	for address := range public {
		own[address] = struct{}{}
	}
	for _, value := range config.GetAllDomains() {
		if ip := net.ParseIP(strings.Trim(value, "[]")); ip != nil {
			if address, ok := netip.AddrFromSlice(ip); ok {
				own[address.Unmap()] = struct{}{}
			}
		}
	}
	if interfaces, err := net.InterfaceAddrs(); err == nil {
		for _, value := range interfaces {
			if prefix, err := netip.ParsePrefix(value.String()); err == nil {
				own[prefix.Addr().Unmap()] = struct{}{}
			}
		}
	}
	for _, address := range addresses {
		if _, ok := own[address.Unmap()]; ok {
			return true
		}
	}
	return false
}
