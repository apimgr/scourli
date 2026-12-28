package database

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSeedServerDatabaseFromSQLiteOnlySeedsEmptyDestination(t *testing.T) {
	ctx := context.Background()
	newManager := func(t *testing.T, dir string) *DatabaseManager {
		t.Helper()
		manager, err := NewDatabaseManager(&DatabaseConfig{Driver: "sqlite", DataDir: dir, MaxOpen: 2, MaxIdle: 1})
		if err != nil {
			t.Fatalf("NewDatabaseManager(): %v", err)
		}
		if err := InitSchema(ctx, manager); err != nil {
			if closeErr := manager.Close(); closeErr != nil {
				t.Fatalf("InitSchema(): %v; close database manager: %v", err, closeErr)
			}
			t.Fatalf("InitSchema(): %v", err)
		}
		t.Cleanup(func() {
			if err := manager.Close(); err != nil {
				t.Errorf("close database manager: %v", err)
			}
		})
		return manager
	}

	source := newManager(t, filepath.Join(t.TempDir(), "source"))
	if _, err := source.ServerDB().Exec(ctx, `INSERT INTO owners (id) VALUES (?)`, "owner-1"); err != nil {
		t.Fatalf("insert source owner: %v", err)
	}
	if _, err := source.ServerDB().Exec(ctx, `INSERT INTO api_tokens (id, owner_id, kind, scope, token_hash, token_prefix, token_last4, token_enc) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"token-1", "owner-1", "primary", "read-write", "hash", "prefix", "last4", "encrypted"); err != nil {
		t.Fatalf("insert source token: %v", err)
	}
	snapshot := filepath.Join(t.TempDir(), "server.db")
	if err := source.ServerDB().SnapshotTo(ctx, snapshot); err != nil {
		t.Fatalf("SnapshotTo(): %v", err)
	}

	emptyTarget := newManager(t, filepath.Join(t.TempDir(), "empty-target"))
	seeded, err := SeedServerDatabaseFromSQLite(ctx, snapshot, emptyTarget.ServerDB())
	if err != nil || !seeded {
		t.Fatalf("SeedServerDatabaseFromSQLite(empty): seeded=%v, err=%v", seeded, err)
	}
	var tokenCount int
	if err := emptyTarget.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM api_tokens WHERE id = ?`, "token-1").Scan(&tokenCount); err != nil {
		t.Fatalf("query seeded token: %v", err)
	}
	if tokenCount != 1 {
		t.Fatalf("seeded token count = %d, want 1", tokenCount)
	}
	seeded, err = SeedServerDatabaseFromSQLite(ctx, snapshot, emptyTarget.ServerDB())
	if err != nil || seeded {
		t.Fatalf("SeedServerDatabaseFromSQLite(non-empty): seeded=%v, err=%v; want no-op", seeded, err)
	}

	nonEmptyTarget := newManager(t, filepath.Join(t.TempDir(), "non-empty-target"))
	if _, err := nonEmptyTarget.ServerDB().Exec(ctx, `INSERT INTO owners (id) VALUES (?)`, "existing-owner"); err != nil {
		t.Fatalf("insert existing target owner: %v", err)
	}
	seeded, err = SeedServerDatabaseFromSQLite(ctx, snapshot, nonEmptyTarget.ServerDB())
	if err != nil || seeded {
		t.Fatalf("SeedServerDatabaseFromSQLite(existing): seeded=%v, err=%v; want untouched", seeded, err)
	}
	if err := nonEmptyTarget.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM api_tokens`).Scan(&tokenCount); err != nil {
		t.Fatalf("query existing target tokens: %v", err)
	}
	if tokenCount != 0 {
		t.Fatalf("existing target gained %d tokens, want no imported rows", tokenCount)
	}
}

func TestRestoreServerDatabaseFromSQLiteRollsBackSeedWhenSecretsInvalid(t *testing.T) {
	ctx := context.Background()
	openManager := func(t *testing.T, dir string) *DatabaseManager {
		t.Helper()
		manager, err := NewDatabaseManager(&DatabaseConfig{Driver: "sqlite", DataDir: dir, MaxOpen: 2, MaxIdle: 1})
		if err != nil {
			t.Fatalf("NewDatabaseManager(): %v", err)
		}
		if err := InitSchema(ctx, manager); err != nil {
			t.Fatalf("InitSchema(): %v", err)
		}
		t.Cleanup(func() {
			if err := manager.Close(); err != nil {
				t.Errorf("close database manager: %v", err)
			}
		})
		return manager
	}
	source := openManager(t, filepath.Join(t.TempDir(), "source"))
	if _, err := source.ServerDB().Exec(ctx, `INSERT INTO owners (id) VALUES (?)`, "owner-rollback"); err != nil {
		t.Fatalf("insert source owner: %v", err)
	}
	snapshot := filepath.Join(t.TempDir(), "server.db")
	if err := source.ServerDB().SnapshotTo(ctx, snapshot); err != nil {
		t.Fatalf("SnapshotTo(): %v", err)
	}
	target := openManager(t, filepath.Join(t.TempDir(), "target"))
	_, err := RestoreServerDatabaseFromSQLite(ctx, snapshot, target.ServerDB(), []AppSecret{{Name: "", Value: "invalid"}})
	if err == nil {
		t.Fatal("RestoreServerDatabaseFromSQLite() succeeded with invalid secret data")
	}
	var count int
	if err := target.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM owners WHERE id = ?`, "owner-rollback").Scan(&count); err != nil {
		t.Fatalf("query target owner after rollback: %v", err)
	}
	if count != 0 {
		t.Fatalf("failed combined restore left %d seeded owner rows, want rollback", count)
	}
}

