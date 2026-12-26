//go:build windows

package update

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/svcmgr"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func readStagedVersionSelector(string) (string, error) {
	return "", errors.New("staged updates are not supported on Windows")
}

func copyStagedBinaryToProtectedTemp(string, string) (string, error) {
	return "", errors.New("staged updates are not supported on Windows")
}

func readProtectedState(path string) ([]byte, error) {
	return readWindowsRegularNoFollow(path, 1<<20)
}

func readWindowsRegularNoFollow(path string, limit int64) ([]byte, error) {
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(path), windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(handle, &info)
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return nil, errors.Join(errors.New("update state is not a regular non-reparse file"), file.Close())
	}
	data, readErr := io.ReadAll(io.LimitReader(file, limit))
	return data, errors.Join(readErr, file.Close())
}

func writeAttemptFile(dataDir, version string) error {
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(updateDir, version+".attempt")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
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
	if config.StartedElevated() && serviceInstalled() {
		if err := setWindowsServiceOwner(path); err != nil {
			return errors.Join(err, os.Remove(path))
		}
	}
	return nil
}

func consumeAttemptFile(dataDir, version string) (bool, error) {
	updateDir := filepath.Join(dataDir, "update")
	path := filepath.Join(updateDir, version+".attempt")
	consumed := filepath.Join(updateDir, version+".attempt.consumed")
	contents, err := readWindowsRegularNoFollow(path, 65)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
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
	return true, nil
}

func restorePreviousBinary(currentPath, previousPath string) error {
	previousInfo, err := os.Lstat(previousPath)
	if err != nil {
		return err
	}
	if previousInfo.Mode()&os.ModeSymlink != 0 || !previousInfo.Mode().IsRegular() {
		return errors.New("previous binary is not a regular non-symlink file")
	}
	failedPath := currentPath + ".failed"
	if err := os.Rename(currentPath, failedPath); err != nil {
		return fmt.Errorf("move failed candidate aside: %w", err)
	}
	if err := os.Rename(previousPath, currentPath); err != nil {
		_ = os.Rename(failedPath, currentPath)
		return fmt.Errorf("restore previous binary: %w", err)
	}
	return os.Remove(failedPath)
}

func preserveBinaryOwnership(sourcePath, targetPath string) error {
	descriptor, err := windows.GetNamedSecurityInfo(sourcePath, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(targetPath, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, dacl, nil)
}

func writeRollbackMarker(dataDir, version string, data []byte) error {
	path := filepath.Join(dataDir, "update", version+".rolled_back")
	if err := atomicWrite(path, data, 0o600); err != nil {
		return err
	}
	return setWindowsServiceOwner(path)
}

func setWindowsServiceOwner(path string) error {
	owner, _, _, err := windows.LookupSID("", svcmgr.GetServiceUser(config.InternalName))
	if err != nil {
		return fmt.Errorf("resolve Windows service account: %w", err)
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
}

func checkManualInstallPermission(binaryPath string) error {
	if config.StartedElevated() {
		return nil
	}
	info, err := os.Lstat(binaryPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("user update refused: executable must be a regular non-symlink file")
	}
	if err := requireCurrentWindowsOwner(binaryPath); err != nil {
		return fmt.Errorf("user update refused: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("user update refused: resolve user profile: %w", err)
	}
	profile, err := filepath.Rel(home, binaryPath)
	if err != nil || profile == ".." || strings.HasPrefix(profile, ".."+string(filepath.Separator)) || filepath.IsAbs(profile) {
		return errors.New("user update refused: executable is outside the current user's profile")
	}
	if err := requireCurrentWindowsOwner(filepath.Dir(binaryPath)); err != nil {
		return fmt.Errorf("user update refused: %w", err)
	}
	probe, err := os.CreateTemp(filepath.Dir(binaryPath), ".update-permission-probe-*")
	if err != nil {
		return fmt.Errorf("user update refused: executable directory is not writable: %w", err)
	}
	name := probe.Name()
	return errors.Join(probe.Close(), os.Remove(name))
}

func requireCurrentWindowsOwner(path string) error {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	tokenUser, err := windows.Token(0).GetTokenUser()
	if err != nil {
		return err
	}
	if !owner.Equals(tokenUser.User.Sid) {
		return errors.New("path is not owned by the current user")
	}
	return nil
}

var scheduleOldBinaryForDeletion = func(path string) error {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("convert old binary path for Windows: %w", err)
	}
	if err := windows.MoveFileEx(pathPtr, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT); err != nil {
		return fmt.Errorf("schedule old binary deletion on reboot: %w", err)
	}
	return nil
}

// replaceBinary replaces the running binary (Windows).
// Per AI.md PART 22: Windows cannot delete or rename a running executable in
// place, so the current binary is renamed to .old, the new binary is moved
// into its place, and the .old copy is scheduled for deletion on reboot.
func replaceBinary(currentPath, newBinaryPath string) error {
	oldPath := currentPath + ".old"
	var cleanupErr error

	// Remove any existing .old file from a previous update
	if err := os.Remove(oldPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove previous old binary: %w", err)
	}

	// Rename running binary to .old (this works on Windows)
	if err := os.Rename(currentPath, oldPath); err != nil {
		return fmt.Errorf("failed to rename current binary: %w", err)
	}

	// Move new binary to current path
	if err := os.Rename(newBinaryPath, currentPath); err != nil {
		if copyErr := copyFile(currentPath, newBinaryPath); copyErr != nil {
			// Restore the original binary so the install stays usable
			if restoreErr := os.Rename(oldPath, currentPath); restoreErr != nil {
				return errors.Join(fmt.Errorf("failed to move new binary: %w", err), fmt.Errorf("failed to restore original binary: %w", restoreErr))
			}
			return fmt.Errorf("failed to move new binary: %w", err)
		}
		if removeErr := os.Remove(newBinaryPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			cleanupErr = fmt.Errorf("failed to remove temporary update file: %w", removeErr)
		}
	}

	// Schedule old binary for deletion on reboot
	if err := scheduleOldBinaryForDeletion(oldPath); err != nil {
		scheduleErr := fmt.Errorf("old binary cleanup could not be scheduled: %w", err)
		if cleanupErr != nil {
			return errors.Join(fmt.Errorf("new binary installed"), cleanupErr, scheduleErr)
		}
		return fmt.Errorf("new binary installed, but %w", scheduleErr)
	}
	if cleanupErr != nil {
		return fmt.Errorf("new binary installed and old binary cleanup scheduled, but %w", cleanupErr)
	}

	return nil
}

// restartSelf starts a new instance and exits (Windows).
// Windows has no exec() replacement, so a fresh process is spawned and the
// current one terminates.
func restartSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}

	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start new process: %w", err)
	}

	// Give the new process time to start
	time.Sleep(100 * time.Millisecond)

	os.Exit(0)
	return nil
}

func restartServerSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start updated server: %w", err)
	}
	os.Exit(0)
	return nil
}

func stopService() error {
	if !serviceInstalled() {
		return nil
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(config.ProjectName)
	if err != nil {
		return err
	}
	defer s.Close()
	status, err := s.Query()
	if err != nil {
		return err
	}
	if status.State == svc.Stopped {
		return nil
	}
	if _, err := s.Control(svc.Stop); err != nil {
		return err
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		status, err := s.Query()
		if err != nil {
			return err
		}
		if status.State == svc.Stopped {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.New("Windows service did not stop before timeout")
}
