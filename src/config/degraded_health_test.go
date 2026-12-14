package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadServerConfigReportsUnusableOperatorToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: 64580\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(dir, "secrets.yml")
	if err := os.WriteFile(secretPath, []byte("server:\n  token: invalid-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile(): %v", err)
	}
	if got, want := cfg.DegradedReasons(), []string{"server_token_invalid"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("DegradedReasons() = %v, want %v", got, want)
	}
}

func TestLoadServerConfigReportsMalformedSecretsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: 64580\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(dir, "secrets.yml")
	if err := os.WriteFile(secretPath, []byte("server: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile(): %v", err)
	}
	if got, want := cfg.DegradedReasons(), []string{"secrets_unreadable"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("DegradedReasons() = %v, want %v", got, want)
	}
}

func TestLoadServerConfigReportsConflictingLegacyDNSProviderAliases(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	contents := []byte("server:\n  port: 64580\n  ssl:\n    dns01:\n      provider: cloudflare\n    letsencrypt:\n      provider: route53\n")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile(): %v", err)
	}
	if got, want := cfg.DegradedReasons(), []string{"config_conflict"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("DegradedReasons() = %v, want %v", got, want)
	}
	if !cfg.ConfigurationMigrationDegraded() {
		t.Fatal("ConfigurationMigrationDegraded() = false, want true")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, contents) {
		t.Fatalf("legacy configuration changed during read: got %q, want %q", got, contents)
	}
}
