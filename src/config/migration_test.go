package config

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/security"
	"gopkg.in/yaml.v3"
)

func migratedScalarText(document *yaml.Node, path string) string {
	node := configPathValue(document, path)
	if node == nil || node.Kind != yaml.ScalarNode {
		return ""
	}
	return node.Value
}

func TestMigrateLegacySchedulerSchedulesAndTaskKeys(t *testing.T) {
	dir := t.TempDir()
	serverPath := filepath.Join(dir, "server.yml")
	contents := "server:\n  schedule:\n    database_check: '@every 3m'\n    unknown_task: '@daily'\n    disk_check:\n      - malformed\n  scheduler:\n    timezone: UTC\n    tasks:\n      backup_daily:\n        schedule: '@daily'\n        timeout: 2h\n        retention: 99\nscheduler:\n  backup_daily:\n    enabled: true\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migrateLegacyConfiguration() = %t, %v; want changed migration", changed, err)
	}

	backup, err := os.ReadFile(serverPath + ".bak")
	if err != nil {
		t.Fatalf("read migration backup: %v", err)
	}
	if !strings.Contains(string(backup), "unknown_task") || !strings.Contains(string(backup), "malformed") {
		t.Fatalf("migration backup did not preserve unknown/malformed legacy schedules: %s", backup)
	}

	area, err := yamlNodeFromConfig(serverPath)
	if err != nil {
		t.Fatalf("read migrated server config: %v", err)
	}
	if got := configScalarValue(area, "scheduler.database_check.schedule"); got != "@every 3m" {
		encoded, _ := yaml.Marshal(area)
		t.Fatalf("migrated scalar schedule = %q, want %q; migrated config: %s", got, "@every 3m", encoded)
	}
	if got := configScalarValue(area, "scheduler.backup_daily.timeout"); got != "2h" {
		t.Fatalf("migrated timeout = %q, want 2h", got)
	}
	if configPathValue(area, "scheduler.backup_daily.retention") != nil {
		t.Fatal("legacy per-task retention was retained; retention belongs under backup.retention")
	}
	if configPathValue(area, "scheduler.unknown_task") != nil {
		t.Fatal("unknown scheduler task was migrated")
	}
	if got := configScalarValue(area, "scheduler.timezone"); got != "UTC" {
		t.Fatalf("legacy scheduler timezone = %q, want UTC", got)
	}
	if got := configScalarValue(area, "server.scheduler.tasks.backup_daily.enabled"); got != "" {
		t.Fatalf("legacy nested scheduler settings remain at old path: %q", got)
	}
}

