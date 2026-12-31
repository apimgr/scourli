// Package scheduler provides a built-in task scheduler per AI.md PART 18.
// The scheduler is ALWAYS RUNNING - there is no enable/disable option.
// All scheduled tasks are managed internally, never via external cron/schedulers.
package scheduler

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata"

	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/database"
)

// defaultTimezone is the default timezone for the scheduler (allows testing)
var defaultTimezone = "America/New_York"

// DefaultTimezoneName returns the scheduler's configured default timezone.
func DefaultTimezoneName() string {
	return defaultTimezone
}

// TaskID represents a unique task identifier
type TaskID string

// Built-in task IDs per AI.md PART 18 (canonical underscore names)
const (
	TaskSSLRenewal        TaskID = "ssl_renewal"
	TaskCookieKeyRotation TaskID = "cookie_key_rotation"
	TaskGeoIPUpdate       TaskID = "geoip_update"
	TaskBlocklistUpdate   TaskID = "blocklist_update"
	TaskCVEUpdate         TaskID = "cve_update"
	TaskUpdateCheck       TaskID = "update_check"
	TaskSecurityCleanup   TaskID = "security_cleanup"
	TaskKeyserverRetry    TaskID = "keyserver_retry"
	TaskTokenCleanup      TaskID = "token_cleanup"
	TaskIPBlockCleanup    TaskID = "ip_block_cleanup"
	TaskLogRotation       TaskID = "log_rotation"
	TaskBackupDaily       TaskID = "backup_daily"
	TaskBackupHourly      TaskID = "backup_hourly"
	TaskDiskCheck         TaskID = "disk_check"
	TaskDatabaseCheck     TaskID = "database_check"
	TaskHealthcheckSelf   TaskID = "healthcheck_self"
	TaskHealthProbe       TaskID = "health_probe"
	TaskTorHealth         TaskID = "tor_health"
	TaskI2PHealth         TaskID = "i2p_health"
	TaskAlertsImmediate   TaskID = "alerts_immediate"
	TaskAlertsDaily       TaskID = "alerts_daily"
	TaskAlertsWeekly      TaskID = "alerts_weekly"
	// TaskPublicIPRefresh refreshes the cached server public IP per
	// AI.md PART 8 step 16 (startup + every 12h, hardcoded — not configurable).
	TaskPublicIPRefresh TaskID = "public_ip_refresh"
)

// TaskStatus represents task execution status
type TaskStatus string

const (
	StatusSuccess     TaskStatus = "success"
	StatusFailed      TaskStatus = "failed"
	StatusSkipped     TaskStatus = "skipped"
	StatusRunning     TaskStatus = "running"
	StatusInterrupted TaskStatus = "interrupted"
)

// TaskType determines how a task acquires a run lock.
// The single-instance deployment model uses TaskType for database-level deduplication.
type TaskType string

const (
	// TaskTypeGlobal uses a database lock to prevent concurrent duplicate runs.
	TaskTypeGlobal TaskType = "global"
	// TaskTypeLocal runs without acquiring a database lock.
	TaskTypeLocal TaskType = "local"
)

// Default retry policy values per AI.md PART 18
const (
	DefaultMaxRetries  = 3
	DefaultRetryDelay  = 5 * time.Minute
	DefaultTaskTimeout = time.Hour
)

// DefaultTaskTimeoutForSchedule returns half the interval between scheduled
// runs, capped at one hour and floored at ten seconds, as required by PART 18.
func DefaultTaskTimeoutForSchedule(schedule string, loc *time.Location) time.Duration {
	if strings.TrimSpace(schedule) == "" {
		return DefaultTaskTimeout
	}
	if loc == nil {
		var err error
		loc, err = time.LoadLocation(defaultTimezone)
		if err != nil {
			loc = time.UTC
		}
	}
	next := calculateNextRunAfter(schedule, loc, time.Now())
	following := calculateNextRunAfter(schedule, loc, next)
	gap := following.Sub(next)
	if gap <= 0 {
		return DefaultTaskTimeout
	}
	timeout := gap / 2
	if timeout > DefaultTaskTimeout {
		timeout = DefaultTaskTimeout
	}
	if timeout < 10*time.Second {
		timeout = 10 * time.Second
	}
	return timeout
}

// shutdownGracePeriod bounds how long StopTaskScheduler waits for running
// tasks to finish per AI.md PART 18 "Shutdown Behavior" ("Wait for running
// tasks to complete (max 30 seconds)"). On timeout the node's locks are
// force-released and still-running tasks are marked for retry on next start.
const shutdownGracePeriod = 30 * time.Second

// historyRetainPerTask is how many execution history rows are kept per task.
// Per AI.md PART 18 the CLI shows recent history (`scheduler history <id>`);
// older rows are pruned so the table cannot grow without bound.
const historyRetainPerTask = 100

// blocklistRetryDelay is the AI.md PART 18 retry delay for blocklist updates.
const blocklistRetryDelay = time.Hour

// cveRetryDelay is the AI.md PART 18 retry delay for CVE database updates.
const cveRetryDelay = 5 * time.Minute

// lockRetryCooldown bounds how soon a TaskTypeGlobal task becomes eligible
// again after a failed lock acquisition (another node holds it, or the lock
// query itself errored, e.g. DB contention/timeout). Without this, the 1s
// scheduler ticker re-selects the task as "due" on every tick (NextRun is
// never advanced on this path), launching a fresh goroutine that hammers
// acquireTaskLock every second — which can itself cause and perpetuate the
// very DB contention ("context deadline exceeded") that caused the first
// failure. Per AI.md PART 18 retry_delay intent, back off instead.
const lockRetryCooldown = 30 * time.Second

// Task represents a scheduled task per AI.md PART 18
type Task struct {
	ID          TaskID
	Name        string
	Description string
	// Cron expression or @every interval
	Schedule string
	// Global or Local
	TaskType TaskType
	Run      func(ctx context.Context) error
	// Can admin disable this task?
	Skippable bool
	// Run immediately on scheduler start?
	RunOnStart bool

	// Retry policy per AI.md PART 18
	// Default: max_retries=3, retry_delay=5m, backoff=exponential (5m, 10m, 20m)
	// Maximum retry attempts (default: 3)
	MaxRetries int
	// Base delay between retries (default: 5m)
	RetryDelay time.Duration
	// Timeout bounds one handler attempt. The default is one hour.
	Timeout time.Duration
	timeoutConfigured bool
	// RetryDisabled disables retries for this task when configured.
	RetryDisabled bool

	// Runtime state (persisted to database)
	LastRun    time.Time
	LastStatus TaskStatus
	LastError  string
	NextRun    time.Time
	RunCount   int64
	FailCount  int64
	Enabled    bool

	// Retry state
	// Current retry attempt (0 = first run)
	RetryCount int
	// Scheduled retry time after a failed attempt.
	NextRetry time.Time

	// The database-level deduplication lock follows AI.md's single-instance deployment model.
	LockedBy string
	LockedAt time.Time
}

// TaskState represents persisted task state in database
type TaskState struct {
	TaskID     string
	TaskName   string
	Schedule   string
	LastRun    time.Time
	LastStatus string
	LastError  string
	NextRun    time.Time
	RunCount   int64
	FailCount  int64
	Enabled    bool
	LockedBy   string
	LockedAt   time.Time
}

// TaskFailureNotification contains details about a failed task
// Per AI.md PART 18: Failed tasks trigger notifications (if configured)
type TaskFailureNotification struct {
	TaskID    string
	TaskName  string
	Error     string
	Attempts  int
	LastRun   time.Time
	FailCount int64
	Scheduled bool
}

// NotifyFunc is a callback function for task failure notifications
// Per AI.md PART 18: Failed tasks trigger notifications (if configured)
type NotifyFunc func(notification *TaskFailureNotification)

// TaskExecution describes one completed task execution.
// Per AI.md PART 18 "Task Execution Flow": every execution (success, failure,
// or skipped) is written to the audit log.
type TaskExecution struct {
	TaskID    string
	TaskName  string
	Status    TaskStatus
	Error     string
	Attempts  int
	StartedAt time.Time
	Duration  time.Duration
	Scheduled bool
}

// AuditFunc is a callback invoked after every task execution so the host
// application can write the event to its audit log.
// Per AI.md PART 18 Implementation Requirements: "Audit logging - All task
// executions logged".
type AuditFunc func(execution *TaskExecution)

// TaskMetricsStartFunc and TaskMetricsEndFunc let the host record scheduler
// execution metrics without coupling the scheduler package to a metrics backend.
type TaskMetricsStartFunc func(task string)
type TaskMetricsEndFunc func(task string, duration time.Duration, err error)

// TaskHistoryEntry is one persisted execution history record.
// Per AI.md PART 18 CLI Commands: `{project_name} --maintenance scheduler history <id>`.
type TaskHistoryEntry struct {
	TaskID     string        `json:"task_id"`
	StartedAt  time.Time     `json:"started_at"`
	FinishedAt time.Time     `json:"finished_at"`
	Duration   time.Duration `json:"duration"`
	Status     string        `json:"status"`
	Success    bool          `json:"success"`
	Error      string        `json:"error,omitempty"`
}

// Scheduler manages periodic tasks per AI.md PART 18
// The scheduler is ALWAYS RUNNING - no enable/disable option exists
type Scheduler struct {
	mu                   sync.RWMutex
	dbMu                 sync.RWMutex
	tasks                map[TaskID]*Task
	db                   database.Reader
	legacyDB             *sql.DB
	writer               *database.DB
	historyTextID        bool
	historySuccessColumn bool
	nodeID               string
	ctx                  context.Context
	cancel               context.CancelFunc
	running              bool
	stopping             bool
	shutdownTimedOut     bool
	stopCh               chan struct{}
	lastHeartbeat        atomic.Int64
	wg                   sync.WaitGroup
	timezone             *time.Location
	catchUpWindow        time.Duration
	// Per AI.md PART 18: Task failure notifications
	notifyFunc NotifyFunc
	// Per AI.md PART 18: every task execution is written to the audit log
	auditFunc        AuditFunc
	taskMetricsStart TaskMetricsStartFunc
	taskMetricsEnd   TaskMetricsEndFunc
	// taskWG tracks in-progress task goroutines so shutdown can wait for
	// them per AI.md PART 18 "Shutdown Behavior" (max 30 seconds).
	taskWG sync.WaitGroup
	// inFlight tracks tasks with a runTask goroutine currently executing
	// (including one still blocked trying to acquire the DB lock). Without
	// this, a slow/contended lock query (up to its own context timeout)
	// leaves NextRun unchanged for that whole window, so every 1s tick in
	// between dispatches ANOTHER goroutine for the same still-"due" task —
	// a thundering herd that saturates the DB further and can perpetuate
	// the very contention that caused the first failure.
	inFlight map[TaskID]bool
}

// NewScheduler creates a new scheduler
// Per AI.md PART 18: Scheduler is ALWAYS RUNNING
func NewScheduler(db database.Reader, nodeID string) *Scheduler {
	return newScheduler(db, nil, nil, nodeID)
}

func NewSchedulerWithDB(db *database.DB, nodeID string) *Scheduler {
	if db == nil {
		return NewScheduler(nil, nodeID)
	}
	return newScheduler(db.Read(context.Background()), db, nil, nodeID)
}

