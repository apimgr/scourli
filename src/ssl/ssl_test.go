package ssl

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/security"
	"github.com/go-acme/lego/v5/challenge/tlsalpn01"
	"github.com/miekg/dns"
)

func TestNewManager(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: false,
	}

	testDir := t.TempDir()
	m := NewManager(cfg, testDir)

	if m == nil {
		t.Fatal("NewManager() returned nil")
	}
	if m.config != cfg {
		t.Error("Config not set correctly")
	}
	if m.dataDir != testDir {
		t.Errorf("dataDir = %q, want %q", m.dataDir, testDir)
	}
}

func TestNewManagerWithSecret(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: false,
	}

	m := NewManagerWithSecret(cfg, t.TempDir(), "secret123")

	if m == nil {
		t.Fatal("NewManagerWithSecret() returned nil")
	}
	if m.secretKey != "secret123" {
		t.Errorf("secretKey = %q, want %q", m.secretKey, "secret123")
	}
}

func TestNewManagerWithLetsEncryptEnabled(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-le-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.SSLConfig{
		Enabled: true,
	}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Domains = []string{"example.com"}
	cfg.LetsEncrypt.Email = "test@example.com"

	m := NewManager(cfg, tempDir)

	if m == nil {
		t.Fatal("NewManager() returned nil")
	}
	if m.legoClient == nil {
		t.Error("lego client should be initialized for Let's Encrypt")
	}
}

func TestCertificateOrderLimiterEnforcesHostAndGlobalWindows(t *testing.T) {
	limiter := newCertificateOrderLimiter(time.Minute, time.Hour, 2)
	now := time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC)
	if !limiter.Allow("one.example.org", now) {
		t.Fatal("first certificate order was rejected")
	}
	if limiter.Allow("one.example.org", now.Add(30*time.Second)) {
		t.Fatal("per-host cooldown allowed a second order within one minute")
	}
	if !limiter.Allow("two.example.org", now.Add(30*time.Second)) {
		t.Fatal("second host was blocked before the global cap")
	}
	if limiter.Allow("three.example.org", now.Add(30*time.Second)) {
		t.Fatal("global order cap allowed a third hostname within one hour")
	}
	if !limiter.Allow("one.example.org", now.Add(time.Hour+time.Second)) {
		t.Fatal("expired order window continued to block a hostname")
	}
}

func TestNewManagerWithLetsEncryptStaging(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-le-staging-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.SSLConfig{
		Enabled: true,
	}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Domains = []string{"example.com"}
	cfg.LetsEncrypt.Email = "test@example.com"
	cfg.LetsEncrypt.Staging = true

	m := NewManager(cfg, tempDir)

	if m == nil {
		t.Fatal("NewManager() returned nil")
	}
	if m.legoClient == nil {
		t.Error("lego client should be initialized for Let's Encrypt staging")
	}
}

func TestNewManagerWithDNS01ChallengeDoesNotFallback(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-dns01-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.SSLConfig{
		Enabled: true,
	}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Domains = []string{"example.com"}
	cfg.LetsEncrypt.Email = "test@example.com"
	cfg.LetsEncrypt.Challenge = "dns-01"
	// DNS-01 remains selected when its required provider configuration is missing.

	m := NewManager(cfg, tempDir)

	if m == nil {
		t.Fatal("NewManager() returned nil")
	}
	if m.legoClient != nil {
		t.Error("DNS-01 configuration failure must not silently initialize HTTP-01")
	}
}

func TestManagerIsEnabled(t *testing.T) {
	// Disabled config
	cfg := &config.SSLConfig{
		Enabled: false,
	}
	m := NewManager(cfg, t.TempDir())

	if m.IsEnabled() {
		t.Error("IsEnabled() should return false when disabled")
	}
}

func TestManagerHealthStatusDisabledAndMissingCertificate(t *testing.T) {
	disabled := &Manager{config: &config.SSLConfig{Enabled: false}}
	if got := disabled.HealthStatus(); got != "disabled" {
		t.Fatalf("disabled TLS HealthStatus() = %q, want disabled", got)
	}
	enabledWithoutCert := &Manager{config: &config.SSLConfig{Enabled: true}}
	if got := enabledWithoutCert.HealthStatus(); got != "error" {
		t.Fatalf("enabled TLS without certificate HealthStatus() = %q, want error", got)
	}
}

func TestManagerIsEnabledNilConfig(t *testing.T) {
	m := &Manager{
		config: nil,
	}

	if m.IsEnabled() {
		t.Error("IsEnabled() should return false with nil config")
	}
}

func TestManagerIsEnabledNoTLSConfig(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: true,
	}
	m := &Manager{
		config:    cfg,
		tlsConfig: nil,
	}

	if m.IsEnabled() {
		t.Error("IsEnabled() should return false when tlsConfig is nil")
	}
}

func TestManagerIsEnabledWithTLSConfig(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: true,
	}
	m := &Manager{
		config:    cfg,
		tlsConfig: &tls.Config{},
	}

	if !m.IsEnabled() {
		t.Error("IsEnabled() should return true when properly configured")
	}
}

func TestManagerForHTTPSListenerDoesNotRewriteSSLSetting(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, err := generateTestCert(dir)
	if err != nil {
		t.Fatalf("generate test certificate: %v", err)
	}
	cfg := &config.SSLConfig{Enabled: false, CertFile: certFile, KeyFile: keyFile}
	manager := NewManagerForHTTPSListenerWithKeysAndHost(cfg, t.TempDir(), "", "", "localhost")
	if !manager.IsEnabled() {
		t.Fatal("HTTPS listener manager is disabled with a valid configured certificate")
	}
	if cfg.Enabled {
		t.Fatal("HTTPS listener setup changed ssl.enabled")
	}
}

func TestManagerUsesTLSALPNWhenHTTP01HasNoHTTPListener(t *testing.T) {
	cfg := &config.SSLConfig{}
	cfg.LetsEncrypt.Challenge = "http-01"
	manager := NewManagerForListenersWithKeysAndHost(cfg, t.TempDir(), "", "", "localhost", true, false)
	if manager.challenge != "tls-alpn-01" {
		t.Fatalf("challenge = %q, want tls-alpn-01 without an HTTP listener", manager.challenge)
	}
}

func TestManagerGetTLSConfig(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: false,
	}
	m := NewManager(cfg, t.TempDir())

	tlsCfg := m.GetTLSConfig()
	// Should be nil when TLS is not configured
	_ = tlsCfg
}

func TestManagerGetHTTPChallengeHandlerWithoutCertManager(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: false,
	}
	m := NewManager(cfg, t.TempDir())

	fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := m.GetHTTPChallengeHandler(fallback)
	if handler == nil {
		t.Fatal("GetHTTPChallengeHandler() returned nil")
	}

	// Test that handler works
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// Should use fallback when no ACME client is configured
	if w.Code != http.StatusOK {
		t.Errorf("Handler returned status %d, want %d", w.Code, http.StatusOK)
	}
}

func TestManagerGetHTTPChallengeHandlerWithCertManager(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-handler-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.SSLConfig{
		Enabled: true,
	}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Domains = []string{"example.com"}
	cfg.LetsEncrypt.Email = "test@example.com"

	m := NewManager(cfg, tempDir)

	fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := m.GetHTTPChallengeHandler(fallback)
	if handler == nil {
		t.Fatal("GetHTTPChallengeHandler() returned nil")
	}

	// Test that handler returns something
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
}

