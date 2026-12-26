package server

import (
	"context"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
)

func TestCookieKeyRotationTaskRotatesDueKey(t *testing.T) {
	ctx := context.Background()
	manager, err := database.NewDatabaseManager(&database.DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 2, MaxIdle: 1})
	if err != nil {
		t.Fatalf("NewDatabaseManager(): %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close database manager: %v", err)
		}
	})
	if err := database.InitSchema(ctx, manager); err != nil {
		t.Fatalf("InitSchema(): %v", err)
	}
	if err := database.ImportAppSecrets(ctx, manager.ServerDB(), []database.AppSecret{{
		Name:      database.SecretCookieSigning,
		Value:     "current-secret",
		UpdatedAt: time.Now().UTC().Add(-91 * 24 * time.Hour).Format(time.RFC3339Nano),
	}}, false); err != nil {
		t.Fatalf("ImportAppSecrets(): %v", err)
	}

	server := &Server{config: config.DefaultServerConfig(), dbManager: manager}
	handler := server.createTaskHandlers().CookieKeyRotation
	if handler == nil {
		t.Fatal("cookie key rotation task handler is nil")
	}
	if err := handler(ctx); err != nil {
		t.Fatalf("cookie key rotation handler: %v", err)
	}
	secret, err := database.GetSecret(ctx, manager.ServerDB(), database.SecretCookieSigning)
	if err != nil {
		t.Fatalf("GetSecret(): %v", err)
	}
	if secret.Value == "current-secret" || secret.PreviousValue != "current-secret" {
		t.Fatalf("rotated secret = %#v, want new current value and previous current value", secret)
	}
}
