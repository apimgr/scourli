package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
)

const maintenanceStateFilename = "maintenance-state.json"

type maintenanceState struct {
	StartedAt time.Time `json:"started_at"`
	Reason    string    `json:"reason"`
}

func storeMaintenanceState(dataDir, reason string, startedAt time.Time) (bool, error) {
	path, err := resolveMaintenanceStatePath(filepath.Join(dataDir, maintenanceStateFilename))
	if err != nil {
		return false, fmt.Errorf("resolve maintenance state path: %w", err)
	}
	if _, err := os.Lstat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect maintenance state: %w", err)
	}

	temp, err := os.CreateTemp(filepath.Dir(path), ".maintenance-state-*.tmp")
	if err != nil {
		return false, fmt.Errorf("create maintenance state: %w", err)
	}
	tempPath := temp.Name()
	defer func() {
		if err := os.Remove(tempPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("could not remove maintenance state temporary file", "err", err)
		}
	}()
	if err := temp.Chmod(0o600); err != nil {
		if closeErr := temp.Close(); closeErr != nil {
			slog.Warn("could not close maintenance state temporary file", "err", closeErr)
		}
		return false, fmt.Errorf("secure maintenance state: %w", err)
	}
	encoder := json.NewEncoder(temp)
	if err := encoder.Encode(maintenanceState{StartedAt: startedAt.UTC(), Reason: reason}); err != nil {
		if closeErr := temp.Close(); closeErr != nil {
			slog.Warn("could not close maintenance state temporary file", "err", closeErr)
		}
		return false, fmt.Errorf("encode maintenance state: %w", err)
	}
	if err := temp.Sync(); err != nil {
		if closeErr := temp.Close(); closeErr != nil {
			slog.Warn("could not close maintenance state temporary file", "err", closeErr)
		}
		return false, fmt.Errorf("sync maintenance state: %w", err)
	}
	if err := temp.Close(); err != nil {
		return false, fmt.Errorf("close maintenance state: %w", err)
	}
	if err := os.Link(tempPath, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, fmt.Errorf("publish maintenance state: %w", err)
	}
	if err := os.Remove(tempPath); err != nil {
		return true, fmt.Errorf("remove linked maintenance state temporary file: %w", err)
	}
	if err := syncMaintenanceStateDirectory(filepath.Dir(path)); err != nil {
		return true, fmt.Errorf("sync maintenance state directory: %w", err)
	}
	return true, nil
}

func claimMaintenanceState(dataDir string) (*maintenanceState, bool, error) {
	path, err := resolveMaintenanceStatePath(filepath.Join(dataDir, maintenanceStateFilename))
	if err != nil {
		return nil, false, fmt.Errorf("resolve maintenance state path: %w", err)
	}
	markerInfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("inspect maintenance state: %w", err)
	}
	if !markerInfo.Mode().IsRegular() {
		return nil, false, errors.New("maintenance state marker is not a regular file")
	}
	marker, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("open maintenance state: %w", err)
	}
	openedInfo, statErr := marker.Stat()
	pathInfo, pathErr := os.Lstat(path)
	if statErr != nil || pathErr != nil || !pathInfo.Mode().IsRegular() || !os.SameFile(markerInfo, openedInfo) || !os.SameFile(openedInfo, pathInfo) {
		if closeErr := marker.Close(); closeErr != nil {
			slog.Warn("could not close changed maintenance state marker", "err", closeErr)
		}
		return nil, false, errors.New("maintenance state marker changed while opening")
	}
	data, readErr := io.ReadAll(marker)
	closeErr := marker.Close()
	if readErr != nil {
		if closeErr != nil {
			slog.Warn("could not close maintenance state marker", "err", closeErr)
		}
		return nil, false, fmt.Errorf("read maintenance state: %w", readErr)
	}
	if closeErr != nil {
		return nil, false, fmt.Errorf("close maintenance state: %w", closeErr)
	}
	var state maintenanceState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, false, fmt.Errorf("decode maintenance state: %w", err)
	}
	if state.StartedAt.IsZero() || state.Reason == "" {
		return nil, false, errors.New("maintenance state is missing its start time or reason")
	}
	if err := os.Remove(path); err != nil {
		return nil, false, fmt.Errorf("claim maintenance state: %w", err)
	}
	if err := syncMaintenanceStateDirectory(filepath.Dir(path)); err != nil {
		return &state, true, fmt.Errorf("sync claimed maintenance state: %w", err)
	}
	return &state, true, nil
}

