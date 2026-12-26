package email

// email_extra_test.go adds targeted coverage for sendMail, TestConnection,
// and tryDetectSMTP inner execution paths using a real fake SMTP TCP server.
//
// Coverage targets:
//   - sendMail: plain (none) mode — full path through Mail/Rcpt/Data/Write/Close/Quit
//   - sendMail: auto mode without STARTTLS advertised
//   - sendMail: with auth credentials (AUTH extension advertised)
//   - sendMail: multiple recipients (To + CC + BCC)
//   - sendMail: HTML body via Send()
//   - sendMail: custom headers via Send()
//   - sendMail: tlsDial error path (tls mode, dial returns error)
//   - sendMail: connection refused (unreachable server)
//   - sendMail: non-SMTP greeting (smtpNewClient fails)
//   - TestConnection: plain success, auth success, auto no-STARTTLS, TLS dial error, refused
//   - tryDetectSMTP: success with AUTH, success with STARTTLS, no server, TLS mode dial fails
//   - SendToAdmins / SendAlert / SendSecurityAlert happy paths via fake server
//   - getDefaultGateway: route lookup errors and unusable routes
//   - DetectAndConfigure: no-server path returns DefaultEmailConfig

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
)

// fakeServer implements a minimal SMTP server over a plain TCP connection.
// It speaks just enough ESMTP for smtp.NewClient to handshake, then handles
// MAIL/RCPT/DATA/AUTH/QUIT commands.
type fakeServer struct {
	supportsSTARTTLS bool
	supportsAUTH     bool
	lastUnknownCmd   string
	dataMu           sync.Mutex
	data             []string
}

func (fs *fakeServer) serve(conn net.Conn) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))

	send := func(s string) {
		conn.Write([]byte(s + "\r\n"))
	}

	rd := bufio.NewReader(conn)
	// readline reads one line, trims CRLF, returns (line, nil) on success.
	// Returns ("", err) on read error. Blank lines in email content come back as ("", nil).
	readline := func() (string, error) {
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := rd.ReadString('\n')
		if err != nil {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}

	send("220 fakesmtp.local ESMTP ready")

	line, err := readline()
	if err != nil {
		return
	}
	upper := strings.ToUpper(line)
	if !strings.HasPrefix(upper, "EHLO") && !strings.HasPrefix(upper, "HELO") {
		send("500 expected EHLO")
		return
	}

	// Build capability response. Last line must not have a dash.
	var caps []string
	caps = append(caps, "250-fakesmtp.local Hello")
	if fs.supportsSTARTTLS {
		caps = append(caps, "250-STARTTLS")
	}
	if fs.supportsAUTH {
		caps = append(caps, "250-AUTH PLAIN LOGIN")
	}
	caps = append(caps, "250 OK")
	for _, c := range caps {
		send(c)
	}

	for {
		line, err = readline()
		if err != nil {
			return
		}
		upper = strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "STARTTLS"):
			// We don't actually upgrade TLS; send 220 then close.
			send("220 Go ahead")
			return
		case strings.HasPrefix(upper, "AUTH"):
			// PLAIN auth sends credentials inline (AUTH PLAIN <base64>).
			// LOGIN auth requires a challenge/response cycle.
			if strings.Contains(upper, "PLAIN") && len(line) > len("AUTH PLAIN ") {
				send("235 OK auth accepted")
			} else {
				send("334 ")
				readline()
				send("235 OK auth accepted")
			}
		case strings.HasPrefix(upper, "MAIL FROM"):
			send("250 OK")
		case strings.HasPrefix(upper, "RCPT TO"):
			send("250 OK")
		case strings.HasPrefix(upper, "DATA"):
			send("354 Start input")
			var message []string
			for {
				l, rerr := readline()
				if rerr != nil {
					return
				}
				if l == "." {
					break
				}
				message = append(message, l)
			}
			fs.dataMu.Lock()
			fs.data = append(fs.data, strings.Join(message, "\n"))
			fs.dataMu.Unlock()
			send("250 OK queued")
		case strings.HasPrefix(upper, "QUIT"):
			send("221 Bye")
			return
		case strings.HasPrefix(upper, "RSET"):
			send("250 OK")
		default:
			fs.lastUnknownCmd = line
			send("502 not implemented")
		}
	}
}

func (fs *fakeServer) capturedMessages() []string {
	fs.dataMu.Lock()
	defer fs.dataMu.Unlock()
	return append([]string(nil), fs.data...)
}

