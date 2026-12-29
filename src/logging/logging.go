package logging

import (
	"bufio"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
)

// Testable variables for error path testing
var (
	osHostname      = os.Hostname
	auditFileSync   = func(file *os.File) error { return file.Sync() }
	consoleOutputMu sync.Mutex
)

// WithConsoleOutputLock keeps a multi-line console write contiguous with
// respect to server log records written to stdout.
func WithConsoleOutputLock(write func()) {
	consoleOutputMu.Lock()
	defer consoleOutputMu.Unlock()
	write()
}

// LogType represents different log types
type LogType string

const (
	LogTypeAccess   LogType = "access"
	LogTypeServer   LogType = "server"
	LogTypeError    LogType = "error"
	LogTypeApp      LogType = "app"
	LogTypeAuth     LogType = "auth"
	LogTypeSecurity LogType = "security"
	LogTypeAudit    LogType = "audit"
	LogTypeDebug    LogType = "debug"
)

// Manager manages all log types
type Manager struct {
	logDir        string
	remote        *RemoteDispatcher
	access        *AccessLogger
	server        *ServerLogger
	errorLog      *ErrorLogger
	app           *AppLogger
	auth          *AuthLogger
	security      *SecurityLogger
	audit         *AuditLogger
	debug         *DebugLogger
	rotationMu    sync.Mutex
	rotationRunMu sync.Mutex
	rotation      []RotationPolicy
	lastRotation  map[string]string
	watcherStop   chan struct{}
	watcherDone   chan struct{}
}

// RotationPolicy applies retention and gzip compression to one rotated log.
type RotationPolicy struct {
	Kind     string
	Path     string
	Rotate   string
	Keep     string
	Compress bool
	Audit    bool
}

// ConfigureRotation installs policies for every local log file.
func (m *Manager) ConfigureRotation(policies []RotationPolicy) error {
	for _, policy := range policies {
		if strings.TrimSpace(policy.Path) == "" {
			return errors.New("log rotation policy path is empty")
		}
		if _, _, err := logRotationDue(policy.Path, policy.Rotate, time.Now().UTC(), ""); err != nil {
			return fmt.Errorf("invalid rotation for %s: %w", filepath.Base(policy.Path), err)
		}
		if _, err := AuditRetentionPolicyFromKeep(policy.Keep); err != nil {
			return fmt.Errorf("invalid retention for %s: %w", filepath.Base(policy.Path), err)
		}
	}
	for _, policy := range policies {
		if _, err := rotationSize(policy.Rotate); err != nil {
			return fmt.Errorf("invalid rotation for %s: %w", filepath.Base(policy.Path), err)
		}
	}
	m.rotationMu.Lock()
	m.rotation = append([]RotationPolicy(nil), policies...)
	if m.lastRotation == nil {
		m.lastRotation = make(map[string]string)
	}
	hasSizeTrigger := false
	for _, policy := range m.rotation {
		size, err := rotationSize(policy.Rotate)
		if err == nil && size > 0 {
			hasSizeTrigger = true
			break
		}
	}
	var stop, done chan struct{}
	if hasSizeTrigger && m.watcherStop == nil {
		m.watcherStop = make(chan struct{})
		m.watcherDone = make(chan struct{})
		go m.watchRotationSizes(m.watcherStop, m.watcherDone)
	} else if !hasSizeTrigger && m.watcherStop != nil {
		stop, done = m.watcherStop, m.watcherDone
		m.watcherStop, m.watcherDone = nil, nil
	}
	m.rotationMu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	return nil
}

// NewManager creates a new logging manager
func NewManager(logDir string) *Manager {
	return NewManagerWithAuditFilename(logDir, "audit.log")
}

// NewManagerWithAuditFilename creates a logging manager with the configured
// audit filename while keeping every other log filename fixed.
func NewManagerWithAuditFilename(logDir, auditFilename string) *Manager {
	if logDir == "" {
		logDir = "/data/logs/scourli"
	}
	if auditFilename == "" {
		auditFilename = "audit.log"
	}

	// Ensure log directory exists
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		log.Printf("create logging directory %s: %v", logDir, err)
	}

	m := &Manager{
		logDir: logDir,
	}

	m.access = NewAccessLogger(filepath.Join(logDir, "access.log"))
	m.server = NewServerLogger(filepath.Join(logDir, "server.log"))
	m.errorLog = NewErrorLogger(filepath.Join(logDir, "error.log"))
	m.app = NewAppLogger(filepath.Join(logDir, "app.log"))
	m.auth = NewAuthLogger(filepath.Join(logDir, "auth.log"))
	m.security = NewSecurityLogger(filepath.Join(logDir, "security.log"))
	m.audit = NewAuditLogger(filepath.Join(logDir, auditFilename))
	m.debug = NewDebugLogger(filepath.Join(logDir, "debug.log"))

	return m
}

// ConfigureRemote starts the configured remote log sinks and attaches them to
// the eligible local loggers.
func (m *Manager) ConfigureRemote(options RemoteOptions) error {
	dispatcher, err := NewRemoteDispatcher(options)
	if err != nil {
		return err
	}
	m.remote = dispatcher
	m.access.remote = dispatcher
	m.server.remote = dispatcher
	m.errorLog.remote = dispatcher
	m.security.remote = dispatcher
	m.audit.remote = dispatcher
	if options.Loki.ForwardDebug || options.Syslog.ForwardDebug {
		m.debug.remote = dispatcher
	}
	return nil
}

func (m *Manager) LokiStatus() LokiDeliveryStatus {
	if m == nil || m.remote == nil {
		return LokiDeliveryStatus{Enabled: false, State: "disabled", QueueDepth: 0}
	}
	return m.remote.LokiStatus()
}

func reportLoggingError(operation string, err error) {
	if err != nil {
		log.Printf("logging %s: %v", operation, err)
	}
}

// Access returns the access logger
// LogDir returns the directory this manager writes its log files into.
func (m *Manager) LogDir() string {
	return m.logDir
}

func (m *Manager) Access() *AccessLogger {
	return m.access
}

// Server returns the server logger
func (m *Manager) Server() *ServerLogger {
	return m.server
}

// Error returns the error logger
func (m *Manager) Error() *ErrorLogger {
	return m.errorLog
}

// App returns the app logger
func (m *Manager) App() *AppLogger {
	return m.app
}

// Auth returns the auth logger
func (m *Manager) Auth() *AuthLogger {
	return m.auth
}

// Security returns the security logger
func (m *Manager) Security() *SecurityLogger {
	return m.security
}

// Audit returns the audit logger
func (m *Manager) Audit() *AuditLogger {
	return m.audit
}

// Debug returns the debug logger
func (m *Manager) Debug() *DebugLogger {
	return m.debug
}

// Close closes all loggers
func (m *Manager) Close() error {
	m.stopRotationSizeWatcher()
	var errs []error
	if err := m.access.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := m.server.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := m.errorLog.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := m.app.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := m.auth.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := m.security.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := m.audit.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := m.debug.Close(); err != nil {
		errs = append(errs, err)
	}
	if m.remote != nil {
		m.remote.Close()
	}
	if len(errs) > 0 {
		return fmt.Errorf("errors closing loggers: %v", errs)
	}
	return nil
}

// RotateAll rotates all log files
func (m *Manager) RotateAll() error {
	m.rotationRunMu.Lock()
	defer m.rotationRunMu.Unlock()
	var errs []error
	m.rotationMu.Lock()
	policies := append([]RotationPolicy(nil), m.rotation...)
	lastRotation := make(map[string]string, len(m.lastRotation))
	for path, period := range m.lastRotation {
		lastRotation[path] = period
	}
	m.rotationMu.Unlock()
	if len(policies) > 0 {
		now := time.Now().UTC()
		for _, policy := range policies {
			due, period, err := logRotationDue(policy.Path, policy.Rotate, now, lastRotation[policy.Path])
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if due {
				if err := m.rotateLog(policy.Kind); err != nil {
					errs = append(errs, err)
				} else if period != "" {
					lastRotation[policy.Path] = period
					m.rotationMu.Lock()
					m.lastRotation[policy.Path] = period
					m.rotationMu.Unlock()
				}
			}
			if err := applyRotationPolicy(policy); err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("errors rotating logs: %v", errs)
		}
		return nil
	}
	if err := m.access.Rotate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.server.Rotate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.errorLog.Rotate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.app.Rotate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.auth.Rotate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.security.Rotate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.audit.Rotate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.debug.Rotate(); err != nil {
		errs = append(errs, err)
	}
	for _, policy := range m.rotation {
		if err := applyRotationPolicy(policy); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("errors rotating logs: %v", errs)
	}
	return nil
}

func (m *Manager) watchRotationSizes(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if err := m.rotateSizeDue(); err != nil {
				reportLoggingError("size-triggered rotation", err)
			}
		}
	}
}

func (m *Manager) stopRotationSizeWatcher() {
	m.rotationMu.Lock()
	stop, done := m.watcherStop, m.watcherDone
	m.watcherStop, m.watcherDone = nil, nil
	m.rotationMu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
}

func (m *Manager) rotateSizeDue() error {
	m.rotationRunMu.Lock()
	defer m.rotationRunMu.Unlock()
	m.rotationMu.Lock()
	policies := append([]RotationPolicy(nil), m.rotation...)
	m.rotationMu.Unlock()
	var errs []error
	for _, policy := range policies {
		threshold, err := rotationSize(policy.Rotate)
		if err != nil || threshold == 0 {
			continue
		}
		info, err := os.Stat(policy.Path)
		if errors.Is(err, os.ErrNotExist) || err == nil && info.Size() < threshold {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("stat %s for size rotation: %w", filepath.Base(policy.Path), err))
			continue
		}
		_, period, _ := logRotationDue(policy.Path, policy.Rotate, time.Now().UTC(), "")
		if err := m.rotateLog(policy.Kind); err != nil {
			errs = append(errs, err)
			continue
		}
		if period != "" {
			m.rotationMu.Lock()
			m.lastRotation[policy.Path] = period
			m.rotationMu.Unlock()
		}
		if err := applyRotationPolicy(policy); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("errors rotating oversized logs: %v", errs)
	}
	return nil
}

func rotationSize(value string) (int64, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || value == "never" {
		return 0, nil
	}
	parts := strings.Split(value, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "daily" || part == "weekly" || part == "monthly" || part == "yearly" {
			continue
		}
		return parseLogRotationSize(part)
	}
	return 0, nil
}

func (m *Manager) rotateLog(kind string) error {
	switch kind {
	case "access":
		return m.access.Rotate()
	case "server":
		return m.server.Rotate()
	case "error":
		return m.errorLog.Rotate()
	case "app":
		return m.app.Rotate()
	case "auth":
		return m.auth.Rotate()
	case "security":
		return m.security.Rotate()
	case "audit":
		return m.audit.Rotate()
	case "debug":
		return m.debug.Rotate()
	default:
		return fmt.Errorf("unknown log rotation kind %q", kind)
	}
}

func logRotationDue(path, value string, now time.Time, lastPeriod string) (bool, string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return false, "", errors.New("log rotation value is empty")
	}
	if value == "never" {
		return false, "", nil
	}
	parts := strings.Split(value, ",")
	if len(parts) > 2 {
		return false, "", fmt.Errorf("invalid log rotation value %q", value)
	}
	period := ""
	size := int64(0)
	periodSet := false
	sizeSet := false
	for _, part := range parts {
		part = strings.TrimSpace(part)
		switch part {
		case "daily":
			if periodSet {
				return false, "", fmt.Errorf("invalid log rotation value %q", value)
			}
			periodSet = true
			period = now.Format("2006-01-02")
		case "weekly":
			if periodSet {
				return false, "", fmt.Errorf("invalid log rotation value %q", value)
			}
			periodSet = true
			year, week := now.ISOWeek()
			period = fmt.Sprintf("%04d-W%02d", year, week)
		case "monthly":
			if periodSet {
				return false, "", fmt.Errorf("invalid log rotation value %q", value)
			}
			periodSet = true
			period = now.Format("2006-01")
		case "yearly":
			if periodSet {
				return false, "", fmt.Errorf("invalid log rotation value %q", value)
			}
			periodSet = true
			period = now.Format("2006")
		default:
			if sizeSet {
				return false, "", fmt.Errorf("invalid log rotation value %q", value)
			}
			sizeSet = true
			parsed, err := parseLogRotationSize(part)
			if err != nil {
				return false, "", fmt.Errorf("invalid log rotation value %q: %w", value, err)
			}
			size = parsed
		}
	}
	if len(parts) > 1 && (!periodSet || !sizeSet) {
		return false, "", fmt.Errorf("invalid log rotation value %q", value)
	}
	if period != "" && period != lastPeriod {
		return true, period, nil
	}
	if size > 0 {
		info, err := os.Stat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, period, fmt.Errorf("stat log %s for size rotation: %w", filepath.Base(path), err)
		}
		if err == nil && info.Size() >= size {
			return true, period, nil
		}
	}
	return false, period, nil
}

func parseLogRotationSize(value string) (int64, error) {
	value = strings.ToUpper(strings.TrimSpace(value))
	unit := int64(0)
	switch {
	case strings.HasSuffix(value, "MB"):
		unit = 1024 * 1024
		value = strings.TrimSuffix(value, "MB")
	case strings.HasSuffix(value, "GB"):
		unit = 1024 * 1024 * 1024
		value = strings.TrimSuffix(value, "GB")
	default:
		return 0, errors.New("size must use MB or GB")
	}
	amount, err := strconv.ParseInt(value, 10, 64)
	if err != nil || amount < 1 || amount > int64(^uint64(0)>>1)/unit {
		return 0, errors.New("size is outside the supported range")
	}
	return amount * unit, nil
}

func applyRotationPolicy(policy RotationPolicy) error {
	matches, err := filepath.Glob(policy.Path + ".*")
	if err != nil {
		return fmt.Errorf("list rotated %s logs: %w", filepath.Base(policy.Path), err)
	}
	archives := make([]os.FileInfo, 0, len(matches))
	paths := make(map[string]os.FileInfo, len(matches))
	for _, path := range matches {
		info, statErr := os.Stat(path)
		if statErr == nil && !info.IsDir() {
			paths[path] = info
			archives = append(archives, info)
		}
	}
	if policy.Compress && !strings.EqualFold(strings.TrimSpace(policy.Keep), "none") && strings.TrimSpace(policy.Keep) != "" {
		for path := range paths {
			if strings.HasSuffix(path, ".gz") {
				continue
			}
			if err := gzipLog(path); err != nil {
				return err
			}
			delete(paths, path)
			compressedPath := path + ".gz"
			if info, statErr := os.Stat(compressedPath); statErr == nil {
				paths[compressedPath] = info
			}
		}
	}
	archives = archives[:0]
	for _, info := range paths {
		archives = append(archives, info)
	}
	retention, err := AuditRetentionPolicyFromKeep(policy.Keep)
	if err != nil {
		return err
	}
	if retention.MaxAge < 0 {
		return nil
	}
	if retention.MaxFiles > 0 {
		sort.SliceStable(archives, func(left, right int) bool { return archives[left].ModTime().After(archives[right].ModTime()) })
		for index := retention.MaxFiles; index < len(archives); index++ {
			if err := os.Remove(filepath.Join(filepath.Dir(policy.Path), archives[index].Name())); err != nil {
				return fmt.Errorf("remove expired rotated log %s: %w", archives[index].Name(), err)
			}
		}
		return nil
	}
	if retention.MaxAge == 0 {
		for path := range paths {
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("remove rotated log %s: %w", filepath.Base(path), err)
			}
		}
		return nil
	}
	cutoff := time.Now().UTC().Add(-retention.MaxAge)
	for path, info := range paths {
		remove := info.ModTime().Before(cutoff)
		if policy.Audit {
			remove = rotatedBefore(path, policy.Path, info, cutoff)
		}
		if remove {
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("remove expired rotated log %s: %w", filepath.Base(path), err)
			}
		}
	}
	return nil
}

