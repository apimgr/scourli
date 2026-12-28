package logging

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const remoteRetryCount = 4

var remoteShutdownTimeout = 10 * time.Second

var (
	remoteDroppedLoki    atomic.Uint64
	remoteDroppedSyslog  atomic.Uint64
	remoteLokiWarnAt     atomic.Int64
	remoteSyslogWarnAt   atomic.Int64
	credentialPattern    = regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*(?:bearer\s+)?|\bbearer\s+|\b(?:token|password|secret|api[_-]?key|client[_-]?secret)\b\s*[=:]\s*)([^\s,;]+)`)
	urlCredentialPattern = regexp.MustCompile(`(?i)(https?://)[^/@\s:]+(?::[^/@\s]*)?@`)
)

// LokiRemoteOptions configures the asynchronous Loki sink.
type LokiRemoteOptions struct {
	Enabled       bool
	ForwardDebug  bool
	PushURL       string
	TenantID      string
	AuthType      string
	BearerToken   string
	Username      string
	Password      string
	Service       string
	Environment   string
	BatchSize     int
	FlushInterval time.Duration
	QueueCapacity int
}

// SyslogRemoteOptions configures the asynchronous remote syslog sink.
type SyslogRemoteOptions struct {
	Enabled      bool
	ForwardDebug bool
	Address      string
	Transport    string
	AppName      string
	Facility     string
	VerifyPeer   bool
	CAFile       string
	ClientCert   string
	ClientKey    string
	ConfigDir    string
}

// RemoteOptions contains remote logging configuration and secret values that
// must be removed from event text before it leaves the process.
type RemoteOptions struct {
	Loki    LokiRemoteOptions
	Syslog  SyslogRemoteOptions
	Secrets []string
}

type remoteEvent struct {
	kind      string
	level     string
	timestamp time.Time
	line      string
}

// RemoteDispatcher sends selected log events to bounded asynchronous sinks.
type RemoteDispatcher struct {
	mu                  sync.RWMutex
	statusMu            sync.RWMutex
	closed              bool
	options             RemoteOptions
	secrets             []string
	loki                chan remoteEvent
	syslog              chan remoteEvent
	workers             sync.WaitGroup
	lokiPending         atomic.Int64
	ctx                 context.Context
	cancel              context.CancelFunc
	shutdown            sync.Once
	done                chan struct{}
	client              *http.Client
	tlsConfig           *tls.Config
	hostname            string
	lokiState           string
	lokiLastSuccess     *time.Time
	lokiLastFailureCode *string
}

// NewRemoteDispatcher validates configuration and starts the enabled workers.
func NewRemoteDispatcher(options RemoteOptions) (*RemoteDispatcher, error) {
	ctx, cancel := context.WithCancel(context.Background())
	dispatcher := &RemoteDispatcher{options: options, ctx: ctx, cancel: cancel, done: make(chan struct{}), lokiState: "disabled"}
	for _, secret := range options.Secrets {
		if secret != "" {
			dispatcher.secrets = append(dispatcher.secrets, secret)
		}
	}
	dispatcher.hostname, _ = os.Hostname()
	if dispatcher.hostname == "" {
		dispatcher.hostname = "localhost"
	}
	if options.Loki.Enabled {
		if err := validateLokiOptions(options.Loki); err != nil {
			cancel()
			return nil, err
		}
	}
	if options.Syslog.Enabled {
		if err := dispatcher.prepareSyslog(); err != nil {
			cancel()
			return nil, err
		}
	}
	if options.Loki.Enabled {
		dispatcher.lokiState = "idle"
		dispatcher.loki = make(chan remoteEvent, options.Loki.QueueCapacity)
		dispatcher.client = &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		dispatcher.workers.Add(1)
	}
	if options.Syslog.Enabled {
		dispatcher.syslog = make(chan remoteEvent, 10000)
		dispatcher.workers.Add(1)
	}
	go func() {
		dispatcher.workers.Wait()
		close(dispatcher.done)
	}()
	if options.Loki.Enabled {
		go dispatcher.runLoki()
	}
	if options.Syslog.Enabled {
		go dispatcher.runSyslog()
	}
	return dispatcher, nil
}