// AttachDatabase reconnects a scheduler that started while the database was
// unavailable, then restores the persisted task state.
func (s *Scheduler) AttachDatabase(db *database.DB) error {
	if s == nil || db == nil {
		return errors.New("scheduler database is unavailable")
	}
	s.mu.Lock()
	s.dbMu.Lock()
	if s.db == nil {
		s.db = db.Read(context.Background())
		s.writer = db
	}
	s.dbMu.Unlock()

	s.initDatabase()
	for _, task := range s.tasks {
		if s.inFlight[task.ID] {
			continue
		}
		s.loadTaskState(task)
	}
	s.mu.Unlock()
	s.recoverAbandonedRuns()
	return nil
}

func (s *Scheduler) databaseReader() database.Reader {
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	return s.db
}

func (s *Scheduler) databaseWriter() *database.DB {
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	return s.writer
}

func (s *Scheduler) tableName(name string) string {
	if writer := s.databaseWriter(); writer != nil {
		return database.ServerTableName(writer, name)
	}
	return name
}

func newScheduler(db database.Reader, writer *database.DB, legacyDB *sql.DB, nodeID string) *Scheduler {
	ctx, cancel := context.WithCancel(context.Background())

	// Default to America/New_York per spec
	tz, err := time.LoadLocation(defaultTimezone)
	if err != nil {
		tz = time.UTC
		slog.Warn("scheduler timezone default could not be loaded; using UTC", "config_key", "scheduler.timezone", "default", defaultTimezone, "error", err)
	}

	s := &Scheduler{
		tasks:    make(map[TaskID]*Task),
		db:       db,
		legacyDB: legacyDB,
		writer:   writer,
		nodeID:   nodeID,
		ctx:      ctx,
		cancel:   cancel,
		stopCh:   make(chan struct{}),
		timezone: tz,
		// Default catch-up window
		catchUpWindow: 1 * time.Hour,
		inFlight:      make(map[TaskID]bool),
	}

	// Initialize database tables early so Register() can save state
	if db != nil {
		s.initDatabase()
	}

	return s
}

func (s *Scheduler) execWrite(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	writer := s.databaseWriter()
	if writer == nil {
		if s.legacyDB == nil {
			return nil, errors.New("scheduler write store unavailable")
		}
		return database.ExecContext(ctx, s.legacyDB, query, args...)
	}
	var result sql.Result
	err := writer.Write(ctx, func(tx database.Tx) error {
		var err error
		result, err = database.ExecContext(ctx, tx, query, args...)
		return err
	})
	return result, err
}

func (s *Scheduler) execSchemaWrite(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if writer := s.databaseWriter(); writer != nil {
		var result sql.Result
		err := writer.WriteWithTimeout(ctx, database.TimeoutMigration, func(tx database.Tx) error {
			var err error
			result, err = tx.ExecContext(ctx, query, args...)
			return err
		})
		return result, err
	}
	if s.legacyDB == nil {
		return nil, errors.New("scheduler write store unavailable")
	}
	queryCtx, cancel := context.WithTimeout(ctx, database.TimeoutMigration)
	defer cancel()
	return s.legacyDB.ExecContext(queryCtx, query, args...)
}

// SetTimezone sets the timezone for scheduled tasks
func (s *Scheduler) SetTimezone(tz string) error {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return fmt.Errorf("invalid timezone %s: %w", tz, err)
	}
	s.mu.Lock()
	s.timezone = loc
	s.mu.Unlock()
	return nil
}

// SetCatchUpWindow sets the catch-up window for missed tasks
func (s *Scheduler) SetCatchUpWindow(d time.Duration) {
	s.mu.Lock()
	s.catchUpWindow = d
	s.mu.Unlock()
}

// SetNotifyFunc sets the callback function for task failure notifications
// Per AI.md PART 18: Failed tasks trigger notifications (if configured)
func (s *Scheduler) SetNotifyFunc(fn NotifyFunc) {
	s.mu.Lock()
	s.notifyFunc = fn
	s.mu.Unlock()
}

// SetAuditFunc sets the callback invoked after every task execution.
// Per AI.md PART 18: all task executions are logged to the audit log.
func (s *Scheduler) SetAuditFunc(fn AuditFunc) {
	s.mu.Lock()
	s.auditFunc = fn
	s.mu.Unlock()
}

// SetTaskMetricsFuncs installs callbacks for task execution start and finish.
func (s *Scheduler) SetTaskMetricsFuncs(start TaskMetricsStartFunc, end TaskMetricsEndFunc) {
	s.mu.Lock()
	s.taskMetricsStart = start
	s.taskMetricsEnd = end
	s.mu.Unlock()
}

// SetTaskSchedule overrides a task's schedule from configuration.
// Per AI.md PART 18 "Task Configuration": every built-in task's schedule is
// configurable through scheduler.<task>.schedule.
func (s *Scheduler) SetTaskSchedule(id TaskID, schedule string) error {
	if schedule == "" {
		return fmt.Errorf("task schedule is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	task, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}

	task.Schedule = schedule
	task.NextRun = s.calculateNextRunLocked(schedule)
	if !task.timeoutConfigured {
		task.Timeout = DefaultTaskTimeoutForSchedule(schedule, s.timezone)
	}

	if s.databaseReader() != nil {
		s.saveTaskStateLocked(task)
	}

	return nil
}

// SetTaskRetry overrides a task's retry policy from configuration.
// Per AI.md PART 18 "Retry Policy": max_retries (default 3) and retry_delay
// (default 5m, exponential backoff). Zero or negative values keep the default.
func (s *Scheduler) SetTaskRetry(id TaskID, maxRetries int, retryDelay time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	task, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}

	if maxRetries > 0 {
		task.MaxRetries = maxRetries
	}
	if retryDelay > 0 {
		task.RetryDelay = retryDelay
	}

	return nil
}

// SetTaskRetryEnabled applies the configured retry_on_fail value.
func (s *Scheduler) SetTaskRetryEnabled(id TaskID, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}
	task.RetryDisabled = !enabled
	return nil
}

// SetTaskTimeout sets the per-task execution timeout used by both handler
// contexts and the database-lock lease calculation.
func (s *Scheduler) SetTaskTimeout(id TaskID, timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("task timeout must be positive")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}
	task.Timeout = timeout
	task.timeoutConfigured = true
	return nil
}

// Register adds a task to the scheduler
func (s *Scheduler) Register(task *Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if task.ID == "" {
		return fmt.Errorf("task ID is required")
	}

	if task.Schedule == "" {
		return fmt.Errorf("task schedule is required")
	}

	if task.Run == nil {
		return fmt.Errorf("task run function is required")
	}

	// Calculate next run time. We already hold s.mu (write) here, so use
	// the lock-free variant — the non-recursive RWMutex would otherwise
	// self-deadlock when calculateNextRun re-acquires the read lock.
	task.NextRun = s.calculateNextRunLocked(task.Schedule)
	if !task.Skippable {
		task.Enabled = true
	}

	s.tasks[task.ID] = task

	// Load persisted state if available
	if s.databaseReader() != nil {
		s.loadTaskState(task)
	}
	if task.Timeout > 0 {
		task.timeoutConfigured = true
	}
	if !task.timeoutConfigured {
		task.Timeout = DefaultTaskTimeoutForSchedule(task.Schedule, s.timezone)
	}

	return nil
}

