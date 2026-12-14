package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalMirrorFullSyncCopiesTablesAndMetadata(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote, err := sql.Open("sqlite", filepath.Join(root, "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	for _, statement := range []string{
		`CREATE TABLE srv_owners (id TEXT PRIMARY KEY, updated_at TEXT NOT NULL, label TEXT NOT NULL)`,
		`CREATE TABLE rate_limits (id TEXT PRIMARY KEY)`,
		`INSERT INTO srv_owners (id, updated_at, label) VALUES ('owner-1', '2026-01-02T03:04:05Z', 'owner')`,
		`INSERT INTO rate_limits (id) VALUES ('memory-only')`,
	} {
		if _, err := remote.ExecContext(ctx, statement); err != nil {
			t.Fatalf("execute remote setup statement %q: %v", statement, err)
		}
	}

	mirrorPath := filepath.Join(root, "mirror", "cache.db")
	mirror, err := openLocalMirror(mirrorPath, 1, 30*time.Second, time.Hour)
	if err != nil {
		t.Fatalf("open local mirror: %v", err)
	}
	defer mirror.close()
	if err := mirror.fullSync(ctx, remote); err != nil {
		t.Fatalf("fullSync(): %v", err)
	}
	if !mirror.hasCompletedSync(ctx) {
		t.Fatal("mirror does not report a completed sync")
	}
	var label string
	if err := mirror.db.QueryRowContext(ctx, `SELECT label FROM srv_owners WHERE id = ?`, "owner-1").Scan(&label); err != nil || label != "owner" {
		t.Fatalf("mirrored label = %q, %v; want owner", label, err)
	}
	var count int
	if err := mirror.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'rate_limits'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rate_limits was mirrored; count = %d", count)
	}
	var watermark string
	if err := mirror.db.QueryRowContext(ctx, `SELECT watermark FROM cache_meta WHERE table_name = 'srv_owners'`).Scan(&watermark); err != nil || watermark != "2026-01-02T03:04:05Z" {
		t.Fatalf("mirror watermark = %q, %v", watermark, err)
	}
	info, err := os.Stat(mirrorPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mirror file permissions = %o, want 600", info.Mode().Perm())
	}
	info, err = os.Stat(filepath.Dir(mirrorPath))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("mirror directory permissions = %o, want 700", info.Mode().Perm())
	}
}