func TestMigrateLegacyKeyDoesNotOverrideHigherPrecedenceCanonicalValue(t *testing.T) {
	dir := t.TempDir()
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  port: 64580\n  title: Migrated title\n  logging:\n    level: warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	canonicalPath := filepath.Join(dropInDir, "30-logs.yml")
	if err := os.WriteFile(canonicalPath, []byte("log:\n  level: error\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateLegacyConfiguration(serverPath); err != nil {
		t.Fatalf("migrateLegacyConfiguration() error = %v", err)
	}
	server, err := yamlNodeFromConfig(serverPath)
	if err != nil {
		t.Fatalf("read server.yml: %v", err)
	}
	if got := configPathValue(server, "server.logging.level"); got != nil {
		t.Fatalf("legacy source value remains after canonical value won: %#v", got)
	}
	canonical, err := yamlNodeFromConfig(canonicalPath)
	if err != nil {
		t.Fatalf("read canonical drop-in: %v", err)
	}
	if got := configScalarValue(canonical, "log.level"); got != "error" {
		t.Fatalf("higher-precedence canonical value = %q, want %q", got, "error")
	}
	if got := configScalarValue(server, "branding.title"); got != "Migrated title" {
		t.Fatalf("in-place legacy key = %q, want migrated title", got)
	}
	if _, err := os.Stat(filepath.Join(dropInDir, "logging.yml")); !os.IsNotExist(err) {
		t.Fatalf("legacy value was materialized in logging.yml: err = %v", err)
	}
}

func TestMigrateLegacyHTTPSPortDropsLegacyValueWhenDropInSetsCanonicalPort(t *testing.T) {
	dir := t.TempDir()
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  port: 64580\n  https_port: 8443\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	canonicalPath := filepath.Join(dropInDir, "30-network.yml")
	if err := os.WriteFile(canonicalPath, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateLegacyConfiguration(serverPath); err != nil {
		t.Fatalf("migrateLegacyConfiguration() error = %v", err)
	}
	server, err := yamlNodeFromConfig(serverPath)
	if err != nil {
		t.Fatalf("read server.yml: %v", err)
	}
	if got := configPathValue(server, "server.https_port"); got != nil {
		t.Fatalf("legacy https_port remains despite canonical port: %#v", got)
	}
	canonical, err := yamlNodeFromConfig(canonicalPath)
	if err != nil {
		t.Fatalf("read canonical drop-in: %v", err)
	}
	if got := configPathValue(canonical, "server.port"); got == nil || got.Value != "8080" {
		t.Fatalf("canonical port = %#v, want 8080", got)
	}
}

func TestMigrateLegacyKeysInPlaceAndSecrets(t *testing.T) {
	dir := t.TempDir()
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverPath := filepath.Join(dir, "server.yml")
	contents := "server:\n  port: 8080\n  token: operator-token\n  title: Legacy title\n  web:\n    csp:\n      frame_src_extra: https://frame.example\n  metrics:\n    endpoint: /old-metrics\nsearch:\n  safe_search: true\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropInDir, "branding.yml"), []byte("branding:\n  title: Existing title\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migrateLegacyConfiguration() = %v, %v", changed, err)
	}
	server, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(server), "token:") || !strings.Contains(string(server), "branding:\n  title: Legacy title") || !strings.Contains(string(server), "safe_search: true") {
		t.Fatalf("settings did not remain in server.yml while credentials moved: %s", server)
	}
	backup, err := os.Stat(serverPath + ".bak")
	if err != nil || backup.Mode().Perm() != 0o600 {
		t.Fatalf("migration backup mode = %v, err = %v", backup, err)
	}
	branding, err := os.ReadFile(filepath.Join(dropInDir, "branding.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var brandingConfig struct {
		Branding struct {
			Title string `yaml:"title"`
		} `yaml:"branding"`
	}
	if err := yaml.Unmarshal(branding, &brandingConfig); err != nil {
		t.Fatal(err)
	}
	if brandingConfig.Branding.Title != "Existing title" {
		t.Fatalf("existing drop-in value lost: %s", branding)
	}
	loaded, err := LoadServerConfigFromFile(serverPath)
	if err != nil {
		t.Fatalf("load migrated configuration: %v", err)
	}
	if loaded.Branding.Title != "Existing title" {
		t.Fatalf("effective branding title = %q, want higher-precedence drop-in value", loaded.Branding.Title)
	}
	secrets, err := os.ReadFile(filepath.Join(dir, "secrets.yml"))
	if err != nil || !strings.Contains(string(secrets), "operator-token") {
		t.Fatalf("operator token not moved to secrets.yml: %s, err %v", secrets, err)
	}
	if !strings.Contains(string(server), "frame_src_extra") {
		t.Fatalf("legacy server.web was not migrated in place: %s", server)
	}
}

func TestMigrateLegacyPrivacySectionToRoot(t *testing.T) {
	dir := t.TempDir()
	serverPath := filepath.Join(dir, "server.yml")
	contents := "server:\n  privacy:\n    data:\n      sold: true\n    cookies:\n      preferences_enabled: false\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	if _, err := migrateLegacyConfiguration(serverPath); err != nil {
		t.Fatalf("migrateLegacyConfiguration() error = %v", err)
	}
	node, err := yamlNodeFromConfig(serverPath)
	if err != nil {
		t.Fatalf("read migrated config: %v", err)
	}
	if got := configPathValue(node, "privacy.data.sold"); got == nil || got.Tag != "!!bool" || got.Value != "true" {
		t.Fatalf("privacy.data.sold = %#v, want true", got)
	}
	if got := configPathValue(node, "privacy.cookies.preferences_enabled"); got == nil || got.Tag != "!!bool" || got.Value != "false" {
		t.Fatalf("privacy.cookies.preferences_enabled = %#v, want false", got)
	}
	if got := configPathValue(node, "server.privacy"); got != nil {
		t.Fatalf("legacy server.privacy remains after migration: %#v", got)
	}
}