func TestRestoreServerDatabaseFromSQLiteRemoteSemantics(t *testing.T) {
	ctx := context.Background()
	openManager := func(t *testing.T, dir string, remote bool) *DatabaseManager {
		t.Helper()
		manager, err := NewDatabaseManager(&DatabaseConfig{Driver: "sqlite", DataDir: dir, MaxOpen: 2, MaxIdle: 1})
		if err != nil {
			t.Fatalf("NewDatabaseManager(): %v", err)
		}
		if remote {
			// Use the libSQL table naming and restore branches over an isolated
			// SQLite fixture, so the test does not require a remote service.
			manager.ServerDB().driver = "libsql"
		}
		if err := InitSchema(ctx, manager); err != nil {
			if closeErr := manager.Close(); closeErr != nil {
				t.Fatalf("InitSchema(): %v; close database manager: %v", err, closeErr)
			}
			t.Fatalf("InitSchema(): %v", err)
		}
		t.Cleanup(func() {
			if err := manager.Close(); err != nil {
				t.Errorf("close database manager: %v", err)
			}
		})
		return manager
	}

	source := openManager(t, filepath.Join(t.TempDir(), "source"), false)
	if _, err := source.ServerDB().Exec(ctx, `INSERT INTO owners (id) VALUES (?)`, "archived-owner"); err != nil {
		t.Fatalf("insert archived owner: %v", err)
	}
	if err := ImportAppSecrets(ctx, source.ServerDB(), []AppSecret{{Name: "installation_secret", Value: "archived-secret"}}, false); err != nil {
		t.Fatalf("import source app secret: %v", err)
	}
	snapshot := filepath.Join(t.TempDir(), "server.db")
	if err := source.ServerDB().SnapshotTo(ctx, snapshot); err != nil {
		t.Fatalf("SnapshotTo(): %v", err)
	}
	secrets := []AppSecret{{Name: "installation_secret", Value: "archived-secret"}}

	emptyRemote := openManager(t, filepath.Join(t.TempDir(), "empty-remote"), true)
	seeded, err := RestoreServerDatabaseFromSQLite(ctx, snapshot, emptyRemote.ServerDB(), secrets)
	if err != nil || !seeded {
		t.Fatalf("RestoreServerDatabaseFromSQLite(empty remote): seeded=%v, err=%v", seeded, err)
	}
	var count int
	if err := emptyRemote.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM srv_owners WHERE id = ?`, "archived-owner").Scan(&count); err != nil {
		t.Fatalf("query seeded remote owner: %v", err)
	}
	if count != 1 {
		t.Fatalf("seeded remote archived owner count = %d, want 1", count)
	}
	var secret string
	if err := emptyRemote.ServerDB().QueryRow(ctx, `SELECT value FROM srv_app_secrets WHERE name = ?`, "installation_secret").Scan(&secret); err != nil {
		t.Fatalf("query seeded remote secret: %v", err)
	}
	if secret != "archived-secret" {
		t.Fatalf("seeded remote secret = %q, want archived value", secret)
	}

	populatedRemote := openManager(t, filepath.Join(t.TempDir(), "populated-remote"), true)
	if _, err := populatedRemote.ServerDB().Exec(ctx, `INSERT INTO srv_owners (id) VALUES (?)`, "existing-owner"); err != nil {
		t.Fatalf("insert existing remote owner: %v", err)
	}
	if _, err := populatedRemote.ServerDB().Exec(ctx, `INSERT INTO srv_app_secrets (name, value, updated_at) VALUES (?, ?, ?)`, "installation_secret", "live-secret", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("insert existing remote secret: %v", err)
	}
	seeded, err = RestoreServerDatabaseFromSQLite(ctx, snapshot, populatedRemote.ServerDB(), secrets)
	if err != nil || seeded {
		t.Fatalf("RestoreServerDatabaseFromSQLite(populated remote): seeded=%v, err=%v; want existing database untouched", seeded, err)
	}
	if err := populatedRemote.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM srv_owners WHERE id = ?`, "existing-owner").Scan(&count); err != nil {
		t.Fatalf("query existing remote owner: %v", err)
	}
	if count != 1 {
		t.Fatalf("existing remote owner count = %d, want 1", count)
	}
	if err := populatedRemote.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM srv_owners WHERE id = ?`, "archived-owner").Scan(&count); err != nil {
		t.Fatalf("query archived owner on populated remote: %v", err)
	}
	if count != 0 {
		t.Fatalf("populated remote imported %d archived owners, want 0", count)
	}
	if err := populatedRemote.ServerDB().QueryRow(ctx, `SELECT value FROM srv_app_secrets WHERE name = ?`, "installation_secret").Scan(&secret); err != nil {
		t.Fatalf("query preserved remote secret: %v", err)
	}
	if secret != "live-secret" {
		t.Fatalf("populated remote secret = %q, want existing value", secret)
	}
}

func TestSQLiteBackupQueryContextAddsDeadline(t *testing.T) {
	timeout := time.Second
	ctx, cancel := sqliteBackupQueryContext(context.Background(), timeout)
	defer cancel()

	deadline, ok := ctx.Deadline()
	remaining := time.Until(deadline)
	if !ok || remaining <= 0 || remaining > timeout {
		t.Fatalf("SQLite backup query deadline = (%v, %t), remaining=%s; want within %s", deadline, ok, remaining, timeout)
	}
}
