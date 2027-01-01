package config

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/database"
	"gopkg.in/yaml.v3"
)

func useResetTestDirectories(t *testing.T, root string) {
	t.Helper()
	SetConfigDirOverride(filepath.Join(root, "config"))
	SetDataDirOverride(filepath.Join(root, "data"))
	SetDatabaseDirOverride(filepath.Join(root, "db"))
	SetCacheDirOverride(filepath.Join(root, "cache"))
	SetLogDirOverride(filepath.Join(root, "logs"))
	SetBackupDirOverride(filepath.Join(root, "backups"))
	t.Cleanup(func() {
		SetConfigDirOverride("")
		SetDataDirOverride("")
		SetDatabaseDirOverride("")
		SetCacheDirOverride("")
		SetLogDirOverride("")
		SetBackupDirOverride("")
	})
}

func TestAppOwnedResetPathsLeavesExternalDirectoriesUntouched(t *testing.T) {
	base := t.TempDir()
	ownedRoot := filepath.Join(base, InternalOrg, InternalName)
	configDir := filepath.Join(ownedRoot, "config")
	ownedData := filepath.Join(ownedRoot, "data")
	externalData := filepath.Join(base, "external-data")
	owned, untouched := appOwnedResetPaths(configDir, configDir, ownedData, externalData)
	if len(owned) != 2 || owned[0] != configDir || owned[1] != ownedData {
		t.Fatalf("owned reset paths = %v, want config and owned data paths", owned)
	}
	if len(untouched) != 1 || untouched[0] != externalData {
		t.Fatalf("untouched reset paths = %v, want external data path", untouched)
	}
}

