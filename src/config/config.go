package config

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/common/display"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/netutil"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/scheduler"
	"github.com/apimgr/scourli/src/security"
	"github.com/fsnotify/fsnotify"
	"gopkg.in/yaml.v3"
)

// Build info - set via -ldflags at build time
// Per AI.md PART 25: LDFLAGS must include Version, CommitID, BuildEpoch, OfficialSite
// BuildDate is NOT embedded - it is derived from BuildEpoch in init()
var (
	Version  = "dev"
	CommitID = "unknown"
	// BuildDate is derived from BuildEpoch in init(); "N/A" when BuildEpoch is unset
	BuildDate = "N/A"
	// BuildEpoch is the Unix build timestamp (seconds, UTC) set via -ldflags; "0" when unset
	BuildEpoch = "0"
	// Empty default — real value injected at build time via -ldflags from site.txt
	OfficialSite = ""
)

// SetBuildInfo applies metadata embedded in the server binary to runtime
// configuration and shared version reporting.
func SetBuildInfo(versionValue, commitID, buildEpoch, buildDate, officialSite string) {
	Version = versionValue
	CommitID = commitID
	BuildEpoch = buildEpoch
	BuildDate = buildDate
	OfficialSite = officialSite
	version.Version = versionValue
	version.CommitID = commitID
	version.BuildEpoch = buildEpoch
	version.BuildDate = buildDate
}

// buildEpoch parses the embedded BuildEpoch ldflag; 0 when unset or invalid.
func buildEpoch() int64 {
	n, err := strconv.ParseInt(BuildEpoch, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// init derives BuildDate (RFC 3339 UTC) from the embedded BuildEpoch.
func init() {
	if n := buildEpoch(); n > 0 {
		BuildDate = time.Unix(n, 0).UTC().Format("2006-01-02T15:04:05Z")
	}
}

// ServerConfig represents the complete application configuration
type ServerConfig struct {
	mu sync.RWMutex
	// Path to config file for reload
	configPath string
	// True if this is first run (no config existed)
	firstRun bool
	// needsSave records normalization performed while loading a config file.
	needsSave               bool
	configMigrationDegraded bool
	configConflict          bool
	secretsUnreadable       bool
	serverTokenInvalid      bool
	generatedSecretPaths    []string
	serverTokenRegenerated  bool
	legacyAppSecretValues   map[string]string
	configWinners           map[string]string
	loadedConfig            *yaml.Node
	runtimeOverrides        map[string]bool
	i2pEnabledExplicit      bool
	logsLevelExplicit       bool
	// reloadHooks are called after every successful Reload(); guarded by reloadHooksMu
	reloadHooks   []func(*ServerConfig)
	reloadHooksMu sync.Mutex

	// Pending restart state per AI.md PART 13/PART 12: settings whose changes
	// survive only a process restart. Reload() records them, healthz reports
	// them, and ClearPendingRestart() drops them once the operator restarts.
	pendingRestart  bool
	restartSettings []string

	Server     ServerSettings          `yaml:"server"`
	Output     OutputConfig            `yaml:"output,omitempty"`
	Search     SearchConfig            `yaml:"search"`
	Engines    map[string]EngineConfig `yaml:"engines"`
	Data       DataConfig              `yaml:"data"`
	Database   DatabaseDriverConfig    `yaml:"db"`
	Scheduler  SchedulerConfig         `yaml:"scheduler"`
	Web        WebConfig               `yaml:"web"`
	CLI        CLIConfig               `yaml:"cli"`
	Branding   BrandingConfig          `yaml:"branding"`
	SEO        SEOConfig               `yaml:"seo"`
	Privacy    PrivacyConfig           `yaml:"privacy"`
	Config     ConfigLocationConfig    `yaml:"config,omitempty"`
	Import     ImportConfig            `yaml:"import,omitempty"`
	ThirdParty ThirdPartyConfig        `yaml:"third_party,omitempty"`

	// TorOverlay carries the root-level `tor:` block from AI.md PART 12 "Tor
	// Hidden Service Configuration" (onion_address, contact_email). It is
	// merged into Server.Tor after decode — see applyTorOverlay.
	TorOverlay   TorOverlayConfig `yaml:"tor"`
	Version      string           `yaml:"-"`
	CommitID     string           `yaml:"-"`
	BuildEpoch   string           `yaml:"-"`
	BuildDate    string           `yaml:"-"`
	OfficialSite string           `yaml:"-"`
	Process      ProcessOptions   `yaml:"-"`
}

// ConfigLocationConfig records the informational config.dir key. The file's
// location is resolved from flags, environment, and platform defaults.
type ConfigLocationConfig struct {
	Dir string `yaml:"dir,omitempty"`
}

// ImportConfig defines archive limits for projects that declare user-facing
// archive import behavior in IDEA.md.
type ImportConfig struct {
	MaxArchiveSize  string `yaml:"max_archive_size,omitempty"`
	MaxExpandedSize string `yaml:"max_expanded_size,omitempty"`
	MaxFiles        int    `yaml:"max_files,omitempty"`
	MaxFileSize     string `yaml:"max_file_size,omitempty"`
	MaxRatio        int    `yaml:"max_ratio,omitempty"`
}

// ThirdPartyConfig controls documented third-party map integration settings.
type ThirdPartyConfig struct {
	Maps ThirdPartyMapsConfig `yaml:"maps,omitempty"`
}

type ThirdPartyMapsConfig struct {
	Enabled     bool   `yaml:"enabled,omitempty"`
	Provider    string `yaml:"provider,omitempty"`
	TileURL     string `yaml:"tile_url,omitempty"`
	Attribution string `yaml:"attribution,omitempty"`
	Proxy       bool   `yaml:"proxy,omitempty"`
	GeocoderURL string `yaml:"geocoder_url,omitempty"`
}

var (
	configPathWarnings    sync.Map
	configSourceSnapshots sync.Map
)

// OutputConfig controls terminal color and emoji output for the server and client binaries.
type OutputConfig struct {
	Color string `yaml:"color,omitempty"`
	Emoji any    `yaml:"emoji,omitempty"`
}

func (c OutputConfig) EmojiOverride() *bool {
	value, ok := c.Emoji.(bool)
	if !ok {
		return nil
	}
	return &value
}

// DataConfig controls external security databases per AI.md PART 18.
type DataConfig struct {
	Dir         string          `yaml:"dir,omitempty"`
	SecurityDir string          `yaml:"security_dir"`
	CVE         CVEDataConfig   `yaml:"cve"`
	Trivy       TrivyDataConfig `yaml:"trivy"`
}

// CLIConfig controls the release binaries served to CLI clients per AI.md PART 32.
type CLIConfig struct {
	BinaryDownload CLIBinaryDownloadConfig `yaml:"binary_download"`
}

// CLIBinaryDownloadConfig controls the operator-provisioned CLI release directory.
type CLIBinaryDownloadConfig struct {
	Dir         string `yaml:"dir"`
	RequireAuth bool   `yaml:"require_auth"`
}

// WebConfig contains top-level web.* settings in the merged configuration.
type WebConfig struct {
	CustomDomains CustomDomainsConfig `yaml:"custom_domains"`
	Headers       WebHeadersConfig    `yaml:"headers"`
	UI            WebUIConfig         `yaml:"ui"`
	CSP           struct {
		FrameSrcExtra string `yaml:"frame_src_extra"`
	} `yaml:"csp"`
	Robots        WebRobotsConfig     `yaml:"robots"`
	LLMS          LLMSConfig          `yaml:"llms"`
	Reports       WebReportsConfig    `yaml:"reports"`
	Security      WebSecurityConfig   `yaml:"security"`
	Announcements AnnouncementsConfig `yaml:"announcements"`
	CORS          string              `yaml:"cors"`
}

// CustomDomainsConfig controls automatic DNS-only host acceptance.
type CustomDomainsConfig struct {
	Enabled bool `yaml:"enabled"`
	Max     int  `yaml:"max"`
}

// WebHeadersConfig contains the supported privacy and security header settings.
type WebHeadersConfig struct {
	// ServerTimingInDebugOnly permits Server-Timing only in explicit debug mode.
	ServerTimingInDebugOnly bool `yaml:"server_timing_in_debug_only"`
	// HonorDNT opts into the PART 11 legacy Do Not Track privacy signal.
	HonorDNT bool `yaml:"honor_dnt"`
	// ClearSiteDataOnTokenRevocation emits Clear-Site-Data on token revocation.
	ClearSiteDataOnTokenRevocation bool `yaml:"clear_site_data_on_token_revocation"`
	// ClearSiteDataOnConsentWithdrawal emits Clear-Site-Data when consent is withdrawn.
	ClearSiteDataOnConsentWithdrawal bool `yaml:"clear_site_data_on_consent_withdrawal"`
	// ClearSiteDataExecutionContexts adds executionContexts to the Clear-Site-Data header.
	ClearSiteDataExecutionContexts bool `yaml:"clear_site_data_execution_contexts"`
}

// LLMSConfig controls generated llms.txt sections and endpoint schemas.
type LLMSConfig struct {
	IncludeEndpoints bool                `yaml:"include_endpoints"`
	IncludeSchemas   bool                `yaml:"include_schemas"`
	CustomSections   []LLMSCustomSection `yaml:"custom_sections"`
}

// LLMSCustomSection adds validated Markdown to generated llms.txt output.
type LLMSCustomSection struct {
	Title   string `yaml:"title"`
	Content string `yaml:"content"`
}

// WebReportsConfig controls the public browser-report rate limit.
type WebReportsConfig struct {
	RateLimitPerMinute  int `yaml:"rate_limit_per_minute"`
	RateLimitPerIPBurst int `yaml:"rate_limit_per_ip_burst"`
}

// WebRobotsConfig controls public robots.txt rules.
type WebRobotsConfig struct {
	Allow []string `yaml:"allow"`
	Deny  []string `yaml:"deny"`
}

// WebSecurityConfig controls security.txt and the disclosure policy page.
type WebSecurityConfig struct {
	ReportURL     string   `yaml:"report_url"`
	Contact       string   `yaml:"contact"`
	Expires       string   `yaml:"expires"`
	Policy        string   `yaml:"policy"`
	Keyservers    []string `yaml:"keyservers"`
	PublishPGPKey bool     `yaml:"publish_pgp_key"`
}

type WebUIConfig struct {
	Theme  string `yaml:"theme"`
	Accent string `yaml:"accent"`
}

type CVEDataConfig struct {
	Source string `yaml:"source"`
}

type TrivyDataConfig struct {
	Enabled bool   `yaml:"enabled"`
	Source  string `yaml:"source"`
}

// TorOverlayConfig holds the root-level `tor:` hidden-service settings per
// AI.md PART 12. The operational `server.tor.*` tree (PART 31.1) stays where
// it is; the overlay only adds the two public hidden-service settings.
type TorOverlayConfig struct {
	// .onion hostname for this service (without http:// prefix). When set,
	// requests with this Host header are treated as Tor requests.
	OnionAddress string `yaml:"onion_address"`
	// Contact email for .onion responses. If unset, no email is shown on Tor
	// responses — never fall back to the clearnet email.
	ContactEmail string `yaml:"contact_email"`
}

// OnReload registers a hook that is called after every successful hot-reload.
// Hooks run in registration order and receive the updated ServerConfig pointer.
// Safe to call from any goroutine.
func (c *ServerConfig) OnReload(hook func(*ServerConfig)) {
	c.reloadHooksMu.Lock()
	defer c.reloadHooksMu.Unlock()
	c.reloadHooks = append(c.reloadHooks, hook)
}

// URLResolverSettings returns the configuration inputs used to build absolute
// URLs as one consistent snapshot.
func (c *ServerConfig) URLResolverSettings() (baseURL, mode string, httpPort, httpsPort int, tlsEnabled bool) {
	if c == nil {
		return "", "", 0, 0, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	baseURL = c.Server.BaseURL
	mode = c.Server.Mode
	httpPort = c.Server.Port
	httpsPort = c.Server.HTTPSPort
	tlsEnabled = c.Server.SSL.Enabled
	return
}

// URLDetectionSettings returns domain-learning settings from one config snapshot.
func (c *ServerConfig) URLDetectionSettings() URLDetectionConfig {
	if c == nil {
		return URLDetectionConfig{Learning: true, MinSamples: 3, SampleWindow: "5m", LogChanges: true, LiveReload: true}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Server.URLDetection
}

// IsFirstRun returns true if this is the first run (config was just created)
// Per AI.md PART 14: First run shows setup token for admin creation
func (c *ServerConfig) IsFirstRun() bool {
	return c.firstRun
}

// ConfigurationMigrationDegraded reports whether a legacy config migration
// failed without modifying its source file.
func (c *ServerConfig) ConfigurationMigrationDegraded() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.configMigrationDegraded
}

// MarkConfigurationMigrationDegraded records a failed legacy config migration.
func (c *ServerConfig) MarkConfigurationMigrationDegraded() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.configMigrationDegraded = true
}

// MarkConfigurationConflict records conflicting legacy aliases left unmigrated.
func (c *ServerConfig) MarkConfigurationConflict() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.configConflict = true
}

// DegradedReasons returns public-safe reasons that do not have a component check.
func (c *ServerConfig) DegradedReasons() []string {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var reasons []string
	if c.serverTokenInvalid {
		reasons = append(reasons, "server_token_invalid")
	}
	if c.secretsUnreadable {
		reasons = append(reasons, "secrets_unreadable")
	}
	if c.configConflict {
		reasons = append(reasons, "config_conflict")
	}
	return reasons
}

// ServerTokenRegenerated reports whether loading this configuration generated
// a replacement operator token during the current initialization.
func (c *ServerConfig) ServerTokenRegenerated() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.serverTokenRegenerated
}

// PendingRestart reports whether a hot-reload saw a setting that requires a
// process restart to take effect. Per AI.md PART 13: healthz reports
// restart_required (HTTP 200, pending_restart: true) while this is set.
func (c *ServerConfig) PendingRestart() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.pendingRestart
}

// RestartSettings returns the names of settings whose changes require a
// restart, per AI.md PART 13 restart_reason.
func (c *ServerConfig) RestartSettings() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]string(nil), c.restartSettings...)
}

// ClearPendingRestart drops the pending-restart state (called after the
// process restarts with the new settings applied).
func (c *ServerConfig) ClearPendingRestart() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pendingRestart = false
	c.restartSettings = nil
}

// restartRequiredSettings are settings whose changes never hot-reload. Prefix
// entries with a trailing dot cover their whole section (ssl.*, db.*).
// Per AI.md PART 12 "Server Restart Notification".
var restartRequiredSettings = []string{
	"config.dir",
	"server.port",
	"server.address",
	"server.daemonize",
	"server.pid",
	"data.dir",
	"cache.dir",
	"log.dir",
	"backup.dir",
	"cli.binary_download.dir",
	"ssl.enabled",
	"ssl.cert",
	"ssl.key",
	"ssl.min_version",
	"db.",
}

func requiresRestart(setting string) bool {
	for _, prefix := range restartRequiredSettings {
		if strings.HasPrefix(setting, prefix) {
			return true
		}
	}
	return false
}

func tlsListenerRestartSettings(first, second SSLConfig) []string {
	var changed []string
	if first.Enabled != second.Enabled {
		changed = append(changed, "ssl.enabled")
	}
	if first.CertFile != second.CertFile {
		changed = append(changed, "ssl.cert")
	}
	if first.KeyFile != second.KeyFile {
		changed = append(changed, "ssl.key")
	}
	if first.MinVersion != second.MinVersion {
		changed = append(changed, "ssl.min_version")
	}
	return changed
}

// SetPath sets the config file path for reload
func (c *ServerConfig) SetPath(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.configPath = path
}

// GetPath returns the config file path
func (c *ServerConfig) GetPath() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.configPath
}

// Reload reloads the configuration from the original file
// Note: Some settings (port, address) may require restart to take effect
func (c *ServerConfig) Reload() error {
	c.mu.RLock()
	path := c.configPath
	c.mu.RUnlock()

	if path == "" {
		return fmt.Errorf("config path not set, cannot reload")
	}

	newCfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		return err
	}
	newCfg.ApplyRuntimeEnv(LoadRuntimeFromEnv())
	if newCfg.needsSave {
		if err := newCfg.SaveServerConfigToFile(path); err != nil {
			return fmt.Errorf("persist normalized configuration: %w", err)
		}
		newCfg.needsSave = false
	}

	// Fold the root-level `tor:` overlay into Server.Tor (AI.md PART 12) so
	// hot-reload treats both spellings identically.
	newCfg.applyTorOverlay()

	// Update all reloadable settings under the write lock, then fire hooks outside it.
	var hooks []func(*ServerConfig)
	func() {
		c.mu.Lock()
		defer c.mu.Unlock()

		// Preserve path and mutex
		newCfg.configPath = c.configPath
		c.i2pEnabledExplicit = newCfg.i2pEnabledExplicit
		c.configWinners = newCfg.configWinners
		c.loadedConfig = newCfg.loadedConfig
		c.runtimeOverrides = newCfg.runtimeOverrides
		c.logsLevelExplicit = newCfg.logsLevelExplicit
		c.serverTokenRegenerated = newCfg.serverTokenRegenerated
		c.secretsUnreadable = newCfg.secretsUnreadable
		c.serverTokenInvalid = newCfg.serverTokenInvalid

		// Snapshot the restart-required values before overwriting, then copy
		// all reloadable settings and categorize changes (AI.md PART 12:
		// prefix match against restartRequiredSettings).
		oldServer := c.Server
		oldData := c.Data
		oldCLI := c.CLI
		oldConfigDir := c.Config.Dir
		portChanged := newCfg.Server.Port != oldServer.Port
		addressChanged := newCfg.Server.Address != oldServer.Address
		pidFileChanged := newCfg.Server.PIDFile != oldServer.PIDFile
		oldSSL := c.Server.SSL
		oldDatabase := c.Database
		newCfg.Server.Tor.Enabled = oldServer.Tor.Enabled
		newCfg.Server.Tor.OnionAddress = oldServer.Tor.OnionAddress

		c.Server = newCfg.Server
		c.Output = newCfg.Output
		c.Search = newCfg.Search
		c.Engines = newCfg.Engines
		c.Data = newCfg.Data
		c.Database = newCfg.Database
		c.Web = newCfg.Web
		c.Scheduler = newCfg.Scheduler
		c.CLI = newCfg.CLI
		c.Branding = newCfg.Branding
		c.SEO = newCfg.SEO
		c.Privacy = newCfg.Privacy
		c.Config = newCfg.Config
		c.Import = newCfg.Import
		c.ThirdParty = newCfg.ThirdParty
		c.TorOverlay = newCfg.TorOverlay

		// Restore startup-only settings if changed (require restart).
		var needsRestart []string
		if c.Config.Dir != oldConfigDir && requiresRestart("config.dir") {
			needsRestart = append(needsRestart, "config.dir")
			c.Config.Dir = oldConfigDir
		}
		if portChanged {
			if requiresRestart("server.port") {
				needsRestart = append(needsRestart, "server.port")
			}
			c.Server.Port = oldServer.Port
		}
		if addressChanged {
			if requiresRestart("server.address") {
				needsRestart = append(needsRestart, "server.address")
			}
			c.Server.Address = oldServer.Address
		}
		if pidFileChanged && requiresRestart("server.pid") {
			needsRestart = append(needsRestart, "server.pid")
			c.Server.PIDFile = oldServer.PIDFile
		}
		if c.Server.Daemonize != oldServer.Daemonize && requiresRestart("server.daemonize") {
			needsRestart = append(needsRestart, "server.daemonize")
			c.Server.Daemonize = oldServer.Daemonize
		}
		if c.Data.Dir != oldData.Dir && requiresRestart("data.dir") {
			needsRestart = append(needsRestart, "data.dir")
			c.Data.Dir = oldData.Dir
		}
		if c.Server.Cache.Dir != oldServer.Cache.Dir && requiresRestart("cache.dir") {
			needsRestart = append(needsRestart, "cache.dir")
			c.Server.Cache.Dir = oldServer.Cache.Dir
		}
		if c.Server.Logs.Dir != oldServer.Logs.Dir && requiresRestart("log.dir") {
			needsRestart = append(needsRestart, "log.dir")
			c.Server.Logs.Dir = oldServer.Logs.Dir
		}
		if c.Server.Backup.Dir != oldServer.Backup.Dir && requiresRestart("backup.dir") {
			needsRestart = append(needsRestart, "backup.dir")
			c.Server.Backup.Dir = oldServer.Backup.Dir
		}
		if c.CLI.BinaryDownload.Dir != oldCLI.BinaryDownload.Dir && requiresRestart("cli.binary_download.dir") {
			needsRestart = append(needsRestart, "cli.binary_download.dir")
			c.CLI.BinaryDownload.Dir = oldCLI.BinaryDownload.Dir
		}
		if tlsSettings := tlsListenerRestartSettings(oldSSL, c.Server.SSL); len(tlsSettings) > 0 {
			needsRestart = append(needsRestart, tlsSettings...)
			c.Server.SSL.Enabled = oldSSL.Enabled
			c.Server.SSL.CertFile = oldSSL.CertFile
			c.Server.SSL.KeyFile = oldSSL.KeyFile
			c.Server.SSL.MinVersion = oldSSL.MinVersion
		}
		if !reflect.DeepEqual(c.Database, oldDatabase) && requiresRestart("db.") {
			needsRestart = append(needsRestart, "db.")
			c.Database = oldDatabase
		}
		SetConfigDirectoryValues(
			configuredDirectoryValue(newCfg.configWinners, "data.dir", c.Data.Dir),
			configuredDirectoryValue(newCfg.configWinners, "cache.dir", c.Server.Cache.Dir),
			configuredDirectoryValue(newCfg.configWinners, "log.dir", c.Server.Logs.Dir),
			configuredDirectoryValue(newCfg.configWinners, "backup.dir", c.Server.Backup.Dir),
		)
		if len(needsRestart) > 0 {
			c.pendingRestart = true
			c.restartSettings = needsRestart
			slog.Warn("config_change requires_restart=true settings=\"" +
				strings.Join(needsRestart, ",") + "\" action=\"restart required\"")
		}

		// Snapshot hooks while still inside the write lock to keep ordering consistent.
		c.reloadHooksMu.Lock()
		hooks = make([]func(*ServerConfig), len(c.reloadHooks))
		copy(hooks, c.reloadHooks)
		c.reloadHooksMu.Unlock()
	}()

	// Fire reload hooks outside the write lock to avoid deadlocks.
	for _, hook := range hooks {
		hook(c)
	}

	return nil
}

// watcherDebounce is the delay between receiving a filesystem event and reloading
// the config. Multiple rapid writes (e.g. editor swap files) collapse into one reload.
const watcherDebounce = 250 * time.Millisecond

// StartWatcher watches the config file for changes and calls Reload() on write or create
// events. It debounces rapid events by 250 ms. The watcher stops when ctx is cancelled.
// Per AI.md PART 5: Hot reload — watch server.yml for changes, reload without restart.
func (c *ServerConfig) StartWatcher(ctx context.Context) error {
	path := c.GetPath()
	if path == "" {
		return fmt.Errorf("config path not set, cannot start watcher")
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("failed to create config file watcher: %w", err)
	}

	configDir := filepath.Dir(path)
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := watcher.Add(configDir); err != nil {
		closeutil.Close(watcher)
		return fmt.Errorf("failed to watch config directory %s: %w", configDir, err)
	}
	dropInDir := configDropInDirectory(configDir)
	dataDir := GetDataDir()
	assetsDir := filepath.Join(dataDir, "assets")
	if info, statErr := os.Lstat(dropInDir); statErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		if err := watcher.Add(dropInDir); err != nil {
			closeutil.Close(watcher)
			return fmt.Errorf("failed to watch drop-in directory %s: %w", dropInDir, err)
		}
	}
	if err := watcher.Add(dataDir); err != nil {
		closeutil.Close(watcher)
		return fmt.Errorf("failed to watch data directory %s: %w", dataDir, err)
	}
	if info, statErr := os.Stat(assetsDir); statErr == nil && info.IsDir() {
		if err := watcher.Add(assetsDir); err != nil {
			closeutil.Close(watcher)
			return fmt.Errorf("failed to watch branding assets directory %s: %w", assetsDir, err)
		}
	}
	go func() {
		defer closeutil.Close(watcher)

		var debounce *time.Timer

		for {
			select {
			case <-ctx.Done():
				if debounce != nil {
					debounce.Stop()
				}
				return

			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				cleanName := filepath.Clean(event.Name)
				inDropIns := filepath.Dir(cleanName) == dropInDir
				inAssets := filepath.Dir(cleanName) == assetsDir
				if cleanName == dropInDir && event.Has(fsnotify.Create) {
					if info, statErr := os.Lstat(dropInDir); statErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
						if err := watcher.Add(dropInDir); err != nil {
							slog.Error("config watcher could not watch server.d", "err", err, "path", dropInDir)
						}
					}
				}
				if cleanName == assetsDir && event.Has(fsnotify.Create) {
					if err := watcher.Add(assetsDir); err != nil {
						slog.Error("config watcher could not watch branding assets directory", "err", err, "path", assetsDir)
					}
				}
				if cleanName == dataDir && event.Has(fsnotify.Create) {
					if info, statErr := os.Stat(assetsDir); statErr == nil && info.IsDir() {
						if err := watcher.Add(assetsDir); err != nil {
							slog.Error("config watcher could not watch branding assets directory", "err", err, "path", assetsDir)
						}
					}
				}
				if (cleanName == path || cleanName == secretsPath || inDropIns || cleanName == dropInDir || inAssets || cleanName == assetsDir) && (event.Has(fsnotify.Write) || event.Has(fsnotify.Create) || event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename)) {
					if debounce != nil {
						debounce.Stop()
					}
					debounce = time.AfterFunc(watcherDebounce, func() {
						if err := c.Reload(); err != nil {
							slog.Error("config hot-reload failed", "err", err, "path", path)
						} else {
							slog.Info("config reloaded", "path", path)
						}
					})
				}

			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				slog.Error("config watcher error", "err", err, "path", path)
			}
		}
	}()

	return nil
}

// TrustedProxiesConfig holds the trusted proxy configuration.
// Built-in and listen-address subnets are trusted; additional lists add proxies.
type TrustedProxiesConfig struct {
	// Additional IPs or CIDRs to trust beyond built-in ranges.
	// Format: IPv4/CIDR, IPv6/CIDR, or plain IP (auto-expands to /32 or /128).
	Additional []string `yaml:"additional"`
	// ClientIPHeader is auto or one supported proxy header name.
	ClientIPHeader string `yaml:"client_ip_header"`
}

// AllowlistEntry is a single entry in the IP allowlist.
type AllowlistEntry struct {
	// CIDR or plain IP (auto-expands to /32 for IPv4, /128 for IPv6).
	CIDR string `yaml:"cidr" json:"cidr"`
	// Human-readable label.
	Description string `yaml:"description" json:"description"`
	// Set at runtime when loaded from config; not persisted to YAML.
	AddedAt time.Time `yaml:"-" json:"-"`
	// "config" when loaded from YAML, "operator" for API additions.
	AddedBy string `yaml:"-" json:"-"`
	// invalidField records malformed YAML entry fields for warning-only validation.
	invalidField string
}

func (entry *AllowlistEntry) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		entry.CIDR = node.Value
		return nil
	}
	if node.Kind != yaml.MappingNode {
		entry.invalidField = "entry"
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		key := node.Content[index]
		value := node.Content[index+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			continue
		}
		switch key.Value {
		case "cidr", "description":
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				entry.invalidField = key.Value
				continue
			}
			if key.Value == "cidr" {
				entry.CIDR = value.Value
			} else {
				entry.Description = value.Value
			}
		}
	}
	return nil
}

// ServerSettings represents the nested server section of the aggregate configuration.
type ServerSettings struct {
	// Core settings
	Title       string `yaml:"-"`
	Description string `yaml:"-"`
	// HTTP port (or single port if HTTPSPort not set)
	Port int `yaml:"port"`
	// HTTPS port for dual port mode (optional)
	HTTPSPort int    `yaml:"https_port"`
	Address   string `yaml:"address"`
	Mode      string `yaml:"mode"`
	SecretKey string `yaml:"-"`
	// URL path prefix for all routes (AI.md PART 12: `server.baseurl`)
	BaseURL string `yaml:"baseurl"`
	// Fully qualified domain name — auto-detected from host if empty
	FQDN         string             `yaml:"fqdn"`
	URLDetection URLDetectionConfig `yaml:"url_detection"`
	// API version prefix used in /api/{api_version}/ routes
	APIVersion string `yaml:"api_version"`
	// PID file setting; true uses the platform path and false disables it.
	PIDFile string `yaml:"pidfile"`
	// Daemonize on start — detach from terminal (false for modern service managers)
	Daemonize bool `yaml:"daemonize"`
	// Service user the binary runs as after privilege drop
	User string `yaml:"user"`
	// Service group the binary runs as after privilege drop
	Group string `yaml:"group"`

	// SSL/TLS
	SSL SSLConfig `yaml:"ssl"`
	// CORS controls cross-origin requests for every route.
	CORS CORSConfig `yaml:"cors"`

	// Operator bearer token (Authorization: Bearer adm_...)
	// Auto-generated on first run if empty. Validated by SHA-256 comparison.
	// Per AI.md: two-tier auth — server.token + per-resource api_tokens.
	Token  string            `yaml:"token"`
	Tokens OwnerTokensConfig `yaml:"tokens"`

	// Rate Limiting
	RateLimit RateLimitConfig `yaml:"rate_limit"`

	// Logs
	Logs LogsConfig `yaml:"logs"`

	// Tor
	Tor TorConfig `yaml:"tor"`
	// ProxyChains contains operator-configured outbound SOCKS5 proxy chains.
	ProxyChains map[string]SOCKS5ProxyChainConfig `yaml:"proxy_chains,omitempty"`

	// I2P — per AI.md PART 31.2: opt-in outside application containers.
	I2P I2PConfig `yaml:"i2p"`

	// Notifications — per AI.md PART 17: webui toasts (client-side) and email
	// (SMTP), including per-event email enable/disable switches.
	Notifications NotificationsConfig `yaml:"notifications"`

	// Security
	Security SecurityConfig `yaml:"security"`

	// External Auth (OIDC/LDAP) per AI.md PART 31
	Auth AuthConfig `yaml:"auth"`

	// Pages
	Pages PagesConfig `yaml:"pages"`

	// Privacy — server-wide privacy/data-handling policy (GDPR/CCPA) per AI.md PART 12
	Privacy PrivacyConfig `yaml:"-"`

	// Cache - per AI.md PART 18
	Cache CacheConfig `yaml:"cache"`

	// GeoIP
	GeoIP GeoIPConfig `yaml:"geoip"`

	// Metrics
	Metrics MetricsConfig `yaml:"metrics"`

	// Image Proxy
	ImageProxy ImageProxyConfig `yaml:"image_proxy"`

	// Contact — four canonical notification roles per AI.md PART 12
	Contact ContactConfig `yaml:"contact"`

	// Tracking — server-wide analytics platform per AI.md PART 12
	Tracking TrackingConfig `yaml:"tracking"`

	// SEO
	SEO SEOConfig `yaml:"-"`

	// Compression
	Compression CompressionConfig `yaml:"compression"`

	// TrustedProxies controls which proxy IPs can set X-Forwarded-* headers.
	// Private ranges are always trusted; additional lists extra public proxies.
	TrustedProxies TrustedProxiesConfig `yaml:"trusted_proxies"`

	// Request limits per AI.md PART 12.
	Limits LimitsConfig `yaml:"limits"`

	// I18n (Internationalization)
	I18n I18nConfig `yaml:"i18n"`

	// Healthz controls whether /healthz is also registered at the root path
	Healthz HealthzConfig `yaml:"healthz"`

	// Maintenance mode - when enabled, shows maintenance page to all users
	MaintenanceMode bool `yaml:"-"`

	// Backup configuration per AI.md PART 21
	Backup BackupConfig `yaml:"backup"`
	// Restore limits per AI.md PART 21.
	Restore RestoreConfig `yaml:"restore"`

	// Compliance configuration per AI.md PART 11
	Compliance ComplianceConfig `yaml:"compliance"`

	// Maintenance mode self-healing configuration
	Maintenance MaintenanceSelfHealConfig `yaml:"maintenance"`

	// Update configuration per AI.md PART 22
	Update UpdateConfig `yaml:"update"`

	// Debug-specific settings per AI.md PART 6 "Debug Configuration".
	// Gated by the debug flag (--debug CLI > DEBUG env > MODE=debug default),
	// NOT by development mode.
	Debug DebugConfig `yaml:"debug"`
}

// URLDetectionConfig controls rolling reverse-proxy host observations.
type URLDetectionConfig struct {
	Learning     bool   `yaml:"learning"`
	MinSamples   int    `yaml:"min_samples"`
	SampleWindow string `yaml:"sample_window"`
	LogChanges   bool   `yaml:"log_changes"`
	LiveReload   bool   `yaml:"live_reload"`
}

// CORSConfig defines allowed browser origins and credential behavior.
type CORSConfig struct {
	AllowedOrigins   []string `yaml:"allowed_origins"`
	AllowCredentials bool     `yaml:"allow_credentials"`
	MaxAge           int      `yaml:"max_age"`
}

type OwnerTokensConfig struct {
	MaxLinked     int    `yaml:"max_linked"`
	CookieMaxAge  string `yaml:"cookie_max_age"`
	IdlePurgeDays int    `yaml:"idle_purge_days"`
}

// DebugConfig holds the debug-gated settings from AI.md PART 6
// "Debug Configuration". Every setting applies only while the debug flag is on.
type DebugConfig struct {
	// Pprof enables the pprof endpoints
	Pprof bool `yaml:"pprof"`
	// LogQueries logs all SQL queries
	LogQueries bool `yaml:"log_queries"`
	// LogCache logs cache operations
	LogCache bool `yaml:"log_cache"`
	// LogBodies logs request/response bodies up to MaxBodyLogSize
	LogBodies bool `yaml:"log_bodies"`
	// MaxBodyLogSize caps logged bodies (e.g. "10KB")
	MaxBodyLogSize string `yaml:"max_body_log_size"`
	// BlockProfileRate sets the block profiling rate (0 = disabled)
	BlockProfileRate int `yaml:"block_profile_rate"`
	// MutexProfileFraction sets the mutex profiling fraction (0 = disabled)
	MutexProfileFraction int `yaml:"mutex_profile_fraction"`
	// RuntimeEndpoints enables the runtime/debug endpoints
	RuntimeEndpoints bool `yaml:"runtime_endpoints"`
}

// GetMaxBodyLogSizeBytes returns the configured debug preview limit.
func (c DebugConfig) GetMaxBodyLogSizeBytes() int {
	const defaultLimit = 10 * 1024
	limit, err := parseSizeBytes(c.MaxBodyLogSize)
	if err != nil || limit <= 0 {
		return defaultLimit
	}
	maximumInt := int64(^uint(0) >> 1)
	if limit > maximumInt {
		return int(maximumInt)
	}
	return int(limit)
}

// SSLConfig represents SSL/TLS configuration
type SSLConfig struct {
	Enabled bool `yaml:"enabled"`
	AutoTLS bool `yaml:"auto_tls"`
	// Manual cert path (optional) — empty means auto-detection
	CertFile string `yaml:"cert"`
	// Manual key path (optional) — empty means auto-detection
	KeyFile string `yaml:"key"`
	// Minimum TLS version: TLS1.2 or TLS1.3
	MinVersion  string `yaml:"min_version"`
	LetsEncrypt struct {
		Enabled bool     `yaml:"enabled"`
		Email   string   `yaml:"email"`
		Domains []string `yaml:"domains"`
		Staging bool     `yaml:"staging"`
		// http-01, tls-alpn-01, dns-01
		Challenge      string            `yaml:"challenge"`
		DNSProvider    string            `yaml:"dns_provider"`
		DNSCredentials map[string]string `yaml:"dns_credentials"`
	} `yaml:"letsencrypt"`
	// DNS-01 provider configuration per AI.md PART 17
	DNS01 DNS01Config `yaml:"dns01"`
}

// DNS01Config represents DNS-01 ACME challenge configuration
// Per AI.md: ALL DNS providers are supported via go-acme/lego
type DNS01Config struct {
	// Provider identifier (cloudflare, route53, etc.)
	Provider string `yaml:"provider"`
	// AES-256-GCM encrypted JSON
	CredentialsEncrypted string `yaml:"credentials_encrypted"`
}

