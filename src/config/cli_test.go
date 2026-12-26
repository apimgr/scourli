package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadLeavesFileBackedConfigurationForAppStartup(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: [invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	SetConfigDirOverride("")
	t.Cleanup(func() { SetConfigDirOverride("") })

	cfg, err := Load([]string{"--config", configDir})
	if err != nil {
		t.Fatalf("Load() parsed file-backed configuration before app startup: %v", err)
	}
	if cfg == nil {
		t.Fatal("Load() returned nil configuration")
	}
	if cfg.Server.Title != "Scourli" {
		t.Fatalf("Load() title = %q, want process-only default %q", cfg.Server.Title, "Scourli")
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatalf("Load() modified the server configuration file: %v", err)
	}
}

func TestLoadLocalizesAndWrapsArgumentParseErrors(t *testing.T) {
	t.Setenv("LANG", "en_US.UTF-8")
	previousArgs := os.Args
	os.Args = []string{"search"}
	t.Cleanup(func() { os.Args = previousArgs })
	_, err := Load([]string{"--unknown-option"})
	if err == nil {
		t.Fatal("Load() accepted an unknown command-line option")
	}
	if !strings.HasPrefix(err.Error(), "Invalid command-line arguments:") {
		t.Fatalf("Load() error = %q, want localized parse-error prefix", err)
	}
	var flagErr *processLoadError
	if !errors.As(err, &flagErr) || flagErr.Unwrap() == nil {
		t.Fatalf("Load() error = %T, want processArgsError wrapping parser cause", err)
	}
	if flagErr.UsageHint() == "" || !strings.Contains(flagErr.UsageHint(), "search --help") {
		t.Fatalf("Load() usage hint = %q, want actual binary help hint", flagErr.UsageHint())
	}
}

func TestLoadRejectsUnlistedI2PFlag(t *testing.T) {
	if _, err := Load([]string{"--i2p"}); err == nil {
		t.Fatal("Load() accepted the unsupported --i2p flag")
	}
}

func TestLoadNormalizesBooleanColorFlag(t *testing.T) {
	tests := []struct {
		value string
		want  string
	}{
		{value: "off", want: "off"},
		{value: "false", want: "off"},
		{value: "0", want: "off"},
		{value: "on", want: "on"},
		{value: "true", want: "on"},
		{value: "auto", want: "auto"},
	}
	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			configuration, err := Load([]string{"--color", test.value})
			if err != nil {
				t.Fatalf("Load(--color %s): %v", test.value, err)
			}
			if configuration.Process.Color != test.want {
				t.Fatalf("normalized color = %q, want %q", configuration.Process.Color, test.want)
			}
		})
	}
}

func TestLoadIgnoresUnsafeEnvironmentDirectoryOverrides(t *testing.T) {
	for _, name := range []string{"CONFIG_DIR", "DATA_DIR", "LOG_DIR", "DATABASE_DIR", "BACKUP_DIR", "CACHE_DIR", "PID_FILE"} {
		t.Run(name, func(t *testing.T) {
			for _, other := range []string{"CONFIG_DIR", "DATA_DIR", "LOG_DIR", "DATABASE_DIR", "BACKUP_DIR", "CACHE_DIR", "PID_FILE"} {
				t.Setenv(other, "")
			}
			t.Setenv(name, "../outside")
			if err := applyProcessOptions(ProcessOptions{}); err != nil {
				t.Fatalf("applyProcessOptions() rejected invalid %s instead of ignoring it: %v", name, err)
			}
			if value := os.Getenv(name); value != "" {
				t.Fatalf("invalid %s environment override remains set to %q", name, value)
			}
		})
	}
}