func TestResetLeavesExternalConfiguredDataDirectoryUntouched(t *testing.T) {
	root := filepath.Join(t.TempDir(), InternalOrg, InternalName)
	useResetTestDirectories(t, root)
	externalData := filepath.Join(t.TempDir(), "external-data")
	SetDataDirOverride(externalData)
	marker := filepath.Join(externalData, "operator-data")
	writeResetFile(t, marker, "keep")
	createStaleResetDatabase(t, root, "202612300001")
	configPath := filepath.Join(root, "config", "server.yml")
	writeResetFile(t, configPath, "server:\n  spec_version: '202612300001'\ndb:\n  driver: sqlite\n")

	reset, err := resetStaleInstallation(configPath)
	if err != nil || !reset {
		t.Fatalf("resetStaleInstallation() = %t, %v; want stale installation reset", reset, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
		t.Fatalf("external configured data = %q, %v; want untouched", data, err)
	}
}

func createStaleResetDatabase(t *testing.T, root, version string) {
	t.Helper()
	dm, err := database.NewDatabaseManager(&database.DatabaseConfig{
		Driver: "sqlite", DataDir: filepath.Join(root, "db"), MaxOpen: 2, MaxIdle: 1,
	})
	if err != nil {
		t.Fatalf("open reset database: %v", err)
	}
	if err := database.InitSchema(context.Background(), dm); err != nil {
		_ = dm.Close()
		t.Fatalf("initialize reset database: %v", err)
	}
	if _, err := dm.ServerDB().ExecWithTimeout(context.Background(), database.TimeoutSimpleQuery,
		"UPDATE server_state SET value = ? WHERE key = ?", version, "server.spec_version"); err != nil {
		_ = dm.Close()
		t.Fatalf("set stale template record: %v", err)
	}
	if err := dm.Close(); err != nil {
		t.Fatalf("close reset database: %v", err)
	}
}

func writeResetFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAppResetConstantsMatchProjectSpec(t *testing.T) {
	projectDir := filepath.Clean(filepath.Join("..", ".."))
	spec, err := os.ReadFile(filepath.Join(projectDir, "SPEC.md"))
	if err != nil {
		t.Fatalf("read SPEC.md: %v", err)
	}
	ai, err := os.ReadFile(filepath.Join(projectDir, "AI.md"))
	if err != nil {
		t.Fatalf("read AI.md: %v", err)
	}
	versionPattern := regexp.MustCompile(`(?m)^# .*([0-9]{12})$`)
	versionMatch := versionPattern.FindSubmatch(ai)
	cutoffPattern := regexp.MustCompile("(?m)^- The \\*\\*reset cutoff\\*\\* is `([0-9]{12})`")
	cutoffMatch := cutoffPattern.FindSubmatch(ai)
	if len(versionMatch) != 2 || len(cutoffMatch) != 2 {
		t.Fatal("AI.md does not contain a valid title version and reset cutoff")
	}
	cutoff := string(cutoffMatch[1])
	recordedVersion := string(versionMatch[1])
	section := appResetSpecSection(string(spec))
	appValues := resetSpecValues(section, "app_reset")
	wantReset := false
	if len(appValues) == 1 {
		value, parseErr := ParseBool(appValues[0], false)
		if parseErr == nil && value {
			wantReset = true
			cutoffValues := resetSpecValues(section, "reset_cutoff")
			if len(cutoffValues) == 1 && validSpecVersion(cutoffValues[0]) && cutoffValues[0] > cutoff {
				cutoff = cutoffValues[0]
			}
			if cutoff > recordedVersion {
				recordedVersion = cutoff
			}
		}
	}
	if specVersion != recordedVersion {
		t.Fatalf("config specification version = %s, want effective version %s", specVersion, recordedVersion)
	}
	if database.SpecVersion != recordedVersion {
		t.Fatalf("recorded specification versions = config:%s database:%s, want effective version %s", specVersion, database.SpecVersion, recordedVersion)
	}
	if AppResetCutoff != cutoff {
		t.Fatalf("AppResetCutoff = %s, want %s from AI.md and SPEC.md", AppResetCutoff, cutoff)
	}
	if AppReset != wantReset {
		t.Fatalf("AppReset = %t, want %t from SPEC.md", AppReset, wantReset)
	}
}

func TestResetInitEnvironmentPreservesOnlyExplicitConnectionKeys(t *testing.T) {
	for name, value := range map[string]string{
		"DATABASE_URL": "", "DB_TYPE": "postgres", "DB_HOST": "db.example.test", "DB_PORT": "5432",
		"DB_NAME": "scourli", "DB_USER": "app", "DB_PASSWORD": "db-secret", "DB_TOKEN": "",
		"CACHE_URL": "", "CACHE_TYPE": "valkey", "CACHE_HOST": "cache.example.test", "CACHE_PORT": "6380",
		"CACHE_DB": "4", "CACHE_USER": "cache-user", "CACHE_PASSWORD": "cache-secret",
	} {
		t.Setenv(name, value)
	}
	var settings installVersionFile
	applyResetEnvironmentDefaults(&settings)
	if settings.Connection == nil {
		t.Fatal("init-only connection environment was not preserved")
	}
	for path, want := range map[string]string{
		"driver": "postgres", "host": "db.example.test", "port": "5432", "name": "scourli", "user": "app",
		"cache.type": "valkey", "cache.host": "cache.example.test", "cache.port": "6380", "cache.db": "4", "cache.user": "cache-user",
	} {
		if node := configPathValue(settings.Connection, path); node == nil || node.Value != want {
			t.Errorf("connection %s = %v, want %q", path, node, want)
		}
	}
	if configPathValue(settings.Connection, "pool") != nil || configPathValue(settings.Connection, "cache.pool_size") != nil {
		t.Fatal("reset persisted connection defaults that were not supplied by init-only environment")
	}
	public, secret := splitResetConnection(settings.Connection)
	if configPathValue(public, "password") != nil || configPathValue(public, "cache.password") != nil {
		t.Fatal("reset connection rewrite left an environment password in public config")
	}
	for path, want := range map[string]string{"password": "db-secret", "cache.password": "cache-secret"} {
		if node := configPathValue(secret, path); node == nil || node.Value != want {
			t.Errorf("secret connection %s = %v, want preserved credential", path, node)
		}
	}
}

func TestSplitResetConnectionDropsUnknownKeys(t *testing.T) {
	var connection yaml.Node
	if err := yaml.Unmarshal([]byte(`driver: postgres
old_driver: postgresql
sslmode: verify-full
tls:
  mode: verify-full
  old_ca_file: /old/ca.pem
pool:
  max_open: 12
  old_max_connections: 44
cache:
  type: valkey
  username: old-user
  user: current-user
  tls:
    mode: require
    old_cert_file: /old/cert.pem
`), &connection); err != nil {
		t.Fatal(err)
	}
	if len(connection.Content) != 1 || connection.Content[0].Kind != yaml.MappingNode {
		t.Fatal("reset connection YAML did not decode to a mapping")
	}
	public, secret := splitResetConnection(connection.Content[0])
	for path, want := range map[string]string{
		"driver": "postgres", "tls.mode": "verify-full", "pool.max_open": "12",
		"cache.type": "valkey", "cache.user": "current-user", "cache.tls.mode": "require",
	} {
		if node := configPathValue(public, path); node == nil || node.Value != want {
			t.Errorf("reset connection %s = %v, want %q", path, node, want)
		}
	}
	for _, path := range []string{"old_driver", "sslmode", "tls.old_ca_file", "pool.old_max_connections", "cache.username", "cache.tls.old_cert_file"} {
		if node := configPathValue(public, path); node != nil {
			t.Errorf("reset connection retained unknown key %s = %q", path, node.Value)
		}
	}
	if secret != nil {
		t.Errorf("reset connection unexpectedly retained secrets: %#v", secret.Content)
	}
}

func appResetSpecSection(spec string) string {
	lines := strings.Split(spec, "\n")
	var selected []string
	inside := false
	codeFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			codeFence = !codeFence
		}
		if !codeFence && strings.HasPrefix(trimmed, "## ") {
			if inside {
				break
			}
			inside = trimmed == "## App reset"
			continue
		}
		if inside && !codeFence {
			selected = append(selected, line)
		}
	}
	return strings.Join(selected, "\n")
}

