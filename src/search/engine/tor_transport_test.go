package engine

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/proxychain"
	"golang.org/x/net/proxy"
)

type recordingTorDialer struct {
	target string
	calls  atomic.Int64
}

func (d *recordingTorDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.calls.Add(1)
	return (&net.Dialer{}).DialContext(ctx, network, d.target)
}

func TestSharedSearchTransportSwitchesBetweenDirectTorAndFailClosed(t *testing.T) {
	outboundTorState.RLock()
	previousDialer := outboundTorState.dialer
	previousRequired := outboundTorState.required
	outboundTorState.RUnlock()
	defer SetTorOutboundDialer(previousDialer, previousRequired)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	SetTorOutboundDialer(nil, false)
	directClient := &http.Client{Transport: SharedTransport, Timeout: time.Second}
	response, err := directClient.Get(server.URL)
	if err != nil {
		t.Fatalf("direct request error = %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("direct response status = %d", response.StatusCode)
	}

	dialer := &recordingTorDialer{target: server.Listener.Addr().String()}
	SetTorOutboundDialer(dialer, true)
	torClient := &http.Client{Transport: SharedTransport, Timeout: time.Second}
	response, err = torClient.Get("http://engine.example/search?q=private")
	if err != nil {
		t.Fatalf("Tor-routed request error = %v", err)
	}
	_ = response.Body.Close()
	if dialer.calls.Load() != 1 {
		t.Fatalf("Tor dial calls = %d, want 1", dialer.calls.Load())
	}

	SetTorOutboundDialer(nil, true)
	response, err = torClient.Get("http://engine.example/search?q=private")
	if err == nil {
		_ = response.Body.Close()
		t.Fatal("request reached the clearnet while Tor routing was required")
	}
}

type recordingProxyDialer struct {
	network string
	address string
	calls   atomic.Int64
}

func (d *recordingProxyDialer) DialContext(_ context.Context, network, address string) (net.Conn, error) {
	d.network = network
	d.address = address
	d.calls.Add(1)
	connection, peer := net.Pipe()
	_ = peer.Close()
	return connection, nil
}

func TestNamedProxyChainOverridesTorAndFailsClosedWhenMissing(t *testing.T) {
	previousTorDialer := outboundTorState.dialer
	previousTorRequired := outboundTorState.required
	t.Cleanup(func() {
		SetOutboundProxyChains(nil)
		SetTorOutboundDialer(previousTorDialer, previousTorRequired)
	})

	chainDialer := &recordingProxyDialer{}
	SetOutboundProxyChains(map[string]proxy.ContextDialer{"privacy": chainDialer})
	SetTorOutboundDialer(nil, true)

	ctx := proxychain.WithName(context.Background(), "privacy")
	connection, err := dialSearchEngineContext(ctx, "tcp", "search.example:443")
	if err != nil {
		t.Fatalf("named proxy dial error = %v", err)
	}
	_ = connection.Close()
	if chainDialer.calls.Load() != 1 || chainDialer.network != "tcp" || chainDialer.address != "search.example:443" {
		t.Fatalf("chain dial = (%q, %q), calls %d", chainDialer.network, chainDialer.address, chainDialer.calls.Load())
	}
	chainRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://search.example/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SearchEngineTransport().RoundTrip(chainRequest); err == nil {
		t.Fatal("request unexpectedly succeeded through a closed test proxy connection")
	}
	if chainDialer.calls.Load() != 2 {
		t.Fatalf("proxy transport dial calls = %d, want 2", chainDialer.calls.Load())
	}

	request, err := http.NewRequestWithContext(proxychain.WithName(context.Background(), "missing"), http.MethodGet, "https://search.example/", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = SearchEngineTransport().RoundTrip(request)
	if err == nil || chainDialer.calls.Load() != 2 {
		t.Fatalf("missing chain error = %v, calls = %d; want fail-closed without dialing", err, chainDialer.calls.Load())
	}
}
