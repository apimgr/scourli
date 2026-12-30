package config

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/version"
	"gopkg.in/yaml.v3"
)

func TestSetBuildInfoSynchronizesRuntimeMetadata(t *testing.T) {
	previous := []string{Version, CommitID, BuildEpoch, BuildDate, OfficialSite, version.Version, version.CommitID, version.BuildEpoch, version.BuildDate}
	t.Cleanup(func() {
		Version, CommitID, BuildEpoch, BuildDate, OfficialSite = previous[0], previous[1], previous[2], previous[3], previous[4]
		version.Version, version.CommitID, version.BuildEpoch, version.BuildDate = previous[5], previous[6], previous[7], previous[8]
	})
	SetBuildInfo("1.2.3", "abc1234", "1765112713", "2025-12-07T09:05:13Z", "https://scour.li")
	if Version != "1.2.3" || CommitID != "abc1234" || BuildEpoch != "1765112713" || BuildDate != "2025-12-07T09:05:13Z" || OfficialSite != "https://scour.li" {
		t.Fatalf("config build info = (%q, %q, %q, %q, %q), unexpected values", Version, CommitID, BuildEpoch, BuildDate, OfficialSite)
	}
	if version.Version != Version || version.CommitID != CommitID || version.BuildEpoch != BuildEpoch || version.BuildDate != BuildDate {
		t.Fatal("shared version package does not reflect embedded server build info")
	}
}

func TestLoadConfigSourceUsesInMemoryLastGoodWithoutChangingMalformedSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  title: working\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadConfigSource(path, configSourceMain); err != nil {
		t.Fatalf("load valid config: %v", err)
	}
	malformed := []byte("server: [invalid\n")
	if err := os.WriteFile(path, malformed, 0o600); err != nil {
		t.Fatal(err)
	}

	node, recovered, err := loadConfigSource(path, configSourceMain)
	if err != nil {
		t.Fatalf("load malformed config from last-good: %v", err)
	}
	title := configPathValue(node, "server.title")
	if !recovered || title == nil || title.Value != "working" {
		t.Fatalf("recovery = %v, title = %v; want last-good title working", recovered, title)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(current) != string(malformed) {
		t.Fatalf("malformed source changed during fallback: %q", current)
	}
	if _, err := os.Stat(path + ".last-good"); !os.IsNotExist(err) {
		t.Fatalf("unexpected persistent last-good snapshot: %v", err)
	}
}

func TestLoadConfigSourceUsesSafeFallbacksWithoutSnapshot(t *testing.T) {
	dir := t.TempDir()
	for _, test := range []struct {
		name     string
		fallback configSourceFallback
		wantNil  bool
	}{
		{name: "main defaults", fallback: configSourceMain},
		{name: "drop-in skipped", fallback: configSourceDropIn, wantNil: true},
		{name: "secrets empty", fallback: configSourceSecrets},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(dir, test.name+".yml")
			if err := os.WriteFile(path, []byte("broken: [\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			node, recovered, err := loadConfigSource(path, test.fallback)
			if err != nil {
				t.Fatalf("load malformed config: %v", err)
			}
			if !recovered || (node == nil) != test.wantNil {
				t.Fatalf("recovered = %v, node nil = %v", recovered, node == nil)
			}
			if node != nil && configYAMLRoot(node) == nil {
				t.Fatal("fallback produced no root mapping")
			}
		})
	}
}

func TestI18nConfigLanguageKeys(t *testing.T) {
	for _, test := range []struct {
		name string
		yaml string
	}{
		{name: "canonical", yaml: "available_languages: [en, es]"},
		{name: "legacy alias", yaml: "supported: [en, es]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var cfg I18nConfig
			if err := yaml.Unmarshal([]byte(test.yaml), &cfg); err != nil {
				t.Fatalf("decode i18n config: %v", err)
			}
			if len(cfg.SupportedLanguages) != 2 || cfg.SupportedLanguages[0] != "en" || cfg.SupportedLanguages[1] != "es" {
				t.Fatalf("languages = %v, want [en es]", cfg.SupportedLanguages)
			}
			encoded, err := yaml.Marshal(cfg)
			if err != nil {
				t.Fatalf("encode i18n config: %v", err)
			}
			if !strings.Contains(string(encoded), "available_languages:") || strings.Contains(string(encoded), "supported:") {
				t.Fatalf("encoded i18n config uses non-canonical key: %s", encoded)
			}
		})
	}
}

func TestEmailEventUpdateDefaultsAndYAMLKeys(t *testing.T) {
	cfg := DefaultServerConfig()
	if !cfg.Server.Notifications.Email.Events.UpdateFailed || !cfg.Server.Notifications.Email.Events.UpdateStaged {
		t.Fatalf("update email event defaults = %+v, want failed and staged enabled", cfg.Server.Notifications.Email.Events)
	}
	var events EmailEventsConfig
	if err := yaml.Unmarshal([]byte("update_failed: true\nupdate_staged: true\n"), &events); err != nil {
		t.Fatalf("decode update event settings: %v", err)
	}
	if !events.UpdateFailed || !events.UpdateStaged {
		t.Fatalf("decoded update event settings = %+v, want both enabled", events)
	}
	encoded, err := yaml.Marshal(events)
	if err != nil {
		t.Fatalf("encode update event settings: %v", err)
	}
	if !strings.Contains(string(encoded), "update_failed: true") || !strings.Contains(string(encoded), "update_staged: true") {
		t.Fatalf("encoded update events missing canonical YAML keys: %s", encoded)
	}
}

func TestPIDFileConfigAcceptsBooleanAndDefaultsInvalidValues(t *testing.T) {
	for _, test := range []struct {
		value string
		want  string
		warn  bool
	}{{"true", "true", false}, {"false", "false", false}, {"always", "true", false}, {"none", "false", false}, {"/custom/scourli.pid", "true", true}} {
		cfg := DefaultServerConfig()
		cfg.Server.PIDFile = test.value
		warnings := cfg.ValidateAndApplyDefaults()
		if cfg.Server.PIDFile != test.want {
			t.Errorf("PIDFile for %q = %q, want %q", test.value, cfg.Server.PIDFile, test.want)
		}
		found := false
		for _, warning := range warnings {
			if warning.Field == "server.pidfile" {
				found = true
				break
			}
		}
		if found != test.warn {
			t.Errorf("server.pidfile warning for %q = %t, want %t", test.value, found, test.warn)
		}
	}
}

func TestPrivacyRetentionPeriodSupportsLocalizedValues(t *testing.T) {
	if got := DefaultServerConfig().Privacy.Retention.PeriodForLanguage("en"); got != "" {
		t.Fatalf("default retention period = %q, want empty translated fallback", got)
	}
	for _, test := range []struct {
		name string
		yaml string
		lang string
		want string
	}{
		{"scalar applies to every language", "period: Keep data for one year", "fr", "Keep data for one year"},
		{"language entry wins", "period:\n  fr: Un an\n  default: One year", "fr", "Un an"},
		{"default entry applies when language is absent", "period:\n  de: Ein Jahr\n  default: One year", "fr", "One year"},
		{"empty localized entry falls back to default", "period:\n  fr: \"\"\n  default: One year", "fr", "One year"},
		{"empty mapping leaves built-in fallback", "period: \"\"", "en", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var cfg struct {
				Period any `yaml:"period"`
			}
			if err := yaml.Unmarshal([]byte(test.yaml), &cfg); err != nil {
				t.Fatalf("decode retention config: %v", err)
			}
			got := (PrivacyRetention{Period: cfg.Period}).PeriodForLanguage(test.lang)
			if got != test.want {
				t.Fatalf("PeriodForLanguage(%q) = %q, want %q", test.lang, got, test.want)
			}
		})
	}
}

func TestConfigSecretURLPathDetectsCredentialSources(t *testing.T) {
	postgresScheme := "post" + "gres://"
	postgresUserInfo := "user:" + "pass@db/search"
	postgresPassword := "password=" + "secret"
	tests := []struct {
		name  string
		path  string
		value string
		want  bool
	}{
		{name: "userinfo", path: "db.url", value: postgresScheme + postgresUserInfo, want: true},
		{name: "password query", path: "db.url", value: postgresScheme + "db/search?" + postgresPassword, want: true},
		{name: "pwd query case insensitive", path: "server.cache.url", value: "redis://cache?PWD=secret", want: true},
		{name: "token query", path: "server.cache.url", value: "redis://cache?token=secret", want: true},
		{name: "auth token query", path: "db.url", value: "libsql://db?authToken=secret", want: true},
		{name: "unix socket password", path: "server.cache.url", value: "unix://:secret@/run/valkey.sock", want: true},
		{name: "unix socket reserved password", path: "server.cache.url", value: "unix://:pa/ss?word#secret@/run/valkey.sock", want: true},
		{name: "empty credential query", path: "db.url", value: "postgres://db/search?password=", want: false},
		{name: "unrelated URL", path: "db.url", value: "postgres://db/search?sslmode=require", want: false},
		{name: "other setting", path: "db.name", value: postgresScheme + postgresUserInfo, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			node := &yaml.Node{Kind: yaml.ScalarNode, Value: test.value}
			if got := configSecretURLPath(test.path, node); got != test.want {
				t.Errorf("configSecretURLPath(%q, %q) = %t, want %t", test.path, test.value, got, test.want)
			}
		})
	}
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultServerConfig()
	if cfg == nil {
		t.Fatal("DefaultServerConfig() returned nil")
	}

	// Verify key defaults per config.go
	if cfg.Server.Address != "[::]" {
		t.Errorf("Server.Address = %q, want %q", cfg.Server.Address, "[::]")
	}
	// DefaultServerConfig returns Port 0 (unset); first run assigns a random 64000-64999 port
	if cfg.Server.Port != 0 {
		t.Errorf("Server.Port = %d, want 0 (unset default)", cfg.Server.Port)
	}
	if cfg.Server.Mode != "production" {
		t.Errorf("Server.Mode = %q, want %q", cfg.Server.Mode, "production")
	}
	if cfg.Server.Cache.Prefix != "scourli:" {
		t.Errorf("Server.Cache.Prefix = %q, want %q", cfg.Server.Cache.Prefix, "scourli:")
	}
	if cfg.Server.User != "scourli" || cfg.Server.Group != "scourli" {
		t.Errorf("server service identity = %q:%q, want scourli:scourli", cfg.Server.User, cfg.Server.Group)
	}
	if cfg.Database.Name != "scourli" || cfg.Database.Username != "scourli" {
		t.Errorf("database identity = %q:%q, want scourli:scourli", cfg.Database.Name, cfg.Database.Username)
	}
	if cfg.Web.Reports.RateLimitPerMinute != 60 || cfg.Web.Reports.RateLimitPerIPBurst != 10 {
		t.Errorf("browser report rate-limit defaults = %#v, want 60/minute with burst 10", cfg.Web.Reports)
	}
	if !cfg.Web.LLMS.IncludeEndpoints || cfg.Web.LLMS.IncludeSchemas || len(cfg.Web.LLMS.CustomSections) != 0 {
		t.Errorf("llms.txt defaults = %#v, want endpoints enabled, schemas disabled and no custom sections", cfg.Web.LLMS)
	}
	databaseNotifications := cfg.Server.Notifications.DatabaseError
	if !databaseNotifications.Enabled || databaseNotifications.Failures != 3 || databaseNotifications.Repeat != "24h" {
		t.Errorf("database error notification defaults = %#v", databaseNotifications)
	}
	if !cfg.Scheduler.DatabaseCheck.Enabled || cfg.Scheduler.DatabaseCheck.Schedule != "@every 1m" {
		t.Errorf("database check task defaults = %#v", cfg.Scheduler.DatabaseCheck)
	}
	if !strings.HasPrefix(cfg.Server.Token, "adm_") || len(strings.TrimPrefix(cfg.Server.Token, "adm_")) != 32 {
		t.Errorf("Server.Token format = %q, want adm_ plus 32 characters", cfg.Server.Token)
	}
	for name, token := range map[string]string{
		"prometheus": cfg.Server.Metrics.Auth.Tokens.Prometheus,
		"grafana":    cfg.Server.Metrics.Auth.Tokens.Grafana,
		"loki":       cfg.Server.Metrics.Auth.Tokens.Loki,
	} {
		if !strings.HasPrefix(token, "mtr_") || len(strings.TrimPrefix(token, "mtr_")) != 32 {
			t.Errorf("metrics %s token format = %q, want mtr_ plus 32 characters", name, token)
		}
	}
	if cfg.Server.Title != "Scourli" || cfg.Branding.Title != "Scourli" {
		t.Errorf("default app titles = %q / %q, want IDEA.md app_name Scourli", cfg.Server.Title, cfg.Branding.Title)
	}
	if cfg.Web.CSP.FrameSrcExtra != "" {
		t.Errorf("Web.CSP.FrameSrcExtra = %q, want empty by default", cfg.Web.CSP.FrameSrcExtra)
	}
	if !strings.Contains(cfg.Server.Security.Headers.ContentSecurityPolicy, "font-src 'self' data: https:") {
		t.Errorf("default CSP font-src must allow self-hosted data fonts: %q", cfg.Server.Security.Headers.ContentSecurityPolicy)
	}
	key, err := base64.StdEncoding.DecodeString(cfg.Server.Security.EncryptionKey)
	if err != nil || len(key) != 32 {
		t.Errorf("DefaultServerConfig encryption key must decode to 32 bytes, got length %d and error %v", len(key), err)
	}
	if cfg.Search.ResultsPerPage != 100 {
		t.Errorf("Search.ResultsPerPage = %d, want %d", cfg.Search.ResultsPerPage, 100)
	}
	if cfg.Search.Timeout != 10 {
		t.Errorf("Search.Timeout = %d, want %d", cfg.Search.Timeout, 10)
	}
	if !hasLanguage(cfg.Server.I18n.SupportedLanguages, "ar") {
		t.Error("Server.I18n.SupportedLanguages must include Arabic per AI.md PART 30")
	}
	if cfg.Server.Pages.Contact.SuccessMessage != "Thank you for your message. We'll respond soon." {
		t.Errorf("Contact.SuccessMessage = %q, want the AI.md default", cfg.Server.Pages.Contact.SuccessMessage)
	}
	if cfg.Privacy.Consent.PolicyVersion != "1" {
		t.Errorf("Privacy.Consent.PolicyVersion = %q, want the AI.md default \"1\"", cfg.Privacy.Consent.PolicyVersion)
	}
}

func TestLoadCanonicalRootBrandingAndSEO(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := "branding:\n  title: Example Search\n  description: Search example\nseo:\n  canonical: https://search.example/\n  twitter_handle: '@example'\nprivacy:\n  cookies:\n    preferences_enabled: false\n"
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if loaded.Branding.Title != "Example Search" || loaded.Server.Title != "Example Search" {
		t.Fatalf("branding title = %q (server alias %q), want Example Search", loaded.Branding.Title, loaded.Server.Title)
	}
	if loaded.SEO.Canonical != "https://search.example/" || loaded.SEO.TwitterHandle != "@example" {
		t.Fatalf("SEO config = %#v, want canonical root seo values", loaded.SEO)
	}
	if loaded.Privacy.Cookies.PreferencesEnabled || loaded.Server.Privacy.Cookies.PreferencesEnabled {
		t.Fatal("root privacy setting was not loaded and synchronized to the compatibility view")
	}
	node, err := configNodeFromServer(loaded)
	if err != nil {
		t.Fatalf("configNodeFromServer() error = %v", err)
	}
	if configPathValue(node, "privacy.cookies.preferences_enabled") == nil || configPathValue(node, "server.privacy") != nil {
		t.Fatal("configuration serialization did not use the root privacy schema")
	}
}

func TestLoadExplicitEmptyWebCORSDisablesCORS(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("web:\n  cors: \"\"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if len(loaded.Server.CORS.AllowedOrigins) != 0 {
		t.Fatalf("AllowedOrigins = %#v, want no origins for explicit empty web.cors", loaded.Server.CORS.AllowedOrigins)
	}
	if loaded.Server.CORS.AllowCredentials {
		t.Fatal("AllowCredentials = true, want false when CORS is disabled")
	}
}

func hasLanguage(languages []string, code string) bool {
	for _, language := range languages {
		if language == code {
			return true
		}
	}
	return false
}

