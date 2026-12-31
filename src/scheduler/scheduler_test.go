package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/database"
	_ "modernc.org/sqlite"
)

var schedulerTestDatabasePaths sync.Map

func openSchedulerTestDB(t *testing.T) (*sql.DB, error) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "scheduler.db")
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	schedulerTestDatabasePaths.Store(db, dsn)
	t.Cleanup(func() { schedulerTestDatabasePaths.Delete(db) })
	return db, nil
}

func newTestScheduler(t *testing.T, db *sql.DB, nodeID string) *Scheduler {
	t.Helper()
	dsn, exists := schedulerTestDatabasePaths.Load(db)
	if !exists {
		t.Fatal("scheduler test database path is unavailable")
	}
	databaseManager, err := database.NewDB(&database.DatabaseConfig{Driver: "sqlite", DSN: dsn.(string)})
	if err != nil {
		t.Fatalf("open instrumented scheduler test database: %v", err)
	}
	s := NewSchedulerWithDB(databaseManager, nodeID)
	t.Cleanup(func() {
		s.Close()
		if err := databaseManager.Close(); err != nil {
			t.Errorf("close instrumented scheduler test database: %v", err)
		}
	})
	return s
}

func TestRegisteredTaskIDsAreSorted(t *testing.T) {
	s := &Scheduler{tasks: map[TaskID]*Task{
		TaskUpdateCheck:   {},
		TaskSSLRenewal:    {},
		TaskDatabaseCheck: {},
	}}
	want := []string{"database_check", "ssl_renewal", "update_check"}
	if got := s.registeredTaskIDs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("registeredTaskIDs() = %v, want %v", got, want)
	}
}