func TestLegacyYAMLDropInDirectoryRenamesToServerD(t *testing.T) {
	dir := t.TempDir()
	legacyDir := filepath.Join(dir, "yaml.d")
	if err := os.Mkdir(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(legacyDir, "20-test.yml")
	if err := os.WriteFile(legacyPath, []byte("server:\n  title: legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := configDropInPaths(filepath.Join(dir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(dir, "server.d", "20-test.yml")
	if len(paths) != 1 || paths[0] != wantPath {
		t.Fatalf("drop-in paths = %#v, want %q", paths, wantPath)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy directory remains after successful rename: %v", err)
	}
}

func TestMigrateEncryptedLegacyDNSCredentialsIntoFlatSecretMap(t *testing.T) {
	dir := t.TempDir()
	serverPath := filepath.Join(dir, "server.yml")
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	ciphertext, err := security.EncryptAESGCM(key, []byte(`{"CF_DNS_API_TOKEN":"legacy-provider-token"}`))
	if err != nil {
		t.Fatalf("encrypt legacy fixture: %v", err)
	}
	contents := "server:\n  port: 64580\n  security:\n    encryption_key: " + key + "\n  ssl:\n    letsencrypt:\n      provider: cloudflare\n      credentials_encrypted: enc:v1:" + ciphertext + "\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migrateLegacyConfiguration() = %t, %v", changed, err)
	}
	server, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(server), "credentials_encrypted") || strings.Contains(string(server), "legacy-provider-token") {
		t.Fatalf("legacy credential remains in server.yml: %s", server)
	}
	secrets, err := os.ReadFile(filepath.Join(dir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read migrated secrets.yml: %v", err)
	}
	var migrated struct {
		SSL struct {
			LetsEncrypt struct {
				DNSCredentials map[string]string `yaml:"dns_credentials"`
			} `yaml:"letsencrypt"`
		} `yaml:"ssl"`
	}
	if err := yaml.Unmarshal(secrets, &migrated); err != nil {
		t.Fatalf("decode migrated secrets.yml: %v", err)
	}
	stored := migrated.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"]
	if !strings.HasPrefix(stored, "enc:v1:") || strings.Contains(string(secrets), "legacy-provider-token") {
		t.Fatalf("DNS credential was not encrypted at rest: %s", secrets)
	}
	plaintext, err := security.DecryptAESGCM(key, strings.TrimPrefix(stored, "enc:v1:"))
	if err != nil || string(plaintext) != "legacy-provider-token" {
		t.Fatalf("decrypt migrated DNS credential = %q, %v", plaintext, err)
	}
}

func TestMigrateEncryptedLegacyDNSCredentialsPreservesSourceOnFailure(t *testing.T) {
	dir := t.TempDir()
	serverPath := filepath.Join(dir, "server.yml")
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	contents := "server:\n  port: 64580\n  security:\n    encryption_key: " + key + "\n  ssl:\n    letsencrypt:\n      provider: cloudflare\n      credentials_encrypted: enc:v1:not-valid-ciphertext\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := migrateLegacyConfiguration(serverPath); err == nil || changed {
		t.Fatalf("migrateLegacyConfiguration() = %t, %v, want preserved migration failure", changed, err)
	}
	current, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(serverPath + ".bak")
	if err != nil {
		t.Fatalf("read preserved backup: %v", err)
	}
	if string(current) != contents || string(backup) != contents {
		t.Fatalf("failed migration changed source or backup; current=%q backup=%q", current, backup)
	}
}

func TestLoadMigratesWebSettingsToCanonicalRoot(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := `server:
  port: 64580
  web:
    announcements:
      enabled: false
    cors: https://legacy.example.test
    cookie_consent:
      message: Custom consent message
      policy_url: /custom-privacy
    robots:
      allow: [/custom]
    security:
      contact: security@example.test
`
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if migrated, err := migrateLegacyConfiguration(configPath); err != nil || !migrated {
		t.Fatalf("migrateLegacyConfiguration() = %t, %v, want migration", migrated, err)
	}

	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if cfg.Web.Announcements.Enabled {
		t.Fatal("web.announcements.enabled = true, want migrated false")
	}
	if cfg.Web.CORS != "https://legacy.example.test" {
		t.Fatalf("web.cors = %q, want migrated CORS fallback", cfg.Web.CORS)
	}
	if got := cfg.Server.CORS.AllowedOrigins; len(got) != 1 || got[0] != "https://legacy.example.test" {
		t.Fatalf("server.cors.allowed_origins = %#v, want migrated fallback origin", got)
	}
	if len(cfg.Web.Robots.Allow) != 1 || cfg.Web.Robots.Allow[0] != "/custom" {
		t.Fatalf("web.robots.allow = %#v, want [/custom]", cfg.Web.Robots.Allow)
	}
	if cfg.Web.Security.Contact != "security@example.test" {
		t.Fatalf("web.security.contact = %q, want migrated contact", cfg.Web.Security.Contact)
	}
	if cfg.Privacy.Consent.Message != "Custom consent message" {
		t.Fatalf("server.privacy.consent.message = %q, want migrated message", cfg.Privacy.Consent.Message)
	}
	if cfg.Privacy.Consent.PolicyURL != "/custom-privacy" {
		t.Fatalf("privacy.consent.policy_url = %q, want migrated URL", cfg.Privacy.Consent.PolicyURL)
	}
}

