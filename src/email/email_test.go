package email

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/config"
)

// Tests for EmailConfig

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultEmailConfig()

	if cfg == nil {
		t.Fatal("DefaultEmailConfig() returned nil")
	}
	if cfg.Enabled {
		t.Error("Enabled should be false by default")
	}
	if cfg.SMTP.Port != 587 {
		t.Errorf("SMTP.Port = %d, want 587", cfg.SMTP.Port)
	}
	if cfg.SMTP.TLS != "auto" {
		t.Errorf("SMTP.TLS = %q, want auto", cfg.SMTP.TLS)
	}
}

func TestAutoDetectSMTPProbesLocalRelayWithoutFQDN(t *testing.T) {
	cfg := config.DefaultServerConfig()
	path := filepath.Join(t.TempDir(), "server.yml")
	cfg.SetPath(path)
	if err := cfg.SaveServerConfigToFile(path); err != nil {
		t.Fatalf("save initial config: %v", err)
	}

	originalDetector := detectSMTP
	detectSMTP = func(fqdn, globalIPv4 string) *DetectedSMTP {
		if fqdn != "" || globalIPv4 != "" {
			t.Fatalf("detectSMTP(%q, %q), want local-only probe inputs", fqdn, globalIPv4)
		}
		return &DetectedSMTP{Host: "127.0.0.1", Port: 25}
	}
	t.Cleanup(func() { detectSMTP = originalDetector })

	available, err := AutoDetectSMTP(cfg)
	if err != nil || !available {
		t.Fatalf("AutoDetectSMTP() = (%t, %v), want (true, nil)", available, err)
	}
}

func TestSMTPProbePortsFollowSpecificationPriority(t *testing.T) {
	ports := smtpProbePorts()
	want := []int{25, 465, 587}
	if len(ports) != len(want) {
		t.Fatalf("smtpProbePorts() returned %d ports, want %d", len(ports), len(want))
	}
	for i, port := range want {
		if ports[i].port != port {
			t.Errorf("smtpProbePorts()[%d].port = %d, want %d", i, ports[i].port, port)
		}
	}
}

func TestConfigStruct(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host:     "smtp.example.com",
			Port:     465,
			Username: "user@example.com",
			Password: "secret",
			TLS:      "tls",
		},
		From: FromConfig{
			Name:  "My App",
			Email: "noreply@example.com",
		},
		AdminEmails: []string{"admin@example.com", "ops@example.com"},
	}

	if cfg.SMTP.Host != "smtp.example.com" {
		t.Errorf("SMTP.Host = %q", cfg.SMTP.Host)
	}
	if cfg.SMTP.Port != 465 {
		t.Errorf("SMTP.Port = %d", cfg.SMTP.Port)
	}
	if len(cfg.AdminEmails) != 2 {
		t.Errorf("AdminEmails length = %d", len(cfg.AdminEmails))
	}
}

func TestSecurityReportStatusMessageUsesCustomizableTemplateDataOnly(t *testing.T) {
	mailer := NewMailer(&EmailConfig{Lang: "en"})
	message, err := mailer.securityReportStatusMessage("researcher@example.test", "sec_0123456789abcdef", "triaged")
	if err != nil {
		t.Fatalf("securityReportStatusMessage() error = %v", err)
	}
	if message.Subject != "Security report status updated" {
		t.Fatalf("subject = %q", message.Subject)
	}
	if message.Body != "The status of security report sec_0123456789abcdef is now Triaged." {
		t.Fatalf("body = %q", message.Body)
	}
	if len(message.To) != 1 || message.To[0] != "researcher@example.test" {
		t.Fatalf("recipients = %v, want researcher only", message.To)
	}
	if strings.Contains(strings.ToLower(message.Body), "summary") || strings.Contains(strings.ToLower(message.Body), "endpoint") {
		t.Fatalf("body contains report details: %q", message.Body)
	}
}

func TestSecurityReportStatusMessageUsesStoredResearcherLocale(t *testing.T) {
	mailer := NewMailer(&EmailConfig{Lang: "en"})
	message, err := mailer.securityReportStatusMessageLocalized("researcher@example.test", "sec_0123456789abcdef", "triaged", "es")
	if err != nil {
		t.Fatalf("securityReportStatusMessageLocalized() error = %v", err)
	}
	if message.Subject != "Estado del informe de seguridad actualizado" {
		t.Fatalf("subject = %q, want Spanish status subject", message.Subject)
	}
	if message.Body != "El estado del informe de seguridad sec_0123456789abcdef ahora es Evaluado." {
		t.Fatalf("body = %q, want Spanish status body", message.Body)
	}
}

func TestMailerI2PTemplateVariablesFollowAvailableAddress(t *testing.T) {
	mailer := NewMailer(&EmailConfig{})
	if vars := mailer.baseVars(); vars["i2p_address"] != "" || vars["i2p_url"] != "" {
		t.Fatalf("I2P variables before address availability = (%q, %q), want empty", vars["i2p_address"], vars["i2p_url"])
	}
	mailer.SetI2PAddress("exampleb32address.b32.i2p")
	vars := mailer.baseVars()
	if vars["i2p_address"] != "exampleb32address.b32.i2p" || vars["i2p_url"] != "http://exampleb32address.b32.i2p" {
		t.Fatalf("I2P variables after address availability = (%q, %q)", vars["i2p_address"], vars["i2p_url"])
	}
}

func TestNewMailerDefaultsUnknownTLSModeToAuto(t *testing.T) {
	cfg := &EmailConfig{SMTP: SMTPConfig{TLS: "unrecognized"}}
	mailer := NewMailer(cfg)
	if got := mailer.config.SMTP.TLS; got != "auto" {
		t.Fatalf("mailer TLS mode = %q, want auto", got)
	}
	if got := cfg.SMTP.TLS; got != "unrecognized" {
		t.Fatalf("input config TLS mode changed to %q", got)
	}
}

// Tests for Mailer

func TestNewMailer(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "smtp.example.com",
			Port: 587,
		},
		From: FromConfig{
			Email: "test@example.com",
		},
	}

	ml := NewMailer(cfg)

	if ml == nil {
		t.Fatal("NewMailer() returned nil")
	}
	if ml.config == cfg || ml.config.SMTP.Host != cfg.SMTP.Host || ml.config.SMTP.Port != cfg.SMTP.Port || ml.config.From.Email != cfg.From.Email {
		t.Error("mailer should retain a normalized copy of the provided config")
	}
}

func TestNewMailerNilConfig(t *testing.T) {
	ml := NewMailer(nil)

	if ml == nil {
		t.Fatal("NewMailer(nil) returned nil")
	}
	if ml.config == nil {
		t.Error("config should not be nil")
	}
	if ml.config.SMTP.Port != 587 {
		t.Errorf("Should use default config, got Port = %d", ml.config.SMTP.Port)
	}
}

func TestMailerSendReturnsDeliveryErrorWithoutRetry(t *testing.T) {
	originalDial := netDialTimeout
	dialCalls := 0
	netDialTimeout = func(network, address string, timeout time.Duration) (net.Conn, error) {
		dialCalls++
		return nil, errors.New("connection refused")
	}
	t.Cleanup(func() { netDialTimeout = originalDial })

	mailer := NewMailer(&EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "smtp.example.test",
			Port: 587,
			TLS:  "none",
		},
		From: FromConfig{Email: "sender@example.test"},
		FQDN: "example.test",
	})
	mailer.transportAvailable.Store(true)
	err := mailer.Send(NewMessage([]string{"recipient@example.test"}, "Test", "Body"))
	if err == nil {
		t.Fatal("Send() error = nil, want the SMTP connection error")
	}
	if dialCalls != 1 {
		t.Fatalf("SMTP dial attempts = %d, want exactly 1", dialCalls)
	}
}

func TestSendNowRequiresServerFQDN(t *testing.T) {
	mailer := NewMailer(&EmailConfig{
		Enabled: true,
		SMTP:    SMTPConfig{Host: "127.0.0.1", Port: 25, TLS: "none"},
		From:    FromConfig{Email: "no-reply@example.com"},
	})
	message := NewMessage([]string{"admin@example.com"}, "Test", "Message body")
	if err := mailer.SendNow(message); err == nil || !strings.Contains(err.Error(), "FQDN") {
		t.Fatalf("SendNow() error = %v, want missing FQDN error", err)
	}
}

func TestNewMessageIDRequiresValidFQDN(t *testing.T) {
	for _, fqdn := range []string{"", " example.com", "example.com\n"} {
		if messageID, err := newMessageID(fqdn); err == nil {
			t.Errorf("newMessageID(%q) = %q, want an error", fqdn, messageID)
		}
	}
	messageID, err := newMessageID("search.example.com")
	if err != nil {
		t.Fatalf("newMessageID(valid FQDN): %v", err)
	}
	if !strings.HasSuffix(messageID, "@search.example.com>") {
		t.Errorf("Message-ID = %q, want configured FQDN", messageID)
	}
}

func TestNewMailerFromConfigDoesNotUseAbsoluteBaseURLAsOrigin(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.net")
	for _, customFrom := range []string{"", "operator@example.net"} {
		cfg := &config.ServerConfig{}
		cfg.Server.Port = 80
		cfg.Server.Notifications.Email.SMTP.Host = "smtp.example.net"
		cfg.Server.BaseURL = "https://example.net"
		cfg.Server.Notifications.Email.From.Email = customFrom
		httputil.ConfigureStartupURLResolver(cfg)
		t.Cleanup(func() { httputil.ConfigureStartupURLResolver(nil) })
		mailer, ok := NewMailerFromConfig(cfg)
		if !ok || mailer == nil {
			t.Fatalf("NewMailerFromConfig(absolute base URL, from %q) = (%v, %v), want a resolved mailer", customFrom, mailer, ok)
		}
		if strings.Contains(mailer.config.AppURL, "https://example.net") {
			t.Errorf("AppURL = %q, must not use the absolute base URL as its origin", mailer.config.AppURL)
		}
	}
}