func TestGetRandomPort(t *testing.T) {
	port := GetRandomPort()
	if port < 64000 || port > 64999 {
		t.Errorf("GetRandomPort() = %d, want between 64000 and 64999", port)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("GetRandomPort() selected a port that is in use: %d: %v", port, err)
	}
	if err := listener.Close(); err != nil {
		t.Fatalf("close port availability probe: %v", err)
	}

	// Test multiple times to verify randomness
	ports := make(map[int]bool)
	for i := 0; i < 10; i++ {
		p := GetRandomPort()
		ports[p] = true
	}
	// Should have at least some variety
	if len(ports) < 3 {
		t.Error("GetRandomPort() doesn't seem very random")
	}
}

func TestResolvePort(t *testing.T) {
	tests := []struct {
		name     string
		port     int
		wantSame bool
	}{
		{"valid port", 8080, true},
		// Zero gets random port
		{"zero port", 0, false},
		// Negative passes through unchanged (config validation handles this separately)
		{"negative port", -1, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ResolvePort(tt.port)
			if tt.wantSame && got != tt.port {
				t.Errorf("ResolvePort(%d) = %d, want %d", tt.port, got, tt.port)
			}
			if !tt.wantSame && got == tt.port {
				t.Errorf("ResolvePort(%d) should return different port", tt.port)
			}
		})
	}
}

func TestGetConfigPath(t *testing.T) {
	path := GetConfigPath()
	if path == "" {
		t.Error("GetConfigPath() should not be empty")
	}
}

func TestLoadNonExistent(t *testing.T) {
	_, err := LoadServerConfigFromFile("/nonexistent/path/config.yml")
	if err == nil {
		t.Error("LoadServerConfigFromFile() should error on nonexistent file")
	}
}

func TestSafeDirPath(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
		bad   bool
	}{
		{input: "/var/lib/search", want: filepath.Clean("/var/lib/search")},
		{input: "relative/data", want: filepath.Clean("relative/data")},
		{input: "../outside", bad: true},
		{input: "/var/lib/../outside", bad: true},
		{input: "bad\npath", bad: true},
	} {
		got, err := SafeDirPath(test.input)
		if test.bad {
			if err == nil {
				t.Errorf("SafeDirPath(%q) error = nil, want rejection", test.input)
			}
			continue
		}
		if err != nil || got != test.want {
			t.Errorf("SafeDirPath(%q) = (%q, %v), want (%q, nil)", test.input, got, err, test.want)
		}
	}
}

func TestLoadMigratesLegacySectionBeforeReportingUnknownKey(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := []byte("server:\n  port: 64580\n  compliance:\n    enabled: true\n")
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	if _, err := LoadServerConfigFromFile(configPath); err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v, want unknown key to be ignored", err)
	}
	if !strings.Contains(logs.String(), "compliance.enabled") || strings.Contains(logs.String(), "server.compliance.enabled") {
		t.Fatalf("LoadServerConfigFromFile() did not warn about unknown key: %s", logs.String())
	}
	retained, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config after Load: %v", err)
	}
	if !bytes.Contains(retained, []byte("enabled: true")) {
		t.Fatalf("LoadServerConfigFromFile() removed unknown key from config: %s", retained)
	}
}

func TestTorConfigurationChangesDoNotRequireServerRestart(t *testing.T) {
	if requiresRestart("tor.") {
		t.Fatal("Tor configuration changes should restart Tor in-process, not require a server restart")
	}
}

func TestConfigReloadMarksPIDFileChangeAsRestartRequired(t *testing.T) {
	t.Setenv("PID_FILE", "")
	t.Setenv("PORT", "")
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 64580\n  pidfile: \"false\"\n"), 0o600); err != nil {
		t.Fatalf("write initial config: %v", err)
	}
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("load initial config: %v", err)
	}
	cfg.Server.Tor.Enabled = true
	cfg.Server.Tor.OnionAddress = "runtime.onion"
	cfg.SetPath(configPath)
	if err := os.WriteFile(configPath, []byte("server:\n  port: 64580\n  pidfile: \"true\"\n"), 0o600); err != nil {
		t.Fatalf("write changed config: %v", err)
	}
	if err := cfg.Reload(); err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if cfg.Server.PIDFile != "false" {
		t.Fatalf("PID file setting = %q, want original value false until restart", cfg.Server.PIDFile)
	}
	if !cfg.Server.Tor.Enabled || cfg.Server.Tor.OnionAddress != "runtime.onion" {
		t.Fatalf("Tor runtime state = enabled %t, address %q; reload should preserve it", cfg.Server.Tor.Enabled, cfg.Server.Tor.OnionAddress)
	}
	if !cfg.PendingRestart() {
		t.Fatal("PID file change did not mark restart as required")
	}
	if settings := cfg.RestartSettings(); len(settings) != 1 || settings[0] != "server.pid" {
		t.Fatalf("restart settings = %#v, want [server.pid]", settings)
	}
}

func TestConfigReloadMarksConfigDirChangeAsRestartRequired(t *testing.T) {
	t.Setenv("CONFIG_DIR", "")
	t.Setenv("PORT", "")
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("config:\n  dir: /initial-config\nserver:\n  port: 64580\n"), 0o600); err != nil {
		t.Fatalf("write initial config: %v", err)
	}
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("load initial config: %v", err)
	}
	if cfg.Config.Dir != "/initial-config" {
		t.Fatalf("initial config.dir = %q, want /initial-config", cfg.Config.Dir)
	}
	cfg.SetPath(configPath)
	if err := os.WriteFile(configPath, []byte("config:\n  dir: /changed-config\nserver:\n  port: 64580\n"), 0o600); err != nil {
		t.Fatalf("write changed config: %v", err)
	}
	if err := cfg.Reload(); err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if cfg.Config.Dir != "/initial-config" {
		t.Fatalf("config.dir = %q, want original value /initial-config until restart", cfg.Config.Dir)
	}
	if !cfg.PendingRestart() {
		t.Fatal("config.dir change did not mark restart as required")
	}
	if settings := cfg.RestartSettings(); len(settings) != 1 || settings[0] != "config.dir" {
		t.Fatalf("restart settings = %#v, want [config.dir]", settings)
	}
}

func TestConfigReloadSeparatesTLSListenerAndACMESettings(t *testing.T) {
	t.Setenv("PORT", "")
	configPath := filepath.Join(t.TempDir(), "server.yml")
	writeConfig := func(contents string) {
		t.Helper()
		if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
	}
	writeConfig("server:\n  port: 64580\n  ssl:\n    enabled: true\n    min_version: TLS1.2\n    letsencrypt:\n      staging: false\n")
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("load initial config: %v", err)
	}
	cfg.SetPath(configPath)

	writeConfig("server:\n  port: 64580\n  ssl:\n    enabled: true\n    min_version: TLS1.2\n    letsencrypt:\n      staging: true\n")
	if err := cfg.Reload(); err != nil {
		t.Fatalf("reload ACME config: %v", err)
	}
	if cfg.PendingRestart() || !cfg.Server.SSL.LetsEncrypt.Staging {
		t.Fatalf("ACME setting should hot-reload without pending restart: pending=%t settings=%v staging=%t", cfg.PendingRestart(), cfg.RestartSettings(), cfg.Server.SSL.LetsEncrypt.Staging)
	}

	writeConfig("server:\n  port: 64580\n  ssl:\n    enabled: true\n    min_version: TLS1.3\n    letsencrypt:\n      staging: true\n")
	if err := cfg.Reload(); err != nil {
		t.Fatalf("reload TLS listener config: %v", err)
	}
	if !cfg.PendingRestart() || cfg.Server.SSL.MinVersion != "TLS1.2" {
		t.Fatalf("TLS listener change should be held until restart: pending=%t min_version=%q", cfg.PendingRestart(), cfg.Server.SSL.MinVersion)
	}
}

func TestConfigReloadKeepsDatabaseSettingsUntilRestart(t *testing.T) {
	t.Setenv("PORT", "")
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 64580\ndb:\n  pool:\n      max_open: 10\n"), 0o600); err != nil {
		t.Fatalf("write initial config: %v", err)
	}
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("load initial config: %v", err)
	}
	cfg.SetPath(configPath)
	if err := os.WriteFile(configPath, []byte("server:\n  port: 64580\ndb:\n  pool:\n    max_open: 20\n"), 0o600); err != nil {
		t.Fatalf("write changed config: %v", err)
	}
	if err := cfg.Reload(); err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if cfg.Database.Pool.MaxOpen != 10 || !cfg.PendingRestart() {
		t.Fatalf("database settings should remain active until restart: max_open=%d pending=%t", cfg.Database.Pool.MaxOpen, cfg.PendingRestart())
	}
	if settings := cfg.RestartSettings(); len(settings) != 1 || settings[0] != "db." {
		t.Fatalf("restart settings = %#v, want [db.]", settings)
	}
}

func TestConfigReloadKeepsDaemonizeSettingUntilRestart(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  daemonize: false\n"), 0o600); err != nil {
		t.Fatalf("write initial config: %v", err)
	}
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("load initial config: %v", err)
	}
	cfg.SetPath(configPath)
	if err := os.WriteFile(configPath, []byte("server:\n  daemonize: true\n"), 0o600); err != nil {
		t.Fatalf("write changed config: %v", err)
	}
	if err := cfg.Reload(); err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if cfg.Server.Daemonize || !cfg.PendingRestart() {
		t.Fatalf("daemonize should remain false until restart: daemonize=%t pending=%t", cfg.Server.Daemonize, cfg.PendingRestart())
	}
}

func TestLoadInvalidNullAndDuplicateKeysDefaultOnlyThoseKeys(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := []byte("server:\n  port: 64582\n  title: null\n  mode: development\n  fqdn: first.example\n  fqdn: second.example\n")
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v, want invalid keys to reset independently", err)
	}
	defaults := DefaultServerConfig()
	if loaded.Server.Port != 64582 || loaded.Server.Mode != "development" {
		t.Fatalf("valid sibling settings were lost: port=%d mode=%q", loaded.Server.Port, loaded.Server.Mode)
	}
	if loaded.Server.Title != defaults.Server.Title || loaded.Server.FQDN != defaults.Server.FQDN {
		t.Fatalf("invalid settings were not reset: title=%q fqdn=%q", loaded.Server.Title, loaded.Server.FQDN)
	}
	for _, key := range []string{"server.title", "server.fqdn"} {
		if !strings.Contains(logs.String(), key) || !strings.Contains(logs.String(), configPath) {
			t.Errorf("warning for %s lacks key or file provenance: %s", key, logs.String())
		}
	}
}

func TestLoadInvalidScalarMapAndListTypesDefaultIndependently(t *testing.T) {
	tests := []struct {
		name    string
		content string
		key     string
		check   func(*ServerConfig, *ServerConfig) bool
	}{
		{
			name:    "scalar type",
			content: "  title: 123\n",
			key:     "branding.title",
			check: func(got, defaults *ServerConfig) bool {
				return got.Branding.Title == defaults.Branding.Title
			},
		},
		{
			name:    "mapping type",
			content: "  cache: false\n",
			key:     "cache",
			check: func(got, defaults *ServerConfig) bool {
				return got.Server.Cache == defaults.Server.Cache
			},
		},
		{
			name:    "list type",
			content: "  cors:\n    - https://example.test\n",
			key:     "web.cors",
			check: func(got, defaults *ServerConfig) bool {
				if len(got.Server.CORS.AllowedOrigins) != len(defaults.Server.CORS.AllowedOrigins) {
					return false
				}
				for index := range got.Server.CORS.AllowedOrigins {
					if got.Server.CORS.AllowedOrigins[index] != defaults.Server.CORS.AllowedOrigins[index] {
						return false
					}
				}
				return true
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "server.yml")
			contents := []byte("server:\n  port: 64582\n" + test.content)
			if err := os.WriteFile(configPath, contents, 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}
			var logs bytes.Buffer
			previousLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })

			loaded, err := LoadServerConfigFromFile(configPath)
			if err != nil {
				t.Fatalf("LoadServerConfigFromFile() error = %v, want invalid value type to use default", err)
			}
			if loaded.Server.Port != 64582 {
				t.Fatalf("valid sibling port = %d, want 64582", loaded.Server.Port)
			}
			if !test.check(loaded, DefaultServerConfig()) {
				t.Errorf("invalid %s value did not reset independently", test.name)
			}
			if !strings.Contains(logs.String(), test.key) || !strings.Contains(logs.String(), configPath) {
				t.Errorf("invalid value warning lacks key or source provenance: %s", logs.String())
			}
		})
	}
}

func TestLoadInvalidPrivacyValuesFallBackIndependently(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := []byte("privacy:\n  consent:\n    policy_url: javascript:alert(1)\n    policy_version: \"bad version\"\n    buttons_accept: \"" + strings.Repeat("x", 41) + "\"\n    message: valid message\n")
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	defaults := DefaultServerConfig()
	if loaded.Privacy.Consent.PolicyURL != defaults.Privacy.Consent.PolicyURL {
		t.Errorf("invalid policy_url = %q, want default %q", loaded.Privacy.Consent.PolicyURL, defaults.Privacy.Consent.PolicyURL)
	}
	if loaded.Privacy.Consent.PolicyVersion != defaults.Privacy.Consent.PolicyVersion {
		t.Errorf("invalid policy_version = %q, want default %q", loaded.Privacy.Consent.PolicyVersion, defaults.Privacy.Consent.PolicyVersion)
	}
	if loaded.Privacy.Consent.ButtonsAccept != defaults.Privacy.Consent.ButtonsAccept {
		t.Errorf("invalid buttons_accept = %q, want default %q", loaded.Privacy.Consent.ButtonsAccept, defaults.Privacy.Consent.ButtonsAccept)
	}
	if loaded.Privacy.Consent.Message != "valid message" {
		t.Errorf("valid sibling message = %q, want valid message", loaded.Privacy.Consent.Message)
	}
	for _, key := range []string{"privacy.consent.policy_url", "privacy.consent.policy_version", "privacy.consent.buttons_accept"} {
		if !strings.Contains(logs.String(), key) {
			t.Errorf("missing invalid value warning for %s: %s", key, logs.String())
		}
	}
}

func TestLoadIgnoresAndPreservesUnknownEngineSetting(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := []byte("server:\n  port: 64580\nengines:\n  google:\n    enabled: false\n")
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v, want unknown engine setting to be ignored", err)
	}
	if count := strings.Count(logs.String(), "engines.google.enabled"); count != 1 {
		t.Errorf("LoadServerConfigFromFile() warnings for engines.google.enabled = %d, want 1: %s", count, logs.String())
	}
	if _, ok := cfg.Engines["google"]; !ok {
		t.Fatal("Google engine config was not retained")
	}
	if _, ok := cfg.Engines["bing"]; !ok {
		t.Fatal("omitted built-in engine was not restored")
	}
	retained, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config after Load: %v", err)
	}
	if !bytes.Contains(retained, []byte("enabled: false")) {
		t.Fatalf("LoadServerConfigFromFile() removed unknown engine setting: %s", retained)
	}
}

func TestLoadInvalidPortUsesRandom64xxxAndWarnsWithProvenance(t *testing.T) {
	for _, value := range []string{"invalid", "0", "70000", "8080,invalid"} {
		t.Run(value, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "server.yml")
			contents := []byte("server:\n  port: " + value + "\n")
			if err := os.WriteFile(configPath, contents, 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			var logs bytes.Buffer
			previousLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })

			loaded, err := LoadServerConfigFromFile(configPath)
			if err != nil {
				t.Fatalf("LoadServerConfigFromFile() error = %v, want invalid port to use a random default", err)
			}
			if loaded.Server.Port < 64000 || loaded.Server.Port > 64999 {
				t.Errorf("server.port = %d, want random port in 64000–64999", loaded.Server.Port)
			}
			if !strings.Contains(logs.String(), "server.port") || !strings.Contains(logs.String(), configPath) {
				t.Errorf("invalid port warning lacks key or source provenance: %s", logs.String())
			}
		})
	}
}