// startFakeServer binds a random port and handles connections in goroutines.
// Returns (host, port, closeFunc).
func startFakeServer(fs *fakeServer) (host string, port int, stop func()) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(fmt.Sprintf("startFakeServer listen: %v", err))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go fs.serve(conn)
		}
	}()
	h, p := splitTestAddr(ln.Addr().String())
	return h, p, func() {
		ln.Close()
		<-done
	}
}

func splitTestAddr(addr string) (string, int) {
	h, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		panic(err)
	}
	var p int
	fmt.Sscanf(portStr, "%d", &p)
	return h, p
}

// newTestMailer is a helper that builds a Mailer pointing at the fake server.
func newTestMailer(host string, port int, tlsMode, user, pass string) *Mailer {
	mailer := NewMailer(&EmailConfig{
		Enabled: true,
		FQDN:    "search.example.net",
		SMTP: SMTPConfig{
			Host:     host,
			Port:     port,
			TLS:      tlsMode,
			Username: user,
			Password: pass,
		},
		From: FromConfig{Name: "Test", Email: "test@example.com"},
	})
	mailer.transportAvailable.Store(true)
	return mailer
}

// ---- sendMail via Send() happy paths ----

func TestSendMailSuccessPlain(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()

	m := newTestMailer(host, port, "none", "", "")
	msg := NewMessage([]string{"to@example.com"}, "Subject", "Body text")
	if err := m.Send(msg); err != nil {
		t.Fatalf("Send() plain error = %v", err)
	}
}

func TestSendMailSuccessAutoNoSTARTTLS(t *testing.T) {
	// Server does not advertise STARTTLS — auto mode should still succeed.
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()

	m := newTestMailer(host, port, "auto", "", "")
	msg := NewMessage([]string{"to@example.com"}, "Auto", "body")
	if err := m.Send(msg); err != nil {
		t.Fatalf("Send() auto (no STARTTLS) error = %v", err)
	}
}

func TestSendMailSuccessWithAuth(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{supportsAUTH: true})
	defer stop()

	m := newTestMailer(host, port, "none", "user", "pass")
	msg := NewMessage([]string{"to@example.com"}, "Auth test", "body")
	if err := m.Send(msg); err != nil {
		t.Fatalf("Send() with auth error = %v", err)
	}
}

func TestSendMailMultipleRecipients(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()

	m := newTestMailer(host, port, "none", "", "")
	msg := NewMessage([]string{"to@example.com"}, "Multi", "body")
	msg.CC = []string{"cc@example.com"}
	msg.BCC = []string{"bcc@example.com"}
	if err := m.Send(msg); err != nil {
		t.Fatalf("Send() multi-recipient error = %v", err)
	}
}

func TestSendMailHTMLBody(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()

	m := newTestMailer(host, port, "none", "", "")
	msg := NewMessage([]string{"to@example.com"}, "HTML", "plain text")
	msg.SetHTML("<h1>Hello</h1>")
	if err := m.Send(msg); err != nil {
		t.Fatalf("Send() HTML body error = %v", err)
	}
}

func TestSendMailCustomHeaders(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()

	m := newTestMailer(host, port, "none", "", "")
	msg := NewMessage([]string{"to@example.com"}, "Custom Headers", "body")
	msg.Headers["X-Custom"] = "value"
	msg.Headers["X-Priority"] = "1"
	if err := m.Send(msg); err != nil {
		t.Fatalf("Send() custom headers error = %v", err)
	}
}

// ---- sendMail error paths ----

func TestSendMailConnectionRefused(t *testing.T) {
	m := newTestMailer("127.0.0.1", 19999, "none", "", "")
	msg := NewMessage([]string{"to@example.com"}, "test", "body")
	err := m.Send(msg)
	if err == nil {
		t.Fatal("Send() should fail when server is unreachable")
	}
	if !strings.Contains(err.Error(), "failed to connect") {
		t.Errorf("error = %q, want 'failed to connect' substring", err)
	}
}

func TestSendMailTLSDialError(t *testing.T) {
	orig := tlsDial
	defer func() { tlsDial = orig }()

	tlsDial = func(network, addr string, config *tls.Config) (*tls.Conn, error) {
		return nil, fmt.Errorf("tls: handshake timeout")
	}

	m := newTestMailer("localhost", 465, "tls", "", "")
	msg := NewMessage([]string{"to@example.com"}, "test", "body")
	err := m.Send(msg)
	if err == nil {
		t.Fatal("Send() should return error when tlsDial fails")
	}
	if !strings.Contains(err.Error(), "failed to connect") {
		t.Errorf("error = %q, want 'failed to connect' substring", err)
	}
}

