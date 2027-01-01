package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/security"
	"gopkg.in/yaml.v3"
)

func TestEncryptDNSCredentialsAtRest(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.SSL.LetsEncrypt.DNS.Credentials = map[string]string{"CF_DNS_API_TOKEN": "test-token-value"}
	if err := cfg.encryptDNSCredentials(); err != nil {
		t.Fatalf("encryptDNSCredentials() error = %v", err)
	}
	encoded := cfg.Server.SSL.LetsEncrypt.DNS.Credentials["CF_DNS_API_TOKEN"]
	if !strings.HasPrefix(encoded, "enc:v1:") || strings.Contains(encoded, "test-token-value") {
		t.Fatalf("DNS credential was not encrypted: %q", encoded)
	}
	plaintext, err := security.DecryptAESGCM(cfg.Server.Security.EncryptionKey, strings.TrimPrefix(encoded, "enc:v1:"))
	if err != nil {
		t.Fatalf("decrypt encrypted DNS credential: %v", err)
	}
	if string(plaintext) != "test-token-value" || !cfg.needsSave {
		t.Fatalf("decrypted credential = %q, needsSave = %t", plaintext, cfg.needsSave)
	}
}

func TestSSLConfigUsesNestedDNSProviderAndCredentials(t *testing.T) {
	var cfg SSLConfig
	if err := yaml.Unmarshal([]byte("letsencrypt:\n  dns:\n    provider: cloudflare\n    credentials:\n      CF_DNS_API_TOKEN: encrypted-value\n"), &cfg); err != nil {
		t.Fatalf("yaml.Unmarshal() error = %v", err)
	}
	if cfg.LetsEncrypt.DNS.Provider != "cloudflare" {
		t.Fatalf("DNS provider = %q, want cloudflare", cfg.LetsEncrypt.DNS.Provider)
	}
	if got := cfg.LetsEncrypt.DNS.Credentials["CF_DNS_API_TOKEN"]; got != "encrypted-value" {
		t.Fatalf("DNS credential = %q, want encrypted-value", got)
	}
}

func TestPortPairConfigRoundTrip(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.Port = 8080
	cfg.Server.HTTPSPort = 8443
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := cfg.SaveServerConfigToFile(path); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !strings.Contains(string(data), `port: 8080,8443`) || strings.Contains(string(data), "https_port:") {
		t.Fatalf("saved port pair is not canonical: %s", data)
	}
	loaded, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if loaded.Server.Port != 8080 || loaded.Server.HTTPSPort != 8443 {
		t.Fatalf("loaded ports = %d,%d, want 8080,8443", loaded.Server.Port, loaded.Server.HTTPSPort)
	}
}

func TestHTTPSOnlyPortConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: \"none:8443\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if loaded.Server.Port != 0 || loaded.Server.HTTPSPort != 8443 || !loaded.Server.IsDualPortMode() {
		t.Fatalf("loaded listener ports = (%d, %d), HTTPS-only = %t", loaded.Server.Port, loaded.Server.HTTPSPort, loaded.Server.IsDualPortMode())
	}
	if loaded.Server.SSL.Enabled {
		t.Fatal("HTTPS-only port selection changed ssl.enabled")
	}
	if err := loaded.SaveServerConfigToFile(path); err != nil {
		t.Fatalf("SaveServerConfigToFile() error = %v", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), `port: "none:8443"`) {
		t.Fatalf("valid HTTPS-only port spelling was not preserved: %s", saved)
	}
}