func TestMigrateClearSiteDataCompatibilityAliasToCanonicalKeys(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	contents := `server:
  port: 64580
  security:
    headers:
      clear_site_data:
        on_token_revocation: false
        on_consent_withdrawal: false
        execution_contexts: true
        removed_option: true
`
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if migrated, err := migrateLegacyConfiguration(configPath); err != nil || !migrated {
		t.Fatalf("migrateLegacyConfiguration() = %t, %v; want migration", migrated, err)
	}

	document, err := yamlNodeFromConfig(configPath)
	if err != nil {
		t.Fatalf("read migrated config: %v", err)
	}
	for path, want := range map[string]string{
		"web.headers.clear_site_data_on_token_revocation":   "false",
		"web.headers.clear_site_data_on_consent_withdrawal": "false",
		"web.headers.clear_site_data_execution_contexts":    "true",
	} {
		if got := migratedScalarText(document, path); got != want {
			encoded, _ := yaml.Marshal(document)
			t.Errorf("%s = %q, want %q; migrated config: %s", path, got, want, encoded)
		}
	}
	if configPathValue(document, "server.security.headers.clear_site_data") != nil {
		t.Fatal("legacy Clear-Site-Data alias remains after migration")
	}
	if got := configPathValue(document, "web.headers.clear_site_data_removed_option"); got != nil {
		t.Fatalf("unsupported legacy option was migrated: %#v", got)
	}

	config, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if config.Web.Headers.ClearSiteDataOnTokenRevocation || config.Web.Headers.ClearSiteDataOnConsentWithdrawal || !config.Web.Headers.ClearSiteDataExecutionContexts {
		t.Fatalf("Clear-Site-Data config = %#v, want false, false, true", config.Web.Headers)
	}
}

func TestMigrateClearSiteDataAliasDoesNotOverrideCanonicalDropIn(t *testing.T) {
	dir := t.TempDir()
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "server.yml")
	contents := `server:
  port: 64580
  security:
    headers:
      clear_site_data:
        on_token_revocation: false
`
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInPath := filepath.Join(dropInDir, "20-security.yml")
	if err := os.WriteFile(dropInPath, []byte("web:\n  headers:\n    clear_site_data_on_token_revocation: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateLegacyConfiguration(configPath); err != nil {
		t.Fatalf("migrateLegacyConfiguration() error = %v", err)
	}

	document, err := yamlNodeFromConfig(configPath)
	if err != nil {
		t.Fatalf("read migrated config: %v", err)
	}
	if got := configPathValue(document, "web.headers.clear_site_data_on_token_revocation"); got != nil {
		t.Fatalf("base config retained a legacy value that conflicts with the drop-in: %#v", got)
	}
	config, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if !config.Web.Headers.ClearSiteDataOnTokenRevocation {
		t.Fatal("higher-precedence canonical drop-in was not preserved")
	}
}

