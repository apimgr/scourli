package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderConfigWithSourcesMarksLayersAndRedactsSecrets(t *testing.T) {
	t.Setenv("PORT", "")
	t.Setenv("LISTEN", "")
	t.Setenv("MODE", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	contents := "server:\n  token: adm_0123456789ABCDEFGHIJKLMNOPQRSTUV\nbranding:\n  title: Sourced title\ndb:\n  url: 'libsql://alice:db-password@db.example.test/search?authToken=query-secret'\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	output, err := RenderConfigWithSources(cfg, ProcessOptions{})
	if err != nil {
		t.Fatalf("RenderConfigWithSources() error = %v", err)
	}
	text := string(output)
	for _, expected := range []string{"Sourced title", "source: server.yml", "source: default", "********"} {
		if !strings.Contains(text, expected) {
			t.Errorf("sourced configuration does not contain %q: %s", expected, text)
		}
	}
	for _, secret := range []string{"adm_0123456789ABCDEFGHIJKLMNOPQRSTUV", "db-password", "query-secret"} {
		if strings.Contains(text, secret) {
			t.Errorf("sourced configuration exposed secret %q", secret)
		}
	}
}

func TestRenderConfigWithSourcesNamesWinningDropIn(t *testing.T) {
	t.Setenv("PORT", "")
	t.Setenv("LISTEN", "")
	t.Setenv("MODE", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("branding:\n  title: Base title\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropInDir, "10-title.yml"), []byte("branding:\n  title: Drop-in title\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	output, err := RenderConfigWithSources(cfg, ProcessOptions{})
	if err != nil {
		t.Fatalf("RenderConfigWithSources() error = %v", err)
	}
	text := string(output)
	if !strings.Contains(text, "Drop-in title") || !strings.Contains(text, "source: drop-in: 10-title.yml") {
		t.Fatalf("sourced configuration omitted the winning drop-in: %s", text)
	}
	if strings.Contains(text, "Base title") {
		t.Fatalf("sourced configuration included the shadowed value: %s", text)
	}
}

func TestRenderConfigWithSourcesDistinguishesRuntimeLayers(t *testing.T) {
	for _, test := range []struct {
		name    string
		port    string
		options ProcessOptions
		want    string
	}{
		{name: "environment", port: "64081", want: "source: environment"},
		{name: "flag", port: "64082", options: ProcessOptions{Port: "64082"}, want: "source: flag"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("PORT", test.port)
			t.Setenv("LISTEN", "")
			t.Setenv("MODE", "")
			path := filepath.Join(t.TempDir(), "server.yml")
			if err := os.WriteFile(path, []byte("server: {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadServerConfigFromFile(path)
			if err != nil {
				t.Fatalf("LoadServerConfigFromFile() error = %v", err)
			}
			output, err := RenderConfigWithSources(cfg, test.options)
			if err != nil {
				t.Fatalf("RenderConfigWithSources() error = %v", err)
			}
			if !strings.Contains(string(output), test.want) {
				t.Fatalf("sourced configuration does not contain %q: %s", test.want, output)
			}
		})
	}
}

func TestRenderConfigWithSourcesAppliesCommandLineOverrides(t *testing.T) {
	t.Setenv("PORT", "64081")
	t.Setenv("LISTEN", "")
	t.Setenv("MODE", "")
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: 64080\n  mode: production\n  baseurl: /\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadServerConfigFromFile(path)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	options := ProcessOptions{Port: "64082", Mode: "debug", BaseURL: "/proxy"}
	output, err := RenderConfigWithSources(cfg, options)
	if err != nil {
		t.Fatalf("RenderConfigWithSources() error = %v", err)
	}
	text := string(output)
	for _, expected := range []string{"port: 64082", "source: flag", "mode: debug", "baseurl: /proxy"} {
		if !strings.Contains(text, expected) {
			t.Errorf("sourced configuration does not contain %q: %s", expected, text)
		}
	}
}
