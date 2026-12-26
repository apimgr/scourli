// Package security implements security-related features per AI.md PART 11.
package security

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/common/requestid"
	"github.com/apimgr/scourli/src/common/retryhttp"
	"github.com/apimgr/scourli/src/common/sourcehealth"
	"github.com/apimgr/scourli/src/common/urlutil"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

const blocklistMaxDownloadBytes int64 = 64 << 20

var blocklistSourceNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// BlocklistManager manages IP and domain blocklists per AI.md PART 18.
// Downloads blocklists from configured sources and maintains in-memory sets.
type BlocklistManager struct {
	mu             sync.RWMutex
	securityDirMu  sync.RWMutex
	blockedIPs     map[string]bool
	blockedNets    []*net.IPNet
	blockedDomains map[string]bool
	dataDir        string
	securityDir    string
	sources        []BlocklistSource
	client         *http.Client
	permanentGone  map[string]bool
}

// BlocklistSource defines a blocklist download source.
type BlocklistSource struct {
	Name string
	URL  string
	// Type is "ip" or "domain".
	Type string
	// Format is "auto", "plain", "cidr", or "hosts".
	Format  string
	Enabled bool
}

// DefaultBlocklistSources returns the default blocklist sources.
// Per AI.md PART 18: Configurable sources, daily updates.
func DefaultBlocklistSources() []BlocklistSource {
	return []BlocklistSource{
		{
			Name:    "firehol_level1",
			URL:     "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset",
			Type:    "ip",
			Format:  "cidr",
			Enabled: true,
		},
	}
}

// NewBlocklistManager creates a new blocklist manager.
func NewBlocklistManager(dataDir string, sources []BlocklistSource) *BlocklistManager {
	if sources == nil {
		sources = DefaultBlocklistSources()
	}
	return &BlocklistManager{
		blockedIPs:     make(map[string]bool),
		blockedNets:    make([]*net.IPNet, 0),
		blockedDomains: make(map[string]bool),
		permanentGone:  make(map[string]bool),
		dataDir:        dataDir,
		securityDir:    filepath.Join(dataDir, "security"),
		sources:        sources,
		client:         retryhttp.RetryingClient(urlutil.NewPublicHTTPSClient(30 * time.Second)),
	}
}

// NewBlocklistManagerWithSecurityDir uses the configured security data directory.
func NewBlocklistManagerWithSecurityDir(dataDir, securityDir string, sources []BlocklistSource) *BlocklistManager {
	manager := NewBlocklistManager(dataDir, sources)
	if strings.TrimSpace(securityDir) != "" {
		manager.securityDir = filepath.Clean(securityDir)
	}
	return manager
}

func (m *BlocklistManager) securityDataDir() string {
	m.securityDirMu.RLock()
	defer m.securityDirMu.RUnlock()
	return m.securityDir
}

func (m *BlocklistManager) blocklistDir() string {
	return filepath.Join(m.securityDataDir(), "blocklists")
}

// SetSecurityDir changes the external security data directory and reloads its cache.
func (m *BlocklistManager) SetSecurityDir(securityDir string) {
	securityDir = strings.TrimSpace(securityDir)
	if securityDir == "" {
		securityDir = filepath.Join(m.dataDir, "security")
	}
	m.securityDirMu.Lock()
	m.securityDir = filepath.Clean(securityDir)
	m.securityDirMu.Unlock()
	if err := m.LoadFromDisk(); err != nil {
		slog.Warn("blocklist reload after security directory change failed", "error", err)
	}
}

// SetSources replaces the configured feeds used by subsequent updates and reloads.
func (m *BlocklistManager) SetSources(sources []BlocklistSource) {
	m.mu.Lock()
	m.sources = append([]BlocklistSource(nil), sources...)
	m.mu.Unlock()
	if err := m.LoadFromDisk(); err != nil {
		slog.Warn("blocklist reload after configuration change failed", "error", err)
	}
}

func (m *BlocklistManager) sourceSnapshot() []BlocklistSource {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]BlocklistSource(nil), m.sources...)
}

// IsBlocked checks if an IP address is in any blocklist.
func (m *BlocklistManager) IsBlocked(ip string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if parsed := net.ParseIP(ip); alwaysTrustedBlocklistIP(parsed) {
		return false
	}

	// Check exact IP match
	if m.blockedIPs[ip] {
		return true
	}

	// Check CIDR ranges
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return false
	}

	for _, cidr := range m.blockedNets {
		if cidr.Contains(parsedIP) {
			return true
		}
	}

	return false
}