func TestMigrateLegacyServerDatabaseToRootDB(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := `server:
  port: 64580
  database:
    driver: libsql
    url: https://database.example.test
    pool:
      max_open: 8
`
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if migrated, err := migrateLegacyConfiguration(configPath); err != nil || !migrated {
		t.Fatalf("migrateLegacyConfiguration() = %t, %v; want migration", migrated, err)
	}

	document, err := yamlNodeFromConfig(configPath)
	if err != nil {
		t.Fatalf("read migrated config: %v", err)
	}
	if configPathValue(document, "server.database") != nil {
		t.Fatal("legacy server.database section remains after migration")
	}
	if got := configScalarValue(document, "db.driver"); got != "libsql" {
		t.Fatalf("db.driver = %q, want libsql", got)
	}
	if got := configScalarValue(document, "db.url"); got != "https://database.example.test" {
		t.Fatalf("db.url = %q, want the migrated URL", got)
	}
	if got := migratedScalarText(document, "db.pool.max_open"); got != "8" {
		encoded, _ := yaml.Marshal(document)
		t.Fatalf("db.pool.max_open = %q, want 8; migrated config: %s", got, encoded)
	}

	config, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if config.Database.Driver != "libsql" || config.Database.Pool.MaxOpen != 8 {
		t.Fatalf("root db config = %#v, want libsql with pool max_open 8", config.Database)
	}
}

func TestMigrateLegacyDatabaseShapeToRootDB(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := `server:
  port: 64580
database:
  type: libsql
  primary:
    url: https://database.example.test
`
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if migrated, err := migrateLegacyConfiguration(configPath); err != nil || !migrated {
		t.Fatalf("migrateLegacyConfiguration() = %t, %v; want migration", migrated, err)
	}
	document, err := yamlNodeFromConfig(configPath)
	if err != nil {
		t.Fatalf("read migrated config: %v", err)
	}
	if configPathValue(document, "database") != nil {
		t.Fatal("legacy database section remains after migration")
	}
	if got := configScalarValue(document, "db.driver"); got != "libsql" {
		t.Fatalf("db.driver = %q, want libsql", got)
	}
	if got := configScalarValue(document, "db.url"); got != "https://database.example.test" {
		t.Fatalf("db.url = %q, want migrated URL", got)
	}
}

func TestLoadDefaultsCORSOriginsToWildcard(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 64580\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if got := cfg.Server.CORS.AllowedOrigins; len(got) != 1 || got[0] != "*" {
		t.Fatalf("server.cors.allowed_origins = %#v, want [*]", got)
	}
}

func TestMigrateRemovedGeoIPSettingsInServerYML(t *testing.T) {
	dir := t.TempDir()
	serverPath := filepath.Join(dir, "server.yml")
	contents := `server:
  port: 64580
  geoip:
    enabled: false
    dir: /old/geoip
    databases:
      country: true
    deny_countries: [CN]
  compliance:
    enabled: true
    gdpr: false
`
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migrateLegacyConfiguration() = %v, %v, want removed legacy keys", changed, err)
	}

	server, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(server), "dir:") || strings.Contains(string(server), "databases:") || strings.Contains(string(server), "enabled: false") {
		t.Fatalf("removed GeoIP settings remained after migration: %s", server)
	}
	if !strings.Contains(string(server), "compliance:") || !strings.Contains(string(server), "gdpr: false") {
		t.Fatalf("unrelated compliance settings were changed: %s", server)
	}
}

func TestMigrateRemovedWebLLMSEnabledSetting(t *testing.T) {
	dir := t.TempDir()
	serverPath := filepath.Join(dir, "server.yml")
	contents := "server:\n  port: 64580\nweb:\n  llms:\n    enabled: true\n"
	if err := os.WriteFile(serverPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migrateLegacyConfiguration() = %t, %v, want removed legacy setting", changed, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.d", "web.yml")); !os.IsNotExist(err) {
		t.Fatalf("removed web.llms.enabled setting was written to web.yml: err = %v", err)
	}
	server, err := yamlNodeFromConfig(serverPath)
	if err != nil {
		t.Fatalf("read migrated server.yml: %v", err)
	}
	if configPathValue(server, "web.llms.enabled") != nil {
		t.Fatal("removed web.llms.enabled setting remained in server.yml")
	}
}

