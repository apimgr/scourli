package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/security"
)

func TestReadBackupInstallationSecretHonorsCanceledContext(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open in-memory database: %v", err)
	}
	defer db.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = readBackupInstallationSecret(ctx, db)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("readBackupInstallationSecret() error = %v, want context.Canceled", err)
	}
}

func TestExtractBackupPGPFilesUsesPrefixedTempFiles(t *testing.T) {
	var archive bytes.Buffer
	gzipWriter := gzip.NewWriter(&archive)
	tarWriter := tar.NewWriter(gzipWriter)
	entries := []struct {
		name, body string
	}{
		{"config/security/" + security.PGPEncryptedPrivateKeyFilename, "private-key"},
		{"config/security/" + security.PGPPublicKeyFilename, "public-key"},
		{"database/server.db", "first-sqlite-data"},
		{"database/server.db", "last-sqlite-data"},
	}
	for _, entry := range entries {
		if err := tarWriter.WriteHeader(&tar.Header{Name: entry.name, Mode: 0o600, Size: int64(len(entry.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tarWriter.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}

	tempRoot := t.TempDir()
	files, err := extractBackupPGPFiles(archive.Bytes(), tempRoot)
	if err != nil {
		t.Fatalf("extractBackupPGPFiles() error = %v", err)
	}
	for label, path := range map[string]string{
		"private key": files.privateKey,
		"public key":  files.publicKey,
		"database":    files.database,
	} {
		if path == "" || filepath.Dir(path) != tempRoot || !strings.HasPrefix(filepath.Base(path), config.InternalName+"-backup-pgp-") {
			t.Errorf("%s temp path = %q, want prefixed file directly under temp root", label, path)
			continue
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s temp file missing: %v", label, err)
		}
	}
	databaseBytes, err := os.ReadFile(files.database)
	if err != nil {
		t.Fatal(err)
	}
	if string(databaseBytes) != "last-sqlite-data" {
		t.Fatalf("selected duplicate database contents = %q, want last archive entry", databaseBytes)
	}
}