func TestSendMailNonSMTPGreeting(t *testing.T) {
	// Server sends garbage so smtp.NewClient fails.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		conn.Write([]byte("NOT-SMTP garbage\r\n"))
		conn.Close()
	}()

	host, port := splitTestAddr(ln.Addr().String())
	m := newTestMailer(host, port, "none", "", "")
	msg := NewMessage([]string{"to@example.com"}, "test", "body")
	if err := m.Send(msg); err == nil {
		t.Fatal("Send() should return error when server sends non-SMTP greeting")
	}
}

// ---- TestConnection paths ----

func TestConnectionSuccessPlain(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()

	m := &Mailer{config: &EmailConfig{
		Enabled: true,
		SMTP:    SMTPConfig{Host: host, Port: port, TLS: "none"},
	}}
	if err := m.TestConnection(); err != nil {
		t.Fatalf("TestConnection() plain error = %v", err)
	}
}

func TestConnectionSuccessWithAuth(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{supportsAUTH: true})
	defer stop()

	m := &Mailer{config: &EmailConfig{
		Enabled: true,
		SMTP:    SMTPConfig{Host: host, Port: port, TLS: "none", Username: "u", Password: "p"},
	}}
	if err := m.TestConnection(); err != nil {
		t.Fatalf("TestConnection() auth error = %v", err)
	}
}

func TestConnectionAutoNoSTARTTLS(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()

	m := &Mailer{config: &EmailConfig{
		Enabled: true,
		SMTP:    SMTPConfig{Host: host, Port: port, TLS: "auto"},
	}}
	if err := m.TestConnection(); err != nil {
		t.Fatalf("TestConnection() auto (no STARTTLS) error = %v", err)
	}
}

func TestConnectionTLSDialError(t *testing.T) {
	orig := tlsDial
	defer func() { tlsDial = orig }()

	tlsDial = func(network, addr string, config *tls.Config) (*tls.Conn, error) {
		return nil, fmt.Errorf("tls: certificate expired")
	}

	m := &Mailer{config: &EmailConfig{
		Enabled: true,
		SMTP:    SMTPConfig{Host: "localhost", Port: 465, TLS: "tls"},
	}}
	err := m.TestConnection()
	if err == nil {
		t.Fatal("TestConnection() should return error when tlsDial fails")
	}
	if !strings.Contains(err.Error(), "connection failed") {
		t.Errorf("error = %q, want 'connection failed' substring", err)
	}
}

func TestConnectionRefused(t *testing.T) {
	m := &Mailer{config: &EmailConfig{
		Enabled: true,
		SMTP:    SMTPConfig{Host: "127.0.0.1", Port: 19998, TLS: "none"},
	}}
	err := m.TestConnection()
	if err == nil {
		t.Fatal("TestConnection() should return error when server unreachable")
	}
	if !strings.Contains(err.Error(), "connection failed") {
		t.Errorf("error = %q, want 'connection failed' substring", err)
	}
}

// ---- tryDetectSMTP paths ----

func TestTryDetectSMTPSuccess(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{supportsAUTH: true})
	defer stop()

	result := tryDetectSMTP(host, port, false)
	if result == nil {
		t.Fatal("tryDetectSMTP() should return non-nil when server responds")
	}
	if result.Host != host {
		t.Errorf("Host = %q, want %q", result.Host, host)
	}
	if result.Port != port {
		t.Errorf("Port = %d, want %d", result.Port, port)
	}
	if !result.AuthRequired {
		t.Error("AuthRequired = false, want true (server advertises AUTH)")
	}
}

func TestTryDetectSMTPRejectsBrokenSTARTTLS(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{supportsSTARTTLS: true})
	defer stop()

	result := tryDetectSMTP(host, port, false)
	if result != nil {
		t.Fatalf("tryDetectSMTP() = %+v, want nil when advertised STARTTLS cannot be established", result)
	}
}

func TestTryDetectSMTPNoServer(t *testing.T) {
	result := tryDetectSMTP("127.0.0.1", 19997, false)
	if result != nil {
		t.Errorf("tryDetectSMTP() = %+v, want nil (no server listening)", result)
	}
}

func TestTryDetectSMTPTLSDialFails(t *testing.T) {
	orig := tlsDialWithDialer
	defer func() { tlsDialWithDialer = orig }()

	tlsDialWithDialer = func(d *net.Dialer, network, addr string, config *tls.Config) (*tls.Conn, error) {
		return nil, fmt.Errorf("tls refused")
	}

	result := tryDetectSMTP("127.0.0.1", 465, true)
	if result != nil {
		t.Errorf("tryDetectSMTP() = %+v, want nil when TLS dial fails", result)
	}
}

// ---- SendToAdmins / SendAlert / SendSecurityAlert via fake server ----