func TestConfigSaveExtractsGeneratedSecretsAndPreservesOperatorSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	secretPath := filepath.Join(dir, "secrets.yml")
	generatedToken := "adm_" + strings.Repeat("a", 32)
	if err := os.WriteFile(path, []byte("server:\n  operator_token: "+generatedToken+"\npage:\n  contact:\n    captcha:\n      secret_key: operator-captcha-secret\nbackup:\n  encryption:\n    password: backup-key-material\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte("notify:\n  email:\n    smtp:\n      password: smtp-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := extractCredentialsFromFiles(path); err != nil || !changed {
		t.Fatalf("extractCredentialsFromFiles() = %t, %v", changed, err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if cfg.Server.Backup.EncryptionPassword != "backup-key-material" {
		t.Fatalf("loaded backup encryption password = %q, want configured secret", cfg.Server.Backup.EncryptionPassword)
	}
	if !cfg.Server.Backup.Encryption.Enabled {
		t.Fatal("backup encryption enabled should be derived from the configured password")
	}
	if err := cfg.SaveServerConfigToFile(path); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	mainConfig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	secretConfig, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainConfig), generatedToken) || strings.Contains(string(mainConfig), "smtp-password") || strings.Contains(string(mainConfig), "operator-captcha-secret") || strings.Contains(string(mainConfig), "backup-key-material") {
		t.Fatalf("server.yml must not contain credentials: %s", mainConfig)
	}
	for _, expected := range []string{generatedToken, "smtp-password", "operator-captcha-secret"} {
		if !strings.Contains(string(secretConfig), expected) {
			t.Fatalf("secrets.yml missing preserved value %q: %s", expected, secretConfig)
		}
	}
	if strings.Contains(string(secretConfig), "backup-key-material") || !strings.Contains(string(secretConfig), "enc:v1:") {
		t.Fatalf("backup password is not encrypted in secrets.yml: %s", secretConfig)
	}
	reloaded, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("reload encrypted backup password: %v", err)
	}
	if reloaded.Server.Backup.EncryptionPassword != "backup-key-material" {
		t.Fatalf("reloaded backup password = %q", reloaded.Server.Backup.EncryptionPassword)
	}
	if !reloaded.Server.Backup.Encryption.Enabled {
		t.Fatal("reloaded backup encryption enabled should be derived from the configured password")
	}
	if mode := fileMode(t, secretPath); mode != 0o600 {
		t.Fatalf("secrets.yml mode = %04o, want 0600", mode)
	}
}

func TestBackupEncryptionEnabledIgnoresConfiguredValueWithoutPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("backup:\n  encryption:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if loaded.Server.Backup.Encryption.Enabled {
		t.Fatal("backup encryption enabled should be false without a password")
	}
}

func TestConfigSavePreservesOperatorTokenInServerConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	const operatorToken = "adm_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := os.WriteFile(path, []byte("server:\n  operator_token: "+operatorToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := extractCredentialsFromFiles(path); err != nil || !changed {
		t.Fatalf("extractCredentialsFromFiles() = %t, %v", changed, err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SaveServerConfigToFile(path); err != nil {
		t.Fatal(err)
	}
	mainConfig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainConfig), operatorToken) {
		t.Fatalf("operator-managed token remains in server.yml: %s", mainConfig)
	}
	secretConfig, err := os.ReadFile(filepath.Join(dir, "secrets.yml"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read secrets.yml: %v", err)
	}
	if !strings.Contains(string(secretConfig), operatorToken) {
		t.Fatalf("operator-managed token was not moved to secrets.yml: %s", secretConfig)
	}
}

func TestConfigLoadCorrectsConfigAndDropInModes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: 8080\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dropIn := filepath.Join(dropInDir, "10-extra.yml")
	if err := os.WriteFile(dropIn, []byte("search:\n  results_per_page: 20\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadServerConfigFromFile(path); err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	for _, filename := range []string{path, dropIn} {
		if mode := fileMode(t, filename); mode != 0o600 {
			t.Errorf("%s mode = %04o, want 0600", filename, mode)
		}
	}
	if mode := fileMode(t, dropInDir); mode != 0o700 {
		t.Errorf("server.d mode = %04o, want 0700", mode)
	}
}