func TestNewMailerFromConfigUsesResolvedOrigin(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.net")
	cfg := &config.ServerConfig{}
	cfg.Server.FQDN = "wrong.example.org"
	cfg.Server.BaseURL = "/search"
	cfg.Server.Port = 80
	cfg.Server.Notifications.Email.SMTP.Host = "smtp.example.net"
	httputil.ConfigureStartupURLResolver(cfg)
	t.Cleanup(func() { httputil.ConfigureStartupURLResolver(nil) })
	mailer, ok := NewMailerFromConfig(cfg)
	if !ok || mailer == nil {
		t.Fatalf("NewMailerFromConfig() = (%v, %v), want configured mailer", mailer, ok)
	}
	if got, want := mailer.config.From.Email, "no-reply@search.example.net"; got != want {
		t.Errorf("From.Email = %q, want %q", got, want)
	}
	if got, want := mailer.config.AppURL, "http://search.example.net/search"; got != want {
		t.Errorf("AppURL = %q, want %q", got, want)
	}
}

func TestAutoDetectSMTPKeepsDetectedRelayInMemory(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.FQDN = "search.example.net"
	path := filepath.Join(t.TempDir(), "server.yml")
	cfg.SetPath(path)
	if err := cfg.SaveServerConfigToFile(path); err != nil {
		t.Fatalf("save initial config: %v", err)
	}

	originalDetector := detectSMTP
	detectSMTP = func(fqdn, globalIPv4 string) *DetectedSMTP {
		if fqdn != "search.example.net" || globalIPv4 != "192.0.2.10" {
			t.Fatalf("detectSMTP(%q, %q), want configured FQDN and cached public IP", fqdn, globalIPv4)
		}
		return &DetectedSMTP{Host: "127.0.0.1", Port: 25}
	}
	t.Cleanup(func() { detectSMTP = originalDetector })

	available, err := AutoDetectSMTP(cfg, "192.0.2.10")
	if err != nil || !available {
		t.Fatalf("AutoDetectSMTP() = (%t, %v), want (true, nil)", available, err)
	}
	if got := cfg.GetServerSettingsSnapshot().Notifications.Email.SMTP; got.Host != "127.0.0.1" || got.Port != 25 || got.TLS != "auto" {
		t.Fatalf("in-memory SMTP config = %+v, want detected host, port, and auto TLS", got)
	}
	if persisted, err := os.ReadFile(path); err == nil && strings.Contains(string(persisted), "host: 127.0.0.1") {
		t.Fatalf("autodetected SMTP relay was persisted: %s", persisted)
	}
}

func TestBootstrapMailerDisablesUnreachableSMTP(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.net")
	cfg := config.DefaultServerConfig()
	cfg.Server.FQDN = "search.example.net"
	cfg.Server.Port = 80
	cfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	cfg.Server.Notifications.Email.SMTP.Port = 587
	cfg.Server.Notifications.Email.SMTP.TLS = "auto"
	httputil.ConfigureStartupURLResolver(cfg)
	t.Cleanup(func() { httputil.ConfigureStartupURLResolver(nil) })

	originalDial := netDialTimeout
	netDialTimeout = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		return nil, fmt.Errorf("connection refused")
	}
	t.Cleanup(func() { netDialTimeout = originalDial })

	mailer, configured, err := BootstrapMailer(cfg)
	if err == nil || configured || mailer != nil {
		t.Fatalf("BootstrapMailer() = (%v, %t, %v), want disabled mailer and handshake error", mailer, configured, err)
	}
}

func TestBootstrapMailerProbesLocalRelayWithoutFQDN(t *testing.T) {
	cfg := config.DefaultServerConfig()

	originalDetector := detectSMTP
	detectSMTP = func(fqdn, globalIPv4 string) *DetectedSMTP {
		if fqdn != "" || globalIPv4 != "" {
			t.Fatalf("detectSMTP(%q, %q), want local-only probes", fqdn, globalIPv4)
		}
		return nil
	}
	t.Cleanup(func() { detectSMTP = originalDetector })

	mailer, configured, err := BootstrapMailer(cfg)
	if err != nil || configured || mailer != nil {
		t.Fatalf("BootstrapMailer() = (%v, %t, %v), want suppressed mailer", mailer, configured, err)
	}
}

func TestMailerIsEnabled(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()
	ml := NewMailer(&EmailConfig{SMTP: SMTPConfig{Host: host, Port: port, TLS: "none"}})
	if ml.IsEnabled() || ml.CanSend() {
		t.Fatal("mailer became available before the SMTP handshake")
	}
	if err := ml.TestConnection(); err != nil {
		t.Fatalf("TestConnection() error = %v", err)
	}
	if !ml.IsEnabled() || !ml.CanSend() {
		t.Fatal("mailer is unavailable after a successful SMTP handshake")
	}
}

// Tests for Message

func TestNewMessage(t *testing.T) {
	to := []string{"user@example.com"}
	subject := "Test Subject"
	body := "Test body content"

	msg := NewMessage(to, subject, body)

	if msg == nil {
		t.Fatal("NewMessage() returned nil")
	}
	if len(msg.To) != 1 {
		t.Errorf("To length = %d, want 1", len(msg.To))
	}
	if msg.To[0] != "user@example.com" {
		t.Errorf("To[0] = %q", msg.To[0])
	}
	if msg.Subject != subject {
		t.Errorf("Subject = %q", msg.Subject)
	}
	if msg.Body != body {
		t.Errorf("Body = %q", msg.Body)
	}
	if msg.ContentType != "text/plain" {
		t.Errorf("ContentType = %q, want text/plain", msg.ContentType)
	}
	if msg.Headers == nil {
		t.Error("Headers should be initialized")
	}
}

func TestMessageSetHTML(t *testing.T) {
	msg := NewMessage([]string{"user@example.com"}, "Test", "Plain body")
	htmlContent := "<h1>Hello</h1><p>World</p>"

	msg.SetHTML(htmlContent)

	if msg.HTMLBody != htmlContent {
		t.Errorf("HTMLBody = %q", msg.HTMLBody)
	}
	if msg.ContentType != "text/html" {
		t.Errorf("ContentType = %q, want text/html", msg.ContentType)
	}
}

func TestMessageStruct(t *testing.T) {
	msg := &Message{
		To:          []string{"to@example.com"},
		CC:          []string{"cc@example.com"},
		BCC:         []string{"bcc@example.com"},
		Subject:     "Test",
		Body:        "Body text",
		HTMLBody:    "<p>HTML</p>",
		ContentType: "text/html",
		Headers:     map[string]string{"X-Custom": "value"},
	}

	if len(msg.To) != 1 {
		t.Errorf("To length = %d", len(msg.To))
	}
	if len(msg.CC) != 1 {
		t.Errorf("CC length = %d", len(msg.CC))
	}
	if len(msg.BCC) != 1 {
		t.Errorf("BCC length = %d", len(msg.BCC))
	}
	if msg.Headers["X-Custom"] != "value" {
		t.Errorf("Headers['X-Custom'] = %q", msg.Headers["X-Custom"])
	}
}

// Tests for Send (without actual SMTP server)

func TestMailerSendDisabled(t *testing.T) {
	cfg := &EmailConfig{FQDN: "example.test"}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Body")

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error when SMTP availability has not been verified")
	}
	if !strings.Contains(err.Error(), "transport is not available") {
		t.Errorf("Error = %q, should report unavailable transport", err.Error())
	}
}

func TestMailerSendNoRecipients(t *testing.T) {
	cfg := &EmailConfig{Enabled: true}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{}, "Test", "Body")

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with no recipients")
	}
	if !strings.Contains(err.Error(), "no recipients") {
		t.Errorf("Error = %q, should mention 'no recipients'", err.Error())
	}
}

// Tests for SendToAdmins

func TestMailerSendToAdminsNoAdmins(t *testing.T) {
	cfg := &EmailConfig{
		Enabled:     true,
		AdminEmails: []string{},
	}
	ml := NewMailer(cfg)

	err := ml.SendToAdmins("Test Subject", "Test Body")
	if err == nil {
		t.Error("SendToAdmins() should error with no admin emails")
	}
	if !strings.Contains(err.Error(), "no admin emails") {
		t.Errorf("Error = %q, should mention 'no admin emails'", err.Error())
	}
}

func TestMailerSendToAdminDoesNotUseGenericRecipientsAsFallback(t *testing.T) {
	ml := NewMailer(&EmailConfig{
		Enabled:     true,
		AdminEmails: []string{"public@example.com"},
	})

	err := ml.SendToAdmin("Test Subject", "Test Body")
	if !errors.Is(err, ErrAdminEmailNotConfigured) {
		t.Fatalf("SendToAdmin() error = %v, want %v", err, ErrAdminEmailNotConfigured)
	}
}

func TestMaintenanceEmailSendersRequireConfiguredAdmin(t *testing.T) {
	mailer := NewMailer(&EmailConfig{})
	now := time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)

	for name, send := range map[string]func() error{
		"entered": func() error { return mailer.SendMaintenanceEntered("database", now) },
		"exhausted": func() error {
			return mailer.SendSelfHealingExhausted("database", 5, now)
		},
		"recovered": func() error { return mailer.SendMaintenanceRecovered("operator_restart", now, "healthy") },
	} {
		t.Run(name, func(t *testing.T) {
			if err := send(); !errors.Is(err, ErrAdminEmailNotConfigured) {
				t.Fatalf("maintenance email send error = %v, want %v", err, ErrAdminEmailNotConfigured)
			}
		})
	}
}

// Tests for formatAddress

func TestFormatAddress(t *testing.T) {
	cfg := DefaultEmailConfig()
	ml := NewMailer(cfg)

	tests := []struct {
		name    string
		email   string
		wantHas string
	}{
		{"", "test@example.com", "test@example.com"},
		{"Test User", "test@example.com", "Test User <test@example.com>"},
		{"John Doe", "john@example.com", "John Doe <john@example.com>"},
	}

	for _, tt := range tests {
		result := ml.formatAddress(tt.name, tt.email)
		if !strings.Contains(result, tt.wantHas) {
			t.Errorf("formatAddress(%q, %q) = %q, should contain %q", tt.name, tt.email, result, tt.wantHas)
		}
	}
}

// Tests for encodeHeader