func resetSpecValues(section, key string) []string {
	var values []string
	for _, line := range strings.Split(section, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		name, value, found := strings.Cut(trimmed, ":")
		if found && strings.TrimSpace(name) == key {
			values = append(values, strings.TrimSpace(value))
		}
	}
	return values
}

func TestResetStaleInstallationPreservesConnectionSettingsAndAssets(t *testing.T) {
	root := filepath.Join(t.TempDir(), InternalOrg, InternalName)
	useResetTestDirectories(t, root)
	configDir := filepath.Join(root, "config")
	configPath := filepath.Join(configDir, "server.yml")
	createStaleResetDatabase(t, root, "202612300001")
	writeResetFile(t, configPath, "server:\n  spec_version: '202612300001'\ndb:\n  driver: sqlite\n  host: '${DB_HOST}'\n  password: '${DB_PASSWORD}'\n  cache:\n    type: valkey\n    password: '${CACHE_PASSWORD}'\n")
	writeResetFile(t, filepath.Join(configDir, "server.d", "10-old.yml"), "branding:\n  title: Old\n")
	writeResetFile(t, filepath.Join(configDir, "ssl", "cert.pem"), "preserved")
	writeResetFile(t, filepath.Join(configDir, "tor", "state"), "preserved")
	writeResetFile(t, filepath.Join(configDir, "i2p", "state"), "preserved")
	writeResetFile(t, filepath.Join(root, "data", "tor", "state"), "preserved")
	writeResetFile(t, filepath.Join(root, "data", "i2p", "state"), "preserved")
	writeResetFile(t, filepath.Join(root, "logs", "audit.log"), "preserved")
	writeResetFile(t, filepath.Join(root, "logs", "audit.anchor"), "preserved")
	writeResetFile(t, filepath.Join(root, "logs", "audit", "chain"), "preserved")
	writeResetFile(t, filepath.Join(root, "logs", "server.log"), "deleted")
	writeResetFile(t, filepath.Join(root, "backups", "backup.tar"), "deleted")
	target := filepath.Join(root, "external-drop-in.yml")
	writeResetFile(t, target, "server:\n  spec_version: '202612310835'\n")
	symlink := filepath.Join(configDir, "server.d", "20-linked.yml")
	if err := os.Symlink(target, symlink); err != nil {
		t.Skipf("create drop-in symlink: %v", err)
	}
	cacheCleared := false
	reset, err := resetStaleInstallationWithCache(configPath, func(settings CacheConfig) error {
		cacheCleared = settings.Type == "valkey"
		return nil
	})
	if err != nil || !reset {
		t.Fatalf("resetStaleInstallationWithCache() = %t, %v; want reset", reset, err)
	}
	if !cacheCleared {
		t.Fatal("application cache reset was not called before the database reset")
	}
	for _, path := range []string{
		filepath.Join(configDir, "server.d"), filepath.Join(root, "db", "server.db"),
		filepath.Join(root, "logs", "server.log"), filepath.Join(root, "backups", "backup.tar"),
	} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("reset path %s remains or could not be inspected: %v", path, err)
		}
	}
	for _, path := range []string{
		filepath.Join(configDir, "ssl", "cert.pem"), filepath.Join(configDir, "tor", "state"),
		filepath.Join(configDir, "i2p", "state"), filepath.Join(root, "data", "tor", "state"),
		filepath.Join(root, "data", "i2p", "state"), filepath.Join(root, "logs", "audit.log"),
		filepath.Join(root, "logs", "audit.anchor"), filepath.Join(root, "logs", "audit", "chain"),
	} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "preserved" {
			t.Errorf("preserved path %s = %q, %v", path, data, err)
		}
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "server:\n  spec_version: '202612310835'\n" {
		t.Fatalf("symlink target after reset = %q, %v", data, err)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read reset server configuration: %v", err)
	}
	if !strings.Contains(string(serverData), "driver: sqlite") || !strings.Contains(string(serverData), "${DB_HOST}") || strings.Contains(string(serverData), "DB_PASSWORD") || strings.Contains(string(serverData), "CACHE_PASSWORD") {
		t.Errorf("server.yml lost public connection values or exposed a secret: %s", serverData)
	}
	secretPath := filepath.Join(configDir, "secrets.yml")
	secretData, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatalf("read reset secrets: %v", err)
	}
	if strings.Contains(string(secretData), "driver: sqlite") || strings.Contains(string(secretData), "DB_HOST") || !strings.Contains(string(secretData), "${DB_PASSWORD}") || !strings.Contains(string(secretData), "${CACHE_PASSWORD}") {
		t.Errorf("secrets.yml did not retain only the secret connection value: %s", secretData)
	}
	var serverFile map[string]any
	if err := yaml.Unmarshal(serverData, &serverFile); err != nil {
		t.Fatal(err)
	}
	if _, exists := serverFile["server"]; exists {
		t.Errorf("server.yml retained reset marker: %s", serverData)
	}
}

