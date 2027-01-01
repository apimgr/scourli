package config

import (
	"net/url"
	"path/filepath"
	"testing"
)

func TestDatabaseRuntimeConfig(t *testing.T) {
	t.Run("default sqlite", func(t *testing.T) {
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{}, "/var/lib/search/db")
		if got.Driver != "sqlite" || got.DataDir != "/var/lib/search/db" || got.DSN != "/var/lib/search/db/server.db" {
			t.Fatalf("DatabaseRuntimeConfig(default) = %#v", got)
		}
		if got.MaxOpen != 25 || got.MaxIdle != 5 {
			t.Fatalf("DatabaseRuntimeConfig(default pool) = (%d, %d), want (25, 5)", got.MaxOpen, got.MaxIdle)
		}
		if got.MirrorPath != "/var/lib/search/db/cache.db" || got.MirrorSyncInterval.String() != "30s" || got.MirrorMaxAge.String() != "1h0m0s" {
			t.Fatalf("DatabaseRuntimeConfig(default mirror) = %#v", got)
		}
	})

	t.Run("separate postgres fields", func(t *testing.T) {
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{
			Driver:   "postgres",
			Host:     "db.example.test",
			Port:     "5432",
			Name:     "searchdb",
			Username: "searchuser",
			Password: "p@ss:/ word",
			SSLMode:  "require",
		}, "/var/lib/search/db")
		parsed, err := url.Parse(got.DSN)
		if err != nil {
			t.Fatalf("parse generated PostgreSQL DSN: %v", err)
		}
		password, _ := parsed.User.Password()
		if got.Driver != "postgres" || parsed.Host != "db.example.test:5432" || parsed.Path != "/searchdb" || parsed.Query().Get("sslmode") != "require" || parsed.User.Username() != "searchuser" || password != "p@ss:/ word" {
			t.Fatalf("generated PostgreSQL connection fields do not match the separate database settings")
		}
	})

	t.Run("URL wins over connection fields and receives missing TLS options", func(t *testing.T) {
		configuredURL := "postgresql://db.example.test/searchdb?connect_timeout=20"
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{
			Driver:  "postgres",
			URL:     configuredURL,
			Host:    "ignored.example.test",
			Name:    "ignored",
			SSLMode: "verify-full",
			SSLCA:   "/etc/search/ssl/private-ca.pem",
		}, "/var/lib/search/db")
		parsed, err := url.Parse(got.DSN)
		if err != nil {
			t.Fatalf("parse PostgreSQL URL: %v", err)
		}
		if got.Driver != "postgres" || parsed.Host != "db.example.test" || parsed.Path != "/searchdb" || parsed.Query().Get("connect_timeout") != "20" || parsed.Query().Get("sslmode") != "verify-full" || parsed.Query().Get("sslrootcert") != "/etc/search/ssl/private-ca.pem" {
			t.Fatal("URL fields or separate TLS options were not preserved")
		}
	})

	t.Run("SQLite query options are rejected without fallback", func(t *testing.T) {
		configuredURL := "file:///srv/search/server.db?mode=ro"
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{URL: configuredURL}, "/var/lib/search/db")
		if got.ConnectionError == "" || got.ConfigError != "" || got.Driver != "sqlite" || got.DSN != configuredURL {
			t.Fatal("invalid SQLite URL did not remain a recoverable failure with the supplied DSN preserved")
		}
	})

	t.Run("database TLS conflict is a recoverable connection failure", func(t *testing.T) {
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{Driver: "postgres", Host: "db.example.test", SSLMode: "disable", SSLCA: "/etc/search/ca.pem"}, "/var/lib/search/db")
		if got.ConfigError != "" || got.ConnectionError == "" {
			t.Fatal("explicit TLS conflict was not classified as a recoverable connection failure")
		}
	})

	t.Run("relative sqlite URL", func(t *testing.T) {
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{URL: "archive/server.db"}, "/var/lib/search/db")
		wantDSN := filepath.Join("/var/lib/search/db", "archive/server.db")
		if got.Driver != "sqlite" || got.DSN != wantDSN || got.DataDir != filepath.Dir(wantDSN) {
			t.Fatalf("DatabaseRuntimeConfig(relative sqlite) = %#v, want DSN %q", got, wantDSN)
		}
	})

	t.Run("file sqlite URL", func(t *testing.T) {
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{URL: "file:/srv/search/server.db"}, "/var/lib/search/db")
		if got.Driver != "sqlite" || got.DSN != "/srv/search/server.db" || got.DataDir != "/srv/search" {
			t.Fatalf("DatabaseRuntimeConfig(file sqlite) = %#v", got)
		}
	})

	t.Run("libsql URL adds separate token", func(t *testing.T) {
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{URL: "libsql://db.example.test", Token: "test-token"}, "/var/lib/search/db")
		parsed, err := url.Parse(got.DSN)
		if err != nil {
			t.Fatalf("parse DSN: %v", err)
		}
		if got.Driver != "libsql" || parsed.Query().Get("authToken") != "test-token" {
			t.Fatalf("DatabaseRuntimeConfig(libsql) = %#v", got)
		}
	})

	t.Run("config aliases normalize to canonical drivers", func(t *testing.T) {
		for alias, want := range map[string]string{
			"sqlite2": "sqlite", "sqlite3": "sqlite", "turso": "libsql",
			"pgsql": "postgres", "postgresql": "postgres", "mariadb": "mysql",
		} {
			got := DatabaseRuntimeConfig(DatabaseDriverConfig{Driver: alias}, "/var/lib/search/db")
			if got.Driver != want {
				t.Errorf("DatabaseRuntimeConfig(%q).Driver = %q, want %q", alias, got.Driver, want)
			}
		}
	})

	t.Run("turso alias preserves separate auth token", func(t *testing.T) {
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{Driver: "turso", Host: "db.example.test", Token: "test-token"}, "/var/lib/search/db")
		parsed, err := url.Parse(got.DSN)
		if err != nil {
			t.Fatalf("parse DSN: %v", err)
		}
		if got.Driver != "libsql" || parsed.Query().Get("authToken") != "test-token" {
			t.Fatalf("DatabaseRuntimeConfig(turso) = %#v", got)
		}
	})

	t.Run("explicit query token is preserved", func(t *testing.T) {
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{URL: "libsql://db.example.test?authToken=url-token", Token: "config-token"}, "/var/lib/search/db")
		parsed, err := url.Parse(got.DSN)
		if err != nil {
			t.Fatalf("parse DSN: %v", err)
		}
		if parsed.Query().Get("authToken") != "url-token" {
			t.Fatalf("authToken = %q, want URL token", parsed.Query().Get("authToken"))
		}
	})

	t.Run("remote mirror uses fixed runtime defaults", func(t *testing.T) {
		got := DatabaseRuntimeConfig(DatabaseDriverConfig{URL: "libsql://db.example.test"}, "/var/lib/search/db")
		if got.MirrorPath != filepath.Join("/var/lib/search/db", "cache.db") || got.MirrorSyncInterval.String() != "30s" || got.MirrorMaxAge.String() != "1h0m0s" {
			t.Fatalf("DatabaseRuntimeConfig(remote mirror) = %#v", got)
		}
	})
}