func TestEncodeHeader(t *testing.T) {
	cfg := DefaultEmailConfig()
	ml := NewMailer(cfg)

	tests := []struct {
		name    string
		input   string
		encoded bool
	}{
		{"ascii", "Hello World", false},
		{"utf8", "Hello 世界", true},
		{"accents", "Café", true},
		{"empty", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ml.encodeHeader(tt.input)

			if tt.encoded {
				if !strings.HasPrefix(result, "=?UTF-8?B?") {
					t.Errorf("encodeHeader(%q) = %q, expected UTF-8 B encoding", tt.input, result)
				}
			} else {
				if result != tt.input {
					t.Errorf("encodeHeader(%q) = %q, want same as input", tt.input, result)
				}
			}
		})
	}
}

// Tests for SMTPConfig

func TestSMTPConfigStruct(t *testing.T) {
	smtp := SMTPConfig{
		Host:     "mail.example.com",
		Port:     587,
		Username: "user",
		Password: "pass",
		TLS:      "starttls",
	}

	if smtp.Host != "mail.example.com" {
		t.Errorf("Host = %q", smtp.Host)
	}
	if smtp.Port != 587 {
		t.Errorf("Port = %d", smtp.Port)
	}
	if smtp.TLS != "starttls" {
		t.Errorf("TLS = %q", smtp.TLS)
	}
}

// Tests for FromConfig

func TestFromConfigStruct(t *testing.T) {
	from := FromConfig{
		Name:  "My Application",
		Email: "app@example.com",
	}

	if from.Name != "My Application" {
		t.Errorf("Name = %q", from.Name)
	}
	if from.Email != "app@example.com" {
		t.Errorf("Email = %q", from.Email)
	}
}

// Tests for TLS mode handling

func TestTLSModes(t *testing.T) {
	modes := []string{"auto", "starttls", "tls", "none"}
	for _, mode := range modes {
		cfg := &EmailConfig{
			Enabled: true,
			SMTP: SMTPConfig{
				Host: "smtp.example.com",
				Port: 587,
				TLS:  mode,
			},
			From: FromConfig{
				Email: "test@example.com",
			},
		}
		ml := NewMailer(cfg)
		if ml.config.SMTP.TLS != mode {
			t.Errorf("TLS mode %q not preserved", mode)
		}
	}
}

// Tests for SendAlert

func TestMailerSendAlert(t *testing.T) {
	cfg := &EmailConfig{
		Enabled:     false,
		AdminEmails: []string{"admin@example.com"},
	}
	ml := NewMailer(cfg)

	err := ml.SendToAdmins("Test Alert", "Test message")
	if err == nil {
		t.Error("SendAlert() should error when email is disabled")
	}
}

func TestMailerSendAlertNoAdmins(t *testing.T) {
	cfg := &EmailConfig{
		Enabled:     true,
		AdminEmails: []string{},
	}
	ml := NewMailer(cfg)

	err := ml.SendToAdmins("Test Alert", "Test message")
	if err == nil {
		t.Error("SendAlert() should error with no admin emails")
	}
}

// Tests for SendSecurityAlert

// Per AI.md PART 17, email features are hidden/disabled when SMTP is not
// configured — that is a no-op, not an error. Every sender short-circuits
// with `return nil` when CanSend() is false.
func TestMailerSendSecurityAlert(t *testing.T) {
	cfg := &EmailConfig{
		Enabled:     false,
		AdminEmails: []string{"admin@example.com"},
		Events:      config.EmailEventsConfig{SecurityAlert: true},
	}
	ml := NewMailer(cfg)

	if err := ml.SendSecurityAlert("Login Failed", "192.168.1.1", "Multiple failed attempts"); err != nil {
		t.Errorf("SendSecurityAlert() with email disabled: want nil no-op, got %v", err)
	}
}

// Enabled is true but SMTP.Host is empty, so CanSend() is still false and the
// call must no-op before it ever reaches the empty AdminEmails check.
func TestMailerSendSecurityAlertNoAdmins(t *testing.T) {
	cfg := &EmailConfig{
		Enabled:     true,
		AdminEmails: []string{},
		Events:      config.EmailEventsConfig{SecurityAlert: true},
	}
	ml := NewMailer(cfg)

	if err := ml.SendSecurityAlert("Security Event", "10.0.0.1", "Details here"); err != nil {
		t.Errorf("SendSecurityAlert() with no SMTP host: want nil no-op, got %v", err)
	}
}

// Tests for TestConnection

func TestMailerTestConnectionDisabled(t *testing.T) {
	cfg := &EmailConfig{Enabled: false}
	ml := NewMailer(cfg)

	err := ml.TestConnection()
	if err == nil || !strings.Contains(err.Error(), "host") {
		t.Errorf("TestConnection() error = %v, want missing SMTP host", err)
	}
	if ml.CanSend() {
		t.Error("mailer became available without an SMTP endpoint")
	}
}

func TestMailerTestConnectionNoHost(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "",
			Port: 587,
		},
	}
	ml := NewMailer(cfg)

	err := ml.TestConnection()
	if err == nil {
		t.Error("TestConnection() should error with no host")
	}
}

// Tests for DetectedSMTP struct

func TestDetectedSMTPStruct(t *testing.T) {
	detected := &DetectedSMTP{
		Host:         "smtp.example.com",
		Port:         587,
		TLS:          false,
		STARTTLS:     true,
		AuthRequired: true,
	}

	if detected.Host != "smtp.example.com" {
		t.Errorf("Host = %q", detected.Host)
	}
	if detected.Port != 587 {
		t.Errorf("Port = %d", detected.Port)
	}
	if detected.TLS {
		t.Error("TLS should be false")
	}
	if !detected.STARTTLS {
		t.Error("STARTTLS should be true")
	}
	if !detected.AuthRequired {
		t.Error("AuthRequired should be true")
	}
}

func TestDetectedSMTPStructTLS(t *testing.T) {
	detected := &DetectedSMTP{
		Host:         "smtp.example.com",
		Port:         465,
		TLS:          true,
		STARTTLS:     false,
		AuthRequired: true,
	}

	if detected.Port != 465 {
		t.Errorf("Port = %d", detected.Port)
	}
	if !detected.TLS {
		t.Error("TLS should be true for port 465")
	}
}

// Tests for DetectAndConfigure

func TestDetectAndConfigureNoSMTP(t *testing.T) {
	cfg := DefaultEmailConfig()

	if cfg.Enabled {
		t.Error("Default config should not be enabled")
	}
	if cfg.SMTP.Port != 587 {
		t.Errorf("Default port = %d, want 587", cfg.SMTP.Port)
	}
}

// Tests for IsLocalSMTPAvailable

func TestIsLocalSMTPAvailable(t *testing.T) {
	_ = IsLocalSMTPAvailable()
}

// Tests for Message with CC and BCC

func TestMessageWithCCAndBCC(t *testing.T) {
	msg := NewMessage([]string{"to@example.com"}, "Test", "Body")
	msg.CC = []string{"cc1@example.com", "cc2@example.com"}
	msg.BCC = []string{"bcc@example.com"}

	if len(msg.CC) != 2 {
		t.Errorf("CC length = %d", len(msg.CC))
	}
	if len(msg.BCC) != 1 {
		t.Errorf("BCC length = %d", len(msg.BCC))
	}
}

func TestMessageWithHeaders(t *testing.T) {
	msg := NewMessage([]string{"to@example.com"}, "Test", "Body")
	msg.Headers["X-Priority"] = "1"
	msg.Headers["X-Custom-Header"] = "custom-value"

	if msg.Headers["X-Priority"] != "1" {
		t.Errorf("X-Priority = %q", msg.Headers["X-Priority"])
	}
	if msg.Headers["X-Custom-Header"] != "custom-value" {
		t.Errorf("X-Custom-Header = %q", msg.Headers["X-Custom-Header"])
	}
}

// Tests for EmailConfig YAML tags

func TestConfigYAMLTags(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host:     "smtp.example.com",
			Port:     587,
			Username: "user",
			Password: "pass",
			TLS:      "auto",
		},
		From: FromConfig{
			Name:  "Test",
			Email: "test@example.com",
		},
		AdminEmails: []string{"admin@example.com"},
	}

	if cfg.SMTP.Host != "smtp.example.com" {
		t.Errorf("SMTP.Host = %q", cfg.SMTP.Host)
	}
}

// Tests for encodeHeader edge cases

func TestEncodeHeaderEdgeCases(t *testing.T) {
	cfg := DefaultEmailConfig()
	ml := NewMailer(cfg)

	tests := []struct {
		name    string
		input   string
		encoded bool
	}{
		{"empty", "", false},
		{"numbers", "12345", false},
		{"symbols", "!@#$%^&*()", false},
		{"mixed with emoji", "Hello 👋", true},
		{"cyrillic", "Привет", true},
		{"japanese", "こんにちは", true},
		{"arabic", "مرحبا", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ml.encodeHeader(tt.input)
			if tt.encoded && !strings.HasPrefix(result, "=?UTF-8?B?") {
				t.Errorf("encodeHeader(%q) = %q, expected UTF-8 B encoding", tt.input, result)
			}
			if !tt.encoded && result != tt.input {
				t.Errorf("encodeHeader(%q) = %q, expected no change", tt.input, result)
			}
		})
	}
}

// Tests for formatAddress edge cases

func TestFormatAddressEdgeCases(t *testing.T) {
	cfg := DefaultEmailConfig()
	ml := NewMailer(cfg)

	tests := []struct {
		name  string
		email string
		want  string
	}{
		{"", "test@example.com", "test@example.com"},
		{"Simple Name", "test@example.com", "Simple Name <test@example.com>"},
		{"Name With Spaces", "test@example.com", "Name With Spaces <test@example.com>"},
	}

	for _, tt := range tests {
		result := ml.formatAddress(tt.name, tt.email)
		if result != tt.want {
			t.Errorf("formatAddress(%q, %q) = %q, want %q", tt.name, tt.email, result, tt.want)
		}
	}
}

// Tests for different port configurations