// BrandingConfig represents branding configuration
// Per AI.md PART 13/16: branding fields for healthz project info
type BrandingConfig struct {
	// Per PART 13: project.name source
	Title string `yaml:"title"`
	// Per PART 13: project.tagline source
	Tagline string `yaml:"tagline"`
	// Per PART 13: project.description source
	Description string `yaml:"description"`
	// Per AI.md: {PLATFORM_REPO_URL} - repository URL
	SourceCodeURL string                         `yaml:"-"`
	Logo          string                         `yaml:"logo"`
	Favicon       string                         `yaml:"favicon"`
	Content       map[string]BrandingPageContent `yaml:"content"`
	FooterText    string                         `yaml:"-"`
	Theme         string                         `yaml:"-"`
	PrimaryColor  string                         `yaml:"-"`
}

// BrandingPageContent stores operator-authored public page content.
type BrandingPageContent struct {
	Format string `yaml:"format"`
	Body   any    `yaml:"body"`
}

// RateLimitEndpointConfig holds per-endpoint rate limit parameters per AI.md PART 12.
type RateLimitEndpointConfig struct {
	// Maximum requests allowed within the window
	Requests int `yaml:"requests"`
	// Window duration in seconds
	Window         int `yaml:"window"`
	PrefixRequests int `yaml:"prefix_requests,omitempty"`
	GlobalRequests int `yaml:"global_requests,omitempty"`
}

// RateLimitConfig represents per-endpoint rate limiting configuration per AI.md PART 12.
// read: 120/min, write: 10/min, health: 120/min, strict: 10/15min, auth failures: 5/15min.
type RateLimitConfig struct {
	// Read endpoints (search, results, static) — default 120 req/60s
	Read RateLimitEndpointConfig `yaml:"read"`
	// Write endpoints (prefs, alerts, contact) — default 10 req/60s
	Write RateLimitEndpointConfig `yaml:"write"`
	// Health endpoint (/server/healthz) — default 120 req/60s
	Health RateLimitEndpointConfig `yaml:"health"`
	// Strict sensitive operations (owner-token issue/reveal/rotate/revoke) — default 10 req/900s.
	Strict RateLimitEndpointConfig `yaml:"strict"`
	// AuthFailures limits failed token authentication attempts — default 5 req/900s.
	AuthFailures RateLimitEndpointConfig `yaml:"auth_failures"`
	// GlobalBurst is the maximum burst size per IP across all endpoint types
	GlobalBurst int `yaml:"global_burst"`
}

// LogsConfig represents logging configuration
type LogFileConfig struct {
	Filename string `yaml:"filename,omitempty"`
	Format   string `yaml:"format"`
	Custom   string `yaml:"custom,omitempty"`
}

type AccessLogConfig struct {
	LogFileConfig   `yaml:",inline"`
	Rotate          string `yaml:"rotate,omitempty"`
	LogHealthChecks bool   `yaml:"-"`
}

type AuditLogConfig struct {
	LogFileConfig    `yaml:",inline"`
	Rotate           string       `yaml:"rotate,omitempty"`
	Keep             string       `yaml:"keep,omitempty"`
	Group            string       `yaml:"group"`
	Enabled          bool         `yaml:"enabled"`
	Compress         OptionalBool `yaml:"compress"`
	IncludeUserAgent bool         `yaml:"include_user_agent"`
}

// OptionalBool distinguishes an omitted or empty inherited setting from an
// explicit false override in YAML configuration.
type OptionalBool struct {
	Set   bool
	Value bool
}

func (value *OptionalBool) UnmarshalYAML(node *yaml.Node) error {
	if node == nil || node.Tag == "!!null" || strings.TrimSpace(node.Value) == "" {
		*value = OptionalBool{}
		return nil
	}
	parsed, err := ParseBool(node.Value, false)
	if err != nil {
		return fmt.Errorf("invalid optional boolean %q: %w", node.Value, err)
	}
	*value = OptionalBool{Set: true, Value: parsed}
	return nil
}

func (value OptionalBool) MarshalYAML() (any, error) {
	if !value.Set {
		return "", nil
	}
	return value.Value, nil
}

type DebugLogConfig struct {
	LogFileConfig `yaml:",inline"`
	Enabled       bool `yaml:"enabled"`
}

type LogsConfig struct {
	Dir      string `yaml:"dir,omitempty"`
	Level    string `yaml:"level"`
	File     string `yaml:"file"`
	Format   string `yaml:"format"`
	Defaults struct {
		Custom string `yaml:"custom"`
		Rotate string `yaml:"rotate"`
		Keep   string `yaml:"keep"`
	} `yaml:"defaults"`
	Compress bool             `yaml:"compress"`
	Access   AccessLogConfig  `yaml:"access"`
	Server   LogFileConfig    `yaml:"server"`
	Error    LogFileConfig    `yaml:"error"`
	Audit    AuditLogConfig   `yaml:"audit"`
	Security LogFileConfig    `yaml:"security"`
	Debug    DebugLogConfig   `yaml:"debug"`
	Remote   RemoteLogsConfig `yaml:"remote"`
}

type RemoteLogsConfig struct {
	Loki   RemoteLokiConfig   `yaml:"loki"`
	Syslog RemoteSyslogConfig `yaml:"syslog"`
}

type RemoteLokiConfig struct {
	Debug         bool                 `yaml:"debug"`
	Enabled       bool                 `yaml:"enabled"`
	PushURL       string               `yaml:"push_url"`
	TenantID      string               `yaml:"tenant_id"`
	Auth          RemoteLokiAuthConfig `yaml:"auth"`
	Labels        RemoteLokiLabels     `yaml:"labels"`
	BatchSize     int                  `yaml:"batch_size"`
	FlushInterval string               `yaml:"flush_interval"`
	QueueCapacity int                  `yaml:"queue_capacity"`
}

type RemoteLokiAuthConfig struct {
	Type        string `yaml:"type"`
	BearerToken string `yaml:"bearer_token"`
	Username    string `yaml:"username"`
	Password    string `yaml:"password"`
}

type RemoteLokiLabels struct {
	Service     string `yaml:"service"`
	Environment string `yaml:"environment"`
}

type RemoteSyslogConfig struct {
	Enabled      bool                  `yaml:"enabled"`
	ForwardDebug bool                  `yaml:"forward_debug"`
	Address      string                `yaml:"address"`
	Transport    string                `yaml:"transport"`
	AppName      string                `yaml:"app_name"`
	Facility     string                `yaml:"facility"`
	TLS          RemoteSyslogTLSConfig `yaml:"tls"`
}

type RemoteSyslogTLSConfig struct {
	VerifyPeer     bool   `yaml:"verify_peer"`
	CAFile         string `yaml:"ca_file"`
	ClientCertFile string `yaml:"client_cert_file"`
	ClientKeyFile  string `yaml:"client_key_file"`
}

// I2PConfig represents I2P eepsite configuration per AI.md PART 31.2.
// OPT-IN: the eepsite is created only when Enabled is true; no provider is
// contacted and no port is allocated while it is false.
type I2PConfig struct {
	// Explicit value. When omitted, application containers enable the eepsite
	// and other environments leave it disabled.
	Enabled bool `yaml:"enabled"`
	// Expose controls publication of the I2P address on public surfaces.
	Expose bool `yaml:"expose"`
	// Path to the i2pd binary (auto-detected if empty). Model A when found.
	Binary string `yaml:"binary"`
	// SAM bridge address for Model B (external I2P router). Used only when no
	// i2pd binary is available. Default is the I2P SAMv3 default port.
	SAMAddress string `yaml:"sam_address"`
	// Virtual port the eepsite listens on (what users connect to)
	VirtualPort int `yaml:"virtual_port"`
	// Hops per tunnel (0-7; higher = more anonymity, more latency)
	InboundLength  int `yaml:"inbound_length"`
	OutboundLength int `yaml:"outbound_length"`
	// Parallel tunnels (1-16; higher = more resilient)
	InboundQuantity  int `yaml:"inbound_quantity"`
	OutboundQuantity int `yaml:"outbound_quantity"`
	// SAM/destination signature type (7 = EdDSA-SHA512-Ed25519)
	SignatureType int `yaml:"signature_type"`
	// Bootstrap timeout in seconds: 30-600, default 300
	BootstrapTimeout int `yaml:"bootstrap_timeout"`
}

type SOCKS5ProxyChainConfig struct {
	Hops []SOCKS5ProxyHopConfig `yaml:"hops"`
}

type SOCKS5ProxyHopConfig struct {
	Address  string `yaml:"address"`
	Username string `yaml:"username,omitempty"`
	Password string `yaml:"password,omitempty"`
}

// TorConfig represents Tor configuration
// Per AI.md PART 32: "Auto-enabled if tor binary is installed - no enable flag needed"
type TorConfig struct {
	// Runtime state - NOT configurable
	// Computed at runtime when Tor binary is found
	Enabled bool `yaml:"enabled"`
	// Set at runtime when Tor starts
	OnionAddress string `yaml:"-"`
	// Expose controls publication of the Tor address on public surfaces.
	Expose bool `yaml:"expose"`

	// Contact email for .onion responses (security.txt, contact pages, error pages)
	// Per AI.md PART 12 Tor Hidden Service Configuration.
	// If unset, no email is shown on Tor responses — never fall back to the clearnet email
	ContactEmail string `yaml:"contact_email"`

	// Binary path (empty = auto-detect)
	Binary string `yaml:"binary"`

	// --- Outbound Network Settings ---
	// Use Tor network for outbound connections (server-wide default)
	UseNetwork bool `yaml:"use_network"`

	// --- Performance Settings ---
	// Maximum circuits to keep open (1-128, default 32)
	MaxCircuits int `yaml:"max_circuits"`
	// Time allowed to discover and authenticate Tor's control port (10-300 seconds, default 60)
	StartupTimeout int `yaml:"startup_timeout"`
	// Circuit timeout in seconds (10-300, default 60)
	CircuitTimeout int `yaml:"circuit_timeout"`
	// Bootstrap timeout in seconds (30-600, default 180)
	BootstrapTimeout int `yaml:"bootstrap_timeout"`

	// --- Security Settings ---
	// Scrub sensitive info from Tor logs (default true)
	SafeLogging bool `yaml:"safe_logging"`
	// Maximum concurrent streams per circuit (10-500, default 100)
	MaxStreamsPerCircuit int `yaml:"max_streams_per_circuit"`
	// Close circuit when stream limit exceeded (default true)
	CloseCircuitOnStreamLimit bool `yaml:"close_circuit_on_stream_limit"`

	// --- Bandwidth Settings ---
	// Maximum bandwidth rate per second (e.g., "1 MB", "500 KB")
	BandwidthRate string `yaml:"bandwidth_rate"`
	// Maximum bandwidth burst per second (e.g., "2 MB", "1 MB")
	BandwidthBurst string `yaml:"bandwidth_burst"`
	// Maximum monthly bandwidth (e.g., "100 GB", "50 GB", "unlimited")
	MaxMonthlyBandwidth string `yaml:"max_monthly_bandwidth"`

	// --- Hidden Service Settings ---
	// Number of introduction points (3-10, default 3)
	NumIntroPoints int `yaml:"num_intro_points"`
	// Virtual port for hidden service (1-65535, default 80)
	// Per AI.md PART 32: yaml key is "virtual_port"
	VirtualPort int `yaml:"virtual_port"`
}

// NotificationsConfig represents server.notifications per AI.md PART 17:
// public WebUI toasts (client-side, visitor-facing) and email (SMTP),
// including per-event email enable/disable switches.
type NotificationsConfig struct {
	WebUI         WebUINotifyConfig   `yaml:"webui"`
	Email         EmailConfig         `yaml:"email"`
	DatabaseError DatabaseErrorConfig `yaml:"database_error"`
	DiskLow       DiskLowConfig       `yaml:"disk_low"`
}

// DatabaseErrorConfig controls the scheduled database health notification.
type DatabaseErrorConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Failures int    `yaml:"failures"`
	Repeat   string `yaml:"repeat"`
}

// DiskLowConfig configures scheduled per-volume low-disk notifications.
type DiskLowConfig struct {
	Enabled          bool   `yaml:"enabled"`
	ThresholdPercent int    `yaml:"threshold_percent"`
	Repeat           string `yaml:"repeat"`
}

// WebUINotifyConfig represents client-side toast notification defaults.
// Per AI.md PART 17 "Sane Defaults": position top-right, duration 3s, warning 5s.
type WebUINotifyConfig struct {
	// top-right, top-left, bottom-right, bottom-left
	Position string `yaml:"position"`
	// seconds for success/info toasts (0 = manual dismiss)
	Duration int `yaml:"duration"`
	// seconds for warning toasts (0 = manual dismiss)
	WarningDuration int `yaml:"warning_duration"`
}

// EmailConfig represents email/SMTP configuration
// Per AI.md PART 17: Nested SMTP and From blocks
type EmailConfig struct {
	// Enabled is auto-set based on SMTP availability (no manual toggle)
	// Computed, not stored
	Enabled bool            `yaml:"-"`
	SMTP    SMTPConfig      `yaml:"smtp"`
	From    EmailFromConfig `yaml:"from"`
	ReplyTo string          `yaml:"reply_to"`
	// Per-event email settings (override defaults) — AI.md PART 17
	Events EmailEventsConfig `yaml:"events"`
}

// EmailEventsConfig represents per-event email enable/disable switches.
// Per AI.md PART 17 "Configuration" → server.notifications.email.events.
type EmailEventsConfig struct {
	Startup          bool `yaml:"startup"`
	Shutdown         bool `yaml:"shutdown"`
	BackupComplete   bool `yaml:"backup_complete"`
	BackupFailed     bool `yaml:"backup_failed"`
	SSLExpiring      bool `yaml:"ssl_expiring"`
	SSLRenewed       bool `yaml:"ssl_renewed"`
	SSLRenewalFailed bool `yaml:"ssl_renewal_failed"`
	SecurityAlert    bool `yaml:"security_alert"`
	SchedulerError   bool `yaml:"scheduler_error"`
	DatabaseError    bool `yaml:"database_error"`
	UpdateAvailable  bool `yaml:"update_available"`
	UpdateInstalled  bool `yaml:"update_installed"`
	UpdateFailed     bool `yaml:"update_failed"`
	UpdateStaged     bool `yaml:"update_staged"`
	IPBlocked        bool `yaml:"ip_blocked"`
}

// SMTPConfig represents SMTP server configuration
// Per AI.md PART 17: SMTP configuration with env var overrides
type SMTPConfig struct {
	// If empty: autodetect local SMTP on startup
	// If set: test connection on startup
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	// TLS mode: auto, starttls, tls, none
	TLS string `yaml:"tls"`
}

// EmailFromConfig represents the from address configuration
// Per AI.md PART 17: From name and email defaults
type EmailFromConfig struct {
	// Default: app title
	Name string `yaml:"name"`
	// Default: no-reply@{fqdn}
	Email string `yaml:"email"`
}

// CSRFConfig represents CSRF protection configuration per AI.md PART 11/16.
type CSRFConfig struct {
	Enabled    bool   `yaml:"enabled"`
	CookieName string `yaml:"cookie_name"`
	HeaderName string `yaml:"header_name"`
	FieldName  string `yaml:"field_name"`
	// Secure controls the Secure attribute on the csrf_token cookie: "auto"
	// (default) sets Secure when the request is served over HTTPS, "true" always
	// sets it, "false" never does. Per AI.md PART 16 Configuration.
	Secure string `yaml:"secure"`
	// ExemptPaths lists request paths that bypass CSRF token validation and the
	// Sec-Fetch-Site cross-site rejection (webhooks, machine-to-machine callbacks).
	// Per AI.md PART 11 Sec-Fetch-* Request Validation table.
	ExemptPaths []string `yaml:"exempt_paths"`
}

// SecurityHeadersConfig represents the security response headers per AI.md PART 11.
type SecurityHeadersConfig struct {
	XFrameOptions         string `yaml:"x_frame_options"`
	XContentTypeOptions   string `yaml:"x_content_type_options"`
	XXSSProtection        string `yaml:"x_xss_protection"`
	ReferrerPolicy        string `yaml:"referrer_policy"`
	ContentSecurityPolicy string `yaml:"content_security_policy"`
	// Per AI.md PART 11: cross-origin isolation headers
	// Cross-Origin-Opener-Policy (default: unsafe-none)
	COOP string `yaml:"coop"`
	// Cross-Origin-Embedder-Policy (default: unsafe-none)
	COEP string `yaml:"coep"`
	// Cross-Origin-Resource-Policy (default: cross-origin)
	CORP string `yaml:"corp"`
	// Emit Origin-Agent-Cluster: ?1 (always on per spec)
	OriginAgentCluster bool `yaml:"origin_agent_cluster"`
	// X-Permitted-Cross-Domain-Policies (default: none)
	CrossDomainPolicies string `yaml:"cross_domain_policies"`
	// SecFetchValidation rejects cross-site state-changing requests using the
	// Sec-Fetch-* request headers (present-and-bad reject only) per AI.md PART 11.
	SecFetchValidation bool `yaml:"sec_fetch_validation"`
}

// BlocklistSourceConfig describes one operator-configured blocklist feed.
type BlocklistSourceConfig struct {
	ID      string `yaml:"id"`
	URL     string `yaml:"url"`
	Type    string `yaml:"type"`
	Format  string `yaml:"format"`
	Enabled *bool  `yaml:"enabled"`
}

// SecurityConfig represents security configuration
type SecurityConfig struct {
	// InstallationSecret is a per-install random secret (32 bytes, base64-encoded),
	// generated once on first run. Per AI.md PART 11 it is the HMAC key used to derive
	// the rotating {security_id} token and the KDF input for the PGP private-key
	// encryption at rest. Never logged, never returned in any API response.
	InstallationSecret string `yaml:"installation_secret"`
	// InstallationSecretPrevious holds the value replaced by the most recent
	// `--maintenance secret rotate installation_secret`. Per AI.md PART 11
	// ("Secret Rotation") the previous secret stays valid for 7 days so
	// in-flight {security_id} URLs still validate. Empty when never rotated.
	InstallationSecretPrevious string `yaml:"installation_secret_previous"`
	// InstallationSecretPreviousExpires is the RFC3339 UTC instant after which
	// InstallationSecretPrevious is no longer accepted.
	InstallationSecretPreviousExpires string `yaml:"installation_secret_previous_expires"`
	// EncryptionKey is a per-install random AES-256-GCM key (32 bytes, base64-encoded),
	// generated once on first run. Per AI.md PART 11 ("Other Project-Level Secrets") it is
	// the canonical at-rest encryption key for ALL sensitive server data: API token hashes,
	// security report bodies (AES fallback when no PGP keypair exists), and any future
	// at-rest encrypted data. Never logged, never returned in any API response.
	EncryptionKey        string `yaml:"encryption_key"`
	EncryptionKeyVersion int    `yaml:"encryption_key_version"`
	// EncryptionKeyPrevious holds the value replaced by the most recent
	// `--maintenance secret rotate encryption_key`. Per AI.md PART 11
	// ("Secret Rotation") the previous key is kept 30 days so any at-rest data
	// not yet re-encrypted can still be decrypted. Empty when never rotated.
	EncryptionKeyPrevious string `yaml:"encryption_key_previous"`
	// EncryptionKeyPreviousExpires is the RFC3339 UTC instant after which
	// EncryptionKeyPrevious is no longer used as a decryption fallback.
	EncryptionKeyPreviousExpires string `yaml:"encryption_key_previous_expires"`
	// CSRF protection configuration.
	CSRF CSRFConfig `yaml:"csrf"`
	// Headers holds the security response headers and Sec-Fetch/Clear-Site-Data controls.
	Headers SecurityHeadersConfig `yaml:"headers"`
	// HSTS per AI.md PART 11
	HSTS struct {
		Enabled           bool `yaml:"enabled"`
		MaxAgeSeconds     int  `yaml:"max_age_seconds"`
		IncludeSubDomains bool `yaml:"include_subdomains"`
		Preload           bool `yaml:"preload"`
	} `yaml:"hsts"`
	// NEL (Network Error Logging) per AI.md PART 11
	NEL struct {
		Enabled           bool    `yaml:"enabled"`
		MaxAgeSeconds     int     `yaml:"max_age_seconds"`
		IncludeSubDomains bool    `yaml:"include_subdomains"`
		SampleRate        float64 `yaml:"sample_rate"`
	} `yaml:"nel"`
	Reports SecurityReportsConfig `yaml:"reports"`
	// Allowlist lists IPs/CIDRs that bypass blocklist, rate-limit, and GeoIP checks.
	Allowlist []AllowlistEntry `yaml:"allowlist"`
	// BlockedIPs lists permanent CIDR blocks with an optional operator description.
	BlockedIPs []AllowlistEntry `yaml:"blocked_ips"`
	// ExtraSources adds operator-selected IP, CIDR, and domain feeds.
	ExtraSources []BlocklistSourceConfig `yaml:"extra_sources"`
}

// SecurityReportsConfig controls retention of closed coordinated-disclosure reports.
type SecurityReportsConfig struct {
	RetentionDays int `yaml:"retention_days"`
}

// AuthConfig represents external authentication configuration per AI.md PART 31
type AuthConfig struct {
	OIDC []OIDCProviderConfig `yaml:"oidc"`
	LDAP []LDAPConfig         `yaml:"ldap"`
}

// OIDCProviderConfig represents an OIDC provider configuration
type OIDCProviderConfig struct {
	ID           string   `yaml:"id"`
	Name         string   `yaml:"name"`
	Enabled      bool     `yaml:"enabled"`
	Issuer       string   `yaml:"issuer"`
	ClientID     string   `yaml:"client_id"`
	ClientSecret string   `yaml:"client_secret"`
	RedirectURL  string   `yaml:"redirect_url"`
	Scopes       []string `yaml:"scopes"`
	GroupsClaim  string   `yaml:"groups_claim"`
	AutoCreate   bool     `yaml:"auto_create"`
}

// LDAPConfig represents LDAP authentication configuration
type LDAPConfig struct {
	ID              string `yaml:"id"`
	Name            string `yaml:"name"`
	Enabled         bool   `yaml:"enabled"`
	Host            string `yaml:"host"`
	Port            int    `yaml:"port"`
	UseTLS          bool   `yaml:"use_tls"`
	SkipTLSVerify   bool   `yaml:"skip_tls_verify"`
	BindDN          string `yaml:"bind_dn"`
	BindPassword    string `yaml:"bind_password"`
	BaseDN          string `yaml:"base_dn"`
	UserFilter      string `yaml:"user_filter"`
	UsernameAttr    string `yaml:"username_attr"`
	EmailAttr       string `yaml:"email_attr"`
	GroupFilter     string `yaml:"group_filter"`
	GroupMemberAttr string `yaml:"group_member_attr"`
}

// PagesConfig represents standard pages configuration
type PagesConfig struct {
	About struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"about"`
	Privacy struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"privacy"`
	Contact ContactPageConfig `yaml:"contact"`
	Help    struct {
		Enabled bool   `yaml:"enabled"`
		Content any    `yaml:"content"`
		MCP     string `yaml:"mcp"`
	} `yaml:"help"`
	Terms struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"terms"`
}

// ResolveHelpContent returns the localized Markdown help body, if one is
// configured. Language maps use the exact resolved language, then `default`;
// they never depend on map iteration order.
func ResolveHelpContent(value any, language string) (string, bool) {
	resolve := func(values map[string]any) (string, bool) {
		if body, ok := values[language].(string); ok && strings.TrimSpace(body) != "" {
			return body, true
		}
		if body, ok := values["default"].(string); ok && strings.TrimSpace(body) != "" {
			return body, true
		}
		return "", false
	}
	switch content := value.(type) {
	case string:
		return content, strings.TrimSpace(content) != ""
	case map[string]any:
		return resolve(content)
	case map[any]any:
		values := make(map[string]any, len(content))
		for key, body := range content {
			languageKey, ok := key.(string)
			if !ok {
				continue
			}
			values[languageKey] = body
		}
		return resolve(values)
	default:
		return "", false
	}
}

func validateHelpContent(value any) error {
	switch content := value.(type) {
	case string:
		return nil
	case map[string]any:
		for language, body := range content {
			if language != "default" && !i18n.IsValidLanguageCode(language) {
				return fmt.Errorf("unsupported language key %q", language)
			}
			if _, ok := body.(string); !ok {
				return fmt.Errorf("content for %q must be Markdown text", language)
			}
		}
		return nil
	case map[any]any:
		for rawLanguage, body := range content {
			language, ok := rawLanguage.(string)
			if !ok {
				return fmt.Errorf("language map keys must be strings")
			}
			if language != "default" && !i18n.IsValidLanguageCode(language) {
				return fmt.Errorf("unsupported language key %q", language)
			}
			if _, ok := body.(string); !ok {
				return fmt.Errorf("content for %q must be Markdown text", language)
			}
		}
		return nil
	default:
		return fmt.Errorf("content must be Markdown text or a language map")
	}
}

type ContactPageConfig struct {
	Enabled        bool                  `yaml:"enabled"`
	Email          string                `yaml:"email"`
	Captcha        string                `yaml:"captcha"`
	CaptchaSiteKey string                `yaml:"captcha_site_key"`
	CaptchaSecret  string                `yaml:"captcha_secret_key"`
	SuccessMessage string                `yaml:"success_message"`
	Antispam       ContactAntispamConfig `yaml:"antispam"`
}

type ContactAntispamConfig struct {
	Honeypot             bool     `yaml:"honeypot"`
	RejectMarkup         bool     `yaml:"reject_markup"`
	MinFillSeconds       int      `yaml:"min_fill_seconds"`
	MaxAgeSeconds        int      `yaml:"max_age_seconds"`
	ReviewMinSeconds     int      `yaml:"review_min_seconds"`
	ReviewMaxSeconds     int      `yaml:"review_max_seconds"`
	Strikes              int      `yaml:"strikes"`
	BanHours             int      `yaml:"ban_hours"`
	PerIP                int      `yaml:"per_ip"`
	PerEmail             int      `yaml:"per_email"`
	Global               int      `yaml:"global"`
	Window               string   `yaml:"window"`
	MaxLinks             int      `yaml:"max_links"`
	BlockedLinkDomains   []string `yaml:"blocked_link_domains"`
	BlockedWords         []string `yaml:"blocked_words"`
	BlockedEmailDomains  []string `yaml:"blocked_email_domains"`
	DuplicateWindowHours int      `yaml:"duplicate_window_hours"`
}

// AnnouncementsConfig represents announcement settings (per AI.md)
type AnnouncementsConfig struct {
	Enabled  bool           `yaml:"enabled"`
	Messages []Announcement `yaml:"messages"`
}

// Announcement represents a single announcement message
type Announcement struct {
	ID string `yaml:"id"`
	// warning, info, error, success
	Type    string `yaml:"type"`
	Title   string `yaml:"title"`
	Message string `yaml:"message"`
	// ISO 8601 datetime
	Start string `yaml:"start"`
	// ISO 8601 datetime
	End string `yaml:"end"`
	// User can dismiss
	Dismissible bool `yaml:"dismissible"`
}

// TrackingConfig holds server-wide analytics configuration per AI.md PART 12.
// Supported types: google, matomo, piwik, owa, fathom, plausible, umami, simple, cloudflare.
// Empty or "none" disables all analytics.
type TrackingConfig struct {
	// Analytics platform type; "" or "none" = disabled
	Type string `yaml:"type"`
	// Platform-specific tracking/site ID
	ID string `yaml:"id"`
	// Self-hosted URL — required for matomo, piwik, owa, umami; unused for google/fathom/plausible/cloudflare
	URL string `yaml:"url"`
}

// PrivacyConfig represents server-wide privacy/data-handling policy per AI.md
// PART 12 "Privacy Settings". The Data.Sold flag drives dynamic privacy
// messaging (consent banner text, privacy-page summary) and gates the CCPA
// "Do Not Sell My Personal Information" opt-out toggle: when false the site
// shows a "we do not sell" notice, when true it renders the opt-out form that
// POSTs to /server/ccpa.
type PrivacyConfig struct {
	// Data controls data-handling and CCPA compliance.
	Data PrivacyDataPolicy `yaml:"data"`
	// Retention controls how long data is kept and which user rights apply.
	Retention PrivacyRetention `yaml:"retention"`
	// Consent holds the dynamic cookie-consent banner messages.
	Consent PrivacyConsent `yaml:"consent"`
	// Cookies controls which cookie categories are advertised on the privacy page.
	Cookies CookieCategories `yaml:"cookies"`
	// ThirdParty lists third-party services that receive user data (if any).
	ThirdParty PrivacyThirdParty `yaml:"third_party"`
	// Content holds the Markdown body of each privacy-page section.
	Content PrivacyContent `yaml:"-"`
}

// PrivacyDataPolicy controls data handling and CCPA compliance.
type PrivacyDataPolicy struct {
	// Sold reports whether user data may be sold to third parties.
	// Default false. The MIT license permits downstream operators to set
	// this true if they sell data — the UI adjusts accordingly.
	Sold bool `yaml:"sold"`
	// StoredOnServer reports that all user data lives on this server rather
	// than in third-party cloud services. Default true.
	StoredOnServer bool `yaml:"stored_on_server"`
	// Sharing enumerates the conditions under which data may reach a third party.
	Sharing []PrivacySharingCondition `yaml:"sharing"`
}

// PrivacySharingCondition describes one condition under which user data may be
// shared with a third party, shown on the privacy page.
type PrivacySharingCondition struct {
	// Condition is the trigger name: analytics, email, user_initiated.
	Condition string `yaml:"condition"`
	// When describes the circumstances in which sharing occurs.
	When string `yaml:"when"`
	// Data describes what is shared.
	Data string `yaml:"data"`
}

// PrivacyRetention describes how long data is kept and which rights apply.
type PrivacyRetention struct {
	// Period accepts operator text shared by all locales or a localized map.
	// Empty values fall back to the translated default.
	Period any `yaml:"period"`
	// ExportAvailable enables the "Export your data" right on the privacy page.
	ExportAvailable bool `yaml:"export_available"`
	// DeletionAvailable enables the "Delete your account" right on the privacy page.
	DeletionAvailable bool `yaml:"deletion_available"`
}

// PeriodForLanguage resolves operator-provided retention text for one locale.
// Scalars apply to every language; maps try the requested language, then
// "default". Empty and unset values leave the translated built-in as fallback.
func (r PrivacyRetention) PeriodForLanguage(language string) string {
	switch value := r.Period.(type) {
	case string:
		return strings.TrimSpace(value)
	case map[string]interface{}:
		if text, ok := value[strings.TrimSpace(language)].(string); ok && strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
		if text, ok := value["default"].(string); ok {
			return strings.TrimSpace(text)
		}
	case map[string]string:
		if text := strings.TrimSpace(value[strings.TrimSpace(language)]); text != "" {
			return text
		}
		return strings.TrimSpace(value["default"])
	case map[interface{}]interface{}:
		if text, ok := value[strings.TrimSpace(language)].(string); ok && strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
		if text, ok := value["default"].(string); ok {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

// PrivacyConsent holds the cookie-consent banner messages. MessageIfSold is
// shown in place of Message when Data.Sold is true (dynamic privacy messaging
// per AI.md PART 12). Empty values fall back to the translated default.
type PrivacyConsent struct {
	// ShowUntilAcknowledged keeps the banner on every frontend page until the
	// visitor accepts or declines.
	ShowUntilAcknowledged bool `yaml:"show_until_acknowledged"`
	// Message is the consent banner text when Data.Sold is false.
	Message string `yaml:"message"`
	// MessageIfSold is the consent banner text when Data.Sold is true.
	MessageIfSold string `yaml:"message_if_sold"`
	// PolicyText and PolicyURL describe the privacy-policy link.
	PolicyText    string `yaml:"policy_text"`
	PolicyURL     string `yaml:"policy_url"`
	PolicyVersion string `yaml:"policy_version"`
	// ButtonsDecline and ButtonsAccept label the consent actions.
	ButtonsDecline string `yaml:"buttons_decline"`
	ButtonsAccept  string `yaml:"buttons_accept"`
	// ShowPreferences renders the granular "Manage Preferences" link.
	ShowPreferences bool `yaml:"show_preferences"`
	// PreferencesText is the label of the "Manage Preferences" link.
	PreferencesText string `yaml:"preferences_text"`
}

// PrivacyConsentPolicy is the privacy-policy link shown in the consent banner.

// PrivacyConsentButtons holds the consent banner button labels.

// CookieCategories controls which optional cookie categories are offered.
type CookieCategories struct {
	PreferencesEnabled bool `yaml:"preferences_enabled"`
	AnalyticsEnabled   bool `yaml:"analytics_enabled"`
}

// PrivacyThirdParty lists third-party services that receive user data.
type PrivacyThirdParty struct {
	Services []PrivacyThirdPartyService `yaml:"services"`
}

// PrivacyThirdPartyService describes one third-party recipient of user data.
type PrivacyThirdPartyService struct {
	Name      string `yaml:"name"`
	Purpose   string `yaml:"purpose"`
	DataSent  string `yaml:"data_sent"`
	PolicyURL string `yaml:"policy_url"`
}

// PrivacyContent holds the Markdown body of each privacy-page section, with
// sold / not-sold variants of the data-usage section.
type PrivacyContent struct {
	DataCollection string `yaml:"data_collection"`
	// DataUsage is used when Data.Sold is false.
	DataUsage string `yaml:"data_usage"`
	// DataUsageIfSold is used when Data.Sold is true.
	DataUsageIfSold string `yaml:"data_usage_if_sold"`
	DataSecurity    string `yaml:"data_security"`
}

// ConsentMessage returns the consent banner text for the current data-sold
// state: MessageIfSold when data may be sold (and set), otherwise Message.
func (p PrivacyConfig) ConsentMessage() string {
	if p.Data.Sold && p.Consent.MessageIfSold != "" {
		return p.Consent.MessageIfSold
	}
	return p.Consent.Message
}

// AnalyticsDescription returns the analytics cookie description with the
// suffix that matches the current data-sold state (AI.md PART 12).
func (p PrivacyConfig) AnalyticsDescription(lang string) string {
	suffixKey := "privacy.cookies.analytics_suffix_not_sold"
	if p.Data.Sold {
		suffixKey = "privacy.cookies.analytics_suffix_sold"
	}
	return i18n.T(lang, "privacy.cookies.analytics") + " " + i18n.T(lang, suffixKey)
}

// DataUsageContent returns the data-usage privacy-page section matching the
// current data-sold state (AI.md PART 12).
func (p PrivacyConfig) DataUsageContent() string {
	if p.Data.Sold && p.Content.DataUsageIfSold != "" {
		return p.Content.DataUsageIfSold
	}
	return p.Content.DataUsage
}

// IsCCPAApplicable reports whether the CCPA "Do Not Sell My Personal
// Information" opt-out must be offered (AI.md PART 12).
func (p PrivacyConfig) IsCCPAApplicable() bool {
	return p.Data.Sold
}

// ActiveAnnouncements returns announcements that are currently active
func (c *AnnouncementsConfig) ActiveAnnouncements() []Announcement {
	if !c.Enabled {
		return nil
	}

	now := time.Now()
	var active []Announcement

	for _, a := range c.Messages {
		// Parse start time
		var startTime, endTime time.Time
		var err error

		if a.Start != "" {
			startTime, err = time.Parse(time.RFC3339, a.Start)
			if err != nil {
				// Zero time means always started
				startTime = time.Time{}
			}
		}

		if a.End != "" {
			endTime, err = time.Parse(time.RFC3339, a.End)
			if err != nil {
				// Zero time means never ends
				endTime = time.Time{}
			}
		}

		// Check if announcement is active
		isActive := true
		if !startTime.IsZero() && now.Before(startTime) {
			isActive = false
		}
		if !endTime.IsZero() && now.After(endTime) {
			isActive = false
		}

		if isActive {
			active = append(active, a)
		}
	}

	return active
}

// SchedulerConfig represents root-level scheduler configuration per AI.md PART 18.
// Note: Scheduler is ALWAYS RUNNING - no enable/disable option for the scheduler itself
type SchedulerConfig struct {
	// Timezone for scheduled tasks (default: America/New_York)
	Timezone string `yaml:"timezone"`
	// CatchUpWindow: run missed tasks if within this duration (default: 1h)
	CatchUpWindow string `yaml:"catch_up_window"`
	// Task-specific configuration (only skippable tasks can be disabled)
	SSLRenewal TaskConfig `yaml:"ssl_renewal"`
	// Cookie signing key rotation schedule (required, cannot be disabled)
	CookieKeyRotation TaskConfig `yaml:"cookie_key_rotation"`
	// Daily backup at 02:00 (skippable)
	BackupDaily TaskConfig `yaml:"backup_daily"`
	// Hourly incremental backup (skippable, disabled by default)
	BackupHourly TaskConfig `yaml:"backup_hourly"`
	// GeoIP database update (skippable)
	GeoIPUpdate TaskConfig `yaml:"geoip_update"`
	// Blocklist update (skippable)
	BlocklistUpdate TaskConfig `yaml:"blocklist_update"`
	// CVE database update (skippable)
	CVEUpdate TaskConfig `yaml:"cve_update"`
	// Update check (skippable) - notify-only newer-version check
	UpdateCheck     TaskConfig `yaml:"update_check"`
	DiskCheck       TaskConfig `yaml:"disk_check"`
	DatabaseCheck   TaskConfig `yaml:"database_check"`
	TokenCleanup    TaskConfig `yaml:"token_cleanup"`
	LogRotation     TaskConfig `yaml:"log_rotation"`
	HealthcheckSelf TaskConfig `yaml:"healthcheck_self"`
	TorHealth       TaskConfig `yaml:"tor_health"`
	I2PHealth       TaskConfig `yaml:"i2p_health"`
	AlertsImmediate TaskConfig `yaml:"alerts_immediate"`
	AlertsDaily     TaskConfig `yaml:"alerts_daily"`
	AlertsWeekly    TaskConfig `yaml:"alerts_weekly"`
	SecurityCleanup TaskConfig `yaml:"security_cleanup"`
	PublicIPRefresh TaskConfig `yaml:"public_ip_refresh"`
	KeyserverRetry  TaskConfig `yaml:"keyserver_retry"`
	IPBlockCleanup  TaskConfig `yaml:"ip_block_cleanup"`
	HealthProbe     TaskConfig `yaml:"health_probe"`
}

// TaskConfig represents configuration for a scheduled task
type TaskConfig struct {
	// Cron expression or @every interval
	Schedule    string `yaml:"schedule"`
	Timeout     string `yaml:"timeout"`
	Enabled     bool   `yaml:"enabled"`
	RetryOnFail bool   `yaml:"retry_on_fail"`
	RetryDelay  string `yaml:"retry_delay"`
}

// CacheConfig represents cache configuration per AI.md PART 18
// Valkey/Redis is an optional shared cache, not a clustering backend (AI.md PART 12 Cache Configuration).
type CacheConfig struct {
	Dir string `yaml:"dir,omitempty"`
	// Type: none (disabled), memory (default), valkey, redis
	Type string `yaml:"type"`

	// Connection: Use EITHER url OR host/port/password (not both)
	// url takes precedence if both are specified
	// Format: redis://user:password@host:port/db or valkey://...
	URL string `yaml:"url"`

	// Individual connection settings (alternative to url)
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
	// ACL username (Redis 6+)
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`

	// TLS settings (for secure connections)
	TLS bool `yaml:"tls"`
	// TLSSkipVerify disables certificate verification (self-signed servers)
	TLSSkipVerify bool `yaml:"tls_skip_verify"`
	// TLSCA, TLSCert and TLSKey name private client TLS files inside config_dir/ssl.
	TLSCA   string `yaml:"tls_ca"`
	TLSCert string `yaml:"tls_cert"`
	TLSKey  string `yaml:"tls_key"`

	// Connection pool settings
	PoolSize int `yaml:"pool_size"`
	MinIdle  int `yaml:"min_idle"`
	// Connection timeout (e.g., "5s")
	Timeout string `yaml:"timeout"`

	// Key prefix to avoid collisions (use unique prefix per app)
	Prefix string `yaml:"prefix"`

	// Default TTL in seconds
	TTL int `yaml:"ttl"`
}

