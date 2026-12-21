package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/apimgr/scourli/src/database"
)

func TestRemoteRestoreKeyMaterialMismatches(t *testing.T) {
	ctx := context.Background()
	databaseManager, err := database.NewDatabaseManager(&database.DatabaseConfig{
		Driver: "sqlite", DataDir: filepath.Join(t.TempDir(), "database"), MaxOpen: 2, MaxIdle: 1,
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer databaseManager.Close()
	if err := database.InitSchema(ctx, databaseManager); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	liveDB := databaseManager.ServerDB()
	if err := database.ImportAppSecrets(ctx, liveDB, []database.AppSecret{{Name: database.SecretInstallation, Value: "live-installation-secret"}}, false); err != nil {
		t.Fatalf("insert live installation secret: %v", err)
	}
	pgpTable := database.ServerTableName(liveDB, "pgp_keypair")
	if _, err := liveDB.Exec(ctx, "INSERT INTO "+pgpTable+" (fingerprint, revoked) VALUES (?, 0)", "live-fingerprint"); err != nil {
		t.Fatalf("insert live PGP fingerprint: %v", err)
	}
	liveSecrets, err := database.ExportAppSecrets(ctx, liveDB)
	if err != nil {
		t.Fatalf("export live secrets: %v", err)
	}
	archivedSecrets, err := json.Marshal([]database.AppSecret{{Name: database.SecretInstallation, Value: "archived-installation-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	stagedConfig := filepath.Join(t.TempDir(), "staged-config")
	if err := os.MkdirAll(filepath.Join(stagedConfig, "security"), 0o700); err != nil {
		t.Fatalf("create staged security directory: %v", err)
	}

	mismatches, err := remoteRestoreKeyMaterialMismatches(ctx, liveDB, liveSecrets, archivedSecrets, stagedConfig)
	if err != nil {
		t.Fatalf("compare remote restore key material: %v", err)
	}
	want := []string{"installation_secret", "pgp.fingerprint"}
	if !reflect.DeepEqual(mismatches, want) {
		t.Fatalf("mismatches = %#v, want %#v", mismatches, want)
	}
}
