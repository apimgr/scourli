package server

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/owner"
)

type backupTestCheckView struct {
	Label  string
	Passed bool
}

type backupTestArchiveView struct {
	Filename string
	Passed   bool
	Error    string
	Checks   []backupTestCheckView
}

func (s *Server) handleBackupTestPage(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackupTestOperator(w, r) {
		return
	}
	s.renderBackupTestPage(w, r, "", nil, "", http.StatusOK)
}

func (s *Server) handleBackupTestSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackupTestOperator(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		s.renderBackupTestPage(w, r, "", nil, i18n.RequestString(r, "server_cli.maintenance.backup_test_arguments"), http.StatusBadRequest)
		return
	}
	filename := strings.TrimSpace(r.PostForm.Get("backup_file"))
	cfg := s.config
	if cfg == nil {
		cfg = config.DefaultServerConfig()
	}
	manager := backup.NewManager()
	limits, err := backup.RestoreLimitsFromConfig(cfg.Server.Restore)
	if err != nil {
		s.renderBackupTestPage(w, r, filename, nil, i18n.RequestString(r, "server_cli.maintenance.backup_test_no_results"), http.StatusInternalServerError)
		return
	}
	manager.SetRestoreLimits(limits)
	manager.SetContext(r.Context())
	password := os.Getenv(strings.ToUpper(config.ProjectName) + "_BACKUP_PASSWORD")
	archives, err := manager.TestBackups(filename, password)
	if err != nil {
		status := http.StatusInternalServerError
		message := i18n.RequestString(r, "server_cli.maintenance.backup_test_no_results")
		switch {
		case errors.Is(err, backup.ErrBackupTestFileNotFound), errors.Is(err, backup.ErrBackupTestNoFull):
			status = http.StatusNotFound
		case errors.Is(err, backup.ErrBackupTestInvalidFilename):
			status = http.StatusUnprocessableEntity
			message = i18n.RequestString(r, "server_cli.maintenance.backup_test_arguments")
		}
		s.renderBackupTestPage(w, r, filename, nil, message, status)
		return
	}
	s.renderBackupTestPage(w, r, filename, archives, "", http.StatusOK)
}

func (s *Server) requireBackupTestOperator(w http.ResponseWriter, r *http.Request) bool {
	identity, ok, limited := s.ownerWebIdentity(w, r, true)
	if limited {
		return false
	}
	if !ok || identity.Kind != "operator" || identity.OwnerID != owner.SystemOwnerID {
		http.Error(w, i18n.RequestString(r, "errors.forbidden"), http.StatusForbidden)
		return false
	}
	return true
}

func (s *Server) renderBackupTestPage(w http.ResponseWriter, r *http.Request, filename string, results []backup.BackupTestArchive, message string, status int) {
	page := s.newPageData(w, r, i18n.RequestString(r, "server_cli.completions.verify_backup"), "backup_test")
	page.Title = i18n.RequestString(r, "server_cli.completions.verify_backup")
	checks := []struct {
		label string
		value func(*backup.VerificationResult) bool
	}{
		{"server_cli.maintenance.backup_check_file_exists", func(result *backup.VerificationResult) bool { return result.FileExists }},
		{"server_cli.maintenance.backup_check_size", func(result *backup.VerificationResult) bool { return result.SizeValid }},
		{"server_cli.maintenance.backup_check_manifest", func(result *backup.VerificationResult) bool { return result.ManifestValid }},
		{"server_cli.maintenance.backup_check_checksum", func(result *backup.VerificationResult) bool { return result.ChecksumValid }},
		{"server_cli.maintenance.backup_check_content", func(result *backup.VerificationResult) bool { return result.ContentValid }},
		{"server_cli.maintenance.backup_check_database", func(result *backup.VerificationResult) bool { return result.DatabaseValid }},
		{"server_cli.maintenance.backup_check_decryption", func(result *backup.VerificationResult) bool { return result.DecryptValid }},
		{"server_cli.maintenance.backup_check_incremental_base", func(result *backup.VerificationResult) bool { return result.BaseValid }},
	}
	views := make([]backupTestArchiveView, 0, len(results))
	for _, archive := range results {
		view := backupTestArchiveView{Filename: archive.Filename, Error: archive.Error}
		if archive.Verification != nil {
			view.Passed = archive.Error == "" && archive.Verification.AllPassed
			for _, check := range checks {
				view.Checks = append(view.Checks, backupTestCheckView{Label: i18n.RequestString(r, check.label), Passed: check.value(archive.Verification)})
			}
		}
		views = append(views, view)
	}
	page.Data = map[string]interface{}{
		"BackupFile": filename,
		"Error":      message,
		"HasResults": len(results) > 0,
		"Passed":     backup.BackupTestPassed(results),
		"Archives":   views,
	}
	w.Header().Set("Cache-Control", "private, no-store")
	s.renderPageTemplateStatus(w, r, "backup_test", page, status)
}