// RegisterBuiltinTasks registers all required tasks per AI.md PART 18
func (s *Scheduler) RegisterBuiltinTasks(handlers *TaskHandlers) {
	// SSL Renewal - Daily at 03:00, NOT skippable
	if handlers.SSLRenewal != nil {
		if err := s.Register(&Task{
			ID:          TaskSSLRenewal,
			Name:        "SSL Certificate Renewal",
			Description: "Check daily and renew SSL certificates when 30 days or fewer remain",
			Schedule:    "0 3 * * *",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.SSLRenewal,
			Skippable:   false,
			RunOnStart:  true,
			Enabled:     true,
		}); err != nil {
			slog.Error("failed to register SSL renewal task", "error", err)
		}
	}

	if handlers.CookieKeyRotation != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskCookieKeyRotation,
			Name:        "Cookie Signing Key Rotation",
			Description: "Rotate the cookie signing key when it is at least 90 days old",
			Schedule:    "20 3 * * *",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.CookieKeyRotation,
			Skippable:   false,
			Enabled:     true,
		})
	}

	// GeoIP Update - Weekly Sunday, skippable; server configuration supplies its persisted random minute.
	if handlers.GeoIPUpdate != nil {
		if err := s.Register(&Task{
			ID:          TaskGeoIPUpdate,
			Name:        "GeoIP Database Update",
			Description: "Download and update ip-location-db GeoIP databases",
			Schedule:    "0 3 * * 0",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.GeoIPUpdate,
			Skippable:   true,
			Enabled:     true,
		}); err != nil {
			slog.Error("failed to register GeoIP update task", "error", err)
		}
	}

	// Blocklist Update - Daily, skippable; server configuration supplies its persisted random minute.
	if handlers.BlocklistUpdate != nil {
		if err := s.Register(&Task{
			ID:          TaskBlocklistUpdate,
			Name:        "Blocklist Update",
			Description: "Download and update IP/domain blocklists",
			Schedule:    "0 4 * * *",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.BlocklistUpdate,
			Skippable:   true,
			Enabled:     true,
			// Per AI.md PART 18 task config: retry_on_fail with retry_delay 1h
			RetryDelay: blocklistRetryDelay,
		}); err != nil {
			slog.Error("failed to register blocklist update task", "error", err)
		}
	}

	// CVE Update - Daily, skippable; server configuration supplies its persisted random minute.
	if handlers.CVEUpdate != nil {
		if err := s.Register(&Task{
			ID:          TaskCVEUpdate,
			Name:        "CVE Database Update",
			Description: "Download and update CVE/security databases",
			Schedule:    "0 5 * * *",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.CVEUpdate,
			Skippable:   true,
			Enabled:     true,
			// Per AI.md PART 18 task config: retry_on_fail with retry_delay 5m
			RetryDelay: cveRetryDelay,
		}); err != nil {
			slog.Error("failed to register CVE update task", "error", err)
		}
	}

	if handlers.SecurityCleanup != nil {
		if err := s.Register(&Task{
			ID:          TaskSecurityCleanup,
			Name:        "Security Data Cleanup",
			Description: "Remove expired closed security reports and retired PGP private keys",
			Schedule:    "30 3 * * *",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.SecurityCleanup,
			Skippable:   false,
			Enabled:     true,
		}); err != nil {
			slog.Error("failed to register security cleanup task", "error", err)
		}
	}
	if handlers.KeyserverRetry != nil {
		if err := s.Register(&Task{ID: TaskKeyserverRetry, Name: "PGP Keyserver Retry", Description: "Retry pending PGP key publication", Schedule: "@every 15m", TaskType: TaskTypeGlobal, Run: handlers.KeyserverRetry, Skippable: false, Enabled: true}); err != nil {
			slog.Error("failed to register PGP keyserver retry task", "error", err)
		}
	}

	// Update Check - Daily, skippable; server configuration supplies its persisted random minute.
	// Per AI.md PART 18/22: notify-only check for a newer release; honors
	// update.defer_days and stays notify-only unless update.auto_install is set.
	if handlers.UpdateCheck != nil {
		if err := s.Register(&Task{
			ID:          TaskUpdateCheck,
			Name:        "Update Check",
			Description: "Check release channel for a newer version (notify-only by default)",
			Schedule:    "0 6 * * *",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.UpdateCheck,
			Skippable:   true,
			Enabled:     true,
		}); err != nil {
			slog.Error("failed to register update check task", "error", err)
		}
	}

	// Token Cleanup - Every 15 minutes, NOT skippable
	if handlers.TokenCleanup != nil {
		if err := s.Register(&Task{
			ID:          TaskTokenCleanup,
			Name:        "Token Cleanup",
			Description: "Remove expired tokens",
			Schedule:    "@every 15m",
			TaskType:    TaskTypeLocal,
			Run:         handlers.TokenCleanup,
			Skippable:   false,
			Enabled:     true,
		}); err != nil {
			slog.Error("failed to register token cleanup task", "error", err)
		}
	}
	if handlers.IPBlockCleanup != nil {
		if err := s.Register(&Task{
			ID: TaskIPBlockCleanup, Name: "Expired IP Block Cleanup",
			Description: "Lift IP blocks whose duration has expired", Schedule: "@every 1m",
			TaskType: TaskTypeLocal, Run: handlers.IPBlockCleanup, Skippable: false, Enabled: true,
		}); err != nil {
			slog.Error("failed to register IP block cleanup task", "error", err)
		}
	}

	// Log Rotation - Daily at 00:00, NOT skippable
	if handlers.LogRotation != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskLogRotation,
			Name:        "Log Rotation",
			Description: "Rotate and compress old logs",
			Schedule:    "0 0 * * *",
			TaskType:    TaskTypeLocal,
			Run:         handlers.LogRotation,
			Skippable:   false,
			Enabled:     true,
		})
	}

	// Backup Daily - Daily at 02:00, skippable
	if handlers.BackupDaily != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskBackupDaily,
			Name:        "Daily Backup",
			Description: "Full backup with daily incremental",
			Schedule:    "0 2 * * *",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.BackupDaily,
			Skippable:   true,
			Enabled:     true,
		})
	}

	// Backup Hourly - Hourly, skippable, disabled by default
	if handlers.BackupHourly != nil {
		task := &Task{
			ID:          TaskBackupHourly,
			Name:        "Hourly Backup",
			Description: "Hourly incremental backup",
			Schedule:    "@hourly",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.BackupHourly,
			Skippable:   true,
		}
		s.registerBuiltinTask(task)
	}

	if handlers.DiskCheck != nil {
		schedule := handlers.DiskCheckSchedule
		if schedule == "" {
			schedule = "@every 5m"
		}
		if err := s.Register(&Task{
			ID:          TaskDiskCheck,
			Name:        "Disk Space Check",
			Description: "Check configured filesystem volumes for low free space",
			Schedule:    schedule,
			TaskType:    TaskTypeLocal,
			Run:         handlers.DiskCheck,
			Skippable:   true,
			Enabled:     true,
		}); err != nil {
			slog.Error("failed to register disk check task", "error", err)
		}
	}

	if handlers.DatabaseCheck != nil {
		schedule := handlers.DatabaseCheckSchedule
		if schedule == "" {
			schedule = "@every 1m"
		}
		if err := s.Register(&Task{
			ID:          TaskDatabaseCheck,
			Name:        "Database Connection Check",
			Description: "Probe database write and read handles for connection notifications",
			Schedule:    schedule,
			TaskType:    TaskTypeLocal,
			Run:         handlers.DatabaseCheck,
			Skippable:   true,
			Enabled:     true,
		}); err != nil {
			slog.Error("failed to register database check task", "error", err)
		}
	}

	// Health Check Self - Every 5 minutes, NOT skippable
	if handlers.HealthcheckSelf != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskHealthcheckSelf,
			Name:        "Self Health Check",
			Description: "Self-health verification",
			Schedule:    "@every 5m",
			TaskType:    TaskTypeLocal,
			Run:         handlers.HealthcheckSelf,
			Skippable:   false,
			RunOnStart:  false,
			Enabled:     true,
		})
	}

	// Tor Health - Every 10 minutes, NOT skippable when Tor installed
	if handlers.TorHealth != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskTorHealth,
			Name:        "Tor Health Check",
			Description: "Check Tor connectivity, restart if needed",
			Schedule:    "@every 10m",
			TaskType:    TaskTypeLocal,
			Run:         handlers.TorHealth,
			Skippable:   false,
			RunOnStart:  true,
			Enabled:     true,
		})
	}

	// I2P Health - Every 10 minutes, registered only while I2P is enabled.
	// The host supplies the handler when configuration or the container default
	// enables I2P.
	if handlers.I2PHealth != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskI2PHealth,
			Name:        "I2P Health Check",
			Description: "Check I2P provider, restart if needed",
			Schedule:    "@every 10m",
			TaskType:    TaskTypeLocal,
			Run:         handlers.I2PHealth,
			Skippable:   false,
			RunOnStart:  true,
			Enabled:     true,
		})
	}

	if handlers.AlertsImmediate != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskAlertsImmediate,
			Name:        "Immediate Search Alerts",
			Description: "Check and deliver immediate search alerts",
			Schedule:    "@every 10m",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.AlertsImmediate,
			Skippable:   false,
			RunOnStart:  true,
			Enabled:     true,
		})
	}

	if handlers.AlertsDaily != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskAlertsDaily,
			Name:        "Daily Search Alerts",
			Description: "Check and deliver daily search alerts",
			Schedule:    "0 8 * * *",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.AlertsDaily,
			Skippable:   false,
			Enabled:     true,
		})
	}

	if handlers.AlertsWeekly != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskAlertsWeekly,
			Name:        "Weekly Search Alerts",
			Description: "Check and deliver weekly search alerts",
			Schedule:    "0 8 * * 1",
			TaskType:    TaskTypeGlobal,
			Run:         handlers.AlertsWeekly,
			Skippable:   false,
			Enabled:     true,
		})
	}

	// Public IP Refresh runs at startup and follows the configured interval.
	if handlers.PublicIPRefresh != nil {
		s.registerBuiltinTask(&Task{
			ID:          TaskPublicIPRefresh,
			Name:        "Public IP Refresh",
			Description: "Detect and cache the server's public addresses",
			Schedule:    "@every 12h",
			TaskType:    TaskTypeLocal,
			Run:         handlers.PublicIPRefresh,
			Skippable:   true,
			RunOnStart:  true,
			Enabled:     true,
		})
	}
}

func (s *Scheduler) registerBuiltinTask(task *Task) {
	if err := s.Register(task); err != nil {
		slog.Error("failed to register built-in scheduler task", "task_id", task.ID, "error", err)
	}
}

// TaskHandlers holds handler functions for built-in tasks
type TaskHandlers struct {
	SSLRenewal            func(ctx context.Context) error
	CookieKeyRotation     func(ctx context.Context) error
	SecurityCleanup       func(ctx context.Context) error
	KeyserverRetry        func(ctx context.Context) error
	GeoIPUpdate           func(ctx context.Context) error
	BlocklistUpdate       func(ctx context.Context) error
	CVEUpdate             func(ctx context.Context) error
	UpdateCheck           func(ctx context.Context) error
	TokenCleanup          func(ctx context.Context) error
	IPBlockCleanup        func(ctx context.Context) error
	LogRotation           func(ctx context.Context) error
	BackupDaily           func(ctx context.Context) error
	BackupHourly          func(ctx context.Context) error
	DiskCheck             func(ctx context.Context) error
	DiskCheckSchedule     string
	DatabaseCheck         func(ctx context.Context) error
	DatabaseCheckSchedule string
	HealthcheckSelf       func(ctx context.Context) error
	TorHealth             func(ctx context.Context) error
	// I2PHealth is supplied only when I2P is enabled.
	I2PHealth       func(ctx context.Context) error
	AlertsImmediate func(ctx context.Context) error
	AlertsDaily     func(ctx context.Context) error
	AlertsWeekly    func(ctx context.Context) error
	// PublicIPRefresh refreshes the cached public IP per AI.md PART 8
	// step 16. Schedule and cadence are hardcoded (startup + every 12h).
	PublicIPRefresh func(ctx context.Context) error
}

// Start starts the scheduler
// Per AI.md PART 18: Scheduler is ALWAYS RUNNING
func (s *Scheduler) StartTaskScheduler() {
	s.mu.Lock()
	if s.running || s.stopping {
		s.mu.Unlock()
		return
	}
	s.running = true
	s.lastHeartbeat.Store(time.Now().UnixNano())
	s.mu.Unlock()

	// Initialize database tables
	if s.databaseReader() != nil {
		s.initDatabase()
	}
	s.recoverAbandonedRuns()

	// Check for missed tasks (catch-up logic)
	s.catchUpMissedTasks()

	// Run tasks marked with RunOnStart
	s.runStartupTasks()

	s.wg.Add(1)
	go s.run()

	slog.Info("Scheduler started", "registered_tasks", s.registeredTaskIDs())
}

func (s *Scheduler) registeredTaskIDs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := make([]string, 0, len(s.tasks))
	for id := range s.tasks {
		ids = append(ids, string(id))
	}
	sort.Strings(ids)
	return ids
}

// run is the main scheduler loop.
// Launched via `go s.run()` at startup with no other goroutine watching it —
// an unrecovered panic here would silently kill the loop (and, since Go
// terminates the whole process on any unrecovered panic, the entire server)
// with no automatic restart. Recover and log instead of crashing.
func (s *Scheduler) run() {
	defer s.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("Scheduler loop panicked - recovered to prevent server crash",
				"panic", r,
				"stack", string(debug.Stack()))
		}
	}()

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopCh:
			return
		case now := <-ticker.C:
			s.lastHeartbeat.Store(now.UnixNano())
			s.checkAndRunTasks(now)
		}
	}
}

// checkAndRunTasks checks and runs due tasks
func (s *Scheduler) checkAndRunTasks(now time.Time) {
	s.mu.Lock()
	type dueTask struct {
		task      *Task
		scheduled time.Time
		nextRun   time.Time
		skipped   bool
	}
	dueTasks := make([]dueTask, 0)
	for _, task := range s.tasks {
		if !task.Enabled || task.NextRun.IsZero() || !now.After(task.NextRun) {
			continue
		}
		if s.stopping {
			continue
		}
		if s.inFlight[task.ID] {
			for now.After(task.NextRun) {
				scheduled := task.NextRun
				task.NextRun = calculateNextRunAfter(task.Schedule, s.timezone, scheduled)
				dueTasks = append(dueTasks, dueTask{task: task, scheduled: scheduled, nextRun: task.NextRun, skipped: true})
			}
			continue
		}
		scheduled := task.NextRun
		task.NextRun = calculateNextRunAfter(task.Schedule, s.timezone, scheduled)
		s.inFlight[task.ID] = true
		s.taskWG.Add(1)
		dueTasks = append(dueTasks, dueTask{task: task, scheduled: scheduled, nextRun: task.NextRun})
	}
	s.mu.Unlock()

	for _, due := range dueTasks {
		if due.skipped {
			s.saveTaskNextRun(due.task.ID, due.nextRun)
			s.recordHistory(due.task, due.scheduled, now, StatusSkipped, "previous run is still running")
			slog.Debug("Task occurrence skipped - previous run is still running", "task", due.task.ID)
			continue
		}
		go s.runTask(due.task, true)
	}
}

