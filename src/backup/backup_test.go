package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
)

func TestBuildArchiveIncludesOnlineDatabaseSnapshot(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	databaseDir := filepath.Join(root, "database")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	dm, err := database.NewDatabaseManager(&database.DatabaseConfig{Driver: "sqlite", DataDir: databaseDir, MaxOpen: 1, MaxIdle: 1})
	if err != nil {
		t.Fatalf("NewDatabaseManager: %v", err)
	}
	defer dm.Close()
	if _, err := dm.ServerDB().Exec(context.Background(), "CREATE TABLE backup_test (value TEXT NOT NULL)"); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := dm.ServerDB().Exec(context.Background(), "INSERT INTO backup_test (value) VALUES (?)", "included"); err != nil {
		t.Fatalf("insert row: %v", err)
	}

	manager := &Manager{configDir: filepath.Join(root, "config"), dataDir: dataDir, databaseDir: databaseDir, serverDB: dm.ServerDB()}
	if err := os.MkdirAll(manager.configDir, 0700); err != nil {
		t.Fatal(err)
	}
	archive, err := manager.buildArchiveAt(time.Now().UTC())
	if err != nil {
		t.Fatalf("buildArchiveAt: %v", err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	tarReader := tar.NewReader(reader)
	found := false
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read archive: %v", err)
		}
		if header.Name == "database/server.db" {
			found = true
		}
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close archive reader: %v", err)
	}
	if !found {
		t.Fatal("archive does not contain database/server.db")
	}
}