func TestLocalMirrorReplaceExistingTableWithoutRemoteCreateSQL(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote, err := sql.Open("sqlite", filepath.Join(root, "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if _, err := remote.ExecContext(ctx, `CREATE TABLE srv_owners (id TEXT PRIMARY KEY, label TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.ExecContext(ctx, `INSERT INTO srv_owners (id, label) VALUES ('owner-1', 'remote')`); err != nil {
		t.Fatal(err)
	}

	mirror, err := openLocalMirror(filepath.Join(root, "cache", "cache.db"), 1, 30*time.Second, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.close()
	if _, err := mirror.db.ExecContext(ctx, `CREATE TABLE srv_owners (id TEXT PRIMARY KEY, label TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := mirror.replaceTable(ctx, remote, mirroredTable{
		name:    "srv_owners",
		columns: []string{"id", "label"},
		primary: []string{"id"},
	}); err != nil {
		t.Fatalf("replaceTable(): %v", err)
	}
	var label string
	if err := mirror.db.QueryRowContext(ctx, `SELECT label FROM srv_owners WHERE id = 'owner-1'`).Scan(&label); err != nil || label != "remote" {
		t.Fatalf("mirrored label = %q, %v; want remote", label, err)
	}
}

func TestNormalizeMirrorSQLRemovesSQLServerSchema(t *testing.T) {
	query := `SELECT id FROM dbo.srv_owners WHERE id = ?`
	if got := normalizeMirrorSQL(query); got != `SELECT id FROM srv_owners WHERE id = ?` {
		t.Errorf("normalizeMirrorSQL() = %q, want schema-free mirror query", got)
	}
}

func TestOpenLocalMirrorRejectsSymlinkPath(t *testing.T) {
	root := t.TempDir()
	actual := filepath.Join(root, "actual.db")
	if err := os.WriteFile(actual, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "mirror.db")
	if err := os.Symlink(actual, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if mirror, err := openLocalMirror(link, 1, time.Second, time.Minute); err == nil {
		_ = mirror.close()
		t.Fatal("openLocalMirror accepted a symlinked database path")
	}
}

func TestLocalMirrorReconcileAppliesChangedAndDeletedRows(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote, err := sql.Open("sqlite", filepath.Join(root, "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	for _, statement := range []string{
		`CREATE TABLE srv_items (id TEXT PRIMARY KEY, updated_at TEXT NOT NULL, label TEXT NOT NULL)`,
		`INSERT INTO srv_items (id, updated_at, label) VALUES ('item-1', 'one', 'old'), ('item-2', 'one', 'deleted')`,
	} {
		if _, err := remote.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	mirror, err := openLocalMirror(filepath.Join(root, "cache", "cache.db"), 1, 30*time.Second, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.close()
	if err := mirror.fullSync(ctx, remote); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`UPDATE srv_items SET updated_at='two', label='new' WHERE id='item-1'`,
		`DELETE FROM srv_items WHERE id='item-2'`,
		`INSERT INTO srv_items (id, updated_at, label) VALUES ('item-3', 'two', 'added')`,
	} {
		if _, err := remote.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := mirror.reconcile(ctx, remote); err != nil {
		t.Fatalf("reconcile(): %v", err)
	}
	var label string
	if err := mirror.db.QueryRowContext(ctx, `SELECT label FROM srv_items WHERE id='item-1'`).Scan(&label); err != nil || label != "new" {
		t.Fatalf("changed mirror row = %q, %v", label, err)
	}
	var count int
	if err := mirror.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM srv_items WHERE id='item-2'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("deleted mirror row count = %d, %v", count, err)
	}
	if err := mirror.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM srv_items WHERE id='item-3'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("added mirror row count = %d, %v", count, err)
	}
}

func TestDatabaseWritesMirrorAndReplayJournalOnRecovery(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote, err := sql.Open("sqlite", filepath.Join(root, "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	createMirrorRecoveryTables(t, ctx, remote)
	if _, err := remote.ExecContext(ctx, `INSERT INTO srv_items (id, updated_at, value) VALUES ('item-1', 'one', 'initial')`); err != nil {
		t.Fatal(err)
	}
	mirror, err := openLocalMirror(filepath.Join(root, "cache", "cache.db"), 1, time.Second, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.close()
	if err := mirror.fullSync(ctx, remote); err != nil {
		t.Fatal(err)
	}
	database := &DB{db: remote, remoteDB: remote, mirror: mirror, driver: "libsql", ready: true}
	if err := database.WriteWithTimeout(ctx, time.Second, func(tx Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE srv_items SET updated_at = 'two', value = 'remote' WHERE id = 'item-1'`)
		return err
	}); err != nil {
		t.Fatalf("remote-first write: %v", err)
	}
	var value string
	if err := mirror.db.QueryRowContext(ctx, `SELECT value FROM srv_items WHERE id = 'item-1'`).Scan(&value); err != nil || value != "remote" {
		t.Fatalf("mirrored remote write = %q, %v", value, err)
	}
	var journalCount int
	if err := mirror.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&journalCount); err != nil || journalCount != 0 {
		t.Fatalf("normal-mode journal count = %d, %v; want 0", journalCount, err)
	}
	database.mu.Lock()
	database.db = mirror.db
	database.degraded = true
	database.mu.Unlock()
	if err := database.WriteWithTimeout(ctx, time.Second, func(tx Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE srv_items SET updated_at = 'three', value = 'offline' WHERE id = 'item-1'`)
		return err
	}); err != nil {
		t.Fatalf("degraded local write: %v", err)
	}
	if err := mirror.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&journalCount); err != nil || journalCount != 1 {
		t.Fatalf("degraded journal count = %d, %v; want 1", journalCount, err)
	}
	if err := database.syncMirror(ctx); err != nil {
		t.Fatalf("syncMirror(): %v", err)
	}
	if database.IsDegraded() {
		t.Fatal("database remains degraded after successful full sync")
	}
	if err := remote.QueryRowContext(ctx, `SELECT value FROM srv_items WHERE id = 'item-1'`).Scan(&value); err != nil || value != "offline" {
		t.Fatalf("replayed remote value = %q, %v", value, err)
	}
	if err := mirror.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&journalCount); err != nil || journalCount != 0 {
		t.Fatalf("recovery journal count = %d, %v; want 0", journalCount, err)
	}
	var recoveryCount int
	if err := remote.QueryRowContext(ctx, `SELECT COUNT(*) FROM srv_audit_log WHERE action = 'database.recovered'`).Scan(&recoveryCount); err != nil || recoveryCount != 1 {
		t.Fatalf("recovery audit count = %d, %v; want 1", recoveryCount, err)
	}
}

func TestMirrorReplayKeepsRemoteValueOnUpdatedAtConflict(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote, err := sql.Open("sqlite", filepath.Join(root, "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	createMirrorRecoveryTables(t, ctx, remote)
	if _, err := remote.ExecContext(ctx, `INSERT INTO srv_items (id, updated_at, value) VALUES ('item-1', 'one', 'initial')`); err != nil {
		t.Fatal(err)
	}
	mirror, err := openLocalMirror(filepath.Join(root, "cache", "cache.db"), 1, time.Second, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.close()
	if err := mirror.fullSync(ctx, remote); err != nil {
		t.Fatal(err)
	}
	database := &DB{db: mirror.db, remoteDB: remote, mirror: mirror, driver: "libsql", ready: true, degraded: true}
	if err := database.WriteWithTimeout(ctx, time.Second, func(tx Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE srv_items SET updated_at = 'local', value = 'offline' WHERE id = 'item-1'`)
		return err
	}); err != nil {
		t.Fatalf("degraded local write: %v", err)
	}
	if _, err := remote.ExecContext(ctx, `UPDATE srv_items SET updated_at = 'remote', value = 'remote-wins' WHERE id = 'item-1'`); err != nil {
		t.Fatal(err)
	}
	replayed, conflicts, err := mirror.replayJournal(ctx, remote)
	if err != nil || replayed != 1 || conflicts != 1 {
		t.Fatalf("replayJournal() = (%d, %d, %v), want (1, 1, nil)", replayed, conflicts, err)
	}
	var value string
	if err := remote.QueryRowContext(ctx, `SELECT value FROM srv_items WHERE id = 'item-1'`).Scan(&value); err != nil || value != "remote-wins" {
		t.Fatalf("remote conflict winner = %q, %v", value, err)
	}
	var action, resourceID, details string
	if err := remote.QueryRowContext(ctx, `SELECT action, resource_id, details FROM srv_audit_log WHERE action = 'database.sync_conflict'`).Scan(&action, &resourceID, &details); err != nil || action != "database.sync_conflict" {
		t.Fatalf("conflict audit row = (%q, %q, %q), %v", action, resourceID, details, err)
	}
	if resourceID == "[\"item-1\"]" || resourceID == "item-1" {
		t.Fatalf("conflict audit resource ID contains raw row key: %q", resourceID)
	}
	var auditDetails map[string]string
	if err := json.Unmarshal([]byte(details), &auditDetails); err != nil {
		t.Fatalf("decode conflict audit details: %v", err)
	}
	if auditDetails["row_key"] != resourceID || strings.HasPrefix(auditDetails["row_key"], "[\"") {
		t.Fatalf("conflict audit row key is not consistently anonymized: resource_id=%q details=%q", resourceID, auditDetails["row_key"])
	}
}

