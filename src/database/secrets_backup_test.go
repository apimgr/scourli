package database

import (
	"context"
	"encoding/base64"
	"testing"
	"time"
)

func TestAppSecretsBackupExportAndImport(t *testing.T) {
	ctx := context.Background()
	manager, err := NewDatabaseManager(&DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 2, MaxIdle: 1})
	if err != nil {
		t.Fatalf("NewDatabaseManager(): %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close database manager: %v", err)
		}
	})
	if err := InitSchema(ctx, manager); err != nil {
		t.Fatalf("InitSchema(): %v", err)
	}

	rotatedAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	expiresAt := rotatedAt.Add(7 * 24 * time.Hour)
	original := []AppSecret{{
		Name: SecretCookieSigning, Value: "current-secret", UpdatedAt: rotatedAt.Format(time.RFC3339Nano),
	}, {
		Name: SecretCookieSigning + "_previous", Value: "previous-secret", UpdatedAt: rotatedAt.Format(time.RFC3339Nano),
	}, {
		Name: SecretCookieSigning + "_previous_until", Value: expiresAt.Format(time.RFC3339Nano), UpdatedAt: rotatedAt.Format(time.RFC3339Nano),
	}}
	if err := ImportAppSecrets(ctx, manager.ServerDB(), original, false); err != nil {
		t.Fatalf("ImportAppSecrets(initial): %v", err)
	}
	exported, err := ExportAppSecrets(ctx, manager.ServerDB())
	if err != nil {
		t.Fatalf("ExportAppSecrets(): %v", err)
	}
	if len(exported) != len(original) {
		t.Fatalf("ExportAppSecrets() = %#v, want %#v", exported, original)
	}
	for i := range original {
		if exported[i] != original[i] {
			t.Fatalf("ExportAppSecrets()[%d] = %#v, want %#v", i, exported[i], original[i])
		}
	}

	replacement := []AppSecret{{Name: original[0].Name, Value: "replacement-secret"}}
	if err := ImportAppSecrets(ctx, manager.ServerDB(), replacement, true); err != nil {
		t.Fatalf("ImportAppSecrets(onlyIfEmpty): %v", err)
	}
	exported, err = ExportAppSecrets(ctx, manager.ServerDB())
	if err != nil {
		t.Fatalf("ExportAppSecrets(after protected import): %v", err)
	}
	if len(exported) != len(original) || exported[0].Value != original[0].Value {
		t.Fatalf("onlyIfEmpty import changed existing row: %#v", exported)
	}
	if err := ImportAppSecrets(ctx, manager.ServerDB(), replacement, false); err != nil {
		t.Fatalf("ImportAppSecrets(replace): %v", err)
	}
	exported, err = ExportAppSecrets(ctx, manager.ServerDB())
	if err != nil {
		t.Fatalf("ExportAppSecrets(after replacement): %v", err)
	}
	if len(exported) != len(original) || exported[0].Value != replacement[0].Value {
		t.Fatalf("replace import result = %#v, want replaced current row and retained rotation rows", exported)
	}
}

func TestRotateSecretToPersistsSuppliedValueAndCanonicalGraceRows(t *testing.T) {
	ctx := context.Background()
	manager, err := NewDatabaseManager(&DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 2, MaxIdle: 1})
	if err != nil {
		t.Fatalf("NewDatabaseManager(): %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close database manager: %v", err)
		}
	})
	if err := InitSchema(ctx, manager); err != nil {
		t.Fatalf("InitSchema(): %v", err)
	}
	if err := ImportAppSecrets(ctx, manager.ServerDB(), []AppSecret{{Name: SecretInstallation, Value: "old-secret"}}, false); err != nil {
		t.Fatalf("ImportAppSecrets(): %v", err)
	}
	rotated, err := RotateSecretTo(ctx, manager.ServerDB(), SecretInstallation, "new-secret")
	if err != nil {
		t.Fatalf("RotateSecretTo(): %v", err)
	}
	if rotated.Value != "new-secret" || rotated.PreviousValue != "old-secret" {
		t.Fatalf("rotation result = %#v, want supplied current value and prior value", rotated)
	}
	if _, err := RotateSecretTo(ctx, manager.ServerDB(), SecretInstallation, "another-secret"); err == nil {
		t.Fatal("second rotation succeeded while the previous secret is within its grace period")
	}
	if time.Until(rotated.PreviousExpiresAt) <= 0 || time.Until(rotated.PreviousExpiresAt) > secretGrace {
		t.Fatalf("previous expiry = %s, want within %s", rotated.PreviousExpiresAt, secretGrace)
	}
	rows, err := ExportAppSecrets(ctx, manager.ServerDB())
	if err != nil {
		t.Fatalf("ExportAppSecrets(): %v", err)
	}
	if len(rows) != 3 || rows[0].Name != SecretInstallation || rows[1].Name != SecretInstallation+"_previous" || rows[2].Name != SecretInstallation+"_previous_until" {
		t.Fatalf("rotation backup rows = %#v", rows)
	}
}

func TestEnsureCSRFSecretRotatesAtAgeAndWhenServerTokenRegenerates(t *testing.T) {
	ctx := context.Background()
	manager, err := NewDatabaseManager(&DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 2, MaxIdle: 1})
	if err != nil {
		t.Fatalf("NewDatabaseManager(): %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close database manager: %v", err)
		}
	})
	if err := InitSchema(ctx, manager); err != nil {
		t.Fatalf("InitSchema(): %v", err)
	}
	db := manager.ServerDB()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	initialValue := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	if err := ImportAppSecrets(ctx, db, []AppSecret{{
		Name: SecretCSRFToken, Value: initialValue, UpdatedAt: base.Format(time.RFC3339Nano),
	}}, false); err != nil {
		t.Fatalf("ImportAppSecrets(): %v", err)
	}

	beforeExpiry, err := EnsureCSRFSecret(ctx, db, base.Add(csrfSecretRotationInterval-time.Nanosecond), false)
	if err != nil {
		t.Fatalf("EnsureCSRFSecret(before expiry): %v", err)
	}
	if beforeExpiry.Value != initialValue {
		t.Fatal("CSRF secret rotated before 180 days")
	}

	aged, err := EnsureCSRFSecret(ctx, db, base.Add(csrfSecretRotationInterval), false)
	if err != nil {
		t.Fatalf("EnsureCSRFSecret(at expiry): %v", err)
	}
	if aged.Value == initialValue || aged.UpdatedAt != base.Add(csrfSecretRotationInterval).Format(time.RFC3339Nano) {
		t.Fatalf("aged CSRF secret = %#v, want a new secret stamped at expiry", aged)
	}

	regenerated, err := EnsureCSRFSecret(ctx, db, base.Add(csrfSecretRotationInterval+time.Hour), true)
	if err != nil {
		t.Fatalf("EnsureCSRFSecret(server token regenerated): %v", err)
	}
	if regenerated.Value == aged.Value {
		t.Fatal("CSRF secret did not rotate when server.operator_token was regenerated")
	}
}
