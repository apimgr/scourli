// Package update installs verified client updates from the configured server.
package update

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/requestid"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/urlutil"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
)

// ErrRestartStarted indicates that a replacement process was started on
// platforms that cannot replace the currently running process image.
var ErrRestartStarted = errors.New("updated client process started")

// ErrIO indicates a local update file or device operation failed.
var ErrIO = errors.New("client update I/O failure")

// ErrPermission indicates the installed client cannot be replaced because the
// current user lacks permission to write its installation path.
var ErrPermission = errors.New("client update permission denied")

// ErrConnection indicates the configured update server could not be reached.
var ErrConnection = errors.New("client update server unavailable")

// ErrInvalidArtifact indicates a downloaded client binary violates its size
// contract or otherwise cannot be used as a release artifact.
var ErrInvalidArtifact = errors.New("invalid client update artifact")

const maxClientBinarySize = 512 << 20

// DownloadAndInstall fetches a platform binary, verifies its published SHA-256,
// and atomically replaces the running executable.
func DownloadAndInstall(ctx context.Context, client *http.Client, baseURL, token, binaryName, expectedSHA256 string) (installedPath string, resultErr error) {
	return DownloadAndInstallForVersion(ctx, client, baseURL, token, binaryName, expectedSHA256, version.APIVersion)
}

func DownloadAndInstallForVersion(ctx context.Context, client *http.Client, baseURL, token, binaryName, expectedSHA256, apiVersion string) (installedPath string, resultErr error) {
	currentPath, err := os.Executable()
	if err != nil {
		return "", classifiedFileError("locate installed client binary", err)
	}
	return downloadAndInstallForVersion(ctx, client, baseURL, token, binaryName, expectedSHA256, currentPath, apiVersion)
}

func downloadAndInstall(ctx context.Context, client *http.Client, baseURL, token, binaryName, expectedSHA256, currentPath string) (installedPath string, resultErr error) {
	return downloadAndInstallForVersion(ctx, client, baseURL, token, binaryName, expectedSHA256, currentPath, version.APIVersion)
}

func downloadAndInstallForVersion(ctx context.Context, client *http.Client, baseURL, token, binaryName, expectedSHA256, currentPath, apiVersion string) (installedPath string, resultErr error) {
	if client == nil {
		client = commonhttputil.RetryingClient(http.DefaultClient)
	}
	if len(expectedSHA256) != sha256.Size*2 {
		return "", fmt.Errorf("server supplied an invalid SHA-256 checksum")
	}
	expected, err := hex.DecodeString(expectedSHA256)
	if err != nil {
		return "", fmt.Errorf("server supplied an invalid SHA-256 checksum: %w", err)
	}
	if filepath.Base(binaryName) != binaryName || strings.ContainsAny(binaryName, `/\\`) {
		return "", fmt.Errorf("invalid client binary name")
	}

	parsedBase, err := url.Parse(baseURL)
	if err != nil || parsedBase.Host == "" || parsedBase.User != nil || parsedBase.Scheme != "https" {
		return "", fmt.Errorf("client updates require HTTPS")
	}
	downloadURL := urlutil.BuildAPIURL(parsedBase.String(), "/api/"+version.NormalizeAPIVersion(apiVersion)+"/cli/binaries/{filename}", map[string]string{"filename": binaryName}, nil)
	if downloadURL == "" {
		return "", fmt.Errorf("invalid client binary download URL")
	}
	req, err := requestid.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", fmt.Errorf("create client update request: %w", err)
	}
	req.Header.Set("User-Agent", version.GetVersionInfo().UserAgent(config.ProjectName+"-cli"))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	clientCopy := *client
	if clientCopy.Timeout < 30*time.Minute {
		clientCopy.Timeout = 30 * time.Minute
	}
	previousRedirectPolicy := client.CheckRedirect
	clientCopy.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme != parsedBase.Scheme || !strings.EqualFold(next.URL.Host, parsedBase.Host) {
			return fmt.Errorf("client update redirect changed origin")
		}
		if previousRedirectPolicy != nil {
			return previousRedirectPolicy(next, via)
		}
		if len(via) >= 10 {
			return fmt.Errorf("too many client update redirects")
		}
		return nil
	}
	resp, err := clientCopy.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: download client update: %v", ErrConnection, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("%w: close client update response: %v", ErrConnection, err))
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("client update download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxClientBinarySize {
		return "", fmt.Errorf("%w: client update exceeds maximum size of %d bytes", ErrInvalidArtifact, maxClientBinarySize)
	}

	tempDir, err := createUpdateTempDir()
	if err != nil {
		return "", classifiedFileError("create update temp directory", err)
	}
	defer func() {
		if err := os.RemoveAll(tempDir); err != nil {
			resultErr = errors.Join(resultErr, classifiedFileError("remove client update temp directory", err))
		}
	}()
	tempPath := filepath.Join(tempDir, config.InternalName+"-cli.update.tmp")
	f, err := os.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", classifiedFileError("create staged update", err)
	}
	h := sha256.New()
	if _, err := writeBounded(updateFileWriter{file: f}, resp.Body, h, maxClientBinarySize); err != nil {
		failure := fmt.Errorf("%w: download staged update: %v", ErrConnection, err)
		if errors.Is(err, ErrIO) {
			failure = fmt.Errorf("%w: write staged update: %v", ErrIO, err)
		} else if errors.Is(err, ErrPermission) {
			failure = err
		} else if errors.Is(err, ErrInvalidArtifact) {
			failure = err
		}
		return "", errors.Join(failure, closeFile(f))
	}
	if err := f.Sync(); err != nil {
		return "", errors.Join(classifiedFileError("sync staged update", err), closeFile(f))
	}
	if err := f.Close(); err != nil {
		return "", classifiedFileError("close staged update", err)
	}
	if subtle.ConstantTimeCompare(h.Sum(nil), expected) != 1 {
		return "", fmt.Errorf("%w: client update SHA-256 mismatch", ErrInvalidArtifact)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tempPath, 0755); err != nil {
			return "", classifiedFileError("set staged update permissions", err)
		}
	}
	installedInfo, err := os.Stat(currentPath)
	if err != nil {
		return "", classifiedFileError("stat installed client binary", err)
	}
	if err := os.Chmod(tempPath, installedInfo.Mode().Perm()); err != nil {
		return "", classifiedFileError("set staged update permissions", err)
	}
	replacementPath := filepath.Join(filepath.Dir(currentPath), "."+filepath.Base(currentPath)+".new")
	if _, err := os.Lstat(replacementPath); err == nil {
		return "", fmt.Errorf("%w: replacement staging file already exists", ErrIO)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", classifiedFileError("check replacement staging file", err)
	}
	if err := copyStagedBinary(tempPath, replacementPath); err != nil {
		return "", err
	}
	defer func() {
		if err := os.Remove(replacementPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, classifiedFileError("remove replacement staging file", err))
		}
	}()
	if err := replaceBinary(currentPath, replacementPath); err != nil {
		if os.IsPermission(err) {
			return "", fmt.Errorf("%w: you do not have permission to update %s; ask your admin or move the binary to a writable path", ErrPermission, currentPath)
		}
		return "", fmt.Errorf("%w: replace client binary %s: %v", ErrIO, currentPath, err)
	}
	return currentPath, nil
}

