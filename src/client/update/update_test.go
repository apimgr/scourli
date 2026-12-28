package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
)

func TestDownloadAndInstallRejectsInvalidChecksum(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/cli/binaries/scourli-cli-linux-amd64" {
			t.Errorf("request path = %q", r.URL.Path)
		}
		wantUserAgent := version.GetVersionInfo().UserAgent(config.ProjectName + "-cli")
		if got := r.Header.Get("User-Agent"); got != wantUserAgent {
			t.Errorf("User-Agent = %q, want %q", got, wantUserAgent)
		}
		if _, err := w.Write([]byte("not a binary")); err != nil {
			t.Errorf("write test binary response: %v", err)
		}
	}))
	defer server.Close()

	_, err := DownloadAndInstall(context.Background(), server.Client(), server.URL, "", "scourli-cli-linux-amd64", strings.Repeat("0", 64))
	if err == nil || !errors.Is(err, ErrInvalidArtifact) || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("DownloadAndInstall() error = %v, want checksum mismatch", err)
	}
}

func TestDownloadAndInstallUsesConfiguredAPIVersion(t *testing.T) {
	currentPath := filepath.Join(t.TempDir(), "scourli-cli")
	if err := os.WriteFile(currentPath, []byte("existing binary"), 0750); err != nil {
		t.Fatalf("write current binary: %v", err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/cli/binaries/scourli-cli-linux-amd64" {
			t.Errorf("request path = %q, want /api/v2/cli/binaries/scourli-cli-linux-amd64", r.URL.Path)
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	digest := sha256.Sum256([]byte("expected binary"))
	_, err := downloadAndInstallForVersion(context.Background(), server.Client(), server.URL, "", "scourli-cli-linux-amd64", hex.EncodeToString(digest[:]), currentPath, "v2")
	if err == nil {
		t.Fatal("downloadAndInstallForVersion() unexpectedly succeeded")
	}
}

func TestDownloadAndInstallVerifiesAndAtomicallyReplacesInstalledBinary(t *testing.T) {
	cacheDir := t.TempDir()
	config.SetCacheDirOverride(cacheDir)
	t.Cleanup(func() { config.SetCacheDirOverride("") })
	installDir := t.TempDir()
	currentPath := filepath.Join(installDir, "scourli-cli")
	if err := os.WriteFile(currentPath, []byte("old binary"), 0750); err != nil {
		t.Fatalf("write current binary fixture: %v", err)
	}
	newBinary := []byte("new verified binary")
	digest := sha256.Sum256(newBinary)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/cli/binaries/scourli-cli-linux-amd64" {
			t.Errorf("request path = %q", r.URL.Path)
		}
		if _, err := w.Write(newBinary); err != nil {
			t.Errorf("write test binary response: %v", err)
		}
	}))
	defer server.Close()

	installedPath, err := downloadAndInstall(context.Background(), server.Client(), server.URL, "", "scourli-cli-linux-amd64", hex.EncodeToString(digest[:]), currentPath)
	if err != nil {
		t.Fatalf("downloadAndInstall() error = %v", err)
	}
	if installedPath != currentPath {
		t.Fatalf("installed path = %q, want %q", installedPath, currentPath)
	}
	installed, err := os.ReadFile(currentPath)
	if err != nil {
		t.Fatalf("read installed binary: %v", err)
	}
	if !bytes.Equal(installed, newBinary) {
		t.Fatalf("installed binary = %q, want verified contents %q", installed, newBinary)
	}
	info, err := os.Stat(currentPath)
	if err != nil {
		t.Fatalf("stat installed binary: %v", err)
	}
	if info.Mode().Perm() != 0750 {
		t.Errorf("installed mode = %04o, want preserved 0750", info.Mode().Perm())
	}
	if _, err := os.Lstat(filepath.Join(installDir, ".scourli-cli.new")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("replacement staging file remains: %v", err)
	}
}

func TestDownloadAndInstallRequiresHTTPS(t *testing.T) {
	_, err := DownloadAndInstall(context.Background(), http.DefaultClient, "http://updates.example.test", "", "scourli-cli-linux-amd64", strings.Repeat("0", 64))
	if err == nil || !strings.Contains(err.Error(), "require HTTPS") {
		t.Fatalf("DownloadAndInstall() error = %v, want HTTPS requirement", err)
	}
}

