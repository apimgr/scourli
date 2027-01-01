package config

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestLoadFromEnv(t *testing.T) {
	// Test that LoadFromEnv returns a valid config
	cfg := LoadFromEnv()
	if cfg == nil {
		t.Fatal("LoadFromEnv() returned nil")
	}
	// Verify config structure is properly initialized
	// The function returns a valid EnvConfig pointer
}

func TestLoadFromEnvReadsI2POverride(t *testing.T) {
	t.Setenv("I2P_ENABLED", "false")
	if got := LoadFromEnv().I2PEnabled; got != "false" {
		t.Fatalf("I2P_ENABLED = %q, want false", got)
	}
}

func TestLoadFromEnvInvalidSMTPPortUsesDefault(t *testing.T) {
	for _, raw := range []string{"invalid", "0", "-1", "65536"} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv("SMTP_PORT", raw)
			if got := LoadFromEnv().SMTPPort; got != 587 {
				t.Fatalf("SMTP_PORT %q parsed as %d, want default 587", raw, got)
			}
		})
	}
}

func TestTrimmedFormValue(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{"normal value", "test", "test"},
		{"leading spaces", "  test", "test"},
		{"trailing spaces", "test  ", "test"},
		{"both spaces", "  test  ", "test"},
		{"empty", "", ""},
		{"only spaces", "   ", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			form := url.Values{}
			form.Set("key", tt.value)
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.ParseForm()

			got := TrimmedFormValue(req, "key")
			if got != tt.want {
				t.Errorf("TrimmedFormValue() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTrimmedPostFormValue(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{"normal value", "test", "test"},
		{"leading spaces", "  test", "test"},
		{"trailing spaces", "test  ", "test"},
		{"both spaces", "  test  ", "test"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			form := url.Values{}
			form.Set("key", tt.value)
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.ParseForm()

			got := TrimmedPostFormValue(req, "key")
			if got != tt.want {
				t.Errorf("TrimmedPostFormValue() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseInt(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		defaultVal int
		want       int
	}{
		{"valid positive", "42", 0, 42},
		{"valid zero", "0", 10, 0},
		{"valid negative", "-5", 0, -5},
		{"empty", "", 10, 10},
		{"invalid", "abc", 10, 10},
		{"with spaces", "  42  ", 0, 42},
		// strconv.Atoi fails on floats
		{"float truncates", "3.14", 0, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseInt(tt.input, tt.defaultVal)
			if got != tt.want {
				t.Errorf("ParseInt(%q, %d) = %d, want %d", tt.input, tt.defaultVal, got, tt.want)
			}
		})
	}
}

func TestParseDuration(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    int
		wantErr bool
	}{
		{"empty", "", 0, false},
		{"seconds", "30s", 30, false},
		{"minutes", "5m", 300, false},
		{"hours", "2h", 7200, false},
		{"days", "1d", 86400, false},
		{"weeks", "1w", 604800, false},
		{"no unit", "60", 60, false},
		{"invalid", "abc", 0, true},
		{"uppercase S", "30S", 30, false},
		{"uppercase M", "5M", 300, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseDuration(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseDuration(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("ParseDuration(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}

func TestEnvConfigGetApplicationMode(t *testing.T) {
	tests := []struct {
		name string
		mode string
		want string
	}{
		{"development", "development", "development"},
		{"dev", "dev", "development"},
		{"production", "production", "production"},
		{"prod", "prod", "production"},
		{"empty", "", "production"},
		{"invalid", "staging", "production"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &EnvConfig{Mode: tt.mode}
			got := cfg.GetApplicationMode()
			if got != tt.want {
				t.Errorf("GetApplicationMode() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEnvConfigIsDevelopment(t *testing.T) {
	tests := []struct {
		name string
		mode string
		want bool
	}{
		{"development", "development", true},
		{"dev", "dev", true},
		{"production", "production", false},
		{"prod", "prod", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &EnvConfig{Mode: tt.mode}
			got := cfg.IsAppModeDevelopment()
			if got != tt.want {
				t.Errorf("IsDevelopment() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEnvConfigIsProduction(t *testing.T) {
	tests := []struct {
		name string
		mode string
		want bool
	}{
		{"development", "development", false},
		{"dev", "dev", false},
		{"production", "production", true},
		{"prod", "prod", true},
		{"empty defaults to production", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &EnvConfig{Mode: tt.mode}
			got := cfg.IsAppModeProduction()
			if got != tt.want {
				t.Errorf("IsProduction() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestIsTorAvailable removed - IsTorAvailable is no longer in env.go

func TestGetDomain(t *testing.T) {
	// Test returns empty when DOMAIN not set
	// (don't modify env in tests to avoid side effects)
	domain := GetDomain()
	// Just verify it doesn't panic and returns a string
	_ = domain
}

func TestGetAllDomains(t *testing.T) {
	// Test returns nil when DOMAIN not set
	domains := GetAllDomains()
	// Just verify it doesn't panic
	_ = domains
}

// TestGetEnvWithFallback removed - getEnv variadic function is no longer in env.go
// Per AI.md PART 5: Only documented env vars are supported, no fallback chains

func TestLoadFromEnvWithEnvVars(t *testing.T) {
	// Per AI.md PART 5: Only documented env vars are tested
	// Runtime Variables: DOMAIN, MODE, SMTP_*
	// Init-only variables are defined by AI.md PART 5.
	envVars := []string{
		"DOMAIN",
		"MODE",
		"DB_TYPE",
		"DB_HOST",
		"DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD",
		"DB_TOKEN",
		"DATABASE_URL",
		"CACHE_URL",
		"CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD",
		"SMTP_HOST", "SMTP_PORT", "SMTP_USERNAME", "SMTP_PASSWORD",
		"SMTP_TLS", "SMTP_FROM_NAME", "SMTP_FROM_EMAIL",
		"CONFIG_DIR", "DATA_DIR", "LOG_DIR", "DATABASE_DIR", "BACKUP_DIR",
		"PORT", "LISTEN", "APPLICATION_NAME", "APPLICATION_TAGLINE",
	}

	originalValues := make(map[string]string)
	for _, v := range envVars {
		originalValues[v] = os.Getenv(v)
	}
	defer func() {
		for k, v := range originalValues {
			os.Setenv(k, v)
		}
	}()

	// Clear all env vars
	for _, v := range envVars {
		os.Setenv(v, "")
	}

	// Set test values per AI.md PART 5
	os.Setenv("DOMAIN", "example.com,www.example.com")
	os.Setenv("MODE", "development")
	os.Setenv("DB_TYPE", "sqlite")
	os.Setenv("DB_HOST", "/test/data/db/server.db")
	os.Setenv("DB_PORT", "55432")
	os.Setenv("DB_NAME", "testdb")
	os.Setenv("DB_USER", "test-user")
	os.Setenv("DB_PASSWORD", "test-password")
	os.Setenv("DB_TOKEN", "db-token-test-value")
	os.Setenv("DATABASE_URL", "file:test.db")
	os.Setenv("CACHE_URL", "valkey://cache.example.com:6379")
	os.Setenv("CACHE_TYPE", "redis")
	os.Setenv("CACHE_HOST", "cache.example.com")
	os.Setenv("CACHE_PORT", "6380")
	os.Setenv("CACHE_DB", "4")
	os.Setenv("CACHE_USER", "search")
	os.Setenv("CACHE_PASSWORD", "cache-secret")
	os.Setenv("SMTP_HOST", "smtp.example.com")
	os.Setenv("SMTP_PORT", "587")
	os.Setenv("SMTP_USERNAME", "user")
	os.Setenv("SMTP_PASSWORD", "pass")
	os.Setenv("SMTP_TLS", "starttls")
	os.Setenv("SMTP_FROM_NAME", "TestApp")
	os.Setenv("SMTP_FROM_EMAIL", "noreply@example.com")
	os.Setenv("CONFIG_DIR", "/test/config")
	os.Setenv("DATA_DIR", "/test/data")
	os.Setenv("LOG_DIR", "/test/log")
	os.Setenv("DATABASE_DIR", "/test/db")
	os.Setenv("BACKUP_DIR", "/test/backup")
	os.Setenv("PORT", "9090")
	os.Setenv("LISTEN", "0.0.0.0:9090")
	os.Setenv("APPLICATION_NAME", "TestInstance")
	os.Setenv("APPLICATION_TAGLINE", "Test tagline")

	cfg := LoadFromEnv()

	// Verify runtime variables
	if cfg.Domain != "example.com,www.example.com" {
		t.Errorf("Domain = %q, want %q", cfg.Domain, "example.com,www.example.com")
	}
	if cfg.Mode != "development" {
		t.Errorf("Mode = %q, want %q", cfg.Mode, "development")
	}
	if cfg.DatabaseType != "sqlite" || cfg.DatabaseHost != "/test/data/db/server.db" || cfg.DatabaseToken != "db-token-test-value" {
		t.Error("DB_TYPE, DB_HOST, and DB_TOKEN were not loaded from the environment")
	}
	if cfg.DatabasePort != "55432" || cfg.DatabaseName != "testdb" || cfg.DatabaseUser != "test-user" || cfg.DatabasePassword != "test-password" {
		t.Error("DB_PORT, DB_NAME, DB_USER, and DB_PASSWORD were not loaded from the environment")
	}
	if cfg.DatabaseURL != "file:test.db" {
		t.Errorf("DatabaseURL = %q, want %q", cfg.DatabaseURL, "file:test.db")
	}
	if cfg.CacheURL != "valkey://cache.example.com:6379" {
		t.Errorf("CacheURL = %q, want %q", cfg.CacheURL, "valkey://cache.example.com:6379")
	}
	if cfg.CacheType != "redis" || cfg.CacheHost != "cache.example.com" || cfg.CachePort != 0 || !cfg.CachePortSet || cfg.CacheDB != 0 || !cfg.CacheDBSet || cfg.CacheUser != "search" || cfg.CachePassword != "cache-secret" {
		t.Fatalf("cache variables loaded incorrectly: %#v", cfg)
	}
	if cfg.SMTPHost != "smtp.example.com" {
		t.Errorf("SMTPHost = %q, want %q", cfg.SMTPHost, "smtp.example.com")
	}
	if cfg.SMTPPort != 587 {
		t.Errorf("SMTPPort = %d, want 587", cfg.SMTPPort)
	}
	if cfg.SMTPUsername != "user" {
		t.Errorf("SMTPUsername = %q, want %q", cfg.SMTPUsername, "user")
	}
	if cfg.SMTPPassword != "pass" {
		t.Errorf("SMTPPassword = %q, want %q", cfg.SMTPPassword, "pass")
	}
	if cfg.SMTPTLS != "starttls" {
		t.Errorf("SMTPTLS = %q, want %q", cfg.SMTPTLS, "starttls")
	}
	if cfg.SMTPFromName != "TestApp" {
		t.Errorf("SMTPFromName = %q, want %q", cfg.SMTPFromName, "TestApp")
	}
	if cfg.SMTPFromEmail != "noreply@example.com" {
		t.Errorf("SMTPFromEmail = %q, want %q", cfg.SMTPFromEmail, "noreply@example.com")
	}

	// Verify init-only variables
	if cfg.ConfigDir != "/test/config" {
		t.Errorf("ConfigDir = %q, want %q", cfg.ConfigDir, "/test/config")
	}
	if cfg.DataDir != "/test/data" {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, "/test/data")
	}
	if cfg.LogDir != "/test/log" {
		t.Errorf("LogDir = %q, want %q", cfg.LogDir, "/test/log")
	}
	if cfg.DatabaseDir != "/test/db" {
		t.Errorf("DatabaseDir = %q, want %q", cfg.DatabaseDir, "/test/db")
	}
	if cfg.BackupDir != "/test/backup" {
		t.Errorf("BackupDir = %q, want %q", cfg.BackupDir, "/test/backup")
	}
	if cfg.Port != "9090" {
		t.Errorf("Port = %q, want %q", cfg.Port, "9090")
	}
	if cfg.Listen != "0.0.0.0:9090" {
		t.Errorf("Listen = %q, want %q", cfg.Listen, "0.0.0.0:9090")
	}
	if cfg.ApplicationName != "TestInstance" {
		t.Errorf("ApplicationName = %q, want %q", cfg.ApplicationName, "TestInstance")
	}
	if cfg.ApplicationTagline != "Test tagline" {
		t.Errorf("ApplicationTagline = %q, want %q", cfg.ApplicationTagline, "Test tagline")
	}
}

func TestLoadInitFromEnvIgnoresRemovedDatabaseDriverAlias(t *testing.T) {
	t.Setenv("DATABASE_DRIVER", "postgres")
	t.Setenv("DB_TYPE", "")
	t.Setenv("DB_HOST", "")
	t.Setenv("DB_PORT", "")
	t.Setenv("DB_NAME", "")
	t.Setenv("DB_USER", "")
	t.Setenv("DB_PASSWORD", "")
	t.Setenv("DB_TOKEN", "")
	t.Setenv("DATABASE_URL", "")

	if got := LoadInitFromEnv().DatabaseType; got != "" {
		t.Fatalf("DB_TYPE = %q with only removed DATABASE_DRIVER set; want empty", got)
	}
}

func TestLoadFromEnvParsesSeparateCacheNumbers(t *testing.T) {
	t.Setenv("CACHE_URL", "")
	t.Setenv("CACHE_PORT", "6380")
	t.Setenv("CACHE_DB", "4")
	cfg := LoadInitFromEnv()
	if cfg.CachePort != 6380 || !cfg.CachePortSet || cfg.CacheDB != 4 || !cfg.CacheDBSet {
		t.Fatalf("cache port/database = %d/%d (set flags %t/%t), want 6380/4", cfg.CachePort, cfg.CacheDB, cfg.CachePortSet, cfg.CacheDBSet)
	}
}

func TestLoadFromEnvListenParsing(t *testing.T) {
	// Per AI.md PART 5: LISTEN is read as a runtime bind override.
	originalListen := os.Getenv("LISTEN")
	originalPort := os.Getenv("PORT")
	defer func() {
		os.Setenv("LISTEN", originalListen)
		os.Setenv("PORT", originalPort)
	}()

	// Clear env vars
	os.Setenv("LISTEN", "")
	os.Setenv("PORT", "")

	// Test LISTEN with address:port format
	os.Setenv("LISTEN", "0.0.0.0:8080")
	cfg := LoadFromEnv()

	if cfg.Listen != "0.0.0.0:8080" {
		t.Errorf("Listen = %q, want %q", cfg.Listen, "0.0.0.0:8080")
	}
}

func TestLoadFromEnvModeDefault(t *testing.T) {
	// Per AI.md PART 5: MODE defaults to production
	originalMode := os.Getenv("MODE")
	defer os.Setenv("MODE", originalMode)

	// Clear env var
	os.Setenv("MODE", "")

	cfg := LoadFromEnv()

	// Mode is stored raw; GetApplicationMode() is the normalizing accessor that applies
	// the "production unless explicitly dev/debug" default.
	if got := cfg.GetApplicationMode(); got != "production" {
		t.Errorf("GetApplicationMode() with MODE unset = %q, want %q", got, "production")
	}
}

func TestGetDomainWithEnvVar(t *testing.T) {
	// Save and restore env var
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	// Test single domain
	os.Setenv("DOMAIN", "example.com")
	got := GetDomain()
	if got != "example.com" {
		t.Errorf("GetDomain() = %q, want %q", got, "example.com")
	}

	// Test comma-separated (returns first)
	os.Setenv("DOMAIN", "primary.com, secondary.com, third.com")
	got = GetDomain()
	if got != "primary.com" {
		t.Errorf("GetDomain() with list = %q, want %q", got, "primary.com")
	}

	// Test with whitespace
	os.Setenv("DOMAIN", "  whitespace.com  ")
	got = GetDomain()
	if got != "whitespace.com" {
		t.Errorf("GetDomain() with whitespace = %q, want %q", got, "whitespace.com")
	}

	// Test empty
	os.Setenv("DOMAIN", "")
	got = GetDomain()
	if got != "" {
		t.Errorf("GetDomain() empty = %q, want empty", got)
	}
}

func TestGetAllDomainsWithEnvVar(t *testing.T) {
	// Save and restore env var
	original := os.Getenv("DOMAIN")
	defer os.Setenv("DOMAIN", original)

	// Test single domain
	os.Setenv("DOMAIN", "example.com")
	got := GetAllDomains()
	if len(got) != 1 || got[0] != "example.com" {
		t.Errorf("GetAllDomains() = %v, want [example.com]", got)
	}

	// Test comma-separated
	os.Setenv("DOMAIN", "first.com, second.com, third.com")
	got = GetAllDomains()
	if len(got) != 3 {
		t.Errorf("GetAllDomains() returned %d domains, want 3", len(got))
	}
	if got[0] != "first.com" || got[1] != "second.com" || got[2] != "third.com" {
		t.Errorf("GetAllDomains() = %v, want [first.com, second.com, third.com]", got)
	}

	// Test with empty entries
	os.Setenv("DOMAIN", "first.com,,third.com,")
	got = GetAllDomains()
	if len(got) != 2 {
		t.Errorf("GetAllDomains() with empty entries returned %d domains, want 2", len(got))
	}

	// Test empty
	os.Setenv("DOMAIN", "")
	got = GetAllDomains()
	if got != nil {
		t.Errorf("GetAllDomains() empty = %v, want nil", got)
	}
}

func TestNormalizeDomainEntry(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
		valid bool
	}{
		{name: "HTTPS URL with path query fragment and port", input: "https://MyApp.com:443/path?mode=private#top", want: "myapp.com", valid: true},
		{name: "HTTP URL with trailing dot", input: "HTTP://WWW.MyApp.COM.:8080/", want: "www.myapp.com", valid: true},
		{name: "bare host with port", input: "MyApp.com:8443", want: "myapp.com", valid: true},
		{name: "unsupported scheme", input: "ftp://myapp.com/path", valid: false},
		{name: "userinfo", input: "https://user:secret@myapp.com/path", valid: false},
		{name: "empty", input: "  ", valid: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, valid := NormalizeDomainEntry(tt.input)
			if got != tt.want || valid != tt.valid {
				t.Fatalf("NormalizeDomainEntry(%q) = (%q, %t), want (%q, %t)", tt.input, got, valid, tt.want, tt.valid)
			}
		})
	}
}

func TestGetAllDomainsNormalizesAndDeduplicates(t *testing.T) {
	t.Setenv("DOMAIN", "https://MyApp.com/path, myapp.com., http://WWW.MyApp.com:8080/?q=x")

	got := GetAllDomains()
	want := []string{"myapp.com", "www.myapp.com"}
	if len(got) != len(want) {
		t.Fatalf("GetAllDomains() = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("GetAllDomains() = %v, want %v", got, want)
		}
	}
}

func TestParseDurationEdgeCases(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    int
		wantErr bool
	}{
		{"single digit", "5", 5, false},
		{"uppercase unit", "30S", 30, false},
		{"uppercase H", "2H", 7200, false},
		{"uppercase D", "1D", 86400, false},
		{"uppercase W", "1W", 604800, false},
		// 'x' not recognized, uses val as seconds
		{"unknown unit defaults to seconds", "30x", 30, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseDuration(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseDuration(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("ParseDuration(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}

func TestParseIntEdgeCases(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		defaultVal int
		want       int
	}{
		{"large number", "999999", 0, 999999},
		{"negative", "-100", 0, -100},
		{"zero", "0", 99, 0},
		{"leading zeros", "007", 0, 7},
		// strconv.Atoi doesn't parse hex
		{"hex not supported", "0x10", 0, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseInt(tt.input, tt.defaultVal)
			if got != tt.want {
				t.Errorf("ParseInt(%q, %d) = %d, want %d", tt.input, tt.defaultVal, got, tt.want)
			}
		})
	}
}
