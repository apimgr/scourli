//go:build !windows

package update

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/svcmgr"
)

// replaceBinary replaces the running binary (Unix).
// Per AI.md PART 22: Unix allows renaming over a running executable - the old
// image stays mapped until the process exits, then the new one takes over.
func replaceBinary(currentPath, newBinaryPath string) error {
	// Get current binary permissions
	mode := os.FileMode(0755)
	if info, err := os.Stat(currentPath); err == nil {
		mode = info.Mode()
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("failed to stat current binary: %w", err)
	}

	// Atomic rename: new binary replaces current
	if err := os.Rename(newBinaryPath, currentPath); err != nil {
		// A rename cannot cross filesystems; fall back to an in-place copy
		if err := copyFile(currentPath, newBinaryPath); err != nil {
			return fmt.Errorf("failed to replace binary: %w", err)
		}
		if err := os.Remove(newBinaryPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("binary replaced but failed to remove staged update: %w", err)
		}
	}

	// Restore permissions
	if err := os.Chmod(currentPath, mode); err != nil {
		return fmt.Errorf("failed to restore permissions: %w", err)
	}

	return nil
}

func readStagedVersionSelector(path string) (version string, returnErr error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	file := os.NewFile(uintptr(fd), path)
	closed := false
	defer func() {
		if !closed {
			if closeErr := file.Close(); closeErr != nil && returnErr == nil {
				returnErr = fmt.Errorf("close staged update selector: %w", closeErr)
			}
		}
	}()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return "", err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return "", fmt.Errorf("selector is not a regular file")
	}
	uid, err := expectedServiceUID()
	if err != nil {
		return "", err
	}
	if int(stat.Uid) != uid {
		return "", fmt.Errorf("selector is not owned by the service account")
	}
	data, err := io.ReadAll(io.LimitReader(file, 65))
	if err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		closed = true
		return "", fmt.Errorf("close staged update selector: %w", err)
	}
	closed = true
	if len(data) > 64 {
		return "", fmt.Errorf("selector exceeds 64 bytes")
	}
	if len(data) < 2 || data[len(data)-1] != '\n' || strings.ContainsRune(string(data[:len(data)-1]), '\n') {
		return "", fmt.Errorf("selector must contain one version followed by a newline")
	}
	return string(data[:len(data)-1]), nil
}

func expectedServiceUID() (int, error) {
	service, err := user.Lookup(svcmgr.GetServiceUser(config.InternalName))
	if err != nil {
		return 0, fmt.Errorf("lookup expected service owner: %w", err)
	}
	uid, err := strconv.Atoi(service.Uid)
	if err != nil {
		return 0, fmt.Errorf("parse expected service UID: %w", err)
	}
	return uid, nil
}

func copyStagedBinaryToProtectedTemp(sourcePath, targetDir string) (protectedPath string, returnErr error) {
	fd, err := syscall.Open(sourcePath, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	source := os.NewFile(uintptr(fd), sourcePath)
	sourceClosed := false
	defer func() {
		if !sourceClosed {
			if closeErr := source.Close(); closeErr != nil && returnErr == nil {
				returnErr = fmt.Errorf("close staged binary: %w", closeErr)
			}
		}
	}()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return "", err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return "", fmt.Errorf("staged binary is not a regular file")
	}
	uid, err := expectedServiceUID()
	if err != nil {
		return "", err
	}
	if int(stat.Uid) != uid {
		return "", fmt.Errorf("staged binary is not owned by the service account")
	}
	target, err := os.CreateTemp(targetDir, ".search-update-protected-*")
	if err != nil {
		return "", fmt.Errorf("create protected update copy: %w", err)
	}
	targetPath := target.Name()
	removeOnFailure := true
	defer func() {
		if removeOnFailure {
			_ = os.Remove(targetPath)
		}
	}()
	if err := target.Chmod(0700); err != nil {
		return "", errors.Join(fmt.Errorf("secure protected update copy: %w", err), target.Close())
	}
	if _, err := io.Copy(target, source); err != nil {
		return "", errors.Join(fmt.Errorf("copy staged binary into protected file: %w", err), target.Close())
	}
	if err := source.Close(); err != nil {
		sourceClosed = true
		return "", fmt.Errorf("close staged binary: %w", err)
	}
	sourceClosed = true
	if err := target.Sync(); err != nil {
		return "", errors.Join(fmt.Errorf("sync protected update copy: %w", err), target.Close())
	}
	if err := target.Close(); err != nil {
		return "", fmt.Errorf("close protected update copy: %w", err)
	}
	removeOnFailure = false
	return targetPath, nil
}

// restartSelf re-executes the current process (Unix).
// syscall.Exec replaces the process image, so the updated binary takes over
// the same PID and never returns to this function on success.
func restartSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}

	return syscall.Exec(exe, os.Args, os.Environ())
}
