package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateRuntimeDirectoryEnvironmentPaths(t *testing.T) {
	originalCache, originalPID := flagCache, flagPID
	flagCache, flagPID = "", ""
	t.Cleanup(func() { flagCache, flagPID = originalCache, originalPID })
	t.Setenv("CACHE_DIR", "relative/store")
	t.Setenv("PID_FILE", "relative/scourli.pid")

	if err := validateCLIPathOverrides(); err != nil {
		t.Fatalf("validateCLIPathOverrides() error = %v", err)
	}
	cacheDir, err := filepath.Abs("relative/store")
	if err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("CACHE_DIR"); got != cacheDir {
		t.Errorf("CACHE_DIR = %q, want %q", got, cacheDir)
	}
	pidFile, err := filepath.Abs("relative/scourli.pid")
	if err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("PID_FILE"); got != pidFile {
		t.Errorf("PID_FILE = %q, want %q", got, pidFile)
	}
}

func TestValidateRuntimeDirectoryEnvironmentIgnoresTraversal(t *testing.T) {
	originalCache, originalPID := flagCache, flagPID
	flagCache, flagPID = "", ""
	t.Cleanup(func() { flagCache, flagPID = originalCache, originalPID })
	t.Setenv("CACHE_DIR", "../outside")
	t.Setenv("PID_FILE", "")

	if err := validateCLIPathOverrides(); err != nil {
		t.Fatalf("validateCLIPathOverrides() error = %v, want invalid environment path ignored", err)
	}
	if value := os.Getenv("CACHE_DIR"); value != "" {
		t.Fatalf("invalid CACHE_DIR remains set to %q", value)
	}
}