func TestDownloadAndInstallRejectsPathLikeBinaryName(t *testing.T) {
	_, err := DownloadAndInstall(context.Background(), http.DefaultClient, "https://updates.example.test", "", "../scourli-cli", strings.Repeat("0", 64))
	if err == nil || !strings.Contains(err.Error(), "invalid client binary name") {
		t.Fatalf("DownloadAndInstall() error = %v, want invalid binary name", err)
	}
}

func TestDownloadAndInstallRejectsCrossOriginRedirect(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://updates.example.test/binary", http.StatusFound)
	}))
	defer server.Close()

	_, err := DownloadAndInstall(context.Background(), server.Client(), server.URL, "", "scourli-cli-linux-amd64", strings.Repeat("0", 64))
	if err == nil || !strings.Contains(err.Error(), "redirect changed origin") {
		t.Fatalf("DownloadAndInstall() error = %v, want redirect origin rejection", err)
	}
}

func TestWriteBoundedRejectsOversizedStream(t *testing.T) {
	var dst bytes.Buffer
	digest := sha256.New()
	written, err := writeBounded(&dst, strings.NewReader("123456"), digest, 5)
	if err == nil || written != 6 {
		t.Fatalf("writeBounded() = (%d, %v), want 6 bytes and size error", written, err)
	}
}

func TestWriteBoundedAcceptsStreamAtLimit(t *testing.T) {
	var dst bytes.Buffer
	digest := sha256.New()
	written, err := writeBounded(&dst, strings.NewReader("12345"), digest, 5)
	if err != nil || written != 5 || dst.String() != "12345" {
		t.Fatalf("writeBounded() = (%d, %v), body %q; want 5 bytes without error", written, err, dst.String())
	}
}

func TestCopyStagedBinaryCreatesFlushedSameDirectoryReplacement(t *testing.T) {
	dir := t.TempDir()
	stagedPath := filepath.Join(dir, "download.tmp")
	replacementPath := filepath.Join(dir, ".scourli-cli.new")
	if err := os.WriteFile(stagedPath, []byte("verified binary"), 0750); err != nil {
		t.Fatalf("write staged binary: %v", err)
	}
	if err := copyStagedBinary(stagedPath, replacementPath); err != nil {
		t.Fatalf("copyStagedBinary() error = %v", err)
	}
	data, err := os.ReadFile(replacementPath)
	if err != nil {
		t.Fatalf("read replacement binary: %v", err)
	}
	if string(data) != "verified binary" {
		t.Fatalf("replacement content = %q, want verified binary", data)
	}
	info, err := os.Stat(replacementPath)
	if err != nil {
		t.Fatalf("stat replacement binary: %v", err)
	}
	if info.Mode().Perm() != 0750 {
		t.Fatalf("replacement permissions = %04o, want 0750", info.Mode().Perm())
	}
	if filepath.Dir(replacementPath) != dir || filepath.Base(replacementPath) != ".scourli-cli.new" {
		t.Fatalf("replacement path = %q, want .scourli-cli.new in install directory", replacementPath)
	}
}

func TestCreateUpdateTempDirUsesProjectScopedRunPath(t *testing.T) {
	cacheDir := t.TempDir()
	config.SetCacheDirOverride(cacheDir)
	t.Cleanup(func() { config.SetCacheDirOverride("") })
	tempDir, err := createUpdateTempDir()
	if err != nil {
		t.Fatalf("createUpdateTempDir() error = %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(tempDir); err != nil {
			t.Errorf("remove update temp directory: %v", err)
		}
	})
	wantParent := filepath.Join(cacheDir, "tmp")
	if filepath.Dir(tempDir) != wantParent || !strings.HasPrefix(filepath.Base(tempDir), config.InternalName+"-client-update-") {
		t.Fatalf("update temp dir = %q, want run directory under %q", tempDir, wantParent)
	}
	info, err := os.Stat(tempDir)
	if err != nil {
		t.Fatalf("stat update temp directory: %v", err)
	}
	if info.Mode().Perm() != 0700 {
		t.Errorf("update temp directory permissions = %04o, want 0700", info.Mode().Perm())
	}
}
