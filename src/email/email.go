package email

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/i2p"
)

// Testable variables for dependency injection in tests
var (
	// ErrAdminEmailNotConfigured is returned when an administrator-only
	// notification has no configured contact.admin.email recipient.
	ErrAdminEmailNotConfigured = errors.New("contact.admin.email is not configured; notification was not sent")

	// netDialTimeout allows tests to mock net.DialTimeout
	netDialTimeout = net.DialTimeout
	// tlsDial uses a bounded connection and handshake timeout. Tests may replace it.
	tlsDial = func(network, addr string, config *tls.Config) (*tls.Conn, error) {
		return tlsDialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, network, addr, config)
	}
	// smtpNewClient allows tests to mock smtp.NewClient
	smtpNewClient = smtp.NewClient
	// tlsDialWithDialer allows tests to mock tls.DialWithDialer
	tlsDialWithDialer  = tls.DialWithDialer
	credentialPattern  = regexp.MustCompile(`(?i)(password|passwd|token|secret|api[_-]?key)=([^&\s]+)`)
	urlUserInfoPattern = regexp.MustCompile(`://[^/@\s]+@`)
	bearerPattern      = regexp.MustCompile(`(?i)Bearer\s+[^\s,;]+`)
)

// EmailConfig holds email configuration
// Per AI.md PART 17: Nested SMTP and From blocks
type EmailConfig struct {
	// Auto-set based on SMTP availability
	Enabled     bool
	SMTP        SMTPConfig
	From        FromConfig
	AdminEmails []string
	AdminEmail  string
	// AppTitle is the configured application title used in email subjects
	AppTitle string
	// FQDN is the server fully-qualified domain name used in email templates
	FQDN string
	// AppURL is the full application URL used in email templates
	AppURL string
	// ReplyTo is the Reply-To address from server.notifications.email.reply_to.
	// Per AI.md PART 17 "Default Sender" the Reply-To header is omitted when
	// this is empty.
	ReplyTo string
	// OnionAddress is the Tor hidden service address (AI.md PART 31.1), used
	// for the {onion_url}/{onion_address} global template variables. Empty
	// when Tor is not running.
	OnionAddress string
	// I2PAddress is the I2P eepsite address (AI.md PART 31.2), used for the
	// {i2p_url}/{i2p_address} global template variables. Empty when I2P is
	// disabled, which is the default.
	I2PAddress string
	// Lang is the BCP 47 language tag used to translate email body/subject
	// strings before rendering (see AI.md PART 30 "Email Template Translation").
	// Defaults to "en" when empty.
	Lang string
	// Events holds the per-event email enable/disable switches
	// (server.notifications.email.events per AI.md PART 17). A false value
	// means the corresponding Send* call is a silent no-op.
	Events config.EmailEventsConfig
}

// SMTPConfig represents SMTP server configuration
// Per AI.md PART 17: SMTP configuration
type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	// auto, starttls, tls, none
	TLS string
}

// FromConfig represents the from address configuration
// Per AI.md PART 17: From name and email defaults
type FromConfig struct {
	Name  string
	Email string
}

// DefaultEmailConfig returns default email configuration
// Per AI.md PART 17: Sane defaults
func DefaultEmailConfig() *EmailConfig {
	return &EmailConfig{
		Enabled: false,
		SMTP: SMTPConfig{
			Host: "",
			Port: 587,
			TLS:  "auto",
		},
		From: FromConfig{
			// Default: app title (set at runtime)
			Name: "",
			// Default: no-reply@{fqdn} (set at runtime)
			Email: "",
		},
		AdminEmails: []string{},
	}
}

// Mailer handles email sending
type Mailer struct {
	config             *EmailConfig
	overlayMu          sync.RWMutex
	transportAvailable atomic.Bool
}

// NewMailer creates a new mailer
func NewMailer(cfg *EmailConfig) *Mailer {
	if cfg == nil {
		cfg = DefaultEmailConfig()
	}
	mailerConfig := *cfg
	mailerConfig.SMTP.TLS = normalizeSMTPTLSMode(mailerConfig.SMTP.TLS)
	return &Mailer{config: &mailerConfig}
}

// SetI2PAddress updates the overlay identity used by subsequent template
// renders. It is called when the server finishes loading its persisted I2P
// destination; an empty value keeps the template variables empty.
func (ml *Mailer) SetI2PAddress(address string) {
	if ml == nil || ml.config == nil {
		return
	}
	ml.overlayMu.Lock()
	ml.config.I2PAddress = strings.TrimSpace(address)
	ml.overlayMu.Unlock()
}

func normalizeSMTPTLSMode(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "auto", "starttls", "tls", "none":
		return mode
	default:
		slog.Warn("invalid SMTP TLS mode; using default", "smtp_tls", mode, "default", "auto")
		return "auto"
	}
}

// NewMailerFromConfig builds a Mailer from the application's global
// server.yml config, resolving the same from-address/from-name/language
// defaults and admin recipient (AI.md PART 12 "Contact Configuration":
// server.contact.admin.email) used by every mailer construction site in
// this project (the running server, the `scourli --maintenance email test` CLI
// subcommand, and the `scourli --update yes` self-update completion
// notification). Returns (nil, false) when SMTP is not configured, per
// AI.md PART 17: "Email-dependent features disabled until SMTP configured."
func NewMailerFromConfig(cfg *config.ServerConfig) (*Mailer, bool) {
	if cfg == nil || cfg.Server.Notifications.Email.SMTP.Host == "" {
		return nil, false
	}
	httputil.EnsureStartupURLResolver(cfg)
	appURL, resolved := httputil.BuildStartupURL("")
	if !resolved {
		return nil, false
	}
	parsedAppURL, err := url.Parse(appURL)
	if err != nil || parsedAppURL.Hostname() == "" {
		return nil, false
	}
	fqdn := parsedAppURL.Hostname()
	if smtpHostIsPrivateIP(cfg.Server.Notifications.Email.SMTP.Host) {
		slog.Info("SMTP host is a private address: TLS certificate verification skipped", "host", cfg.Server.Notifications.Email.SMTP.Host)
	}

	fromEmail := cfg.Server.Notifications.Email.From.Email
	if fromEmail == "" {
		fromEmail = "no-reply@" + fqdn
	}
	fromName := cfg.Server.Notifications.Email.From.Name
	if fromName == "" {
		fromName = cfg.Branding.Title
		if fromName == "" {
			fromName = "Scourli"
		}
	}
	emailLang := cfg.Server.I18n.DefaultLanguage
	if emailLang == "" {
		emailLang = "en"
	}

	var adminEmails []string
	adminEmail := cfg.Server.Contact.Admin.Email
	if cfg.Server.Contact.Admin.Email != "" {
		adminEmails = []string{cfg.Server.Contact.Admin.Email}
	}
	i2pAddress := ""
	if cfg.I2PEnabled() {
		i2pAddress = i2p.PersistedEepsiteAddress()
	}

	return NewMailer(&EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host:     cfg.Server.Notifications.Email.SMTP.Host,
			Port:     cfg.Server.Notifications.Email.SMTP.Port,
			Username: cfg.Server.Notifications.Email.SMTP.Username,
			Password: cfg.Server.Notifications.Email.SMTP.Password,
			TLS:      cfg.Server.Notifications.Email.SMTP.TLS,
		},
		From: FromConfig{
			Name:  fromName,
			Email: fromEmail,
		},
		AppTitle:     fromName,
		FQDN:         fqdn,
		AppURL:       appURL,
		ReplyTo:      cfg.Server.Notifications.Email.ReplyTo,
		Lang:         emailLang,
		AdminEmails:  adminEmails,
		AdminEmail:   adminEmail,
		Events:       cfg.Server.Notifications.Email.Events,
		OnionAddress: cfg.Server.Tor.OnionAddress,
		I2PAddress:   i2pAddress,
	}), true
}