// IsBlockedDomain checks a domain and its subdomains against loaded blocklists.
func (m *BlocklistManager) IsBlockedDomain(host string) bool {
	domain := normalizeBlocklistDomain(host)
	if domain == "" {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.blockedDomains[domain] {
		return true
	}
	for candidate := domain; ; {
		separator := strings.IndexByte(candidate, '.')
		if separator < 0 {
			break
		}
		candidate = candidate[separator+1:]
		if m.blockedDomains["*."+candidate] {
			return true
		}
	}
	return false
}

// Update downloads and parses all enabled blocklist sources.
// Per AI.md PART 18: blocklist_update uses its persisted randomized daily schedule.
func (m *BlocklistManager) RefreshBlocklists(ctx context.Context) error {
	slog.Info("starting blocklist update")

	blocklistDir := m.blocklistDir()
	if err := os.MkdirAll(blocklistDir, 0700); err != nil {
		return fmt.Errorf("failed to create blocklist directory: %w", err)
	}

	newIPs := make(map[string]bool)
	var newNets []*net.IPNet
	newDomains := make(map[string]bool)
	var updateErrors []string

	for _, source := range m.sourceSnapshot() {
		if !source.Enabled {
			continue
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		ips, nets, domains, err := m.downloadAndParse(ctx, source, blocklistDir)
		if err != nil {
			var gone *sourceGoneError
			if errors.As(err, &gone) {
				m.mu.Lock()
				m.permanentGone[source.Name] = true
				m.mu.Unlock()
				sourcehealth.WarnGone(source.Name, gone.status, gone.url)
			} else {
				var configurationFailure *sourceConfigurationError
				configurationFailed := errors.As(err, &configurationFailure)
				if configurationFailed {
					sourcehealth.WarnConfiguration(source.Name, configurationFailure.status, configurationFailure.url)
				}
				if !configurationFailed {
					slog.Warn("blocklist source failed", "source", source.Name, "error", err)
				}
			}
			updateErrors = append(updateErrors, fmt.Sprintf("%s: %v", source.Name, err))
			continue
		}
		m.mu.Lock()
		delete(m.permanentGone, source.Name)
		m.mu.Unlock()
		sourcehealth.ClearFailure(source.Name)

		// Merge results
		for ip := range ips {
			newIPs[ip] = true
		}
		newNets = append(newNets, nets...)
		for domain := range domains {
			newDomains[domain] = true
		}

		slog.Info("blocklist source updated",
			"source", source.Name,
			"ips", len(ips),
			"nets", len(nets),
			"domains", len(domains))
	}

	// A partial update must not discard rules from feeds that failed. Retain
	// the last known rules and merge successful additions until every feed
	// can be refreshed together.
	m.mu.Lock()
	if len(updateErrors) > 0 {
		for ip := range m.blockedIPs {
			newIPs[ip] = true
		}
		for domain := range m.blockedDomains {
			newDomains[domain] = true
		}
		seenNets := make(map[string]bool, len(newNets)+len(m.blockedNets))
		for _, subnet := range newNets {
			seenNets[subnet.String()] = true
		}
		for _, subnet := range m.blockedNets {
			if !seenNets[subnet.String()] {
				newNets = append(newNets, subnet)
				seenNets[subnet.String()] = true
			}
		}
	}
	m.blockedIPs = newIPs
	m.blockedNets = newNets
	m.blockedDomains = newDomains
	m.mu.Unlock()

	slog.Info("blocklist update complete",
		"total_ips", len(newIPs),
		"total_nets", len(newNets),
		"total_domains", len(newDomains),
		"errors", len(updateErrors))

	if len(updateErrors) > 0 {
		return fmt.Errorf("blocklist update incomplete; retained last known rules: %s", strings.Join(updateErrors, "; "))
	}
	if err := writeSecurityDataTimestamp(blocklistDir, time.Now().UTC()); err != nil {
		return fmt.Errorf("record blocklist update timestamp: %w", err)
	}

	return nil
}

// downloadAndParse downloads a blocklist source and parses it.
func (m *BlocklistManager) downloadAndParse(ctx context.Context, source BlocklistSource, dir string) (map[string]bool, []*net.IPNet, map[string]bool, error) {
	if !blocklistSourceNamePattern.MatchString(source.Name) {
		return nil, nil, nil, fmt.Errorf("invalid source name")
	}
	if source.Type != "ip" && source.Type != "domain" {
		return nil, nil, nil, fmt.Errorf("invalid source type")
	}
	if source.Format == "" {
		source.Format = "auto"
	}
	if !ValidBlocklistFormat(source.Type, source.Format) {
		return nil, nil, nil, fmt.Errorf("invalid source format")
	}
	if source.URL == "" {
		return nil, nil, nil, fmt.Errorf("source URL is required")
	}

	// Download file
	req, err := requestid.NewRequestWithContext(ctx, http.MethodGet, source.URL, nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to create blocklist request")
	}

	resp, err := m.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, nil, ctx.Err()
		}
		return nil, nil, nil, fmt.Errorf("blocklist request failed")
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
			return nil, nil, nil, &sourceGoneError{status: resp.StatusCode, url: source.URL}
		}
		if sourceConfigurationStatus(resp.StatusCode) {
			return nil, nil, nil, &sourceConfigurationError{status: resp.StatusCode, url: source.URL}
		}
		return nil, nil, nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > blocklistMaxDownloadBytes {
		return nil, nil, nil, fmt.Errorf("blocklist exceeds %d-byte limit", blocklistMaxDownloadBytes)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, blocklistMaxDownloadBytes+1))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to read blocklist response")
	}
	if int64(len(body)) > blocklistMaxDownloadBytes {
		return nil, nil, nil, fmt.Errorf("blocklist exceeds %d-byte limit", blocklistMaxDownloadBytes)
	}

	reader := bytes.NewReader(body)
	var ips map[string]bool
	var nets []*net.IPNet
	var domains map[string]bool
	if source.Type == "domain" {
		domains, err = parseDomainBlocklist(reader)
	} else {
		ips, nets, err = m.parseBlocklistFormat(reader, source.Type, source.Format)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if len(ips) == 0 && len(nets) == 0 && len(domains) == 0 {
		return nil, nil, nil, fmt.Errorf("blocklist contains no usable rules")
	}
	if err := writeBlocklistFile(filepath.Join(dir, source.Name+".txt"), body); err != nil {
		return nil, nil, nil, fmt.Errorf("failed to persist blocklist: %w", err)
	}
	return ips, nets, domains, nil
}

