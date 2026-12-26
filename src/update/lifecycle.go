package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
)

const pendingUpdateMode = 0o600

type pendingUpdate struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	InstallPath      string `json:"install_path"`
	Attempt          string `json:"attempt,omitempty"`
}

// RecoveryResult describes an update lifecycle transition without exposing
// filesystem paths to operator notifications.
type RecoveryResult struct {
	Attempt          bool
	Installed        bool
	PreviousVersion  string
	AttemptedVersion string
	FailureStage     string
	Reason           string
}

type rollbackMarker struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	FailureStage     string `json:"failure_stage"`
	Reason           string `json:"reason"`
}

func pendingRecordPath(binaryPath string) string { return binaryPath + ".update-pending.json" }

func previousBinaryPath(binaryPath string) string { return binaryPath + ".previous" }

func updateMarkerPath(dataDir, version, suffix string) string {
	return filepath.Join(dataDir, "update", version+suffix)
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".update-state-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(mode); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Sync(); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func syncDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func copyBinaryDurably(sourcePath, targetPath string, mode os.FileMode) error {
	source, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(targetPath), ".update-copy-*")
	if err != nil {
		return errors.Join(err, source.Close())
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		_ = source.Close()
		_ = tmp.Close()
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, source); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	if err := preserveBinaryOwnership(sourcePath, targetPath); err != nil {
		_ = os.Remove(targetPath)
		return err
	}
	ok = true
	return syncDirectory(filepath.Dir(targetPath))
}

func protectedUpdateCopy(sourcePath, targetDir string) (string, error) {
	source, err := os.Open(sourcePath)
	if err != nil {
		return "", err
	}
	target, err := os.CreateTemp(targetDir, ".update-protected-*")
	if err != nil {
		return "", errors.Join(err, source.Close())
	}
	path := target.Name()
	removeOnFailure := true
	defer func() {
		_ = source.Close()
		_ = target.Close()
		if removeOnFailure {
			_ = os.Remove(path)
		}
	}()
	if _, err := io.Copy(target, source); err != nil {
		return "", err
	}
	if err := target.Chmod(0o700); err != nil {
		return "", err
	}
	if err := target.Sync(); err != nil {
		return "", err
	}
	if err := target.Close(); err != nil {
		return "", err
	}
	removeOnFailure = false
	return path, nil
}