func gzipLog(path string) error {
	source, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open rotated log %s for compression: %w", filepath.Base(path), err)
	}
	info, err := source.Stat()
	if err != nil {
		_ = source.Close()
		return err
	}
	temporary := path + ".gz.tmp"
	target, err := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		_ = source.Close()
		return fmt.Errorf("create compressed log %s: %w", filepath.Base(temporary), err)
	}
	compressor := gzip.NewWriter(target)
	compressor.ModTime = info.ModTime()
	_, copyErr := io.Copy(compressor, source)
	closeSourceErr := source.Close()
	closeCompressorErr := compressor.Close()
	closeTargetErr := target.Close()
	if copyErr != nil || closeSourceErr != nil || closeCompressorErr != nil || closeTargetErr != nil {
		_ = os.Remove(temporary)
		return errors.Join(copyErr, closeSourceErr, closeCompressorErr, closeTargetErr)
	}
	if err := os.Rename(temporary, path+".gz"); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("install compressed log %s: %w", filepath.Base(path), err)
	}
	if err := os.Chtimes(path+".gz", info.ModTime(), info.ModTime()); err != nil {
		return fmt.Errorf("preserve rotated log time for %s: %w", filepath.Base(path), err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove uncompressed rotated log %s: %w", filepath.Base(path), err)
	}
	return nil
}

// ============================================================
// Access Logger - Apache Common/Combined and Nginx-compatible formats with Custom Variables
// ============================================================

// FormatVariable represents a log format variable
type FormatVariable struct {
	Name        string
	Description string
	Example     string
}

// AvailableFormatVariables lists the custom access variables defined by AI.md.
var AvailableFormatVariables = []FormatVariable{
	{"{time}", "Time only", "15:04:05"},
	{"{date}", "Date only", "2024-10-10"},
	{"{datetime}", "Date and time", "2024-10-10T13:55:36Z"},
	{"{remote_ip}", "Client IP address", "192.0.2.1"},
	{"{method}", "HTTP method", "GET"},
	{"{path}", "Request path", "/search"},
	{"{query}", "Query string with sensitive values removed", "q=weather"},
	{"{status}", "HTTP status code", "200"},
	{"{bytes}", "Response size in bytes", "1234"},
	{"{latency}", "Request latency in human-readable form", "12ms"},
	{"{latency_ms}", "Request latency in milliseconds", "12"},
	{"{user_agent}", "User agent string", "curl/8.0"},
	{"{referer}", "Referer header", "https://example.com/"},
	{"{request_id}", "Request ID", "550e8400-e29b-41d4-a716-446655440000"},
	{"{fqdn}", "Request host", "search.example.com"},
	{"{protocol}", "HTTP protocol version", "HTTP/1.1"},
	{"{tls_version}", "TLS version", "TLSv1.3"},
	{"{country}", "GeoIP country code", "US"},
	{"{asn}", "GeoIP autonomous system number", "64500"},
}

// AccessLogger logs HTTP access in Combined Log Format
type AccessLogger struct {
	mu     sync.Mutex
	file   *os.File
	path   string
	remote *RemoteDispatcher
	// "apache", "nginx", "json", "custom"
	format string
	// Custom format string with variables
	customFormat string
}

// AccessEntry represents an access log entry with all fields for custom formatting
type AccessEntry struct {
	Timestamp          time.Time     `json:"time"`
	IP                 string        `json:"ip"`
	Method             string        `json:"method"`
	Path               string        `json:"path"`
	QueryString        string        `json:"-"`
	Protocol           string        `json:"protocol"`
	Status             int           `json:"status"`
	Size               int64         `json:"size"`
	BytesSent          int64         `json:"bytes_sent"`
	Referer            string        `json:"referer"`
	UserAgent          string        `json:"ua"`
	Latency            int64         `json:"latency_ms"`
	LatencyDuration    time.Duration `json:"-"`
	RequestID          string        `json:"request_id,omitempty"`
	Country            string        `json:"-"`
	ASN                string        `json:"-"`
	RemoteUser         string        `json:"remote_user,omitempty"`
	Host               string        `json:"-"`
	XForwardedFor      string        `json:"x_forwarded_for,omitempty"`
	XRealIP            string        `json:"x_real_ip,omitempty"`
	SSLProtocol        string        `json:"ssl_protocol,omitempty"`
	SSLCipher          string        `json:"ssl_cipher,omitempty"`
	Connection         int64         `json:"connection,omitempty"`
	ConnectionRequests int           `json:"connection_requests,omitempty"`
}

// NewAccessLogger creates a new access logger
func NewAccessLogger(path string) *AccessLogger {
	l := &AccessLogger{
		path:   path,
		format: "apache",
	}
	reportLoggingError("open access log", l.openFile())
	return l
}

func (l *AccessLogger) openFile() error {
	if l.path == "" {
		return nil
	}

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create access log directory: %w", err)
	}

	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	l.file = file
	return nil
}

// Log logs an access entry
func (l *AccessLogger) Log(entry AccessEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry.IP = sanitizeAccessValue(orDash(entry.IP))
	entry.Method = sanitizeAccessValue(entry.Method)
	entry.Path = sanitizeAccessValue(entry.Path)
	entry.QueryString = sanitizeAccessValue(redactAccessQuery(entry.QueryString))
	entry.Protocol = sanitizeAccessValue(entry.Protocol)
	entry.Referer = sanitizeAccessValue(sanitizeAccessReferer(entry.Referer))
	entry.UserAgent = sanitizeAccessValue(entry.UserAgent)
	entry.RequestID = sanitizeAccessValue(orDash(entry.RequestID))
	entry.Host = sanitizeAccessValue(entry.Host)
	entry.SSLProtocol = sanitizeAccessValue(orDash(entry.SSLProtocol))
	entry.Country = sanitizeAccessValue(orDash(entry.Country))
	entry.ASN = sanitizeAccessValue(orDash(entry.ASN))

	var line string

	switch l.format {
	case "json":
		data, _ := json.Marshal(entry)
		line = string(data)
	case "nginx":
		line = fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d \"%s\"",
			entry.IP,
			entry.Timestamp.Format("02/Jan/2006:15:04:05 -0700"),
			escapeAccessQuotedField(entry.Method),
			escapeAccessQuotedField(entry.Path),
			escapeAccessQuotedField(entry.Protocol),
			entry.Status,
			entry.Size,
			escapeAccessQuotedField(entry.RequestID),
		)
	case "apache_common":
		line = formatApacheCommonAccess(entry)
	case "custom":
		// Custom format with variable substitution
		line = l.formatWithVariables(entry)
	default:
		line = formatApacheAccess(entry)
	}

	if l.file != nil {
		_, err := l.file.WriteString(line + "\n")
		reportLoggingError("write access log", err)
	}
	l.remote.Enqueue("access", "info", entry.Timestamp, line)
}

// formatWithVariables formats an entry using the AI.md custom access variables.
func (l *AccessLogger) formatWithVariables(entry AccessEntry) string {
	if l.customFormat == "" {
		return formatApacheAccess(entry)
	}

	result := l.customFormat
	latency := entry.LatencyDuration
	if latency == 0 {
		latency = time.Duration(entry.Latency) * time.Millisecond
	}
	replacements := map[string]string{
		"{time}":        entry.Timestamp.Format("15:04:05"),
		"{date}":        entry.Timestamp.Format("2006-01-02"),
		"{datetime}":    entry.Timestamp.Format(time.RFC3339),
		"{remote_ip}":   entry.IP,
		"{method}":      entry.Method,
		"{path}":        entry.Path,
		"{query}":       entry.QueryString,
		"{status}":      fmt.Sprintf("%d", entry.Status),
		"{bytes}":       fmt.Sprintf("%d", entry.Size),
		"{latency}":     latency.String(),
		"{latency_ms}":  fmt.Sprintf("%d", latency.Milliseconds()),
		"{user_agent}":  entry.UserAgent,
		"{referer}":     entry.Referer,
		"{request_id}":  entry.RequestID,
		"{fqdn}":        entry.Host,
		"{protocol}":    entry.Protocol,
		"{tls_version}": entry.SSLProtocol,
		"{country}":     entry.Country,
		"{asn}":         entry.ASN,
	}
	pairs := make([]string, 0, len(replacements)*2)
	for variable, value := range replacements {
		pairs = append(pairs, variable, value)
	}
	return strings.NewReplacer(pairs...).Replace(result)
}

func formatApacheAccess(entry AccessEntry) string {
	return fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d \"%s\" \"%s\" \"%s\"",
		entry.IP,
		entry.Timestamp.Format("02/Jan/2006:15:04:05 -0700"),
		escapeAccessQuotedField(entry.Method),
		escapeAccessQuotedField(entry.Path),
		escapeAccessQuotedField(entry.Protocol),
		entry.Status,
		entry.Size,
		escapeAccessQuotedField(orDash(entry.Referer)),
		escapeAccessQuotedField(orDash(entry.UserAgent)),
		escapeAccessQuotedField(entry.RequestID),
	)
}

func formatApacheCommonAccess(entry AccessEntry) string {
	return fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d \"%s\"",
		entry.IP,
		entry.Timestamp.Format("02/Jan/2006:15:04:05 -0700"),
		escapeAccessQuotedField(entry.Method),
		escapeAccessQuotedField(entry.Path),
		escapeAccessQuotedField(entry.Protocol),
		entry.Status,
		entry.Size,
		escapeAccessQuotedField(entry.RequestID),
	)
}

func escapeAccessQuotedField(value string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value)
}

func sanitizeAccessValue(value string) string {
	return strings.Map(func(character rune) rune {
		if unicode.IsControl(character) || character > 0x7f {
			return ' '
		}
		return character
	}, value)
}

// orDash returns the value or "-" if empty
func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// getHostname returns the system hostname
func getHostname() string {
	hostname, err := osHostname()
	if err != nil {
		return "unknown"
	}
	return hostname
}

// LogRequest logs an HTTP request using its canonical request ID header.
func (l *AccessLogger) LogRequest(r *http.Request, status int, size int64, latency time.Duration) {
	l.LogRequestWithIDAndGeoIP(r, status, size, latency, r.Header.Get("X-Request-ID"), "", "")
}

// LogRequestWithID logs an HTTP request with a request ID.
func (l *AccessLogger) LogRequestWithID(r *http.Request, status int, size int64, latency time.Duration, requestID string) {
	l.LogRequestWithIDAndGeoIP(r, status, size, latency, requestID, "", "")
}

// LogRequestWithIDAndGeoIP logs an HTTP request with its resolved request and GeoIP metadata.
func (l *AccessLogger) LogRequestWithIDAndGeoIP(r *http.Request, status int, size int64, latency time.Duration, requestID, country, asn string) {
	protocol := fmt.Sprintf("HTTP/%d.%d", r.ProtoMajor, r.ProtoMinor)

	// Get TLS info if available (transport-level, not identifying)
	sslProtocol := ""
	sslCipher := ""
	if r.TLS != nil {
		switch r.TLS.Version {
		case 0x0301:
			sslProtocol = "TLSv1.0"
		case 0x0302:
			sslProtocol = "TLSv1.1"
		case 0x0303:
			sslProtocol = "TLSv1.2"
		case 0x0304:
			sslProtocol = "TLSv1.3"
		}
		sslCipher = tlsCipherSuiteName(r.TLS.CipherSuite)
	}

	path := ""
	query := ""
	if r.URL != nil {
		path = r.URL.Path
		query = redactAccessQuery(r.URL.RawQuery)
	}
	l.Log(AccessEntry{
		Timestamp:       time.Now(),
		IP:              accessRequestIP(r.RemoteAddr),
		Method:          r.Method,
		Path:            path,
		QueryString:     query,
		Protocol:        protocol,
		Status:          status,
		Size:            size,
		BytesSent:       size + estimateHeaderSize(status),
		Latency:         latency.Milliseconds(),
		LatencyDuration: latency,
		RequestID:       requestID,
		Referer:         r.Referer(),
		UserAgent:       r.UserAgent(),
		Host:            r.Host,
		SSLProtocol:     sslProtocol,
		SSLCipher:       sslCipher,
		Country:         country,
		ASN:             asn,
	})
}

var sensitiveAccessQueryNames = map[string]struct{}{
	"token": {}, "session": {}, "code": {}, "key": {}, "password": {}, "secret": {},
	"auth": {}, "pwd": {}, "api_key": {}, "apikey": {}, "access_token": {}, "refresh_token": {},
}

func redactAccessQuery(raw string) string {
	if raw == "" {
		return ""
	}
	query, err := url.ParseQuery(raw)
	if err != nil {
		return "[redacted]"
	}
	for name := range query {
		if _, sensitive := sensitiveAccessQueryNames[strings.ToLower(name)]; sensitive {
			query.Del(name)
		}
	}
	return query.Encode()
}

func sanitizeAccessReferer(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "[redacted]"
	}
	parsed.User = nil
	parsed.RawQuery = redactAccessQuery(parsed.RawQuery)
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed.String()
}

func accessRequestIP(remoteAddr string) string {
	remoteAddr = strings.TrimSpace(remoteAddr)
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	if address := net.ParseIP(strings.Trim(remoteAddr, "[]")); address != nil {
		return address.String()
	}
	return orDash(remoteAddr)
}

// estimateHeaderSize estimates the response header size
func estimateHeaderSize(status int) int64 {
	// Rough estimate: status line + common headers
	return 200
}

// tlsCipherSuiteName returns the name of a TLS cipher suite
func tlsCipherSuiteName(id uint16) string {
	// Common cipher suites
	names := map[uint16]string{
		0x1301: "TLS_AES_128_GCM_SHA256",
		0x1302: "TLS_AES_256_GCM_SHA384",
		0x1303: "TLS_CHACHA20_POLY1305_SHA256",
		0xc02f: "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
		0xc030: "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384",
		0xcca8: "TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305",
		0xc02b: "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256",
		0xc02c: "TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384",
		0xcca9: "TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305",
	}
	if name, ok := names[id]; ok {
		return name
	}
	return fmt.Sprintf("0x%04x", id)
}