func createUpdateTempDir() (string, error) {
	root, err := config.EnsureTempDir()
	if err != nil {
		return "", fmt.Errorf("prepare project update temp root: %w", err)
	}
	return os.MkdirTemp(root, config.InternalName+"-client-update-")
}

func writeBounded(dst io.Writer, src io.Reader, digest hash.Hash, limit int64) (int64, error) {
	written, err := io.Copy(io.MultiWriter(dst, digest), io.LimitReader(src, limit+1))
	if err != nil {
		return written, err
	}
	if written > limit {
		return written, fmt.Errorf("%w: client update exceeds maximum size of %d bytes", ErrInvalidArtifact, limit)
	}
	return written, nil
}

type updateFileWriter struct {
	file *os.File
}

func (w updateFileWriter) Write(data []byte) (int, error) {
	written, err := w.file.Write(data)
	if err != nil {
		return written, classifiedFileError("write staged update", err)
	}
	return written, nil
}

func closeFile(f *os.File) error {
	if err := f.Close(); err != nil {
		return classifiedFileError("close staged update", err)
	}
	return nil
}

func classifiedFileError(operation string, err error) error {
	kind := ErrIO
	if os.IsPermission(err) {
		kind = ErrPermission
	}
	return fmt.Errorf("%w: %s: %v", kind, operation, err)
}

func copyStagedBinary(stagedPath, destination string) (resultErr error) {
	info, err := os.Stat(stagedPath)
	if err != nil {
		return classifiedFileError("stat staged client binary", err)
	}
	target, err := os.CreateTemp(filepath.Dir(destination), ".scourli-cli-update-*")
	if err != nil {
		return classifiedFileError("create atomic replacement file", err)
	}
	targetPath := target.Name()
	defer func() {
		if err := os.Remove(targetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, classifiedFileError("remove atomic replacement file", err))
		}
	}()
	source, err := os.Open(stagedPath)
	if err != nil {
		return classifiedFileError("open staged client binary", err)
	}
	_, copyErr := io.Copy(target, source)
	closeSourceErr := source.Close()
	if copyErr != nil || closeSourceErr != nil {
		var failures []error
		if copyErr != nil {
			failures = append(failures, classifiedFileError("copy staged client binary", copyErr))
		}
		if closeSourceErr != nil {
			failures = append(failures, classifiedFileError("close staged client binary", closeSourceErr))
		}
		if closeTargetErr := target.Close(); closeTargetErr != nil {
			failures = append(failures, classifiedFileError("close replacement file", closeTargetErr))
		}
		return errors.Join(failures...)
	}
	if err := os.Chmod(targetPath, info.Mode().Perm()); err != nil {
		return errors.Join(classifiedFileError("set atomic replacement permissions", err), target.Close())
	}
	if err := target.Sync(); err != nil {
		return errors.Join(classifiedFileError("sync atomic replacement file", err), target.Close())
	}
	if err := target.Close(); err != nil {
		return classifiedFileError("close atomic replacement file", err)
	}
	if err := os.Rename(targetPath, destination); err != nil {
		return classifiedFileError("install atomic replacement file", err)
	}
	return nil
}

// Restart re-executes the installed CLI with its original arguments.
func Restart(path string) error { return restart(path) }
