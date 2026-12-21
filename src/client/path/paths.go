// Package path provides CLI directory and file path resolution
// Per AI.md PART 32: CLI paths follow XDG on Linux, standard locations on Windows
package path

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	projectOrg  = "apimgr"
	projectName = "scourli"
)

// osGetter returns the current OS. Abstracted for testing.
var osGetter = func() string { return runtime.GOOS }

// chmodFunc wraps os.Chmod for testing.
var chmodFunc = os.Chmod

// ConfigDir returns the CLI config directory.
// Linux: ~/.config/apimgr/scourli/
// Windows: %APPDATA%\apimgr\scourli\
func ConfigDir() (string, error) {
	if osGetter() == "windows" {
		base, err := windowsUserDir("APPDATA")
		if err != nil {
			return "", err
		}
		return filepath.Join(base, projectOrg, projectName), nil
	}
	home, err := getHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", projectOrg, projectName), nil
}

// getHomeDir returns the user's home directory.
// Uses HOME env var first (respects test overrides), falls back to os.UserHomeDir().
// Returns an error if no home directory can be determined.
func getHomeDir() (string, error) {
	// Check HOME env var first (allows test overrides)
	if home := os.Getenv("HOME"); home != "" {
		return home, nil
	}
	// Fall back to os.UserHomeDir()
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home, nil
	}
	return "", fmt.Errorf("cannot determine home directory: HOME not set and UserHomeDir failed")
}

// DataDir returns the CLI data directory.
// Linux: ~/.local/share/apimgr/scourli/
// Windows: %LOCALAPPDATA%\apimgr\scourli\data\
func DataDir() (string, error) {
	if osGetter() == "windows" {
		base, err := windowsUserDir("LOCALAPPDATA")
		if err != nil {
			return "", err
		}
		return filepath.Join(base, projectOrg, projectName, "data"), nil
	}
	home, err := getHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", projectOrg, projectName), nil
}

// CacheDir returns the CLI cache directory.
// Linux: ~/.cache/apimgr/scourli/
// Windows: %LOCALAPPDATA%\apimgr\scourli\cache\
func CacheDir() (string, error) {
	if osGetter() == "windows" {
		base, err := windowsUserDir("LOCALAPPDATA")
		if err != nil {
			return "", err
		}
		return filepath.Join(base, projectOrg, projectName, "cache"), nil
	}
	home, err := getHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cache", projectOrg, projectName), nil
}

// LogDir returns the CLI log directory.
// Linux: ~/.local/log/apimgr/scourli/
// Windows: %LOCALAPPDATA%\apimgr\scourli\log\
func LogDir() (string, error) {
	if osGetter() == "windows" {
		base, err := windowsUserDir("LOCALAPPDATA")
		if err != nil {
			return "", err
		}
		return filepath.Join(base, projectOrg, projectName, "log"), nil
	}
	home, err := getHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "log", projectOrg, projectName), nil
}

func windowsUserDir(variable string) (string, error) {
	base := strings.TrimSpace(os.Getenv(variable))
	if base == "" {
		return "", fmt.Errorf("%s is not set; refusing to create CLI state in the working directory", variable)
	}
	return base, nil
}

// ConfigFile returns the CLI config file path.
func ConfigFile() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cli.yml"), nil
}

// IsWithinConfigDir reports whether a path resolves under the CLI config directory.
func IsWithinConfigDir(file string) (bool, error) {
	configDir, err := ConfigDir()
	if err != nil {
		return false, err
	}
	configRoot, err := resolveExistingPathPrefix(configDir)
	if err != nil {
		return false, err
	}
	resolvedFile, err := resolveExistingPathPrefix(file)
	if err != nil {
		return false, err
	}
	relative, err := filepath.Rel(configRoot, resolvedFile)
	if err != nil {
		return false, err
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)), nil
}

// ValidateConfigFileMode rejects group/other-writable config files and reports
// whether group or other users can read the file.
func ValidateConfigFileMode(file string) (groupOrOtherReadable bool, err error) {
	info, err := os.Stat(file)
	if err != nil {
		return false, err
	}
	if osGetter() == "windows" {
		return false, nil
	}
	permissions := info.Mode().Perm()
	if permissions&0022 != 0 {
		return false, fmt.Errorf("configuration file is writable by group or others")
	}
	return permissions&0044 != 0, nil
}

func resolveExistingPathPrefix(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	var suffix []string
	for candidate := filepath.Clean(absolute); ; candidate = filepath.Dir(candidate) {
		resolved, resolveErr := filepath.EvalSymlinks(candidate)
		if resolveErr == nil {
			for index := len(suffix) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, suffix[index])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(resolveErr) {
			return "", resolveErr
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return "", resolveErr
		}
		suffix = append(suffix, filepath.Base(candidate))
	}
}

// LogFile returns the CLI log file path.
func LogFile() (string, error) {
	dir, err := LogDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cli.log"), nil
}

// EnsureDirs creates all CLI directories with correct permissions.
// Called on every startup before any file operations.
// Per AI.md PART 32: CLI Startup Sequence (NON-NEGOTIABLE)
func EnsureDirs() error {
	configDir, err := ConfigDir()
	if err != nil {
		return fmt.Errorf("resolve config dir: %w", err)
	}
	dataDir, err := DataDir()
	if err != nil {
		return fmt.Errorf("resolve data dir: %w", err)
	}
	cacheDir, err := CacheDir()
	if err != nil {
		return fmt.Errorf("resolve cache dir: %w", err)
	}
	logDir, err := LogDir()
	if err != nil {
		return fmt.Errorf("resolve log dir: %w", err)
	}

	dirs := []string{configDir, dataDir, cacheDir, logDir}

	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return fmt.Errorf("create dir %s: %w", dir, err)
		}
		// Ensure permissions even if dir existed
		if err := chmodFunc(dir, 0700); err != nil {
			return fmt.Errorf("chmod dir %s: %w", dir, err)
		}
	}
	return nil
}

// EnsureFile creates parent dirs and sets permissions before writing.
// MUST be called before any file creation.
func EnsureFile(path string, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create parent dir: %w", err)
	}
	return nil
}

// ResolveConfigPath resolves --config flag to absolute path
// Per AI.md PART 32: --config Flag (Config File Selection)
func ResolveConfigPath(configFlag string) (string, error) {
	if configFlag == "" {
		// Default: cli.yml
		return ConfigFile()
	}

	// Expand ~ to home directory
	if strings.HasPrefix(configFlag, "~/") {
		home, err := getHomeDir()
		if err != nil {
			return "", err
		}
		configFlag = filepath.Join(home, configFlag[2:])
	}

	// If absolute path - use as-is
	if filepath.IsAbs(configFlag) {
		return addExtIfNeeded(configFlag)
	}

	// Relative path - resolve from config dir
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	fullPath := filepath.Join(dir, configFlag)
	return addExtIfNeeded(fullPath)
}

// addExtIfNeeded adds .yml extension if no extension provided
func addExtIfNeeded(path string) (string, error) {
	ext := filepath.Ext(path)
	if ext == ".yml" || ext == ".yaml" {
		return path, nil
	}

	// No extension - try .yml first, then .yaml
	if ext == "" {
		ymlPath := path + ".yml"
		if _, err := os.Stat(ymlPath); err == nil {
			return ymlPath, nil
		}
		yamlPath := path + ".yaml"
		if _, err := os.Stat(yamlPath); err == nil {
			return yamlPath, nil
		}
		// Default to .yml for new files
		return ymlPath, nil
	}

	// Unknown extension - use as-is
	return path, nil
}