func TestInitialConfigWritesOnlyNonDefaultValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	cfg := DefaultServerConfig()
	cfg.Server.Logs.Level = "debug"
	if err := cfg.SaveServerConfigToFile(path); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read server.yml: %v", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatalf("parse server.yml: %v", err)
	}
	logs := mappingValue(document.Content[0], "logging")
	if got := mappingValue(logs, "level"); got == nil || got.Value != "debug" {
		t.Fatalf("logging.level = %#v, want debug", got)
	}
	if mappingValue(logs, "defaults") != nil {
		t.Fatalf("default log settings should not be written: %#v", logs)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "server.d")); !os.IsNotExist(err) {
		t.Fatalf("initial config unexpectedly created server.d: %v", err)
	}
	loaded, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("load saved config: %v", err)
	}
	if loaded.Server.Logs.Defaults.Rotate != "weekly,50MB" || loaded.Server.Logs.Defaults.Keep != "none" || loaded.Server.Logs.Access.Rotate != "monthly" || loaded.Server.Logs.Audit.Rotate != "daily" {
		t.Fatalf("shared log defaults or overrides were not restored: %#v", loaded.Server.Logs)
	}
}

func TestPeekServerAuditSettingsUsesMergedLogsDropIns(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  logs:\n    audit:\n      filename: audit-main.jsonl\n      group: main-readers\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropInDir, "logs.yml"), []byte("server:\n  logs:\n    audit:\n      filename: audit-custom.jsonl\n      group: readers\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	filename, group, err := PeekServerAuditSettings(configPath)
	if err != nil {
		t.Fatalf("PeekServerAuditSettings() error = %v", err)
	}
	if filename != "audit-custom.jsonl" || group != "readers" {
		t.Fatalf("PeekServerAuditSettings() = (%q, %q), want configured values", filename, group)
	}
	if !validAuditFilename("a1._-z") || validAuditFilename("../audit.log") || validAuditFilename(".hidden") || validAuditFilename(strings.Repeat("a", 65)) {
		t.Fatal("audit filename validation did not enforce the basename contract")
	}
}

func TestEarlyPeeksReadCanonicalPIDAndAuditSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	content := "server:\n  port: 64580\n  pid: false\nlog:\n  audit:\n    file: audit-canonical.jsonl\n    group: audit-readers\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	enabled, found, err := PeekServerPIDFile(path)
	if err != nil || !found || enabled {
		t.Fatalf("PeekServerPIDFile() = (%t, %t, %v), want (false, true, nil)", enabled, found, err)
	}
	filename, group, err := PeekServerAuditSettings(path)
	if err != nil || filename != "audit-canonical.jsonl" || group != "audit-readers" {
		t.Fatalf("PeekServerAuditSettings() = (%q, %q, %v), want canonical values", filename, group, err)
	}
}

func TestAuditLogFilenameConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	cfg := DefaultServerConfig()
	cfg.Server.Logs.Audit.Filename = "audit-custom.jsonl"
	cfg.Server.Logs.Audit.Group = "readers"
	if err := cfg.SaveServerConfigToFile(path); err != nil {
		t.Fatalf("save audit settings: %v", err)
	}
	loaded, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("load audit settings: %v", err)
	}
	if got := AuditLogFilename(loaded); got != "audit-custom.jsonl" || loaded.Server.Logs.Audit.Group != "readers" {
		t.Fatalf("loaded audit settings = (%q, %q), want configured values", got, loaded.Server.Logs.Audit.Group)
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestPeekServerPortReadsOnlyPortValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	content := "server:\n  port: \"8080,8443\"\n  address: 42\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	httpPort, httpsPort, found, err := PeekServerPort(path)
	if err != nil {
		t.Fatalf("PeekServerPort() error = %v", err)
	}
	if !found || httpPort != 8080 || httpsPort != 8443 {
		t.Fatalf("PeekServerPort() = %d,%d,%t, want 8080,8443,true", httpPort, httpsPort, found)
	}
}

func TestPeekServerAddressReadsOnlyAddressValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	content := "server:\n  address: \"[::]\"\n  port: invalid\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	address, found, err := PeekServerAddress(path)
	if err != nil {
		t.Fatalf("PeekServerAddress() error = %v", err)
	}
	if !found || address != "[::]" {
		t.Fatalf("PeekServerAddress() = %q,%t, want [::],true", address, found)
	}
}

