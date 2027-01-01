package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/database"
	"gopkg.in/yaml.v3"
)

const (
	AppReset       = true
	AppResetCutoff = "202612311937"
	specVersion    = "202701010041"
	resetCutoff    = AppResetCutoff
)

type installVersionFile struct {
	Server struct {
		SpecVersion string `yaml:"spec_version"`
	} `yaml:"server"`
	Database   DatabaseDriverConfig `yaml:"db"`
	DBCache    CacheConfig          `yaml:"-"`
	Connection *yaml.Node           `yaml:"-"`
	Saved      bool                 `yaml:"-"`
	Data       struct {
		Dir string `yaml:"dir"`
	} `yaml:"data"`
	Cache   CacheConfig `yaml:"cache"`
	Logging struct {
		Dir      string `yaml:"dir"`
		AuditLog struct {
			File string `yaml:"file"`
		} `yaml:"audit_log"`
	} `yaml:"logging"`
	Backup struct {
		Dir string `yaml:"dir"`
	} `yaml:"backup"`
}

func resetStaleInstallation(path string) (bool, error) {
	return resetStaleInstallationWithCache(path, nil)
}

func ResetInstallationForStartup(clearCache func(CacheConfig) error) error {
	_, err := resetStaleInstallationWithCache(GetConfigPath(), clearCache)
	return err
}

