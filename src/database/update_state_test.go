package database

import (
	"context"
	"testing"
	"time"
)

func TestUpdateCheckStatePersistsAndLoadsLatestTaskFailure(t *testing.T) {
	ctx := context.Background()
	dm := newManagerTempDir(t)
	if err := InitSchema(ctx, dm); err != nil {
		t.Fatalf("initialize schema: %v", err)
	}
	db := dm.ServerDB()
	checkedAt := time.Date(2026, 11, 29, 12, 30, 0, 0, time.UTC)
	state := UpdateCheckState{
		Branch:         "stable",
		CurrentVersion: "1.2.3",
		LatestVersion:  "1.2.4",
		Available:      true,
		CheckedAt:      checkedAt,
	}
	if err := db.SaveUpdateCheckState(ctx, state); err != nil {
		t.Fatalf("save update state: %v", err)
	}
	taskLastRun := checkedAt.Add(time.Hour)
	if _, err := db.Exec(ctx, `INSERT INTO scheduler_tasks (id, name, schedule, last_run, last_status, last_error)
		VALUES ('update_check', 'Update Check', '0 6 * * *', ?, 'failed', 'release source unavailable')`, taskLastRun.Unix()); err != nil {
		t.Fatalf("insert task state: %v", err)
	}

	loaded, err := db.LoadUpdateCheckState(ctx)
	if err != nil {
		t.Fatalf("load update state: %v", err)
	}
	if loaded == nil {
		t.Fatal("loaded update state is nil")
	}
	if loaded.Branch != state.Branch || loaded.CurrentVersion != state.CurrentVersion || loaded.LatestVersion != state.LatestVersion || !loaded.Available {
		t.Fatalf("loaded update fields = %+v", loaded)
	}
	if !loaded.CheckedAt.Equal(checkedAt) {
		t.Errorf("checked_at = %s, want %s", loaded.CheckedAt, checkedAt)
	}
	if loaded.TaskStatus != "failed" || loaded.TaskError != "release source unavailable" || !loaded.TaskLastRun.Equal(taskLastRun) {
		t.Errorf("loaded task failure = status %q, error %q, run %s", loaded.TaskStatus, loaded.TaskError, loaded.TaskLastRun)
	}
}

func TestUpdateCheckStateDefaultsLatestToCurrent(t *testing.T) {
	ctx := context.Background()
	dm := newManagerTempDir(t)
	if err := InitSchema(ctx, dm); err != nil {
		t.Fatalf("initialize schema: %v", err)
	}
	state := UpdateCheckState{
		Branch:         "stable",
		CurrentVersion: "1.2.3",
		CheckedAt:      time.Now().UTC(),
	}
	if err := dm.ServerDB().SaveUpdateCheckState(ctx, state); err != nil {
		t.Fatalf("save current update state: %v", err)
	}
	loaded, err := dm.ServerDB().LoadUpdateCheckState(ctx)
	if err != nil {
		t.Fatalf("load current update state: %v", err)
	}
	if loaded == nil || loaded.LatestVersion != state.CurrentVersion || loaded.Available {
		t.Fatalf("loaded current state = %+v, want latest=current and unavailable", loaded)
	}
}