func writeBlocklistFile(path string, body []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(0600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// parseDomainBlocklist accepts domain-per-line and hosts-file formats.
func parseDomainBlocklist(r io.Reader) (map[string]bool, error) {
	domains := make(map[string]bool)
	skipped := 0
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(strings.SplitN(strings.SplitN(scanner.Text(), "#", 2)[0], ";", 2)[0])
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if domain := normalizeBlocklistDomainRule(fields[0]); domain != "" {
			domains[domain] = true
		} else {
			skipped++
		}
	}
	if skipped > 0 {
		slog.Info("blocklist entries skipped because they are not valid domains", "count", skipped)
	}
	return domains, scanner.Err()
}

// normalizeBlocklistDomain canonicalizes a DNS name and rejects other entries.
func normalizeBlocklistDomain(host string) string {
	host = strings.TrimSpace(strings.TrimSuffix(host, "."))
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	if net.ParseIP(host) != nil || strings.ContainsAny(host, "/:@*\\") {
		return ""
	}
	ascii, err := idna.Lookup.ToASCII(strings.TrimSuffix(strings.ToLower(host), "."))
	if err != nil || len(ascii) == 0 || len(ascii) > 253 || !strings.Contains(ascii, ".") {
		return ""
	}
	for _, label := range strings.Split(ascii, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return ""
			}
		}
	}
	return ascii
}

func normalizeBlocklistDomainRule(value string) string {
	if !strings.HasPrefix(value, "*.") {
		return normalizeBlocklistDomain(value)
	}
	base := normalizeBlocklistDomain(strings.TrimPrefix(value, "*."))
	if base == "" {
		return ""
	}
	suffix, _ := publicsuffix.PublicSuffix(base)
	if suffix == base {
		return ""
	}
	return "*." + base
}

// parseBlocklist parses a blocklist from a reader.
func (m *BlocklistManager) parseBlocklist(r io.Reader, listType string) (map[string]bool, []*net.IPNet, error) {
	if listType == "cidr" {
		listType = "ip"
		return m.parseBlocklistFormat(r, listType, "cidr")
	}
	return m.parseBlocklistFormat(r, listType, "auto")
}

// ValidBlocklistFormat checks the format/type pairs permitted by AI.md.
func ValidBlocklistFormat(sourceType, format string) bool {
	switch format {
	case "auto", "plain":
		return sourceType == "ip" || sourceType == "domain"
	case "cidr", "hosts":
		return sourceType == "ip"
	default:
		return false
	}
}

