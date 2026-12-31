package backup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
)

func TestBackupTestTargetsNamedAndDefault(t *testing.T) {
	root := t.TempDir()
	manager := &Manager{
		backupDir: filepath.Join(root, "backups"),
		configDir: filepath.Join(root, "config"),
		dataDir:   filepath.Join(root, "data"),
	}
	if err := os.MkdirAll(manager.configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manager.configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fullName := config.ProjectName + "_backup_2026-12-29.tar.gz"
	fullPath, err := manager.CreateAt(fullName, time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("create full backup: %v", err)
	}
	incrementalName := config.ProjectName + "-daily.tar.gz"
	incrementalPath, err := manager.CreateIncremental(incrementalName)
	if err != nil {
		t.Fatalf("create daily incremental: %v", err)
	}

	named, err := manager.BackupTestTargets(fullName)
	if err != nil {
		t.Fatalf("named targets: %v", err)
	}
	if len(named) != 1 || named[0] != fullPath {
		t.Fatalf("named targets = %v, want only %q", named, fullPath)
	}

	all, err := manager.BackupTestTargets("")
	if err != nil {
		t.Fatalf("default targets: %v", err)
	}
	if len(all) != 2 || all[0] != fullPath || all[1] != incrementalPath {
		t.Fatalf("default targets = %v, want full and daily incremental", all)
	}
}

func TestBackupTestTargetsRejectUnsafeAndMissingNames(t *testing.T) {
	manager := &Manager{backupDir: t.TempDir(), dataDir: t.TempDir()}
	for _, filename := range []string{"../backup.tar.gz", `..\\backup.tar.gz`, "bad\nname.tar.gz"} {
		if _, err := manager.BackupTestTargets(filename); err == nil {
			t.Errorf("BackupTestTargets(%q) unexpectedly succeeded", filename)
		}
	}
	if _, err := manager.BackupTestTargets("missing.tar.gz"); !errors.Is(err, ErrBackupTestFileNotFound) {
		t.Fatalf("missing target error = %v, want ErrBackupTestFileNotFound", err)
	}
}

func TestTestBackupsReportsPasswordMismatch(t *testing.T) {
	root := t.TempDir()
	manager := &Manager{
		backupDir: filepath.Join(root, "backups"),
		configDir: filepath.Join(root, "config"),
		dataDir:   filepath.Join(root, "data"),
		password:  "correct-password",
	}
	if err := os.MkdirAll(manager.configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manager.configDir, "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	filename := config.ProjectName + "_backup_2026-12-30.tar.gz.enc"
	if _, err := manager.CreateEncryptedAt(filename, time.Date(2026, 12, 30, 2, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("create encrypted backup: %v", err)
	}
	results, err := manager.TestBackups(filename, "wrong-password")
	if err != nil {
		t.Fatalf("test backup: %v", err)
	}
	if len(results) != 1 || results[0].Verification == nil || results[0].Verification.AllPassed {
		t.Fatalf("wrong-password result = %#v, want one failed verification", results)
	}
	if len(results[0].Verification.Errors) != 1 || results[0].Verification.Errors[0] != "password_mismatch" {
		t.Fatalf("wrong-password errors = %v, want password_mismatch", results[0].Verification.Errors)
	}
}