func resetStaleInstallationWithCache(path string, clearCache func(CacheConfig) error) (bool, error) {
	configDir := filepath.Dir(path)
	settings, err := readInstallConfiguration(path)
	if err != nil {
		return false, err
	}
	dbConfig := DatabaseRuntimeConfig(settings.Database, GetDatabaseDir())
	databasePaths := staleSQLiteDatabasePaths(settings.Database)
	databaseManager, databaseExists, databaseVersion, reachable := inspectInstallationDatabase(dbConfig, databasePaths)
	if !reachable {
		return false, nil
	}
	nodeVersion := settings.Server.SpecVersion
	nodeHasRecord := nodeVersion != ""
	databaseStale := databaseExists && templateRecordStale(databaseVersion)
	comparisonNodeVersion := nodeVersion
	if !nodeHasRecord && databaseExists {
		comparisonNodeVersion = databaseVersion
	}
	nodeStale := (nodeHasRecord || databaseExists) && templateRecordStale(comparisonNodeVersion)
	if !AppReset {
		if databaseManager != nil {
			_ = databaseManager.Close()
		}
		if databaseStale || nodeStale {
			slog.Warn("installation is older than the reset cutoff; app_reset is not set", "database_recorded_version", recordedVersionValue(databaseVersion), "node_recorded_version", recordedVersionValue(nodeVersion), "required_version", resetCutoff)
		}
		return false, nil
	}
	if !databaseStale && !nodeStale {
		if databaseManager != nil {
			_ = databaseManager.Close()
		}
		return false, nil
	}
	dataDir := resolvedResetDirectory(settings.Data.Dir, GetDataDir())
	cacheDir := resolvedResetDirectory(settings.Cache.Dir, GetCacheDir())
	logDir := resolvedResetDirectory(settings.Logging.Dir, GetLogDir())
	backupDir := resolvedResetDirectory(settings.Backup.Dir, GetBackupDir())
	auditFile := strings.TrimSpace(settings.Logging.AuditLog.File)
	if auditFile == "" {
		auditFile = "audit.log"
	}
	if !filepath.IsAbs(auditFile) {
		auditFile = filepath.Join(logDir, auditFile)
	}
	preserve := []string{
		filepath.Join(configDir, "ssl"),
		filepath.Join(configDir, "tor"),
		filepath.Join(configDir, "i2p"),
		filepath.Join(dataDir, "tor"),
		filepath.Join(dataDir, "i2p"),
		filepath.Join(logDir, "audit"),
		auditFile,
	}
	hasConfig := resetDirectoryHasFiles(configDir, nil)
	if !hasConfig && !databaseExists && !nodeHasRecord {
		if databaseManager != nil {
			_ = databaseManager.Close()
		}
		return false, nil
	}
	if databaseStale {
		if databaseManager == nil {
			var err error
			databaseManager, err = database.NewRecoverableDatabaseManager(dbConfig)
			if err != nil {
				if databaseManager != nil {
					_ = databaseManager.Close()
				}
				return false, fmt.Errorf("open stale application database for reset: %w", err)
			}
		}
		if clearCache != nil {
			if cacheErr := clearCache(settings.DBCache); cacheErr != nil {
				slog.Warn("application cache keys could not be removed during reset", "error", cacheErr)
			}
		}
		if resetErr := database.ResetApplicationData(context.Background(), databaseManager); resetErr != nil {
			_ = databaseManager.Close()
			return false, fmt.Errorf("reset configured database: %w", resetErr)
		}
	}
	if databaseManager != nil {
		if err := databaseManager.Close(); err != nil {
			return false, fmt.Errorf("close configured database after reset inspection: %w", err)
		}
	}
	if !nodeStale {
		slog.Warn("database reset for the current template", "recorded_version", recordedVersionValue(databaseVersion), "required_version", resetCutoff)
		return true, nil
	}
	databaseDir := dbConfig.DataDir
	if databaseDir == "" {
		databaseDir = GetDatabaseDir()
	}
	if err := rewriteResetConfiguration(configDir, settings.Connection); err != nil {
		return false, err
	}
	anchor := strings.TrimSuffix(auditFile, filepath.Ext(auditFile)) + ".anchor"
	resetDirectories, untouchedDirectories := appOwnedResetPaths(configDir, append([]string{configDir, dataDir, databaseDir, cacheDir, logDir, backupDir}, databasePaths...)...)
	if len(untouchedDirectories) > 0 {
		slog.Warn("configured reset directories outside app-owned paths were left untouched", "paths", untouchedDirectories)
	}
	preserve = append(preserve, filepath.Join(configDir, "server.yml"), filepath.Join(configDir, "secrets.yml"), anchor)
	preserve = append(preserve, databasePaths...)
	for _, dirPath := range resetDirectories {
		if err := clearResetDirectory(dirPath, preserve); err != nil {
			return false, err
		}
	}
	for _, databasePath := range databasePaths {
		if !isAppOwnedResetPath(databasePath) {
			continue
		}
		if err := clearResetDatabaseFile(databasePath); err != nil {
			return false, err
		}
	}
	if err := removeResetSpecVersion(filepath.Join(configDir, "server.yml")); err != nil {
		return false, err
	}
	slog.Warn("installation reset; configuration and database must be set up again", "database_recorded_version", recordedVersionValue(databaseVersion), "node_recorded_version", recordedVersionValue(nodeVersion), "required_version", resetCutoff)
	return true, nil
}

func clearResetDatabaseFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect reset database file %s: %w", path, err)
	}
	targetPath := path
	if info.Mode()&os.ModeSymlink != 0 {
		targetPath, err = resolveResetWritePath(path)
		if err != nil {
			return err
		}
	}
	for _, candidate := range []string{targetPath, targetPath + "-wal", targetPath + "-shm", targetPath + "-journal"} {
		if err := os.Remove(candidate); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove reset database file %s: %w", candidate, err)
		}
	}
	return nil
}