func TestSMTPPortConfigurations(t *testing.T) {
	tests := []struct {
		name string
		port int
		tls  string
	}{
		{"standard", 25, "none"},
		{"submission", 587, "starttls"},
		{"smtps", 465, "tls"},
		{"custom", 2525, "auto"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &EmailConfig{
				Enabled: true,
				SMTP: SMTPConfig{
					Host: "smtp.example.com",
					Port: tt.port,
					TLS:  tt.tls,
				},
			}
			ml := NewMailer(cfg)

			if ml.config.SMTP.Port != tt.port {
				t.Errorf("Port = %d, want %d", ml.config.SMTP.Port, tt.port)
			}
			if ml.config.SMTP.TLS != tt.tls {
				t.Errorf("TLS = %q, want %q", ml.config.SMTP.TLS, tt.tls)
			}
		})
	}
}

// Tests for Send with various message configurations

func TestMailerSendWithHTML(t *testing.T) {
	cfg := &EmailConfig{Enabled: false}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Plain body")
	msg.SetHTML("<h1>Hello</h1>")

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error when disabled")
	}
	if msg.HTMLBody != "<h1>Hello</h1>" {
		t.Errorf("HTMLBody = %q", msg.HTMLBody)
	}
	if msg.ContentType != "text/html" {
		t.Errorf("ContentType = %q", msg.ContentType)
	}
}

func TestMailerSendNilMessage(t *testing.T) {
	cfg := &EmailConfig{Enabled: true}
	ml := NewMailer(cfg)

	msg := NewMessage([]string{}, "Test", "Body")
	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with empty recipients")
	}
}

// Tests for multiple admin emails

func TestConfigMultipleAdminEmails(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		AdminEmails: []string{
			"admin1@example.com",
			"admin2@example.com",
			"admin3@example.com",
		},
	}

	if len(cfg.AdminEmails) != 3 {
		t.Errorf("AdminEmails length = %d", len(cfg.AdminEmails))
	}
}

// Tests for DetectSMTP

func TestDetectSMTP(t *testing.T) {
	result := DetectSMTP("", "")
	_ = result
}

// Tests for getDefaultGateway

func TestGetDefaultGateway(t *testing.T) {
	gateway := getDefaultGateway()
	_ = gateway
}

// Tests for tryDetectSMTP with unreachable host

func TestTryDetectSMTPUnreachable(t *testing.T) {
	result := tryDetectSMTP("127.0.0.1", 59999, false)
	if result != nil {
		t.Error("tryDetectSMTP should return nil for unreachable port")
	}
}

func TestTryDetectSMTPTLSUnreachable(t *testing.T) {
	result := tryDetectSMTP("127.0.0.1", 59998, true)
	if result != nil {
		t.Error("tryDetectSMTP with TLS should return nil for unreachable port")
	}
}

// Tests for EmailTemplate

func TestNewEmailTemplate(t *testing.T) {
	et := NewEmailTemplate()
	if et == nil {
		t.Fatal("NewEmailTemplate() returned nil")
	}
}

func completeEmailTemplateFixtureVars(overrides map[string]string) map[string]string {
	vars := previewVariableNames("TestApp", "https://example.com")
	for key, value := range overrides {
		vars[key] = value
	}
	return vars
}

