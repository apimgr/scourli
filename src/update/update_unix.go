//go:build !windows

package update

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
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

func readProtectedState(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Mode&0o077 != 0 {
		return nil, errors.Join(errors.New("update state is not a private regular file"), file.Close())
	}
	if stat.Uid != 0 && int(stat.Uid) != os.Geteuid() {
		return nil, errors.Join(errors.New("update state owner is not trusted"), file.Close())
	}
	data, readErr := io.ReadAll(io.LimitReader(file, 1<<20))
	return data, errors.Join(readErr, file.Close())
}

func writeAttemptFile(dataDir, version string) error {
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(updateDir, version+".attempt")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(version); err != nil {
		return errors.Join(err, file.Close(), os.Remove(path))
	}
	if err := file.Sync(); err != nil {
		return errors.Join(err, file.Close(), os.Remove(path))
	}
	if err := file.Close(); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	if os.Geteuid() == 0 {
		service, err := user.Lookup(svcmgr.GetServiceUser(config.InternalName))
		if err != nil {
			return errors.Join(fmt.Errorf("lookup update marker service owner: %w", err), os.Remove(path))
		}
		uid, err := strconv.Atoi(service.Uid)
		if err != nil {
			return errors.Join(fmt.Errorf("parse update marker service UID: %w", err), os.Remove(path))
		}
		gid, err := strconv.Atoi(service.Gid)
		if err != nil {
			return errors.Join(fmt.Errorf("parse update marker service GID: %w", err), os.Remove(path))
		}
		if err := os.Chown(path, uid, gid); err != nil {
			return errors.Join(fmt.Errorf("set update marker service owner: %w", err), os.Remove(path))
		}
	}
	return syncDirectory(updateDir)
}

func consumeAttemptFile(dataDir, version string) (bool, error) {
	updateDir := filepath.Join(dataDir, "update")
	fd, err := syscall.Open(updateDir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dir := os.NewFile(uintptr(fd), updateDir)
	if err := dir.Close(); err != nil {
		return false, err
	}
	path := filepath.Join(updateDir, version+".attempt")
	consumed := filepath.Join(updateDir, version+".attempt.consumed")
	if _, err := os.Lstat(consumed); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	fd, err = syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	file := os.NewFile(uintptr(fd), path)
	var opened syscall.Stat_t
	if err := syscall.Fstat(fd, &opened); err != nil {
		return false, errors.Join(err, file.Close())
	}
	if opened.Mode&syscall.S_IFMT != syscall.S_IFREG || opened.Mode&0o077 != 0 {
		return false, errors.Join(errors.New("update attempt marker is not a regular file"), file.Close())
	}
	if os.Geteuid() == 0 {
		serviceUID, ownerErr := expectedServiceUID()
		if ownerErr != nil {
			return false, errors.Join(ownerErr, file.Close())
		}
		if int(opened.Uid) != serviceUID {
			return false, errors.Join(errors.New("update attempt marker is not owned by the service account"), file.Close())
		}
	} else if int(opened.Uid) != os.Geteuid() {
		return false, errors.Join(errors.New("update attempt marker is not owned by the installing user"), file.Close())
	}
	contents, readErr := io.ReadAll(io.LimitReader(file, 65))
	closeErr := file.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return false, err
	}
	if string(contents) != version {
		return false, errors.New("update attempt marker version does not match pending update")
	}
	if err := os.Rename(path, consumed); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	var renamed syscall.Stat_t
	if err := syscall.Lstat(consumed, &renamed); err != nil {
		return false, fmt.Errorf("verify consumed update attempt marker: %w", err)
	}
	if renamed.Dev != opened.Dev || renamed.Ino != opened.Ino {
		return false, errors.New("update attempt marker changed while consuming it")
	}
	return true, syncDirectory(updateDir)
}

func restorePreviousBinary(currentPath, previousPath string) error {
	previousInfo, err := os.Lstat(previousPath)
	if err != nil {
		return err
	}
	if previousInfo.Mode()&os.ModeSymlink != 0 || !previousInfo.Mode().IsRegular() {
		return errors.New("previous binary is not a regular non-symlink file")
	}
	if err := os.Rename(previousPath, currentPath); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(currentPath))
}

func preserveBinaryOwnership(sourcePath, targetPath string) error {
	uid, gid, err := config.GetFileOwnership(sourcePath)
	if err != nil {
		return err
	}
	return os.Chown(targetPath, uid, gid)
}

func writeRollbackMarker(dataDir, version string, data []byte) error {
	path := filepath.Join(dataDir, "update", version+".rolled_back")
	if err := atomicWrite(path, data, 0o600); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		service, err := user.Lookup(svcmgr.GetServiceUser(config.InternalName))
		if err != nil {
			return err
		}
		uid, err := strconv.Atoi(service.Uid)
		if err != nil {
			return err
		}
		gid, err := strconv.Atoi(service.Gid)
		if err != nil {
			return err
		}
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func checkManualInstallPermission(binaryPath string) error {
	if config.StartedElevated() {
		return nil
	}
	info, err := os.Lstat(binaryPath)
	if err != nil {
		return fmt.Errorf("user update refused: inspect executable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("user update refused: executable must be a regular non-symlink file")
	}
	uid, _, err := config.GetFileOwnership(binaryPath)
	if err != nil || uid != os.Geteuid() {
		return errors.New("user update refused: executable is not owned by the effective user")
	}
	directory := filepath.Dir(binaryPath)
	dirInfo, err := os.Lstat(directory)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("user update refused: executable directory is not a real directory")
	}
	dirUID, _, err := config.GetFileOwnership(directory)
	if err != nil || dirUID != os.Geteuid() || dirInfo.Mode().Perm()&0o200 == 0 {
		return errors.New("user update refused: executable directory is not owner-writable by the effective user")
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

func restartServerSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(exe, []string{exe}, os.Environ())
}