func TestRewriteResetConfigurationPreservesSymlinkedPaths(t *testing.T) {
	base := t.TempDir()
	configTarget := filepath.Join(base, "operator-config")
	if err := os.MkdirAll(configTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	configLink := filepath.Join(base, "config")
	if err := os.Symlink(configTarget, configLink); err != nil {
		t.Skipf("create config directory symlink: %v", err)
	}
	serverTarget := filepath.Join(base, "server-target.yml")
	secretTarget := filepath.Join(base, "secrets-target.yml")
	writeResetFile(t, serverTarget, "server:\n  spec_version: '202612300001'\n")
	writeResetFile(t, secretTarget, "db:\n  password: old\n")
	if err := os.Symlink(serverTarget, filepath.Join(configTarget, "server.yml")); err != nil {
		t.Skipf("create server configuration symlink: %v", err)
	}
	if err := os.Symlink(secretTarget, filepath.Join(configTarget, "secrets.yml")); err != nil {
		t.Skipf("create secrets configuration symlink: %v", err)
	}
	connection := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMappingValue(connection, "driver", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "sqlite"})
	setMappingValue(connection, "password", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "new-secret"})
	if err := rewriteResetConfiguration(configLink, connection); err != nil {
		t.Fatalf("rewrite reset configuration: %v", err)
	}
	for _, linkPath := range []string{configLink, filepath.Join(configTarget, "server.yml"), filepath.Join(configTarget, "secrets.yml")} {
		info, err := os.Lstat(linkPath)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("reset replaced symlink %s: info=%v err=%v", linkPath, info, err)
		}
	}
	serverData, err := os.ReadFile(serverTarget)
	if err != nil || !strings.Contains(string(serverData), "spec_version: 0") {
		t.Errorf("server reset target = %q, %v; want new specification version", serverData, err)
	}
	secretData, err := os.ReadFile(secretTarget)
	if err != nil || !strings.Contains(string(secretData), "new-secret") {
		t.Errorf("secret reset target = %q, %v; want preserved connection secret", secretData, err)
	}
}

func TestClearResetDirectoryKeepsSymlinkedDropInDirectory(t *testing.T) {
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	dropInTarget := filepath.Join(base, "operator-drop-ins")
	writeResetFile(t, filepath.Join(dropInTarget, "10-settings.yml"), "server:\n  port: 8080\n")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(configDir, "server.d")
	if err := os.Symlink(dropInTarget, linkPath); err != nil {
		t.Skipf("create drop-in directory symlink: %v", err)
	}
	if err := clearResetDirectory(configDir, nil); err != nil {
		t.Fatalf("clear reset directory: %v", err)
	}
	info, err := os.Lstat(linkPath)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("reset replaced drop-in directory symlink: info=%v err=%v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dropInTarget, "10-settings.yml")); !os.IsNotExist(err) {
		t.Errorf("linked drop-in was not removed from target: %v", err)
	}
}