func (m *BlocklistManager) parseBlocklistFormat(r io.Reader, sourceType, format string) (map[string]bool, []*net.IPNet, error) {
	ips := make(map[string]bool)
	var nets []*net.IPNet
	skipped := 0

	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(strings.SplitN(strings.SplitN(scanner.Text(), "#", 2)[0], ";", 2)[0])

		// Skip comments and empty lines
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}

		if sourceType != "ip" || !ValidBlocklistFormat(sourceType, format) {
			return nil, nil, fmt.Errorf("invalid blocklist parser type or format")
		}
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}
		ipText := parts[0]
		if format == "hosts" && strings.Contains(ipText, "/") {
			skipped++
			continue
		}
		if strings.Contains(ipText, "/") {
			_, cidr, err := net.ParseCIDR(ipText)
			if err != nil {
				skipped++
				continue
			}
			if blocklistRangeAllowed(cidr) {
				nets = append(nets, cidr)
			} else {
				skipped++
			}
		} else if ip := net.ParseIP(ipText); ip != nil {
			if !alwaysTrustedBlocklistIP(ip) {
				ips[ip.String()] = true
			} else {
				skipped++
			}
		} else {
			skipped++
		}
	}
	if skipped > 0 {
		slog.Info("blocklist entries skipped because they overlap always-trusted networks", "count", skipped)
	}

	return ips, nets, scanner.Err()
}

func blocklistRangeAllowed(candidate *net.IPNet) bool {
	if candidate == nil {
		return false
	}
	for _, raw := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "::1/128",
		"fc00::/7", "fe80::/10",
	} {
		_, trusted, _ := net.ParseCIDR(raw)
		if trusted != nil && (candidate.Contains(trusted.IP) || trusted.Contains(candidate.IP)) {
			return false
		}
	}
	return true
}

func alwaysTrustedBlocklistIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, raw := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "::1/128",
		"fc00::/7", "fe80::/10",
	} {
		_, trusted, _ := net.ParseCIDR(raw)
		if trusted != nil && trusted.Contains(ip) {
			return true
		}
	}
	return false
}

// LoadFromDisk loads blocklists from previously downloaded files.
func (m *BlocklistManager) LoadFromDisk() error {
	blocklistDir := m.blocklistDir()

	entries, err := os.ReadDir(blocklistDir)
	if os.IsNotExist(err) {
		m.mu.Lock()
		m.blockedIPs = make(map[string]bool)
		m.blockedNets = nil
		m.blockedDomains = make(map[string]bool)
		m.mu.Unlock()
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to read blocklist directory: %w", err)
	}

	newIPs := make(map[string]bool)
	var newNets []*net.IPNet
	newDomains := make(map[string]bool)
	sources := make(map[string]BlocklistSource)
	for _, source := range m.sourceSnapshot() {
		sources[source.Name] = source
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".txt") {
			continue
		}

		sourceName := strings.TrimSuffix(entry.Name(), ".txt")
		source, configured := sources[sourceName]
		if !configured || !source.Enabled {
			continue
		}
		path := filepath.Join(blocklistDir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("failed to inspect blocklist %q: %w", entry.Name(), err)
		}
		if info.Size() > blocklistMaxDownloadBytes {
			return fmt.Errorf("blocklist %q exceeds %d-byte limit", entry.Name(), blocklistMaxDownloadBytes)
		}

		file, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("failed to open blocklist %q: %w", entry.Name(), err)
		}

		var ips map[string]bool
		var nets []*net.IPNet
		var domains map[string]bool
		if source.Type == "domain" {
			domains, err = parseDomainBlocklist(file)
		} else {
			format := source.Format
			if format == "" {
				format = "auto"
			}
			ips, nets, err = m.parseBlocklistFormat(file, source.Type, format)
		}
		if closeErr := file.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
		if err != nil {
			return fmt.Errorf("failed to parse blocklist %q: %w", entry.Name(), err)
		}

		for ip := range ips {
			newIPs[ip] = true
		}
		newNets = append(newNets, nets...)
		for domain := range domains {
			newDomains[domain] = true
		}
	}

	m.mu.Lock()
	m.blockedIPs = newIPs
	m.blockedNets = newNets
	m.blockedDomains = newDomains
	m.mu.Unlock()

	slog.Info("blocklists loaded from disk",
		"total_ips", len(newIPs),
		"total_nets", len(newNets),
		"total_domains", len(newDomains))

	return nil
}

