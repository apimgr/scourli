package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/logging"
)

func TestMinimumComplianceAuditRetention(t *testing.T) {
	tests := []struct {
		name       string
		compliance config.ComplianceConfig
		want       time.Duration
	}{
		{name: "disabled", want: 0},
		{name: "GDPR", compliance: config.ComplianceConfig{GDPR: true}, want: 365 * 24 * time.Hour},
		{name: "HIPAA", compliance: config.ComplianceConfig{HIPAA: true}, want: 6 * 365 * 24 * time.Hour},
		{name: "strictest enabled", compliance: config.ComplianceConfig{HIPAA: true, ISO27001: true}, want: 6 * 365 * 24 * time.Hour},
		{name: "unspecified template retention", compliance: config.ComplianceConfig{FedRAMP: true}, want: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := MinimumComplianceAuditRetention(test.compliance); got != test.want {
				t.Errorf("MinimumComplianceAuditRetention() = %s, want %s", got, test.want)
			}
		})
	}
}

func TestConfigureAuditRetentionKeepsRecentAuditForComplianceMinimum(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	audit := logging.NewAuditLogger(path)
	t.Cleanup(func() { _ = audit.Close() })
	cfg := config.DefaultServerConfig()
	cfg.Server.Logs.Defaults.Keep = "none"
	cfg.Server.Compliance.GDPR = true
	if err := configureAuditRetention(cfg, audit); err != nil {
		t.Fatalf("configureAuditRetention: %v", err)
	}
	audit.LogConfigChange("operator", "", "test", "value")
	if err := audit.Rotate(); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	rotated := path + "." + time.Now().UTC().Format("2006-01-02")
	if _, err := os.Stat(rotated); err != nil {
		t.Fatalf("compliance minimum removed recent rotated audit file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "audit.anchor")); err != nil {
		t.Fatalf("audit anchor missing after rotation: %v", err)
	}
}

func TestConfigureLogRotationAppliesGlobalCompressionAndAuditOverride(t *testing.T) {
	logDir := t.TempDir()
	manager := logging.NewManager(logDir)
	t.Cleanup(func() { _ = manager.Close() })
	cfg := config.DefaultServerConfig()
	cfg.Server.Logs.Defaults.Keep = "forever"
	cfg.Server.Logs.Compress = true
	cfg.Server.Logs.Audit.Compress = config.OptionalBool{Set: true, Value: false}
	if err := configureAuditRetention(cfg, manager.Audit()); err != nil {
		t.Fatalf("configureAuditRetention: %v", err)
	}
	if err := configureLogRotation(cfg, manager); err != nil {
		t.Fatalf("configureLogRotation: %v", err)
	}
	manager.Server().Info("rotation policy test")
	manager.Audit().LogConfigChange("operator", "", "test", "rotation policy")
	if err := manager.RotateAll(); err != nil {
		t.Fatalf("RotateAll: %v", err)
	}
	serverArchives, err := filepath.Glob(filepath.Join(logDir, "server.log.*.gz"))
	if err != nil || len(serverArchives) != 1 {
		t.Fatalf("compressed server archives = %v, err=%v; want one", serverArchives, err)
	}
	auditArchives, err := filepath.Glob(filepath.Join(logDir, "audit.log.*"))
	if err != nil || len(auditArchives) != 1 || filepath.Ext(auditArchives[0]) == ".gz" {
		t.Fatalf("audit archives = %v, err=%v; want one uncompressed archive", auditArchives, err)
	}
	if err := manager.RotateAll(); err != nil {
		t.Fatalf("second RotateAll in the same UTC period: %v", err)
	}
	serverArchives, err = filepath.Glob(filepath.Join(logDir, "server.log.*.gz"))
	if err != nil || len(serverArchives) != 1 {
		t.Fatalf("same-period server archives = %v, err=%v; want no extra rotation", serverArchives, err)
	}
}

func TestAuditLoggerMirrorsAfterFileAppend(t *testing.T) {
	server := newTestServer(t)
	server.logManager.Audit().LogEvent(logging.AuditAction("test.audit_mirror"), logging.AuditCategorySystem,
		logging.AuditSeverityInfo, logging.AuditActor{Type: "system"}, &logging.AuditTarget{Type: "test", Name: "mirror"},
		"success", map[string]interface{}{"test": true}, "")
	table := database.ServerTableName(server.dbManager.ServerDB(), "audit_log")
	var id, details string
	if err := server.dbManager.ServerDB().QueryRow(context.Background(),
		"SELECT id, details FROM "+table+" WHERE action = ? AND resource_id = ?", "test.audit_mirror", "mirror").Scan(&id, &details); err != nil {
		t.Fatalf("read audit mirror: %v", err)
	}
	if id == "" || !strings.Contains(details, `"audit_id":"`+id+`"`) {
		t.Fatalf("audit mirror id/details = (%q, %q), want matching file id in details", id, details)
	}
}

func TestCleanupAuditMirrorUsesConfiguredHorizonAndComplianceFloor(t *testing.T) {
	server := newTestServer(t)
	db := server.dbManager.ServerDB()
	table := database.ServerTableName(db, "audit_log")
	now := time.Now().UTC().Truncate(time.Second)
	insert := func(id string, age time.Duration) {
		t.Helper()
		if _, err := db.Exec(context.Background(), "INSERT INTO "+table+" (id, timestamp, actor_type, action) VALUES (?, ?, 'system', 'test.retention')",
			id, now.Add(-age).Format("2006-01-02 15:04:05")); err != nil {
			t.Fatalf("insert audit mirror fixture %s: %v", id, err)
		}
	}
	count := func(id string) int64 {
		t.Helper()
		var value int64
		if err := db.QueryRow(context.Background(), "SELECT COUNT(*) FROM "+table+" WHERE id = ?", id).Scan(&value); err != nil {
			t.Fatalf("count audit mirror fixture %s: %v", id, err)
		}
		return value
	}
	cfg := config.DefaultServerConfig()
	cfg.Server.Logs.Defaults.Keep = "none"
	insert("mirror-none-expired", 100*24*time.Hour)
	insert("mirror-none-recent", 20*24*time.Hour)
	removed, err := cleanupAuditMirror(context.Background(), db, cfg, now)
	if err != nil || removed != 1 || count("mirror-none-expired") != 0 || count("mirror-none-recent") != 1 {
		t.Fatalf("none retention removed=%d err=%v expired=%d recent=%d", removed, err, count("mirror-none-expired"), count("mirror-none-recent"))
	}
	cfg.Server.Logs.Audit.Keep = "7d"
	insert("mirror-age-expired", 20*24*time.Hour)
	removed, err = cleanupAuditMirror(context.Background(), db, cfg, now)
	if err != nil || removed != 2 || count("mirror-age-expired") != 0 || count("mirror-none-recent") != 0 {
		t.Fatalf("age retention removed=%d err=%v age-expired=%d prior-recent=%d", removed, err, count("mirror-age-expired"), count("mirror-none-recent"))
	}
	cfg.Server.Logs.Audit.Keep = "forever"
	insert("mirror-forever", 500*24*time.Hour)
	removed, err = cleanupAuditMirror(context.Background(), db, cfg, now)
	if err != nil || removed != 0 || count("mirror-forever") != 1 {
		t.Fatalf("forever retention removed=%d err=%v row=%d", removed, err, count("mirror-forever"))
	}
	cfg.Server.Logs.Audit.Keep = "30d"
	cfg.Server.Compliance.GDPR = true
	insert("mirror-compliance-floor", 200*24*time.Hour)
	removed, err = cleanupAuditMirror(context.Background(), db, cfg, now)
	if err != nil || removed != 1 || count("mirror-compliance-floor") != 1 || count("mirror-forever") != 0 {
		t.Fatalf("compliance floor removed=%d err=%v floor-row=%d over-floor-row=%d", removed, err, count("mirror-compliance-floor"), count("mirror-forever"))
	}
}