// beginTask reserves a task for execution: it rejects a duplicate run while one
// is already in flight, refuses to start new work once shutdown has begun, and
// registers the run with taskWG so StopTaskScheduler can wait for it.
// Every caller that reaches runTask must go through beginTask first.
func (s *Scheduler) beginTask(task *Task) bool {
	select {
	case <-s.ctx.Done():
		return false
	default:
	}

	s.mu.Lock()
	if s.stopping || s.inFlight[task.ID] {
		s.mu.Unlock()
		return false
	}
	s.inFlight[task.ID] = true
	s.taskWG.Add(1)
	s.mu.Unlock()
	return true
}

// runTask runs a single task with DB-level deduplication for global tasks.
// Per AI.md PART 18: Implements exponential backoff retry policy.
//
// Launched by scheduled, startup, and manual entry points, so a panic here is on its own
// goroutine — left unrecovered, Go terminates the entire process regardless
// of which goroutine panicked, taking the whole server down. Recovering here
// keeps a single misbehaving task handler from causing a full outage.
func (s *Scheduler) runTask(task *Task, scheduled bool) {
	// Release the shutdown WaitGroup slot reserved by beginTask.
	defer s.taskWG.Done()

	// Clear the in-flight marker on every exit path (success, failure, lock
	// not acquired, or panic) so the task becomes eligible for pickup again.
	defer func() {
		s.mu.Lock()
		delete(s.inFlight, task.ID)
		s.mu.Unlock()
	}()

	// Per AI.md PART 18 "Task Execution Flow": a triggered task (scheduled or
	// manual) is skipped when it is disabled.
	s.mu.RLock()
	enabled := task.Enabled
	s.mu.RUnlock()
	if !enabled {
		skipStart := time.Now()
		s.mu.Lock()
		task.LastStatus = StatusSkipped
		s.mu.Unlock()

		if s.databaseReader() != nil {
			s.saveTaskState(task)
		}

		s.recordHistory(task, skipStart, time.Now(), StatusSkipped, "task is disabled")
		s.emitAudit(task, StatusSkipped, "task is disabled", 0, skipStart, 0, scheduled)
		slog.Info("Task skipped - disabled", "task", task.ID)
		return
	}

	// execStart is the wall-clock start of this execution; it is the history
	// and audit start timestamp for every exit path, including a panic.
	execStart := time.Now()
	s.mu.RLock()
	metricsStart, metricsEnd := s.taskMetricsStart, s.taskMetricsEnd
	s.mu.RUnlock()
	metricsStarted := false
	metricsStartedAt := time.Time{}
	metricsErr := error(nil)

	defer func() {
		if r := recover(); r != nil {
			metricsErr = fmt.Errorf("task panic: %v", r)
			slog.Error("Task panicked - recovered to prevent server crash",
				"task", task.ID,
				"panic", r,
				"stack", string(debug.Stack()))

			s.mu.Lock()
			if s.shutdownTimedOut {
				s.mu.Unlock()
				return
			}
			task.LastStatus = StatusFailed
			task.LastError = fmt.Sprintf("panic: %v", r)
			task.FailCount++
			notifyFn := s.notifyFunc
			failCount := task.FailCount
			s.mu.Unlock()

			if s.databaseReader() != nil {
				s.saveTaskState(task)
			}

			panicErr := fmt.Sprintf("panic: %v", r)
			s.recordHistory(task, execStart, time.Now(), StatusFailed, panicErr)
			s.emitAudit(task, StatusFailed, panicErr, 1, execStart, time.Since(execStart), scheduled)

			if notifyFn != nil {
				notifyFn(&TaskFailureNotification{
					TaskID:    string(task.ID),
					TaskName:  task.Name,
					Error:     fmt.Sprintf("panic: %v", r),
					Attempts:  1,
					LastRun:   task.LastRun,
					FailCount: failCount,
					Scheduled: scheduled,
				})
			}
		}
		if metricsStarted && metricsEnd != nil {
			metricsEnd(string(task.ID), time.Since(metricsStartedAt), metricsErr)
		}
	}()

	// For global tasks, acquire a DB lock to prevent duplicate concurrent runs.
	if task.TaskType == TaskTypeGlobal && s.databaseReader() != nil {
		if !s.acquireTaskLock(task) {
			// Lock not acquired — either another node is already running the
			// task, or the lock query itself failed (e.g. DB contention).
			// Back off instead of leaving NextRun untouched, which would let
			// the 1s ticker re-select and re-attempt this task on every
			// single tick (see lockRetryCooldown).
			s.mu.Lock()
			task.NextRun = time.Now().Add(lockRetryCooldown)
			s.mu.Unlock()
			return
		}
		defer s.releaseTaskLock(task)
	}
	metricsStartedAt = time.Now()
	if metricsStart != nil {
		metricsStart(string(task.ID))
	}
	metricsStarted = true

	// Get retry settings with defaults
	maxRetries := task.MaxRetries
	if task.RetryDisabled {
		maxRetries = 0
	} else if maxRetries <= 0 {
		maxRetries = DefaultMaxRetries
	}
	retryDelay := task.RetryDelay
	if retryDelay <= 0 {
		retryDelay = DefaultRetryDelay
	}

	// Execute with retry logic
	var lastErr error
	timeout := task.Timeout
	if timeout <= 0 {
		timeout = DefaultTaskTimeout
	}
	runCtx, cancelRun := context.WithTimeout(s.ctx, timeout)
	defer cancelRun()
	for attempt := 0; attempt <= maxRetries; attempt++ {
		s.mu.RLock()
		shutdownTimedOut := s.shutdownTimedOut
		s.mu.RUnlock()
		if shutdownTimedOut {
			return
		}
		if attempt > 0 {
			// Exponential backoff: 5m, 10m, 20m per spec
			backoffDelay := retryDelay * time.Duration(1<<(attempt-1))
			s.mu.Lock()
			// The persisted status vocabulary remains the PART 18 schema value
			// `running`; retry timing is represented by RetryCount/NextRetry.
			task.LastStatus = StatusRunning
			task.RetryCount = attempt
			task.NextRetry = time.Now().Add(backoffDelay)
			s.mu.Unlock()

			if s.databaseReader() != nil {
				s.saveTaskState(task)
			}

			slog.Info("Task retry scheduled", "task", task.ID, "attempt", attempt, "max_retries", maxRetries, "backoff", backoffDelay)

			// Wait for backoff duration or context cancellation
			select {
			case <-runCtx.Done():
				metricsErr = runCtx.Err()
				return
			case <-time.After(backoffDelay):
			}
		}

		// Update task state to running
		s.mu.Lock()
		task.LastRun = time.Now()
		task.LastStatus = StatusRunning
		task.RetryCount = attempt
		task.NextRetry = time.Time{}
		s.mu.Unlock()
		if s.databaseReader() != nil {
			s.saveTaskState(task)
		}

		// Execute task within the shared deadline for this complete run,
		// including retries and their backoff delays.
		attemptStart := time.Now()
		deadline, hasDeadline := runCtx.Deadline()
		lastErr = task.Run(runCtx)
		handlerFinishedAt := time.Now()
		deadlineExceeded := errors.Is(runCtx.Err(), context.DeadlineExceeded) ||
			(hasDeadline && !handlerFinishedAt.Before(deadline))
		if deadlineExceeded {
			lastErr = fmt.Errorf("task exceeded its %s deadline", timeout)
		}
		attemptEnd := time.Now()

		s.mu.RLock()
		shutdownTimedOut = s.shutdownTimedOut
		s.mu.RUnlock()
		if shutdownTimedOut {
			return
		}

		if lastErr == nil {
			// Success - update state and return
			s.mu.Lock()
			task.LastStatus = StatusSuccess
			task.LastError = ""
			task.RetryCount = 0
			task.RunCount++
			s.mu.Unlock()

			if s.databaseReader() != nil {
				s.saveTaskState(task)
			}

			s.recordHistory(task, attemptStart, attemptEnd, StatusSuccess, "")
			s.emitAudit(task, StatusSuccess, "", attempt+1, attemptStart, attemptEnd.Sub(attemptStart), scheduled)

			slog.Debug("Task completed successfully", "task", task.ID)
			return
		}

		slog.Warn("Task attempt failed", "task", task.ID, "attempt", attempt+1, "max_attempts", maxRetries+1, "err", lastErr)
		if deadlineExceeded {
			break
		}
	}

	// All retries exhausted - task failed
	metricsErr = lastErr
	s.mu.Lock()
	task.LastStatus = StatusFailed
	task.LastError = lastErr.Error()
	task.RetryCount = 0
	task.FailCount++
	s.mu.Unlock()

	if s.databaseReader() != nil {
		s.saveTaskState(task)
	}

	s.recordHistory(task, execStart, time.Now(), StatusFailed, lastErr.Error())
	s.emitAudit(task, StatusFailed, lastErr.Error(), maxRetries+1, execStart, time.Since(execStart), scheduled)

	if scheduled && (task.ID == TaskGeoIPUpdate || task.ID == TaskBlocklistUpdate || task.ID == TaskCVEUpdate) {
		slog.Warn("Task failed after all attempts", "task", task.ID, "attempts", maxRetries+1, "err", lastErr)
	} else {
		slog.Error("Task failed after all attempts", "task", task.ID, "attempts", maxRetries+1, "err", lastErr)
	}

	s.mu.RLock()
	notifyFn := s.notifyFunc
	lastRun := task.LastRun
	failCount := task.FailCount
	s.mu.RUnlock()
	if notifyFn != nil {
		notifyFn(&TaskFailureNotification{
			TaskID:    string(task.ID),
			TaskName:  task.Name,
			Error:     lastErr.Error(),
			Attempts:  maxRetries + 1,
			LastRun:   lastRun,
			FailCount: failCount,
			Scheduled: scheduled,
		})
	}

}

// calculateNextRun calculates the next run time from a cron expression or
// @descriptor (handles @every Xm, @hourly, @daily, @weekly, @monthly, and
// standard 5-field cron) using only Go's standard library.
// Per AI.md PART 18: "Use Go's time/ticker — No external cron libraries required."
// On a parse error the scheduler falls back to a 1-hour interval so a bad
// schedule entry never wedges the loop.
//
// Acquires s.mu.RLock for the timezone read. Callers that already hold
// s.mu must use calculateNextRunLocked to avoid a self-deadlock on the
// non-recursive RWMutex.
func (s *Scheduler) calculateNextRun(schedule string) time.Time {
	s.mu.RLock()
	loc := s.timezone
	s.mu.RUnlock()
	return calculateNextRunWithLoc(schedule, loc)
}

// calculateNextRunLocked is the lock-free variant. Caller must already
// hold s.mu (read or write). Used from Register / RegisterBuiltinTasks
// which hold the write lock for the whole insertion.
func (s *Scheduler) calculateNextRunLocked(schedule string) time.Time {
	return calculateNextRunWithLoc(schedule, s.timezone)
}