// Message represents an email message
type Message struct {
	To          []string
	CC          []string
	BCC         []string
	Subject     string
	Body        string
	HTMLBody    string
	ContentType string
	Headers     map[string]string
}

// NewMessage creates a new email message
func NewMessage(to []string, subject, body string) *Message {
	return &Message{
		To:          to,
		Subject:     subject,
		Body:        body,
		ContentType: "text/plain",
		Headers:     make(map[string]string),
	}
}

// SetHTML sets the HTML body
func (m *Message) SetHTML(html string) {
	m.HTMLBody = html
	m.ContentType = "text/html"
}

// Send delivers an email message synchronously in a single attempt. Delivery
// failures are returned to the caller and are never queued or retried.
func (ml *Mailer) Send(msg *Message) error {
	if msg == nil {
		return fmt.Errorf("email message is required")
	}

	if len(msg.To) == 0 {
		return fmt.Errorf("no recipients specified")
	}
	if strings.TrimSpace(ml.config.FQDN) == "" {
		return fmt.Errorf("server FQDN is required to send email")
	}
	if !ml.CanSend() {
		return fmt.Errorf("email transport is not available")
	}

	return ml.SendNow(msg)
}

// SendNow delivers an email message synchronously in a single attempt,
// returning any validation or SMTP delivery error directly to its caller.
func (ml *Mailer) SendNow(msg *Message) error {
	if msg == nil {
		return fmt.Errorf("email message is required")
	}
	if len(msg.To) == 0 {
		return fmt.Errorf("no recipients specified")
	}
	if strings.TrimSpace(ml.config.FQDN) == "" {
		return fmt.Errorf("server FQDN is required to send email")
	}
	if !ml.CanSend() {
		return fmt.Errorf("email transport is not available")
	}

	if err := validateHeaderValue("subject", msg.Subject); err != nil {
		return err
	}
	if strings.TrimSpace(msg.Subject) == "" {
		return fmt.Errorf("email subject is required")
	}
	if err := validateMailbox("from address", ml.config.From.Email); err != nil {
		return err
	}
	if err := validateHeaderValue("from name", ml.config.From.Name); err != nil {
		return err
	}
	if ml.config.ReplyTo != "" {
		if err := validateMailbox("reply-to address", ml.config.ReplyTo); err != nil {
			return err
		}
	}
	for _, recipient := range append(append(append([]string{}, msg.To...), msg.CC...), msg.BCC...) {
		if err := validateMailbox("recipient", recipient); err != nil {
			return err
		}
	}
	if msg.Body == "" {
		return fmt.Errorf("plain-text email body is required")
	}

	// Deliver a separate message per recipient so no recipient sees another
	// recipient in To, Cc, or Bcc.
	recipients := uniqueRecipients(msg.To, msg.CC, msg.BCC)
	for _, recipient := range recipients {
		raw, err := ml.buildRawMessage(msg, recipient)
		if err != nil {
			return err
		}
		if err := ml.sendMail([]string{recipient}, raw); err != nil {
			return err
		}
	}
	return nil
}

func uniqueRecipients(groups ...[]string) []string {
	seen := make(map[string]struct{})
	var recipients []string
	for _, group := range groups {
		for _, address := range group {
			key := strings.ToLower(address)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			recipients = append(recipients, address)
		}
	}
	return recipients
}