// Rotate rotates the access log file
func (l *AccessLogger) Rotate() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rotate()
}

func (l *AccessLogger) rotate() error {
	if l.file == nil {
		return nil
	}

	if err := l.file.Close(); err != nil {
		return fmt.Errorf("close access log before rotation: %w", err)
	}

	timestamp := time.Now().Format("20060102")
	rotatedPath := fmt.Sprintf("%s.%s", l.path, timestamp)

	// If rotated file already exists, add time
	if _, err := os.Stat(rotatedPath); err == nil {
		rotatedPath = fmt.Sprintf("%s.%s", l.path, time.Now().Format("20060102-150405"))
	}

	if err := os.Rename(l.path, rotatedPath); err != nil {
		return fmt.Errorf("rotate access log: %w", err)
	}
	return l.openFile()
}

// Close closes the access logger
func (l *AccessLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	l.file = nil
	return nil
}

// SetFormat sets the log format
func (l *AccessLogger) SetFormat(format string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.format = format
	if format != "custom" {
		l.customFormat = ""
	}
}

// SetCustomFormat sets a custom format and ensures the request ID is included.
func (l *AccessLogger) SetCustomFormat(format string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.format = "custom"
	format = sanitizeAccessValue(format)
	if !strings.Contains(format, "{request_id}") {
		format += " request_id={request_id}"
	}
	l.customFormat = format
}

// GetCustomFormat returns the current custom format string
func (l *AccessLogger) GetCustomFormat() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.customFormat
}

// ValidateFormat validates a custom format string and returns unknown placeholders.
func ValidateFormat(format string) []string {
	var unknown []string
	for offset := 0; offset < len(format); {
		start := strings.IndexByte(format[offset:], '{')
		if start < 0 {
			break
		}
		start += offset
		end := strings.IndexByte(format[start+1:], '}')
		if end < 0 {
			break
		}
		end += start + 1
		variable := format[start : end+1]
		known := false
		for _, available := range AvailableFormatVariables {
			if available.Name == variable {
				known = true
				break
			}
		}
		if !known {
			unknown = append(unknown, variable)
		}
		offset = end + 1
	}
	return unknown
}

// ============================================================
// Server Logger - Application logs
// ============================================================

// LogLevel represents log severity
type LogLevel int

const (
	LevelDebug LogLevel = iota
	LevelInfo
	LevelWarn
	LevelError
	LevelFatal
)

func (l LogLevel) String() string {
	switch l {
	case LevelDebug:
		return "DEBUG"
	case LevelInfo:
		return "INFO"
	case LevelWarn:
		return "WARN"
	case LevelError:
		return "ERROR"
	case LevelFatal:
		return "FATAL"
	default:
		return "UNKNOWN"
	}
}

// ServerLogger logs application events
type ServerLogger struct {
	mu     sync.Mutex
	file   *os.File
	path   string
	remote *RemoteDispatcher
	level  LogLevel
	// "text", "json"
	format string
	stdout bool
}

// ServerEntry represents a server log entry
type ServerEntry struct {
	Timestamp time.Time              `json:"timestamp"`
	Level     string                 `json:"level"`
	Message   string                 `json:"message"`
	Fields    map[string]interface{} `json:"fields,omitempty"`
}

// NewServerLogger creates a new server logger
func NewServerLogger(path string) *ServerLogger {
	l := &ServerLogger{
		path:   path,
		level:  LevelInfo,
		format: "text",
		stdout: true,
	}
	reportLoggingError("open server log", l.openFile())
	return l
}

func (l *ServerLogger) openFile() error {
	if l.path == "" {
		return nil
	}

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create server log directory: %w", err)
	}

	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	l.file = file
	return nil
}

// SetLevel sets the minimum log level
func (l *ServerLogger) SetLevel(level LogLevel) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.level = level
}

// SetFormat sets the log format
func (l *ServerLogger) SetFormat(format string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.format = format
}

// SetStdout enables/disables stdout output
func (l *ServerLogger) SetStdout(enabled bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stdout = enabled
}

// redactSensitiveFields returns a copy of fields with any value whose key name
// contains secret/key/password/token (case-insensitive) replaced by "[redacted]".
// Per AI.md PART 11 project-level secrets are NEVER logged; this is the log-layer
// enforcement of the Output Sanitization Pipeline. The original map is never mutated.
func redactSensitiveFields(fields map[string]interface{}) map[string]interface{} {
	if len(fields) == 0 {
		return fields
	}
	sensitive := []string{"secret", "key", "password", "token"}
	out := make(map[string]interface{}, len(fields))
	for k, v := range fields {
		lower := strings.ToLower(k)
		redacted := false
		for _, s := range sensitive {
			if strings.Contains(lower, s) {
				redacted = true
				break
			}
		}
		if redacted {
			out[k] = "[redacted]"
		} else {
			out[k] = v
		}
	}
	return out
}

func (l *ServerLogger) log(level LogLevel, msg string, fields map[string]interface{}) {
	l.logWithConsole(level, msg, fields, true)
}

// LogRecord writes a structured-log record using the configured server log
// format. The caller controls whether the record is also shown on the console.
func (l *ServerLogger) LogRecord(level LogLevel, msg string, fields map[string]interface{}, console bool) {
	l.logWithConsole(level, msg, fields, console)
}

func (l *ServerLogger) logWithConsole(level LogLevel, msg string, fields map[string]interface{}, console bool) {
	if level < l.level {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	// Per AI.md PART 11 (Output Sanitization Pipeline / Cryptographic Keys):
	// any field whose name contains secret/key/password/token is redacted at
	// the log layer so project-level secrets can never leak into log files.
	entry := ServerEntry{
		Timestamp: time.Now(),
		Level:     level.String(),
		Message:   msg,
		Fields:    redactSensitiveFields(fields),
	}

	var line string
	if l.format == "json" {
		data, _ := json.Marshal(entry)
		line = string(data)
	} else {
		line = fmt.Sprintf("[%s] [%s] %s",
			entry.Timestamp.Format("2006-01-02 15:04:05"),
			entry.Level,
			entry.Message,
		)
		if len(entry.Fields) > 0 {
			parts := make([]string, 0, len(entry.Fields))
			for k, v := range entry.Fields {
				parts = append(parts, fmt.Sprintf("%s=%v", k, v))
			}
			line += " " + strings.Join(parts, " ")
		}
	}

	if console && l.stdout {
		consoleOutputMu.Lock()
		fmt.Println(line)
		consoleOutputMu.Unlock()
	}
	if l.file != nil {
		_, err := l.file.WriteString(line + "\n")
		reportLoggingError("write server log", err)
	}
	l.remote.Enqueue("server", level.String(), entry.Timestamp, line)
}

// Debug logs a debug message
func (l *ServerLogger) Debug(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	l.log(LevelDebug, msg, f)
}

// Info logs an info message
func (l *ServerLogger) Info(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	l.log(LevelInfo, msg, f)
}

// Warn logs a warning message
func (l *ServerLogger) Warn(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	l.log(LevelWarn, msg, f)
}

// Error logs an error message
func (l *ServerLogger) Error(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	l.log(LevelError, msg, f)
}

// Fatal logs a fatal message.
// Per AI.md PART 7: os.Exit() is forbidden outside main(). Callers must handle
// the fatal condition themselves (e.g., return an error to main() which then exits).
func (l *ServerLogger) Fatal(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	l.log(LevelFatal, msg, f)
}

// Rotate rotates the server log file
func (l *ServerLogger) Rotate() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil
	}

	if err := l.file.Close(); err != nil {
		return fmt.Errorf("close server log before rotation: %w", err)
	}

	timestamp := time.Now().Format("20060102")
	rotatedPath := fmt.Sprintf("%s.%s", l.path, timestamp)

	if _, err := os.Stat(rotatedPath); err == nil {
		rotatedPath = fmt.Sprintf("%s.%s", l.path, time.Now().Format("20060102-150405"))
	}

	if err := os.Rename(l.path, rotatedPath); err != nil {
		return fmt.Errorf("rotate server log: %w", err)
	}
	return l.openFile()
}

// Close closes the server logger
func (l *ServerLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	l.file = nil
	return nil
}

// Writer returns an io.Writer for use with standard log
func (l *ServerLogger) Writer() io.Writer {
	return &serverLogWriter{logger: l, level: LevelInfo}
}

type serverLogWriter struct {
	logger *ServerLogger
	level  LogLevel
}

func (w *serverLogWriter) Write(p []byte) (n int, err error) {
	msg := strings.TrimSpace(string(p))
	if msg != "" {
		w.logger.log(w.level, msg, nil)
	}
	return len(p), nil
}

// ============================================================
// App Logger - General application events in logfmt format
// ============================================================

// logfmtValue renders a value for a logfmt key=value pair. Values that contain
// a space, an equals sign, or a double quote are double-quoted; empty values
// render as "". Per AI.md PART 11 the output is raw text only (no ANSI/emoji).
func logfmtValue(v interface{}) string {
	s := fmt.Sprintf("%v", v)
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, " =\"") {
		return fmt.Sprintf("%q", s)
	}
	return s
}

// AppLogger logs general application events (info/warn) in logfmt format.
// Per AI.md PART 11 the default format is logfmt; json is the only alternative.
type AppLogger struct {
	mu   sync.Mutex
	file *os.File
	path string
	// "logfmt", "json"
	format string
}

// AppEntry represents an app log entry
type AppEntry struct {
	Timestamp time.Time              `json:"time"`
	Level     string                 `json:"level"`
	Message   string                 `json:"msg"`
	Fields    map[string]interface{} `json:"fields,omitempty"`
}

// NewAppLogger creates a new app logger defaulting to logfmt format
func NewAppLogger(path string) *AppLogger {
	l := &AppLogger{
		path:   path,
		format: "logfmt",
	}
	reportLoggingError("open app log", l.openFile())
	return l
}

func (l *AppLogger) openFile() error {
	if l.path == "" {
		return nil
	}

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create app log directory: %w", err)
	}

	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	l.file = file
	return nil
}

// SetFormat sets the app log format ("logfmt" or "json")
func (l *AppLogger) SetFormat(format string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.format = format
}

func (l *AppLogger) log(level, msg string, fields map[string]interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()

	// Per AI.md PART 11 (Output Sanitization Pipeline): redact any field whose
	// name contains secret/key/password/token so secrets never reach the file.
	entry := AppEntry{
		Timestamp: time.Now(),
		Level:     level,
		Message:   msg,
		Fields:    redactSensitiveFields(fields),
	}

	var line string
	if l.format == "json" {
		data, _ := json.Marshal(entry)
		line = string(data)
	} else {
		// logfmt: space-separated key=value pairs, RFC 3339 time with offset.
		line = fmt.Sprintf("time=%s level=%s msg=%s",
			entry.Timestamp.Format(time.RFC3339),
			entry.Level,
			logfmtValue(entry.Message),
		)
		if len(entry.Fields) > 0 {
			keys := make([]string, 0, len(entry.Fields))
			for k := range entry.Fields {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				line += fmt.Sprintf(" %s=%s", k, logfmtValue(entry.Fields[k]))
			}
		}
	}

	if l.file != nil {
		_, err := l.file.WriteString(line + "\n")
		reportLoggingError("write app log", err)
	}
}

// Info logs a general application info event
func (l *AppLogger) Info(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	l.log("INFO", msg, f)
}

// Warn logs a general application warning event
func (l *AppLogger) Warn(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	l.log("WARN", msg, f)
}

// Rotate rotates the app log file
func (l *AppLogger) Rotate() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil
	}

	if err := l.file.Close(); err != nil {
		return fmt.Errorf("close app log before rotation: %w", err)
	}

	timestamp := time.Now().Format("20060102")
	rotatedPath := fmt.Sprintf("%s.%s", l.path, timestamp)

	if _, err := os.Stat(rotatedPath); err == nil {
		rotatedPath = fmt.Sprintf("%s.%s", l.path, time.Now().Format("20060102-150405"))
	}

	if err := os.Rename(l.path, rotatedPath); err != nil {
		return fmt.Errorf("rotate app log: %w", err)
	}
	return l.openFile()
}

// Close closes the app logger
func (l *AppLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	l.file = nil
	return nil
}

// ============================================================
// Auth Logger - Authentication events in syslog RFC 3164 format
// ============================================================

// syslogProgramName returns the program name used in the syslog header,
// derived from the running binary's base name.
func syslogProgramName() string {
	if len(os.Args) > 0 && os.Args[0] != "" {
		return filepath.Base(os.Args[0])
	}
	return "search"
}

// AuthLogger logs authentication events (token issue/revoke, failures) in
// syslog RFC 3164 format. Per AI.md PART 11 json is the only alternative.
type AuthLogger struct {
	mu   sync.Mutex
	file *os.File
	path string
	// "syslog", "json"
	format string
}

// AuthEntry represents an authentication log entry. Result is "success" or
// "fail"; Reason is a stable machine code (never a free-form message) so
// Fail2ban / SIEM parsers stay stable per AI.md PART 11.
type AuthEntry struct {
	Timestamp time.Time              `json:"time"`
	Event     string                 `json:"event"`
	TokenID   string                 `json:"token_id,omitempty"`
	IP        string                 `json:"ip,omitempty"`
	User      string                 `json:"user,omitempty"`
	Result    string                 `json:"result"`
	Reason    string                 `json:"reason,omitempty"`
	Fields    map[string]interface{} `json:"fields,omitempty"`
}

// NewAuthLogger creates a new auth logger defaulting to syslog RFC 3164 format
func NewAuthLogger(path string) *AuthLogger {
	l := &AuthLogger{
		path:   path,
		format: "syslog",
	}
	reportLoggingError("open auth log", l.openFile())
	return l
}

func (l *AuthLogger) openFile() error {
	if l.path == "" {
		return nil
	}

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create auth log directory: %w", err)
	}

	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	l.file = file
	return nil
}

// SetFormat sets the auth log format ("syslog" or "json")
func (l *AuthLogger) SetFormat(format string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.format = format
}

