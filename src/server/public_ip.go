// Public IP cache and refresher.
//
// Per AI.md PART 8 step 16: a hardcoded `public_ip_refresh` scheduler task
// runs on startup and every 12 hours, queries a small set of well-known
// "what is my IP" endpoints, and caches the result in memory for server
// components that need the host's own public address.
//
// Privacy note: this only reads the *server's* own public IP, not any user's
// IP. The cached value is never persisted to disk and never logged.
package server

import (
	"context"
	"errors"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	sslresolver "github.com/apimgr/scourli/src/ssl"
)

// publicIPProviders is the fallback chain used to discover the server's
// public IPv4 address. The providers return only an IP literal in the body.
var publicIPProviders = []string{
	"http://ifcfg.us",
	"http://ifconfig.co/ip",
	"http://ifconfig.me/ip",
	"http://api.ipify.org",
	"http://icanhazip.com",
	"http://checkip.amazonaws.com",
}

// publicIPCache holds the last known good public IPv4 address.
type publicIPCache struct {
	mu        sync.RWMutex
	ip        string
	ipv6      string
	updatedAt time.Time
}

// publicIP is the process-wide cache. It is populated by the
// public_ip_refresh scheduler task and consumed by FQDN detection.
var publicIP = &publicIPCache{}

// GetPublicIP returns the most recently cached server public IPv4 address
// and the time it was last refreshed. Returns empty string if the refresher
// has not yet succeeded (callers must fall back to other discovery paths).
func (s *Server) GetPublicIP() (string, time.Time) {
	publicIP.mu.RLock()
	defer publicIP.mu.RUnlock()
	return publicIP.ip, publicIP.updatedAt
}

// GetPublicIPv6 returns the most recently discovered global-unicast IPv6 address.
func (s *Server) GetPublicIPv6() (string, time.Time) {
	publicIP.mu.RLock()
	defer publicIP.mu.RUnlock()
	return publicIP.ipv6, publicIP.updatedAt
}

func cachedPublicIPv4() string {
	publicIP.mu.RLock()
	defer publicIP.mu.RUnlock()
	return publicIP.ip
}

// refreshPublicIP queries the provider chain over IPv4 and IPv6 independently.
func (s *Server) refreshPublicIP(ctx context.Context) error {
	if len(s.publicIPProviders) == 0 {
		return fmt.Errorf("no public IP providers configured")
	}
	ipv4, ipv4Err := discoverExternalPublicIP(ctx, s.publicIPProviders, false)
	ipv6, ipv6Err := discoverExternalPublicIP(ctx, s.publicIPProviders, true)
	if ipv6Err != nil {
		ipv6, ipv6Err = discoverPublicIPv6()
	}
	publicIP.mu.Lock()
	previousIPv4, previousIPv6 := publicIP.ip, publicIP.ipv6
	if ipv4Err == nil {
		publicIP.ip = ipv4
	}
	if ipv6 != "" {
		publicIP.ipv6 = ipv6
	}
	publicIP.updatedAt = time.Now()
	cachedIPv4, cachedIPv6 := publicIP.ip, publicIP.ipv6
	publicIP.mu.Unlock()
	sslresolver.SetDiscoveredPublicIPs(cachedIPv4, cachedIPv6)
	commonhttputil.SetCustomDomainPublicIPs(cachedIPv4, cachedIPv6)
	if previousIPv4 != cachedIPv4 || previousIPv6 != cachedIPv6 {
		slog.Info("Refreshed public IP addresses")
	}
	if ipv4Err != nil {
		slog.Warn("All IPv4 public IP providers failed, keeping previous value", "err", ipv4Err)
	}
	if ipv4Err != nil && cachedIPv4 == "" && cachedIPv6 == "" {
		return errors.Join(ipv4Err, ipv6Err)
	}
	return nil
}

func discoverExternalPublicIP(ctx context.Context, providers []string, ipv6 bool) (string, error) {
	network := "tcp4"
	if ipv6 {
		network = "tcp6"
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, address)
	}}
	defer transport.CloseIdleConnections()
	client := commonhttputil.RetryingClient(&http.Client{Timeout: 5 * time.Second, Transport: transport})
	var lastErr error
	for _, endpoint := range providers {
		ip, err := fetchPublicAddress(ctx, client, endpoint, ipv6)
		if err == nil {
			return ip, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no public IP providers configured")
	}
	return "", lastErr
}

func discoverPublicIPv6() (string, error) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return "", fmt.Errorf("read local interface addresses: %w", err)
	}
	for _, address := range addresses {
		ip, _, err := net.ParseCIDR(address.String())
		if err != nil || ip == nil || ip.To4() != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
			continue
		}
		return ip.String(), nil
	}
	return "", nil
}

// fetchPublicIP makes a single GET against a "what is my IP" endpoint and
// validates the response is a public, non-private IPv4 literal.
func fetchPublicIP(ctx context.Context, client *http.Client, url string) (string, error) {
	return fetchPublicAddress(ctx, client, url, false)
}

func fetchPublicAddress(ctx context.Context, client *http.Client, url string, ipv6 bool) (string, error) {
	req, err := requestid.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("get %s: %w", url, err)
	}
	defer closeutil.Close(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: status %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", url, err)
	}
	ipStr := strings.TrimSpace(string(body))
	parsed := net.ParseIP(ipStr)
	if parsed == nil {
		return "", fmt.Errorf("%s: invalid IP %q", url, ipStr)
	}
	if ipv6 {
		if parsed.To4() != nil || !parsed.IsGlobalUnicast() || parsed.IsPrivate() || parsed.IsLinkLocalUnicast() {
			return "", fmt.Errorf("%s: not a public IPv6 address %q", url, ipStr)
		}
		return parsed.String(), nil
	}
	ip4 := parsed.To4()
	if ip4 == nil {
		return "", fmt.Errorf("%s: not an IPv4 address %q", url, ipStr)
	}
	if !ip4.IsGlobalUnicast() || ip4.IsPrivate() || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
		return "", fmt.Errorf("%s: %s is not a public IP", url, ipStr)
	}
	return ip4.String(), nil
}
