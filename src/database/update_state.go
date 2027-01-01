package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// UpdateCheckState stores the last successful release check and the latest
// scheduler attempt for operator status output.
type UpdateCheckState struct {
	Branch         string
	CurrentVersion string
	LatestVersion  string
	Available      bool
	CheckedAt      time.Time
	TaskStatus     string
	TaskError      string
	TaskLastRun    time.Time
}

// SaveUpdateCheckState persists one successful update check.
func (db *DB) SaveUpdateCheckState(ctx context.Context, state UpdateCheckState) error {
	if db == nil {
		return errors.New("update check database is unavailable")
	}
	if state.Branch == "" || state.CurrentVersion == "" || state.CheckedAt.IsZero() {
		return errors.New("update check state is incomplete")
	}
	if state.LatestVersion == "" {
		state.LatestVersion = state.CurrentVersion
	}
	available := 0
	if state.Available {
		available = 1
	}
	query := fmt.Sprintf(`INSERT INTO %s
		(id, branch, current_version, latest_version, available, checked_at)
		VALUES ('server', ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		branch = excluded.branch,
		current_version = excluded.current_version,
		latest_version = excluded.latest_version,
		available = excluded.available,
		checked_at = excluded.checked_at`, ServerTableName(db, "update_check_state"))
	return db.Write(ctx, func(tx Tx) error {
		if _, err := tx.ExecContext(ctx, query, state.Branch, state.CurrentVersion, state.LatestVersion, available, state.CheckedAt.UTC().Unix()); err != nil {
			return fmt.Errorf("save update check state: %w", err)
		}
		return nil
	})
}

// LoadUpdateCheckState returns the last successful release check and the
// latest persisted update_check task attempt.
func (db *DB) LoadUpdateCheckState(ctx context.Context) (*UpdateCheckState, error) {
	if db == nil {
		return nil, errors.New("update check database is unavailable")
	}
	query := fmt.Sprintf(`SELECT u.branch, u.current_version, u.latest_version, u.available, u.checked_at,
		COALESCE(t.last_status, ''), COALESCE(t.last_error, ''), t.last_run
		FROM %s AS u
		LEFT JOIN %s AS t ON t.id = 'update_check'
		WHERE u.id = 'server'`, ServerTableName(db, "update_check_state"), ServerTableName(db, "scheduler_tasks"))
	row := db.QueryRowWithTimeout(ctx, TimeoutComplexQuery, query)
	var state UpdateCheckState
	var available int
	var checkedAt int64
	var taskLastRun sql.NullInt64
	if err := row.Scan(&state.Branch, &state.CurrentVersion, &state.LatestVersion, &available, &checkedAt,
		&state.TaskStatus, &state.TaskError, &taskLastRun); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			taskQuery := fmt.Sprintf(`SELECT last_status, last_error, last_run FROM %s WHERE id = 'update_check'`, ServerTableName(db, "scheduler_tasks"))
			taskRow := db.QueryRow(ctx, taskQuery)
			var taskState UpdateCheckState
			var lastRun sql.NullInt64
			taskErr := taskRow.Scan(&taskState.TaskStatus, &taskState.TaskError, &lastRun)
			if errors.Is(taskErr, sql.ErrNoRows) {
				return nil, nil
			}
			if taskErr != nil {
				return nil, fmt.Errorf("load update task state: %w", taskErr)
			}
			if lastRun.Valid {
				taskState.TaskLastRun = time.Unix(lastRun.Int64, 0).UTC()
			}
			return &taskState, nil
		}
		return nil, fmt.Errorf("load update check state: %w", err)
	}
	state.Available = available != 0
	state.CheckedAt = time.Unix(checkedAt, 0).UTC()
	if taskLastRun.Valid {
		state.TaskLastRun = time.Unix(taskLastRun.Int64, 0).UTC()
	}
	return &state, nil
}
