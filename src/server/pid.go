package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/config"
)

// ownExeName returns the running binary's installed name, including user renames.
func ownExeName() string {
	executable, err := os.Executable()
	if err != nil {
		return filepath.Base(os.Args[0])
	}
	return filepath.Base(executable)
}

// sameExecutableName rejects similarly named binaries such as the CLI variant.
func sameExecutableName(path string) bool {
	name := filepath.Base(strings.TrimSuffix(path, " (deleted)"))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(name, ownExeName())
	}
	return name == ownExeName()
}

// CheckPIDFile checks if PID file exists and if the process is still running.
// Returns (isRunning bool, pid int, err error).
// Per AI.md PART 8: Stale PID detection is REQUIRED on every startup.
func CheckPIDFile(pidPath string) (bool, int, error) {
	info, err := os.Lstat(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("inspect pid file: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(pidPath); err != nil && !os.IsNotExist(err) {
			return false, 0, fmt.Errorf("remove pid file symlink: %w", err)
		}
		return false, 0, nil
	}
	data, err := os.ReadFile(pidPath)
	if os.IsNotExist(err) {
		// No PID file — not running
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("reading pid file: %w", err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		// Corrupt PID file — remove it and continue
		if err := os.Remove(pidPath); err != nil && !os.IsNotExist(err) {
			return false, 0, fmt.Errorf("remove corrupt PID file: %w", err)
		}
		return false, 0, nil
	}

	// Check if process is running
	if !isProcessRunning(pid) {
		// Stale PID file — remove it and continue
		if err := os.Remove(pidPath); err != nil && !os.IsNotExist(err) {
			return false, 0, fmt.Errorf("remove stale PID file: %w", err)
		}
		return false, 0, nil
	}

	// Process exists — verify it's actually our binary (guards against PID reuse)
	if !isOurProcess(pid) {
		// PID reused by another process — remove stale file and continue
		if err := os.Remove(pidPath); err != nil && !os.IsNotExist(err) {
			return false, 0, fmt.Errorf("remove PID file for another process: %w", err)
		}
		return false, 0, nil
	}

	return true, pid, nil
}

// ReadPIDFileStatus checks PID-file state without removing or changing the file.
func ReadPIDFileStatus(pidPath string) (bool, int, error) {
	info, err := os.Lstat(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("inspect pid file: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, 0, nil
	}
	data, err := os.ReadFile(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("reading pid file: %w", err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid < 1 {
		return false, 0, nil
	}
	if !isProcessRunning(pid) || !isOurProcess(pid) {
		return false, pid, nil
	}
	return true, pid, nil
}

// WritePIDFile writes the current process PID to the given file.
// Checks for an existing running instance first and returns an error if found.
// Per AI.md PART 8: Step 12 in server startup sequence.
func WritePIDFile(pidPath string) error {
	// Check for existing running instance first
	running, existingPID, err := CheckPIDFile(pidPath)
	if err != nil {
		return err
	}
	if running {
		return fmt.Errorf("already running (pid %d)", existingPID)
	}

	// Root-started deployments retain the system-readable PID mode after the
	// startup privilege drop; user-started deployments keep it owner-only.
	permissions := os.FileMode(0o600)
	if config.StartedElevated() {
		permissions = 0o644
	}
	// Write our PID to the file
	pid := os.Getpid()
	return os.WriteFile(pidPath, []byte(strconv.Itoa(pid)), permissions)
}

// RemovePIDFile removes the PID file on shutdown.
// Per AI.md PART 8: Must be called in signal handlers and defer.
func RemovePIDFile(pidPath string) error {
	return os.Remove(pidPath)
}