// Log writes an authentication event
func (l *AuthLogger) Log(entry AuthEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now()
	}

	// Masking happens here, at the single write point, so no caller can leak a
	// full token value into auth.log by passing one where an ID was expected.
	entry.TokenID = MaskTokenID(entry.TokenID)

	var line string
	if l.format == "json" {
		data, _ := json.Marshal(entry)
		line = string(data)
	} else {
		// RFC 3164 header: <MMM DD HH:MM:SS> <hostname> <program>[<pid>]:
		// Day is space-padded to two columns per the RFC.
		hostname, err := osHostname()
		if err != nil || hostname == "" {
			hostname = "localhost"
		}
		header := fmt.Sprintf("%s %s %s[%d]:",
			entry.Timestamp.Format("Jan _2 15:04:05"),
			hostname,
			syslogProgramName(),
			os.Getpid(),
		)

		msg := "auth:"
		if entry.Event != "" {
			msg += fmt.Sprintf(" event=%s", entry.Event)
		}
		if entry.TokenID != "" {
			msg += fmt.Sprintf(" token_id=%s", entry.TokenID)
		}
		if entry.IP != "" {
			msg += fmt.Sprintf(" ip=%s", entry.IP)
		}
		if entry.User != "" {
			msg += fmt.Sprintf(" user=%s", entry.User)
		}
		if entry.Result != "" {
			msg += fmt.Sprintf(" result=%s", entry.Result)
		}
		if entry.Reason != "" {
			msg += fmt.Sprintf(" reason=%s", entry.Reason)
		}
		if len(entry.Fields) > 0 {
			keys := make([]string, 0, len(entry.Fields))
			for k := range entry.Fields {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				msg += fmt.Sprintf(" %s=%v", k, entry.Fields[k])
			}
		}

		line = header + " " + msg
	}

	if l.file != nil {
		_, err := l.file.WriteString(line + "\n")
		reportLoggingError("write auth log", err)
	}
}

// MaskTokenID truncates a token or token identifier to its first 8 characters
// followed by an ellipsis, per AI.md PART 11 Audit Log Rules token/ID masking.
// ("Token/ID Masking: Show only first 8 characters: token_abc12345...").
// Values of 8 characters or fewer are returned unchanged - there is nothing
// left to hide once the value is that short.
func MaskTokenID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8] + "..."
}

// LogTokenIssue logs a token issuance event
func (l *AuthLogger) LogTokenIssue(tokenID, user, ip string) {
	l.Log(AuthEntry{
		Event:   "token_issue",
		TokenID: tokenID,
		User:    user,
		IP:      ip,
		Result:  "success",
	})
}

// LogTokenRevoke logs a token revocation event
func (l *AuthLogger) LogTokenRevoke(tokenID, user, ip string) {
	l.Log(AuthEntry{
		Event:   "token_revoke",
		TokenID: tokenID,
		User:    user,
		IP:      ip,
		Result:  "success",
	})
}

// LogAuthFailure logs a failed authentication attempt. Reason must be a stable
// machine code (e.g. invalid_token, expired_token) per AI.md PART 11.
func (l *AuthLogger) LogAuthFailure(tokenID, ip, reason string) {
	l.Log(AuthEntry{
		Event:   "auth_attempt",
		TokenID: tokenID,
		IP:      ip,
		Result:  "fail",
		Reason:  reason,
	})
}

// LogAuthSuccess logs a successful authentication
func (l *AuthLogger) LogAuthSuccess(tokenID, user, ip string) {
	l.Log(AuthEntry{
		Event:   "auth_attempt",
		TokenID: tokenID,
		User:    user,
		IP:      ip,
		Result:  "success",
	})
}

// Rotate rotates the auth log file
func (l *AuthLogger) Rotate() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil
	}

	if err := l.file.Close(); err != nil {
		return fmt.Errorf("close auth log before rotation: %w", err)
	}

	timestamp := time.Now().Format("20060102")
	rotatedPath := fmt.Sprintf("%s.%s", l.path, timestamp)

	if _, err := os.Stat(rotatedPath); err == nil {
		rotatedPath = fmt.Sprintf("%s.%s", l.path, time.Now().Format("20060102-150405"))
	}

	if err := os.Rename(l.path, rotatedPath); err != nil {
		return fmt.Errorf("rotate auth log: %w", err)
	}
	return l.openFile()
}

// Close closes the auth logger
func (l *AuthLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	l.file = nil
	return nil
}

// ============================================================
// Security Logger - Fail2ban compatible
// ============================================================

// SecurityEvent represents a security event type
type SecurityEvent string

const (
	SecurityEventLoginFailed   SecurityEvent = "LOGIN_FAILED"
	SecurityEventLoginSuccess  SecurityEvent = "LOGIN_SUCCESS"
	SecurityEventRateLimited   SecurityEvent = "RATE_LIMITED"
	SecurityEventBlocked       SecurityEvent = "BLOCKED"
	SecurityEventSuspicious    SecurityEvent = "SUSPICIOUS"
	SecurityEventBruteForce    SecurityEvent = "BRUTE_FORCE"
	SecurityEventInvalidToken  SecurityEvent = "INVALID_TOKEN"
	SecurityEventCSRFViolation SecurityEvent = "security.csrf_failure"
	// SecurityEventSecurityIDInvalid is logged when a `/server/contact?security_id=`
	// value fails validation, per AI.md PART 11 "Security Reports" — useful for
	// catching scrape attempts against the rotating token.
	SecurityEventSecurityIDInvalid SecurityEvent = "security.security_id_invalid"
	// SecurityEventReportReceived is logged once a coordinated-disclosure security
	// report is accepted, per AI.md PART 11 "Submission Flow" step 7. Details must
	// only ever contain tracking_id/severity/sanitized component — never PII or
	// vulnerability content.
	SecurityEventReportReceived SecurityEvent = "security.report_received"
	SecurityEventReportExported SecurityEvent = "security.report_exported"
	SecurityEventReportUpdated  SecurityEvent = "security.report_updated"
	// SecurityEventCSPViolation is logged when a browser submits a CSP violation
	// report to /api/{api_version}/server/reports/*, per AI.md PART 11. Details
	// contain only the sanitized directive and blocked-URI origin/category.
	SecurityEventCSPViolation SecurityEvent = "security.csp_violation"
	// SecurityEventBrowserReport records accepted non-CSP Reporting API payloads.
	SecurityEventBrowserReport SecurityEvent = "security.browser_report"
)

// SecurityLogger logs security events. Per AI.md PART 11 the default format is
// fail2ban; syslog (RFC 5424), cef, json, and text are also supported.
type SecurityLogger struct {
	mu     sync.Mutex
	file   *os.File
	path   string
	remote *RemoteDispatcher
	// "fail2ban", "syslog", "cef", "json", "text"
	format string
}

// SecurityEntry represents a security log entry
type SecurityEntry struct {
	Timestamp time.Time     `json:"timestamp"`
	Event     SecurityEvent `json:"event"`
	IP        string        `json:"ip"`
	User      string        `json:"user,omitempty"`
	Path      string        `json:"path,omitempty"`
	Details   string        `json:"details,omitempty"`
}

// NewSecurityLogger creates a new security logger defaulting to fail2ban format
func NewSecurityLogger(path string) *SecurityLogger {
	l := &SecurityLogger{
		path:   path,
		format: "fail2ban",
	}
	reportLoggingError("open security log", l.openFile())
	return l
}

// SetFormat sets the security log format
// ("fail2ban", "syslog", "cef", "json", or "text")
func (l *SecurityLogger) SetFormat(format string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.format = format
}

// cefEscape escapes a CEF extension value: backslashes and equals signs are
// backslash-escaped and newlines removed, per the ArcSight CEF specification.
func cefEscape(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "=", "\\=")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return s
}

// formatEntry renders a security entry in the logger's configured format.
// All formats emit a single raw-text line (no ANSI/emoji/control chars) per
// AI.md PART 11.
func (l *SecurityLogger) formatEntry(entry SecurityEntry) string {
	entry.Event = SecurityEvent(sanitizeSecurityLogField(string(entry.Event)))
	entry.IP = sanitizeSecurityLogField(entry.IP)
	entry.User = sanitizeSecurityLogField(entry.User)
	entry.Path = sanitizeSecurityLogField(entry.Path)
	entry.Details = sanitizeSecurityLogField(entry.Details)
	switch l.format {
	case "json":
		data, _ := json.Marshal(entry)
		return string(data)
	case "syslog":
		// RFC 5424: <PRI>1 TIMESTAMP HOSTNAME APP-NAME PROCID MSGID SD MSG.
		// PRI 133 = facility 16 (local0) * 8 + severity 5 (notice).
		hostname, err := osHostname()
		if err != nil || hostname == "" {
			hostname = "localhost"
		}
		sd := fmt.Sprintf("[security event=\"%s\" ip=\"%s\"", entry.Event, entry.IP)
		if entry.User != "" {
			sd += fmt.Sprintf(" user=\"%s\"", entry.User)
		}
		if entry.Path != "" {
			sd += fmt.Sprintf(" path=\"%s\"", entry.Path)
		}
		if entry.Details != "" {
			sd += fmt.Sprintf(" details=\"%s\"", entry.Details)
		}
		sd += "]"
		return fmt.Sprintf("<133>1 %s %s %s %d %s %s -",
			entry.Timestamp.Format(time.RFC3339),
			hostname,
			syslogProgramName(),
			os.Getpid(),
			entry.Event,
			sd,
		)
	case "cef":
		// CEF:0|Vendor|Product|Version|SignatureID|Name|Severity|Extension
		ext := fmt.Sprintf("rt=%s src=%s", entry.Timestamp.Format(time.RFC3339), cefEscape(entry.IP))
		if entry.User != "" {
			ext += fmt.Sprintf(" suser=%s", cefEscape(entry.User))
		}
		if entry.Path != "" {
			ext += fmt.Sprintf(" request=%s", cefEscape(entry.Path))
		}
		if entry.Details != "" {
			ext += fmt.Sprintf(" msg=%s", cefEscape(entry.Details))
		}
		return fmt.Sprintf("CEF:0|apimgr|search|1.0|%s|%s|5|%s",
			entry.Event,
			entry.Event,
			ext,
		)
	case "text":
		line := fmt.Sprintf("%s [%s] from %s",
			entry.Timestamp.Format(time.RFC3339),
			entry.Event,
			entry.IP,
		)
		if entry.User != "" {
			line += fmt.Sprintf(" user=%s", entry.User)
		}
		if entry.Path != "" {
			line += fmt.Sprintf(" path=%s", entry.Path)
		}
		if entry.Details != "" {
			line += fmt.Sprintf(" details=%s", entry.Details)
		}
		return line
	// fail2ban (default)
	default:
		// Fail2ban compatible format:
		// YYYY-MM-DD HH:MM:SS [EVENT] IP=x.x.x.x USER=xxx PATH=/xxx DETAILS=xxx
		line := fmt.Sprintf("%s [%s] IP=%s",
			entry.Timestamp.Format("2006-01-02 15:04:05"),
			entry.Event,
			entry.IP,
		)
		if entry.User != "" {
			line += fmt.Sprintf(" USER=%s", entry.User)
		}
		if entry.Path != "" {
			line += fmt.Sprintf(" PATH=%s", entry.Path)
		}
		if entry.Details != "" {
			line += fmt.Sprintf(" DETAILS=%s", entry.Details)
		}
		return line
	}
}

func sanitizeSecurityLogField(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
}

func (l *SecurityLogger) openFile() error {
	if l.path == "" {
		return nil
	}

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create security log directory: %w", err)
	}

	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	l.file = file
	return nil
}

// Log logs a security event
func (l *SecurityLogger) Log(entry SecurityEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()

	// Render in the logger's configured format (fail2ban default; also
	// syslog/cef/json/text) per AI.md PART 11.
	line := l.formatEntry(entry)

	if l.file != nil {
		_, err := l.file.WriteString(line + "\n")
		reportLoggingError("write security log", err)
	}
	l.remote.Enqueue("security", "warning", entry.Timestamp, line)

	// Also print to stdout for visibility
	fmt.Println("[SECURITY] " + line)
}

// LogLoginFailed logs a failed login attempt
func (l *SecurityLogger) LogLoginFailed(ip, user, path string) {
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventLoginFailed,
		IP:        ip,
		User:      user,
		Path:      path,
	})
}

// LogLoginSuccess logs a successful login
func (l *SecurityLogger) LogLoginSuccess(ip, user string) {
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventLoginSuccess,
		IP:        ip,
		User:      user,
	})
}

// LogRateLimited logs a rate limit event
func (l *SecurityLogger) LogRateLimited(ip, path string) {
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventRateLimited,
		IP:        ip,
		Path:      path,
	})
}

// LogBlocked logs a blocked request
func (l *SecurityLogger) LogBlocked(ip, path, reason string) {
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventBlocked,
		IP:        ip,
		Path:      path,
		Details:   reason,
	})
}

// LogSuspicious logs a suspicious activity
func (l *SecurityLogger) LogSuspicious(ip, path, details string) {
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventSuspicious,
		IP:        ip,
		Path:      path,
		Details:   details,
	})
}

// LogBruteForce logs a brute force detection
func (l *SecurityLogger) LogBruteForce(ip, path string, attempts int) {
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventBruteForce,
		IP:        ip,
		Path:      path,
		Details:   fmt.Sprintf("attempts=%d", attempts),
	})
}

// LogInvalidToken logs an invalid token attempt
func (l *SecurityLogger) LogInvalidToken(ip, path string) {
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventInvalidToken,
		IP:        ip,
		Path:      path,
	})
}

// LogCSRFViolation logs a CSRF violation with its validation reason.
func (l *SecurityLogger) LogCSRFViolation(ip, path string, reason ...string) {
	details := ""
	if len(reason) > 0 {
		details = reason[0]
	}
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventCSRFViolation,
		IP:        ip,
		Path:      path,
		Details:   details,
	})
}

// LogSecurityIDInvalid logs a failed/expired {security_id} validation attempt
// against /server/contact without recording the supplied identifier.
func (l *SecurityLogger) LogSecurityIDInvalid(ip, userAgent, suppliedID string) {
	idHash := sha256.Sum256([]byte(suppliedID))
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventSecurityIDInvalid,
		IP:        ip,
		Path:      "/server/contact",
		Details:   fmt.Sprintf("user_agent=%q security_id_sha256=%x", userAgent, idHash[:4]),
	})
}

// LogReportReceived logs acceptance of a coordinated-disclosure security report.
// Per AI.md PART 11 step 7: tracking_id, severity, and sanitized affected-component
// only — no researcher PII, no vulnerability content.
func (l *SecurityLogger) LogReportReceived(ip, trackingID, severity, component string) {
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventReportReceived,
		IP:        ip,
		Path:      "/server/contact",
		Details:   fmt.Sprintf("tracking_id=%s severity=%s component=%s", trackingID, severity, component),
	})
}

// LogCSPViolation logs a sanitized CSP violation at the public reports endpoint.
// reportType is the route group, directive is its token, and blockedURI is the
// sanitized origin/category. CSP logs omit client IP and raw report fields.
func (l *SecurityLogger) LogCSPViolation(ip, reportType, directive, blockedURI string) {
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventCSPViolation,
		IP:        ip,
		Path:      "/server/reports/" + reportType,
		Details:   fmt.Sprintf("type=%s directive=%s blocked_uri=%s", reportType, directive, blockedURI),
	})
}