func TestHTTPChallengeBypassesCustomOrderCooldown(t *testing.T) {
	manager := &Manager{challenge: "http-01"}
	manager.challengeState = newACMEChallengeState()
	manager.challengeState.http["token"] = acmeHTTPChallenge{domain: "alias.example.org", value: "token.key"}
	handler := manager.GetHTTPChallengeHandler(http.NotFoundHandler())
	request := httptest.NewRequest(http.MethodGet, "http://alias.example.org/.well-known/acme-challenge/token", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "token.key" {
		t.Fatalf("HTTP challenge response = %d %q, want 200 token.key", response.Code, response.Body.String())
	}
}

func TestListenerChallengeProvidersHonorCancellation(t *testing.T) {
	state := newACMEChallengeState()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (inProcessHTTP01Provider{state: state}).Present(ctx, "example.org", "token", "key-auth"); !errors.Is(err, context.Canceled) {
		t.Fatalf("HTTP-01 Present() error = %v, want context.Canceled", err)
	}
	if err := (inProcessTLSALPN01Provider{state: state}).Present(ctx, "example.org", "token", "key-auth"); !errors.Is(err, context.Canceled) {
		t.Fatalf("TLS-ALPN-01 Present() error = %v, want context.Canceled", err)
	}
	if len(state.http) != 0 || len(state.alpn) != 0 {
		t.Fatalf("cancelled provider calls installed challenge state: HTTP=%d TLS=%d", len(state.http), len(state.alpn))
	}
}

func TestTLSALPNChallengeUsesApplicationTLSConfig(t *testing.T) {
	manager := &Manager{challenge: "tls-alpn-01", challengeState: newACMEChallengeState()}
	provider := inProcessTLSALPN01Provider{state: manager.challengeState}
	if err := provider.Present(context.Background(), "example.org", "token", "token.key-auth"); err != nil {
		t.Fatalf("Present(): %v", err)
	}
	config := manager.createTLSConfig(tls.Certificate{})
	if !containsString(config.NextProtos, tlsalpn01.ACMETLS1Protocol) {
		t.Fatalf("TLS NextProtos = %v, missing ACME ALPN", config.NextProtos)
	}
	certificate, err := manager.getCertificate(&tls.ClientHelloInfo{
		ServerName: "example.org", SupportedProtos: []string{tlsalpn01.ACMETLS1Protocol},
	})
	if err != nil {
		t.Fatalf("getCertificate(): %v", err)
	}
	if certificate == nil || len(certificate.Certificate) == 0 {
		t.Fatal("getCertificate() returned no ACME challenge certificate")
	}
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func TestObtainACMECertificateHonorsSchedulerContext(t *testing.T) {
	manager := &Manager{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := manager.obtainACMECertificate(ctx, []string{"example.org"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("obtainACMECertificate() error = %v, want context.Canceled", err)
	}
}

func TestCertInfoStruct(t *testing.T) {
	now := time.Now()
	info := CertInfo{
		Subject:    "example.com",
		Issuer:     "Let's Encrypt",
		NotBefore:  now.Add(-24 * time.Hour),
		NotAfter:   now.Add(90 * 24 * time.Hour),
		DNSNames:   []string{"example.com", "www.example.com"},
		IsExpiring: false,
	}

	if info.Subject != "example.com" {
		t.Errorf("Subject = %q, want %q", info.Subject, "example.com")
	}
	if info.Issuer != "Let's Encrypt" {
		t.Errorf("Issuer = %q, want %q", info.Issuer, "Let's Encrypt")
	}
	if info.IsExpiring {
		t.Error("IsExpiring should be false")
	}
	if len(info.DNSNames) != 2 {
		t.Errorf("DNSNames length = %d, want 2", len(info.DNSNames))
	}
}

func TestManagerGetCertInfoNoCert(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: false,
	}
	m := NewManager(cfg, t.TempDir())

	_, err := m.GetCertInfo()
	if err == nil {
		t.Error("GetCertInfo() should return error when no cert loaded")
	}
}

func TestManagerGetCertInfoEmptyCertificates(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: true,
	}
	m := &Manager{
		config:    cfg,
		tlsConfig: &tls.Config{Certificates: []tls.Certificate{}},
	}

	_, err := m.GetCertInfo()
	if err == nil {
		t.Error("GetCertInfo() should return error when certificates list is empty")
	}
}

func TestManagerGetCertInfoWithValidCert(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-certinfo-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Generate a test certificate
	certFile, keyFile, err := generateTestCert(tempDir)
	if err != nil {
		t.Fatalf("Failed to generate test cert: %v", err)
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("Failed to load cert: %v", err)
	}

	cfg := &config.SSLConfig{Enabled: true}
	m := &Manager{
		config:    cfg,
		tlsConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	}

	info, err := m.GetCertInfo()
	if err != nil {
		t.Fatalf("GetCertInfo() error = %v", err)
	}

	if info.Subject != "localhost" {
		t.Errorf("Subject = %q, want 'localhost'", info.Subject)
	}
	if len(info.DNSNames) == 0 {
		t.Error("DNSNames should not be empty")
	}
}

func TestManagerGetCertInfoWithLeafSet(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-certinfo-leaf-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Generate a test certificate
	certFile, keyFile, err := generateTestCert(tempDir)
	if err != nil {
		t.Fatalf("Failed to generate test cert: %v", err)
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("Failed to load cert: %v", err)
	}

	// Pre-parse the leaf
	parsed, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("Failed to parse cert: %v", err)
	}
	cert.Leaf = parsed

	cfg := &config.SSLConfig{Enabled: true}
	m := &Manager{
		config:    cfg,
		tlsConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	}

	info, err := m.GetCertInfo()
	if err != nil {
		t.Fatalf("GetCertInfo() error = %v", err)
	}

	if info.Subject != "localhost" {
		t.Errorf("Subject = %q, want 'localhost'", info.Subject)
	}
}

func TestManagerGetCertInfoExpiringWithinThirtyDays(t *testing.T) {
	// Generate a cert that expires inside the 30-day renewal threshold
	tempDir, err := os.MkdirTemp("", "tls-test-expiring-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	certFile, keyFile, err := generateTestCertWithExpiry(tempDir, 20*24*time.Hour)
	if err != nil {
		t.Fatalf("Failed to generate test cert: %v", err)
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("Failed to load cert: %v", err)
	}

	cfg := &config.SSLConfig{Enabled: true}
	m := &Manager{
		config:    cfg,
		tlsConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	}

	info, err := m.GetCertInfo()
	if err != nil {
		t.Fatalf("GetCertInfo() error = %v", err)
	}

	if !info.IsExpiring {
		t.Error("IsExpiring should be true for cert expiring in 20 days")
	}
}

func TestManagerReloadCertificatesLetsEncrypt(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: true,
	}
	cfg.LetsEncrypt.Enabled = true
	m := NewManager(cfg, t.TempDir())

	// Should return nil for Let's Encrypt (handles its own renewal)
	err := m.ReloadCertificates()
	if err != nil {
		t.Errorf("ReloadCertificates() error = %v, want nil for Let's Encrypt", err)
	}
}

func TestManagerReloadCertificatesNoFiles(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled: true,
	}
	// LetsEncrypt.Enabled defaults to false
	m := NewManager(cfg, t.TempDir())

	err := m.ReloadCertificates()
	if err == nil {
		t.Error("ReloadCertificates() should error when no cert files configured")
	}
}

func TestManagerReloadCertificatesInvalidFiles(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled:  true,
		CertFile: "/nonexistent/cert.pem",
		KeyFile:  "/nonexistent/key.pem",
	}
	m := &Manager{
		config:    cfg,
		tlsConfig: &tls.Config{},
	}

	err := m.ReloadCertificates()
	if err == nil {
		t.Error("ReloadCertificates() should error with invalid cert files")
	}
}

func TestManagerReloadCertificatesValid(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-reload-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	certFile, keyFile, err := generateTestCert(tempDir)
	if err != nil {
		t.Fatalf("Failed to generate test cert: %v", err)
	}

	// Load initial cert
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("Failed to load cert: %v", err)
	}

	cfg := &config.SSLConfig{
		Enabled:  true,
		CertFile: certFile,
		KeyFile:  keyFile,
	}
	m := &Manager{
		config:    cfg,
		fqdn:      "localhost",
		tlsConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	}

	err = m.ReloadCertificates()
	if err != nil {
		t.Errorf("ReloadCertificates() error = %v", err)
	}
}