// GeoIPConfig represents GeoIP configuration (uses MMDB from sapics/ip-location-db)
// Per AI.md PART 19: GeoIP configuration
type GeoIPConfig struct {
	// Directory for MMDB files
	Dir string `yaml:"-"`
	// Countries to block (ISO 3166-1 alpha-2)
	DenyCountries []string `yaml:"deny_countries"`
	// If set, only these countries allowed
	AllowedCountries []string `yaml:"allow_countries"`
	// Named operator-authored country lists (name -> codes), for reuse in
	// deny_countries/allow_countries; empty by default, never pre-populated
	// with a bundled regulatory list per AI.md PART 19 "Country Blocking Presets"
	Presets map[string][]string `yaml:"presets"`
	// Content restrictions must remain empty because this project declares no
	// eligible stable public content resources under AI.md PART 19.
	ContentRestrictions map[string][]string `yaml:"content_restrictions"`
	// Behavior for a successful country lookup without a country result.
	UnknownBehavior string `yaml:"unknown_behavior"`
	// Behavior for requests whose Host matches the active Tor onion address.
	TorBehavior string `yaml:"tor_behavior"`
}

const iso3166Alpha2Codes = "AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB " +
	"BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY " +
	"BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX " +
	"CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK " +
	"FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS " +
	"GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR " +
	"IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA " +
	"LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK " +
	"ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE " +
	"NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM " +
	"PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG " +
	"SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF " +
	"TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY " +
	"UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW"

// NormalizeCountryCode validates and normalizes an assigned ISO 3166-1
// alpha-2 code. Codes are stored uppercase; unassigned two-letter strings are
// rejected so an invalid allowlist entry cannot accidentally block all other
// known countries.
func NormalizeCountryCode(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if len(code) != 2 || !strings.Contains(" "+iso3166Alpha2Codes+" ", " "+code+" ") {
		return ""
	}
	return code
}

// NormalizeCountryCodes normalizes a country list, dropping invalid and
// duplicate entries. The returned slice is never nil.
func NormalizeCountryCodes(codes []string) []string {
	out := make([]string, 0, len(codes))
	seen := make(map[string]bool, len(codes))
	for _, raw := range codes {
		code := NormalizeCountryCode(raw)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, code)
	}
	return out
}

// IsValidPresetName reports whether name is usable as a preset key. Names are
// operator-authored labels: lowercase letters, digits, hyphen, and underscore.
func IsValidPresetName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}

// PresetNames returns the configured preset names in sorted order.
func (g *GeoIPConfig) PresetNames() []string {
	names := make([]string, 0, len(g.Presets))
	for name := range g.Presets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Preset returns the country codes stored under name.
// Per AI.md PART 19 a preset is never applied automatically: resolving one
// only produces the list for the operator to review and save.
func (g *GeoIPConfig) Preset(name string) ([]string, bool) {
	codes, ok := g.Presets[name]
	if !ok {
		return nil, false
	}
	return append([]string(nil), codes...), true
}

// SetPreset stores codes under name, normalizing the codes first.
// The caller persists the config afterwards; nothing is applied to
// deny_countries or allow_countries by this call.
func (g *GeoIPConfig) SetPreset(name string, codes []string) {
	if g.Presets == nil {
		g.Presets = make(map[string][]string)
	}
	g.Presets[name] = NormalizeCountryCodes(codes)
}

// DeletePreset removes a stored preset and reports whether it existed.
func (g *GeoIPConfig) DeletePreset(name string) bool {
	if _, ok := g.Presets[name]; !ok {
		return false
	}
	delete(g.Presets, name)
	return true
}

// MetricsConfig represents Prometheus-compatible metrics configuration
// Per AI.md PART 20: Metrics configuration
type MetricsConfig struct {
	Enabled bool `yaml:"enabled"`
	// Endpoint path (default: /server/metrics)
	Endpoint string `yaml:"-"`
	// Include system metrics (CPU, memory, disk)
	IncludeSystem bool `yaml:"include_system"`
	// Include Go runtime metrics
	IncludeRuntime bool `yaml:"include_runtime"`
	// Root aliases /metrics and /metrics/{service} (default: true)
	Root MetricsRootConfig `yaml:"root"`
	// Per-service bearer token authentication
	Auth MetricsAuthConfig `yaml:"auth"`
	// Histogram buckets for request duration (seconds)
	DurationBuckets []float64 `yaml:"duration_buckets"`
	// Histogram buckets for request size (bytes)
	SizeBuckets []float64 `yaml:"size_buckets"`
}

// MetricsRootConfig gates the root /metrics alias.
// Per AI.md PART 20: default true, because Prometheus scrapers expect /metrics.
type MetricsRootConfig struct {
	Enabled bool `yaml:"enabled"`
}

// MetricsAuthConfig holds the mandatory per-service bearer tokens.
// Per AI.md PART 20 "Authentication": there is no unauthenticated default;
// allow_unauthenticated is a firewalled-internal-network escape hatch only.
type MetricsAuthConfig struct {
	AllowUnauthenticated bool                `yaml:"allow_unauthenticated"`
	Tokens               MetricsTokensConfig `yaml:"tokens"`
}

// MetricsTokensConfig holds one generated bearer token per metrics service.
type MetricsTokensConfig struct {
	Prometheus string `yaml:"prometheus"`
	Grafana    string `yaml:"grafana"`
	Loki       string `yaml:"loki"`
}

// BackupConfig represents backup configuration
// Per AI.md PART 21: Backup & Restore configuration
type BackupConfig struct {
	Dir string `yaml:"dir,omitempty"`
	// EncryptionPassword is held only in secrets.yml so scheduled backups can
	// run unattended without exposing key material in logs or API responses.
	EncryptionPassword string `yaml:"encryption_password" json:"-"`
	// Encryption configuration
	Encryption BackupEncryptionConfig `yaml:"encryption"`
	// Retention policy
	Retention BackupRetentionConfig `yaml:"retention"`
	// Percent disk usage above which scheduled backups are skipped (default: 90)
	DiskThreshold int `yaml:"disk_threshold"`
}

// RestoreConfig bounds operator-controlled backup restoration.
type RestoreConfig struct {
	MaxArchiveSize  string `yaml:"max_archive_size"`
	MaxExpandedSize string `yaml:"max_expanded_size"`
	MaxFiles        int    `yaml:"max_files"`
	MaxPathLength   int    `yaml:"max_path_length"`
}

// BackupEncryptionConfig represents backup encryption settings
// Per AI.md PART 21: Password is NEVER stored - derived on-demand
type BackupEncryptionConfig struct {
	// true if password was set during setup
	Enabled bool `yaml:"enabled"`
	// Optional password hint (stored, NOT the password)
	Hint string `yaml:"hint"`
}

// BackupRetentionConfig represents backup retention policy
// Per AI.md PART 21: Retention settings
type BackupRetentionConfig struct {
	// Daily full backups to keep (default: 1)
	MaxBackups int `yaml:"max_backups"`
	// Weekly backups (Sunday) to keep (0 = disabled)
	KeepWeekly int `yaml:"keep_weekly"`
	// Monthly backups (1st) to keep (0 = disabled)
	KeepMonthly int `yaml:"keep_monthly"`
	// Yearly backups (Jan 1st) to keep (0 = disabled)
	KeepYearly int `yaml:"keep_yearly"`
	// Absolute or percent size cap overriding count limits (default: "10%"; 0/false/off disables)
	MaxTotalSize string `yaml:"max_total_size"`
}

// ComplianceConfig stores independently enabled compliance standards.
type ComplianceConfig struct {
	GDPR     bool `yaml:"gdpr"`
	CCPA     bool `yaml:"ccpa"`
	HIPAA    bool `yaml:"hipaa"`
	SOC2     bool `yaml:"soc2"`
	PCIDSS   bool `yaml:"pci_dss"`
	ISO27001 bool `yaml:"iso27001"`
	FedRAMP  bool `yaml:"fedramp"`
	LGPD     bool `yaml:"lgpd"`
	PIPEDA   bool `yaml:"pipeda"`
	APPI     bool `yaml:"appi"`
	PDPA     bool `yaml:"pdpa"`
}

// AnyEnabled reports whether any configured standard applies.
func (c ComplianceConfig) AnyEnabled() bool {
	return c.GDPR || c.CCPA || c.HIPAA || c.SOC2 || c.PCIDSS || c.ISO27001 || c.FedRAMP || c.LGPD || c.PIPEDA || c.APPI || c.PDPA
}

// UpdateConfig represents the self-update release channel and rollout policy
// Per AI.md PART 22: Update Configuration
type UpdateConfig struct {
	// Release channel: stable | beta | devel (also settable via --update branch)
	// Default: stable
	Branch string `yaml:"branch"`
	// Auto-install updates found by the update_check task
	// Default OFF: the task only notifies; installing is always an explicit operator decision
	AutoInstall bool `yaml:"auto_install"`
	// Defer window in days (0-365): a release is only eligible once it is this many days old
	// 30 = adopt releases only after they have been public for 30 days; 0 = immediately
	// Gates the scheduled update_check task only - manual --update check/yes always sees the true latest
	DeferDays int `yaml:"defer_days"`
	// Minimum CLI version accepted by the server; empty means no minimum.
	CLIMinVersion string `yaml:"cli_min_version"`
}

// HealthzConfig controls the /healthz root-level alias per AI.md PART 13.
// The canonical endpoint is always /server/healthz; the root alias is opt-in.
type HealthzConfig struct {
	Root struct {
		// Enabled controls whether /healthz and /healthz.txt are registered.
		// Default: false (root alias disabled; use /server/healthz instead).
		Enabled bool `yaml:"enabled"`
	} `yaml:"root"`
}

// DatabaseDriverConfig represents database driver and connection configuration
// Per AI.md PART 5: db.driver and db.url
type DatabaseDriverConfig struct {
	// Driver: sqlite (default, pure Go) or libsql for remote Turso/libsql
	Driver string `yaml:"driver"`
	// URL: auto-created sqlite path for sqlite driver, or libsql://... for remote
	URL string `yaml:"url"`
	// Token is the separate libSQL authentication token when the URL omits authToken.
	Token string `yaml:"token"`
	// Host, Port, Name, Username, Password and SSLMode are the separate
	// connection fields defined by the canonical db.* key reference.
	Host     string `yaml:"host"`
	Port     string `yaml:"port"`
	Name     string `yaml:"name"`
	Username string `yaml:"username"`
	Password string `yaml:"password" json:"-"`
	SSLMode  string `yaml:"sslmode"`
	SSLCA    string `yaml:"ssl_ca"`
	SSLCert  string `yaml:"ssl_cert"`
	SSLKey   string `yaml:"ssl_key"`
	// Pool controls database connection limits.
	Pool DatabasePoolConfig `yaml:"pool"`
	// Cache configures the always-on local SQLite mirror for a remote primary.
	Cache DatabaseMirrorConfig `yaml:"cache"`
}

// DatabaseMirrorConfig configures remote-database mirroring. It is ignored
// when the primary driver is local SQLite.
type DatabaseMirrorConfig struct {
	Path         string `yaml:"path"`
	SyncInterval string `yaml:"sync_interval"`
	MaxAge       string `yaml:"max_age"`
}

// DatabasePoolConfig defines connection pool limits from AI.md PART 10.
type DatabasePoolConfig struct {
	MaxOpen     int    `yaml:"max_open"`
	MaxIdle     int    `yaml:"max_idle"`
	MaxLifetime string `yaml:"max_lifetime"`
	MaxIdleTime string `yaml:"max_idle_time"`
}

// MaintenanceSelfHealConfig represents maintenance mode and self-healing configuration
// Per AI.md PART 5: server.maintenance block with self-healing settings
type MaintenanceSelfHealConfig struct {
	// SelfHealing retry settings
	SelfHealing MaintenanceSelfHealingConfig `yaml:"self_healing"`
	// Cleanup thresholds for auto-cleanup
	Cleanup MaintenanceCleanupConfig `yaml:"cleanup"`
	// Notification settings for maintenance transitions
	Notify MaintenanceNotifyConfig `yaml:"notify"`
}

// MaintenanceSelfHealingConfig holds retry settings for the self-healing loop
// Per AI.md PART 5: enabled, retry_interval, max_attempts
type MaintenanceSelfHealingConfig struct {
	// Enable automatic self-healing attempts
	Enabled bool `yaml:"-"`
	// Duration between retry attempts (e.g., "30s")
	RetryInterval string `yaml:"retry_interval"`
	// Maximum retry attempts before giving up; 0 = unlimited
	MaxAttempts int `yaml:"max_attempts"`
}

// MaintenanceCleanupConfig holds auto-cleanup thresholds used during maintenance
// Per AI.md PART 5: disk_threshold, log_retention_days, backup_keep_count
type MaintenanceCleanupConfig struct {
	// Start cleanup when disk usage exceeds this percentage
	DiskThreshold int `yaml:"disk_threshold"`
	// Delete logs older than this many days during cleanup
	LogRetentionDays int `yaml:"log_retention_days"`
	// Keep this many backups during cleanup
	BackupKeepCount int `yaml:"backup_keep_count"`
}

// MaintenanceNotifyConfig holds notification triggers for maintenance mode transitions
// Per AI.md PART 5: on_enter, on_exit
type MaintenanceNotifyConfig struct {
	// Send notification when entering maintenance mode
	OnEnter bool `yaml:"on_enter"`
	// Send notification when exiting maintenance mode
	OnExit bool `yaml:"on_exit"`
}

// ImageProxyConfig represents image proxy configuration
type ImageProxyConfig struct {
	Enabled bool  `yaml:"enabled"`
	MaxSize int64 `yaml:"max_size"`
	Timeout int   `yaml:"timeout"`
}

// WebhookNotifyConfig holds per-transport webhook URLs for a contact role per AI.md PART 12.
type WebhookNotifyConfig map[string]string

// ContactRoleConfig holds the email and webhooks for one contact role per AI.md PART 12.
type ContactRoleConfig struct {
	Email    string              `yaml:"email"`
	Webhooks WebhookNotifyConfig `yaml:"webhooks"`
}

// ContactConfig holds the four canonical contact roles per AI.md PART 12.
// admin is required; security defaults to security@{fqdn}; abuse and general default to "".
// Effective recipient is computed per-dispatch — resolves through the fallback chain at send time.
type ContactConfig struct {
	// Admin is the server-internal recipient — never publicly exposed
	Admin ContactRoleConfig `yaml:"admin"`
	// Security is published in security.txt (Contact: mailto:) per RFC 2142
	Security ContactRoleConfig `yaml:"security"`
	// Abuse receives DMCA/ToS reports — published when set, RFC 2142 recommends abuse@{fqdn}
	Abuse ContactRoleConfig `yaml:"abuse"`
	// General receives /server/contact form submissions — published when set
	General ContactRoleConfig `yaml:"general"`
	// DPO is the optional public Data Protection Officer contact.
	DPO struct {
		Name  string `yaml:"name"`
		Email string `yaml:"email"`
	} `yaml:"dpo"`
}

// SEOConfig represents SEO configuration
type SEOConfig struct {
	Enabled            bool                  `yaml:"-"`
	DefaultTitle       string                `yaml:"-"`
	TitleSeparator     string                `yaml:"title_separator"`
	DefaultDescription string                `yaml:"-"`
	Keywords           []string              `yaml:"keywords"`
	Author             string                `yaml:"author"`
	OGImage            string                `yaml:"og_image"`
	TwitterHandle      string                `yaml:"twitter_handle"`
	MetaTags           map[string]string     `yaml:"meta_tags"`
	Verification       SEOVerificationConfig `yaml:"verification"`
	OpenGraph          OpenGraphConfig       `yaml:"opengraph"`
	Twitter            TwitterConfig         `yaml:"twitter"`
	Canonical          string                `yaml:"canonical"`
	NoIndex            bool                  `yaml:"noindex"`
	// Generate sitemap.xml
	Sitemap bool       `yaml:"-"`
	Feed    FeedConfig `yaml:"feed"`
}

// SEOVerificationConfig stores validated search-engine site-verification codes.
type SEOVerificationConfig struct {
	Google    string                     `yaml:"google"`
	Bing      string                     `yaml:"bing"`
	Yandex    string                     `yaml:"yandex"`
	Baidu     string                     `yaml:"baidu"`
	Pinterest string                     `yaml:"pinterest"`
	Facebook  string                     `yaml:"facebook"`
	Custom    []SEOCustomVerificationTag `yaml:"custom"`
}

// SEOCustomVerificationTag stores one validated custom verification meta tag.
type SEOCustomVerificationTag struct {
	Name     string `yaml:"name"`
	Property string `yaml:"property"`
	Content  string `yaml:"content"`
}

type FeedConfig struct {
	MaxItems int    `yaml:"max_items"`
	Title    string `yaml:"title"`
}

// OpenGraphConfig represents OpenGraph meta tags
type OpenGraphConfig struct {
	Enabled     bool   `yaml:"enabled"`
	Type        string `yaml:"type"`
	SiteName    string `yaml:"site_name"`
	Image       string `yaml:"-"`
	Description string `yaml:"-"`
}

// TwitterConfig represents Twitter card meta tags
type TwitterConfig struct {
	Enabled bool `yaml:"enabled"`
	// summary, summary_large_image
	Card string `yaml:"card"`
	// @username
	Site    string `yaml:"-"`
	Creator string `yaml:"creator"`
}

// CompressionConfig represents HTTP response compression settings
type CompressionConfig struct {
	Enabled bool `yaml:"enabled"`
	// 1-9, higher = more compression, more CPU
	Level int `yaml:"level"`
	// Minimum response size to compress (bytes)
	MinSize int `yaml:"min_size"`
	// MIME types to compress
	MimeTypes []string `yaml:"types"`
	// Enable gzip compression
	Gzip bool `yaml:"gzip"`
	// Enable Brotli compression
	Brotli bool `yaml:"brotli"`
	// Disable compression for proxied requests
	DisableProxy bool `yaml:"disable_proxy"`
}

// LimitsConfig represents request limits configuration per AI.md PART 18
// Protects against DoS attacks (Slowloris, large uploads)
type LimitsConfig struct {
	// Maximum request body size (e.g., "10MB")
	MaxBodySize string `yaml:"max_body_size"`
	// Optional executing-handler cap; nil uses the CPU-scaled default.
	MaxActiveRequests any `yaml:"max_active_requests,omitempty"`
	// HTTP read timeout (e.g., "30s")
	ReadTimeout string `yaml:"read_timeout"`
	// HTTP write timeout (e.g., "30s")
	WriteTimeout string `yaml:"write_timeout"`
	// HTTP idle connection timeout (e.g., "120s")
	IdleTimeout string `yaml:"idle_timeout"`
}

// GetMaxActiveRequests returns the configured cap or the CPU-scaled default.
func (l *LimitsConfig) GetMaxActiveRequests() int {
	if l != nil {
		if value, ok := activeRequestLimitValue(l.MaxActiveRequests); ok && value >= 1 && value <= 65536 {
			return value
		}
	}
	return defaultActiveRequestLimit(runtime.NumCPU())
}

func defaultActiveRequestLimit(logicalCPUs int) int {
	if logicalCPUs < 1 {
		logicalCPUs = 1
	}
	return max(32, min(4096, logicalCPUs*64))
}

func activeRequestLimitValue(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		if number < -65536 || number > 65536 {
			return 0, false
		}
		return int(number), true
	case uint64:
		if number > 65536 {
			return 0, false
		}
		return int(number), true
	default:
		return 0, false
	}
}

// GetMaxBodySizeBytes parses MaxBodySize and returns bytes
func (l *LimitsConfig) GetMaxBodySizeBytes() int64 {
	if l.MaxBodySize == "" {
		// Default 10MB
		return 10 * 1024 * 1024
	}
	bytes, err := parseSizeBytes(l.MaxBodySize)
	if err != nil || bytes <= 0 {
		return 10 * 1024 * 1024
	}
	return bytes
}

func parseSizeBytes(value string) (int64, error) {
	size := strings.TrimSpace(value)
	multiplier := int64(1)
	if len(size) >= 2 {
		suffix := strings.ToUpper(size[len(size)-2:])
		switch suffix {
		case "KB":
			multiplier, size = 1024, size[:len(size)-2]
		case "MB":
			multiplier, size = 1024*1024, size[:len(size)-2]
		case "GB":
			multiplier, size = 1024*1024*1024, size[:len(size)-2]
		}
	}
	n, err := strconv.ParseInt(strings.TrimSpace(size), 10, 64)
	if err != nil {
		return 0, err
	}
	if n > int64(^uint64(0)>>1)/multiplier {
		return 0, fmt.Errorf("size overflows int64")
	}
	return n * multiplier, nil
}

// GetReadTimeout parses ReadTimeout and returns a duration, falling back to
// the spec default (30s per AI.md "Request Limits") on an empty or invalid value.
func (l *LimitsConfig) GetReadTimeout() time.Duration {
	if d, err := time.ParseDuration(l.ReadTimeout); err == nil {
		return d
	}
	return 30 * time.Second
}

// GetWriteTimeout parses WriteTimeout and returns a duration, falling back to
// the spec default (30s per AI.md "Request Limits") on an empty or invalid value.
// Must stay >= the search aggregator timeout or in-flight searches get their
// TCP connection reset by net/http instead of returning a proper response.
func (l *LimitsConfig) GetWriteTimeout() time.Duration {
	if d, err := time.ParseDuration(l.WriteTimeout); err == nil {
		return d
	}
	return 30 * time.Second
}

// GetIdleTimeout parses IdleTimeout and returns a duration, falling back to
// the spec default (120s per AI.md "Request Limits") on an empty or invalid value.
func (l *LimitsConfig) GetIdleTimeout() time.Duration {
	if d, err := time.ParseDuration(l.IdleTimeout); err == nil {
		return d
	}
	return 120 * time.Second
}

// I18nConfig represents internationalization configuration
type I18nConfig struct {
	Enabled bool `yaml:"enabled"`
	// BCP 47 language tag (e.g., en, en-US, de)
	DefaultLanguage string `yaml:"default_language"`
	// List of supported languages
	SupportedLanguages []string `yaml:"available_languages"`
	// Detect from Accept-Language header
	AutoDetect bool `yaml:"auto_detect"`
	// Show language selector in UI
	ShowSelector bool `yaml:"show_selector"`
	// Right-to-left languages (ar, he, etc.)
	RTLLanguages []string `yaml:"rtl_languages"`
	// Directory for translation files
	TranslationsDir string `yaml:"translations_dir"`
	// Fallback if requested language not available
	FallbackLanguage string `yaml:"fallback_language"`
}

// UnmarshalYAML accepts the former "supported" key while writing the
// canonical "available_languages" key required by the current spec.
func (c *I18nConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain I18nConfig
	var value struct {
		*plain          `yaml:",inline"`
		LegacySupported []string `yaml:"supported"`
	}
	value.plain = (*plain)(c)
	if err := node.Decode(&value); err != nil {
		return err
	}
	if len(c.SupportedLanguages) == 0 {
		c.SupportedLanguages = value.LegacySupported
	}
	return nil
}

// SearchConfig represents search configuration
type SearchConfig struct {
	SafeSearch        int              `yaml:"safe_search"`
	Autocomplete      string           `yaml:"autocomplete"`
	DefaultLang       string           `yaml:"default_lang"`
	DefaultCategories []string         `yaml:"default_categories"`
	ResultsPerPage    int              `yaml:"results_per_page"`
	Timeout           int              `yaml:"timeout"`
	MaxConcurrent     int              `yaml:"max_concurrent"`
	Bangs             BangsConfig      `yaml:"bangs"`
	OpenSearch        OpenSearchConfig `yaml:"opensearch"`
	Widgets           WidgetsConfig    `yaml:"widgets"`
	Alerts            AlertsConfig     `yaml:"alerts"`
	Safe              SafeSearchConfig `yaml:"safe"`
}

// SafeSearchConfig holds optional URL reputation provider credentials.
type SafeSearchConfig struct {
	GoogleSafeBrowsingAPIKey string `yaml:"google_safe_browsing_api_key,omitempty"`
	PhishTankAPIKey          string `yaml:"phishtank_api_key,omitempty"`
}

type AlertsConfig struct {
	CreateRateLimitPerHour   int    `yaml:"create_rate_limit_per_hour"`
	WebhookMaxRetries        int    `yaml:"webhook_max_retries"`
	WebhookRetryDelayMinutes int    `yaml:"webhook_retry_delay_minutes"`
	RetentionDays            int    `yaml:"retention_days"`
	DefaultFrequency         string `yaml:"default_frequency"`
	DefaultDeliverRSS        bool   `yaml:"default_deliver_rss"`
	DefaultDeliverWebhook    bool   `yaml:"default_deliver_webhook"`
}

// WidgetsConfig represents widget system configuration
type WidgetsConfig struct {
	Enabled        bool     `yaml:"enabled"`
	DefaultWidgets []string `yaml:"default_widgets"`
	// seconds
	CacheTTL int `yaml:"cache_ttl"`

	Weather  WeatherWidgetConfig  `yaml:"weather"`
	News     NewsWidgetConfig     `yaml:"news"`
	Stocks   StocksWidgetConfig   `yaml:"stocks"`
	Crypto   CryptoWidgetConfig   `yaml:"crypto"`
	Sports   SportsWidgetConfig   `yaml:"sports"`
	RSS      RSSWidgetConfig      `yaml:"rss"`
	Tracking TrackingWidgetConfig `yaml:"tracking"`
}

// WeatherWidgetConfig holds weather widget configuration
type WeatherWidgetConfig struct {
	Enabled     bool   `yaml:"enabled"`
	DefaultCity string `yaml:"default_city"`
	// Global unit system default ("metric" or "imperial"). Also used as the
	// fallback direction for the generic unit-converter instant answer when
	// a query doesn't specify a target unit.
	Units string `yaml:"units"`
}

// NewsWidgetConfig holds news widget configuration
type NewsWidgetConfig struct {
	Enabled bool `yaml:"enabled"`
	// RSS feed URLs
	Sources  []string `yaml:"sources"`
	MaxItems int      `yaml:"max_items"`
}

// StocksWidgetConfig holds stocks widget configuration
type StocksWidgetConfig struct {
	Enabled        bool     `yaml:"enabled"`
	DefaultSymbols []string `yaml:"default_symbols"`
}

// CryptoWidgetConfig holds crypto widget configuration
type CryptoWidgetConfig struct {
	Enabled      bool     `yaml:"enabled"`
	DefaultCoins []string `yaml:"default_coins"`
	// "usd", "eur", etc.
	Currency string `yaml:"currency"`
}

// SportsWidgetConfig holds sports widget configuration
type SportsWidgetConfig struct {
	Enabled        bool     `yaml:"enabled"`
	DefaultLeagues []string `yaml:"default_leagues"`
}

// RSSWidgetConfig holds RSS widget configuration
type RSSWidgetConfig struct {
	Enabled  bool `yaml:"enabled"`
	MaxFeeds int  `yaml:"max_feeds"`
	MaxItems int  `yaml:"max_items"`
}

// TrackingWidgetConfig configures optional live package tracking.
type TrackingWidgetConfig struct {
	APIKey string `yaml:"api_key"`
}

// BangsConfig represents bang configuration
type BangsConfig struct {
	Enabled       bool         `yaml:"enabled"`
	ProxyRequests bool         `yaml:"proxy_requests"`
	Custom        []BangConfig `yaml:"custom"`
}

// OpenSearchConfig represents OpenSearch configuration
type OpenSearchConfig struct {
	Enabled     bool   `yaml:"enabled"`
	ShortName   string `yaml:"short_name"`
	Description string `yaml:"description"`
	Contact     string `yaml:"contact"`
	Tags        string `yaml:"tags"`
	LongName    string `yaml:"long_name"`
	Image       string `yaml:"image"`
}

// BangConfig represents a custom bang configuration
type BangConfig struct {
	Shortcut    string   `yaml:"shortcut"`
	Name        string   `yaml:"name"`
	URL         string   `yaml:"url"`
	Category    string   `yaml:"category"`
	Description string   `yaml:"description,omitempty"`
	Aliases     []string `yaml:"aliases,omitempty"`
}

// EngineConfig represents search engine configuration
type EngineConfig struct {
	Priority   int      `yaml:"priority"`
	Categories []string `yaml:"categories"`
	Timeout    int      `yaml:"timeout"`
	Weight     float64  `yaml:"weight"`
	APIKey     string   `yaml:"api_key,omitempty"`
	ProxyChain string   `yaml:"proxy_chain,omitempty"`

	// ClientID/ClientSecret are used by engines requiring OAuth2 client-credentials
	// authentication (e.g. reddit's oauth.reddit.com API).
	ClientID     string `yaml:"client_id,omitempty"`
	ClientSecret string `yaml:"client_secret,omitempty"`
	// ContactEmail identifies the operator to engines using a contact email
	// (for example, PubMed's E-utilities email parameter).
	ContactEmail string `yaml:"contact_email,omitempty"`
	// ContactUsername is the operator's Reddit username required to configure the engine.
	ContactUsername string `yaml:"contact_username,omitempty"`
}

// DefaultServerConfig returns a default configuration
func defaultSchedulerTaskTimeout(schedule string) string {
	return scheduler.DefaultTaskTimeoutForSchedule(schedule, nil).String()
}

func schedulerTaskTimeoutForTimezone(schedule, timezone string) string {
	location, err := time.LoadLocation(strings.TrimSpace(timezone))
	if err != nil {
		location = nil
	}
	return scheduler.DefaultTaskTimeoutForSchedule(schedule, location).String()
}

func applySchedulerTaskTimeoutDefaults(cfg *ServerConfig, configured *yaml.Node) {
	tasks := []struct {
		id   string
		task *TaskConfig
	}{
		{"ssl_renewal", &cfg.Scheduler.SSLRenewal},
		{"cookie_key_rotation", &cfg.Scheduler.CookieKeyRotation},
		{"backup_daily", &cfg.Scheduler.BackupDaily},
		{"backup_hourly", &cfg.Scheduler.BackupHourly},
		{"disk_check", &cfg.Scheduler.DiskCheck},
		{"database_check", &cfg.Scheduler.DatabaseCheck},
		{"geoip_update", &cfg.Scheduler.GeoIPUpdate},
		{"blocklist_update", &cfg.Scheduler.BlocklistUpdate},
		{"cve_update", &cfg.Scheduler.CVEUpdate},
		{"update_check", &cfg.Scheduler.UpdateCheck},
		{"token_cleanup", &cfg.Scheduler.TokenCleanup},
		{"log_rotation", &cfg.Scheduler.LogRotation},
		{"healthcheck_self", &cfg.Scheduler.HealthcheckSelf},
		{"tor_health", &cfg.Scheduler.TorHealth},
		{"i2p_health", &cfg.Scheduler.I2PHealth},
		{"alerts_immediate", &cfg.Scheduler.AlertsImmediate},
		{"alerts_daily", &cfg.Scheduler.AlertsDaily},
		{"alerts_weekly", &cfg.Scheduler.AlertsWeekly},
		{"security_cleanup", &cfg.Scheduler.SecurityCleanup},
		{"public_ip_refresh", &cfg.Scheduler.PublicIPRefresh},
		{"keyserver_retry", &cfg.Scheduler.KeyserverRetry},
		{"ip_block_cleanup", &cfg.Scheduler.IPBlockCleanup},
		{"health_probe", &cfg.Scheduler.HealthProbe},
	}
	for _, entry := range tasks {
		if configPathPresent(configured, "scheduler."+entry.id+".timeout") {
			continue
		}
		entry.task.Timeout = schedulerTaskTimeoutForTimezone(entry.task.Schedule, cfg.Scheduler.Timezone)
	}
}

func randomSchedulerMinute() (int, error) {
	minute, err := rand.Int(rand.Reader, big.NewInt(180))
	if err != nil {
		return 0, fmt.Errorf("generate scheduler start minute: %w", err)
	}
	return int(minute.Int64()) + 3*60, nil
}

func (c *ServerConfig) initializeRandomizedSchedulerDefaults() error {
	entries := []struct {
		name    string
		config  *TaskConfig
		legacy  string
		weekday string
	}{
		{"geoip_update", &c.Scheduler.GeoIPUpdate, "0 3 * * 0", "0"},
		{"blocklist_update", &c.Scheduler.BlocklistUpdate, "0 4 * * *", ""},
		{"cve_update", &c.Scheduler.CVEUpdate, "0 5 * * *", ""},
		{"update_check", &c.Scheduler.UpdateCheck, "0 6 * * *", ""},
	}
	for _, entry := range entries {
		if entry.config.Schedule != "" && entry.config.Schedule != entry.legacy {
			continue
		}
		minute, err := randomSchedulerMinute()
		if err != nil {
			return err
		}
		schedule := fmt.Sprintf("%d %d * * *", minute%60, minute/60)
		if entry.weekday != "" {
			schedule = fmt.Sprintf("%d %d * * %s", minute%60, minute/60, entry.weekday)
		}
		entry.config.Schedule = schedule
		c.needsSave = true
	}
	return nil
}

