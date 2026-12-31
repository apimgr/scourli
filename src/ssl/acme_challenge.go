package ssl

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/http01"
	"github.com/go-acme/lego/v5/challenge/tlsalpn01"
)

type acmeHTTPChallenge struct {
	domain string
	value  string
}

type acmeChallengeState struct {
	mu   sync.RWMutex
	http map[string]acmeHTTPChallenge
	alpn map[string]*tls.Certificate
}

func newACMEChallengeState() *acmeChallengeState {
	return &acmeChallengeState{http: make(map[string]acmeHTTPChallenge), alpn: make(map[string]*tls.Certificate)}
}

type inProcessHTTP01Provider struct{ state *acmeChallengeState }

func (p inProcessHTTP01Provider) Present(ctx context.Context, domain, token, keyAuth string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.state.mu.Lock()
	p.state.http[token] = acmeHTTPChallenge{domain: strings.TrimSuffix(strings.ToLower(domain), "."), value: keyAuth}
	p.state.mu.Unlock()
	return nil
}

func (p inProcessHTTP01Provider) CleanUp(ctx context.Context, domain, token, _ string) error {
	p.state.mu.Lock()
	delete(p.state.http, token)
	p.state.mu.Unlock()
	return nil
}

type inProcessTLSALPN01Provider struct{ state *acmeChallengeState }

func (p inProcessTLSALPN01Provider) Present(ctx context.Context, domain, token, keyAuth string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cert, err := tlsalpn01.ChallengeCert(domain, keyAuth)
	if err != nil {
		return fmt.Errorf("create TLS-ALPN challenge certificate: %w", err)
	}
	p.state.mu.Lock()
	p.state.alpn[strings.TrimSuffix(strings.ToLower(domain), ".")] = cert
	p.state.mu.Unlock()
	return nil
}

func (p inProcessTLSALPN01Provider) CleanUp(ctx context.Context, domain, _ string, _ string) error {
	p.state.mu.Lock()
	delete(p.state.alpn, strings.TrimSuffix(strings.ToLower(domain), "."))
	p.state.mu.Unlock()
	return nil
}

func (m *Manager) installACMEChallengeProvider(client interface {
	SetHTTP01Provider(challenge.Provider, ...http01.ChallengeOption) error
	SetTLSALPN01Provider(challenge.Provider, ...tlsalpn01.ChallengeOption) error
}) error {
	if m.challengeState == nil {
		m.challengeState = newACMEChallengeState()
	}
	switch m.challenge {
	case "http-01":
		return client.SetHTTP01Provider(inProcessHTTP01Provider{state: m.challengeState})
	case "tls-alpn-01":
		return client.SetTLSALPN01Provider(inProcessTLSALPN01Provider{state: m.challengeState})
	default:
		return fmt.Errorf("unsupported ACME challenge type %q", m.challenge)
	}
}

func (m *Manager) serveHTTP01Challenge(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if !strings.HasPrefix(r.URL.Path, http01.PathPrefix) {
		return false
	}
	token := strings.TrimPrefix(r.URL.Path, http01.PathPrefix)
	if token == "" || strings.Contains(token, "/") || m.challengeState == nil {
		return false
	}
	m.challengeState.mu.RLock()
	challenge, ok := m.challengeState.http[token]
	m.challengeState.mu.RUnlock()
	host := strings.TrimSuffix(strings.ToLower(r.Host), ".")
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		host = parsedHost
	}
	if !ok || host != challenge.domain {
		return false
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(challenge.value))
	}
	return true
}

func (m *Manager) getACMEChallengeCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, bool) {
	if m.challengeState == nil || hello == nil {
		return nil, false
	}
	for _, proto := range hello.SupportedProtos {
		if proto != tlsalpn01.ACMETLS1Protocol {
			continue
		}
		m.challengeState.mu.RLock()
		cert := m.challengeState.alpn[strings.TrimSuffix(strings.ToLower(hello.ServerName), ".")]
		m.challengeState.mu.RUnlock()
		return cert, cert != nil
	}
	return nil, false
}