func TestMigrateRemovedGeoIPSettingsFromDropIns(t *testing.T) {
	dir := t.TempDir()
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  port: 64580\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropInDir, "security.yml"), []byte("server:\n  geoip:\n    enabled: true\n    dir: /old/geoip\n    databases:\n      country: true\n    allow_countries: [US]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropInDir, "privacy.yml"), []byte("server:\n  compliance:\n    enabled: true\n    hipaa: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migrateLegacyConfiguration() = %v, %v, want removed legacy keys", changed, err)
	}

	security, err := os.ReadFile(filepath.Join(dropInDir, "security.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(security), "dir:") || strings.Contains(string(security), "databases:") || strings.Contains(string(security), "enabled:") {
		t.Fatalf("removed GeoIP settings remained in drop-in: %s", security)
	}
	if !strings.Contains(string(security), "allow_countries") {
		t.Fatalf("supported GeoIP settings were lost from drop-in: %s", security)
	}
	privacy, err := os.ReadFile(filepath.Join(dropInDir, "privacy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(privacy), "enabled: true") || !strings.Contains(string(privacy), "hipaa: false") {
		t.Fatalf("unmapped compliance key or standard changed in drop-in: %s", privacy)
	}
}

func TestMigrateTopLevelCLIConfigStaysInServerYML(t *testing.T) {
	dir := t.TempDir()
	serverPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  cluster:\n    enabled: true\ncli:\n  binary_download:\n    dir: /data/scourli/cli\n    require_auth: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migrateLegacyConfiguration() = %v, %v", changed, err)
	}
	server, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(server), "binary_download:") {
		t.Fatalf("CLI settings were removed from server.yml: %s", server)
	}
	if strings.Contains(string(server), "cluster:") {
		t.Fatalf("unsupported cluster setting remained in server.yml: %s", server)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.d")); !os.IsNotExist(err) {
		t.Fatalf("migration created server.d unexpectedly: %v", err)
	}
}