func TestPeekConfigDirectoriesMergesOnlyServerFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("data:\n  dir: /var/lib/search\nlogging:\n  dir: /var/log/search\ncache:\n  dir: /var/cache/search\nbackup:\n  dir: /var/backups/search\n"), 0o600); err != nil {
		t.Fatalf("write server.yml: %v", err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatalf("create server.d: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dropInDir, "20-directories.yml"), []byte("data:\n  dir: /srv/search-data\ncache:\n  dir: /srv/scourli-cache\nlogging:\n  dir: /srv/scourli-log\n"), 0o600); err != nil {
		t.Fatalf("write directory drop-in: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets.yml"), []byte("backup:\n  dir: /secrets-must-not-be-read\n"), 0o600); err != nil {
		t.Fatalf("write secrets.yml: %v", err)
	}

	data, log, cache, backup, err := PeekConfigDirectories(path)
	if err != nil {
		t.Fatalf("PeekConfigDirectories() error = %v", err)
	}
	if data != "/srv/search-data" || log != "/srv/scourli-log" || cache != "/srv/scourli-cache" || backup != "/var/backups/search" {
		t.Fatalf("PeekConfigDirectories() = (%q, %q, %q, %q), want merged server files only", data, log, cache, backup)
	}
}

func TestEarlyDirectoryPeekRejectsUnsafeOverridesAndUsesLowerLayer(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	baseData := filepath.Join(dir, "base-data")
	baseLog := filepath.Join(dir, "base-log")
	baseCache := filepath.Join(dir, "base-cache")
	baseBackup := filepath.Join(dir, "base-backup")
	content := "data:\n  dir: " + baseData + "\nlogging:\n  dir: " + baseLog + "\ncache:\n  dir: " + baseCache + "\nbackup:\n  dir: " + baseBackup + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write server.yml: %v", err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatalf("create server.d: %v", err)
	}
	unsafe := "data:\n  dir: ../outside\nlogging:\n  dir: \"bad\\u0001path\"\n"
	if err := os.WriteFile(filepath.Join(dropInDir, "20-unsafe.yml"), []byte(unsafe), 0o600); err != nil {
		t.Fatalf("write unsafe directory drop-in: %v", err)
	}

	data, log, cache, backup, err := PeekConfigDirectories(path)
	if err != nil {
		t.Fatalf("PeekConfigDirectories() error = %v", err)
	}
	for name, pair := range map[string][2]string{
		"data":   {data, baseData},
		"log":    {log, baseLog},
		"cache":  {cache, baseCache},
		"backup": {backup, baseBackup},
	} {
		if pair[0] != pair[1] {
			t.Errorf("early %s directory = %q, want lower-layer %q", name, pair[0], pair[1])
		}
	}
}

func TestDirectoryPathEmptyAndNullValuesUseLowerLayer(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	baseData := filepath.Join(dir, "base-data")
	baseCache := filepath.Join(dir, "base-cache")
	content := "data:\n  dir: " + baseData + "\ncache:\n  dir: " + baseCache + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write server.yml: %v", err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatalf("create server.d: %v", err)
	}
	dropIn := filepath.Join(dropInDir, "20-empty-directories.yml")
	if err := os.WriteFile(dropIn, []byte("data:\n  dir: \"\"\ncache:\n  dir: null\n"), 0o600); err != nil {
		t.Fatalf("write drop-in: %v", err)
	}

	data, _, cache, _, err := PeekConfigDirectories(path)
	if err != nil {
		t.Fatalf("PeekConfigDirectories() error = %v", err)
	}
	if data != baseData || cache != baseCache {
		t.Fatalf("early directory peek returned data=%q cache=%q, want lower-layer data=%q cache=%q", data, cache, baseData, baseCache)
	}

	config, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if config.Data.Dir != baseData || config.Server.Cache.Dir != baseCache {
		t.Fatalf("loaded directory config returned data=%q cache=%q, want lower-layer data=%q cache=%q", config.Data.Dir, config.Server.Cache.Dir, baseData, baseCache)
	}
}