// parseCronField parses a single cron field and returns a boolean bitmap indexed
// from fieldMin. Supports: * (any), n (single), a-b (range), */n (step), and
// comma-separated combinations of the above.
func parseCronField(field string, fieldMin, fieldMax int) ([]bool, error) {
	size := fieldMax - fieldMin + 1
	result := make([]bool, size)

	for _, part := range strings.Split(field, ",") {
		if part == "*" {
			for i := range result {
				result[i] = true
			}
			return result, nil
		}
		// */step
		if strings.HasPrefix(part, "*/") {
			step, err := strconv.Atoi(part[2:])
			if err != nil || step <= 0 {
				return nil, fmt.Errorf("invalid step %q", part)
			}
			for v := fieldMin; v <= fieldMax; v += step {
				result[v-fieldMin] = true
			}
			continue
		}
		// range: a-b
		if dashIdx := strings.IndexByte(part, '-'); dashIdx >= 0 {
			a, err1 := strconv.Atoi(part[:dashIdx])
			b, err2 := strconv.Atoi(part[dashIdx+1:])
			if err1 != nil || err2 != nil || a > b {
				return nil, fmt.Errorf("invalid range %q", part)
			}
			for v := a; v <= b; v++ {
				if v >= fieldMin && v <= fieldMax {
					result[v-fieldMin] = true
				}
			}
			continue
		}
		// single integer
		v, err := strconv.Atoi(part)
		if err != nil || v < fieldMin || v > fieldMax {
			return nil, fmt.Errorf("invalid value %q (range %d-%d)", part, fieldMin, fieldMax)
		}
		result[v-fieldMin] = true
	}
	return result, nil
}

// calculateNextRunWithLoc computes the next execution time for a cron schedule
// using only Go's standard library — no external cron library.
// Per AI.md PART 18: "Use Go's time/ticker — No external cron libraries required."
// Supports @every <duration>, @hourly, @daily, @weekly, @monthly, and standard
// 5-field cron expressions (minute hour day-of-month month day-of-week).
func calculateNextRunWithLoc(schedule string, loc *time.Location) time.Time {
	return calculateNextRunAfter(schedule, loc, time.Now())
}

func calculateNextRunAfter(schedule string, loc *time.Location, base time.Time) time.Time {
	if loc == nil {
		loc = time.Local
	}
	now := base.In(loc)

	// Handle @every <duration> directly.
	if strings.HasPrefix(schedule, "@every ") {
		d, err := time.ParseDuration(strings.TrimPrefix(schedule, "@every "))
		if err != nil {
			slog.Warn("Invalid @every duration", "schedule", schedule, "err", err)
			return now.Add(time.Hour)
		}
		return now.Add(d)
	}

	// Map @descriptor aliases to standard 5-field cron expressions.
	switch schedule {
	case "@hourly":
		schedule = "0 * * * *"
	case "@daily":
		schedule = "0 0 * * *"
	case "@weekly":
		schedule = "0 0 * * 0"
	case "@monthly":
		schedule = "0 0 1 * *"
	}

	// Parse 5-field cron: minute hour day-of-month month day-of-week
	fields := strings.Fields(schedule)
	if len(fields) != 5 {
		slog.Warn("Invalid cron expression (expected 5 fields)", "schedule", schedule)
		return now.Add(time.Hour)
	}

	// minute 0-59, hour 0-23, dom 1-31, month 1-12, dow 0-6 (0=Sunday)
	minuteBits, minuteErr := parseCronField(fields[0], 0, 59)
	hourBits, hourErr := parseCronField(fields[1], 0, 23)
	dayOfMonthBits, dayOfMonthErr := parseCronField(fields[2], 1, 31)
	monthBits, monthErr := parseCronField(fields[3], 1, 12)
	dayOfWeekBits, dayOfWeekErr := parseCronField(fields[4], 0, 6)

	for _, parseErr := range []error{minuteErr, hourErr, dayOfMonthErr, monthErr, dayOfWeekErr} {
		if parseErr != nil {
			slog.Warn("Invalid cron field", "schedule", schedule, "err", parseErr)
			return now.Add(time.Hour)
		}
	}

	// Walk forward minute by minute from now+1 (max ~1 year = 525600 minutes).
	candidateTime := now.Truncate(time.Minute).Add(time.Minute)
	for range 525600 {
		if candidateTime.Second() == 0 && candidateTime.Nanosecond() == 0 {
			previousTime := candidateTime.Add(-time.Minute)
			if hasMatchingCronMinuteBetween(previousTime, candidateTime, loc, minuteBits, hourBits, dayOfMonthBits, monthBits, dayOfWeekBits) {
				return candidateTime
			}
			if isSecondOccurrence(candidateTime, loc) {
				candidateTime = candidateTime.Add(time.Minute)
				continue
			}
		}
		// Month is 1 through 12.
		month := int(candidateTime.Month())
		// Day is 1 through 31.
		dayOfMonth := candidateTime.Day()
		// Weekday is 0 for Sunday.
		dayOfWeek := int(candidateTime.Weekday())
		// Hour is 0 through 23.
		hour := candidateTime.Hour()
		// Minute is 0 through 59.
		minute := candidateTime.Minute()

		// Skip invalid days-of-month (e.g., Feb 30) — jump to next month.
		if dayOfMonth > 28 {
			lastDay := time.Date(candidateTime.Year(), candidateTime.Month()+1, 0, 0, 0, 0, 0, loc).Day()
			if dayOfMonth > lastDay {
				candidateTime = time.Date(candidateTime.Year(), candidateTime.Month()+1, 1, 0, 0, 0, 0, loc)
				continue
			}
		}

		if monthBits[month-1] && dayOfMonthBits[dayOfMonth-1] && dayOfWeekBits[dayOfWeek] && hourBits[hour] && minuteBits[minute] {
			return candidateTime
		}
		candidateTime = candidateTime.Add(time.Minute)
	}

	slog.Warn("Could not determine next run within 1 year", "schedule", schedule)
	return now.Add(time.Hour)
}

// hasMatchingCronMinuteBetween reports whether a forward timezone transition
// skipped a local wall-clock minute matching the cron expression.
func hasMatchingCronMinuteBetween(previous, current time.Time, loc *time.Location, minuteBits, hourBits, dayOfMonthBits, monthBits, dayOfWeekBits []bool) bool {
	previousWall := time.Date(previous.In(loc).Year(), previous.In(loc).Month(), previous.In(loc).Day(), previous.In(loc).Hour(), previous.In(loc).Minute(), 0, 0, time.UTC)
	currentLocal := current.In(loc)
	currentWall := time.Date(currentLocal.Year(), currentLocal.Month(), currentLocal.Day(), currentLocal.Hour(), currentLocal.Minute(), 0, 0, time.UTC)
	if !currentWall.After(previousWall.Add(time.Minute)) {
		return false
	}
	for wall := previousWall.Add(time.Minute); wall.Before(currentWall); wall = wall.Add(time.Minute) {
		if monthBits[int(wall.Month())-1] && dayOfMonthBits[wall.Day()-1] && dayOfWeekBits[int(wall.Weekday())] && hourBits[wall.Hour()] && minuteBits[wall.Minute()] {
			return true
		}
	}
	return false
}

// isSecondOccurrence identifies minutes in the repeated interval after a
// backward timezone transition; their matching first occurrence already ran.
func isSecondOccurrence(candidate time.Time, loc *time.Location) bool {
	transitionStart, _ := candidate.ZoneBounds()
	if transitionStart.IsZero() {
		return false
	}
	_, previousOffset := transitionStart.Add(-time.Nanosecond).In(loc).Zone()
	_, currentOffset := candidate.In(loc).Zone()
	if previousOffset <= currentOffset {
		return false
	}
	fold := time.Duration(previousOffset-currentOffset) * time.Second
	return !candidate.Before(transitionStart) && candidate.Before(transitionStart.Add(fold))
}

// catchUpMissedTasks runs tasks that were missed during downtime
func (s *Scheduler) catchUpMissedTasks() {
	db := s.databaseReader()
	if db == nil {
		return
	}

	now := time.Now()
	catchUpDeadline := now.Add(-s.catchUpWindow)

	s.mu.RLock()
	missed := make([]*Task, 0)
	for _, task := range s.tasks {
		if !task.Enabled {
			continue
		}

		// Per AI.md PART 18 "Startup Behavior": a task is caught up only when
		// its scheduled run is in the past AND the miss is still inside the
		// catch-up window. A run missed by longer than the window is dropped -
		// the task simply waits for its next scheduled slot.
		if task.NextRun.Before(now) && task.NextRun.After(catchUpDeadline) {
			missed = append(missed, task)
		}
	}
	s.mu.RUnlock()

	// Queue missed tasks in order of their original scheduled time.
	sort.Slice(missed, func(i, j int) bool {
		return missed[i].NextRun.Before(missed[j].NextRun)
	})

	for _, task := range missed {
		if !s.beginTask(task) {
			continue
		}
		missedRun := task.NextRun
		s.mu.Lock()
		task.NextRun = calculateNextRunAfter(task.Schedule, s.timezone, task.NextRun)
		s.mu.Unlock()
		s.saveTaskState(task)
		slog.Info("Catching up missed task", "task", task.ID, "last_run", task.LastRun, "missed_run", missedRun)
		go s.runTask(task, true)
	}
}

// runStartupTasks runs tasks marked with RunOnStart
// Per AI.md PART 18 "Startup Behavior": tasks execute "in order of original scheduled time"
func (s *Scheduler) runStartupTasks() {
	s.mu.RLock()
	startupTasks := make([]*Task, 0)
	for _, task := range s.tasks {
		if task.Enabled && task.RunOnStart {
			startupTasks = append(startupTasks, task)
		}
	}
	s.mu.RUnlock()

	// Run startup tasks sequentially per spec (in order of original scheduled time)
	sort.Slice(startupTasks, func(i, j int) bool {
		return startupTasks[i].NextRun.Before(startupTasks[j].NextRun)
	})

	for _, task := range startupTasks {
		if !s.beginTask(task) {
			continue
		}
		slog.Info("Running startup task", "task", task.ID)
		s.runTask(task, true)
	}
}

// Database operations for persistent state