func DefaultServerConfig() *ServerConfig {
	cfg := &ServerConfig{
		Branding: BrandingConfig{
			Title:         "Scourli",
			Tagline:       "Privacy-respecting metasearch",
			Description:   "A privacy-respecting metasearch engine",
			SourceCodeURL: "https://github.com/apimgr/scourli",
			Theme:         "dark",
			PrimaryColor:  "#bd93f9",
		},
		SEO: SEOConfig{
			Enabled:            true,
			DefaultTitle:       "Scourli",
			TitleSeparator:     " - ",
			DefaultDescription: "A privacy-respecting metasearch engine",
			Keywords:           []string{"search", "privacy", "metasearch"},
			MetaTags:           map[string]string{},
			OpenGraph: OpenGraphConfig{
				Enabled: true,
				Type:    "website",
			},
			Twitter: TwitterConfig{Enabled: true, Card: "summary_large_image"},
			Feed:    FeedConfig{MaxItems: 50},
		},
		Web: WebConfig{
			CustomDomains: CustomDomainsConfig{Enabled: true, Max: 50},
			Headers: WebHeadersConfig{
				ServerTimingInDebugOnly:          true,
				ClearSiteDataOnTokenRevocation:   true,
				ClearSiteDataOnConsentWithdrawal: true,
				ClearSiteDataExecutionContexts:   false,
			},
			UI: WebUIConfig{Theme: "dark"},
			CSP: struct {
				FrameSrcExtra string `yaml:"frame_src_extra"`
			}{FrameSrcExtra: ""},
			Robots:  WebRobotsConfig{Allow: []string{"/", "/api"}, Deny: []string{}},
			LLMS:    LLMSConfig{IncludeEndpoints: true, CustomSections: []LLMSCustomSection{}},
			Reports: WebReportsConfig{RateLimitPerMinute: 60, RateLimitPerIPBurst: 10},
			Security: WebSecurityConfig{
				ReportURL:     "https://github.com/apimgr/scourli/security/advisories/new",
				Expires:       time.Now().AddDate(1, 0, 0).Format("2006-01-02T15:04:05Z"),
				Keyservers:    []string{"https://keys.openpgp.org"},
				PublishPGPKey: true,
			},
			Announcements: AnnouncementsConfig{Enabled: true, Messages: []Announcement{}},
			CORS:          "*",
		},
		Data: DataConfig{
			Dir:         GetDataDir(),
			SecurityDir: filepath.Join(GetDataDir(), "security"),
			CVE:         CVEDataConfig{Source: "https://nvd.nist.gov/feeds/json/cve/2.0"},
			Trivy:       TrivyDataConfig{Enabled: false, Source: "ghcr.io/aquasecurity/trivy-db:2"},
		},
		Database: DatabaseDriverConfig{
			Driver:   "sqlite",
			Host:     "localhost",
			Name:     "scourli",
			Username: "scourli",
			Pool:     DatabasePoolConfig{MaxOpen: 25, MaxIdle: 5, MaxLifetime: "5m", MaxIdleTime: "1m"},
			Cache:    DatabaseMirrorConfig{SyncInterval: "30s", MaxAge: "1h"},
		},
		Server: ServerSettings{
			Title:       "Scourli",
			Description: "Privacy-Respecting Metasearch Engine",
			Port:        0,
			Address:     "[::]",
			Mode:        "production",
			// Empty = auto-detect from request headers
			BaseURL: "",
			// Empty = auto-detected from hostname at runtime
			FQDN: "",
			URLDetection: URLDetectionConfig{
				Learning: true, MinSamples: 3, SampleWindow: "5m", LogChanges: true, LiveReload: true,
			},
			TrustedProxies: TrustedProxiesConfig{ClientIPHeader: "auto"},
			ProxyChains:    map[string]SOCKS5ProxyChainConfig{},
			CORS:           CORSConfig{AllowedOrigins: []string{"*"}, AllowCredentials: true, MaxAge: 86400},
			// API version prefix used in /api/{api_version}/ routes
			APIVersion: "v1",
			// "true" = create PID file at default platform path
			PIDFile:   "true",
			Daemonize: false,
			// System service user and group (auto-created by binary on first root run)
			User:  "scourli",
			Group: "scourli",
			SSL: SSLConfig{
				Enabled:    false,
				AutoTLS:    false,
				MinVersion: "TLS1.2",
			},
			// Per AI.md PART 6 "Debug Configuration": these apply only while
			// the debug flag is on, never because the mode is development.
			Debug: DebugConfig{
				Pprof:                true,
				LogQueries:           true,
				LogCache:             true,
				LogBodies:            false,
				MaxBodyLogSize:       "10KB",
				BlockProfileRate:     1,
				MutexProfileFraction: 1,
				RuntimeEndpoints:     true,
			},
			// Operator/server bearer token. Treat like a root password.
			// SHA-256 compared against Authorization: Bearer header.
			Token:  generateBearerToken("adm"),
			Tokens: OwnerTokensConfig{MaxLinked: 25, CookieMaxAge: "1y", IdlePurgeDays: 0},
			RateLimit: RateLimitConfig{
				Read:         RateLimitEndpointConfig{Requests: 120, Window: 60},
				Write:        RateLimitEndpointConfig{Requests: 10, Window: 60},
				Health:       RateLimitEndpointConfig{Requests: 120, Window: 60},
				Strict:       RateLimitEndpointConfig{Requests: 10, Window: 900},
				AuthFailures: RateLimitEndpointConfig{Requests: 5, Window: 900, PrefixRequests: 20, GlobalRequests: 1000},
				GlobalBurst:  240,
			},
			Logs: LogsConfig{
				Dir:   GetLogDir(),
				Level: "info",
				Defaults: struct {
					Custom string `yaml:"custom"`
					Rotate string `yaml:"rotate"`
					Keep   string `yaml:"keep"`
				}{
					Custom: "",
					Rotate: "weekly,50MB",
					Keep:   "none",
				},
				Access:   AccessLogConfig{LogFileConfig: LogFileConfig{Filename: "access.log", Format: "apache"}, Rotate: "monthly"},
				Server:   LogFileConfig{Filename: "server.log", Format: "text"},
				Error:    LogFileConfig{Filename: "error.log", Format: "text"},
				Audit:    AuditLogConfig{LogFileConfig: LogFileConfig{Filename: "audit.log", Format: "json"}, Rotate: "daily", Enabled: true, IncludeUserAgent: true},
				Security: LogFileConfig{Filename: "security.log", Format: "fail2ban"},
				Debug:    DebugLogConfig{LogFileConfig: LogFileConfig{Filename: "debug.log", Format: "text"}},
				Remote: RemoteLogsConfig{
					Loki: RemoteLokiConfig{
						PushURL:       "",
						Auth:          RemoteLokiAuthConfig{Type: "none"},
						Labels:        RemoteLokiLabels{Service: "scourli"},
						BatchSize:     1000,
						FlushInterval: "1s",
						QueueCapacity: 10000,
					},
					Syslog: RemoteSyslogConfig{
						Transport: "udp",
						AppName:   "scourli",
						Facility:  "user",
						TLS:       RemoteSyslogTLSConfig{VerifyPeer: true},
					},
				},
			},
			Tor: TorConfig{
				// Per AI.md PART 32: Enabled is auto-detected at runtime
				// Binary path auto-detected if empty
				MaxCircuits:               32,
				StartupTimeout:            60,
				CircuitTimeout:            60,
				BootstrapTimeout:          180,
				SafeLogging:               true,
				MaxStreamsPerCircuit:      100,
				CloseCircuitOnStreamLimit: true,
				BandwidthRate:             "1 MB",
				BandwidthBurst:            "2 MB",
				MaxMonthlyBandwidth:       "100 GB",
				NumIntroPoints:            3,
				VirtualPort:               80,
			},
			// Per AI.md PART 31.2: I2P defaults off outside application containers.
			I2P: I2PConfig{
				Enabled:          false,
				Binary:           "",
				SAMAddress:       "127.0.0.1:7656",
				VirtualPort:      80,
				InboundLength:    3,
				OutboundLength:   3,
				InboundQuantity:  5,
				OutboundQuantity: 5,
				SignatureType:    7,
				BootstrapTimeout: 300,
			},
			Notifications: NotificationsConfig{
				DatabaseError: DatabaseErrorConfig{
					Enabled:  true,
					Failures: 3,
					Repeat:   "24h",
				},
				DiskLow: DiskLowConfig{
					Enabled:          true,
					ThresholdPercent: 85,
					Repeat:           "24h",
				},
				WebUI: WebUINotifyConfig{
					Position:        "top-right",
					Duration:        3,
					WarningDuration: 5,
				},
				Email: EmailConfig{
					// Per AI.md PART 17: Enabled is auto-set based on SMTP availability
					SMTP: SMTPConfig{
						Port: 587,
						TLS:  "auto",
					},
					// From defaults applied at runtime based on config
					Events: EmailEventsConfig{
						Startup:          false,
						Shutdown:         false,
						BackupComplete:   false,
						BackupFailed:     true,
						SSLExpiring:      true,
						SSLRenewed:       false,
						SSLRenewalFailed: true,
						SecurityAlert:    true,
						SchedulerError:   true,
						DatabaseError:    true,
						UpdateAvailable:  false,
						UpdateInstalled:  true,
						UpdateFailed:     true,
						UpdateStaged:     true,
					},
				},
			},
			Security: SecurityConfig{
				InstallationSecret:   generateBase64Secret(),
				EncryptionKey:        generateBase64Secret(),
				EncryptionKeyVersion: 1,
				Reports:              SecurityReportsConfig{RetentionDays: 365},
				CSRF: CSRFConfig{
					Enabled:    true,
					CookieName: "csrf_token",
					HeaderName: "X-CSRF-Token",
					// Per AI.md PART 16 CSRF Implementation Rules: forms carry the
					// token in a hidden `csrf_token` field - must match the field
					// name templates actually render, or ValidateToken never finds it.
					FieldName: "csrf_token",
					Secure:    "auto",
				},
				Headers: SecurityHeadersConfig{
					XFrameOptions:       "SAMEORIGIN",
					XContentTypeOptions: "nosniff",
					XXSSProtection:      "1; mode=block",
					ReferrerPolicy:      "strict-origin-when-cross-origin",
					// Per AI.md PART 11: full per-directive default policy.
					// script-src has no 'unsafe-inline' — all JS lives in static/js/app.js.
					// img-src/media-src/font-src are scoped to self+data/blob/https, never "*".
					ContentSecurityPolicy: "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self' data: https:; connect-src 'self'; media-src 'self' blob:; worker-src 'self' blob:; manifest-src 'self'; frame-src 'self'; frame-ancestors 'self'; base-uri 'self'; form-action 'self'; object-src 'none'; upgrade-insecure-requests; report-to default; report-uri " + version.APIPrefix + "/server/reports/csp",
					COOP:                  "unsafe-none",
					COEP:                  "unsafe-none",
					CORP:                  "cross-origin",
					OriginAgentCluster:    true,
					CrossDomainPolicies:   "none",
					SecFetchValidation:    true,
				},
				HSTS: struct {
					Enabled           bool `yaml:"enabled"`
					MaxAgeSeconds     int  `yaml:"max_age_seconds"`
					IncludeSubDomains bool `yaml:"include_subdomains"`
					Preload           bool `yaml:"preload"`
				}{
					Enabled:           true,
					MaxAgeSeconds:     63072000,
					IncludeSubDomains: true,
					Preload:           true,
				},
				NEL: struct {
					Enabled           bool    `yaml:"enabled"`
					MaxAgeSeconds     int     `yaml:"max_age_seconds"`
					IncludeSubDomains bool    `yaml:"include_subdomains"`
					SampleRate        float64 `yaml:"sample_rate"`
				}{
					Enabled:           true,
					MaxAgeSeconds:     2592000,
					IncludeSubDomains: true,
					SampleRate:        1.0,
				},
			},
			Pages: PagesConfig{
				About: struct {
					Enabled bool `yaml:"enabled"`
				}{
					Enabled: true,
				},
				Privacy: struct {
					Enabled bool `yaml:"enabled"`
				}{
					Enabled: true,
				},
				Contact: ContactPageConfig{
					Enabled:        true,
					Captcha:        "simple",
					SuccessMessage: "Thank you for your message. We'll respond soon.",
					Antispam: ContactAntispamConfig{
						Honeypot:             true,
						RejectMarkup:         true,
						MinFillSeconds:       3,
						MaxAgeSeconds:        43200,
						ReviewMinSeconds:     2,
						ReviewMaxSeconds:     900,
						Strikes:              3,
						BanHours:             24,
						PerIP:                5,
						PerEmail:             3,
						Global:               60,
						Window:               "1h",
						MaxLinks:             2,
						BlockedLinkDomains:   []string{},
						BlockedWords:         []string{},
						BlockedEmailDomains:  []string{},
						DuplicateWindowHours: 24,
					},
				},
				Help: struct {
					Enabled bool   `yaml:"enabled"`
					Content any    `yaml:"content"`
					MCP     string `yaml:"mcp"`
				}{
					Enabled: true,
					Content: "",
					MCP:     "## Search tools\n\nThe live tool list above is generated from the API operations available to this request. Every MCP request requires a valid bearer token; create a linked token for the assistant with the scopes it needs. Never send the operator token.\n\nUse `getSearch` or `postApiV1Search` to search across available engines and filter by category. Use `getAutocomplete` for query suggestions, and `getInstant` for a single instant answer. `getCategories` and `getEngines` describe the available search categories and sources. Tool schemas list each operation's accepted arguments.\n\nExample prompt: Search for recent privacy-preserving search engine projects, then summarize the distinct results and identify their source engines.",
				},
			},
			// Privacy defaults per AI.md PART 12: data is not sold, cookie
			// categories advertised on the privacy page. Export/deletion rights
			// default off (no user accounts by default) and the consent
			// messages / retention period fall back to translated strings.
			// Per AI.md PART 12 "Privacy Settings": data is never sold by default,
			// always stored on this server, and non-essential consent is opt-in.
			Privacy: PrivacyConfig{
				Data: PrivacyDataPolicy{
					Sold:           false,
					StoredOnServer: true,
					Sharing: []PrivacySharingCondition{
						{
							Condition: "analytics",
							When:      "Tracking configured (tracking.type set) AND user consents",
							Data:      "Page views, browser type, country; the provider also receives the visitor's IP address, because the visitor's browser contacts it",
						},
						{
							Condition: "email",
							When:      "SMTP configured for sending emails",
							Data:      "Email address, message content",
						},
						{
							Condition: "user_initiated",
							When:      "User explicitly shares content (social buttons, exports)",
							Data:      "Whatever user chooses to share",
						},
					},
				},
				Retention: PrivacyRetention{
					Period:            "",
					ExportAvailable:   true,
					DeletionAvailable: true,
				},
				Consent: PrivacyConsent{
					ShowUntilAcknowledged: true,
					Message:               "In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold.",
					MessageIfSold:         "In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy.",
					PolicyText:            "Privacy Policy",
					PolicyURL:             "/server/privacy",
					PolicyVersion:         "1",
					ButtonsDecline:        "Decline",
					ButtonsAccept:         "I Agree",
					ShowPreferences:       true,
					PreferencesText:       "Manage Preferences",
				},
				Cookies: CookieCategories{
					PreferencesEnabled: true,
					AnalyticsEnabled:   true,
				},
				ThirdParty: PrivacyThirdParty{
					Services: []PrivacyThirdPartyService{},
				},
				Content: PrivacyContent{
					DataCollection: `**We collect only what is necessary to provide our service:**

**Usage Information (with consent):**
- Pages visited and features used
- Browser type and device information
- Approximate location (country/region from IP, not precise)

**Technical Information:**
- IP address (for security and abuse prevention)
- API token identifiers (hashed, never stored in plain text)

**We do NOT collect:**
- Payment information (unless explicitly required by the service)
- Data from other websites or apps

Precise location coordinates are sent only when you explicitly request current-location weather. They are not stored or reused.
`,
					DataUsage: `**Your data is used solely to:**

- **Provide the service:** Authentication, core functionality
- **Improve the experience:** Performance optimization, bug fixes, feature improvements
- **Ensure security:** Prevent abuse, detect fraud, protect your account
- **Communicate:** Service updates, security alerts, and (with consent) product news

**Your data is NEVER:**
- Sold to third parties
- Used for targeted advertising
- Shared without your explicit consent (except as required by law)
`,
					DataUsageIfSold: `**Your data may be used to:**

- **Provide the service:** Authentication, core functionality
- **Improve the experience:** Performance optimization, bug fixes, feature improvements
- **Ensure security:** Prevent abuse, detect fraud, protect your account
- **Communicate:** Service updates, security alerts, and (with consent) product news
- **Third-party sharing:** Your data may be shared with or sold to third parties for analytics, advertising, or other purposes as described below

**Your rights:**
- You can opt out of data sales via your account privacy settings
- You can request deletion of your data at any time
- See "Your Rights" section below for details
`,
					DataSecurity: `**How we protect your data:**

- All data is stored on our servers (not third-party cloud services unless specified)
- API tokens are stored as SHA-256 hashes (never in plain text)
- Regular security audits and updates
- Access controls and audit logging for operator actions
`,
				},
			},
			Cache: CacheConfig{
				Dir:      GetCacheDir(),
				Type:     "memory",
				Host:     "localhost",
				Port:     6379,
				DB:       0,
				PoolSize: 10,
				MinIdle:  2,
				Timeout:  "5s",
				Prefix:   "scourli:",
				TTL:      3600,
				// TLS verification is opt-in for cache connections; the value
				// is only used when TLS is enabled.
				TLSSkipVerify: true,
			},
			// Per AI.md PART 19: GeoIP is always active; dir resolved at runtime;
			// all three databases on; no country blocking and no bundled presets.
			GeoIP: GeoIPConfig{
				Dir:                 "",
				DenyCountries:       []string{},
				AllowedCountries:    []string{},
				Presets:             map[string][]string{},
				ContentRestrictions: map[string][]string{},
				UnknownBehavior:     "allow",
				TorBehavior:         "allow",
			},
			// Per AI.md PART 20: metrics are always built in; the root /metrics
			// alias defaults to true because Prometheus scrapers expect it, and
			// each metrics service always has a generated bearer token.
			Metrics: MetricsConfig{
				Enabled:        true,
				Endpoint:       "/server/metrics",
				IncludeSystem:  true,
				IncludeRuntime: true,
				Root:           MetricsRootConfig{Enabled: true},
				Auth: MetricsAuthConfig{
					AllowUnauthenticated: false,
					Tokens: MetricsTokensConfig{
						Prometheus: generateBearerToken("mtr"),
						Grafana:    generateBearerToken("mtr"),
						Loki:       generateBearerToken("mtr"),
					},
				},
			},
			ImageProxy: ImageProxyConfig{
				Enabled: true,
				MaxSize: 10 << 20,
				Timeout: 30,
			},
			Contact: ContactConfig{},
			Compression: CompressionConfig{
				Enabled: true,
				// AI.md PART 12 "Response Compression": default level 5
				Level: 5,
				// Only compress responses > 1KB
				MinSize: 1024,
				MimeTypes: []string{
					"text/html",
					"text/css",
					"text/javascript",
					"application/json",
					"application/xml",
				},
				Gzip: true,
				// Brotli requires additional CPU
				Brotli:       false,
				DisableProxy: false,
			},
			// Request limits per AI.md PART 12
			Limits: LimitsConfig{
				MaxBodySize:  "10MB",
				ReadTimeout:  "30s",
				WriteTimeout: "30s",
				IdleTimeout:  "120s",
			},
			I18n: I18nConfig{
				Enabled:            true,
				DefaultLanguage:    "en",
				SupportedLanguages: i18n.DefaultSupportedLanguages(),
				AutoDetect:         true,
				ShowSelector:       true,
				RTLLanguages:       i18n.RTLLanguages(),
				TranslationsDir:    "/data/translations",
				FallbackLanguage:   "en",
			},
			// Per AI.md PART 13: /healthz root alias is opt-in; disabled by default
			Healthz: HealthzConfig{
				Root: struct {
					Enabled bool `yaml:"enabled"`
				}{Enabled: false},
			},
			Maintenance: MaintenanceSelfHealConfig{
				SelfHealing: MaintenanceSelfHealingConfig{
					Enabled:       true,
					RetryInterval: "30s",
					// 0 = unlimited retries
					MaxAttempts: 0,
				},
				Cleanup: MaintenanceCleanupConfig{
					DiskThreshold:    90,
					LogRetentionDays: 7,
					BackupKeepCount:  5,
				},
				Notify: MaintenanceNotifyConfig{
					OnEnter: true,
					OnExit:  true,
				},
			},
			Update: UpdateConfig{
				Branch:      "stable",
				AutoInstall: false,
				DeferDays:   0,
			},
			Backup: BackupConfig{
				Dir: GetBackupDir(),
				Retention: BackupRetentionConfig{
					MaxBackups:   1,
					KeepWeekly:   0,
					KeepMonthly:  0,
					KeepYearly:   0,
					MaxTotalSize: "10%",
				},
				DiskThreshold: 90,
			},
			Restore: RestoreConfig{
				MaxArchiveSize: "20GB", MaxExpandedSize: "50GB", MaxFiles: 1000000,
				MaxPathLength: 4096,
			},
		},
		Scheduler: SchedulerConfig{
			Timezone:          "America/New_York",
			CatchUpWindow:     "1h",
			SSLRenewal:        TaskConfig{Schedule: "0 3 * * *", Enabled: true, RetryOnFail: true, Timeout: "1h"},
			CookieKeyRotation: TaskConfig{Schedule: "20 3 * * *", Enabled: true, RetryOnFail: false, Timeout: "1h"},
			BackupDaily:       TaskConfig{Schedule: "0 2 * * *", Enabled: true, RetryOnFail: true, Timeout: "1h"},
			BackupHourly:      TaskConfig{Schedule: "@hourly", Enabled: false, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@hourly")},
			DiskCheck:         TaskConfig{Schedule: "@every 5m", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 5m")},
			DatabaseCheck:     TaskConfig{Schedule: "@every 1m", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 1m")},
			GeoIPUpdate:       TaskConfig{Enabled: true, RetryOnFail: true, RetryDelay: "1h", Timeout: defaultSchedulerTaskTimeout("0 3 * * 0")},
			BlocklistUpdate:   TaskConfig{Enabled: true, RetryOnFail: true, RetryDelay: "1h", Timeout: defaultSchedulerTaskTimeout("0 4 * * *")},
			CVEUpdate:         TaskConfig{Enabled: true, RetryOnFail: true, RetryDelay: "5m", Timeout: defaultSchedulerTaskTimeout("0 5 * * *")},
			UpdateCheck:       TaskConfig{Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("0 6 * * *")},
			TokenCleanup:      TaskConfig{Schedule: "@every 15m", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 15m")},
			LogRotation:       TaskConfig{Schedule: "0 0 * * *", Enabled: true, RetryOnFail: true, Timeout: "1h"},
			HealthcheckSelf:   TaskConfig{Schedule: "@every 5m", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 5m")},
			TorHealth:         TaskConfig{Schedule: "@every 10m", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 10m")},
			I2PHealth:         TaskConfig{Schedule: "@every 10m", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 10m")},
			AlertsImmediate:   TaskConfig{Schedule: "@every 10m", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 10m")},
			AlertsDaily:       TaskConfig{Schedule: "0 8 * * *", Enabled: true, RetryOnFail: true, Timeout: "1h"},
			AlertsWeekly:      TaskConfig{Schedule: "0 8 * * 1", Enabled: true, RetryOnFail: true, Timeout: "1h"},
			SecurityCleanup:   TaskConfig{Schedule: "30 3 * * *", Enabled: true, RetryOnFail: true, Timeout: "1h"},
			PublicIPRefresh:   TaskConfig{Schedule: "@every 12h", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 12h")},
			KeyserverRetry:    TaskConfig{Schedule: "@every 15m", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 15m")},
			IPBlockCleanup:    TaskConfig{Schedule: "@every 1m", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 1m")},
			HealthProbe:       TaskConfig{Schedule: "@every 30s", Enabled: true, RetryOnFail: true, Timeout: defaultSchedulerTaskTimeout("@every 30s")},
		},
		Search: SearchConfig{
			SafeSearch:        1,
			Autocomplete:      "",
			DefaultLang:       "en",
			DefaultCategories: []string{"general"},
			ResultsPerPage:    100,
			Timeout:           10,
			// 0 = query every available engine for the category (see
			// Aggregator.NewAggregator fallback). A previous fixed default of 7
			// silently capped results far below requested per_page values
			// (e.g. per_page=100 returning ~35 results) once more than 7
			// engines were available in a category.
			MaxConcurrent: 0,
			Bangs: BangsConfig{
				Enabled: true,
				// Direct browser redirect by default (per IDEA.md "Quick redirects").
				// Proxying bang requests server-side makes the app fetch the
				// target search engine itself, which engines like Google treat
				// as automated/datacenter traffic and reject with 400s. Operators
				// who want to hide the client IP/referrer from bang targets can
				// opt in via server.yml.
				ProxyRequests: false,
				Custom:        []BangConfig{},
			},
			OpenSearch: OpenSearchConfig{
				Enabled: true,
				// Uses server.title if empty
				ShortName: "",
				// Uses server.description if empty
				Description: "",
				Tags:        "search privacy metasearch",
				// Uses server.title if empty
				LongName: "",
				Image:    "/static/images/favicon-32.png",
			},
			Alerts: AlertsConfig{
				CreateRateLimitPerHour:   10,
				WebhookMaxRetries:        3,
				WebhookRetryDelayMinutes: 5,
				RetentionDays:            30,
				DefaultFrequency:         "daily",
				DefaultDeliverRSS:        true,
				DefaultDeliverWebhook:    false,
			},
			Widgets: WidgetsConfig{
				Enabled:        true,
				DefaultWidgets: []string{"clock", "weather", "quicklinks", "calculator"},
				// 5 minutes
				CacheTTL: 300,
				Weather: WeatherWidgetConfig{
					Enabled:     true,
					DefaultCity: "",
					Units:       "imperial",
				},
				News: NewsWidgetConfig{
					Enabled:  true,
					Sources:  []string{},
					MaxItems: 10,
				},
				Stocks: StocksWidgetConfig{
					Enabled:        true,
					DefaultSymbols: []string{"AAPL", "GOOGL", "MSFT"},
				},
				Crypto: CryptoWidgetConfig{
					Enabled:      true,
					DefaultCoins: []string{"bitcoin", "ethereum"},
					Currency:     "usd",
				},
				Sports: SportsWidgetConfig{
					Enabled:        false,
					DefaultLeagues: []string{},
				},
				RSS: RSSWidgetConfig{
					Enabled:  true,
					MaxFeeds: 5,
					MaxItems: 10,
				},
			},
		},
		Engines: map[string]EngineConfig{
			"duckduckgo": {
				Priority:   100,
				Categories: []string{"general", "images"},
				Timeout:    10,
				Weight:     1.0,
			},
			"google": {
				Priority:   90,
				Categories: []string{"general", "images", "news", "videos"},
				Timeout:    10,
				Weight:     1.0,
			},
			"bing": {
				Priority:   80,
				Categories: []string{"general", "images", "news", "videos"},
				Timeout:    10,
				Weight:     1.0,
			},
			"brave": {
				Priority:   75,
				Categories: []string{"general", "images", "news"},
				Timeout:    10,
				Weight:     1.0,
			},
			"yahoo": {
				Priority:   65,
				Categories: []string{"general", "images", "news"},
				Timeout:    10,
				Weight:     1.0,
			},
			"wikipedia": {
				Priority:   60,
				Categories: []string{"general"},
				Timeout:    10,
				Weight:     0.5,
			},
			"stackoverflow": {
				Priority:   55,
				Categories: []string{"general", "it"},
				Timeout:    10,
				Weight:     0.8,
			},
			"github": {
				Priority:   50,
				Categories: []string{"general", "it"},
				Timeout:    10,
				Weight:     0.8,
			},
			"reddit": {
				Priority:   45,
				Categories: []string{"general", "social"},
				Timeout:    10,
				Weight:     0.7,
			},
			"yandex": {
				Priority: 70, Categories: []string{"general", "images", "news", "videos"}, Timeout: 10, Weight: 1,
			},
			"baidu": {
				Priority: 60, Categories: []string{"general", "images", "news", "videos"}, Timeout: 10, Weight: 1,
			},
			"pubmed": {
				Priority: 60, Categories: []string{"science"}, Timeout: 10, Weight: 1,
			},
			"arxiv": {
				Priority: 60, Categories: []string{"science", "general"}, Timeout: 10, Weight: 1,
			},
			"openstreetmap": {
				Priority: 80, Categories: []string{"maps"}, Timeout: 10, Weight: 1,
			},
			"hackernews": {
				Priority: 48, Categories: []string{"general", "news"}, Timeout: 10, Weight: 1,
			},
			"youtube": {
				Priority: 65, Categories: []string{"videos", "music"}, Timeout: 10, Weight: 1,
			},
			"peertube": {
				Priority: 45, Categories: []string{"videos"}, Timeout: 10, Weight: 1,
			},
		},
	}
	cfg.Import = ImportConfig{MaxArchiveSize: "1G", MaxExpandedSize: "4G", MaxFiles: 10000, MaxFileSize: "512M", MaxRatio: 100}
	cfg.ThirdParty.Maps = ThirdPartyMapsConfig{
		Enabled: false, Provider: "openstreetmap", TileURL: "https://tile.openstreetmap.org/{z}/{x}/{y}.png",
		Attribution: "© OpenStreetMap contributors", Proxy: false, GeocoderURL: "https://nominatim.openstreetmap.org",
	}
	cfg.Privacy = cfg.Server.Privacy
	cfg.Server.Privacy = cfg.Privacy
	return cfg
}

// Load loads configuration from file
// NormalizeUpdateBranch returns the canonical update channel. Unknown and
// empty values fall back to stable, matching the update manager default.
func NormalizeUpdateBranch(branch string) string {
	switch strings.ToLower(strings.TrimSpace(branch)) {
	case "stable", "":
		return "stable"
	case "beta":
		return "beta"
	case "devel", "daily", "rolling", "dev", "development":
		return "devel"
	default:
		return "stable"
	}
}

func configDropInDirectory(configDir string) string {
	serverDropInDir := filepath.Join(configDir, "server.d")
	legacyDropInDir := filepath.Join(configDir, "yaml.d")
	serverInfo, serverErr := os.Lstat(serverDropInDir)
	legacyInfo, legacyErr := os.Lstat(legacyDropInDir)
	serverExists := serverErr == nil && serverInfo.Mode().IsDir() && serverInfo.Mode()&os.ModeSymlink == 0
	legacyExists := legacyErr == nil && legacyInfo.Mode().IsDir() && legacyInfo.Mode()&os.ModeSymlink == 0
	if serverExists {
		if legacyExists {
			warnConfigPathOnce("legacy-directory:"+legacyDropInDir, "legacy yaml.d ignored because server.d exists", legacyDropInDir)
		}
		return serverDropInDir
	}
	if serverErr == nil {
		warnConfigPathOnce("unsafe-directory:"+serverDropInDir, "ignoring config drop-ins; server.d must be a real directory", serverDropInDir)
		return serverDropInDir
	}
	if legacyExists {
		if err := os.Rename(legacyDropInDir, serverDropInDir); err == nil {
			return serverDropInDir
		}
		warnConfigPathOnce("legacy-readonly:"+legacyDropInDir, "could not rename legacy yaml.d; reading it as server.d", legacyDropInDir)
		return legacyDropInDir
	}
	return serverDropInDir
}

func warnConfigPathOnce(key, message, path string) {
	if _, loaded := configPathWarnings.LoadOrStore(key, struct{}{}); !loaded {
		slog.Warn(message, "path", path)
	}
}

func configDropInPaths(path string) ([]string, error) {
	dropInDir := configDropInDirectory(filepath.Dir(path))
	if info, statErr := os.Lstat(dropInDir); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			slog.Warn("ignoring config drop-ins; server.d must not be a symlink", "path", dropInDir)
			return nil, nil
		}
		if !info.IsDir() {
			slog.Warn("ignoring config drop-ins; server.d path is not a directory", "path", dropInDir)
			return nil, nil
		}
		if info.Mode().Perm() != 0o700 {
			if err := os.Chmod(dropInDir, 0o700); err != nil {
				if info.Mode().Perm()&0o022 != 0 {
					slog.Warn("ignoring config drop-ins; writable server.d permissions could not be secured", "path", dropInDir, "err", err)
					return nil, nil
				}
				warnConfigPathOnce("readonly-directory:"+dropInDir, "using read-only server.d with restrictive permissions", dropInDir)
			}
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		slog.Warn("ignoring config drop-ins; server.d directory could not be inspected", "path", dropInDir, "err", statErr)
		return nil, nil
	}
	entries, err := os.ReadDir(dropInDir)
	if err != nil && !os.IsNotExist(err) {
		slog.Warn("ignoring config drop-ins; server.d directory could not be read", "path", dropInDir, "err", err)
		return nil, nil
	}
	var paths []string
	for _, entry := range entries {
		name := entry.Name()
		isYAML := strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")
		isBackup := strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, ".orig") || strings.HasSuffix(name, "~")
		if strings.HasPrefix(name, ".") || !isYAML || isBackup {
			continue
		}
		filePath := filepath.Join(dropInDir, name)
		info, err := os.Lstat(filePath)
		if err != nil {
			slog.Warn("ignoring config drop-in; file could not be inspected", "path", filePath, "err", err)
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(filePath)
			if err != nil {
				slog.Warn("ignoring config drop-in; symlink could not be resolved", "path", filePath, "err", err)
				continue
			}
			rel, err := filepath.Rel(dropInDir, target)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				slog.Warn("ignoring config drop-in; symlink target is outside server.d", "path", filePath)
				continue
			}
			info, err = os.Stat(filePath)
			if err != nil {
				slog.Warn("ignoring config drop-in; symlink target could not be inspected", "path", filePath, "err", err)
				continue
			}
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := enforceOwnerOnlyFile(filePath); err != nil {
			slog.Warn("ignoring config drop-in; file permissions could not be secured", "path", filePath, "err", err)
			continue
		}
		paths = append(paths, filePath)
	}
	return paths, nil
}

func LoadServerConfigFromFile(path string) (*ServerConfig, error) {
	SetConfigDirectoryValues("", "", "", "")
	runtimeEnv := LoadRuntimeFromEnv()
	runtimePaths := runtimeConfigOverridePaths(runtimeEnv)
	root, _, err := loadConfigSource(path, configSourceMain)
	if err != nil {
		return nil, err
	}
	dropInPaths, err := configDropInPaths(path)
	if err != nil {
		return nil, err
	}
	encryptionKey, dnsContext, err := migrationContext(path, root)
	if err != nil {
		return nil, err
	}
	higherPaths, err := higherPrecedenceConfigPaths(append(append([]string(nil), dropInPaths...), filepath.Join(filepath.Dir(path), "secrets.yml")))
	if err != nil {
		return nil, err
	}
	migrationDegraded, configConflict := applyLegacyConfigToMemory(root, path, encryptionKey, &dnsContext, higherPaths)
	legacySecretPaths := map[string]bool{}
	for _, secretPath := range []string{"server.token", "server.security.encryption_key", "server.security.encryption_key_version", "security.encryption_key", "security.encryption_key_version"} {
		if configPathPresent(root, secretPath) {
			legacySecretPaths[secretPath] = true
		}
	}
	winners := make(map[string]string)
	var privacyWarnings []ValidationWarning
	if err := recordConfigSources(root, "", path, winners, false); err != nil {
		return nil, err
	}
	if err := sanitizeCanonicalConfigLayer(&root, winners, runtimePaths); err != nil {
		return nil, fmt.Errorf("sanitize canonical configuration: %w", err)
	}
	privacyWarnings = append(privacyWarnings, sanitizeInvalidPrivacyConfigValues(root, winners, path)...)
	sanitizeInvalidRequestLimits(root, winners)
	for index, filePath := range dropInPaths {
		node, _, err := loadConfigSource(filePath, configSourceDropIn)
		if err != nil {
			return nil, err
		}
		if node == nil {
			continue
		}
		higherFiles := append(append([]string(nil), dropInPaths[index+1:]...), filepath.Join(filepath.Dir(path), "secrets.yml"))
		higherPaths, err := higherPrecedenceConfigPaths(higherFiles)
		if err != nil {
			return nil, err
		}
		layerDegraded, layerConflict := applyLegacyConfigToMemory(node, filePath, encryptionKey, &dnsContext, higherPaths)
		if layerDegraded {
			migrationDegraded = true
		}
		if layerConflict {
			configConflict = true
		}
		layerWinners := make(map[string]string)
		if err := recordConfigSources(node, "", filePath, layerWinners, false); err != nil {
			return nil, err
		}
		if err := sanitizeCanonicalConfigLayer(&node, layerWinners, runtimePaths); err != nil {
			return nil, fmt.Errorf("sanitize drop-in %s: %w", filePath, err)
		}
		privacyWarnings = append(privacyWarnings, sanitizeInvalidPrivacyConfigValues(node, layerWinners, filePath)...)
		sanitizeInvalidRequestLimits(node, layerWinners)
		mergeConfigNodes(root, node, "", filePath, winners)
		slog.Info("loaded configuration drop-in", "path", filePath)
	}
	i2pEnabledExplicit := configPathPresent(root, "i2p.enabled") || configPathPresent(root, "server.i2p.enabled")
	secretsPath := filepath.Join(filepath.Dir(path), "secrets.yml")
	secretsUnreadable := false
	if _, statErr := os.Stat(secretsPath); statErr == nil {
		secretNode, malformed, secretErr := loadConfigSource(secretsPath, configSourceSecrets)
		if secretErr != nil {
			return nil, secretErr
		}
		secretsUnreadable = malformed
		secretWinners := make(map[string]string)
		if err := recordConfigSources(secretNode, "", secretsPath, secretWinners, false); err != nil {
			return nil, err
		}
		secretShadowed := make(map[string]struct{}, len(runtimePaths)+4)
		for key := range runtimePaths {
			secretShadowed[key] = struct{}{}
		}
		for _, key := range []string{"data.dir", "log.dir", "cache.dir", "backup.dir"} {
			secretShadowed[key] = struct{}{}
		}
		if err := sanitizeCanonicalConfigLayer(&secretNode, secretWinners, secretShadowed); err != nil {
			return nil, fmt.Errorf("sanitize secrets file: %w", err)
		}
		privacyWarnings = append(privacyWarnings, sanitizeInvalidPrivacyConfigValues(secretNode, secretWinners, secretsPath)...)
		sanitizeInvalidRequestLimits(secretNode, secretWinners)
		mergeConfigNodes(root, secretNode, "", secretsPath, winners)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("stat secrets file %s: %w", secretsPath, statErr)
	}
	for secretPath := range legacySecretPaths {
		if winners[secretPath] != path {
			delete(legacySecretPaths, secretPath)
		}
	}
	if legacySecretPaths["server.token"] {
		value := configPathValue(root, "server.token")
		if value == nil || value.Kind != yaml.ScalarNode || !isValidAdminToken(value.Value) {
			delete(legacySecretPaths, "server.token")
		}
	}
	if legacySecretPaths["server.security.encryption_key"] {
		value := configPathValue(root, "server.security.encryption_key")
		if !isGeneratedBase64Secret(value) {
			delete(legacySecretPaths, "server.security.encryption_key")
			delete(legacySecretPaths, "server.security.encryption_key_version")
		}
	}
	if legacySecretPaths["security.encryption_key"] {
		value := configPathValue(root, "security.encryption_key")
		if !isGeneratedBase64Secret(value) {
			delete(legacySecretPaths, "security.encryption_key")
			delete(legacySecretPaths, "security.encryption_key_version")
		}
	}
	if !legacySecretPaths["server.security.encryption_key"] {
		delete(legacySecretPaths, "server.security.encryption_key_version")
	}
	if !legacySecretPaths["security.encryption_key"] {
		delete(legacySecretPaths, "security.encryption_key_version")
	}
	for _, secretPath := range []string{"server.token", "server.security.encryption_key", "server.security.encryption_key_version", "security.encryption_key", "security.encryption_key_version"} {
		value := configPathValue(root, secretPath)
		if value == nil || value.Kind != yaml.ScalarNode || strings.TrimSpace(value.Value) == "" {
			if (secretPath != "server.security.encryption_key_version" || legacySecretPaths["server.security.encryption_key"]) && (secretPath != "security.encryption_key_version" || legacySecretPaths["security.encryption_key"]) {
				legacySecretPaths[secretPath] = true
			}
		}
	}
	if legacySecretPaths["server.security.encryption_key"] {
		legacySecretPaths["server.security.encryption_key_version"] = true
	}
	if legacySecretPaths["security.encryption_key"] {
		legacySecretPaths["security.encryption_key_version"] = true
	}
	legacyMaintenanceMode := removeConfigPath(root, "server.maintenance_mode")
	applyRuntimeOverridesToConfigNode(root, runtimeEnv)
	runtimeRoot, err := canonicalToRuntimeConfig(root)
	if err != nil {
		return nil, fmt.Errorf("adapt canonical configuration: %w", err)
	}
	if err := normalizeConfigBooleanNodes(runtimeRoot, reflect.ValueOf(DefaultServerConfig()), "", winners); err != nil {
		return nil, err
	}
	// Normalize dual-port input on the private runtime tree so both listener
	// ports reach ServerSettings without rewriting canonical source paths.
	portWasNormalized, err := normalizeDualPortNode(runtimeRoot, winners)
	if err != nil {
		return nil, err
	}
	nonIdentityServerKeys := discardNonIdentityServerKeys(runtimeRoot)
	sanitizeInvalidConfigTypes(runtimeRoot, reflect.TypeOf(ServerConfig{}), "", winners, runtimePaths)
	retentionWarnings := normalizeBackupRetentionNode(runtimeRoot)
	encoded, err := yaml.Marshal(runtimeRoot)
	if err != nil {
		return nil, fmt.Errorf("encode merged configuration: %w", err)
	}
	var validationNode yaml.Node
	if err := yaml.Unmarshal(encoded, &validationNode); err != nil {
		return nil, fmt.Errorf("inspect merged configuration fields: %w", err)
	}
	unknownFields := pruneUnknownConfigFields(&validationNode, reflect.TypeOf(ServerConfig{}), "")
	unknownFields = append(unknownFields, nonIdentityServerKeys...)
	for _, field := range unknownFields {
		slog.Warn("unrecognized configuration key is ignored and preserved", "key", canonicalConfigPath(field))
	}
	validationBytes, err := yaml.Marshal(&validationNode)
	if err != nil {
		return nil, fmt.Errorf("encode configuration field validation: %w", err)
	}
	var strictCheck ServerConfig
	strictDecoder := yaml.NewDecoder(bytes.NewReader(validationBytes))
	strictDecoder.KnownFields(true)
	if err := strictDecoder.Decode(&strictCheck); err != nil {
		return nil, fmt.Errorf("decode merged configuration with strict fields: %w", err)
	}
	cfg := DefaultServerConfig()
	cfg.needsSave = portWasNormalized
	cfg.configMigrationDegraded = migrationDegraded
	cfg.configConflict = configConflict
	cfg.secretsUnreadable = secretsUnreadable
	cfg.logsLevelExplicit = configPathPresent(root, "log.level") || configPathPresent(root, "server.logs.level")
	cfg.i2pEnabledExplicit = i2pEnabledExplicit
	cfg.firstRun = false
	cfg.legacyAppSecretValues = make(map[string]string)
	for _, legacyPath := range []string{
		"server.security.installation_secret",
		"server.security.installation_secret_previous",
		"server.security.installation_secret_previous_expires",
		"server.security.encryption_key_previous",
		"server.security.encryption_key_previous_expires",
		"security.installation_secret",
		"security.installation_secret_previous",
		"security.installation_secret_previous_expires",
		"security.encryption_key_previous",
		"security.encryption_key_previous_expires",
	} {
		if value := configPathValue(root, legacyPath); value != nil && value.Kind == yaml.ScalarNode {
			cfg.legacyAppSecretValues[legacyPath] = value.Value
		}
	}
	if err := yaml.Unmarshal(encoded, cfg); err != nil {
		return nil, fmt.Errorf("decode merged configuration: %w", err)
	}
	applySchedulerTaskTimeoutDefaults(cfg, root)
	backupPasswordNeedsEncryption := cfg.Server.Backup.EncryptionPassword != "" && !strings.HasPrefix(cfg.Server.Backup.EncryptionPassword, "enc:v1:")
	if strings.HasPrefix(cfg.Server.Backup.EncryptionPassword, "enc:v1:") {
		if cfg.Server.Security.EncryptionKey == "" {
			return nil, errors.New("encrypted backup password requires server.security.encryption_key")
		}
		plaintext, err := security.DecryptAESGCM(cfg.Server.Security.EncryptionKey, strings.TrimPrefix(cfg.Server.Backup.EncryptionPassword, "enc:v1:"))
		if err != nil {
			return nil, fmt.Errorf("decrypt backup password: %w", err)
		}
		cfg.Server.Backup.EncryptionPassword = string(plaintext)
	}
	cfg.Server.Backup.Encryption.Enabled = cfg.Server.Backup.EncryptionPassword != ""
	SetConfigDirectoryValues(
		configuredDirectoryValue(winners, "data.dir", cfg.Data.Dir),
		configuredDirectoryValue(winners, "cache.dir", cfg.Server.Cache.Dir),
		configuredDirectoryValue(winners, "log.dir", cfg.Server.Logs.Dir),
		configuredDirectoryValue(winners, "backup.dir", cfg.Server.Backup.Dir),
	)
	cfg.Server.Privacy = cfg.Privacy
	if cacheType := cacheTypeForURL(cfg.Server.Cache.URL); cacheType != "" {
		if configuredType := strings.ToLower(strings.TrimSpace(cfg.Server.Cache.Type)); configuredType != "" && configuredType != cacheType {
			slog.Warn("cache type does not match connection URL scheme; using URL scheme", "configured_type", configuredType, "url_type", cacheType)
		}
		cfg.Server.Cache.Type = cacheType
	}
	cfg.ApplyRuntimeEnv(runtimeEnv)
	serverTokenInvalid := false
	if token := strings.TrimSpace(cfg.Server.Token); token != "" && !isValidAdminToken(token) {
		slog.Warn("invalid server operator token; token remains unusable until corrected", "source", winners["server.token"])
		serverTokenInvalid = true
	}
	cfg.serverTokenInvalid = serverTokenInvalid
	cfg.Server.Title = cfg.Branding.Title
	cfg.Server.Description = cfg.Branding.Description
	cfg.Server.SEO = cfg.SEO
	legacyCORS := strings.TrimSpace(cfg.Web.CORS)
	if legacyCORS == "" {
		cfg.Server.CORS.AllowedOrigins = nil
		cfg.Server.CORS.AllowCredentials = false
	} else {
		cfg.Server.CORS.AllowedOrigins = nil
		for _, origin := range strings.Split(legacyCORS, ",") {
			if origin = strings.TrimSpace(origin); origin != "" {
				cfg.Server.CORS.AllowedOrigins = append(cfg.Server.CORS.AllowedOrigins, origin)
			}
		}
		cfg.Server.CORS.AllowCredentials = legacyCORS != "*"
	}

	cfg.Server.Update.Branch = NormalizeUpdateBranch(cfg.Server.Update.Branch)
	for _, generatedPath := range []string{
		"server.token",
		"security.encryption_key",
		"metrics.prometheus.token",
		"metrics.grafana.token",
		"metrics.loki.token.pull",
	} {
		value := configPathValue(root, generatedPath)
		if value == nil || value.Kind != yaml.ScalarNode || strings.TrimSpace(value.Value) == "" {
			cfg.generatedSecretPaths = appendUnique(cfg.generatedSecretPaths, generatedPath)
		}
	}
	trackMissingWebhookSecrets(root, &cfg.generatedSecretPaths)

	// Merge the root-level `tor:` block (AI.md PART 12) into Server.Tor so
	// consumers keep reading cfg.Server.Tor regardless of where the operator
	// wrote the hidden-service settings.
	cfg.applyTorOverlay()

	// Store path for reload
	cfg.configPath = path
	for key, file := range winners {
		if file != path {
			slog.Debug("configuration key overridden by drop-in", "key", key, "path", file)
		}
	}
	warnings := append(retentionWarnings, privacyWarnings...)
	warnings = append(warnings, cfg.ValidateAndApplyDefaults()...)
	if err := cfg.encryptDNSCredentials(); err != nil {
		return nil, err
	}
	cfg.needsSave = cfg.needsSave || backupPasswordNeedsEncryption || legacyMaintenanceMode || len(warnings) > 0 || len(legacySecretPaths) > 0
	for i := range warnings {
		warning := &warnings[i]
		warning.Field = canonicalConfigPath(warning.Field)
		if warning.Source == "" {
			warning.Source = winners[warning.Field]
		}
		if warning.Source == "" {
			warning.Source = path
		}
		if value := configPathValue(root, warning.Field); value != nil && warning.Line == 0 {
			warning.Line = value.Line
		}
		slog.Warn("configuration warning", "file", warning.Source, "line", warning.Line, "key", warning.Field, "message", warning.Message)
	}
	cfg.configWinners = cloneConfigSources(winners)
	cfg.loadedConfig, err = configNodeFromServer(cfg)
	if err != nil {
		return nil, fmt.Errorf("snapshot effective configuration: %w", err)
	}

	return cfg, nil
}

func applyLegacyConfigToMemory(node *yaml.Node, source, encryptionKey string, dnsContext *legacyDNSMigrationContext, higherPaths map[string]struct{}) (bool, bool) {
	if node == nil {
		return false, false
	}
	original := cloneYAMLNode(node)
	if _, err := migrateLegacyKeysWithHigherPaths(node, encryptionKey, dnsContext, higherPaths); err != nil {
		*node = *original
		slog.Error("legacy configuration could not be interpreted in memory", "path", source, "err", err)
		return true, errors.Is(err, errLegacyDNSProviderConflict)
	}
	migrateLegacyHTTPSPortWithHigherPaths(node, higherPaths)
	migrateSchedulerTaskKeys(node)
	return false, false
}

func cloneConfigSources(sources map[string]string) map[string]string {
	cloned := make(map[string]string, len(sources))
	for key, source := range sources {
		cloned[key] = source
	}
	return cloned
}

func configNodeFromServer(cfg *ServerConfig) (*yaml.Node, error) {
	var node yaml.Node
	if err := node.Encode(cfg); err != nil {
		return nil, err
	}
	if password := cfg.Server.Backup.EncryptionPassword; password != "" && !strings.HasPrefix(password, "enc:v1:") {
		key := cfg.Server.Security.EncryptionKey
		if key == "" {
			return nil, errors.New("backup encryption password requires server.security.encryption_key")
		}
		encrypted, err := security.EncryptAESGCM(key, []byte(password))
		if err != nil {
			return nil, fmt.Errorf("encrypt backup password: %w", err)
		}
		replaceConfigPath(&node, "server.backup.encryption_password", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "enc:v1:" + encrypted})
	}
	defaults := DefaultServerConfig()
	if cfg.Server.Title != defaults.Server.Title && cfg.Branding.Title == defaults.Branding.Title {
		replaceConfigPath(&node, "branding.title", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: cfg.Server.Title})
	}
	if cfg.Branding.Title == "" && cfg.Server.Title != defaults.Server.Title {
		replaceConfigPath(&node, "branding.title", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: cfg.Server.Title})
	}
	if cfg.Branding.Description == "" && cfg.Server.Description != defaults.Server.Description {
		replaceConfigPath(&node, "branding.description", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: cfg.Server.Description})
	}
	removeConfigPath(&node, "server.title")
	removeConfigPath(&node, "server.description")
	for _, path := range []string{
		"server.security.installation_secret",
		"server.security.installation_secret_previous",
		"server.security.installation_secret_previous_expires",
		"server.security.encryption_key_previous",
		"server.security.encryption_key_previous_expires",
	} {
		removeConfigPath(&node, path)
	}
	if !cfg.i2pEnabledExplicit {
		removeConfigPath(&node, "i2p.enabled")
		removeConfigPath(&node, "server.i2p.enabled")
	}
	if cfg.Server.HTTPSPort > 0 {
		serializeDualPortNode(&node, cfg.Server.Port, cfg.Server.HTTPSPort)
	}
	return runtimeToCanonicalConfig(&node)
}

func normalizeConfigBooleanNodes(node *yaml.Node, defaults reflect.Value, path string, winners map[string]string) error {
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil
		}
		return normalizeConfigBooleanNodes(node.Content[0], defaults, path, winners)
	}
	if defaults.Kind() == reflect.Pointer {
		if defaults.IsNil() {
			defaults = reflect.Zero(defaults.Type().Elem())
		} else {
			defaults = defaults.Elem()
		}
	}
	if defaults.Kind() == reflect.Bool {
		defaultValue := defaults.Bool()
		setting := path
		if source := winners[path]; source != "" {
			setting += " (" + source + ":" + strconv.Itoa(node.Line) + ")"
		}
		configuredValue := node.Value
		if node.Kind != yaml.ScalarNode || node.Tag == "!!null" {
			configuredValue = "<null>"
		}
		parsed := ParseBoolOrDefault(setting, configuredValue, defaultValue)
		node.Kind = yaml.ScalarNode
		node.Tag = "!!bool"
		node.Value = strconv.FormatBool(parsed)
		node.Content = nil
		return nil
	}
	if len(node.Content) == 0 {
		return nil
	}
	switch defaults.Kind() {
	case reflect.Struct:
		if node.Kind != yaml.MappingNode {
			return nil
		}
		fieldIndexes := make(map[string]int, defaults.NumField())
		for index := 0; index < defaults.NumField(); index++ {
			field := defaults.Type().Field(index)
			if field.PkgPath != "" {
				continue
			}
			tag := strings.Split(field.Tag.Get("yaml"), ",")[0]
			if tag == "-" {
				continue
			}
			if tag == "" {
				tag = field.Name
			}
			fieldIndexes[tag] = index
		}
		for index := 0; index+1 < len(node.Content); index += 2 {
			key := node.Content[index].Value
			fieldIndex, found := fieldIndexes[key]
			if !found {
				continue
			}
			fieldPath := key
			if path != "" {
				fieldPath = path + "." + key
			}
			if err := normalizeConfigBooleanNodes(node.Content[index+1], defaults.Field(fieldIndex), fieldPath, winners); err != nil {
				return err
			}
		}
	case reflect.Map:
		if node.Kind != yaml.MappingNode {
			return nil
		}
		for index := 0; index+1 < len(node.Content); index += 2 {
			key := node.Content[index].Value
			fieldPath := key
			if path != "" {
				fieldPath = path + "." + key
			}
			defaultValue := reflect.Zero(defaults.Type().Elem())
			if defaults.IsValid() && !defaults.IsNil() {
				mapKey := reflect.ValueOf(key)
				if mapKey.Type().ConvertibleTo(defaults.Type().Key()) {
					configuredDefault := defaults.MapIndex(mapKey.Convert(defaults.Type().Key()))
					if configuredDefault.IsValid() {
						defaultValue = configuredDefault
					}
				}
			}
			if err := normalizeConfigBooleanNodes(node.Content[index+1], defaultValue, fieldPath, winners); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		for index, child := range node.Content {
			if defaults.Kind() == reflect.Array && index >= defaults.Len() {
				continue
			}
			defaultValue := reflect.Zero(defaults.Type().Elem())
			if defaults.Kind() == reflect.Array {
				defaultValue = defaults.Index(index)
			}
			fieldPath := fmt.Sprintf("%s[%d]", path, index)
			if err := normalizeConfigBooleanNodes(child, defaultValue, fieldPath, winners); err != nil {
				return err
			}
		}
	}
	return nil
}

func runtimeConfigOverridePaths(env *EnvConfig) map[string]struct{} {
	paths := make(map[string]struct{})
	if env != nil {
		if port, httpsPort, err := ParsePortValue(strings.TrimSpace(env.Port)); env.Port != "" && err == nil && (port > 0 || httpsPort > 0) {
			paths["server.port"] = struct{}{}
		}
		if strings.TrimSpace(env.Listen) != "" {
			paths["server.address"] = struct{}{}
		}
		if strings.TrimSpace(env.Domain) != "" {
			paths["server.fqdn"] = struct{}{}
		}
		if strings.TrimSpace(env.Mode) != "" {
			paths["server.mode"] = struct{}{}
		}
		for _, override := range []struct{ value, path string }{
			{env.ConfigDir, "config.dir"},
			{env.DataDir, "data.dir"},
			{env.CacheDir, "cache.dir"},
			{env.LogDir, "log.dir"},
			{env.BackupDir, "backup.dir"},
		} {
			if override.value != "" {
				paths[override.path] = struct{}{}
			}
		}
	}
	for _, override := range []struct{ name, path string }{
		{"config", "config.dir"}, {"data", "data.dir"}, {"logs", "log.dir"}, {"cache", "cache.dir"}, {"backup", "backup.dir"},
	} {
		if value, ok := getOverride(override.name); ok && value != "" {
			paths[override.path] = struct{}{}
		}
	}
	return paths
}

func applyRuntimeOverridesToConfigNode(node *yaml.Node, env *EnvConfig) {
	if node == nil || env == nil {
		return
	}
	if port, httpsPort, err := ParsePortValue(strings.TrimSpace(env.Port)); env.Port != "" && err == nil && (port > 0 || httpsPort > 0) {
		if httpsPort > 0 {
			replaceConfigPath(node, "server.port", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: fmt.Sprintf("%d,%d", port, httpsPort)})
		} else {
			replaceConfigPath(node, "server.port", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(port)})
		}
		removeConfigPath(node, "server.https_port")
	}
	for _, override := range []struct{ value, path string }{
		{value: strings.TrimSpace(env.Listen), path: "server.address"},
		{value: strings.TrimSpace(env.Domain), path: "server.fqdn"},
	} {
		if override.value != "" {
			replaceConfigPath(node, override.path, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: override.value})
		}
	}
	if strings.TrimSpace(env.Mode) != "" {
		replaceConfigPath(node, "server.mode", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: env.GetApplicationMode()})
	}
	for _, override := range []struct{ value, path, cliKey string }{
		{env.ConfigDir, "config.dir", "config"},
		{env.DataDir, "data.dir", "data"},
		{env.CacheDir, "cache.dir", "cache"},
		{env.LogDir, "log.dir", "logs"},
		{env.BackupDir, "backup.dir", "backup"},
	} {
		if override.value != "" && !hasDirectoryCLIOverride(override.cliKey) {
			replaceConfigPath(node, override.path, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: override.value})
		}
	}
}

