package config

import (
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
)

var normalizedDomainMu sync.Mutex
var normalizedDomainEntries = make(map[string]struct{})
var invalidDomainEntries sync.Map

// EnvConfig holds environment variable values per AI.md PART 5, grouped by
// runtime, directory, and first-run initialization scope.
type EnvConfig struct {
	// Runtime Variables (Always Checked) - per AI.md PART 5
	// NO_COLOR and TERM are checked directly where needed (not stored here)
	// Domain is the FQDN override (highest priority for hostname resolution).
	Domain string
	// Mode is production (default), development, or debug.
	Mode string
	// Port is the server port.
	Port string
	// Listen is the server listen address.
	Listen string

	// Init-only variables seed configuration on first run.
	// SMTPHost is the SMTP server hostname.
	SMTPHost string
	// SMTPPort is the SMTP server port (default: 587).
	SMTPPort int
	// SMTPUsername is the SMTP authentication username.
	SMTPUsername string
	// SMTPPassword is the SMTP authentication password.
	SMTPPassword string
	// SMTPFromName is the sender name (default: app title).
	SMTPFromName string
	// SMTPFromEmail is the sender email (default: no-reply@{fqdn}).
	SMTPFromEmail string
	// SMTPTLS is the TLS mode: auto, starttls, tls, or none.
	SMTPTLS string
	// I2P_ENABLED seeds server.i2p.enabled on first run.
	I2PEnabled string

	// Directory Variables (Every Startup) - per AI.md PART 5
	// ConfigDir is the configuration directory.
	ConfigDir string
	// DataDir is the data directory.
	DataDir string
	// CacheDir is the cache directory.
	CacheDir string
	// LogDir is the log directory.
	LogDir string
	// DatabaseDir is the SQLite database directory.
	DatabaseDir string
	// BackupDir is the backup directory.
	BackupDir string
	// Init-Only Variables (First Run Only) - per AI.md PART 5
	// First-run database driver and host.
	DatabaseType     string
	DatabaseHost     string
	DatabasePort     string
	DatabaseName     string
	DatabaseUser     string
	DatabasePassword string
	DatabaseToken    string
	// Deprecated first-run database driver alias.
	DatabaseDriver string
	// First-run database connection URL.
	DatabaseURL string
	// First-run cache connection URL.
	CacheURL      string
	CacheType     string
	CacheHost     string
	CachePort     int
	CachePortSet  bool
	CacheDB       int
	CacheDBSet    bool
	CacheUser     string
	CachePassword string
	// ApplicationName is the application title.
	ApplicationName string
	// ApplicationTagline is the application description.
	ApplicationTagline string
}

// LoadFromEnv loads configuration from environment variables per AI.md PART 5.
// Only loads the exact env vars specified in AI.md - no undocumented variants.
func LoadFromEnv() *EnvConfig {
	cfg := LoadRuntimeFromEnv()
	initValues := LoadInitFromEnv()
	cfg.SMTPHost = initValues.SMTPHost
	cfg.SMTPPort = initValues.SMTPPort
	cfg.SMTPUsername = initValues.SMTPUsername
	cfg.SMTPPassword = initValues.SMTPPassword
	cfg.SMTPFromName = initValues.SMTPFromName
	cfg.SMTPFromEmail = initValues.SMTPFromEmail
	cfg.SMTPTLS = initValues.SMTPTLS
	cfg.I2PEnabled = initValues.I2PEnabled
	cfg.DatabaseDriver = initValues.DatabaseDriver
	cfg.DatabaseType = initValues.DatabaseType
	cfg.DatabaseHost = initValues.DatabaseHost
	cfg.DatabasePort = initValues.DatabasePort
	cfg.DatabaseName = initValues.DatabaseName
	cfg.DatabaseUser = initValues.DatabaseUser
	cfg.DatabasePassword = initValues.DatabasePassword
	cfg.DatabaseToken = initValues.DatabaseToken
	cfg.DatabaseURL = initValues.DatabaseURL
	cfg.CacheURL = initValues.CacheURL
	cfg.CacheType = initValues.CacheType
	cfg.CacheHost = initValues.CacheHost
	cfg.CachePort = initValues.CachePort
	cfg.CachePortSet = initValues.CachePortSet
	cfg.CacheDB = initValues.CacheDB
	cfg.CacheDBSet = initValues.CacheDBSet
	cfg.CacheUser = initValues.CacheUser
	cfg.CachePassword = initValues.CachePassword
	cfg.ApplicationName = initValues.ApplicationName
	cfg.ApplicationTagline = initValues.ApplicationTagline
	return cfg
}