func TestClearResetDatabaseFileKeepsLinkAndRemovesTargetJournals(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "server.db")
	link := filepath.Join(base, "linked-server.db")
	for _, path := range []string{target, target + "-wal", target + "-shm", target + "-journal"} {
		writeResetFile(t, path, "database data")
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("create database symlink: %v", err)
	}
	if err := clearResetDatabaseFile(link); err != nil {
		t.Fatalf("clear reset database file: %v", err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("reset replaced database symlink: info=%v err=%v", info, err)
	}
	for _, path := range []string{target, target + "-wal", target + "-shm", target + "-journal"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("reset database target %s remains: %v", path, err)
		}
	}
}

func TestResetDoesNotWipeHandWrittenFirstRunConfiguration(t *testing.T) {
	root := filepath.Join(t.TempDir(), InternalOrg, InternalName)
	useResetTestDirectories(t, root)
	configDir := filepath.Join(root, "config")
	configPath := filepath.Join(configDir, "server.yml")
	content := "db:\n  driver: sqlite\nserver:\n  title: Hand written\n"
	writeResetFile(t, configPath, content)
	reset, err := resetStaleInstallation(configPath)
	if err != nil || reset {
		t.Fatalf("resetStaleInstallation() = %t, %v; want first-run preservation", reset, err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil || string(data) != content {
		t.Fatalf("first-run config = %q, %v; want unchanged", data, err)
	}
}

func TestResetDatabaseWhenOnlyDatabaseRecordIsStale(t *testing.T) {
	root := filepath.Join(t.TempDir(), InternalOrg, InternalName)
	useResetTestDirectories(t, root)
	configDir := filepath.Join(root, "config")
	configPath := filepath.Join(configDir, "server.yml")
	writeResetFile(t, configPath, "server:\n  spec_version: '202612311937'\ndb:\n  driver: sqlite\n")
	createStaleResetDatabase(t, root, "202612300001")
	reset, err := resetStaleInstallation(configPath)
	if err != nil || !reset {
		t.Fatalf("resetStaleInstallation() = %t, %v; want database reset", reset, err)
	}
	if data, err := os.ReadFile(configPath); err != nil || !strings.Contains(string(data), "202612311937") {
		t.Fatalf("current node config after database reset = %q, %v", data, err)
	}
	manager, err := database.NewRecoverableDatabaseManager(&database.DatabaseConfig{
		Driver: "sqlite", DataDir: filepath.Join(root, "db"), MaxOpen: 2, MaxIdle: 1,
	})
	if err != nil {
		t.Fatalf("reopen reset database: %v", err)
	}
	defer manager.Close()
	_, existing, err := database.SpecVersionState(context.Background(), manager)
	if err != nil || existing {
		t.Fatalf("database specification state = existing:%t, err:%v; want no application tables", existing, err)
	}
}

func TestResetDoesNotRepeatWhenNodeVersionIsMissingButDatabaseIsCurrent(t *testing.T) {
	root := filepath.Join(t.TempDir(), InternalOrg, InternalName)
	useResetTestDirectories(t, root)
	configPath := filepath.Join(root, "config", "server.yml")
	writeResetFile(t, configPath, "server:\n  title: Reconfigured\ndb:\n  driver: sqlite\n")
	createStaleResetDatabase(t, root, database.SpecVersion)

	reset, err := resetStaleInstallation(configPath)
	if err != nil || reset {
		t.Fatalf("resetStaleInstallation() = %t, %v; want current database preserved", reset, err)
	}
	manager, err := database.NewRecoverableDatabaseManager(&database.DatabaseConfig{
		Driver: "sqlite", DataDir: filepath.Join(root, "db"), MaxOpen: 2, MaxIdle: 1,
	})
	if err != nil {
		t.Fatalf("reopen current database: %v", err)
	}
	defer manager.Close()
	if version, exists, err := database.SpecVersionState(context.Background(), manager); err != nil || !exists || version != database.SpecVersion {
		t.Fatalf("database specification state = %q, existing:%t, err:%v; want current version %s", version, exists, err, database.SpecVersion)
	}
}