func TestConfigLayerRejectsUnsafeDirectoryPathsBeforeMerge(t *testing.T) {
	basePath := filepath.Join(t.TempDir(), "base-data")
	base := &yaml.Node{}
	if err := yaml.Unmarshal([]byte("data:\n  dir: "+basePath+"\n"), base); err != nil {
		t.Fatalf("decode base config: %v", err)
	}
	baseWinners := make(map[string]string)
	if err := recordConfigSources(base, "", "server.yml", baseWinners, false); err != nil {
		t.Fatalf("record base sources: %v", err)
	}
	if err := sanitizeCanonicalConfigLayer(&base, baseWinners, nil); err != nil {
		t.Fatalf("sanitize base config: %v", err)
	}
	dropIn := &yaml.Node{}
	if err := yaml.Unmarshal([]byte("data:\n  dir: ../outside\ncache:\n  dir: \"bad\\u0001path\"\n"), dropIn); err != nil {
		t.Fatalf("decode unsafe drop-in: %v", err)
	}
	dropInWinners := make(map[string]string)
	if err := recordConfigSources(dropIn, "", "server.d/20-unsafe.yml", dropInWinners, false); err != nil {
		t.Fatalf("record drop-in sources: %v", err)
	}
	if err := sanitizeCanonicalConfigLayer(&dropIn, dropInWinners, nil); err != nil {
		t.Fatalf("sanitize unsafe drop-in: %v", err)
	}
	merged := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	winners := make(map[string]string)
	mergeConfigNodes(merged, base, "", "server.yml", winners)
	mergeConfigNodes(merged, dropIn, "", "server.d/20-unsafe.yml", winners)
	if got := configPathValue(merged, "data.dir"); got == nil || got.Value != basePath {
		t.Fatalf("merged data.dir = %v, want valid lower-layer %q", got, basePath)
	}
	if got := configPathValue(merged, "cache.dir"); got != nil {
		t.Fatalf("merged cache.dir = %q, want unsafe value removed", got.Value)
	}
}

func TestPeekServerPIDFile(t *testing.T) {
	for _, test := range []struct {
		name    string
		value   string
		want    bool
		present bool
	}{{"enabled", "true", true, true}, {"disabled", "false", false, true}, {"missing", "", false, false}} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "server.yml")
			content := "server:\n"
			if test.value != "" {
				content += "  pidfile: " + test.value + "\n"
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatalf("WriteFile() error = %v", err)
			}
			got, found, err := PeekServerPIDFile(path)
			if err != nil {
				t.Fatalf("PeekServerPIDFile() error = %v", err)
			}
			if got != test.want || found != test.present {
				t.Fatalf("PeekServerPIDFile() = %t,%t, want %t,%t", got, found, test.want, test.present)
			}
		})
	}
}

func TestPeekServerPortAndAddressMergeOrderedDropIns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: \"8080,8443\"\n  address: 127.0.0.1\n"), 0o600); err != nil {
		t.Fatalf("write server.yml: %v", err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatalf("create server.d: %v", err)
	}
	for name, content := range map[string]string{
		"10-listen.yml": "server:\n  port: \"8181,8444\"\n  address: \"::1\"\n",
		"20-port.yml":   "server:\n  port: \"8282,9443\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dropInDir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write drop-in %s: %v", name, err)
		}
	}

	httpPort, httpsPort, found, err := PeekServerPort(path)
	if err != nil {
		t.Fatalf("PeekServerPort() error = %v", err)
	}
	if !found || httpPort != 8282 || httpsPort != 9443 {
		t.Fatalf("PeekServerPort() = %d,%d,%t, want 8282,9443,true", httpPort, httpsPort, found)
	}
	address, found, err := PeekServerAddress(path)
	if err != nil {
		t.Fatalf("PeekServerAddress() error = %v", err)
	}
	if !found || address != "::1" {
		t.Fatalf("PeekServerAddress() = %q,%t, want ::1,true", address, found)
	}
}