func validateLokiOptions(options LokiRemoteOptions) error {
	parsed, err := url.ParseRequestURI(options.PushURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("remote Loki push_url must be an absolute HTTP(S) URL")
	}
	if !strings.HasSuffix(strings.TrimRight(parsed.Path, "/"), "/loki/api/v1/push") {
		return errors.New("remote Loki push_url must end in /loki/api/v1/push")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("remote Loki push_url must not contain credentials, query parameters, or a fragment")
	}
	if options.QueueCapacity < 1 || options.BatchSize < 1 || options.BatchSize > options.QueueCapacity || options.FlushInterval <= 0 || options.Service == "" {
		return errors.New("remote Loki requires valid queue_capacity, batch_size, flush_interval, and labels.service")
	}
	switch options.AuthType {
	case "", "none":
	case "bearer":
		if options.BearerToken == "" {
			return errors.New("remote Loki bearer authentication requires bearer_token")
		}
	case "basic":
		if options.Username == "" || options.Password == "" {
			return errors.New("remote Loki Basic authentication requires username and password")
		}
	default:
		return errors.New("remote Loki auth.type must be none, bearer, or basic")
	}
	return nil
}

func (d *RemoteDispatcher) prepareSyslog() error {
	options := d.options.Syslog
	if strings.TrimSpace(options.Address) == "" {
		return errors.New("remote syslog address must not be empty")
	}
	transport := strings.ToLower(options.Transport)
	if transport == "" {
		transport = "udp"
	}
	d.options.Syslog.Transport = transport
	options.Transport = transport
	if transport != "udp" && transport != "tcp" && transport != "tls" {
		return errors.New("remote syslog transport must be udp, tcp, or tls")
	}
	address := strings.TrimSpace(options.Address)
	if filepath.IsAbs(address) {
		if transport == "tls" {
			return errors.New("remote syslog TLS does not support Unix socket paths")
		}
		if address != filepath.Clean(address) || strings.ContainsRune(address, 0) {
			return errors.New("remote syslog Unix socket path must be clean and absolute")
		}
		d.options.Syslog.Address = address
		options.Address = address
	} else {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			port := "514"
			if transport == "tls" {
				port = "6514"
			}
			host = strings.Trim(address, "[]")
			if host == "" || strings.ContainsAny(host, "/\\@ \t\r\n") || strings.Contains(host, "://") {
				return errors.New("remote syslog address host must not be empty")
			}
			d.options.Syslog.Address = net.JoinHostPort(host, port)
			options.Address = d.options.Syslog.Address
		} else {
			portNumber, parseErr := strconv.Atoi(port)
			if host == "" || parseErr != nil || portNumber < 1 || portNumber > 65535 {
				return errors.New("remote syslog address must use a valid host and port")
			}
			d.options.Syslog.Address = address
			options.Address = address
		}
	}
	if _, err := formatRFC5424(options.Facility, "info", "localhost", options.AppName, time.Now(), ""); err != nil {
		return fmt.Errorf("invalid remote syslog settings: %w", err)
	}
	if transport != "tls" {
		return nil
	}
	if options.ConfigDir == "" {
		return errors.New("remote syslog TLS requires a config directory")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: hostFromAddress(options.Address)}
	if options.VerifyPeer {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if options.CAFile != "" {
			contents, readErr := readSSLReference(options.ConfigDir, options.CAFile)
			if readErr != nil {
				return fmt.Errorf("read remote syslog CA file: %w", readErr)
			}
			if !pool.AppendCertsFromPEM(contents) {
				return errors.New("remote syslog CA file contains no certificates")
			}
		}
		tlsConfig.RootCAs = pool
	} else {
		// Insecure verification is honored only when explicitly configured.
		tlsConfig.InsecureSkipVerify = true
	}
	if options.ClientCert != "" || options.ClientKey != "" {
		if options.ClientCert == "" || options.ClientKey == "" {
			return errors.New("remote syslog mutual TLS requires both client_cert_file and client_key_file")
		}
		certPEM, err := readSSLReference(options.ConfigDir, options.ClientCert)
		if err != nil {
			return fmt.Errorf("read remote syslog client certificate: %w", err)
		}
		keyPEM, err := readSyslogClientKey(options.ConfigDir, options.ClientKey)
		if err != nil {
			return fmt.Errorf("read remote syslog client key: %w", err)
		}
		certificate, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return fmt.Errorf("load remote syslog client identity: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{certificate}
	}
	d.tlsConfig = tlsConfig
	return nil
}

func readSSLReference(configDir, reference string) ([]byte, error) {
	if !filepath.IsLocal(reference) {
		return nil, errors.New("TLS file path must be relative to config_dir/ssl")
	}
	sslRoot := filepath.Join(configDir, "ssl")
	rootResolved, err := filepath.EvalSymlinks(sslRoot)
	if err != nil {
		return nil, err
	}
	pathResolved, err := filepath.EvalSymlinks(filepath.Join(sslRoot, filepath.Clean(reference)))
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(rootResolved, pathResolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) || filepath.IsAbs(relative) {
		return nil, errors.New("TLS file resolves outside config_dir/ssl")
	}
	return os.ReadFile(pathResolved)
}