func TestEmailTemplateRenderSecurityAlert(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":  "TestApp",
		"fqdn":      "https://example.com",
		"timestamp": "2026-06-13 12:00:00 UTC",
		"event":     "Suspicious Activity",
		"ip":        "10.0.0.1",
		"details":   "Multiple failed login attempts detected",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, body, err := et.Render(TemplateSecurityAlert, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	if !strings.Contains(body, "Suspicious Activity") {
		t.Error("Body should contain event")
	}
}

func TestEmailTemplateRenderBackupCompleted(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":  "TestApp",
		"fqdn":      "https://example.com",
		"timestamp": "2026-06-13 02:00:00 UTC",
		"filename":  "scourli_backup_2026-06-13_020000.tar.gz",
		"size":      "10.5 MB",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, _, err := et.Render(TemplateBackupCompleted, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
}

func TestEmailTemplateRenderUpdateAvailable(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":        "TestApp",
		"fqdn":            "https://example.com",
		"timestamp":       "2026-06-13 12:00:00 UTC",
		"current_version": "1.2.3",
		"new_version":     "1.3.0",
		"release_date":    "2026-06-13",
		"channel":         "stable",
		"release_notes":   "Bug fixes and improvements",
		"update_url":      "https://example.com/releases/1.3.0",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, body, err := et.Render(TemplateUpdateAvailable, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	if !strings.Contains(body, "1.3.0") {
		t.Error("Body should contain new version")
	}
	if !strings.Contains(body, "stable") {
		t.Error("Body should contain selected release channel")
	}
}

func TestUpdateAvailableTemplateIncludesChannelAcrossSupportedLocales(t *testing.T) {
	et := NewEmailTemplate()
	for _, locale := range []string{"en", "ar", "de", "es", "fa", "fr", "he", "it", "ja", "nl", "pl", "pt", "ru", "ur", "zh"} {
		t.Run(locale, func(t *testing.T) {
			_, body, err := et.PreviewTemplateLocalized(TemplateUpdateAvailable, locale, "TestApp", "https://example.com")
			if err != nil {
				t.Fatalf("PreviewTemplateLocalized(): %v", err)
			}
			if !strings.Contains(body, "stable") || strings.Contains(body, "{channel}") || strings.Contains(body, "{label_channel}") {
				t.Fatalf("localized update-available template omitted channel: %q", body)
			}
		})
	}
}

func TestEmailTemplateRenderUpdateFailedAcrossSupportedLocales(t *testing.T) {
	et := NewEmailTemplate()
	for _, locale := range []string{"en", "ar", "de", "es", "fa", "fr", "he", "it", "ja", "nl", "pl", "pt", "ru", "ur", "zh"} {
		t.Run(locale, func(t *testing.T) {
			subject, body, err := et.PreviewTemplateLocalized(TemplateUpdateFailed, locale, "TestApp", "https://example.com")
			if err != nil {
				t.Fatalf("PreviewTemplateLocalized(): %v", err)
			}
			for _, required := range []string{"1.0.0", i18n.T(locale, "email.preview_samples.reason"), "replace"} {
				if !strings.Contains(body, required) {
					t.Errorf("localized update failure body missing %q", required)
				}
			}
			if subject == "" || strings.Contains(body, "{reason}") || strings.Contains(body, "{stage}") {
				t.Fatalf("invalid localized update failure template: subject=%q body=%q", subject, body)
			}
		})
	}
}

func TestSanitizeDatabaseErrorRedactsPathsAndCredentials(t *testing.T) {
	got := sanitizeDatabaseError("open /etc/search/server.yml: PASSWORD=secret Bearer abc https://example.test/path")
	for _, forbidden := range []string{"/etc/search/server.yml", "PASSWORD=secret", "Bearer abc"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("sanitizeDatabaseError() retained %q in %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "https://example.test/path") {
		t.Fatalf("sanitizeDatabaseError() altered the URL: %q", got)
	}
}

func TestEmailTemplatePreviewSamplesFollowLocale(t *testing.T) {
	templates := NewEmailTemplate()
	subject, body, err := templates.PreviewTemplateLocalized(TemplateUpdateFailed, "es", "TestApp", "https://example.com")
	if err != nil {
		t.Fatalf("PreviewTemplateLocalized(): %v", err)
	}
	if subject == "" || !strings.Contains(body, i18n.T("es", "email.preview_samples.reason")) {
		t.Fatalf("preview sample did not use Spanish: subject=%q body=%q", subject, body)
	}
	if strings.Contains(body, "sample error") {
		t.Fatalf("preview retained English sample prose: %q", body)
	}
}

func TestEmailTemplateRenderUpdateStagedAcrossSupportedLocales(t *testing.T) {
	et := NewEmailTemplate()
	for _, locale := range []string{"en", "ar", "de", "es", "fa", "fr", "he", "it", "ja", "nl", "pl", "pt", "ru", "ur", "zh"} {
		t.Run(locale, func(t *testing.T) {
			subject, body, err := et.PreviewTemplateLocalized(TemplateUpdateStaged, locale, "TestApp", "https://example.com")
			if err != nil {
				t.Fatalf("PreviewTemplateLocalized(): %v", err)
			}
			if subject == "" || !strings.Contains(body, "1.0.0") || strings.Contains(body, "{version}") {
				t.Fatalf("invalid localized staged-update template: subject=%q body=%q", subject, body)
			}
		})
	}
}

func TestSendUpdateStagedHonorsEventSetting(t *testing.T) {
	mailer := NewMailer(&EmailConfig{
		Enabled: true,
		SMTP:    SMTPConfig{Host: "smtp.example.com", Port: 587, TLS: "auto"},
		Events:  config.EmailEventsConfig{UpdateStaged: false},
	})
	if err := mailer.SendUpdateStaged("1.2.3"); err != nil {
		t.Fatalf("SendUpdateStaged() with event disabled error = %v", err)
	}
}

func TestEmailTemplateRenderInvalidType(t *testing.T) {
	et := NewEmailTemplate()

	_, _, err := et.Render(TemplateType("invalid_template"), map[string]string{})
	if err == nil {
		t.Error("Render() should error for invalid template type")
	}
}

func TestEmailTemplateRenderNilData(t *testing.T) {
	et := NewEmailTemplate()

	_, _, err := et.Render(TemplateTest, nil)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
}

func TestEmailTemplateMissingVariablesRenderAsNA(t *testing.T) {
	configDir := t.TempDir()
	config.SetConfigDirOverride(configDir)
	t.Cleanup(func() { config.SetConfigDirOverride("") })

	for _, templateType := range AllTemplateTypes {
		t.Run(string(templateType), func(t *testing.T) {
			subject, body, err := NewEmailTemplate().RenderLocalized(templateType, "en", nil)
			if err != nil {
				t.Fatalf("RenderLocalized() error = %v", err)
			}
			if strings.Contains(subject, "{") || strings.Contains(body, "{") {
				t.Errorf("rendered template contains an unresolved placeholder: subject=%q body=%q", subject, body)
			}
			if !strings.Contains(subject+body, "n/a") {
				t.Errorf("rendered template has no n/a value for missing variables: subject=%q body=%q", subject, body)
			}
		})
	}
}

// Tests for PreviewTemplate

func TestEmailTemplatePreviewTemplate(t *testing.T) {
	et := NewEmailTemplate()

	templates := []TemplateType{
		TemplateSecurityAlert,
		TemplateSecurityReportAck,
		TemplateSchedulerError,
		TemplateBackupCompleted,
		TemplateUpdateAvailable,
		TemplateBackupFailed,
		TemplateSSLExpiring,
		TemplateSSLRenewed,
		TemplateSchedulerError,
		TemplateTest,
	}

	for _, tmplType := range templates {
		t.Run(string(tmplType), func(t *testing.T) {
			subject, body, err := et.PreviewTemplate(tmplType, "TestApp", "https://example.com")
			if err != nil {
				t.Fatalf("PreviewTemplate(%s) error = %v", tmplType, err)
			}
			if subject == "" {
				t.Errorf("PreviewTemplate(%s) returned empty subject", tmplType)
			}
			if body == "" {
				t.Errorf("PreviewTemplate(%s) returned empty body", tmplType)
			}
		})
	}
}

func TestSecurityReportAckTemplateContractAndLocalization(t *testing.T) {
	et := NewEmailTemplate()
	vars := map[string]string{
		"app_name":    "Search Test",
		"tracking_id": "sec_0123456789abcdef",
		"status_url":  "https://search.example.test/server/security/report/sec_0123456789abcdef?token=one-shot-token",
	}
	subject, body, err := et.RenderLocalized(TemplateSecurityReportAck, "en", vars)
	if err != nil {
		t.Fatalf("RenderLocalized(ack, en): %v", err)
	}
	wantSubject := strings.ReplaceAll(i18n.T("en", "email.security_report.ack_subject"), "{app_name}", vars["app_name"])
	if subject != wantSubject {
		t.Errorf("subject = %q, want %q", subject, wantSubject)
	}
	for _, want := range []string{vars["tracking_id"], vars["status_url"]} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
	for _, forbidden := range []string{"submitted report body", "researcher@example.test", "raw-report-secret"} {
		if strings.Contains(subject+body, forbidden) {
			t.Errorf("ACK contains forbidden report data %q", forbidden)
		}
	}

	deSubject, deBody, err := et.RenderLocalized(TemplateSecurityReportAck, "de", vars)
	if err != nil {
		t.Fatalf("RenderLocalized(ack, de): %v", err)
	}
	if deSubject == subject || deBody == body {
		t.Error("German ACK did not use request-language translations")
	}
	if !strings.Contains(deBody, i18n.T("de", "email.security_report.ack_heading")) {
		t.Errorf("German ACK body lacks translated heading: %q", deBody)
	}
}

func TestSecurityReportAckTemplateCanBeCustomized(t *testing.T) {
	configDir := t.TempDir()
	config.SetConfigDirOverride(configDir)
	t.Cleanup(func() { config.SetConfigDirOverride("") })
	templateDir := filepath.Join(configDir, "template", "email")
	if err := os.MkdirAll(templateDir, 0o700); err != nil {
		t.Fatalf("create template directory: %v", err)
	}
	custom := "Subject: Receipt {tracking_id}\n---\n{tracking_id}\n{status_url}\n"
	if err := os.WriteFile(filepath.Join(templateDir, "security_report_ack.txt"), []byte(custom), 0o600); err != nil {
		t.Fatalf("write custom template: %v", err)
	}
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateSecurityReportAck, "en", map[string]string{
		"app_name":    "Scourli",
		"tracking_id": "sec_custom",
		"status_url":  "https://search.example.test/status?token=one-shot",
	})
	if err != nil {
		t.Fatalf("render custom ACK: %v", err)
	}
	if subject != "Receipt sec_custom" || !strings.Contains(body, "https://search.example.test/status?token=one-shot") {
		t.Errorf("custom ACK template not applied: subject=%q body=%q", subject, body)
	}
}

func TestDefaultEmailTemplatesAreLocalizedAcrossSupportedLocales(t *testing.T) {
	et := NewEmailTemplate()
	english := make(map[TemplateType][2]string, len(AllTemplateTypes))
	for _, templateType := range AllTemplateTypes {
		subject, body, err := et.PreviewTemplateLocalized(templateType, "en", "TestApp", "https://example.com")
		if err != nil {
			t.Fatalf("English preview for %s: %v", templateType, err)
		}
		english[templateType] = [2]string{subject, body}
	}
	for _, lang := range i18n.DefaultSupportedLanguages() {
		for _, templateType := range AllTemplateTypes {
			subject, body, err := et.PreviewTemplateLocalized(templateType, lang, "TestApp", "https://example.com")
			if err != nil {
				t.Errorf("PreviewTemplateLocalized(%s, %s): %v", templateType, lang, err)
				continue
			}
			if strings.Contains(subject, "{") || strings.Contains(body, "{") {
				t.Errorf("%s template in %s has unresolved placeholders", templateType, lang)
			}
			if lang != "en" && subject == english[templateType][0] && body == english[templateType][1] {
				t.Errorf("%s template in %s is still English", templateType, lang)
			}
		}
	}
}

func TestEmailTemplatePreviewTemplateInvalid(t *testing.T) {
	et := NewEmailTemplate()

	_, _, err := et.PreviewTemplate(TemplateType("nonexistent"), "TestApp", "https://example.com")
	if err == nil {
		t.Error("PreviewTemplate() should error for invalid template type")
	}
}

// Tests for GetAllTemplateTypes

func TestGetAllTemplateTypes(t *testing.T) {
	types := GetAllTemplateTypes()

	if len(types) == 0 {
		t.Fatal("GetAllTemplateTypes() returned empty slice")
	}

	found := make(map[TemplateType]bool)
	for _, info := range types {
		found[info.Type] = true
	}

	expectedTypes := []TemplateType{
		TemplateSecurityAlert,
		TemplateSchedulerError,
		TemplateBackupCompleted,
		TemplateUpdateFailed,
		TemplateUpdateStaged,
		TemplateMaintenanceEntered,
		TemplateSelfHealingExhausted,
		TemplateMaintenanceRecovered,
	}

	for _, tt := range expectedTypes {
		if !found[tt] {
			t.Errorf("GetAllTemplateTypes() should include %s", tt)
		}
	}
}

func TestGetAllTemplateTypesInfo(t *testing.T) {
	types := GetAllTemplateTypes()

	for _, info := range types {
		if info.Type == "" {
			t.Error("TemplateInfo.Type should not be empty")
		}
		if info.Name == "" {
			t.Errorf("TemplateInfo.Name should not be empty for %s", info.Type)
		}
		if info.Description == "" {
			t.Errorf("TemplateInfo.Description should not be empty for %s", info.Type)
		}
	}
}

// Tests for IsAccountEmail

func TestIsAccountEmail(t *testing.T) {
	allTemplates := []TemplateType{
		TemplateSchedulerError,
		TemplateSecurityAlert,
		TemplateBackupCompleted,
		TemplateUpdateAvailable,
		TemplateBackupFailed,
		TemplateSSLExpiring,
		TemplateSSLRenewed,
		TemplateSchedulerError,
		TemplateTest,
		TemplateUpdateFailed,
	}

	for _, tt := range allTemplates {
		if IsAccountEmail(tt) {
			t.Errorf("IsAccountEmail(%s) should return false — no user accounts in this project", tt)
		}
	}
}

// Tests for TemplateType constants

func TestTemplateTypeConstants(t *testing.T) {
	if TemplateSecurityAlert != "security_alert" {
		t.Errorf("TemplateSecurityAlert = %q, want %q", TemplateSecurityAlert, "security_alert")
	}
	if TemplateSchedulerError != "scheduler_error" {
		t.Errorf("TemplateSchedulerError = %q, want %q", TemplateSchedulerError, "scheduler_error")
	}
	if TemplateBackupCompleted != "backup_complete" {
		t.Errorf("TemplateBackupCompleted = %q, want %q", TemplateBackupCompleted, "backup_complete")
	}
}

// Tests for TemplateData struct

func TestNewTemplateData(t *testing.T) {
	data := NewTemplateData("MySite", "https://mysite.com", "help@mysite.com")

	if data == nil {
		t.Fatal("NewTemplateData() returned nil")
	}
	if data.SiteName != "MySite" {
		t.Errorf("SiteName = %q, want %q", data.SiteName, "MySite")
	}
	if data.SiteURL != "https://mysite.com" {
		t.Errorf("SiteURL = %q, want %q", data.SiteURL, "https://mysite.com")
	}
	if data.SupportEmail != "help@mysite.com" {
		t.Errorf("SupportEmail = %q, want %q", data.SupportEmail, "help@mysite.com")
	}
	if data.Year == 0 {
		t.Error("Year should not be 0")
	}
}

func TestTemplateDataStruct(t *testing.T) {
	data := &TemplateData{
		SiteName:     "Test Site",
		SiteURL:      "https://test.com",
		Year:         2024,
		SupportEmail: "support@test.com",
	}

	if data.SiteName != "Test Site" {
		t.Errorf("SiteName = %q", data.SiteName)
	}
	if data.Year != 2024 {
		t.Errorf("Year = %d", data.Year)
	}
}

func TestTemplateDataVarsMap(t *testing.T) {
	data := NewTemplateData("MySite", "https://mysite.com", "help@mysite.com")
	vars := data.VarsMap()

	if vars["app_name"] != "MySite" {
		t.Errorf("app_name = %q", vars["app_name"])
	}
	if vars["app_url"] != "https://mysite.com" {
		t.Errorf("app_url = %q", vars["app_url"])
	}
	if vars["fqdn"] != "mysite.com" {
		t.Errorf("fqdn = %q, want hostname without scheme", vars["fqdn"])
	}
	if vars["notification_reply_to"] != "help@mysite.com" {
		t.Errorf("notification_reply_to = %q, want support email", vars["notification_reply_to"])
	}
	if vars["year"] == "" {
		t.Error("year should not be empty")
	}
	if vars["timestamp"] == "" {
		t.Error("timestamp should not be empty")
	}
}

// Tests for helper functions

func TestSplitLines(t *testing.T) {
	tests := []struct {
		input string
		want  int
	}{
		{"line1\nline2\nline3", 3},
		{"single line", 1},
		{"line1\n\nline3", 3},
	}

	for _, tt := range tests {
		result := splitLines(tt.input)
		if len(result) != tt.want {
			t.Errorf("splitLines(%q) returned %d lines, want %d", tt.input, len(result), tt.want)
		}
	}
}

func TestSplitLinesEmpty(t *testing.T) {
	result := splitLines("")
	if len(result) != 0 {
		t.Errorf("splitLines(\"\") returned %d lines, want 0", len(result))
	}
}

func TestSplitLinesTrailingNewline(t *testing.T) {
	result := splitLines("line1\nline2\n")
	if len(result) != 2 {
		t.Errorf("splitLines(\"line1\\nline2\\n\") returned %d lines, want 2", len(result))
	}
}

func TestSplitLinesOnlyNewlines(t *testing.T) {
	result := splitLines("\n\n\n")
	if len(result) != 3 {
		t.Errorf("splitLines(\"\\n\\n\\n\") returned %d lines, want 3", len(result))
	}
	for i, line := range result {
		if line != "" {
			t.Errorf("Line %d should be empty, got %q", i, line)
		}
	}
}

func TestSplitLinesSingleChar(t *testing.T) {
	result := splitLines("a")
	if len(result) != 1 {
		t.Errorf("splitLines(\"a\") returned %d lines, want 1", len(result))
	}
	if result[0] != "a" {
		t.Errorf("splitLines(\"a\")[0] = %q, want \"a\"", result[0])
	}
}

func TestJoinLines(t *testing.T) {
	tests := []struct {
		input []string
		want  string
	}{
		{[]string{"line1", "line2", "line3"}, "line1\nline2\nline3"},
		{[]string{"single"}, "single"},
		{[]string{}, ""},
		{[]string{"", ""}, "\n"},
	}

	for _, tt := range tests {
		result := joinLines(tt.input)
		if result != tt.want {
			t.Errorf("joinLines(%v) = %q, want %q", tt.input, result, tt.want)
		}
	}
}

func TestJoinLinesSingleLine(t *testing.T) {
	result := joinLines([]string{"single"})
	if result != "single" {
		t.Errorf("joinLines([\"single\"]) = %q, want \"single\"", result)
	}
}

func TestJoinLinesNilSlice(t *testing.T) {
	result := joinLines(nil)
	if result != "" {
		t.Errorf("joinLines(nil) = %q, want \"\"", result)
	}
}

// Tests for ReplaceVars

func TestReplaceVars(t *testing.T) {
	text := "Hello {name}, welcome to {app_name}!"
	vars := map[string]string{
		"name":     "World",
		"app_name": "TestApp",
	}
	result := ReplaceVars(text, vars)
	if result != "Hello World, welcome to TestApp!" {
		t.Errorf("ReplaceVars = %q", result)
	}
}

func TestReplaceVarsNilMap(t *testing.T) {
	text := "Hello {name}"
	result := ReplaceVars(text, nil)
	if result != "Hello {name}" {
		t.Errorf("ReplaceVars with nil map should leave placeholders, got %q", result)
	}
}

func TestReplaceVarsEmptyMap(t *testing.T) {
	text := "Hello {name}"
	result := ReplaceVars(text, map[string]string{})
	if result != "Hello {name}" {
		t.Errorf("ReplaceVars with empty map should leave placeholders, got %q", result)
	}
}

func TestReplaceVarsNoPlaceholders(t *testing.T) {
	text := "Plain text without placeholders"
	vars := map[string]string{"key": "value"}
	result := ReplaceVars(text, vars)
	if result != text {
		t.Errorf("ReplaceVars without placeholders should return original, got %q", result)
	}
}

// Tests for embedded default templates (loadDefaultTemplate)

func TestDefaultTemplatesExist(t *testing.T) {
	templates := GetAllTemplateTypes()

	for _, info := range templates {
		if _, ok := loadDefaultTemplate(info.Type); !ok {
			t.Errorf("embedded default template missing for %s", info.Type)
		}
	}
}

func TestDefaultTemplatesNotEmpty(t *testing.T) {
	for _, info := range GetAllTemplateTypes() {
		tmpl, ok := loadDefaultTemplate(info.Type)
		if !ok || tmpl == "" {
			t.Errorf("default template for %s should not be empty", info.Type)
		}
	}
}

func TestDefaultTemplatesContainSubjectLine(t *testing.T) {
	for _, info := range GetAllTemplateTypes() {
		tmpl, ok := loadDefaultTemplate(info.Type)
		if !ok {
			t.Errorf("default template missing for %s", info.Type)
			continue
		}
		lines := strings.Split(tmpl, "\n")
		if len(lines) < 3 {
			t.Errorf("default template %s should have at least 3 lines (subject, ---, body)", info.Type)
		}
		firstLine := strings.TrimSpace(lines[0])
		if !strings.HasPrefix(firstLine, "Subject:") {
			t.Errorf("default template %s first line should start with 'Subject:', got %q", info.Type, firstLine)
		}
	}
}

func TestDefaultTemplatesContainSeparator(t *testing.T) {
	for _, info := range GetAllTemplateTypes() {
		tmpl, ok := loadDefaultTemplate(info.Type)
		if !ok {
			t.Errorf("default template missing for %s", info.Type)
			continue
		}
		if !strings.Contains(tmpl, "\n---\n") {
			t.Errorf("default template %s should contain '---' separator", info.Type)
		}
	}
}

func TestDefaultTemplatesCoverAllTemplateTypes(t *testing.T) {
	for _, info := range GetAllTemplateTypes() {
		if _, ok := loadDefaultTemplate(info.Type); !ok {
			t.Errorf("no embedded default template for declared type %s", info.Type)
		}
	}
}

// Tests for TemplateInfo struct

func TestTemplateInfoStruct(t *testing.T) {
	info := TemplateInfo{
		Type:           TemplateTest,
		Name:           "Test",
		Description:    "Test email",
		IsAccountEmail: false,
	}

	if info.Type != TemplateTest {
		t.Errorf("Type = %q", info.Type)
	}
	if info.Name != "Test" {
		t.Errorf("Name = %q", info.Name)
	}
	if info.IsAccountEmail {
		t.Error("IsAccountEmail should be false")
	}
}

// Additional render tests

func TestEmailTemplateRenderBackupFailed(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":  "TestApp",
		"fqdn":      "https://example.com",
		"timestamp": "2026-06-13 02:00:00 UTC",
		"filename":  "daily-backup",
		"error":     "Disk full",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, body, err := et.Render(TemplateBackupFailed, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

func TestEmailTemplateRenderSSLExpiring(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":           "TestApp",
		"fqdn":               "https://example.com",
		"timestamp":          "2026-06-13 12:00:00 UTC",
		"certificate_domain": "example.com",
		"expires_in":         "7 days",
		"expiry_date":        "2026-06-20",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, body, err := et.Render(TemplateSSLExpiring, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

func TestEmailTemplateRenderSSLRenewed(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":           "TestApp",
		"fqdn":               "https://example.com",
		"timestamp":          "2026-06-13 12:00:00 UTC",
		"certificate_domain": "example.com",
		"valid_until":        "2027-06-13",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, body, err := et.Render(TemplateSSLRenewed, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

func TestEmailTemplateRenderSchedulerError(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":  "TestApp",
		"fqdn":      "https://example.com",
		"timestamp": "2026-06-13 12:00:00 UTC",
		"task_name": "daily-cleanup",
		"error":     "Task timed out",
		"next_run":  "2026-06-14 00:00:00 UTC",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, body, err := et.Render(TemplateSchedulerError, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

func TestEmailTemplateRenderTest(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":  "TestApp",
		"fqdn":      "https://example.com",
		"timestamp": "2026-06-13 12:00:00 UTC",
		"sent_at":   "2026-06-13 12:00:00 UTC",
		"app_url":   "https://example.com",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, body, err := et.Render(TemplateTest, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

// Tests for PreviewTemplate with each operator notification template

func TestEmailTemplatePreviewTemplateBackupFailed(t *testing.T) {
	et := NewEmailTemplate()

	subject, body, err := et.PreviewTemplate(TemplateBackupFailed, "TestApp", "https://example.com")
	if err != nil {
		t.Fatalf("PreviewTemplate(BackupFailed) error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

func TestEmailTemplatePreviewTemplateSSLExpiring(t *testing.T) {
	et := NewEmailTemplate()

	subject, body, err := et.PreviewTemplate(TemplateSSLExpiring, "TestApp", "https://example.com")
	if err != nil {
		t.Fatalf("PreviewTemplate(SSLExpiring) error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

func TestEmailTemplatePreviewTemplateSSLRenewed(t *testing.T) {
	et := NewEmailTemplate()

	subject, body, err := et.PreviewTemplate(TemplateSSLRenewed, "TestApp", "https://example.com")
	if err != nil {
		t.Fatalf("PreviewTemplate(SSLRenewed) error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

func TestEmailTemplatePreviewTemplateSchedulerError(t *testing.T) {
	et := NewEmailTemplate()

	subject, body, err := et.PreviewTemplate(TemplateSchedulerError, "TestApp", "https://example.com")
	if err != nil {
		t.Fatalf("PreviewTemplate(SchedulerError) error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

func TestEmailTemplatePreviewTemplateTest(t *testing.T) {
	et := NewEmailTemplate()

	subject, body, err := et.PreviewTemplate(TemplateTest, "TestApp", "https://example.com")
	if err != nil {
		t.Fatalf("PreviewTemplate(Test) error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	_ = body
}

// Tests for additional template type constants

func TestTemplateTypeConstantsPart18(t *testing.T) {
	if TemplateBackupFailed != "backup_failed" {
		t.Errorf("TemplateBackupFailed = %q, want %q", TemplateBackupFailed, "backup_failed")
	}
	if TemplateSSLExpiring != "ssl_expiring" {
		t.Errorf("TemplateSSLExpiring = %q, want %q", TemplateSSLExpiring, "ssl_expiring")
	}
	if TemplateSSLRenewed != "ssl_renewed" {
		t.Errorf("TemplateSSLRenewed = %q, want %q", TemplateSSLRenewed, "ssl_renewed")
	}
	if TemplateSchedulerError != "scheduler_error" {
		t.Errorf("TemplateSchedulerError = %q, want %q", TemplateSchedulerError, "scheduler_error")
	}
	if TemplateTest != "test" {
		t.Errorf("TemplateTest = %q, want %q", TemplateTest, "test")
	}
	if TemplateSchedulerError != "scheduler_error" {
		t.Errorf("TemplateSchedulerError = %q, want %q", TemplateSchedulerError, "scheduler_error")
	}
	if TemplateBackupCompleted != "backup_complete" {
		t.Errorf("TemplateBackupCompleted = %q, want %q", TemplateBackupCompleted, "backup_complete")
	}
	if TemplateUpdateAvailable != "update_available" {
		t.Errorf("TemplateUpdateAvailable = %q, want %q", TemplateUpdateAvailable, "update_available")
	}
}

// The scheduler_error template takes task variables — there is no
// "admin_alert" template; PART 17 lists the supported templates, and this is the one
// that reports a failed scheduled task.
func TestEmailTemplateRenderSchedulerErrorCritical(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":  "TestApp",
		"fqdn":      "https://example.com",
		"timestamp": "2026-06-13 12:00:00 UTC",
		"task_name": "backup",
		"error":     "Server is not responding",
		"next_run":  "2026-06-14 12:00:00 UTC",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, body, err := et.Render(TemplateSchedulerError, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if !strings.Contains(subject, "TestApp") {
		t.Errorf("Subject = %q, want it to contain the app name", subject)
	}
	for _, want := range []string{"backup", "Server is not responding", "2026-06-14 12:00:00 UTC"} {
		if !strings.Contains(body, want) {
			t.Errorf("Body does not contain %q:\n%s", want, body)
		}
	}
}

// Tests for SecurityAlert with critical severity

func TestEmailTemplateRenderSecurityAlertCritical(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name":        "TestApp",
		"fqdn":            "https://example.com",
		"timestamp":       "2026-06-13 12:00:00 UTC",
		"event":           "Account Breach",
		"ip":              "10.0.0.1",
		"details":         "Account credentials exposed",
		"action_required": "Immediate action required",
	}
	vars = completeEmailTemplateFixtureVars(vars)

	subject, body, err := et.Render(TemplateSecurityAlert, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if subject == "" {
		t.Error("Subject should not be empty")
	}
	if body == "" {
		t.Error("Body should not be empty")
	}
}

// Tests for Render with partial vars (empty/missing values)

func TestEmailTemplateRenderPartialVars(t *testing.T) {
	et := NewEmailTemplate()

	vars := map[string]string{
		"app_name": "TestApp",
	}

	_, body, err := et.Render(TemplateSecurityAlert, vars)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if strings.Contains(body, "{") || !strings.Contains(body, "n/a") {
		t.Fatalf("Render() did not replace missing variables: %q", body)
	}
}

// Tests for Render with empty vars map

func TestEmailTemplateRenderEmptyVars(t *testing.T) {
	et := NewEmailTemplate()

	_, body, err := et.Render(TemplateTest, map[string]string{})
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if strings.Contains(body, "{") || !strings.Contains(body, "n/a") {
		t.Fatalf("Render() did not replace missing variables: %q", body)
	}
}

// Tests for TemplateInfo JSON tags

func TestTemplateInfoJSONTags(t *testing.T) {
	info := TemplateInfo{
		Type:           TemplateSchedulerError,
		Name:           "Admin Alert",
		Description:    "Administrative alert email",
		IsAccountEmail: false,
	}

	if info.Type != TemplateSchedulerError {
		t.Errorf("Type = %q", info.Type)
	}
	if info.Name != "Admin Alert" {
		t.Errorf("Name = %q", info.Name)
	}
	if info.Description != "Administrative alert email" {
		t.Errorf("Description = %q", info.Description)
	}
	if info.IsAccountEmail {
		t.Error("IsAccountEmail should be false")
	}
}

// Tests for GetAllTemplateTypes ensuring all operator templates are included

func TestGetAllTemplateTypesIncludesOperatorTemplates(t *testing.T) {
	types := GetAllTemplateTypes()

	operatorTypes := []TemplateType{
		TemplateBackupFailed,
		TemplateSSLExpiring,
		TemplateSSLRenewed,
		TemplateSchedulerError,
		TemplateUpdateStaged,
		TemplateMaintenanceEntered,
		TemplateSelfHealingExhausted,
		TemplateMaintenanceRecovered,
		TemplateTest,
	}

	found := make(map[TemplateType]bool)
	for _, info := range types {
		found[info.Type] = true
	}

	for _, tt := range operatorTypes {
		if !found[tt] {
			t.Errorf("GetAllTemplateTypes() should include %s", tt)
		}
	}
}

// Tests for IsAccountEmail covering all templates

func TestIsAccountEmailAllTemplates(t *testing.T) {
	allTemplates := []TemplateType{
		TemplateSchedulerError,
		TemplateSecurityAlert,
		TemplateBackupCompleted,
		TemplateUpdateAvailable,
		TemplateBackupFailed,
		TemplateSSLExpiring,
		TemplateSSLRenewed,
		TemplateSchedulerError,
		TemplateTest,
	}

	for _, tt := range allTemplates {
		if IsAccountEmail(tt) {
			t.Errorf("IsAccountEmail(%s) should return false — no user accounts exist", tt)
		}
	}

	if IsAccountEmail(TemplateType("unknown_template")) {
		t.Error("IsAccountEmail should return false for unknown template type")
	}
}

// Tests for Message with empty recipients after filtering

func TestMessageWithEmptyToList(t *testing.T) {
	msg := NewMessage([]string{}, "Test", "Body")
	if len(msg.To) != 0 {
		t.Errorf("To should be empty, got %d", len(msg.To))
	}
}

// Tests for Message multiple To recipients

func TestMessageMultipleRecipients(t *testing.T) {
	to := []string{"user1@example.com", "user2@example.com", "user3@example.com"}
	msg := NewMessage(to, "Test", "Body")

	if len(msg.To) != 3 {
		t.Errorf("To length = %d, want 3", len(msg.To))
	}
	for i, recipient := range to {
		if msg.To[i] != recipient {
			t.Errorf("To[%d] = %q, want %q", i, msg.To[i], recipient)
		}
	}
}

// Tests for Send building message with all components

func TestMailerSendWithHTMLAndHeaders(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
			TLS:  "starttls",
		},
		From: FromConfig{
			Name:  "Test App",
			Email: "noreply@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test Subject", "Plain body")
	msg.SetHTML("<h1>Hello</h1>")
	msg.CC = []string{"cc1@example.com", "cc2@example.com"}
	msg.BCC = []string{"bcc@example.com"}
	msg.Headers["X-Mailer"] = "Test Mailer"
	msg.Headers["Reply-To"] = "reply@example.com"

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

// Tests for Send with UTF-8 subject

func TestMailerSendWithUTF8Subject(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
			TLS:  "auto",
		},
		From: FromConfig{
			Email: "sender@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Hello 世界", "Body")

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

func TestBuildRawMessageFoldsHeadersAt78Octets(t *testing.T) {
	mailer := newTestMailer("127.0.0.1", 25, "none", "", "")
	subject := strings.TrimSpace(strings.Repeat("Long subject word ", 8))
	message := NewMessage([]string{"user@example.com"}, subject, "Body")
	raw, err := mailer.buildRawMessage(message, "user@example.com")
	if err != nil {
		t.Fatalf("buildRawMessage() error = %v", err)
	}
	parts := strings.SplitN(string(raw), "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatalf("raw message has no header/body separator: %q", raw)
	}
	lines := strings.Split(parts[0], "\r\n")
	var unfoldedSubject string
	subjectStarted := false
	for _, line := range lines {
		if len(line) > 998 {
			t.Errorf("header line is %d octets, exceeds 998: %q", len(line), line)
		}
		if len(line) > 78 {
			t.Errorf("breakable header line is %d octets, exceeds preferred 78: %q", len(line), line)
		}
		if strings.HasPrefix(line, "Subject: ") {
			unfoldedSubject = strings.TrimPrefix(line, "Subject: ")
			subjectStarted = true
		} else if subjectStarted {
			if strings.HasPrefix(line, " ") {
				unfoldedSubject += line
			} else {
				subjectStarted = false
			}
		}
	}
	if unfoldedSubject != subject {
		t.Fatalf("unfolded subject = %q, want %q", unfoldedSubject, subject)
	}
}

func TestBuildRawMessageRejectsUnfoldableHeaderOver998Octets(t *testing.T) {
	mailer := newTestMailer("127.0.0.1", 25, "none", "", "")
	message := NewMessage([]string{"user@example.com"}, strings.Repeat("x", 1000), "Body")
	_, err := mailer.buildRawMessage(message, "user@example.com")
	if err == nil || !strings.Contains(err.Error(), "exceeds 998 octets") {
		t.Fatalf("buildRawMessage() error = %v, want the 998-octet limit error", err)
	}
}

func TestBuildRawMessageRejectsHeaderLineInjection(t *testing.T) {
	mailer := newTestMailer("127.0.0.1", 25, "none", "", "")
	message := NewMessage([]string{"user@example.com"}, "Subject", "Body")
	message.Headers["X-Injected"] = "safe\r\nInjected: yes"
	if _, err := mailer.buildRawMessage(message, "user@example.com"); err == nil {
		t.Fatal("buildRawMessage() accepted CR/LF in a custom header")
	}
}

// Tests for encodeHeader boundary

func TestEncodeHeaderBoundary(t *testing.T) {
	cfg := DefaultEmailConfig()
	ml := NewMailer(cfg)

	result127 := ml.encodeHeader("test\x7fvalue")
	_ = result127

	result128 := ml.encodeHeader("test\x80value")
	if !strings.HasPrefix(result128, "=?UTF-8?B?") {
		t.Errorf("encodeHeader with char 128 should be encoded, got %q", result128)
	}
}

// Tests for getDefaultGateway returning value

func TestGetDefaultGatewayReturn(t *testing.T) {
	result := getDefaultGateway()
	if result != "" {
		parts := strings.Split(result, ".")
		if len(parts) != 4 {
			t.Logf("Gateway result: %s", result)
		}
	}
}

// Tests for DetectAndConfigure

func TestDetectAndConfigureFull(t *testing.T) {
	cfg := DetectAndConfigure("", "")

	if cfg == nil {
		t.Fatal("DetectAndConfigure() returned nil")
	}

	if cfg.SMTP.TLS == "" {
		t.Error("TLS should have a value")
	}
}

// Tests for TestConnection with different TLS modes

func TestMailerTestConnectionTLSMode(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 465,
			TLS:  "tls",
		},
	}
	ml := NewMailer(cfg)

	err := ml.TestConnection()
	if err == nil {
		t.Error("TestConnection() should error with invalid host")
	}
}

func TestMailerTestConnectionSTARTTLSMode(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
			TLS:  "starttls",
		},
	}
	ml := NewMailer(cfg)

	err := ml.TestConnection()
	if err == nil {
		t.Error("TestConnection() should error with invalid host")
	}
}

func TestMailerTestConnectionNoneMode(t *testing.T) {
	orig := netDialTimeout
	defer func() { netDialTimeout = orig }()
	netDialTimeout = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		return nil, fmt.Errorf("connection refused")
	}

	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "192.0.2.1",
			Port: 59999,
			TLS:  "none",
		},
	}
	ml := NewMailer(cfg)

	err := ml.TestConnection()
	if err == nil {
		t.Error("TestConnection() should error with invalid host")
	}
}

// Tests for Send with CC recipients

func TestMailerSendWithCC(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
			TLS:  "auto",
		},
		From: FromConfig{
			Name:  "Test Sender",
			Email: "sender@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Body")
	msg.CC = []string{"cc@example.com"}

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

// Tests for Send with BCC recipients

func TestMailerSendWithBCC(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
			TLS:  "auto",
		},
		From: FromConfig{
			Email: "sender@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Body")
	msg.BCC = []string{"bcc@example.com"}

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

// Tests for Send with custom headers

func TestMailerSendWithCustomHeaders(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
			TLS:  "auto",
		},
		From: FromConfig{
			Email: "sender@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Body")
	msg.Headers["X-Custom"] = "value"
	msg.Headers["X-Priority"] = "1"

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

// Tests for Send with TLS mode

func TestMailerSendWithTLSMode(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 465,
			TLS:  "tls",
		},
		From: FromConfig{
			Email: "sender@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Body")

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

// Tests for Send with none TLS mode

func TestMailerSendWithNoneTLSMode(t *testing.T) {
	orig := netDialTimeout
	defer func() { netDialTimeout = orig }()
	netDialTimeout = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		return nil, fmt.Errorf("connection refused")
	}

	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "192.0.2.1",
			Port: 59999,
			TLS:  "none",
		},
		From: FromConfig{
			Email: "sender@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Body")

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

// Tests for formatAddress with UTF-8 name

func TestFormatAddressUTF8Name(t *testing.T) {
	cfg := DefaultEmailConfig()
	ml := NewMailer(cfg)

	result := ml.formatAddress("Café Owner", "test@example.com")
	if !strings.Contains(result, "=?UTF-8?B?") {
		t.Errorf("formatAddress with UTF-8 name = %q, should have UTF-8 encoding", result)
	}
	if !strings.Contains(result, "test@example.com") {
		t.Errorf("formatAddress should contain email address, got %q", result)
	}
}

// Tests for formatAddress with special characters in name

func TestFormatAddressSpecialChars(t *testing.T) {
	cfg := DefaultEmailConfig()
	ml := NewMailer(cfg)

	tests := []struct {
		name  string
		email string
	}{
		{"O'Connor", "oconnor@example.com"},
		{"Test \"Quoted\"", "quoted@example.com"},
		{"Test, With Comma", "comma@example.com"},
	}

	for _, tt := range tests {
		result := ml.formatAddress(tt.name, tt.email)
		if !strings.Contains(result, tt.email) {
			t.Errorf("formatAddress(%q, %q) = %q, should contain email", tt.name, tt.email, result)
		}
	}
}

// Tests for getDefaultGateway with different network configurations

func TestGetDefaultGatewayDifferentConfigs(t *testing.T) {
	result1 := getDefaultGateway()
	result2 := getDefaultGateway()

	if result1 != result2 {
		t.Errorf("getDefaultGateway() should return consistent results: %q vs %q", result1, result2)
	}
}

// Tests for tryDetectSMTP with different scenarios

func TestTryDetectSMTPDifferentPorts(t *testing.T) {
	ports := []int{59990, 59991, 59992}

	for _, port := range ports {
		result := tryDetectSMTP("127.0.0.1", port, false)
		if result != nil {
			t.Errorf("tryDetectSMTP for port %d should return nil", port)
		}
	}
}

// Tests for Send with uppercase TLS mode

func TestMailerSendWithUppercaseTLSMode(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
			TLS:  "AUTO",
		},
		From: FromConfig{
			Email: "sender@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Body")

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

func TestMailerSendWithUppercaseTLS(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 465,
			TLS:  "TLS",
		},
		From: FromConfig{
			Email: "sender@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Body")

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

func TestMailerSendWithUppercaseSTARTTLS(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
			TLS:  "STARTTLS",
		},
		From: FromConfig{
			Email: "sender@example.com",
		},
	}
	ml := NewMailer(cfg)
	msg := NewMessage([]string{"user@example.com"}, "Test", "Body")

	err := ml.Send(msg)
	if err == nil {
		t.Error("Send() should error with invalid SMTP server")
	}
}

// Tests for SendToAdmins with disabled email

func TestMailerSendToAdminsDisabled(t *testing.T) {
	cfg := &EmailConfig{
		FQDN:        "example.test",
		Enabled:     false,
		AdminEmails: []string{"admin@example.com"},
	}
	ml := NewMailer(cfg)

	err := ml.SendToAdmins("Test Subject", "Test Body")
	if err == nil {
		t.Error("SendToAdmins() should error when SMTP availability has not been verified")
	}
	if !strings.Contains(err.Error(), "transport is not available") {
		t.Errorf("Error should report unavailable transport, got: %v", err)
	}
}

// Tests for SendAlert with enabled email but invalid server

func TestMailerSendAlertWithServer(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
		},
		From: FromConfig{
			Email: "alerts@example.com",
		},
		AdminEmails: []string{"admin@example.com"},
	}
	ml := NewMailer(cfg)
	ml.transportAvailable.Store(true)

	err := ml.SendToAdmins("Test Alert", "Test message content")
	if err == nil {
		t.Error("SendAlert() should error with invalid SMTP server")
	}
}

// Tests for SendSecurityAlert with enabled email but invalid server

func TestMailerSendSecurityAlertWithServer(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: "invalid.host.example.com",
			Port: 587,
		},
		From: FromConfig{
			Email: "security@example.com",
		},
		AdminEmails: []string{"admin@example.com"},
		Events:      config.EmailEventsConfig{SecurityAlert: true},
	}
	ml := NewMailer(cfg)
	ml.transportAvailable.Store(true)

	err := ml.SendSecurityAlert("Brute Force Attack", "192.168.1.100", "Multiple failed login attempts")
	if err == nil {
		t.Error("SendSecurityAlert() should error with invalid SMTP server")
	}
}

// Tests for TestConnection with credentials

func TestMailerTestConnectionWithCredentials(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host:     "invalid.host.example.com",
			Port:     587,
			Username: "testuser",
			Password: "testpass",
			TLS:      "auto",
		},
	}
	ml := NewMailer(cfg)

	err := ml.TestConnection()
	if err == nil {
		t.Error("TestConnection() should error with invalid host")
	}
}

// Tests for DetectedSMTP with all combinations

func TestDetectedSMTPAllCombinations(t *testing.T) {
	tests := []struct {
		name         string
		host         string
		port         int
		tls          bool
		starttls     bool
		authRequired bool
	}{
		{"standard", "localhost", 25, false, true, false},
		{"submission", "localhost", 587, false, true, true},
		{"smtps", "localhost", 465, true, false, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detected := &DetectedSMTP{
				Host:         tt.host,
				Port:         tt.port,
				TLS:          tt.tls,
				STARTTLS:     tt.starttls,
				AuthRequired: tt.authRequired,
			}

			if detected.Host != tt.host {
				t.Errorf("Host = %q", detected.Host)
			}
			if detected.Port != tt.port {
				t.Errorf("Port = %d", detected.Port)
			}
			if detected.TLS != tt.tls {
				t.Errorf("TLS = %v", detected.TLS)
			}
			if detected.STARTTLS != tt.starttls {
				t.Errorf("STARTTLS = %v", detected.STARTTLS)
			}
			if detected.AuthRequired != tt.authRequired {
				t.Errorf("AuthRequired = %v", detected.AuthRequired)
			}
		})
	}
}

// Tests for EmailConfig with all fields

func TestConfigAllFields(t *testing.T) {
	cfg := &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host:     "smtp.example.com",
			Port:     587,
			Username: "user",
			Password: "pass",
			TLS:      "starttls",
		},
		From: FromConfig{
			Name:  "My App",
			Email: "noreply@example.com",
		},
		AdminEmails: []string{"admin1@example.com", "admin2@example.com"},
	}

	if !cfg.Enabled {
		t.Error("Enabled should be true")
	}
	if cfg.SMTP.Host != "smtp.example.com" {
		t.Errorf("SMTP.Host = %q", cfg.SMTP.Host)
	}
	if cfg.SMTP.Username != "user" {
		t.Errorf("SMTP.Username = %q", cfg.SMTP.Username)
	}
	if cfg.SMTP.Password != "pass" {
		t.Errorf("SMTP.Password = %q", cfg.SMTP.Password)
	}
	if cfg.From.Name != "My App" {
		t.Errorf("From.Name = %q", cfg.From.Name)
	}
	if len(cfg.AdminEmails) != 2 {
		t.Errorf("AdminEmails length = %d", len(cfg.AdminEmails))
	}
}
