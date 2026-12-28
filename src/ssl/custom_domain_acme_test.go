package ssl

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
	"github.com/miekg/dns"
	"golang.org/x/crypto/acme"
)

type customDomainACMECA struct {
	server     *httptest.Server
	client     *http.Client
	root       *x509.Certificate
	rootKey    *ecdsa.PrivateKey
	leaf       []byte
	orderState string
	authorized bool
}

func newCustomDomainACMECA(t *testing.T) *customDomainACMECA {
	t.Helper()
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rootTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Scourli test ACME root"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTemplate, rootTemplate, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	ca := &customDomainACMECA{root: root, rootKey: rootKey}
	mux := http.NewServeMux()
	mux.HandleFunc("/directory", ca.handleDirectory)
	mux.HandleFunc("/nonce", ca.handleNonce)
	mux.HandleFunc("/account", ca.handleAccount)
	mux.HandleFunc("/order", ca.handleOrder)
	mux.HandleFunc("/authz/1", ca.handleAuthorization)
	mux.HandleFunc("/challenge/1", ca.handleChallenge)
	mux.HandleFunc("/order/1", ca.handleOrderStatus)
	mux.HandleFunc("/finalize/1", ca.handleFinalize)
	mux.HandleFunc("/certificate/1", ca.handleCertificate)
	ca.server = httptest.NewTLSServer(mux)
	ca.client = ca.server.Client()
	t.Cleanup(ca.server.Close)
	return ca
}

func (ca *customDomainACMECA) url(path string) string {
	return ca.server.URL + path
}

func (ca *customDomainACMECA) respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Replay-Nonce", "scourli-test-nonce")
	w.Header().Set("Content-Type", "application/json")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	if err := json.NewEncoder(w).Encode(value); err != nil {
		panic(err)
	}
}

func (ca *customDomainACMECA) handleDirectory(w http.ResponseWriter, _ *http.Request) {
	ca.respond(w, http.StatusOK, map[string]string{
		"newNonce": ca.url("/nonce"), "newAccount": ca.url("/account"),
		"newOrder": ca.url("/order"), "revokeCert": ca.url("/account"),
		"keyChange": ca.url("/account"),
	})
}

func (ca *customDomainACMECA) handleNonce(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Replay-Nonce", "scourli-test-nonce")
	w.WriteHeader(http.StatusNoContent)
}

func (ca *customDomainACMECA) handleAccount(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Location", ca.url("/account/1"))
	ca.respond(w, http.StatusCreated, map[string]string{"status": acme.StatusValid})
}

func (ca *customDomainACMECA) handleOrder(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Identifiers []struct {
			Value string `json:"value"`
		} `json:"identifiers"`
	}
	if err := decodeCustomDomainACMEPayload(r, &payload); err != nil || len(payload.Identifiers) != 1 {
		http.Error(w, "invalid order payload", http.StatusBadRequest)
		return
	}
	ca.orderState = acme.StatusPending
	order := map[string]any{
		"status": acme.StatusPending, "authorizations": []string{ca.url("/authz/1")},
		"finalize": ca.url("/finalize/1"), "identifiers": payload.Identifiers,
	}
	w.Header().Set("Location", ca.url("/order/1"))
	ca.respond(w, http.StatusCreated, order)
}

func (ca *customDomainACMECA) handleAuthorization(w http.ResponseWriter, _ *http.Request) {
	status := acme.StatusPending
	if ca.authorized {
		status = acme.StatusValid
	}
	ca.respond(w, http.StatusOK, map[string]any{
		"status":     status,
		"identifier": map[string]string{"type": "dns", "value": "alias.example.org"},
		"challenges": []map[string]string{{
			"type": "tls-alpn-01", "url": ca.url("/challenge/1"), "token": "custom-domain-token", "status": status,
		}},
	})
}

func (ca *customDomainACMECA) handleChallenge(w http.ResponseWriter, _ *http.Request) {
	ca.authorized = true
	ca.orderState = acme.StatusReady
	ca.respond(w, http.StatusOK, map[string]string{
		"type": "tls-alpn-01", "url": ca.url("/challenge/1"), "token": "custom-domain-token", "status": acme.StatusValid,
	})
}

func (ca *customDomainACMECA) orderResponse() map[string]any {
	return map[string]any{
		"status": ca.orderState, "authorizations": []string{ca.url("/authz/1")},
		"finalize": ca.url("/finalize/1"), "certificate": ca.url("/certificate/1"),
	}
}

func (ca *customDomainACMECA) handleOrderStatus(w http.ResponseWriter, _ *http.Request) {
	ca.respond(w, http.StatusOK, ca.orderResponse())
}

func (ca *customDomainACMECA) handleFinalize(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		CSR string `json:"csr"`
	}
	if err := decodeCustomDomainACMEPayload(r, &payload); err != nil {
		http.Error(w, "invalid finalize payload", http.StatusBadRequest)
		return
	}
	csrDER, err := base64.RawURLEncoding.DecodeString(payload.CSR)
	if err != nil {
		http.Error(w, "invalid CSR encoding", http.StatusBadRequest)
		return
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		http.Error(w, "invalid CSR", http.StatusBadRequest)
		return
	}
	now := time.Now().UTC()
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: csr.Subject, DNSNames: csr.DNSNames,
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(90 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	ca.leaf, err = x509.CreateCertificate(rand.Reader, leafTemplate, ca.root, csr.PublicKey, ca.rootKey)
	if err != nil {
		http.Error(w, "could not issue test certificate", http.StatusInternalServerError)
		return
	}
	ca.orderState = acme.StatusValid
	ca.respond(w, http.StatusOK, ca.orderResponse())
}