func hasDirectoryCLIOverride(key string) bool {
	value, ok := getOverride(key)
	return ok && value != ""
}

func sanitizeInvalidConfigTypes(node *yaml.Node, expected reflect.Type, path string, winners map[string]string, shadowed map[string]struct{}) bool {
	if _, ok := shadowed[path]; ok {
		return true
	}
	for expected.Kind() == reflect.Pointer {
		expected = expected.Elem()
	}
	if expected.Kind() == reflect.Interface {
		return true
	}
	if path == "server.port" && node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		_, _, err := ParsePortValue(node.Value)
		return err == nil
	}
	if node.Kind == yaml.DocumentNode {
		return len(node.Content) > 0 && sanitizeInvalidConfigTypes(node.Content[0], expected, path, winners, shadowed)
	}
	switch expected.Kind() {
	case reflect.Struct:
		if node.Kind != yaml.MappingNode {
			return false
		}
		fields := configYAMLFields(expected)
		for index := 0; index+1 < len(node.Content); {
			key, value := node.Content[index], node.Content[index+1]
			fieldType, known := fields[key.Value]
			if !known {
				index += 2
				continue
			}
			fieldPath := joinConfigField(path, key.Value)
			if !sanitizeInvalidConfigTypes(value, fieldType, fieldPath, winners, shadowed) {
				warningPath := canonicalConfigPath(fieldPath)
				file := configWinnerSource(winners, warningPath)
				if file == "" {
					file = "configuration"
				}
				warnInvalidConfigValue(file, configNodeLine(value), warningPath, "invalid value type; using default")
				node.Content = append(node.Content[:index], node.Content[index+2:]...)
				continue
			}
			index += 2
		}
		return true
	case reflect.Map:
		if node.Kind != yaml.MappingNode {
			return false
		}
		for index := 0; index+1 < len(node.Content); {
			key, value := node.Content[index], node.Content[index+1]
			fieldPath := joinConfigField(path, key.Value)
			if !sanitizeInvalidConfigTypes(value, expected.Elem(), fieldPath, winners, shadowed) {
				warningPath := canonicalConfigPath(fieldPath)
				file := configWinnerSource(winners, warningPath)
				if file == "" {
					file = "configuration"
				}
				warnInvalidConfigValue(file, configNodeLine(value), warningPath, "invalid value type; using default")
				node.Content = append(node.Content[:index], node.Content[index+2:]...)
				continue
			}
			index += 2
		}
		return true
	case reflect.Slice, reflect.Array:
		if expected.Kind() == reflect.Slice && expected.Elem().Kind() == reflect.Uint8 && node.Kind == yaml.ScalarNode && node.Tag == "!!binary" {
			return true
		}
		if node.Kind != yaml.SequenceNode {
			return false
		}
		for index, child := range node.Content {
			if !sanitizeInvalidConfigTypes(child, expected.Elem(), fmt.Sprintf("%s[%d]", path, index), winners, shadowed) {
				return false
			}
		}
		return true
	case reflect.String:
		return node.Kind == yaml.ScalarNode && (node.Tag == "!!str" || node.Tag == "!!timestamp" || node.Tag == "!!binary")
	case reflect.Bool:
		if node.Kind != yaml.ScalarNode {
			return false
		}
		if node.Tag == "!!bool" {
			return true
		}
		if node.Tag == "!!str" {
			_, err := ParseBool(node.Value, false)
			return err == nil
		}
		return false
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return node.Kind == yaml.ScalarNode && node.Tag == "!!int"
	case reflect.Float32, reflect.Float64:
		return node.Kind == yaml.ScalarNode && (node.Tag == "!!int" || node.Tag == "!!float")
	default:
		return true
	}
}

// pruneUnknownConfigFields removes unknown keys from a validation-only YAML
// tree. The original merged tree remains untouched so forward-compatible keys
// are ignored by this version and preserved for future versions.
func pruneUnknownConfigFields(node *yaml.Node, valueType reflect.Type, parent string) []string {
	for valueType.Kind() == reflect.Pointer {
		valueType = valueType.Elem()
	}
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil
		}
		return pruneUnknownConfigFields(node.Content[0], valueType, parent)
	}
	if node.Kind != yaml.MappingNode {
		if valueType.Kind() == reflect.Slice || valueType.Kind() == reflect.Array {
			var unknown []string
			for _, child := range node.Content {
				unknown = append(unknown, pruneUnknownConfigFields(child, valueType.Elem(), parent)...)
			}
			return unknown
		}
		return nil
	}

	if valueType.Kind() == reflect.Map {
		var unknown []string
		for index := 1; index < len(node.Content); index += 2 {
			unknown = append(unknown, pruneUnknownConfigFields(node.Content[index], valueType.Elem(), joinConfigField(parent, node.Content[index-1].Value))...)
		}
		return unknown
	}
	if valueType.Kind() != reflect.Struct {
		return nil
	}

	fields := configYAMLFields(valueType)
	var unknown []string
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		fieldType, found := fields[keyNode.Value]
		fieldPath := joinConfigField(parent, keyNode.Value)
		if !found {
			if parent == "" {
				unknown = append(unknown, fieldPath)
				node.Content = append(node.Content[:index], node.Content[index+2:]...)
				continue
			}
			unknown = append(unknown, fieldPath)
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			continue
		}
		unknown = append(unknown, pruneUnknownConfigFields(valueNode, fieldType, fieldPath)...)
		index += 2
	}
	return unknown
}

func configYAMLFields(valueType reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type)
	for index := 0; index < valueType.NumField(); index++ {
		field := valueType.Field(index)
		if field.PkgPath != "" {
			continue
		}
		tag := field.Tag.Get("yaml")
		parts := strings.Split(tag, ",")
		if parts[0] == "-" {
			continue
		}
		if len(parts) > 1 && parts[1] == "inline" {
			inlineType := field.Type
			for inlineType.Kind() == reflect.Pointer {
				inlineType = inlineType.Elem()
			}
			if inlineType.Kind() == reflect.Struct {
				for name, typeOfField := range configYAMLFields(inlineType) {
					fields[name] = typeOfField
				}
			}
			continue
		}
		name := parts[0]
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		fields[name] = field.Type
	}
	return fields
}

func joinConfigField(parent, field string) string {
	if parent == "" {
		return field
	}
	return parent + "." + field
}

func isValidAdminToken(value string) bool {
	if len(value) != len("adm_")+32 || !strings.HasPrefix(value, "adm_") {
		return false
	}
	for _, character := range value[len("adm_"):] {
		if !strings.ContainsRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", character) {
			return false
		}
	}
	return true
}

func isGeneratedBase64Secret(value *yaml.Node) bool {
	if value == nil || value.Kind != yaml.ScalarNode {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(value.Value)
	return err == nil && len(decoded) == 32 && base64.StdEncoding.EncodeToString(decoded) == value.Value
}

func (c *ServerConfig) encryptDNSCredentials() error {
	credentials := c.Server.SSL.LetsEncrypt.DNSCredentials
	if len(credentials) == 0 {
		return nil
	}
	key := c.Server.Security.EncryptionKey
	for name, value := range credentials {
		if strings.HasPrefix(value, "enc:v1:") {
			// The database may contain the wrapped previous key after a crash
			// during rotation. Validate/decrypt after startup loads app_secrets.
			continue
		}
		encrypted, err := security.EncryptAESGCM(key, []byte(value))
		if err != nil {
			return fmt.Errorf("encrypt DNS credential %s: %w", name, err)
		}
		credentials[name] = "enc:v1:" + encrypted
		c.needsSave = true
	}
	return nil
}

// ReencryptDNSCredentials moves encrypted DNS provider credentials to the
// active key, using previousKey only for credentials that the active key
// cannot open. It returns whether the config needs to be saved.
func (c *ServerConfig) ReencryptDNSCredentials(currentKey, previousKey string) (bool, error) {
	if c == nil || currentKey == "" {
		return false, fmt.Errorf("DNS credential rotation requires an active encryption key")
	}
	changed := false
	for name, value := range c.Server.SSL.LetsEncrypt.DNSCredentials {
		if !strings.HasPrefix(value, "enc:v1:") {
			return changed, fmt.Errorf("DNS credential %s is not encrypted", name)
		}
		encoded := strings.TrimPrefix(value, "enc:v1:")
		if _, err := security.DecryptAESGCM(currentKey, encoded); err == nil {
			continue
		}
		if previousKey == "" {
			return changed, fmt.Errorf("security.decrypt_failed table=configuration row=dns_credentials field=%s", name)
		}
		plaintext, err := security.DecryptAESGCM(previousKey, encoded)
		if err != nil {
			return changed, fmt.Errorf("security.decrypt_failed table=configuration row=dns_credentials field=%s", name)
		}
		reencrypted, err := security.EncryptAESGCM(currentKey, plaintext)
		if err != nil {
			return changed, fmt.Errorf("re-encrypt DNS credential %s: %w", name, err)
		}
		c.Server.SSL.LetsEncrypt.DNSCredentials[name] = "enc:v1:" + reencrypted
		changed = true
	}
	return changed, nil
}

func yamlNodeFromConfig(path string) (*yaml.Node, error) {
	if err := enforceOwnerOnlyFile(path); err != nil {
		return nil, fmt.Errorf("secure config %s: %w", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file %s: %w", path, err)
	}
	document, err := parseConfigData(data, path)
	if err != nil {
		return nil, err
	}
	configSourceSnapshots.Store(path, cloneYAMLNode(document))
	return document, nil
}

func parseConfigData(data []byte, path string) (*yaml.Node, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parse config file %s: %w", path, err)
	}
	if len(document.Content) == 0 {
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	if sanitizeInvalidConfigNodes(document.Content[0], path, "") {
		slog.Warn("invalid configuration document root; using defaults", "source", path, "line", document.Content[0].Line)
		document.Content[0] = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	return &document, nil
}

type configSourceFallback int

const (
	configSourceMain configSourceFallback = iota
	configSourceDropIn
	configSourceSecrets
)

func emptyConfigNode() *yaml.Node {
	return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
}

// loadConfigSource keeps the last valid document in memory during this process.
// A malformed file at startup contributes nothing; sidecar snapshots are never read or written.
func loadConfigSource(path string, fallback configSourceFallback) (*yaml.Node, bool, error) {
	node, err := yamlNodeFromConfig(path)
	if err == nil {
		return node, false, nil
	}
	if errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(err.Error(), "parse config file ") {
		return nil, false, err
	}

	if snapshot, ok := configSourceSnapshots.Load(path); ok {
		slog.Warn("ignoring malformed configuration file; retaining in-memory last-good copy", "path", path)
		return cloneYAMLNode(snapshot.(*yaml.Node)), true, nil
	}

	switch fallback {
	case configSourceMain:
		slog.Warn("ignoring malformed configuration file; skipping it and using lower configuration layers", "path", path)
		return emptyConfigNode(), true, nil
	case configSourceSecrets:
		slog.Warn("ignoring malformed secrets file; using defaults", "path", path)
		return emptyConfigNode(), true, nil
	default:
		slog.Warn("ignoring malformed configuration drop-in; using defaults", "path", path)
		return nil, true, nil
	}
}

func enforceOwnerOnlyFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("must be a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			if info.Mode().Perm()&0o022 != 0 {
				return fmt.Errorf("group/world-writable file cannot be secured to mode 0600: %w", err)
			}
			warnConfigPathOnce("readonly-file:"+path, "using read-only configuration file with restrictive permissions", path)
		}
	}
	return nil
}

func sanitizeInvalidConfigNodes(node *yaml.Node, file, path string) bool {
	if node.Tag == "!!null" {
		return true
	}
	if node.Kind == yaml.MappingNode {
		counts := make(map[string]int, len(node.Content)/2)
		for index := 0; index+1 < len(node.Content); index += 2 {
			counts[node.Content[index].Value]++
		}
		kept := make([]*yaml.Node, 0, len(node.Content))
		warned := make(map[string]bool)
		for index := 0; index+1 < len(node.Content); index += 2 {
			key, value := node.Content[index], node.Content[index+1]
			fullPath := key.Value
			if path != "" {
				fullPath = path + "." + key.Value
			}
			if counts[key.Value] > 1 {
				if !warned[key.Value] {
					warnInvalidConfigValue(file, key.Line, fullPath, "duplicate key")
					warned[key.Value] = true
				}
				continue
			}
			if sanitizeInvalidConfigNodes(value, file, fullPath) {
				warnInvalidConfigValue(file, value.Line, fullPath, "null or invalid nested value")
				continue
			}
			kept = append(kept, key, value)
		}
		node.Content = kept
		return false
	}
	if node.Kind == yaml.SequenceNode {
		for index, child := range node.Content {
			childPath := fmt.Sprintf("%s[%d]", path, index)
			if sanitizeInvalidConfigNodes(child, file, childPath) {
				return true
			}
		}
	}
	return false
}

func sanitizeInvalidRequestLimits(node *yaml.Node, winners map[string]string) {
	validInteger := func(value *yaml.Node, minimum, maximum int) bool {
		if value.Kind != yaml.ScalarNode || value.Tag != "!!int" {
			return false
		}
		limit, err := strconv.Atoi(value.Value)
		return err == nil && limit >= minimum && limit <= maximum
	}
	checks := map[string]func(*yaml.Node) bool{
		"limit.read.requests":                 func(value *yaml.Node) bool { return validInteger(value, 1, 1_000_000) },
		"limit.read.window":                   func(value *yaml.Node) bool { return validInteger(value, 1, 86_400) },
		"limit.write.requests":                func(value *yaml.Node) bool { return validInteger(value, 1, 1_000_000) },
		"limit.write.window":                  func(value *yaml.Node) bool { return validInteger(value, 1, 86_400) },
		"limit.health.requests":               func(value *yaml.Node) bool { return validInteger(value, 1, 1_000_000) },
		"limit.health.window":                 func(value *yaml.Node) bool { return validInteger(value, 1, 86_400) },
		"limit.strict.requests":               func(value *yaml.Node) bool { return validInteger(value, 1, 1_000_000) },
		"limit.strict.window":                 func(value *yaml.Node) bool { return validInteger(value, 1, 86_400) },
		"limit.auth_failures.requests":        func(value *yaml.Node) bool { return validInteger(value, 1, 1_000_000) },
		"limit.auth_failures.window":          func(value *yaml.Node) bool { return validInteger(value, 1, 86_400) },
		"limit.auth_failures.prefix_requests": func(value *yaml.Node) bool { return validInteger(value, 1, 1_000_000) },
		"limit.auth_failures.global_requests": func(value *yaml.Node) bool { return validInteger(value, 1, 1_000_000) },
		"limit.global_burst":                  func(value *yaml.Node) bool { return validInteger(value, 1, 1_000_000) },
		"limit.max_body_size": func(value *yaml.Node) bool {
			size, err := parseSizeBytes(value.Value)
			return value.Kind == yaml.ScalarNode && value.Tag == "!!str" && err == nil && size > 0
		},
		"limit.read_timeout": func(value *yaml.Node) bool {
			duration, err := time.ParseDuration(value.Value)
			return value.Kind == yaml.ScalarNode && value.Tag == "!!str" && err == nil && duration > 0
		},
		"limit.write_timeout": func(value *yaml.Node) bool {
			duration, err := time.ParseDuration(value.Value)
			return value.Kind == yaml.ScalarNode && value.Tag == "!!str" && err == nil && duration > 0
		},
		"limit.idle_timeout": func(value *yaml.Node) bool {
			duration, err := time.ParseDuration(value.Value)
			return value.Kind == yaml.ScalarNode && value.Tag == "!!str" && err == nil && duration > 0
		},
		"limit.max_active_requests": func(value *yaml.Node) bool {
			if value.Kind != yaml.ScalarNode || value.Tag != "!!int" {
				return false
			}
			limit, err := strconv.Atoi(value.Value)
			return err == nil && limit >= 1 && limit <= 65536
		},
		"server.limits.max_body_size": func(value *yaml.Node) bool {
			size, err := parseSizeBytes(value.Value)
			return value.Kind == yaml.ScalarNode && value.Tag == "!!str" && err == nil && size > 0
		},
		"server.limits.read_timeout": func(value *yaml.Node) bool {
			duration, err := time.ParseDuration(value.Value)
			return value.Kind == yaml.ScalarNode && value.Tag == "!!str" && err == nil && duration > 0
		},
		"server.limits.write_timeout": func(value *yaml.Node) bool {
			duration, err := time.ParseDuration(value.Value)
			return value.Kind == yaml.ScalarNode && value.Tag == "!!str" && err == nil && duration > 0
		},
		"server.limits.idle_timeout": func(value *yaml.Node) bool {
			duration, err := time.ParseDuration(value.Value)
			return value.Kind == yaml.ScalarNode && value.Tag == "!!str" && err == nil && duration > 0
		},
		"server.limits.max_active_requests": func(value *yaml.Node) bool {
			if value.Kind != yaml.ScalarNode || value.Tag != "!!int" {
				return false
			}
			limit, err := strconv.Atoi(value.Value)
			return err == nil && limit >= 1 && limit <= 65536
		},
	}
	for path, check := range checks {
		value := configPathValue(node, path)
		if value == nil || check(value) {
			continue
		}
		file := configWinnerSource(winners, path)
		if file == "" {
			file = "configuration"
		}
		warnInvalidConfigValue(file, configNodeLine(value), path, "invalid request limit; using the next lower configuration layer")
		removeConfigPath(node, path)
	}
}