func readInstallConfiguration(path string) (installVersionFile, error) {
	var settings installVersionFile
	configDir := filepath.Dir(path)
	configInfo, configErr := os.Stat(configDir)
	if configErr == nil && !configInfo.IsDir() {
		applyResetEnvironmentDefaults(&settings)
		return settings, nil
	}
	if configErr != nil && !errors.Is(configErr, os.ErrNotExist) {
		return settings, fmt.Errorf("inspect config directory for reset: %w", configErr)
	}
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	mainRoot, mainErr := readResetConfigNode(path)
	if mainErr != nil && !errors.Is(mainErr, os.ErrNotExist) {
		return settings, fmt.Errorf("inspect configuration for reset: %w", mainErr)
	}
	settings.Saved = mainRoot != nil
	mainVersion := configPathValue(mainRoot, "server.spec_version")
	if mainRoot != nil {
		mergeMapping(root, mainRoot)
	}
	dropInDir := filepath.Join(configDir, "server.d")
	dropInInfo, dropInErr := os.Stat(dropInDir)
	var entries []os.DirEntry
	var err error
	if dropInErr == nil && dropInInfo.IsDir() {
		entries, err = os.ReadDir(dropInDir)
	} else if dropInErr != nil && !errors.Is(dropInErr, os.ErrNotExist) {
		err = dropInErr
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return settings, fmt.Errorf("read config directory for reset: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !(strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")) {
			continue
		}
		dropInRoot, err := readResetConfigNode(filepath.Join(dropInDir, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return settings, fmt.Errorf("inspect config drop-in for reset: %w", err)
		}
		if dropInRoot != nil {
			settings.Saved = true
			mergeMapping(root, dropInRoot)
		}
	}
	secretRoot, err := readResetConfigNode(filepath.Join(configDir, "secrets.yml"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return settings, fmt.Errorf("inspect secrets file for reset: %w", err)
	}
	if secretRoot != nil {
		settings.Saved = true
		mergeMapping(root, secretRoot)
	}
	connectionNode := mappingValue(root, "db")
	settings.Connection = cloneYAMLNode(connectionNode)
	decodeNode := cloneYAMLNode(root)
	expandResetReferences(decodeNode)
	if err := yaml.Unmarshal(encodeResetConfigNode(decodeNode), &settings); err != nil {
		return settings, fmt.Errorf("decode configuration for reset: %w", err)
	}
	if dbNode := mappingValue(decodeNode, "db"); dbNode != nil {
		if cacheNode := mappingValue(dbNode, "cache"); cacheNode != nil {
			if err := yaml.Unmarshal(encodeResetConfigNode(cacheNode), &settings.DBCache); err != nil {
				return settings, fmt.Errorf("decode cache configuration for reset: %w", err)
			}
		}
	}
	if mainVersion != nil && mainVersion.Kind == yaml.ScalarNode {
		settings.Server.SpecVersion = mainVersion.Value
	} else {
		settings.Server.SpecVersion = ""
	}
	if !settings.Saved {
		applyResetEnvironmentDefaults(&settings)
	}
	return settings, nil
}

func applyResetEnvironmentDefaults(settings *installVersionFile) {
	defaults := DefaultServerConfig()
	env := LoadInitFromEnv()
	defaults.ApplyEnv(env)
	settings.Database = defaults.Database
	settings.DBCache = defaults.Server.Cache
	connection := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	databaseNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if env.DatabaseURL != "" {
		setMappingValue(databaseNode, "url", scalarKey(env.DatabaseURL))
	} else {
		for _, pair := range []struct{ key, value string }{
			{"driver", env.DatabaseType}, {"host", env.DatabaseHost}, {"port", env.DatabasePort},
			{"name", env.DatabaseName}, {"user", env.DatabaseUser}, {"password", env.DatabasePassword},
		} {
			if pair.value != "" {
				setMappingValue(databaseNode, pair.key, scalarKey(pair.value))
			}
		}
	}
	if env.DatabaseToken != "" && normalizeDatabaseDriver(settings.Database.Driver) == "libsql" {
		setMappingValue(databaseNode, "token", scalarKey(env.DatabaseToken))
	}
	cacheNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if env.CacheURL != "" {
		setMappingValue(cacheNode, "url", scalarKey(env.CacheURL))
	} else {
		for _, pair := range []struct{ key, value string }{
			{"type", env.CacheType}, {"host", env.CacheHost}, {"user", env.CacheUser}, {"password", env.CachePassword},
		} {
			if pair.value != "" {
				setMappingValue(cacheNode, pair.key, scalarKey(pair.value))
			}
		}
		if env.CachePortSet {
			setMappingValue(cacheNode, "port", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(env.CachePort)})
		}
		if env.CacheDBSet {
			setMappingValue(cacheNode, "db", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(env.CacheDB)})
		}
	}
	if len(cacheNode.Content) > 0 {
		setMappingValue(databaseNode, "cache", cacheNode)
	}
	if len(databaseNode.Content) > 0 {
		setMappingValue(connection, "db", databaseNode)
		settings.Connection = connection.Content[1]
	}
}

var resetEnvironmentReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func expandResetReferences(node *yaml.Node) {
	if node == nil {
		return
	}
	if node.Kind == yaml.ScalarNode {
		node.Value = resetEnvironmentReference.ReplaceAllStringFunc(node.Value, func(reference string) string {
			name := strings.TrimSuffix(strings.TrimPrefix(reference, "${"), "}")
			return os.Getenv(name)
		})
	}
	for _, child := range node.Content {
		expandResetReferences(child)
	}
}

func readResetConfigNode(path string) (*yaml.Node, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return configYAMLRoot(&document), nil
}

func encodeResetConfigNode(root *yaml.Node) []byte {
	data, _ := yaml.Marshal(root)
	return data
}

func inspectInstallationDatabase(dbConfig *database.DatabaseConfig, databasePaths []string) (*database.DatabaseManager, bool, string, bool) {
	if dbConfig.Driver != "sqlite" {
		manager, err := database.NewRecoverableDatabaseManager(dbConfig)
		if err != nil {
			return nil, false, "", false
		}
		var reachable int
		if err := manager.ServerDB().QueryRowWithTimeout(context.Background(), database.TimeoutSimpleQuery, "SELECT 1").Scan(&reachable); err != nil {
			_ = manager.Close()
			return nil, false, "", false
		}
		version, existing, err := database.SpecVersionState(context.Background(), manager)
		if err != nil {
			_ = manager.Close()
			return nil, false, "", false
		}
		return manager, existing, version, true
	}
	primaryPath := sqlitePrimaryDatabasePath(dbConfig.DSN)
	if primaryPath == "" && len(databasePaths) > 0 {
		primaryPath = databasePaths[0]
	}
	info, err := os.Lstat(primaryPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, "", true
	}
	if err != nil {
		return nil, false, "", true
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, true, "", true
	}
	version, _, stateErr := database.ReadSQLiteSpecVersion(context.Background(), primaryPath)
	if stateErr != nil {
		return nil, true, "", true
	}
	return nil, true, version, true
}

func sqlitePrimaryDatabasePath(dsn string) string {
	value := strings.TrimSpace(dsn)
	if value == "" {
		return ""
	}
	parsed, err := url.Parse(value)
	if err == nil && strings.EqualFold(parsed.Scheme, "file") {
		if parsed.Path != "" {
			return filepath.Clean(parsed.Path)
		}
		return filepath.Clean(parsed.Opaque)
	}
	return filepath.Clean(strings.SplitN(value, "?", 2)[0])
}

func templateRecordStale(version string) bool {
	return !validSpecVersion(version) || version < resetCutoff
}

func recordedVersionValue(version string) string {
	if strings.TrimSpace(version) == "" {
		return "missing"
	}
	return version
}