func (m *Manager) preparePendingUpdate(version string, serviceHandoff bool) (pendingUpdate, error) {
	if m.dataDir == "" {
		return pendingUpdate{}, errors.New("update data directory is not configured")
	}
	if strings.TrimSpace(version) == "" || version == "." || version == ".." || filepath.Base(version) != version || strings.ContainsAny(version, `/\\`) {
		return pendingUpdate{}, errors.New("attempted update version is invalid")
	}
	info, err := os.Lstat(m.binaryPath)
	if err != nil {
		return pendingUpdate{}, fmt.Errorf("inspect installed binary: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return pendingUpdate{}, errors.New("installed binary is not a regular non-symlink file")
	}
	recordPath := pendingRecordPath(m.binaryPath)
	if _, err := os.Lstat(recordPath); err == nil {
		return pendingUpdate{}, errors.New("a previous update is still pending")
	} else if !errors.Is(err, os.ErrNotExist) {
		return pendingUpdate{}, fmt.Errorf("inspect pending update record: %w", err)
	}
	previousPath := previousBinaryPath(m.binaryPath)
	if _, err := os.Lstat(previousPath); err == nil {
		return pendingUpdate{}, errors.New("a previous binary exists without a finalized update record")
	} else if !errors.Is(err, os.ErrNotExist) {
		return pendingUpdate{}, fmt.Errorf("inspect previous binary: %w", err)
	}
	if err := copyBinaryDurably(m.binaryPath, previousPath, info.Mode()); err != nil {
		return pendingUpdate{}, fmt.Errorf("preserve previous binary: %w", err)
	}
	result := pendingUpdate{
		PreviousVersion:  m.currentVersion,
		AttemptedVersion: version,
		InstallPath:      m.binaryPath,
	}
	if serviceHandoff {
		result.Attempt = version
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		_ = os.Remove(previousPath)
		return pendingUpdate{}, fmt.Errorf("encode pending update record: %w", err)
	}
	if err := atomicWrite(recordPath, encoded, pendingUpdateMode); err != nil {
		_ = os.Remove(previousPath)
		return pendingUpdate{}, fmt.Errorf("write pending update record: %w", err)
	}
	readyPath := updateMarkerPath(m.dataDir, version, ".ready")
	if err := os.Remove(readyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(recordPath)
		_ = os.Remove(previousPath)
		return pendingUpdate{}, fmt.Errorf("clear stale update readiness marker: %w", err)
	}
	if serviceHandoff {
		if err := writeAttemptFile(m.dataDir, version); err != nil {
			_ = os.Remove(recordPath)
			_ = os.Remove(previousPath)
			return pendingUpdate{}, fmt.Errorf("write update attempt marker: %w", err)
		}
	}
	return result, nil
}

func readPendingUpdate(path string) (pendingUpdate, error) {
	data, err := readProtectedState(path)
	if err != nil {
		return pendingUpdate{}, err
	}
	var pending pendingUpdate
	if err := json.Unmarshal(data, &pending); err != nil {
		return pendingUpdate{}, fmt.Errorf("decode pending update record: %w", err)
	}
	if pending.PreviousVersion == "" || pending.AttemptedVersion == "" || pending.InstallPath == "" {
		return pendingUpdate{}, errors.New("pending update record is incomplete")
	}
	if pending.Attempt != "" && pending.Attempt != pending.AttemptedVersion {
		return pendingUpdate{}, errors.New("pending update attempt does not match its candidate version")
	}
	if !filepath.IsAbs(pending.InstallPath) {
		return pendingUpdate{}, errors.New("pending update install path is not absolute")
	}
	return pending, nil
}

// RecoverPendingUpdate runs before privilege drop. A matching attempt is
// consumed once; an unready consumed candidate rolls back on its next start.
func (m *Manager) RecoverPendingUpdate() (RecoveryResult, error) {
	path := pendingRecordPath(m.binaryPath)
	pending, err := readPendingUpdate(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, previousErr := os.Lstat(previousBinaryPath(m.binaryPath)); previousErr == nil {
			return RecoveryResult{}, errors.New("previous update binary exists without its pending record")
		} else if !errors.Is(previousErr, os.ErrNotExist) {
			return RecoveryResult{}, fmt.Errorf("inspect orphaned previous update binary: %w", previousErr)
		}
		return RecoveryResult{}, nil
	}
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("update recovery record cannot be trusted: %w", err)
	}
	if filepath.Clean(pending.InstallPath) != filepath.Clean(m.binaryPath) {
		return RecoveryResult{}, errors.New("pending update install path does not match this executable")
	}
	result := RecoveryResult{PreviousVersion: pending.PreviousVersion, AttemptedVersion: pending.AttemptedVersion}
	if !sameUpdateVersion(m.currentVersion, pending.AttemptedVersion) {
		if sameUpdateVersion(m.currentVersion, pending.PreviousVersion) {
			return m.rollbackPendingUpdate(pending)
		}
		return result, errors.New("installed binary version matches neither pending update version")
	}
	if os.Getenv(updateAttemptEnvironmentName()) == pending.AttemptedVersion && pending.Attempt == "" {
		if err := os.Unsetenv(updateAttemptEnvironmentName()); err != nil {
			return result, fmt.Errorf("consume update environment marker: %w", err)
		}
		result.Attempt = true
		return result, nil
	}
	if pending.Attempt != "" && pending.Attempt == pending.AttemptedVersion {
		consumed, err := consumeAttemptFile(m.dataDir, pending.AttemptedVersion)
		if err != nil {
			return result, fmt.Errorf("consume service update attempt: %w", err)
		}
		if consumed {
			result.Attempt = true
			return result, nil
		}
	}
	if runtime.GOOS == "windows" && ServiceManaged() {
		if readyMarkerMatches(updateMarkerPath(m.dataDir, pending.AttemptedVersion, ".ready"), pending.AttemptedVersion) {
			return result, nil
		}
		if regularMarkerExists(updateMarkerPath(m.dataDir, pending.AttemptedVersion, ".attempt.consumed")) {
			return result, errors.New("windows update candidate failed before readiness; elevated updater must recover it")
		}
		return result, errors.New("windows update attempt marker is missing; refusing candidate startup")
	}
	readyPath := updateMarkerPath(m.dataDir, pending.AttemptedVersion, ".ready")
	if readyMarkerMatches(readyPath, pending.AttemptedVersion) {
		if err := m.finalizePendingUpdate(pending); err != nil {
			return result, err
		}
		result.Installed = true
		return result, nil
	}
	return m.rollbackPendingUpdate(pending)
}