func (ml *Mailer) buildRawMessage(msg *Message, recipient string) ([]byte, error) {
	messageID, err := newMessageID(ml.config.FQDN)
	if err != nil {
		return nil, fmt.Errorf("generate message ID: %w", err)
	}
	var body strings.Builder
	writer := multipart.NewWriter(&body)
	plainHeader := make(textproto.MIMEHeader)
	plainHeader.Set("Content-Type", `text/plain; charset=UTF-8`)
	plainHeader.Set("Content-Transfer-Encoding", "quoted-printable")
	plainPart, err := writer.CreatePart(plainHeader)
	if err != nil {
		return nil, fmt.Errorf("create plain-text email part: %w", err)
	}
	qp := quotedprintable.NewWriter(plainPart)
	if _, err := qp.Write([]byte(msg.Body)); err != nil {
		return nil, fmt.Errorf("encode plain-text email part: %w", err)
	}
	if err := qp.Close(); err != nil {
		return nil, fmt.Errorf("finish plain-text email part: %w", err)
	}
	htmlBody := msg.HTMLBody
	if htmlBody == "" {
		htmlBody = "<pre>" + html.EscapeString(msg.Body) + "</pre>"
	}
	htmlHeader := make(textproto.MIMEHeader)
	htmlHeader.Set("Content-Type", `text/html; charset=UTF-8`)
	htmlHeader.Set("Content-Transfer-Encoding", "quoted-printable")
	htmlPart, err := writer.CreatePart(htmlHeader)
	if err != nil {
		return nil, fmt.Errorf("create HTML email part: %w", err)
	}
	qp = quotedprintable.NewWriter(htmlPart)
	if _, err := qp.Write([]byte(htmlBody)); err != nil {
		return nil, fmt.Errorf("encode HTML email part: %w", err)
	}
	if err := qp.Close(); err != nil {
		return nil, fmt.Errorf("finish HTML email part: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("finish multipart email: %w", err)
	}

	fromName := mime.QEncoding.Encode("UTF-8", ml.config.From.Name)
	from := ml.config.From.Email
	if ml.config.From.Name != "" {
		from = fromName + " <" + from + ">"
	}
	boundary := writer.Boundary()
	date := time.Now().Format("Mon, 02 Jan 2006 15:04:05 -0700")
	headers := map[string]string{
		"From":           from,
		"To":             recipient,
		"Subject":        mime.QEncoding.Encode("UTF-8", msg.Subject),
		"Date":           date,
		"Message-ID":     messageID,
		"MIME-Version":   "1.0",
		"Auto-Submitted": "auto-generated",
		"Content-Type":   `multipart/alternative; boundary="` + boundary + `"`,
	}

	// Per AI.md PART 17 "Default Sender": Reply-To is included only when
	// server.notifications.email.reply_to is set, otherwise omitted.
	if ml.config.ReplyTo != "" {
		headers["Reply-To"] = ml.config.ReplyTo
	}

	// Merge custom headers
	for key, value := range msg.Headers {
		if err := validateHeaderName(key); err != nil {
			return nil, err
		}
		if err := validateHeaderValue(key, value); err != nil {
			return nil, err
		}
		switch strings.ToLower(key) {
		case "from", "to", "cc", "bcc", "subject", "date", "message-id", "mime-version", "auto-submitted", "content-type", "content-transfer-encoding":
			return nil, fmt.Errorf("custom header %q may not replace a required email header", key)
		}
		headers[key] = value
	}

	// Build raw message
	var rawMsg strings.Builder
	for k, v := range headers {
		lines, err := foldHeader(k, v, 78)
		if err != nil {
			return nil, err
		}
		for _, line := range lines {
			if len(line) > 998 {
				return nil, fmt.Errorf("email header %q exceeds 998 octets", k)
			}
			rawMsg.WriteString(line)
			rawMsg.WriteString("\r\n")
		}
	}
	rawMsg.WriteString("\r\n")
	rawMsg.WriteString(body.String())
	return []byte(rawMsg.String()), nil
}

func foldHeader(name, value string, limit int) ([]string, error) {
	if err := validateHeaderName(name); err != nil {
		return nil, err
	}
	if err := validateHeaderValue(name, value); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 998 {
		return nil, fmt.Errorf("invalid email header line limit")
	}

	remaining := strings.Trim(value, " \t")
	prefix := name + ": "
	lines := make([]string, 0, 2)
	for {
		if len(prefix)+len(remaining) <= limit || len(prefix) >= limit {
			lines = append(lines, prefix+remaining)
			break
		}

		maxValueBytes := limit - len(prefix)
		breakAt := strings.LastIndexAny(remaining[:maxValueBytes+1], " \t")
		if breakAt <= 0 {
			breakAt = strings.IndexAny(remaining, " \t")
			if breakAt < 0 {
				lines = append(lines, prefix+remaining)
				break
			}
		}

		lines = append(lines, prefix+remaining[:breakAt])
		prefix = remaining[breakAt : breakAt+1]
		remaining = remaining[breakAt+1:]
	}
	return lines, nil
}

func validateHeaderValue(name, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("email %s contains a forbidden line break", name)
	}
	return nil
}

func validateHeaderName(name string) error {
	if name == "" {
		return fmt.Errorf("email header name is empty")
	}
	for _, r := range name {
		asciiLetter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		asciiDigit := r >= '0' && r <= '9'
		if !asciiLetter && !asciiDigit && !strings.ContainsRune("!#$%&'*+-.^_`|~", r) {
			return fmt.Errorf("invalid email header name %q", name)
		}
	}
	return nil
}

func validateMailbox(label, value string) error {
	if err := validateHeaderValue(label, value); err != nil {
		return err
	}
	parsed, err := mail.ParseAddress(value)
	if err != nil || parsed.Address != value {
		return fmt.Errorf("invalid %s", label)
	}
	return nil
}

func newMessageID(fqdn string) (string, error) {
	domain := strings.TrimSpace(fqdn)
	if domain == "" || domain != fqdn || strings.ContainsAny(domain, " \r\n<>@") {
		return "", fmt.Errorf("valid server FQDN is required for email Message-ID")
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return "<" + hex.EncodeToString(random[:]) + "@" + domain + ">", nil
}

// sendMail sends the raw email
// Per AI.md PART 17: TLS mode handling (auto, starttls, tls, none)
func (ml *Mailer) sendMail(recipients []string, message []byte) (deliveryErr error) {
	defer func() {
		if deliveryErr != nil {
			slog.Error("Email delivery failed", "recipient_count", len(recipients))
			return
		}
		slog.Info("Email sent", "recipient_count", len(recipients))
	}()

	addr := net.JoinHostPort(ml.config.SMTP.Host, fmt.Sprintf("%d", ml.config.SMTP.Port))

	var conn net.Conn
	var err error

	// Per AI.md PART 17: TLS mode handling
	tlsMode := strings.ToLower(ml.config.SMTP.TLS)
	useTLS := tlsMode == "tls" || tlsMode == "auto" && ml.config.SMTP.Port == 465
	useSTARTTLS := tlsMode == "starttls" || tlsMode == "auto" && !useTLS
	tlsEstablished := useTLS

	if useTLS {
		// Direct TLS connection
		tlsConfig := smtpTLSConfig(ml.config.SMTP.Host)
		conn, err = tlsDial("tcp", addr, tlsConfig)
	} else {
		conn, err = netDialTimeout("tcp", addr, 30*time.Second)
	}

	if err != nil {
		return fmt.Errorf("failed to connect to SMTP server: %w", err)
	}
	defer closeutil.Close(conn)

	client, err := smtpNewClient(conn, ml.config.SMTP.Host)
	if err != nil {
		return fmt.Errorf("failed to create SMTP client: %w", err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			slog.Warn("failed to close SMTP client", "error", err)
		}
	}()

	// STARTTLS if enabled and not already using TLS
	if useSTARTTLS && !useTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			tlsConfig := smtpTLSConfig(ml.config.SMTP.Host)
			if err := client.StartTLS(tlsConfig); err != nil {
				return fmt.Errorf("failed to start TLS: %w", err)
			}
			tlsEstablished = true
		} else if tlsMode == "starttls" {
			return fmt.Errorf("SMTP server does not offer required STARTTLS")
		}
	}

	// Authenticate if credentials provided
	if ml.config.SMTP.Username != "" && ml.config.SMTP.Password != "" {
		if tlsMode == "auto" && !tlsEstablished {
			return fmt.Errorf("SMTP credentials require TLS, but the server did not offer it")
		}
		auth := smtp.PlainAuth("", ml.config.SMTP.Username, ml.config.SMTP.Password, ml.config.SMTP.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("failed to authenticate: %w", err)
		}
	}

	// Set sender
	if err := client.Mail(ml.config.From.Email); err != nil {
		return fmt.Errorf("failed to set sender: %w", err)
	}

	// Set recipients
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			return fmt.Errorf("failed to set recipient %s: %w", rcpt, err)
		}
	}

	// Send message
	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("failed to get data writer: %w", err)
	}

	if _, err := writer.Write(message); err != nil {
		return fmt.Errorf("failed to write message: %w", err)
	}

	if err := writer.Close(); err != nil {
		return fmt.Errorf("failed to close data writer: %w", err)
	}

	return client.Quit()
}

