package ssl

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
	"github.com/miekg/dns"
)

func TestCustomDomainCertificateUsesCachedOwnershipWindow(t *testing.T) {
	const customHost = "alias.example.org"
	t.Setenv("DOMAIN", "server.example.org")
	root, rootKey := newCustomDomainTestRoot(t)
	owned := true
	dnsMux := dns.NewServeMux()
	dnsMux.HandleFunc(".", func(w dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		for _, question := range request.Question {
			if strings.TrimSuffix(strings.ToLower(question.Name), ".") == customHost && question.Qtype == dns.TypeA && owned {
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
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, dnsSocket.LocalAddr().String())
	}}
	t.Cleanup(func() { net.DefaultResolver = previousResolver })
	commonhttputil.SetCustomDomainPublicIPs("203.0.113.77")
	commonhttputil.ConfigureCustomDomains(config.CustomDomainsConfig{Enabled: true, Max: 5})
	t.Cleanup(func() {
		commonhttputil.ConfigureCustomDomains(config.CustomDomainsConfig{})
		commonhttputil.SetCustomDomainPublicIPs()
	})

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: customHost}, DNSNames: []string{customHost},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(90 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, root, &leafKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	leafPEM, keyPEM, err := marshalTLSCertificate(leafDER, leafKey)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := tls.X509KeyPair(leafPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}

	sslConfig := &config.SSLConfig{Enabled: true}
	sslConfig.LetsEncrypt.Enabled = true
	sslConfig.LetsEncrypt.Challenge = "tls-alpn-01"
	sslConfig.LetsEncrypt.Domains = []string{"server.example.org"}
	manager := &Manager{
		config: sslConfig, fqdn: "server.example.org", challenge: "tls-alpn-01",
		certificates: map[string]tls.Certificate{customHost: certificate},
	}
	manager.tlsConfig = manager.createTLSConfig(certificate)
	state, err := customDomainTLSHandshake(manager.GetTLSConfig(), customHost, root)
	if err != nil {
		t.Fatalf("accepted custom-domain TLS handshake failed: %v", err)
	}
	if len(state.PeerCertificates) == 0 || state.PeerCertificates[0].VerifyHostname(customHost) != nil {
		t.Fatalf("TLS handshake did not serve a certificate for %s", customHost)
	}

	owned = false
	if _, err := customDomainTLSHandshake(manager.GetTLSConfig(), customHost, root); err != nil {
		t.Fatalf("cached custom-domain ownership was not honored for its one-hour window: %v", err)
	}
}

func newCustomDomainTestRoot(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Scourli test root"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return root, key
}

func marshalTLSCertificate(der []byte, key *ecdsa.PrivateKey) ([]byte, []byte, error) {
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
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
			return state, serverFailure
		}
		return state, err
	}
	if err := <-serverErr; err != nil {
		return state, err
	}
	return state, nil
}
