package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/config"
)

var ErrBackupTestFileNotFound = errors.New("backup test file not found")
var ErrBackupTestNoFull = errors.New("no full backup found")
var ErrBackupTestInvalidFilename = errors.New("invalid backup test filename")

type BackupTestArchive struct {
	Filename     string              `json:"filename"`
	Verification *VerificationResult `json:"verification,omitempty"`
	Error        string              `json:"error,omitempty"`
}

func (m *Manager) BackupTestTargets(filename string) ([]string, error) {
	items, err := m.List()
	if err != nil {
		return nil, fmt.Errorf("list backup files: %w", err)
	}
	if filename != "" {
		if !validBackupTestFilename(filename) {
			return nil, ErrBackupTestInvalidFilename
		}
		for _, item := range items {
			if item.Filename == filename {
				info, statErr := os.Lstat(item.Path)
				if statErr != nil {
					return nil, fmt.Errorf("inspect backup test target %s: %w", item.Filename, statErr)
				}
				if !info.Mode().IsRegular() {
					return nil, fmt.Errorf("backup test target is not a regular file: %s", item.Filename)
				}
				return []string{item.Path}, nil
			}
		}
		return nil, fmt.Errorf("%w: %s", ErrBackupTestFileNotFound, filename)
	}

	var fullPath string
	var fullDate time.Time
	var fullModified time.Time
	for _, item := range items {
		date, ok := fullBackupFilenameDate(item.Filename)
		if !ok {
			continue
		}
		info, statErr := os.Lstat(item.Path)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("inspect backup test target %s: %w", item.Filename, statErr)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if fullPath == "" || date.After(fullDate) || (date.Equal(fullDate) && info.ModTime().After(fullModified)) {
			fullPath = item.Path
			fullDate = date
			fullModified = info.ModTime()
		}
	}
	if fullPath == "" {
		return nil, ErrBackupTestNoFull
	}
	paths := []string{fullPath}
	seen := map[string]struct{}{fullPath: {}}
	for _, item := range items {
		if !isRollingIncrementalFilename(item.Filename) {
			continue
		}
		if _, exists := seen[item.Path]; exists {
			continue
		}
		info, statErr := os.Lstat(item.Path)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("inspect backup test target %s: %w", item.Filename, statErr)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("backup test target is not a regular file: %s", item.Filename)
		}
		paths = append(paths, item.Path)
		seen[item.Path] = struct{}{}
	}
	return paths, nil
}

func validBackupTestFilename(filename string) bool {
	return filename != "." && filename != ".." && len(filename) <= 255 &&
		filepath.Base(filename) == filename && !strings.ContainsAny(filename, "/\\\\\x00\r\n")
}

func isRollingIncrementalFilename(filename string) bool {
	for _, slot := range []string{config.ProjectName + "-daily", config.ProjectName + "-hourly"} {
		if filename == slot+".tar.gz" || filename == slot+".tar.gz.enc" {
			return true
		}
	}
	return false
}

func (m *Manager) TestBackups(filename, password string) ([]BackupTestArchive, error) {
	paths, err := m.BackupTestTargets(filename)
	if err != nil {
		return nil, err
	}
	m.SetPassword(password)
	results := make([]BackupTestArchive, 0, len(paths))
	for _, path := range paths {
		if err := m.checkContext(); err != nil {
			return results, err
		}
		verification, verifyErr := m.VerifyBackup(path)
		result := BackupTestArchive{Filename: filepath.Base(path), Verification: verification}
		if verifyErr != nil {
			result.Error = verifyErr.Error()
		}
		if verification != nil && IsEncrypted(path) && !verification.DecryptValid && password != "" {
			verification.Errors = []string{"password_mismatch"}
		}
		results = append(results, result)
	}
	return results, nil
}

func BackupTestPassed(results []BackupTestArchive) bool {
	if len(results) == 0 {
		return false
	}
	for _, result := range results {
		if result.Error != "" || result.Verification == nil || !result.Verification.AllPassed {
			return false
		}
	}
	return true
}