func readSyslogClientKey(configDir, reference string) ([]byte, error) {
	contents, err := readSSLReference(configDir, reference)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(configDir, "ssl", filepath.Clean(reference))
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("remote syslog client key must have mode 0600 or stricter")
	}
	return contents, nil
}

func hostFromAddress(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ""
	}
	return strings.Trim(host, "[]")
}

// Enqueue offers a log line to each enabled sink without blocking the caller.
func (d *RemoteDispatcher) Enqueue(kind, level string, timestamp time.Time, line string) {
	if d == nil || (d.loki == nil && d.syslog == nil) {
		return
	}
	kind = strings.ToLower(kind)
	switch kind {
	case "access", "server", "error", "audit", "security", "debug":
	default:
		return
	}
	if timestamp.IsZero() {
		timestamp = time.Now().UTC()
	}
	event := remoteEvent{kind: kind, level: strings.ToLower(level), timestamp: timestamp.UTC(), line: d.redact(line)}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return
	}
	if d.loki != nil && (kind != "debug" || d.options.Loki.ForwardDebug) {
		d.lokiPending.Add(1)
		select {
		case d.loki <- event:
		default:
			d.lokiPending.Add(-1)
			dropRemoteEvent("loki")
		}
	}
	if d.syslog != nil && (kind != "debug" || d.options.Syslog.ForwardDebug) {
		select {
		case d.syslog <- event:
		default:
			dropRemoteEvent("syslog")
		}
	}
}

func (d *RemoteDispatcher) redact(line string) string {
	line = credentialPattern.ReplaceAllString(line, `${1}[redacted]`)
	line = urlCredentialPattern.ReplaceAllString(line, `${1}[redacted]@`)
	for _, secret := range d.secrets {
		line = strings.ReplaceAll(line, secret, "[redacted]")
	}
	return strings.Map(func(character rune) rune {
		if character == '\n' || character == '\r' || character == '\t' || character >= 0x20 {
			return character
		}
		return ' '
	}, line)
}

func dropRemoteEvent(sink string) {
	dropRemoteEvents(sink, 1)
}

func dropRemoteEvents(sink string, count uint64) {
	if count == 0 {
		return
	}
	var counter *atomic.Uint64
	var lastWarning *atomic.Int64
	if sink == "loki" {
		counter = &remoteDroppedLoki
		lastWarning = &remoteLokiWarnAt
	} else {
		counter = &remoteDroppedSyslog
		lastWarning = &remoteSyslogWarnAt
	}
	total := counter.Add(count)
	now := time.Now().UnixNano()
	previous := lastWarning.Load()
	if now-previous >= int64(time.Minute) && lastWarning.CompareAndSwap(previous, now) {
		log.Printf("remote %s log events dropped (total=%d)", sink, total)
	}
}

// RemoteDroppedEvents returns the total count of dropped events for a sink.
func RemoteDroppedEvents(sink string) uint64 {
	if sink == "loki" {
		return remoteDroppedLoki.Load()
	}
	if sink == "syslog" {
		return remoteDroppedSyslog.Load()
	}
	return 0
}

type lokiPushRequest struct {
	Streams []lokiStream `json:"streams"`
}

type lokiStream struct {
	Stream map[string]string `json:"stream"`
	Values [][]string        `json:"values"`
}

func (d *RemoteDispatcher) runLoki() {
	defer d.workers.Done()
	ticker := time.NewTicker(d.options.Loki.FlushInterval)
	defer ticker.Stop()
	batch := make([]remoteEvent, 0, d.options.Loki.BatchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		d.setLokiSending()
		if err := d.sendLoki(d.ctx, batch); err != nil && d.ctx.Err() == nil {
			d.setLokiFailure(lokiFailureCode(err))
			log.Printf("remote Loki delivery failed after retries: %v", err)
		} else if d.ctx.Err() != nil {
			dropRemoteEvents("loki", uint64(len(batch)))
		} else {
			d.setLokiSuccess(time.Now().UTC())
		}
		d.lokiPending.Add(-int64(len(batch)))
		batch = batch[:0]
	}
	for {
		select {
		case event, ok := <-d.loki:
			if !ok {
				flush()
				if d.ctx.Err() != nil {
					dropRemoteEvents("loki", uint64(len(d.loki)))
					d.lokiPending.Add(-int64(len(d.loki)))
				}
				return
			}
			if len(batch) > 0 && (event.level != batch[0].level || event.kind != batch[0].kind) {
				flush()
			}
			batch = append(batch, event)
			if len(batch) >= d.options.Loki.BatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-d.ctx.Done():
			if len(batch) > 0 {
				dropRemoteEvents("loki", uint64(len(batch)))
				d.lokiPending.Add(-int64(len(batch)))
			}
			dropRemoteEvents("loki", uint64(len(d.loki)))
			d.lokiPending.Add(-int64(len(d.loki)))
			return
		}
	}
}