func TestPeekServerSkipsMalformedFilesUntilFullLoadFile(t *testing.T) {
	for _, malformedBase := range []bool{false, true} {
		name := "malformed drop-in"
		if malformedBase {
			name = "malformed base config"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "server.yml")
			base := "server:\n  port: 8080\n  address: 127.0.0.1\n"
			if malformedBase {
				base = "server: [\n"
			}
			if err := os.WriteFile(path, []byte(base), 0o600); err != nil {
				t.Fatalf("write server.yml: %v", err)
			}
			dropInDir := filepath.Join(dir, "server.d")
			if err := os.Mkdir(dropInDir, 0o700); err != nil {
				t.Fatalf("create server.d: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dropInDir, "10-invalid.yml"), []byte("server: [\n"), 0o600); err != nil {
				t.Fatalf("write malformed drop-in: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dropInDir, "20-listen.yml"), []byte("server:\n  port: 9090\n  address: \"[::1]\"\n"), 0o600); err != nil {
				t.Fatalf("write valid drop-in: %v", err)
			}

			httpPort, _, found, err := PeekServerPort(path)
			if err != nil {
				t.Fatalf("PeekServerPort() error = %v", err)
			}
			if !found || httpPort != 9090 {
				t.Fatalf("PeekServerPort() = %d,%t, want 9090,true", httpPort, found)
			}
			address, found, err := PeekServerAddress(path)
			if err != nil {
				t.Fatalf("PeekServerAddress() error = %v", err)
			}
			if !found || address != "[::1]" {
				t.Fatalf("PeekServerAddress() = %q,%t, want [::1],true", address, found)
			}
			if _, err := LoadServerConfigFromFile(path); err != nil {
				t.Fatalf("LoadServerConfigFromFile() should recover from malformed YAML with defaults: %v", err)
			}
		})
	}
}

// TestSetDatabaseDirOverride covers the 0% SetDatabaseDirOverride function.
func TestSetDatabaseDirOverride(t *testing.T) {
	SetDatabaseDirOverride("/test/db")
	defer SetDatabaseDirOverride("")

	got := GetDatabaseDir()
	if got != "/test/db" {
		t.Errorf("GetDatabaseDir() with database override = %q, want /test/db", got)
	}
}

// TestSetDatabaseDirOverrideClear verifies clearing the override restores normal behavior.
func TestSetDatabaseDirOverrideClear(t *testing.T) {
	SetDatabaseDirOverride("")
	got := GetDatabaseDir()
	if got == "" {
		t.Error("GetDatabaseDir() after clearing override should not be empty")
	}
}