func TestSendToAdminsSuccess(t *testing.T) {
	fs := &fakeServer{}
	host, port, stop := startFakeServer(fs)
	defer stop()

	m := NewMailer(&EmailConfig{
		Enabled:     true,
		FQDN:        "search.example.net",
		SMTP:        SMTPConfig{Host: host, Port: port, TLS: "none"},
		From:        FromConfig{Email: "sys@example.com"},
		AdminEmails: []string{"admin@example.com"},
	})
	m.transportAvailable.Store(true)
	if err := m.SendToAdmins("Test Subject", "Test body"); err != nil {
		t.Logf("lastUnknownCmd = %q", fs.lastUnknownCmd)
		t.Fatalf("SendToAdmins() error = %v", err)
	}
}

func TestSendAlertSuccess(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()

	m := NewMailer(&EmailConfig{
		Enabled:     true,
		FQDN:        "search.example.net",
		SMTP:        SMTPConfig{Host: host, Port: port, TLS: "none"},
		From:        FromConfig{Email: "noreply@example.com"},
		AdminEmails: []string{"ops@example.com"},
	})
	m.transportAvailable.Store(true)
	if err := m.SendToAdmins("CPU High", "CPU usage is above 90%"); err != nil {
		t.Fatalf("SendAlert() error = %v", err)
	}
}

func TestSendSecurityAlertSuccess(t *testing.T) {
	host, port, stop := startFakeServer(&fakeServer{})
	defer stop()

	m := NewMailer(&EmailConfig{
		Enabled:     true,
		SMTP:        SMTPConfig{Host: host, Port: port, TLS: "none"},
		From:        FromConfig{Email: "sec@example.com"},
		AdminEmails: []string{"security@example.com"},
	})
	m.transportAvailable.Store(true)
	if err := m.SendSecurityAlert("brute force", "1.2.3.4", "50 failed logins"); err != nil {
		t.Fatalf("SendSecurityAlert() error = %v", err)
	}
}

func TestSendIPBlockedAlertUsesDedicatedEventSetting(t *testing.T) {
	for _, test := range []struct {
		name          string
		securityAlert bool
		ipBlocked     bool
		wantSent      bool
	}{
		{name: "disabled by default", securityAlert: true},
		{name: "dedicated switch enables block email", ipBlocked: true, wantSent: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fs := &fakeServer{}
			host, port, stop := startFakeServer(fs)
			defer stop()

			m := NewMailer(&EmailConfig{
				Enabled:     true,
				FQDN:        "search.example.net",
				SMTP:        SMTPConfig{Host: host, Port: port, TLS: "none"},
				From:        FromConfig{Email: "sec@example.com"},
				AdminEmails: []string{"security@example.com"},
				Events:      config.EmailEventsConfig{SecurityAlert: test.securityAlert, IPBlocked: test.ipBlocked},
			})
			m.transportAvailable.Store(true)
			if err := m.SendSecurityAlert("ip_blocked", "192.0.2.10", "request from blocked IP"); err != nil {
				t.Fatalf("SendSecurityAlert() error = %v", err)
			}
			fs.dataMu.Lock()
			sent := len(fs.data) != 0
			fs.dataMu.Unlock()
			if sent != test.wantSent {
				t.Fatalf("IP blocked email sent = %t, want %t", sent, test.wantSent)
			}
		})
	}
}

func TestSendAbuseDetectionEmailIgnoresOptionalSecurityAlertSwitch(t *testing.T) {
	fs := &fakeServer{}
	host, port, stop := startFakeServer(fs)
	defer stop()

	m := NewMailer(&EmailConfig{
		Enabled:     true,
		FQDN:        "search.example.net",
		SMTP:        SMTPConfig{Host: host, Port: port, TLS: "none"},
		From:        FromConfig{Email: "sec@example.com"},
		AdminEmails: []string{"security@example.com"},
		Events:      config.EmailEventsConfig{SecurityAlert: false},
	})
	m.transportAvailable.Store(true)
	if err := m.SendSecurityAlert(SecurityAlertAbuseDetection, "192.0.2.10", "request flood threshold exceeded"); err != nil {
		t.Fatalf("SendSecurityAlert() error = %v", err)
	}
	fs.dataMu.Lock()
	sent := len(fs.data) != 0
	fs.dataMu.Unlock()
	if !sent {
		t.Fatal("abuse detection email was not sent while the optional security_alert event was disabled")
	}
}

// ---- getDefaultGateway extra paths ----