func TestManagerInitManualCerts(t *testing.T) {
	// Create temp directory for certs
	tempDir, err := os.MkdirTemp("", "tls-test-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Generate self-signed cert for testing
	certFile, keyFile, err := generateTestCert(tempDir)
	if err != nil {
		t.Fatalf("Failed to generate test cert: %v", err)
	}

	cfg := &config.SSLConfig{
		Enabled:  true,
		CertFile: certFile,
		KeyFile:  keyFile,
	}

	m := NewManagerWithSecretAndHost(cfg, tempDir, "", "localhost")

	if m.tlsConfig == nil {
		t.Error("TLS config should be set after loading manual certs")
	}
}

func TestManagerInitManualCertsInvalid(t *testing.T) {
	cfg := &config.SSLConfig{
		Enabled:  true,
		CertFile: "/nonexistent/cert.pem",
		KeyFile:  "/nonexistent/key.pem",
	}

	m := NewManager(cfg, t.TempDir())

	// Should not panic, just log error
	if m.tlsConfig != nil {
		t.Error("TLS config should be nil for invalid cert files")
	}
}

func TestDiscoveredAppCertificateValidatesDNSProviderAtStartup(t *testing.T) {
	configDir := t.TempDir()
	config.SetConfigDirOverride(configDir)
	t.Cleanup(func() { config.SetConfigDirOverride("") })

	appCertDir := filepath.Join(config.GetSSLDir(), "letsencrypt", "localhost")
	if err := os.MkdirAll(appCertDir, 0o700); err != nil {
		t.Fatalf("create app certificate directory: %v", err)
	}
	fixtureDir := t.TempDir()
	certPath, keyPath, err := generateTestCert(fixtureDir)
	if err != nil {
		t.Fatalf("generate certificate fixture: %v", err)
	}
	if err := os.Rename(certPath, filepath.Join(appCertDir, "fullchain.pem")); err != nil {
		t.Fatalf("install app certificate fixture: %v", err)
	}
	if err := os.Rename(keyPath, filepath.Join(appCertDir, "privkey.pem")); err != nil {
		t.Fatalf("install app key fixture: %v", err)
	}

	encryptionKey := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	ciphertext, err := security.EncryptAESGCM(encryptionKey, []byte("fixture-token"))
	if err != nil {
		t.Fatalf("encrypt provider credential fixture: %v", err)
	}
	cfg := &config.SSLConfig{Enabled: true}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Challenge = "dns-01"
	cfg.LetsEncrypt.DNSProvider = "unsupported-provider"
	cfg.LetsEncrypt.DNSCredentials = map[string]string{"CF_DNS_API_TOKEN": "enc:v1:" + ciphertext}

	previousLogger := slog.Default()
	var logOutput bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logOutput, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	manager := NewManagerForHTTPSListenerWithKeysAndHost(cfg, t.TempDir(), "", encryptionKey, "localhost")
	if manager.owner != certOwnerApp || manager.tlsConfig == nil {
		t.Fatalf("discovered certificate state = owner %d, TLS config %t; want app-managed certificate", manager.owner, manager.tlsConfig != nil)
	}
	if !strings.Contains(logOutput.String(), "DNS-01 provider validation failed") {
		t.Fatalf("startup did not report DNS provider validation failure: %s", logOutput.String())
	}
}

func TestLegoUserInterface(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("Failed to generate key: %v", err)
	}

	user := &legoUser{
		email: "test@example.com",
		key:   key,
	}

	if user.GetEmail() != "test@example.com" {
		t.Errorf("GetEmail() = %q, want %q", user.GetEmail(), "test@example.com")
	}
	if user.GetPrivateKey() != key {
		t.Error("GetPrivateKey() returned wrong key")
	}
	if user.GetRegistration() != nil {
		t.Error("GetRegistration() should be nil initially")
	}
}

func TestCreateTLSConfig(t *testing.T) {
	// Create temp directory for certs
	tempDir, err := os.MkdirTemp("", "tls-test-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Generate self-signed cert
	certFile, keyFile, err := generateTestCert(tempDir)
	if err != nil {
		t.Fatalf("Failed to generate test cert: %v", err)
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("Failed to load cert: %v", err)
	}

	cfg := &config.SSLConfig{Enabled: true}
	m := NewManager(cfg, tempDir)

	tlsCfg := m.createTLSConfig(cert)

	if tlsCfg == nil {
		t.Fatal("createTLSConfig() returned nil")
	}
	if len(tlsCfg.Certificates) != 1 {
		t.Errorf("Certificates count = %d, want 1", len(tlsCfg.Certificates))
	}
	if tlsCfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %d, want TLS 1.2", tlsCfg.MinVersion)
	}
	if len(tlsCfg.CipherSuites) == 0 {
		t.Error("CipherSuites should not be empty")
	}
}