// TestIsNoColor covers both branches: NO_COLOR unset (false) and set (true).
func TestIsNoColor(t *testing.T) {
	tests := []struct {
		name   string
		setVal string
		unset  bool
		want   bool
	}{
		{"NO_COLOR not set", "", true, false},
		{"NO_COLOR set to 1", "1", false, true},
		{"NO_COLOR set to empty", "", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.unset {
				os.Unsetenv("NO_COLOR")
			} else {
				os.Setenv("NO_COLOR", tt.setVal)
				defer os.Unsetenv("NO_COLOR")
			}
			got := IsNoColor()
			if got != tt.want {
				t.Errorf("IsNoColor() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestIsDumbTerminal covers both branches: TERM=xterm (false) and TERM=dumb (true).
func TestIsDumbTerminal(t *testing.T) {
	orig := os.Getenv("TERM")
	defer os.Setenv("TERM", orig)

	tests := []struct {
		name   string
		envVal string
		want   bool
	}{
		{"xterm terminal", "xterm", false},
		{"dumb terminal", "dumb", true},
		{"empty terminal", "", false},
		{"vt100 terminal", "vt100", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			os.Setenv("TERM", tt.envVal)
			got := IsDumbTerminal()
			if got != tt.want {
				t.Errorf("IsDumbTerminal() with TERM=%q = %v, want %v", tt.envVal, got, tt.want)
			}
		})
	}
}

// TestConfigOnReload covers the 0% ServerConfig.OnReload method; verifies all registered hooks fire.
func TestConfigOnReload(t *testing.T) {
	cfg := DefaultServerConfig()

	tmp, err := os.CreateTemp(t.TempDir(), "server.*.yml")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if err := yaml.NewEncoder(tmp).Encode(cfg); err != nil {
		tmp.Close()
		t.Fatalf("yaml.Encode: %v", err)
	}
	tmp.Close()
	cfg.SetPath(tmp.Name())

	var callCount int
	cfg.OnReload(func(_ *ServerConfig) { callCount++ })
	cfg.OnReload(func(_ *ServerConfig) { callCount++ })

	if err := cfg.Reload(); err != nil {
		t.Fatalf("Reload() error: %v", err)
	}
	if callCount != 2 {
		t.Errorf("OnReload hooks called %d times, want 2", callCount)
	}
}

// TestGetConfigDirInContainer verifies GetConfigDir returns /config/scourli in a container.
func TestGetConfigDirInContainer(t *testing.T) {
	setContainerOverride(t, true)
	os.Unsetenv("CONFIG_DIR")
	os.Unsetenv("CONFIG_DIR")
	SetConfigDirOverride("")
	defer SetConfigDirOverride("")

	got := GetConfigDir()
	want := "/config/" + ProjectName
	if got != want {
		t.Errorf("GetConfigDir() in container = %q, want %q", got, want)
	}
}

// TestGetDataDirInContainer verifies GetDataDir returns /data/scourli in a container.
func TestGetDataDirInContainer(t *testing.T) {
	setContainerOverride(t, true)
	os.Unsetenv("DATA_DIR")
	os.Unsetenv("DATA_DIR")
	SetDataDirOverride("")
	defer SetDataDirOverride("")

	got := GetDataDir()
	want := "/data/" + ProjectName
	if got != want {
		t.Errorf("GetDataDir() in container = %q, want %q", got, want)
	}
}

// TestGetLogDirInContainer verifies GetLogDir returns /data/log/search in a container.
func TestGetLogDirInContainer(t *testing.T) {
	setContainerOverride(t, true)
	os.Unsetenv("LOG_DIR")
	os.Unsetenv("LOG_DIR")
	SetLogDirOverride("")
	defer SetLogDirOverride("")

	got := GetLogDir()
	want := "/data/log/" + ProjectName
	if got != want {
		t.Errorf("GetLogDir() in container = %q, want %q", got, want)
	}
}

// TestGetCacheDirInContainer verifies GetCacheDir returns /data/scourli/cache in a container.
func TestGetCacheDirInContainer(t *testing.T) {
	setContainerOverride(t, true)
	t.Setenv("CACHE_DIR", "")
	SetCacheDirOverride("")
	defer SetCacheDirOverride("")

	got := GetCacheDir()
	want := "/data/" + ProjectName + "/cache"
	if got != want {
		t.Errorf("GetCacheDir() in container = %q, want %q", got, want)
	}
}

// TestGetBackupDirInContainer verifies GetBackupDir returns /data/backups/search in a container.
func TestGetBackupDirInContainer(t *testing.T) {
	setContainerOverride(t, true)
	os.Unsetenv("BACKUP_DIR")
	os.Unsetenv("BACKUP_DIR")
	SetBackupDirOverride("")
	defer SetBackupDirOverride("")

	got := GetBackupDir()
	want := "/data/backups/" + ProjectName
	if got != want {
		t.Errorf("GetBackupDir() in container = %q, want %q", got, want)
	}
}

// TestGetPIDFileInContainer verifies containers never create a server PID file.
func TestGetPIDFileInContainer(t *testing.T) {
	setContainerOverride(t, true)
	t.Setenv("PID_FILE", "")
	SetPIDFileOverride("")
	SetPIDFileEnabled(true)
	defer SetPIDFileOverride("")

	got := GetPIDFile()
	if got != "" {
		t.Errorf("GetPIDFile() in container = %q, want empty", got)
	}
}

func TestPIDFileCanBeDisabled(t *testing.T) {
	setContainerOverride(t, false)
	SetPIDFileEnabled(true)
	SetPIDFileOverride("/tmp/scourli-test.pid")
	t.Cleanup(func() {
		SetPIDFileEnabled(true)
		SetPIDFileOverride("")
	})
	if got := GetPIDFile(); got != "/tmp/scourli-test.pid" {
		t.Fatalf("GetPIDFile() while enabled = %q, want override", got)
	}
	SetPIDFileEnabled(false)
	if got := GetPIDFile(); got != "" {
		t.Fatalf("GetPIDFile() while disabled = %q, want empty", got)
	}
}

// TestGetDatabaseDirInContainer verifies GetDatabaseDir returns the SQLite path in a container.
func TestGetDatabaseDirInContainer(t *testing.T) {
	setContainerOverride(t, true)
	os.Unsetenv("DATABASE_DIR")
	os.Unsetenv("DATABASE_DIR")
	SetDatabaseDirOverride("")
	defer SetDatabaseDirOverride("")

	got := GetDatabaseDir()
	if got != "/data/db/sqlite" {
		t.Errorf("GetDatabaseDir() in container = %q, want /data/db/sqlite", got)
	}
}

// TestEnsureSystemDirectories covers creation of the resolved system paths.
func TestEnsureSystemDirectories(t *testing.T) {
	setContainerOverride(t, false)
	root := t.TempDir()
	SetConfigDirOverride(filepath.Join(root, "config"))
	SetDataDirOverride(filepath.Join(root, "data"))
	SetDatabaseDirOverride(filepath.Join(root, "database"))
	SetLogDirOverride(filepath.Join(root, "log"))
	SetCacheDirOverride(filepath.Join(root, "cache"))
	previousPIDFileEnabled := PIDFileEnabled()
	SetPIDFileEnabled(false)
	t.Cleanup(func() {
		SetConfigDirOverride("")
		SetDataDirOverride("")
		SetDatabaseDirOverride("")
		SetLogDirOverride("")
		SetCacheDirOverride("")
		SetPIDFileEnabled(previousPIDFileEnabled)
	})

	if err := EnsureSystemDirectories("test"); err != nil {
		t.Fatalf("EnsureSystemDirectories() error = %v", err)
	}
	for _, dir := range []string{
		GetConfigDir(), GetDataDir(), GetDatabaseDir(), GetLogDir(), GetCacheDir(),
		GetSecurityDir(), GetSSLDir(), GetTorDir(), GetTorKeysDir(),
	} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Errorf("directory %q was not created: %v", dir, err)
		}
	}
	for _, dir := range []string{GetSecurityDir(), GetSSLDir(), GetTorDir(), GetTorKeysDir()} {
		if mode := fileMode(t, dir); mode != 0o700 {
			t.Errorf("sensitive directory %q mode = %04o, want 0700", dir, mode)
		}
	}
}

// TestGetDirEnvVarPaths covers the env-var early-return branches in each Get*Dir function.
// These returns are not hit by the container tests because env vars are checked before container detection.
func TestGetDirEnvVarPaths(t *testing.T) {
	tests := []struct {
		name    string
		envKey  string
		envVal  string
		fn      func() string
		cleanup func()
	}{
		{
			"GetConfigDir via CONFIG_DIR",
			"CONFIG_DIR", "/test/config2/search",
			GetConfigDir,
			func() { SetConfigDirOverride(""); os.Unsetenv("CONFIG_DIR") },
		},
		{
			"GetDataDir via DATA_DIR",
			"DATA_DIR", "/test/data2/search",
			GetDataDir,
			func() { SetDataDirOverride(""); os.Unsetenv("DATA_DIR") },
		},
		{
			"GetLogDir via LOG_DIR",
			"LOG_DIR", "/test/log2/search",
			GetLogDir,
			func() { SetLogDirOverride(""); os.Unsetenv("LOG_DIR") },
		},
		{
			"GetBackupDir via BACKUP_DIR",
			"BACKUP_DIR", "/test/backup2/search",
			GetBackupDir,
			func() { SetBackupDirOverride(""); os.Unsetenv("BACKUP_DIR") },
		},
		{
			"GetDatabaseDir via DATABASE_DIR",
			"DATABASE_DIR", "/test/db2/search",
			GetDatabaseDir,
			func() { SetDatabaseDirOverride(""); os.Unsetenv("DATABASE_DIR") },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(tt.cleanup)
			os.Setenv(tt.envKey, tt.envVal)
			got := tt.fn()
			if got != tt.envVal {
				t.Errorf("%s: got %q, want %q", tt.name, got, tt.envVal)
			}
		})
	}
}