// initDatabase creates the scheduler_tasks table if not exists
func (s *Scheduler) initDatabase() {
	// Per AI.md PART 10: bulk/DDL operations use 60s context timeout
	initCtx, initCancel := context.WithTimeout(context.Background(), database.TimeoutMigration)
	defer initCancel()

	tasksTable := s.tableName("scheduler_tasks")
	query := fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %s (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			schedule TEXT NOT NULL,
			last_run DATETIME,
			last_status TEXT,
			last_error TEXT,
			next_run DATETIME,
			run_count INTEGER DEFAULT 0,
			fail_count INTEGER DEFAULT 0,
			enabled INTEGER DEFAULT 1,
			retry_count INTEGER DEFAULT 0,
			next_retry DATETIME,
			locked_by TEXT,
			locked_at DATETIME
		)
	`, tasksTable)
	if _, err := s.execSchemaWrite(initCtx, query); err != nil {
		slog.Error("Failed to create tasks table", "err", err)
	}
	if err := s.renameLegacyTaskColumns(initCtx); err != nil {
		slog.Error("Failed to migrate scheduler task column names", "err", err)
	}

	// Idempotent schema updates — add columns missing from older schema versions
	// SQLite silently errors if the column already exists; errors are intentionally ignored
	for _, column := range []struct{ name, definition string }{
		{"name", "TEXT"},
		{"schedule", "TEXT"},
		{"last_status", "TEXT"},
		{"fail_count", "INTEGER DEFAULT 0"},
		{"retry_count", "INTEGER DEFAULT 0"},
		{"next_retry", "DATETIME"},
		{"locked_by", "TEXT"},
		{"locked_at", "DATETIME"},
	} {
		query := "ALTER TABLE " + tasksTable + " ADD COLUMN " + column.name + " " + column.definition
		if _, err := s.execSchemaWrite(initCtx, query); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			slog.Warn("failed to apply scheduler schema update", "column", column.name, "error", err)
		}
	}

	// Execution history per AI.md PART 18 (task detail "RECENT HISTORY" and
	// the `scheduler history <id>` CLI command). Schema matches the
	// scheduler_history schema in src/database/schema.go.
	historyTable := s.tableName("scheduler_history")
	historyQuery := fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %s (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id TEXT NOT NULL,
			started_at INTEGER NOT NULL,
			finished_at INTEGER,
			status TEXT NOT NULL,
			error TEXT,
			duration_ms INTEGER
		)
	`, historyTable)
	if _, err := s.execSchemaWrite(initCtx, historyQuery); err != nil {
		slog.Error("Failed to create scheduler history table", "err", err)
	}

	if err := s.migrateSchedulerHistory(initCtx); err != nil {
		slog.Error("Failed to migrate scheduler history schema", "err", err)
	}
}

func (s *Scheduler) renameLegacyTaskColumns(ctx context.Context) error {
	db := s.databaseReader()
	if db == nil {
		return nil
	}
	table := s.tableName("scheduler_tasks")
	rows, err := database.QueryContext(ctx, db, database.TimeoutMigration, "PRAGMA table_info("+table+")")
	if err != nil {
		return fmt.Errorf("inspect scheduler task columns: %w", err)
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue interface{}
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return errors.Join(fmt.Errorf("scan scheduler task columns: %w", err), rows.Close())
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return errors.Join(fmt.Errorf("read scheduler task columns: %w", err), rows.Close())
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close scheduler task columns: %w", err)
	}
	for _, rename := range [][2]string{{"task_id", "id"}, {"task_name", "name"}} {
		oldName, newName := rename[0], rename[1]
		if columns[oldName] && columns[newName] {
			return fmt.Errorf("%s contains both legacy %s and canonical %s columns", table, oldName, newName)
		}
		if !columns[oldName] {
			continue
		}
		if _, err := s.execSchemaWrite(ctx, "ALTER TABLE "+table+" RENAME COLUMN "+oldName+" TO "+newName); err != nil {
			return fmt.Errorf("rename %s.%s to %s: %w", table, oldName, newName, err)
		}
		columns[newName] = true
		delete(columns, oldName)
	}
	return nil
}

func (s *Scheduler) migrateSchedulerHistory(ctx context.Context) error {
	if s.databaseReader() == nil {
		return nil
	}
	historyTable := s.tableName("scheduler_history")
	columns, err := s.inspectTableColumns(ctx, historyTable)
	if err != nil {
		return err
	}
	if columns["ran_at"] != "" && columns["started_at"] != "" {
		return fmt.Errorf("%s contains both ran_at and started_at columns", historyTable)
	}
	if columns["ran_at"] != "" {
		if _, err := s.execSchemaWrite(ctx, "ALTER TABLE "+historyTable+" RENAME COLUMN ran_at TO started_at"); err != nil {
			return fmt.Errorf("rename %s.ran_at to started_at: %w", historyTable, err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"finished_at", "INTEGER"},
		{"status", "TEXT"},
		{"error", "TEXT"},
		{"duration_ms", "INTEGER"},
	} {
		if columns[column.name] != "" {
			continue
		}
		if _, err := s.execSchemaWrite(ctx, "ALTER TABLE "+historyTable+" ADD COLUMN "+column.name+" "+column.definition); err != nil {
			return fmt.Errorf("add %s.%s: %w", historyTable, column.name, err)
		}
	}
	if columns["success"] != "" {
		if _, err := s.execSchemaWrite(ctx, `UPDATE `+historyTable+` SET status = CASE WHEN success = 1 THEN 'success' ELSE 'failed' END WHERE status IS NULL OR status = ''`); err != nil {
			return fmt.Errorf("backfill scheduler history status: %w", err)
		}
	} else if _, err := s.execSchemaWrite(ctx, `UPDATE `+historyTable+` SET status = CASE WHEN finished_at IS NULL THEN 'running' ELSE 'failed' END WHERE status IS NULL OR status = ''`); err != nil {
		return fmt.Errorf("initialize scheduler history status: %w", err)
	}
	if _, err := s.execSchemaWrite(ctx, `UPDATE `+historyTable+` SET duration_ms = CAST(ROUND((julianday(finished_at) - julianday(started_at)) * 86400000) AS INTEGER) WHERE duration_ms IS NULL AND finished_at IS NOT NULL AND started_at IS NOT NULL`); err != nil {
		return fmt.Errorf("backfill scheduler history duration: %w", err)
	}
	columns, err = s.inspectTableColumns(ctx, historyTable)
	if err != nil {
		return err
	}
	s.historyTextID = !strings.Contains(strings.ToUpper(columns["id"]), "INT")
	s.historySuccessColumn = columns["success"] != ""
	for _, index := range []string{
		"CREATE INDEX IF NOT EXISTS " + s.tableName("idx_scheduler_history_task") + " ON " + historyTable + "(task_id)",
		"CREATE INDEX IF NOT EXISTS " + s.tableName("idx_scheduler_history_started") + " ON " + historyTable + "(started_at)",
	} {
		if _, err := s.execSchemaWrite(ctx, index); err != nil {
			return fmt.Errorf("create scheduler history index: %w", err)
		}
	}
	return nil
}

func (s *Scheduler) inspectTableColumns(ctx context.Context, table string) (map[string]string, error) {
	rows, err := database.QueryContext(ctx, s.databaseReader(), database.TimeoutMigration, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, fmt.Errorf("inspect %s columns: %w", table, err)
	}
	columns := make(map[string]string)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue interface{}
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, errors.Join(fmt.Errorf("scan %s columns: %w", table, err), rows.Close())
		}
		columns[name] = columnType
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Join(fmt.Errorf("read %s columns: %w", table, err), rows.Close())
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close %s columns: %w", table, err)
	}
	return columns, nil
}

// loadTaskState loads persisted state for a task
func (s *Scheduler) loadTaskState(task *Task) {
	query := `SELECT last_run, last_status, last_error, next_run, run_count, fail_count, enabled, retry_count, next_retry
		FROM ` + s.tableName("scheduler_tasks") + ` WHERE id = ?`

	var lastRun, nextRun, nextRetry sql.NullTime
	var lastStatus, lastError sql.NullString
	var runCount, failCount int64
	var retryCount int
	var enabled bool

	// Per AI.md PART 10: SELECT queries must use context with 5s timeout
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := database.QueryRowContext(ctx, s.databaseReader(), database.TimeoutSimpleQuery, query, string(task.ID)).Scan(
		&lastRun, &lastStatus, &lastError, &nextRun, &runCount, &failCount, &enabled, &retryCount, &nextRetry,
	)

	if err == sql.ErrNoRows {
		// New task, insert initial state
		s.saveTaskStateLocked(task)
		return
	}

	if err != nil {
		slog.Warn("Failed to load task state", "task", task.ID, "err", err)
		return
	}

	// Only restore enabled state for skippable tasks
	if task.Skippable {
		task.Enabled = enabled
	}

	if lastRun.Valid {
		task.LastRun = lastRun.Time
	}
	if lastStatus.Valid {
		task.LastStatus = TaskStatus(lastStatus.String)
	}
	if lastError.Valid {
		task.LastError = lastError.String
	}
	if nextRun.Valid && nextRun.Time.After(time.Now()) {
		task.NextRun = nextRun.Time
	}
	if nextRetry.Valid {
		task.NextRetry = nextRetry.Time
	}
	task.RunCount = runCount
	task.FailCount = failCount
	task.RetryCount = retryCount
}

func (s *Scheduler) recoverAbandonedRuns() {
	db := s.databaseReader()
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rows, err := db.QueryContext(ctx, `SELECT id, last_status, locked_by, CAST(locked_at AS VARCHAR), locked_at FROM `+s.tableName("scheduler_tasks"))
	if err != nil {
		cancel()
		slog.Warn("could not inspect scheduler task states during recovery", "error", err)
		return
	}
	type recoveredState struct {
		id           string
		status       sql.NullString
		lockedBy     sql.NullString
		lockedAtText sql.NullString
		lockedAtTime sql.NullTime
	}
	states := make([]recoveredState, 0)
	for rows.Next() {
		var state recoveredState
		if err := rows.Scan(&state.id, &state.status, &state.lockedBy, &state.lockedAtText, &state.lockedAtTime); err != nil {
			_ = rows.Close()
			cancel()
			slog.Warn("could not read scheduler task state during recovery", "error", err)
			return
		}
		states = append(states, state)
	}
	rowsErr := rows.Err()
	if err := rows.Close(); err != nil && rowsErr == nil {
		rowsErr = err
	}
	cancel()
	if rowsErr != nil {
		slog.Warn("could not finish reading scheduler task states during recovery", "error", rowsErr)
		return
	}
	for _, state := range states {
		if !state.status.Valid || isKnownTaskStatus(TaskStatus(state.status.String)) && TaskStatus(state.status.String) != StatusRunning {
			continue
		}
		s.mu.RLock()
		task := s.tasks[TaskID(state.id)]
		s.mu.RUnlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if !s.previousRunIsAbandoned(task, state.lockedBy, state.lockedAtTime) {
			cancel()
			continue
		}
		now := time.Now()
		var lockedBy any
		var lockedAt any
		if state.lockedBy.Valid {
			lockedBy = state.lockedBy.String
		}
		if state.lockedAtText.Valid {
			lockedAt = state.lockedAtText.String
		}
		result, updateErr := s.execWrite(ctx,
			`UPDATE `+s.tableName("scheduler_tasks")+` SET last_status = ?, next_run = ?, locked_by = NULL, locked_at = NULL WHERE id = ? AND last_status = ? AND ((locked_by = ?) OR (locked_by IS NULL AND ? IS NULL)) AND ((CAST(locked_at AS VARCHAR) = ?) OR (locked_at IS NULL AND ? IS NULL))`,
			string(StatusInterrupted), now, state.id, state.status.String, lockedBy, lockedBy, lockedAt, lockedAt)
		cancel()
		if updateErr != nil {
			slog.Warn("could not normalize scheduler task state", "task", state.id, "error", updateErr)
			continue
		}
		changed, changedErr := result.RowsAffected()
		if changedErr != nil || changed != 1 {
			continue
		}
		if task != nil {
			s.mu.Lock()
			task.LastStatus = StatusInterrupted
			task.NextRun = now
			task.LockedBy = ""
			task.LockedAt = time.Time{}
			s.mu.Unlock()
		}
		slog.Warn("Scheduler task state normalized to interrupted for retry", "task", state.id, "previous_status", state.status.String)
	}
}