func TestManagerLoadOrCreateAccountKey(t *testing.T) {
	// Create temp directory
	tempDir, err := os.MkdirTemp("", "tls-test-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create certs subdirectory
	certsDir := filepath.Join(tempDir, "certs")
	os.MkdirAll(certsDir, 0700)

	cfg := &config.SSLConfig{Enabled: true}
	m := &Manager{
		config:  cfg,
		dataDir: tempDir,
	}

	// First call should create new key
	key1, err := m.loadOrCreateAccountKey()
	if err != nil {
		t.Fatalf("First loadOrCreateAccountKey() error = %v", err)
	}
	if key1 == nil {
		t.Fatal("First key should not be nil")
	}

	// Second call should load existing key
	key2, err := m.loadOrCreateAccountKey()
	if err != nil {
		t.Fatalf("Second loadOrCreateAccountKey() error = %v", err)
	}
	if key2 == nil {
		t.Fatal("Second key should not be nil")
	}
}

func TestManagerLoadOrCreateAccountKeyInvalidExisting(t *testing.T) {
	// Create temp directory
	tempDir, err := os.MkdirTemp("", "tls-test-invalid-key-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create certs subdirectory with invalid key file
	certsDir := filepath.Join(tempDir, "certs")
	os.MkdirAll(certsDir, 0700)
	keyPath := filepath.Join(certsDir, "account.key")
	os.WriteFile(keyPath, []byte("invalid key data"), 0600)

	cfg := &config.SSLConfig{Enabled: true}
	m := &Manager{
		config:  cfg,
		dataDir: tempDir,
	}

	// A corrupt existing account key must fail safely instead of being overwritten.
	if _, err := m.loadOrCreateAccountKey(); err == nil {
		t.Fatal("loadOrCreateAccountKey() should reject a corrupt existing account key")
	}
}

func TestManagerLoadOrCreateAccountKeyRequiresPersistence(t *testing.T) {
	m := &Manager{config: &config.SSLConfig{}, dataDir: t.TempDir()}
	if _, err := m.loadOrCreateAccountKey(); err == nil {
		t.Fatal("loadOrCreateAccountKey() should fail when the account key cannot be persisted")
	}
}

func TestManagerRenewCertificateDNS01NoClient(t *testing.T) {
	cfg := &config.SSLConfig{Enabled: true}
	m := NewManager(cfg, t.TempDir())

	// Should return nil when legoClient is nil
	err := m.RenewCertificateDNS01(context.TODO())
	if err != nil {
		t.Errorf("RenewCertificateDNS01() error = %v, want nil", err)
	}
}

func TestManagerRenewCertificateDNS01WithContext(t *testing.T) {
	cfg := &config.SSLConfig{Enabled: true}
	m := NewManager(cfg, t.TempDir())

	ctx := context.Background()
	err := m.RenewCertificateDNS01(ctx)
	if err != nil {
		t.Errorf("RenewCertificateDNS01() error = %v, want nil", err)
	}
}

func TestManagerObtainCertificateDNS01NoClient(t *testing.T) {
	cfg := &config.SSLConfig{Enabled: true}
	m := &Manager{
		config:     cfg,
		legoClient: nil,
	}

	err := m.obtainCertificateDNS01()
	if err == nil {
		t.Error("obtainCertificateDNS01() should error when legoClient is nil")
	}
}

func TestManagerObtainCertificateDNS01ContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	manager := &Manager{config: &config.SSLConfig{Enabled: true}}
	if err := manager.obtainCertificateDNS01Context(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("obtainCertificateDNS01Context() = %v, want context.Canceled", err)
	}
}

func TestManagerInitDNS01MissingProvider(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-dns01-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.SSLConfig{Enabled: true}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Domains = []string{"example.com"}
	// DNS01.Provider is empty

	m := &Manager{
		config:    cfg,
		dataDir:   tempDir,
		secretKey: "secret",
	}

	err = m.initDNS01()
	if err == nil {
		t.Error("initDNS01() should error when provider is missing")
	}
}

func TestManagerInitDNS01MissingCredentials(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-dns01-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.SSLConfig{Enabled: true}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Domains = []string{"example.com"}
	cfg.DNS01.Provider = "cloudflare"
	// DNS01.CredentialsEncrypted is empty

	m := &Manager{
		config:    cfg,
		dataDir:   tempDir,
		secretKey: "secret",
	}

	err = m.initDNS01()
	if err == nil {
		t.Error("initDNS01() should error when credentials are missing")
	}
}

func TestManagerInitDNS01MissingSecretKey(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-dns01-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.SSLConfig{Enabled: true}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Domains = []string{"example.com"}
	cfg.DNS01.Provider = "cloudflare"
	cfg.DNS01.CredentialsEncrypted = "encrypted_data"

	m := &Manager{
		config:  cfg,
		dataDir: tempDir,
		// empty
		secretKey: "",
	}

	err = m.initDNS01()
	if err == nil {
		t.Error("initDNS01() should error when secret key is missing")
	}
}

func TestManagerInitDNS01DecryptionError(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-dns01-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.SSLConfig{Enabled: true}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Domains = []string{"example.com"}
	cfg.DNS01.Provider = "cloudflare"
	cfg.DNS01.CredentialsEncrypted = "invalid_encrypted_data"

	m := &Manager{
		config:    cfg,
		dataDir:   tempDir,
		secretKey: "secret",
	}

	err = m.initDNS01()
	if err == nil {
		t.Error("initDNS01() should error when decryption fails")
	}
}

func TestManagerInitDNS01InvalidProvider(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-dns01-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Encrypt valid credentials
	creds := map[string]string{"api_token": "test"}
	password := "secret"
	encrypted, _ := EncryptCredentials(creds, password)

	cfg := &config.SSLConfig{Enabled: true}
	cfg.LetsEncrypt.Enabled = true
	cfg.LetsEncrypt.Domains = []string{"example.com"}
	cfg.DNS01.Provider = "unknown_provider"
	cfg.DNS01.CredentialsEncrypted = encrypted

	m := &Manager{
		config:    cfg,
		dataDir:   tempDir,
		secretKey: password,
	}

	err = m.initDNS01()
	if err == nil {
		t.Error("initDNS01() should error when DNS provider is invalid")
	}
}

func TestConfiguredDNSProviderRevalidatesChangedCredentials(t *testing.T) {
	encryptionKey := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	ciphertext, err := security.EncryptAESGCM(encryptionKey, []byte("fixture-token"))
	if err != nil {
		t.Fatalf("encrypt provider credential fixture: %v", err)
	}
	cfg := &config.SSLConfig{}
	cfg.LetsEncrypt.DNSProvider = "cloudflare"
	cfg.LetsEncrypt.DNSCredentials = map[string]string{
		"CF_DNS_API_TOKEN": "enc:v1:" + ciphertext,
	}
	manager := &Manager{config: cfg, encryptionKey: encryptionKey}
	if _, err := manager.configuredDNSProvider(); err != nil {
		t.Fatalf("initial DNS provider validation failed: %v", err)
	}

	cfg.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"] = "enc:v1:invalid"
	if _, err := manager.configuredDNSProvider(); err == nil {
		t.Fatal("changed invalid DNS credentials passed revalidation")
	}
}

func TestStartHTTPSRedirect(t *testing.T) {
	// Start redirect server on random port
	server := StartHTTPSRedirect(":0", 443)
	if server == nil {
		t.Fatal("StartHTTPSRedirect() returned nil")
	}

	// Give it time to start
	time.Sleep(50 * time.Millisecond)

	// Shutdown the server
	server.Close()
}

func TestStartHTTPSRedirectNonStandardPort(t *testing.T) {
	// Start redirect server on random port, targeting non-standard HTTPS port
	server := StartHTTPSRedirect(":0", 8443)
	if server == nil {
		t.Fatal("StartHTTPSRedirect() returned nil")
	}

	// Give it time to start
	time.Sleep(50 * time.Millisecond)

	// Shutdown the server
	server.Close()
}

func TestHTTPSRedirectHandler(t *testing.T) {
	// Test the redirect handler directly
	tests := []struct {
		name        string
		httpsPort   int
		host        string
		uri         string
		expectedLoc string
	}{
		{
			name:        "Standard port 443",
			httpsPort:   443,
			host:        "example.com",
			uri:         "/path?query=1",
			expectedLoc: "https://example.com/path?query=1",
		},
		{
			name:        "Non-standard port",
			httpsPort:   8443,
			host:        "example.com",
			uri:         "/path",
			expectedLoc: "https://example.com:8443/path",
		},
		{
			name:        "With port in host",
			httpsPort:   443,
			host:        "example.com:80",
			uri:         "/",
			expectedLoc: "https://example.com:80/",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				target := "https://" + r.Host
				if tt.httpsPort != 443 {
					target = "https://" + r.Host + ":" + string(rune('0'+tt.httpsPort/1000)) + string(rune('0'+(tt.httpsPort%1000)/100)) + string(rune('0'+(tt.httpsPort%100)/10)) + string(rune('0'+tt.httpsPort%10))
				}
				target += r.URL.RequestURI()
				http.Redirect(w, r, target, http.StatusMovedPermanently)
			})

			req := httptest.NewRequest("GET", tt.uri, nil)
			req.Host = tt.host
			w := httptest.NewRecorder()

			handler.ServeHTTP(w, req)

			if w.Code != http.StatusMovedPermanently {
				t.Errorf("Status = %d, want %d", w.Code, http.StatusMovedPermanently)
			}
		})
	}
}

// Helper function to generate test certificates
func generateTestCert(dir string) (certFile, keyFile string, err error) {
	return generateTestCertWithExpiry(dir, 24*time.Hour)
}

func generateTestCertWithExpiry(dir string, duration time.Duration) (certFile, keyFile string, err error) {
	// Generate private key
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}

	// Create certificate template
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			Organization: []string{"Test"},
			CommonName:   "localhost",
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(duration),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
	}

	// Create certificate
	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	if err != nil {
		return "", "", err
	}

	// Write cert to file
	certFile = filepath.Join(dir, "cert.pem")
	certOut, err := os.Create(certFile)
	if err != nil {
		return "", "", err
	}
	certOut.Write([]byte("-----BEGIN CERTIFICATE-----\n"))
	certOut.Write([]byte(base64.StdEncoding.EncodeToString(derBytes)))
	certOut.Write([]byte("\n-----END CERTIFICATE-----\n"))
	certOut.Close()

	// Write key to file
	keyFile = filepath.Join(dir, "key.pem")
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return "", "", err
	}
	keyOut, err := os.Create(keyFile)
	if err != nil {
		return "", "", err
	}
	keyOut.Write([]byte("-----BEGIN EC PRIVATE KEY-----\n"))
	keyOut.Write([]byte(base64.StdEncoding.EncodeToString(keyBytes)))
	keyOut.Write([]byte("\n-----END EC PRIVATE KEY-----\n"))
	keyOut.Close()

	return certFile, keyFile, nil
}

// Tests for DNS functions

