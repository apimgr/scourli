package config

import (
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/database"
)

// DatabaseRuntimeConfig converts the configured database settings into the
// connection settings used by the server and maintenance commands.
func DatabaseRuntimeConfig(settings DatabaseDriverConfig, defaultDir string) *database.DatabaseConfig {
	driver := strings.TrimSpace(settings.Driver)
	urlValue := strings.TrimSpace(settings.URL)
	if urlValue != "" {
		if schemeDriver := databaseURLDriver(urlValue); schemeDriver != "" {
			driver = schemeDriver
		}
	}
	if driver == "" {
		driver = "sqlite"
	}
	dataDir := defaultDir
	pool := settings.Pool
	if pool.MaxOpen == 0 {
		pool.MaxOpen = 25
	}
	if pool.MaxIdle == 0 {
		pool.MaxIdle = 5
	}
	mirrorPath := strings.TrimSpace(settings.Cache.Path)
	if mirrorPath == "" {
		mirrorPath = filepath.Join(defaultDir, "cache.db")
	} else if !filepath.IsAbs(mirrorPath) {
		mirrorPath = filepath.Join(defaultDir, mirrorPath)
	}
	dbConfig := &database.DatabaseConfig{
		Driver:             driver,
		DSN:                urlValue,
		Host:               strings.TrimSpace(settings.Host),
		Port:               strings.TrimSpace(settings.Port),
		Name:               strings.TrimSpace(settings.Name),
		Username:           settings.Username,
		Password:           settings.Password,
		Token:              settings.Token,
		SSLMode:            strings.TrimSpace(settings.SSLMode),
		SSLCA:              strings.TrimSpace(settings.SSLCA),
		SSLCert:            strings.TrimSpace(settings.SSLCert),
		SSLKey:             strings.TrimSpace(settings.SSLKey),
		DataDir:            dataDir,
		MaxOpen:            pool.MaxOpen,
		MaxIdle:            pool.MaxIdle,
		Lifetime:           int(parseDatabasePoolDuration(pool.MaxLifetime, 5*time.Minute) / time.Second),
		IdleTime:           int(parseDatabasePoolDuration(pool.MaxIdleTime, time.Minute) / time.Second),
		MirrorPath:         mirrorPath,
		MirrorSyncInterval: parseDatabasePoolDuration(settings.Cache.SyncInterval, 30*time.Second),
		MirrorMaxAge:       parseDatabasePoolDuration(settings.Cache.MaxAge, time.Hour),
	}
	if urlValue == "" && driver == "sqlite" {
		dbConfig.Host = filepath.Join(defaultDir, "server.db")
	}
	dsn, err := database.BuildDatabaseDSN(dbConfig)
	if err != nil {
		// The specification treats rejected connection settings as a recoverable
		// database connection failure; do not turn them into a startup-fatal error.
		// Do not disclose credentials from a URL, native string, or password field.
		dbConfig.ConnectionError = "invalid db.url or separate db.* connection settings; use the URL form or the driver's native form"
		return dbConfig
	}
	dbConfig.DSN = dsn
	if driver == "libsql" && strings.TrimSpace(settings.Token) != "" {
		dbConfig.DSN = addLibSQLToken(dbConfig.DSN, strings.TrimSpace(settings.Token))
	}
	if driver == "sqlite" && dsn != "" {
		if !filepath.IsAbs(dsn) {
			dsn = filepath.Join(defaultDir, dsn)
			dbConfig.DSN = dsn
		}
		dbConfig.DataDir = filepath.Dir(dsn)
	}
	return dbConfig
}

func addLibSQLToken(dsn, token string) string {
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme == "" {
		return dsn
	}
	query := parsed.Query()
	for _, key := range []string{"authToken", "auth_token", "jwt"} {
		if _, exists := query[key]; exists {
			return dsn
		}
	}
	query.Set("authToken", token)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func databaseURLDriver(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "invalid-url"
	}
	switch strings.ToLower(parsed.Scheme) {
	case "libsql", "https":
		return "libsql"
	case "http":
		return "libsql"
	case "postgres", "postgresql":
		return "postgres"
	case "mysql", "mariadb":
		return "mysql"
	case "sqlserver", "mssql":
		return "mssql"
	case "file":
		return "sqlite"
	default:
		if parsed.Scheme == "" {
			lower := strings.ToLower(strings.TrimSpace(raw))
			if strings.Contains(lower, "server=") && strings.Contains(lower, ";") {
				return "mssql"
			}
			if strings.Contains(lower, "host=") || strings.Contains(lower, "dbname=") {
				return "postgres"
			}
			if strings.Contains(raw, ";") || strings.Contains(raw, "=") {
				return "invalid-url"
			}
			return "sqlite"
		}
		return "invalid-url"
	}
}

func parseDatabasePoolDuration(raw string, fallback time.Duration) time.Duration {
	duration, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || duration <= 0 {
		return fallback
	}
	return duration
}