func TestGetDefaultGatewayLookupError(t *testing.T) {
	original := defaultGatewayLookup
	defaultGatewayLookup = func() (netip.Addr, error) {
		return netip.Addr{}, fmt.Errorf("route lookup error")
	}
	defer func() { defaultGatewayLookup = original }()

	if result := getDefaultGateway(); result != "" {
		t.Errorf("getDefaultGateway() = %q, want empty on route lookup error", result)
	}
}

func TestGetDefaultGatewayRejectsUnusableAddresses(t *testing.T) {
	original := defaultGatewayLookup
	defer func() { defaultGatewayLookup = original }()
	for _, address := range []netip.Addr{netip.IPv4Unspecified(), netip.MustParseAddr("127.0.0.1")} {
		defaultGatewayLookup = func() (netip.Addr, error) { return address, nil }
		if result := getDefaultGateway(); result != "" {
			t.Errorf("getDefaultGateway() = %q for %s, want empty", result, address)
		}
	}
}

func TestSSLNotificationsKeepApplicationFQDNSeparateFromCertificateDomain(t *testing.T) {
	for _, test := range []struct {
		name string
		send func(*Mailer) error
	}{
		{name: "expiring", send: func(m *Mailer) error { return m.SendSSLExpiring("cert.example.org", "7 days", "2027-01-01") }},
		{name: "renewed", send: func(m *Mailer) error { return m.SendSSLRenewed("cert.example.org", "2027-01-01") }},
		{name: "renewal failed", send: func(m *Mailer) error {
			return m.SendSSLRenewalFailed("cert.example.org", "renewal error", 7, "2026-12-20")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fs := &fakeServer{}
			host, port, stop := startFakeServer(fs)
			defer stop()
			m := newTestMailer(host, port, "none", "", "")
			m.config.AdminEmails = []string{"admin@example.org"}
			m.config.Events.SSLExpiring = true
			m.config.Events.SSLRenewed = true
			m.config.Events.SSLRenewalFailed = true
			if err := test.send(m); err != nil {
				t.Fatalf("notification send failed: %v", err)
			}
			messages := fs.capturedMessages()
			if len(messages) != 1 {
				t.Fatalf("captured %d messages, want 1", len(messages))
			}
			if !strings.Contains(messages[0], "search.example.net") {
				t.Errorf("message missing application FQDN: %s", messages[0])
			}
			if !strings.Contains(messages[0], "cert.example.org") {
				t.Errorf("message missing certificate domain: %s", messages[0])
			}
		})
	}
}

func TestDatabaseRecoveredNotificationIncludesSinceAndReplayed(t *testing.T) {
	fs := &fakeServer{}
	host, port, stop := startFakeServer(fs)
	defer stop()
	m := newTestMailer(host, port, "none", "", "")
	m.config.AdminEmails = []string{"admin@example.org"}
	m.config.Events.DatabaseError = true
	since := time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)
	if err := m.SendDatabaseRecovered(since, 3*time.Minute, 12, 2); err != nil {
		t.Fatalf("SendDatabaseRecovered() error = %v", err)
	}
	messages := fs.capturedMessages()
	if len(messages) != 1 {
		t.Fatalf("captured %d messages, want 1", len(messages))
	}
	for _, want := range []string{"Problem began:", "Outage duration: 3m0s", "Replayed local writes: 12", "Conflicts kept from the remote database: 2"} {
		if !strings.Contains(messages[0], want) {
			t.Errorf("recovery message missing %q: %s", want, messages[0])
		}
	}
	if strings.Contains(messages[0], "{since}") || strings.Contains(messages[0], "{replayed}") || strings.Contains(messages[0], "replayed_writes") {
		t.Errorf("recovery message contains unresolved or obsolete variables: %s", messages[0])
	}
}

// ---- DetectAndConfigure paths ----

// TestDetectAndConfigureNoServer covers DetectAndConfigure returning
// DefaultEmailConfig when no SMTP server is reachable.
func TestDetectAndConfigureNoServer(t *testing.T) {
	orig := netDialTimeout
	defer func() { netDialTimeout = orig }()

	origTLS := tlsDialWithDialer
	defer func() { tlsDialWithDialer = origTLS }()

	netDialTimeout = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		return nil, fmt.Errorf("blocked")
	}
	tlsDialWithDialer = func(d *net.Dialer, network, addr string, cfg *tls.Config) (*tls.Conn, error) {
		return nil, fmt.Errorf("blocked")
	}

	cfg := DetectAndConfigure("", "")
	if cfg == nil {
		t.Fatal("DetectAndConfigure() should return non-nil config")
	}
	if cfg.Enabled {
		t.Error("DetectAndConfigure() Enabled = true, want false (no server found)")
	}
}