func isKnownTaskStatus(status TaskStatus) bool {
	switch status {
	case StatusSuccess, StatusFailed, StatusRunning, StatusSkipped, StatusInterrupted:
		return true
	default:
		return false
	}
}

func (s *Scheduler) previousRunIsAbandoned(task *Task, lockedBy sql.NullString, lockedAt sql.NullTime) bool {
	if !lockedBy.Valid || strings.TrimSpace(lockedBy.String) == "" || lockedBy.String == s.nodeID {
		return true
	}
	if strings.HasPrefix(lockedBy.String, "cli:") {
		pid, err := strconv.Atoi(strings.TrimPrefix(lockedBy.String, "cli:"))
		if err != nil || pid <= 0 || !processExists(pid) {
			return true
		}
	}
	if !lockedAt.Valid {
		return false
	}
	return time.Since(lockedAt.Time) > schedulerLockLease(task)
}

func schedulerLockLease(task *Task) time.Duration {
	timeout := DefaultTaskTimeout
	if task != nil && task.Timeout > 0 {
		timeout = task.Timeout
	}
	lease := 2 * timeout
	if lease < 10*time.Minute {
		lease = 10 * time.Minute
	}
	return lease
}

// saveTaskState snapshots task state under the scheduler lock before writing it.
func (s *Scheduler) saveTaskState(task *Task) {
	s.mu.RLock()
	snapshot := *task
	s.mu.RUnlock()
	s.saveTaskStateSnapshot(snapshot)
}

// saveTaskStateLocked snapshots task state when the caller already holds s.mu.
func (s *Scheduler) saveTaskStateLocked(task *Task) {
	s.saveTaskStateSnapshot(*task)
}

// saveTaskNextRun updates only the next scheduled time, avoiding a stale task
// snapshot overwriting state while the previous run is still active.
func (s *Scheduler) saveTaskNextRun(id TaskID, nextRun time.Time) {
	if s.databaseReader() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutWrite)
	defer cancel()
	query := `UPDATE ` + s.tableName("scheduler_tasks") + ` SET next_run = ? WHERE id = ?`
	if _, err := s.execWrite(ctx, query, nextRun, string(id)); err != nil {
		slog.Error("Failed to save next scheduler occurrence", "task", id, "err", err)
	}
}

func (s *Scheduler) saveTaskStateSnapshot(task Task) {
	query := `INSERT INTO ` + s.tableName("scheduler_tasks") + `
		(id, name, schedule, last_run, last_status, last_error, next_run, run_count, fail_count, enabled, retry_count, next_retry)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		name = excluded.name, schedule = excluded.schedule, last_run = excluded.last_run,
		last_status = excluded.last_status, last_error = excluded.last_error,
		next_run = excluded.next_run, run_count = excluded.run_count,
		fail_count = excluded.fail_count, enabled = excluded.enabled,
		retry_count = excluded.retry_count, next_retry = excluded.next_retry`

	// Handle zero time for next_retry
	var nextRetry interface{}
	if task.NextRetry.IsZero() {
		nextRetry = nil
	} else {
		nextRetry = task.NextRetry
	}

	// Per AI.md PART 10: INSERT/UPDATE queries must use context with 10s timeout
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer saveCancel()
	_, err := s.execWrite(saveCtx, query,
		string(task.ID),
		task.Name,
		task.Schedule,
		task.LastRun,
		string(task.LastStatus),
		task.LastError,
		task.NextRun,
		task.RunCount,
		task.FailCount,
		task.Enabled,
		task.RetryCount,
		nextRetry,
	)
	if err != nil {
		slog.Error("Failed to save task state", "task", task.ID, "err", err)
	}
}

// newHistoryID supplies a key only for installations whose legacy history table
// has a TEXT primary key. New databases use an integer autoincrement key.
func newHistoryID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		// A failed CSPRNG read must not lose the history record; fall back to
		// a timestamp-derived id, which is still unique per task execution.
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf)
}