func rewriteResetConfiguration(configDir string, connection *yaml.Node) error {
	resolvedConfigDir, err := filepath.EvalSymlinks(configDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect reset config directory: %w", err)
	}
	if err == nil {
		configDir = resolvedConfigDir
	}
	publicConnection, secretConnection := splitResetConnection(connection)
	secretRoot := resetConnectionRoot(secretConnection)
	secretPath := filepath.Join(configDir, "secrets.yml")
	secretPath, err = resolveResetWritePath(secretPath)
	if err != nil {
		return err
	}
	if err := writeYAMLAtomic(secretPath, secretRoot, ".secrets-reset-*.yml"); err != nil {
		return fmt.Errorf("rewrite reset secrets: %w", err)
	}

	serverRoot := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setResetConnectionRoot(serverRoot, publicConnection)
	server := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMappingValue(server, "spec_version", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "0"})
	setMappingValue(serverRoot, "server", server)
	serverPath := filepath.Join(configDir, "server.yml")
	serverPath, err = resolveResetWritePath(serverPath)
	if err != nil {
		return err
	}
	if err := writeYAMLAtomic(serverPath, serverRoot, ".server-reset-*.yml"); err != nil {
		return fmt.Errorf("rewrite reset server configuration: %w", err)
	}
	return nil
}

func resolveResetWritePath(path string) (string, error) {
	seen := make(map[string]struct{})
	for {
		cleanPath := filepath.Clean(path)
		if _, exists := seen[cleanPath]; exists {
			return "", fmt.Errorf("resolve reset configuration symlink loop: %s", path)
		}
		seen[cleanPath] = struct{}{}
		info, err := os.Lstat(cleanPath)
		if errors.Is(err, os.ErrNotExist) {
			parent, parentErr := filepath.EvalSymlinks(filepath.Dir(cleanPath))
			if parentErr == nil {
				return filepath.Join(parent, filepath.Base(cleanPath)), nil
			}
			return cleanPath, nil
		}
		if err != nil {
			return "", fmt.Errorf("inspect reset configuration path %s: %w", cleanPath, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return cleanPath, nil
		}
		target, err := os.Readlink(cleanPath)
		if err != nil {
			return "", fmt.Errorf("read reset configuration symlink %s: %w", cleanPath, err)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(cleanPath), target)
		}
		path = target
	}
}

func resetConnectionRoot(connection *yaml.Node) *yaml.Node {
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setResetConnectionRoot(root, connection)
	return root
}

func setResetConnectionRoot(root, connection *yaml.Node) {
	if connection != nil && connection.Kind == yaml.MappingNode && len(connection.Content) > 0 {
		setMappingValue(root, "db", cloneYAMLNode(connection))
	}
}

func splitResetConnection(connection *yaml.Node) (*yaml.Node, *yaml.Node) {
	public := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	secret := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if connection == nil || connection.Kind != yaml.MappingNode {
		return nil, nil
	}
	publicFields := map[string]bool{"driver": true, "host": true, "port": true, "name": true, "user": true}
	for index := 0; index+1 < len(connection.Content); index += 2 {
		key, value := connection.Content[index], connection.Content[index+1]
		switch key.Value {
		case "password", "token":
			setMappingValue(secret, key.Value, cloneYAMLNode(value))
		case "url":
			target := public
			if resetURLContainsSecret(value) {
				target = secret
			}
			setMappingValue(target, key.Value, cloneYAMLNode(value))
		case "cache":
			publicCache, secretCache := splitResetCacheConnection(value)
			if publicCache != nil && len(publicCache.Content) > 0 {
				setMappingValue(public, key.Value, publicCache)
			}
			if secretCache != nil && len(secretCache.Content) > 0 {
				setMappingValue(secret, key.Value, secretCache)
			}
		case "tls":
			if tls := resetAllowedMapping(value, map[string]bool{"mode": true, "ca": true, "cert": true, "key": true}); tls != nil {
				setMappingValue(public, key.Value, tls)
			}
		case "pool":
			if pool := resetAllowedMapping(value, map[string]bool{"max_open": true, "max_idle": true, "max_lifetime": true, "max_idle_time": true}); pool != nil {
				setMappingValue(public, key.Value, pool)
			}
		default:
			if publicFields[key.Value] {
				setMappingValue(public, key.Value, cloneYAMLNode(value))
			}
		}
	}
	if len(public.Content) == 0 {
		public = nil
	}
	if len(secret.Content) == 0 {
		secret = nil
	}
	return public, secret
}