// LogBrowserReport records non-CSP Reporting API metadata without payload data.
func (l *SecurityLogger) LogBrowserReport(ip, reportType, mediaType string, reportCount int) {
	if reportCount < 0 {
		reportCount = 0
	}
	reportType = sanitizeSecurityLogField(reportType)
	mediaType = sanitizeSecurityLogField(mediaType)
	l.Log(SecurityEntry{
		Timestamp: time.Now(),
		Event:     SecurityEventBrowserReport,
		IP:        ip,
		Path:      "/server/reports/" + reportType,
		Details:   fmt.Sprintf("type=%s media_type=%s report_count=%d", reportType, mediaType, reportCount),
	})
}

// Rotate rotates the security log file
func (l *SecurityLogger) Rotate() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil
	}

	if err := l.file.Close(); err != nil {
		return fmt.Errorf("close security log before rotation: %w", err)
	}

	timestamp := time.Now().Format("20060102")
	rotatedPath := fmt.Sprintf("%s.%s", l.path, timestamp)

	if _, err := os.Stat(rotatedPath); err == nil {
		rotatedPath = fmt.Sprintf("%s.%s", l.path, time.Now().Format("20060102-150405"))
	}

	if err := os.Rename(l.path, rotatedPath); err != nil {
		return fmt.Errorf("rotate security log: %w", err)
	}
	return l.openFile()
}

// Close closes the security logger
func (l *SecurityLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	l.file = nil
	return nil
}

// ============================================================
// Audit Logger - Admin actions and configuration changes
// Per AI.md PART 25: ULID format IDs, Actor/Target, Categories, Severity
// ============================================================

// AuditAction represents an audit event type per AI.md PART 11
// Uses dot notation: category.action (e.g., config.updated, security.ip_blocked)
// This project uses two-tier authentication with no user accounts or sessions (AI.md PART 11 Authentication & Identity Rules).
type AuditAction string

const (
	// Configuration events (AI.md PART 11)
	AuditActionConfigChange         AuditAction = "config.updated"
	AuditActionConfigSMTPUpdated    AuditAction = "config.smtp_updated"
	AuditActionConfigSSLUpdated     AuditAction = "config.ssl_updated"
	AuditActionConfigSSLExpired     AuditAction = "config.ssl_expired"
	AuditActionConfigTorRegen       AuditAction = "config.tor_address_regenerated"
	AuditActionConfigBrandingUpdate AuditAction = "config.branding_updated"

	// Security events (AI.md PART 11)
	AuditActionRateLimitExceeded  AuditAction = "security.rate_limit_exceeded"
	AuditActionIPBlocked          AuditAction = "security.ip_blocked"
	AuditActionIPUnblocked        AuditAction = "security.ip_unblocked"
	AuditActionCountryBlocked     AuditAction = "security.country_blocked"
	AuditActionCSRFFailure        AuditAction = "security.csrf_failure"
	AuditActionInvalidToken       AuditAction = "security.invalid_token"
	AuditActionBruteForceDetected AuditAction = "security.brute_force_detected"
	AuditActionSuspiciousActivity AuditAction = "security.suspicious_activity"

	// Token events (AI.md PART 11)
	AuditActionTokenCreate  AuditAction = "token.created"
	AuditActionTokenRevoke  AuditAction = "token.revoked"
	AuditActionTokenExpired AuditAction = "token.expired"

	// Backup & System events (AI.md PART 11)
	AuditActionBackupCreate          AuditAction = "backup.created"
	AuditActionBackupRestore         AuditAction = "backup.restored"
	AuditActionBackupDelete          AuditAction = "backup.deleted"
	AuditActionBackupFailed          AuditAction = "backup.failed"
	AuditActionServerStarted         AuditAction = "server.started"
	AuditActionServerStopped         AuditAction = "server.stopped"
	AuditActionMaintenanceEntered    AuditAction = "server.maintenance_entered"
	AuditActionMaintenanceExited     AuditAction = "server.maintenance_exited"
	AuditActionSelfHealingExhausted  AuditAction = "server.self_healing_exhausted"
	AuditActionServerUpdated         AuditAction = "server.updated"
	AuditActionSchedulerTaskFail     AuditAction = "scheduler.task_failed"
	AuditActionSchedulerTaskRun      AuditAction = "scheduler.task_manual_run"
	AuditActionSchedulerTaskEnabled  AuditAction = "scheduler.task_enabled"
	AuditActionSchedulerTaskDisabled AuditAction = "scheduler.task_disabled"

	// PGP keypair events (AI.md PART 11 "GPG Keypair Management")
	AuditActionPGPKeyGenerated     AuditAction = "security.pgp_key_generated"
	AuditActionPGPKeyRotated       AuditAction = "security.pgp_key_rotated"
	AuditActionPGPKeyPublished     AuditAction = "security.pgp_key_published"
	AuditActionPGPPrivateKeyExport AuditAction = "security.private_key_exported"
	AuditActionPGPPrivateKeyImport AuditAction = "security.private_key_imported"
	AuditActionPGPKeyDeleted       AuditAction = "security.pgp_key_deleted"

	// Secret rotation events (AI.md PART 11 "Secret Rotation")
	AuditActionInstallationSecretRotated AuditAction = "security.installation_secret_rotated"
	AuditActionEncryptionKeyRotated      AuditAction = "security.encryption_key_rotated"
	AuditActionCookieSigningKeyRotated   AuditAction = "security.cookie_signing_key_rotated"

	// Compliance events (AI.md PART 12 "Compliance Audit Events")
	AuditActionConsentUpdated        AuditAction = "compliance.consent_updated"
	AuditActionDataExportRequested   AuditAction = "compliance.data_export_requested"
	AuditActionDataExportCompleted   AuditAction = "compliance.data_export_completed"
	AuditActionDataDeletionRequested AuditAction = "compliance.data_deletion_requested"
	AuditActionDataDeletionCompleted AuditAction = "compliance.data_deletion_completed"
	AuditActionComplianceReport      AuditAction = "compliance.report_generated"
	AuditActionAuditChainBroken      AuditAction = "security.audit_chain_broken"
)

// AuditCategoryCompliance groups the compliance.* events emitted by
// --maintenance data / --maintenance compliance (AI.md PART 12).
const AuditCategoryCompliance AuditCategory = "compliance"

// AuditCategory represents audit event categories per AI.md PART 11
type AuditCategory string

const (
	// Authentication events
	AuditCategoryAuth AuditCategory = "authentication"
	// Configuration changes
	AuditCategoryConfig AuditCategory = "configuration"
	// Security-related events
	AuditCategorySecurity AuditCategory = "security"
	// Backup/data operations
	AuditCategoryData AuditCategory = "backup"
	// Server/system operations
	AuditCategorySystem AuditCategory = "server"
	// Token events
	AuditCategoryTokens AuditCategory = "tokens"
)

// AuditSeverity represents audit event severity per AI.md PART 11 Severity Levels.
type AuditSeverity string

const (
	// Successful normal operations
	AuditSeverityInfo AuditSeverity = "info"
	// Failed attempts, recoverable issues
	AuditSeverityWarning AuditSeverity = "warn"
	// Failures requiring attention
	AuditSeverityError AuditSeverity = "error"
	// Security incidents, server failures
	AuditSeverityCritical AuditSeverity = "critical"
)

// AuditActor represents who performed the action per AI.md PART 11
type AuditActor struct {
	// Actor type is owner, operator, anonymous, or system.
	Type string `json:"type"`
	// Actor's user ID
	ID string `json:"id,omitempty"`
	// Username is retained for source compatibility but never written to audit logs.
	Username string `json:"-"`
	// IP address
	IP string `json:"ip,omitempty"`
	// User agent string
	UserAgent string `json:"user_agent,omitempty"`
}

// AuditTarget represents what the action was performed on per AI.md PART 11
type AuditTarget struct {
	// Target type (session, user, config, token, etc.)
	Type string `json:"type"`
	// Target ID
	ID string `json:"id,omitempty"`
	// Target name
	Name string `json:"name,omitempty"`
}

// AuditLogger logs administrative actions
type AuditLogger struct {
	mu                    sync.Mutex
	file                  *os.File
	path                  string
	remote                *RemoteDispatcher
	anchorPath            string
	lastHash              string
	entropy               io.Reader
	retention             AuditRetentionPolicy
	retentionConfigured   bool
	includeUserAgent      bool
	enabled               bool
	mirrorSink            func(AuditEntry) error
	pendingIntegrityIssue *AuditIntegrityIssue
	integrityReported     bool
}

// AuditEntry represents an audit log entry per AI.md PART 11 Audit Log Format.
// IDs are raw 26-character ULIDs.
type AuditEntry struct {
	// Raw 26-character ULID.
	ID string `json:"id"`
	// ISO 8601 timestamp with milliseconds, UTC
	Time time.Time `json:"time"`
	// Event type (e.g., admin.login)
	Event AuditAction `json:"event"`
	// Event category
	Category AuditCategory `json:"category"`
	// info, warn, error, critical
	Severity AuditSeverity `json:"severity"`
	// Who performed the action
	Actor AuditActor `json:"actor"`
	// What was acted upon
	Target *AuditTarget `json:"target,omitempty"`
	// Event-specific details
	Details map[string]interface{} `json:"details,omitempty"`
	// "success" or "failure"
	Result string `json:"result"`
	// Hash of the previous exact JSONL line, or the anchor for a new file.
	Prev string `json:"prev"`
	// Node ID (hostname of the server that generated the event)
	NodeID string `json:"node_id,omitempty"`
	// Where the event originated: web, api, mcp, cli, or scheduler.
	Source string `json:"source,omitempty"`
	// Reason for action (if provided)
	Reason string `json:"reason,omitempty"`
}

func (entry AuditEntry) MarshalJSON() ([]byte, error) {
	type auditEntryJSON struct {
		ID       string                 `json:"id"`
		Time     string                 `json:"time"`
		Event    AuditAction            `json:"event"`
		Category AuditCategory          `json:"category"`
		Severity AuditSeverity          `json:"severity"`
		Actor    AuditActor             `json:"actor"`
		Target   *AuditTarget           `json:"target,omitempty"`
		Details  map[string]interface{} `json:"details,omitempty"`
		Result   string                 `json:"result"`
		NodeID   string                 `json:"node_id,omitempty"`
		Source   string                 `json:"source,omitempty"`
		Reason   string                 `json:"reason,omitempty"`
		Prev     string                 `json:"prev"`
	}
	return json.Marshal(auditEntryJSON{
		ID: entry.ID, Time: entry.Time.UTC().Format("2006-01-02T15:04:05.000Z"),
		Event: entry.Event, Category: entry.Category, Severity: entry.Severity,
		Actor: entry.Actor, Target: entry.Target, Details: entry.Details,
		Result: entry.Result, NodeID: entry.NodeID, Source: entry.Source,
		Reason: entry.Reason, Prev: entry.Prev,
	})
}

// NewAuditLogger creates a new audit logger
func NewAuditLogger(path string) *AuditLogger {
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	l := &AuditLogger{
		path:             path,
		anchorPath:       filepath.Join(filepath.Dir(path), stem+".anchor"),
		lastHash:         strings.Repeat("0", sha256.Size*2),
		entropy:          rand.Reader,
		retention:        DefaultAuditRetentionPolicy(),
		includeUserAgent: true,
		enabled:          true,
	}
	reportLoggingError("open audit log", l.openFile())
	l.reportPendingIntegrityIssue()
	return l
}

func (l *AuditLogger) openFile() error {
	if l.path == "" {
		return nil
	}

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create audit log directory: %w", err)
	}

	// Startup assigns the system-mode group permissions before privilege drop;
	// new files default to 0600, and O_APPEND never truncates the audit chain.
	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	l.file = file
	tail, issue, err := verifyAuditFile(l.path, l.anchorPath)
	if err != nil {
		_ = file.Close()
		l.file = nil
		return err
	}
	l.lastHash = tail
	l.pendingIntegrityIssue = issue
	return nil
}

// generateAuditID generates a raw ULID audit ID per AI.md PART 11.
func (l *AuditLogger) generateAuditID() string {
	id := ulid.MustNew(ulid.Timestamp(time.Now()), l.entropy)
	return id.String()
}

func validAuditID(value string) bool {
	if len(value) != 26 || value[0] > '7' {
		return false
	}
	for index := range value {
		if !strings.ContainsRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", rune(value[index])) {
			return false
		}
	}
	return true
}

func sanitizeAuditUserAgent(value string) string {
	var sanitized strings.Builder
	for _, character := range value {
		if unicode.IsControl(character) {
			continue
		}
		if sanitized.Len()+utf8.RuneLen(character) > 256 {
			break
		}
		sanitized.WriteRune(character)
	}
	return sanitized.String()
}

// SetIncludeUserAgent applies the audit configuration to request actor metadata.
func (l *AuditLogger) SetIncludeUserAgent(enabled bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.includeUserAgent = enabled
}

// SetEnabled applies log.audit.enabled without changing the hash-chain state.
func (l *AuditLogger) SetEnabled(enabled bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.enabled = enabled
}

// SetMirrorSink registers the best-effort database mirror used after the
// authoritative audit file append has been synchronized.
func (l *AuditLogger) SetMirrorSink(sink func(AuditEntry) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mirrorSink = sink
}

// Log logs an audit event per AI.md PART 11
func (l *AuditLogger) Log(entry AuditEntry) {
	l.log(entry, true)
}

// LogQuiet writes an audit event to the audit file without contaminating
// machine-readable stdout output.
func (l *AuditLogger) LogQuiet(entry AuditEntry) {
	l.log(entry, false)
}

func (l *AuditLogger) log(entry AuditEntry, printConsole bool) {
	l.mu.Lock()
	if !l.enabled {
		l.mu.Unlock()
		return
	}

	// Generate ULID if not set
	if !validAuditID(entry.ID) {
		entry.ID = l.generateAuditID()
	}
	if entry.Time.IsZero() {
		entry.Time = time.Now().UTC().Truncate(time.Millisecond)
	} else {
		entry.Time = entry.Time.UTC().Truncate(time.Millisecond)
	}
	entry.Actor = normalizeAuditActor(entry.Actor)
	if !l.includeUserAgent || entry.Actor.Type == "system" {
		entry.Actor.UserAgent = ""
	} else {
		entry.Actor.UserAgent = sanitizeAuditUserAgent(entry.Actor.UserAgent)
	}
	entry.Prev = l.lastHash

	// JSON format for audit logs (easy to parse and analyze)
	data, marshalErr := json.Marshal(entry)
	if marshalErr != nil {
		l.mu.Unlock()
		reportLoggingError("marshal audit entry", marshalErr)
		return
	}

	shouldMirror := false
	if l.file != nil {
		line := append(data, '\n')
		if _, err := l.file.Write(line); err != nil {
			reportLoggingError("write audit log", err)
		} else {
			hash := sha256.Sum256(data)
			l.lastHash = hex.EncodeToString(hash[:])
			if err := auditFileSync(l.file); err != nil {
				reportLoggingError("sync audit log", err)
			} else {
				shouldMirror = true
			}
		}
	}
	l.remote.Enqueue("audit", string(entry.Severity), entry.Time, string(data))
	mirrorSink := l.mirrorSink
	l.mu.Unlock()
	if shouldMirror && mirrorSink != nil {
		if err := mirrorSink(entry); err != nil {
			reportLoggingError("audit.mirror_failed", err)
		}
	}

	if !printConsole {
		return
	}
	// Also print to stdout for visibility (pretty is OK for console per PART 11)
	status := strings.ToUpper(entry.Result)
	targetInfo := ""
	if entry.Target != nil {
		targetInfo = fmt.Sprintf(" target=%s:%s", entry.Target.Type, entry.Target.Name)
	}
	fmt.Printf("[AUDIT] %s [%s] %s actor=%s ip=%s%s\n",
		entry.ID, entry.Category, status, entry.Actor.Username, entry.Actor.IP, targetInfo)
}

