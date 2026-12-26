package clicfg

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	clientpath "github.com/apimgr/scourli/src/client/path"
)

// reset clears global state between tests so they do not leak into each other.
func reset(t *testing.T) {
	t.Helper()
	Reset()
	t.Cleanup(Reset)
}

func TestSetAndGetString(t *testing.T) {
	reset(t)
	SetCLIConfigValue("client.name", "search")
	if got := GetString("client.name"); got != "search" {
		t.Errorf("GetString() = %q, want %q", got, "search")
	}
	// Case-insensitive key access mirrors viper.
	if got := GetString("CLIENT.NAME"); got != "search" {
		t.Errorf("GetString() case-insensitive = %q, want %q", got, "search")
	}
}

func TestCreateConfigIfMissingIsPrivateAndNeverOverwrites(t *testing.T) {
	reset(t)
	SetDefault("server.primary", "")
	SetDefault("output.format", "table")
	configDir := setTemporaryConfigHome(t)
	file := filepath.Join(configDir, "cli.yml")
	created, err := CreateConfigIfMissing(file)
	if err != nil || !created {
		t.Fatalf("CreateConfigIfMissing() = (%v, %v), want (true, nil)", created, err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("config mode = %04o, want 0600", info.Mode().Perm())
	}
	if err := os.WriteFile(file, []byte("preserve: me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	created, err = CreateConfigIfMissing(file)
	if err != nil || created {
		t.Fatalf("CreateConfigIfMissing(existing) = (%v, %v), want (false, nil)", created, err)
	}
	contents, err := os.ReadFile(file)
	if err != nil || string(contents) != "preserve: me\n" {
		t.Fatalf("existing file changed: contents = %q, err = %v", contents, err)
	}
}

func TestGetStringUnset(t *testing.T) {
	reset(t)
	if got := GetString("missing"); got != "" {
		t.Errorf("GetString(missing) = %q, want empty", got)
	}
}

func TestDefaultsLowestPriority(t *testing.T) {
	reset(t)
	SetDefault("port", 8080)
	if got := GetInt("port"); got != 8080 {
		t.Errorf("GetInt(default) = %d, want 8080", got)
	}
	SetCLIConfigValue("port", 9090)
	if got := GetInt("port"); got != 9090 {
		t.Errorf("GetInt(override) = %d, want 9090", got)
	}
}

func TestIsSetSemantics(t *testing.T) {
	reset(t)
	SetDefault("only.default", "x")
	if IsSet("only.default") {
		t.Error("IsSet should be false for a default-only key")
	}
	SetCLIConfigValue("explicit", "y")
	if !IsSet("explicit") {
		t.Error("IsSet should be true for an explicitly set key")
	}
	if IsSet("never.touched") {
		t.Error("IsSet should be false for an untouched key")
	}
}

func TestGetBool(t *testing.T) {
	reset(t)
	tests := []struct {
		name string
		set  any
		want bool
	}{
		{"bool true", true, true},
		{"bool false", false, false},
		{"string true", "true", true},
		{"string yes via parsebool", "yes", true},
		{"int nonzero", 1, true},
		{"int zero", 0, false},
		{"float nonzero", 2.5, true},
		{"float zero", 0.0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			SetCLIConfigValue("k", tt.set)
			if got := GetBool("k"); got != tt.want {
				t.Errorf("GetBool(%v) = %v, want %v", tt.set, got, tt.want)
			}
		})
	}
}

func TestGetBoolUnset(t *testing.T) {
	reset(t)
	if GetBool("missing") {
		t.Error("GetBool(missing) should be false")
	}
}

func TestGetInt(t *testing.T) {
	reset(t)
	tests := []struct {
		name string
		set  any
		want int
	}{
		{"int", 42, 42},
		{"int64", int64(7), 7},
		{"float", 3.9, 3},
		{"bool true", true, 1},
		{"bool false", false, 0},
		{"string number", "15", 15},
		{"string bad", "nope", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			SetCLIConfigValue("k", tt.set)
			if got := GetInt("k"); got != tt.want {
				t.Errorf("GetInt(%v) = %d, want %d", tt.set, got, tt.want)
			}
		})
	}
}

func TestGetIntUnset(t *testing.T) {
	reset(t)
	if got := GetInt("missing"); got != 0 {
		t.Errorf("GetInt(missing) = %d, want 0", got)
	}
}

func TestRetryPolicyUsesConfiguredValuesAndDefaults(t *testing.T) {
	reset(t)
	if retries, delay := RetryPolicy(); retries != 3 || delay != time.Second {
		t.Fatalf("RetryPolicy() without config = (%d, %s), want (3, 1s)", retries, delay)
	}
	SetDefault("server.retry", 3)
	SetDefault("server.retry_delay", "1s")
	if retries, delay := RetryPolicy(); retries != 3 || delay != time.Second {
		t.Fatalf("RetryPolicy() defaults = (%d, %s), want (3, 1s)", retries, delay)
	}
	SetCLIConfigValue("server.retry", 5)
	SetCLIConfigValue("server.retry_delay", "250ms")
	if retries, delay := RetryPolicy(); retries != 5 || delay != 250*time.Millisecond {
		t.Fatalf("RetryPolicy() configured = (%d, %s), want (5, 250ms)", retries, delay)
	}
	SetCLIConfigValue("server.retry", 0)
	SetCLIConfigValue("server.retry_delay", "invalid")
	if retries, delay := RetryPolicy(); retries != 0 || delay != time.Second {
		t.Fatalf("RetryPolicy() zero/invalid = (%d, %s), want (0, 1s)", retries, delay)
	}
}

func TestGetStringConversions(t *testing.T) {
	reset(t)
	tests := []struct {
		name string
		set  any
		want string
	}{
		{"bool", true, "true"},
		{"int", 5, "5"},
		{"int64", int64(99), "99"},
		{"float", 1.5, "1.5"},
		{"nil", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			SetCLIConfigValue("k", tt.set)
			if got := GetString("k"); got != tt.want {
				t.Errorf("GetString(%v) = %q, want %q", tt.set, got, tt.want)
			}
		})
	}
}