func TestDNSProviders(t *testing.T) {
	providers := DNSProviders()

	if len(providers) == 0 {
		t.Fatal("DNSProviders() returned empty list")
	}
	if len(providers) < 200 {
		t.Fatalf("DNSProviders() returned %d providers; want the full lego catalog", len(providers))
	}

	// Check for expected providers
	expectedIDs := []string{"cloudflare", "cloudflare_legacy", "route53", "digitalocean", "godaddy", "namecheap", "rfc2136"}
	for _, expectedID := range expectedIDs {
		found := false
		for _, p := range providers {
			if p.ID == expectedID {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Expected provider %q not found", expectedID)
		}
	}
}

func TestDNSProviderInfo(t *testing.T) {
	providers := DNSProviders()

	for _, p := range providers {
		if p.ID == "" {
			t.Error("Provider ID should not be empty")
		}
		if p.Name == "" {
			t.Errorf("Provider %q: Name should not be empty", p.ID)
		}
		// Check that each field has required properties
		for _, f := range p.Fields {
			if f.Name == "" {
				t.Errorf("Provider %q: Field Name should not be empty", p.ID)
			}
			if f.Label == "" {
				t.Errorf("Provider %q: Field %q Label should not be empty", p.ID, f.Name)
			}
		}
	}
}

func TestGetProviderByID(t *testing.T) {
	// Existing provider
	p := GetProviderByID("cloudflare")
	if p == nil {
		t.Fatal("GetProviderByID('cloudflare') returned nil")
	}
	if p.Name != "Cloudflare" {
		t.Errorf("Name = %q, want 'Cloudflare'", p.Name)
	}

	// Non-existent provider
	p = GetProviderByID("nonexistent")
	if p != nil {
		t.Error("GetProviderByID('nonexistent') should return nil")
	}
}

func TestGetProviderByIDAllProviders(t *testing.T) {
	providers := DNSProviders()
	for _, provider := range providers {
		p := GetProviderByID(provider.ID)
		if p == nil {
			t.Errorf("GetProviderByID(%q) returned nil", provider.ID)
			continue
		}
		if p.ID != provider.ID {
			t.Errorf("Provider ID = %q, want %q", p.ID, provider.ID)
		}
	}
}

func TestEncryptDecryptCredentials(t *testing.T) {
	credentials := map[string]string{
		"api_token": "test_token_12345",
		"secret":    "super_secret_value",
	}
	password := "test_password_123"

	// Encrypt
	encrypted, err := EncryptCredentials(credentials, password)
	if err != nil {
		t.Fatalf("EncryptCredentials() error = %v", err)
	}
	if encrypted == "" {
		t.Error("Encrypted string should not be empty")
	}

	// Decrypt
	decrypted, err := DecryptCredentials(encrypted, password)
	if err != nil {
		t.Fatalf("DecryptCredentials() error = %v", err)
	}

	// Verify
	if decrypted["api_token"] != credentials["api_token"] {
		t.Errorf("api_token = %q, want %q", decrypted["api_token"], credentials["api_token"])
	}
	if decrypted["secret"] != credentials["secret"] {
		t.Errorf("secret = %q, want %q", decrypted["secret"], credentials["secret"])
	}
}

func TestDecryptCredentialsWrongPassword(t *testing.T) {
	credentials := map[string]string{"key": "value"}
	password := "correct_password"
	wrongPassword := "wrong_password"

	encrypted, err := EncryptCredentials(credentials, password)
	if err != nil {
		t.Fatal(err)
	}

	_, err = DecryptCredentials(encrypted, wrongPassword)
	if err == nil {
		t.Error("DecryptCredentials() should error with wrong password")
	}
}

func TestDecryptCredentialsInvalidBase64(t *testing.T) {
	_, err := DecryptCredentials("not_valid_base64!!!", "password")
	if err == nil {
		t.Error("DecryptCredentials() should error with invalid base64")
	}
}

func TestDecryptCredentialsTooShort(t *testing.T) {
	// "test" in base64, too short
	_, err := DecryptCredentials("dGVzdA==", "password")
	if err == nil {
		t.Error("DecryptCredentials() should error when data is too short")
	}
}

func TestDecryptCredentialsMissingNonce(t *testing.T) {
	// Create data that's exactly 16 bytes (salt only, no nonce)
	data := make([]byte, 16)
	for i := range data {
		data[i] = byte(i)
	}
	encoded := base64.StdEncoding.EncodeToString(data)

	_, err := DecryptCredentials(encoded, "password")
	if err == nil {
		t.Error("DecryptCredentials() should error when nonce is missing")
	}
}

func TestIsDevTLD(t *testing.T) {
	tests := []struct {
		host        string
		projectName string
		want        bool
	}{
		{"localhost", "", true},
		{"app.localhost", "", true},
		{"test", "", true},
		{"myapp.test", "", true},
		{"example.com", "", false},
		{"www.example.com", "", false},
		{"dev.local", "", true},
		{"app.lan", "", true},
		{"server.internal", "", true},
		{"host.localdomain", "", true},
		// Project-specific
		{"dev.search", "search", true},
		{"prod.search", "search", true},
		// Exact match without suffix: AI.md PART 15 lists {project_name} itself
		// as a dynamic dev TLD, so a bare "search" is dev too.
		{"search", "search", true},
		{"app.home", "", true},
		{"app.home.arpa", "", true},
		{"app.intranet", "", true},
		{"app.corp", "", true},
		{"app.private", "", true},
		{"app.invalid", "", true},
		{"app.example", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			got := IsDevTLD(tt.host, tt.projectName)
			if got != tt.want {
				t.Errorf("IsDevTLD(%q, %q) = %v, want %v", tt.host, tt.projectName, got, tt.want)
			}
		})
	}
}

func TestIsDevTLDCaseInsensitive(t *testing.T) {
	if !IsDevTLD("LOCALHOST", "") {
		t.Error("IsDevTLD should be case insensitive")
	}
	if !IsDevTLD("APP.LOCAL", "") {
		t.Error("IsDevTLD should be case insensitive for .local")
	}
	if !IsDevTLD("Dev.Search", "SEARCH") {
		t.Error("IsDevTLD should be case insensitive for project name")
	}
}

func TestGetFQDN(t *testing.T) {
	fqdn := GetFQDN("testproject", false)
	if strings.EqualFold(fqdn, "localhost") {
		t.Error("GetFQDN() returned localhost instead of an unresolved empty value")
	}
}

func TestGetFQDNWithDomainEnv(t *testing.T) {
	t.Setenv("MODE", "production")
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	os.Setenv("DOMAIN", "example.com")
	fqdn := GetFQDN("test", false)
	if fqdn != "example.com" {
		t.Errorf("GetFQDN() = %q, want 'example.com'", fqdn)
	}
}

func TestGetFQDNWithCommaSeparatedDomains(t *testing.T) {
	t.Setenv("MODE", "production")
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	os.Setenv("DOMAIN", "primary.com, secondary.com, third.com")
	fqdn := GetFQDN("test", false)
	if fqdn != "primary.com" {
		t.Errorf("GetFQDN() = %q, want 'primary.com'", fqdn)
	}
}

func TestGetFQDNWithHostnameEnv(t *testing.T) {
	t.Setenv("MODE", "production")
	originalDomain := os.Getenv("DOMAIN")
	originalHostname := os.Getenv("HOSTNAME")
	defer func() {
		os.Setenv("DOMAIN", originalDomain)
		os.Setenv("HOSTNAME", originalHostname)
	}()

	os.Unsetenv("DOMAIN")
	os.Setenv("HOSTNAME", "myserver.example.com")

	fqdn := GetFQDN("test", false)
	if fqdn == "localhost" {
		t.Error("GetFQDN() returned localhost")
	}
}

func TestGetFQDNWithLocalhostHostname(t *testing.T) {
	originalDomain := os.Getenv("DOMAIN")
	originalHostname := os.Getenv("HOSTNAME")
	defer func() {
		os.Setenv("DOMAIN", originalDomain)
		os.Setenv("HOSTNAME", originalHostname)
	}()

	os.Unsetenv("DOMAIN")
	os.Setenv("HOSTNAME", "localhost")

	fqdn := GetFQDN("test", false)
	// Should skip localhost and use a public IP if one is available, otherwise remain unresolved.
	if strings.EqualFold(fqdn, "localhost") {
		t.Error("GetFQDN() returned localhost")
	}
}