// Count returns the total number of blocked entries.
func (m *BlocklistManager) Count() (ips, nets int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.blockedIPs), len(m.blockedNets)
}

// CacheSummary returns aggregate blocklist metadata without exposing rule values.
func (m *BlocklistManager) CacheSummary() map[string]any {
	if m == nil {
		return map[string]any{"sources": []map[string]any{}, "total_rules": 0}
	}
	type sourceSummary struct {
		ID        string `json:"id"`
		RuleCount int    `json:"rule_count"`
		UpdatedAt string `json:"updated_at,omitempty"`
	}
	sources := make([]sourceSummary, 0)
	totalRules := 0
	for _, source := range m.sourceSnapshot() {
		if !source.Enabled || !blocklistSourceNamePattern.MatchString(source.Name) {
			continue
		}
		path := filepath.Join(m.blocklistDir(), source.Name+".txt")
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > blocklistMaxDownloadBytes {
			continue
		}
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		var ruleCount int
		var parseErr error
		if source.Type == "domain" {
			var entries map[string]bool
			entries, parseErr = parseDomainBlocklist(file)
			if parseErr == nil {
				ruleCount = len(entries)
			}
		} else {
			format := source.Format
			if format == "" {
				format = "auto"
			}
			var ips map[string]bool
			var nets []*net.IPNet
			ips, nets, parseErr = m.parseBlocklistFormat(file, source.Type, format)
			if parseErr == nil {
				ruleCount = len(ips) + len(nets)
			}
		}
		if parseErr != nil {
			slog.Warn("could not summarize blocklist metadata", "source", source.Name, "error", parseErr)
		}
		if closeErr := file.Close(); closeErr != nil {
			slog.Warn("could not close blocklist metadata file", "source", source.Name, "error", closeErr)
			continue
		}
		if parseErr != nil || ruleCount == 0 {
			continue
		}
		sources = append(sources, sourceSummary{
			ID: source.Name, RuleCount: ruleCount, UpdatedAt: info.ModTime().UTC().Format(time.RFC3339),
		})
		totalRules += ruleCount
	}
	return map[string]any{"sources": sources, "total_rules": totalRules}
}

// DomainCount returns the number of unique blocked domain entries.
func (m *BlocklistManager) DomainCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.blockedDomains)
}

// HealthStates returns cached blocklist sources as public-safe status words.
func (m *BlocklistManager) HealthStates() map[string]string {
	result := make(map[string]string)
	if m == nil {
		return result
	}
	directory := m.blocklistDir()
	for _, source := range m.sourceSnapshot() {
		if !source.Enabled {
			continue
		}
		status := "degraded"
		m.mu.RLock()
		permanentGone := m.permanentGone[source.Name]
		m.mu.RUnlock()
		if permanentGone {
			result[source.Name] = "degraded"
			continue
		}
		path := filepath.Join(directory, source.Name+".txt")
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= blocklistMaxDownloadBytes {
			file, openErr := os.Open(path)
			if openErr == nil {
				var count int
				var parseErr error
				if source.Type == "domain" {
					var entries map[string]bool
					entries, parseErr = parseDomainBlocklist(file)
					count = len(entries)
				} else {
					var ips map[string]bool
					var nets []*net.IPNet
					format := source.Format
					if format == "" {
						format = "auto"
					}
					ips, nets, parseErr = m.parseBlocklistFormat(file, source.Type, format)
					count = len(ips) + len(nets)
				}
				if closeErr := file.Close(); parseErr == nil {
					parseErr = closeErr
				}
				if parseErr == nil && count > 0 {
					status = "ok"
					if time.Since(info.ModTime()) > 72*time.Hour {
						status = "degraded"
					}
				}
			}
		}
		result[source.Name] = status
	}
	return result
}

// HealthSourceNames returns configured source identifiers in stable source order.
func (m *BlocklistManager) HealthSourceNames() []string {
	if m == nil {
		return nil
	}
	sources := m.sourceSnapshot()
	result := make([]string, 0, len(sources))
	for _, source := range sources {
		result = append(result, source.Name)
	}
	return result
}

// NeedsInitialUpdate reports whether enabled feeds exist but no usable rules
// have been loaded yet.
func (m *BlocklistManager) NeedsInitialUpdate() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.blockedIPs) > 0 || len(m.blockedNets) > 0 || len(m.blockedDomains) > 0 {
		return false
	}
	for _, source := range m.sources {
		if source.Enabled {
			return true
		}
	}
	return false
}