func splitResetCacheConnection(connection *yaml.Node) (*yaml.Node, *yaml.Node) {
	public := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	secret := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if connection == nil || connection.Kind != yaml.MappingNode {
		return nil, nil
	}
	for index := 0; index+1 < len(connection.Content); index += 2 {
		key, value := connection.Content[index], connection.Content[index+1]
		switch key.Value {
		case "password":
			setMappingValue(secret, key.Value, cloneYAMLNode(value))
		case "url":
			target := public
			if resetURLContainsSecret(value) {
				target = secret
			}
			setMappingValue(target, key.Value, cloneYAMLNode(value))
		case "type", "host", "port", "user", "db", "pool_size", "timeout", "key_prefix":
			setMappingValue(public, key.Value, cloneYAMLNode(value))
		case "tls":
			if tls := resetAllowedMapping(value, map[string]bool{"mode": true, "ca": true, "cert": true, "key": true}); tls != nil {
				setMappingValue(public, key.Value, tls)
			}
		}
	}
	if len(public.Content) == 0 {
		public = nil
	}
	if len(secret.Content) == 0 {
		secret = nil
	}
	return public, secret
}

func resetAllowedMapping(source *yaml.Node, allowed map[string]bool) *yaml.Node {
	if source == nil || source.Kind != yaml.MappingNode {
		return nil
	}
	filtered := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for index := 0; index+1 < len(source.Content); index += 2 {
		key, value := source.Content[index], source.Content[index+1]
		if allowed[key.Value] {
			filtered.Content = append(filtered.Content, cloneYAMLNode(key), cloneYAMLNode(value))
		}
	}
	if len(filtered.Content) == 0 {
		return nil
	}
	return filtered
}

func resetURLContainsSecret(value *yaml.Node) bool {
	if value == nil || value.Kind != yaml.ScalarNode {
		return false
	}
	raw := strings.TrimSpace(value.Value)
	lower := strings.ToLower(raw)
	for _, marker := range []string{"password=", "token=", "authtoken=", "auth_token=", "jwt="} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	parsed, err := url.Parse(raw)
	return err == nil && parsed.User != nil
}

func removeResetSpecVersion(path string) error {
	root, err := readResetConfigNode(path)
	if err != nil {
		return fmt.Errorf("read reset server configuration: %w", err)
	}
	if root == nil || !removeConfigPath(root, "server.spec_version") {
		return errors.New("reset server configuration lost its specification version marker")
	}
	resolvedPath, err := resolveResetWritePath(path)
	if err != nil {
		return err
	}
	if err := writeYAMLAtomic(resolvedPath, root, ".server-reset-final-*.yml"); err != nil {
		return fmt.Errorf("remove reset specification version marker: %w", err)
	}
	return nil
}

func resolvedResetDirectory(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return filepath.Clean(fallback)
	}
	resolved, err := ResolveDirPath(value)
	if err != nil {
		return filepath.Clean(fallback)
	}
	return filepath.Clean(resolved)
}

func appOwnedResetPaths(configDir string, paths ...string) ([]string, []string) {
	owned := make([]string, 0, len(paths))
	untouched := make([]string, 0)
	seenOwned := make(map[string]struct{}, len(paths))
	seenUntouched := make(map[string]struct{})
	for _, path := range paths {
		path = filepath.Clean(path)
		if path == filepath.Clean(configDir) || isAppOwnedResetPath(path) {
			if _, exists := seenOwned[path]; !exists {
				seenOwned[path] = struct{}{}
				owned = append(owned, path)
			}
			continue
		}
		if _, exists := seenUntouched[path]; !exists {
			seenUntouched[path] = struct{}{}
			untouched = append(untouched, path)
		}
	}
	return owned, untouched
}