func warnInvalidConfigValue(file string, line int, key, reason string) {
	slog.Warn("invalid configuration value; using default", "file", file, "line", line, "key", key, "reason", reason)
}

func mergeConfigNodes(dst, src *yaml.Node, path, file string, winners map[string]string) {
	if len(dst.Content) == 0 || len(src.Content) == 0 {
		return
	}
	dm, sm := dst.Content[0], src.Content[0]
	if dm.Kind != yaml.MappingNode || sm.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(sm.Content); i += 2 {
		key, value := sm.Content[i], sm.Content[i+1]
		full := key.Value
		if path != "" {
			full = path + "." + key.Value
		}
		if configValueIsUnset(value, full) {
			continue
		}
		found := -1
		for j := 0; j+1 < len(dm.Content); j += 2 {
			if dm.Content[j].Value == key.Value {
				found = j
				break
			}
		}
		if found < 0 {
			dm.Content = append(dm.Content, key, value)
			markConfigWinners(value, full, file, winners)
			continue
		}
		old := dm.Content[found+1]
		if filepath.Base(file) == "secrets.yml" && strings.HasPrefix(full, "proxy.chains.") && strings.HasSuffix(full, ".hops") && old.Kind == yaml.SequenceNode && value.Kind == yaml.SequenceNode {
			for index, secretHop := range value.Content {
				if index >= len(old.Content) {
					break
				}
				mergeMapping(old.Content[index], secretHop)
			}
			markConfigWinners(value, full, file, winners)
			continue
		}
		if old.Kind == yaml.MappingNode && value.Kind == yaml.MappingNode {
			mergeConfigNodes(&yaml.Node{Content: []*yaml.Node{old}}, &yaml.Node{Content: []*yaml.Node{value}}, full, file, winners)
			continue
		}
		dm.Content[found+1] = value
		markConfigWinners(value, full, file, winners)
	}
}

func configValueIsUnset(value *yaml.Node, path string) bool {
	if value == nil || value.Tag == "!!null" {
		return true
	}
	if path == "server.tor.contact_email" {
		return false
	}
	switch value.Kind {
	case yaml.ScalarNode:
		return value.Tag == "!!str" && value.Value == ""
	case yaml.SequenceNode, yaml.MappingNode:
		return len(value.Content) == 0
	default:
		return false
	}
}

func markConfigWinners(node *yaml.Node, path, file string, winners map[string]string) {
	if path != "" {
		winners[path] = file
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			next := key
			if path != "" {
				next = path + "." + key
			}
			markConfigWinners(node.Content[i+1], next, file, winners)
		}
		return
	}
	if node.Kind == yaml.SequenceNode {
		for index, value := range node.Content {
			markConfigWinners(value, fmt.Sprintf("%s.%d", path, index), file, winners)
		}
		return
	}
}

func configWinnerSource(winners map[string]string, path string) string {
	if source := winners[path]; source != "" {
		return source
	}
	canonical := canonicalConfigPath(path)
	for candidate, source := range winners {
		if source != "" && canonicalConfigPath(candidate) == canonical {
			return source
		}
	}
	return ""
}

func configNodeLine(node *yaml.Node) int {
	if node == nil {
		return 0
	}
	if node.Line > 0 {
		return node.Line
	}
	for _, child := range node.Content {
		if line := configNodeLine(child); line > 0 {
			return line
		}
	}
	return 0
}

func recordConfigSources(node *yaml.Node, path, file string, winners map[string]string, _ bool) error {
	if len(node.Content) == 0 {
		return nil
	}
	markConfigWinners(node.Content[0], path, file, winners)
	return nil
}

func configuredDirectoryValue(winners map[string]string, key, value string) string {
	if winners[key] == "" {
		return ""
	}
	return value
}

// applyTorOverlay folds the root-level `tor:` overlay (AI.md PART 12 "Tor
// Hidden Service Configuration") into Server.Tor. Overlay values win only
// when set — an empty onion_address or contact_email never clears an
// operator-provided server.tor value.
func (c *ServerConfig) applyTorOverlay() {
	if c.TorOverlay.OnionAddress != "" {
		c.Server.Tor.OnionAddress = c.TorOverlay.OnionAddress
	}
	if c.TorOverlay.ContactEmail != "" {
		c.Server.Tor.ContactEmail = c.TorOverlay.ContactEmail
	}
}

// SaveServerConfigToFile writes the current server configuration with comments.
// Comments are placed ABOVE each setting, never inline
func (c *ServerConfig) SaveServerConfigToFile(path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	desired, err := configNodeFromServer(c)
	if err != nil {
		return err
	}
	secretsPath := filepath.Join(filepath.Dir(path), "secrets.yml")
	if c.loadedConfig == nil {
		return c.writeInitialConfiguration(path, desired)
	}
	return c.persistConfigurationChanges(path, desired, secretsPath)
}

func (c *ServerConfig) writeInitialConfiguration(path string, desired *yaml.Node) error {
	generated := emptyConfigNode()
	extractConfigSecrets(desired, generated)
	secretsPath := filepath.Join(filepath.Dir(path), "secrets.yml")
	if existing, err := yamlNodeFromConfig(secretsPath); err == nil {
		mergeConfigNodes(generated, existing, "", secretsPath, make(map[string]string))
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read existing secrets file: %w", err)
	}
	if len(generated.Content[0].Content) > 0 {
		if err := writeYAMLAtomic(secretsPath, generated, ".secrets.yml-*"); err != nil {
			return err
		}
	}
	base := emptyConfigNode()
	base.HeadComment = serverConfigHeader
	defaults, err := configNodeFromServer(DefaultServerConfig())
	if err != nil {
		return fmt.Errorf("encode built-in configuration defaults: %w", err)
	}
	changes := make(map[string]*yaml.Node)
	collectConfigChanges(defaults, desired, "", changes)
	for key, value := range changes {
		if configSecretPath(key) || (value != nil && configSecretURLPath(key, value)) || c.runtimeOverrides[key] {
			continue
		}
		if value != nil {
			setConfigPath(base, key, cloneYAMLNode(value))
		}
	}
	var contents strings.Builder
	encoder := yaml.NewEncoder(&contents)
	encoder.SetIndent(2)
	if err := encoder.Encode(base); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	if err := writeTextAtomic(path, contents.String(), ".server.yml-*"); err != nil {
		return err
	}
	return nil
}

func (c *ServerConfig) persistConfigurationChanges(path string, desired *yaml.Node, secretsPath string) error {
	changes := make(map[string]*yaml.Node)
	collectConfigChanges(c.loadedConfig, desired, "", changes)
	for _, key := range c.generatedSecretPaths {
		if !configSecretPath(key) {
			continue
		}
		if value := configPathValue(desired, key); value != nil && value.Kind == yaml.ScalarNode && strings.TrimSpace(value.Value) != "" {
			changes[key] = value
		}
	}
	if len(changes) == 0 {
		return nil
	}
	files := make(map[string]*yaml.Node)
	getFileNode := func(target string) (*yaml.Node, error) {
		if node := files[target]; node != nil {
			return node, nil
		}
		node, err := yamlNodeFromConfig(target)
		if errors.Is(err, os.ErrNotExist) {
			if target != secretsPath && target != path {
				return nil, fmt.Errorf("configuration source %s no longer exists; refusing to write the changed value elsewhere", target)
			}
			node = emptyConfigNode()
		} else if err != nil {
			return nil, fmt.Errorf("read configuration source %s: %w", target, err)
		}
		files[target] = node
		return node, nil
	}
	for key, value := range changes {
		if c.runtimeOverrides[key] {
			continue
		}
		if isProxyHopsConfigPath(key) {
			mainValue, secretValue := splitProxyHopSecrets(value)
			mainTarget := proxyHopsConfigTarget(c.configWinners, key, path)
			mainNode, err := getFileNode(mainTarget)
			if err != nil {
				return err
			}
			if mainValue == nil {
				removeConfigPath(mainNode, key)
			} else {
				replaceConfigPath(mainNode, key, mainValue)
			}
			if secretValue == nil {
				if _, statErr := os.Stat(secretsPath); statErr == nil {
					secretNode, err := getFileNode(secretsPath)
					if err != nil {
						return fmt.Errorf("read secrets source %s: %w", secretsPath, err)
					}
					removeConfigPath(secretNode, key)
				}
			} else {
				secretNode, err := getFileNode(secretsPath)
				if err != nil {
					return fmt.Errorf("read secrets source %s: %w", secretsPath, err)
				}
				replaceConfigPath(secretNode, key, secretValue)
			}
			continue
		}
		target := c.configWinners[key]
		if target == "" {
			target = path
		}
		if configSecretPath(key) || (value != nil && configSecretURLPath(key, value)) {
			target = secretsPath
		}
		node, err := getFileNode(target)
		if err != nil {
			return err
		}
		if value == nil {
			removeConfigPath(node, key)
		} else {
			replaceConfigPath(node, key, value)
		}
	}
	filePaths := make([]string, 0, len(files))
	for target := range files {
		filePaths = append(filePaths, target)
	}
	sort.Strings(filePaths)
	for _, target := range filePaths {
		node := files[target]
		if target == path {
			if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
				node.HeadComment = serverConfigHeader
			}
		}
		if err := writeYAMLAtomic(target, node, ".server-config.yml-*"); err != nil {
			return fmt.Errorf("write configuration source %s: %w", target, err)
		}
		configSourceSnapshots.Store(target, cloneYAMLNode(node))
	}
	for key := range changes {
		if c.runtimeOverrides[key] {
			continue
		}
		target := c.configWinners[key]
		if isProxyHopsConfigPath(key) {
			target = proxyHopsConfigTarget(c.configWinners, key, path)
		}
		if target == "" {
			target = path
		}
		if value := changes[key]; configSecretPath(key) || (value != nil && configSecretURLPath(key, value)) {
			target = secretsPath
		}
		c.configWinners[key] = target
	}
	c.loadedConfig = cloneYAMLNode(desired)
	return nil
}

func isProxyHopsConfigPath(path string) bool {
	parts := strings.Split(path, ".")
	return len(parts) == 4 && parts[0] == "proxy" && parts[1] == "chains" && parts[2] != "" && parts[3] == "hops"
}

func proxyHopsConfigTarget(winners map[string]string, path, fallback string) string {
	indices := make([]int, 0)
	for key := range winners {
		if !strings.HasPrefix(key, path+".") || !strings.HasSuffix(key, ".address") {
			continue
		}
		indexText := strings.TrimSuffix(strings.TrimPrefix(key, path+"."), ".address")
		index, err := strconv.Atoi(indexText)
		if err == nil && index >= 0 {
			indices = append(indices, index)
		}
	}
	if len(indices) > 0 {
		sort.Ints(indices)
		if source := winners[fmt.Sprintf("%s.%d.address", path, indices[0])]; source != "" {
			return source
		}
	}
	if source := winners[path]; source != "" && source != filepath.Join(filepath.Dir(fallback), "secrets.yml") {
		return source
	}
	return fallback
}

func splitProxyHopSecrets(value *yaml.Node) (*yaml.Node, *yaml.Node) {
	if value == nil {
		return nil, nil
	}
	main := cloneYAMLNode(value)
	if value.Kind != yaml.SequenceNode {
		return main, nil
	}
	secrets := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	found := false
	for index, hop := range main.Content {
		secretHop := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if hop.Kind == yaml.MappingNode {
			for _, key := range []string{"username", "password"} {
				if credential := mappingValue(hop, key); credential != nil {
					secretHop.Content = append(secretHop.Content, cloneYAMLNode(scalarKey(key)), cloneYAMLNode(credential))
					removeMappingKey(hop, key)
					found = true
				}
			}
		}
		secrets.Content = append(secrets.Content, secretHop)
		main.Content[index] = hop
	}
	if !found {
		return main, nil
	}
	return main, secrets
}

func replaceConfigPath(document *yaml.Node, dottedPath string, value *yaml.Node) {
	current := configPathValue(document, dottedPath)
	if current == nil {
		setConfigPath(document, dottedPath, value)
		return
	}
	replacement := cloneYAMLNode(value)
	replacement.HeadComment = current.HeadComment
	replacement.LineComment = current.LineComment
	replacement.FootComment = current.FootComment
	replacement.Style = current.Style
	*current = *replacement
}

func collectConfigChanges(previous, desired *yaml.Node, path string, changes map[string]*yaml.Node) {
	previousRoot, desiredRoot := configYAMLRoot(previous), configYAMLRoot(desired)
	if previousRoot == nil && desiredRoot == nil {
		return
	}
	if previousRoot == nil || desiredRoot == nil {
		changes[path] = desiredRoot
		return
	}
	if previousRoot.Kind == yaml.MappingNode && desiredRoot.Kind == yaml.MappingNode {
		keys := make(map[string]struct{})
		for index := 0; index+1 < len(previousRoot.Content); index += 2 {
			keys[previousRoot.Content[index].Value] = struct{}{}
		}
		for index := 0; index+1 < len(desiredRoot.Content); index += 2 {
			keys[desiredRoot.Content[index].Value] = struct{}{}
		}
		ordered := make([]string, 0, len(keys))
		for key := range keys {
			ordered = append(ordered, key)
		}
		sort.Strings(ordered)
		for _, key := range ordered {
			full := key
			if path != "" {
				full = path + "." + key
			}
			collectConfigChanges(mappingValue(previousRoot, key), mappingValue(desiredRoot, key), full, changes)
		}
		return
	}
	previousBytes, _ := yaml.Marshal(previousRoot)
	desiredBytes, _ := yaml.Marshal(desiredRoot)
	if bytes.Equal(previousBytes, desiredBytes) {
		return
	}
	if desiredRoot == nil {
		changes[path] = nil
		return
	}
	changes[path] = desiredRoot
}

func writeYAMLAtomic(path string, node *yaml.Node, pattern string) error {
	var contents strings.Builder
	encoder := yaml.NewEncoder(&contents)
	encoder.SetIndent(2)
	if err := encoder.Encode(node); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	return writeTextAtomic(path, contents.String(), pattern)
}

func writeTextAtomic(path, contents, pattern string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("failed to clean temporary config file", "err", err)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(contents); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func extractConfigSecrets(mainNode, secretNode *yaml.Node) {
	mainRoot, secretRoot := configYAMLRoot(mainNode), configYAMLRoot(secretNode)
	if mainRoot == nil || secretRoot == nil {
		return
	}
	var walk func(*yaml.Node, string, *yaml.Node) bool
	walk = func(current *yaml.Node, prefix string, secret *yaml.Node) bool {
		if current.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(current.Content); {
				key, value := current.Content[i], current.Content[i+1]
				path := key.Value
				if prefix != "" {
					path = prefix + "." + path
				}
				if configSecretPath(path) || configSecretURLPath(path, value) {
					secret.Content = append(secret.Content, cloneYAMLNode(key), cloneYAMLNode(value))
					current.Content = append(current.Content[:i], current.Content[i+2:]...)
					continue
				}
				child := &yaml.Node{Kind: value.Kind, Tag: value.Tag}
				if walk(value, path, child) {
					mergeSecretMapping(secret, key, child)
				}
				i += 2
			}
			return len(secret.Content) > 0
		}
		if current.Kind == yaml.SequenceNode {
			found := false
			secret.Kind, secret.Tag = yaml.SequenceNode, "!!seq"
			for index, item := range current.Content {
				child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				if item.Kind == yaml.MappingNode && walk(item, fmt.Sprintf("%s.%d", prefix, index), child) {
					found = true
				}
				secret.Content = append(secret.Content, child)
			}
			return found
		}
		return false
	}
	walk(mainRoot, "", secretRoot)
}

func configYAMLRoot(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil
		}
		return node.Content[0]
	}
	return node
}

func mergeSecretMapping(target *yaml.Node, key, child *yaml.Node) {
	for index := 0; index+1 < len(target.Content); index += 2 {
		if target.Content[index].Value == key.Value {
			mergeSecretNode(target.Content[index+1], child)
			return
		}
	}
	target.Content = append(target.Content, cloneYAMLNode(key), child)
}

func mergeSecretNode(target, source *yaml.Node) {
	if target == nil || source == nil {
		return
	}
	if target.Kind == yaml.SequenceNode && source.Kind == yaml.SequenceNode {
		for index, item := range source.Content {
			if index >= len(target.Content) {
				target.Content = append(target.Content, cloneYAMLNode(item))
				continue
			}
			mergeSecretNode(target.Content[index], item)
		}
		return
	}
	if target.Kind != yaml.MappingNode || source.Kind != yaml.MappingNode {
		*target = *cloneYAMLNode(source)
		return
	}
	for index := 0; index+1 < len(source.Content); index += 2 {
		key, value := source.Content[index], source.Content[index+1]
		if existing := mappingValue(target, key.Value); existing != nil {
			mergeSecretNode(existing, value)
		} else {
			target.Content = append(target.Content, cloneYAMLNode(key), cloneYAMLNode(value))
		}
	}
}

func hasConfigSecrets(node *yaml.Node) bool {
	if node == nil || len(node.Content) == 0 {
		return false
	}
	var walk func(*yaml.Node, string) bool
	walk = func(current *yaml.Node, prefix string) bool {
		if current.Kind == yaml.MappingNode {
			for index := 0; index+1 < len(current.Content); index += 2 {
				key, value := current.Content[index], current.Content[index+1]
				path := key.Value
				if prefix != "" {
					path = prefix + "." + path
				}
				if configSecretPath(path) || configSecretURLPath(path, value) || walk(value, path) {
					return true
				}
			}
			return false
		}
		if current.Kind == yaml.SequenceNode {
			for index, value := range current.Content {
				if walk(value, fmt.Sprintf("%s.%d", prefix, index)) {
					return true
				}
			}
		}
		return false
	}
	return walk(node.Content[0], "")
}

func configPathPresent(document *yaml.Node, dottedPath string) bool {
	return configPathValue(document, dottedPath) != nil
}

func sanitizeInvalidPrivacyConfigValues(root *yaml.Node, winners map[string]string, source string) []ValidationWarning {
	var warnings []ValidationWarning
	removeInvalid := func(path string, valid func(*yaml.Node) bool) {
		value := configPathValue(root, path)
		if value == nil || valid(value) {
			return
		}
		warnings = append(warnings, ValidationWarning{Field: path, Message: "Invalid privacy value; using the next configuration layer or default", Source: source, Line: value.Line})
		removeConfigPath(root, path)
		delete(winners, path)
	}
	textLength := func(max int) func(*yaml.Node) bool {
		return func(node *yaml.Node) bool {
			return node.Kind == yaml.ScalarNode && utf8.RuneCountInString(node.Value) <= max
		}
	}
	for _, field := range []struct {
		path string
		max  int
	}{
		{"privacy.consent.message", 2000},
		{"privacy.consent.message_if_sold", 2000},
		{"privacy.consent.buttons_decline", 40},
		{"privacy.consent.buttons_accept", 40},
		{"privacy.consent.preferences_text", 40},
		{"privacy.consent.policy_text", 80},
	} {
		removeInvalid(field.path, textLength(field.max))
	}
	removeInvalid("privacy.retention.period", func(node *yaml.Node) bool {
		if node.Kind == yaml.ScalarNode {
			return node.Tag == "!!str" && utf8.RuneCountInString(node.Value) <= 2000
		}
		if node.Kind != yaml.MappingNode {
			return false
		}
		for index := 0; index+1 < len(node.Content); index += 2 {
			value := node.Content[index+1]
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" || utf8.RuneCountInString(value.Value) > 2000 {
				return false
			}
		}
		return true
	})
	removeInvalid("privacy.consent.policy_version", func(node *yaml.Node) bool {
		if node.Kind != yaml.ScalarNode || len(node.Value) < 1 || len(node.Value) > 32 {
			return false
		}
		for _, char := range node.Value {
			validCharacter := char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || strings.ContainsRune("._-", char)
			if !validCharacter {
				return false
			}
		}
		return true
	})
	removeInvalid("privacy.consent.policy_url", validPrivacyPolicyURL)
	sharing := configPathValue(root, "privacy.data.sharing")
	if sharing != nil && sharing.Kind == yaml.SequenceNode {
		if len(sharing.Content) > 20 {
			warnings = append(warnings, ValidationWarning{Field: "privacy.data.sharing", Message: "More than 20 privacy sharing entries; using the next configuration layer or default", Source: source, Line: sharing.Line})
			removeConfigPath(root, "privacy.data.sharing")
			delete(winners, "privacy.data.sharing")
		} else {
			for index, item := range sharing.Content {
				for _, field := range []string{"data", "when", "condition"} {
					value := mappingValue(item, field)
					if value != nil && !textLength(500)(value) {
						path := fmt.Sprintf("privacy.data.sharing[%d].%s", index, field)
						warnings = append(warnings, ValidationWarning{Field: path, Message: "Invalid privacy value; using the next configuration layer or default", Source: source, Line: value.Line})
						removeMappingValue(item, field)
					}
				}
			}
		}
	}
	services := configPathValue(root, "privacy.third_party.services")
	if services != nil && services.Kind == yaml.SequenceNode {
		if len(services.Content) > 50 {
			warnings = append(warnings, ValidationWarning{Field: "privacy.third_party.services", Message: "More than 50 third-party services; using the next configuration layer or default", Source: source, Line: services.Line})
			removeConfigPath(root, "privacy.third_party.services")
			delete(winners, "privacy.third_party.services")
		} else {
			for index := range services.Content {
				item := services.Content[index]
				for _, field := range []string{"name", "purpose", "data_sent"} {
					path := fmt.Sprintf("privacy.third_party.services[%d].%s", index, field)
					value := mappingValue(item, field)
					if value != nil && !textLength(200)(value) {
						warnings = append(warnings, ValidationWarning{Field: path, Message: "Invalid privacy value; using the next configuration layer or default", Source: source, Line: value.Line})
						removeMappingValue(item, field)
					}
				}
				value := mappingValue(item, "policy_url")
				if value != nil && !validHTTPSPrivacyURL(value) {
					path := fmt.Sprintf("privacy.third_party.services[%d].policy_url", index)
					warnings = append(warnings, ValidationWarning{Field: path, Message: "Invalid privacy value; using the next configuration layer or default", Source: source, Line: value.Line})
					removeMappingValue(item, "policy_url")
				}
			}
		}
	}
	return warnings
}

func validPrivacyPolicyURL(node *yaml.Node) bool {
	if node.Kind != yaml.ScalarNode {
		return false
	}
	value := strings.TrimSpace(node.Value)
	if strings.HasPrefix(value, "/") {
		return !strings.HasPrefix(value, "//")
	}
	parsed, err := url.Parse(value)
	return err == nil && strings.EqualFold(parsed.Scheme, "https") && parsed.Host != ""
}

func validHTTPSPrivacyURL(node *yaml.Node) bool {
	if node.Kind != yaml.ScalarNode {
		return false
	}
	parsed, err := url.Parse(strings.TrimSpace(node.Value))
	return err == nil && strings.EqualFold(parsed.Scheme, "https") && parsed.Host != ""
}

func removeMappingValue(node *yaml.Node, key string) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			return
		}
	}
}

func normalizeBackupRetentionNode(root *yaml.Node) []ValidationWarning {
	fields := []struct {
		path       string
		fallback   int
		allowFalse bool
	}{
		{path: "server.backup.retention.max_backups", fallback: 1},
		{path: "server.backup.retention.keep_weekly", allowFalse: true},
		{path: "server.backup.retention.keep_monthly", allowFalse: true},
		{path: "server.backup.retention.keep_yearly", allowFalse: true},
	}
	var warnings []ValidationWarning
	for _, field := range fields {
		node := configPathValue(root, field.path)
		if node == nil {
			continue
		}
		if node.Kind == yaml.ScalarNode && node.Tag == "!!bool" && strings.EqualFold(node.Value, "false") && field.allowFalse {
			setYAMLInteger(node, 0)
			continue
		}
		if node.Kind == yaml.ScalarNode && field.allowFalse {
			switch strings.ToLower(strings.TrimSpace(node.Value)) {
			case "0", "false", "no", "none", "disable", "disabled", "off":
				setYAMLInteger(node, 0)
				continue
			}
		}
		_, err := strconv.Atoi(strings.TrimSpace(node.Value))
		if node.Kind == yaml.ScalarNode && err == nil {
			continue
		}
		warnings = append(warnings, ValidationWarning{
			Field:   field.path,
			Message: fmt.Sprintf("Invalid retention value, using default %d", field.fallback),
			Default: field.fallback,
		})
		setYAMLInteger(node, field.fallback)
	}
	return warnings
}

func setYAMLInteger(node *yaml.Node, value int) {
	node.Kind = yaml.ScalarNode
	node.Tag = "!!int"
	node.Value = strconv.Itoa(value)
	node.Style = 0
}

func configPathValue(document *yaml.Node, dottedPath string) *yaml.Node {
	if document == nil || len(document.Content) == 0 {
		return nil
	}
	current := configYAMLRoot(document)
	for _, part := range strings.Split(dottedPath, ".") {
		current = mappingValue(current, part)
		if current == nil {
			return nil
		}
	}
	return current
}

func configSecretPath(path string) bool {
	switch path {
	case "server.token", "server.security.encryption_key", "server.security.encryption_key_version", "server.notifications.email.smtp.password", "server.cache.password", "server.pages.contact.captcha_secret_key", "server.ssl.letsencrypt.dns_credentials", "server.backup.encryption_password", "server.metrics.auth.tokens", "search.safe.google_safe_browsing_api_key", "search.safe.phishtank_api_key", "search.widgets.tracking.api_key":
		return true
	case "security.encryption_key", "security.encryption_key_version", "notify.email.smtp_password", "cache.password", "db.password", "db.token", "page.contact.captcha_secret_key", "ssl.letsencrypt.dns_credentials", "backup.encryption.password", "metrics.prometheus.token", "metrics.grafana.token", "metrics.loki.token.pull", "metrics.loki.token.push", "metrics.loki.username", "metrics.loki.password":
		return true
	}
	parts := strings.Split(path, ".")
	if len(parts) >= 3 && parts[0] == "contact" && strings.Contains(parts[len(parts)-1], "webhooks_") {
		return true
	}
	if len(parts) >= 4 && parts[0] == "server" && parts[1] == "contact" && parts[3] == "webhooks" {
		return true
	}
	if strings.HasPrefix(path, "server.metrics.auth.tokens.") {
		return true
	}
	if strings.HasPrefix(path, "server.logs.remote.loki.auth.") {
		return true
	}
	if len(parts) >= 6 && parts[0] == "server" && parts[1] == "proxy_chains" {
		for index, part := range parts[2:] {
			if part == "hops" && index+3 < len(parts) {
				return parts[len(parts)-1] == "username" || parts[len(parts)-1] == "password"
			}
		}
	}
	if len(parts) >= 6 && parts[0] == "proxy" && parts[1] == "chains" {
		for index, part := range parts[2:] {
			if part == "hops" && index+4 < len(parts) {
				if _, err := strconv.Atoi(parts[index+3]); err != nil {
					return false
				}
				return parts[len(parts)-1] == "username" || parts[len(parts)-1] == "password"
			}
		}
	}
	return strings.HasSuffix(path, ".client_secret") || strings.HasSuffix(path, ".bind_password") || strings.HasSuffix(path, "._secret")
}

func validateSOCKS5ProxyChain(chain SOCKS5ProxyChainConfig) error {
	if len(chain.Hops) == 0 {
		return fmt.Errorf("must contain at least one hop")
	}
	for index, hop := range chain.Hops {
		address := strings.TrimSpace(hop.Address)
		if address == "" || strings.ContainsAny(address, " \t\r\n/@?#") {
			return fmt.Errorf("hop %d address must be a host:port pair", index+1)
		}
		host, portText, err := net.SplitHostPort(address)
		if err != nil || host == "" {
			return fmt.Errorf("hop %d address must be a host:port pair", index+1)
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("hop %d port must be between 1 and 65535", index+1)
		}
		if (hop.Username == "") != (hop.Password == "") {
			return fmt.Errorf("hop %d requires both username and password", index+1)
		}
		if len(hop.Username) > 255 || len(hop.Password) > 255 {
			return fmt.Errorf("hop %d credentials exceed 255 bytes", index+1)
		}
	}
	return nil
}

func configSecretURLPath(path string, value *yaml.Node) bool {
	if (path != "db.url" && path != "cache.url" && path != "server.cache.url") || value == nil || value.Kind != yaml.ScalarNode {
		return false
	}
	if strings.HasPrefix(strings.ToLower(value.Value), "unix://") {
		unixPath := value.Value[len("unix://"):]
		if delimiter := strings.LastIndex(unixPath, "@"); delimiter >= 0 {
			userinfo := unixPath[:delimiter]
			if _, password, hasSeparator := strings.Cut(userinfo, ":"); hasSeparator {
				return strings.TrimSpace(password) != ""
			}
			return strings.TrimSpace(userinfo) != ""
		}
		return false
	}
	parsed, err := url.Parse(value.Value)
	if err != nil {
		return false
	}
	if parsed.User != nil {
		username := parsed.User.Username()
		password, hasPassword := parsed.User.Password()
		if username != "" || hasPassword && password != "" {
			return true
		}
	}
	for key, values := range parsed.Query() {
		switch strings.ToLower(key) {
		case "password", "pwd", "token", "authtoken":
			for _, secret := range values {
				if strings.TrimSpace(secret) != "" {
					return true
				}
			}
		}
	}
	return false
}

func appendUnique(paths []string, value string) []string {
	for _, existing := range paths {
		if existing == value {
			return paths
		}
	}
	return append(paths, value)
}

func trackMissingWebhookSecrets(document *yaml.Node, generatedPaths *[]string) {
	contact := configPathValue(document, "contact")
	canonical := contact != nil
	if contact == nil {
		contact = configPathValue(document, "server.contact")
	}
	if contact == nil || contact.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(contact.Content); index += 2 {
		roleName := contact.Content[index].Value
		role := contact.Content[index+1]
		for _, transport := range []string{"telegram", "discord", "slack", "generic"} {
			name := "webhooks_" + transport
			value := mappingValue(role, name)
			secretName := name + "_secret"
			secretValue := mappingValue(role, secretName)
			if !canonical {
				webhooks := mappingValue(role, "webhooks")
				if webhooks == nil || webhooks.Kind != yaml.MappingNode {
					continue
				}
				name = transport
				value = mappingValue(webhooks, name)
				secretName = name + "_secret"
				secretValue = mappingValue(webhooks, secretName)
			}
			if value == nil || value.Kind != yaml.ScalarNode || strings.TrimSpace(value.Value) == "" {
				continue
			}
			if secretValue == nil || secretValue.Kind != yaml.ScalarNode || strings.TrimSpace(secretValue.Value) == "" {
				if canonical {
					*generatedPaths = appendUnique(*generatedPaths, "contact."+roleName+".webhooks_"+transport+"_secret")
				} else {
					*generatedPaths = appendUnique(*generatedPaths, "server.contact."+roleName+".webhooks."+secretName)
				}
			}
		}
	}
}

func cloneYAMLNode(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}
	copy := *node
	copy.Content = make([]*yaml.Node, len(node.Content))
	for index, child := range node.Content {
		copy.Content[index] = cloneYAMLNode(child)
	}
	return &copy
}

// addConfigComments adds comments to configuration node
// Per AI.md config-rules.md: Comments ABOVE the setting, never inline
func addConfigComments(node *yaml.Node) {
	root := configYAMLRoot(node)
	if root == nil {
		return
	}
	if root.Kind != yaml.MappingNode {
		return
	}

	// Section comments (key → comment)
	sectionComments := map[string]string{
		"server":  "Server configuration",
		"search":  "Search settings and behavior",
		"engines": "Search engine configurations",
		"data":    "External security database sources",
	}

	// Subsection comments under server
	serverSubComments := map[string]string{
		"title":            "Server title displayed in UI",
		"description":      "Server description/tagline",
		"port":             "HTTP listen port (first-run default: random 64000-64999; application container: 80)",
		"https_port":       "HTTPS port for dual-port mode (optional)",
		"address":          "Listen address ([::]  for all interfaces)",
		"mode":             "Application mode: production, development, or debug",
		"secret_key":       "Secret key for session encryption (auto-generated)",
		"baseurl":          "URL path prefix for all routes (default: / )",
		"ssl":              "SSL/TLS configuration",
		"token":            "Operator bearer token (server.token). Auto-generated on first run.",
		"branding":         "Branding and appearance",
		"rate_limit":       "Rate limiting configuration",
		"logs":             "Logging configuration",
		"tor":              "Tor hidden service settings",
		"notifications":    "WebUI toast and email/SMTP notification settings",
		"security":         "Security settings",
		"auth":             "External authentication (OIDC/LDAP)",
		"users":            "User management settings",
		"pages":            "Custom pages configuration",
		"web":              "Web settings (robots.txt, security.txt)",
		"scheduler":        "Built-in task scheduler",
		"cache":            "Response caching",
		"geoip":            "GeoIP database settings",
		"metrics":          "Prometheus metrics endpoint",
		"image_proxy":      "Image proxy for privacy",
		"contact":          "Contact form settings",
		"seo":              "SEO and sitemap settings",
		"compression":      "Response compression",
		"limits":           "Request size limits",
		"i18n":             "Internationalization settings",
		"maintenance_mode": "Enable maintenance mode to show maintenance page",
		"backup":           "Backup configuration",
		"compliance":       "Compliance settings (GDPR, etc.)",
		"healthz":          "Healthz endpoint configuration (root alias /healthz)",
		"fqdn":             "Fully qualified domain name (auto-detected from hostname if empty)",
		"api_version":      "API version prefix used in /api/{api_version}/ routes",
		"pidfile":          "PID file: true = default platform path, false = disabled",
		"daemonize":        "Daemonize on start (detach from terminal); false for modern service managers",
		"user":             "System user the binary runs as after privilege drop",
		"group":            "System group the binary runs as after privilege drop",
		"database":         "Database driver and connection settings",
		"maintenance":      "Maintenance mode self-healing configuration",
		"privacy":          "Privacy policy, cookie consent banner, and privacy page content",
		"debug":            "Debug-gated settings (active only with --debug, DEBUG env, or mode: debug)",
	}

	// Subsection comments under security
	securitySubComments := map[string]string{
		"installation_secret": "Per-install random secret (auto-generated). HMAC key for {security_id} and KDF input for PGP key encryption. Never logged.",
		"encryption_key":      "Per-install random AES-256-GCM key (auto-generated). Canonical at-rest encryption key for sensitive server data. Never logged.",
	}

	// Add comments to top-level sections
	for i := 0; i < len(root.Content)-1; i += 2 {
		key := root.Content[i]
		if comment, ok := sectionComments[key.Value]; ok {
			key.HeadComment = comment
		}

		// Add subsection comments for server section
		if key.Value == "server" {
			value := root.Content[i+1]
			if value.Kind == yaml.MappingNode {
				for j := 0; j < len(value.Content)-1; j += 2 {
					subKey := value.Content[j]
					if comment, ok := serverSubComments[subKey.Value]; ok {
						subKey.HeadComment = comment
					}

					// Add subsection comments for the nested security section
					if subKey.Value == "security" {
						secValue := value.Content[j+1]
						if secValue.Kind == yaml.MappingNode {
							for k := 0; k < len(secValue.Content)-1; k += 2 {
								secSubKey := secValue.Content[k]
								if comment, ok := securitySubComments[secSubKey.Value]; ok {
									secSubKey.HeadComment = comment
								}
							}
						}
					}
				}
			}
		}
	}
}