func normalizeAuditActor(actor AuditActor) AuditActor {
	switch actor.Type {
	case "admin":
		actor.Type = "operator"
	case "user":
		actor.Type = "owner"
	case "visitor":
		actor.Type = "anonymous"
	}
	if actor.Type == "" {
		if actor.Username != "" {
			actor.Type = "operator"
		} else {
			actor.Type = "anonymous"
		}
	}
	if actor.Type == "system" || actor.Type == "anonymous" {
		actor.ID = ""
	}
	actor.Username = ""
	return actor
}

// resultFromBool converts bool to result string per AI.md PART 11
func resultFromBool(success bool) string {
	if success {
		return "success"
	}
	return "failure"
}

// LogConfigChange logs a configuration change per AI.md PART 11 Audit Log Events.
func (l *AuditLogger) LogConfigChange(user, ip, resource, details string) {
	l.Log(AuditEntry{
		Event:    AuditActionConfigChange,
		Category: AuditCategoryConfig,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: user, IP: ip},
		Target:   &AuditTarget{Type: "config", Name: resource},
		Details:  map[string]interface{}{"changed": details},
		Result:   "success",
	})
}

// LogTokenCreate logs a token creation per AI.md PART 11 Audit Log Events.
func (l *AuditLogger) LogTokenCreate(user, ip, tokenName string) {
	l.Log(AuditEntry{
		Event:    AuditActionTokenCreate,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: user, IP: ip},
		Target:   &AuditTarget{Type: "token", Name: tokenName},
		Result:   "success",
	})
}

// LogTokenRevoke logs a token revocation per AI.md PART 11 Audit Log Events.
func (l *AuditLogger) LogTokenRevoke(user, ip, tokenName string) {
	l.Log(AuditEntry{
		Event:    AuditActionTokenRevoke,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: user, IP: ip},
		Target:   &AuditTarget{Type: "token", Name: tokenName},
		Result:   "success",
	})
}

// LogBackupCreate logs a backup creation per AI.md PART 11 Audit Log Events.
func (l *AuditLogger) LogBackupCreate(user, ip, filename string) {
	l.Log(AuditEntry{
		Event:    AuditActionBackupCreate,
		Category: AuditCategoryData,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: user, IP: ip},
		Target:   &AuditTarget{Type: "backup", Name: filename},
		Result:   "success",
	})
}

// LogBackupRestore logs a backup restoration per AI.md PART 11 Audit Log Events.
func (l *AuditLogger) LogBackupRestore(user, ip, filename string, success bool) {
	severity := AuditSeverityInfo
	if !success {
		severity = AuditSeverityCritical
	}
	l.Log(AuditEntry{
		Event:    AuditActionBackupRestore,
		Category: AuditCategoryData,
		Severity: severity,
		Actor:    AuditActor{Username: user, IP: ip},
		Target:   &AuditTarget{Type: "backup", Name: filename},
		Result:   resultFromBool(success),
	})
}

// Rotate rotates the audit log file
func (l *AuditLogger) Rotate() error {
	l.mu.Lock()
	if !l.enabled {
		l.mu.Unlock()
		return nil
	}

	if l.file == nil {
		l.mu.Unlock()
		return nil
	}
	_, issue, verifyErr := verifyAuditFile(l.path, l.anchorPath)
	if verifyErr != nil {
		l.mu.Unlock()
		return verifyErr
	}
	if issue != nil && l.pendingIntegrityIssue == nil {
		l.pendingIntegrityIssue = issue
	}
	if err := writeAuditAnchor(l.anchorPath, l.lastHash); err != nil {
		l.mu.Unlock()
		return err
	}

	if err := l.file.Close(); err != nil {
		l.mu.Unlock()
		return fmt.Errorf("close audit log before rotation: %w", err)
	}

	rotatedPath, err := nextAuditRotationPath(l.path, time.Now().UTC())
	if err != nil {
		l.mu.Unlock()
		return fmt.Errorf("choose audit rotation filename: %w", err)
	}

	if err := os.Rename(l.path, rotatedPath); err != nil {
		l.mu.Unlock()
		return fmt.Errorf("rotate audit log: %w", err)
	}
	err = l.openFile()
	retention := l.retention
	l.mu.Unlock()
	if err == nil && l.retentionConfigured {
		_, err = l.CleanupAuditLogs(retention)
	}
	l.reportPendingIntegrityIssue()
	return err
}

func nextAuditRotationPath(path string, rotatedAt time.Time) (string, error) {
	base := fmt.Sprintf("%s.%s", path, rotatedAt.UTC().Format("2006-01-02"))
	for suffix := 0; ; suffix++ {
		candidate := base
		if suffix > 0 {
			candidate = fmt.Sprintf("%s.%d", base, suffix)
		}
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		} else if err != nil {
			return "", err
		}
	}
}

// AuditIntegrityIssue identifies a broken JSONL chain without exposing entry content.
type AuditIntegrityIssue struct {
	File   string
	Line   int
	Reason string
}

// VerifyAuditLog verifies the current audit file against its rotation anchor.
func VerifyAuditLog(path string) (int, *AuditIntegrityIssue, error) {
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	_, issue, err := verifyAuditFile(path, filepath.Join(filepath.Dir(path), stem+".anchor"))
	if err != nil {
		return 0, nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, issue, nil
		}
		return 0, nil, err
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	entries := 0
	for scanner.Scan() {
		if scanner.Text() != "" {
			entries++
		}
	}
	scanErr := scanner.Err()
	closeErr := file.Close()
	if scanErr != nil {
		return entries, issue, scanErr
	}
	if closeErr != nil {
		return entries, issue, fmt.Errorf("close audit log after verification: %w", closeErr)
	}
	return entries, issue, nil
}

func (l *AuditLogger) reportPendingIntegrityIssue() {
	l.mu.Lock()
	issue := l.pendingIntegrityIssue
	if issue == nil || l.integrityReported {
		l.mu.Unlock()
		return
	}
	l.integrityReported = true
	l.pendingIntegrityIssue = nil
	l.mu.Unlock()
	details := map[string]interface{}{"file": filepath.Base(issue.File)}
	if issue.Line > 0 {
		details["line"] = issue.Line
	} else {
		details["reason"] = issue.Reason
	}
	l.LogEventQuiet(AuditActionAuditChainBroken, AuditCategorySecurity, AuditSeverityCritical,
		AuditActor{Type: "system"}, &AuditTarget{Type: "audit_log", Name: filepath.Base(issue.File)},
		"failure", details, "")
}

func verifyAuditFile(path, anchorPath string) (string, *AuditIntegrityIssue, error) {
	zeroHash := strings.Repeat("0", sha256.Size*2)
	anchor := zeroHash
	anchorExists := false
	if raw, err := os.ReadFile(anchorPath); err == nil {
		anchor = strings.TrimSpace(string(raw))
		anchorExists = true
		if len(anchor) != sha256.Size*2 {
			return zeroHash, &AuditIntegrityIssue{File: path, Reason: "anchor_mismatch"}, nil
		}
		if _, err := hex.DecodeString(anchor); err != nil || strings.ToLower(anchor) != anchor {
			return zeroHash, &AuditIntegrityIssue{File: path, Reason: "anchor_mismatch"}, nil
		}
	} else if !os.IsNotExist(err) {
		return zeroHash, nil, fmt.Errorf("read audit anchor: %w", err)
	}

	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			if anchorExists {
				return anchor, nil, nil
			}
			return zeroHash, nil, nil
		}
		return zeroHash, nil, fmt.Errorf("open audit log for verification: %w", err)
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	expected := anchor
	lastHash := anchor
	lineNumber := 0
	var issue *AuditIntegrityIssue
	for scanner.Scan() {
		lineNumber++
		line := scanner.Bytes()
		var entry struct {
			Prev string `json:"prev"`
		}
		if err := json.Unmarshal(line, &entry); err != nil {
			if issue == nil {
				issue = &AuditIntegrityIssue{File: path, Line: lineNumber}
			}
		} else if entry.Prev != expected && issue == nil {
			reason := ""
			if lineNumber == 1 && !anchorExists && entry.Prev != zeroHash {
				reason = "anchor_missing"
			} else if lineNumber == 1 {
				reason = "anchor_mismatch"
			}
			issue = &AuditIntegrityIssue{File: path, Line: lineNumber, Reason: reason}
		}
		hash := sha256.Sum256(line)
		lastHash = hex.EncodeToString(hash[:])
		expected = lastHash
	}
	scanErr := scanner.Err()
	closeErr := file.Close()
	if scanErr != nil {
		return lastHash, issue, fmt.Errorf("scan audit log for verification: %w", scanErr)
	}
	if closeErr != nil {
		return lastHash, issue, fmt.Errorf("close audit log after verification: %w", closeErr)
	}
	return lastHash, issue, nil
}

func writeAuditAnchor(path, hash string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("open audit anchor: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return fmt.Errorf("set audit anchor permissions: %w", err)
	}
	if _, err := io.WriteString(file, hash+"\n"); err != nil {
		_ = file.Close()
		return fmt.Errorf("write audit anchor: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync audit anchor: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close audit anchor: %w", err)
	}
	return nil
}

// Close closes the audit logger
func (l *AuditLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	l.file = nil
	return nil
}

// ============================================================
// Audit Query and Export Functions per AI.md PART 11
// ============================================================

// AuditQueryOptions defines filtering options for querying audit logs
type AuditQueryOptions struct {
	// Filter by category (authentication, admin, configuration, etc.)
	Category AuditCategory
	// Filter by event type (admin.login, user.created, etc.)
	Event AuditAction
	// Filter by actor username
	ActorUsername string
	// Filter by actor IP
	ActorIP string
	// Filter by target type
	TargetType string
	// Filter by target name
	TargetName string
	// Filter by result (success/failure)
	Result string
	// Filter by severity
	Severity AuditSeverity
	// Start time for range query (inclusive)
	StartTime time.Time
	// End time for range query (inclusive)
	EndTime time.Time
	// Maximum number of entries to return (0 = unlimited)
	Limit int
	// Number of entries to skip (for pagination)
	Offset int
}

// AuditQueryResult contains the results of an audit log query
type AuditQueryResult struct {
	// Total number of matching entries (before limit/offset)
	Total int `json:"total"`
	// Number of entries returned
	Count int `json:"count"`
	// The audit entries
	Entries []AuditEntry `json:"entries"`
	// Query duration in milliseconds
	DurationMs int64 `json:"duration_ms"`
}

// AuditExportFormat defines the export format
type AuditExportFormat string

const (
	AuditExportJSON AuditExportFormat = "json"
	AuditExportCSV  AuditExportFormat = "csv"
)

// QueryAuditLogs queries audit logs with filtering options
// Reads the audit log file and returns matching entries
func (l *AuditLogger) QueryAuditLogs(opts AuditQueryOptions) (result *AuditQueryResult, retErr error) {
	start := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	// Open the log file for reading
	file, err := os.Open(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			return &AuditQueryResult{
				Total:      0,
				Count:      0,
				Entries:    []AuditEntry{},
				DurationMs: time.Since(start).Milliseconds(),
			}, nil
		}
		return nil, fmt.Errorf("failed to open audit log: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close audit log after query: %w", closeErr))
		}
	}()

	var allMatching []AuditEntry
	scanner := NewLineScanner(file)

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}

		var entry AuditEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}

		if matchesAuditFilter(entry, opts) {
			allMatching = append(allMatching, entry)
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading audit log: %w", err)
	}

	// Sort by time descending (newest first)
	sort.Slice(allMatching, func(i, j int) bool {
		return allMatching[i].Time.After(allMatching[j].Time)
	})

	total := len(allMatching)

	// Apply offset
	if opts.Offset > 0 && opts.Offset < len(allMatching) {
		allMatching = allMatching[opts.Offset:]
	} else if opts.Offset >= len(allMatching) {
		allMatching = []AuditEntry{}
	}

	// Apply limit
	if opts.Limit > 0 && opts.Limit < len(allMatching) {
		allMatching = allMatching[:opts.Limit]
	}

	return &AuditQueryResult{
		Total:      total,
		Count:      len(allMatching),
		Entries:    allMatching,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

// matchesAuditFilter checks if an entry matches the query options
func matchesAuditFilter(entry AuditEntry, opts AuditQueryOptions) bool {
	// Filter by category
	if opts.Category != "" && entry.Category != opts.Category {
		return false
	}

	// Filter by event
	if opts.Event != "" && entry.Event != opts.Event {
		return false
	}

	// Filter by actor username
	if opts.ActorUsername != "" && entry.Actor.Username != opts.ActorUsername {
		return false
	}

	// Filter by actor IP
	if opts.ActorIP != "" && entry.Actor.IP != opts.ActorIP {
		return false
	}

	// Filter by target type
	if opts.TargetType != "" {
		if entry.Target == nil || entry.Target.Type != opts.TargetType {
			return false
		}
	}

	// Filter by target name
	if opts.TargetName != "" {
		if entry.Target == nil || entry.Target.Name != opts.TargetName {
			return false
		}
	}

	// Filter by result
	if opts.Result != "" && entry.Result != opts.Result {
		return false
	}

	// Filter by severity
	if opts.Severity != "" && entry.Severity != opts.Severity {
		return false
	}

	// Filter by start time
	if !opts.StartTime.IsZero() && entry.Time.Before(opts.StartTime) {
		return false
	}

	// Filter by end time
	if !opts.EndTime.IsZero() && entry.Time.After(opts.EndTime) {
		return false
	}

	return true
}

// ExportAuditLogs exports audit logs to the specified format
func (l *AuditLogger) ExportAuditLogs(opts AuditQueryOptions, format AuditExportFormat, w io.Writer) error {
	result, err := l.QueryAuditLogs(opts)
	if err != nil {
		return err
	}

	switch format {
	case AuditExportJSON:
		return exportAuditJSON(result.Entries, w)
	case AuditExportCSV:
		return exportAuditCSV(result.Entries, w)
	default:
		return fmt.Errorf("unsupported export format: %s", format)
	}
}

// exportAuditJSON exports audit entries to JSON format
func exportAuditJSON(entries []AuditEntry, w io.Writer) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(entries)
}