// LoadRuntimeFromEnv reads only variables that apply on every start.
func LoadRuntimeFromEnv() *EnvConfig {
	cfg := &EnvConfig{}

	// Runtime Variables (Always Checked) - per AI.md PART 5
	// NO_COLOR and TERM checked directly via os.Getenv where needed
	cfg.Domain = os.Getenv("DOMAIN")
	// Left empty when MODE is unset so server.yml's own mode still applies;
	// GetApplicationMode() falls back to production for an empty or unknown value
	cfg.Mode = os.Getenv("MODE")
	cfg.Port = os.Getenv("PORT")
	cfg.Listen = os.Getenv("LISTEN")

	// Directory Variables (Every Startup) - per AI.md PART 5
	cfg.ConfigDir = directoryFromEnv("CONFIG_DIR")
	cfg.DataDir = directoryFromEnv("DATA_DIR")
	cfg.CacheDir = directoryFromEnv("CACHE_DIR")
	cfg.LogDir = directoryFromEnv("LOG_DIR")
	cfg.DatabaseDir = directoryFromEnv("DATABASE_DIR")
	cfg.BackupDir = directoryFromEnv("BACKUP_DIR")
	return cfg
}

// LoadInitFromEnv reads variables only when creating the first-run config.
func LoadInitFromEnv() *EnvConfig {
	cfg := &EnvConfig{}
	// Init-Only Variables (First Run Only) - per AI.md PART 5
	cfg.SMTPHost = os.Getenv("SMTP_HOST")
	if rawPort := strings.TrimSpace(os.Getenv("SMTP_PORT")); rawPort != "" {
		port, err := strconv.Atoi(rawPort)
		if err != nil || port < 1 || port > 65535 {
			slog.Warn("invalid SMTP port environment variable; using default", "config_key", "server.notifications.email.smtp.port", "env", "SMTP_PORT", "default", 587)
			cfg.SMTPPort = 587
		} else {
			cfg.SMTPPort = port
		}
	}
	cfg.SMTPUsername = os.Getenv("SMTP_USERNAME")
	cfg.SMTPPassword = os.Getenv("SMTP_PASSWORD")
	cfg.SMTPFromName = os.Getenv("SMTP_FROM_NAME")
	cfg.SMTPFromEmail = os.Getenv("SMTP_FROM_EMAIL")
	cfg.SMTPTLS = os.Getenv("SMTP_TLS")
	cfg.I2PEnabled = os.Getenv("I2P_ENABLED")

	cfg.DatabaseType = os.Getenv("DB_TYPE")
	cfg.DatabaseHost = os.Getenv("DB_HOST")
	cfg.DatabasePort = strings.TrimSpace(os.Getenv("DB_PORT"))
	cfg.DatabaseName = os.Getenv("DB_NAME")
	cfg.DatabaseUser = os.Getenv("DB_USER")
	cfg.DatabasePassword = os.Getenv("DB_PASSWORD")
	cfg.DatabaseToken = os.Getenv("DB_TOKEN")
	cfg.DatabaseDriver = os.Getenv("DATABASE_DRIVER")
	cfg.DatabaseURL = os.Getenv("DATABASE_URL")
	cfg.CacheURL = os.Getenv("CACHE_URL")
	cfg.CacheType = strings.ToLower(strings.TrimSpace(os.Getenv("CACHE_TYPE")))
	cfg.CacheHost = strings.TrimSpace(os.Getenv("CACHE_HOST"))
	cfg.CacheUser = os.Getenv("CACHE_USER")
	cfg.CachePassword = os.Getenv("CACHE_PASSWORD")
	rawPort := strings.TrimSpace(os.Getenv("CACHE_PORT"))
	if rawPort != "" {
		cfg.CachePortSet = true
	}
	if rawPort != "" && cfg.CacheURL == "" {
		port, err := strconv.Atoi(rawPort)
		if err != nil || port < 1 || port > 65535 {
			slog.Warn("invalid cache port environment variable; using default", "config_key", "server.cache.port", "env", "CACHE_PORT", "default", 6379)
			cfg.CachePort = 6379
		} else {
			cfg.CachePort = port
		}
	}
	rawDatabase := strings.TrimSpace(os.Getenv("CACHE_DB"))
	if rawDatabase != "" {
		cfg.CacheDBSet = true
	}
	if rawDatabase != "" && cfg.CacheURL == "" {
		database, err := strconv.Atoi(rawDatabase)
		if err != nil || database < 0 {
			slog.Warn("invalid cache database environment variable; using default", "config_key", "server.cache.db", "env", "CACHE_DB", "default", 0)
		} else {
			cfg.CacheDB = database
		}
	}
	cfg.ApplicationName = os.Getenv("APPLICATION_NAME")
	cfg.ApplicationTagline = os.Getenv("APPLICATION_TAGLINE")

	return cfg
}

// OutputEmojiOverrideFromEnv applies the binary-scoped output override over a
// saved output.emoji value while leaving automatic terminal behavior intact.
func OutputEmojiOverrideFromEnv(raw string, configured *bool) *bool {
	if strings.TrimSpace(raw) == "" {
		return configured
	}
	defaultValue := false
	if configured != nil {
		defaultValue = *configured
	}
	value, err := ParseBool(raw, defaultValue)
	if err != nil {
		slog.Warn("invalid boolean; using configured output setting", "setting", "output.emoji", "env", "SCOURLI_OUTPUT_EMOJI")
		return configured
	}
	return &value
}