// LoadOrCreateServerConfig loads configuration from file or creates default if not exists
// Per AI.md: If server.yaml found, auto-migrate to server.yml on startup
func LoadOrCreateServerConfig(path string) (*ServerConfig, bool, error) {
	// Check for .yaml → .yml migration per AI.md PART 3
	if strings.HasSuffix(path, ".yml") {
		yamlPath := strings.TrimSuffix(path, ".yml") + ".yaml"
		if _, err := os.Stat(yamlPath); err == nil {
			// .yaml file exists, migrate to .yml
			if err := migrateYamlToYml(yamlPath, path); err != nil {
				return nil, false, fmt.Errorf("failed to migrate %s to %s: %w", yamlPath, path, err)
			}
		}
	}

	// Try to load existing config
	cfg, err := LoadServerConfigFromFile(path)
	if err == nil {
		return cfg, false, nil
	}

	// If file doesn't exist, create default
	if errors.Is(err, os.ErrNotExist) {
		cfg = DefaultServerConfig()
		cfg.firstRun = true
		// Store path for reload
		cfg.configPath = path
		if err := cfg.SaveServerConfigToFile(path); err != nil {
			return nil, false, err
		}
		cfg, err = LoadServerConfigFromFile(path)
		if err != nil {
			return nil, false, err
		}
		return cfg, true, nil
	}

	return nil, false, err
}

// migrateYamlToYml migrates a .yaml config file to .yml format
// Per AI.md PART 3: Auto-migrate .yaml to .yml on startup
func migrateYamlToYml(yamlPath, ymlPath string) error {
	// Read the .yaml file
	data, err := os.ReadFile(yamlPath)
	if err != nil {
		return fmt.Errorf("failed to read yaml file: %w", err)
	}

	// Write to .yml file
	if err := os.WriteFile(ymlPath, data, 0o600); err != nil {
		return fmt.Errorf("failed to write yml file: %w", err)
	}

	// Rename old file to .yaml.bak (don't delete in case of issues)
	backupPath := yamlPath + ".bak"
	if err := os.Rename(yamlPath, backupPath); err != nil {
		// Non-fatal: file was copied successfully
		slog.Debug("Failed to rename legacy config to backup", "path", yamlPath, "error", err)
	}

	return nil
}

// ApplyEnv applies first-run environment values that seed persisted config.
// This function is called only when created==true (first run).
func (c *ServerConfig) ApplyEnv(env *EnvConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Per AI.md PART 5: connection and branding values seed files on first run.
	databaseType := normalizeDatabaseDriver(env.DatabaseType)
	legacyDatabaseDriver := normalizeDatabaseDriver(env.DatabaseDriver)
	if legacyDatabaseDriver != "" {
		if databaseType != "" && databaseType != legacyDatabaseDriver {
			slog.Warn("deprecated DATABASE_DRIVER differs from DB_TYPE; DB_TYPE takes precedence", "env", "DATABASE_DRIVER")
		} else if databaseType == "" {
			slog.Warn("DATABASE_DRIVER is deprecated; use DB_TYPE", "env", "DATABASE_DRIVER")
		}
	}
	separateDatabaseSettingsSet := env.DatabaseHost != "" || env.DatabasePort != "" || env.DatabaseName != "" || env.DatabaseUser != "" || env.DatabasePassword != ""
	if env.DatabaseURL != "" {
		c.Database.URL = env.DatabaseURL
		c.Database.Host = ""
		c.Database.Port = ""
		c.Database.Name = ""
		c.Database.Username = ""
		c.Database.Password = ""
		ignoredDatabaseVars := make([]string, 0, 7)
		for _, variable := range []struct{ name, value string }{
			{"DB_TYPE", env.DatabaseType},
			{"DB_HOST", env.DatabaseHost},
			{"DB_PORT", env.DatabasePort},
			{"DB_NAME", env.DatabaseName},
			{"DB_USER", env.DatabaseUser},
			{"DB_PASSWORD", env.DatabasePassword},
			{"DATABASE_DRIVER", env.DatabaseDriver},
		} {
			if variable.value != "" {
				ignoredDatabaseVars = append(ignoredDatabaseVars, variable.name)
			}
		}
		if len(ignoredDatabaseVars) > 0 {
			slog.Warn("DATABASE_URL is set; ignoring separate database connection variables", "ignored", strings.Join(ignoredDatabaseVars, ", "))
		}
		if driver := databaseDriverForURL(env.DatabaseURL); driver != "" {
			configuredDriver := databaseType
			if configuredDriver == "" {
				configuredDriver = legacyDatabaseDriver
			}
			if driver != "invalid-url" && configuredDriver != "" && configuredDriver != driver {
				slog.Warn("database type does not match DATABASE_URL scheme; using URL scheme", "configured_env", databaseTypeEnvName(env))
			}
			c.Database.Driver = driver
		}
	} else if separateDatabaseSettingsSet || databaseType != "" || legacyDatabaseDriver != "" {
		driver := databaseType
		if driver == "" {
			driver = legacyDatabaseDriver
		}
		host := strings.TrimSpace(env.DatabaseHost)
		if driver == "" {
			if isSQLiteDatabaseHost(host) {
				driver = "sqlite"
			} else {
				slog.Error("DB_TYPE is required for a database hostname in DB_HOST", "env", "DB_TYPE")
				driver = "invalid-url"
				c.Database.URL = "invalid://database-type-required"
				host = ""
			}
		}
		switch driver {
		case "sqlite":
			if host != "" {
				if !isSQLiteDatabaseHost(host) {
					slog.Error("DB_HOST for SQLite must be an absolute path or file URL", "env", "DB_HOST")
					c.Database.URL = "invalid://database-host-rejected"
					c.Database.Driver = "invalid-url"
				} else if strings.HasPrefix(strings.ToLower(host), "file:") {
					c.Database.URL = host
					c.Database.Driver = "sqlite"
				} else {
					c.Database.URL = (&url.URL{Scheme: "file", Path: host}).String()
					c.Database.Driver = "sqlite"
				}
			} else {
				c.Database.Driver = driver
			}
		case "libsql":
			c.Database.Driver = driver
			if host != "" {
				c.Database.URL = "libsql://" + host
			}
		default:
			c.Database.Driver = driver
			c.Database.Host = host
			c.Database.Port = strings.TrimSpace(env.DatabasePort)
			c.Database.Name = env.DatabaseName
			c.Database.Username = env.DatabaseUser
			c.Database.Password = env.DatabasePassword
		}
	}
	if strings.TrimSpace(env.DatabaseToken) != "" {
		activeDriver := c.Database.Driver
		if env.DatabaseURL != "" {
			if driver := databaseDriverForURL(env.DatabaseURL); driver != "" {
				activeDriver = driver
			}
		}
		if normalizeDatabaseDriver(activeDriver) == "libsql" {
			c.Database.Token = strings.TrimSpace(env.DatabaseToken)
		} else {
			slog.Warn("DB_TOKEN applies only to libSQL and was ignored", "env", "DB_TOKEN")
		}
	}
	if env.CacheURL != "" {
		c.Server.Cache.URL = env.CacheURL
		if cacheType := cacheTypeForURL(env.CacheURL); cacheType != "" {
			c.Server.Cache.Type = cacheType
		}
		ignored := make([]string, 0, 6)
		for _, variable := range []struct {
			name  string
			value string
		}{{"CACHE_TYPE", env.CacheType}, {"CACHE_HOST", env.CacheHost}, {"CACHE_PORT", strconv.Itoa(env.CachePort)}, {"CACHE_DB", strconv.Itoa(env.CacheDB)}, {"CACHE_USER", env.CacheUser}, {"CACHE_PASSWORD", env.CachePassword}} {
			set := variable.value != ""
			if variable.name == "CACHE_PORT" {
				set = env.CachePortSet
			}
			if variable.name == "CACHE_DB" {
				set = env.CacheDBSet
			}
			if set {
				ignored = append(ignored, variable.name)
			}
		}
		if len(ignored) > 0 {
			slog.Warn("CACHE_URL is set; ignoring separate cache connection variables", "ignored", strings.Join(ignored, ", "))
		}
	} else if env.CacheType != "" || env.CacheHost != "" || env.CachePortSet || env.CacheDBSet || env.CacheUser != "" || env.CachePassword != "" {
		cacheType := strings.ToLower(strings.TrimSpace(env.CacheType))
		if cacheType == "" && env.CacheHost != "" {
			cacheType = "valkey"
		}
		if cacheType == "" {
			cacheType = "memory"
		}
		switch cacheType {
		case "valkey", "redis", "memory", "none":
			c.Server.Cache.Type = cacheType
		default:
			slog.Warn("invalid cache type environment variable; using memory cache", "config_key", "server.cache.type", "env", "CACHE_TYPE")
			cacheType = "memory"
			c.Server.Cache.Type = cacheType
		}
		if cacheType == "valkey" || cacheType == "redis" {
			c.Server.Cache.URL = ""
			if env.CacheHost != "" {
				c.Server.Cache.Host = env.CacheHost
			}
			c.Server.Cache.Port = env.CachePort
			if c.Server.Cache.Port == 0 {
				c.Server.Cache.Port = 6379
			}
			c.Server.Cache.DB = env.CacheDB
			c.Server.Cache.Username = env.CacheUser
			c.Server.Cache.Password = env.CachePassword
		}
	}
	if env.I2PEnabled != "" {
		c.Server.I2P.Enabled = ParseBoolOrDefault("I2P_ENABLED", env.I2PEnabled, c.Server.I2P.Enabled)
		c.i2pEnabledExplicit = true
	}
	if env.SMTPHost != "" {
		c.Server.Notifications.Email.SMTP.Host = env.SMTPHost
	}
	if env.SMTPPort > 0 {
		c.Server.Notifications.Email.SMTP.Port = env.SMTPPort
	}
	if env.SMTPUsername != "" {
		c.Server.Notifications.Email.SMTP.Username = env.SMTPUsername
	}
	if env.SMTPPassword != "" {
		c.Server.Notifications.Email.SMTP.Password = env.SMTPPassword
	}
	if env.SMTPFromName != "" {
		c.Server.Notifications.Email.From.Name = env.SMTPFromName
	}
	if env.SMTPFromEmail != "" {
		c.Server.Notifications.Email.From.Email = env.SMTPFromEmail
	}
	if env.SMTPTLS != "" {
		c.Server.Notifications.Email.SMTP.TLS = env.SMTPTLS
	}

	// APPLICATION_NAME — application title
	if env.ApplicationName != "" {
		c.Server.Title = env.ApplicationName
		c.Branding.Title = env.ApplicationName
	}

	// APPLICATION_TAGLINE — application description
	if env.ApplicationTagline != "" {
		c.Branding.Tagline = env.ApplicationTagline
	}
}

func normalizeDatabaseDriver(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "sqlite", "sqlite2", "sqlite3":
		return "sqlite"
	case "libsql", "turso":
		return "libsql"
	case "":
		return ""
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

func isSQLiteDatabaseHost(value string) bool {
	value = strings.TrimSpace(value)
	return strings.HasPrefix(strings.ToLower(value), "file:") || filepath.IsAbs(value)
}

func databaseTypeEnvName(env *EnvConfig) string {
	if strings.TrimSpace(env.DatabaseType) != "" {
		return "DB_TYPE"
	}
	return "DATABASE_DRIVER"
}

func databaseDriverForURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "invalid-url"
	}
	switch strings.ToLower(parsed.Scheme) {
	case "libsql", "https":
		return "libsql"
	case "file":
		return "sqlite"
	default:
		if parsed.Scheme == "" {
			if strings.Contains(raw, ";") || strings.Contains(raw, "=") {
				return "invalid-url"
			}
			return "sqlite"
		}
		return "invalid-url"
	}
}

func cacheTypeForURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "valkey", "valkeys", "unix":
		return "valkey"
	case "redis", "rediss":
		return "redis"
	default:
		return ""
	}
}

// ApplyRuntimeEnv applies runtime environment variable overrides to config.
// Per AI.md PART 5: Runtime variables are always checked on every startup.
// NO_COLOR and TERM are checked directly where needed via IsNoColor()/IsDumbTerminal().
// Database and cache connection environment variables are first-run-only.
func (c *ServerConfig) ApplyRuntimeEnv(env *EnvConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runtimeOverrides = make(map[string]bool)
	if env.Port != "" {
		port, httpsPort, err := ParsePortValue(env.Port)
		if err != nil {
			slog.Warn("invalid PORT environment override; keeping configured port", "error", err)
		} else {
			c.Server.Port = port
			c.Server.HTTPSPort = httpsPort
			c.runtimeOverrides["server.port"] = true
		}
	}
	if env.Listen != "" {
		c.Server.Address = env.Listen
		c.runtimeOverrides["server.address"] = true
	}

	// DOMAIN — FQDN override (highest priority for hostname resolution)
	// Per AI.md PART 5: Sets FQDN directly, not just BaseURL
	if env.Domain != "" {
		c.Server.FQDN = env.Domain
		c.runtimeOverrides["server.fqdn"] = true
	}

	// MODE — production (default), development, or debug
	if env.Mode != "" {
		c.Server.Mode = env.GetApplicationMode()
		c.runtimeOverrides["server.mode"] = true
	}
	for _, override := range []struct {
		value, path string
		cliKey      string
		set         func()
	}{
		{env.ConfigDir, "config.dir", "config", func() { c.Config.Dir = env.ConfigDir }},
		{env.DataDir, "data.dir", "data", func() { c.Data.Dir = env.DataDir }},
		{env.CacheDir, "cache.dir", "cache", func() { c.Server.Cache.Dir = env.CacheDir }},
		{env.LogDir, "log.dir", "logs", func() { c.Server.Logs.Dir = env.LogDir }},
		{env.BackupDir, "backup.dir", "backup", func() { c.Server.Backup.Dir = env.BackupDir }},
	} {
		if override.value != "" && !hasDirectoryCLIOverride(override.cliKey) {
			override.set()
			c.runtimeOverrides[override.path] = true
		}
	}
}

// I2PEnabled resolves the configured value or application-container default.
func (c *ServerConfig) I2PEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.i2pEnabledExplicit {
		return c.Server.I2P.Enabled
	}
	return IsRunningInContainer()
}

// generateSecret generates a random secret key.
// A failure of the OS CSPRNG is unrecoverable — panicking is safer than
// returning a zero/partial secret that would silently weaken every derived key.
func generateSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("config: crypto/rand failed generating secret: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func generateBearerToken(prefix string) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	const tokenLength = 32
	result := make([]byte, 0, tokenLength)
	buffer := make([]byte, tokenLength*2)
	for len(result) < tokenLength {
		if _, err := rand.Read(buffer); err != nil {
			panic("config: crypto/rand failed generating bearer token: " + err.Error())
		}
		for _, value := range buffer {
			if value >= 248 {
				continue
			}
			result = append(result, alphabet[int(value)%len(alphabet)])
			if len(result) == tokenLength {
				break
			}
		}
	}
	return prefix + "_" + string(result)
}

// generateBase64Secret generates 32 random bytes, base64-encoded.
// Used for secrets consumed by cryptographic primitives (HMAC keys, KDF input)
// that are conventionally represented as base64 rather than hex.
func generateBase64Secret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("config: crypto/rand failed generating base64 secret: " + err.Error())
	}
	return base64.StdEncoding.EncodeToString(b)
}

// GenerateBase64Secret returns a fresh 32-byte crypto/rand secret,
// base64-encoded — the same material generateBase64Secret produces on first
// run. Exported for `--maintenance secret rotate` (AI.md PART 11 "Secret
// Rotation"), which must produce keys in the identical format.
func GenerateBase64Secret() string {
	return generateBase64Secret()
}

// GetRandomPort returns an unused random port in the 64xxx range
// (64000-64999), checking availability on the wildcard listener address.
func GetRandomPort() int {
	start := randomPortCandidate() - 64000
	for offset := 0; offset < 1000; offset++ {
		port := 64000 + (start+offset)%1000
		listener, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(port)))
		if err != nil {
			continue
		}
		if err := listener.Close(); err != nil {
			continue
		}
		return port
	}
	return randomPortCandidate()
}

func randomPortCandidate() int {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 64000 + int(time.Now().UnixNano()%1000)
	}
	return 64000 + int(binary.LittleEndian.Uint16(b[:]))%1000
}

// ResolvePort resolves port 0 to a random 64xxx port; non-zero ports pass through.
// Containers use explicit port configuration (server.yml); the binary never auto-detects.
func ResolvePort(port int) int {
	if port == 0 {
		return GetRandomPort()
	}
	return port
}

// IsDualPortMode returns true when an HTTPS listener is configured.
func (c *ServerSettings) IsDualPortMode() bool {
	return c.HTTPSPort > 0
}

// GetHTTPPort returns the HTTP port, resolving random if needed
func (c *ServerSettings) GetHTTPPort() int {
	if c.IsDualPortMode() && c.Port == 0 {
		return 0
	}
	return ResolvePort(c.Port)
}

// GetHTTPSPort returns the HTTPS port, resolving random if needed
func (c *ServerSettings) GetHTTPSPort() int {
	if c.HTTPSPort == 0 {
		return 0
	}
	return ResolvePort(c.HTTPSPort)
}

// ParsePortValue accepts a single listen port or an HTTP,HTTPS pair separated by comma or colon.
func ParsePortValue(value string) (int, int, error) {
	value = strings.TrimSpace(value)
	if strings.Contains(value, ",") && strings.Contains(value, ":") {
		return 0, 0, fmt.Errorf("expected one port or an HTTP,HTTPS pair")
	}
	separator := ","
	if strings.Contains(value, ":") {
		separator = ":"
	}
	parts := strings.Split(value, separator)
	if len(parts) == 0 || len(parts) > 2 {
		return 0, 0, fmt.Errorf("expected one port or an HTTP,HTTPS pair")
	}
	first, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if len(parts) == 1 {
		if err != nil || first < 1 || first > 65535 {
			return 0, 0, fmt.Errorf("single port must be between 1 and 65535")
		}
		return first, 0, nil
	}
	firstValue := strings.TrimSpace(parts[0])
	if firstValue == "" {
		return 0, 0, fmt.Errorf("HTTP port or falsey value is required")
	}
	if firstValue == "0" {
		first = 0
	} else if err != nil {
		parsed, parseErr := ParseBool(firstValue, false)
		if parseErr != nil || parsed {
			return 0, 0, fmt.Errorf("HTTP port must be a port or a falsey boolean")
		}
		first = 0
	} else if first < 1 || first > 65535 {
		return 0, 0, fmt.Errorf("HTTP port must be between 1 and 65535")
	}
	second, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil || second < 1 || second > 65535 {
		return 0, 0, fmt.Errorf("HTTPS port must be between 1 and 65535")
	}
	return first, second, nil
}

// GetConfigPath returns the path to the configuration file
func GetConfigPath() string {
	// CONFIG_DIR locates configuration on every startup (AI.md PART 5).
	return filepath.Join(GetConfigDir(), "server.yml")
}

func mergeEarlyConfigFile(root *yaml.Node, path string, winners map[string]string, shadowed map[string]struct{}) error {
	if err := enforceOwnerOnlyFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("secure early config file %s: %w", path, err)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read early config file %s: %w", path, err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		// The full config load reports parse errors after startup reaches step 13.
		return nil
	}
	if len(document.Content) > 0 {
		sourceWinners := make(map[string]string)
		if err := recordConfigSources(&document, "", path, sourceWinners, false); err != nil {
			return err
		}
		runtimeDocument, err := canonicalToRuntimeConfig(&document)
		if err != nil {
			return fmt.Errorf("adapt early configuration file %s: %w", path, err)
		}
		normalizeRuntimeDirectoryPaths(runtimeDocument, sourceWinners, shadowed, path)
		canonicalDocument, err := runtimeToCanonicalConfig(runtimeDocument)
		if err != nil {
			return fmt.Errorf("normalize early configuration file %s: %w", path, err)
		}
		mergeConfigNodes(root, canonicalDocument, "", path, winners)
	}
	return nil
}

func earlyMergedConfig(path string) (*yaml.Node, error) {
	root := &yaml.Node{
		Kind: yaml.DocumentNode,
		Content: []*yaml.Node{{
			Kind: yaml.MappingNode,
			Tag:  "!!map",
		}},
	}
	winners := make(map[string]string)
	shadowed := runtimeConfigOverridePaths(LoadRuntimeFromEnv())
	if err := mergeEarlyConfigFile(root, path, winners, shadowed); err != nil {
		return nil, err
	}
	dropInPaths, err := configDropInPaths(path)
	if err != nil {
		return nil, err
	}
	for _, filePath := range dropInPaths {
		if err := mergeEarlyConfigFile(root, filePath, winners, shadowed); err != nil {
			return nil, err
		}
	}
	// Early readers consume the runtime view after merging. Keep the source tree
	// canonical, but adapt a private copy so root-level log settings and the
	// canonical server.pid key are visible to the pre-drop startup checks.
	runtimeRoot, err := canonicalToRuntimeConfig(root)
	if err != nil {
		return nil, fmt.Errorf("adapt early configuration: %w", err)
	}
	return runtimeRoot, nil
}

// PeekServerPort reads only server.port from the merged config syntax tree for
// the privileged startup phase. It does not decode or validate other settings.
func PeekServerPort(path string) (int, int, bool, error) {
	document, err := earlyMergedConfig(path)
	if err != nil {
		return 0, 0, false, err
	}
	root := document.Content[0]
	serverNode := mappingValue(root, "server")
	portNode := mappingValue(serverNode, "port")
	if portNode == nil || portNode.Kind != yaml.ScalarNode || strings.TrimSpace(portNode.Value) == "" {
		return 0, 0, false, nil
	}
	httpPort, httpsPort, err := ParsePortValue(portNode.Value)
	if err != nil || (httpPort == 0 && httpsPort == 0) {
		return 0, 0, false, fmt.Errorf("invalid early server.port")
	}
	return httpPort, httpsPort, true, nil
}

// PeekServerAddress reads only server.address from the merged config syntax
// tree for the privileged startup phase.
func PeekServerAddress(path string) (string, bool, error) {
	document, err := earlyMergedConfig(path)
	if err != nil {
		return "", false, err
	}
	serverNode := mappingValue(document.Content[0], "server")
	addressNode := mappingValue(serverNode, "address")
	if addressNode == nil || addressNode.Kind != yaml.ScalarNode || strings.TrimSpace(addressNode.Value) == "" {
		return "", false, nil
	}
	return strings.TrimSpace(addressNode.Value), true, nil
}

// PeekConfigDirectories reads only the four file-backed directory settings
// from the merged server.yml/server.d view. It never opens secrets.yml.
func PeekConfigDirectories(path string) (dataDir, logDir, cacheDir, backupDir string, err error) {
	document, err := earlyMergedConfig(path)
	if err != nil {
		return "", "", "", "", fmt.Errorf("read early directory configuration: %w", err)
	}
	root := document.Content[0]
	readDir := func(section *yaml.Node) string {
		value := mappingValue(section, "dir")
		if value == nil || value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
			return ""
		}
		return strings.TrimSpace(value.Value)
	}
	dataDir = readDir(mappingValue(root, "data"))
	server := mappingValue(root, "server")
	logDir = readDir(mappingValue(server, "logs"))
	cacheDir = readDir(mappingValue(server, "cache"))
	backupDir = readDir(mappingValue(server, "backup"))
	return dataDir, logDir, cacheDir, backupDir, nil
}

// PeekServerDaemonize reads only server.daemonize from the merged config view.
func PeekServerDaemonize(path string) (bool, bool, error) {
	document, err := earlyMergedConfig(path)
	if err != nil {
		return false, false, err
	}
	serverNode := mappingValue(document.Content[0], "server")
	value := mappingValue(serverNode, "daemonize")
	if value == nil || value.Kind != yaml.ScalarNode {
		return false, false, nil
	}
	var enabled bool
	if err := value.Decode(&enabled); err != nil {
		return false, false, nil
	}
	return enabled, true, nil
}

// PeekServerPIDFile reads only canonical server.pid from the merged config view for
// startup PID-file handling before the full configuration is loaded.
func PeekServerPIDFile(path string) (bool, bool, error) {
	document, err := earlyMergedConfig(path)
	if err != nil {
		return false, false, err
	}
	root := document.Content[0]
	serverNode := mappingValue(root, "server")
	value := mappingValue(serverNode, "pidfile")
	if value == nil {
		value = mappingValue(serverNode, "pid")
	}
	if value == nil || value.Kind != yaml.ScalarNode {
		return false, false, nil
	}
	enabled, err := ParseBool(value.Value, false)
	if err != nil {
		return false, false, nil
	}
	return enabled, true, nil
}

// PeekServerAuditSettings reads only audit.filename and audit.group for the
// pre-drop system-mode permission setup.
func PeekServerAuditSettings(path string) (string, string, error) {
	document, err := earlyMergedConfig(path)
	if err != nil {
		return "audit.log", "", err
	}
	serverNode := mappingValue(document.Content[0], "server")
	logsNode := mappingValue(serverNode, "logs")
	auditNode := mappingValue(logsNode, "audit")
	if auditNode == nil {
		rootLog := mappingValue(document.Content[0], "log")
		auditNode = mappingValue(rootLog, "audit")
	}
	filename := "audit.log"
	fileValue := mappingValue(auditNode, "filename")
	if fileValue == nil {
		fileValue = mappingValue(auditNode, "file")
	}
	if value := fileValue; value != nil && value.Kind == yaml.ScalarNode {
		if validAuditFilename(value.Value) {
			filename = value.Value
		}
	}
	group := ""
	if value := mappingValue(auditNode, "group"); value != nil && value.Kind == yaml.ScalarNode && value.Tag == "!!str" {
		group = value.Value
	}
	return filename, group, nil
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func normalizeDualPortNode(document *yaml.Node, winners map[string]string) (bool, error) {
	if document == nil || len(document.Content) == 0 {
		return false, nil
	}
	root := document.Content[0]
	server := mappingValue(root, "server")
	port := mappingValue(server, "port")
	if port == nil {
		return false, nil
	}
	if port.Kind != yaml.ScalarNode || (port.Tag == "!!null") {
		return normalizeInvalidPortNode(server, port, winners)
	}
	if strings.TrimSpace(port.Value) == "" {
		port.Value = "0"
		port.Tag = "!!int"
		port.Style = 0
		return true, nil
	}
	httpPort, httpsPort, err := ParsePortValue(port.Value)
	if err != nil || (httpPort == 0 && httpsPort == 0) {
		return normalizeInvalidPortNode(server, port, winners)
	}
	if httpsPort == 0 {
		port.Value = strconv.Itoa(httpPort)
		port.Tag = "!!int"
		return false, nil
	}
	port.Value = strconv.Itoa(httpPort)
	port.Tag = "!!int"
	port.Style = 0
	for i := 0; i+1 < len(server.Content); i += 2 {
		if server.Content[i].Value == "https_port" {
			server.Content[i+1].Value = strconv.Itoa(httpsPort)
			server.Content[i+1].Tag = "!!int"
			return true, nil
		}
	}
	server.Content = append(server.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: "https_port", Tag: "!!str"},
		&yaml.Node{Kind: yaml.ScalarNode, Value: strconv.Itoa(httpsPort), Tag: "!!int"})
	return false, nil
}

func normalizeInvalidPortNode(server, port *yaml.Node, winners map[string]string) (bool, error) {
	defaultPort := GetRandomPort()
	source := winners["server.port"]
	if source == "" {
		source = "configuration"
	}
	if envPort, envHTTPSPort, envErr := ParsePortValue(strings.TrimSpace(os.Getenv("PORT"))); envErr == nil && (envPort > 0 || envHTTPSPort > 0) {
		slog.Warn("invalid configured port; valid PORT override takes precedence", "setting", "server.port", "value", port.Value, "override", envPort, "source", source, "line", port.Line)
	} else {
		slog.Warn("invalid port, using random port", "setting", "server.port", "value", port.Value, "default", defaultPort, "source", source, "line", port.Line)
	}
	port.Kind = yaml.ScalarNode
	port.Tag = "!!int"
	port.Value = strconv.Itoa(defaultPort)
	port.Style = 0
	for i := 0; i+1 < len(server.Content); i += 2 {
		if server.Content[i].Value == "https_port" {
			server.Content = append(server.Content[:i], server.Content[i+2:]...)
			break
		}
	}
	return true, nil
}

func serializeDualPortNode(document *yaml.Node, httpPort, httpsPort int) {
	if document == nil || len(document.Content) == 0 || httpsPort == 0 {
		return
	}
	root := document
	if document.Kind == yaml.DocumentNode {
		root = document.Content[0]
	}
	server := mappingValue(root, "server")
	if server == nil {
		return
	}
	port := mappingValue(server, "port")
	if port == nil {
		key := &yaml.Node{Kind: yaml.ScalarNode, Value: "port", Tag: "!!str"}
		port = &yaml.Node{Kind: yaml.ScalarNode}
		server.Content = append(server.Content, key, port)
	}
	port.Value = fmt.Sprintf("%d,%d", httpPort, httpsPort)
	port.Tag = "!!str"
	port.Style = 0
	for i := 0; i+1 < len(server.Content); i += 2 {
		if server.Content[i].Value == "https_port" {
			server.Content = append(server.Content[:i], server.Content[i+2:]...)
			return
		}
	}
}

// InitializeServerConfig initializes the configuration system
// Per AI.md PART 5: Runtime env vars are always applied; init-only vars apply on first run only.
func InitializeServerConfig() (*ServerConfig, error) {
	// Ensure directories exist
	if err := EnsureDirectories(); err != nil {
		return nil, fmt.Errorf("failed to create directories: %w", err)
	}

	// Load environment variables
	env := LoadRuntimeFromEnv()

	// Get config path
	configPath := GetConfigPath()

	// Load or create config (handles .yaml to .yml migration internally)
	cfg, created, err := LoadOrCreateServerConfig(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}
	if !created {
		migrated, migrationErr := migrateLegacyConfiguration(configPath)
		if migrationErr != nil {
			cfg.MarkConfigurationMigrationDegraded()
			slog.Warn("legacy configuration migration skipped", "path", configPath, "err", migrationErr)
		} else if migrated {
			cfg, _, err = LoadOrCreateServerConfig(configPath)
			if err != nil {
				return nil, fmt.Errorf("failed to reload migrated config: %w", err)
			}
		}
	}

	// Per AI.md PART 5: deployment variables apply every start; init-only
	// variables are consumed only below when this is the first run.
	cfg.ApplyRuntimeEnv(env)

	// Per AI.md PART 5: first-run seed variables are applied once; runtime and
	// directory variables have already been applied independently on every start.
	if created {
		cfg.serverTokenRegenerated = true
		for _, secretPath := range []string{
			"server.token",
			"server.security.encryption_key",
			"server.metrics.auth.tokens.prometheus",
			"server.metrics.auth.tokens.grafana",
			"server.metrics.auth.tokens.loki",
		} {
			cfg.generatedSecretPaths = appendUnique(cfg.generatedSecretPaths, secretPath)
		}
		cfg.ApplyEnv(LoadInitFromEnv())

		// Per AI.md PART 5: First run selects a random port in 64000-64999 and persists it.
		// Port 0 means "not yet assigned"; resolve it now so the saved value is stable.
		if cfg.Server.Port == 0 {
			cfg.Server.Port = GetRandomPort()
		}

		// Mark as first run - banner will show setup token
		// Per AI.md PART 14: Admin credentials NOT auto-generated
		// User creates admin via setup wizard with setup token
		cfg.firstRun = true
	}
	if err := cfg.initializeRandomizedSchedulerDefaults(); err != nil {
		return nil, err
	}
	warnings := cfg.ValidateAndApplyDefaults()
	LogValidationWarnings(warnings)
	if created || len(warnings) > 0 || cfg.needsSave {
		if err := cfg.SaveServerConfigToFile(configPath); err != nil {
			return nil, fmt.Errorf("failed to persist initialized configuration: %w", err)
		}
		cfg.needsSave = false
	}
	if len(cfg.generatedSecretPaths) > 0 {
		logGeneratedSecrets(cfg.generatedSecretPaths, AuditLogFilename(cfg))
		cfg.generatedSecretPaths = nil
	}

	normalizeHTTPSMode(cfg)

	return cfg, nil
}

func logGeneratedSecrets(paths []string, filename string) {
	audit := logging.NewAuditLogger(filepath.Join(GetLogDir(), filename))
	defer func() {
		if err := audit.Close(); err != nil {
			slog.Warn("failed to close audit logger after secret generation", "err", err)
		}
	}()
	sort.Strings(paths)
	for _, secretPath := range paths {
		audit.Log(logging.AuditEntry{
			Event:    logging.AuditAction("config.secret_generated"),
			Category: logging.AuditCategoryConfig,
			Severity: logging.AuditSeverityInfo,
			Actor:    logging.AuditActor{Type: "system"},
			Target:   &logging.AuditTarget{Type: "config_secret", Name: secretPath},
			Details:  map[string]interface{}{"key": secretPath},
			Result:   "success",
		})
	}
}

// normalizeHTTPSMode enforces AI.md PART 15's HTTPS rules for dual ports and
// the single-port 443 exception.
func normalizeHTTPSMode(cfg *ServerConfig) {
	if cfg == nil {
		return
	}
	if cfg.Server.IsDualPortMode() || (cfg.Server.Port == 443 && cfg.Server.HTTPSPort == 0) {
		cfg.Server.SSL.Enabled = true
	}
}

// IsDevelopment returns true if in development mode
func (c *ServerConfig) IsAppModeDevelopment() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	// Per AI.md PART 6 mode shortcuts: dev, devel, development
	mode := strings.ToLower(strings.TrimSpace(c.Server.Mode))
	return mode == "development" || mode == "devel" || mode == "dev"
}

// IsLogsLevelExplicit reports whether the merged configuration set server.logs.level.
func (c *ServerConfig) IsLogsLevelExplicit() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.logsLevelExplicit
}

// IsProduction returns true if in production mode
func (c *ServerConfig) IsAppModeProduction() bool {
	return !c.IsAppModeDevelopment()
}

// Sanitized returns a copy of the config with all sensitive values redacted.
// Used by the debug /config endpoint.
func (c *ServerConfig) Sanitized() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	debugEnabled := strings.EqualFold(strings.TrimSpace(c.Server.Mode), "debug")
	if value, set := os.LookupEnv("DEBUG"); set && strings.TrimSpace(value) != "" {
		debugEnabled = ParseBoolOrDefault("DEBUG", value, false)
	}
	return map[string]any{
		"mode":                c.Server.Mode,
		"port":                c.Server.Port,
		"address":             c.Server.Address,
		"title":               c.Server.Title,
		"token":               "xxxxx",
		"secret_key":          "xxxxx",
		"installation_secret": "xxxxx",
		"encryption_key":      "xxxxx",
		"ssl": map[string]any{
			"enabled": c.Server.SSL.Enabled,
		},
		"debug": debugEnabled,
	}
}

// GetAddress returns the full bind address
func (c *ServerConfig) GetAddress() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return netutil.JoinHostPort(c.Server.Address, strconv.Itoa(c.Server.Port))
}

// GetServerSettingsSnapshot returns a read-locked copy of server settings.
func (c *ServerConfig) GetServerSettingsSnapshot() ServerSettings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Server
}

// GetBrandingSnapshot returns a read-locked copy of root-level branding settings.
func (c *ServerConfig) GetBrandingSnapshot() BrandingConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Branding
}

// UpdateServerSettings applies a thread-safe server settings update.
func (c *ServerConfig) UpdateServerSettings(fn func(*ServerSettings)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fn(&c.Server)
}