// exportAuditCSV exports audit entries to CSV format
func exportAuditCSV(entries []AuditEntry, w io.Writer) error {
	// Write CSV header
	header := "id,time,event,category,severity,actor_username,actor_ip,target_type,target_name,result,reason\n"
	if _, err := w.Write([]byte(header)); err != nil {
		return err
	}

	for _, e := range entries {
		targetType := ""
		targetName := ""
		if e.Target != nil {
			targetType = e.Target.Type
			targetName = e.Target.Name
		}

		line := fmt.Sprintf("%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s\n",
			csvEscape(e.ID),
			e.Time.Format(time.RFC3339),
			csvEscape(string(e.Event)),
			csvEscape(string(e.Category)),
			csvEscape(string(e.Severity)),
			csvEscape(e.Actor.Username),
			csvEscape(e.Actor.IP),
			csvEscape(targetType),
			csvEscape(targetName),
			csvEscape(e.Result),
			csvEscape(e.Reason),
		)
		if _, err := w.Write([]byte(line)); err != nil {
			return err
		}
	}

	return nil
}

// csvEscape escapes a string for CSV output
func csvEscape(s string) string {
	if strings.ContainsAny(s, ",\"\n\r") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// LineScanner wraps bufio.Scanner for reading lines
type LineScanner struct {
	scanner *bufio.Scanner
}

// NewLineScanner creates a new line scanner
func NewLineScanner(r io.Reader) *LineScanner {
	scanner := bufio.NewScanner(r)
	// Increase buffer size for potentially long JSON lines
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024)
	return &LineScanner{scanner: scanner}
}

// Scan advances the scanner
func (s *LineScanner) Scan() bool {
	return s.scanner.Scan()
}

// Text returns the current line
func (s *LineScanner) Text() string {
	return s.scanner.Text()
}

// Err returns any scanning error
func (s *LineScanner) Err() error {
	return s.scanner.Err()
}

// ============================================================
// Additional Audit Logging Helper Methods per AI.md PART 11
// ============================================================

// LogEvent logs a generic audit event with full control over all fields
func (l *AuditLogger) LogEvent(event AuditAction, category AuditCategory, severity AuditSeverity, actor AuditActor, target *AuditTarget, result string, details map[string]interface{}, reason string) {
	l.Log(AuditEntry{
		Event:    event,
		Category: category,
		Severity: severity,
		Actor:    actor,
		Target:   target,
		Result:   result,
		Details:  details,
		Reason:   reason,
	})
}

// LogEventQuiet logs an audit event without writing a console line.
func (l *AuditLogger) LogEventQuiet(event AuditAction, category AuditCategory, severity AuditSeverity, actor AuditActor, target *AuditTarget, result string, details map[string]interface{}, reason string) {
	l.LogQuiet(AuditEntry{
		Event:    event,
		Category: category,
		Severity: severity,
		Actor:    actor,
		Target:   target,
		Result:   result,
		Details:  details,
		Reason:   reason,
	})
}

// LogLoginFailed logs a failed login attempt
// LogIPBlocked logs IP blocking
func (l *AuditLogger) LogIPBlocked(actor, ip, blockedIP, reason string) {
	l.Log(AuditEntry{
		Event:    AuditActionIPBlocked,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityWarning,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "ip", Name: blockedIP},
		Result:   "success",
		Reason:   reason,
	})
}

// LogIPUnblocked logs IP unblocking
func (l *AuditLogger) LogIPUnblocked(actor, ip, unblockedIP string) {
	l.Log(AuditEntry{
		Event:    AuditActionIPUnblocked,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "ip", Name: unblockedIP},
		Result:   "success",
	})
}

// LogRateLimitExceeded logs rate limit exceeded
func (l *AuditLogger) LogRateLimitExceeded(ip, path string, limit int) {
	l.Log(AuditEntry{
		Event:    AuditActionRateLimitExceeded,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityWarning,
		Actor:    AuditActor{IP: ip},
		Target:   &AuditTarget{Type: "endpoint", Name: path},
		Result:   "blocked",
		Details:  map[string]interface{}{"limit": limit},
	})
}

// LogBruteForceDetected logs brute force detection
func (l *AuditLogger) LogBruteForceDetected(ip, path string, attempts int) {
	l.Log(AuditEntry{
		Event:    AuditActionBruteForceDetected,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityCritical,
		Actor:    AuditActor{IP: ip},
		Target:   &AuditTarget{Type: "endpoint", Name: path},
		Result:   "detected",
		Details:  map[string]interface{}{"attempts": attempts},
	})
}

// LogCSRFFailure logs CSRF token failure
func (l *AuditLogger) LogCSRFFailure(ip, path string) {
	l.Log(AuditEntry{
		Event:    AuditActionCSRFFailure,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityWarning,
		Actor:    AuditActor{IP: ip},
		Target:   &AuditTarget{Type: "endpoint", Name: path},
		Result:   "failure",
	})
}

// LogInvalidToken logs invalid token usage
func (l *AuditLogger) LogInvalidToken(ip, path, tokenType string) {
	l.Log(AuditEntry{
		Event:    AuditActionInvalidToken,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityWarning,
		Actor:    AuditActor{IP: ip},
		Target:   &AuditTarget{Type: "endpoint", Name: path},
		Result:   "failure",
		Details:  map[string]interface{}{"token_type": tokenType},
	})
}

// LogBackupDelete logs backup deletion
func (l *AuditLogger) LogBackupDelete(actor, ip, filename string) {
	l.Log(AuditEntry{
		Event:    AuditActionBackupDelete,
		Category: AuditCategoryData,
		Severity: AuditSeverityWarning,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "backup", Name: filename},
		Result:   "success",
	})
}

// LogBackupFailed logs backup failure
func (l *AuditLogger) LogBackupFailed(actor, ip, reason string) {
	l.Log(AuditEntry{
		Event:    AuditActionBackupFailed,
		Category: AuditCategoryData,
		Severity: AuditSeverityError,
		Actor:    AuditActor{Username: actor, IP: ip},
		Result:   "failure",
		Reason:   reason,
	})
}

// LogPGPKeyGenerated logs a PGP keypair generation event per AI.md PART 11
// "GPG Keypair Management".
func (l *AuditLogger) LogPGPKeyGenerated(actor, ip, fingerprint string) {
	l.Log(AuditEntry{
		Event:    AuditActionPGPKeyGenerated,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "pgp_keypair", Name: fingerprint},
		Result:   "success",
	})
}

// LogPGPKeyRotated logs a PGP keypair rotation event per AI.md PART 11
// "GPG Keypair Management".
func (l *AuditLogger) LogPGPKeyRotated(actor, ip, oldFingerprint, newFingerprint string) {
	l.Log(AuditEntry{
		Event:    AuditActionPGPKeyRotated,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "pgp_keypair", Name: newFingerprint},
		Details:  map[string]interface{}{"previous_fingerprint": oldFingerprint},
		Result:   "success",
	})
}

// LogPGPKeyPublished logs a keyserver publish attempt per AI.md PART 11
// "GPG Keypair Management".
func (l *AuditLogger) LogPGPKeyPublished(actor, ip, fingerprint string, keyservers []string, success bool) {
	l.Log(AuditEntry{
		Event:    AuditActionPGPKeyPublished,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "pgp_keypair", Name: fingerprint},
		Details:  map[string]interface{}{"keyservers": keyservers},
		Result:   resultFromBool(success),
	})
}

// LogPGPPrivateKeyExport logs a private key export per AI.md PART 11
// "GPG Keypair Management" — a sensitive operation. The audit entry includes
// the operator IP and the reason text the operator was required to type.
func (l *AuditLogger) LogPGPPrivateKeyExport(actor, operatorIP, reasonText string) {
	l.Log(AuditEntry{
		Event:    AuditActionPGPPrivateKeyExport,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityCritical,
		Actor:    AuditActor{Username: actor, IP: operatorIP},
		Target:   &AuditTarget{Type: "pgp_keypair", Name: "private_key"},
		Result:   "success",
		Reason:   reasonText,
	})
}

// LogPGPPrivateKeyImport logs a private key import per AI.md PART 11
// "GPG Keypair Management" — a sensitive operation.
func (l *AuditLogger) LogPGPPrivateKeyImport(actor, operatorIP, reasonText string, identityMismatch bool) {
	l.Log(AuditEntry{
		Event:    AuditActionPGPPrivateKeyImport,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityCritical,
		Actor:    AuditActor{Username: actor, IP: operatorIP},
		Target:   &AuditTarget{Type: "pgp_keypair", Name: "private_key"},
		Details:  map[string]interface{}{"identity_mismatch": identityMismatch},
		Result:   "success",
		Reason:   reasonText,
	})
}

// LogPGPPrivateKeyDelete logs a PGP keypair deletion per AI.md PART 11
// "GPG Keypair Management" — a sensitive operation.
func (l *AuditLogger) LogPGPPrivateKeyDelete(actor, operatorIP, fingerprint, reasonText string) {
	l.Log(AuditEntry{
		Event:    AuditActionPGPKeyDeleted,
		Category: AuditCategorySecurity,
		Severity: AuditSeverityCritical,
		Actor:    AuditActor{Username: actor, IP: operatorIP},
		Target:   &AuditTarget{Type: "pgp_keypair", Name: fingerprint},
		Result:   "success",
		Reason:   reasonText,
	})
}

// LogServerStarted logs server startup
func (l *AuditLogger) LogServerStarted(version, nodeID string, modes ...string) {
	details := map[string]interface{}{"version": version}
	if len(modes) > 0 && modes[0] != "" {
		details["mode"] = modes[0]
	}
	l.Log(AuditEntry{
		Event:    AuditActionServerStarted,
		Category: AuditCategorySystem,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Type: "system", Username: "system"},
		Result:   "success",
		Details:  details,
		NodeID:   nodeID,
	})
}

// LogServerStopped logs server shutdown
func (l *AuditLogger) LogServerStopped(reason, nodeID string) {
	l.Log(AuditEntry{
		Event:    AuditActionServerStopped,
		Category: AuditCategorySystem,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Type: "system", Username: "system"},
		Result:   "success",
		Reason:   reason,
		NodeID:   nodeID,
	})
}

// LogMaintenanceEntered logs entering maintenance mode
func (l *AuditLogger) LogMaintenanceEntered(actor, ip, reason string) {
	l.Log(AuditEntry{
		Event:    AuditActionMaintenanceEntered,
		Category: AuditCategorySystem,
		Severity: AuditSeverityWarning,
		Actor:    AuditActor{Username: actor, IP: ip},
		Result:   "success",
		Reason:   reason,
	})
}

// LogMaintenanceExited logs exiting maintenance mode
func (l *AuditLogger) LogMaintenanceExited(actor, ip string) {
	l.Log(AuditEntry{
		Event:    AuditActionMaintenanceExited,
		Category: AuditCategorySystem,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: actor, IP: ip},
		Result:   "success",
	})
}

// LogConfigUpdated logs configuration update with specific field
func (l *AuditLogger) LogConfigUpdated(actor, ip, configSection, field string, oldValue, newValue interface{}) {
	l.Log(AuditEntry{
		Event:    AuditActionConfigChange,
		Category: AuditCategoryConfig,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "config", Name: configSection + "." + field},
		Result:   "success",
		Details:  map[string]interface{}{"field": field, "old_value": oldValue, "new_value": newValue},
	})
}

// LogSMTPUpdated logs SMTP configuration update
func (l *AuditLogger) LogSMTPUpdated(actor, ip string) {
	l.Log(AuditEntry{
		Event:    AuditActionConfigSMTPUpdated,
		Category: AuditCategoryConfig,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "config", Name: "smtp"},
		Result:   "success",
	})
}

// LogSSLUpdated logs SSL configuration update
func (l *AuditLogger) LogSSLUpdated(actor, ip, domain string) {
	l.Log(AuditEntry{
		Event:    AuditActionConfigSSLUpdated,
		Category: AuditCategoryConfig,
		Severity: AuditSeverityInfo,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "ssl", Name: domain},
		Result:   "success",
	})
}

// LogSchedulerTaskFailed logs scheduler task failure
func (l *AuditLogger) LogSchedulerTaskFailed(taskName, reason string) {
	l.Log(AuditEntry{
		Event:    AuditActionSchedulerTaskFail,
		Category: AuditCategorySystem,
		Severity: AuditSeverityError,
		Actor:    AuditActor{Type: "system"},
		Target:   &AuditTarget{Type: "task", Name: taskName},
		Result:   "failure",
		Reason:   reason,
	})
}

// LogSchedulerTaskManualRun logs manual scheduler task execution
func (l *AuditLogger) LogSchedulerTaskManualRun(actor, ip, taskName string, success bool) {
	severity := AuditSeverityInfo
	if !success {
		severity = AuditSeverityError
	}
	l.Log(AuditEntry{
		Event:    AuditActionSchedulerTaskRun,
		Category: AuditCategorySystem,
		Severity: severity,
		Actor:    AuditActor{Username: actor, IP: ip},
		Target:   &AuditTarget{Type: "task", Name: taskName},
		Result:   resultFromBool(success),
	})
}

// ============================================================
// Audit Log Retention and Cleanup per AI.md PART 11
// ============================================================

// AuditRetentionPolicy defines age- or count-based retention for rotated audit
// logs per AI.md PART 11 "Audit Log Retention".
// Retention only ever deletes ROTATED files - the live audit.log is append-only
// and is never rewritten or truncated (AI.md PART 11 Audit Log Integrity:
// "Application can only append, never modify or delete entries",
// "Only log rotation can remove old entries").
type AuditRetentionPolicy struct {
	// MaxAge is how long a rotated audit log is kept.
	// Zero is `keep: none` - rotated logs are deleted immediately.
	// Negative is `keep: forever` - rotated logs are never deleted.
	MaxAge   time.Duration
	MaxFiles int
}

// DefaultAuditRetentionPolicy returns the default retention policy.
// Per AI.md PART 11 "Sane Defaults" the default is `keep: none` - rotated
// audit logs are deleted on rotation and no history is kept.
func DefaultAuditRetentionPolicy() AuditRetentionPolicy {
	return AuditRetentionPolicy{MaxAge: 0}
}

