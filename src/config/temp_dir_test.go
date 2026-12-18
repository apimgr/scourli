package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureTempDirCreatesPrivateDirectory(t *testing.T) {
	cacheDir := t.TempDir()
	SetCacheDirOverride(cacheDir)
	t.Cleanup(func() { SetCacheDirOverride("") })

	dir, err := EnsureTempDir()
	if err != nil {
		t.Fatalf("EnsureTempDir() error = %v", err)
	}
	if want := filepath.Join(cacheDir, "tmp"); dir != want {
		t.Fatalf("EnsureTempDir() = %q, want %q", dir, want)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("temporary directory mode = %04o, want 0700", got)
	}
}

func TestEnsureTempDirRejectsSymlink(t *testing.T) {
	cacheDir := t.TempDir()
	target := t.TempDir()
	dir := filepath.Join(cacheDir, "tmp")
	if err := os.Symlink(target, dir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	SetCacheDirOverride(cacheDir)
	t.Cleanup(func() { SetCacheDirOverride("") })
	if _, err := EnsureTempDir(); err == nil {
		t.Fatal("EnsureTempDir() followed a symbolic link")
	}
}