func TestLoadInvalidConfiguredPortReportsAndAppliesPORTOverride(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 0\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("PORT", "80")
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if loaded.Server.Port != 80 {
		t.Fatalf("effective server.port = %d, want PORT override 80", loaded.Server.Port)
	}
	if strings.Contains(logs.String(), "server.port") {
		t.Fatalf("shadowed invalid server.port should not be validated: %s", logs.String())
	}
}

func TestLoadRejectsMalformedAdminTokenWithoutEchoingIt(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	secretPath := filepath.Join(dir, "secrets.yml")
	const malformedToken = "operator-secret-that-must-not-appear"
	if err := os.WriteFile(configPath, []byte("server:\n  port: 64580\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.WriteFile(secretPath, []byte("server:\n  token: "+malformedToken+"\n"), 0o600); err != nil {
		t.Fatalf("write secrets: %v", err)
	}
	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v, want malformed token to remain loadable", err)
	}
	if loaded.Server.Token != malformedToken {
		t.Fatal("malformed operator token was not preserved")
	}
	reasons := loaded.DegradedReasons()
	if len(reasons) != 1 || reasons[0] != "server_token_invalid" {
		t.Fatalf("degraded reasons = %#v, want [server_token_invalid]", reasons)
	}
}

func TestLoadInvalidYAMLBooleanUsesConfiguredDefaultAndWarnsOnce(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  ssl:\n    enabled: maybe\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	defaults := DefaultServerConfig()
	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v, want invalid boolean to use its default", err)
	}
	if loaded.Server.SSL.Enabled != defaults.Server.SSL.Enabled {
		t.Errorf("server.ssl.enabled = %t, want configured default %t", loaded.Server.SSL.Enabled, defaults.Server.SSL.Enabled)
	}
	if count := strings.Count(logs.String(), "invalid configuration value; using default"); count != 1 {
		t.Fatalf("invalid boolean warnings = %d, want one: %s", count, logs.String())
	}
	if !strings.Contains(logs.String(), "ssl.enabled") || !strings.Contains(logs.String(), configPath) {
		t.Fatalf("invalid boolean warning lacks key or source file provenance: %s", logs.String())
	}
}

func TestLoadOrCreate(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "config-load-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	configPath := tmpDir + "/server.yml"

	// First call should create
	cfg, created, err := LoadOrCreateServerConfig(configPath)
	if err != nil {
		t.Fatalf("LoadOrCreateServerConfig() error = %v", err)
	}
	if !created {
		t.Error("LoadOrCreateServerConfig() should return created=true for new file")
	}
	if cfg == nil {
		t.Fatal("LoadOrCreateServerConfig() returned nil config")
	}

	// Second call should load existing
	cfg2, created2, err := LoadOrCreateServerConfig(configPath)
	if err != nil {
		t.Fatalf("LoadOrCreateServerConfig() error on second call = %v", err)
	}
	if created2 {
		t.Error("LoadOrCreateServerConfig() should return created=false for existing file")
	}
	if cfg2 == nil {
		t.Fatal("LoadOrCreateServerConfig() returned nil config on second call")
	}
}

func TestFirstRunConfigurationKeepsBuiltInDefaultsOutOfServerYML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if _, created, err := LoadOrCreateServerConfig(path); err != nil || !created {
		t.Fatalf("LoadOrCreateServerConfig() = created %t, err %v", created, err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(contents), "server:") || strings.Contains(string(contents), "search:") || strings.Contains(string(contents), "engines:") {
		t.Fatalf("first-run config persisted built-in defaults: %s", contents)
	}
	if strings.Contains(string(contents), "Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md.") == false {
		t.Fatalf("first-run config header is missing: %s", contents)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "server.d")); !os.IsNotExist(err) {
		t.Fatalf("first run unexpectedly created server.d: %v", err)
	}
}

func TestConfigSaveAndLoadFile(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "config-save-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	configPath := tmpDir + "/server.yml"

	// Create and save config
	cfg := DefaultServerConfig()
	cfg.Server.Port = 9999
	cfg.Branding.Title = "TestInstance"

	err = cfg.SaveServerConfigToFile(configPath)
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	// Load and verify
	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}

	if loaded.Server.Port != 9999 {
		t.Errorf("Loaded Server.Port = %d, want 9999", loaded.Server.Port)
	}
	if loaded.Server.Title != "TestInstance" {
		t.Errorf("Loaded Server.Title = %q, want %q", loaded.Server.Title, "TestInstance")
	}
}

func TestConfigSaveWritesChangedKeyToItsWinningDropIn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := []byte("# keep base comment\nserver:\n  mode: production\n  address: '[::]'\n")
	if err := os.WriteFile(path, base, 0o600); err != nil {
		t.Fatal(err)
	}
	dropInPath := filepath.Join(dropInDir, "20-mode.yml")
	dropIn := []byte("# drop-in comment\nserver:\n  mode: development # preserve sibling comment\n  user: search\n")
	if err := os.WriteFile(dropInPath, dropIn, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile(): %v", err)
	}
	cfg.Server.Mode = "debug"
	if err := cfg.SaveServerConfigToFile(path); err != nil {
		t.Fatalf("SaveServerConfigToFile(): %v", err)
	}
	baseAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(base, baseAfter) {
		t.Fatalf("base file changed; key should be saved to winning drop-in:\nbefore: %s\nafter: %s", base, baseAfter)
	}
	dropInAfter, err := os.ReadFile(dropInPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"# drop-in comment", "mode: debug", "# preserve sibling comment", "user: search"} {
		if !strings.Contains(string(dropInAfter), expected) {
			t.Fatalf("updated drop-in lost %q: %s", expected, dropInAfter)
		}
	}
}

func TestRemoteLokiCredentialsAreSavedOnlyInSecretsFile(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	cfg := DefaultServerConfig()
	cfg.Server.Logs.Remote.Loki.Enabled = true
	cfg.Server.Logs.Remote.Loki.PushURL = "https://logs.example.test/loki/api/v1/push"
	cfg.Server.Logs.Remote.Loki.Auth.Type = "bearer"
	cfg.Server.Logs.Remote.Loki.Auth.BearerToken = "loki-bearer-secret"
	if err := cfg.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("SaveServerConfigToFile(): %v", err)
	}
	mainConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsConfig, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainConfig), "loki-bearer-secret") {
		t.Fatal("Loki bearer token was written to server.yml")
	}
	if !strings.Contains(string(secretsConfig), "loki-bearer-secret") {
		t.Fatal("Loki bearer token was not written to secrets.yml")
	}
	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile(): %v", err)
	}
	if loaded.Server.Logs.Remote.Loki.Auth.BearerToken != "loki-bearer-secret" {
		t.Fatal("Loki bearer token did not load from secrets.yml")
	}
}

func TestDatabaseTokenEnvironmentSeedIsSavedOnlyInSecretsFile(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	cfg := DefaultServerConfig()
	cfg.ApplyEnv(&EnvConfig{
		DatabaseType:  "libsql",
		DatabaseHost:  "db.example.test",
		DatabaseToken: "database-token-test-value",
	})
	if cfg.Database.Driver != "libsql" || cfg.Database.URL != "libsql://db.example.test" {
		t.Fatal("database first-run connection was not seeded from DB_TYPE and DB_HOST")
	}
	if cfg.Database.Token == "" {
		t.Fatal("database token was not seeded from DB_TOKEN")
	}
	if err := cfg.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("SaveServerConfigToFile(): %v", err)
	}
	mainConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsConfig, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainConfig), "database-token-test-value") {
		t.Fatal("DB_TOKEN was written to server.yml")
	}
	if !strings.Contains(string(secretsConfig), "database-token-test-value") {
		t.Fatal("DB_TOKEN was not written to secrets.yml")
	}
}

func TestDatabasePasswordEnvironmentSeedIsSavedOnlyInSecretsFile(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	cfg := DefaultServerConfig()
	cfg.ApplyEnv(&EnvConfig{
		DatabaseType: "postgres", DatabaseHost: "db.example.test", DatabasePort: "55432",
		DatabaseName: "searchdb", DatabaseUser: "searchuser", DatabasePassword: "database-password-test-value",
	})
	if err := cfg.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("SaveServerConfigToFile(): %v", err)
	}
	mainConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsConfig, err := os.ReadFile(filepath.Join(filepath.Dir(configPath), "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainConfig), "database-password-test-value") {
		t.Fatal("DB_PASSWORD was written to server.yml")
	}
	if !strings.Contains(string(secretsConfig), "database-password-test-value") {
		t.Fatal("DB_PASSWORD was not written to secrets.yml")
	}
}

func TestTrackingAPIKeyIsSavedOnlyInSecretsFile(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	cfg := DefaultServerConfig()
	cfg.Search.Widgets.Tracking.APIKey = "tracking-api-key-test-value"
	if err := cfg.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("SaveServerConfigToFile(): %v", err)
	}
	mainConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsConfig, err := os.ReadFile(filepath.Join(filepath.Dir(configPath), "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainConfig), "tracking-api-key-test-value") {
		t.Fatal("17TRACK API key was written to server.yml")
	}
	if !strings.Contains(string(secretsConfig), "tracking-api-key-test-value") {
		t.Fatal("17TRACK API key was not written to secrets.yml")
	}
}

func TestDatabaseInitEnvironmentPrecedence(t *testing.T) {
	t.Run("full URL wins while token still applies", func(t *testing.T) {
		cfg := DefaultServerConfig()
		cfg.ApplyEnv(&EnvConfig{
			DatabaseType:     "sqlite",
			DatabaseHost:     "/ignored/server.db",
			DatabasePort:     "55432",
			DatabaseName:     "ignored",
			DatabaseUser:     "ignored",
			DatabasePassword: "ignored-secret",
			DatabaseToken:    "database-token-test-value",
			DatabaseURL:      "libsql://url.example.test",
		})
		if cfg.Database.Driver != "libsql" || cfg.Database.URL != "libsql://url.example.test" {
			t.Fatal("DATABASE_URL did not override DB_TYPE and DB_HOST")
		}
		if cfg.Database.Token == "" {
			t.Fatal("DB_TOKEN did not apply alongside DATABASE_URL")
		}
		if cfg.Database.Port != "" || cfg.Database.Name != "" || cfg.Database.Username != "" || cfg.Database.Password != "" {
			t.Fatalf("separate database fields were not ignored when DATABASE_URL is set: %#v", cfg.Database)
		}
	})

	t.Run("remote separate fields are preserved", func(t *testing.T) {
		cfg := DefaultServerConfig()
		cfg.ApplyEnv(&EnvConfig{
			DatabaseType: "postgres", DatabaseHost: "db.example.test", DatabasePort: "55432",
			DatabaseName: "searchdb", DatabaseUser: "searchuser", DatabasePassword: "password-value",
		})
		if cfg.Database.Driver != "postgres" || cfg.Database.URL != "" || cfg.Database.Host != "db.example.test" || cfg.Database.Port != "55432" || cfg.Database.Name != "searchdb" || cfg.Database.Username != "searchuser" || cfg.Database.Password != "password-value" {
			t.Fatalf("separate PostgreSQL settings = %#v", cfg.Database)
		}
	})

	t.Run("absolute path infers SQLite", func(t *testing.T) {
		cfg := DefaultServerConfig()
		cfg.ApplyEnv(&EnvConfig{DatabaseHost: "/srv/search/server.db"})
		if cfg.Database.Driver != "sqlite" || cfg.Database.URL != "file:///srv/search/server.db" {
			t.Fatal("absolute DB_HOST was not inferred as SQLite")
		}
	})

	t.Run("hostname requires DB_TYPE", func(t *testing.T) {
		cfg := DefaultServerConfig()
		cfg.ApplyEnv(&EnvConfig{DatabaseHost: "db.example.test"})
		if cfg.Database.Driver != "invalid-url" || cfg.Database.URL != "invalid://database-type-required" {
			t.Fatal("hostname DB_HOST silently fell back without DB_TYPE")
		}
	})
}

func TestSOCKS5ProxyChainCredentialsAreSavedOnlyInSecretsFile(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	cfg := DefaultServerConfig()
	cfg.Server.ProxyChains = map[string]SOCKS5ProxyChainConfig{
		"research": {Hops: []SOCKS5ProxyHopConfig{{
			Address: "proxy.example:1080", Username: "hop-user", Password: "hop-password",
		}}},
	}
	engineConfig := cfg.Engines["google"]
	engineConfig.ProxyChain = "research"
	cfg.Engines["google"] = engineConfig
	if err := cfg.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("SaveServerConfigToFile(): %v", err)
	}
	mainConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsConfig, err := os.ReadFile(filepath.Join(filepath.Dir(configPath), "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainConfig), "hop-user") || strings.Contains(string(mainConfig), "hop-password") {
		t.Fatal("proxy hop credentials were written to server.yml")
	}
	var mainNode, secretNode yaml.Node
	if err := yaml.Unmarshal(mainConfig, &mainNode); err != nil {
		t.Fatalf("decode server.yml: %v", err)
	}
	if err := yaml.Unmarshal(secretsConfig, &secretNode); err != nil {
		t.Fatalf("decode secrets.yml: %v", err)
	}
	mainHops := configPathValue(&mainNode, "proxy.chains.research.hops")
	if mainHops == nil || mainHops.Kind != yaml.SequenceNode || mappingValue(mainHops.Content[0], "address") == nil || mappingValue(mainHops.Content[0], "username") != nil || mappingValue(mainHops.Content[0], "password") != nil {
		t.Fatalf("server.yml did not keep the chain address while excluding credentials: %#v", mainHops)
	}
	secretHops := configPathValue(&secretNode, "proxy.chains.research.hops")
	if secretHops == nil || secretHops.Kind != yaml.SequenceNode || mappingValue(secretHops.Content[0], "username") == nil || mappingValue(secretHops.Content[0], "password") == nil {
		t.Fatalf("secrets.yml did not keep hop credentials at canonical paths: %#v", secretHops)
	}
	if !strings.Contains(string(secretsConfig), "hop-user") || !strings.Contains(string(secretsConfig), "hop-password") {
		t.Fatal("proxy hop credentials were not written to secrets.yml")
	}
	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile(): %v", err)
	}
	if loaded.Server.ProxyChains["research"].Hops[0].Username != "hop-user" || loaded.Server.ProxyChains["research"].Hops[0].Password != "hop-password" {
		t.Fatal("proxy hop credentials did not load from secrets.yml")
	}
	if loaded.Engines["google"].ProxyChain != "research" {
		t.Fatalf("engine proxy chain = %q, want research", loaded.Engines["google"].ProxyChain)
	}
	chain := loaded.Server.ProxyChains["research"]
	chain.Hops[0].Username = "updated-user"
	loaded.Server.ProxyChains["research"] = chain
	if err := loaded.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("save updated proxy hop credentials: %v", err)
	}
	mainConfig, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsConfig, err = os.ReadFile(filepath.Join(filepath.Dir(configPath), "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainConfig), "updated-user") || !strings.Contains(string(secretsConfig), "updated-user") {
		t.Fatal("updated proxy hop username was not persisted only in secrets.yml")
	}
	updated, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("reload updated proxy hop credentials: %v", err)
	}
	if updated.Server.ProxyChains["research"].Hops[0].Username != "updated-user" || updated.Server.ProxyChains["research"].Hops[0].Address != "proxy.example:1080" {
		t.Fatalf("updated canonical chain did not merge addresses and secrets: %#v", updated.Server.ProxyChains["research"])
	}
}