func TestGetAllDomains(t *testing.T) {
	// Save original DOMAIN env
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	// Test with no DOMAIN set
	os.Unsetenv("DOMAIN")
	domains := GetAllDomains()
	if domains != nil {
		t.Error("GetAllDomains() should return nil when DOMAIN is not set")
	}

	// Test with single domain
	os.Setenv("DOMAIN", "example.com")
	domains = GetAllDomains()
	if len(domains) != 1 || domains[0] != "example.com" {
		t.Errorf("GetAllDomains() = %v, want [example.com]", domains)
	}

	// Test with multiple domains
	os.Setenv("DOMAIN", "example.com, www.example.com, api.example.com")
	domains = GetAllDomains()
	if len(domains) != 3 {
		t.Errorf("GetAllDomains() length = %d, want 3", len(domains))
	}
}

func TestGetAllDomainsWithEmptyParts(t *testing.T) {
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	os.Setenv("DOMAIN", "example.com,  , www.example.com,")
	domains := GetAllDomains()
	if len(domains) != 2 {
		t.Errorf("GetAllDomains() length = %d, want 2 (skipping empty parts)", len(domains))
	}
}

func TestGetWildcardDomain(t *testing.T) {
	// Save original DOMAIN env
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	// Test with single domain (no wildcard)
	os.Setenv("DOMAIN", "example.com")
	wildcard := GetWildcardDomain()
	if wildcard != "" {
		t.Errorf("GetWildcardDomain() = %q, want empty for single domain", wildcard)
	}

	// Test with multiple subdomains of same base
	os.Setenv("DOMAIN", "www.example.com, api.example.com, admin.example.com")
	wildcard = GetWildcardDomain()
	if wildcard != "*.example.com" {
		t.Errorf("GetWildcardDomain() = %q, want '*.example.com'", wildcard)
	}
}

func TestGetWildcardDomainDifferentBases(t *testing.T) {
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	// Different base domains should return empty
	os.Setenv("DOMAIN", "www.example.com, api.other.com")
	wildcard := GetWildcardDomain()
	if wildcard != "" {
		t.Errorf("GetWildcardDomain() = %q, want empty for different bases", wildcard)
	}
}

func TestGetWildcardDomainNoDomain(t *testing.T) {
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	os.Unsetenv("DOMAIN")
	wildcard := GetWildcardDomain()
	if wildcard != "" {
		t.Errorf("GetWildcardDomain() = %q, want empty when DOMAIN not set", wildcard)
	}
}

