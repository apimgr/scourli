package database

import (
	"context"
	"strings"
	"testing"
)

func TestMigrateSecurityReportIDWindowBackfillsUTCSubmissionWindow(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `CREATE TABLE security_reports (tracking_id TEXT PRIMARY KEY, created_at TEXT NOT NULL)`); err != nil {
		t.Fatalf("create legacy security_reports: %v", err)
	}
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO security_reports(tracking_id, created_at) VALUES ('sec_before', '2024-01-02 23:59:59'), ('sec_after', '2024-01-03T00:00:00Z')`); err != nil {
		t.Fatalf("insert legacy security reports: %v", err)
	}
	if err := migrateSecurityReportIDWindow(ctx, db, "security_reports"); err != nil {
		t.Fatalf("migrateSecurityReportIDWindow(): %v", err)
	}
	for _, test := range []struct {
		id   string
		want int64
	}{
		{"sec_before", 9862},
		{"sec_after", 9862},
	} {
		var got int64
		if err := db.QueryRow(ctx, `SELECT id_window FROM security_reports WHERE tracking_id = ?`, test.id).Scan(&got); err != nil {
			t.Fatalf("read %s id_window: %v", test.id, err)
		}
		if got != test.want {
			t.Errorf("%s id_window = %d, want %d", test.id, got, test.want)
		}
	}
}

func TestMigrateSecurityReportIDWindowRejectsUnparseableTimestampAtomically(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `CREATE TABLE security_reports (tracking_id TEXT PRIMARY KEY, created_at TEXT NOT NULL)`); err != nil {
		t.Fatalf("create legacy security_reports: %v", err)
	}
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO security_reports(tracking_id, created_at) VALUES ('sec_bad', 'not-a-timestamp')`); err != nil {
		t.Fatalf("insert legacy security report: %v", err)
	}
	if err := migrateSecurityReportIDWindow(ctx, db, "security_reports"); err == nil || !strings.Contains(err.Error(), "unparseable created_at") {
		t.Fatalf("migrateSecurityReportIDWindow() error = %v, want unparseable timestamp error", err)
	}
	columns, err := tableColumns(ctx, db, "security_reports")
	if err != nil {
		t.Fatalf("inspect legacy schema after failed migration: %v", err)
	}
	if _, exists := columns["id_window"]; exists {
		t.Fatal("failed migration left the id_window column behind")
	}
}

func TestMigrateSecurityReportIDWindowRepairsPriorZeroDefault(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `CREATE TABLE security_reports (tracking_id TEXT PRIMARY KEY, id_window BIGINT NOT NULL DEFAULT 0, created_at TEXT NOT NULL)`); err != nil {
		t.Fatalf("create intermediate security_reports: %v", err)
	}
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO security_reports(tracking_id, created_at) VALUES ('sec_legacy', '2024-01-02 23:59:59')`); err != nil {
		t.Fatalf("insert legacy security report: %v", err)
	}
	if err := migrateSecurityReportIDWindow(ctx, db, "security_reports"); err != nil {
		t.Fatalf("migrateSecurityReportIDWindow(): %v", err)
	}
	var got int64
	if err := db.QueryRow(ctx, `SELECT id_window FROM security_reports WHERE tracking_id = 'sec_legacy'`).Scan(&got); err != nil {
		t.Fatalf("read repaired id_window: %v", err)
	}
	if got != 9862 {
		t.Fatalf("repaired id_window = %d, want 9862", got)
	}
}

func TestEnsureSecurityReportColumnsAddsResearcherLanguageDefault(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `CREATE TABLE security_reports (tracking_id TEXT PRIMARY KEY, created_at TEXT NOT NULL)`); err != nil {
		t.Fatalf("create legacy security_reports: %v", err)
	}
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO security_reports(tracking_id, created_at) VALUES ('sec_legacy', '2024-01-02 23:59:59')`); err != nil {
		t.Fatalf("insert legacy security report: %v", err)
	}
	if err := ensureSecurityReportColumns(ctx, db); err != nil {
		t.Fatalf("ensureSecurityReportColumns(): %v", err)
	}
	var language string
	if err := db.QueryRow(ctx, `SELECT researcher_language FROM security_reports WHERE tracking_id = 'sec_legacy'`).Scan(&language); err != nil {
		t.Fatalf("read migrated researcher language: %v", err)
	}
	if language != "en" {
		t.Fatalf("migrated researcher language = %q, want en", language)
	}
	if err := ensureSecurityReportColumns(ctx, db); err != nil {
		t.Fatalf("repeat ensureSecurityReportColumns(): %v", err)
	}
}