// GetApplicationMode returns the normalized application mode.
// Per AI.md PART 6: --mode dev or --mode development → development
// Per AI.md PART 6: --mode prod or --mode production → production
func (e *EnvConfig) GetApplicationMode() string {
	// Per AI.md PART 6 mode shortcuts: dev/devel/development, prod/production,
	// and debug (explicit opt-in, never implied)
	mode := strings.ToLower(strings.TrimSpace(e.Mode))
	switch mode {
	case "dev", "devel", "development":
		return "development"
	case "debug":
		return "debug"
	case "prod", "production":
		return "production"
	default:
		return "production"
	}
}

// IsAppModeDevelopment reports whether the application mode is development.
func (e *EnvConfig) IsAppModeDevelopment() bool {
	return e.GetApplicationMode() == "development"
}

// IsAppModeProduction reports whether the application mode is production.
func (e *EnvConfig) IsAppModeProduction() bool {
	return e.GetApplicationMode() == "production"
}

// TrimmedFormValue returns a form value with leading and trailing whitespace stripped
func TrimmedFormValue(r *http.Request, key string) string {
	return strings.TrimSpace(r.FormValue(key))
}

// TrimmedPostFormValue returns a POST form value with whitespace stripped
func TrimmedPostFormValue(r *http.Request, key string) string {
	return strings.TrimSpace(r.PostFormValue(key))
}

// ParseInt parses an integer from string with default
func ParseInt(val string, defaultVal int) int {
	if val == "" {
		return defaultVal
	}
	if i, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
		return i
	}
	return defaultVal
}

// ParseDuration parses a duration string (e.g., "30d", "24h", "30m", "60s")
func ParseDuration(val string) (int, error) {
	if val == "" {
		return 0, nil
	}

	val = strings.ToLower(strings.TrimSpace(val))
	if len(val) < 2 {
		return strconv.Atoi(val)
	}

	unit := val[len(val)-1]

	// If last character is a digit, treat whole value as seconds
	if unit >= '0' && unit <= '9' {
		return strconv.Atoi(val)
	}

	numStr := val[:len(val)-1]
	num, err := strconv.Atoi(numStr)
	if err != nil {
		return 0, err
	}

	switch unit {
	case 's':
		return num, nil
	case 'm':
		return num * 60, nil
	case 'h':
		return num * 3600, nil
	case 'd':
		return num * 86400, nil
	case 'w':
		return num * 604800, nil
	default:
		// Unknown letter unit, use numeric portion as seconds
		return num, nil
	}
}

// GetDomain returns the DOMAIN environment variable
// Per AI.md PART 5: DOMAIN env var for FQDN override (highest priority)
// Returns first domain if comma-separated list
func GetDomain() string {
	domains := GetAllDomains()
	if len(domains) == 0 {
		return ""
	}
	return domains[0]
}

// NormalizeDomainEntry removes URL presentation details from a configured host.
func NormalizeDomainEntry(value string) (string, bool) {
	entry := strings.TrimSpace(value)
	if entry == "" {
		return "", false
	}
	original := entry
	var parsed *url.URL
	var err error
	if strings.Contains(entry, "://") {
		parsed, err = url.Parse(entry)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
			return "", false
		}
	} else {
		parsed, err = url.Parse("//" + entry)
		if err != nil || parsed.User != nil {
			return "", false
		}
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "" || strings.ContainsAny(host, " /\\\t\r\n") || net.ParseIP(host) != nil || !validDomainLabels(host) {
		return "", false
	}
	if original != host {
		normalizedDomainMu.Lock()
		if _, logged := normalizedDomainEntries[original]; !logged {
			normalizedDomainEntries[original] = struct{}{}
			slog.Info("Normalized DOMAIN entry", "from", original, "to", host)
		}
		normalizedDomainMu.Unlock()
	}
	return host, true
}

func validDomainLabels(host string) bool {
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return false
			}
		}
	}
	return true
}

// GetAllDomains returns all domains from DOMAIN env var
// Used for CORS configuration and SSL certificates
func GetAllDomains() []string {
	domain := os.Getenv("DOMAIN")
	if domain == "" {
		return nil
	}

	parts := strings.Split(domain, ",")
	domains := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, d := range parts {
		if normalized, valid := NormalizeDomainEntry(d); valid {
			if _, exists := seen[normalized]; !exists {
				seen[normalized] = struct{}{}
				domains = append(domains, normalized)
			}
		} else {
			entry := strings.TrimSpace(d)
			if entry != "" {
				if _, logged := invalidDomainEntries.LoadOrStore(entry, struct{}{}); !logged {
					slog.Warn("skipping invalid DOMAIN entry")
				}
			}
		}
	}
	return domains
}

// IsNoColor returns true if NO_COLOR env var is set and non-empty
// Per AI.md PART 5: Runtime variable - always checked
func IsNoColor() bool {
	return os.Getenv("NO_COLOR") != ""
}

// IsDumbTerminal returns true if TERM=dumb
// Per AI.md PART 5: Runtime variable - forces CLI mode
func IsDumbTerminal() bool {
	return os.Getenv("TERM") == "dumb"
}
