package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSymlinkedConfigLoadsWithoutReplacingTarget(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "server.yml")
	target := filepath.Join(root, "external.yml")
	content := []byte("server:\n  port: 64581\n  unknown_setting: ignored\n")
	if err := os.WriteFile(target, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, configPath); err != nil {
		t.Skipf("create config symlink: %v", err)
	}

	cfg, err := LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile(): %v", err)
	}
	if cfg.Server.Port != 64581 {
		t.Fatalf("server.port = %d, want 64581", cfg.Server.Port)
	}
	cfg.Server.Port = 64582
	if err := cfg.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("SaveServerConfigToFile(): %v", err)
	}
	if info, err := os.Lstat(configPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("config link after save = %v, %v; want symlink", info, err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(content) {
		t.Fatalf("symlink target after save = %q, %v; want original content", got, err)
	}
}

func TestCredentialExtractionSkipsSymlinkedSecretsFile(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "server.yml")
	secretPath := filepath.Join(root, "secrets.yml")
	secretTarget := filepath.Join(root, "external-secrets.yml")
	configContent := []byte("server:\n  operator_token: configured-token\n")
	secretContent := []byte("server:\n  operator_token: linked-token\n")
	if err := os.WriteFile(configPath, configContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretTarget, secretContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretTarget, secretPath); err != nil {
		t.Skipf("create secrets symlink: %v", err)
	}

	moved, err := extractCredentialsFromFiles(configPath)
	if err != nil || moved {
		t.Fatalf("extractCredentialsFromFiles() = %t, %v; want no change", moved, err)
	}
	for path, want := range map[string][]byte{configPath: configContent, secretTarget: secretContent} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(want) {
			t.Errorf("%s = %q, %v; want original content", path, got, err)
		}
	}
	if info, err := os.Lstat(secretPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("secrets link after extraction = %v, %v; want symlink", info, err)
	}
}