func smtpTLSConfig(host string) *tls.Config {
	config := &tls.Config{ServerName: host}
	if smtpHostIsPrivateIP(host) {
		config.InsecureSkipVerify = true
	}
	return config
}

func smtpHostIsPrivateIP(host string) bool {
	address, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	carrierGrade := netip.MustParsePrefix("100.64.0.0/10")
	return address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() || address.Is4() && carrierGrade.Contains(address)
}

// formatAddress formats an email address with name
func (ml *Mailer) formatAddress(name, address string) string {
	if name == "" {
		return address
	}
	return fmt.Sprintf("%s <%s>", ml.encodeHeader(name), address)
}

// encodeHeader encodes a header value for UTF-8
func (ml *Mailer) encodeHeader(value string) string {
	// Check if encoding is needed
	needsEncoding := false
	for _, r := range value {
		if r > 127 {
			needsEncoding = true
			break
		}
	}

	if !needsEncoding {
		return value
	}

	// Use Base64 encoding for UTF-8
	encoded := base64.StdEncoding.EncodeToString([]byte(value))
	return fmt.Sprintf("=?UTF-8?B?%s?=", encoded)
}

// IsEnabled reports whether the runtime SMTP endpoint passed its availability
// handshake.
func (ml *Mailer) IsEnabled() bool {
	return ml.CanSend()
}

// CanSend reports whether an SMTP endpoint passed the runtime availability
// handshake. A configured host alone does not make email available.
func (ml *Mailer) CanSend() bool {
	if ml == nil || ml.config == nil {
		return false
	}
	return ml.transportAvailable.Load()
}

// SendToAdmins sends an email to all configured admin addresses
func (ml *Mailer) SendToAdmins(subject, body string) error {
	if len(ml.config.AdminEmails) == 0 {
		return fmt.Errorf("no admin emails configured")
	}

	msg := NewMessage(ml.config.AdminEmails, subject, body)
	return ml.Send(msg)
}

// SendToAdmin sends one administrator-only notification to contact.admin.email.
// It never falls back to sender, public contact, or other generic recipients.
func (ml *Mailer) SendToAdmin(subject, body string) error {
	if ml == nil || ml.config == nil || ml.config.AdminEmail == "" {
		return ErrAdminEmailNotConfigured
	}
	return ml.Send(NewMessage([]string{ml.config.AdminEmail}, subject, body))
}

// lang returns the configured notification language, defaulting to "en"
// when unset (see AI.md PART 30 "Email Template Translation").
func (ml *Mailer) lang() string {
	if ml.config.Lang == "" {
		return "en"
	}
	return ml.config.Lang
}

// baseVars returns the global template variables available in every email
// template (see AI.md PART 17 → Global Variables).
func (ml *Mailer) baseVars() map[string]string {
	appName := ml.config.AppTitle
	if appName == "" {
		appName = i18n.TDefault("common.app_name")
	}
	now := time.Now()
	lang := ml.lang()
	onionURL := ""
	if ml.config.OnionAddress != "" {
		onionURL = "http://" + ml.config.OnionAddress
	}
	ml.overlayMu.RLock()
	i2pAddress := ml.config.I2PAddress
	ml.overlayMu.RUnlock()
	i2pURL := ""
	if i2pAddress != "" {
		i2pURL = "http://" + i2pAddress
	}
	return map[string]string{
		"app_name":              appName,
		"app_url":               ml.config.AppURL,
		"fqdn":                  ml.config.FQDN,
		"onion_url":             onionURL,
		"onion_address":         ml.config.OnionAddress,
		"i2p_url":               i2pURL,
		"i2p_address":           i2pAddress,
		"notification_reply_to": ml.config.ReplyTo,
		"timestamp":             localizedformat.FormatTimeInZone(now, lang, localizedformat.ServerLocation()),
		"year":                  fmt.Sprintf("%d", now.Year()),
		"label_from":            i18n.T(lang, "email.common.label_from"),
		"label_time":            i18n.T(lang, "email.common.label_time"),
	}
}

func localizeEmailTimestamp(value, lang string) string {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 UTC"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return localizedformat.FormatTimeInZone(parsed, lang, localizedformat.ServerLocation())
		}
	}
	return value
}

func localizeEmailDate(value, lang string) string {
	parsed, err := time.Parse("2006-01-02", value)
	if err != nil {
		return value
	}
	return localizedformat.FormatDateInZone(parsed, lang, localizedformat.ServerLocation())
}

// SendSecurityAlert sends a security alert email.
// Per AI.md PART 30 "Email Template Translation": translated strings are
// resolved server-side via i18n.T before being passed as plain {variable}
// values to the {variable}-substitution template engine (AI.md PART 17).
const SecurityAlertAbuseDetection = "Abuse Detection"