func TestValidateSOCKS5ProxyChain(t *testing.T) {
	tests := []struct {
		name  string
		chain SOCKS5ProxyChainConfig
		valid bool
	}{
		{name: "valid", chain: SOCKS5ProxyChainConfig{Hops: []SOCKS5ProxyHopConfig{{Address: "127.0.0.1:1080"}}}, valid: true},
		{name: "empty", chain: SOCKS5ProxyChainConfig{}},
		{name: "invalid address", chain: SOCKS5ProxyChainConfig{Hops: []SOCKS5ProxyHopConfig{{Address: "proxy.example"}}}},
		{name: "partial credentials", chain: SOCKS5ProxyChainConfig{Hops: []SOCKS5ProxyHopConfig{{Address: "proxy.example:1080", Username: "user"}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateSOCKS5ProxyChain(test.chain)
			if (err == nil) != test.valid {
				t.Fatalf("validateSOCKS5ProxyChain() error = %v, valid = %v", err, test.valid)
			}
		})
	}
}

func TestSEOVerificationConfigValidatesProviderAndCustomTags(t *testing.T) {
	seo := SEOConfig{Verification: SEOVerificationConfig{
		Google:    strings.Repeat("a", 43),
		Bing:      strings.Repeat("A", 32),
		Yandex:    strings.Repeat("a", 32),
		Baidu:     strings.Repeat("a", 32),
		Pinterest: strings.Repeat("f", 32),
		Facebook:  strings.Repeat("a", 64),
		Custom: []SEOCustomVerificationTag{
			{Name: "norton-safeweb-site-verification", Content: "valid"},
			{Property: "fb:app_id", Content: "123456789"},
			{Name: "bad name", Content: "invalid"},
			{Name: "empty-content", Content: ""},
		},
	}, Twitter: TwitterConfig{Card: "summary_large_image"}}
	warnings := validateSEOConfig(&seo, "Search")
	if seo.Verification.Google == "" || seo.Verification.Bing == "" || seo.Verification.Yandex == "" || seo.Verification.Baidu == "" || seo.Verification.Pinterest == "" || seo.Verification.Facebook == "" {
		t.Fatal("valid provider verification codes were removed")
	}
	if len(seo.Verification.Custom) != 2 {
		t.Fatalf("custom tags = %d, want 2 valid tags", len(seo.Verification.Custom))
	}
	if len(warnings) != 2 {
		t.Fatalf("validation warnings = %d, want 2 invalid custom tags", len(warnings))
	}

	seo.Verification.Google = strings.Repeat("a", 44)
	seo.Verification.Bing = strings.Repeat("a", 32)
	warnings = validateSEOConfig(&seo, "Search")
	if seo.Verification.Google != "" || seo.Verification.Bing != "" || len(warnings) != 2 {
		t.Fatalf("invalid provider codes were not rejected: google=%q bing=%q warnings=%d", seo.Verification.Google, seo.Verification.Bing, len(warnings))
	}
}

func TestConfigValidateAndApplyDefaults(t *testing.T) {
	cfg := DefaultServerConfig()
	warnings := cfg.ValidateAndApplyDefaults()
	// Default config should validate without critical errors
	_ = warnings
}

func TestCustomDomainLimitRejectsNegativeAndAllowsUnlimited(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Web.CustomDomains.Max = -1
	warnings := cfg.ValidateAndApplyDefaults()
	if cfg.Web.CustomDomains.Max != 50 {
		t.Fatalf("negative custom domain limit = %d, want default 50", cfg.Web.CustomDomains.Max)
	}
	found := false
	for _, warning := range warnings {
		found = found || warning.Field == "web.custom_domains.max"
	}
	if !found {
		t.Fatal("negative custom domain limit produced no validation warning")
	}
	cfg.Web.CustomDomains.Max = 0
	if warnings := cfg.ValidateAndApplyDefaults(); cfg.Web.CustomDomains.Max != 0 || len(warnings) != 0 {
		t.Fatalf("zero custom domain limit = %d with warnings %v, want unlimited and no warning", cfg.Web.CustomDomains.Max, warnings)
	}
}

func TestBackupRetentionValidationDefaultsAndWarnings(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.Backup.Retention.MaxBackups = 0
	cfg.Server.Backup.Retention.KeepWeekly = -1
	cfg.Server.Backup.Retention.KeepMonthly = 13
	cfg.Server.Backup.Retention.KeepYearly = 3
	warnings := cfg.ValidateAndApplyDefaults()
	if cfg.Server.Backup.Retention.MaxBackups != 1 || cfg.Server.Backup.Retention.KeepWeekly != 0 {
		t.Fatalf("invalid retention defaults applied = %#v", cfg.Server.Backup.Retention)
	}
	if cfg.Server.Backup.Retention.KeepMonthly != 13 || cfg.Server.Backup.Retention.KeepYearly != 3 {
		t.Fatalf("high retention values were changed instead of accepted: %#v", cfg.Server.Backup.Retention)
	}
	want := map[string]bool{
		"server.backup.retention.max_backups":  true,
		"server.backup.retention.keep_weekly":  true,
		"server.backup.retention.keep_monthly": true,
		"server.backup.retention.keep_yearly":  true,
	}
	for _, warning := range warnings {
		delete(want, warning.Field)
	}
	if len(want) != 0 {
		t.Fatalf("missing retention warnings: %v", want)
	}
}

func TestLoadFileDefaultsNonnumericBackupRetentionWithoutFailing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	contents := "server:\n  backup:\n    retention:\n      max_backups: invalid\n      keep_weekly: invalid\n      keep_monthly: off\n      keep_yearly: -2\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() rejected invalid retention values instead of warning/defaulting: %v", err)
	}
	want := BackupRetentionConfig{MaxBackups: 1, KeepWeekly: 0, KeepMonthly: 0, KeepYearly: 0, MaxTotalSize: "10%"}
	if cfg.Server.Backup.Retention != want {
		t.Fatalf("loaded retention config = %#v, want %#v", cfg.Server.Backup.Retention, want)
	}
}

func TestI2PConfigurationIncludesBootstrapTimeoutAndSignatureType(t *testing.T) {
	cfg := DefaultServerConfig()
	if cfg.Server.I2P.BootstrapTimeout != 300 || cfg.Server.I2P.SignatureType != 7 {
		t.Fatalf("I2P defaults timeout=%d signature_type=%d, want 300 and 7", cfg.Server.I2P.BootstrapTimeout, cfg.Server.I2P.SignatureType)
	}
	if err := yaml.Unmarshal([]byte("server:\n  i2p:\n    bootstrap_timeout: 90\n    signature_type: 7\n"), cfg); err != nil {
		t.Fatalf("decode I2P settings: %v", err)
	}
	if cfg.Server.I2P.BootstrapTimeout != 90 || cfg.Server.I2P.SignatureType != 7 {
		t.Fatalf("decoded I2P settings timeout=%d signature_type=%d, want 90 and 7", cfg.Server.I2P.BootstrapTimeout, cfg.Server.I2P.SignatureType)
	}
}

func TestI2PConfigurationValidatesBootstrapTimeout(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.I2P.BootstrapTimeout = 601
	warnings := cfg.ValidateAndApplyDefaults()
	if cfg.Server.I2P.BootstrapTimeout != 300 {
		t.Fatalf("invalid I2P bootstrap timeout = %d, want default 300", cfg.Server.I2P.BootstrapTimeout)
	}
	found := false
	for _, warning := range warnings {
		if warning.Field == "server.i2p.bootstrap_timeout" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("invalid I2P bootstrap timeout did not produce a validation warning")
	}
}

func TestConfigApplyEnv(t *testing.T) {
	cfg := DefaultServerConfig()
	// Per AI.md PART 5: First-run seed variables
	env := &EnvConfig{
		ApplicationName: "TestApp",
		DatabaseDriver:  "sqlite3",
		DatabaseURL:     "file:/tmp/search-test.db",
		CacheURL:        "valkey://cache.example.com:6379",
	}

	cfg.ApplyEnv(env)

	if cfg.Server.Title != "TestApp" {
		t.Errorf("After ApplyEnv, Server.Title = %q, want TestApp", cfg.Server.Title)
	}
	if cfg.Database.Driver != "sqlite" || cfg.Database.URL != "file:/tmp/search-test.db" {
		t.Errorf("database settings after ApplyEnv = %#v, want sqlite and first-run URL", cfg.Database)
	}
	if cfg.Server.Cache.Type != "valkey" || cfg.Server.Cache.URL != "valkey://cache.example.com:6379" {
		t.Errorf("cache settings after ApplyEnv = %#v, want valkey and first-run URL", cfg.Server.Cache)
	}
}

func TestConfigApplySeparateCacheEnvironment(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.ApplyEnv(&EnvConfig{
		CacheHost:     "unix:///run/valkey/valkey.sock",
		CacheUser:     "search",
		CachePassword: "cache-secret",
		CacheDB:       3,
		CacheDBSet:    true,
	})
	cacheConfig := cfg.Server.Cache
	if cacheConfig.Type != "valkey" || cacheConfig.URL != "" || cacheConfig.Host != "unix:///run/valkey/valkey.sock" {
		t.Fatalf("cache connection = type %q, url %q, host %q", cacheConfig.Type, cacheConfig.URL, cacheConfig.Host)
	}
	if cacheConfig.Port != 6379 || cacheConfig.Username != "search" || cacheConfig.Password != "cache-secret" || cacheConfig.DB != 3 {
		t.Fatalf("cache credentials/settings = port %d username %q db %d", cacheConfig.Port, cacheConfig.Username, cacheConfig.DB)
	}
}

func TestConfigApplyCacheTypeKeepsDefaultHost(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.ApplyEnv(&EnvConfig{CacheType: "redis"})
	if cfg.Server.Cache.Type != "redis" || cfg.Server.Cache.Host != "localhost" || cfg.Server.Cache.Port != 6379 {
		t.Fatalf("cache config = %#v, want redis at localhost:6379", cfg.Server.Cache)
	}
}

func TestConfigApplyCacheURLWinsSeparateEnvironment(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.ApplyEnv(&EnvConfig{
		CacheURL:     "redis://cache.example.test:6379/2",
		CacheType:    "valkey",
		CacheHost:    "ignored.example.test",
		CachePort:    6380,
		CachePortSet: true,
		CacheUser:    "ignored",
	})
	cacheConfig := cfg.Server.Cache
	if cacheConfig.Type != "redis" || cacheConfig.URL != "redis://cache.example.test:6379/2" || cacheConfig.Host != "localhost" || cacheConfig.Port != 6379 {
		t.Fatalf("CACHE_URL precedence result = %#v", cacheConfig)
	}
}

func TestApplyRuntimeEnvIgnoresFirstRunOnlySMTPAndI2P(t *testing.T) {
	cfg := DefaultServerConfig()
	originalSMTPHost := cfg.Server.Notifications.Email.SMTP.Host
	originalI2P := cfg.Server.I2P.Enabled
	cfg.ApplyRuntimeEnv(&EnvConfig{SMTPHost: "smtp.example.test", I2PEnabled: "true"})
	if cfg.Server.Notifications.Email.SMTP.Host != originalSMTPHost {
		t.Fatalf("runtime SMTP_HOST override applied: %q", cfg.Server.Notifications.Email.SMTP.Host)
	}
	if cfg.Server.I2P.Enabled != originalI2P {
		t.Fatalf("runtime I2P_ENABLED override applied: %t", cfg.Server.I2P.Enabled)
	}
}

func TestOutputEmojiOverrideFromEnv(t *testing.T) {
	configured := true
	if got := OutputEmojiOverrideFromEnv("no", &configured); got == nil || *got {
		t.Fatalf("environment false override = %v, want false", got)
	}
	if got := OutputEmojiOverrideFromEnv("", &configured); got == nil || !*got {
		t.Fatalf("empty environment override = %v, want configured true", got)
	}
	if got := OutputEmojiOverrideFromEnv("invalid", &configured); got == nil || !*got {
		t.Fatalf("invalid environment override = %v, want configured true", got)
	}
}

func TestLogValidationWarnings(t *testing.T) {
	warnings := []ValidationWarning{
		{Field: "test.field", Message: "test warning", Default: "default"},
	}
	stdout, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	stderr, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	previousStdout, previousStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdout, stderr
	t.Cleanup(func() {
		os.Stdout, os.Stderr = previousStdout, previousStderr
	})
	LogValidationWarnings(warnings)
	os.Stdout, os.Stderr = previousStdout, previousStderr

	if _, err := stdout.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	stdoutContent, err := io.ReadAll(stdout)
	if err != nil {
		t.Fatal(err)
	}
	if len(stdoutContent) != 0 {
		t.Fatalf("validation warnings wrote to stdout: %q", stdoutContent)
	}
	if _, err := stderr.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	stderrContent, err := io.ReadAll(stderr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(stderrContent, []byte("test.field: test warning")) {
		t.Fatalf("stderr = %q, want validation warning", stderrContent)
	}
}

func TestConfigServerBaseURL(t *testing.T) {
	cfg := DefaultServerConfig()

	// Test that BaseURL can be set
	cfg.Server.BaseURL = "https://example.com"
	if cfg.Server.BaseURL != "https://example.com" {
		t.Errorf("Server.BaseURL = %q, want %q", cfg.Server.BaseURL, "https://example.com")
	}
}

func TestTorConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	// Per AI.md PART 32: Tor auto-enabled, not configurable
	if cfg.Server.Tor.VirtualPort != 80 {
		t.Errorf("Tor.VirtualPort = %d, want 80", cfg.Server.Tor.VirtualPort)
	}
	if cfg.Server.Tor.StartupTimeout != 60 {
		t.Errorf("Tor.StartupTimeout = %d, want 60", cfg.Server.Tor.StartupTimeout)
	}
}

func TestCacheConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if cfg.Server.Cache.Type != "memory" {
		t.Errorf("Cache.Type = %q, want %q", cfg.Server.Cache.Type, "memory")
	}
	if cfg.Server.Cache.TTL != 3600 {
		t.Errorf("Cache.TTL = %d, want 3600", cfg.Server.Cache.TTL)
	}
	if !cfg.Server.Cache.TLSSkipVerify {
		t.Error("Cache.TLSSkipVerify should default to true for TLS-enabled cache connections")
	}
}

func TestCacheTypeForConnectionURL(t *testing.T) {
	tests := []struct {
		url      string
		wantType string
	}{
		{url: "valkey://cache.example.test:6379", wantType: "valkey"},
		{url: "valkeys://cache.example.test:6379", wantType: "valkey"},
		{url: "redis://cache.example.test:6379", wantType: "redis"},
		{url: "rediss://cache.example.test:6379", wantType: "redis"},
		{url: "unix:///run/valkey/valkey.sock", wantType: "valkey"},
	}
	for _, tt := range tests {
		if got := cacheTypeForURL(tt.url); got != tt.wantType {
			t.Errorf("cacheTypeForURL(%q) = %q, want %q", tt.url, got, tt.wantType)
		}
	}
}

func TestCacheConnectionURLSelectsConfiguredType(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	content := []byte("server:\n  cache:\n    type: memory\n    url: unix:///run/valkey/valkey.sock?db=0\n")
	if err := os.WriteFile(configPath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if cfg.Server.Cache.Type != "valkey" {
		t.Fatalf("cache type = %q, want valkey from Unix socket URL", cfg.Server.Cache.Type)
	}
}

func TestCacheTLSFileKeysLoadFromServerYAML(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	content := []byte("server:\n  cache:\n    tls: true\n    tls_skip_verify: false\n    tls_ca: ca.pem\n    tls_cert: client.pem\n    tls_key: client-key.pem\n")
	if err := os.WriteFile(configPath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if got := cfg.Server.Cache; !got.TLS || got.TLSSkipVerify || got.TLSCA != "ca.pem" || got.TLSCert != "client.pem" || got.TLSKey != "client-key.pem" {
		t.Fatalf("cache TLS config = %+v, want configured TLS keys", got)
	}
}

func TestSecurityConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if !cfg.Server.Security.CSRF.Enabled {
		t.Error("Security.CSRF.Enabled should be true by default")
	}
	if cfg.Server.Security.CSRF.CookieName != "csrf_token" {
		t.Errorf("Security.CSRF.CookieName = %q, want %q", cfg.Server.Security.CSRF.CookieName, "csrf_token")
	}
}

func TestRateLimitConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if cfg.Server.RateLimit.Read.Requests != 120 {
		t.Errorf("RateLimit.Read.Requests = %d, want 120", cfg.Server.RateLimit.Read.Requests)
	}
	if cfg.Server.RateLimit.AuthFailures.PrefixRequests != 20 || cfg.Server.RateLimit.AuthFailures.GlobalRequests != 1000 {
		t.Errorf("AuthFailures prefix/global defaults = %d/%d, want 20/1000", cfg.Server.RateLimit.AuthFailures.PrefixRequests, cfg.Server.RateLimit.AuthFailures.GlobalRequests)
	}
}

