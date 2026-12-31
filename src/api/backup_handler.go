package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/config"
)

type backupTestRequest struct {
	BackupFile string `json:"backup_file"`
}

type backupTestResponse struct {
	Passed   bool                       `json:"passed"`
	Archives []backup.BackupTestArchive `json:"archives"`
}

func (h *Handler) handleBackupTest(w http.ResponseWriter, r *http.Request) {
	h.requireOperator(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		var request backupTestRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			h.writeError(w, r, "BAD_REQUEST", "Invalid backup test request", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			h.writeError(w, r, "BAD_REQUEST", "Invalid backup test request", http.StatusBadRequest)
			return
		}
		cfg := h.config
		if cfg == nil {
			cfg = config.DefaultServerConfig()
		}
		manager := backup.NewManager()
		limits, err := backup.RestoreLimitsFromConfig(cfg.Server.Restore)
		if err != nil {
			h.writeError(w, r, "INTERNAL_ERROR", "Could not resolve backup verification limits", http.StatusInternalServerError)
			return
		}
		manager.SetRestoreLimits(limits)
		manager.SetContext(r.Context())
		password := os.Getenv(strings.ToUpper(config.ProjectName) + "_BACKUP_PASSWORD")
		archives, err := manager.TestBackups(request.BackupFile, password)
		if err != nil {
			switch {
			case errors.Is(err, backup.ErrBackupTestFileNotFound), errors.Is(err, backup.ErrBackupTestNoFull):
				h.writeError(w, r, "NOT_FOUND", "Backup file was not found", http.StatusNotFound)
			case errors.Is(err, backup.ErrBackupTestInvalidFilename):
				h.writeError(w, r, "VALIDATION_FAILED", "backup_file must be a filename in a configured backup directory", http.StatusUnprocessableEntity)
			default:
				h.writeError(w, r, "INTERNAL_ERROR", "Could not verify backup files", http.StatusInternalServerError)
			}
			return
		}
		h.jsonResponse(w, http.StatusOK, &APIResponse{
			OK:   true,
			Data: backupTestResponse{Passed: backup.BackupTestPassed(archives), Archives: archives},
			Meta: &APIMeta{Version: h.apiVersion()},
		})
	})(w, r)
}