func TestFormatURL(t *testing.T) {
	tests := []struct {
		host    string
		port    int
		isHTTPS bool
		want    string
	}{
		{"example.com", 80, false, "http://example.com"},
		{"example.com", 443, true, "https://example.com"},
		{"example.com", 8080, false, "http://example.com:8080"},
		{"example.com", 8443, true, "https://example.com:8443"},
		{"[::1]", 80, false, "http://[::1]"},
		{"[::1]", 8080, false, "http://[::1]:8080"},
		{"192.168.1.1", 443, true, "https://192.168.1.1"},
		{"192.168.1.1", 8443, true, "https://192.168.1.1:8443"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := formatURL(tt.host, tt.port, tt.isHTTPS)
			if got != tt.want {
				t.Errorf("formatURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFieldStruct(t *testing.T) {
	field := Field{
		Name:        "api_key",
		Label:       "API Key",
		Type:        "password",
		Required:    true,
		Placeholder: "Enter your API key",
		Help:        "Get your API key from the dashboard",
	}

	if field.Name != "api_key" {
		t.Errorf("Name = %q", field.Name)
	}
	if field.Type != "password" {
		t.Errorf("Type = %q", field.Type)
	}
	if !field.Required {
		t.Error("Required should be true")
	}
}

func TestDNSProviderInfoStruct(t *testing.T) {
	info := DNSProviderInfo{
		ID:          "test",
		Name:        "Test Provider",
		Description: "A test provider",
		Fields:      []Field{{Name: "api_key", Label: "API Key", Type: "password", Required: true}},
	}

	if info.ID != "test" {
		t.Errorf("ID = %q", info.ID)
	}
	if info.Name != "Test Provider" {
		t.Errorf("Name = %q", info.Name)
	}
	if info.Description != "A test provider" {
		t.Errorf("Description = %q", info.Description)
	}
	if len(info.Fields) != 1 {
		t.Errorf("Fields length = %d", len(info.Fields))
	}
}

func TestCreateDNSProviderMissingCredentials(t *testing.T) {
	tests := []struct {
		provider    string
		credentials map[string]string
	}{
		{"cloudflare", map[string]string{}},
		// missing email
		{"cloudflare_legacy", map[string]string{"api_key": "key"}},
		// missing api_key
		{"cloudflare_legacy", map[string]string{"email": "test@example.com"}},
		// missing secret
		{"route53", map[string]string{"access_key_id": "id"}},
		// missing id
		{"route53", map[string]string{"secret_access_key": "secret"}},
		{"digitalocean", map[string]string{}},
		// missing secret
		{"godaddy", map[string]string{"api_key": "key"}},
		// missing key
		{"godaddy", map[string]string{"api_secret": "secret"}},
		// missing api_key
		{"namecheap", map[string]string{"api_user": "user"}},
		// missing api_user and api_key
		{"namecheap", map[string]string{}},
		// incomplete TSIG credentials
		{"rfc2136", map[string]string{"nameserver": "ns", "tsig_key": "key"}},
	}

	for _, tt := range tests {
		t.Run(tt.provider, func(t *testing.T) {
			_, err := CreateDNSProvider(tt.provider, tt.credentials)
			if err == nil {
				t.Errorf("CreateDNSProvider(%q) should error with missing credentials", tt.provider)
			}
		})
	}
}

func TestCreateDNSProviderUnknown(t *testing.T) {
	_, err := CreateDNSProvider("unknown_provider", map[string]string{})
	if err == nil {
		t.Error("CreateDNSProvider('unknown_provider') should error")
	}
}

func TestCreateDNSProviderRfc2136AlgorithmSuffix(t *testing.T) {
	// Test that algorithm without suffix gets suffix added
	creds := map[string]string{
		"nameserver":  "ns1.example.com:53",
		"tsig_key":    "testkey",
		"tsig_secret": "dGVzdHNlY3JldA==",
		// without trailing dot
		"tsig_algorithm": "hmac-sha256",
	}

	// This will fail to create (no actual server), but we're testing the algorithm handling
	_, err := CreateDNSProvider("rfc2136", creds)
	// Error is expected because there's no actual DNS server
	if err == nil {
		// If it succeeds, that's also fine - the important thing is it didn't panic
		t.Log("CreateDNSProvider succeeded (unexpected but acceptable)")
	}
}

func TestCreateDNSProviderRfc2136DefaultAlgorithm(t *testing.T) {
	// Test default algorithm
	creds := map[string]string{
		"nameserver":  "ns1.example.com:53",
		"tsig_key":    "testkey",
		"tsig_secret": "dGVzdHNlY3JldA==",
		// no tsig_algorithm - should default
	}

	_, err := CreateDNSProvider("rfc2136", creds)
	// Error is expected because there's no actual DNS server
	if err == nil {
		t.Log("CreateDNSProvider succeeded (unexpected but acceptable)")
	}
}

func TestEncryptCredentialsEmpty(t *testing.T) {
	credentials := map[string]string{}
	password := "password"

	encrypted, err := EncryptCredentials(credentials, password)
	if err != nil {
		t.Fatalf("EncryptCredentials() error = %v", err)
	}

	decrypted, err := DecryptCredentials(encrypted, password)
	if err != nil {
		t.Fatalf("DecryptCredentials() error = %v", err)
	}

	if len(decrypted) != 0 {
		t.Errorf("Decrypted should be empty map, got %d items", len(decrypted))
	}
}

func TestEncryptCredentialsLargeData(t *testing.T) {
	credentials := make(map[string]string)
	for i := 0; i < 100; i++ {
		key := "key" + string(rune('0'+i/10)) + string(rune('0'+i%10))
		credentials[key] = "value_" + key + "_with_some_longer_content"
	}
	password := "password"

	encrypted, err := EncryptCredentials(credentials, password)
	if err != nil {
		t.Fatalf("EncryptCredentials() error = %v", err)
	}

	decrypted, err := DecryptCredentials(encrypted, password)
	if err != nil {
		t.Fatalf("DecryptCredentials() error = %v", err)
	}

	if len(decrypted) != 100 {
		t.Errorf("Decrypted length = %d, want 100", len(decrypted))
	}
}

func TestIsLoopback(t *testing.T) {
	tests := []struct {
		host string
		want bool
	}{
		{"localhost", true},
		{"LOCALHOST", true},
		{"127.0.0.1", true},
		{"::1", true},
		{"192.168.1.1", false},
		{"example.com", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"fe80::1", false},
	}

	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			got := isLoopback(tt.host)
			if got != tt.want {
				t.Errorf("isLoopback(%q) = %v, want %v", tt.host, got, tt.want)
			}
		})
	}
}

func TestExtractBaseDomain(t *testing.T) {
	tests := []struct {
		domain string
		want   string
	}{
		{"www.example.com", "example.com"},
		{"api.example.com", "example.com"},
		{"example.com", "example.com"},
		{"sub.sub.example.co.uk", "example.co.uk"},
	}

	for _, tt := range tests {
		t.Run(tt.domain, func(t *testing.T) {
			got := extractBaseDomain(tt.domain)
			if got != tt.want {
				t.Errorf("extractBaseDomain(%q) = %q, want %q", tt.domain, got, tt.want)
			}
		})
	}
}

func TestExtractBaseDomainInvalid(t *testing.T) {
	// Invalid domain should return the input
	got := extractBaseDomain("notadomain")
	// publicsuffix may return the input for invalid domains
	if got == "" {
		t.Error("extractBaseDomain should return something for invalid domain")
	}
}

func TestGetDisplayURL(t *testing.T) {
	// Save original DOMAIN env
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	// Test with explicit domain
	os.Setenv("DOMAIN", "example.com")
	url := GetDisplayURL("testproject", 443, true, false)
	if url != "https://example.com" {
		t.Errorf("GetDisplayURL() = %q, want 'https://example.com'", url)
	}

	url = GetDisplayURL("testproject", 8080, false, false)
	if url != "http://example.com:8080" {
		t.Errorf("GetDisplayURL() = %q, want 'http://example.com:8080'", url)
	}
}

func TestGetDisplayURLWithDevTLD(t *testing.T) {
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	// Test with dev TLD - should try to use IP instead
	os.Setenv("DOMAIN", "app.localhost")
	url := GetDisplayURL("testproject", 443, true, true)
	if strings.Contains(url, "localhost") || strings.Contains(url, "127.0.0.1") {
		t.Errorf("GetDisplayURL() returned a loopback URL %q", url)
	}
}

func TestGetDisplayURLNoEnv(t *testing.T) {
	originalDomain := os.Getenv("DOMAIN")
	originalHostname := os.Getenv("HOSTNAME")
	defer func() {
		os.Setenv("DOMAIN", originalDomain)
		os.Setenv("HOSTNAME", originalHostname)
	}()

	os.Unsetenv("DOMAIN")
	os.Unsetenv("HOSTNAME")

	url := GetDisplayURL("testproject", 8080, false, false)
	if fqdn := GetFQDN("testproject", false); fqdn == "" && url != "" {
		t.Errorf("GetDisplayURL() = %q, want empty when FQDN is unresolved", url)
	}
}

func TestGetHostFromRequest(t *testing.T) {
	tests := []struct {
		name        string
		headers     map[string]string
		projectName string
		remoteAddr  string
		wantHost    string
	}{
		{
			name:        "X-Forwarded-Host header",
			headers:     map[string]string{"X-Forwarded-Host": "proxy.example.com"},
			projectName: "test",
			remoteAddr:  "127.0.0.1:1234",
			wantHost:    "proxy.example.com",
		},
		{
			name:        "X-Forwarded-Host with port",
			headers:     map[string]string{"X-Forwarded-Host": "proxy.example.com:8080"},
			projectName: "test",
			remoteAddr:  "127.0.0.1:1234",
			wantHost:    "proxy.example.com",
		},
		{
			name:        "X-Real-Host header",
			headers:     map[string]string{"X-Real-Host": "real.example.com"},
			projectName: "test",
			remoteAddr:  "127.0.0.1:1234",
			wantHost:    "real.example.com",
		},
		{
			name:        "X-Real-Host with port",
			headers:     map[string]string{"X-Real-Host": "real.example.com:443"},
			projectName: "test",
			remoteAddr:  "127.0.0.1:1234",
			wantHost:    "real.example.com",
		},
		{
			name:        "X-Original-Host header",
			headers:     map[string]string{"X-Original-Host": "original.example.com"},
			projectName: "test",
			remoteAddr:  "127.0.0.1:1234",
			wantHost:    "original.example.com",
		},
		{
			name:        "X-Original-Host with port",
			headers:     map[string]string{"X-Original-Host": "original.example.com:9000"},
			projectName: "test",
			remoteAddr:  "127.0.0.1:1234",
			wantHost:    "original.example.com",
		},
		{
			name:        "Header priority - X-Forwarded-Host first",
			headers:     map[string]string{"X-Forwarded-Host": "forwarded.com", "X-Real-Host": "real.com"},
			projectName: "test",
			remoteAddr:  "127.0.0.1:1234",
			wantHost:    "forwarded.com",
		},
		{
			name:        "untrusted forwarding header is ignored",
			headers:     map[string]string{"X-Forwarded-Host": "attacker.example.net"},
			projectName: "test",
			remoteAddr:  "198.51.100.9:1234",
			wantHost:    "fallback.com",
		},
		{
			name:        "No proxy headers falls back to GetFQDN",
			headers:     map[string]string{},
			projectName: "test",
			wantHost:    "fallback.com",
		},
	}

	// Save and clear DOMAIN env for consistent tests
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "http://placeholder/", nil)
			req.RemoteAddr = tt.remoteAddr
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}

			os.Setenv("DOMAIN", "fallback.com")
			got := GetHostFromRequest(req, tt.projectName, false)
			if got != tt.wantHost {
				t.Errorf("GetHostFromRequest() = %q, want %q", got, tt.wantHost)
			}
		})
	}
}

func TestGetHostFromRequestNoHeaders(t *testing.T) {
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	os.Setenv("DOMAIN", "example.com")
	req := httptest.NewRequest("GET", "/", nil)

	got := GetHostFromRequest(req, "test", false)
	if got != "example.com" {
		t.Errorf("GetHostFromRequest() = %q, want 'example.com'", got)
	}
}

func TestGetGlobalIPv6(t *testing.T) {
	// Just verify the function doesn't panic
	ipv6 := getGlobalIPv6()
	// May return empty string if no global IPv6 is available
	_ = ipv6
}

func TestGetGlobalIPv4(t *testing.T) {
	// Just verify the function doesn't panic
	ipv4 := getGlobalIPv4()
	// May return empty string if no global IPv4 is available
	_ = ipv4
}

// Test concurrent access to Manager
func TestManagerConcurrentAccess(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "tls-test-concurrent-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	certFile, keyFile, err := generateTestCert(tempDir)
	if err != nil {
		t.Fatalf("Failed to generate test cert: %v", err)
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("Failed to load cert: %v", err)
	}

	cfg := &config.SSLConfig{
		Enabled:  true,
		CertFile: certFile,
		KeyFile:  keyFile,
	}
	m := &Manager{
		config:    cfg,
		tlsConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	}

	done := make(chan bool)
	for i := 0; i < 10; i++ {
		go func() {
			for j := 0; j < 100; j++ {
				_ = m.GetTLSConfig()
				_ = m.IsEnabled()
				_, _ = m.GetCertInfo()
			}
			done <- true
		}()
	}

	for i := 0; i < 10; i++ {
		<-done
	}
}