func isAppOwnedResetPath(path string) bool {
	clean := filepath.Clean(path)
	parts := strings.Split(clean, string(filepath.Separator))
	for index := 0; index+1 < len(parts); index++ {
		if !strings.EqualFold(parts[index], InternalOrg) || !strings.EqualFold(parts[index+1], InternalName) {
			continue
		}
		if index+2 == len(parts) {
			return true
		}
		switch strings.ToLower(parts[index+2]) {
		case "backup", "backups", "cache", "config", "data", "database", "db", "log", "logs":
			return true
		}
	}
	if IsRunningInContainer() {
		for _, root := range []string{
			filepath.Join(string(filepath.Separator), "config", ProjectName),
			filepath.Join(string(filepath.Separator), "data", ProjectName),
		} {
			relative, err := filepath.Rel(root, clean)
			if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}

func validSpecVersion(version string) bool {
	if len(version) != 12 {
		return false
	}
	for _, character := range version {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func removeResetPath(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect reset path %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove reset symlink %s: %w", path, err)
		}
		return nil
	}
	if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove reset directory %s: %w", path, err)
		}
		return nil
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove reset file %s: %w", path, err)
	}
	return nil
}

func clearResetDirectory(path string, preserve []string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect reset directory %s: %w", path, err)
	}
	if resetPathIsPreserved(path, preserve) {
		return nil
	}
	if !info.IsDir() {
		return removeResetPath(path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("read reset directory %s: %w", path, err)
	}
	for _, entry := range entries {
		childPath := filepath.Join(path, entry.Name())
		var childErr error
		if resetPathContainsPreservedDirectory(childPath, preserve) || isResetAppDirectoryLink(childPath) {
			childErr = clearResetDirectory(childPath, preserve)
		} else {
			childErr = removeResetPath(childPath)
		}
		if childErr != nil {
			return childErr
		}
	}
	return nil
}

func isResetAppDirectoryLink(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return false
	}
	switch filepath.Base(path) {
	case "server.d", "assets", "ssl", "tor", "i2p":
		return true
	default:
		return false
	}
}

func resetDirectoryHasFiles(path string, preserve []string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return true
	}
	if resetPathIsPreserved(path, preserve) {
		return false
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return true
	}
	for _, entry := range entries {
		childPath := filepath.Join(path, entry.Name())
		if resetDirectoryHasFiles(childPath, preserve) {
			return true
		}
	}
	return false
}

func resetPathIsPreserved(path string, preserve []string) bool {
	for _, protected := range preserve {
		if filepath.Clean(path) == filepath.Clean(protected) {
			return true
		}
	}
	return false
}

func resetPathContainsPreservedDirectory(path string, preserve []string) bool {
	for _, protected := range preserve {
		relative, err := filepath.Rel(filepath.Clean(path), filepath.Clean(protected))
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func staleSQLiteDatabasePaths(settings DatabaseDriverConfig) []string {
	databaseConfig := DatabaseRuntimeConfig(settings, GetDatabaseDir())
	if databaseConfig.Driver != "sqlite" {
		return nil
	}
	paths := []string{filepath.Join(databaseConfig.DataDir, "server.db"), filepath.Join(databaseConfig.DataDir, "user.db")}
	dsn := strings.TrimSpace(databaseConfig.DSN)
	if dsn != "" && dsn != ":memory:" {
		if strings.HasPrefix(strings.ToLower(dsn), "file:") {
			parsed, err := url.Parse(dsn)
			if err == nil {
				filePath := parsed.Path
				if filePath == "" {
					filePath = parsed.Opaque
				}
				if parsed.Host != "" {
					filePath = string(filepath.Separator) + parsed.Host + filePath
				}
				if filePath != "" {
					paths = append(paths, filepath.Clean(filePath))
				}
			}
		} else {
			filePath := strings.SplitN(dsn, "?", 2)[0]
			if filePath != "" {
				paths = append(paths, filepath.Clean(filePath))
			}
		}
	}
	unique := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, filePath := range paths {
		if filePath == "." || filePath == "" {
			continue
		}
		if _, exists := seen[filePath]; exists {
			continue
		}
		seen[filePath] = struct{}{}
		unique = append(unique, filePath)
	}
	return unique
}