// GetEncryptionKey returns a 32-byte key derived from the configured encryption key.
// Uses SHA256 to ensure consistent 32-byte length for AES-256
func (c *ServerConfig) GetEncryptionKey() []byte {
	c.mu.RLock()
	secret := c.Server.Security.EncryptionKey
	if secret == "" {
		secret = c.Server.SecretKey
	}
	c.mu.RUnlock()

	if secret == "" {
		return nil
	}

	// Use SHA256 to derive a consistent 32-byte key
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// ValidationWarning represents a configuration validation warning
// Per AI.md PART 12: ServerConfig validation should warn and use defaults, not error
type ValidationWarning struct {
	Field   string
	Message string
	Default interface{}
	Source  string
	Line    int
}

// ValidateAndApplyDefaults validates configuration and applies defaults
// Per AI.md PART 12: ServerConfig validation should warn and use defaults, NOT error
// Returns list of warnings (errors are logged but defaults are applied)
func replaceCSPAPIPrefix(policy, apiPrefix string) string {
	marker := "report-uri "
	index := strings.LastIndex(policy, marker)
	if index < 0 {
		return policy
	}
	start := index + len(marker)
	suffix := "/server/reports/csp"
	if !strings.HasPrefix(policy[start:], "/api/") || !strings.HasSuffix(policy[start:], suffix) {
		return policy
	}
	return policy[:start] + apiPrefix + suffix
}

func (c *ServerConfig) ValidateAndApplyDefaults() []ValidationWarning {
	c.mu.Lock()
	defer c.mu.Unlock()

	var warnings []ValidationWarning
	apiVersion := strings.TrimSpace(c.Server.APIVersion)
	if !version.IsValidAPIVersion(apiVersion) {
		warnings = append(warnings, ValidationWarning{Field: "server.api_version", Message: "Invalid API version prefix; using v1", Default: version.APIVersion})
		apiVersion = version.APIVersion
	}
	c.Server.APIVersion = apiVersion
	c.Server.Security.Headers.ContentSecurityPolicy = replaceCSPAPIPrefix(c.Server.Security.Headers.ContentSecurityPolicy, "/api/"+apiVersion)
	if c.Web.CustomDomains.Max < 0 {
		warnings = append(warnings, ValidationWarning{Field: "web.custom_domains.max", Message: "Invalid custom domain limit; using default 50", Default: 50})
		c.Web.CustomDomains.Max = 50
	}
	if !validAuditFilename(c.Server.Logs.Audit.Filename) {
		warnings = append(warnings, ValidationWarning{Field: "server.logs.audit.filename", Message: "Invalid audit filename; using audit.log", Default: "audit.log"})
		c.Server.Logs.Audit.Filename = "audit.log"
	}
	if strings.TrimSpace(c.Server.Logs.Audit.Group) != c.Server.Logs.Audit.Group {
		warnings = append(warnings, ValidationWarning{Field: "server.logs.audit.group", Message: "Malformed audit group; treating it as unset", Default: ""})
		c.Server.Logs.Audit.Group = ""
	}
	if c.Server.URLDetection.MinSamples < 1 {
		warnings = append(warnings, ValidationWarning{Field: "server.url_detection.min_samples", Message: "Invalid minimum samples; using default 3", Default: 3})
		c.Server.URLDetection.MinSamples = 3
	}
	if window, err := time.ParseDuration(c.Server.URLDetection.SampleWindow); err != nil || window <= 0 {
		warnings = append(warnings, ValidationWarning{Field: "server.url_detection.sample_window", Message: "Invalid sample window; using default 5m", Default: "5m"})
		c.Server.URLDetection.SampleWindow = "5m"
	}
	if c.Output.Color != "" {
		color, err := NormalizeOutputColor(c.Output.Color)
		if err != nil {
			warnings = append(warnings, ValidationWarning{
				Field: "output.color", Message: "Invalid output color; using auto", Default: "auto",
			})
			c.Output.Color = ""
		} else {
			c.Output.Color = color
		}
	}
	if c.Output.Emoji != nil {
		if _, ok := c.Output.Emoji.(bool); !ok {
			warnings = append(warnings, ValidationWarning{
				Field: "output.emoji", Message: "Expected a boolean; ignoring invalid value", Default: nil,
			})
			c.Output.Emoji = nil
		}
	}
	retention := &c.Server.Backup.Retention
	if retention.MaxBackups < 1 {
		warnings = append(warnings, ValidationWarning{Field: "server.backup.retention.max_backups", Message: "Invalid max_backups, using default 1", Default: 1})
		retention.MaxBackups = 1
	}
	if retention.KeepWeekly < 0 {
		warnings = append(warnings, ValidationWarning{Field: "server.backup.retention.keep_weekly", Message: "Invalid keep_weekly, using default 0", Default: 0})
		retention.KeepWeekly = 0
	} else if retention.KeepWeekly > 8 {
		warnings = append(warnings, ValidationWarning{Field: "server.backup.retention.keep_weekly", Message: "keep_weekly exceeds recommended 8", Default: 8})
	}
	if retention.KeepMonthly < 0 {
		warnings = append(warnings, ValidationWarning{Field: "server.backup.retention.keep_monthly", Message: "Invalid keep_monthly, using default 0", Default: 0})
		retention.KeepMonthly = 0
	} else if retention.KeepMonthly > 12 {
		warnings = append(warnings, ValidationWarning{Field: "server.backup.retention.keep_monthly", Message: "keep_monthly exceeds recommended 12", Default: 12})
	}
	if retention.KeepYearly < 0 {
		warnings = append(warnings, ValidationWarning{Field: "server.backup.retention.keep_yearly", Message: "Invalid keep_yearly, using default 0", Default: 0})
		retention.KeepYearly = 0
	} else if retention.KeepYearly > 2 {
		warnings = append(warnings, ValidationWarning{Field: "server.backup.retention.keep_yearly", Message: "keep_yearly exceeds recommended 2", Default: 2})
	}
	if retention.MaxBackups > 7 {
		warnings = append(warnings, ValidationWarning{Field: "server.backup.retention.max_backups", Message: "max_backups exceeds recommended 7", Default: 7})
	}
	if err := validateHelpContent(c.Server.Pages.Help.Content); err != nil {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.pages.help.content",
			Message: fmt.Sprintf("Invalid help content (%v), using the built-in help page", err),
			Default: "",
		})
		c.Server.Pages.Help.Content = ""
	}
	pidFileEnabled, pidFileErr := ParseBool(c.Server.PIDFile, true)
	if pidFileErr != nil {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.pidfile",
			Message: "Invalid PID file setting, using default",
			Default: "true",
		})
		c.Server.PIDFile = "true"
	} else {
		c.Server.PIDFile = strconv.FormatBool(pidFileEnabled)
	}
	additionalTrustedProxies := make([]string, 0, len(c.Server.TrustedProxies.Additional))
	for index, entry := range c.Server.TrustedProxies.Additional {
		entry = strings.TrimSpace(entry)
		if net.ParseIP(entry) == nil {
			if _, _, err := net.ParseCIDR(entry); err != nil {
				warnings = append(warnings, ValidationWarning{
					Field:   fmt.Sprintf("proxy.trusted[%d]", index),
					Message: "Invalid trusted proxy entry; expected an IP address or CIDR, skipping",
				})
				continue
			}
		}
		additionalTrustedProxies = append(additionalTrustedProxies, entry)
	}
	c.Server.TrustedProxies.Additional = additionalTrustedProxies
	allowlist := make([]AllowlistEntry, 0, len(c.Server.Security.Allowlist))
	for index, entry := range c.Server.Security.Allowlist {
		entry.CIDR = strings.TrimSpace(entry.CIDR)
		if valid, field := validIPConfigEntry(entry); valid {
			allowlist = append(allowlist, entry)
		} else {
			warnings = append(warnings, ValidationWarning{
				Field:   fmt.Sprintf("security.allowlist[%d].%s", index, field),
				Message: "Invalid allowlist entry; skipping entry",
			})
		}
	}
	c.Server.Security.Allowlist = allowlist
	blockedIPs := make([]AllowlistEntry, 0, len(c.Server.Security.BlockedIPs))
	for index, entry := range c.Server.Security.BlockedIPs {
		entry.CIDR = strings.TrimSpace(entry.CIDR)
		if valid, field := validIPConfigEntry(entry); valid {
			blockedIPs = append(blockedIPs, entry)
		} else {
			warnings = append(warnings, ValidationWarning{
				Field:   fmt.Sprintf("security.blocked_ips[%d].%s", index, field),
				Message: "Invalid blocked IP entry; skipping entry",
			})
		}
	}
	c.Server.Security.BlockedIPs = blockedIPs
	clientIPHeader := strings.ToLower(strings.TrimSpace(c.Server.TrustedProxies.ClientIPHeader))
	if clientIPHeader == "" {
		clientIPHeader = "auto"
	}
	switch clientIPHeader {
	case "auto", "x-forwarded-for", "forwarded", "cf-connecting-ip", "true-client-ip", "x-real-ip", "x-client-ip":
		c.Server.TrustedProxies.ClientIPHeader = clientIPHeader
	default:
		warnings = append(warnings, ValidationWarning{
			Field:   "server.trusted_proxies.client_ip_header",
			Message: "Invalid client IP header, using default",
			Default: "auto",
		})
		c.Server.TrustedProxies.ClientIPHeader = "auto"
	}
	// SMTP TLS modes are part of the config contract; invalid values must not
	// silently disable transport security or make startup fail.
	if port := c.Server.Notifications.Email.SMTP.Port; port < 1 || port > 65535 {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.notifications.email.smtp.port",
			Message: "Invalid SMTP port, using default",
			Default: 587,
		})
		c.Server.Notifications.Email.SMTP.Port = 587
	}
	smtpTLS := strings.ToLower(strings.TrimSpace(c.Server.Notifications.Email.SMTP.TLS))
	switch smtpTLS {
	case "auto", "starttls", "tls", "none":
		c.Server.Notifications.Email.SMTP.TLS = smtpTLS
	default:
		warnings = append(warnings, ValidationWarning{
			Field:   "server.notifications.email.smtp.tls",
			Message: "Invalid SMTP TLS mode, using default",
			Default: "auto",
		})
		c.Server.Notifications.Email.SMTP.TLS = "auto"
	}

	if c.Server.I2P.VirtualPort < 1 || c.Server.I2P.VirtualPort > 65535 {
		warnings = append(warnings, ValidationWarning{Field: "server.i2p.virtual_port", Message: "Invalid I2P virtual port, using default", Default: 80})
		c.Server.I2P.VirtualPort = 80
	}
	if c.Server.I2P.InboundLength < 0 || c.Server.I2P.InboundLength > 7 {
		warnings = append(warnings, ValidationWarning{Field: "server.i2p.inbound_length", Message: "Invalid I2P inbound tunnel length, using default", Default: 3})
		c.Server.I2P.InboundLength = 3
	}
	if c.Server.I2P.OutboundLength < 0 || c.Server.I2P.OutboundLength > 7 {
		warnings = append(warnings, ValidationWarning{Field: "server.i2p.outbound_length", Message: "Invalid I2P outbound tunnel length, using default", Default: 3})
		c.Server.I2P.OutboundLength = 3
	}
	if c.Server.I2P.InboundQuantity < 1 || c.Server.I2P.InboundQuantity > 16 {
		warnings = append(warnings, ValidationWarning{Field: "server.i2p.inbound_quantity", Message: "Invalid I2P inbound tunnel quantity, using default", Default: 5})
		c.Server.I2P.InboundQuantity = 5
	}
	if c.Server.I2P.OutboundQuantity < 1 || c.Server.I2P.OutboundQuantity > 16 {
		warnings = append(warnings, ValidationWarning{Field: "server.i2p.outbound_quantity", Message: "Invalid I2P outbound tunnel quantity, using default", Default: 5})
		c.Server.I2P.OutboundQuantity = 5
	}
	if strings.TrimSpace(c.Server.I2P.SAMAddress) == "" {
		c.Server.I2P.SAMAddress = "127.0.0.1:7656"
	}
	if c.Server.I2P.SignatureType <= 0 {
		warnings = append(warnings, ValidationWarning{Field: "server.i2p.signature_type", Message: "Invalid I2P signature type, using default", Default: 7})
		c.Server.I2P.SignatureType = 7
	}
	if c.Server.I2P.BootstrapTimeout < 30 || c.Server.I2P.BootstrapTimeout > 600 {
		warnings = append(warnings, ValidationWarning{Field: "server.i2p.bootstrap_timeout", Message: "Invalid I2P bootstrap timeout, using default", Default: 300})
		c.Server.I2P.BootstrapTimeout = 300
	}
	if c.Server.Tor.StartupTimeout < 10 || c.Server.Tor.StartupTimeout > 300 {
		warnings = append(warnings, ValidationWarning{Field: "server.tor.startup_timeout", Message: "Invalid Tor startup timeout, using default", Default: 60})
		c.Server.Tor.StartupTimeout = 60
	}

	for i, language := range c.Server.I18n.SupportedLanguages {
		c.Server.I18n.SupportedLanguages[i] = strings.ToLower(strings.TrimSpace(language))
	}
	c.Server.I18n.DefaultLanguage = strings.ToLower(strings.TrimSpace(c.Server.I18n.DefaultLanguage))
	if len(c.Server.I18n.SupportedLanguages) == 0 {
		c.Server.I18n.SupportedLanguages = i18n.DefaultSupportedLanguages()
	}
	if err := i18n.ValidateSupportedLanguages(c.Server.I18n.SupportedLanguages); err != nil {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.i18n.available_languages",
			Message: fmt.Sprintf("Invalid supported-language set (%v), using all embedded locales", err),
			Default: i18n.DefaultSupportedLanguages(),
		})
		c.Server.I18n.SupportedLanguages = i18n.DefaultSupportedLanguages()
	}
	if !containsLanguage(c.Server.I18n.SupportedLanguages, c.Server.I18n.DefaultLanguage) {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.i18n.default_language",
			Message: "Default language is not enabled, using English",
			Default: "en",
		})
		c.Server.I18n.DefaultLanguage = "en"
	}
	c.Server.I18n.RTLLanguages = i18n.RTLLanguages()

	// Server title
	if c.Server.Title == "" {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.title",
			Message: "Title is empty, using default",
			Default: "Scourli",
		})
		c.Server.Title = "Scourli"
	}

	// Port validation
	httpsOnlyPort := c.Server.Port == 0 && c.Server.HTTPSPort >= 1 && c.Server.HTTPSPort <= 65535
	if (c.Server.Port <= 0 && !httpsOnlyPort) || c.Server.Port > 65535 {
		defaultPort := GetRandomPort()
		warnings = append(warnings, ValidationWarning{
			Field:   "server.port",
			Message: fmt.Sprintf("Invalid port %d, using default", c.Server.Port),
			Default: defaultPort,
		})
		c.Server.Port = defaultPort
	}

	// HTTPS port validation (if set)
	if c.Server.HTTPSPort != 0 && (c.Server.HTTPSPort < 0 || c.Server.HTTPSPort > 65535) {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.https_port",
			Message: fmt.Sprintf("Invalid HTTPS port %d, disabling", c.Server.HTTPSPort),
			Default: 0,
		})
		c.Server.HTTPSPort = 0
	}
	if c.Server.Port == 0 && c.Server.HTTPSPort == 0 {
		defaultPort := GetRandomPort()
		warnings = append(warnings, ValidationWarning{
			Field:   "server.port",
			Message: "HTTPS port is invalid and no HTTP listener is configured, using default",
			Default: defaultPort,
		})
		c.Server.Port = defaultPort
	}

	// Mode validation
	// Per AI.md PART 6: accepted values are the mode shortcuts
	// dev/devel/development, prod/production, and debug
	mode := strings.ToLower(c.Server.Mode)
	switch mode {
	case "production", "prod", "development", "devel", "dev", "debug", "":
	default:
		warnings = append(warnings, ValidationWarning{
			Field:   "server.mode",
			Message: fmt.Sprintf("Unknown mode '%s', using production", c.Server.Mode),
			Default: "production",
		})
		c.Server.Mode = "production"
	}
	if c.Server.Mode == "" {
		c.Server.Mode = "production"
	}

	// Installation secret (per AI.md PART 11): HMAC key for {security_id} and
	// KDF input for the PGP private-key encryption at rest.
	if c.Server.Security.InstallationSecret == "" {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.security.installation_secret",
			Message: "Installation secret is empty, generating random secret",
			Default: "<generated>",
		})
		c.Server.Security.InstallationSecret = generateBase64Secret()
	}

	// Encryption key (per AI.md PART 11): canonical at-rest AES-256-GCM key for
	// ALL sensitive server data (API token hashes, security report bodies fallback, etc.).
	if c.Server.Security.EncryptionKey == "" {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.security.encryption_key",
			Message: "Encryption key is empty, generating random key",
			Default: "<generated>",
		})
		c.Server.Security.EncryptionKey = generateBase64Secret()
		c.generatedSecretPaths = appendUnique(c.generatedSecretPaths, "security.encryption_key")
	}
	if c.Server.Token == "" {
		c.Server.Token = generateBearerToken("adm")
		c.serverTokenRegenerated = true
		c.generatedSecretPaths = appendUnique(c.generatedSecretPaths, "server.token")
	}
	for service, token := range map[string]string{
		"prometheus": c.Server.Metrics.Auth.Tokens.Prometheus,
		"grafana":    c.Server.Metrics.Auth.Tokens.Grafana,
		"loki":       c.Server.Metrics.Auth.Tokens.Loki,
	} {
		if token != "" {
			continue
		}
		generated := generateBearerToken("mtr")
		switch service {
		case "prometheus":
			c.Server.Metrics.Auth.Tokens.Prometheus = generated
		case "grafana":
			c.Server.Metrics.Auth.Tokens.Grafana = generated
		case "loki":
			c.Server.Metrics.Auth.Tokens.Loki = generated
		}
		canonicalTokenPath := map[string]string{"prometheus": "metrics.prometheus.token", "grafana": "metrics.grafana.token", "loki": "metrics.loki.token.pull"}[service]
		c.generatedSecretPaths = appendUnique(c.generatedSecretPaths, canonicalTokenPath)
	}
	for roleName, role := range map[string]*ContactRoleConfig{
		"admin":    &c.Server.Contact.Admin,
		"security": &c.Server.Contact.Security,
		"abuse":    &c.Server.Contact.Abuse,
		"general":  &c.Server.Contact.General,
	} {
		if role.Webhooks == nil {
			continue
		}
		for name, endpoint := range role.Webhooks {
			if strings.HasSuffix(name, "_secret") || strings.TrimSpace(endpoint) == "" {
				continue
			}
			secretName := name + "_secret"
			if strings.TrimSpace(role.Webhooks[secretName]) != "" {
				continue
			}
			role.Webhooks[secretName] = generateBase64Secret()
			c.generatedSecretPaths = appendUnique(c.generatedSecretPaths, "contact."+roleName+".webhooks_"+secretName)
		}
	}

	// Rate limit validation — warn and apply defaults; never crash per AI.md PART 12
	{
		validateRequests := func(field string, value *int, fallback int) {
			if *value >= 1 && *value <= 1_000_000 {
				return
			}
			warnings = append(warnings, ValidationWarning{
				Field: field, Message: "Rate-limit value must be from 1 through 1000000; using default", Default: fallback,
			})
			*value = fallback
		}
		validateWindow := func(field string, value *int, fallback int) {
			if *value >= 1 && *value <= 86400 {
				return
			}
			warnings = append(warnings, ValidationWarning{
				Field: field, Message: "Rate-limit window must be from 1 through 86400 seconds; using default", Default: fallback,
			})
			*value = fallback
		}
		validateRequests("server.rate_limit.read.requests", &c.Server.RateLimit.Read.Requests, 120)
		validateWindow("server.rate_limit.read.window", &c.Server.RateLimit.Read.Window, 60)
		validateRequests("server.rate_limit.write.requests", &c.Server.RateLimit.Write.Requests, 10)
		validateWindow("server.rate_limit.write.window", &c.Server.RateLimit.Write.Window, 60)
		validateRequests("server.rate_limit.strict.requests", &c.Server.RateLimit.Strict.Requests, 10)
		validateWindow("server.rate_limit.strict.window", &c.Server.RateLimit.Strict.Window, 900)
		validateRequests("server.rate_limit.auth_failures.requests", &c.Server.RateLimit.AuthFailures.Requests, 5)
		validateRequests("server.rate_limit.auth_failures.prefix_requests", &c.Server.RateLimit.AuthFailures.PrefixRequests, 20)
		validateRequests("server.rate_limit.auth_failures.global_requests", &c.Server.RateLimit.AuthFailures.GlobalRequests, 1000)
		validateWindow("server.rate_limit.auth_failures.window", &c.Server.RateLimit.AuthFailures.Window, 900)
		validateRequests("server.rate_limit.health.requests", &c.Server.RateLimit.Health.Requests, 120)
		validateWindow("server.rate_limit.health.window", &c.Server.RateLimit.Health.Window, 60)
		validateRequests("server.rate_limit.global_burst", &c.Server.RateLimit.GlobalBurst, 240)
	}

	// GeoIP configuration - ensure dir is set and country lists are canonical
	if c.Server.GeoIP.Dir == "" {
		c.Server.GeoIP.Dir = GetGeoIPDir()
	}
	for _, behavior := range []struct {
		key   string
		value *string
	}{
		{key: "server.geoip.unknown_behavior", value: &c.Server.GeoIP.UnknownBehavior},
		{key: "server.geoip.tor_behavior", value: &c.Server.GeoIP.TorBehavior},
	} {
		if *behavior.value == "" {
			*behavior.value = "allow"
		}
		if *behavior.value != "allow" && *behavior.value != "block" {
			warnings = append(warnings, ValidationWarning{
				Field: behavior.key, Message: "Expected allow or block; using allow", Default: "allow",
			})
			*behavior.value = "allow"
		}
	}
	// Per AI.md PART 19: ISO 3166-1 alpha-2 codes only; invalid entries are
	// dropped with a warning so a typo never silently blocks or unblocks traffic
	if dropped := len(c.Server.GeoIP.DenyCountries); dropped > 0 {
		c.Server.GeoIP.DenyCountries = NormalizeCountryCodes(c.Server.GeoIP.DenyCountries)
		if len(c.Server.GeoIP.DenyCountries) != dropped {
			warnings = append(warnings, ValidationWarning{
				Field:   "server.geoip.deny_countries",
				Message: "Invalid or duplicate country codes removed (ISO 3166-1 alpha-2 only)",
				Default: c.Server.GeoIP.DenyCountries,
			})
		}
	}
	if dropped := len(c.Server.GeoIP.AllowedCountries); dropped > 0 {
		c.Server.GeoIP.AllowedCountries = NormalizeCountryCodes(c.Server.GeoIP.AllowedCountries)
		if len(c.Server.GeoIP.AllowedCountries) != dropped {
			warnings = append(warnings, ValidationWarning{
				Field:   "server.geoip.allow_countries",
				Message: "Invalid or duplicate country codes removed (ISO 3166-1 alpha-2 only)",
				Default: c.Server.GeoIP.AllowedCountries,
			})
		}
	}
	if c.Server.GeoIP.ContentRestrictions == nil {
		c.Server.GeoIP.ContentRestrictions = map[string][]string{}
	}
	if len(c.Server.GeoIP.ContentRestrictions) > 0 {
		warnings = append(warnings, ValidationWarning{
			Field:   "server.geoip.content_restrictions",
			Message: "This project has no eligible stable public content resources; restrictions were removed",
			Default: map[string][]string{},
		})
		c.Server.GeoIP.ContentRestrictions = map[string][]string{}
	}
	// Presets are operator-authored name -> []code lists; normalize their codes
	// and drop entries whose name is not a usable config key
	for name, codes := range c.Server.GeoIP.Presets {
		if !IsValidPresetName(name) {
			delete(c.Server.GeoIP.Presets, name)
			warnings = append(warnings, ValidationWarning{
				Field:   "server.geoip.presets",
				Message: fmt.Sprintf("Preset name %q is invalid (a-z, 0-9, hyphen, underscore); entry removed", name),
				Default: nil,
			})
			continue
		}
		normalized := NormalizeCountryCodes(codes)
		if len(normalized) != len(codes) {
			warnings = append(warnings, ValidationWarning{
				Field:   "server.geoip.presets." + name,
				Message: "Invalid or duplicate country codes removed (ISO 3166-1 alpha-2 only)",
				Default: normalized,
			})
		}
		c.Server.GeoIP.Presets[name] = normalized
	}

	// Tor: Per AI.md PART 32, auto-enabled at runtime if binary found
	// No validation needed - TorService handles everything

	// Metrics configuration
	if c.Server.Metrics.Enabled && c.Server.Metrics.Endpoint == "" {
		c.Server.Metrics.Endpoint = "/server/metrics"
	}

	// Request sizes and connection timeouts use the explicit PART 12 defaults
	// instead of silently falling back inside the HTTP server getters.
	if size, err := parseSizeBytes(c.Server.Limits.MaxBodySize); err != nil || size <= 0 {
		warnings = append(warnings, ValidationWarning{Field: "server.limits.max_body_size", Message: "Invalid body-size limit, using default", Default: "10MB"})
		c.Server.Limits.MaxBodySize = "10MB"
	}
	for _, item := range []struct {
		field    string
		value    *string
		fallback string
	}{
		{"server.limits.read_timeout", &c.Server.Limits.ReadTimeout, "30s"},
		{"server.limits.write_timeout", &c.Server.Limits.WriteTimeout, "30s"},
		{"server.limits.idle_timeout", &c.Server.Limits.IdleTimeout, "120s"},
	} {
		duration, err := time.ParseDuration(strings.TrimSpace(*item.value))
		if err != nil || duration <= 0 {
			warnings = append(warnings, ValidationWarning{Field: item.field, Message: "Invalid timeout, using default", Default: item.fallback})
			*item.value = item.fallback
		}
	}
	if configured := c.Server.Limits.MaxActiveRequests; configured != nil {
		value, valid := activeRequestLimitValue(configured)
		if !valid || value < 1 || value > 65536 {
			fallback := defaultActiveRequestLimit(runtime.NumCPU())
			warnings = append(warnings, ValidationWarning{
				Field:   "server.limits.max_active_requests",
				Message: "Invalid active request limit, using CPU-scaled default",
				Default: fallback,
			})
			c.Server.Limits.MaxActiveRequests = nil
		} else {
			c.Server.Limits.MaxActiveRequests = value
		}
	}

	// Compression configuration
	if c.Server.Compression.Level < 1 || c.Server.Compression.Level > 9 {
		if c.Server.Compression.Level != 0 {
			warnings = append(warnings, ValidationWarning{
				Field:   "server.compression.level",
				Message: fmt.Sprintf("Invalid compression level %d, using default", c.Server.Compression.Level),
				Default: 5,
			})
		}
		c.Server.Compression.Level = 5
	}

	// Engines validation
	if len(c.Engines) == 0 {
		warnings = append(warnings, ValidationWarning{
			Field:   "engines",
			Message: "No search engines configured, using defaults",
			Default: "duckduckgo, google, bing",
		})
		c.Engines = DefaultServerConfig().Engines
	}

	// Restore omitted built-in engine settings so a partial engines section can
	// tune providers without making the remaining registered providers vanish.
	for name, defaults := range DefaultServerConfig().Engines {
		if _, ok := c.Engines[name]; !ok {
			c.Engines[name] = defaults
		}
	}

	// Validate each engine
	for name, chain := range c.Server.ProxyChains {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(name) != name {
			warnings = append(warnings, ValidationWarning{
				Field: "server.proxy_chains", Message: "Proxy chain names must not be empty or padded with whitespace", Default: nil,
			})
			continue
		}
		if err := validateSOCKS5ProxyChain(chain); err != nil {
			warnings = append(warnings, ValidationWarning{
				Field:   "server.proxy_chains." + name,
				Message: "Invalid SOCKS5 proxy chain; engines selecting it will fail closed: " + err.Error(),
				Default: nil,
			})
		}
	}
	for name, engine := range c.Engines {
		if engine.Timeout <= 0 {
			engine.Timeout = 10
			c.Engines[name] = engine
		}
		if engine.Priority <= 0 {
			engine.Priority = 50
			c.Engines[name] = engine
		}
		if chainName := strings.TrimSpace(engine.ProxyChain); chainName != "" {
			if _, exists := c.Server.ProxyChains[chainName]; !exists {
				warnings = append(warnings, ValidationWarning{
					Field:   "engines." + name + ".proxy_chain",
					Message: "Referenced SOCKS5 proxy chain is not configured; engine requests will fail closed",
					Default: chainName,
				})
			}
		}
	}

	warnings = append(warnings, validateSEOConfig(&c.SEO, c.Branding.Title)...)
	if c.Web.UI.Theme != "dark" && c.Web.UI.Theme != "light" && c.Web.UI.Theme != "auto" {
		warnings = append(warnings, ValidationWarning{Field: "web.ui.theme", Message: "Invalid default theme; using dark", Default: "dark"})
		c.Web.UI.Theme = "dark"
	}
	if c.Web.UI.Accent != "" {
		if len(c.Web.UI.Accent) != 7 || c.Web.UI.Accent[0] != '#' {
			warnings = append(warnings, ValidationWarning{Field: "web.ui.accent", Message: "Invalid accent color; using the built-in color", Default: ""})
			c.Web.UI.Accent = ""
		} else if _, err := hex.DecodeString(c.Web.UI.Accent[1:]); err != nil {
			warnings = append(warnings, ValidationWarning{Field: "web.ui.accent", Message: "Invalid accent color; using the built-in color", Default: ""})
			c.Web.UI.Accent = ""
		}
	}

	return warnings
}

func validIPConfigEntry(entry AllowlistEntry) (bool, string) {
	if entry.invalidField != "" {
		return false, entry.invalidField
	}
	entry.CIDR = strings.TrimSpace(entry.CIDR)
	if net.ParseIP(entry.CIDR) != nil {
		return true, ""
	}
	if _, _, err := net.ParseCIDR(entry.CIDR); err == nil {
		return true, ""
	}
	return false, "cidr"
}

func validAuditFilename(filename string) bool {
	if len(filename) < 1 || len(filename) > 64 || !asciiAlphanumeric(rune(filename[0])) {
		return false
	}
	for _, char := range filename {
		if !asciiAlphanumeric(char) && char != '.' && char != '_' && char != '-' {
			return false
		}
	}
	return filename != "." && filename != ".."
}

func asciiAlphanumeric(char rune) bool {
	return char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' || char >= '0' && char <= '9'
}

// AuditLogFilename returns the validated audit filename or its specification default.
func AuditLogFilename(cfg *ServerConfig) string {
	if cfg == nil {
		return "audit.log"
	}
	cfg.mu.RLock()
	defer cfg.mu.RUnlock()
	if !validAuditFilename(cfg.Server.Logs.Audit.Filename) {
		return "audit.log"
	}
	return cfg.Server.Logs.Audit.Filename
}

func validateSEOConfig(seo *SEOConfig, brandingTitle string) []ValidationWarning {
	var warnings []ValidationWarning
	if utf8.RuneCountInString(seo.TitleSeparator) > 8 {
		warnings = append(warnings, ValidationWarning{Field: "seo.title_separator", Message: "Title separator exceeds 8 characters; using the default", Default: " - "})
		seo.TitleSeparator = " - "
	}
	if seo.Canonical != "" {
		parsed, err := url.Parse(seo.Canonical)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			warnings = append(warnings, ValidationWarning{Field: "seo.canonical", Message: "Canonical base must be an absolute HTTPS URL; using the request origin", Default: ""})
			seo.Canonical = ""
		}
	}
	if seo.OpenGraph.Type == "" {
		seo.OpenGraph.Type = "website"
	}
	allowedOpenGraphTypes := map[string]bool{
		"website": true, "article": true, "book": true, "profile": true,
		"music.song": true, "music.album": true, "music.playlist": true, "music.radio_station": true,
		"video.movie": true, "video.episode": true, "video.tv_show": true, "video.other": true,
	}
	if !allowedOpenGraphTypes[seo.OpenGraph.Type] {
		warnings = append(warnings, ValidationWarning{Field: "seo.opengraph.type", Message: "Invalid OpenGraph type; using the default", Default: "website"})
		seo.OpenGraph.Type = "website"
	}
	if seo.OpenGraph.SiteName == "" {
		seo.OpenGraph.SiteName = brandingTitle
	}
	if seo.Twitter.Card != "summary" && seo.Twitter.Card != "summary_large_image" {
		warnings = append(warnings, ValidationWarning{Field: "seo.twitter.card", Message: "Invalid Twitter card type; using the default", Default: "summary_large_image"})
		seo.Twitter.Card = "summary_large_image"
	}
	reserved := map[string]bool{"description": true, "keywords": true, "author": true, "robots": true, "viewport": true}
	if len(seo.MetaTags) > 20 {
		warnings = append(warnings, ValidationWarning{Field: "seo.meta_tags", Message: "At most 20 custom meta tags are allowed; invalid and excess entries are ignored", Default: map[string]string{}})
	}
	metaNames := make([]string, 0, len(seo.MetaTags))
	for name := range seo.MetaTags {
		metaNames = append(metaNames, name)
	}
	sort.Strings(metaNames)
	clean := make(map[string]string, min(len(seo.MetaTags), 20))
	for _, name := range metaNames {
		if len(clean) == 20 {
			break
		}
		if !validSEOName(name) || reserved[name] {
			continue
		}
		clean[name] = seo.MetaTags[name]
	}
	if len(clean) != len(seo.MetaTags) && len(seo.MetaTags) <= 20 {
		warnings = append(warnings, ValidationWarning{Field: "seo.meta_tags", Message: "Invalid or generated meta tag names were ignored", Default: map[string]string{}})
	}
	seo.MetaTags = clean
	validateCode := func(field string, value *string, max int, valid func(byte) bool) {
		if *value != "" && !validVerificationCode(*value, max, valid) {
			warnings = append(warnings, ValidationWarning{Field: field, Message: "Invalid SEO verification code ignored", Default: ""})
			*value = ""
		}
	}
	validateCode("seo.verification.google", &seo.Verification.Google, 43, asciiAlphaNumericUnderscoreHyphen)
	validateCode("seo.verification.bing", &seo.Verification.Bing, 32, asciiUpperHex)
	validateCode("seo.verification.yandex", &seo.Verification.Yandex, 32, asciiLowerHex)
	validateCode("seo.verification.baidu", &seo.Verification.Baidu, 32, asciiAlphaNumeric)
	validateCode("seo.verification.pinterest", &seo.Verification.Pinterest, 32, asciiLowerHex)
	validateCode("seo.verification.facebook", &seo.Verification.Facebook, 64, asciiLowerAlphaNumeric)
	custom := make([]SEOCustomVerificationTag, 0, len(seo.Verification.Custom))
	for _, tag := range seo.Verification.Custom {
		if tag.Name == "" && tag.Property == "" || !validVerificationAttribute(tag.Name) || !validVerificationAttribute(tag.Property) || tag.Content == "" || utf8.RuneCountInString(tag.Content) > 256 {
			warnings = append(warnings, ValidationWarning{Field: "seo.verification.custom", Message: "Invalid custom verification tag ignored", Default: ""})
			continue
		}
		custom = append(custom, tag)
	}
	seo.Verification.Custom = custom
	return warnings
}

func validVerificationCode(value string, max int, valid func(byte) bool) bool {
	if len(value) == 0 || len(value) > max {
		return false
	}
	for i := range value {
		if !valid(value[i]) {
			return false
		}
	}
	return true
}

func asciiAlphaNumeric(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9'
}

func asciiLowerAlphaNumeric(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= '0' && value <= '9'
}

func asciiAlphaNumericUnderscoreHyphen(value byte) bool {
	return asciiAlphaNumeric(value) || value == '_' || value == '-'
}

func asciiUpperHex(value byte) bool {
	return value >= 'A' && value <= 'F' || value >= '0' && value <= '9'
}

func asciiLowerHex(value byte) bool {
	return value >= 'a' && value <= 'f' || value >= '0' && value <= '9'
}

func validVerificationAttribute(value string) bool {
	for i := range value {
		b := value[i]
		if !asciiAlphaNumeric(b) && b != '_' && b != ':' && b != '-' {
			return false
		}
	}
	return true
}

func validSEOName(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		switch {
		case char >= 'a' && char <= 'z', char >= '0' && char <= '9', strings.ContainsRune(":_.-", char):
		default:
			return false
		}
	}
	return true
}

func containsLanguage(languages []string, target string) bool {
	target = strings.ToLower(strings.TrimSpace(target))
	for _, language := range languages {
		if strings.ToLower(strings.TrimSpace(language)) == target {
			return true
		}
	}
	return false
}

// LogValidationWarnings prints validation warnings to stderr.
// Per AI.md PART 12: Warn and use defaults, not error
func LogValidationWarnings(warnings []ValidationWarning) {
	if len(warnings) == 0 {
		return
	}

	fmt.Fprintf(os.Stderr, "%s  Configuration warnings (%d):\n", display.Emoji("⚠️", "[WARN]"), len(warnings))
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "   • %s: %s (default: %v)\n", w.Field, w.Message, w.Default)
	}
	fmt.Fprintln(os.Stderr)
}