func TestSchedulerHealthUsesHeartbeatAndShortestEnabledInterval(t *testing.T) {
	s := NewScheduler(nil, "health-test")
	if err := s.Register(&Task{ID: "health.fast", Name: "Fast", Schedule: "@every 1m", Enabled: true, Run: func(context.Context) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(&Task{ID: "health.disabled", Name: "Disabled", Schedule: "@every 1s", Enabled: false, Skippable: true, Run: func(context.Context) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.mu.Lock()
	s.running = true
	s.mu.Unlock()
	s.lastHeartbeat.Store(now.Add(-2 * time.Minute).UnixNano())
	if !s.Healthy(now) {
		t.Fatal("scheduler should be healthy at twice the shortest enabled interval")
	}
	s.lastHeartbeat.Store(now.Add(-2*time.Minute - time.Second).UnixNano())
	if s.Healthy(now) {
		t.Fatal("scheduler should be unhealthy after twice the shortest enabled interval")
	}
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
	if s.Healthy(now) {
		t.Fatal("stopped scheduler should be unhealthy")
	}
	s.Close()
}

func TestRunNowAndWaitExecutesAndPersistsHistory(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	var ran atomic.Bool
	s := newTestScheduler(t, db, "cli:1234")
	if err := s.Register(&Task{
		ID: "manual.test", Name: "Manual test", Schedule: "@hourly", TaskType: TaskTypeGlobal,
		Skippable: true, Enabled: true, Run: func(context.Context) error { ran.Store(true); return nil },
	}); err != nil {
		t.Fatalf("register task: %v", err)
	}
	if err := s.RunNowAndWait("manual.test"); err != nil {
		t.Fatalf("RunNowAndWait(): %v", err)
	}
	if !ran.Load() {
		t.Fatal("RunNowAndWait() returned before the task ran")
	}
	task, err := s.GetTask("manual.test")
	if err != nil {
		t.Fatalf("GetTask(): %v", err)
	}
	if task.LastStatus != string(StatusSuccess) || task.RunCount != 1 {
		t.Fatalf("task state = status %q, run_count %d; want success, 1", task.LastStatus, task.RunCount)
	}
	var historyCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM scheduler_history WHERE task_id = ?`, "manual.test").Scan(&historyCount); err != nil {
		t.Fatalf("read execution history: %v", err)
	}
	if historyCount != 1 {
		t.Fatalf("history rows = %d, want 1", historyCount)
	}
}

func TestTaskDeadlineOverridesNilHandlerResult(t *testing.T) {
	s := NewScheduler(nil, "deadline-test")
	defer s.Close()
	if err := s.Register(&Task{
		ID: "deadline.test", Name: "Deadline test", Schedule: "@hourly",
		Enabled: true, RetryDisabled: true, Timeout: 20 * time.Millisecond,
		Run: func(ctx context.Context) error {
			<-ctx.Done()
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	err := s.RunNowAndWait("deadline.test")
	want := "task exceeded its 20ms deadline"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("RunNowAndWait() error = %v, want %q", err, want)
	}
	task, getErr := s.GetTask("deadline.test")
	if getErr != nil {
		t.Fatal(getErr)
	}
	if task.LastStatus != string(StatusFailed) || task.LastError != want {
		t.Fatalf("task status/error = %q/%q, want failed/%q", task.LastStatus, task.LastError, want)
	}
}

func TestTaskDeadlineIncludesRetryBackoff(t *testing.T) {
	s := NewScheduler(nil, "retry-deadline-test")
	defer s.Close()

	var attempts atomic.Int32
	secondAttemptDeadline := make(chan time.Duration, 1)
	if err := s.Register(&Task{
		ID: "retry.deadline", Name: "Retry deadline", Schedule: "@hourly",
		Enabled: true, MaxRetries: 1, RetryDelay: 130 * time.Millisecond,
		Timeout: 180 * time.Millisecond,
		Run: func(ctx context.Context) error {
			if attempts.Add(1) == 1 {
				return errors.New("retry requested")
			}
			deadline, ok := ctx.Deadline()
			if !ok {
				return errors.New("run context has no deadline")
			}
			secondAttemptDeadline <- time.Until(deadline)
			<-ctx.Done()
			return ctx.Err()
		},
	}); err != nil {
		t.Fatal(err)
	}

	err := s.RunNowAndWait("retry.deadline")
	if err == nil || !strings.Contains(err.Error(), "task exceeded its 180ms deadline") {
		t.Fatalf("RunNowAndWait() error = %v, want whole-run deadline failure", err)
	}
	select {
	case remaining := <-secondAttemptDeadline:
		if remaining <= 0 || remaining > 100*time.Millisecond {
			t.Fatalf("second attempt received %s remaining, want the original run deadline", remaining)
		}
	case <-time.After(time.Second):
		t.Fatal("second attempt did not start before the run deadline")
	}
}

func TestOverlappingDueOccurrenceIsSkippedWithoutShiftingSchedule(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	s := newTestScheduler(t, db, "overlap-test")
	var runs atomic.Int32
	if err := s.Register(&Task{
		ID: "overlap.test", Name: "Overlap test", Schedule: "@every 1s",
		Enabled: true, Run: func(context.Context) error { runs.Add(1); return nil },
	}); err != nil {
		t.Fatal(err)
	}
	scheduled := time.Now().Add(-2 * time.Second).Truncate(time.Second)
	s.mu.Lock()
	task := s.tasks[TaskID("overlap.test")]
	task.NextRun = scheduled
	s.inFlight[task.ID] = true
	s.mu.Unlock()

	now := scheduled.Add(500 * time.Millisecond)
	s.checkAndRunTasks(now)

	s.mu.RLock()
	nextRun := task.NextRun
	s.mu.RUnlock()
	if want := scheduled.Add(time.Second); !nextRun.Equal(want) {
		t.Fatalf("next run = %s, want anchored next occurrence %s", nextRun, want)
	}
	var persistedNextRun time.Time
	if err := db.QueryRow(`SELECT next_run FROM scheduler_tasks WHERE id = ?`, "overlap.test").Scan(&persistedNextRun); err != nil {
		t.Fatalf("read persisted next run: %v", err)
	}
	if !persistedNextRun.Equal(scheduled.Add(time.Second)) {
		t.Fatalf("persisted next run = %s, want anchored next occurrence %s", persistedNextRun, scheduled.Add(time.Second))
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("overlapping handler ran %d times, want 0", got)
	}
	history, err := s.GetHistory(task.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Status != string(StatusSkipped) || history[0].StartedAt.Unix() != scheduled.Unix() {
		t.Fatalf("overlap history = %+v, want one skipped occurrence at %s", history, scheduled)
	}
}

func TestRunningStatePersistsBeforeHandlerAndPreservesLock(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	s := newTestScheduler(t, db, "node-running-test")
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseHandler)
	if err := s.Register(&Task{
		ID: "running.test", Name: "Running test", Schedule: "@hourly",
		TaskType: TaskTypeGlobal, Enabled: true,
		Run: func(context.Context) error { close(entered); <-release; return nil },
	}); err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- s.RunNowAndWait("running.test") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		releaseHandler()
		t.Fatal("task handler did not start")
	}

	var status, lockedBy string
	if err := db.QueryRow(`SELECT last_status, locked_by FROM scheduler_tasks WHERE id = ?`, "running.test").Scan(&status, &lockedBy); err != nil {
		releaseHandler()
		t.Fatal(err)
	}
	releaseHandler()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("RunNowAndWait(): %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("task did not finish after its handler was released")
	}
	if status != string(StatusRunning) || lockedBy != "node-running-test" {
		t.Fatalf("persisted state = status %q, lock %q; want running and node-running-test", status, lockedBy)
	}
}

func TestSchedulerTaskMetricsCallbacksRecordExecutionResult(t *testing.T) {
	s := NewScheduler(nil, "metrics-test")
	defer s.Close()
	var started []string
	var ended []struct {
		task     string
		duration time.Duration
		err      error
	}
	s.SetTaskMetricsFuncs(
		func(task string) { started = append(started, task) },
		func(task string, duration time.Duration, err error) {
			ended = append(ended, struct {
				task     string
				duration time.Duration
				err      error
			}{task: task, duration: duration, err: err})
		},
	)

	for _, test := range []struct {
		id  TaskID
		run func(context.Context) error
		bad bool
	}{
		{id: "metrics.success", run: func(context.Context) error { return nil }},
		{id: "metrics.failure", run: func(context.Context) error { return errors.New("task failed") }, bad: true},
	} {
		if err := s.Register(&Task{ID: test.id, Name: string(test.id), Schedule: "@hourly", Enabled: true, RetryDisabled: true, Run: test.run}); err != nil {
			t.Fatalf("register %s: %v", test.id, err)
		}
		err := s.RunNowAndWait(test.id)
		if test.bad && err == nil {
			t.Fatalf("RunNowAndWait(%s) succeeded, want failure", test.id)
		}
		if !test.bad && err != nil {
			t.Fatalf("RunNowAndWait(%s): %v", test.id, err)
		}
	}

	if len(started) != 2 || len(ended) != 2 {
		t.Fatalf("metrics callbacks: starts=%v ends=%v, want two paired executions", started, ended)
	}
	for i, want := range []TaskID{"metrics.success", "metrics.failure"} {
		if started[i] != string(want) || ended[i].task != string(want) {
			t.Errorf("callback task at index %d = start %q/end %q, want %q", i, started[i], ended[i].task, want)
		}
		if ended[i].duration < 0 {
			t.Errorf("callback duration for %s = %s, want non-negative", want, ended[i].duration)
		}
		if (ended[i].err != nil) != (i == 1) {
			t.Errorf("callback error for %s = %v, want error=%t", want, ended[i].err, i == 1)
		}
	}
}

func TestIPBlockCleanupIsRequiredEveryMinute(t *testing.T) {
	s := NewScheduler(nil, "test")
	s.RegisterBuiltinTasks(&TaskHandlers{IPBlockCleanup: func(context.Context) error { return nil }})
	task, err := s.GetTask(TaskIPBlockCleanup)
	if err != nil {
		t.Fatalf("get required IP block cleanup task: %v", err)
	}
	if task.Schedule != "@every 1m" || task.Skippable || !task.Enabled {
		t.Fatalf("IP block cleanup = schedule %q, skippable %t, enabled %t; want @every 1m, required, enabled", task.Schedule, task.Skippable, task.Enabled)
	}
	s.Close()
}

func TestCVEUpdateRetryDelayMatchesSpecification(t *testing.T) {
	s := NewScheduler(nil, "test")
	t.Cleanup(s.Close)
	s.RegisterBuiltinTasks(&TaskHandlers{CVEUpdate: func(context.Context) error { return nil }})
	s.mu.RLock()
	task := s.tasks[TaskCVEUpdate]
	s.mu.RUnlock()
	if task == nil {
		t.Fatal("CVE update task was not registered")
	}
	if task.RetryDelay != 5*time.Minute {
		t.Fatalf("CVE update retry delay = %s, want 5m", task.RetryDelay)
	}
}

func TestBackupHourlyDisabledStatePersistsAcrossSchedulerRestart(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	handlers := &TaskHandlers{BackupHourly: func(context.Context) error { return nil }}
	first := newTestScheduler(t, db, "node1")
	first.RegisterBuiltinTasks(handlers)
	var persisted bool
	if err := db.QueryRow(`SELECT enabled FROM scheduler_tasks WHERE id = ?`, TaskBackupHourly).Scan(&persisted); err != nil {
		t.Fatalf("read persisted hourly task state: %v", err)
	}
	if persisted {
		t.Fatal("backup_hourly persisted enabled, want disabled by default")
	}

	restarted := newTestScheduler(t, db, "node1")
	restarted.RegisterBuiltinTasks(handlers)
	hourly, err := restarted.GetTask(TaskBackupHourly)
	if err != nil {
		t.Fatalf("get restored hourly task: %v", err)
	}
	if hourly.Enabled {
		t.Fatal("backup_hourly restored enabled, want disabled")
	}
}

func TestSchedulerRecoversAbandonedRunningTaskAsInterrupted(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	handler := &TaskHandlers{BackupDaily: func(context.Context) error { return nil }}
	first := newTestScheduler(t, db, "node1")
	first.RegisterBuiltinTasks(handler)
	if _, err := db.Exec(`UPDATE scheduler_tasks SET last_status = 'running', last_error = 'preserve me', fail_count = 4, locked_by = 'node1', locked_at = ? WHERE id = ?`, time.Now().Add(-3*time.Hour), TaskBackupDaily); err != nil {
		t.Fatalf("seed running task: %v", err)
	}

	restarted := newTestScheduler(t, db, "node2")
	restarted.RegisterBuiltinTasks(handler)
	restarted.recoverAbandonedRuns()
	task, err := restarted.GetTask(TaskBackupDaily)
	if err != nil {
		t.Fatalf("get recovered task: %v", err)
	}
	if task.LastStatus != string(StatusInterrupted) {
		t.Fatalf("last status = %q, want interrupted", task.LastStatus)
	}
	if task.LastError != "preserve me" || task.FailCount != 4 {
		t.Fatalf("recovery changed prior error/failure count: error=%q fail_count=%d", task.LastError, task.FailCount)
	}
	if task.NextRun.After(time.Now().Add(time.Second)) {
		t.Fatalf("next run = %s, want immediately due", task.NextRun)
	}
}

func TestSchedulerNormalizesUnknownStatusesOnlyAfterLockOwnershipCheck(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	s := newTestScheduler(t, db, "node1")
	for _, id := range []TaskID{"legacy.own", "legacy.remote"} {
		if err := s.Register(&Task{ID: id, Name: string(id), Schedule: "@hourly", Enabled: true, Run: func(context.Context) error { return nil }}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	remoteLock := time.Now()
	for _, seed := range []struct {
		id       string
		lockedBy string
		lockedAt time.Time
	}{
		{id: "legacy.own", lockedBy: "node1", lockedAt: remoteLock},
		{id: "legacy.remote", lockedBy: "node2", lockedAt: remoteLock},
	} {
		if _, err := db.Exec(`UPDATE scheduler_tasks SET last_status = 'retrying', last_error = 'keep this', fail_count = 3, locked_by = ?, locked_at = ? WHERE id = ?`, seed.lockedBy, seed.lockedAt, seed.id); err != nil {
			t.Fatalf("seed %s: %v", seed.id, err)
		}
	}
	s.recoverAbandonedRuns()

	var ownStatus, ownError, ownLock string
	var ownFailures int
	if err := db.QueryRow(`SELECT last_status, last_error, fail_count, COALESCE(locked_by, '') FROM scheduler_tasks WHERE id = 'legacy.own'`).Scan(&ownStatus, &ownError, &ownFailures, &ownLock); err != nil {
		t.Fatalf("read locally owned legacy task: %v", err)
	}
	if ownStatus != string(StatusInterrupted) || ownError != "keep this" || ownFailures != 3 || ownLock != "" {
		t.Errorf("locally owned normalization = status %q, error %q, failures %d, lock %q", ownStatus, ownError, ownFailures, ownLock)
	}
	var remoteStatus, remoteLockOwner string
	if err := db.QueryRow(`SELECT last_status, locked_by FROM scheduler_tasks WHERE id = 'legacy.remote'`).Scan(&remoteStatus, &remoteLockOwner); err != nil {
		t.Fatalf("read remotely locked legacy task: %v", err)
	}
	if remoteStatus != "retrying" || remoteLockOwner != "node2" {
		t.Errorf("live remote task changed: status %q, lock %q", remoteStatus, remoteLockOwner)
	}
}

func TestMarkInterruptedTasksPreservesFailureMetadata(t *testing.T) {
	task := &Task{ID: "test.interrupted", LastStatus: StatusRunning, LastError: "prior error", FailCount: 2}
	s := &Scheduler{
		tasks:    map[TaskID]*Task{task.ID: task},
		inFlight: map[TaskID]bool{task.ID: true},
	}
	s.markInterruptedTasks()
	if task.LastStatus != StatusInterrupted {
		t.Fatalf("last status = %q, want interrupted", task.LastStatus)
	}
	if task.LastError != "prior error" || task.FailCount != 2 {
		t.Fatalf("interruption changed prior error/failure count: error=%q fail_count=%d", task.LastError, task.FailCount)
	}
}

func TestSchedulerLockLeaseUsesTaskTimeoutAndMinimum(t *testing.T) {
	if got := schedulerLockLease(&Task{Timeout: time.Minute}); got != 10*time.Minute {
		t.Fatalf("short task lock lease = %s, want 10m minimum", got)
	}
	if got := schedulerLockLease(&Task{Timeout: 90 * time.Minute}); got != 3*time.Hour {
		t.Fatalf("long task lock lease = %s, want twice task timeout", got)
	}
}

func TestSchedulerAttachesDatabaseAfterStartupAndPersistsTasks(t *testing.T) {
	manager, err := database.NewDatabaseManager(&database.DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 1, MaxIdle: 1})
	if err != nil {
		t.Fatalf("create database manager: %v", err)
	}
	defer manager.Close()

	sched := NewSchedulerWithDB(nil, "node1")
	if err := sched.Register(&Task{ID: "test.reconnected", Name: "Reconnected", Schedule: "@every 1h", Run: func(context.Context) error { return nil }, Enabled: true}); err != nil {
		t.Fatalf("register task: %v", err)
	}
	if err := sched.AttachDatabase(manager.ServerDB()); err != nil {
		t.Fatalf("attach database: %v", err)
	}
	var name string
	if err := manager.ServerDB().QueryRow(context.Background(), `SELECT name FROM scheduler_tasks WHERE id = ?`, "test.reconnected").Scan(&name); err != nil {
		t.Fatalf("read persisted scheduler task: %v", err)
	}
	if name != "Reconnected" {
		t.Fatalf("persisted task name = %q, want Reconnected", name)
	}
}

func TestSchedulerInitRenamesLegacyTaskColumnsWithoutLosingState(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE scheduler_tasks (
		task_id TEXT PRIMARY KEY, task_name TEXT NOT NULL, schedule TEXT NOT NULL,
		last_run DATETIME, last_status TEXT, last_error TEXT, next_run DATETIME,
		run_count INTEGER DEFAULT 0, fail_count INTEGER DEFAULT 0, enabled INTEGER DEFAULT 1,
		retry_count INTEGER DEFAULT 0, next_retry DATETIME, locked_by TEXT, locked_at DATETIME)`); err != nil {
		t.Fatalf("create legacy scheduler table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO scheduler_tasks (task_id, task_name, schedule, run_count)
		VALUES ('backup_daily', 'Daily Backup', '0 2 * * *', 7)`); err != nil {
		t.Fatalf("insert legacy task row: %v", err)
	}

	_ = newTestScheduler(t, db, "node1")
	columns, err := db.Query(`PRAGMA table_info(scheduler_tasks)`)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for columns.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := columns.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			columns.Close()
			t.Fatal(err)
		}
		seen[name] = true
	}
	if err := errors.Join(columns.Err(), columns.Close()); err != nil {
		t.Fatalf("read scheduler columns: %v", err)
	}
	for _, name := range []string{"id", "name"} {
		if !seen[name] {
			t.Errorf("canonical scheduler_tasks column %q missing", name)
		}
	}
	for _, name := range []string{"task_id", "task_name"} {
		if seen[name] {
			t.Errorf("legacy scheduler_tasks column %q remains", name)
		}
	}
	var id, name string
	var runs int
	if err := db.QueryRow(`SELECT id, name, run_count FROM scheduler_tasks`).Scan(&id, &name, &runs); err != nil {
		t.Fatalf("read migrated task: %v", err)
	}
	if id != "backup_daily" || name != "Daily Backup" || runs != 7 {
		t.Errorf("migrated row = (%q, %q, %d), want (backup_daily, Daily Backup, 7)", id, name, runs)
	}
}

func TestSchedulerInitPreservesLegacyHistoryKeyAndReadsCanonicalFields(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE scheduler_history (
		id TEXT PRIMARY KEY, task_id TEXT NOT NULL, ran_at DATETIME NOT NULL,
		finished_at DATETIME, success INTEGER NOT NULL DEFAULT 0, error TEXT)`); err != nil {
		t.Fatalf("create legacy history table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO scheduler_history(id, task_id, ran_at, finished_at, success, error)
		VALUES ('legacy-history-id', 'backup_daily', '2026-01-02 03:04:05', '2026-01-02 03:04:06', 1, '')`); err != nil {
		t.Fatalf("insert legacy history row: %v", err)
	}

	s := newTestScheduler(t, db, "node1")
	entries, err := s.GetHistory(TaskBackupDaily, 10)
	if err != nil {
		t.Fatalf("read migrated history: %v", err)
	}
	if len(entries) != 1 || entries[0].Status != string(StatusSuccess) || !entries[0].Success || entries[0].Duration != time.Second {
		t.Fatalf("migrated history entries = %#v, want one successful one-second run", entries)
	}
	now := time.Now()
	s.recordHistory(&Task{ID: TaskBackupDaily}, now, now.Add(25*time.Millisecond), StatusSuccess, "")
	var successRows int
	if err := db.QueryRow("SELECT COUNT(*) FROM scheduler_history WHERE success = 1 AND status = 'success'").Scan(&successRows); err != nil {
		t.Fatalf("read appended legacy history: %v", err)
	}
	if successRows != 2 {
		t.Fatalf("legacy success rows = %d, want 2 including appended run", successRows)
	}
	columns, err := s.inspectTableColumns(context.Background(), "scheduler_history")
	if err != nil {
		t.Fatal(err)
	}
	if columns["ran_at"] != "" || columns["started_at"] == "" || columns["duration_ms"] == "" {
		t.Errorf("history migration columns = %v, want canonical started_at/duration_ms without ran_at", columns)
	}
}

func TestTaskIDConstants(t *testing.T) {
	tests := []struct {
		id   TaskID
		want string
	}{
		{TaskSSLRenewal, "ssl_renewal"},
		{TaskGeoIPUpdate, "geoip_update"},
		{TaskBlocklistUpdate, "blocklist_update"},
		{TaskCVEUpdate, "cve_update"},
		{TaskTokenCleanup, "token_cleanup"},
		{TaskIPBlockCleanup, "ip_block_cleanup"},
		{TaskLogRotation, "log_rotation"},
		{TaskBackupDaily, "backup_daily"},
		{TaskBackupHourly, "backup_hourly"},
		{TaskDatabaseCheck, "database_check"},
		{TaskHealthcheckSelf, "healthcheck_self"},
		{TaskTorHealth, "tor_health"},
	}

	for _, tt := range tests {
		if string(tt.id) != tt.want {
			t.Errorf("TaskID = %q, want %q", tt.id, tt.want)
		}
	}
}

func TestTaskStatusConstants(t *testing.T) {
	tests := []struct {
		status TaskStatus
		want   string
	}{
		{StatusSuccess, "success"},
		{StatusFailed, "failed"},
		{StatusSkipped, "skipped"},
		{StatusRunning, "running"},
		{StatusInterrupted, "interrupted"},
	}

	for _, tt := range tests {
		if string(tt.status) != tt.want {
			t.Errorf("TaskStatus = %q, want %q", tt.status, tt.want)
		}
	}
}

func TestTaskTypeConstants(t *testing.T) {
	if string(TaskTypeGlobal) != "global" {
		t.Errorf("TaskTypeGlobal = %q, want %q", TaskTypeGlobal, "global")
	}
	if string(TaskTypeLocal) != "local" {
		t.Errorf("TaskTypeLocal = %q, want %q", TaskTypeLocal, "local")
	}
}

func TestDefaultRetryConstants(t *testing.T) {
	if DefaultMaxRetries != 3 {
		t.Errorf("DefaultMaxRetries = %d, want 3", DefaultMaxRetries)
	}
	if DefaultRetryDelay != 5*time.Minute {
		t.Errorf("DefaultRetryDelay = %v, want 5m", DefaultRetryDelay)
	}
}

func TestTaskStruct(t *testing.T) {
	task := Task{
		ID:          "test.task",
		Name:        "Test Task",
		Description: "A test task",
		Schedule:    "@every 1h",
		TaskType:    TaskTypeLocal,
		Run:         func(ctx context.Context) error { return nil },
		Skippable:   true,
		RunOnStart:  false,
		MaxRetries:  5,
		RetryDelay:  10 * time.Minute,
		Enabled:     true,
	}

	if string(task.ID) != "test.task" {
		t.Errorf("ID = %q, want %q", task.ID, "test.task")
	}
	if task.Name != "Test Task" {
		t.Errorf("Name = %q, want %q", task.Name, "Test Task")
	}
	if task.MaxRetries != 5 {
		t.Errorf("MaxRetries = %d, want 5", task.MaxRetries)
	}
}

func TestTaskInfoStruct(t *testing.T) {
	now := time.Now()
	info := TaskInfo{
		ID:          "test.task",
		Name:        "Test Task",
		Description: "A test task",
		Schedule:    "@every 1h",
		TaskType:    "local",
		LastRun:     now,
		LastStatus:  "success",
		NextRun:     now.Add(time.Hour),
		RunCount:    10,
		FailCount:   1,
		Enabled:     true,
		Skippable:   true,
		RetryCount:  0,
		MaxRetries:  3,
	}

	if info.ID != "test.task" {
		t.Errorf("ID = %q, want %q", info.ID, "test.task")
	}
	if info.RunCount != 10 {
		t.Errorf("RunCount = %d, want 10", info.RunCount)
	}
	if !info.Enabled {
		t.Error("Enabled should be true")
	}
}

func TestNew(t *testing.T) {
	s := NewScheduler(nil, "node1")

	if s == nil {
		t.Fatal("NewScheduler() returned nil")
	}
	if s.nodeID != "node1" {
		t.Errorf("nodeID = %q, want %q", s.nodeID, "node1")
	}
	if s.tasks == nil {
		t.Error("tasks map should not be nil")
	}
	if s.timezone == nil {
		t.Error("timezone should not be nil")
	}
	if s.catchUpWindow != time.Hour {
		t.Errorf("catchUpWindow = %v, want 1h", s.catchUpWindow)
	}
}

func TestSchedulerSetTimezone(t *testing.T) {
	s := NewScheduler(nil, "node1")

	if _, err := time.LoadLocation(defaultTimezone); err != nil {
		t.Fatalf("embedded default timezone %q is unavailable: %v", defaultTimezone, err)
	}

	err := s.SetTimezone("UTC")
	if err != nil {
		t.Fatalf("SetTimezone(UTC) error = %v", err)
	}

	err = s.SetTimezone("America/New_York")
	if err != nil {
		t.Fatalf("SetTimezone(America/New_York) error = %v", err)
	}

	err = s.SetTimezone("Invalid/Timezone")
	if err == nil {
		t.Error("SetTimezone() should fail for invalid timezone")
	}
}

func TestSchedulerSetCatchUpWindow(t *testing.T) {
	s := NewScheduler(nil, "node1")

	s.SetCatchUpWindow(2 * time.Hour)

	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.catchUpWindow != 2*time.Hour {
		t.Errorf("catchUpWindow = %v, want 2h", s.catchUpWindow)
	}
}

func TestSchedulerSetNotifyFunc(t *testing.T) {
	s := NewScheduler(nil, "node1")

	var notified bool
	s.SetNotifyFunc(func(n *TaskFailureNotification) {
		notified = true
	})

	s.mu.RLock()
	hasNotifyFunc := s.notifyFunc != nil
	s.mu.RUnlock()

	if !hasNotifyFunc {
		t.Error("notifyFunc should be set")
	}

	_ = notified
}

func TestSchedulerRegister(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:       "test.task",
		Name:     "Test",
		Schedule: "@every 1h",
		Run:      func(ctx context.Context) error { return nil },
	}

	err := s.Register(task)
	if err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	s.mu.RLock()
	_, exists := s.tasks["test.task"]
	s.mu.RUnlock()

	if !exists {
		t.Error("Task should be registered")
	}
	if !task.Enabled {
		t.Error("Task should be enabled by default")
	}
}

func TestTaskDefaultTimeoutTracksScheduleUntilExplicitlyConfigured(t *testing.T) {
	s := NewScheduler(nil, "timeout-default-test")
	t.Cleanup(s.Close)
	task := &Task{
		ID: "timeout.default", Name: "Timeout default", Schedule: "@every 30s",
		Run: func(context.Context) error { return nil },
	}
	if err := s.Register(task); err != nil {
		t.Fatalf("Register(): %v", err)
	}
	if task.Timeout != 15*time.Second {
		t.Fatalf("default timeout = %s, want 15s for a 30s interval", task.Timeout)
	}
	if err := s.SetTaskSchedule(task.ID, "@every 15m"); err != nil {
		t.Fatalf("SetTaskSchedule(): %v", err)
	}
	if task.Timeout != 7*time.Minute+30*time.Second {
		t.Fatalf("updated default timeout = %s, want 7m30s for a 15m interval", task.Timeout)
	}
	if err := s.SetTaskTimeout(task.ID, 2*time.Minute); err != nil {
		t.Fatalf("SetTaskTimeout(): %v", err)
	}
	if err := s.SetTaskSchedule(task.ID, "@every 30s"); err != nil {
		t.Fatalf("SetTaskSchedule() after explicit timeout: %v", err)
	}
	if task.Timeout != 2*time.Minute {
		t.Fatalf("explicit timeout changed with schedule: got %s, want 2m", task.Timeout)
	}
}

func TestSchedulerRegisterMissingID(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		Name:     "Test",
		Schedule: "@every 1h",
		Run:      func(ctx context.Context) error { return nil },
	}

	err := s.Register(task)
	if err == nil {
		t.Error("Register() should fail without ID")
	}
}

func TestSchedulerRegisterMissingSchedule(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:   "test.task",
		Name: "Test",
		Run:  func(ctx context.Context) error { return nil },
	}

	err := s.Register(task)
	if err == nil {
		t.Error("Register() should fail without schedule")
	}
}

func TestSchedulerRegisterMissingRun(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:       "test.task",
		Name:     "Test",
		Schedule: "@every 1h",
	}

	err := s.Register(task)
	if err == nil {
		t.Error("Register() should fail without run function")
	}
}

func TestSchedulerStartStop(t *testing.T) {
	s := NewScheduler(nil, "node1")

	s.StartTaskScheduler()

	if !s.IsRunning() {
		t.Error("Scheduler should be running after Start()")
	}

	s.StopTaskScheduler()

	if s.IsRunning() {
		t.Error("Scheduler should not be running after Stop()")
	}
}

func TestSchedulerStartTwice(t *testing.T) {
	s := NewScheduler(nil, "node1")

	s.StartTaskScheduler()
	// Should be no-op
	s.StartTaskScheduler()

	if !s.IsRunning() {
		t.Error("Scheduler should still be running")
	}

	s.StopTaskScheduler()
}

func TestSchedulerStopTwice(t *testing.T) {
	s := NewScheduler(nil, "node1")

	s.StartTaskScheduler()
	s.StopTaskScheduler()
	// Should be no-op
	s.StopTaskScheduler()

	if s.IsRunning() {
		t.Error("Scheduler should not be running")
	}
}

func TestSchedulerStopWithoutStart(t *testing.T) {
	s := NewScheduler(nil, "node1")

	// Stop without start - should be no-op
	s.StopTaskScheduler()

	if s.IsRunning() {
		t.Error("Scheduler should not be running")
	}
}

func TestSchedulerEnable(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:        "test.task",
		Name:      "Test",
		Schedule:  "@every 1h",
		Run:       func(ctx context.Context) error { return nil },
		Skippable: true,
	}
	s.Register(task)

	// Disable first
	task.Enabled = false

	err := s.Enable("test.task")
	if err != nil {
		t.Fatalf("Enable() error = %v", err)
	}

	if !task.Enabled {
		t.Error("Task should be enabled after Enable()")
	}
}

func TestSchedulerEnableNotSkippable(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:        "test.task",
		Name:      "Test",
		Schedule:  "@every 1h",
		Run:       func(ctx context.Context) error { return nil },
		Skippable: false,
	}
	s.Register(task)

	err := s.Enable("test.task")
	if err == nil {
		t.Error("Enable() should fail for non-skippable task")
	}
}

func TestSchedulerEnableNotFound(t *testing.T) {
	s := NewScheduler(nil, "node1")

	err := s.Enable("nonexistent")
	if err == nil {
		t.Error("Enable() should fail for nonexistent task")
	}
}

func TestSchedulerDisable(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:        "test.task",
		Name:      "Test",
		Schedule:  "@every 1h",
		Run:       func(ctx context.Context) error { return nil },
		Skippable: true,
	}
	s.Register(task)

	err := s.Disable("test.task")
	if err != nil {
		t.Fatalf("Disable() error = %v", err)
	}

	if task.Enabled {
		t.Error("Task should be disabled after Disable()")
	}
}

func TestSchedulerDisableNotSkippable(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:        "test.task",
		Name:      "Test",
		Schedule:  "@every 1h",
		Run:       func(ctx context.Context) error { return nil },
		Skippable: false,
	}
	s.Register(task)

	err := s.Disable("test.task")
	if err == nil {
		t.Error("Disable() should fail for non-skippable task")
	}
}

func TestSchedulerDisableNotFound(t *testing.T) {
	s := NewScheduler(nil, "node1")

	err := s.Disable("nonexistent")
	if err == nil {
		t.Error("Disable() should fail for nonexistent task")
	}
}

func TestSchedulerGetTasks(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task1 := &Task{ID: "task1", Name: "Task 1", Schedule: "@every 1h", Run: func(ctx context.Context) error { return nil }}
	task2 := &Task{ID: "task2", Name: "Task 2", Schedule: "@every 2h", Run: func(ctx context.Context) error { return nil }}

	s.Register(task1)
	s.Register(task2)

	tasks := s.GetTasks()

	if len(tasks) != 2 {
		t.Errorf("GetTasks() returned %d tasks, want 2", len(tasks))
	}
}

func TestSchedulerGetTasksWithDefaultMaxRetries(t *testing.T) {
	s := NewScheduler(nil, "node1")

	// Task with no MaxRetries set (should default to 3)
	task := &Task{
		ID:       "task1",
		Name:     "Task 1",
		Schedule: "@every 1h",
		Run:      func(ctx context.Context) error { return nil },
	}
	s.Register(task)

	tasks := s.GetTasks()
	if len(tasks) != 1 {
		t.Fatalf("GetTasks() returned %d tasks, want 1", len(tasks))
	}

	if tasks[0].MaxRetries != DefaultMaxRetries {
		t.Errorf("MaxRetries = %d, want %d", tasks[0].MaxRetries, DefaultMaxRetries)
	}
}

func TestSetTaskRetryEnabled(t *testing.T) {
	sched := NewScheduler(nil, "test")
	if err := sched.Register(&Task{ID: TaskGeoIPUpdate, Schedule: "0 3 * * 0", Enabled: true, Run: func(context.Context) error { return nil }}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if err := sched.SetTaskRetryEnabled(TaskGeoIPUpdate, false); err != nil {
		t.Fatalf("SetTaskRetryEnabled(false) error = %v", err)
	}
	if !sched.tasks[TaskGeoIPUpdate].RetryDisabled {
		t.Fatal("RetryDisabled = false, want true")
	}
	if err := sched.SetTaskRetryEnabled(TaskGeoIPUpdate, true); err != nil {
		t.Fatalf("SetTaskRetryEnabled(true) error = %v", err)
	}
	if sched.tasks[TaskGeoIPUpdate].RetryDisabled {
		t.Fatal("RetryDisabled = true, want false")
	}
}

func TestSchedulerGetTask(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:       "test.task",
		Name:     "Test Task",
		Schedule: "@every 1h",
		Run:      func(ctx context.Context) error { return nil },
	}
	s.Register(task)

	info, err := s.GetTask("test.task")
	if err != nil {
		t.Fatalf("GetTask() error = %v", err)
	}

	if info.ID != "test.task" {
		t.Errorf("ID = %q, want %q", info.ID, "test.task")
	}
	if info.Name != "Test Task" {
		t.Errorf("Name = %q, want %q", info.Name, "Test Task")
	}
}

func TestSchedulerGetTaskWithDefaultMaxRetries(t *testing.T) {
	s := NewScheduler(nil, "node1")

	// Task with no MaxRetries set
	task := &Task{
		ID:       "test.task",
		Name:     "Test Task",
		Schedule: "@every 1h",
		Run:      func(ctx context.Context) error { return nil },
	}
	s.Register(task)

	info, err := s.GetTask("test.task")
	if err != nil {
		t.Fatalf("GetTask() error = %v", err)
	}

	if info.MaxRetries != DefaultMaxRetries {
		t.Errorf("MaxRetries = %d, want %d", info.MaxRetries, DefaultMaxRetries)
	}
}

func TestSchedulerGetTaskNotFound(t *testing.T) {
	s := NewScheduler(nil, "node1")

	_, err := s.GetTask("nonexistent")
	if err == nil {
		t.Error("GetTask() should fail for nonexistent task")
	}
}

func TestSchedulerRunNow(t *testing.T) {
	s := NewScheduler(nil, "node1")

	ran := make(chan bool, 1)
	task := &Task{
		ID:       "test.task",
		Name:     "Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		Run: func(ctx context.Context) error {
			ran <- true
			return nil
		},
	}
	s.Register(task)
	s.StartTaskScheduler()
	defer s.StopTaskScheduler()

	err := s.RunNow("test.task")
	if err != nil {
		t.Fatalf("RunNow() error = %v", err)
	}

	// Wait for task to run
	select {
	case <-ran:
		// Success
	case <-time.After(2 * time.Second):
		t.Error("Task did not run within timeout")
	}
}

func TestSchedulerRunNowNotFound(t *testing.T) {
	s := NewScheduler(nil, "node1")

	err := s.RunNow("nonexistent")
	if err == nil {
		t.Error("RunNow() should fail for nonexistent task")
	}
}

func TestCalculateNextRunEveryInterval(t *testing.T) {
	s := NewScheduler(nil, "node1")
	s.SetTimezone("UTC")

	tests := []struct {
		schedule string
		minDelta time.Duration
		maxDelta time.Duration
	}{
		{"@every 1h", 59 * time.Minute, 61 * time.Minute},
		{"@every 30m", 29 * time.Minute, 31 * time.Minute},
		{"@every 5m", 4 * time.Minute, 6 * time.Minute},
		{"@every 30s", 29 * time.Second, 31 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.schedule, func(t *testing.T) {
			before := time.Now()
			next := s.calculateNextRun(tt.schedule)
			delta := next.Sub(before)

			if delta < tt.minDelta || delta > tt.maxDelta {
				t.Errorf("Next run for %s is %v from now, expected between %v and %v",
					tt.schedule, delta, tt.minDelta, tt.maxDelta)
			}
		})
	}
}

func TestCalculateNextRunEveryInvalidInterval(t *testing.T) {
	s := NewScheduler(nil, "node1")
	s.SetTimezone("UTC")

	// Invalid duration should fall back to 1 hour
	next := s.calculateNextRun("@every invalid")
	now := time.Now()

	// Should be about 1 hour from now (fallback)
	delta := next.Sub(now)
	if delta < 59*time.Minute || delta > 61*time.Minute {
		t.Errorf("Invalid interval should default to 1h, got delta %v", delta)
	}
}

func TestCalculateNextRunPredefined(t *testing.T) {
	s := NewScheduler(nil, "node1")
	s.SetTimezone("UTC")

	now := time.Now()

	tests := []struct {
		schedule string
		check    func(next time.Time) bool
	}{
		{"@hourly", func(next time.Time) bool {
			return next.After(now) && next.Before(now.Add(2*time.Hour))
		}},
		{"@daily", func(next time.Time) bool {
			return next.After(now) && next.Before(now.Add(25*time.Hour))
		}},
		{"@weekly", func(next time.Time) bool {
			return next.After(now) && next.Before(now.Add(8*24*time.Hour))
		}},
		{"@monthly", func(next time.Time) bool {
			return next.After(now) && next.Before(now.Add(32*24*time.Hour))
		}},
	}

	for _, tt := range tests {
		t.Run(tt.schedule, func(t *testing.T) {
			next := s.calculateNextRun(tt.schedule)
			if !tt.check(next) {
				t.Errorf("Next run for %s = %v, invalid", tt.schedule, next)
			}
		})
	}
}

func TestCalculateNextRunWeeklyOnSunday(t *testing.T) {
	s := NewScheduler(nil, "node1")
	loc, _ := time.LoadLocation("UTC")
	s.timezone = loc

	// Test @weekly when today is Sunday
	// Find next Sunday at midnight
	now := time.Now().In(loc)
	daysUntilSunday := (7 - int(now.Weekday())) % 7

	next := s.calculateNextRun("@weekly")

	// Should be this coming Sunday or next Sunday
	if next.Before(now) {
		t.Errorf("@weekly returned time in the past: %v", next)
	}
	if next.Weekday() != time.Sunday {
		t.Errorf("@weekly should return Sunday, got %v", next.Weekday())
	}

	_ = daysUntilSunday
}

func TestCalculateNextRunCron(t *testing.T) {
	s := NewScheduler(nil, "node1")
	s.SetTimezone("UTC")

	// Simple cron expressions
	tests := []string{
		// Every hour at :00
		"0 * * * *",
		// Every 5 minutes
		"*/5 * * * *",
		// Daily at midnight
		"0 0 * * *",
	}

	for _, schedule := range tests {
		t.Run(schedule, func(t *testing.T) {
			next := s.calculateNextRun(schedule)
			if next.Before(time.Now()) {
				t.Errorf("Next run for %s is in the past: %v", schedule, next)
			}
		})
	}
}

func TestCalculateNextRunCronInvalid(t *testing.T) {
	s := NewScheduler(nil, "node1")
	s.SetTimezone("UTC")

	// Invalid cron should fall back to 1 hour
	next := s.calculateNextRun("invalid cron expression here today")
	now := time.Now()

	// Should be about 1 hour from now (fallback)
	delta := next.Sub(now)
	if delta < 59*time.Minute || delta > 61*time.Minute {
		t.Errorf("Invalid cron should default to 1h, got delta %v", delta)
	}
}

func TestCalculateNextRunCronDSTTransitions(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("spring gap runs at first valid instant", func(t *testing.T) {
		base := time.Date(2026, time.March, 8, 1, 59, 0, 0, loc)
		next := calculateNextRunAfter("30 2 * * *", loc, base)
		want := time.Date(2026, time.March, 8, 3, 0, 0, 0, loc)
		if !next.Equal(want) {
			t.Fatalf("next run = %s, want %s", next, want)
		}
	})

	t.Run("fall overlap runs only at first occurrence", func(t *testing.T) {
		base := time.Date(2026, time.November, 1, 0, 45, 0, 0, loc)
		first := calculateNextRunAfter("30 1 * * *", loc, base)
		wantFirst := time.Date(2026, time.November, 1, 1, 30, 0, 0, loc)
		if !first.Equal(wantFirst) {
			t.Fatalf("first run = %s, want %s", first, wantFirst)
		}
		second := calculateNextRunAfter("30 1 * * *", loc, first)
		wantSecond := time.Date(2026, time.November, 2, 1, 30, 0, 0, loc)
		if !second.Equal(wantSecond) {
			t.Fatalf("next run after overlap = %s, want %s", second, wantSecond)
		}
	})
}

// The hand-rolled pure-Go cron parser (parseCronField + calculateNextRunWithLoc)
// is exercised via TestCalculateNextRunCron and TestCalculateNextRunCronInvalid
// above — no external library is used per AI.md PART 18.

func TestTaskHandlersStruct(t *testing.T) {
	handlers := &TaskHandlers{
		SSLRenewal:      func(ctx context.Context) error { return nil },
		SecurityCleanup: func(ctx context.Context) error { return nil },
		GeoIPUpdate:     func(ctx context.Context) error { return nil },
		HealthcheckSelf: func(ctx context.Context) error { return nil },
	}

	if handlers.SSLRenewal == nil {
		t.Error("SSLRenewal handler should be set")
	}
	if handlers.GeoIPUpdate == nil {
		t.Error("GeoIPUpdate handler should be set")
	}
}

func TestRegisterBuiltinTasks(t *testing.T) {
	s := NewScheduler(nil, "node1")

	handlers := &TaskHandlers{
		SSLRenewal:      func(ctx context.Context) error { return nil },
		SecurityCleanup: func(ctx context.Context) error { return nil },
		TokenCleanup:    func(ctx context.Context) error { return nil },
		HealthcheckSelf: func(ctx context.Context) error { return nil },
	}

	s.RegisterBuiltinTasks(handlers)

	tasks := s.GetTasks()
	if len(tasks) == 0 {
		t.Error("No builtin tasks registered")
	}

	// Verify SSL renewal task
	sslTask, err := s.GetTask(TaskSSLRenewal)
	if err != nil {
		t.Fatalf("SSL renewal task not found: %v", err)
	}
	if sslTask.Skippable {
		t.Error("SSL renewal task should not be skippable")
	}
}

func TestRegisterBuiltinTasksAllHandlers(t *testing.T) {
	s := NewScheduler(nil, "node1")

	handlers := &TaskHandlers{
		SSLRenewal:            func(ctx context.Context) error { return nil },
		CookieKeyRotation:     func(context.Context) error { return nil },
		SecurityCleanup:       func(ctx context.Context) error { return nil },
		KeyserverRetry:        func(ctx context.Context) error { return nil },
		GeoIPUpdate:           func(ctx context.Context) error { return nil },
		BlocklistUpdate:       func(ctx context.Context) error { return nil },
		CVEUpdate:             func(ctx context.Context) error { return nil },
		TokenCleanup:          func(ctx context.Context) error { return nil },
		LogRotation:           func(ctx context.Context) error { return nil },
		BackupDaily:           func(ctx context.Context) error { return nil },
		BackupHourly:          func(ctx context.Context) error { return nil },
		DiskCheck:             func(ctx context.Context) error { return nil },
		DiskCheckSchedule:     "@every 5m",
		DatabaseCheck:         func(ctx context.Context) error { return nil },
		DatabaseCheckSchedule: "@every 1m",
		HealthcheckSelf:       func(ctx context.Context) error { return nil },
		TorHealth:             func(ctx context.Context) error { return nil },
	}

	s.RegisterBuiltinTasks(handlers)

	tasks := s.GetTasks()
	if len(tasks) != 15 {
		t.Errorf("Expected 15 builtin tasks, got %d", len(tasks))
	}
	if task, err := s.GetTask(TaskCookieKeyRotation); err != nil || task.Schedule != "20 3 * * *" || task.Skippable || !task.Enabled {
		t.Fatalf("Cookie key rotation task = %#v, %v; want required task at 03:20", task, err)
	}
	if _, err := s.GetTask(TaskSecurityCleanup); err != nil {
		t.Fatalf("Security cleanup task not found: %v", err)
	}
	if task, err := s.GetTask(TaskDiskCheck); err != nil || task.Schedule != "@every 5m" {
		t.Fatalf("Disk check task = %#v, %v; want @every 5m", task, err)
	}
	if task, err := s.GetTask(TaskDatabaseCheck); err != nil || task.Schedule != "@every 1m" || !task.Skippable {
		t.Fatalf("Database check task = %#v, %v; want enabled skippable task at @every 1m", task, err)
	}
	if task, err := s.GetTask(TaskKeyserverRetry); err != nil || task.Schedule != "@every 15m" || task.Skippable {
		t.Fatalf("Keyserver retry task = %#v, %v; want required task at @every 15m", task, err)
	}

	// Check BackupHourly is disabled by default
	hourlyTask, err := s.GetTask(TaskBackupHourly)
	if err != nil {
		t.Fatalf("BackupHourly task not found: %v", err)
	}
	if hourlyTask.Enabled {
		t.Error("BackupHourly should be disabled by default")
	}
}

func TestRegisterBuiltinTasksNilHandlers(t *testing.T) {
	s := NewScheduler(nil, "node1")

	// Register with all nil handlers - should not crash
	handlers := &TaskHandlers{}
	s.RegisterBuiltinTasks(handlers)

	tasks := s.GetTasks()
	if len(tasks) != 0 {
		t.Errorf("Expected 0 tasks with nil handlers, got %d", len(tasks))
	}
}

func TestModeBoundHealthTasksRequireAvailableHandlers(t *testing.T) {
	for _, test := range []struct {
		name    string
		id      TaskID
		install func(*TaskHandlers)
	}{
		{name: "Tor", id: TaskTorHealth, install: func(h *TaskHandlers) { h.TorHealth = func(context.Context) error { return nil } }},
		{name: "I2P", id: TaskI2PHealth, install: func(h *TaskHandlers) { h.I2PHealth = func(context.Context) error { return nil } }},
	} {
		t.Run(test.name+" unavailable", func(t *testing.T) {
			s := NewScheduler(nil, "node1")
			s.RegisterBuiltinTasks(&TaskHandlers{})
			if _, err := s.GetTask(test.id); err == nil {
				t.Fatalf("mode-bound task %q registered without an available handler", test.id)
			}
		})
		t.Run(test.name+" available", func(t *testing.T) {
			s := NewScheduler(nil, "node1")
			handlers := &TaskHandlers{}
			test.install(handlers)
			s.RegisterBuiltinTasks(handlers)
			if _, err := s.GetTask(test.id); err != nil {
				t.Fatalf("mode-bound task %q not registered with an available handler: %v", test.id, err)
			}
		})
	}
}

func TestTaskFailureNotification(t *testing.T) {
	now := time.Now()
	n := TaskFailureNotification{
		TaskID:    "test.task",
		TaskName:  "Test Task",
		Error:     "test error",
		Attempts:  3,
		LastRun:   now,
		FailCount: 5,
	}

	if n.TaskID != "test.task" {
		t.Errorf("TaskID = %q, want %q", n.TaskID, "test.task")
	}
	if n.Attempts != 3 {
		t.Errorf("Attempts = %d, want 3", n.Attempts)
	}
	if n.FailCount != 5 {
		t.Errorf("FailCount = %d, want 5", n.FailCount)
	}
}

func TestTaskStateStruct(t *testing.T) {
	now := time.Now()
	state := TaskState{
		TaskID:     "test.task",
		TaskName:   "Test Task",
		Schedule:   "@every 1h",
		LastRun:    now,
		LastStatus: "success",
		NextRun:    now.Add(time.Hour),
		RunCount:   10,
		FailCount:  1,
		Enabled:    true,
	}

	if state.TaskID != "test.task" {
		t.Errorf("TaskID = %q, want %q", state.TaskID, "test.task")
	}
	if state.RunCount != 10 {
		t.Errorf("RunCount = %d, want 10", state.RunCount)
	}
}

func TestSchedulerTaskRetry(t *testing.T) {
	s := NewScheduler(nil, "node1")

	var attempts int32
	task := &Task{
		ID:         "retry.test",
		Name:       "Retry Test",
		Schedule:   "@every 1h",
		TaskType:   TaskTypeLocal,
		MaxRetries: 2,
		// Short delay for testing
		RetryDelay: 10 * time.Millisecond,
		Run: func(ctx context.Context) error {
			atomic.AddInt32(&attempts, 1)
			if atomic.LoadInt32(&attempts) < 3 {
				return errors.New("temporary error")
			}
			return nil
		},
	}

	s.Register(task)
	s.StartTaskScheduler()

	// Run the task manually
	s.RunNow("retry.test")

	// Wait for retries
	time.Sleep(500 * time.Millisecond)

	s.StopTaskScheduler()

	if atomic.LoadInt32(&attempts) < 3 {
		t.Errorf("Task ran %d times, expected at least 3 (initial + 2 retries)", attempts)
	}
}

func TestSchedulerTaskRetryWithDefaultValues(t *testing.T) {
	s := NewScheduler(nil, "node1")

	var attempts int32
	task := &Task{
		ID:       "retry.default",
		Name:     "Retry Default",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		// No MaxRetries or RetryDelay set - should use defaults
		Run: func(ctx context.Context) error {
			atomic.AddInt32(&attempts, 1)
			return nil
		},
	}

	s.Register(task)
	s.StartTaskScheduler()

	// Run the task
	s.RunNow("retry.default")

	// Wait for task to complete
	time.Sleep(100 * time.Millisecond)

	s.StopTaskScheduler()

	if atomic.LoadInt32(&attempts) < 1 {
		t.Error("Task should have run at least once")
	}
}

func TestSchedulerTaskFailureNotification(t *testing.T) {
	s := NewScheduler(nil, "node1")

	var notificationReceived bool
	var notifiedAttempts int
	var mu sync.Mutex
	s.SetNotifyFunc(func(n *TaskFailureNotification) {
		mu.Lock()
		notificationReceived = true
		notifiedAttempts = n.Attempts
		mu.Unlock()
	})

	task := &Task{
		ID:       "fail.test",
		Name:     "Fail Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		// RetryDisabled is required because zero MaxRetries selects the default.
		RetryDisabled: true,
		RetryDelay:    1 * time.Millisecond,
		Run: func(ctx context.Context) error {
			return errors.New("permanent error")
		},
	}

	s.Register(task)
	s.StartTaskScheduler()

	s.RunNow("fail.test")

	// Wait for notification
	time.Sleep(200 * time.Millisecond)

	s.StopTaskScheduler()

	mu.Lock()
	defer mu.Unlock()
	if !notificationReceived {
		t.Error("Failure notification should have been received")
	}
	if notifiedAttempts != 1 {
		t.Errorf("notification Attempts = %d, want one terminal attempt", notifiedAttempts)
	}
}

func TestSchedulerDoesNotNotifyUntilRetriesAreExhausted(t *testing.T) {
	s := NewScheduler(nil, "retry-notification-test")
	var attempts int
	var notifications int
	s.SetNotifyFunc(func(*TaskFailureNotification) { notifications++ })
	if err := s.Register(&Task{
		ID:         "retry.succeeds",
		Name:       "Retry succeeds",
		Schedule:   "@every 1h",
		TaskType:   TaskTypeLocal,
		MaxRetries: 1,
		RetryDelay: time.Millisecond,
		Run: func(context.Context) error {
			attempts++
			if attempts == 1 {
				return errors.New("temporary failure")
			}
			return nil
		},
	}); err != nil {
		t.Fatalf("Register(): %v", err)
	}
	if err := s.RunNowAndWait("retry.succeeds"); err != nil {
		t.Fatalf("RunNowAndWait(): %v", err)
	}
	if attempts != 2 {
		t.Fatalf("task attempts = %d, want 2", attempts)
	}
	if notifications != 0 {
		t.Fatalf("failure notifications = %d, want none after a successful retry", notifications)
	}
	s.Close()
}

func TestTaskFailureNotificationMarksScheduledRuns(t *testing.T) {
	for _, scheduled := range []bool{true, false} {
		name := "manual"
		if scheduled {
			name = "scheduled"
		}
		t.Run(name, func(t *testing.T) {
			s := NewScheduler(nil, "notification-origin-test")
			defer s.StopTaskScheduler()
			var gotScheduled bool
			s.SetNotifyFunc(func(notification *TaskFailureNotification) {
				gotScheduled = notification.Scheduled
			})
			task := &Task{
				ID: "failure", Name: "failure", Schedule: "@every 1h", TaskType: TaskTypeLocal,
				RetryDisabled: true, Run: func(context.Context) error { return errors.New("failed") },
			}
			if err := s.Register(task); err != nil {
				t.Fatalf("Register(): %v", err)
			}
			if !s.beginTask(task) {
				t.Fatal("beginTask() failed")
			}
			s.runTask(task, scheduled)
			if gotScheduled != scheduled {
				t.Fatalf("notification Scheduled = %t, want %t", gotScheduled, scheduled)
			}
		})
	}
}

func TestSchedulerCheckAndRunTasks(t *testing.T) {
	s := NewScheduler(nil, "node1")

	ran := make(chan bool, 1)
	task := &Task{
		ID:   "check.test",
		Name: "Check Test",
		// Very short interval
		Schedule: "@every 1ms",
		TaskType: TaskTypeLocal,
		Run: func(ctx context.Context) error {
			select {
			case ran <- true:
			default:
			}
			return nil
		},
	}

	s.Register(task)

	// Set next run to the past so it's immediately due
	s.mu.Lock()
	s.tasks["check.test"].NextRun = time.Now().Add(-time.Minute)
	s.mu.Unlock()

	s.StartTaskScheduler()

	// Wait for task to be picked up
	select {
	case <-ran:
		// Success
	case <-time.After(3 * time.Second):
		t.Error("Task was not run by checkAndRunTasks")
	}

	s.StopTaskScheduler()
}

func TestSchedulerShutdownWaitsForRunningTaskBeforeCancellation(t *testing.T) {
	s := NewScheduler(nil, "node1")

	taskContext := make(chan context.Context, 1)
	finishTask := make(chan struct{})
	task := &Task{
		ID:       "shutdown.test",
		Name:     "Shutdown Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		Run: func(ctx context.Context) error {
			taskContext <- ctx
			select {
			case <-finishTask:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}

	s.Register(task)
	s.StartTaskScheduler()

	if err := s.RunNow("shutdown.test"); err != nil {
		t.Fatalf("RunNow() error = %v", err)
	}

	var ctx context.Context
	select {
	case ctx = <-taskContext:
	case <-time.After(2 * time.Second):
		t.Fatal("task did not start within timeout")
	}

	stopDone := make(chan struct{})
	go func() {
		s.StopTaskScheduler()
		close(stopDone)
	}()
	shutdownDeadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.RLock()
		stopping := s.stopping
		s.mu.RUnlock()
		if stopping {
			break
		}
		if time.Now().After(shutdownDeadline) {
			t.Fatal("scheduler did not begin shutdown within timeout")
		}
		time.Sleep(time.Millisecond)
	}

	select {
	case <-ctx.Done():
		t.Fatal("running task context was canceled before the shutdown grace period")
	case <-time.After(50 * time.Millisecond):
	}
	close(finishTask)

	select {
	case <-stopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not finish shutdown after the task completed")
	}
	info, err := s.GetTask("shutdown.test")
	if err != nil {
		t.Fatalf("GetTask() error = %v", err)
	}
	if info.LastStatus != string(StatusSuccess) {
		t.Fatalf("task status = %q, want %q", info.LastStatus, StatusSuccess)
	}
}

func TestSchedulerRunTaskPanicIsRecovered(t *testing.T) {
	s := NewScheduler(nil, "node1")

	handled := make(chan bool, 1)
	task := &Task{
		ID:       "panic.test",
		Name:     "Panic Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		Run: func(ctx context.Context) error {
			defer func() { handled <- true }()
			panic("simulated task handler panic")
		},
	}

	s.Register(task)
	s.StartTaskScheduler()
	defer s.StopTaskScheduler()

	if err := s.RunNow("panic.test"); err != nil {
		t.Fatalf("RunNow() error = %v", err)
	}

	select {
	case <-handled:
		// Panic reached the handler as expected.
	case <-time.After(2 * time.Second):
		t.Fatal("panicking task did not run within timeout")
	}

	// The panic must not have crashed the test process (it would have,
	// with no output past this point, if runTask's recover() were removed).
	// Give runTask's deferred recovery a moment to update task state.
	time.Sleep(50 * time.Millisecond)

	got, err := s.GetTask("panic.test")
	if err != nil {
		t.Fatalf("GetTask() error = %v", err)
	}
	if got.LastStatus != string(StatusFailed) {
		t.Errorf("LastStatus = %q, want %q", got.LastStatus, StatusFailed)
	}
	if got.LastError == "" {
		t.Error("LastError is empty, want panic message recorded")
	}
}

func TestSchedulerRunStartupTasks(t *testing.T) {
	s := NewScheduler(nil, "node1")

	ran := make(chan bool, 1)
	task := &Task{
		ID:         "startup.test",
		Name:       "Startup Test",
		Schedule:   "@every 1h",
		TaskType:   TaskTypeLocal,
		RunOnStart: true,
		Run: func(ctx context.Context) error {
			select {
			case ran <- true:
			default:
			}
			return nil
		},
	}

	s.Register(task)
	s.StartTaskScheduler()

	// Wait for startup task
	select {
	case <-ran:
		// Success
	case <-time.After(2 * time.Second):
		t.Error("Startup task was not run")
	}

	s.StopTaskScheduler()
}

func TestSchedulerCatchUpMissedTasks(t *testing.T) {
	// Create in-memory SQLite database
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")
	s.SetCatchUpWindow(2 * time.Hour)

	ran := make(chan bool, 1)
	task := &Task{
		ID:       "catchup.test",
		Name:     "Catchup Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		Run: func(ctx context.Context) error {
			select {
			case ran <- true:
			default:
			}
			return nil
		},
	}

	s.Register(task)

	// Set last run to be before the catch-up window and next run in the past
	s.mu.Lock()
	s.tasks["catchup.test"].LastRun = time.Now().Add(-3 * time.Hour)
	s.tasks["catchup.test"].NextRun = time.Now().Add(-30 * time.Minute)
	s.mu.Unlock()

	s.StartTaskScheduler()

	// Wait for catch-up
	select {
	case <-ran:
		// Success
	case <-time.After(2 * time.Second):
		t.Error("Catch-up task was not run")
	}

	s.StopTaskScheduler()
}

func TestSchedulerCatchUpMissedTasksNoDatabase(t *testing.T) {
	s := NewScheduler(nil, "node1")

	// This should not panic
	s.catchUpMissedTasks()
}

func TestSchedulerCatchUpMissedTasksDisabledTask(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")
	s.SetCatchUpWindow(2 * time.Hour)

	task := &Task{
		ID:        "disabled.catchup",
		Name:      "Disabled Catchup",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run: func(ctx context.Context) error {
			t.Error("Disabled task should not be run")
			return nil
		},
	}

	s.Register(task)

	// Disable the task
	s.Disable("disabled.catchup")

	// Set times for catch-up
	s.mu.Lock()
	s.tasks["disabled.catchup"].LastRun = time.Now().Add(-3 * time.Hour)
	s.tasks["disabled.catchup"].NextRun = time.Now().Add(-30 * time.Minute)
	s.mu.Unlock()

	// Catch-up should skip disabled tasks
	s.catchUpMissedTasks()

	// Give it a moment
	time.Sleep(100 * time.Millisecond)
}

// Database operation tests

func TestSchedulerWithDatabase(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")

	task := &Task{
		ID:        "db.test",
		Name:      "DB Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s.Register(task)
	s.StartTaskScheduler()

	// Enable/disable should persist
	s.Disable("db.test")

	// Verify task is disabled
	info, _ := s.GetTask("db.test")
	if info.Enabled {
		t.Error("Task should be disabled")
	}

	s.Enable("db.test")

	// Verify task is enabled
	info, _ = s.GetTask("db.test")
	if !info.Enabled {
		t.Error("Task should be enabled")
	}

	s.StopTaskScheduler()
}

func TestSchedulerLoadTaskState(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	// First scheduler - create and save state
	s1 := newTestScheduler(t, db, "node1")

	task := &Task{
		ID:        "persist.test",
		Name:      "Persist Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s1.Register(task)
	s1.StartTaskScheduler()

	// Disable the task
	s1.Disable("persist.test")

	s1.StopTaskScheduler()

	// Second scheduler - should load persisted state
	s2 := newTestScheduler(t, db, "node1")

	task2 := &Task{
		ID:        "persist.test",
		Name:      "Persist Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s2.Register(task2)

	// Check if state was loaded
	info, _ := s2.GetTask("persist.test")
	if info.Enabled {
		t.Error("Task should be disabled from persisted state")
	}
}

func TestSchedulerLoadTaskStateNonSkippable(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")

	// First register and run a skippable task to create DB state
	task := &Task{
		ID:        "nonskip.test",
		Name:      "NonSkip Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s.Register(task)
	s.StartTaskScheduler()
	s.Disable("nonskip.test")
	s.StopTaskScheduler()

	// Second scheduler with non-skippable version
	s2 := newTestScheduler(t, db, "node1")

	task2 := &Task{
		ID:       "nonskip.test",
		Name:     "NonSkip Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		// Now non-skippable
		Skippable: false,
		Run:       func(ctx context.Context) error { return nil },
	}

	s2.Register(task2)

	// Non-skippable task should remain enabled regardless of DB state
	info, _ := s2.GetTask("nonskip.test")
	if !info.Enabled {
		t.Error("Non-skippable task should remain enabled")
	}
}

func TestSchedulerSaveTaskStateWithNextRetry(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")
	s.StartTaskScheduler()

	task := &Task{
		ID:       "retry.save",
		Name:     "Retry Save",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		Run:      func(ctx context.Context) error { return nil },
	}

	s.Register(task)

	// Manually set NextRetry
	s.mu.Lock()
	s.tasks["retry.save"].NextRetry = time.Now().Add(5 * time.Minute)
	s.mu.Unlock()

	// Save state
	s.saveTaskState(s.tasks["retry.save"])

	s.StopTaskScheduler()
}

func TestSchedulerGlobalTaskWithLocking(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")

	ran := make(chan bool, 1)
	task := &Task{
		ID:       "global.test",
		Name:     "Global Test",
		Schedule: "@every 1h",
		// Global task requires locking
		TaskType: TaskTypeGlobal,
		Run: func(ctx context.Context) error {
			select {
			case ran <- true:
			default:
			}
			return nil
		},
	}

	s.Register(task)
	s.StartTaskScheduler()

	s.RunNow("global.test")

	// Wait for task
	select {
	case <-ran:
		// Success
	case <-time.After(2 * time.Second):
		t.Error("Global task was not run")
	}

	s.StopTaskScheduler()
}

func TestSchedulerAcquireReleaseLock(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")
	s.StartTaskScheduler()

	task := &Task{
		ID:       "lock.test",
		Name:     "Lock Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeGlobal,
		Run:      func(ctx context.Context) error { return nil },
	}

	s.Register(task)

	// Acquire lock
	acquired := s.acquireTaskLock(task)
	if !acquired {
		t.Error("Should be able to acquire lock")
	}

	// Release lock
	s.releaseTaskLock(task)

	s.StopTaskScheduler()
}

func TestSchedulerLockTakeoverExpired(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	// First node
	s1 := newTestScheduler(t, db, "node1")
	s1.StartTaskScheduler()

	task := &Task{
		ID:       "takeover.test",
		Name:     "Takeover Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeGlobal,
		Run:      func(ctx context.Context) error { return nil },
	}

	s1.Register(task)

	// Acquire lock with node1
	s1.acquireTaskLock(task)

	// Simulate expired lock by updating locked_at in the past
	db.Exec("UPDATE scheduler_tasks SET locked_at = ? WHERE id = ?",
		time.Now().Add(-10*time.Minute), "takeover.test")

	s1.StopTaskScheduler()

	// Second node should be able to take over expired lock
	s2 := newTestScheduler(t, db, "node2")
	s2.StartTaskScheduler()

	task2 := &Task{
		ID:       "takeover.test",
		Name:     "Takeover Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeGlobal,
		Run:      func(ctx context.Context) error { return nil },
	}

	s2.Register(task2)

	acquired := s2.acquireTaskLock(task2)
	if !acquired {
		t.Error("Node2 should be able to take over expired lock")
	}

	s2.StopTaskScheduler()
}

func TestSchedulerReacquireOwnLock(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")
	s.StartTaskScheduler()

	task := &Task{
		ID:       "reacquire.test",
		Name:     "Reacquire Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeGlobal,
		Run:      func(ctx context.Context) error { return nil },
	}

	s.Register(task)

	// Acquire lock first time
	acquired1 := s.acquireTaskLock(task)
	if !acquired1 {
		t.Error("Should acquire lock first time")
	}

	// Re-acquire same lock (should succeed - same node)
	acquired2 := s.acquireTaskLock(task)
	if !acquired2 {
		t.Error("Should be able to re-acquire own lock")
	}

	s.StopTaskScheduler()
}

func TestSchedulerRunLoop(t *testing.T) {
	s := NewScheduler(nil, "node1")

	ran := make(chan bool, 10)
	task := &Task{
		ID:       "loop.test",
		Name:     "Loop Test",
		Schedule: "@every 1ms",
		TaskType: TaskTypeLocal,
		Run: func(ctx context.Context) error {
			select {
			case ran <- true:
			default:
			}
			return nil
		},
	}

	s.Register(task)

	// Set next run to past
	s.mu.Lock()
	s.tasks["loop.test"].NextRun = time.Now().Add(-time.Second)
	s.mu.Unlock()

	s.StartTaskScheduler()

	// Wait for multiple runs
	count := 0
	timeout := time.After(3 * time.Second)
waitLoop:
	for count < 2 {
		select {
		case <-ran:
			count++
		case <-timeout:
			break waitLoop
		}
	}

	s.StopTaskScheduler()

	if count < 1 {
		t.Errorf("Task should have run at least once, ran %d times", count)
	}
}

func TestSchedulerTaskRetryAllExhausted(t *testing.T) {
	s := NewScheduler(nil, "node1")

	var attempts int32
	var notificationReceived bool
	var notificationCount int
	var mu sync.Mutex

	s.SetNotifyFunc(func(n *TaskFailureNotification) {
		mu.Lock()
		notificationReceived = true
		notificationCount++
		mu.Unlock()
	})

	task := &Task{
		ID:       "exhaust.test",
		Name:     "Exhaust Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		// Only 1 retry
		MaxRetries: 1,
		RetryDelay: 5 * time.Millisecond,
		Run: func(ctx context.Context) error {
			atomic.AddInt32(&attempts, 1)
			return errors.New("always fail")
		},
	}

	s.Register(task)
	s.StartTaskScheduler()

	s.RunNow("exhaust.test")

	// Wait for retries to exhaust
	time.Sleep(500 * time.Millisecond)

	s.StopTaskScheduler()

	// Should have run 2 times (initial + 1 retry)
	if atomic.LoadInt32(&attempts) < 2 {
		t.Errorf("Task ran %d times, expected at least 2", attempts)
	}

	mu.Lock()
	defer mu.Unlock()
	if !notificationReceived || notificationCount != 1 {
		t.Errorf("failure notifications = %d, want one at the start of the failed run", notificationCount)
	}
}

func TestSchedulerTaskSuccessNoNotification(t *testing.T) {
	s := NewScheduler(nil, "node1")

	notificationReceived := false
	s.SetNotifyFunc(func(n *TaskFailureNotification) {
		notificationReceived = true
	})

	ran := make(chan bool, 1)
	task := &Task{
		ID:       "success.test",
		Name:     "Success Test",
		Schedule: "@every 1h",
		TaskType: TaskTypeLocal,
		Run: func(ctx context.Context) error {
			ran <- true
			return nil
		},
	}

	s.Register(task)
	s.StartTaskScheduler()

	s.RunNow("success.test")

	<-ran
	time.Sleep(100 * time.Millisecond)

	s.StopTaskScheduler()

	if notificationReceived {
		t.Error("No notification should be received for successful task")
	}
}

func TestSchedulerInitDatabaseMigration(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	// Create old schema without retry columns
	_, err = db.Exec(`
		CREATE TABLE scheduler_tasks (
			task_id TEXT PRIMARY KEY,
			task_name TEXT NOT NULL,
			schedule TEXT NOT NULL,
			last_run DATETIME,
			last_status TEXT,
			last_error TEXT,
			next_run DATETIME,
			run_count INTEGER DEFAULT 0,
			fail_count INTEGER DEFAULT 0,
			enabled INTEGER DEFAULT 1,
			locked_by TEXT,
			locked_at DATETIME
		)
	`)
	if err != nil {
		t.Fatalf("Failed to create old schema: %v", err)
	}

	// Insert a row
	_, err = db.Exec("INSERT INTO scheduler_tasks (task_id, task_name, schedule) VALUES (?, ?, ?)",
		"test.task", "Test", "@every 1h")
	if err != nil {
		t.Fatalf("Failed to insert test row: %v", err)
	}

	// Create scheduler - should migrate schema
	s := newTestScheduler(t, db, "node1")
	s.StartTaskScheduler()
	s.StopTaskScheduler()

	// Verify columns were added (no error means columns exist)
	_, err = db.Exec("UPDATE scheduler_tasks SET retry_count = 0, next_retry = NULL WHERE id = ?", "test.task")
	if err != nil {
		t.Errorf("Migration failed - retry columns not added: %v", err)
	}
}

// Edge cases and error handling

func TestSchedulerIsRunningConcurrent(t *testing.T) {
	s := NewScheduler(nil, "node1")

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				s.IsRunning()
			}
		}()
	}

	s.StartTaskScheduler()
	wg.Wait()
	s.StopTaskScheduler()
}

func TestSchedulerConcurrentOperations(t *testing.T) {
	s := NewScheduler(nil, "node1")

	var wg sync.WaitGroup

	// Register tasks concurrently
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			task := &Task{
				ID:       TaskID("concurrent." + string(rune('0'+idx))),
				Name:     "Concurrent Task",
				Schedule: "@every 1h",
				Run:      func(ctx context.Context) error { return nil },
			}
			s.Register(task)
		}(i)
	}

	wg.Wait()

	s.StartTaskScheduler()

	// Get tasks concurrently
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.GetTasks()
		}()
	}

	wg.Wait()
	s.StopTaskScheduler()
}

func TestSchedulerLoadTaskStateWithFutureNextRun(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")

	task := &Task{
		ID:        "future.test",
		Name:      "Future Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s.Register(task)

	// Save state with future next_run.
	// The scheduler is deliberately left stopped: StopTaskScheduler persists
	// in-memory state over every row, so seeding the row out-of-band while it
	// runs would be clobbered on shutdown (AI.md PART 18 "Shutdown Behavior").
	futureTime := time.Now().Add(2 * time.Hour)
	_, err = db.Exec("UPDATE scheduler_tasks SET next_run = ? WHERE id = ?", futureTime, "future.test")
	if err != nil {
		t.Fatalf("Failed to update next_run: %v", err)
	}

	// New scheduler should load the future next_run
	s2 := newTestScheduler(t, db, "node1")

	task2 := &Task{
		ID:        "future.test",
		Name:      "Future Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s2.Register(task2)

	info, _ := s2.GetTask("future.test")
	if info.NextRun.Before(time.Now().Add(time.Hour)) {
		t.Error("NextRun should be loaded from database (future time)")
	}
}

func TestSchedulerLoadTaskStateWithPastNextRun(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")
	s.StartTaskScheduler()

	task := &Task{
		ID:        "past.test",
		Name:      "Past Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s.Register(task)

	// Save state with past next_run
	pastTime := time.Now().Add(-2 * time.Hour)
	_, err = db.Exec("UPDATE scheduler_tasks SET next_run = ? WHERE id = ?", pastTime, "past.test")
	if err != nil {
		t.Fatalf("Failed to update next_run: %v", err)
	}

	s.StopTaskScheduler()

	// New scheduler should recalculate next_run (not use past time)
	s2 := newTestScheduler(t, db, "node1")

	task2 := &Task{
		ID:        "past.test",
		Name:      "Past Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s2.Register(task2)

	// Past next_run should be ignored, recalculated instead
	info, _ := s2.GetTask("past.test")
	if info.NextRun.Before(time.Now()) {
		t.Error("NextRun in the past should be recalculated")
	}
}

func TestSchedulerLoadTaskStateWithAllFields(t *testing.T) {
	db, err := openSchedulerTestDB(t)
	if err != nil {
		t.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	s := newTestScheduler(t, db, "node1")

	task := &Task{
		ID:        "allfields.test",
		Name:      "All Fields Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s.Register(task)

	// Update all fields. The scheduler is deliberately left stopped:
	// StopTaskScheduler persists in-memory state over every row, so seeding
	// the row out-of-band while it runs would be clobbered on shutdown
	// (AI.md PART 18 "Shutdown Behavior").
	now := time.Now()
	futureRetry := now.Add(10 * time.Minute)
	_, err = db.Exec(`UPDATE scheduler_tasks SET
		last_run = ?, last_status = ?, last_error = ?,
		run_count = ?, fail_count = ?, retry_count = ?, next_retry = ?
		WHERE id = ?`,
		now, "failed", "test error", 5, 2, 1, futureRetry, "allfields.test")
	if err != nil {
		t.Fatalf("Failed to update fields: %v", err)
	}

	// New scheduler should load all fields
	s2 := newTestScheduler(t, db, "node1")

	task2 := &Task{
		ID:        "allfields.test",
		Name:      "All Fields Test",
		Schedule:  "@every 1h",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run:       func(ctx context.Context) error { return nil },
	}

	s2.Register(task2)

	s2.mu.RLock()
	t2 := s2.tasks["allfields.test"]
	s2.mu.RUnlock()

	if t2.RunCount != 5 {
		t.Errorf("RunCount = %d, want 5", t2.RunCount)
	}
	if t2.FailCount != 2 {
		t.Errorf("FailCount = %d, want 2", t2.FailCount)
	}
	if t2.RetryCount != 1 {
		t.Errorf("RetryCount = %d, want 1", t2.RetryCount)
	}
	if t2.LastError != "test error" {
		t.Errorf("LastError = %q, want %q", t2.LastError, "test error")
	}
}

func TestSchedulerCheckAndRunTasksNoDueTasks(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:       "future.task",
		Name:     "Future Task",
		Schedule: "@every 24h",
		TaskType: TaskTypeLocal,
		Run: func(ctx context.Context) error {
			t.Error("Task should not run - not due yet")
			return nil
		},
	}

	s.Register(task)

	// Set next run to far future
	s.mu.Lock()
	s.tasks["future.task"].NextRun = time.Now().Add(24 * time.Hour)
	s.mu.Unlock()

	// Check should find no due tasks
	s.checkAndRunTasks(time.Now())

	time.Sleep(100 * time.Millisecond)
}

func TestSchedulerCheckAndRunTasksDisabledTask(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:        "disabled.task",
		Name:      "Disabled Task",
		Schedule:  "@every 1ms",
		TaskType:  TaskTypeLocal,
		Skippable: true,
		Run: func(ctx context.Context) error {
			t.Error("Disabled task should not run")
			return nil
		},
	}

	s.Register(task)

	// Disable the task
	s.Disable("disabled.task")

	// Set next run to past
	s.mu.Lock()
	s.tasks["disabled.task"].NextRun = time.Now().Add(-time.Minute)
	s.mu.Unlock()

	// Check should skip disabled task
	s.checkAndRunTasks(time.Now())

	time.Sleep(100 * time.Millisecond)
}

func TestSchedulerRunStartupTasksDisabled(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:         "startup.disabled",
		Name:       "Startup Disabled",
		Schedule:   "@every 1h",
		TaskType:   TaskTypeLocal,
		RunOnStart: true,
		Skippable:  true,
		Run: func(ctx context.Context) error {
			t.Error("Disabled startup task should not run")
			return nil
		},
	}

	s.Register(task)
	s.Disable("startup.disabled")

	// Run startup tasks - disabled task should not run
	s.runStartupTasks()

	time.Sleep(100 * time.Millisecond)
}

func TestSchedulerRunStartupTasksNoRunOnStart(t *testing.T) {
	s := NewScheduler(nil, "node1")

	task := &Task{
		ID:         "startup.false",
		Name:       "Startup False",
		Schedule:   "@every 1h",
		TaskType:   TaskTypeLocal,
		RunOnStart: false,
		Run: func(ctx context.Context) error {
			t.Error("Task with RunOnStart=false should not run on startup")
			return nil
		},
	}

	s.Register(task)

	// Run startup tasks - task with RunOnStart=false should not run
	s.runStartupTasks()

	time.Sleep(100 * time.Millisecond)
}