// AuditRetentionPolicyFromKeep parses the audit log keep value from server.yml.
func AuditRetentionPolicyFromKeep(value string) (AuditRetentionPolicy, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "", "none":
		return DefaultAuditRetentionPolicy(), nil
	case "forever":
		return AuditRetentionPolicy{MaxAge: -1}, nil
	}
	if amount, err := strconv.Atoi(value); err == nil {
		if amount > 0 {
			return AuditRetentionPolicy{MaxFiles: amount}, nil
		}
		return AuditRetentionPolicy{}, fmt.Errorf("invalid audit log retention %q", value)
	}
	if len(value) < 2 {
		return AuditRetentionPolicy{}, fmt.Errorf("invalid audit log retention %q", value)
	}
	amount, err := strconv.Atoi(value[:len(value)-1])
	if err != nil || amount < 1 {
		return AuditRetentionPolicy{}, fmt.Errorf("invalid audit log retention %q", value)
	}
	var unit time.Duration
	switch value[len(value)-1] {
	case 'w':
		unit = 7 * 24 * time.Hour
	case 'd':
		unit = 24 * time.Hour
	case 'm':
		unit = 30 * 24 * time.Hour
		if amount == 12 {
			unit = (365 * 24 * time.Hour) / 12
		}
	default:
		return AuditRetentionPolicy{}, fmt.Errorf("invalid audit log retention unit in %q", value)
	}
	return AuditRetentionPolicy{MaxAge: time.Duration(amount) * unit}, nil
}

// SetRetention installs the effective policy and immediately removes expired
// rotated audit files.
func (l *AuditLogger) SetRetention(policy AuditRetentionPolicy) error {
	l.mu.Lock()
	l.retention = policy
	l.retentionConfigured = true
	l.mu.Unlock()
	_, err := l.CleanupAuditLogs(policy)
	return err
}

// CleanupAuditLogs deletes rotated audit log files that have outlived the
// retention policy and returns the number of files removed.
// Per AI.md PART 11 Audit Log Integrity, the live audit.log is append-only: it is
// never rewritten, truncated, or pruned entry-by-entry. Only rotated files
// (audit.log.2025-01-15[.N], optionally .gz) are ever removed.
func (l *AuditLogger) CleanupAuditLogs(policy AuditRetentionPolicy) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.path == "" {
		return 0, nil
	}

	// keep: forever - nothing is ever deleted
	if policy.MaxAge < 0 {
		return 0, nil
	}

	matches, err := filepath.Glob(l.path + ".*")
	if err != nil {
		return 0, fmt.Errorf("failed to list rotated audit logs: %w", err)
	}

	type rotatedFile struct {
		path string
		info os.FileInfo
	}
	files := make([]rotatedFile, 0, len(matches))
	for _, path := range matches {
		info, err := os.Stat(path)
		if err == nil && !info.IsDir() {
			files = append(files, rotatedFile{path: path, info: info})
		}
	}
	if policy.MaxFiles > 0 {
		sort.SliceStable(files, func(left, right int) bool {
			if files[left].info.ModTime().Equal(files[right].info.ModTime()) {
				return files[left].path > files[right].path
			}
			return files[left].info.ModTime().After(files[right].info.ModTime())
		})
	}
	cutoff := time.Now().UTC().Add(-policy.MaxAge)
	removed := 0

	for index, file := range files {
		remove := policy.MaxFiles == 0 && policy.MaxAge == 0
		if policy.MaxFiles > 0 {
			remove = index >= policy.MaxFiles
		}
		if policy.MaxAge > 0 {
			remove = rotatedBefore(file.path, l.path, file.info, cutoff)
		}
		if !remove {
			continue
		}
		if err := os.Remove(file.path); err != nil {
			return removed, fmt.Errorf("failed to remove rotated audit log %s: %w", file.path, err)
		}
		removed++
	}

	return removed, nil
}

// rotatedBefore reports whether a rotated audit log predates cutoff. The UTC
// date in the filename is authoritative; unrecognized suffixes use file time.
func rotatedBefore(path, basePath string, info os.FileInfo, cutoff time.Time) bool {
	suffix := strings.TrimPrefix(path, basePath+".")
	suffix = strings.TrimSuffix(suffix, ".gz")
	dateSuffix := suffix
	if date, number, ok := strings.Cut(suffix, "."); ok {
		if parsed, err := strconv.Atoi(number); err == nil && parsed > 0 {
			dateSuffix = date
		}
	}
	if ts, err := time.Parse("2006-01-02", dateSuffix); err == nil {
		return ts.Before(cutoff)
	}
	return info.ModTime().Before(cutoff)
}

// GetAuditStats returns statistics about the audit log
func (l *AuditLogger) GetAuditStats() (stats *AuditStats, retErr error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	stats = &AuditStats{
		ByCategory: make(map[AuditCategory]int),
		BySeverity: make(map[AuditSeverity]int),
		ByResult:   make(map[string]int),
	}

	file, err := os.Open(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			return stats, nil
		}
		return nil, fmt.Errorf("failed to open audit log: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close audit log after statistics: %w", closeErr))
		}
	}()

	scanner := NewLineScanner(file)

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}

		var entry AuditEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}

		stats.TotalEntries++
		stats.ByCategory[entry.Category]++
		stats.BySeverity[entry.Severity]++
		stats.ByResult[entry.Result]++

		if stats.OldestEntry.IsZero() || entry.Time.Before(stats.OldestEntry) {
			stats.OldestEntry = entry.Time
		}
		if entry.Time.After(stats.NewestEntry) {
			stats.NewestEntry = entry.Time
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading audit log: %w", err)
	}

	return stats, nil
}

// AuditStats contains audit log statistics
type AuditStats struct {
	TotalEntries int                   `json:"total_entries"`
	OldestEntry  time.Time             `json:"oldest_entry"`
	NewestEntry  time.Time             `json:"newest_entry"`
	ByCategory   map[AuditCategory]int `json:"by_category"`
	BySeverity   map[AuditSeverity]int `json:"by_severity"`
	ByResult     map[string]int        `json:"by_result"`
}

// ============================================================
// Error Logger - Error messages only per PART 21
// ============================================================

// ErrorLogger logs error messages to error.log
type ErrorLogger struct {
	mu     sync.Mutex
	file   *os.File
	path   string
	remote *RemoteDispatcher
	// "text", "json"
	format string
	stdout bool
}

// ErrorEntry represents an error log entry
type ErrorEntry struct {
	Timestamp time.Time              `json:"timestamp"`
	Level     string                 `json:"level"`
	Message   string                 `json:"message"`
	Error     string                 `json:"error,omitempty"`
	File      string                 `json:"file,omitempty"`
	Line      int                    `json:"line,omitempty"`
	Stack     string                 `json:"stack,omitempty"`
	Fields    map[string]interface{} `json:"fields,omitempty"`
}

// NewErrorLogger creates a new error logger
func NewErrorLogger(path string) *ErrorLogger {
	l := &ErrorLogger{
		path:   path,
		format: "text",
		stdout: true,
	}
	reportLoggingError("open error log", l.openFile())
	return l
}

func (l *ErrorLogger) openFile() error {
	if l.path == "" {
		return nil
	}

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create error log directory: %w", err)
	}

	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	l.file = file
	return nil
}

// SetFormat sets the log format
func (l *ErrorLogger) SetFormat(format string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.format = format
}

// SetStdout enables/disables stdout output
func (l *ErrorLogger) SetStdout(enabled bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stdout = enabled
}

// Log logs an error entry
func (l *ErrorLogger) Log(entry ErrorEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now()
	}
	if entry.Level == "" {
		entry.Level = "ERROR"
	}

	var line string
	if l.format == "json" {
		data, _ := json.Marshal(entry)
		line = string(data)
	} else {
		line = fmt.Sprintf("[%s] [%s] %s",
			entry.Timestamp.Format("2006-01-02 15:04:05"),
			entry.Level,
			entry.Message,
		)
		if entry.Error != "" {
			line += fmt.Sprintf(" error=%s", entry.Error)
		}
		if entry.File != "" {
			line += fmt.Sprintf(" (%s:%d)", entry.File, entry.Line)
		}
		if len(entry.Fields) > 0 {
			for k, v := range entry.Fields {
				line += fmt.Sprintf(" %s=%v", k, v)
			}
		}
	}

	if l.file != nil {
		_, err := l.file.WriteString(line + "\n")
		reportLoggingError("write error log", err)
	}
	if l.stdout {
		fmt.Println("[ERROR] " + line)
	}
	l.remote.Enqueue("error", entry.Level, entry.Timestamp, line)
}

// Error logs an error message
func (l *ErrorLogger) Error(msg string, err error, fields ...map[string]interface{}) {
	entry := ErrorEntry{
		Timestamp: time.Now(),
		Level:     "ERROR",
		Message:   msg,
	}
	if err != nil {
		entry.Error = err.Error()
	}
	if len(fields) > 0 {
		entry.Fields = fields[0]
	}
	l.Log(entry)
}

// ErrorWithStack logs an error with stack trace
func (l *ErrorLogger) ErrorWithStack(msg string, err error, stack string, fields ...map[string]interface{}) {
	entry := ErrorEntry{
		Timestamp: time.Now(),
		Level:     "ERROR",
		Message:   msg,
		Stack:     stack,
	}
	if err != nil {
		entry.Error = err.Error()
	}
	if len(fields) > 0 {
		entry.Fields = fields[0]
	}
	l.Log(entry)
}

// Fatal logs a fatal error
func (l *ErrorLogger) Fatal(msg string, err error, fields ...map[string]interface{}) {
	entry := ErrorEntry{
		Timestamp: time.Now(),
		Level:     "FATAL",
		Message:   msg,
	}
	if err != nil {
		entry.Error = err.Error()
	}
	if len(fields) > 0 {
		entry.Fields = fields[0]
	}
	l.Log(entry)
}

// Rotate rotates the error log file
func (l *ErrorLogger) Rotate() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil
	}

	if err := l.file.Close(); err != nil {
		return fmt.Errorf("close error log before rotation: %w", err)
	}

	timestamp := time.Now().Format("20060102")
	rotatedPath := fmt.Sprintf("%s.%s", l.path, timestamp)

	if _, err := os.Stat(rotatedPath); err == nil {
		rotatedPath = fmt.Sprintf("%s.%s", l.path, time.Now().Format("20060102-150405"))
	}

	if err := os.Rename(l.path, rotatedPath); err != nil {
		return fmt.Errorf("rotate error log: %w", err)
	}
	return l.openFile()
}

// Close closes the error logger
func (l *ErrorLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	l.file = nil
	return nil
}

// ============================================================
// Debug Logger - Debug messages (dev mode only) per PART 21
// ============================================================

// DebugLogger logs debug messages to debug.log
type DebugLogger struct {
	mu     sync.Mutex
	file   *os.File
	path   string
	remote *RemoteDispatcher
	// "text", "json"
	format  string
	enabled bool
	stdout  bool
}

// DebugEntry represents a debug log entry
type DebugEntry struct {
	Timestamp time.Time              `json:"timestamp"`
	Level     string                 `json:"level"`
	Message   string                 `json:"message"`
	File      string                 `json:"file,omitempty"`
	Line      int                    `json:"line,omitempty"`
	Function  string                 `json:"function,omitempty"`
	Fields    map[string]interface{} `json:"fields,omitempty"`
}

// NewDebugLogger creates a new debug logger
func NewDebugLogger(path string) *DebugLogger {
	l := &DebugLogger{
		path:   path,
		format: "text",
		// Disabled by default per PART 21
		enabled: false,
		stdout:  true,
	}
	// Don't open file if disabled
	return l
}

func (l *DebugLogger) openFile() error {
	if l.path == "" || !l.enabled {
		return nil
	}

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create debug log directory: %w", err)
	}

	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	l.file = file
	return nil
}

// Enable enables the debug logger and opens the file
func (l *DebugLogger) Enable() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.enabled = true
	reportLoggingError("open debug log", l.openFile())
}

// Disable disables the debug logger and closes the file
func (l *DebugLogger) Disable() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.enabled = false
	if l.file != nil {
		reportLoggingError("close debug log", l.file.Close())
		l.file = nil
	}
}

// IsEnabled returns whether debug logging is enabled
func (l *DebugLogger) IsEnabled() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.enabled
}

// SetFormat sets the log format
func (l *DebugLogger) SetFormat(format string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.format = format
}

// SetStdout enables/disables stdout output
func (l *DebugLogger) SetStdout(enabled bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stdout = enabled
}

// Log logs a debug entry
func (l *DebugLogger) Log(entry DebugEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.enabled {
		return
	}

	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now()
	}
	if entry.Level == "" {
		entry.Level = "DEBUG"
	}

	var line string
	if l.format == "json" {
		data, _ := json.Marshal(entry)
		line = string(data)
	} else {
		line = fmt.Sprintf("[%s] [%s] %s",
			entry.Timestamp.Format("2006-01-02 15:04:05"),
			entry.Level,
			entry.Message,
		)
		if entry.File != "" {
			line += fmt.Sprintf(" (%s:%d)", entry.File, entry.Line)
		}
		if entry.Function != "" {
			line += fmt.Sprintf(" func=%s", entry.Function)
		}
		if len(entry.Fields) > 0 {
			for k, v := range entry.Fields {
				line += fmt.Sprintf(" %s=%v", k, v)
			}
		}
	}

	if l.file != nil {
		_, err := l.file.WriteString(line + "\n")
		reportLoggingError("write debug log", err)
	}
	if l.stdout {
		fmt.Println("[DEBUG] " + line)
	}
	l.remote.Enqueue("debug", entry.Level, entry.Timestamp, line)
}

// Debug logs a debug message
func (l *DebugLogger) Debug(msg string, fields ...map[string]interface{}) {
	if !l.enabled {
		return
	}
	entry := DebugEntry{
		Timestamp: time.Now(),
		Level:     "DEBUG",
		Message:   msg,
	}
	if len(fields) > 0 {
		entry.Fields = fields[0]
	}
	l.Log(entry)
}

// DebugWithCaller logs a debug message with caller info
func (l *DebugLogger) DebugWithCaller(msg string, file string, line int, function string, fields ...map[string]interface{}) {
	if !l.enabled {
		return
	}
	entry := DebugEntry{
		Timestamp: time.Now(),
		Level:     "DEBUG",
		Message:   msg,
		File:      file,
		Line:      line,
		Function:  function,
	}
	if len(fields) > 0 {
		entry.Fields = fields[0]
	}
	l.Log(entry)
}

// Trace logs a trace-level debug message
func (l *DebugLogger) Trace(msg string, fields ...map[string]interface{}) {
	if !l.enabled {
		return
	}
	entry := DebugEntry{
		Timestamp: time.Now(),
		Level:     "TRACE",
		Message:   msg,
	}
	if len(fields) > 0 {
		entry.Fields = fields[0]
	}
	l.Log(entry)
}

// Rotate rotates the debug log file
func (l *DebugLogger) Rotate() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil
	}

	if err := l.file.Close(); err != nil {
		return fmt.Errorf("close debug log before rotation: %w", err)
	}

	timestamp := time.Now().Format("20060102")
	rotatedPath := fmt.Sprintf("%s.%s", l.path, timestamp)

	if _, err := os.Stat(rotatedPath); err == nil {
		rotatedPath = fmt.Sprintf("%s.%s", l.path, time.Now().Format("20060102-150405"))
	}

	if err := os.Rename(l.path, rotatedPath); err != nil {
		return fmt.Errorf("rotate debug log: %w", err)
	}
	return l.openFile()
}

// Close closes the debug logger
func (l *DebugLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	l.file = nil
	return nil
}
