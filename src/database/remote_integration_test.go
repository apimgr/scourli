//go:build integration

package database

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRemoteDatabaseIntegration(t *testing.T) {
	driver := strings.TrimSpace(os.Getenv("SCOURLI_DB_INTEGRATION_DRIVER"))
	dsn := strings.TrimSpace(os.Getenv("SCOURLI_DB_INTEGRATION_DSN"))
	if driver == "" || dsn == "" {
		t.Skip("set SCOURLI_DB_INTEGRATION_DRIVER and SCOURLI_DB_INTEGRATION_DSN to run the remote database integration test")
	}

	dataDir := t.TempDir()
	manager, err := NewDatabaseManager(&DatabaseConfig{
		Driver:             driver,
		DSN:                dsn,
		DataDir:            dataDir,
		MirrorPath:         filepath.Join(dataDir, "mirror.db"),
		MaxOpen:            5,
		MaxIdle:            2,
		Lifetime:           60,
		MirrorSyncInterval: time.Minute,
		MirrorMaxAge:       time.Hour,
	})
	if err != nil {
		t.Fatalf("open remote %s database: %v", driver, err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close remote database: %v", err)
		}
	})
	if !manager.IsReady() {
		t.Fatal("remote database manager is not ready")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := InitSchema(ctx, manager); err != nil {
		t.Fatalf("initialize remote %s schema: %v", driver, err)
	}

	db := manager.ServerDB()
	if db == nil || !db.IsRemote() || !db.IsReady() {
		t.Fatalf("remote %s server database is not ready", driver)
	}
	owners := ServerTableName(db, "owners")
	ownerID := fmt.Sprintf("integration-%d", time.Now().UnixNano())
	if _, err := db.Exec(ctx, "INSERT INTO "+owners+" (id) VALUES (?)", ownerID); err != nil {
		t.Fatalf("insert into remote %s schema: %v", driver, err)
	}
	var storedID string
	if err := db.QueryRow(ctx, "SELECT id FROM "+owners+" WHERE id = ?", ownerID).Scan(&storedID); err != nil {
		t.Fatalf("read from remote %s schema: %v", driver, err)
	}
	if storedID != ownerID {
		t.Fatalf("remote %s round trip = %q, want %q", driver, storedID, ownerID)
	}
}