func TestMirrorReplayKeepsRemoteValueOnBaseRowConflict(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote, err := sql.Open("sqlite", filepath.Join(root, "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	createMirrorRecoveryTables(t, ctx, remote)
	if _, err := remote.ExecContext(ctx, `INSERT INTO srv_audit_log (id, actor_type, action) VALUES ('audit-1', 'system', 'initial')`); err != nil {
		t.Fatal(err)
	}
	mirror, err := openLocalMirror(filepath.Join(root, "cache", "cache.db"), 1, time.Second, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.close()
	if err := mirror.fullSync(ctx, remote); err != nil {
		t.Fatal(err)
	}
	database := &DB{db: mirror.db, remoteDB: remote, mirror: mirror, driver: "libsql", ready: true, degraded: true}
	if err := database.WriteWithTimeout(ctx, time.Second, func(tx Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE srv_audit_log SET action = 'local-change' WHERE id = 'audit-1'`)
		return err
	}); err != nil {
		t.Fatalf("degraded local write: %v", err)
	}
	var baseRow sql.NullString
	if err := mirror.db.QueryRowContext(ctx, `SELECT base_row FROM mirror_journal`).Scan(&baseRow); err != nil || !baseRow.Valid || baseRow.String == "" {
		t.Fatalf("mirror journal base_row = %v, %v; want serialized original row", baseRow, err)
	}
	if _, err := remote.ExecContext(ctx, `UPDATE srv_audit_log SET action = 'remote-change' WHERE id = 'audit-1'`); err != nil {
		t.Fatal(err)
	}
	replayed, conflicts, err := mirror.replayJournal(ctx, remote)
	if err != nil || replayed != 1 || conflicts != 1 {
		t.Fatalf("replayJournal() = (%d, %d, %v), want (1, 1, nil)", replayed, conflicts, err)
	}
	var value string
	if err := remote.QueryRowContext(ctx, `SELECT action FROM srv_audit_log WHERE id = 'audit-1'`).Scan(&value); err != nil || value != "remote-change" {
		t.Fatalf("remote conflict winner = %q, %v", value, err)
	}
}

func createMirrorRecoveryTables(t *testing.T, ctx context.Context, database *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		`CREATE TABLE srv_items (id TEXT PRIMARY KEY, updated_at TEXT NOT NULL, value TEXT NOT NULL)`,
		`CREATE TABLE srv_audit_log (id TEXT PRIMARY KEY, timestamp DATETIME DEFAULT CURRENT_TIMESTAMP, actor_type TEXT NOT NULL, actor_id TEXT, action TEXT NOT NULL, resource_type TEXT, resource_id TEXT, details TEXT, ip_address TEXT, user_agent TEXT, severity TEXT DEFAULT 'info', category TEXT)`,
	} {
		if _, err := database.ExecContext(ctx, statement); err != nil {
			t.Fatalf("create mirror recovery table: %v", err)
		}
	}
}