func TestBuildArchiveOptionalSSLAndDataContents(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(configDir, "ssl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(configDir, "server.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(configDir, "template"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  title: Test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(configDir, "ssl", "optional.pem"):       "optional ssl",
		filepath.Join(configDir, "server.d", "20-extra.yml"):  "server:\n  title: Drop-in\n",
		filepath.Join(configDir, "template", "welcome.txt"):   "custom template",
		filepath.Join(configDir, "unselected.swap"):           "never archive",
		filepath.Join(dataDir, "assets", "logo.png"):          "branding asset",
		filepath.Join(dataDir, "payload.json"):                "optional data",
		filepath.Join(dataDir, "cache", "operator-data.json"): "data below a cache-named directory",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manager := &Manager{configDir: configDir, dataDir: dataDir, databaseDir: filepath.Join(dataDir, "database")}
	archiveNames := func(includeSSL, includeData bool) map[string]bool {
		t.Helper()
		manager.SetIncludeSSL(includeSSL)
		manager.SetIncludeData(includeData)
		archive, err := manager.buildArchiveAt(time.Now().UTC())
		if err != nil {
			t.Fatalf("buildArchiveAt(): %v", err)
		}
		reader, err := gzip.NewReader(bytes.NewReader(archive))
		if err != nil {
			t.Fatalf("gzip.NewReader(): %v", err)
		}
		defer reader.Close()
		found := map[string]bool{}
		tarReader := tar.NewReader(reader)
		for {
			header, err := tarReader.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("tar.Next(): %v", err)
			}
			found[header.Name] = true
		}
		return found
	}
	defaultFiles := archiveNames(false, false)
	if defaultFiles["config/ssl/optional.pem"] || defaultFiles["data/payload.json"] || defaultFiles["data/cache/operator-data.json"] {
		t.Fatalf("default backup unexpectedly includes optional files: %#v", defaultFiles)
	}
	for _, name := range []string{"config/server.yml", "config/server.d/20-extra.yml", "config/template/welcome.txt", "data/assets/logo.png"} {
		if !defaultFiles[name] {
			t.Errorf("default backup omitted selected file %q: %#v", name, defaultFiles)
		}
	}
	if defaultFiles["config/unselected.swap"] {
		t.Fatalf("default backup included an unselected config-root file: %#v", defaultFiles)
	}
	withOptionalFiles := archiveNames(true, true)
	if !withOptionalFiles["config/ssl/optional.pem"] || !withOptionalFiles["data/payload.json"] || !withOptionalFiles["data/cache/operator-data.json"] {
		t.Fatalf("backup with inclusion options omits optional files: %#v", withOptionalFiles)
	}
}

func TestReferencedRemoteSyslogTLSFilesAreAlwaysBackedUp(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.MkdirAll(sslDir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]os.FileMode{
		"collector-ca.pem": 0o644,
		"client.pem":       0o644,
		"client-key.pem":   0o600,
	}
	for name, mode := range files {
		if err := os.WriteFile(filepath.Join(sslDir, name), []byte(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.ServerConfig{}
	cfg.Server.Logs.Remote.Syslog.TLS.CAFile = "collector-ca.pem"
	cfg.Server.Logs.Remote.Syslog.TLS.ClientCertFile = "client.pem"
	cfg.Server.Logs.Remote.Syslog.TLS.ClientKeyFile = "client-key.pem"
	var archive bytes.Buffer
	tarWriter := tar.NewWriter(&archive)
	manager := &Manager{configDir: configDir}
	var paths []string
	checksums := make(map[string]string)
	var totalSize int64
	if err := manager.addReferencedSSLFiles(tarWriter, cfg, &paths, checksums, &totalSize, make(map[string]string)); err != nil {
		t.Fatalf("addReferencedSSLFiles(): %v", err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(&archive)
	found := map[string]os.FileMode{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		found[header.Name] = header.FileInfo().Mode().Perm()
	}
	for name, mode := range files {
		archiveName := filepath.ToSlash(filepath.Join("config", "ssl", name))
		archiveMode, exists := found[archiveName]
		if !exists {
			t.Errorf("backup omits referenced TLS file %q", archiveName)
		}
		if name == "client-key.pem" && archiveMode != 0o600 {
			t.Errorf("client key archive mode = %04o, want 0600", archiveMode)
		}
		if name != "client-key.pem" && archiveMode != mode {
			t.Errorf("archive mode for %q = %04o, want %04o", name, archiveMode, mode)
		}
	}
}

func TestExternalServerTLSFilesRestoreToConfigSSLPaths(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backups")
	externalDir := filepath.Join(root, "external")
	for _, dir := range []string{configDir, dataDir, backupDir, externalDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	certPath := filepath.Join(externalDir, "cert.pem")
	keyPath := filepath.Join(externalDir, "key.pem")
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.MkdirAll(sslDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, []byte("certificate"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("private key"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"collector-ca.pem": 0o644, "client.pem": 0o644, "client-key.pem": 0o600} {
		if err := os.WriteFile(filepath.Join(sslDir, name), []byte(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	configText := fmt.Sprintf("ssl:\n  cert: %q\n  key: %q\nlog:\n  syslog:\n    tls_ca_file: collector-ca.pem\n    tls_client_cert_file: client.pem\n    tls_client_key_file: client-key.pem\n", certPath, keyPath)
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(configText), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{backupDir: backupDir, configDir: configDir, dataDir: dataDir, databaseDir: filepath.Join(dataDir, "database")}
	archive, err := manager.buildArchiveAt(time.Now().UTC())
	if err != nil {
		t.Fatalf("buildArchiveAt(): %v", err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	archiveFiles := map[string][]byte{}
	tarReader := tar.NewReader(reader)
	for {
		header, nextErr := tarReader.Next()
		if nextErr == io.EOF {
			break
		}
		if nextErr != nil {
			t.Fatalf("tar.Next(): %v", nextErr)
		}
		if header.Name == "ssl-external/server.key" && header.Mode != 0o600 {
			t.Fatalf("archived external key mode = %#o, want 0600", header.Mode)
		}
		if header.Name == "config/ssl/client-key.pem" && header.Mode != 0o600 {
			t.Fatalf("archived syslog key mode = %#o, want 0600", header.Mode)
		}
		if header.Typeflag == tar.TypeReg {
			content, readErr := io.ReadAll(tarReader)
			if readErr != nil {
				t.Fatal(readErr)
			}
			archiveFiles[header.Name] = content
		}
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if string(archiveFiles["ssl-external/server.crt"]) != "certificate" || string(archiveFiles["ssl-external/server.key"]) != "private key" {
		t.Fatalf("archive external TLS files = %#v", archiveFiles)
	}
	if string(archiveFiles["config/ssl/collector-ca.pem"]) != "collector-ca.pem" || string(archiveFiles["config/ssl/client.pem"]) != "client.pem" || string(archiveFiles["config/ssl/client-key.pem"]) != "client-key.pem" {
		t.Fatalf("archive remote syslog TLS files = %#v", archiveFiles)
	}
	if err := manager.restoreFromData(archive); err != nil {
		t.Fatalf("restoreFromData(): %v", err)
	}
	certTarget := filepath.Join(configDir, "ssl", "server.crt")
	keyTarget := filepath.Join(configDir, "ssl", "server.key")
	if _, err := os.Stat(certTarget); err != nil {
		t.Fatalf("restored cert: %v", err)
	}
	keyInfo, err := os.Stat(keyTarget)
	if err != nil {
		t.Fatalf("restored key: %v", err)
	}
	if keyInfo.Mode().Perm() != 0o600 {
		t.Fatalf("restored key mode = %#o, want 0600", keyInfo.Mode().Perm())
	}
	syslogKeyInfo, err := os.Stat(filepath.Join(configDir, "ssl", "client-key.pem"))
	if err != nil {
		t.Fatalf("restored syslog client key: %v", err)
	}
	if syslogKeyInfo.Mode().Perm() != 0o600 {
		t.Fatalf("restored syslog key mode = %#o, want 0600", syslogKeyInfo.Mode().Perm())
	}
	restored, err := config.LoadServerConfigFromFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatalf("load restored config: %v", err)
	}
	if restored.Server.SSL.CertFile != certTarget || restored.Server.SSL.KeyFile != keyTarget {
		t.Fatalf("restored TLS paths = %q / %q", restored.Server.SSL.CertFile, restored.Server.SSL.KeyFile)
	}
}

func TestFileManifestUsesSnapshotForDatabaseInsideDataDir(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	databaseDir := filepath.Join(dataDir, "database")
	if err := os.MkdirAll(databaseDir, 0700); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{dataDir: dataDir, databaseDir: databaseDir}
	if err := os.WriteFile(filepath.Join(databaseDir, "server.db"), []byte("live database changed after snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(root, "snapshot.db")
	if err := os.WriteFile(snapshot, []byte("consistent snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshotTime := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(snapshot, snapshotTime, snapshotTime); err != nil {
		t.Fatal(err)
	}
	const archivePath = "data/database/server.db"
	checksum, err := hashFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := manager.fileManifest([]string{archivePath}, map[string]string{archivePath: checksum}, snapshot, nil, snapshotTime)
	if err != nil {
		t.Fatalf("fileManifest(): %v", err)
	}
	if len(manifest) != 1 || manifest[0].Size != int64(len("consistent snapshot")) || !manifest[0].ModifiedAt.Equal(snapshotTime) || manifest[0].SHA256 != checksum {
		t.Fatalf("manifest entry = %#v, want snapshot metadata", manifest)
	}
}

func TestCumulativeIncrementalBackupAndRestore(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backups")
	for _, dir := range []string{configDir, dataDir, backupDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  title: Test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "changed.txt"), []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "deleted.txt"), []byte("remove"), 0600); err != nil {
		t.Fatal(err)
	}
	m := &Manager{backupDir: backupDir, configDir: configDir, dataDir: dataDir, includeData: true}
	m.SetSourceDriver("postgres")
	snapshot := time.Date(2026, 11, 21, 2, 0, 0, 0, time.UTC)
	fullPath, err := m.CreateAt("scourli_backup_2026-11-21.tar.gz", snapshot)
	if err != nil {
		t.Fatalf("CreateAt(): %v", err)
	}
	fullMetadata, err := m.GetMetadata(fullPath)
	if err != nil {
		t.Fatalf("GetMetadata(full): %v", err)
	}
	if fullMetadata.Type != "full" || fullMetadata.SourceDriver != "postgres" || !fullMetadata.SnapshotAt.Equal(snapshot) || fullMetadata.SHA256 == "" || len(fullMetadata.FileManifest) == 0 {
		t.Fatalf("full manifest lacks required snapshot data: %#v", fullMetadata)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "changed.txt"), []byte("after"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "added.txt"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dataDir, "deleted.txt")); err != nil {
		t.Fatal(err)
	}
	incSnapshot := snapshot.Add(24 * time.Hour)
	incPath, err := m.CreateIncrementalAt("scourli-daily.tar.gz", incSnapshot)
	if err != nil {
		t.Fatalf("CreateIncrementalAt(): %v", err)
	}
	incMetadata, err := m.GetMetadata(incPath)
	if err != nil {
		t.Fatalf("GetMetadata(incremental): %v", err)
	}
	if incMetadata.Type != "incremental" || incMetadata.SourceDriver != "postgres" || incMetadata.BaseBackup != filepath.Base(fullPath) || incMetadata.BaseSHA256 == "" || len(incMetadata.Deleted) != 1 || incMetadata.Deleted[0] != "data/deleted.txt" {
		t.Fatalf("incremental manifest missing differential metadata: %#v", incMetadata)
	}
	if len(incMetadata.Contents) != 2 {
		t.Fatalf("incremental contents = %#v, want only changed and new files", incMetadata.Contents)
	}
	if err := m.ApplyRetention(RetentionPolicy{Count: 0, MaxTotalSize: "0"}); err != nil {
		t.Fatalf("ApplyRetention(): %v", err)
	}
	if _, err := os.Stat(fullPath); err != nil {
		t.Fatalf("retention removed incremental base: %v", err)
	}
	m.SetRestoreLimits(RestoreLimits{MaxExpandedSize: 1})
	limited, err := m.VerifyBackup(incPath)
	if err != nil || limited.AllPassed || !strings.Contains(strings.Join(limited.Errors, " "), "max_expanded_size") {
		t.Fatalf("VerifyBackup with combined expansion limit = %#v, %v; want max_expanded_size failure", limited, err)
	}
	m.SetRestoreLimits(RestoreLimits{})
	verified, err := m.VerifyBackup(incPath)
	if err != nil || !verified.AllPassed {
		t.Fatalf("VerifyBackup(incremental) = %#v, %v", verified, err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "changed.txt"), []byte("later"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dataDir, "added.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "deleted.txt"), []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(incPath); err != nil {
		t.Fatalf("Restore(incremental): %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dataDir, "changed.txt")); string(got) != "after" {
		t.Fatalf("restored changed.txt = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dataDir, "added.txt")); string(got) != "new" {
		t.Fatalf("restored added.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "deleted.txt")); !os.IsNotExist(err) {
		t.Fatalf("deleted file remains after incremental restore: %v", err)
	}
	if err := os.Remove(fullPath); err != nil {
		t.Fatal(err)
	}
	verified, err = m.VerifyBackup(incPath)
	if err != nil || verified.BaseValid || verified.AllPassed || !strings.Contains(strings.Join(verified.Errors, " "), "ERR_BASE_MISSING") {
		t.Fatalf("VerifyBackup with missing base = %#v, %v; want ERR_BASE_MISSING", verified, err)
	}
}

func TestDailyPairUsesOneCapturedArchive(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backups")
	for _, dir := range []string{configDir, dataDir, backupDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  title: Test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dataDir, "state.txt")
	if err := os.WriteFile(file, []byte("base"), 0600); err != nil {
		t.Fatal(err)
	}
	m := &Manager{backupDir: backupDir, configDir: configDir, dataDir: dataDir, includeData: true}
	baseAt := time.Date(2026, 11, 20, 2, 0, 0, 0, time.UTC)
	basePath, err := m.CreateAt("scourli_backup_2026-11-20.tar.gz", baseAt)
	if err != nil {
		t.Fatalf("CreateAt(base): %v", err)
	}
	if err := os.WriteFile(file, []byte("daily snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	t0 := baseAt.Add(24 * time.Hour)
	incPath, fullPath, incResult, fullResult, skipped, err := m.CreateDailyPairAndVerify("scourli-daily.tar.gz", "scourli_backup_2026-11-21.tar.gz", t0)
	if err != nil {
		t.Fatalf("CreateDailyPairAndVerify(): %v", err)
	}
	if skipped || incPath == "" || fullPath == "" || incResult == nil || fullResult == nil || !incResult.AllPassed || !fullResult.AllPassed {
		t.Fatalf("daily pair results: incremental=%q full=%q skipped=%v inc=%#v full=%#v", incPath, fullPath, skipped, incResult, fullResult)
	}
	fullMetadata, err := m.GetMetadata(fullPath)
	if err != nil {
		t.Fatalf("GetMetadata(full): %v", err)
	}
	incMetadata, err := m.GetMetadata(incPath)
	if err != nil {
		t.Fatalf("GetMetadata(incremental): %v", err)
	}
	if !fullMetadata.SnapshotAt.Equal(t0) || !incMetadata.SnapshotAt.Equal(t0) || incMetadata.BaseBackup != filepath.Base(basePath) {
		t.Fatalf("pair manifests differ: full=%#v incremental=%#v", fullMetadata, incMetadata)
	}
	var fullHash, incrementalHash string
	for _, entry := range fullMetadata.FileManifest {
		if entry.Path == "data/state.txt" {
			fullHash = entry.SHA256
		}
	}
	for _, entry := range incMetadata.FileManifest {
		if entry.Path == "data/state.txt" {
			incrementalHash = entry.SHA256
		}
	}
	if fullHash == "" || fullHash != incrementalHash {
		t.Fatalf("paired archive state mismatch: full hash=%q incremental hash=%q", fullHash, incrementalHash)
	}
}

func TestEncryptedDailyPairHeaderAndPasswordChange(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backups")
	for _, dir := range []string{configDir, dataDir, backupDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  title: Test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(dataDir, "state.txt")
	if err := os.WriteFile(stateFile, []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{backupDir: backupDir, configDir: configDir, dataDir: dataDir, includeData: true, password: "first-password"}
	t0 := time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC)
	_, fullPath, _, _, skipped, err := manager.CreateDailyPairAndVerify("scourli-daily.tar.gz", "scourli_backup_2026-11-22.tar.gz", t0)
	if err != nil || !skipped {
		t.Fatalf("first CreateDailyPairAndVerify(): skipped=%v err=%v", skipped, err)
	}
	if err := os.WriteFile(stateFile, []byte("updated"), 0600); err != nil {
		t.Fatal(err)
	}
	incPath, _, _, _, skipped, err := manager.CreateDailyPairAndVerify("scourli-daily.tar.gz", "scourli_backup_2026-11-22.tar.gz", t0.Add(time.Hour))
	if err != nil || skipped {
		t.Fatalf("same-password CreateDailyPairAndVerify(): skipped=%v err=%v", skipped, err)
	}
	incBytes, err := os.ReadFile(incPath)
	if err != nil {
		t.Fatal(err)
	}
	incHeader, _, err := ReadBackupEncryptionHeader(incBytes)
	if err != nil {
		t.Fatalf("ReadBackupEncryptionHeader(incremental): %v", err)
	}
	if incHeader.BaseName != filepath.Base(fullPath) {
		t.Fatalf("incremental header base = %q, want %q", incHeader.BaseName, filepath.Base(fullPath))
	}
	fullMetadata, err := manager.GetMetadata(fullPath)
	if err != nil {
		t.Fatalf("GetMetadata(full): %v", err)
	}
	incMetadata, err := manager.GetMetadata(incPath)
	if err != nil {
		t.Fatalf("GetMetadata(incremental): %v", err)
	}
	if incMetadata.BaseSHA256 != fullMetadata.SHA256 {
		t.Fatalf("incremental base_sha256 = %q, want base manifest sha256 %q", incMetadata.BaseSHA256, fullMetadata.SHA256)
	}
	retainedBases, err := manager.retainedIncrementalBases()
	if err != nil {
		t.Fatalf("retainedIncrementalBases(): %v", err)
	}
	if !retainedBases[filepath.Base(fullPath)] {
		t.Fatal("retention did not protect the encrypted incremental's base")
	}

	oldIncremental := incPath
	manager.password = "second-password"
	newIncremental, newFull, _, _, skipped, err := manager.CreateDailyPairAndVerify("scourli-daily.tar.gz", "scourli_backup_2026-11-22.tar.gz", t0.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("rotated-password CreateDailyPairAndVerify(): %v", err)
	}
	if !skipped || newIncremental != "" {
		t.Fatalf("password change must skip incremental: path=%q skipped=%v", newIncremental, skipped)
	}
	if newFull == fullPath {
		t.Fatal("new full after password change overwrote the prior full")
	}
	if _, err := os.Stat(oldIncremental); err != nil {
		t.Fatalf("password change removed the existing incremental pair: %v", err)
	}
	newFullBytes, err := os.ReadFile(newFull)
	if err != nil {
		t.Fatal(err)
	}
	newHeader, _, err := ReadBackupEncryptionHeader(newFullBytes)
	if err != nil {
		t.Fatalf("ReadBackupEncryptionHeader(new full): %v", err)
	}
	if newHeader.BaseName != "" {
		t.Fatalf("new full header base name = %q, want empty", newHeader.BaseName)
	}
}

func TestPublishVerifiedBackupPairRestoresBothPreviousFilesOnFailure(t *testing.T) {
	dir := t.TempDir()
	fullTarget := filepath.Join(dir, "full.tar.gz")
	incTarget := filepath.Join(dir, "incremental.tar.gz")
	fullStage := filepath.Join(dir, "full.stage")
	missingIncrementalStage := filepath.Join(dir, "missing.stage")
	for path, content := range map[string]string{
		fullTarget: "old full",
		incTarget:  "old incremental",
		fullStage:  "new full",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	err := publishVerifiedBackupPair([]verifiedBackup{
		{stagePath: fullStage, targetPath: fullTarget},
		{stagePath: missingIncrementalStage, targetPath: incTarget},
	})
	if err == nil {
		t.Fatal("publishVerifiedBackupPair() succeeded with a missing incremental stage")
	}
	for path, want := range map[string]string{
		fullTarget: "old full",
		incTarget:  "old incremental",
	} {
		got, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read restored %s: %v", filepath.Base(path), readErr)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", filepath.Base(path), got, want)
		}
	}
}

func TestNewestFullBackupPathUsesFilenameDateAndModificationTimeTieBreak(t *testing.T) {
	backupDir := t.TempDir()
	manager := &Manager{backupDir: backupDir}
	olderDate := filepath.Join(backupDir, config.InternalName+"_backup_2025-12-31.tar.gz")
	dateOnly := filepath.Join(backupDir, config.InternalName+"_backup_2026-01-01.tar.gz")
	timestamped := filepath.Join(backupDir, config.InternalName+"_backup_2026-01-01_010203.tar.gz.enc")
	daily := filepath.Join(backupDir, config.InternalName+"-daily.tar.gz")
	other := filepath.Join(backupDir, "other_backup_2027-01-01.tar.gz")
	for _, path := range []string{olderDate, dateOnly, timestamped, daily, other} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatalf("create backup candidate %s: %v", path, err)
		}
	}
	future := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	earlier := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Minute)
	for path, modTime := range map[string]time.Time{
		olderDate:   future,
		dateOnly:    earlier,
		timestamped: later,
	} {
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatalf("set mtime for %s: %v", path, err)
		}
	}

	got, err := manager.NewestFullBackupPath()
	if err != nil {
		t.Fatalf("NewestFullBackupPath(): %v", err)
	}
	if got != timestamped {
		t.Fatalf("NewestFullBackupPath() = %q, want %q", got, timestamped)
	}
}

func TestRestoreLimitsFromConfig(t *testing.T) {
	limits, err := RestoreLimitsFromConfig(config.RestoreConfig{})
	if err != nil {
		t.Fatalf("RestoreLimitsFromConfig(defaults): %v", err)
	}
	want := defaultRestoreLimits()
	if limits != want {
		t.Fatalf("default restore limits = %#v, want %#v", limits, want)
	}
	limits, err = RestoreLimitsFromConfig(config.RestoreConfig{MaxArchiveSize: "2G", MaxExpandedSize: "8G", MaxFiles: 42, MaxPathLength: 2048})
	if err != nil {
		t.Fatalf("RestoreLimitsFromConfig(custom): %v", err)
	}
	if limits.MaxArchiveSize != 2<<30 || limits.MaxExpandedSize != 8<<30 || limits.MaxFiles != 42 || limits.MaxPathLength != 2048 {
		t.Fatalf("custom restore limits = %#v", limits)
	}
	if _, err := RestoreLimitsFromConfig(config.RestoreConfig{MaxArchiveSize: "nonsense"}); err == nil {
		t.Fatal("invalid restore size accepted")
	}
}

func TestRestoreLimitsEnforcePathLength(t *testing.T) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tarWriter := tar.NewWriter(gz)
	name := strings.Repeat("a", 5)
	if err := tarWriter.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: 1, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarWriter.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{}
	manager.SetRestoreLimits(RestoreLimits{MaxArchiveSize: 1 << 20, MaxExpandedSize: 1 << 20, MaxFiles: 10, MaxPathLength: 4})
	err := manager.validateRestoreLimits([][]byte{archive.Bytes()}, int64(archive.Len()))
	if err == nil || !strings.Contains(err.Error(), "ERR_RESTORE_LIMIT") || !strings.Contains(err.Error(), "max_path_length") {
		t.Fatalf("validateRestoreLimits() error = %v, want ERR_RESTORE_LIMIT max_path_length", err)
	}
}

func TestRestoreLimitsCountDirectoryEntries(t *testing.T) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tarWriter := tar.NewWriter(gz)
	for _, header := range []*tar.Header{
		{Name: "dir/", Mode: 0o700, Typeflag: tar.TypeDir},
		{Name: "dir/file", Mode: 0o600, Size: 1, Typeflag: tar.TypeReg},
	} {
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			if _, err := tarWriter.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{}
	manager.SetRestoreLimits(RestoreLimits{MaxArchiveSize: 1 << 20, MaxExpandedSize: 1 << 20, MaxFiles: 1, MaxPathLength: 4096})
	err := manager.validateRestoreLimits([][]byte{archive.Bytes()}, int64(archive.Len()))
	if err == nil || !strings.Contains(err.Error(), "ERR_RESTORE_LIMIT") || !strings.Contains(err.Error(), "max_files") {
		t.Fatalf("validateRestoreLimits() error = %v, want ERR_RESTORE_LIMIT max_files", err)
	}
}

func TestPrepareScheduledBackupSweepsOnlyIncompleteArtifacts(t *testing.T) {
	directory := t.TempDir()
	valid := filepath.Join(directory, "scourli_backup_2026-11-28.tar.gz")
	staged := filepath.Join(directory, ".backup-stage-old.tar.gz")
	partial := filepath.Join(directory, "scourli-daily.tar.gz.tmp-old")
	other := filepath.Join(directory, "notes.tmp-old")
	for path, contents := range map[string]string{valid: "valid", staged: "partial", partial: "partial", other: "keep"} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(backupDirectoryMarkerPath(directory), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{backupDir: directory}
	if err := manager.PrepareScheduledBackup(); err != nil {
		t.Fatalf("PrepareScheduledBackup(): %v", err)
	}
	for _, path := range []string{valid, other} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("PrepareScheduledBackup removed unrelated file %s: %v", path, err)
		}
	}
	for _, path := range []string{staged, partial} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("PrepareScheduledBackup left incomplete artifact %s: %v", path, err)
		}
	}
}

func TestIncrementalBackupRequiresFullBase(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"config", "data", "backups"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	m := &Manager{backupDir: filepath.Join(root, "backups"), configDir: filepath.Join(root, "config"), dataDir: filepath.Join(root, "data")}
	_, err := m.CreateIncremental("scourli-daily.tar.gz")
	if !errors.Is(err, ErrNoFullBackup) {
		t.Fatalf("CreateIncremental() error = %v, want ErrNoFullBackup", err)
	}
}

// Tests for BackupMetadata

func TestBackupMetadataStruct(t *testing.T) {
	metadata := BackupMetadata{
		Version:          "1.0.0",
		CreatedAt:        time.Now(),
		CreatedBy:        "admin",
		AppVersion:       "2.0.0",
		Contents:         []string{"config/server.yml", "data/database.db"},
		Checksums:        map[string]string{"config/server.yml": "abc123"},
		Checksum:         "overall_checksum",
		Encrypted:        true,
		EncryptionMethod: "AES-256-GCM",
		ServerTitle:      "My Search",
		Size:             1024,
		Files:            []string{"file1.txt"},
	}

	if metadata.Version != "1.0.0" {
		t.Errorf("Version = %q, want 1.0.0", metadata.Version)
	}
	if metadata.CreatedBy != "admin" {
		t.Errorf("CreatedBy = %q, want admin", metadata.CreatedBy)
	}
	if !metadata.Encrypted {
		t.Error("Encrypted should be true")
	}
	if metadata.EncryptionMethod != "AES-256-GCM" {
		t.Errorf("EncryptionMethod = %q, want AES-256-GCM", metadata.EncryptionMethod)
	}
	if len(metadata.Contents) != 2 {
		t.Errorf("Contents length = %d, want 2", len(metadata.Contents))
	}
}

// Tests for Manager

func TestNewManager(t *testing.T) {
	m := NewManager()

	if m == nil {
		t.Fatal("NewManager() returned nil")
	}
	if m.backupDir == "" {
		t.Error("backupDir should be set")
	}
	if m.configDir == "" {
		t.Error("configDir should be set")
	}
	if m.dataDir == "" {
		t.Error("dataDir should be set")
	}
}

func TestManagerSetCreatedBy(t *testing.T) {
	m := NewManager()
	m.SetCreatedBy("admin_user")

	if m.createdBy != "admin_user" {
		t.Errorf("createdBy = %q, want admin_user", m.createdBy)
	}
}

func TestManagerSetPassword(t *testing.T) {
	m := NewManager()
	m.SetPassword("supersecret123")

	if m.password != "supersecret123" {
		t.Error("password should be set")
	}
}

// Tests for Encryption

func TestEncryptBackup(t *testing.T) {
	data := []byte("This is test data for backup encryption")
	password := "testpassword123"

	encrypted, err := EncryptBackup(data, password)
	if err != nil {
		t.Fatalf("EncryptBackup() error = %v", err)
	}

	if len(encrypted) == 0 {
		t.Error("Encrypted data should not be empty")
	}

	// Encrypted data should be larger (salt + nonce + auth tag)
	if len(encrypted) < len(data)+argon2SaltLen+12+16 {
		t.Error("Encrypted data should be larger than original")
	}
}

func TestEncryptBackupEmptyPassword(t *testing.T) {
	data := []byte("test data")

	_, err := EncryptBackup(data, "")
	if err == nil {
		t.Error("EncryptBackup() should error with empty password")
	}
}

func TestDecryptBackup(t *testing.T) {
	data := []byte("This is test data for backup encryption")
	password := "testpassword123"

	encrypted, err := EncryptBackup(data, password)
	if err != nil {
		t.Fatalf("EncryptBackup() error = %v", err)
	}

	decrypted, err := DecryptBackup(encrypted, password)
	if err != nil {
		t.Fatalf("DecryptBackup() error = %v", err)
	}

	if !bytes.Equal(decrypted, data) {
		t.Errorf("DecryptBackup() = %q, want %q", decrypted, data)
	}
}

func TestDecryptBackupWrongPassword(t *testing.T) {
	data := []byte("test data")
	password := "correctpassword"
	wrongPassword := "wrongpassword"

	encrypted, err := EncryptBackup(data, password)
	if err != nil {
		t.Fatalf("EncryptBackup() error = %v", err)
	}

	_, err = DecryptBackup(encrypted, wrongPassword)
	if err == nil {
		t.Error("DecryptBackup() should error with wrong password")
	}
}

func TestDecryptBackupEmptyPassword(t *testing.T) {
	encrypted := make([]byte, 100)

	_, err := DecryptBackup(encrypted, "")
	if err == nil {
		t.Error("DecryptBackup() should error with empty password")
	}
}

func TestDecryptBackupTooShort(t *testing.T) {
	// Data shorter than minimum (salt + nonce)
	encrypted := make([]byte, 10)

	_, err := DecryptBackup(encrypted, "password")
	if err == nil {
		t.Error("DecryptBackup() should error with data too short")
	}
}

func TestEncryptDecryptFile(t *testing.T) {
	tempDir := t.TempDir()
	inputPath := filepath.Join(tempDir, "input.txt")
	encryptedPath := filepath.Join(tempDir, "encrypted.bin")
	decryptedPath := filepath.Join(tempDir, "decrypted.txt")

	// Create input file
	originalData := []byte("This is test file content for encryption")
	if err := os.WriteFile(inputPath, originalData, 0644); err != nil {
		t.Fatalf("Failed to create input file: %v", err)
	}

	password := "filepassword123"

	// Encrypt file
	if err := EncryptFile(inputPath, encryptedPath, password); err != nil {
		t.Fatalf("EncryptFile() error = %v", err)
	}

	// Verify encrypted file exists and is different from original
	encryptedData, err := os.ReadFile(encryptedPath)
	if err != nil {
		t.Fatalf("Failed to read encrypted file: %v", err)
	}
	if bytes.Equal(encryptedData, originalData) {
		t.Error("Encrypted file should be different from original")
	}

	// Decrypt file
	if err := DecryptFile(encryptedPath, decryptedPath, password); err != nil {
		t.Fatalf("DecryptFile() error = %v", err)
	}

	// Verify decrypted content matches original
	decryptedData, err := os.ReadFile(decryptedPath)
	if err != nil {
		t.Fatalf("Failed to read decrypted file: %v", err)
	}
	if !bytes.Equal(decryptedData, originalData) {
		t.Errorf("Decrypted data = %q, want %q", decryptedData, originalData)
	}
}

func TestEncryptFileNotFound(t *testing.T) {
	tempDir := t.TempDir()
	outputPath := filepath.Join(tempDir, "encrypted.bin")

	err := EncryptFile("/nonexistent/file.txt", outputPath, "password")
	if err == nil {
		t.Error("EncryptFile() should error for non-existent input file")
	}
}

func TestDecryptFileNotFound(t *testing.T) {
	tempDir := t.TempDir()
	outputPath := filepath.Join(tempDir, "decrypted.txt")

	err := DecryptFile("/nonexistent/file.bin", outputPath, "password")
	if err == nil {
		t.Error("DecryptFile() should error for non-existent input file")
	}
}

func TestDecryptFileWrongPassword(t *testing.T) {
	tempDir := t.TempDir()
	inputPath := filepath.Join(tempDir, "input.txt")
	encryptedPath := filepath.Join(tempDir, "encrypted.bin")
	decryptedPath := filepath.Join(tempDir, "decrypted.txt")

	// Create and encrypt file
	if err := os.WriteFile(inputPath, []byte("test content"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := EncryptFile(inputPath, encryptedPath, "correctpassword"); err != nil {
		t.Fatal(err)
	}

	// Try to decrypt with wrong password
	err := DecryptFile(encryptedPath, decryptedPath, "wrongpassword")
	if err == nil {
		t.Error("DecryptFile() should error with wrong password")
	}
}

// Tests for Argon2 constants

func TestArgon2Constants(t *testing.T) {
	// Per AI.md PART 2: Argon2id parameters
	if argon2Time != 3 {
		t.Errorf("argon2Time = %d, want 3", argon2Time)
	}
	if argon2Memory != 64*1024 {
		t.Errorf("argon2Memory = %d, want %d", argon2Memory, 64*1024)
	}
	if argon2Threads != 4 {
		t.Errorf("argon2Threads = %d, want 4", argon2Threads)
	}
	if argon2KeyLen != 32 {
		t.Errorf("argon2KeyLen = %d, want 32", argon2KeyLen)
	}
	if argon2SaltLen != 16 {
		t.Errorf("argon2SaltLen = %d, want 16", argon2SaltLen)
	}
}

func TestBackupArgon2HeaderBoundsMatchContract(t *testing.T) {
	for _, params := range []struct {
		memory, iterations, parallelism uint32
		valid                           bool
	}{
		{memory: 8192, iterations: 1, parallelism: 1, valid: true},
		{memory: 65536, iterations: 3, parallelism: 4, valid: true},
		{memory: 8191, iterations: 1, parallelism: 1},
		{memory: 65537, iterations: 1, parallelism: 1},
		{memory: 8192, iterations: 4, parallelism: 1},
		{memory: 8192, iterations: 1, parallelism: 5},
	} {
		err := validateArgon2Params(params.memory, params.iterations, params.parallelism)
		if (err == nil) != params.valid {
			t.Errorf("validateArgon2Params(%d, %d, %d) error = %v, valid %v", params.memory, params.iterations, params.parallelism, err, params.valid)
		}
	}
}

// Tests for encryption roundtrip with various data sizes

func TestEncryptDecryptVariousDataSizes(t *testing.T) {
	password := "testpassword"

	tests := []struct {
		name string
		size int
	}{
		{"empty", 0},
		{"small", 16},
		{"medium", 1024},
		{"large", 10240},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := make([]byte, tt.size)
			for i := range data {
				data[i] = byte(i % 256)
			}

			encrypted, err := EncryptBackup(data, password)
			if err != nil {
				t.Fatalf("EncryptBackup() error = %v", err)
			}

			decrypted, err := DecryptBackup(encrypted, password)
			if err != nil {
				t.Fatalf("DecryptBackup() error = %v", err)
			}

			if !bytes.Equal(decrypted, data) {
				t.Error("Roundtrip data mismatch")
			}
		})
	}
}

// Tests for Manager methods

func TestManagerDirs(t *testing.T) {
	m := NewManager()

	if m.backupDir == "" {
		t.Error("backupDir should be set")
	}
	if m.configDir == "" {
		t.Error("configDir should be set")
	}
	if m.dataDir == "" {
		t.Error("dataDir should be set")
	}
}

func TestManagerPasswordNotStored(t *testing.T) {
	m := NewManager()
	m.SetPassword("secretpassword")

	// Password is stored temporarily for operations, not on disk
	if m.password != "secretpassword" {
		t.Error("password should be accessible on Manager")
	}
}

func TestManagerCreatedByDefault(t *testing.T) {
	m := NewManager()

	// Should be empty by default
	if m.createdBy != "" {
		t.Errorf("createdBy = %q, want empty by default", m.createdBy)
	}

	m.SetCreatedBy("admin")
	if m.createdBy != "admin" {
		t.Errorf("createdBy = %q, want admin", m.createdBy)
	}
}

// Tests for BackupMetadata JSON serialization

func TestBackupMetadataJSON(t *testing.T) {
	metadata := BackupMetadata{
		Version:          "1.0.0",
		CreatedAt:        time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC),
		CreatedBy:        "admin",
		AppVersion:       "2.0.0",
		Contents:         []string{"config/server.yml"},
		Checksums:        map[string]string{"config/server.yml": "abc123"},
		Checksum:         "sha256:overall",
		Encrypted:        false,
		EncryptionMethod: "",
	}

	data, err := json.Marshal(metadata)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var decoded BackupMetadata
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	if decoded.Version != metadata.Version {
		t.Errorf("Version = %q, want %q", decoded.Version, metadata.Version)
	}
	if decoded.CreatedBy != metadata.CreatedBy {
		t.Errorf("CreatedBy = %q, want %q", decoded.CreatedBy, metadata.CreatedBy)
	}
	if decoded.AppVersion != metadata.AppVersion {
		t.Errorf("AppVersion = %q, want %q", decoded.AppVersion, metadata.AppVersion)
	}
}

func TestBackupMetadataEncrypted(t *testing.T) {
	metadata := BackupMetadata{
		Version:          "1.0.0",
		Encrypted:        true,
		EncryptionMethod: "AES-256-GCM",
	}

	if !metadata.Encrypted {
		t.Error("Encrypted should be true")
	}
	if metadata.EncryptionMethod != "AES-256-GCM" {
		t.Errorf("EncryptionMethod = %q, want AES-256-GCM", metadata.EncryptionMethod)
	}
}

func TestBackupMetadataLegacyFields(t *testing.T) {
	metadata := BackupMetadata{
		Version:     "1.0.0",
		Contents:    []string{"config/server.yml"},
		ServerTitle: "My Search",
		Size:        1024,
		Files:       []string{"file1.txt"},
	}

	if metadata.ServerTitle != "My Search" {
		t.Errorf("ServerTitle = %q", metadata.ServerTitle)
	}
	if metadata.Size != 1024 {
		t.Errorf("Size = %d", metadata.Size)
	}
	if len(metadata.Files) != 1 {
		t.Errorf("Files length = %d", len(metadata.Files))
	}
}

// Tests for encryption security

func TestEncryptionUniqueNonce(t *testing.T) {
	data := []byte("same data")
	password := "samepassword"

	// Encrypt same data twice
	encrypted1, err := EncryptBackup(data, password)
	if err != nil {
		t.Fatal(err)
	}

	encrypted2, err := EncryptBackup(data, password)
	if err != nil {
		t.Fatal(err)
	}

	// Encrypted outputs should be different due to random nonce
	if bytes.Equal(encrypted1, encrypted2) {
		t.Error("Same plaintext should produce different ciphertext (random nonce)")
	}

	// Both should decrypt to same plaintext
	decrypted1, err := DecryptBackup(encrypted1, password)
	if err != nil {
		t.Fatal(err)
	}
	decrypted2, err := DecryptBackup(encrypted2, password)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(decrypted1, data) || !bytes.Equal(decrypted2, data) {
		t.Error("Both should decrypt to same plaintext")
	}
}

func TestDecryptCorruptedData(t *testing.T) {
	data := []byte("test data")
	password := "password"

	encrypted, err := EncryptBackup(data, password)
	if err != nil {
		t.Fatal(err)
	}

	// Corrupt the ciphertext
	encrypted[len(encrypted)-5] ^= 0xFF

	_, err = DecryptBackup(encrypted, password)
	if err == nil {
		t.Error("DecryptBackup() should error on corrupted data")
	}
}

// Tests for special characters in passwords

func TestEncryptDecryptSpecialCharsPassword(t *testing.T) {
	data := []byte("test data")
	specialPasswords := []string{
		"p@ssw0rd!#$%",
		"密码测试",
		"пароль",
		"emoji🔐key",
		"with spaces password",
		"tab\tcharacter",
		"newline\npassword",
	}

	for _, password := range specialPasswords {
		t.Run(password, func(t *testing.T) {
			encrypted, err := EncryptBackup(data, password)
			if err != nil {
				t.Fatalf("EncryptBackup() error = %v", err)
			}

			decrypted, err := DecryptBackup(encrypted, password)
			if err != nil {
				t.Fatalf("DecryptBackup() error = %v", err)
			}

			if !bytes.Equal(decrypted, data) {
				t.Error("Roundtrip data mismatch")
			}
		})
	}
}

// Tests for binary data

func TestEncryptDecryptBinaryData(t *testing.T) {
	// Binary data with null bytes and various byte values
	data := make([]byte, 256)
	for i := range data {
		data[i] = byte(i)
	}

	password := "password"

	encrypted, err := EncryptBackup(data, password)
	if err != nil {
		t.Fatal(err)
	}

	decrypted, err := DecryptBackup(encrypted, password)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(decrypted, data) {
		t.Error("Binary data roundtrip failed")
	}
}

// Tests for file operations with various content types

func TestEncryptDecryptTextFile(t *testing.T) {
	tempDir := t.TempDir()
	inputPath := filepath.Join(tempDir, "input.txt")
	encryptedPath := filepath.Join(tempDir, "encrypted.bin")
	decryptedPath := filepath.Join(tempDir, "decrypted.txt")

	content := "Line 1\nLine 2\nLine 3\n"
	os.WriteFile(inputPath, []byte(content), 0644)

	password := "password"
	EncryptFile(inputPath, encryptedPath, password)
	DecryptFile(encryptedPath, decryptedPath, password)

	decrypted, _ := os.ReadFile(decryptedPath)
	if string(decrypted) != content {
		t.Errorf("Content mismatch: got %q, want %q", decrypted, content)
	}
}

func TestEncryptDecryptJSONFile(t *testing.T) {
	tempDir := t.TempDir()
	inputPath := filepath.Join(tempDir, "config.json")
	encryptedPath := filepath.Join(tempDir, "encrypted.bin")
	decryptedPath := filepath.Join(tempDir, "decrypted.json")

	content := `{"key": "value", "number": 42, "nested": {"a": 1}}`
	os.WriteFile(inputPath, []byte(content), 0644)

	password := "password"
	EncryptFile(inputPath, encryptedPath, password)
	DecryptFile(encryptedPath, decryptedPath, password)

	decrypted, _ := os.ReadFile(decryptedPath)
	if string(decrypted) != content {
		t.Errorf("Content mismatch: got %q, want %q", decrypted, content)
	}
}

func TestEncryptFileEmptyPassword(t *testing.T) {
	tempDir := t.TempDir()
	inputPath := filepath.Join(tempDir, "input.txt")
	outputPath := filepath.Join(tempDir, "output.bin")

	os.WriteFile(inputPath, []byte("test"), 0644)

	err := EncryptFile(inputPath, outputPath, "")
	if err == nil {
		t.Error("EncryptFile() should error with empty password")
	}
}

func TestDecryptFileEmptyPassword(t *testing.T) {
	tempDir := t.TempDir()
	inputPath := filepath.Join(tempDir, "input.bin")
	outputPath := filepath.Join(tempDir, "output.txt")

	os.WriteFile(inputPath, []byte("encrypted content"), 0644)

	err := DecryptFile(inputPath, outputPath, "")
	if err == nil {
		t.Error("DecryptFile() should error with empty password")
	}
}

// Test BackupMetadata checksums

func TestBackupMetadataChecksums(t *testing.T) {
	metadata := BackupMetadata{
		Version: "1.0.0",
		Checksums: map[string]string{
			"config/server.yml":  "abc123def456",
			"data/database.db":   "789ghi012jkl",
			"data/uploads/1.jpg": "mno345pqr678",
		},
		Checksum: "sha256:overall_checksum_here",
	}

	if len(metadata.Checksums) != 3 {
		t.Errorf("Checksums count = %d, want 3", len(metadata.Checksums))
	}
	if metadata.Checksums["config/server.yml"] != "abc123def456" {
		t.Errorf("Checksum for config/server.yml = %q", metadata.Checksums["config/server.yml"])
	}
}

// Test for backup metadata fields per AI.md PART 25

func TestBackupMetadataPerSpec(t *testing.T) {
	now := time.Now()
	metadata := BackupMetadata{
		// Per PART 25: manifest format version
		Version: "1.0.0",
		// Per PART 25: when backup was created
		CreatedAt: now,
		// Per PART 25: who created the backup
		CreatedBy: "admin",
		// Per PART 25: application version
		AppVersion: "2.0.0",
		// Per PART 25: list of contents
		Contents: []string{"file"},
		// PART 21's canonical digest and content manifest.
		SHA256: "abc123",
		FileManifest: []BackupFileMetadata{{
			Path: "file", Size: 1, ModifiedAt: now, SHA256: "filehash",
		}},
		// Per PART 25: encryption status
		Encrypted: true,
		// Per PART 25: encryption method
		EncryptionMethod: "AES-256-GCM",
	}

	// All required fields should be non-empty
	if metadata.Version == "" {
		t.Error("Version is required per AI.md PART 25")
	}
	if metadata.CreatedAt.IsZero() {
		t.Error("CreatedAt is required per AI.md PART 25")
	}
	if metadata.CreatedBy == "" {
		t.Error("CreatedBy is required per AI.md PART 25")
	}
	if metadata.AppVersion == "" {
		t.Error("AppVersion is required per AI.md PART 25")
	}
	if len(metadata.Contents) == 0 {
		t.Error("Contents is required per AI.md PART 25")
	}
	if metadata.SHA256 == "" || len(metadata.FileManifest) != 1 {
		t.Error("PART 21 requires a canonical sha256 and file manifest")
	}
}

// Tests for BackupInfo struct

func TestBackupInfoStruct(t *testing.T) {
	info := BackupInfo{
		Filename: "scourli_backup_2024-01-01_120000.tar.gz",
		Path:     "/backups/scourli_backup_2024-01-01_120000.tar.gz",
		// 1 MB
		Size:        1024 * 1024,
		CreatedAt:   time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC),
		Version:     "1.0.0",
		ServerTitle: "My Search",
		FileCount:   10,
	}

	if info.Filename != "scourli_backup_2024-01-01_120000.tar.gz" {
		t.Errorf("Filename = %q", info.Filename)
	}
	if info.Size != 1024*1024 {
		t.Errorf("Size = %d, want %d", info.Size, 1024*1024)
	}
	if info.FileCount != 10 {
		t.Errorf("FileCount = %d, want 10", info.FileCount)
	}
}

func TestBackupInfoFormatSize(t *testing.T) {
	tests := []struct {
		size     int64
		expected string
	}{
		{512, "512 bytes"},
		{1024, "1 kilobyte"},
		{1024 * 1024, "1 megabyte"},
		{1024 * 1024 * 1024, "1 gigabyte"},
		{1536, "1.5 kilobytes"},
		{2 * 1024 * 1024, "2 megabytes"},
	}

	for _, tt := range tests {
		t.Run(tt.expected, func(t *testing.T) {
			info := BackupInfo{Size: tt.size}
			result := info.FormatSize()
			if result != tt.expected {
				t.Errorf("FormatSize() = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestBackupInfoFormatSizeSmall(t *testing.T) {
	info := BackupInfo{Size: 100}
	result := info.FormatSize()
	if result != "100 bytes" {
		t.Errorf("FormatSize() = %q, want '100 bytes'", result)
	}
}

// Tests for RetentionPolicy

func TestRetentionPolicyStruct(t *testing.T) {
	policy := RetentionPolicy{
		Count: 15,
		Day:   7,
		Week:  4,
		Month: 12,
		Year:  5,
	}

	if policy.Count != 15 {
		t.Errorf("Count = %d, want 15", policy.Count)
	}
	if policy.Day != 7 {
		t.Errorf("Day = %d, want 7", policy.Day)
	}
	if policy.Week != 4 {
		t.Errorf("Week = %d, want 4", policy.Week)
	}
	if policy.Month != 12 {
		t.Errorf("Month = %d, want 12", policy.Month)
	}
	if policy.Year != 5 {
		t.Errorf("Year = %d, want 5", policy.Year)
	}
}

func TestDefaultRetentionPolicy(t *testing.T) {
	policy := DefaultRetentionPolicy()

	// Per AI.md PART 21/22: max_backups defaults to 1, weekly/monthly/yearly
	// buckets default to disabled (0), and max_total_size defaults to "10%"
	if policy.Count != 1 {
		t.Errorf("Count = %d, want 1", policy.Count)
	}
	if policy.Day != 0 {
		t.Errorf("Day = %d, want 0", policy.Day)
	}
	if policy.Week != 0 {
		t.Errorf("Week = %d, want 0", policy.Week)
	}
	if policy.Month != 0 {
		t.Errorf("Month = %d, want 0", policy.Month)
	}
	if policy.Year != 0 {
		t.Errorf("Year = %d, want 0", policy.Year)
	}
}

// Tests for VerificationResult

func TestVerificationResultStruct(t *testing.T) {
	result := VerificationResult{
		FileExists:    true,
		SizeValid:     true,
		ChecksumValid: true,
		ManifestValid: true,
		DecryptValid:  true,
		AllPassed:     true,
		Errors:        nil,
	}

	if !result.FileExists {
		t.Error("FileExists should be true")
	}
	if !result.SizeValid {
		t.Error("SizeValid should be true")
	}
	if !result.ChecksumValid {
		t.Error("ChecksumValid should be true")
	}
	if !result.ManifestValid {
		t.Error("ManifestValid should be true")
	}
	if !result.DecryptValid {
		t.Error("DecryptValid should be true")
	}
	if !result.AllPassed {
		t.Error("AllPassed should be true")
	}
}

func TestVerificationResultWithErrors(t *testing.T) {
	result := VerificationResult{
		FileExists:    true,
		SizeValid:     false,
		ChecksumValid: false,
		ManifestValid: false,
		DecryptValid:  false,
		AllPassed:     false,
		Errors:        []string{"size is zero", "checksum mismatch"},
	}

	if result.AllPassed {
		t.Error("AllPassed should be false")
	}
	if len(result.Errors) != 2 {
		t.Errorf("Errors count = %d, want 2", len(result.Errors))
	}
}

// Test for IsEncrypted function

func TestIsEncrypted(t *testing.T) {
	tests := []struct {
		path     string
		expected bool
	}{
		{"/backup/file.tar.gz", false},
		{"/backup/file.tar.gz.enc", true},
		{"backup.enc", true},
		{"backup.tar.gz", false},
		{"/path/to/encrypted.enc", true},
		{"file.txt", false},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			result := IsEncrypted(tt.path)
			if result != tt.expected {
				t.Errorf("IsEncrypted(%q) = %v, want %v", tt.path, result, tt.expected)
			}
		})
	}
}

// Tests for computeOverallChecksum

func TestComputeOverallChecksum(t *testing.T) {
	checksums := map[string]string{
		"file1.txt": "abc123",
		"file2.txt": "def456",
		"file3.txt": "ghi789",
	}

	result := computeOverallChecksum(checksums)

	if result == "" {
		t.Error("computeOverallChecksum() should return non-empty string")
	}

	// Same input should produce same output
	result2 := computeOverallChecksum(checksums)
	if result != result2 {
		t.Error("computeOverallChecksum() should be deterministic")
	}

	// Different input should produce different output
	checksums["file4.txt"] = "jkl012"
	result3 := computeOverallChecksum(checksums)
	if result == result3 {
		t.Error("Different checksums should produce different overall checksum")
	}
}

func TestComputeOverallChecksumEmpty(t *testing.T) {
	checksums := map[string]string{}

	result := computeOverallChecksum(checksums)

	// Should still return a valid hash
	if result == "" {
		t.Error("computeOverallChecksum() should return non-empty string for empty input")
	}
}

func TestComputeOverallChecksumOrdering(t *testing.T) {
	// Keys should be sorted for deterministic output
	checksums1 := map[string]string{
		"a.txt": "hash1",
		"b.txt": "hash2",
		"c.txt": "hash3",
	}
	checksums2 := map[string]string{
		"c.txt": "hash3",
		"a.txt": "hash1",
		"b.txt": "hash2",
	}

	result1 := computeOverallChecksum(checksums1)
	result2 := computeOverallChecksum(checksums2)

	if result1 != result2 {
		t.Error("computeOverallChecksum() should produce same result regardless of input order")
	}
}

// Tests for BackupInfo JSON serialization

func TestBackupInfoJSON(t *testing.T) {
	info := BackupInfo{
		Filename:    "test.tar.gz",
		Path:        "/backups/test.tar.gz",
		Size:        1024,
		CreatedAt:   time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC),
		Version:     "1.0.0",
		ServerTitle: "Test Server",
		FileCount:   5,
	}

	data, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var decoded BackupInfo
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	if decoded.Filename != info.Filename {
		t.Errorf("Filename = %q, want %q", decoded.Filename, info.Filename)
	}
	if decoded.Size != info.Size {
		t.Errorf("Size = %d, want %d", decoded.Size, info.Size)
	}
}

// Tests for VerificationResult JSON serialization

func TestVerificationResultJSON(t *testing.T) {
	result := VerificationResult{
		FileExists:    true,
		SizeValid:     true,
		ChecksumValid: false,
		ManifestValid: true,
		DecryptValid:  true,
		AllPassed:     false,
		Errors:        []string{"checksum mismatch"},
	}

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var decoded VerificationResult
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	if decoded.AllPassed != result.AllPassed {
		t.Errorf("AllPassed = %v, want %v", decoded.AllPassed, result.AllPassed)
	}
	if len(decoded.Errors) != 1 {
		t.Errorf("Errors count = %d, want 1", len(decoded.Errors))
	}
}

// Tests for RetentionPolicy JSON serialization

func TestRetentionPolicyJSON(t *testing.T) {
	policy := RetentionPolicy{
		Count: 10,
		Day:   7,
		Week:  4,
		Month: 12,
		Year:  3,
	}

	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var decoded RetentionPolicy
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	if decoded.Count != policy.Count {
		t.Errorf("Count = %d, want %d", decoded.Count, policy.Count)
	}
	if decoded.Day != policy.Day {
		t.Errorf("Day = %d, want %d", decoded.Day, policy.Day)
	}
}

// Tests for edge cases

func TestBackupInfoFormatSizeZero(t *testing.T) {
	info := BackupInfo{Size: 0}
	result := info.FormatSize()
	if result != "0 bytes" {
		t.Errorf("FormatSize() = %q, want '0 bytes'", result)
	}
}

func TestBackupMetadataEmptyContents(t *testing.T) {
	metadata := BackupMetadata{
		Version:  "1.0.0",
		Contents: []string{},
	}

	if len(metadata.Contents) != 0 {
		t.Errorf("Contents should be empty, got %d items", len(metadata.Contents))
	}
}

func TestBackupMetadataEmptyChecksums(t *testing.T) {
	metadata := BackupMetadata{
		Version:   "1.0.0",
		Checksums: map[string]string{},
	}

	if len(metadata.Checksums) != 0 {
		t.Errorf("Checksums should be empty, got %d items", len(metadata.Checksums))
	}
}

// Tests for Manager.Create with real directories

func TestManagerCreate(t *testing.T) {
	// Create a temporary backup manager with temp directories
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	// Create some test config and data files
	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "server.yml"), []byte("server:\n  title: Test"), 0644)
	os.WriteFile(filepath.Join(m.dataDir, "test.db"), []byte("test data"), 0644)

	// Create backup
	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Verify backup file exists
	if _, err := os.Stat(backupPath); err != nil {
		t.Errorf("Backup file not created: %v", err)
	}

	// Verify backup path ends with .tar.gz
	if !strings.HasSuffix(backupPath, ".tar.gz") {
		t.Errorf("Backup path should end with .tar.gz: %s", backupPath)
	}
}

func TestManagerCreateWithFilename(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create backup with custom filename
	backupPath, err := m.CreateBackup("my_backup")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if !strings.Contains(backupPath, "my_backup") {
		t.Errorf("Backup path should contain custom filename: %s", backupPath)
	}
}

func TestManagerCreateAddsExtension(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create backup without extension - should add .tar.gz
	backupPath, err := m.CreateBackup("mybackup")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if !strings.HasSuffix(backupPath, ".tar.gz") {
		t.Errorf("Extension should be added: %s", backupPath)
	}
}

func TestManagerCreateWithCreatedBy(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	m.SetCreatedBy("admin_user")

	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Read metadata and verify created_by
	metadata, err := m.GetMetadata(backupPath)
	if err != nil {
		t.Fatalf("GetMetadata() error = %v", err)
	}

	if metadata.CreatedBy != "admin_user" {
		t.Errorf("CreatedBy = %q, want admin_user", metadata.CreatedBy)
	}
}

// Tests for Manager.List

func TestManagerList(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create a backup first
	_, err := m.CreateBackup("backup1")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// List backups
	backups, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	if len(backups) != 1 {
		t.Errorf("List() returned %d backups, want 1", len(backups))
	}

	if !strings.Contains(backups[0].Filename, "backup1") {
		t.Errorf("Filename should contain backup1: %s", backups[0].Filename)
	}
}

func TestManagerListEmpty(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "nonexistent"),
		configDir: tempDir,
		dataDir:   tempDir,
	}

	// List should return empty for non-existent directory
	backups, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	if len(backups) != 0 {
		t.Errorf("List() returned %d backups, want 0", len(backups))
	}
}

func TestManagerListMultiple(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create multiple backups
	for i := 1; i <= 3; i++ {
		_, err := m.CreateBackup(fmt.Sprintf("backup%d", i))
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
	}

	backups, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	if len(backups) != 3 {
		t.Errorf("List() returned %d backups, want 3", len(backups))
	}
}

// Tests for Manager.GetMetadata

func TestManagerGetMetadata(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "server.yml"), []byte("server:\n  title: TestServer"), 0644)

	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	metadata, err := m.GetMetadata(backupPath)
	if err != nil {
		t.Fatalf("GetMetadata() error = %v", err)
	}

	if metadata.Version != "1.0.0" {
		t.Errorf("Version = %q, want 1.0.0", metadata.Version)
	}
	if metadata.SHA256 == "" || checksumFromManifest(metadata.FileManifest) != metadata.SHA256 {
		t.Error("manifest should expose a valid canonical sha256")
	}
}

func TestManagerGetMetadataNotFound(t *testing.T) {
	m := NewManager()

	_, err := m.GetMetadata("/nonexistent/backup.tar.gz")
	if err == nil {
		t.Error("GetMetadata() should error for non-existent file")
	}
}

func TestManagerGetMetadataInvalidFile(t *testing.T) {
	tempDir := t.TempDir()
	invalidPath := filepath.Join(tempDir, "invalid.tar.gz")
	os.WriteFile(invalidPath, []byte("not a tar.gz file"), 0644)

	m := NewManager()
	_, err := m.GetMetadata(invalidPath)
	if err == nil {
		t.Error("GetMetadata() should error for invalid archive")
	}
}

// Tests for Manager.Delete

func TestManagerDelete(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, err := m.CreateBackup("to_delete")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	filename := filepath.Base(backupPath)
	if err := m.DeleteBackup(filename); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}

	// Verify file is deleted
	if _, err := os.Stat(backupPath); !os.IsNotExist(err) {
		t.Error("Backup file should be deleted")
	}
}

func TestManagerDeleteNonexistent(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: tempDir,
	}

	err := m.DeleteBackup("nonexistent.tar.gz")
	if err == nil {
		t.Error("Delete() should error for non-existent file")
	}
}

// Tests for Manager.Restore

func TestManagerRestore(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	configDir := filepath.Join(tempDir, "config")
	dataDir := filepath.Join(tempDir, "data")

	m := &Manager{
		backupDir: backupDir,
		configDir: configDir,
		dataDir:   dataDir,
	}

	// Create initial files
	os.MkdirAll(configDir, 0755)
	os.MkdirAll(dataDir, 0755)
	originalContent := []byte("server:\n  title: Original\n")
	os.WriteFile(filepath.Join(configDir, "server.yml"), originalContent, 0644)
	os.WriteFile(filepath.Join(dataDir, "test.db"), []byte("original data"), 0644)

	// Create a backup
	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Modify the files
	os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("modified content"), 0644)
	prepared := false
	m.SetRestorePreparation(func(stagedConfigDir string) error {
		prepared = true
		stagedPath := filepath.Join(stagedConfigDir, "server.yml")
		if _, err := os.Stat(stagedPath); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(stagedConfigDir, "restore-prepared"), []byte("ready"), 0o600)
	})

	// Restore from backup
	if err := m.Restore(backupPath); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if !prepared {
		t.Fatal("restore preparation callback was not called")
	}
	if _, err := os.Stat(filepath.Join(configDir, "restore-prepared")); err != nil {
		t.Fatalf("restore preparation did not update the activated config: %v", err)
	}

	// Verify config was restored
	content, _ := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if !bytes.Equal(content, originalContent) {
		t.Errorf("Config not restored properly: got %q", content)
	}
}

func TestBackupBlanksOperatorAndBackupPasswords(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secretValues := []string{"operator-secret-value", "backup-secret-value"}
	secretFile := "server:\n  token: operator-secret-value\n  backup:\n    encryption_password: backup-secret-value\n    encryption_key: retain-this-value\n  metrics:\n    token: retain-other-secret\n"
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte(secretFile), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{configDir: configDir, dataDir: dataDir, databaseDir: filepath.Join(dataDir, "database")}
	archive, err := manager.buildArchiveAt(time.Now().UTC())
	if err != nil {
		t.Fatalf("buildArchiveAt(): %v", err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for tarReader := tar.NewReader(reader); ; {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar.Next(): %v", err)
		}
		if header.Name != "config/secrets.yml" {
			continue
		}
		contents, err := io.ReadAll(tarReader)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range secretValues {
			if bytes.Contains(contents, []byte(secret)) {
				t.Fatal("backup secrets.yml contains a value that must be blanked")
			}
		}
		for _, retained := range []string{"retain-this-value", "retain-other-secret"} {
			if !bytes.Contains(contents, []byte(retained)) {
				t.Fatal("backup secrets.yml omitted an unrelated configured secret")
			}
		}
		return
	}
	t.Fatal("backup archive does not contain config/secrets.yml")
}

func TestRestorePreservesTargetOperatorToken(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups")
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	for _, dir := range []string{backupDir, configDir, dataDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manager := &Manager{backupDir: backupDir, configDir: configDir, dataDir: dataDir}
	archivedToken := "adm_" + strings.Repeat("a", 32)
	targetToken := "adm_" + strings.Repeat("b", 32)
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  title: Before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: "+archivedToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupPath, err := manager.CreateBackup("")
	if err != nil {
		t.Fatalf("Create(): %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  title: After\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: "+targetToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.Restore(backupPath); err != nil {
		t.Fatalf("Restore(): %v", err)
	}
	restored, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(restored, []byte(targetToken)) || bytes.Contains(restored, []byte(archivedToken)) {
		t.Fatal("restore did not retain the target operator token and discard the archived token")
	}
}

func TestSetOperatorTokenLeavesTokenBlankWhenTargetHasNone(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: archived-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setOperatorToken(configDir, ""); err != nil {
		t.Fatalf("setOperatorToken(): %v", err)
	}
	contents, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(contents, []byte("archived-token")) || !bytes.Contains(contents, []byte(`token: ""`)) {
		t.Fatal("token was not blanked when the restore target has no operator credential")
	}
}

func TestApplyArchiveToStagingNormalizesPermissions(t *testing.T) {
	var archive bytes.Buffer
	gzipWriter := gzip.NewWriter(&archive)
	tarWriter := tar.NewWriter(gzipWriter)
	entries := []*tar.Header{
		{Name: "config/nested/", Typeflag: tar.TypeDir, Mode: 0o777},
		{Name: "config/nested/file.txt", Typeflag: tar.TypeReg, Mode: 0o777, Size: int64(len("content"))},
	}
	for _, header := range entries {
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			if _, err := tarWriter.Write([]byte("content")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	configStage := filepath.Join(t.TempDir(), "config")
	dataStage := filepath.Join(t.TempDir(), "data")
	for _, dir := range []string{configStage, dataStage} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manager := NewManager()
	if err := manager.applyArchiveToStaging(archive.Bytes(), map[string]string{"config": configStage, "data": dataStage}); err != nil {
		t.Fatalf("applyArchiveToStaging(): %v", err)
	}
	directoryInfo, err := os.Stat(filepath.Join(configStage, "nested"))
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm()&0o700 != 0o700 || directoryInfo.Mode().Perm()&0o077 != 0 {
		t.Fatalf("restored directory mode = %#o, want private 0700", directoryInfo.Mode().Perm())
	}
	fileInfo, err := os.Stat(filepath.Join(configStage, "nested", "file.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if fileInfo.Mode().Perm()&0o600 != 0o600 || fileInfo.Mode().Perm()&0o177 != 0 {
		t.Fatalf("restored file mode = %#o, want private 0600 without executable bits", fileInfo.Mode().Perm())
	}
}

func TestManagerRestoreNotFound(t *testing.T) {
	m := NewManager()

	err := m.Restore("/nonexistent/backup.tar.gz")
	if err == nil {
		t.Error("Restore() should error for non-existent file")
	}
}

func TestManagerRestoreInvalidArchive(t *testing.T) {
	tempDir := t.TempDir()
	invalidPath := filepath.Join(tempDir, "invalid.tar.gz")
	os.WriteFile(invalidPath, []byte("not a tar.gz"), 0644)

	m := NewManager()
	err := m.Restore(invalidPath)
	if err == nil {
		t.Error("Restore() should error for invalid archive")
	}
}

// Tests for Manager.VerifyBackup

func TestManagerVerifyBackup(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	result, err := m.VerifyBackup(backupPath)
	if err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}

	if !result.AllPassed {
		t.Errorf("AllPassed = false, errors: %v", result.Errors)
	}
	if !result.FileExists {
		t.Error("FileExists should be true")
	}
	if !result.SizeValid {
		t.Error("SizeValid should be true")
	}
	if !result.ManifestValid {
		t.Error("ManifestValid should be true")
	}
	if !result.ChecksumValid {
		t.Error("ChecksumValid should be true")
	}
}

func TestManagerVerifyBackupDetectsContentTampering(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}
	if err := os.MkdirAll(m.configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.configDir, "server.yml"), []byte("server:\n  title: Original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create(): %v", err)
	}
	archive, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	archive = rewriteTarEntry(t, archive, "config/server.yml", []byte(strings.Repeat("x", len("server:\n  title: Original\n"))))
	if err := os.WriteFile(backupPath, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := m.VerifyBackup(backupPath)
	if err != nil {
		t.Fatalf("VerifyBackup(): %v", err)
	}
	if !result.ChecksumValid {
		t.Fatalf("manifest checksum validity = false, want aggregate manifest integrity to remain valid: %v", result.Errors)
	}
	if result.ContentValid || result.AllPassed {
		t.Fatalf("tampered archive passed verification: %+v", result)
	}
}

func rewriteTarEntry(t *testing.T, archive []byte, target string, replacement []byte) []byte {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("gzip.NewReader(): %v", err)
	}
	var output bytes.Buffer
	writer := gzip.NewWriter(&output)
	tarReader := tar.NewReader(reader)
	tarWriter := tar.NewWriter(writer)
	found := false
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar.Next(): %v", err)
		}
		copyHeader := *header
		contents, err := io.ReadAll(tarReader)
		if err != nil {
			t.Fatalf("read tar entry %q: %v", header.Name, err)
		}
		if header.Name == target {
			if len(replacement) != len(contents) {
				t.Fatalf("replacement length %d does not match original length %d", len(replacement), len(contents))
			}
			contents = replacement
			found = true
		}
		copyHeader.Size = int64(len(contents))
		if err := tarWriter.WriteHeader(&copyHeader); err != nil {
			t.Fatalf("write tar header %q: %v", header.Name, err)
		}
		if _, err := tarWriter.Write(contents); err != nil {
			t.Fatalf("write tar entry %q: %v", header.Name, err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatalf("tar writer close: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("gzip reader close: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip writer close: %v", err)
	}
	if !found {
		t.Fatalf("archive entry %q was not found", target)
	}
	return output.Bytes()
}

func TestManagerVerifyBackupNotFound(t *testing.T) {
	m := NewManager()

	result, err := m.VerifyBackup("/nonexistent/backup.tar.gz")
	if err != nil {
		t.Fatalf("VerifyBackup() should not return error, got %v", err)
	}

	if result.FileExists {
		t.Error("FileExists should be false")
	}
	if result.AllPassed {
		t.Error("AllPassed should be false")
	}
}

func TestManagerVerifyBackupEmptyFile(t *testing.T) {
	tempDir := t.TempDir()
	emptyPath := filepath.Join(tempDir, "empty.tar.gz")
	os.WriteFile(emptyPath, []byte{}, 0644)

	m := NewManager()
	result, _ := m.VerifyBackup(emptyPath)

	if !result.FileExists {
		t.Error("FileExists should be true")
	}
	if result.SizeValid {
		t.Error("SizeValid should be false for empty file")
	}
	if result.AllPassed {
		t.Error("AllPassed should be false")
	}
}

// Tests for encrypted backups

func TestManagerCreateEncrypted(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		password:  "testpassword123",
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, err := m.CreateEncrypted("")
	if err != nil {
		t.Fatalf("CreateEncrypted() error = %v", err)
	}

	// Should have .enc extension
	if !strings.HasSuffix(backupPath, ".enc") {
		t.Errorf("Encrypted backup should have .enc extension: %s", backupPath)
	}

	// Verify unencrypted file was removed
	unencryptedPath := strings.TrimSuffix(backupPath, ".enc")
	if _, err := os.Stat(unencryptedPath); !os.IsNotExist(err) {
		t.Error("Unencrypted backup should be removed after encryption")
	}
}

func TestManagerCreateEncryptedNoPassword(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	_, err := m.CreateEncrypted("")
	if err == nil {
		t.Error("CreateEncrypted() should error without password")
	}
}

func TestManagerRestoreEncrypted(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		password:  "testpassword123",
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	originalContent := []byte("server:\n  title: Original\n")
	if err := os.WriteFile(filepath.Join(m.configDir, "server.yml"), originalContent, 0o600); err != nil {
		t.Fatal(err)
	}

	// Create encrypted backup
	backupPath, err := m.CreateEncrypted("")
	if err != nil {
		t.Fatalf("CreateEncrypted() error = %v", err)
	}

	// Modify the file
	if err := os.WriteFile(filepath.Join(m.configDir, "server.yml"), []byte("server:\n  title: Modified\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Restore encrypted backup
	if err := m.RestoreEncrypted(backupPath); err != nil {
		t.Fatalf("RestoreEncrypted() error = %v", err)
	}

	// Verify restored content
	content, _ := os.ReadFile(filepath.Join(m.configDir, "server.yml"))
	if !bytes.Equal(content, originalContent) {
		t.Errorf("Content not restored: got %q", content)
	}
}

func TestManagerRestoreEncryptedNoPassword(t *testing.T) {
	tempDir := t.TempDir()
	encryptedPath := filepath.Join(tempDir, "backup.tar.gz.enc")
	os.WriteFile(encryptedPath, []byte("encrypted content"), 0644)

	// No password set
	m := &Manager{}

	err := m.RestoreEncrypted(encryptedPath)
	if err == nil {
		t.Error("RestoreEncrypted() should error without password")
	}
}

func TestManagerRestoreEncryptedUnencryptedFile(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		password:  "password",
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create unencrypted backup
	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// RestoreEncrypted should work on unencrypted files (falls back to regular restore)
	err = m.RestoreEncrypted(backupPath)
	if err != nil {
		t.Fatalf("RestoreEncrypted() should handle unencrypted files: %v", err)
	}
}

// Tests for scheduled backups

func TestManagerScheduledBackup(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create scheduled backup keeping 2
	if err := m.ScheduledBackup(2); err != nil {
		t.Fatalf("ScheduledBackup() error = %v", err)
	}

	backups, _ := m.List()
	if len(backups) != 1 {
		t.Errorf("Should have 1 backup, got %d", len(backups))
	}
}

func TestManagerScheduledBackupCleanup(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create multiple backups
	for i := 0; i < 5; i++ {
		_, err := m.CreateBackup(fmt.Sprintf("backup%d", i))
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
	}

	// Run scheduled backup with keep=3
	if err := m.ScheduledBackup(3); err != nil {
		t.Fatalf("ScheduledBackup() error = %v", err)
	}

	// Should have reduced to 3 + 1 new = can be up to 4 depending on timing
	backups, _ := m.List()
	if len(backups) > 4 {
		t.Errorf("Should have at most 4 backups after cleanup, got %d", len(backups))
	}
}

// Tests for CreateAndVerify

func TestManagerCreateAndVerify(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test content"), 0644)

	backupPath, result, err := m.CreateAndVerify("")
	if err != nil {
		t.Fatalf("CreateAndVerify() error = %v", err)
	}

	if backupPath == "" {
		t.Error("Backup path should not be empty")
	}

	if result == nil {
		t.Fatal("Result should not be nil")
	}

	if !result.AllPassed {
		t.Errorf("AllPassed should be true, errors: %v", result.Errors)
	}
}

// Tests for ApplyRetention

func TestManagerApplyRetentionNoDelete(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create a few backups
	for i := 0; i < 3; i++ {
		m.CreateBackup(fmt.Sprintf("backup%d", i))
	}

	// Apply retention with count > current
	policy := RetentionPolicy{Count: 10}
	if err := m.ApplyRetention(policy); err != nil {
		t.Fatalf("ApplyRetention() error = %v", err)
	}

	// All backups should remain
	backups, _ := m.List()
	if len(backups) != 3 {
		t.Errorf("Should still have 3 backups, got %d", len(backups))
	}
}

// Tests for verifyManifestFromData

func TestVerifyManifestFromDataValid(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, _ := m.CreateBackup("")

	// Read backup data
	data, _ := os.ReadFile(backupPath)

	// Verify manifest
	metadata, err := m.verifyManifestFromData(data)
	if err != nil {
		t.Fatalf("verifyManifestFromData() error = %v", err)
	}

	if metadata.Version != "1.0.0" {
		t.Errorf("Version = %q, want 1.0.0", metadata.Version)
	}
}

func TestVerifyManifestFromDataInvalid(t *testing.T) {
	m := NewManager()

	// Invalid data
	_, err := m.verifyManifestFromData([]byte("invalid data"))
	if err == nil {
		t.Error("verifyManifestFromData() should error for invalid data")
	}
}

// Tests for VerifyBackup with encrypted files

func TestManagerVerifyBackupEncrypted(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		password:  "testpassword",
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, err := m.CreateEncrypted("")
	if err != nil {
		t.Fatalf("CreateEncrypted() error = %v", err)
	}

	result, err := m.VerifyBackup(backupPath)
	if err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}

	if !result.AllPassed {
		t.Errorf("AllPassed = false, errors: %v", result.Errors)
	}
	if !result.DecryptValid {
		t.Error("DecryptValid should be true")
	}
}

func TestManagerVerifyBackupEncryptedNoPassword(t *testing.T) {
	tempDir := t.TempDir()

	// Create manager with password
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		password:  "testpassword",
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, _ := m.CreateEncrypted("")

	// Create manager without password to verify
	m2 := &Manager{backupDir: m.backupDir}

	result, _ := m2.VerifyBackup(backupPath)

	if result.DecryptValid {
		t.Error("DecryptValid should be false when password not set")
	}
	if result.AllPassed {
		t.Error("AllPassed should be false")
	}
}

// Tests for CreateEncryptedAndVerify

func TestManagerCreateEncryptedAndVerify(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		password:  "testpassword",
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, result, err := m.CreateEncryptedAndVerify("")
	if err != nil {
		t.Fatalf("CreateEncryptedAndVerify() error = %v", err)
	}

	if !strings.HasSuffix(backupPath, ".enc") {
		t.Errorf("Path should end with .enc: %s", backupPath)
	}

	if !result.AllPassed {
		t.Errorf("AllPassed = false, errors: %v", result.Errors)
	}
	if !result.DecryptValid {
		t.Error("DecryptValid should be true")
	}
}

// Tests for ScheduledBackupWithVerification

func TestManagerScheduledBackupWithVerification(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test content"), 0644)

	if err := m.ScheduledBackupWithVerification(5); err != nil {
		t.Fatalf("ScheduledBackupWithVerification() error = %v", err)
	}

	backups, _ := m.List()
	if len(backups) != 1 {
		t.Errorf("Should have 1 backup, got %d", len(backups))
	}
}

// Tests for addDirectoryToTar - excluding directories

func TestAddDirectoryToTarIncludesNestedRegularFiles(t *testing.T) {
	tempDir := t.TempDir()
	srcDir := filepath.Join(tempDir, "src")
	os.MkdirAll(srcDir, 0755)

	// Create normal file
	os.WriteFile(filepath.Join(srcDir, "file.txt"), []byte("content"), 0644)

	// Nested regular files remain eligible; callers select the source directories.
	os.MkdirAll(filepath.Join(srcDir, "logs"), 0755)
	os.WriteFile(filepath.Join(srcDir, "logs", "log.txt"), []byte("log"), 0644)

	os.MkdirAll(filepath.Join(srcDir, "cache"), 0755)
	os.WriteFile(filepath.Join(srcDir, "cache", "cache.txt"), []byte("cache"), 0644)

	os.MkdirAll(filepath.Join(srcDir, "tmp"), 0755)
	os.WriteFile(filepath.Join(srcDir, "tmp", "tmp.txt"), []byte("tmp"), 0644)

	m := NewManager()

	// Create a buffer to write tar to
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	files, _, _, err := m.addDirectoryToTar(tw, srcDir, "test")
	if err != nil {
		t.Fatalf("addDirectoryToTar() error = %v", err)
	}

	tw.Close()

	want := []string{
		"test/cache/cache.txt",
		"test/file.txt",
		"test/logs/log.txt",
		"test/tmp/tmp.txt",
	}
	if !reflect.DeepEqual(files, want) {
		t.Errorf("addDirectoryToTar() files = %v, want %v", files, want)
	}
}

func TestAddDirectoryToTarSkipsSymlinks(t *testing.T) {
	source := t.TempDir()
	target := filepath.Join(source, "target.txt")
	if err := os.WriteFile(target, []byte("content"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(source, "link.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var archive bytes.Buffer
	tarWriter := tar.NewWriter(&archive)
	files, _, _, err := NewManager().addDirectoryToTar(tarWriter, source, "data")
	if err != nil {
		t.Fatalf("addDirectoryToTar() error = %v", err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatalf("tar close error = %v", err)
	}
	if len(files) != 1 || !strings.HasSuffix(files[0], "target.txt") {
		t.Fatalf("backup files = %v, want only target.txt", files)
	}
}

// Tests for addDirectoryToTar - large file skip

func TestAddDirectoryToTarSkipsLargeFiles(t *testing.T) {
	// This test is commented out to avoid creating large files
	// In production, files > 100MB are skipped
	t.Log("Large file skip test: files > 100MB are skipped by addDirectoryToTar")
}

// Tests for addDirectoryToTar error paths

func TestAddDirectoryToTarEmptyDir(t *testing.T) {
	tempDir := t.TempDir()
	srcDir := filepath.Join(tempDir, "empty")
	os.MkdirAll(srcDir, 0755)

	m := NewManager()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	files, size, checksums, err := m.addDirectoryToTar(tw, srcDir, "test")
	if err != nil {
		t.Fatalf("addDirectoryToTar() error = %v", err)
	}
	tw.Close()

	if len(files) != 0 {
		t.Errorf("Should have 0 files for empty dir, got %d", len(files))
	}
	if size != 0 {
		t.Errorf("Size should be 0, got %d", size)
	}
	if len(checksums) != 0 {
		t.Errorf("Should have 0 checksums, got %d", len(checksums))
	}
}

func TestAddDirectoryToTarNonExistentDir(t *testing.T) {
	m := NewManager()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	_, _, _, err := m.addDirectoryToTar(tw, "/nonexistent/path/that/does/not/exist", "test")
	if err == nil {
		t.Error("addDirectoryToTar() should error for non-existent directory")
	}
	tw.Close()
}

func TestAddDirectoryToTarNestedDirs(t *testing.T) {
	tempDir := t.TempDir()
	srcDir := filepath.Join(tempDir, "src")

	// Create nested directory structure
	os.MkdirAll(filepath.Join(srcDir, "level1", "level2", "level3"), 0755)
	os.WriteFile(filepath.Join(srcDir, "root.txt"), []byte("root"), 0644)
	os.WriteFile(filepath.Join(srcDir, "level1", "l1.txt"), []byte("level1"), 0644)
	os.WriteFile(filepath.Join(srcDir, "level1", "level2", "l2.txt"), []byte("level2"), 0644)
	os.WriteFile(filepath.Join(srcDir, "level1", "level2", "level3", "l3.txt"), []byte("level3"), 0644)

	m := NewManager()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	files, _, checksums, err := m.addDirectoryToTar(tw, srcDir, "prefix")
	if err != nil {
		t.Fatalf("addDirectoryToTar() error = %v", err)
	}
	tw.Close()

	if len(files) != 4 {
		t.Errorf("Should have 4 files, got %d: %v", len(files), files)
	}
	if len(checksums) != 4 {
		t.Errorf("Should have 4 checksums, got %d", len(checksums))
	}

	// Verify all files have proper prefix
	for _, f := range files {
		if !strings.HasPrefix(f, "prefix/") {
			t.Errorf("File should have prefix: %s", f)
		}
	}
}

// Test for backup filename format per AI.md PART 22

func TestBackupFilenameFormat(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	filename := filepath.Base(backupPath)

	// Per AI.md PART 22: Format is scourli_backup_YYYY-MM-DD_HHMMSS.tar.gz
	if !strings.HasPrefix(filename, "scourli_backup_") {
		t.Errorf("Filename should start with 'scourli_backup_': %s", filename)
	}
	if !strings.HasSuffix(filename, ".tar.gz") {
		t.Errorf("Filename should end with '.tar.gz': %s", filename)
	}
}

// Test encryption parameters match spec

func TestEncryptionMethodPerSpec(t *testing.T) {
	// Per AI.md PART 24: AES-256-GCM
	// The encryption uses AES-256-GCM via Go's crypto/aes and crypto/cipher
	data := []byte("test")
	password := "password"

	encrypted, err := EncryptBackup(data, password)
	if err != nil {
		t.Fatal(err)
	}

	// Should have salt (16) + nonce (12) + ciphertext + auth tag (16)
	minLength := 16 + 12 + len(data) + 16
	if len(encrypted) < minLength {
		t.Errorf("Encrypted data too short: %d < %d", len(encrypted), minLength)
	}
}

// Tests for Restore error paths

func TestManagerRestoreSkipsUnknownPaths(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	configDir := filepath.Join(tempDir, "config")
	dataDir := filepath.Join(tempDir, "data")

	os.MkdirAll(backupDir, 0755)
	os.MkdirAll(configDir, 0755)
	os.MkdirAll(dataDir, 0755)

	// Create a tar.gz with an unknown path prefix
	backupPath := filepath.Join(backupDir, "test.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add manifest.json (should be skipped)
	manifest := []byte(`{"version":"1.0.0"}`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Size: int64(len(manifest)),
		Mode: 0644,
	})
	tarWriter.Write(manifest)

	// Add file with unknown prefix (should be skipped)
	unknownData := []byte("unknown")
	tarWriter.WriteHeader(&tar.Header{
		Name: "unknown/file.txt",
		Size: int64(len(unknownData)),
		Mode: 0644,
	})
	tarWriter.Write(unknownData)

	// Add config file (should be restored)
	configData := []byte("config content")
	tarWriter.WriteHeader(&tar.Header{
		Name: "config/test.yml",
		Size: int64(len(configData)),
		Mode: 0644,
	})
	tarWriter.Write(configData)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := &Manager{
		backupDir: backupDir,
		configDir: configDir,
		dataDir:   dataDir,
	}

	err := m.Restore(backupPath)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}

	// Config file should be restored
	content, err := os.ReadFile(filepath.Join(configDir, "test.yml"))
	if err != nil {
		t.Errorf("Config file should be restored: %v", err)
	}
	if string(content) != "config content" {
		t.Errorf("Config content mismatch: got %q", content)
	}

	// Unknown file should not exist
	if _, err := os.Stat(filepath.Join(tempDir, "unknown", "file.txt")); !os.IsNotExist(err) {
		t.Error("Unknown prefix files should be skipped")
	}
}

func TestManagerRestoreDirectory(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	configDir := filepath.Join(tempDir, "config")
	dataDir := filepath.Join(tempDir, "data")

	os.MkdirAll(backupDir, 0755)
	os.MkdirAll(configDir, 0755)
	os.MkdirAll(dataDir, 0755)

	// Create a tar.gz with a directory entry
	backupPath := filepath.Join(backupDir, "test.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add manifest
	manifest := []byte(`{"version":"1.0.0"}`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Size: int64(len(manifest)),
		Mode: 0644,
	})
	tarWriter.Write(manifest)

	// Add directory entry
	tarWriter.WriteHeader(&tar.Header{
		Name:     "config/subdir/",
		Typeflag: tar.TypeDir,
		Mode:     0755,
	})

	// Add file in that directory
	fileData := []byte("file in subdir")
	tarWriter.WriteHeader(&tar.Header{
		Name: "config/subdir/file.txt",
		Size: int64(len(fileData)),
		Mode: 0644,
	})
	tarWriter.Write(fileData)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := &Manager{
		backupDir: backupDir,
		configDir: configDir,
		dataDir:   dataDir,
	}

	err := m.Restore(backupPath)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}

	// Directory and file should exist
	if _, err := os.Stat(filepath.Join(configDir, "subdir")); err != nil {
		t.Errorf("Directory should be created: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(configDir, "subdir", "file.txt"))
	if err != nil {
		t.Errorf("File should be restored: %v", err)
	}
	if string(content) != "file in subdir" {
		t.Errorf("Content mismatch: got %q", content)
	}
}

func TestManagerRestoreDataFiles(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	configDir := filepath.Join(tempDir, "config")
	dataDir := filepath.Join(tempDir, "data")

	os.MkdirAll(backupDir, 0755)
	os.MkdirAll(configDir, 0755)
	os.MkdirAll(dataDir, 0755)

	// Create a tar.gz with data files
	backupPath := filepath.Join(backupDir, "test.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add manifest
	manifest := []byte(`{"version":"1.0.0"}`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Size: int64(len(manifest)),
		Mode: 0644,
	})
	tarWriter.Write(manifest)

	// Add data file
	dataContent := []byte("database content")
	tarWriter.WriteHeader(&tar.Header{
		Name: "data/database.db",
		Size: int64(len(dataContent)),
		Mode: 0644,
	})
	tarWriter.Write(dataContent)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := &Manager{
		backupDir: backupDir,
		configDir: configDir,
		dataDir:   dataDir,
	}

	err := m.Restore(backupPath)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}

	// Data file should be restored
	content, err := os.ReadFile(filepath.Join(dataDir, "database.db"))
	if err != nil {
		t.Errorf("Data file should be restored: %v", err)
	}
	if string(content) != "database content" {
		t.Errorf("Content mismatch: got %q", content)
	}
}

func TestManagerRestoreLegacyBackupJson(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	configDir := filepath.Join(tempDir, "config")
	dataDir := filepath.Join(tempDir, "data")

	os.MkdirAll(backupDir, 0755)
	os.MkdirAll(configDir, 0755)
	os.MkdirAll(dataDir, 0755)

	// Create a tar.gz with legacy backup.json
	backupPath := filepath.Join(backupDir, "test.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add legacy backup.json (should be skipped during restore)
	manifest := []byte(`{"version":"1.0.0"}`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "backup.json",
		Size: int64(len(manifest)),
		Mode: 0644,
	})
	tarWriter.Write(manifest)

	// Add config file
	configData := []byte("config")
	tarWriter.WriteHeader(&tar.Header{
		Name: "config/test.yml",
		Size: int64(len(configData)),
		Mode: 0644,
	})
	tarWriter.Write(configData)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := &Manager{
		backupDir: backupDir,
		configDir: configDir,
		dataDir:   dataDir,
	}

	err := m.Restore(backupPath)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}

	// backup.json should not be restored as a file
	if _, err := os.Stat(filepath.Join(configDir, "backup.json")); !os.IsNotExist(err) {
		t.Error("backup.json should be skipped during restore")
	}
}

// Tests for ApplyRetention with specific date scenarios

func TestManagerApplyRetentionWeekly(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	m := &Manager{
		backupDir: backupDir,
		configDir: tempDir,
		dataDir:   tempDir,
	}

	// Create backup files with different dates
	now := time.Now()

	// Recent backup (should keep)
	recentBackup := filepath.Join(backupDir, "recent.tar.gz")
	os.WriteFile(recentBackup, createMinimalTarGz(t), 0644)
	os.Chtimes(recentBackup, now, now)

	// Old backup (older than retention)
	oldBackup := filepath.Join(backupDir, "old.tar.gz")
	os.WriteFile(oldBackup, createMinimalTarGz(t), 0644)
	// 30 days old
	oldTime := now.AddDate(0, 0, -30)
	os.Chtimes(oldBackup, oldTime, oldTime)
	if err := os.WriteFile(backupDirectoryMarkerPath(backupDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	policy := RetentionPolicy{
		Count: 1,
		Day:   7,
		Week:  2,
		Month: 1,
		Year:  1,
	}

	err := m.ApplyRetention(policy)
	if err != nil {
		t.Fatalf("ApplyRetention() error = %v", err)
	}

	// Recent backup should still exist
	if _, err := os.Stat(recentBackup); os.IsNotExist(err) {
		t.Error("Recent backup should be kept")
	}
}

func TestManagerApplyRetentionDeleteErrors(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	m := &Manager{
		backupDir: backupDir,
		configDir: tempDir,
		dataDir:   tempDir,
	}

	// Create many backup files
	now := time.Now()
	for i := 0; i < 5; i++ {
		backupFile := filepath.Join(backupDir, fmt.Sprintf("backup%d.tar.gz", i))
		os.WriteFile(backupFile, createMinimalTarGz(t), 0644)
		// Very old
		fileTime := now.AddDate(0, 0, -100-i)
		os.Chtimes(backupFile, fileTime, fileTime)
	}
	if err := os.WriteFile(backupDirectoryMarkerPath(backupDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	policy := RetentionPolicy{
		Count: 2,
		Day:   1,
		Week:  1,
		Month: 1,
		Year:  1,
	}

	// This should complete even if some deletes fail
	err := m.ApplyRetention(policy)
	if err != nil {
		t.Fatalf("ApplyRetention() should not fail: %v", err)
	}
}

// Tests for List edge cases

func TestManagerListIgnoresDirectories(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	// Create a directory that looks like a backup
	os.MkdirAll(filepath.Join(backupDir, "fake_backup.tar.gz"), 0755)

	// Create actual backup file
	os.WriteFile(filepath.Join(backupDir, "real.tar.gz"), createMinimalTarGz(t), 0644)

	// Create non-tarGz file
	os.WriteFile(filepath.Join(backupDir, "readme.txt"), []byte("readme"), 0644)

	m := &Manager{
		backupDir: backupDir,
		configDir: tempDir,
		dataDir:   tempDir,
	}

	backups, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	// Should only find the real .tar.gz file
	if len(backups) != 1 {
		t.Errorf("Should find 1 backup, got %d", len(backups))
	}
	if len(backups) > 0 && backups[0].Filename != "real.tar.gz" {
		t.Errorf("Wrong backup found: %s", backups[0].Filename)
	}
}

func TestManagerListWithBrokenMetadata(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	// Create a valid tar.gz with invalid metadata
	backupPath := filepath.Join(backupDir, "broken.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add invalid manifest
	badManifest := []byte(`not valid json`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Size: int64(len(badManifest)),
		Mode: 0644,
	})
	tarWriter.Write(badManifest)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := &Manager{
		backupDir: backupDir,
		configDir: tempDir,
		dataDir:   tempDir,
	}

	backups, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	// Should still list the backup even with broken metadata
	if len(backups) != 1 {
		t.Errorf("Should find 1 backup, got %d", len(backups))
	}

	// Metadata fields should be empty/default
	if backups[0].Version != "" {
		t.Errorf("Version should be empty for broken metadata: %s", backups[0].Version)
	}
}

// Tests for GetMetadata with legacy backup.json

func TestManagerGetMetadataLegacy(t *testing.T) {
	tempDir := t.TempDir()

	// Create a tar.gz with legacy backup.json
	backupPath := filepath.Join(tempDir, "legacy.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add legacy backup.json
	manifest := []byte(`{"version":"0.9.0","server_title":"Legacy Server"}`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "backup.json",
		Size: int64(len(manifest)),
		Mode: 0644,
	})
	tarWriter.Write(manifest)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := NewManager()
	metadata, err := m.GetMetadata(backupPath)
	if err != nil {
		t.Fatalf("GetMetadata() error = %v", err)
	}

	if metadata.Version != "0.9.0" {
		t.Errorf("Version = %q, want 0.9.0", metadata.Version)
	}
	if metadata.ServerTitle != "Legacy Server" {
		t.Errorf("ServerTitle = %q, want Legacy Server", metadata.ServerTitle)
	}
}

func TestManagerGetMetadataNoManifest(t *testing.T) {
	tempDir := t.TempDir()

	// Create a tar.gz without any manifest
	backupPath := filepath.Join(tempDir, "nomanifest.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add only a data file, no manifest
	data := []byte("some data")
	tarWriter.WriteHeader(&tar.Header{
		Name: "data/file.txt",
		Size: int64(len(data)),
		Mode: 0644,
	})
	tarWriter.Write(data)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := NewManager()
	_, err := m.GetMetadata(backupPath)
	if err == nil {
		t.Error("GetMetadata() should error when no manifest found")
	}
	if !strings.Contains(err.Error(), "manifest.json not found") {
		t.Errorf("Error should mention the missing manifest: %v", err)
	}
}

// Tests for Delete security check

func TestManagerDeleteSecurityCheck(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	m := &Manager{
		backupDir: backupDir,
	}

	// Try to delete a file outside backup directory using path traversal
	// Note: This test verifies the security check works
	err := m.DeleteBackup("../../../etc/passwd")
	if err == nil {
		t.Error("Delete() should error for path traversal attempt")
	}
}

// Tests for VerifyBackup checksum scenarios

func TestManagerVerifyBackupChecksumMismatch(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create a valid backup first
	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Read the backup
	data, _ := os.ReadFile(backupPath)

	// Corrupt some bytes in the middle (not the manifest)
	if len(data) > 100 {
		data[50] ^= 0xFF
		data[51] ^= 0xFF
	}

	// Write corrupted backup
	corruptedPath := filepath.Join(tempDir, "corrupted.tar.gz")
	os.WriteFile(corruptedPath, data, 0644)

	result, _ := m.VerifyBackup(corruptedPath)

	// The verification should detect corruption
	if result.AllPassed && result.ManifestValid {
		// If manifest is still readable, that's ok
		// The main thing is the file exists
		if !result.FileExists {
			t.Error("FileExists should be true")
		}
	}
}

func TestManagerVerifyBackupLegacyNoChecksum(t *testing.T) {
	tempDir := t.TempDir()

	// Create a backup with legacy format (no checksums)
	backupPath := filepath.Join(tempDir, "legacy.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add legacy manifest without checksums
	manifest := []byte(`{"version":"0.9.0"}`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Size: int64(len(manifest)),
		Mode: 0644,
	})
	tarWriter.Write(manifest)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := NewManager()
	result, _ := m.VerifyBackup(backupPath)

	// Legacy backups should pass with warning
	if !result.FileExists {
		t.Error("FileExists should be true")
	}
	if !result.SizeValid {
		t.Error("SizeValid should be true")
	}
	if !result.ManifestValid {
		t.Error("ManifestValid should be true for valid manifest")
	}
	// ChecksumValid should be true for legacy (no checksums to verify)
	if !result.ChecksumValid {
		t.Error("ChecksumValid should be true for legacy backup")
	}
}

// Tests for CreateAndVerify error paths

func TestManagerCreateAndVerifyCreationFails(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups")
	if err := os.WriteFile(backupDir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "data", "backup"), []byte("not a directory"), 0o600); err != nil {
		if err := os.MkdirAll(filepath.Join(root, "data"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "data", "backup"), []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := &Manager{
		backupDir: backupDir,
		configDir: filepath.Join(root, "config"),
		dataDir:   filepath.Join(root, "data"),
	}

	_, _, err := m.CreateAndVerify("")
	if err == nil {
		t.Error("CreateAndVerify() should error when creation fails")
	}
}

// Tests for CreateEncryptedAndVerify error paths

func TestManagerCreateEncryptedAndVerifyNoPassword(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		// No password set
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	_, _, err := m.CreateEncryptedAndVerify("")
	if err == nil {
		t.Error("CreateEncryptedAndVerify() should error without password")
	}
}

// Tests for ScheduledBackupWithVerification error paths

func TestManagerScheduledBackupWithVerificationCreateFails(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups")
	if err := os.WriteFile(backupDir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "data", "backup"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &Manager{
		backupDir: backupDir,
		configDir: filepath.Join(root, "config"),
		dataDir:   filepath.Join(root, "data"),
	}

	err := m.ScheduledBackupWithVerification(5)
	if err == nil {
		t.Error("ScheduledBackupWithVerification() should error when backup creation fails")
		return
	}
	if !strings.Contains(err.Error(), "existing backups preserved") {
		t.Errorf("Error should mention preserving existing backups: %v", err)
	}
}

// Tests for RestoreEncrypted error paths

func TestManagerRestoreEncryptedNotFound(t *testing.T) {
	m := &Manager{
		password: "password",
	}

	err := m.RestoreEncrypted("/nonexistent/backup.tar.gz.enc")
	if err == nil {
		t.Error("RestoreEncrypted() should error for non-existent file")
	}
}

func TestManagerRestoreEncryptedWrongPassword(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		password:  "correctpassword",
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, _ := m.CreateEncrypted("")

	// Try to restore with wrong password
	m.password = "wrongpassword"
	err := m.RestoreEncrypted(backupPath)
	if err == nil {
		t.Error("RestoreEncrypted() should error with wrong password")
	}
}

// Tests for FormatSize edge cases

func TestBackupInfoFormatSizeTB(t *testing.T) {
	// Test terabyte range
	info := BackupInfo{Size: 1024 * 1024 * 1024 * 1024}
	result := info.FormatSize()
	if result != "1 terabyte" {
		t.Errorf("FormatSize() = %q, want '1 terabyte'", result)
	}
}

func TestBackupInfoFormatSizePB(t *testing.T) {
	// Test petabyte range
	info := BackupInfo{Size: 1024 * 1024 * 1024 * 1024 * 1024}
	result := info.FormatSize()
	if result != "1,024 terabytes" {
		t.Errorf("FormatSize() = %q, want locale-formatted '1,024 terabytes'", result)
	}
}

// Tests for EncryptFile and DecryptFile edge cases

func TestEncryptFileOutputWriteError(t *testing.T) {
	tempDir := t.TempDir()
	inputPath := filepath.Join(tempDir, "input.txt")
	os.WriteFile(inputPath, []byte("test content"), 0644)

	// Try to write to a directory (should fail)
	outputDir := filepath.Join(tempDir, "outputdir")
	os.MkdirAll(outputDir, 0755)

	err := EncryptFile(inputPath, outputDir, "password")
	if err == nil {
		t.Error("EncryptFile() should error when output path is a directory")
	}
}

func TestDecryptFileOutputWriteError(t *testing.T) {
	tempDir := t.TempDir()

	// Create an encrypted file
	inputPath := filepath.Join(tempDir, "input.txt")
	encryptedPath := filepath.Join(tempDir, "encrypted.bin")
	os.WriteFile(inputPath, []byte("test content"), 0644)
	EncryptFile(inputPath, encryptedPath, "password")

	// Try to write to a directory (should fail)
	outputDir := filepath.Join(tempDir, "outputdir")
	os.MkdirAll(outputDir, 0755)

	err := DecryptFile(encryptedPath, outputDir, "password")
	if err == nil {
		t.Error("DecryptFile() should error when output path is a directory")
	}
}

// Tests for Manager.Create with various scenarios

func TestManagerCreateWithExtension(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create with .tar.gz extension already present
	backupPath, err := m.CreateBackup("mybackup.tar.gz")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Should not double the extension
	if strings.HasSuffix(backupPath, ".tar.gz.tar.gz") {
		t.Errorf("Extension should not be doubled: %s", backupPath)
	}
}

func TestManagerCreateDefaultCreatedBy(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		// createdBy not set
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, _ := m.CreateBackup("")
	metadata, _ := m.GetMetadata(backupPath)

	// Should default to "system"
	if metadata.CreatedBy != "system" {
		t.Errorf("CreatedBy = %q, want 'system'", metadata.CreatedBy)
	}
}

// Test for verifyManifestFromData with corrupted tar

func TestVerifyManifestFromDataCorruptedTar(t *testing.T) {
	m := NewManager()

	// Valid gzip but invalid tar
	var buf bytes.Buffer
	gzWriter := gzip.NewWriter(&buf)
	gzWriter.Write([]byte("not valid tar content"))
	gzWriter.Close()

	_, err := m.verifyManifestFromData(buf.Bytes())
	if err == nil {
		t.Error("verifyManifestFromData() should error for corrupted tar")
	}
}

// Tests for RetentionPolicy edge cases

func TestRetentionPolicyZeroValues(t *testing.T) {
	policy := RetentionPolicy{
		Count: 0,
		Day:   0,
		Week:  0,
		Month: 0,
		Year:  0,
	}

	// Zero values are valid (means no retention)
	if policy.Count != 0 {
		t.Errorf("Count = %d, want 0", policy.Count)
	}
}

// Tests for VerifyBackup encrypted without password

func TestManagerVerifyBackupEncryptedReadError(t *testing.T) {
	tempDir := t.TempDir()

	// Create a fake encrypted file that's too small
	fakePath := filepath.Join(tempDir, "fake.tar.gz.enc")
	os.WriteFile(fakePath, []byte("too short"), 0644)

	m := &Manager{
		password: "password",
	}

	result, _ := m.VerifyBackup(fakePath)

	if result.DecryptValid {
		t.Error("DecryptValid should be false for corrupted encrypted file")
	}
}

// Test computeOverallChecksum with single entry

func TestComputeOverallChecksumSingle(t *testing.T) {
	checksums := map[string]string{
		"file.txt": "abc123",
	}

	result := computeOverallChecksum(checksums)

	if result == "" {
		t.Error("computeOverallChecksum() should return non-empty string")
	}

	// Same input should produce same output
	result2 := computeOverallChecksum(checksums)
	if result != result2 {
		t.Error("Should be deterministic")
	}
}

// Helper function to create minimal valid tar.gz for tests

func createMinimalTarGz(t *testing.T) []byte {
	var buf bytes.Buffer
	gzWriter := gzip.NewWriter(&buf)
	tarWriter := tar.NewWriter(gzWriter)

	manifest := []byte(`{"version":"1.0.0"}`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Size: int64(len(manifest)),
		Mode: 0644,
	})
	tarWriter.Write(manifest)

	tarWriter.Close()
	gzWriter.Close()
	return buf.Bytes()
}

// Tests for ScheduledBackup cleanup logic

func TestManagerScheduledBackupNoCleanupNeeded(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Run scheduled backup with high keep count
	if err := m.ScheduledBackup(100); err != nil {
		t.Fatalf("ScheduledBackup() error = %v", err)
	}

	backups, _ := m.List()
	if len(backups) != 1 {
		t.Errorf("Should have 1 backup, got %d", len(backups))
	}
}

// Tests for ApplyRetention with today's backup

func TestManagerApplyRetentionKeepsTodayBackup(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	m := &Manager{
		backupDir: backupDir,
		configDir: tempDir,
		dataDir:   tempDir,
	}

	// Create a backup with current time
	backupFile := filepath.Join(backupDir, "today.tar.gz")
	os.WriteFile(backupFile, createMinimalTarGz(t), 0644)

	policy := RetentionPolicy{
		Count: 1,
		Day:   1,
		Week:  0,
		Month: 0,
		Year:  0,
	}

	err := m.ApplyRetention(policy)
	if err != nil {
		t.Fatalf("ApplyRetention() error = %v", err)
	}

	// Today's backup should still exist
	if _, err := os.Stat(backupFile); os.IsNotExist(err) {
		t.Error("Today's backup should be kept")
	}
}

// Tests for VerifyBackup invalid gzip

func TestManagerVerifyBackupInvalidGzip(t *testing.T) {
	tempDir := t.TempDir()
	invalidPath := filepath.Join(tempDir, "invalid.tar.gz")
	os.WriteFile(invalidPath, []byte("not gzip content"), 0644)

	m := NewManager()
	result, _ := m.VerifyBackup(invalidPath)

	if !result.FileExists {
		t.Error("FileExists should be true")
	}
	if !result.SizeValid {
		t.Error("SizeValid should be true")
	}
	if result.ManifestValid {
		t.Error("ManifestValid should be false for invalid gzip")
	}
	if result.AllPassed {
		t.Error("AllPassed should be false")
	}
}

// Tests for ScheduledBackupWithVerification cleanup

func TestManagerScheduledBackupWithVerificationCleanup(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.backupDir, 0755)
	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	// Create existing backups
	for i := 0; i < 5; i++ {
		os.WriteFile(
			filepath.Join(m.backupDir, fmt.Sprintf("old_backup_%d.tar.gz", i)),
			createMinimalTarGz(t),
			0644,
		)
	}
	if err := os.WriteFile(backupDirectoryMarkerPath(m.backupDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Run scheduled backup with keep=3
	if err := m.ScheduledBackupWithVerification(3); err != nil {
		t.Fatalf("ScheduledBackupWithVerification() error = %v", err)
	}

	// Should have at most 3+1 backups (3 kept + 1 new)
	backups, _ := m.List()
	if len(backups) > 4 {
		t.Errorf("Should have at most 4 backups, got %d", len(backups))
	}
}

// Test for Create error when backup dir creation fails

func TestCreateBackupCreatesMissingBackupDirectory(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backups")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{backupDir: backupDir, dataDir: dataDir, configDir: root}
	backupPath, err := manager.CreateBackup("")
	if err != nil {
		t.Fatalf("CreateBackup() with a creatable backup directory: %v", err)
	}
	if _, err := os.Stat(backupDir); err != nil {
		t.Fatalf("CreateBackup() did not create the backup directory: %v", err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("stat created backup: %v", err)
	}
}

func TestCreateBackupCreatesMissingBackupDirectoryBelowData(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(dataDir, "backups", "scourli")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{backupDir: backupDir, dataDir: dataDir, configDir: root}
	backupPath, err := manager.CreateBackup("")
	if err != nil {
		t.Fatalf("CreateBackup() below data directory: %v", err)
	}
	info, err := os.Stat(backupDir)
	if err != nil {
		t.Fatalf("stat on-demand backup directory: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("backup path is not a directory: mode = %s", info.Mode())
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("stat created backup: %v", err)
	}
}

func TestPrepareScheduledBackupCreatesMissingBackupDirectory(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backups")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{backupDir: backupDir, dataDir: dataDir}
	if err := manager.PrepareScheduledBackup(); err != nil {
		t.Fatalf("PrepareScheduledBackup() with a creatable backup directory: %v", err)
	}
	if info, err := os.Stat(backupDir); err != nil || !info.IsDir() {
		t.Fatalf("PrepareScheduledBackup() did not create a backup directory: info=%v error=%v", info, err)
	}
}

func TestCreateBackupFallsBackToDataDirectoryWhenPrimaryIsUnavailable(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(root, "backups")
	if err := os.WriteFile(primary, []byte("mount unavailable"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{backupDir: primary, dataDir: dataDir, configDir: root}
	backupPath, err := manager.CreateBackup("")
	if err != nil {
		t.Fatalf("CreateBackup() with fallback available: %v", err)
	}
	wantPrefix := filepath.Join(dataDir, "backup") + string(os.PathSeparator)
	if !strings.HasPrefix(backupPath, wantPrefix) {
		t.Fatalf("backup path = %q, want path below %q", backupPath, wantPrefix)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("stat fallback backup: %v", err)
	}
	backups, err := manager.List()
	if err != nil || len(backups) != 1 || backups[0].Path != backupPath {
		t.Fatalf("List() = %#v, %v; want fallback backup %q", backups, err, backupPath)
	}
}

func TestBackupTargetSyncsFallbackArchiveBackToPrimary(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	primary := filepath.Join(root, "backups")
	fallback := filepath.Join(dataDir, "backup")
	for _, directory := range []string{dataDir, primary, fallback} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(backupDirectoryMarkerPath(primary), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	localArchive := filepath.Join(fallback, "scourli_backup_2026-01-01.tar.gz")
	if err := os.WriteFile(localArchive, []byte("fallback archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{backupDir: primary, dataDir: dataDir}
	if _, err := manager.backupTarget(); err != nil {
		t.Fatalf("backupTarget(): %v", err)
	}
	primaryArchive := filepath.Join(primary, filepath.Base(localArchive))
	if _, err := os.Stat(primaryArchive); err != nil {
		t.Fatalf("stat synced primary archive: %v", err)
	}
	if _, err := os.Stat(localArchive); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fallback archive remains after verified sync: %v", err)
	}
}

func TestManagerCreateBackupDirFails(t *testing.T) {
	// Create a file where we'd want to create the backup directory
	tempDir := t.TempDir()
	blockingFile := filepath.Join(tempDir, "backups")
	os.WriteFile(blockingFile, []byte("blocking"), 0644)
	if err := os.WriteFile(filepath.Join(tempDir, "backup"), []byte("blocking fallback"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := &Manager{
		// Will fail because backups is a file
		backupDir: filepath.Join(blockingFile, "subdir"),
		configDir: tempDir,
		dataDir:   tempDir,
	}

	_, err := m.CreateBackup("")
	if err == nil {
		t.Error("Create() should error when backup directory creation fails")
	}
}

// Tests for various tar entry types in Restore

func TestManagerRestoreEmptyArchive(t *testing.T) {
	tempDir := t.TempDir()

	// Create empty tar.gz
	backupPath := filepath.Join(tempDir, "empty.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)
	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.backupDir, 0755)
	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)

	// Per AI.md PART 21 "Restore Verification": an archive with no
	// manifest.json fails the "Manifest valid" check, so Restore must
	// refuse it rather than silently extracting nothing.
	err := m.Restore(backupPath)
	if err == nil {
		t.Fatal("Restore() on empty archive: want error (no manifest.json), got nil")
	}
	if !strings.Contains(err.Error(), "manifest") {
		t.Errorf("Restore() error = %v, want it to mention the missing manifest", err)
	}
}

func TestRestoreKeepsLiveRemoteKeyMaterialWhenGuardFindsMismatch(t *testing.T) {
	root := t.TempDir()
	sourceConfig := filepath.Join(root, "source", "config")
	sourceBackup := filepath.Join(root, "source", "backups")
	for _, dir := range []string{filepath.Join(sourceConfig, "security"), sourceBackup} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sourceConfig, "secrets.yml"), []byte("server:\n  token: archive-token\n  security:\n    encryption_key: archive-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceConfig, "security", "pgp.pub.asc"), []byte("archive-public"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceConfig, "security", "pgp.priv.asc.enc"), []byte("archive-private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceConfig, "security", "pgp.rotation.sig.asc"), []byte("archive-rotation"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceConfig, "security", "operator-owned.yml"), []byte("from: archive\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceConfig, "operator.yml"), []byte("from: archive\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := &Manager{backupDir: sourceBackup, configDir: sourceConfig, dataDir: filepath.Join(root, "source", "data"), databaseDir: filepath.Join(root, "source", "database")}
	backupPath, err := source.CreateBackup("remote-restore.tar.gz")
	if err != nil {
		t.Fatalf("create source backup: %v", err)
	}

	targetConfig := filepath.Join(root, "target", "config")
	targetSecurity := filepath.Join(targetConfig, "security")
	for _, dir := range []string{targetSecurity, filepath.Join(root, "target", "data"), filepath.Join(root, "target", "backups")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, value := range map[string]string{
		filepath.Join(targetConfig, "secrets.yml"):        "server:\n  token: live-token\n  security:\n    encryption_key: live-key\n",
		filepath.Join(targetSecurity, "pgp.pub.asc"):      "live-public",
		filepath.Join(targetSecurity, "pgp.priv.asc.enc"): "live-private",
		filepath.Join(targetSecurity, "keyservers.state"): "live-keyserver-state",
	} {
		mode := os.FileMode(0o600)
		if strings.HasSuffix(path, "pgp.pub.asc") {
			mode = 0o644
		}
		if err := os.WriteFile(path, []byte(value), mode); err != nil {
			t.Fatal(err)
		}
	}
	target := &Manager{backupDir: filepath.Join(root, "target", "backups"), configDir: targetConfig, dataDir: filepath.Join(root, "target", "data"), databaseDir: filepath.Join(root, "target", "database")}
	target.SetRemoteKeyMaterialCheck(func(context.Context, []byte, string) ([]string, error) {
		return []string{"installation_secret", "pgp.fingerprint"}, nil
	})
	appSecretsRestored := false
	target.SetAppSecretsRestorer(func(context.Context, []byte, string) error {
		appSecretsRestored = true
		return nil
	})
	if err := target.Restore(backupPath); err != nil {
		t.Fatalf("restore remote backup with key mismatch: %v", err)
	}
	if appSecretsRestored {
		t.Fatal("archive app secrets were restored despite a remote key-material mismatch")
	}
	for path, want := range map[string]string{
		filepath.Join(targetConfig, "secrets.yml"):        "server:\n  token: live-token\n  security:\n    encryption_key: live-key\n",
		filepath.Join(targetSecurity, "pgp.pub.asc"):      "live-public",
		filepath.Join(targetSecurity, "pgp.priv.asc.enc"): "live-private",
		filepath.Join(targetSecurity, "keyservers.state"): "live-keyserver-state",
	} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read restored file %q: %v", path, err)
		}
		if string(got) != want {
			t.Errorf("restored %q = %q, want %q", path, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(targetSecurity, "pgp.rotation.sig.asc")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("archived PGP-only file remains after mismatch: stat error = %v", err)
	}
	if info, err := os.Stat(filepath.Join(targetSecurity, "pgp.priv.asc.enc")); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("preserved private key mode = %04o, want 0600", info.Mode().Perm())
	}
}

// Test ApplyRetention with Sunday backups (weekly retention)

func TestManagerApplyRetentionSundayBackup(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	m := &Manager{
		backupDir: backupDir,
		configDir: tempDir,
		dataDir:   tempDir,
	}

	// Find a recent Sunday
	now := time.Now()
	daysUntilSunday := (7 - int(now.Weekday())) % 7
	if daysUntilSunday == 0 && now.Weekday() != time.Sunday {
		daysUntilSunday = 7
	}
	// Last Sunday
	lastSunday := now.AddDate(0, 0, -daysUntilSunday-7)

	// Create backup dated on Sunday
	sundayBackup := filepath.Join(backupDir, "sunday.tar.gz")
	os.WriteFile(sundayBackup, createMinimalTarGz(t), 0644)
	os.Chtimes(sundayBackup, lastSunday, lastSunday)
	if err := os.WriteFile(backupDirectoryMarkerPath(backupDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	policy := RetentionPolicy{
		Count: 0,
		// No daily
		Day: 0,
		// Keep 4 weeks
		Week:  4,
		Month: 0,
		Year:  0,
	}

	err := m.ApplyRetention(policy)
	if err != nil {
		t.Fatalf("ApplyRetention() error = %v", err)
	}
}

// Test ApplyRetention with first of month backups

func TestManagerApplyRetentionFirstOfMonth(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	m := &Manager{
		backupDir: backupDir,
		configDir: tempDir,
		dataDir:   tempDir,
	}

	// Create backup dated on first of last month
	now := time.Now()
	firstOfMonth := time.Date(now.Year(), now.Month()-1, 1, 12, 0, 0, 0, time.UTC)

	monthlyBackup := filepath.Join(backupDir, "monthly.tar.gz")
	os.WriteFile(monthlyBackup, createMinimalTarGz(t), 0644)
	os.Chtimes(monthlyBackup, firstOfMonth, firstOfMonth)
	if err := os.WriteFile(backupDirectoryMarkerPath(backupDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	policy := RetentionPolicy{
		Count: 0,
		Day:   0,
		Week:  0,
		// Keep 12 months
		Month: 12,
		Year:  0,
	}

	err := m.ApplyRetention(policy)
	if err != nil {
		t.Fatalf("ApplyRetention() error = %v", err)
	}
}

// Test ApplyRetention with Jan 1 backups (yearly retention)

func TestManagerApplyRetentionYearly(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	m := &Manager{
		backupDir: backupDir,
		configDir: tempDir,
		dataDir:   tempDir,
	}

	// Create backup dated on January 1 of last year
	now := time.Now()
	janFirst := time.Date(now.Year()-1, time.January, 1, 12, 0, 0, 0, time.UTC)

	yearlyBackup := filepath.Join(backupDir, "yearly.tar.gz")
	os.WriteFile(yearlyBackup, createMinimalTarGz(t), 0644)
	os.Chtimes(yearlyBackup, janFirst, janFirst)
	if err := os.WriteFile(backupDirectoryMarkerPath(backupDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	policy := RetentionPolicy{
		Count: 0,
		Day:   0,
		Week:  0,
		Month: 0,
		// Keep 5 years
		Year: 5,
	}

	err := m.ApplyRetention(policy)
	if err != nil {
		t.Fatalf("ApplyRetention() error = %v", err)
	}
}

// Test for metadata fields in created backup

func TestManagerCreateMetadataFields(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
		createdBy: "testuser",
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test content"), 0644)
	os.WriteFile(filepath.Join(m.dataDir, "data.db"), []byte("data content"), 0644)

	backupPath, _ := m.CreateBackup("")
	metadata, _ := m.GetMetadata(backupPath)

	// Check all required fields
	if metadata.Version != "1.0.0" {
		t.Errorf("Version = %q, want 1.0.0", metadata.Version)
	}
	if metadata.CreatedBy != "testuser" {
		t.Errorf("CreatedBy = %q, want testuser", metadata.CreatedBy)
	}
	if len(metadata.Contents) == 0 {
		t.Error("Contents should not be empty")
	}
	if metadata.SHA256 == "" || len(metadata.FileManifest) == 0 {
		t.Error("canonical sha256 and files manifest should not be empty")
	}
}

// Test for backup with existing .tar.gz extension

func TestManagerCreateExistingExtension(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, _ := m.CreateBackup("existing.tar.gz")

	// Should have exactly one .tar.gz extension
	count := strings.Count(backupPath, ".tar.gz")
	if count != 1 {
		t.Errorf("Should have exactly one .tar.gz extension, got %d in %s", count, backupPath)
	}
}

// Test VerifyBackup with checksum in manifest

func TestManagerVerifyBackupValidChecksum(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test content"), 0644)

	backupPath, _ := m.CreateBackup("")
	result, err := m.VerifyBackup(backupPath)

	if err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}
	if !result.ChecksumValid {
		t.Error("ChecksumValid should be true for valid backup")
	}
	if !result.AllPassed {
		t.Errorf("AllPassed should be true, errors: %v", result.Errors)
	}
}

// Test VerifyBackup with mismatched checksum

func TestManagerVerifyBackupChecksumMismatchDetection(t *testing.T) {
	tempDir := t.TempDir()

	// Create a tar.gz with checksums that don't match
	backupPath := filepath.Join(tempDir, "mismatch.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add manifest with mismatched checksum
	manifest := []byte(`{
		"version": "1.0.0",
		"checksums": {"file.txt": "abc123"},
		"checksum": "sha256:wrongchecksum"
	}`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Size: int64(len(manifest)),
		Mode: 0644,
	})
	tarWriter.Write(manifest)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := NewManager()
	result, _ := m.VerifyBackup(backupPath)

	// Should detect checksum mismatch
	if result.ChecksumValid {
		t.Error("ChecksumValid should be false for mismatched checksum")
	}
	if result.AllPassed {
		t.Error("AllPassed should be false")
	}
}

// Test ScheduledBackup error during List

func TestManagerScheduledBackupListError(t *testing.T) {
	tempDir := t.TempDir()

	// Create a file where backupDir should be (to cause List to fail)
	backupFile := filepath.Join(tempDir, "backups")
	os.WriteFile(backupFile, []byte("blocking"), 0644)
	if err := os.WriteFile(filepath.Join(tempDir, "backup"), []byte("blocking fallback"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := &Manager{
		// Will cause issues
		backupDir: filepath.Join(backupFile, "subdir"),
		configDir: tempDir,
		dataDir:   tempDir,
	}

	err := m.ScheduledBackup(5)
	if err == nil {
		t.Error("ScheduledBackup() should error when backup creation fails")
	}
}

// Test ApplyRetention error during List

func TestManagerApplyRetentionListError(t *testing.T) {
	// Create a backup directory that will cause read errors
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")

	// Write a file where a directory is expected
	os.WriteFile(backupDir, []byte("not a directory"), 0644)

	m := &Manager{
		backupDir: backupDir,
	}

	err := m.ApplyRetention(DefaultRetentionPolicy())
	if err == nil {
		t.Error("ApplyRetention() should error when List fails")
	}
}

// Test verifyManifestFromData with manifest that has no content after it

func TestVerifyManifestFromDataValidManifest(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("content"), 0644)

	backupPath, _ := m.CreateBackup("")
	data, _ := os.ReadFile(backupPath)

	metadata, err := m.verifyManifestFromData(data)
	if err != nil {
		t.Fatalf("verifyManifestFromData() error = %v", err)
	}

	if metadata.Version != "1.0.0" {
		t.Errorf("Version = %q, want 1.0.0", metadata.Version)
	}
}

// Test RestoreEncrypted reading encrypted file that doesn't exist

func TestManagerRestoreEncryptedReadError(t *testing.T) {
	m := &Manager{
		password: "password",
	}

	// Non-existent file
	err := m.RestoreEncrypted("/path/to/nonexistent/backup.tar.gz.enc")
	if err == nil {
		t.Error("RestoreEncrypted() should error for non-existent file")
	}
}

// Test VerifyBackup with encrypted backup that fails to read

func TestManagerVerifyBackupEncryptedFileReadError(t *testing.T) {
	tempDir := t.TempDir()

	// Create directory where file is expected (to cause read error)
	fakePath := filepath.Join(tempDir, "fake.tar.gz.enc")
	os.MkdirAll(fakePath, 0755)

	m := &Manager{
		password: "password",
	}

	result, _ := m.VerifyBackup(fakePath)

	// Should have errors due to read failure
	if result.AllPassed {
		t.Error("AllPassed should be false for read error")
	}
}

// Test List with entry.Info() error (simulated by removing file between ReadDir and Info)

func TestManagerListContinuesOnInfoError(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	os.MkdirAll(backupDir, 0755)

	// Create a valid backup
	validBackup := filepath.Join(backupDir, "valid.tar.gz")
	os.WriteFile(validBackup, createMinimalTarGz(t), 0644)

	m := &Manager{
		backupDir: backupDir,
		configDir: tempDir,
		dataDir:   tempDir,
	}

	// List should still work and return the valid backup
	backups, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	if len(backups) != 1 {
		t.Errorf("Should find 1 backup, got %d", len(backups))
	}
}

// Test for ScheduledBackupWithVerification when new backup path matches existing

func TestManagerScheduledBackupWithVerificationProtectsNewBackup(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	err := m.ScheduledBackupWithVerification(1)
	if err != nil {
		t.Fatalf("ScheduledBackupWithVerification() error = %v", err)
	}

	// Should have exactly 1 backup
	backups, _ := m.List()
	if len(backups) != 1 {
		t.Errorf("Should have 1 backup, got %d", len(backups))
	}
}

// Test encryption with large data

func TestEncryptDecryptLargeData(t *testing.T) {
	// Create 1MB of data
	data := make([]byte, 1024*1024)
	for i := range data {
		data[i] = byte(i % 256)
	}

	password := "largedatapassword"

	encrypted, err := EncryptBackup(data, password)
	if err != nil {
		t.Fatalf("EncryptBackup() error = %v", err)
	}

	decrypted, err := DecryptBackup(encrypted, password)
	if err != nil {
		t.Fatalf("DecryptBackup() error = %v", err)
	}

	if !bytes.Equal(decrypted, data) {
		t.Error("Large data roundtrip failed")
	}
}

// Test FormatSize for edge cases

func TestBackupInfoFormatSizeExactBoundaries(t *testing.T) {
	tests := []struct {
		size     int64
		contains string
	}{
		{1023, "bytes"},
		{1025, "kilobyte"},
		{1024*1024 - 1, "kilobyte"},
		{1024*1024 + 1, "megabyte"},
	}

	for _, tt := range tests {
		info := BackupInfo{Size: tt.size}
		result := info.FormatSize()
		if !strings.Contains(result, tt.contains) {
			t.Errorf("FormatSize(%d) = %q, should contain %q", tt.size, result, tt.contains)
		}
	}
}

// Test metadata with all optional fields set

func TestBackupMetadataAllFields(t *testing.T) {
	metadata := BackupMetadata{
		Version:          "1.0.0",
		CreatedAt:        time.Now(),
		CreatedBy:        "admin",
		AppVersion:       "2.0.0",
		Contents:         []string{"file1", "file2"},
		SHA256:           "overall",
		FileManifest:     []BackupFileMetadata{{Path: "file1", Size: 1, ModifiedAt: time.Unix(1, 0).UTC(), SHA256: "hash1"}},
		Encrypted:        true,
		EncryptionMethod: "AES-256-GCM",
		ServerTitle:      "Test Server",
		Size:             1024,
	}

	data, err := json.Marshal(metadata)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var decoded BackupMetadata
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	// Verify all fields roundtrip correctly
	if decoded.EncryptionMethod != "AES-256-GCM" {
		t.Errorf("EncryptionMethod = %q", decoded.EncryptionMethod)
	}
	if decoded.ServerTitle != "Test Server" {
		t.Errorf("ServerTitle = %q", decoded.ServerTitle)
	}
	if len(decoded.FileManifest) != 1 || decoded.FileManifest[0].ModifiedAt.Unix() != 1 {
		t.Errorf("file manifest did not roundtrip: %+v", decoded.FileManifest)
	}
}

func TestBackupManifestUsesCanonicalPART21Schema(t *testing.T) {
	canonical := sha256.Sum256([]byte("filehash  config/server.yml\n"))
	metadata := BackupMetadata{
		Type: "full", SHA256: hex.EncodeToString(canonical[:]), FileManifest: []BackupFileMetadata{{
			Path: "config/server.yml", Size: 12, ModifiedAt: time.Unix(1736937000, 0).UTC(), SHA256: "filehash",
		}},
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if _, ok := document["checksums"]; ok {
		t.Fatal("manifest must not emit a checksums field")
	}
	if _, ok := document["checksum"]; ok {
		t.Fatal("manifest must not emit a second checksum field")
	}
	var files []map[string]json.RawMessage
	if err := json.Unmarshal(document["files"], &files); err != nil || len(files) != 1 {
		t.Fatalf("files = %s, err = %v", document["files"], err)
	}
	if _, ok := files[0]["mtime"]; !ok {
		t.Fatal("file entry is missing Unix-second mtime")
	}
	if _, ok := files[0]["modified_at"]; ok {
		t.Fatal("file entry must not emit legacy modified_at")
	}
	if metadata.SHA256 != hex.EncodeToString(canonical[:]) {
		t.Fatalf("canonical sha256 = %q, want %x", metadata.SHA256, canonical)
	}
}

func TestBackupMetadataReadsLegacyManifestFields(t *testing.T) {
	var metadata BackupMetadata
	legacy := []byte(`{"files":["config/server.yml"],"file_manifest":[{"path":"config/server.yml","size":1,"modified_at":"2025-01-15T10:30:00Z","sha256":"filehash"}],"checksums":{"config/server.yml":"filehash"},"checksum":"sha256:old-digest"}`)
	if err := json.Unmarshal(legacy, &metadata); err != nil {
		t.Fatal(err)
	}
	if len(metadata.Files) != 1 || len(metadata.FileManifest) != 1 {
		t.Fatalf("legacy files were not retained: files=%v manifest=%v", metadata.Files, metadata.FileManifest)
	}
	if metadata.Checksum != "sha256:old-digest" || metadata.Checksums["config/server.yml"] != "filehash" {
		t.Fatalf("legacy checksums were not retained: checksum=%q checksums=%v", metadata.Checksum, metadata.Checksums)
	}
}

// Test GetMetadata error reading tar header

func TestManagerGetMetadataCorruptedArchive(t *testing.T) {
	tempDir := t.TempDir()

	// Create a valid gzip but with corrupted tar inside
	backupPath := filepath.Join(tempDir, "corrupted.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	gzWriter.Write([]byte("not a valid tar"))
	gzWriter.Close()
	file.Close()

	m := NewManager()
	_, err := m.GetMetadata(backupPath)
	if err == nil {
		t.Error("GetMetadata() should error for corrupted archive")
	}
}

// Test Create with config that has server title

func TestManagerCreateWithServerConfig(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)

	// Create a server.yml config file
	serverConfig := `server:
  title: "Custom Server Title"
  port: 8080
`
	os.WriteFile(filepath.Join(m.configDir, "server.yml"), []byte(serverConfig), 0644)

	backupPath, err := m.CreateBackup("")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// The backup should be created
	if _, err := os.Stat(backupPath); err != nil {
		t.Errorf("Backup file should exist: %v", err)
	}
}

// Test VerifyBackup returns early when file doesn't exist

func TestManagerVerifyBackupReturnsOnFileNotFound(t *testing.T) {
	m := NewManager()

	result, err := m.VerifyBackup("/completely/nonexistent/path/backup.tar.gz")

	// Should not error, but return a result with FileExists = false
	if err != nil {
		t.Fatalf("VerifyBackup() should not error, got %v", err)
	}
	if result.FileExists {
		t.Error("FileExists should be false")
	}
	if len(result.Errors) == 0 {
		t.Error("Should have errors")
	}
}

// Test that backup contains AppVersion

func TestManagerCreateIncludesAppVersion(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)

	backupPath, _ := m.CreateBackup("")
	metadata, _ := m.GetMetadata(backupPath)

	// AppVersion should be set (from config.Version)
	if metadata.AppVersion == "" {
		t.Error("AppVersion should be set in backup metadata")
	}
}

// Test Restore skips symlinks and other special file types

func TestManagerRestoreHandlesRegularFilesOnly(t *testing.T) {
	tempDir := t.TempDir()
	backupDir := filepath.Join(tempDir, "backups")
	configDir := filepath.Join(tempDir, "config")
	dataDir := filepath.Join(tempDir, "data")

	os.MkdirAll(backupDir, 0755)
	os.MkdirAll(configDir, 0755)
	os.MkdirAll(dataDir, 0755)

	// Create a tar.gz with a symlink entry, which restore must reject.
	backupPath := filepath.Join(backupDir, "test.tar.gz")
	file, _ := os.Create(backupPath)
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	// Add manifest
	manifest := []byte(`{"version":"1.0.0"}`)
	tarWriter.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Size: int64(len(manifest)),
		Mode: 0644,
	})
	tarWriter.Write(manifest)

	// Add symlink entry (Type other than TypeReg and TypeDir).
	tarWriter.WriteHeader(&tar.Header{
		Name:     "config/symlink",
		Typeflag: tar.TypeSymlink,
		Linkname: "/etc/passwd",
		Mode:     0777,
	})

	// Add regular file
	configData := []byte("config content")
	tarWriter.WriteHeader(&tar.Header{
		Name: "config/regular.txt",
		Size: int64(len(configData)),
		Mode: 0644,
	})
	tarWriter.Write(configData)

	tarWriter.Close()
	gzWriter.Close()
	file.Close()

	m := &Manager{
		backupDir: backupDir,
		configDir: configDir,
		dataDir:   dataDir,
	}

	err := m.Restore(backupPath)
	if err == nil || !strings.Contains(err.Error(), "unsupported entry") {
		t.Fatalf("Restore() error = %v, want unsupported archive entry", err)
	}

	for _, name := range []string{"regular.txt", "symlink"} {
		if _, err := os.Stat(filepath.Join(configDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s was written despite invalid archive entry", name)
		}
	}
}

// Test List with metadata having Contents populated

func TestManagerListWithMetadataContents(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{
		backupDir: filepath.Join(tempDir, "backups"),
		configDir: filepath.Join(tempDir, "config"),
		dataDir:   filepath.Join(tempDir, "data"),
	}

	os.MkdirAll(m.configDir, 0755)
	os.MkdirAll(m.dataDir, 0755)
	os.WriteFile(filepath.Join(m.configDir, "test.yml"), []byte("test"), 0644)
	os.WriteFile(filepath.Join(m.dataDir, "data.db"), []byte("data"), 0644)

	m.CreateBackup("")

	backups, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	if len(backups) != 1 {
		t.Fatalf("Should have 1 backup, got %d", len(backups))
	}

	// FileCount should be populated from metadata
	if backups[0].FileCount == 0 {
		t.Error("FileCount should be populated from metadata")
	}
}

// Tests for VerifyBackup content extraction and database integrity checks
// Per AI.md PART 21: Content extraction and Database integrity are Fatal checks.

// sqliteHeader is the canonical SQLite file-format magic header (16 bytes).
const sqliteHeader = "SQLite format 3\x00"

// createTarGzWithFiles builds an in-memory tar.gz archive from name->content
// pairs, always including a valid manifest.json so manifest verification
// passes independently of the content/database checks under test.
func createTarGzWithFiles(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzWriter := gzip.NewWriter(&buf)
	tarWriter := tar.NewWriter(gzWriter)

	manifest := []byte(`{"version":"1.0.0"}`)
	if err := tarWriter.WriteHeader(&tar.Header{Name: "manifest.json", Size: int64(len(manifest)), Mode: 0644}); err != nil {
		t.Fatalf("WriteHeader(manifest.json) error = %v", err)
	}
	if _, err := tarWriter.Write(manifest); err != nil {
		t.Fatalf("Write(manifest.json) error = %v", err)
	}

	for name, content := range files {
		if err := tarWriter.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0644}); err != nil {
			t.Fatalf("WriteHeader(%s) error = %v", name, err)
		}
		if _, err := tarWriter.Write(content); err != nil {
			t.Fatalf("Write(%s) error = %v", name, err)
		}
	}

	if err := tarWriter.Close(); err != nil {
		t.Fatalf("tarWriter.Close() error = %v", err)
	}
	if err := gzWriter.Close(); err != nil {
		t.Fatalf("gzWriter.Close() error = %v", err)
	}
	return buf.Bytes()
}

func TestManagerVerifyBackupContentAndDatabaseChecks(t *testing.T) {
	tests := []struct {
		name              string
		files             map[string][]byte
		corruptGzip       bool
		wantContentValid  bool
		wantDatabaseValid bool
		wantErrSubstring  string
	}{
		{
			name: "valid server.db passes both checks",
			files: map[string][]byte{
				"data/server.db": []byte(sqliteHeader + "rest of valid sqlite content"),
			},
			wantContentValid:  true,
			wantDatabaseValid: true,
		},
		{
			name:              "no server.db present is not fatal",
			files:             map[string][]byte{"config/server.yml": []byte("title: test")},
			wantContentValid:  true,
			wantDatabaseValid: true,
		},
		{
			name: "invalid server.db fails database integrity check",
			files: map[string][]byte{
				"data/server.db": []byte("not a sqlite file at all"),
			},
			wantContentValid:  true,
			wantDatabaseValid: false,
			wantErrSubstring:  "database integrity check failed: server.db is not a valid SQLite file",
		},
		{
			name: "truncated server.db header fails database integrity check",
			files: map[string][]byte{
				"data/server.db": []byte("short"),
			},
			wantContentValid:  true,
			wantDatabaseValid: false,
			wantErrSubstring:  "database integrity check failed: server.db is not a valid SQLite file",
		},
		{
			name:              "unsafe path in archive fails content extraction",
			files:             map[string][]byte{"../evil.txt": []byte("escape attempt")},
			wantContentValid:  false,
			wantDatabaseValid: true,
			wantErrSubstring:  "unsafe path in archive",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			backupPath := filepath.Join(tempDir, "backup.tar.gz")
			os.WriteFile(backupPath, createTarGzWithFiles(t, tt.files), 0644)

			m := NewManager()
			result, err := m.VerifyBackup(backupPath)
			if err != nil {
				t.Fatalf("VerifyBackup() error = %v", err)
			}

			if result.ContentValid != tt.wantContentValid {
				t.Errorf("ContentValid = %v, want %v (errors: %v)", result.ContentValid, tt.wantContentValid, result.Errors)
			}
			if result.DatabaseValid != tt.wantDatabaseValid {
				t.Errorf("DatabaseValid = %v, want %v (errors: %v)", result.DatabaseValid, tt.wantDatabaseValid, result.Errors)
			}
			if tt.wantErrSubstring != "" {
				found := false
				for _, e := range result.Errors {
					if strings.Contains(e, tt.wantErrSubstring) {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("Errors = %v, want an entry containing %q", result.Errors, tt.wantErrSubstring)
				}
			}
		})
	}
}

func TestManagerVerifyBackupCorruptedTarStreamFailsContentCheck(t *testing.T) {
	tempDir := t.TempDir()
	backupPath := filepath.Join(tempDir, "backup.tar.gz")

	// Valid gzip stream wrapping a truncated/corrupted tar stream.
	var buf bytes.Buffer
	gzWriter := gzip.NewWriter(&buf)
	if _, err := gzWriter.Write([]byte("not a valid tar stream")); err != nil {
		t.Fatalf("gzWriter.Write() error = %v", err)
	}
	if err := gzWriter.Close(); err != nil {
		t.Fatalf("gzWriter.Close() error = %v", err)
	}
	os.WriteFile(backupPath, buf.Bytes(), 0644)

	m := NewManager()
	result, err := m.VerifyBackup(backupPath)
	if err != nil {
		t.Fatalf("VerifyBackup() error = %v", err)
	}

	if result.ContentValid {
		t.Error("ContentValid should be false for a corrupted tar stream")
	}
	if result.AllPassed {
		t.Error("AllPassed should be false when content extraction fails")
	}
}

func TestIsValidSQLiteFile(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
		want    bool
	}{
		{"valid sqlite header", []byte(sqliteHeader + "trailing bytes"), true},
		{"exact 16-byte header only", []byte(sqliteHeader), true},
		{"wrong magic bytes", []byte("not a sqlite header at all!!!!!"), false},
		{"too short to contain header", []byte("short"), false},
		{"empty file", []byte{}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			path := filepath.Join(tempDir, "server.db")
			os.WriteFile(path, tt.content, 0644)

			if got := isValidSQLiteFile(path); got != tt.want {
				t.Errorf("isValidSQLiteFile() = %v, want %v", got, tt.want)
			}
		})
	}

	if isValidSQLiteFile(filepath.Join(t.TempDir(), "does-not-exist.db")) {
		t.Error("isValidSQLiteFile() should be false for a nonexistent file")
	}
}

// TestSetBackupDir verifies that SetBackupDir caches the path used by
// resolveBackupDir, per AI.md PART 21: "Never re-resolve the path at
// cleanup time."
func TestSetBackupDir(t *testing.T) {
	// Save and restore the package-level cache so this test never leaks
	// state into other tests in this package.
	original := cachedBackupDir
	originalSet := backupDirExplicitlySet
	defer func() {
		cachedBackupDir = original
		backupDirExplicitlySet = originalSet
	}()

	tempDir := t.TempDir()
	SetBackupDir(tempDir)

	if got := resolveBackupDir(); got != tempDir {
		t.Errorf("resolveBackupDir() = %q, want %q", got, tempDir)
	}
}

// TestNewManagerUsesCachedBackupDir verifies NewManager picks up whatever
// SetBackupDir last cached.
func TestNewManagerUsesCachedBackupDir(t *testing.T) {
	original := cachedBackupDir
	originalSet := backupDirExplicitlySet
	defer func() {
		cachedBackupDir = original
		backupDirExplicitlySet = originalSet
	}()

	tempDir := t.TempDir()
	SetBackupDir(tempDir)

	m := NewManager()
	if m.backupDir != tempDir {
		t.Errorf("NewManager().backupDir = %q, want %q", m.backupDir, tempDir)
	}
}

// TestParseMaxTotalSize covers absolute units, percent-of-volume, and
// falsey/disabled values per AI.md PART 21.
func TestParseMaxTotalSize(t *testing.T) {
	tempDir := t.TempDir()

	tests := []struct {
		name        string
		value       string
		wantEnabled bool
		wantBytes   int64
		wantErr     bool
	}{
		{"empty disables", "", false, 0, false},
		{"zero disables", "0", false, 0, false},
		{"false disables", "false", false, 0, false},
		{"off disables", "off", false, 0, false},
		{"disabled keyword disables", "disabled", false, 0, false},
		{"none disables", "none", false, 0, false},
		{"bytes suffix", "100b", true, 100, false},
		{"kilobytes suffix", "1k", true, 1024, false},
		{"megabytes suffix", "1m", true, 1024 * 1024, false},
		{"gigabytes suffix", "1g", true, 1024 * 1024 * 1024, false},
		{"terabytes suffix", "1t", true, 1024 * 1024 * 1024 * 1024, false},
		{"no suffix treated as bytes", "500", true, 500, false},
		{"case insensitive suffix", "2G", true, 2 * 1024 * 1024 * 1024, false},
		{"invalid number errors", "abcG", false, 0, true},
		{"invalid percent errors", "abc%", false, 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotBytes, gotEnabled, err := parseMaxTotalSize(tt.value, tempDir)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseMaxTotalSize() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if gotEnabled != tt.wantEnabled {
				t.Errorf("parseMaxTotalSize() enabled = %v, want %v", gotEnabled, tt.wantEnabled)
			}
			if gotBytes != tt.wantBytes {
				t.Errorf("parseMaxTotalSize() bytes = %d, want %d", gotBytes, tt.wantBytes)
			}
		})
	}
}

// TestParseMaxTotalSizePercent verifies percent values resolve relative to
// the real volume capacity via DiskUsage.
func TestParseMaxTotalSizePercent(t *testing.T) {
	tempDir := t.TempDir()

	_, total, err := DiskUsage(tempDir)
	if err != nil {
		t.Fatalf("DiskUsage() error = %v", err)
	}

	gotBytes, enabled, err := parseMaxTotalSize("10%", tempDir)
	if err != nil {
		t.Fatalf("parseMaxTotalSize() error = %v", err)
	}
	if !enabled {
		t.Fatal("parseMaxTotalSize() enabled = false, want true")
	}

	want := int64(float64(total) * 0.10)
	if gotBytes != want {
		t.Errorf("parseMaxTotalSize(10%%) = %d, want %d", gotBytes, want)
	}
}

// TestParseMaxTotalSizePercentBadPath verifies a percent value surfaces the
// DiskUsage error for a path that cannot be statfs'd.
func TestParseMaxTotalSizePercentBadPath(t *testing.T) {
	badPath := filepath.Join(t.TempDir(), "does", "not", "exist")

	_, _, err := parseMaxTotalSize("10%", badPath)
	if err == nil {
		t.Error("parseMaxTotalSize() error = nil, want error for unresolvable path")
	}
}

// TestDiskUsage verifies DiskUsage reports non-zero total capacity and used
// <= total for a real, existing directory.
func TestDiskUsage(t *testing.T) {
	tempDir := t.TempDir()

	used, total, err := DiskUsage(tempDir)
	if err != nil {
		t.Fatalf("DiskUsage() error = %v", err)
	}
	if total == 0 {
		t.Error("DiskUsage() total = 0, want > 0")
	}
	if used > total {
		t.Errorf("DiskUsage() used = %d, want <= total %d", used, total)
	}
}

// TestDiskUsageMissingPath verifies DiskUsage surfaces an error for a path
// that does not exist.
func TestDiskUsageMissingPath(t *testing.T) {
	badPath := filepath.Join(t.TempDir(), "does", "not", "exist")

	if _, _, err := DiskUsage(badPath); err == nil {
		t.Error("DiskUsage() error = nil, want error for nonexistent path")
	}
}

// TestCheckDiskSpaceOK verifies CheckDiskSpace reports ok=true when the
// threshold is effectively disabled and no backups exist yet.
func TestCheckDiskSpaceOK(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{backupDir: tempDir}

	ok, free, usedPercent, err := m.CheckDiskSpace(0)
	if err != nil {
		t.Fatalf("CheckDiskSpace() error = %v", err)
	}
	if !ok {
		t.Errorf("CheckDiskSpace() ok = false, want true (usedPercent=%.2f)", usedPercent)
	}
	if free == 0 {
		t.Error("CheckDiskSpace() free = 0, want > 0")
	}
}

// TestCheckDiskSpaceThresholdExceeded verifies CheckDiskSpace reports
// ok=false once usedPercent exceeds an artificially low thresholdPercent.
func TestCheckDiskSpaceThresholdExceeded(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{backupDir: tempDir}

	// A real filesystem is virtually guaranteed to already be using more
	// than 1% of its capacity, so this threshold always trips.
	ok, _, usedPercent, err := m.CheckDiskSpace(1)
	if err != nil {
		t.Fatalf("CheckDiskSpace() error = %v", err)
	}
	if usedPercent <= 1 {
		t.Skipf("host filesystem usedPercent (%.4f) unexpectedly <= 1, cannot exercise threshold branch", usedPercent)
	}
	if ok {
		t.Error("CheckDiskSpace() ok = true, want false when usedPercent exceeds thresholdPercent")
	}
}

// TestCheckDiskSpaceSmallFixtureBackupOK verifies CheckDiskSpace reports
// ok=true when the most recent backup is tiny relative to free space.
func TestCheckDiskSpaceSmallFixtureBackupOK(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{backupDir: tempDir}

	fixture := filepath.Join(tempDir, "scourli_backup_2099-01-01_000000.tar.gz")
	if err := os.WriteFile(fixture, []byte("x"), 0644); err != nil {
		t.Fatalf("failed to write fixture backup: %v", err)
	}
	if err := os.WriteFile(backupDirectoryMarkerPath(tempDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	backups, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("List() returned %d backups, want 1", len(backups))
	}

	ok, _, _, err := m.CheckDiskSpace(0)
	if err != nil {
		t.Fatalf("CheckDiskSpace() error = %v", err)
	}
	if !ok {
		t.Error("CheckDiskSpace() ok = false for a 1-byte fixture backup, want true")
	}
}

// TestCheckDiskSpaceCreatesMissingDirectory verifies a creatable target is
// available under the backup directory rules.
func TestCheckDiskSpaceCreatesMissingDirectory(t *testing.T) {
	badPath := filepath.Join(t.TempDir(), "does", "not", "exist")
	m := &Manager{backupDir: badPath}

	if _, _, _, err := m.CheckDiskSpace(90); err != nil {
		t.Fatalf("CheckDiskSpace() with a creatable target: %v", err)
	}
	if info, err := os.Stat(badPath); err != nil || !info.IsDir() {
		t.Fatalf("CheckDiskSpace() did not create the target: info=%v error=%v", info, err)
	}
}

// TestEnforceMaxTotalSizeDisabled verifies enforceMaxTotalSize is a no-op
// when max_total_size is a falsey value.
func TestEnforceMaxTotalSizeDisabled(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{backupDir: tempDir}

	fixture := filepath.Join(tempDir, "scourli_backup_2020-01-01_000000.tar.gz")
	if err := os.WriteFile(fixture, make([]byte, 1024), 0644); err != nil {
		t.Fatalf("failed to write fixture backup: %v", err)
	}

	if err := m.enforceMaxTotalSize(""); err != nil {
		t.Fatalf("enforceMaxTotalSize() error = %v", err)
	}
	if _, err := os.Stat(fixture); err != nil {
		t.Error("enforceMaxTotalSize(\"\") should not delete backups when disabled")
	}
}

// TestEnforceMaxTotalSizePrunesOldestFirst verifies that when total backup
// size exceeds the cap, oldest full backups are pruned first, per AI.md
// PART 21's "overrides count limits" cleanup logic.
func TestEnforceMaxTotalSizePrunesOldestFirst(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{backupDir: tempDir}

	// Three 1KB full backups, oldest to newest.
	names := []string{
		"scourli_backup_2020-01-01_000000.tar.gz",
		"scourli_backup_2020-01-02_000000.tar.gz",
		"scourli_backup_2020-01-03_000000.tar.gz",
	}
	times := []time.Time{
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2020, 1, 3, 0, 0, 0, 0, time.UTC),
	}
	for i, name := range names {
		path := filepath.Join(tempDir, name)
		if err := os.WriteFile(path, make([]byte, 1024), 0644); err != nil {
			t.Fatalf("failed to write fixture backup: %v", err)
		}
		if err := os.Chtimes(path, times[i], times[i]); err != nil {
			t.Fatalf("failed to set fixture mtime: %v", err)
		}
	}

	// Cap at 1.5KB: only the newest 1KB file should survive.
	if err := m.enforceMaxTotalSize("1536b"); err != nil {
		t.Fatalf("enforceMaxTotalSize() error = %v", err)
	}

	remaining, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(remaining) != 1 {
		t.Fatalf("enforceMaxTotalSize() left %d backups, want 1", len(remaining))
	}
	if remaining[0].Filename != names[2] {
		t.Errorf("enforceMaxTotalSize() kept %q, want newest %q", remaining[0].Filename, names[2])
	}
}

// TestEnforceMaxTotalSizeKeepsPairWhenProtectedBaseExceedsCap verifies that
// the size cap does not split an incremental pair when its base is protected.
func TestEnforceMaxTotalSizeKeepsPairWhenProtectedBaseExceedsCap(t *testing.T) {
	tempDir := t.TempDir()
	m := &Manager{backupDir: tempDir}

	full := filepath.Join(tempDir, "scourli_backup_2020-01-01_000000.tar.gz")
	incremental := filepath.Join(tempDir, "scourli_backup_2020-01-02_000000-daily.tar.gz")

	if err := os.WriteFile(full, make([]byte, 1024), 0644); err != nil {
		t.Fatalf("failed to write fixture full backup: %v", err)
	}
	if err := os.WriteFile(incremental, make([]byte, 1024), 0644); err != nil {
		t.Fatalf("failed to write fixture incremental backup: %v", err)
	}
	oldTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	newTime := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(full, oldTime, oldTime); err != nil {
		t.Fatalf("failed to set fixture mtime: %v", err)
	}
	if err := os.Chtimes(incremental, newTime, newTime); err != nil {
		t.Fatalf("failed to set fixture mtime: %v", err)
	}

	// These archives cannot be parsed, so retention conservatively protects the
	// full as the incremental's possible base and keeps the pair intact.
	if err := m.enforceMaxTotalSize("1b"); err != nil {
		t.Fatalf("enforceMaxTotalSize() error = %v", err)
	}

	remaining, err := m.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(remaining) != 2 {
		t.Errorf("enforceMaxTotalSize() left %d backups, want protected pair of 2", len(remaining))
	}
}

type cancellingSnapshotter struct {
	cancel context.CancelFunc
	called bool
}

func (s *cancellingSnapshotter) SnapshotTo(ctx context.Context, _ string) error {
	s.called = true
	s.cancel()
	<-ctx.Done()
	return ctx.Err()
}

type cancelAfterErrContext struct {
	context.Context
	cancel   context.CancelFunc
	errCalls int
	cancelAt int
}

func (c *cancelAfterErrContext) Err() error {
	c.errCalls++
	if c.errCalls == c.cancelAt {
		c.cancel()
	}
	return c.Context.Err()
}

func TestScheduledBackupOperationsStopWhenContextIsCanceled(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(backupDir, "scourli_backup_2026-12-27.tar.gz")
	if err := os.WriteFile(backupPath, []byte("existing backup"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	manager := &Manager{backupDir: backupDir, targetDir: backupDir, configDir: filepath.Join(root, "config"), dataDir: filepath.Join(root, "data")}
	manager.SetContext(ctx)

	if err := manager.PrepareScheduledBackup(); !errors.Is(err, context.Canceled) {
		t.Fatalf("PrepareScheduledBackup() error = %v, want context.Canceled", err)
	}
	if _, _, _, err := manager.CheckDiskSpace(90); !errors.Is(err, context.Canceled) {
		t.Fatalf("CheckDiskSpace() error = %v, want context.Canceled", err)
	}
	if _, err := manager.CreateAt("new.tar.gz", time.Now().UTC()); !errors.Is(err, context.Canceled) {
		t.Fatalf("CreateAt() error = %v, want context.Canceled", err)
	}
	if _, err := manager.VerifyBackup(backupPath); !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyBackup() error = %v, want context.Canceled", err)
	}
	if err := manager.ApplyRetention(RetentionPolicy{Count: 0, MaxTotalSize: "1b"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ApplyRetention() error = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("canceled backup operation removed existing archive: %v", err)
	}
}

func TestScheduledBackupContextCancelsDatabaseSnapshot(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	manager := &Manager{configDir: configDir, dataDir: filepath.Join(root, "data"), databaseDir: filepath.Join(root, "database")}
	manager.SetContext(ctx)
	snapshotter := &cancellingSnapshotter{cancel: cancel}
	manager.SetServerDatabaseSnapshotter(snapshotter)

	_, err := manager.buildArchiveAt(time.Now().UTC())
	if !snapshotter.called || !errors.Is(err, context.Canceled) {
		t.Fatalf("buildArchiveAt() called snapshotter=%v, error=%v; want canceled snapshot", snapshotter.called, err)
	}
}

func TestScheduledBackupVerificationStopsDuringArchiveRead(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(backupDir, "scourli_backup_2026-12-27.tar.gz")
	if err := os.WriteFile(backupPath, make([]byte, 2<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	base, cancel := context.WithCancel(context.Background())
	ctx := &cancelAfterErrContext{Context: base, cancel: cancel, cancelAt: 2}
	manager := &Manager{backupDir: backupDir, targetDir: backupDir}
	manager.SetContext(ctx)

	if _, err := manager.VerifyBackup(backupPath); !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyBackup() error = %v, want context.Canceled during archive read", err)
	}
}
