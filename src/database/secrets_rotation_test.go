package database

import (
	"context"
	"testing"
	"time"
)

func newSecretsRotationDatabase(t *testing.T) *DB {
	t.Helper()
	manager, err := NewDatabaseManager(&DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 2, MaxIdle: 1})
	if err != nil {
		t.Fatalf("NewDatabaseManager(): %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close database manager: %v", err)
		}
	})
	if err := InitSchema(context.Background(), manager); err != nil {
		t.Fatalf("InitSchema(): %v", err)
	}
	return manager.ServerDB()
}

func TestRotateSecretIfDueHonorsAgeAndPreviousGrace(t *testing.T) {
	ctx := context.Background()
	db := newSecretsRotationDatabase(t)
	now := time.Now().UTC()
	updatedAt := now.Add(-90*24*time.Hour + time.Second)
	if err := ImportAppSecrets(ctx, db, []AppSecret{{
		Name: SecretCookieSigning, Value: "current-secret", UpdatedAt: updatedAt.Format(time.RFC3339Nano),
	}}, false); err != nil {
		t.Fatalf("ImportAppSecrets(): %v", err)
	}
	result, err := RotateSecretIfDue(ctx, db, SecretCookieSigning, now, 90*24*time.Hour)
	if err != nil {
		t.Fatalf("RotateSecretIfDue(before age): %v", err)
	}
	if result.Rotated {
		t.Fatal("secret rotated before reaching its maximum age")
	}

	result, err = RotateSecretIfDue(ctx, db, SecretCookieSigning, now.Add(time.Second), 90*24*time.Hour)
	if err != nil {
		t.Fatalf("RotateSecretIfDue(at age): %v", err)
	}
	if !result.Rotated || result.Secret == nil || result.Secret.Value == "current-secret" || result.Secret.PreviousValue != "current-secret" {
		t.Fatalf("rotation result = %#v, want a new current value and prior value", result)
	}

	result, err = RotateSecretIfDue(ctx, db, SecretCookieSigning, now.Add(180*24*time.Hour), 90*24*time.Hour)
	if err != nil {
		t.Fatalf("RotateSecretIfDue(during grace): %v", err)
	}
	if result.Rotated {
		t.Fatal("secret rotated while the previous value remains in its grace period")
	}
}

func TestRotateSecretIfDueTreatsUnparseableTimestampAsDue(t *testing.T) {
	ctx := context.Background()
	db := newSecretsRotationDatabase(t)
	if err := ImportAppSecrets(ctx, db, []AppSecret{{
		Name: SecretCookieSigning, Value: "current-secret", UpdatedAt: "not-a-timestamp",
	}}, false); err != nil {
		t.Fatalf("ImportAppSecrets(): %v", err)
	}

	result, err := RotateSecretIfDue(ctx, db, SecretCookieSigning, time.Now().UTC(), 90*24*time.Hour)
	if err != nil {
		t.Fatalf("RotateSecretIfDue(unparseable timestamp): %v", err)
	}
	if !result.Rotated || result.TimestampWarning == "" || result.Secret == nil || result.Secret.Value == "current-secret" {
		t.Fatalf("rotation result = %#v, want a rotation and one timestamp warning", result)
	}
}