func TestMigrateUnassignedServerSectionStaysInServerYML(t *testing.T) {
	dir := t.TempDir()
	serverPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  auth:\n    enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyConfiguration(serverPath)
	if err != nil || changed {
		t.Fatalf("migrateLegacyConfiguration() = %v, %v, want unchanged", changed, err)
	}
	server, err := os.ReadFile(serverPath)
	if err != nil || !strings.Contains(string(server), "auth:") || !strings.Contains(string(server), "enabled: false") {
		t.Fatalf("unassigned project section was not kept in server.yml: %s, %v", server, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.d")); !os.IsNotExist(err) {
		t.Fatalf("migration created server.d unexpectedly: %v", err)
	}
}

func TestImportLegacyAppSecretStoresBeforeRemovingConfigValue(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	const legacySecret = "legacy-installation-secret"
	const legacyPreviousSecret = "legacy-previous-installation-secret"
	const legacyPreviousExpires = "2026-12-01T00:00:00Z"
	const legacyPreviousKey = "legacy-previous-encryption-key"
	if err := os.WriteFile(configPath, []byte("server:\n  security:\n    installation_secret: "+legacySecret+"\n    installation_secret_previous: "+legacyPreviousSecret+"\n    installation_secret_previous_expires: "+legacyPreviousExpires+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets.yml"), []byte("server:\n  security:\n    encryption_key_previous: "+legacyPreviousKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbManager, err := database.NewDatabaseManager(&database.DatabaseConfig{
		Driver:  "sqlite",
		DataDir: filepath.Join(dir, "db"),
		MaxOpen: 1,
		MaxIdle: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dbManager.Close()
	if err := database.InitSchema(context.Background(), dbManager); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.ImportLegacyAppSecrets(context.Background(), dbManager.ServerDB()); err != nil {
		t.Fatal(err)
	}
	stored, err := database.GetSecret(context.Background(), dbManager.ServerDB(), "installation_secret")
	if err != nil || stored.Value != legacySecret {
		t.Fatalf("stored installation secret = %#v, err %v", stored, err)
	}
	storedPrevious, err := database.GetSecret(context.Background(), dbManager.ServerDB(), "encryption_key_previous")
	if err != nil || storedPrevious.Value != legacyPreviousKey {
		t.Fatalf("stored previous encryption key = %#v, err %v", storedPrevious, err)
	}
	storedInstallationPrevious, err := database.GetSecret(context.Background(), dbManager.ServerDB(), "installation_secret_previous")
	if err != nil || storedInstallationPrevious.Value != legacyPreviousSecret {
		t.Fatalf("stored previous installation secret = %#v, err %v", storedInstallationPrevious, err)
	}
	storedInstallationUntil, err := database.GetSecret(context.Background(), dbManager.ServerDB(), "installation_secret_previous_until")
	if err != nil || storedInstallationUntil.Value != legacyPreviousExpires {
		t.Fatalf("stored previous installation expiry = %#v, err %v", storedInstallationUntil, err)
	}
	if cfg.Server.Security.InstallationSecretPrevious != legacyPreviousSecret || cfg.Server.Security.InstallationSecretPreviousExpires != legacyPreviousExpires {
		t.Fatalf("runtime installation rotation state = (%q, %q)", cfg.Server.Security.InstallationSecretPrevious, cfg.Server.Security.InstallationSecretPreviousExpires)
	}
	remaining, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(remaining), legacySecret) {
		t.Fatalf("legacy secret remained in config after database import: %s", remaining)
	}
	remaining, err = os.ReadFile(filepath.Join(dir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(remaining), legacyPreviousKey) {
		t.Fatalf("legacy secret remained in secrets.yml after database import: %s", remaining)
	}
}

func TestMigrateLegacyHTTPSPort(t *testing.T) {
	for _, test := range []struct {
		name, input, want string
	}{
		{name: "folds single port", input: "server:\n  port: 8080\n  https_port: 8443\n", want: "port: \"8080,8443\""},
		{name: "keeps dual port", input: "server:\n  port: \"8080,9443\"\n  https_port: 8443\n", want: "port: \"8080,9443\""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var document yaml.Node
			if err := yaml.Unmarshal([]byte(test.input), &document); err != nil {
				t.Fatal(err)
			}
			if !migrateLegacyHTTPSPort(&document) {
				t.Fatal("expected legacy port migration")
			}
			encoded, err := yaml.Marshal(&document)
			if err != nil {
				t.Fatal(err)
			}
			port := mappingValue(mappingValue(configYAMLRoot(&document), "server"), "port")
			if port == nil || port.Value != strings.Trim(test.want[len("port: "):], `"`) || port.Tag != "!!str" || strings.Contains(string(encoded), "https_port") {
				t.Fatalf("unexpected migrated config: %s", encoded)
			}
		})
	}
}

func TestMigrateLegacyLokiTokenIntoSecrets(t *testing.T) {
	for _, test := range []struct {
		name, input, want string
	}{
		{
			name:  "renames old token",
			input: "metrics:\n  loki:\n    token: legacy-push\n",
			want:  "legacy-push",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			serverPath := filepath.Join(dir, "server.yml")
			if err := os.WriteFile(serverPath, []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			changed, err := migrateLegacyConfiguration(serverPath)
			if err != nil || !changed {
				t.Fatalf("migrateLegacyConfiguration() = %t, %v, want migration", changed, err)
			}
			serverDocument, err := yamlNodeFromConfig(serverPath)
			if err != nil {
				t.Fatal(err)
			}
			if token := configPathValue(serverDocument, "metrics.loki.token"); token != nil && (token.Kind != yaml.MappingNode || len(token.Content) != 0) {
				t.Fatalf("Loki push credential was not moved out of server.yml: %#v", serverDocument)
			}
			if configPathValue(serverDocument, "metrics.loki.token.push") != nil {
				t.Fatalf("Loki push credential remained in server.yml: %#v", serverDocument)
			}
			secretsDocument, err := yamlNodeFromConfig(filepath.Join(dir, "secrets.yml"))
			if err != nil {
				t.Fatal(err)
			}
			if got := configScalarValue(secretsDocument, "metrics.loki.token.push"); got != test.want {
				t.Fatalf("secrets.yml Loki push token = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMigrateLegacyLokiTokenLosesToHigherPrecedencePushToken(t *testing.T) {
	dir := t.TempDir()
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(serverPath, []byte("metrics:\n  loki:\n    token: legacy-push\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInPath := filepath.Join(dropInDir, "20-loki.yml")
	if err := os.WriteFile(dropInPath, []byte("metrics:\n  loki:\n    token:\n      push: canonical-push\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyConfiguration(serverPath)
	if err != nil || !changed {
		t.Fatalf("migrateLegacyConfiguration() = %t, %v, want migration", changed, err)
	}
	serverDocument, err := yamlNodeFromConfig(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if configPathValue(serverDocument, "metrics.loki.token") != nil {
		t.Fatalf("legacy token remained in server.yml: %#v", serverDocument)
	}
	secretsDocument, err := yamlNodeFromConfig(filepath.Join(dir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := configScalarValue(secretsDocument, "metrics.loki.token.push"); got != "canonical-push" {
		t.Fatalf("secrets.yml Loki push token = %q, want higher-precedence canonical token", got)
	}
}