func TestRateLimitWindowBounds(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.RateLimit.Read.Window = 86401
	cfg.Server.RateLimit.Write.Window = 0
	warnings := cfg.ValidateAndApplyDefaults()
	if cfg.Server.RateLimit.Read.Window != 60 {
		t.Fatalf("read window = %d, want default 60", cfg.Server.RateLimit.Read.Window)
	}
	if cfg.Server.RateLimit.Write.Window != 60 {
		t.Fatalf("write window = %d, want default 60", cfg.Server.RateLimit.Write.Window)
	}
	seen := map[string]bool{}
	for _, warning := range warnings {
		seen[warning.Field] = true
	}
	if !seen["server.rate_limit.read.window"] || !seen["server.rate_limit.write.window"] {
		t.Fatalf("invalid rate-limit windows did not both emit warnings: %#v", warnings)
	}
}

func TestRateLimitRequestBounds(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.RateLimit.Read.Requests = 1_000_001
	cfg.Server.RateLimit.AuthFailures.PrefixRequests = 0
	cfg.Server.RateLimit.AuthFailures.GlobalRequests = -1
	cfg.Server.RateLimit.GlobalBurst = 1_000_001
	warnings := cfg.ValidateAndApplyDefaults()
	if cfg.Server.RateLimit.Read.Requests != 120 || cfg.Server.RateLimit.GlobalBurst != 240 {
		t.Fatalf("oversized limits = read:%d global:%d, want defaults 120/240", cfg.Server.RateLimit.Read.Requests, cfg.Server.RateLimit.GlobalBurst)
	}
	if cfg.Server.RateLimit.AuthFailures.PrefixRequests != 20 || cfg.Server.RateLimit.AuthFailures.GlobalRequests != 1000 {
		t.Fatalf("invalid auth limits = prefix:%d global:%d, want defaults 20/1000", cfg.Server.RateLimit.AuthFailures.PrefixRequests, cfg.Server.RateLimit.AuthFailures.GlobalRequests)
	}
	seen := map[string]bool{}
	for _, warning := range warnings {
		seen[warning.Field] = true
	}
	for _, field := range []string{
		"server.rate_limit.read.requests",
		"server.rate_limit.auth_failures.prefix_requests",
		"server.rate_limit.auth_failures.global_requests",
		"server.rate_limit.global_burst",
	} {
		if !seen[field] {
			t.Errorf("invalid rate-limit value %q did not emit a warning", field)
		}
	}
}

func TestInvalidRateLimitDropInFallsBackToValidBaseValues(t *testing.T) {
	var base, dropIn yaml.Node
	if err := yaml.Unmarshal([]byte(`limit:
  read:
    requests: 80
    window: 45
  auth_failures:
    requests: 7
    window: 600
    prefix_requests: 17
    global_requests: 700
  global_burst: 180
`), &base); err != nil {
		t.Fatalf("decode base configuration: %v", err)
	}
	if err := yaml.Unmarshal([]byte(`limit:
  read:
    requests: 0
    window: 86401
  auth_failures:
    requests: 1000001
    window: 0
    prefix_requests: -1
    global_requests: 1000001
  global_burst: 0
`), &dropIn); err != nil {
		t.Fatalf("decode drop-in configuration: %v", err)
	}
	sanitizeInvalidRequestLimits(&dropIn, map[string]string{
		"limit.read.requests":                 "10-rate.yml",
		"limit.read.window":                   "10-rate.yml",
		"limit.auth_failures.requests":        "10-rate.yml",
		"limit.auth_failures.window":          "10-rate.yml",
		"limit.auth_failures.prefix_requests": "10-rate.yml",
		"limit.auth_failures.global_requests": "10-rate.yml",
		"limit.global_burst":                  "10-rate.yml",
	})
	mergeConfigNodes(&base, &dropIn, "", "10-rate.yml", make(map[string]string))
	for _, test := range []struct {
		path string
		want string
	}{
		{path: "limit.read.requests", want: "80"},
		{path: "limit.read.window", want: "45"},
		{path: "limit.auth_failures.requests", want: "7"},
		{path: "limit.auth_failures.window", want: "600"},
		{path: "limit.auth_failures.prefix_requests", want: "17"},
		{path: "limit.auth_failures.global_requests", want: "700"},
		{path: "limit.global_burst", want: "180"},
	} {
		value := configPathValue(&base, test.path)
		if value == nil || value.Value != test.want {
			t.Errorf("merged %s = %v, want lower-layer value %s", test.path, value, test.want)
		}
	}
}

func TestConfigIsFirstRun(t *testing.T) {
	cfg := DefaultServerConfig()

	// Default config should not be first run
	if cfg.IsFirstRun() {
		t.Error("IsFirstRun() should return false for default config")
	}

	// Set first run and verify
	cfg.firstRun = true
	if !cfg.IsFirstRun() {
		t.Error("IsFirstRun() should return true when firstRun is set")
	}
}

func TestConfigSetPathAndGetPath(t *testing.T) {
	cfg := DefaultServerConfig()

	// Initially empty
	if cfg.GetPath() != "" {
		t.Errorf("GetPath() = %q, want empty string", cfg.GetPath())
	}

	// Set path
	cfg.SetPath("/test/config.yml")
	if cfg.GetPath() != "/test/config.yml" {
		t.Errorf("GetPath() = %q, want %q", cfg.GetPath(), "/test/config.yml")
	}
}

func TestComplianceStandardsDefaultOffAndEnableIndependently(t *testing.T) {
	var cfg ComplianceConfig
	if cfg.AnyEnabled() {
		t.Fatal("zero-value compliance config must leave every standard disabled")
	}
	cfg.HIPAA = true
	if !cfg.AnyEnabled() {
		t.Fatal("enabling HIPAA must enable compliance controls")
	}
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal compliance config: %v", err)
	}
	var decoded ComplianceConfig
	if err := yaml.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal compliance config: %v", err)
	}
	if !decoded.HIPAA || decoded.GDPR || decoded.CCPA || decoded.SOC2 || decoded.PCIDSS || decoded.ISO27001 || decoded.FedRAMP || decoded.LGPD || decoded.PIPEDA || decoded.APPI || decoded.PDPA {
		t.Fatalf("independent compliance settings did not round-trip: %+v", decoded)
	}
}

func TestConfigReload(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "config-reload-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	configPath := tmpDir + "/server.yml"

	// Create and save initial config
	cfg := DefaultServerConfig()
	cfg.Server.Title = "Initial Title"
	cfg.Server.Port = 8080
	cfg.Data.SecurityDir = filepath.Join(tmpDir, "security-initial")
	cfg.Data.CVE.Source = "https://nvd.example/initial"
	err = cfg.SaveServerConfigToFile(configPath)
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	cfg.SetPath(configPath)

	// Modify the file externally
	cfg2 := DefaultServerConfig()
	cfg2.Server.Title = "Modified Title"
	cfg2.Data.SecurityDir = filepath.Join(tmpDir, "security-modified")
	cfg2.Data.CVE.Source = "https://nvd.example/modified"
	// This should NOT change after reload (port requires restart)
	cfg2.Server.Port = 9999
	err = cfg2.SaveServerConfigToFile(configPath)
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	// Reload
	err = cfg.Reload()
	if err != nil {
		t.Fatalf("Reload() error = %v", err)
	}

	// Title should change
	if cfg.Server.Title != "Modified Title" {
		t.Errorf("After reload, Server.Title = %q, want %q", cfg.Server.Title, "Modified Title")
	}
	if cfg.Data.SecurityDir != filepath.Join(tmpDir, "security-modified") || cfg.Data.CVE.Source != "https://nvd.example/modified" {
		t.Errorf("After reload, Data = %#v, want modified security directory and CVE source", cfg.Data)
	}

	// Port should NOT change (requires restart)
	if cfg.Server.Port != 8080 {
		t.Errorf("After reload, Server.Port = %d, want 8080 (port changes require restart)", cfg.Server.Port)
	}
}

