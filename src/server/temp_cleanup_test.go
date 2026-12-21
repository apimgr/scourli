package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
)

func TestCleanupApplicationTempFiles(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	oldPath := filepath.Join(root, config.InternalName+"-old")
	freshPath := filepath.Join(root, config.InternalName+"-fresh")
	unrelatedPath := filepath.Join(root, "operator-old")
	for _, path := range []string{oldPath, freshPath, unrelatedPath} {
		if err := os.WriteFile(path, []byte("temp"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(oldPath, now.Add(-25*time.Hour), now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(unrelatedPath, now.Add(-25*time.Hour), now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	crashedRunDir := filepath.Join(root, config.InternalName+"-client-ui-stale")
	if err := os.Mkdir(crashedRunDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleTokenPath := filepath.Join(crashedRunDir, config.InternalName+"-client-token")
	if err := os.WriteFile(staleTokenPath, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(staleTokenPath, now.Add(-25*time.Hour), now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := cleanupApplicationTempFiles(context.Background(), root, now); err != nil {
		t.Fatalf("cleanupApplicationTempFiles() error = %v", err)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Errorf("old application temp file still exists: %v", err)
	}
	if _, err := os.Stat(staleTokenPath); !os.IsNotExist(err) {
		t.Errorf("stale nested application temp file still exists: %v", err)
	}
	for _, path := range []string{freshPath, unrelatedPath} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("cleanup removed or lost retained file %q: %v", path, err)
		}
	}
}

func TestCleanupApplicationTempFilesDoesNotFollowRootSymlink(t *testing.T) {
	target := t.TempDir()
	oldPath := filepath.Join(target, config.InternalName+"-old")
	if err := os.WriteFile(oldPath, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldPath, time.Now().Add(-25*time.Hour), time.Now().Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "tmp")
	if err := os.Symlink(target, root); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := cleanupApplicationTempFiles(context.Background(), root, time.Now()); err != nil {
		t.Fatalf("cleanupApplicationTempFiles() error = %v", err)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("cleanup followed temporary root symlink: %v", err)
	}
}

func TestCleanupApplicationTempFilesDoesNotFollowAncestorSymlink(t *testing.T) {
	target := t.TempDir()
	root := filepath.Join(target, "tmp")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(root, config.InternalName+"-old")
	if err := os.WriteFile(oldPath, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldPath, time.Now().Add(-25*time.Hour), time.Now().Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	linkParent := filepath.Join(t.TempDir(), "cache")
	if err := os.Symlink(target, linkParent); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := cleanupApplicationTempFiles(context.Background(), filepath.Join(linkParent, "tmp"), time.Now()); err == nil {
		t.Fatal("cleanup accepted a temporary path with a symbolic-link ancestor")
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("cleanup followed temporary path ancestor symlink: %v", err)
	}
}