func resolveMaintenanceStatePath(path string) (string, error) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	resolved := filepath.Join(parent, filepath.Base(path))
	info, err := os.Lstat(resolved)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err == nil && !info.Mode().IsRegular() {
		return "", errors.New("maintenance state marker is not a regular file")
	}
	return resolved, nil
}

func syncMaintenanceStateDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := directory.Sync(); err != nil {
		_ = directory.Close()
		return err
	}
	return directory.Close()
}

func (s *Server) recordMaintenanceEntry(reason string) {
	if s == nil {
		return
	}
	s.maintenanceTransitionMu.Lock()
	defer s.maintenanceTransitionMu.Unlock()
	created, err := storeMaintenanceState(config.GetDataDir(), reason, s.maintenanceStartedAt())
	if err != nil {
		slog.Error("could not persist maintenance state", "err", err)
	}
	if created && s.logManager != nil && s.logManager.Audit() != nil {
		s.logManager.Audit().LogMaintenanceEntered("system", "", reason)
	}
	if !created || s.config == nil || !s.config.Server.Maintenance.Notify.OnEnter {
		return
	}
	if mailer := s.currentMailer(); mailer != nil {
		if err := mailer.SendMaintenanceEntered(reason, s.maintenanceStartedAt()); err != nil {
			slog.Error("maintenance entry notification failed", "err", err)
		}
	}
}

func (s *Server) completeMaintenanceRecovery(cause, status string, allowMissingState bool) {
	if s == nil {
		return
	}
	s.maintenanceTransitionMu.Lock()
	defer s.maintenanceTransitionMu.Unlock()
	state, found, err := claimMaintenanceState(config.GetDataDir())
	if err != nil {
		slog.Error("could not claim maintenance recovery state", "err", err)
		return
	}
	if !found {
		if !allowMissingState {
			return
		}
		state = &maintenanceState{StartedAt: s.maintenanceStartedAt(), Reason: cause}
	}
	recoveredAt := time.Now().UTC()
	duration := recoveredAt.Sub(state.StartedAt)
	if duration < 0 {
		duration = 0
	}
	if s.logManager != nil && s.logManager.Audit() != nil {
		s.logManager.Audit().LogEventQuiet(
			logging.AuditActionMaintenanceExited,
			logging.AuditCategorySystem,
			logging.AuditSeverityInfo,
			logging.AuditActor{Type: "system", Username: "system"},
			nil,
			"success",
			map[string]interface{}{"cause": cause, "duration": duration.String()},
			state.Reason,
		)
	}
	if s.config == nil || !s.config.Server.Maintenance.Notify.OnExit {
		return
	}
	if mailer := s.currentMailer(); mailer != nil {
		if err := mailer.SendMaintenanceRecovered(cause, recoveredAt, status); err != nil {
			slog.Error("maintenance recovery notification failed", "err", err)
		}
	}
}

func (s *Server) maintenanceActive() bool {
	if s == nil {
		return false
	}
	return (s.config != nil && s.config.Server.MaintenanceMode) || s.schemaInitializationFailed.Load() || s.databaseInitializationFailed.Load()
}

func (s *Server) completeOperatorRestartRecovery() {
	if s == nil || s.maintenanceActive() {
		return
	}
	status := s.buildHealthInfoSnapshot().Status
	if status != "healthy" {
		status = "degraded"
	}
	s.completeMaintenanceRecovery("operator_restart", status, false)
}
