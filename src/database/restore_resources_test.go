package database

import (
	"context"
	"testing"
)

func TestHasRestoreResourcesIgnoresGeneratedRowsAndDetectsResources(t *testing.T) {
	ctx := context.Background()
	manager := newManagerTempDir(t)
	if hasResources, err := HasRestoreResources(ctx, manager.ServerDB()); err != nil || hasResources {
		t.Fatalf("HasRestoreResources(empty): got (%v, %v), want (false, nil)", hasResources, err)
	}
	if err := InitSchema(ctx, manager); err != nil {
		t.Fatalf("InitSchema(): %v", err)
	}
	if _, err := manager.ServerDB().Exec(ctx, `INSERT INTO rate_limits (key, count) VALUES (?, ?)`, "setup", 1); err != nil {
		t.Fatalf("insert generated rate-limit row: %v", err)
	}
	if _, err := manager.ServerDB().Exec(ctx, `INSERT INTO audit_log (id, actor_type, action) VALUES (?, ?, ?)`, "audit-1", "system", "startup"); err != nil {
		t.Fatalf("insert generated audit row: %v", err)
	}
	if hasResources, err := HasRestoreResources(ctx, manager.ServerDB()); err != nil || hasResources {
		t.Fatalf("HasRestoreResources(generated rows): got (%v, %v), want (false, nil)", hasResources, err)
	}
	if _, err := manager.ServerDB().Exec(ctx, `INSERT INTO owners (id) VALUES (?)`, "owner-1"); err != nil {
		t.Fatalf("insert resource owner: %v", err)
	}
	if hasResources, err := HasRestoreResources(ctx, manager.ServerDB()); err != nil || !hasResources {
		t.Fatalf("HasRestoreResources(resource row): got (%v, %v), want (true, nil)", hasResources, err)
	}
}

func TestHasRestoreResourcesHonorsCanceledContext(t *testing.T) {
	manager := newManagerTempDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := HasRestoreResources(ctx, manager.ServerDB()); err == nil {
		t.Fatal("HasRestoreResources() succeeded with a canceled context")
	}
}