func sameUpdateVersion(left, right string) bool {
	if isSemverTag(left) && isSemverTag(right) {
		return normalizeVersion(left) == normalizeVersion(right)
	}
	return left == right
}

func (m *Manager) rollbackPendingUpdate(pending pendingUpdate) (RecoveryResult, error) {
	result := RecoveryResult{
		PreviousVersion:  pending.PreviousVersion,
		AttemptedVersion: pending.AttemptedVersion,
		FailureStage:     "readiness",
		Reason:           "candidate did not become ready before restart",
	}
	previous := previousBinaryPath(m.binaryPath)
	currentIsPrevious := sameUpdateVersion(m.currentVersion, pending.PreviousVersion)
	previousInfo, previousErr := os.Lstat(previous)
	alreadyRestored := currentIsPrevious && errors.Is(previousErr, os.ErrNotExist)
	if previousErr != nil && !errors.Is(previousErr, os.ErrNotExist) {
		return result, fmt.Errorf("inspect previous update binary: %w", previousErr)
	}
	if !alreadyRestored {
		if err := recordUpdateAudit("update.rollback_started", logging.AuditSeverityWarning, "started", pending, result.FailureStage, result.Reason); err != nil {
			return result, fmt.Errorf("record update rollback start: %w", err)
		}
	}
	if !currentIsPrevious {
		if previousInfo == nil {
			result.FailureStage = "rollback"
			result.Reason = "previous binary is missing"
			return result, errors.New(result.Reason)
		}
		if err := restorePreviousBinary(m.binaryPath, previous); err != nil {
			result.FailureStage = "rollback"
			result.Reason = "previous binary could not be restored"
			auditErr := recordUpdateAudit("update.rollback_failed", logging.AuditSeverityError, "failure", pending, result.FailureStage, result.Reason)
			return result, errors.Join(fmt.Errorf("restore previous update binary: %w", err), auditErr)
		}
	}
	if err := recordUpdateAudit("update.rolled_back", logging.AuditSeverityWarning, "success", pending, result.FailureStage, result.Reason); err != nil {
		return result, fmt.Errorf("record completed update rollback: %w", err)
	}
	if err := os.Remove(previous); err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("remove restored previous binary copy: %w", err)
	}
	for _, suffix := range []string{".ready", ".attempt", ".attempt.consumed", ".rolled_back"} {
		if err := os.Remove(updateMarkerPath(m.dataDir, pending.AttemptedVersion, suffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return result, fmt.Errorf("remove update marker: %w", err)
		}
	}
	if err := os.Remove(pendingRecordPath(m.binaryPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("remove rolled-back update record: %w", err)
	}
	return result, nil
}

func recordUpdateAudit(event string, severity logging.AuditSeverity, outcome string, pending pendingUpdate, stage, reason string) error {
	cfg, err := config.LoadServerConfigFromFile(config.GetConfigPath())
	if err != nil || cfg == nil {
		cfg = config.DefaultServerConfig()
	}
	path := filepath.Join(config.GetLogDir(), config.AuditLogFilename(cfg))
	logger := logging.NewAuditLogger(path)
	logger.LogEvent(logging.AuditAction(event), logging.AuditCategorySystem, severity, logging.AuditActor{Type: "system", Username: "system"}, nil, outcome, map[string]interface{}{
		"previous_version":  pending.PreviousVersion,
		"attempted_version": pending.AttemptedVersion,
		"failure_stage":     stage,
		"reason":            reason,
	}, reason)
	return logger.Close()
}

// MarkUpdateReady records successful listener readiness for the pending
// candidate. It creates the marker atomically in the application update area.
func (m *Manager) MarkUpdateReady(version string) error {
	if m.dataDir == "" {
		return errors.New("update data directory is not configured")
	}
	if version == "" {
		return errors.New("ready update version is empty")
	}
	if err := os.MkdirAll(filepath.Join(m.dataDir, "update"), 0o700); err != nil {
		return err
	}
	return atomicWrite(updateMarkerPath(m.dataDir, version, ".ready"), []byte(version+"\n"), 0o600)
}

// RestartAfterUpdate restarts the server through its service manager when one
// is installed, supervises readiness, and restores the previous image on
// failure. An unsupervised install starts the server binary directly.
func (m *Manager) RestartAfterUpdate(version string) error {
	if !ServiceManaged() && !ServiceInstalled() {
		return restartServerSelf()
	}
	deadline := time.Now().Add(90 * time.Second)
	if err := RestartService(); err != nil {
		return fmt.Errorf("restart updated service: %w", err)
	}
	readyPath := updateMarkerPath(m.dataDir, version, ".ready")
	for time.Now().Before(deadline) {
		if readyMarkerMatches(readyPath, version) {
			pending, err := pendingUpdateForBinary(m.binaryPath)
			if err != nil {
				return fmt.Errorf("read ready pending update: %w", err)
			}
			if err := m.finalizePendingUpdate(pending); err != nil {
				return err
			}
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err := stopService(); err != nil {
		return fmt.Errorf("stop unhealthy updated service: %w", err)
	}
	pending, err := pendingUpdateForBinary(m.binaryPath)
	if err != nil {
		return fmt.Errorf("read update for rollback: %w", err)
	}
	marker := rollbackMarker{
		PreviousVersion:  pending.PreviousVersion,
		AttemptedVersion: pending.AttemptedVersion,
		FailureStage:     "readiness",
		Reason:           "candidate did not become ready within 90 seconds",
	}
	if _, err := m.rollbackPendingUpdate(pending); err != nil {
		marker.FailureStage = "rollback"
		marker.Reason = "previous binary could not be restored"
		return errors.Join(errors.New(marker.Reason), err)
	}
	encoded, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	if err := writeRollbackMarker(m.dataDir, version, encoded); err != nil {
		return fmt.Errorf("write rollback notification marker: %w", err)
	}
	if err := RestartService(); err != nil {
		return fmt.Errorf("restart rolled-back service: %w", err)
	}
	return fmt.Errorf("update %s rolled back after readiness timeout", version)
}

func (m *Manager) finalizePendingUpdate(pending pendingUpdate) error {
	if err := recordUpdateAudit("update.installed", logging.AuditSeverityInfo, "success", pending, "readiness", "candidate reached readiness"); err != nil {
		return fmt.Errorf("record finalized update: %w", err)
	}
	if err := os.Remove(previousBinaryPath(m.binaryPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove finalized previous binary: %w", err)
	}
	if err := os.Remove(pendingRecordPath(m.binaryPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove finalized pending update record: %w", err)
	}
	for _, suffix := range []string{".ready", ".attempt", ".attempt.consumed", ".rolled_back"} {
		if err := os.Remove(updateMarkerPath(m.dataDir, pending.AttemptedVersion, suffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove update marker: %w", err)
		}
	}
	return nil
}

// ConsumeRollbackNotification reads and removes the one-shot service marker.
func (m *Manager) ConsumeRollbackNotification() (*RecoveryResult, error) {
	updateDir := filepath.Join(m.dataDir, "update")
	entries, err := os.ReadDir(updateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".rolled_back") {
			continue
		}
		path := filepath.Join(updateDir, entry.Name())
		data, err := readProtectedState(path)
		if err != nil {
			return nil, err
		}
		var marker rollbackMarker
		if err := json.Unmarshal(data, &marker); err != nil {
			return nil, err
		}
		if marker.PreviousVersion != config.Version || marker.AttemptedVersion == "" || marker.FailureStage == "" || marker.Reason == "" {
			return nil, errors.New("rollback notification marker is invalid")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
		return &RecoveryResult{
			PreviousVersion:  marker.PreviousVersion,
			AttemptedVersion: marker.AttemptedVersion,
			FailureStage:     marker.FailureStage,
			Reason:           marker.Reason,
		}, nil
	}
	return nil, nil
}

func pendingUpdateForBinary(binaryPath string) (pendingUpdate, error) {
	return readPendingUpdate(pendingRecordPath(binaryPath))
}

func regularMarkerExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func readyMarkerMatches(path, version string) bool {
	data, err := readProtectedState(path)
	return err == nil && string(data) == version+"\n"
}
