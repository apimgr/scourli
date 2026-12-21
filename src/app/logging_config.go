package app

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
)

func configuredLogManager() *logging.Manager {
	logDirectory := config.GetLogDir()
	filename := config.AuditLogFilename(loadedServerConfig)
	if !config.StartedElevated() {
		if err := os.Chmod(filepath.Join(logDirectory, filename), 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("could not restrict user-mode audit log permissions", "err", err)
		}
	}
	return logging.NewManagerWithAuditFilename(logDirectory, filename)
}