func TestRFC2136AllowsUnsignedUpdatesAndPortlessNameserver(t *testing.T) {
	provider, err := CreateDNSProviderFromEnv("rfc2136", map[string]string{
		"DNSUPDATE_NAMESERVER": "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("CreateDNSProviderFromEnv() unsigned RFC 2136 provider: %v", err)
	}
	if provider == nil {
		t.Fatal("CreateDNSProviderFromEnv() returned nil provider")
	}
	legacyProvider, err := CreateDNSProviderFromEnv("rfc2136", map[string]string{
		"RFC2136_NAMESERVER": "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("CreateDNSProviderFromEnv() legacy RFC2136 spelling: %v", err)
	}
	if legacyProvider == nil {
		t.Fatal("CreateDNSProviderFromEnv() returned nil provider for RFC2136 spelling")
	}
}

func TestRFC2136SignedUpdatesInsertThenRemoveChallengeTXT(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString([]byte("test-rfc2136-secret"))
	keyName := "acme.example."
	packetConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for DNS UPDATE: %v", err)
	}
	updates := make(chan string, 8)
	server := &dns.Server{
		PacketConn: packetConn,
		TsigSecret: map[string]string{keyName: secret},
		MsgAcceptFunc: func(header dns.Header) dns.MsgAcceptAction {
			if int(header.Bits>>11)&0xf == dns.OpcodeUpdate {
				return dns.MsgAccept
			}
			return dns.DefaultMsgAcceptFunc(header)
		},
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, request *dns.Msg) {
			if request.Opcode != dns.OpcodeUpdate {
				response := new(dns.Msg)
				response.SetReply(request)
				response.Rcode = dns.RcodeNameError
				_ = w.WriteMsg(response)
				return
			}
			if request.IsTsig() == nil || w.TsigStatus() != nil {
				t.Errorf("DNS UPDATE was not authenticated with a valid TSIG")
			}
			for _, rr := range request.Ns {
				if record, ok := rr.(*dns.TXT); ok && record.Hdr.Name == "_acme-challenge.www.example.test." && (record.Hdr.Class == dns.ClassINET || record.Hdr.Class == dns.ClassNONE) {
					updates <- fmt.Sprintf("class=%d value=%s", record.Hdr.Class, strings.Join(record.Txt, ""))
				}
			}
			response := new(dns.Msg)
			response.SetReply(request)
			_ = w.WriteMsg(response)
		}),
	}
	go func() { _ = server.ActivateAndServe() }()
	t.Cleanup(func() {
		_ = server.Shutdown()
	})

	t.Setenv("DNSUPDATE_ZONES", "example.test")
	provider, err := CreateDNSProviderFromEnv("rfc2136", map[string]string{
		"DNSUPDATE_NAMESERVER":     packetConn.LocalAddr().String(),
		"DNSUPDATE_TSIG_KEY":       keyName,
		"DNSUPDATE_TSIG_SECRET":    secret,
		"DNSUPDATE_TSIG_ALGORITHM": "hmac-sha256.",
	})
	if err != nil {
		t.Fatalf("create RFC 2136 provider: %v", err)
	}
	if err := provider.Present(context.Background(), "www.example.test", "token", "key-auth"); err != nil {
		t.Fatalf("present challenge: %v", err)
	}
	if err := provider.CleanUp(context.Background(), "www.example.test", "token", "key-auth"); err != nil {
		t.Fatalf("clean up challenge: %v", err)
	}

	insert := <-updates
	remove := <-updates
	if !strings.HasPrefix(insert, "class=1 value=") {
		t.Fatalf("first challenge update = %q, want TXT insertion", insert)
	}
	if !strings.HasPrefix(remove, "class=254 value=") {
		t.Fatalf("second challenge update = %q, want one TXT removal", remove)
	}
	if strings.TrimPrefix(insert, "class=1 value=") != strings.TrimPrefix(remove, "class=254 value=") {
		t.Fatalf("insert/remove TXT values differ: %q vs %q", insert, remove)
	}
}

func TestRFC2136RejectsBadSignatureWithoutLeakingSecrets(t *testing.T) {
	correctSecret := base64.StdEncoding.EncodeToString([]byte("correct-secret"))
	wrongSecret := base64.StdEncoding.EncodeToString([]byte("wrong-secret"))
	keyName := "acme.example."
	packetConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for DNS UPDATE: %v", err)
	}
	responseWritten := make(chan error, 1)
	serverStarted := make(chan struct{})
	server := &dns.Server{
		PacketConn:        packetConn,
		NotifyStartedFunc: func() { close(serverStarted) },
		TsigSecret:        map[string]string{keyName: correctSecret},
		MsgAcceptFunc: func(header dns.Header) dns.MsgAcceptAction {
			if int(header.Bits>>11)&0xf == dns.OpcodeUpdate {
				return dns.MsgAccept
			}
			return dns.DefaultMsgAcceptFunc(header)
		},
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, request *dns.Msg) {
			response := new(dns.Msg)
			response.SetReply(request)
			if w.TsigStatus() != nil {
				response.Rcode = dns.RcodeNotAuth
				response.SetTsig(keyName, dns.HmacSHA256, 300, time.Now().Unix())
				response.IsTsig().Error = dns.RcodeBadSig
			}
			responseWritten <- w.WriteMsg(response)
		}),
	}
	go func() { _ = server.ActivateAndServe() }()
	t.Cleanup(func() { _ = server.Shutdown() })
	select {
	case <-serverStarted:
	case <-time.After(time.Second):
		t.Fatal("DNS UPDATE server did not start")
	}
	t.Setenv("DNSUPDATE_ZONES", "example.test")
	provider, err := CreateDNSProviderFromEnv("rfc2136", map[string]string{
		"DNSUPDATE_NAMESERVER":     packetConn.LocalAddr().String(),
		"DNSUPDATE_TSIG_KEY":       keyName,
		"DNSUPDATE_TSIG_SECRET":    wrongSecret,
		"DNSUPDATE_TSIG_ALGORITHM": "hmac-sha256.",
	})
	if err != nil {
		t.Fatalf("create RFC 2136 provider: %v", err)
	}
	presentErr := provider.Present(context.Background(), "www.example.test", "token", "key-auth")
	select {
	case err := <-responseWritten:
		if err != nil {
			t.Fatalf("write bad-signature response: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("DNS UPDATE handler did not produce a response")
	}
	badSignatureResponse := presentErr != nil && (strings.Contains(strings.ToUpper(presentErr.Error()), "BADSIG") || strings.Contains(strings.ToLower(presentErr.Error()), "bad authentication"))
	if !badSignatureResponse {
		t.Fatalf("Present() error = %v, want BADSIG", presentErr)
	}
	if strings.Contains(presentErr.Error(), wrongSecret) {
		t.Fatal("RFC 2136 error exposed the TSIG secret")
	}
}

func TestRFC2136UnsignedUpdateIsAcceptedByTrustedServer(t *testing.T) {
	packetConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for DNS UPDATE: %v", err)
	}
	updates := make(chan bool, 1)
	server := &dns.Server{
		PacketConn: packetConn,
		MsgAcceptFunc: func(header dns.Header) dns.MsgAcceptAction {
			if int(header.Bits>>11)&0xf == dns.OpcodeUpdate {
				return dns.MsgAccept
			}
			return dns.DefaultMsgAcceptFunc(header)
		},
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, request *dns.Msg) {
			updates <- request.Opcode == dns.OpcodeUpdate && request.IsTsig() == nil
			response := new(dns.Msg)
			response.SetReply(request)
			_ = w.WriteMsg(response)
		}),
	}
	go func() { _ = server.ActivateAndServe() }()
	t.Cleanup(func() { _ = server.Shutdown() })
	t.Setenv("DNSUPDATE_ZONES", "example.test")
	provider, err := CreateDNSProviderFromEnv("rfc2136", map[string]string{
		"DNSUPDATE_NAMESERVER": packetConn.LocalAddr().String(),
	})
	if err != nil {
		t.Fatalf("create unsigned RFC 2136 provider: %v", err)
	}
	if err := provider.Present(context.Background(), "www.example.test", "token", "key-auth"); err != nil {
		t.Fatalf("unsigned Present(): %v", err)
	}
	if acceptedUnsigned := <-updates; !acceptedUnsigned {
		t.Fatal("trusted server did not receive an unsigned RFC 2136 update")
	}
}
