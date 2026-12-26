package engine

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/common/proxychain"
	"golang.org/x/net/proxy"
)

// SharedTransport is a single http.Transport shared across all engines.
// Sharing one transport enables TCP connection reuse across engines,
// prevents file-descriptor exhaustion under load, and avoids the
// TIME_WAIT accumulation that causes intermittent ERR_CONNECTION_TIMED_OUT.
var SharedTransport = &http.Transport{
	MaxIdleConns:          100,
	MaxIdleConnsPerHost:   10,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
	DisableCompression:    false,
	ForceAttemptHTTP2:     true,
	DialContext:           dialSearchEngineContext,
}

var outboundTorState struct {
	sync.RWMutex
	dialer   proxy.ContextDialer
	required bool
}

var outboundProxyChains struct {
	sync.RWMutex
	transports map[string]*http.Transport
}

// SetOutboundProxyChains replaces the available named outbound chains.
func SetOutboundProxyChains(dialers map[string]proxy.ContextDialer) {
	transports := make(map[string]*http.Transport, len(dialers))
	for name, dialer := range dialers {
		if name != "" && dialer != nil {
			chainDialer := dialer
			transport := SharedTransport.Clone()
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				return chainDialer.DialContext(ctx, network, address)
			}
			transports[name] = transport
		}
	}
	outboundProxyChains.Lock()
	previous := outboundProxyChains.transports
	outboundProxyChains.transports = transports
	outboundProxyChains.Unlock()
	for _, transport := range previous {
		transport.CloseIdleConnections()
	}
	SharedTransport.CloseIdleConnections()
	if yahooTransport != nil {
		yahooTransport.CloseIdleConnections()
	}
}

// SearchEngineTransport selects an isolated connection pool for each named
// proxy chain while retaining the shared direct/Tor transport for other calls.
func SearchEngineTransport() http.RoundTripper {
	return outboundRoundTripper{}
}

type providerStatusError struct {
	provider string
	status   int
	url      string
}

func (e providerStatusError) Error() string {
	return fmt.Sprintf("%s returned status %d", e.provider, e.status)
}

func (e providerStatusError) SourceFailureStatus() int { return e.status }

func (e providerStatusError) SourceFailureURL() string { return e.url }

func providerHTTPStatusError(provider string, response *http.Response) error {
	status := 0
	sourceURL := ""
	if response != nil {
		status = response.StatusCode
		if response.Request != nil && response.Request.URL != nil {
			endpoint := *response.Request.URL
			endpoint.RawQuery = ""
			endpoint.ForceQuery = false
			endpoint.Fragment = ""
			sourceURL = endpoint.String()
		}
	}
	return providerStatusError{provider: provider, status: status, url: sourceURL}
}

type outboundRoundTripper struct{}

func (outboundRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	chainName := proxychain.NameFromContext(request.Context())
	if chainName == "" {
		return SharedTransport.RoundTrip(request)
	}
	outboundProxyChains.RLock()
	transport := outboundProxyChains.transports[chainName]
	outboundProxyChains.RUnlock()
	if transport == nil {
		return nil, fmt.Errorf("outbound SOCKS5 proxy chain %q is unavailable", chainName)
	}
	return transport.RoundTrip(request)
}

// SetTorOutboundDialer routes application-owned search-engine requests through
// the supplied Tor SOCKS dialer. required keeps requests from leaking to the
// clearnet while Tor is enabled but not yet available.
func SetTorOutboundDialer(dialer proxy.ContextDialer, required bool) {
	outboundTorState.Lock()
	outboundTorState.dialer = dialer
	outboundTorState.required = required
	outboundTorState.Unlock()
	SharedTransport.CloseIdleConnections()
	if yahooTransport != nil {
		yahooTransport.CloseIdleConnections()
	}
}

func dialSearchEngineContext(ctx context.Context, network, address string) (net.Conn, error) {
	if chainName := proxychain.NameFromContext(ctx); chainName != "" {
		outboundProxyChains.RLock()
		transport := outboundProxyChains.transports[chainName]
		outboundProxyChains.RUnlock()
		if transport == nil {
			return nil, fmt.Errorf("outbound SOCKS5 proxy chain %q is unavailable", chainName)
		}
		return transport.DialContext(ctx, network, address)
	}
	outboundTorState.RLock()
	dialer := outboundTorState.dialer
	required := outboundTorState.required
	outboundTorState.RUnlock()
	if dialer != nil {
		return dialer.DialContext(ctx, network, address)
	}
	if required {
		return nil, fmt.Errorf("tor outbound routing is enabled but the tor SOCKS listener is unavailable")
	}
	return (&net.Dialer{}).DialContext(ctx, network, address)
}

// maxBodyBytes is the upper bound for reading an engine response body.
// Responses larger than this are truncated (parsing handles truncation).
// 4 MB
const maxBodyBytes = 4 * 1024 * 1024

// ReadBody fully reads an HTTP response body up to maxBodyBytes and
// returns it as a byte slice. Fully draining the body (to EOF) allows
// Go's HTTP transport to reuse the underlying TCP connection.
func ReadBody(resp *http.Response) ([]byte, error) {
	return io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
}

// blockPageMarkers holds engine-specific substrings that only appear on that
// engine's anti-bot / CAPTCHA / JS-challenge block page, never on a real
// results page. Live-confirmed via manual verification against real block
// responses.
var blockPageMarkers = map[string][]string{
	"google": {"/httpservice/retry/enablejs", "Our systems have detected unusual traffic"},
	"yandex": {"showCaptcha", "Are you not a robot", "SmartCaptcha"},
	"baidu":  {"百度安全验证", "Baidu Security Verification", "wappass.baidu.com/static/captcha"},
}

// detectBlockPage returns an error if body matches a known anti-bot/CAPTCHA
// block-page signature for the named engine, so callers can surface a real
// failure instead of silently returning an empty result slice with nil error.
func detectBlockPage(engineName, body string) error {
	for _, marker := range blockPageMarkers[engineName] {
		if strings.Contains(body, marker) {
			return fmt.Errorf("%s returned an anti-bot/CAPTCHA block page (marker: %q)", engineName, marker)
		}
	}
	return nil
}