func TestReadInConfigExplicitFile(t *testing.T) {
	reset(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "server.yml")
	content := "client:\n  name: fromfile\n  port: 1234\nnested:\n  deep:\n    flag: true\n"
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	SetConfigFile(file)
	if err := ReadInConfig(); err != nil {
		t.Fatalf("ReadInConfig() error = %v", err)
	}
	if got := GetString("client.name"); got != "fromfile" {
		t.Errorf("GetString(client.name) = %q, want fromfile", got)
	}
	if got := GetInt("client.port"); got != 1234 {
		t.Errorf("GetInt(client.port) = %d, want 1234", got)
	}
	if !GetBool("nested.deep.flag") {
		t.Error("GetBool(nested.deep.flag) should be true")
	}
	if !IsSet("client.name") {
		t.Error("loaded keys should report IsSet true")
	}
}

func TestReadInConfigSearchPath(t *testing.T) {
	reset(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("a: b\n"), 0600); err != nil {
		t.Fatal(err)
	}
	AddConfigPath(dir)
	SetConfigName("config")
	SetConfigType("yaml")
	if err := ReadInConfig(); err != nil {
		t.Fatalf("ReadInConfig() error = %v", err)
	}
	if got := GetString("a"); got != "b" {
		t.Errorf("GetString(a) = %q, want b", got)
	}
}

func TestReadInConfigNoPathIsNoError(t *testing.T) {
	reset(t)
	if err := ReadInConfig(); err != nil {
		t.Errorf("ReadInConfig() with no path should be nil, got %v", err)
	}
}

