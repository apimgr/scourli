package database

import (
	"context"
	"errors"
	"testing"
)

func TestEmptyMigrationListDoesNothing(t *testing.T) {
	if len(migrationSteps) != 0 {
		t.Fatalf("shipped migration list has %d steps, want none", len(migrationSteps))
	}
	if err := runMigrations(context.Background(), nil, "", migrationSteps); err != nil {
		t.Fatalf("run empty migration list: %v", err)
	}
}

func TestMigrationRunnerAppliesFixtureAndRecordsEachStep(t *testing.T) {
	ctx := context.Background()
	dm := newManagerTempDir(t)
	if err := InitSchema(ctx, dm); err != nil {
		t.Fatalf("initialize schema: %v", err)
	}
	const installedVersion = "202612311400"
	if _, err := dm.ServerDB().ExecWithTimeout(ctx, TimeoutWrite,
		"UPDATE server_state SET value = ? WHERE key = ?", installedVersion, "server.spec_version"); err != nil {
		t.Fatalf("set installed specification version: %v", err)
	}
	stepVersion := "202612311500"
	attempts := 0
	step := migrationStep{
		Version: stepVersion,
		Run: func(context.Context, *DatabaseManager) error {
			attempts++
			if attempts == 1 {
				return errors.New("fixture failure")
			}
			return nil
		},
	}
	if err := runMigrations(ctx, dm, installedVersion, []migrationStep{step}); err == nil {
		t.Fatal("first fixture run succeeded, want failure")
	}
	if version, _, err := SpecVersionState(ctx, dm); err != nil || version != installedVersion {
		t.Fatalf("version after failed fixture = %q, %v; want %q", version, err, installedVersion)
	}
	if err := runMigrations(ctx, dm, installedVersion, []migrationStep{step}); err != nil {
		t.Fatalf("retry fixture migration: %v", err)
	}
	if version, _, err := SpecVersionState(ctx, dm); err != nil || version != stepVersion {
		t.Fatalf("version after successful fixture = %q, %v; want %q", version, err, stepVersion)
	}
	if err := runMigrations(ctx, dm, stepVersion, []migrationStep{step}); err != nil {
		t.Fatalf("run completed fixture migration again: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("fixture step ran %d times, want two attempts", attempts)
	}
}