type LokiDeliveryStatus struct {
	Enabled         bool       `json:"enabled"`
	State           string     `json:"state"`
	QueueDepth      int        `json:"queue_depth"`
	LastSuccessAt   *time.Time `json:"last_success_at"`
	LastFailureCode *string    `json:"last_failure_code"`
}

func (d *RemoteDispatcher) LokiStatus() LokiDeliveryStatus {
	if d == nil || !d.options.Loki.Enabled {
		return LokiDeliveryStatus{Enabled: false, State: "disabled", QueueDepth: 0}
	}
	d.statusMu.RLock()
	defer d.statusMu.RUnlock()
	return LokiDeliveryStatus{
		Enabled: true, State: d.lokiState, QueueDepth: int(d.lokiPending.Load()),
		LastSuccessAt: cloneTime(d.lokiLastSuccess), LastFailureCode: cloneString(d.lokiLastFailureCode),
	}
}

func (d *RemoteDispatcher) setLokiSending() {
	d.statusMu.Lock()
	d.lokiState = "sending"
	d.statusMu.Unlock()
}

func (d *RemoteDispatcher) setLokiSuccess(timestamp time.Time) {
	d.statusMu.Lock()
	d.lokiState = "idle"
	d.lokiLastSuccess = &timestamp
	d.statusMu.Unlock()
}

func (d *RemoteDispatcher) setLokiFailure(code string) {
	d.statusMu.Lock()
	d.lokiState = "error"
	d.lokiLastFailureCode = &code
	d.statusMu.Unlock()
}

func cloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

type lokiDeliveryError struct {
	code string
	err  error
}

func (e lokiDeliveryError) Error() string { return e.err.Error() }
func (e lokiDeliveryError) Unwrap() error { return e.err }

func lokiFailureCode(err error) string {
	var deliveryError lokiDeliveryError
	if errors.As(err, &deliveryError) {
		return deliveryError.code
	}
	return "delivery_error"
}

func (d *RemoteDispatcher) sendLoki(ctx context.Context, events []remoteEvent) error {
	values := make([][]string, 0, len(events))
	level := events[0].level
	for _, event := range events {
		values = append(values, []string{strconv.FormatInt(event.timestamp.UnixNano(), 10), event.line})
	}
	labels := map[string]string{"service": d.options.Loki.Service}
	labels["kind"] = events[0].kind
	if d.options.Loki.Environment != "" {
		labels["environment"] = d.options.Loki.Environment
	}
	if level != "" {
		labels["level"] = level
	}
	body, err := json.Marshal(lokiPushRequest{Streams: []lokiStream{{Stream: labels, Values: values}}})
	if err != nil {
		return err
	}
	for attempt := 0; attempt < remoteRetryCount; attempt++ {
		request, requestErr := requestid.NewRequestWithContext(ctx, http.MethodPost, d.options.Loki.PushURL, bytes.NewReader(body))
		if requestErr != nil {
			return requestErr
		}
		request.Header.Set("Content-Type", "application/json")
		if d.options.Loki.TenantID != "" {
			request.Header.Set("X-Scope-OrgID", d.options.Loki.TenantID)
		}
		switch d.options.Loki.AuthType {
		case "bearer":
			request.Header.Set("Authorization", "Bearer "+d.options.Loki.BearerToken)
		case "basic":
			request.SetBasicAuth(d.options.Loki.Username, d.options.Loki.Password)
		}
		response, requestErr := d.client.Do(request)
		if requestErr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
			_ = response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				return nil
			}
			requestErr = lokiDeliveryError{code: "http_error", err: fmt.Errorf("HTTP status %d", response.StatusCode)}
			if response.StatusCode < 500 && response.StatusCode != http.StatusTooManyRequests {
				return requestErr
			}
		}
		if attempt+1 < remoteRetryCount {
			if !waitRemoteBackoff(ctx, attempt) {
				return ctx.Err()
			}
		}
	}
	return errors.New("remote Loki delivery exhausted retries")
}