// recordHistory persists one execution record and prunes older rows for the
// same task. Per AI.md PART 18 the CLI exposes this as
// `{project_name} --maintenance scheduler history <id>` and the task detail view's
// "RECENT HISTORY" section.
func (s *Scheduler) recordHistory(task *Task, startedAt, finishedAt time.Time, status TaskStatus, errMsg string) {
	if s.databaseReader() == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var finishedAtValue, durationValue any
	if !finishedAt.IsZero() {
		finishedAtValue = finishedAt.Unix()
		durationValue = finishedAt.Sub(startedAt).Milliseconds()
	}
	historyTable := s.tableName("scheduler_history")
	insert := `INSERT INTO ` + historyTable + ` (task_id, started_at, finished_at, status, error, duration_ms)
		VALUES (?, ?, ?, ?, ?, ?)`
	args := []any{string(task.ID), startedAt.Unix(), finishedAtValue, string(status), errMsg, durationValue}
	if s.historyTextID {
		if s.historySuccessColumn {
			insert = `INSERT INTO ` + historyTable + ` (id, task_id, started_at, finished_at, success, status, error, duration_ms)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
			args = []any{newHistoryID(), string(task.ID), startedAt.Unix(), finishedAtValue, status == StatusSuccess, string(status), errMsg, durationValue}
		} else {
			insert = `INSERT INTO ` + historyTable + ` (id, task_id, started_at, finished_at, status, error, duration_ms)
				VALUES (?, ?, ?, ?, ?, ?, ?)`
			args = append([]any{newHistoryID()}, args...)
		}
	} else if s.historySuccessColumn {
		insert = `INSERT INTO ` + historyTable + ` (task_id, started_at, finished_at, success, status, error, duration_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)`
		args = []any{string(task.ID), startedAt.Unix(), finishedAtValue, status == StatusSuccess, string(status), errMsg, durationValue}
	}
	if _, err := s.execWrite(ctx, insert, args...); err != nil {
		slog.Error("Failed to record task history", "task", task.ID, "err", err)
		return
	}

	prune := `DELETE FROM ` + historyTable + ` WHERE task_id = ? AND id NOT IN (
		SELECT id FROM ` + historyTable + ` WHERE task_id = ? ORDER BY started_at DESC LIMIT ?)`
	if _, err := s.execWrite(ctx, prune, string(task.ID), string(task.ID), historyRetainPerTask); err != nil {
		slog.Warn("Failed to prune task history", "task", task.ID, "err", err)
	}
}

// GetHistory returns the most recent execution records for a task, newest
// first. Per AI.md PART 18 CLI Commands: `scheduler history <id>`.
func (s *Scheduler) GetHistory(id TaskID, limit int) ([]*TaskHistoryEntry, error) {
	db := s.databaseReader()
	if db == nil {
		return nil, fmt.Errorf("scheduler history requires a database")
	}
	if limit <= 0 || limit > historyRetainPerTask {
		limit = historyRetainPerTask
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := `SELECT started_at, finished_at, status, error, duration_ms
		FROM ` + s.tableName("scheduler_history") + ` WHERE task_id = ? ORDER BY started_at DESC LIMIT ?`

	rows, err := database.QueryContext(ctx, db, database.TimeoutSimpleQuery, query, string(id), limit)
	if err != nil {
		return nil, fmt.Errorf("query task history: %w", err)
	}
	defer closeutil.Close(rows)

	entries := make([]*TaskHistoryEntry, 0, limit)
	for rows.Next() {
		var startedValue, finishedValue any
		var errMsg, status sql.NullString
		var duration sql.NullInt64

		if err := rows.Scan(&startedValue, &finishedValue, &status, &errMsg, &duration); err != nil {
			return nil, fmt.Errorf("scan task history: %w", err)
		}
		startedAt, err := historyTimestamp(startedValue)
		if err != nil {
			return nil, fmt.Errorf("parse task history start time: %w", err)
		}

		entry := &TaskHistoryEntry{
			TaskID:    string(id),
			StartedAt: startedAt,
			Success:   status.String == string(StatusSuccess),
			Status:    status.String,
			Error:     errMsg.String,
		}
		if finishedValue != nil {
			entry.FinishedAt, err = historyTimestamp(finishedValue)
			if err != nil {
				return nil, fmt.Errorf("parse task history finish time: %w", err)
			}
			if duration.Valid {
				entry.Duration = time.Duration(duration.Int64) * time.Millisecond
			} else {
				entry.Duration = entry.FinishedAt.Sub(startedAt)
			}
		}
		if entry.Status == "" {
			entry.Status = string(StatusRunning)
		}
		entries = append(entries, entry)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read task history: %w", err)
	}

	return entries, nil
}

func historyTimestamp(value any) (time.Time, error) {
	switch timestamp := value.(type) {
	case int64:
		return time.Unix(timestamp, 0), nil
	case int:
		return time.Unix(int64(timestamp), 0), nil
	case float64:
		return time.Unix(int64(timestamp), 0), nil
	case time.Time:
		return timestamp, nil
	case []byte:
		return parseHistoryTimestamp(string(timestamp))
	case string:
		return parseHistoryTimestamp(timestamp)
	default:
		return time.Time{}, fmt.Errorf("unsupported stored timestamp type %T", value)
	}
}

func parseHistoryTimestamp(value string) (time.Time, error) {
	if unixSeconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Unix(unixSeconds, 0), nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized stored timestamp %q", value)
}

// emitAudit hands a completed execution to the audit callback.
// Per AI.md PART 18 Implementation Requirements: all task executions are
// logged to the audit log.
func (s *Scheduler) emitAudit(task *Task, status TaskStatus, errMsg string, attempts int, startedAt time.Time, duration time.Duration, scheduled bool) {
	s.mu.RLock()
	auditFn := s.auditFunc
	s.mu.RUnlock()

	if auditFn == nil {
		return
	}

	auditFn(&TaskExecution{
		TaskID:    string(task.ID),
		TaskName:  task.Name,
		Status:    status,
		Error:     errMsg,
		Attempts:  attempts,
		StartedAt: startedAt,
		Duration:  duration,
		Scheduled: scheduled,
	})
}

// acquireTaskLock attempts to acquire a distributed lock for a task
func (s *Scheduler) acquireTaskLock(task *Task) bool {
	lockTimeout := schedulerLockLease(task)
	now := time.Now()

	// Try to acquire lock or take over expired lock
	query := `UPDATE ` + s.tableName("scheduler_tasks") + `
		SET locked_by = ?, locked_at = ?
		WHERE id = ? AND (locked_by IS NULL OR locked_by = ? OR locked_at < ?)`

	// Per AI.md PART 10: UPDATE queries must use context with 10s timeout
	lockCtx, lockCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer lockCancel()
	result, err := s.execWrite(lockCtx, query, s.nodeID, now, string(task.ID), s.nodeID, now.Add(-lockTimeout))
	if err != nil {
		slog.Warn("Failed to acquire lock", "task", task.ID, "err", err)
		return false
	}

	rows, err := result.RowsAffected()
	if err != nil {
		slog.Warn("Failed to inspect task lock update", "task", task.ID, "err", err)
		return false
	}
	return rows > 0
}

// releaseTaskLock releases the distributed lock for a task
func (s *Scheduler) releaseTaskLock(task *Task) {
	query := `UPDATE ` + s.tableName("scheduler_tasks") + ` SET locked_by = NULL, locked_at = NULL WHERE id = ? AND locked_by = ?`
	// Per AI.md PART 10: UPDATE queries must use context with 10s timeout
	relCtx, relCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer relCancel()
	if _, err := s.execWrite(relCtx, query, string(task.ID), s.nodeID); err != nil {
		slog.Warn("failed to release scheduler task lock", "task_id", task.ID, "error", err)
	}
}

// Enable enables a task
func (s *Scheduler) Enable(id TaskID) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	task, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}

	if !task.Skippable {
		return fmt.Errorf("task %s cannot be enabled/disabled", id)
	}

	task.Enabled = true
	// Already holding s.mu (write) — use the lock-free variant to avoid
	// self-deadlock on the non-recursive RWMutex.
	task.NextRun = s.calculateNextRunLocked(task.Schedule)

	if s.databaseReader() != nil {
		s.saveTaskStateLocked(task)
	}

	return nil
}

// Disable disables a task
func (s *Scheduler) Disable(id TaskID) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	task, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}

	if !task.Skippable {
		return fmt.Errorf("task %s cannot be disabled - it is required", id)
	}

	task.Enabled = false

	if s.databaseReader() != nil {
		s.saveTaskStateLocked(task)
	}

	return nil
}

// RunNow runs a task immediately
func (s *Scheduler) RunNow(id TaskID) error {
	s.mu.RLock()
	task, ok := s.tasks[id]
	s.mu.RUnlock()

	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}

	// Per AI.md PART 18 "Shutdown Behavior": no new task executions are
	// accepted once shutdown has started. beginTask also rejects a manual run
	// while the same task is already executing.
	if !s.beginTask(task) {
		return fmt.Errorf("task %s is already running or the scheduler is shutting down", id)
	}

	go s.runTask(task, false)
	return nil
}

// RunNowAndWait executes one task in the caller's process and waits for its
// state and history to be persisted. It shares beginTask and the database lock
// protocol with scheduled executions, so it cannot overlap a live run.
func (s *Scheduler) RunNowAndWait(id TaskID) error {
	s.mu.RLock()
	task, ok := s.tasks[id]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}
	if !s.beginTask(task) {
		return fmt.Errorf("task %s is already running or the scheduler is shutting down", id)
	}
	s.runTask(task, false)

	s.mu.RLock()
	status, lastError := task.LastStatus, task.LastError
	s.mu.RUnlock()
	if status == StatusFailed {
		if lastError == "" {
			return fmt.Errorf("task %s failed", id)
		}
		return fmt.Errorf("task %s failed: %s", id, lastError)
	}
	if status == StatusSkipped {
		return fmt.Errorf("task %s was skipped", id)
	}
	return nil
}

// Stop stops the scheduler
func (s *Scheduler) StopTaskScheduler() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	s.running = false
	s.stopping = true
	close(s.stopCh)
	s.mu.Unlock()

	// Stop accepting new task executions, then let active tasks finish within
	// the shutdown grace period before cancelling their contexts.
	s.wg.Wait()

	// Per AI.md PART 18 "Shutdown Behavior": wait for running tasks to
	// complete, for at most 30 seconds. The waiter goroutine always finishes
	// once the last task returns, whether or not the timeout fired first.
	drained := make(chan struct{})
	go func() {
		s.taskWG.Wait()
		close(drained)
	}()

	select {
	case <-drained:
		slog.Info("Scheduler tasks completed before shutdown deadline")
		s.cancel()
	case <-time.After(shutdownGracePeriod):
		slog.Warn("Scheduler shutdown timeout - forcing lock release", "grace_period", shutdownGracePeriod)
		s.cancel()
		s.markInterruptedTasks()
	}

	// Release all locks held by this node (force release on the timeout path)
	// and persist final task state.
	s.forceReleaseLocks()
	s.saveAllTaskState()

	slog.Info("Scheduler stopped")
}

// Close releases the scheduler context for a local CLI instance that never
// started the recurring dispatch loop.
func (s *Scheduler) Close() {
	if s == nil {
		return
	}
	s.mu.RLock()
	running := s.running
	s.mu.RUnlock()
	if running {
		s.StopTaskScheduler()
		return
	}
	s.mu.Lock()
	if !s.stopping {
		s.stopping = true
		close(s.stopCh)
	}
	s.mu.Unlock()
	s.cancel()
	s.taskWG.Wait()
}

// markInterruptedTasks flags tasks still executing at the shutdown deadline so
// they are retried on the next start.
// Per AI.md PART 18 "Shutdown Behavior": "Mark interrupted tasks for retry on
// next start."
func (s *Scheduler) markInterruptedTasks() {
	s.mu.Lock()
	s.shutdownTimedOut = true
	interrupted := make([]*Task, 0)
	for _, task := range s.tasks {
		if s.inFlight[task.ID] {
			task.LastStatus = StatusInterrupted
			// Due immediately on the next start so the catch-up pass picks it up.
			task.NextRun = time.Now()
			interrupted = append(interrupted, task)
		}
	}
	s.mu.Unlock()

	for _, task := range interrupted {
		slog.Warn("Task interrupted by shutdown - marked for retry on next start", "task", task.ID)
	}
}

// forceReleaseLocks clears every scheduler lock held by this node.
// Per AI.md PART 18 "Shutdown Behavior": release all locks (force release when
// the grace period expires).
func (s *Scheduler) forceReleaseLocks() {
	if s.databaseReader() == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	query := `UPDATE ` + s.tableName("scheduler_tasks") + ` SET locked_by = NULL, locked_at = NULL WHERE locked_by = ?`
	if _, err := s.execWrite(ctx, query, s.nodeID); err != nil {
		slog.Error("Failed to release scheduler locks on shutdown", "err", err)
	}
}

// saveAllTaskState persists every task's state at shutdown.
// Per AI.md PART 18 "Shutdown Behavior": "Save scheduler state to database."
func (s *Scheduler) saveAllTaskState() {
	if s.databaseReader() == nil {
		return
	}

	s.mu.RLock()
	tasks := make([]*Task, 0, len(s.tasks))
	for _, task := range s.tasks {
		tasks = append(tasks, task)
	}
	s.mu.RUnlock()

	for _, task := range tasks {
		s.saveTaskState(task)
	}
}

// IsRunning returns whether the scheduler is running
func (s *Scheduler) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// Healthy reports whether the scheduler heartbeat is newer than twice the
// shortest interval among enabled tasks.
func (s *Scheduler) Healthy(now time.Time) bool {
	if s == nil || !s.IsRunning() {
		return false
	}
	heartbeat := s.lastHeartbeat.Load()
	if heartbeat == 0 {
		return false
	}
	s.mu.RLock()
	loc := s.timezone
	schedules := make([]string, 0, len(s.tasks))
	for _, task := range s.tasks {
		if task.Enabled {
			schedules = append(schedules, task.Schedule)
		}
	}
	s.mu.RUnlock()
	shortest := time.Duration(0)
	for _, schedule := range schedules {
		interval, known := fixedScheduleInterval(schedule)
		if !known {
			continue
		}
		if interval > 0 && (shortest == 0 || interval < shortest) {
			shortest = interval
		}
	}
	if shortest == 0 || shortest > time.Minute {
		for _, schedule := range schedules {
			if _, known := fixedScheduleInterval(schedule); known {
				continue
			}
			first := calculateNextRunAfter(schedule, loc, now)
			second := calculateNextRunAfter(schedule, loc, first)
			interval := second.Sub(first)
			if interval > 0 && (shortest == 0 || interval < shortest) {
				shortest = interval
			}
		}
	}
	if shortest <= 0 {
		return false
	}
	last := time.Unix(0, heartbeat)
	return !last.After(now) && now.Sub(last) <= 2*shortest
}

func fixedScheduleInterval(schedule string) (time.Duration, bool) {
	if strings.HasPrefix(schedule, "@every ") {
		interval, err := time.ParseDuration(strings.TrimPrefix(schedule, "@every "))
		return interval, err == nil
	}
	return 0, false
}

// GetTasks returns all registered tasks
func (s *Scheduler) GetTasks() []*TaskInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	tasks := make([]*TaskInfo, 0, len(s.tasks))
	for _, task := range s.tasks {
		maxRetries := task.MaxRetries
		if maxRetries <= 0 {
			maxRetries = DefaultMaxRetries
		}
		tasks = append(tasks, &TaskInfo{
			ID:          string(task.ID),
			Name:        task.Name,
			Description: task.Description,
			Schedule:    task.Schedule,
			TaskType:    string(task.TaskType),
			LastRun:     task.LastRun,
			LastStatus:  string(task.LastStatus),
			LastError:   task.LastError,
			NextRun:     task.NextRun,
			RunCount:    task.RunCount,
			FailCount:   task.FailCount,
			Enabled:     task.Enabled,
			Skippable:   task.Skippable,
			RetryCount:  task.RetryCount,
			NextRetry:   task.NextRetry,
			MaxRetries:  maxRetries,
		})
	}
	return tasks
}

// Status returns the current status of all registered tasks.
// Used by the debug /scheduler endpoint per AI.md PART 6.
func (s *Scheduler) Status() []*TaskInfo {
	return s.GetTasks()
}

// GetTask returns a specific task
func (s *Scheduler) GetTask(id TaskID) (*TaskInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	task, ok := s.tasks[id]
	if !ok {
		return nil, fmt.Errorf("task not found: %s", id)
	}

	maxRetries := task.MaxRetries
	if maxRetries <= 0 {
		maxRetries = DefaultMaxRetries
	}

	return &TaskInfo{
		ID:          string(task.ID),
		Name:        task.Name,
		Description: task.Description,
		Schedule:    task.Schedule,
		TaskType:    string(task.TaskType),
		LastRun:     task.LastRun,
		LastStatus:  string(task.LastStatus),
		LastError:   task.LastError,
		NextRun:     task.NextRun,
		RunCount:    task.RunCount,
		FailCount:   task.FailCount,
		Enabled:     task.Enabled,
		Skippable:   task.Skippable,
		RetryCount:  task.RetryCount,
		NextRetry:   task.NextRetry,
		MaxRetries:  maxRetries,
	}, nil
}

// TaskInfo represents task information for API/UI
type TaskInfo struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Schedule    string    `json:"schedule"`
	TaskType    string    `json:"task_type"`
	LastRun     time.Time `json:"last_run"`
	LastStatus  string    `json:"last_status"`
	LastError   string    `json:"last_error,omitempty"`
	NextRun     time.Time `json:"next_run"`
	RunCount    int64     `json:"run_count"`
	FailCount   int64     `json:"fail_count"`
	Enabled     bool      `json:"enabled"`
	Skippable   bool      `json:"skippable"`

	// Retry state per AI.md PART 18
	RetryCount int       `json:"retry_count"`
	NextRetry  time.Time `json:"next_retry,omitempty"`
	MaxRetries int       `json:"max_retries"`
}