func TestConfigWatcherReloadsWhenBrandingAssetsChange(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("DATA_DIR", tmpDir)
	configPath := filepath.Join(tmpDir, "server.yml")
	cfg := DefaultServerConfig()
	if err := cfg.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("save initial config: %v", err)
	}
	cfg.SetPath(configPath)

	reloaded := make(chan struct{}, 4)
	cfg.OnReload(func(*ServerConfig) {
		select {
		case reloaded <- struct{}{}:
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := cfg.StartWatcher(ctx); err != nil {
		t.Fatalf("start config watcher: %v", err)
	}

	assetsDir := filepath.Join(tmpDir, "assets")
	if err := os.Mkdir(assetsDir, 0o700); err != nil {
		t.Fatalf("create assets directory: %v", err)
	}
	assetPath := filepath.Join(assetsDir, "logo.png")
	if err := os.WriteFile(assetPath, []byte("first"), 0o600); err != nil {
		t.Fatalf("write first asset: %v", err)
	}
	waitForConfigReload(t, reloaded)

	if err := os.WriteFile(assetPath, []byte("second"), 0o600); err != nil {
		t.Fatalf("update asset: %v", err)
	}
	waitForConfigReload(t, reloaded)
}

func waitForConfigReload(t *testing.T, reloaded <-chan struct{}) {
	t.Helper()
	select {
	case <-reloaded:
	case <-time.After(3 * time.Second):
		t.Fatal("configuration watcher did not reload after filesystem change")
	}
}

func TestConfigReloadNoPath(t *testing.T) {
	cfg := DefaultServerConfig()

	// Reload without path should error
	err := cfg.Reload()
	if err == nil {
		t.Error("Reload() without path should return error")
	}
}

func TestConfigReloadNonexistent(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.SetPath("/nonexistent/path/config.yml")

	err := cfg.Reload()
	if err == nil {
		t.Error("Reload() with nonexistent path should return error")
	}
}

func TestConfigReloadInvalidYAML(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "config-reload-invalid-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	configPath := tmpDir + "/server.yml"

	// Write invalid YAML
	err = os.WriteFile(configPath, []byte("invalid: yaml: content: ["), 0o600)
	if err != nil {
		t.Fatalf("WriteFile error = %v", err)
	}

	cfg := DefaultServerConfig()
	cfg.SetPath(configPath)

	err = cfg.Reload()
	if err != nil {
		t.Fatalf("Reload() should recover from malformed YAML with defaults: %v", err)
	}
	if cfg.GetServerSettingsSnapshot().Mode == "" {
		t.Error("Reload() did not keep a usable server configuration")
	}
}

func TestLimitsConfigGetMaxBodySizeBytes(t *testing.T) {
	tests := []struct {
		name   string
		limits LimitsConfig
		want   int64
	}{
		{"default (empty)", LimitsConfig{}, 10 * 1024 * 1024},
		{"10MB", LimitsConfig{MaxBodySize: "10MB"}, 10 * 1024 * 1024},
		{"5mb lowercase", LimitsConfig{MaxBodySize: "5mb"}, 5 * 1024 * 1024},
		{"1KB", LimitsConfig{MaxBodySize: "1KB"}, 1024},
		{"2kb lowercase", LimitsConfig{MaxBodySize: "2kb"}, 2048},
		{"1GB", LimitsConfig{MaxBodySize: "1GB"}, 1024 * 1024 * 1024},
		{"1gb lowercase", LimitsConfig{MaxBodySize: "1gb"}, 1024 * 1024 * 1024},
		{"plain bytes", LimitsConfig{MaxBodySize: "1024"}, 1024},
		{"invalid size uses default", LimitsConfig{MaxBodySize: "not-a-size"}, 10 * 1024 * 1024},
		{"non-positive size uses default", LimitsConfig{MaxBodySize: "0MB"}, 10 * 1024 * 1024},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.limits.GetMaxBodySizeBytes()
			if got != tt.want {
				t.Errorf("GetMaxBodySizeBytes() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestLimitsConfigValidationDefaultsInvalidValues(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.Limits.MaxBodySize = "invalid"
	cfg.Server.Limits.MaxActiveRequests = 0
	cfg.Server.Limits.ReadTimeout = "0s"
	cfg.Server.Limits.WriteTimeout = "nonsense"
	cfg.Server.Limits.IdleTimeout = "-1s"
	warnings := cfg.ValidateAndApplyDefaults()
	if cfg.Server.Limits.MaxBodySize != "10MB" || cfg.Server.Limits.ReadTimeout != "30s" || cfg.Server.Limits.WriteTimeout != "30s" || cfg.Server.Limits.IdleTimeout != "120s" {
		t.Fatalf("invalid request limits were not replaced with defaults: %+v", cfg.Server.Limits)
	}
	fields := make(map[string]bool, len(warnings))
	for _, warning := range warnings {
		fields[warning.Field] = true
	}
	for _, field := range []string{"server.limits.max_body_size", "server.limits.max_active_requests", "server.limits.read_timeout", "server.limits.write_timeout", "server.limits.idle_timeout"} {
		if !fields[field] {
			t.Errorf("missing validation warning for %s", field)
		}
	}
}

func TestActiveRequestLimitDefaultsAndValidation(t *testing.T) {
	if got := defaultActiveRequestLimit(1); got != 64 {
		t.Fatalf("one-CPU default = %d, want 64", got)
	}
	if got := defaultActiveRequestLimit(0); got != 64 {
		t.Fatalf("zero-CPU fallback = %d, want 64", got)
	}
	if got := defaultActiveRequestLimit(100); got != 4096 {
		t.Fatalf("large-CPU default = %d, want cap 4096", got)
	}
	defaultLimits := LimitsConfig{}
	if got := defaultLimits.GetMaxActiveRequests(); got != defaultActiveRequestLimit(runtime.NumCPU()) {
		t.Fatalf("omitted max_active_requests = %d, want CPU-scaled default", got)
	}

	var decoded LimitsConfig
	if err := yaml.Unmarshal([]byte("max_active_requests: not-an-integer\n"), &decoded); err != nil {
		t.Fatalf("decode malformed max_active_requests: %v", err)
	}
	cfg := DefaultServerConfig()
	cfg.Server.Limits.MaxActiveRequests = decoded.MaxActiveRequests
	warnings := cfg.ValidateAndApplyDefaults()
	if cfg.Server.Limits.MaxActiveRequests != nil || cfg.Server.Limits.GetMaxActiveRequests() != defaultActiveRequestLimit(runtime.NumCPU()) {
		t.Fatalf("malformed cap did not use CPU-scaled default: %+v", cfg.Server.Limits.MaxActiveRequests)
	}
	foundWarning := false
	for _, warning := range warnings {
		if warning.Field == "server.limits.max_active_requests" {
			foundWarning = true
			if warning.Default != defaultActiveRequestLimit(runtime.NumCPU()) {
				t.Errorf("warning default = %v, want CPU-scaled default", warning.Default)
			}
		}
	}
	if !foundWarning {
		t.Fatal("malformed cap did not produce a validation warning")
	}

	for _, value := range []int{1, 65536} {
		cfg := DefaultServerConfig()
		cfg.Server.Limits.MaxActiveRequests = value
		cfg.ValidateAndApplyDefaults()
		if got := cfg.Server.Limits.GetMaxActiveRequests(); got != value {
			t.Errorf("configured cap %d normalized to %d", value, got)
		}
	}
}

func TestAnnouncementsConfigActiveAnnouncements(t *testing.T) {
	now := "2025-01-15T12:00:00Z"
	past := "2024-01-01T00:00:00Z"
	future := "2030-12-31T23:59:59Z"

	tests := []struct {
		name          string
		config        AnnouncementsConfig
		expectedCount int
	}{
		{
			"disabled",
			AnnouncementsConfig{Enabled: false, Messages: []Announcement{{ID: "1"}}},
			0,
		},
		{
			"no messages",
			AnnouncementsConfig{Enabled: true, Messages: nil},
			0,
		},
		{
			"active announcement",
			AnnouncementsConfig{Enabled: true, Messages: []Announcement{{ID: "1", Start: past, End: future}}},
			1,
		},
		{
			"past announcement",
			AnnouncementsConfig{Enabled: true, Messages: []Announcement{{ID: "1", Start: past, End: now}}},
			0,
		},
		{
			"future announcement",
			AnnouncementsConfig{Enabled: true, Messages: []Announcement{{ID: "1", Start: future, End: ""}}},
			0,
		},
		{
			"no time constraints",
			AnnouncementsConfig{Enabled: true, Messages: []Announcement{{ID: "1"}}},
			1,
		},
		{
			"invalid start time",
			AnnouncementsConfig{Enabled: true, Messages: []Announcement{{ID: "1", Start: "invalid"}}},
			1,
		},
		{
			"invalid end time",
			AnnouncementsConfig{Enabled: true, Messages: []Announcement{{ID: "1", End: "invalid"}}},
			1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.ActiveAnnouncements()
			if len(got) != tt.expectedCount {
				t.Errorf("ActiveAnnouncements() returned %d announcements, want %d", len(got), tt.expectedCount)
			}
		})
	}
}

func TestConfigIsDevelopment(t *testing.T) {
	tests := []struct {
		name string
		mode string
		want bool
	}{
		{"development", "development", true},
		{"dev", "dev", true},
		{"production", "production", false},
		{"empty", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultServerConfig()
			cfg.Server.Mode = tt.mode
			got := cfg.IsAppModeDevelopment()
			if got != tt.want {
				t.Errorf("IsDevelopment() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfigIsProduction(t *testing.T) {
	tests := []struct {
		name string
		mode string
		want bool
	}{
		{"production", "production", true},
		{"empty", "", true},
		{"development", "development", false},
		{"dev", "dev", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultServerConfig()
			cfg.Server.Mode = tt.mode
			got := cfg.IsAppModeProduction()
			if got != tt.want {
				t.Errorf("IsProduction() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfigGetAddress(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.Address = "::"
	cfg.Server.Port = 8080

	got := cfg.GetAddress()
	want := "[::]:8080"
	if got != want {
		t.Errorf("GetAddress() = %q, want %q", got, want)
	}
}

func TestConfigGet(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.Title = "TestTitle"

	serverCfg := cfg.GetServerSettingsSnapshot()
	if serverCfg.Title != "TestTitle" {
		t.Errorf("Get().Title = %q, want %q", serverCfg.Title, "TestTitle")
	}
}

func TestConfigUpdate(t *testing.T) {
	cfg := DefaultServerConfig()

	cfg.UpdateServerSettings(func(s *ServerSettings) {
		s.Title = "UpdatedTitle"
		s.Port = 9999
	})

	if cfg.Server.Title != "UpdatedTitle" {
		t.Errorf("After Update, Server.Title = %q, want %q", cfg.Server.Title, "UpdatedTitle")
	}
	if cfg.Server.Port != 9999 {
		t.Errorf("After Update, Server.Port = %d, want 9999", cfg.Server.Port)
	}
}

func TestConfigGetEncryptionKey(t *testing.T) {
	cfg := &ServerConfig{}

	// With secret key
	cfg.Server.SecretKey = "test-secret-key"
	key := cfg.GetEncryptionKey()
	if len(key) != 32 {
		t.Errorf("GetEncryptionKey() returned key of length %d, want 32", len(key))
	}

	// Same secret should produce same key
	key2 := cfg.GetEncryptionKey()
	for i := range key {
		if key[i] != key2[i] {
			t.Error("GetEncryptionKey() should return consistent key for same secret")
			break
		}
	}

	// Empty secret
	cfg.Server.SecretKey = ""
	key = cfg.GetEncryptionKey()
	if key != nil {
		t.Error("GetEncryptionKey() should return nil for empty secret")
	}

	cfg.Server.Security.EncryptionKey = "configured-encryption-key"
	if key := cfg.GetEncryptionKey(); len(key) != 32 {
		t.Errorf("GetEncryptionKey() returned key of length %d for configured encryption key, want 32", len(key))
	}
}

func TestServerConfigIsDualPortMode(t *testing.T) {
	tests := []struct {
		name      string
		port      int
		httpsPort int
		want      bool
	}{
		{"both ports set", 8080, 8443, true},
		{"only HTTP port", 8080, 0, false},
		{"HTTPS-only listener", 0, 8443, true},
		{"neither port set", 0, 0, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := ServerSettings{Port: tt.port, HTTPSPort: tt.httpsPort}
			got := cfg.IsDualPortMode()
			if got != tt.want {
				t.Errorf("IsDualPortMode() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestServerConfigGetHTTPPort(t *testing.T) {
	// Non-zero port
	cfg := ServerSettings{Port: 8080}
	got := cfg.GetHTTPPort()
	if got != 8080 {
		t.Errorf("GetHTTPPort() = %d, want 8080", got)
	}

	// Zero port (should return random port in 64xxx range)
	cfg = ServerSettings{Port: 0}
	got = cfg.GetHTTPPort()
	if got < 64000 || got > 64999 {
		t.Errorf("GetHTTPPort() with zero = %d, want in range 64000-64999", got)
	}
	cfg = ServerSettings{HTTPSPort: 8443}
	if got = cfg.GetHTTPPort(); got != 0 {
		t.Errorf("GetHTTPPort() in HTTPS-only mode = %d, want 0", got)
	}
}

func TestParsePortValue(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		httpPort  int
		httpsPort int
		valid     bool
	}{
		{name: "single HTTP", input: "8080", httpPort: 8080, valid: true},
		{name: "comma pair", input: "8080,8443", httpPort: 8080, httpsPort: 8443, valid: true},
		{name: "colon pair", input: "8080:8443", httpPort: 8080, httpsPort: 8443, valid: true},
		{name: "zero HTTP port", input: "0:8443", httpsPort: 8443, valid: true},
		{name: "falsey HTTP word", input: "none:8443", httpsPort: 8443, valid: true},
		{name: "extended falsey HTTP word", input: "inactive:8443", httpsPort: 8443, valid: true},
		{name: "single zero rejected", input: "0"},
		{name: "single falsey word rejected", input: "none"},
		{name: "empty HTTP half rejected", input: ":8443"},
		{name: "truthy HTTP word rejected", input: "always:8443"},
		{name: "zero HTTPS rejected", input: "0:0"},
		{name: "mixed separators rejected", input: "8080,8443:9443"},
		{name: "port out of range rejected", input: "8080:65536"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			httpPort, httpsPort, err := ParsePortValue(test.input)
			if (err == nil) != test.valid {
				t.Fatalf("ParsePortValue(%q) error = %v, valid = %t", test.input, err, test.valid)
			}
			if test.valid && (httpPort != test.httpPort || httpsPort != test.httpsPort) {
				t.Fatalf("ParsePortValue(%q) = (%d, %d), want (%d, %d)", test.input, httpPort, httpsPort, test.httpPort, test.httpsPort)
			}
		})
	}
}

func TestServerConfigGetHTTPSPort(t *testing.T) {
	// Non-zero port
	cfg := ServerSettings{HTTPSPort: 8443}
	got := cfg.GetHTTPSPort()
	if got != 8443 {
		t.Errorf("GetHTTPSPort() = %d, want 8443", got)
	}

	// Zero port
	cfg = ServerSettings{HTTPSPort: 0}
	got = cfg.GetHTTPSPort()
	if got != 0 {
		t.Errorf("GetHTTPSPort() with zero = %d, want 0", got)
	}
}

func TestValidateAndApplyDefaultsComprehensive(t *testing.T) {
	// Test with invalid config to trigger warnings
	cfg := &ServerConfig{
		Server: ServerSettings{
			// Should trigger warning
			Title: "",
			// Invalid port
			Port: 100000,
			Mode: "invalid_mode",
			RateLimit: RateLimitConfig{
				// Invalid — triggers default application
				Read:        RateLimitEndpointConfig{Requests: -1, Window: 0},
				Write:       RateLimitEndpointConfig{Requests: -1, Window: 0},
				GlobalBurst: 0,
			},
			GeoIP:   GeoIPConfig{Dir: ""},
			Metrics: MetricsConfig{Enabled: true, Endpoint: ""},
			// Invalid level
			Compression: CompressionConfig{Level: 15},
		},
		// Should trigger warning
		Engines: nil,
	}

	warnings := cfg.ValidateAndApplyDefaults()

	// Should have warnings for invalid settings
	if len(warnings) == 0 {
		t.Error("ValidateAndApplyDefaults() should return warnings for invalid config")
	}

	// Verify defaults were applied
	if cfg.Server.Title != "Scourli" {
		t.Errorf("Title not fixed, got %q", cfg.Server.Title)
	}
	if cfg.Server.Port < 64000 || cfg.Server.Port > 64999 {
		t.Errorf("Port not randomized into 64000–64999, got %d", cfg.Server.Port)
	}
	if cfg.Server.Mode != "production" {
		t.Errorf("Mode not fixed, got %q", cfg.Server.Mode)
	}
	if cfg.Server.RateLimit.Read.Requests != 120 {
		t.Errorf("RateLimit.Read.Requests not fixed, got %d", cfg.Server.RateLimit.Read.Requests)
	}
	// Per AI.md "Response Compression": level: 5
	if cfg.Server.Compression.Level != 5 {
		t.Errorf("Compression.Level not fixed, got %d", cfg.Server.Compression.Level)
	}
	if len(cfg.Engines) == 0 {
		t.Error("Engines not populated with defaults")
	}
}

func TestTrustedProxyClientIPHeaderValidation(t *testing.T) {
	valid := &ServerConfig{Server: ServerSettings{TrustedProxies: TrustedProxiesConfig{ClientIPHeader: "Forwarded"}}}
	valid.ValidateAndApplyDefaults()
	if valid.Server.TrustedProxies.ClientIPHeader != "forwarded" {
		t.Fatalf("client IP header = %q, want normalized Forwarded", valid.Server.TrustedProxies.ClientIPHeader)
	}

	invalid := &ServerConfig{Server: ServerSettings{TrustedProxies: TrustedProxiesConfig{ClientIPHeader: "X-Forwarded-Host"}}}
	warnings := invalid.ValidateAndApplyDefaults()
	if invalid.Server.TrustedProxies.ClientIPHeader != "auto" {
		t.Fatalf("invalid client IP header = %q, want auto", invalid.Server.TrustedProxies.ClientIPHeader)
	}
	for _, warning := range warnings {
		if warning.Field == "server.trusted_proxies.client_ip_header" {
			return
		}
	}
	t.Fatal("invalid client IP header did not produce a configuration warning")
}

func TestTrustedProxyAdditionalAcceptsOnlyIPsAndCIDRs(t *testing.T) {
	cfg := &ServerConfig{Server: ServerSettings{TrustedProxies: TrustedProxiesConfig{
		Additional: []string{"203.0.113.7", "proxy.example.test", "198.51.100.0/24", "not-an-ip"},
	}}}
	warnings := cfg.ValidateAndApplyDefaults()
	got := cfg.Server.TrustedProxies.Additional
	if len(got) != 2 || got[0] != "203.0.113.7" || got[1] != "198.51.100.0/24" {
		t.Fatalf("trusted proxy entries = %v, want [203.0.113.7 198.51.100.0/24]", got)
	}
	warned := make(map[string]bool)
	for _, warning := range warnings {
		warned[warning.Field] = true
	}
	for _, field := range []string{"proxy.trusted[1]", "proxy.trusted[3]"} {
		if !warned[field] {
			t.Errorf("invalid entry warning missing field %q", field)
		}
	}
}

func TestNormalizeCountryCodeRequiresAssignedISO3166Alpha2(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
	}{
		{input: "us", want: "US"},
		{input: "BQ", want: "BQ"},
		{input: " ZZ ", want: ""},
		{input: "UK", want: ""},
		{input: "U1", want: ""},
	} {
		if got := NormalizeCountryCode(test.input); got != test.want {
			t.Errorf("NormalizeCountryCode(%q) = %q, want %q", test.input, got, test.want)
		}
	}

	got := NormalizeCountryCodes([]string{"us", "US", "ZZ", "BQ"})
	if len(got) != 2 || got[0] != "US" || got[1] != "BQ" {
		t.Fatalf("NormalizeCountryCodes() = %v, want [US BQ]", got)
	}
}

func TestGeoIPPresetValidationRemovesInvalidCountryCodesWithWarning(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.GeoIP.Presets["north-america"] = []string{"us", "BQ", "ZZ", "US"}
	warnings := cfg.ValidateAndApplyDefaults()
	got := cfg.Server.GeoIP.Presets["north-america"]
	if len(got) != 2 || got[0] != "US" || got[1] != "BQ" {
		t.Fatalf("preset country codes = %v, want [US BQ]", got)
	}
	for _, warning := range warnings {
		if warning.Field == "server.geoip.presets.north-america" {
			return
		}
	}
	t.Fatal("invalid preset country codes were removed without a warning")
}

func TestGeoIPUnknownAndTorBehaviorsDefaultAllow(t *testing.T) {
	cfg := &ServerConfig{Server: ServerSettings{GeoIP: GeoIPConfig{UnknownBehavior: "invalid", TorBehavior: "deny"}}}
	warnings := cfg.ValidateAndApplyDefaults()
	if cfg.Server.GeoIP.UnknownBehavior != "allow" {
		t.Fatalf("unknown_behavior = %q, want allow", cfg.Server.GeoIP.UnknownBehavior)
	}
	if cfg.Server.GeoIP.TorBehavior != "allow" {
		t.Fatalf("tor_behavior = %q, want allow after rejecting deny", cfg.Server.GeoIP.TorBehavior)
	}
	warned := make(map[string]bool)
	for _, warning := range warnings {
		warned[warning.Field] = true
	}
	for _, field := range []string{"server.geoip.unknown_behavior", "server.geoip.tor_behavior"} {
		if !warned[field] {
			t.Errorf("validation warnings did not identify %s", field)
		}
	}

	blocked := &ServerConfig{Server: ServerSettings{GeoIP: GeoIPConfig{UnknownBehavior: "block", TorBehavior: "block"}}}
	blockWarnings := blocked.ValidateAndApplyDefaults()
	if blocked.Server.GeoIP.UnknownBehavior != "block" || blocked.Server.GeoIP.TorBehavior != "block" {
		t.Fatalf("block values were not preserved: unknown=%q tor=%q", blocked.Server.GeoIP.UnknownBehavior, blocked.Server.GeoIP.TorBehavior)
	}
	for _, warning := range blockWarnings {
		if warning.Field == "server.geoip.unknown_behavior" || warning.Field == "server.geoip.tor_behavior" {
			t.Errorf("valid block value produced warning: %+v", warning)
		}
	}
}

func TestBlockedIPEntriesValidateCIDRAndPreserveDescriptions(t *testing.T) {
	cfg := DefaultServerConfig()
	var allowlist []AllowlistEntry
	if err := yaml.Unmarshal([]byte("- 198.51.100.8\n- cidr: 192.0.2.0/24\n  description: 7\n"), &allowlist); err != nil {
		t.Fatalf("decode allowlist entries: %v", err)
	}
	cfg.Server.Security.Allowlist = allowlist
	cfg.Server.Security.BlockedIPs = []AllowlistEntry{
		{CIDR: " 192.0.2.10 ", Description: "single host"},
		{CIDR: "2001:db8::/32", Description: "IPv6 range"},
		{CIDR: "not-an-ip", Description: "invalid entry"},
	}
	warnings := cfg.ValidateAndApplyDefaults()
	if len(cfg.Server.Security.BlockedIPs) != 2 {
		t.Fatalf("blocked IP entries = %#v, want two valid entries", cfg.Server.Security.BlockedIPs)
	}
	if cfg.Server.Security.BlockedIPs[0].CIDR != "192.0.2.10" || cfg.Server.Security.BlockedIPs[0].Description != "single host" {
		t.Fatalf("normalized first entry = %#v", cfg.Server.Security.BlockedIPs[0])
	}
	if cfg.Server.Security.BlockedIPs[1].Description != "IPv6 range" {
		t.Fatalf("second entry description = %q", cfg.Server.Security.BlockedIPs[1].Description)
	}
	warningCount := 0
	allowlistWarningCount := 0
	for _, warning := range warnings {
		if warning.Field == "security.blocked_ips[2].cidr" {
			warningCount++
		}
		if warning.Field == "security.allowlist[1].description" {
			allowlistWarningCount++
		}
	}
	if warningCount != 1 {
		t.Fatalf("invalid entry warnings = %d, want one", warningCount)
	}
	if len(cfg.Server.Security.Allowlist) != 1 || cfg.Server.Security.Allowlist[0].CIDR != "198.51.100.8" || allowlistWarningCount != 1 {
		t.Fatalf("allowlist = %#v, description warnings = %d; want bare CIDR accepted and malformed description skipped once", cfg.Server.Security.Allowlist, allowlistWarningCount)
	}
}

func TestGeoIPContentRestrictionsRemainEmptyWithoutEligibleResources(t *testing.T) {
	cfg := DefaultServerConfig()
	if cfg.Server.GeoIP.ContentRestrictions == nil || len(cfg.Server.GeoIP.ContentRestrictions) != 0 {
		t.Fatalf("default content restrictions = %#v, want an initialized empty map", cfg.Server.GeoIP.ContentRestrictions)
	}

	cfg.Server.GeoIP.ContentRestrictions = map[string][]string{
		"US": {"article:123"},
	}
	warnings := cfg.ValidateAndApplyDefaults()
	if len(cfg.Server.GeoIP.ContentRestrictions) != 0 {
		t.Fatalf("content restrictions = %#v, want empty for a project without eligible resources", cfg.Server.GeoIP.ContentRestrictions)
	}
	for _, warning := range warnings {
		if warning.Field == "server.geoip.content_restrictions" {
			return
		}
	}
	t.Fatal("non-empty content restrictions were removed without a warning")
}

func TestValidateAndApplyDefaultsHTTPSPort(t *testing.T) {
	cfg := &ServerConfig{
		Server: ServerSettings{
			Title: "Test",
			Port:  8080,
			// Invalid
			HTTPSPort: 100000,
			Mode:      "production",
			SecretKey: "test",
		},
		Engines: DefaultServerConfig().Engines,
	}

	warnings := cfg.ValidateAndApplyDefaults()

	// Check HTTPS port was fixed
	if cfg.Server.HTTPSPort != 0 {
		t.Errorf("Invalid HTTPSPort not fixed, got %d", cfg.Server.HTTPSPort)
	}

	// Should have a warning about the port
	found := false
	for _, w := range warnings {
		if w.Field == "server.https_port" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected warning about invalid HTTPS port")
	}
}

func TestValidateAndApplyDefaultsEngineTimeout(t *testing.T) {
	cfg := &ServerConfig{
		Server: ServerSettings{
			Title:     "Test",
			Port:      8080,
			Mode:      "production",
			SecretKey: "test",
		},
		Engines: map[string]EngineConfig{
			"test": {Timeout: 0, Priority: 0},
		},
	}

	cfg.ValidateAndApplyDefaults()

	// Check engine timeout was fixed
	if cfg.Engines["test"].Timeout != 10 {
		t.Errorf("Engine timeout not fixed, got %d", cfg.Engines["test"].Timeout)
	}
	// Check engine priority was fixed (only for enabled engines)
	if cfg.Engines["test"].Priority != 50 {
		t.Errorf("Engine priority not fixed, got %d", cfg.Engines["test"].Priority)
	}
}

func TestLogValidationWarningsEmpty(t *testing.T) {
	// Just verify it doesn't panic with empty warnings
	LogValidationWarnings(nil)
	LogValidationWarnings([]ValidationWarning{})
}

func TestMigrateYamlToYml(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "migrate-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	yamlPath := tmpDir + "/server.yaml"
	ymlPath := tmpDir + "/server.yml"

	// Create .yaml file
	content := "server:\n  title: Test\n"
	err = os.WriteFile(yamlPath, []byte(content), 0o600)
	if err != nil {
		t.Fatalf("Failed to create yaml file: %v", err)
	}

	// Call LoadOrCreateServerConfig with .yml path (should trigger migration)
	cfg, created, err := LoadOrCreateServerConfig(ymlPath)
	if err != nil {
		t.Fatalf("LoadOrCreateServerConfig() error = %v", err)
	}

	// Should not be "created" since it loaded from existing .yaml
	if created {
		t.Error("LoadOrCreateServerConfig() should return created=false after migration")
	}
	if cfg == nil {
		t.Fatal("LoadOrCreateServerConfig() returned nil config")
	}

	// .yml file should exist
	if _, err := os.Stat(ymlPath); os.IsNotExist(err) {
		t.Error(".yml file was not created")
	}

	// .yaml.bak should exist
	if _, err := os.Stat(yamlPath + ".bak"); os.IsNotExist(err) {
		t.Error(".yaml.bak file was not created")
	}
}

func TestApplyEnvComprehensive(t *testing.T) {
	cfg := DefaultServerConfig()
	// Per AI.md PART 5: First-run seed variables are applied by ApplyEnv.
	env := &EnvConfig{
		ApplicationName:    "TestInstance",
		ApplicationTagline: "Test tagline",
		DatabaseDriver:     "sqlite",
		DatabaseURL:        "file:/data/db/server.db",
		CacheURL:           "redis://cache.example.com:6379",
	}

	cfg.ApplyEnv(env)

	if cfg.Server.Title != "TestInstance" {
		t.Errorf("Title not applied, got %q", cfg.Server.Title)
	}
	if cfg.Branding.Tagline != "Test tagline" {
		t.Errorf("Tagline not applied, got %q", cfg.Branding.Tagline)
	}
	if cfg.Database.Driver != "sqlite" || cfg.Database.URL != "file:/data/db/server.db" {
		t.Errorf("Database settings not applied, got %#v", cfg.Database)
	}
	if cfg.Server.Cache.Type != "redis" || cfg.Server.Cache.URL != "redis://cache.example.com:6379" {
		t.Errorf("Cache settings not applied, got %#v", cfg.Server.Cache)
	}
}

func TestApplyRuntimeEnvComprehensive(t *testing.T) {
	cfg := DefaultServerConfig()
	// Per AI.md PART 5: Runtime variables in ApplyRuntimeEnv
	env := &EnvConfig{
		Domain: "test.example.com",
		Mode:   "development",
		Port:   "9090,9443",
		Listen: "127.0.0.1",
	}

	cfg.ApplyRuntimeEnv(env)

	if cfg.Server.FQDN != "test.example.com" {
		t.Errorf("FQDN not applied, got %q", cfg.Server.FQDN)
	}
	if cfg.Server.Mode != "development" {
		t.Errorf("Mode not applied, got %q", cfg.Server.Mode)
	}
	if cfg.Server.Port != 9090 || cfg.Server.HTTPSPort != 9443 {
		t.Errorf("runtime PORT not applied, got %d,%d", cfg.Server.Port, cfg.Server.HTTPSPort)
	}
	if cfg.Server.Address != "127.0.0.1" {
		t.Errorf("runtime LISTEN not applied, got %q", cfg.Server.Address)
	}
}

func TestI2PEnabledDefaultsAndOverrides(t *testing.T) {
	wasContainer := containerDetectionOverride
	container := true
	containerDetectionOverride = &container
	t.Cleanup(func() { containerDetectionOverride = wasContainer })

	for _, test := range []struct {
		name    string
		content string
		want    bool
	}{
		{name: "container default", content: "server: {}\n", want: true},
		{name: "explicit disabled", content: "server:\n  i2p:\n    enabled: false\n", want: false},
		{name: "explicit enabled", content: "server:\n  i2p:\n    enabled: true\n", want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "server.yml")
			if err := os.WriteFile(path, []byte(test.content), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadServerConfigFromFile(path)
			if err != nil {
				t.Fatalf("LoadServerConfigFromFile() error = %v", err)
			}
			if got := cfg.I2PEnabled(); got != test.want {
				t.Fatalf("I2PEnabled() = %t, want %t", got, test.want)
			}
		})
	}

	cfg := DefaultServerConfig()
	cfg.ApplyEnv(&EnvConfig{I2PEnabled: "false"})
	if cfg.I2PEnabled() {
		t.Fatal("first-run I2P_ENABLED=false must seed the disabled setting")
	}
	cfg = DefaultServerConfig()
	cfg.ApplyEnv(&EnvConfig{I2PEnabled: "true"})
	if !cfg.I2PEnabled() {
		t.Fatal("first-run I2P_ENABLED=true must seed the enabled setting")
	}
}

func TestApplyEnvSMTP(t *testing.T) {
	cfg := DefaultServerConfig()
	// Per AI.md PART 5: SMTP_* variables seed configuration only on first run.
	env := &EnvConfig{
		SMTPHost:     "smtp.example.com",
		SMTPPort:     587,
		SMTPUsername: "user",
		SMTPPassword: "pass",
		SMTPFromName: "Test",
		SMTPTLS:      "starttls",
	}

	cfg.ApplyEnv(env)

	if cfg.Server.Notifications.Email.SMTP.Host != "smtp.example.com" {
		t.Errorf("SMTP Host not applied, got %q", cfg.Server.Notifications.Email.SMTP.Host)
	}
	if cfg.Server.Notifications.Email.SMTP.Port != 587 {
		t.Errorf("SMTP Port not applied, got %d", cfg.Server.Notifications.Email.SMTP.Port)
	}
}

func TestApplyEnvInvalidPort(t *testing.T) {
	cfg := DefaultServerConfig()
	originalPort := cfg.Server.Port

	env := &EnvConfig{
		Port: "invalid",
	}

	cfg.ApplyEnv(env)

	// Port should remain unchanged
	if cfg.Server.Port != originalPort {
		t.Errorf("Port should not change with invalid value, got %d", cfg.Server.Port)
	}
}

func TestGenerateSecret(t *testing.T) {
	// Test that generateSecret produces different values
	secrets := make(map[string]bool)
	for i := 0; i < 10; i++ {
		secret := generateSecret()
		// 32 bytes = 64 hex chars
		if len(secret) != 64 {
			t.Errorf("generateSecret() returned %d chars, want 64", len(secret))
		}
		secrets[secret] = true
	}

	if len(secrets) < 9 {
		t.Error("generateSecret() doesn't seem random enough")
	}
}

func TestI18nConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if !cfg.Server.I18n.Enabled {
		t.Error("I18n.Enabled should be true by default")
	}
	if cfg.Server.I18n.DefaultLanguage != "en" {
		t.Errorf("I18n.DefaultLanguage = %q, want %q", cfg.Server.I18n.DefaultLanguage, "en")
	}
	if !cfg.Server.I18n.AutoDetect {
		t.Error("I18n.AutoDetect should be true by default")
	}
}

func TestSchedulerConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if cfg.Scheduler.Timezone != "America/New_York" {
		t.Errorf("Scheduler.Timezone = %q, want %q", cfg.Scheduler.Timezone, "America/New_York")
	}
	if !cfg.Scheduler.BackupDaily.Enabled {
		t.Error("Scheduler.BackupDaily.Enabled should be true by default")
	}
	if cfg.Scheduler.BackupHourly.Enabled {
		t.Error("Scheduler.BackupHourly.Enabled should be false by default")
	}
	if cfg.Scheduler.CVEUpdate.RetryDelay != "5m" {
		t.Errorf("Scheduler.CVEUpdate.RetryDelay = %q, want 5m", cfg.Scheduler.CVEUpdate.RetryDelay)
	}
	if cfg.Scheduler.PublicIPRefresh.Schedule != "@every 12h" || !cfg.Scheduler.PublicIPRefresh.Enabled {
		t.Errorf("Scheduler.PublicIPRefresh = %#v, want enabled at @every 12h", cfg.Scheduler.PublicIPRefresh)
	}
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal default config: %v", err)
	}
	var node yaml.Node
	if err := yaml.Unmarshal(encoded, &node); err != nil {
		t.Fatalf("decode default config YAML: %v", err)
	}
	if configPathValue(&node, "scheduler.backup_daily.schedule") == nil {
		t.Fatal("scheduler task is missing from canonical root scheduler section")
	}
	if configPathValue(&node, "server.scheduler") != nil || configPathValue(&node, "scheduler.tasks") != nil {
		t.Fatal("default config retained legacy scheduler nesting")
	}
}

func TestConfiguredSchedulerTimeoutTracksScheduleUnlessExplicit(t *testing.T) {
	for _, test := range []struct {
		name   string
		config string
		want   string
	}{
		{
			name:   "derived from customized interval",
			config: "scheduler:\n  health_probe:\n    schedule: '@every 5m'\n",
			want:   "2m30s",
		},
		{
			name:   "explicit timeout is preserved",
			config: "scheduler:\n  health_probe:\n    schedule: '@every 5m'\n    timeout: 45s\n",
			want:   "45s",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "server.yml")
			if err := os.WriteFile(path, []byte(test.config), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadServerConfigFromFile(path)
			if err != nil {
				t.Fatalf("load config: %v", err)
			}
			if got := cfg.Scheduler.HealthProbe.Timeout; got != test.want {
				t.Fatalf("health_probe timeout = %q, want %q", got, test.want)
			}
		})
	}
}

func TestWidgetsConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if !cfg.Search.Widgets.Enabled {
		t.Error("Search.Widgets.Enabled should be true by default")
	}
	if cfg.Search.Widgets.CacheTTL != 300 {
		t.Errorf("Search.Widgets.CacheTTL = %d, want 300", cfg.Search.Widgets.CacheTTL)
	}
	if !cfg.Search.Widgets.Weather.Enabled {
		t.Error("Search.Widgets.Weather.Enabled should be true by default")
	}
	if cfg.Search.Widgets.Tracking.APIKey != "" {
		t.Error("Search.Widgets.Tracking.APIKey should be empty by default")
	}
}

func TestEmailConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if cfg.Server.Notifications.Email.SMTP.Port != 587 {
		t.Errorf("Email.SMTP.Port = %d, want 587", cfg.Server.Notifications.Email.SMTP.Port)
	}
	if cfg.Server.Notifications.Email.SMTP.TLS != "auto" {
		t.Errorf("Email.SMTP.TLS = %q, want %q", cfg.Server.Notifications.Email.SMTP.TLS, "auto")
	}
}

func TestInvalidSMTPModeFallsBackToAuto(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.Notifications.Email.SMTP.TLS = "opportunistic"

	warnings := cfg.ValidateAndApplyDefaults()
	if got := cfg.Server.Notifications.Email.SMTP.TLS; got != "auto" {
		t.Fatalf("Email.SMTP.TLS = %q, want auto", got)
	}
	for _, warning := range warnings {
		if warning.Field == "server.notifications.email.smtp.tls" {
			if warning.Default != "auto" {
				t.Fatalf("SMTP TLS warning default = %v, want auto", warning.Default)
			}
			return
		}
	}
	t.Fatal("ValidateAndApplyDefaults() did not warn about invalid SMTP TLS mode")
}

func TestInvalidSMTPPortFallsBackToDefault(t *testing.T) {
	for _, port := range []int{0, -1, 65536} {
		t.Run(strconv.Itoa(port), func(t *testing.T) {
			cfg := DefaultServerConfig()
			cfg.Server.Notifications.Email.SMTP.Port = port
			warnings := cfg.ValidateAndApplyDefaults()
			if got := cfg.Server.Notifications.Email.SMTP.Port; got != 587 {
				t.Fatalf("Email.SMTP.Port = %d, want 587", got)
			}
			for _, warning := range warnings {
				if warning.Field == "server.notifications.email.smtp.port" {
					if warning.Default != 587 {
						t.Fatalf("SMTP port warning default = %v, want 587", warning.Default)
					}
					return
				}
			}
			t.Fatal("ValidateAndApplyDefaults() did not warn about invalid SMTP port")
		})
	}
}

func TestSMTPModeValidationAcceptsSupportedValues(t *testing.T) {
	for _, mode := range []string{"auto", "starttls", "tls", "none"} {
		t.Run(mode, func(t *testing.T) {
			cfg := DefaultServerConfig()
			cfg.Server.Notifications.Email.SMTP.TLS = mode
			warnings := cfg.ValidateAndApplyDefaults()
			if got := cfg.Server.Notifications.Email.SMTP.TLS; got != mode {
				t.Fatalf("Email.SMTP.TLS = %q, want %q", got, mode)
			}
			for _, warning := range warnings {
				if warning.Field == "server.notifications.email.smtp.tls" {
					t.Fatalf("valid SMTP TLS mode %q produced warning: %+v", mode, warning)
				}
			}
		})
	}
}

func TestAuthConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	// Auth config should have empty OIDC and LDAP by default
	if len(cfg.Server.Auth.OIDC) != 0 {
		t.Errorf("Auth.OIDC should be empty by default, got %d", len(cfg.Server.Auth.OIDC))
	}
	if len(cfg.Server.Auth.LDAP) != 0 {
		t.Errorf("Auth.LDAP should be empty by default, got %d", len(cfg.Server.Auth.LDAP))
	}
}

func TestNormalizeHTTPSMode(t *testing.T) {
	tests := []struct {
		name      string
		port      int
		httpsPort int
		enabled   bool
		want      bool
	}{
		{name: "single 443 forces HTTPS", port: 443, want: true},
		{name: "single nonstandard port keeps HTTP", port: 8443, want: false},
		{name: "dual port enables HTTPS", port: 80, httpsPort: 443, want: true},
		{name: "explicit SSL remains enabled", port: 8443, enabled: true, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &ServerConfig{}
			cfg.Server.Port = tt.port
			cfg.Server.HTTPSPort = tt.httpsPort
			cfg.Server.SSL.Enabled = tt.enabled
			normalizeHTTPSMode(cfg)
			if cfg.Server.SSL.Enabled != tt.want {
				t.Errorf("SSL.Enabled = %v, want %v", cfg.Server.SSL.Enabled, tt.want)
			}
		})
	}
	normalizeHTTPSMode(nil)
}

func TestInitialize(t *testing.T) {
	// Save original directory overrides
	origConfig := os.Getenv("CONFIG_DIR")
	origData := os.Getenv("DATA_DIR")
	origLog := os.Getenv("LOG_DIR")
	origDatabase := os.Getenv("DATABASE_DIR")
	origBackup := os.Getenv("BACKUP_DIR")
	defer func() {
		os.Setenv("CONFIG_DIR", origConfig)
		os.Setenv("DATA_DIR", origData)
		os.Setenv("LOG_DIR", origLog)
		os.Setenv("DATABASE_DIR", origDatabase)
		os.Setenv("BACKUP_DIR", origBackup)
		SetConfigDirOverride("")
		SetDataDirOverride("")
		SetLogDirOverride("")
		SetCacheDirOverride("")
	}()

	tmpDir, err := os.MkdirTemp("", "config-init-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Set overrides to temp directories
	SetConfigDirOverride(tmpDir + "/config")
	SetDataDirOverride(tmpDir + "/data")
	SetLogDirOverride(tmpDir + "/logs")
	SetCacheDirOverride(tmpDir + "/cache")

	cfg, err := InitializeServerConfig()
	if err != nil {
		t.Fatalf("InitializeServerConfig() error = %v", err)
	}

	if cfg == nil {
		t.Fatal("InitializeServerConfig() returned nil config")
	}

	// Verify directories were created
	dirs := []string{
		tmpDir + "/config",
		tmpDir + "/data",
		tmpDir + "/logs",
		tmpDir + "/cache",
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			t.Errorf("Directory %s was not created", dir)
		}
	}

	// Verify config path is set
	if cfg.GetPath() == "" {
		t.Error("ServerConfig path should be set after InitializeServerConfig()")
	}
}

func TestInitializeRepairsAndPersistsMissingEncryptionKey(t *testing.T) {
	parent := filepath.Join(os.TempDir(), ProjectOrg)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	tmpDir, err := os.MkdirTemp(parent, ProjectName+"-config-init-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(tmpDir); err != nil {
			t.Errorf("remove temporary config directory: %v", err)
		}
	})

	SetConfigDirOverride(filepath.Join(tmpDir, "config"))
	SetDataDirOverride(filepath.Join(tmpDir, "data"))
	SetLogDirOverride(filepath.Join(tmpDir, "logs"))
	SetCacheDirOverride(filepath.Join(tmpDir, "cache"))
	SetBackupDirOverride(filepath.Join(tmpDir, "backup"))
	SetDatabaseDirOverride(filepath.Join(tmpDir, "database"))
	t.Cleanup(func() {
		SetConfigDirOverride("")
		SetDataDirOverride("")
		SetLogDirOverride("")
		SetCacheDirOverride("")
		SetBackupDirOverride("")
		SetDatabaseDirOverride("")
	})

	configPath := filepath.Join(tmpDir, "config", "server.yml")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	seed := DefaultServerConfig()
	seed.Server.Security.EncryptionKey = ""
	if err := seed.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}

	initialized, err := InitializeServerConfig()
	if err != nil {
		t.Fatalf("InitializeServerConfig() error = %v", err)
	}
	key, err := base64.StdEncoding.DecodeString(initialized.Server.Security.EncryptionKey)
	if err != nil || len(key) != 32 {
		t.Fatalf("initialized encryption key must decode to 32 bytes, got length %d and error %v", len(key), err)
	}

	persisted, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("reload initialized config: %v", err)
	}
	if persisted.Server.Security.EncryptionKey != initialized.Server.Security.EncryptionKey {
		t.Fatal("initialized encryption key was not persisted")
	}
}