func (ca *customDomainACMECA) handleCertificate(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Replay-Nonce", "scourli-test-nonce")
	w.Header().Set("Content-Type", "application/pem-certificate-chain")
	if len(ca.leaf) == 0 {
		http.Error(w, "certificate not issued", http.StatusNotFound)
		return
	}
	_, _ = w.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.leaf}))
	_, _ = w.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.root.Raw}))
}

func decodeCustomDomainACMEPayload(r *http.Request, value any) error {
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
		return err
	}
	data, err := base64.RawURLEncoding.DecodeString(envelope.Payload)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func TestCustomDomainTLSIssuanceAndRemovedDomainRenewalRejected(t *testing.T) {
	const customHost = "alias.example.org"
	t.Setenv("DOMAIN", "server.example.org")
	ca := newCustomDomainACMECA(t)
	owned := &atomic.Bool{}
	owned.Store(true)
	dnsMux := dns.NewServeMux()
	dnsMux.HandleFunc(".", func(w dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		for _, question := range request.Question {
			if strings.TrimSuffix(strings.ToLower(question.Name), ".") == customHost && question.Qtype == dns.TypeA && owned.Load() {
				response.Answer = append(response.Answer, &dns.A{
					Hdr: dns.RR_Header{Name: question.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
					A:   net.ParseIP("203.0.113.77").To4(),
				})
			}
		}
		_ = w.WriteMsg(response)
	})
	dnsSocket, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dnsServer := &dns.Server{PacketConn: dnsSocket, Handler: dnsMux}
	go func() { _ = dnsServer.ActivateAndServe() }()
	t.Cleanup(func() { _ = dnsServer.Shutdown() })
	previousResolver := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, dnsSocket.LocalAddr().String())
		},
	}
	t.Cleanup(func() { net.DefaultResolver = previousResolver })
	commonhttputil.SetCustomDomainPublicIPs("203.0.113.77")
	commonhttputil.ConfigureCustomDomains(config.CustomDomainsConfig{Enabled: true, Max: 5})
	t.Cleanup(func() {
		commonhttputil.ConfigureCustomDomains(config.CustomDomainsConfig{})
		commonhttputil.SetCustomDomainPublicIPs()
	})

	configDir := t.TempDir()
	sslConfig := &config.SSLConfig{Enabled: true}
	sslConfig.LetsEncrypt.Enabled = true
	sslConfig.LetsEncrypt.Challenge = "tls-alpn-01"
	sslConfig.LetsEncrypt.Domains = []string{"server.example.org"}
	manager := &Manager{
		config:  sslConfig,
		dataDir: t.TempDir(), sslDir: configDir, fqdn: "server.example.org", challenge: "tls-alpn-01",
	}
	if err := manager.initLetsEncrypt(); err != nil {
		t.Fatal(err)
	}
	manager.certManager.Client = &acme.Client{DirectoryURL: ca.url("/directory"), HTTPClient: ca.client}
	state, err := customDomainTLSHandshake(manager.GetTLSConfig(), customHost, ca.root)
	if err != nil {
		t.Fatalf("accepted custom-domain TLS handshake failed: %v", err)
	}
	if len(state.PeerCertificates) == 0 {
		t.Fatalf("TLS handshake returned no peer certificate for %s", customHost)
	}
	if err := state.PeerCertificates[0].VerifyHostname(customHost); err != nil {
		t.Fatalf("issued certificate does not cover %s", customHost)
	}
	certPath := filepath.Join(configDir, "letsencrypt", customHost, "fullchain.pem")
	keyPath := filepath.Join(configDir, "letsencrypt", customHost, "privkey.pem")
	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		t.Fatalf("issued custom-domain certificate was not mirrored to configured paths: %v", err)
	}

	owned.Store(false)
	commonhttputil.ConfigureCustomDomains(config.CustomDomainsConfig{Enabled: true, Max: 5})
	if _, err := customDomainTLSHandshake(manager.GetTLSConfig(), customHost, ca.root); err == nil || !strings.Contains(err.Error(), "accepted server domain") {
		t.Fatalf("removed custom domain handshake error = %v, want host-policy rejection despite cached certificate", err)
	}
}

func customDomainTLSHandshake(config *tls.Config, host string, root *x509.Certificate) (tls.ConnectionState, error) {
	serverConn, clientConn := net.Pipe()
	server := tls.Server(serverConn, config)
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- server.Handshake()
		_ = server.Close()
	}()
	roots := x509.NewCertPool()
	roots.AddCert(root)
	client := tls.Client(clientConn, &tls.Config{ServerName: host, RootCAs: roots, MinVersion: tls.VersionTLS12})
	err := client.Handshake()
	state := client.ConnectionState()
	_ = client.Close()
	if err != nil {
		serverFailure := <-serverErr
		if serverFailure != nil {
			return state, fmt.Errorf("TLS server handshake: %w", serverFailure)
		}
		return state, err
	}
	if err := <-serverErr; err != nil {
		return state, fmt.Errorf("TLS server handshake: %w", err)
	}
	return state, nil
}