func TestReadInConfigMissingFileErrors(t *testing.T) {
	reset(t)
	SetConfigFile(filepath.Join(t.TempDir(), "does-not-exist.yml"))
	if err := ReadInConfig(); err == nil {
		t.Error("ReadInConfig() with missing explicit file should error")
	}
}

func TestReadInConfigBadYAMLErrors(t *testing.T) {
	reset(t)
	file := filepath.Join(t.TempDir(), "bad.yml")
	if err := os.WriteFile(file, []byte("::: not yaml :::\n  - broken"), 0600); err != nil {
		t.Fatal(err)
	}
	SetConfigFile(file)
	if err := ReadInConfig(); err == nil {
		t.Error("ReadInConfig() with malformed YAML should error")
	}
}

func TestHasSensitiveConfigValueDoesNotExposeCredential(t *testing.T) {
	reset(t)
	file := filepath.Join(t.TempDir(), "external.yml")
	if err := os.WriteFile(file, []byte("auth:\n  token: private-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	SetConfigFile(file)
	if err := ReadInConfig(); err != nil {
		t.Fatal(err)
	}
	if !HasSensitiveConfigValue() {
		t.Fatal("HasSensitiveConfigValue() did not detect auth.token")
	}
	SetConfigFile(filepath.Join(t.TempDir(), "empty.yml"))
	Reset()
	if HasSensitiveConfigValue() {
		t.Fatal("HasSensitiveConfigValue() remained true after reset")
	}
}

func TestWriteConfigAsRoundTrip(t *testing.T) {
	reset(t)
	configDir := setTemporaryConfigHome(t)
	SetDefault("client.timeout", 30)
	SetCLIConfigValue("client.name", "search")
	SetCLIConfigValue("client.port", 8080)
	out := filepath.Join(configDir, "sub", "out.yml")
	if err := WriteConfigAs(out); err != nil {
		t.Fatalf("WriteConfigAs() error = %v", err)
	}
	// Read it back into a fresh store and verify merged values persisted.
	Reset()
	SetConfigFile(out)
	if err := ReadInConfig(); err != nil {
		t.Fatalf("ReadInConfig() after write error = %v", err)
	}
	if got := GetString("client.name"); got != "search" {
		t.Errorf("round-trip client.name = %q, want search", got)
	}
	if got := GetInt("client.port"); got != 8080 {
		t.Errorf("round-trip client.port = %d, want 8080", got)
	}
	if got := GetInt("client.timeout"); got != 30 {
		t.Errorf("round-trip client.timeout = %d, want 30", got)
	}
}

func TestExternalConfigPathsAreReadOnly(t *testing.T) {
	reset(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", home)
	t.Setenv("LOCALAPPDATA", home)
	external := filepath.Join(home, "external", "cli.yml")
	if err := os.MkdirAll(filepath.Dir(external), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(external, []byte("preserve: me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	SetConfigFile(external)
	if err := WriteConfigAs(external); err == nil {
		t.Fatal("WriteConfigAs() allowed writing an external --config file")
	}
	if _, err := CreateConfigIfMissing(filepath.Join(home, "missing", "cli.yml")); err == nil {
		t.Fatal("CreateConfigIfMissing() created an external config path")
	}
	contents, err := os.ReadFile(external)
	if err != nil || string(contents) != "preserve: me\n" {
		t.Fatalf("external config changed: contents=%q err=%v", contents, err)
	}
}

func setTemporaryConfigHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", home)
	t.Setenv("LOCALAPPDATA", home)
	dir, err := clientpath.ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestResetClearsState(t *testing.T) {
	reset(t)
	SetCLIConfigValue("k", "v")
	SetConfigFile("/tmp/x.yml")
	AddConfigPath("/tmp")
	SetConfigName("x")
	Reset()
	if IsSet("k") {
		t.Error("Reset should clear set keys")
	}
	if GetString("k") != "" {
		t.Error("Reset should clear values")
	}
}