func (d *RemoteDispatcher) runSyslog() {
	defer d.workers.Done()
	for {
		select {
		case event, ok := <-d.syslog:
			if !ok {
				return
			}
			if err := d.sendSyslog(event); err != nil && d.ctx.Err() != nil {
				dropRemoteEvents("syslog", 1)
			} else if err != nil {
				log.Printf("remote syslog delivery failed after retries: %v", err)
			}
		case <-d.ctx.Done():
			dropRemoteEvents("syslog", uint64(len(d.syslog)))
			return
		}
	}
}

func (d *RemoteDispatcher) sendSyslog(event remoteEvent) error {
	options := d.options.Syslog
	protocol := options.Transport
	if protocol == "tls" {
		protocol = "tcp"
	} else if filepath.IsAbs(options.Address) {
		if protocol == "udp" {
			protocol = "unixgram"
		} else {
			protocol = "unix"
		}
	}
	message, err := formatRFC5424(options.Facility, event.level, d.hostname, options.AppName, event.timestamp, event.line)
	if err != nil {
		return err
	}
	if options.Transport == "tcp" || options.Transport == "tls" {
		message = strconv.Itoa(len(message)) + " " + message
	}
	for attempt := 0; attempt < remoteRetryCount; attempt++ {
		ctx, cancel := context.WithTimeout(d.ctx, 5*time.Second)
		var connection net.Conn
		if options.Transport == "tls" {
			connection, err = (&tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: d.tlsConfig}).DialContext(ctx, "tcp", options.Address)
		} else {
			connection, err = (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, protocol, options.Address)
		}
		if err == nil {
			stopClose := context.AfterFunc(ctx, func() { _ = connection.Close() })
			_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
			_, err = connection.Write([]byte(message))
			stopClose()
			_ = connection.Close()
		}
		cancel()
		if err == nil {
			return nil
		}
		if attempt+1 < remoteRetryCount {
			if !waitRemoteBackoff(d.ctx, attempt) {
				return d.ctx.Err()
			}
		}
	}
	return errors.New("remote syslog delivery exhausted retries")
}

func formatRFC5424(facility, level, hostname, appName string, timestamp time.Time, message string) (string, error) {
	facilities := map[string]int{"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4, "syslog": 5, "lpr": 6, "news": 7, "uucp": 8, "cron": 9, "authpriv": 10, "ftp": 11, "local0": 16, "local1": 17, "local2": 18, "local3": 19, "local4": 20, "local5": 21, "local6": 22, "local7": 23}
	facilityNumber, ok := facilities[strings.ToLower(facility)]
	if !ok {
		return "", fmt.Errorf("invalid remote syslog facility %q", facility)
	}
	severities := map[string]int{"emergency": 0, "emerg": 0, "alert": 1, "critical": 2, "crit": 2, "error": 3, "err": 3, "warning": 4, "warn": 4, "notice": 5, "informational": 6, "info": 6, "debug": 7, "trace": 7, "fatal": 2}
	severity, ok := severities[strings.ToLower(level)]
	if !ok {
		severity = 6
	}
	for _, value := range []string{hostname, appName} {
		if value == "" || strings.ContainsAny(value, " <>\r\n\t") {
			return "", errors.New("remote syslog hostname and app_name must be valid RFC 5424 tokens")
		}
	}
	message = strings.Map(func(character rune) rune {
		if character >= 0x20 {
			return character
		}
		return ' '
	}, message)
	return fmt.Sprintf("<%d>1 %s %s %s %d SEARCH - %s", facilityNumber*8+severity, timestamp.UTC().Format(time.RFC3339Nano), hostname, appName, os.Getpid(), message), nil
}

func remoteBackoff(attempt int) time.Duration {
	return 100 * time.Millisecond * time.Duration(1<<attempt)
}

func waitRemoteBackoff(ctx context.Context, attempt int) bool {
	timer := time.NewTimer(remoteBackoff(attempt))
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// Close stops accepting events, drains the bounded queues and closes workers.
func (d *RemoteDispatcher) Close() {
	if d == nil {
		return
	}
	d.shutdown.Do(func() {
		d.mu.Lock()
		d.closed = true
		if d.loki != nil {
			close(d.loki)
		}
		if d.syslog != nil {
			close(d.syslog)
		}
		d.mu.Unlock()
	})
	timer := time.NewTimer(remoteShutdownTimeout)
	defer timer.Stop()
	select {
	case <-d.done:
		d.cancel()
		return
	case <-timer.C:
		d.cancel()
		<-d.done
		log.Printf("remote log delivery shutdown deadline reached; queued events were dropped")
	}
}