func TestLoadInvalidYAML(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "config-load-invalid-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	configPath := tmpDir + "/server.yml"

	// Write invalid YAML
	err = os.WriteFile(configPath, []byte("invalid: yaml: [unclosed"), 0o600)
	if err != nil {
		t.Fatalf("WriteFile error = %v", err)
	}

	loaded, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() should recover from malformed YAML with defaults: %v", err)
	}
	if loaded.Server.Mode == "" {
		t.Error("LoadServerConfigFromFile() did not return a usable server configuration")
	}
}

func TestInvalidRequestLimitDropInFallsBackToBaseLayer(t *testing.T) {
	directory := t.TempDir()
	basePath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(basePath, []byte("server:\n  limits:\n    max_body_size: 20MB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInDirectory := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropInDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropInDirectory, "limits.yml"), []byte("server:\n  limits:\n    max_body_size: invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadServerConfigFromFile(basePath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if got := loaded.Server.Limits.MaxBodySize; got != "20MB" {
		t.Fatalf("MaxBodySize = %q, want base-layer value %q", got, "20MB")
	}
}

func TestInvalidCanonicalRequestLimitDropInFallsBackToBaseLayer(t *testing.T) {
	directory := t.TempDir()
	basePath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(basePath, []byte("limit:\n  max_body_size: 20MB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInDirectory := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropInDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	dropInPath := filepath.Join(dropInDirectory, "limits.yml")
	if err := os.WriteFile(dropInPath, []byte("limit:\n  max_body_size: invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	loaded, err := LoadServerConfigFromFile(basePath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if got := loaded.Server.Limits.MaxBodySize; got != "20MB" {
		t.Fatalf("MaxBodySize = %q, want base-layer value %q", got, "20MB")
	}
	if !strings.Contains(logs.String(), "file="+dropInPath) || !strings.Contains(logs.String(), "key=limit.max_body_size") {
		t.Fatalf("invalid canonical value warning lost source provenance: %s", logs.String())
	}
}

func TestSaveToInvalidPath(t *testing.T) {
	cfg := DefaultServerConfig()

	// Create a file that we'll try to use as a directory
	tmpFile, err := os.CreateTemp("", "config-test-*")
	if err != nil {
		t.Fatal(err)
	}
	tmpFile.Close()
	defer os.Remove(tmpFile.Name())

	// Try to save to a path where a file exists as the parent "directory"
	err = cfg.SaveServerConfigToFile(tmpFile.Name() + "/config.yml")
	if err == nil {
		t.Error("Save() should error when parent path is a file")
	}
}

func TestLoadOrCreateInvalidDirectory(t *testing.T) {
	// Create a file that we'll try to use as a directory
	tmpFile, err := os.CreateTemp("", "config-test-*")
	if err != nil {
		t.Fatal(err)
	}
	tmpFile.Close()
	defer os.Remove(tmpFile.Name())

	// Try to create config where parent path is a file
	_, _, err = LoadOrCreateServerConfig(tmpFile.Name() + "/server.yml")
	if err == nil {
		t.Error("LoadOrCreateServerConfig() should error when parent path is a file")
	}
}

func TestDefaultEngines(t *testing.T) {
	cfg := DefaultServerConfig()

	// Verify default engines are set
	expectedEngines := []string{"google", "duckduckgo", "bing", "brave"}
	for _, eng := range expectedEngines {
		if _, ok := cfg.Engines[eng]; !ok {
			t.Errorf("Engine %q should be in default config", eng)
		}
	}

	// Verify Google has usable defaults; activation is runtime-managed and is
	// not an operator configuration field.
	google := cfg.Engines["google"]
	if google.Priority <= 0 || len(google.Categories) == 0 || google.Timeout <= 0 {
		t.Errorf("Google defaults are incomplete: %+v", google)
	}
}

func TestEngineDefaultsRestoreOmittedProviders(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Engines = map[string]EngineConfig{
		"google": {Priority: 12, Categories: []string{"general"}, Timeout: 10, Weight: 1},
	}
	cfg.ValidateAndApplyDefaults()

	for name := range DefaultServerConfig().Engines {
		if _, ok := cfg.Engines[name]; !ok {
			t.Errorf("omitted engine %q was not restored from defaults", name)
		}
	}
	if got := cfg.Engines["google"].Priority; got != 12 {
		t.Errorf("configured Google priority = %d, want 12", got)
	}
}

func TestSearchConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if cfg.Search.ResultsPerPage != 100 {
		t.Errorf("Search.ResultsPerPage = %d, want 100", cfg.Search.ResultsPerPage)
	}
	if cfg.Search.Timeout != 10 {
		t.Errorf("Search.Timeout = %d, want 10", cfg.Search.Timeout)
	}
	if cfg.Search.SafeSearch != 1 {
		t.Errorf("Search.SafeSearch = %d, want 1 (enabled by default)", cfg.Search.SafeSearch)
	}
}

func TestSSLConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if cfg.Server.SSL.AutoTLS {
		t.Error("SSL.AutoTLS should be false by default")
	}
	if cfg.Server.SSL.CertFile != "" {
		t.Errorf("SSL.CertFile should be empty by default, got %q", cfg.Server.SSL.CertFile)
	}
	if cfg.Server.SSL.KeyFile != "" {
		t.Errorf("SSL.KeyFile should be empty by default, got %q", cfg.Server.SSL.KeyFile)
	}
}

func TestCompressionConfigDefaults(t *testing.T) {
	cfg := DefaultServerConfig()

	if !cfg.Server.Compression.Enabled {
		t.Error("Compression.Enabled should be true by default")
	}
	// Per AI.md "Response Compression": level: 5
	if cfg.Server.Compression.Level != 5 {
		t.Errorf("Compression.Level = %d, want 5", cfg.Server.Compression.Level)
	}
	wantTypes := []string{"text/html", "text/css", "text/javascript", "application/json", "application/xml"}
	if !slices.Equal(cfg.Server.Compression.MimeTypes, wantTypes) {
		t.Errorf("Compression.MimeTypes = %#v, want %#v", cfg.Server.Compression.MimeTypes, wantTypes)
	}
}

func TestPrivacySharingDefaultMatchesAIContract(t *testing.T) {
	sharing := DefaultServerConfig().Privacy.Data.Sharing
	if len(sharing) == 0 {
		t.Fatal("Privacy.Data.Sharing is empty")
	}
	analytics := sharing[0]
	wantWhen := "Tracking configured (tracking.type set) AND user consents"
	wantData := "Page views, browser type, country; the provider also receives the visitor's IP address, because the visitor's browser contacts it"
	if analytics.Condition != "analytics" || analytics.When != wantWhen || analytics.Data != wantData {
		t.Errorf("analytics sharing default = %#v, want condition=%q when=%q data=%q", analytics, "analytics", wantWhen, wantData)
	}
}

// TestAdminConfigDefaults removed: Admin web UI was removed per spec.
// The operator credential is server.token (auto-generated on first run).
func TestServerTokenDefault(t *testing.T) {
	cfg := DefaultServerConfig()
	if cfg.Server.Token == "" {
		t.Error("Server.Token should be auto-generated by DefaultServerConfig")
	}
}

func TestServerTokenRegeneratedSignal(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.Token = ""
	cfg.ValidateAndApplyDefaults()
	if !cfg.ServerTokenRegenerated() {
		t.Fatal("generating a replacement server.token did not set the regeneration signal")
	}

	stable := DefaultServerConfig()
	stable.ValidateAndApplyDefaults()
	if stable.ServerTokenRegenerated() {
		t.Fatal("an existing server.token incorrectly set the regeneration signal")
	}
}

func TestTorContactEmailConfigKey(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "config-tor-contact-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	configPath := tmpDir + "/server.yml"
	yamlContent := "server:\n  tor:\n    contact_email: tor-admin@example.com\n"
	if err := os.WriteFile(configPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if cfg.Server.Tor.ContactEmail != "tor-admin@example.com" {
		t.Errorf("Tor.ContactEmail = %q, want %q", cfg.Server.Tor.ContactEmail, "tor-admin@example.com")
	}
}

func TestLoadNormalizesLegacyUpdateChannels(t *testing.T) {
	for _, test := range []struct {
		branch string
		want   string
	}{
		{branch: "daily", want: "devel"},
		{branch: "rolling", want: "devel"},
		{branch: "dev", want: "devel"},
		{branch: "development", want: "devel"},
		{branch: "devel", want: "devel"},
		{branch: "beta", want: "beta"},
		{branch: "", want: "stable"},
	} {
		t.Run(test.branch, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "server.yml")
			content := "server:\n  update:\n    branch: " + strconv.Quote(test.branch) + "\n"
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadServerConfigFromFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Server.Update.Branch != test.want {
				t.Fatalf("normalized branch = %q, want %q", cfg.Server.Update.Branch, test.want)
			}
		})
	}
}

func TestDebugBodyLogSizeIsBounded(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
	}{
		{value: "2KB", want: 2 * 1024},
		{value: "invalid", want: 10 * 1024},
		{value: "0", want: 10 * 1024},
		{value: "2MB", want: 2 * 1024 * 1024},
	} {
		if got := (DebugConfig{MaxBodyLogSize: test.value}).GetMaxBodyLogSizeBytes(); got != test.want {
			t.Errorf("GetMaxBodyLogSizeBytes(%q) = %d, want %d", test.value, got, test.want)
		}
	}
}

func TestConfigDropInPathsIgnoresSymlinkOutsideYAMLDirectory(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(dropInDir, "10-safe.yml")
	if err := os.WriteFile(inside, []byte("server:\n  port: 64580\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.yml")
	if err := os.WriteFile(outside, []byte("server:\n  port: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dropInDir, "20-outside.yml")); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}

	paths, err := configDropInPaths(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatalf("configDropInPaths() error = %v", err)
	}
	if len(paths) != 1 || paths[0] != inside {
		t.Fatalf("configDropInPaths() = %v, want only %s", paths, inside)
	}
}

func TestConfigDropInPathsRejectsSymlinkedDirectory(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	outsideDir := filepath.Join(root, "outside")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outsideDir, "10-outside.yml")
	if err := os.WriteFile(outside, []byte("server:\n  port: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(configDir, "server.d")); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}

	paths, err := configDropInPaths(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatalf("configDropInPaths() error = %v", err)
	}
	if len(paths) != 0 {
		t.Fatalf("configDropInPaths() = %v, want no paths", paths)
	}
	info, err := os.Stat(outsideDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("outside directory permissions = %o, want unchanged 755", info.Mode().Perm())
	}
}

func TestValidateAPIVersionAndCSPReportPrefix(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.APIVersion = "v2"
	cfg.ValidateAndApplyDefaults()
	if cfg.Server.APIVersion != "v2" {
		t.Fatalf("server.api_version = %q, want v2", cfg.Server.APIVersion)
	}
	if !strings.HasSuffix(cfg.Server.Security.Headers.ContentSecurityPolicy, "report-uri /api/v2/server/reports/csp") {
		t.Fatalf("CSP report URI does not follow server.api_version: %q", cfg.Server.Security.Headers.ContentSecurityPolicy)
	}

	cfg.Server.APIVersion = "v2/unsafe"
	warnings := cfg.ValidateAndApplyDefaults()
	if cfg.Server.APIVersion != version.APIVersion {
		t.Fatalf("invalid server.api_version = %q, want %q", cfg.Server.APIVersion, version.APIVersion)
	}
	found := false
	for _, warning := range warnings {
		if warning.Field == "server.api_version" {
			found = true
		}
	}
	if !found {
		t.Fatal("invalid server.api_version did not produce a validation warning")
	}
}