func (ml *Mailer) SendSecurityAlert(event, ip, details string) error {
	if !ml.CanSend() {
		return nil
	}
	if event == "ip_blocked" {
		if !ml.config.Events.IPBlocked {
			return nil
		}
	} else if event != SecurityAlertAbuseDetection && !ml.config.Events.SecurityAlert {
		return nil
	}
	lang := ml.lang()
	vars := ml.baseVars()
	vars["event"] = event
	vars["ip"] = ip
	vars["details"] = details
	vars["subject_prefix"] = i18n.T(lang, "email.security_alert.subject_prefix")
	vars["heading"] = i18n.T(lang, "email.security_alert.heading")
	vars["label_source_ip"] = i18n.T(lang, "email.security_alert.label_source_ip")
	vars["label_details"] = i18n.T(lang, "email.security_alert.label_details")
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateSecurityAlert, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendUpdateAvailable notifies admins that a newer release is available.
// Per AI.md PART 22: the update_check task is notify-only; this email is the
// notification. Per AI.md PART 30 "Email Template Translation": translated
// strings are resolved server-side via i18n.T before being passed as plain
// {variable} values.
func (ml *Mailer) SendUpdateAvailable(currentVersion, newVersion, releaseDate, releaseNotes, updateURL, channel string, manualCommand ...string) error {
	if !ml.CanSend() || !ml.config.Events.UpdateAvailable {
		return nil
	}
	lang := ml.lang()
	vars := ml.baseVars()
	vars["current_version"] = currentVersion
	vars["new_version"] = newVersion
	vars["release_date"] = localizeEmailDate(releaseDate, lang)
	vars["release_notes"] = releaseNotes
	vars["update_url"] = updateURL
	vars["channel"] = i18n.T(lang, "update.channel_"+channel)
	vars["manual_update_command"] = ""
	if len(manualCommand) > 0 && strings.TrimSpace(manualCommand[0]) != "" {
		vars["manual_update_command"] = i18n.Tf(lang, "email.update_available.manual_command", "command", manualCommand[0])
	}
	vars["subject_prefix"] = i18n.T(lang, "email.update_available.subject_prefix")
	vars["heading"] = i18n.T(lang, "email.update_available.heading")
	vars["intro"] = i18n.Tf(lang, "email.update_available.intro", "app_name", vars["app_name"])
	vars["label_current_version"] = i18n.T(lang, "email.update_available.label_current_version")
	vars["label_new_version"] = i18n.T(lang, "email.update_available.label_new_version")
	vars["label_release_date"] = i18n.T(lang, "email.update_available.label_release_date")
	vars["label_channel"] = i18n.T(lang, "email.update_available.label_channel")
	vars["label_release_notes"] = i18n.T(lang, "email.update_available.label_release_notes")
	vars["label_view_update"] = i18n.T(lang, "email.update_available.label_view_update")
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateUpdateAvailable, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendUpdateInstalled notifies admins that a self-update completed. Per
// AI.md PART 17 "Default Templates" → update_installed ("Includes previous
// version and new version") and the Operator Notifications matrix
// ("Update installed | INFO | ✓ | Important change record") and PART 22
// (Update Command): fired after `scourli --update yes` successfully installs
// a new version.
func (ml *Mailer) SendUpdateInstalled(previousVersion, newVersion string) error {
	if !ml.CanSend() || !ml.config.Events.UpdateInstalled {
		return nil
	}
	vars := ml.baseVars()
	vars["previous_version"] = previousVersion
	vars["new_version"] = newVersion
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateUpdateInstalled, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendUpdateFailed notifies admins that a staged update failed and the old
// binary remains active.
func (ml *Mailer) SendUpdateFailed(version, stage, reason string) error {
	if !ml.CanSend() || !ml.config.Events.UpdateFailed {
		return nil
	}
	vars := ml.baseVars()
	vars["version"] = version
	vars["stage"] = stage
	vars["reason"] = sanitizeDatabaseError(reason)
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateUpdateFailed, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendUpdateStaged tells admins that a verified update is waiting for a manual
// service restart before it can be applied.
func (ml *Mailer) SendUpdateStaged(version string) error {
	if !ml.CanSend() || !ml.config.Events.UpdateStaged {
		return nil
	}
	vars := ml.baseVars()
	vars["version"] = version
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateUpdateStaged, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendStartup sends the optional lifecycle notification after the listener is
// ready and the process has completed its privilege drop.
func (ml *Mailer) SendStartup(hostname, version, mode string) error {
	if !ml.CanSend() || !ml.config.Events.Startup {
		return nil
	}
	vars := ml.baseVars()
	vars["hostname"] = hostname
	vars["version"] = version
	vars["mode"] = mode
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateStartup, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendShutdown sends the optional graceful-shutdown email synchronously. The
// caller bounds the best-effort send to the PART 17 five-second limit.
func (ml *Mailer) SendShutdown(hostname, version, mode, reason string) error {
	if !ml.CanSend() || !ml.config.Events.Shutdown {
		return nil
	}
	vars := ml.baseVars()
	vars["hostname"] = hostname
	vars["version"] = version
	vars["mode"] = mode
	vars["reason"] = reason
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateShutdown, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendNow(NewMessage(ml.config.AdminEmails, subject, body))
}

// SendDiskLow sends a per-volume disk warning using the PART 17 disk_low
// template.
func (ml *Mailer) SendDiskLow(path string, usedPercent float64, free string, thresholdPercent int) error {
	if !ml.CanSend() {
		return nil
	}
	vars := ml.baseVars()
	vars["path"] = path
	vars["used_percent"] = fmt.Sprintf("%.1f", usedPercent)
	vars["free"] = free
	vars["threshold_percent"] = fmt.Sprintf("%d", thresholdPercent)
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateDiskLow, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendDatabaseError reports a database problem without exposing credentials
// that may appear in a driver error string.
func (ml *Mailer) SendDatabaseError(problem error, since time.Time) error {
	if !ml.CanSend() || !ml.config.Events.DatabaseError || problem == nil {
		return nil
	}
	vars := ml.baseVars()
	vars["error"] = sanitizeDatabaseError(problem.Error())
	vars["since"] = localizedformat.FormatTimeInZone(since, ml.lang(), localizedformat.ServerLocation())
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateDatabaseError, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendDatabaseRecovered reports successful mirror replay and conflict counts.
func (ml *Mailer) SendDatabaseRecovered(since time.Time, duration time.Duration, replayedWrites, conflicts int) error {
	if !ml.CanSend() || !ml.config.Events.DatabaseError {
		return nil
	}
	vars := ml.baseVars()
	vars["since"] = localizedformat.FormatTimeInZone(since, ml.lang(), localizedformat.ServerLocation())
	vars["duration"] = duration.Round(time.Second).String()
	vars["replayed"] = fmt.Sprintf("%d", replayedWrites)
	vars["conflicts"] = fmt.Sprintf("%d", conflicts)
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateDatabaseRecovered, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendSecurityReportStatus sends the researcher-facing status notice using
// the customizable PART 17 template. Only the tracking ID and status are
// available to the template; report content and researcher contact data are
// never exposed to template rendering.
func (ml *Mailer) SendSecurityReportStatus(recipient, trackingID, status string) error {
	if !ml.CanSend() {
		return nil
	}
	return ml.SendSecurityReportStatusLocalized(recipient, trackingID, status, ml.lang())
}

// SendSecurityReportStatusLocalized sends a status notice in the canonical
// locale stored with the security report, regardless of operator language.
func (ml *Mailer) SendSecurityReportStatusLocalized(recipient, trackingID, status, lang string) error {
	if !ml.CanSend() || recipient == "" || trackingID == "" || status == "" {
		return nil
	}
	message, err := ml.securityReportStatusMessageLocalized(recipient, trackingID, status, lang)
	if err != nil {
		return err
	}
	return ml.Send(message)
}

func (ml *Mailer) securityReportStatusMessage(recipient, trackingID, status string) (*Message, error) {
	return ml.securityReportStatusMessageLocalized(recipient, trackingID, status, ml.lang())
}

func (ml *Mailer) securityReportStatusMessageLocalized(recipient, trackingID, status, lang string) (*Message, error) {
	vars := map[string]string{
		"tracking_id": trackingID,
		"status":      i18n.T(lang, "security.report_status_state_"+status),
	}
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateSecurityReportStatus, lang, vars)
	if err != nil {
		return nil, err
	}
	return NewMessage([]string{recipient}, subject, body), nil
}

// SendMaintenanceEntered notifies the configured administrator when the
// server enters maintenance mode. The caller applies
// server.maintenance.notify.on_enter.
func (ml *Mailer) SendMaintenanceEntered(reason string, since time.Time) error {
	if ml == nil || ml.config == nil {
		return nil
	}
	if ml.config.AdminEmail == "" {
		return ErrAdminEmailNotConfigured
	}
	if !ml.CanSend() {
		return nil
	}
	vars := ml.baseVars()
	lang := ml.lang()
	vars["reason"] = reason
	vars["since"] = localizeEmailDate(since.Format(time.RFC3339), lang)
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateMaintenanceEntered, lang, vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmin(subject, body)
}

// SendSelfHealingExhausted notifies the configured administrator after the
// maintenance self-healing attempt limit is reached.
func (ml *Mailer) SendSelfHealingExhausted(reason string, attempts int, since time.Time) error {
	if ml == nil || ml.config == nil {
		return nil
	}
	if ml.config.AdminEmail == "" {
		return ErrAdminEmailNotConfigured
	}
	if !ml.CanSend() {
		return nil
	}
	vars := ml.baseVars()
	lang := ml.lang()
	vars["reason"] = reason
	vars["attempts"] = fmt.Sprintf("%d", attempts)
	vars["since"] = localizeEmailDate(since.Format(time.RFC3339), lang)
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateSelfHealingExhausted, lang, vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmin(subject, body)
}

// SendMaintenanceRecovered notifies administrators after maintenance mode
// ends. The caller applies server.maintenance.notify.on_exit.
func (ml *Mailer) SendMaintenanceRecovered(cause string, recoveredAt time.Time, status string) error {
	if ml == nil || ml.config == nil {
		return nil
	}
	if ml.config.AdminEmail == "" {
		return ErrAdminEmailNotConfigured
	}
	if !ml.CanSend() {
		return nil
	}
	vars := ml.baseVars()
	lang := ml.lang()
	vars["cause"] = i18n.T(lang, "email.maintenance.cause_"+cause)
	vars["recovered_at"] = localizeEmailDate(recoveredAt.Format(time.RFC3339), lang)
	vars["status"] = i18n.T(lang, "health."+status)
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateMaintenanceRecovered, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmin(subject, body)
}

func sanitizeDatabaseError(message string) string {
	message = credentialPattern.ReplaceAllString(message, "$1=xxxxx")
	message = urlUserInfoPattern.ReplaceAllString(message, "://xxxxx@")
	message = bearerPattern.ReplaceAllString(message, "Bearer xxxxx")
	return regexp.MustCompile(`(^|[\s(])(/[A-Za-z0-9._~!$&'()+,;=@%/-]+)`).ReplaceAllString(message, "$1[redacted path]")
}

// SendBackupCompleted notifies admins that a scheduled or manual backup
// completed successfully. Per AI.md PART 17 "Default Templates" →
// backup_complete and PART 21 (Backup & Restore).
func (ml *Mailer) SendBackupCompleted(filename, size string) error {
	if !ml.CanSend() || !ml.config.Events.BackupComplete {
		return nil
	}
	vars := ml.baseVars()
	vars["filename"] = filename
	vars["size"] = size
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateBackupCompleted, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendBackupFailed notifies admins that a scheduled or manual backup failed.
// Per AI.md PART 17 "Default Templates" → backup_failed and PART 21
// (Backup & Restore). Per PART 17 "Suppression", this notification suppresses
// the generic scheduler_error email for the same backup task execution.
func (ml *Mailer) SendBackupFailed(filename, errMsg string) error {
	if !ml.CanSend() || !ml.config.Events.BackupFailed {
		return nil
	}
	vars := ml.baseVars()
	vars["filename"] = filename
	vars["error"] = errMsg
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateBackupFailed, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendSSLExpiring notifies admins that a managed SSL certificate is
// approaching expiry. Per AI.md PART 17 "Default Templates" → ssl_expiring
// and PART 15 (SSL/TLS & Let's Encrypt): sent 7, 3, and 1 days before expiry.
func (ml *Mailer) SendSSLExpiring(domain, expiresIn, expiryDate string) error {
	if !ml.CanSend() || !ml.config.Events.SSLExpiring {
		return nil
	}
	vars := ml.baseVars()
	// The shared FQDN remains the public application host; the certificate
	// name has its own template variable.
	vars["certificate_domain"] = domain
	vars["expires_in"] = expiresIn
	vars["expiry_date"] = localizeEmailDate(expiryDate, ml.lang())
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateSSLExpiring, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendSSLRenewed notifies admins that a managed SSL certificate was
// successfully renewed. Per AI.md PART 17 "Default Templates" → ssl_renewed
// and PART 15 (SSL/TLS & Let's Encrypt).
func (ml *Mailer) SendSSLRenewed(domain, validUntil string) error {
	if !ml.CanSend() || !ml.config.Events.SSLRenewed {
		return nil
	}
	vars := ml.baseVars()
	// The shared FQDN remains the public application host; the certificate
	// name has its own template variable.
	vars["certificate_domain"] = domain
	vars["valid_until"] = localizeEmailDate(validUntil, ml.lang())
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateSSLRenewed, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendSSLRenewalFailed notifies admins that a managed SSL certificate's
// renewal attempt failed. Per AI.md PART 17 "Default Templates" →
// ssl_renewal_failed ("Includes domain, error, days until expiry, next
// retry") and the Operator Notifications matrix ("SSL renewal failed | ERROR
// | ✓ | Critical - needs attention"). Also suppresses the generic
// scheduler_error notification for the same task execution (PART 17
// Suppression rule).
func (ml *Mailer) SendSSLRenewalFailed(domain, errMsg string, daysLeft int, nextRetry string) error {
	if !ml.CanSend() || !ml.config.Events.SSLRenewalFailed {
		return nil
	}
	vars := ml.baseVars()
	// The shared FQDN remains the public application host; the certificate
	// domain and expiry details are separate template variables.
	vars["certificate_domain"] = domain
	vars["error"] = errMsg
	vars["days_left"] = fmt.Sprintf("%d", daysLeft)
	vars["expires_in"] = fmt.Sprintf("%d days", daysLeft)
	vars["expiry_date"] = localizedformat.FormatDateInZone(time.Now().AddDate(0, 0, daysLeft), ml.lang(), localizedformat.ServerLocation())
	vars["next_retry"] = localizeEmailTimestamp(nextRetry, ml.lang())
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateSSLRenewalFailed, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendSchedulerError notifies admins that a scheduled task failed and has no
// dedicated failure notification of its own. Per AI.md PART 17 "Default
// Templates" → scheduler_error and its Suppression rule: fires only for
// tasks with no dedicated failure event; backup_failed and ssl_renewal_failed
// suppress it for their respective task executions.
func (ml *Mailer) SendSchedulerError(taskName, errMsg, nextRun string) error {
	if !ml.CanSend() || !ml.config.Events.SchedulerError {
		return nil
	}
	vars := ml.baseVars()
	vars["task_name"] = taskName
	vars["error"] = errMsg
	vars["next_run"] = nextRun
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateSchedulerError, ml.lang(), vars)
	if err != nil {
		return err
	}
	return ml.SendToAdmins(subject, body)
}

// SendTest sends a test email to a specific recipient (not the admin list).
// Per AI.md PART 17 "Send Test Email": the operator-facing test action (and
// the `{project_name} --maintenance email test` CLI command) targets a chosen recipient
// rather than every configured admin.
func (ml *Mailer) SendTest(to string) error {
	if to == "" {
		return fmt.Errorf("no recipient specified")
	}
	vars := ml.baseVars()
	vars["sent_at"] = vars["timestamp"]
	subject, body, err := NewEmailTemplate().RenderLocalized(TemplateTest, ml.lang(), vars)
	if err != nil {
		return err
	}
	// Send the test message once so the operator receives its actual SMTP result.
	if err := ml.SendNow(NewMessage([]string{to}, subject, body)); err != nil {
		slog.Error("Test email failed", "to", to, "template", string(TemplateTest), "err", err)
		return err
	}
	slog.Info("Test email sent", "to", to, "template", string(TemplateTest), "subject", subject)
	return nil
}

// SendTemplateTest renders templateType with the PART 17 preview sample data
// and sends it to a single recipient. Per AI.md PART 17 "Send Test Email":
// requires SMTP, uses sample data, subject prefixed `[TEST]`, and the send is
// logged. This is the service-layer entry point behind the operator's
// "Send Test" action for a specific template.
func (ml *Mailer) SendTemplateTest(to string, templateType TemplateType) error {
	if to == "" {
		return fmt.Errorf("no recipient specified")
	}
	if !ml.CanSend() {
		return fmt.Errorf("email features require SMTP configuration")
	}
	appName := ml.config.AppTitle
	if appName == "" {
		appName = i18n.TDefault("common.app_name")
	}
	subject, body, err := NewEmailTemplate().PreviewTemplateLocalized(templateType, ml.lang(), appName, ml.config.AppURL, ml.config.ReplyTo)
	if err != nil {
		return err
	}
	subject = "[TEST] " + subject
	if err := ml.SendNow(NewMessage([]string{to}, subject, body)); err != nil {
		slog.Error("Test email failed", "to", to, "template", string(templateType), "err", err)
		return err
	}
	slog.Info("Test email sent", "to", to, "template", string(templateType), "subject", subject)
	return nil
}

// TestConnection tests the SMTP connection
// Per AI.md PART 17: Connection test on startup
func (ml *Mailer) TestConnection() error {
	if ml == nil || ml.config == nil {
		return fmt.Errorf("email configuration is required")
	}
	ml.transportAvailable.Store(false)

	if ml.config.SMTP.Host == "" {
		return fmt.Errorf("SMTP host is not configured")
	}

	addr := net.JoinHostPort(ml.config.SMTP.Host, fmt.Sprintf("%d", ml.config.SMTP.Port))

	// Per AI.md PART 17: TLS mode handling
	tlsMode := strings.ToLower(ml.config.SMTP.TLS)
	useTLS := tlsMode == "tls" || tlsMode == "auto" && ml.config.SMTP.Port == 465
	useSTARTTLS := tlsMode == "starttls" || tlsMode == "auto" && !useTLS
	tlsEstablished := useTLS

	var conn net.Conn
	var err error

	if useTLS {
		tlsConfig := smtpTLSConfig(ml.config.SMTP.Host)
		conn, err = tlsDial("tcp", addr, tlsConfig)
	} else {
		conn, err = netDialTimeout("tcp", addr, 10*time.Second)
	}

	if err != nil {
		return fmt.Errorf("connection failed: %w", err)
	}
	defer closeutil.Close(conn)
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return fmt.Errorf("set SMTP test deadline: %w", err)
	}

	client, err := smtpNewClient(conn, ml.config.SMTP.Host)
	if err != nil {
		return fmt.Errorf("SMTP client creation failed: %w", err)
	}
	clientClosed := false
	defer func() {
		if !clientClosed {
			if err := client.Close(); err != nil {
				slog.Warn("failed to close SMTP client", "error", err)
			}
		}
	}()

	// Test STARTTLS if needed
	if useSTARTTLS && !useTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			tlsConfig := smtpTLSConfig(ml.config.SMTP.Host)
			if err := client.StartTLS(tlsConfig); err != nil {
				return fmt.Errorf("STARTTLS failed: %w", err)
			}
			tlsEstablished = true
		} else if tlsMode == "starttls" {
			return fmt.Errorf("SMTP server does not offer required STARTTLS")
		}
	}

	// Test authentication if credentials provided
	if ml.config.SMTP.Username != "" && ml.config.SMTP.Password != "" {
		if tlsMode == "auto" && !tlsEstablished {
			return fmt.Errorf("SMTP credentials require TLS, but the server did not offer it")
		}
		auth := smtp.PlainAuth("", ml.config.SMTP.Username, ml.config.SMTP.Password, ml.config.SMTP.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("authentication failed: %w", err)
		}
	}

	if err := client.Quit(); err != nil {
		return err
	}
	clientClosed = true
	ml.transportAvailable.Store(true)
	return nil
}

var detectSMTP = DetectSMTP

// AutoDetectSMTP fills the runtime SMTP host and port when host is empty.
// It returns false without error when no reachable relay is found.
func AutoDetectSMTP(cfg *config.ServerConfig, globalIPv4 ...string) (bool, error) {
	if cfg == nil {
		return false, fmt.Errorf("configuration is nil")
	}
	serverCfg := cfg.GetServerSettingsSnapshot()
	if serverCfg.Notifications.Email.SMTP.Host != "" {
		return true, nil
	}
	globalIP := ""
	if len(globalIPv4) > 0 {
		globalIP = globalIPv4[0]
	}
	detected := detectSMTP(serverCfg.FQDN, globalIP)
	if detected == nil {
		return false, nil
	}
	cfg.UpdateServerSettings(func(server *config.ServerSettings) {
		server.Notifications.Email.SMTP.Host = detected.Host
		server.Notifications.Email.SMTP.Port = detected.Port
		server.Notifications.Email.SMTP.TLS = "auto"
	})

	return true, nil
}

// BootstrapMailer detects a relay when none is configured, then verifies the
// configured relay before enabling email. A nil mailer with no error means no
// working SMTP server was found.
func BootstrapMailer(cfg *config.ServerConfig, globalIPv4 ...string) (*Mailer, bool, error) {
	if cfg == nil {
		return nil, false, nil
	}
	available, err := AutoDetectSMTP(cfg, globalIPv4...)
	if err != nil && !available {
		return nil, false, err
	}
	if !available {
		return nil, false, nil
	}
	mailer, ok := NewMailerFromConfig(cfg)
	if !ok || mailer == nil {
		return nil, false, nil
	}
	if err := mailer.TestConnection(); err != nil {
		return nil, false, err
	}
	return mailer, true, err
}

// DetectedSMTP represents a detected SMTP server
type DetectedSMTP struct {
	Host         string
	Port         int
	TLS          bool
	STARTTLS     bool
	AuthRequired bool
}

// DetectSMTP auto-detects SMTP servers on the local system.
// Per AI.md PART 17: SMTP auto-detection on first run.
// Probe order: 127.0.0.1 → Docker bridge gateway (172.17.0.1) → default gateway IP → fqdn → globalIPv4 → mail.fqdn → smtp.fqdn.
// fqdn and globalIPv4 are the server's configured FQDN and global IPv4 address; pass empty strings if unknown.
// Ports: 25, 465, 587.
func DetectSMTP(fqdn, globalIPv4 string) *DetectedSMTP {
	// Per AI.md PART 17: Hosts to check in priority order
	hosts := []string{"127.0.0.1", "172.17.0.1"}
	if gateway := getDefaultGateway(); gateway != "" {
		hosts = append(hosts, gateway)
	}

	if fqdn != "" {
		hosts = append(hosts, fqdn)
	}

	if globalIPv4 != "" {
		hosts = append(hosts, globalIPv4)
	}

	if fqdn != "" {
		hosts = append(hosts, "mail."+fqdn, "smtp."+fqdn)
	}

	ports := smtpProbePorts()

	for _, host := range hosts {
		for _, p := range ports {
			if detected := tryDetectSMTP(host, p.port, p.tls); detected != nil {
				detected.STARTTLS = p.starttls
				return detected
			}
		}
	}

	return nil
}

func smtpProbePorts() []struct {
	port     int
	tls      bool
	starttls bool
} {
	return []struct {
		port     int
		tls      bool
		starttls bool
	}{
		// Standard SMTP
		{25, false, true},
		// SMTPS (TLS)
		{465, true, false},
		// Submission with STARTTLS
		{587, false, true},
	}
}

// tryDetectSMTP attempts to connect to an SMTP server
func tryDetectSMTP(host string, port int, useTLS bool) *DetectedSMTP {
	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))

	var conn net.Conn
	var err error

	if useTLS {
		tlsConfig := smtpTLSConfig(host)
		conn, err = tlsDialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", addr, tlsConfig)
	} else {
		conn, err = netDialTimeout("tcp", addr, 2*time.Second)
	}

	if err != nil {
		return nil
	}
	defer closeutil.Close(conn)

	client, err := smtpNewClient(conn, host)
	if err != nil {
		return nil
	}
	defer func() {
		if err := client.Close(); err != nil {
			slog.Warn("failed to close SMTP client", "error", err)
		}
	}()

	// Probe using the same connection policy as regular delivery.
	hasSTARTTLS := false
	if !useTLS {
		hasSTARTTLS, _ = client.Extension("STARTTLS")
		if hasSTARTTLS {
			if err := client.StartTLS(smtpTLSConfig(host)); err != nil {
				return nil
			}
		}
	}

	// Check if AUTH is required
	hasAuth, _ := client.Extension("AUTH")

	if err := client.Quit(); err != nil {
		slog.Warn("failed to close SMTP session", "error", err)
	}

	return &DetectedSMTP{
		Host:         host,
		Port:         port,
		TLS:          useTLS,
		STARTTLS:     hasSTARTTLS,
		AuthRequired: hasAuth,
	}
}

// DetectAndConfigure detects SMTP and returns a configured EmailConfig.
// Per AI.md PART 17: SMTP auto-detection on first run.
// fqdn and globalIPv4 are passed to DetectSMTP for extended host probing; pass empty strings if unknown.
func DetectAndConfigure(fqdn, globalIPv4 string) *EmailConfig {
	detected := DetectSMTP(fqdn, globalIPv4)
	if detected == nil {
		return DefaultEmailConfig()
	}

	return &EmailConfig{
		Enabled: true,
		SMTP: SMTPConfig{
			Host: detected.Host,
			Port: detected.Port,
			TLS:  "auto",
		},
		// Per AI.md PART 17: From defaults (set at runtime with app_name/fqdn)
		From:        FromConfig{},
		AdminEmails: []string{},
	}
}

// IsLocalSMTPAvailable checks if a local SMTP server is available
func IsLocalSMTPAvailable() bool {
	return DetectSMTP("", "") != nil
}

// defaultMailer holds the process-wide mailer used by the package-level
// Notify* helpers, so that call sites which detect an operator event (rate
// limiting, authentication failure, blocklist hit) do not have to thread a
// *Mailer through their own construction.
var defaultMailer atomic.Pointer[Mailer]

// SetDefaultMailer registers the process-wide mailer used by the package-level
// Notify* helpers. Passing nil clears it, which makes every helper log-only.
func SetDefaultMailer(ml *Mailer) {
	defaultMailer.Store(ml)
}

// DefaultMailer returns the process-wide mailer registered with
// SetDefaultMailer, or nil when none has been registered.
func DefaultMailer() *Mailer {
	return defaultMailer.Load()
}

// NotifySecurityAlert records a security event and emails the operator when
// SMTP is available. Optional security alerts honor `events.security_alert`;
// request-flood alerts use the fixed Abuse Detection event and always send
// when SMTP is available. Delivery errors are logged without changing the
// guarded request's response.
//
// Call sites are the abuse-detection points named in the PART 17 Operator
// Notifications matrix, including request-flood auto-blocks and IP blocks.
func NotifySecurityAlert(event, ip, details string) {
	if event == SecurityAlertAbuseDetection {
		slog.Warn("Abuse detected", "event", event, "ip", ip, "details", details)
	} else if event == "ip_blocked" {
		slog.Warn("IP blocked", "event", event, "ip", ip, "details", details)
	} else {
		slog.Error("Security alert", "event", event, "ip", ip, "details", details)
	}
	ml := DefaultMailer()
	if ml == nil {
		return
	}
	if err := ml.SendSecurityAlert(event, ip, details); err != nil {
		slog.Error("Security alert email failed", "event", event, "err", err)
	}
}

// NotifySchedulerError records a scheduled task failure and emails the
// operator when SMTP is available. Per AI.md PART 17 "Suppression",
// callers must NOT invoke this for a backup or SSL renewal task that already
// emitted backup_failed or ssl_renewal_failed for the same execution.
func NotifySchedulerError(taskName, errMsg, nextRun string) {
	slog.Error("Scheduled task failed", "task", taskName, "err", errMsg, "next_run", nextRun)
	ml := DefaultMailer()
	if ml == nil {
		return
	}
	if err := ml.SendSchedulerError(taskName, errMsg, nextRun); err != nil {
		slog.Error("Scheduler error email failed", "task", taskName, "err", err)
	}
}
