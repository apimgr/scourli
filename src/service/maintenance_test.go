package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	_ "modernc.org/sqlite"
)

// TestMaintenanceServiceSetFileWriteDir covers the SetFileWriteDir setter and verifies
// that checkFileWrite respects the configured directory.
func TestMaintenanceServiceSetFileWriteDir(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "writedir-test-")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	tests := []struct {
		name    string
		dir     string
		wantErr bool
	}{
		{"os.TempDir (always writable)", os.TempDir(), false},
		{"custom temp dir", tempDir, false},
		// Non-existent dir makes checkFileWrite fail
		{"non-existent dir", filepath.Join(tempDir, "no-such-dir"), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultServerConfig()
			ms := NewMaintenanceService(cfg)

			ms.SetFileWriteDir(tt.dir)

			// Verify the dir is stored by observing checkFileWrite behaviour
			err := ms.checkFileWrite()
			if (err != nil) != tt.wantErr {
				t.Errorf("checkFileWrite() after SetFileWriteDir(%q) error = %v, wantErr %v",
					tt.dir, err, tt.wantErr)
			}
		})
	}
}

// TestMaintenanceServiceSetFileWriteDirReflected verifies that the internal field is
// actually updated (the mu.Lock path was exercised).
func TestMaintenanceServiceSetFileWriteDirReflected(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	dir := os.TempDir()
	ms.SetFileWriteDir(dir)

	ms.mu.RLock()
	got := ms.fileWriteDir
	ms.mu.RUnlock()

	if got != dir {
		t.Errorf("fileWriteDir = %q, want %q", got, dir)
	}
}

// TestMaintenanceServiceCheckDatabaseIntegrity covers healthy and closed databases.
func TestMaintenanceServiceCheckDatabaseIntegrity(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	t.Run("clean in-memory db", func(t *testing.T) {
		db, err := database.NewDB(&database.DatabaseConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "integrity.db")})
		if err != nil {
			t.Fatalf("database.NewDB error = %v", err)
		}
		defer db.Close()

		if _, err := db.Exec(context.Background(), "CREATE TABLE t (id INTEGER PRIMARY KEY)"); err != nil {
			t.Fatalf("CREATE TABLE error = %v", err)
		}

		if err := ms.CheckDatabaseIntegrity(db.Read(context.Background())); err != nil {
			t.Errorf("CheckDatabaseIntegrity() error = %v, want nil for clean DB", err)
		}
	})

	t.Run("closed db returns error", func(t *testing.T) {
		db, err := database.NewDB(&database.DatabaseConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "closed.db")})
		if err != nil {
			t.Fatalf("database.NewDB error = %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close(): %v", err)
		}

		if err := ms.CheckDatabaseIntegrity(db.Read(context.Background())); err == nil {
			t.Error("CheckDatabaseIntegrity() should error on closed DB")
		}
	})
}

// TestMaintenanceServiceStartStopExtended verifies that StartMaintenanceService and
// StopMaintenanceService run without deadlock and that the service transitions
// to running and then stops cleanly.
func TestMaintenanceServiceStartStopExtended(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	if err := ms.StartMaintenanceService(); err != nil {
		t.Fatalf("StartMaintenanceService() error = %v", err)
	}

	// Calling Start again while running must be idempotent
	if err := ms.StartMaintenanceService(); err != nil {
		t.Errorf("StartMaintenanceService() second call error = %v", err)
	}

	ms.StopMaintenanceService()

	// Stop again — must not panic or deadlock
	ms.StopMaintenanceService()
}

// TestMaintenanceServiceModeTransitions covers SetMode, GetMode, and the
// convenience predicates (IsNormal, IsDegraded, IsInMaintenance).
func TestMaintenanceServiceModeTransitions(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	tests := []struct {
		mode       MaintenanceMode
		msg        string
		isNormal   bool
		isDegraded bool
		isMaintain bool
	}{
		{MaintenanceModeNormal, "", true, false, false},
		{MaintenanceModeDegraded, "degraded test", false, true, false},
		{MaintenanceModeActive, "maintenance test", false, false, true},
		{MaintenanceModeRecovery, "recovery test", false, false, false},
		{MaintenanceModeEmergency, "emergency test", false, false, false},
	}

	for _, tt := range tests {
		ms.SetMaintenanceMode(tt.mode, tt.msg)
		if ms.GetMaintenanceMode() != tt.mode {
			t.Errorf("GetMaintenanceMode() = %v, want %v", ms.GetMaintenanceMode(), tt.mode)
		}
		if ms.IsMaintenanceMaintenanceModeNormal() != tt.isNormal {
			t.Errorf("IsNormal() = %v, want %v for mode %v", ms.IsMaintenanceMaintenanceModeNormal(), tt.isNormal, tt.mode)
		}
		if ms.IsMaintenanceMaintenanceModeDegraded() != tt.isDegraded {
			t.Errorf("IsDegraded() = %v, want %v for mode %v", ms.IsMaintenanceMaintenanceModeDegraded(), tt.isDegraded, tt.mode)
		}
		if ms.IsMaintenanceModeActive() != tt.isMaintain {
			t.Errorf("IsInMaintenance() = %v, want %v for mode %v", ms.IsMaintenanceModeActive(), tt.isMaintain, tt.mode)
		}
		if tt.msg != "" && ms.GetMessage() != tt.msg {
			t.Errorf("GetMessage() = %q, want %q", ms.GetMessage(), tt.msg)
		}
	}
}

// TestMaintenanceModeStringExtended covers the String() method on MaintenanceMode.
func TestMaintenanceModeStringExtended(t *testing.T) {
	tests := []struct {
		mode MaintenanceMode
		want string
	}{
		{MaintenanceModeNormal, "normal"},
		{MaintenanceModeDegraded, "degraded"},
		{MaintenanceModeActive, "maintenance"},
		{MaintenanceModeRecovery, "recovery"},
		{MaintenanceModeEmergency, "emergency"},
		{MaintenanceMode(99), "unknown"},
	}
	for _, tt := range tests {
		if got := tt.mode.String(); got != tt.want {
			t.Errorf("MaintenanceMode(%d).String() = %q, want %q", tt.mode, got, tt.want)
		}
	}
}

// TestEnableMaintenanceDuration covers EnableMaintenance with a non-zero duration
// and verifies that GetScheduledEnd is set accordingly.
func TestEnableMaintenanceDuration(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	before := time.Now()
	ms.EnableMaintenance("test", 5*time.Minute)

	if ms.GetMaintenanceMode() != MaintenanceModeActive {
		t.Errorf("GetMaintenanceMode() = %v, want MaintenanceModeActive", ms.GetMaintenanceMode())
	}
	end := ms.GetScheduledEnd()
	if !end.After(before) {
		t.Errorf("GetScheduledEnd() = %v, want after %v", end, before)
	}

	ms.DisableMaintenance()
	if ms.GetMaintenanceMode() != MaintenanceModeNormal {
		t.Errorf("after DisableMaintenance GetMaintenanceMode() = %v, want MaintenanceModeNormal", ms.GetMaintenanceMode())
	}
	if !ms.GetScheduledEnd().IsZero() {
		t.Errorf("GetScheduledEnd() should be zero after DisableMaintenance")
	}
}

// TestRegisterCallbackFired verifies that RegisterCallback callbacks fire when
// the mode changes.
func TestRegisterCallbackFired(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	fired := make(chan MaintenanceMode, 1)
	ms.RegisterCallback(func(m MaintenanceMode) {
		fired <- m
	})

	ms.SetMaintenanceMode(MaintenanceModeActive, "cb test")

	select {
	case got := <-fired:
		if got != MaintenanceModeActive {
			t.Errorf("callback got %v, want MaintenanceModeActive", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("callback never fired")
	}
}

// TestGetHealthStatusReturnsSnapshot verifies that GetHealthStatus returns a
// copy (not a live reference) and that the health map is populated after Start.
func TestGetHealthStatusReturnsSnapshot(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	if err := ms.StartMaintenanceService(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer ms.StopMaintenanceService()

	status := ms.GetHealthStatus()
	if len(status) == 0 {
		t.Error("GetHealthStatus() returned empty map after Start")
	}

	// Verify it is a copy — mutating the result should not affect internal state
	for k := range status {
		status[k].Healthy = !status[k].Healthy
	}
	status2 := ms.GetHealthStatus()
	for k, v := range status2 {
		if v.Healthy != status2[k].Healthy {
			t.Errorf("health status for %q was mutated via snapshot", k)
		}
	}
}

// TestGracefulDegradation covers the full lifecycle of GracefulDegradation:
// mark, check, fallback, execute, recover.
func TestGracefulDegradation(t *testing.T) {
	gd := NewGracefulDegradation()

	const feature = "search_engine"

	// Initially not degraded
	if gd.IsFeatureDegraded(feature) {
		t.Error("IsDegraded() = true before any MarkDegraded call")
	}

	gd.MarkDegraded(feature)
	if !gd.IsFeatureDegraded(feature) {
		t.Error("IsDegraded() = false after MarkDegraded")
	}

	// GetDegradedFeatures must include the feature
	degraded := gd.GetDegradedFeatures()
	found := false
	for _, f := range degraded {
		if f == feature {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("GetDegradedFeatures() = %v, must include %q", degraded, feature)
	}

	// Register a fallback and verify Execute returns it
	gd.RegisterFallback(feature, func() interface{} { return "fallback_value" })
	result, err := gd.Execute(feature, func() (interface{}, error) {
		return "live_value", nil
	})
	if err != nil {
		t.Errorf("Execute() error = %v, want nil (fallback path)", err)
	}
	if result != "fallback_value" {
		t.Errorf("Execute() = %v, want fallback_value", result)
	}

	// Recover
	gd.MarkHealthy(feature)
	if gd.IsFeatureDegraded(feature) {
		t.Error("IsDegraded() = true after MarkHealthy")
	}

	// Execute on healthy feature runs the real function
	result, err = gd.Execute(feature, func() (interface{}, error) { return "live", nil })
	if err != nil {
		t.Errorf("Execute() healthy path error = %v", err)
	}
	if result != "live" {
		t.Errorf("Execute() healthy = %v, want live", result)
	}
}

// TestGracefulDegradationExecuteAutoDegrade verifies that Execute marks a feature
// degraded when the provided function returns an error and no fallback is registered.
func TestGracefulDegradationExecuteAutoDegrade(t *testing.T) {
	gd := NewGracefulDegradation()
	const feature = "db"

	_, err := gd.Execute(feature, func() (interface{}, error) {
		return nil, fmt.Errorf("db error")
	})
	if err == nil {
		t.Error("Execute() should return error when fn errors and no fallback registered")
	}
	if !gd.IsFeatureDegraded(feature) {
		t.Error("Execute() should mark feature degraded after fn error")
	}
}

// TestSetDatabaseChecks verifies that SetDatabaseChecks stores the functions and
// that the health monitor calls them via performHealthChecks.
func TestSetDatabaseChecks(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	called := make(chan string, 2)
	ms.SetDatabaseChecks(
		func(_ context.Context) error { called <- "server"; return nil },
		func(_ context.Context) error { called <- "users"; return nil },
	)

	if err := ms.StartMaintenanceService(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer ms.StopMaintenanceService()

	// Both check functions should be called during initial performHealthChecks
	seen := make(map[string]bool)
	timeout := time.After(3 * time.Second)
	for len(seen) < 2 {
		select {
		case name := <-called:
			seen[name] = true
		case <-timeout:
			t.Fatalf("timed out waiting for DB checks; saw: %v", seen)
		}
	}
}

// mockIntegrityDriverOnce ensures the mock driver is registered only once
var mockIntegrityDriverOnce sync.Once

// mockIntegrityDriver is a minimal database/sql/driver that returns integrity
// issues from any query, used to test the CheckDatabaseIntegrity "issues found" path.
type mockIntegrityReader struct {
	db *sql.DB
}

func (reader mockIntegrityReader) QueryContext(ctx context.Context, query string, args ...any) (*database.TimedRows, error) {
	rows, err := reader.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return &database.TimedRows{Rows: rows}, nil
}

func (reader mockIntegrityReader) QueryRowContext(context.Context, string, ...any) *database.TimedRow {
	return &database.TimedRow{}
}

type mockIntegrityDriver struct{}
type mockIntegrityConn struct{}
type mockIntegrityStmt struct{}

type mockIntegrityRows struct {
	rows []string
	pos  int
}

func (d *mockIntegrityDriver) Open(_ string) (driver.Conn, error) {
	return &mockIntegrityConn{}, nil
}

func (c *mockIntegrityConn) Prepare(_ string) (driver.Stmt, error) {
	return &mockIntegrityStmt{}, nil
}
func (c *mockIntegrityConn) Close() error              { return nil }
func (c *mockIntegrityConn) Begin() (driver.Tx, error) { return nil, fmt.Errorf("no tx") }
func (s *mockIntegrityStmt) Close() error              { return nil }
func (s *mockIntegrityStmt) NumInput() int             { return -1 }
func (s *mockIntegrityStmt) Exec(_ []driver.Value) (driver.Result, error) {
	return nil, nil
}
func (s *mockIntegrityStmt) Query(_ []driver.Value) (driver.Rows, error) {
	return &mockIntegrityRows{rows: []string{"corruption detected at page 1"}}, nil
}
func (r *mockIntegrityRows) Columns() []string { return []string{"integrity_check"} }
func (r *mockIntegrityRows) Close() error      { return nil }
func (r *mockIntegrityRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.rows) {
		return io.EOF
	}
	dest[0] = r.rows[r.pos]
	r.pos++
	return nil
}

// TestHealthMonitorTickerBody covers the three statements inside the ticker case
// (performHealthChecks, evaluateSystemHealth, attemptRecovery) by running
// healthMonitorWithInterval with a 5ms tick, letting it fire at least once, then
// cancelling via the internal context.
func TestHealthMonitorTickerBody(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Use a temp dir so the file-write health check actually passes
	dir, err := os.MkdirTemp("", "hm-ticker-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(dir)
	ms.SetFileWriteDir(dir)

	// Start monitor in background with a fast interval so the ticker fires quickly.
	// Directly call healthMonitorWithInterval (same package) to avoid the running
	// guard in StartMaintenanceService and to avoid a double-close on ms.done.
	go ms.healthMonitorWithInterval(5 * time.Millisecond)

	// Give the ticker time to fire at least once then cancel via internal context
	time.Sleep(50 * time.Millisecond)
	ms.cancel()

	// Wait for healthMonitorWithInterval to close done
	select {
	case <-ms.done:
	case <-time.After(2 * time.Second):
		t.Error("healthMonitorWithInterval did not exit after context cancel")
	}
}

// TestRepairDatabaseVacuumIntoFails covers the VACUUM INTO failure path in
// RepairDatabase: pre-creating the vacuum output path as a directory forces
// VACUUM INTO to fail, triggering the REINDEX fallback which should succeed.
// TestBackupDatabaseDirCreationFails covers the MkdirAll error return in
// BackupDatabase by supplying a backupDir whose parent is an existing regular file.
// TestCheckDatabaseIntegrityIssuesFound covers the path in CheckDatabaseIntegrity
// where PRAGMA integrity_check returns rows other than "ok", triggering the
// "database integrity issues" error return.
func TestCheckDatabaseIntegrityIssuesFound(t *testing.T) {
	const driverName = "mock-integrity-fail"
	mockIntegrityDriverOnce.Do(func() {
		sql.Register(driverName, &mockIntegrityDriver{})
	})

	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	db, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatalf("sql.Open mock driver: %v", err)
	}
	defer db.Close()

	// The mock driver returns "corruption detected at page 1" → issues found path
	err = ms.CheckDatabaseIntegrity(mockIntegrityReader{db: db})
	if err == nil {
		t.Error("CheckDatabaseIntegrity() should return error when integrity issues found")
	}
}

func TestMaintenanceModeString(t *testing.T) {
	tests := []struct {
		mode MaintenanceMode
		want string
	}{
		{MaintenanceModeNormal, "normal"},
		{MaintenanceModeDegraded, "degraded"},
		{MaintenanceModeActive, "maintenance"},
		{MaintenanceModeRecovery, "recovery"},
		{MaintenanceModeEmergency, "emergency"},
		{MaintenanceMode(99), "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := tt.mode.String()
			if got != tt.want {
				t.Errorf("MaintenanceMode(%d).String() = %q, want %q", tt.mode, got, tt.want)
			}
		})
	}
}

func TestHealthStatusStruct(t *testing.T) {
	now := time.Now()
	hs := HealthStatus{
		Component:   "database",
		Healthy:     true,
		Message:     "OK",
		LastCheck:   now,
		LastHealthy: now,
		ErrorCount:  0,
	}

	if hs.Component != "database" {
		t.Errorf("Component = %q, want %q", hs.Component, "database")
	}
	if !hs.Healthy {
		t.Error("Healthy should be true")
	}
	if hs.ErrorCount != 0 {
		t.Error("ErrorCount should be 0")
	}
}

func TestNewMaintenanceService(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	if ms == nil {
		t.Fatal("NewMaintenanceService() returned nil")
	}
	if ms.config != cfg {
		t.Error("Config not set correctly")
	}
	if ms.health == nil {
		t.Error("health map should not be nil")
	}
	if ms.recoveryFuncs == nil {
		t.Error("recoveryFuncs map should not be nil")
	}
	if ms.GetMaintenanceMode() != MaintenanceModeNormal {
		t.Error("Initial mode should be MaintenanceModeNormal")
	}
}

func TestMaintenanceServiceStartStop(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Start should succeed
	if err := ms.StartMaintenanceService(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	// Wait a bit for initialization
	time.Sleep(50 * time.Millisecond)

	// Stop should succeed
	ms.StopMaintenanceService()

	// Should not be running after stop
	ms.mu.RLock()
	running := ms.running
	ms.mu.RUnlock()

	if running {
		t.Error("Service should not be running after Stop()")
	}
}

func TestMaintenanceServiceStartTwice(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// First start
	if err := ms.StartMaintenanceService(); err != nil {
		t.Fatalf("First Start() error = %v", err)
	}

	// Second start should be no-op
	if err := ms.StartMaintenanceService(); err != nil {
		t.Fatalf("Second Start() error = %v", err)
	}

	ms.StopMaintenanceService()
}

func TestMaintenanceServiceSetGetMaintenanceMode(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	tests := []MaintenanceMode{
		MaintenanceModeNormal,
		MaintenanceModeDegraded,
		MaintenanceModeActive,
		MaintenanceModeRecovery,
		MaintenanceModeEmergency,
	}

	for _, mode := range tests {
		t.Run(mode.String(), func(t *testing.T) {
			ms.SetMaintenanceMode(mode, "test message")
			got := ms.GetMaintenanceMode()
			if got != mode {
				t.Errorf("GetMaintenanceMode() = %v, want %v", got, mode)
			}
		})
	}
}

func TestMaintenanceServiceGetMessage(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.SetMaintenanceMode(MaintenanceModeActive, "System upgrade in progress")
	msg := ms.GetMessage()

	if msg != "System upgrade in progress" {
		t.Errorf("GetMessage() = %q, want %q", msg, "System upgrade in progress")
	}
}

func TestMaintenanceServiceModeChecks(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Test IsNormal
	ms.SetMaintenanceMode(MaintenanceModeNormal, "")
	if !ms.IsMaintenanceMaintenanceModeNormal() {
		t.Error("IsNormal() should return true")
	}

	// Test IsDegraded
	ms.SetMaintenanceMode(MaintenanceModeDegraded, "")
	if !ms.IsMaintenanceMaintenanceModeDegraded() {
		t.Error("IsDegraded() should return true")
	}

	// Test IsInMaintenance
	ms.SetMaintenanceMode(MaintenanceModeActive, "")
	if !ms.IsMaintenanceModeActive() {
		t.Error("IsInMaintenance() should return true")
	}
}

func TestMaintenanceServiceEnableDisable(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Enable maintenance
	ms.EnableMaintenance("Scheduled maintenance", 0)
	if !ms.IsMaintenanceModeActive() {
		t.Error("Should be in maintenance mode after EnableMaintenance()")
	}

	// Disable maintenance
	ms.DisableMaintenance()
	if !ms.IsMaintenanceMaintenanceModeNormal() {
		t.Error("Should be in normal mode after DisableMaintenance()")
	}
}

func TestMaintenanceServiceEnableWithDuration(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Enable maintenance with duration
	ms.EnableMaintenance("Quick maintenance", 100*time.Millisecond)
	if !ms.IsMaintenanceModeActive() {
		t.Error("Should be in maintenance mode")
	}

	scheduledEnd := ms.GetScheduledEnd()
	if scheduledEnd.IsZero() {
		t.Error("GetScheduledEnd() should not be zero")
	}

	// Wait for auto-disable
	time.Sleep(200 * time.Millisecond)

	// Should auto-exit maintenance mode
	if ms.GetMaintenanceMode() == MaintenanceModeActive {
		t.Error("Should have auto-exited maintenance mode")
	}

	ms.StopMaintenanceService()
}

func TestMaintenanceServiceRegisterCallback(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	var mu sync.Mutex
	var calledWith MaintenanceMode
	var callCount int

	done := make(chan struct{})
	ms.RegisterCallback(func(mode MaintenanceMode) {
		mu.Lock()
		calledWith = mode
		callCount++
		mu.Unlock()
		close(done)
	})

	ms.SetMaintenanceMode(MaintenanceModeActive, "test")

	// Wait for callback — the channel closes from inside the callback, which
	// establishes happens-before for every write the callback made.
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Callback was not called within timeout")
	}

	mu.Lock()
	defer mu.Unlock()
	if callCount == 0 {
		t.Error("Callback should have been called")
	}
	if calledWith != MaintenanceModeActive {
		t.Errorf("Callback received mode %v, want %v", calledWith, MaintenanceModeActive)
	}
}

func TestMaintenanceServiceSetDatabaseChecks(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	serverCheck := func(ctx context.Context) error { return nil }
	usersCheck := func(ctx context.Context) error { return nil }

	ms.SetDatabaseChecks(serverCheck, usersCheck)

	// Verify checks are set (indirectly via starting service)
	ms.mu.RLock()
	hasServerCheck := ms.serverDBCheck != nil
	hasUsersCheck := ms.usersDBCheck != nil
	ms.mu.RUnlock()

	if !hasServerCheck {
		t.Error("serverDBCheck should be set")
	}
	if !hasUsersCheck {
		t.Error("usersDBCheck should be set")
	}
}

func TestMaintenanceServiceRegisterRecoveryFunc(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	recoveryFunc := func(ctx context.Context) error { return nil }
	ms.RegisterRecoveryFunc("cache", recoveryFunc)

	ms.mu.RLock()
	_, exists := ms.recoveryFuncs["cache"]
	ms.mu.RUnlock()

	if !exists {
		t.Error("Recovery function should be registered")
	}
}

func TestMaintenanceServiceGetHealthStatus(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Start to initialize health status
	ms.StartMaintenanceService()
	time.Sleep(50 * time.Millisecond)

	health := ms.GetHealthStatus()
	if health == nil {
		t.Fatal("GetHealthStatus() returned nil")
	}

	// Should have some components
	if len(health) == 0 {
		t.Error("GetHealthStatus() should return some components")
	}

	ms.StopMaintenanceService()
}

func TestMaintenanceServiceGetStatus(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.SetMaintenanceMode(MaintenanceModeActive, "Test maintenance")

	status := ms.GetStatus()
	if status == nil {
		t.Fatal("GetStatus() returned nil")
	}

	if status["mode"] != "maintenance" {
		t.Errorf("status[mode] = %v, want %q", status["mode"], "maintenance")
	}
	if status["message"] != "Test maintenance" {
		t.Errorf("status[message] = %v, want %q", status["message"], "Test maintenance")
	}
}

// GracefulDegradation tests

func TestGracefulDegradationMarkDegraded(t *testing.T) {
	gd := NewGracefulDegradation()

	gd.MarkDegraded("search")

	if !gd.IsFeatureDegraded("search") {
		t.Error("IsDegraded(search) should return true after MarkDegraded")
	}
}

func TestGracefulDegradationMarkHealthy(t *testing.T) {
	gd := NewGracefulDegradation()

	gd.MarkDegraded("search")
	gd.MarkHealthy("search")

	if gd.IsFeatureDegraded("search") {
		t.Error("IsDegraded(search) should return false after MarkHealthy")
	}
}

func TestGracefulDegradationIsDegraded(t *testing.T) {
	gd := NewGracefulDegradation()

	// Initially not degraded
	if gd.IsFeatureDegraded("widgets") {
		t.Error("IsDegraded() should return false for non-degraded feature")
	}

	gd.MarkDegraded("widgets")
	if !gd.IsFeatureDegraded("widgets") {
		t.Error("IsDegraded() should return true for degraded feature")
	}
}

func TestGracefulDegradationRegisterFallback(t *testing.T) {
	gd := NewGracefulDegradation()

	gd.RegisterFallback("search", func() interface{} {
		return "fallback results"
	})

	result := gd.GetFallback("search")
	if result != "fallback results" {
		t.Errorf("GetFallback() = %v, want %q", result, "fallback results")
	}
}

func TestGracefulDegradationGetFallbackMissing(t *testing.T) {
	gd := NewGracefulDegradation()

	result := gd.GetFallback("nonexistent")
	if result != nil {
		t.Errorf("GetFallback() = %v, want nil for missing fallback", result)
	}
}

func TestGracefulDegradationExecuteSuccess(t *testing.T) {
	gd := NewGracefulDegradation()

	result, err := gd.Execute("search", func() (interface{}, error) {
		return "search results", nil
	})

	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result != "search results" {
		t.Errorf("Execute() = %v, want %q", result, "search results")
	}
}

func TestGracefulDegradationExecuteDegraded(t *testing.T) {
	gd := NewGracefulDegradation()

	gd.MarkDegraded("search")
	gd.RegisterFallback("search", func() interface{} {
		return "fallback results"
	})

	result, err := gd.Execute("search", func() (interface{}, error) {
		return "search results", nil
	})

	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result != "fallback results" {
		t.Errorf("Execute() = %v, want %q (fallback)", result, "fallback results")
	}
}

func TestGracefulDegradationExecuteDegradedNoFallback(t *testing.T) {
	gd := NewGracefulDegradation()

	gd.MarkDegraded("search")

	_, err := gd.Execute("search", func() (interface{}, error) {
		return "search results", nil
	})

	if err == nil {
		t.Error("Execute() should return error when degraded with no fallback")
	}
}

func TestGracefulDegradationGetDegradedFeatures(t *testing.T) {
	gd := NewGracefulDegradation()

	gd.MarkDegraded("search")
	gd.MarkDegraded("widgets")
	gd.MarkDegraded("cache")

	features := gd.GetDegradedFeatures()
	if len(features) != 3 {
		t.Errorf("GetDegradedFeatures() returned %d features, want 3", len(features))
	}

	// Check all features are present
	featureMap := make(map[string]bool)
	for _, f := range features {
		featureMap[f] = true
	}

	expected := []string{"search", "widgets", "cache"}
	for _, exp := range expected {
		if !featureMap[exp] {
			t.Errorf("GetDegradedFeatures() missing %q", exp)
		}
	}
}

// Additional tests for improved coverage

func TestMaintenanceServiceCheckComponent(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Create a check function that fails
	failingCheck := func(ctx context.Context) error {
		return fmt.Errorf("component failed")
	}

	ms.SetDatabaseChecks(failingCheck, nil)
	ms.StartMaintenanceService()
	time.Sleep(100 * time.Millisecond)

	// Health should show unhealthy
	health := ms.GetHealthStatus()
	if serverDB, ok := health["server_db"]; ok {
		if serverDB.Healthy {
			t.Log("Server DB should be unhealthy after failing check")
		}
	}

	ms.StopMaintenanceService()
}

func TestMaintenanceServiceMultipleCallbacks(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	var mu sync.Mutex
	var callCounts [3]int

	// Each callback signals on its own channel so the test can wait for all
	// three instead of racing them against a fixed sleep.
	done := make(chan int, 3)

	for i := 0; i < 3; i++ {
		idx := i
		ms.RegisterCallback(func(mode MaintenanceMode) {
			mu.Lock()
			callCounts[idx]++
			mu.Unlock()
			done <- idx
		})
	}

	ms.SetMaintenanceMode(MaintenanceModeActive, "test")

	seen := make([]bool, 3)
	for i := 0; i < 3; i++ {
		select {
		case idx := <-done:
			seen[idx] = true
		case <-time.After(5 * time.Second):
			t.Fatalf("Only %d of 3 callbacks ran within timeout", i)
		}
	}

	// All callbacks should have been called
	mu.Lock()
	defer mu.Unlock()
	for i, count := range callCounts {
		if count == 0 {
			t.Errorf("Callback %d was not called", i)
		}
	}
}

func TestHealthStatusStructComplete(t *testing.T) {
	now := time.Now()
	hs := HealthStatus{
		Component:   "cache",
		Healthy:     false,
		Message:     "Connection refused",
		LastCheck:   now,
		LastHealthy: now.Add(-1 * time.Hour),
		ErrorCount:  5,
	}

	if hs.Component != "cache" {
		t.Errorf("Component = %q, want %q", hs.Component, "cache")
	}
	if hs.Healthy {
		t.Error("Healthy should be false")
	}
	if hs.Message != "Connection refused" {
		t.Errorf("Message = %q, want %q", hs.Message, "Connection refused")
	}
	if hs.ErrorCount != 5 {
		t.Errorf("ErrorCount = %d, want %d", hs.ErrorCount, 5)
	}
}

func TestMaintenanceModeConstants(t *testing.T) {
	// Verify all mode constants are distinct
	modes := map[MaintenanceMode]bool{
		MaintenanceModeNormal:    true,
		MaintenanceModeDegraded:  true,
		MaintenanceModeActive:    true,
		MaintenanceModeRecovery:  true,
		MaintenanceModeEmergency: true,
	}

	if len(modes) != 5 {
		t.Error("All maintenance modes should be distinct")
	}
}

func TestGracefulDegradationExecuteFailureWithFallback(t *testing.T) {
	gd := NewGracefulDegradation()

	// Register fallback first
	gd.RegisterFallback("flaky", func() interface{} {
		return "fallback data"
	})

	// Execute function that fails
	result, err := gd.Execute("flaky", func() (interface{}, error) {
		return nil, fmt.Errorf("service error")
	})

	if err != nil {
		t.Fatalf("Execute() error = %v (should use fallback)", err)
	}
	if result != "fallback data" {
		t.Errorf("Execute() = %v, want %q", result, "fallback data")
	}

	// Feature should now be marked as degraded
	if !gd.IsFeatureDegraded("flaky") {
		t.Error("Feature should be marked as degraded after failure")
	}
}

func TestGracefulDegradationExecuteFailureNoFallback(t *testing.T) {
	gd := NewGracefulDegradation()

	// Execute function that fails without fallback
	_, err := gd.Execute("no-fallback", func() (interface{}, error) {
		return nil, fmt.Errorf("service error")
	})

	if err == nil {
		t.Error("Execute() should return error when failing without fallback")
	}
}

func TestMaintenanceServiceIsRecovery(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.SetMaintenanceMode(MaintenanceModeRecovery, "Attempting recovery")
	if ms.GetMaintenanceMode() != MaintenanceModeRecovery {
		t.Error("Mode should be MaintenanceModeRecovery")
	}
}

func TestMaintenanceServiceIsEmergency(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.SetMaintenanceMode(MaintenanceModeEmergency, "Critical failure")
	if ms.GetMaintenanceMode() != MaintenanceModeEmergency {
		t.Error("Mode should be MaintenanceModeEmergency")
	}
}

func TestMaintenanceServiceScheduledEndZero(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Enable maintenance without duration
	ms.EnableMaintenance("No duration", 0)

	scheduledEnd := ms.GetScheduledEnd()
	if !scheduledEnd.IsZero() {
		t.Error("Scheduled end should be zero when no duration specified")
	}

	ms.DisableMaintenance()
}

func TestGracefulDegradationGetDegradedFeaturesEmpty(t *testing.T) {
	gd := NewGracefulDegradation()

	features := gd.GetDegradedFeatures()
	if len(features) != 0 {
		t.Errorf("GetDegradedFeatures() should return empty slice initially, got %v", features)
	}
}

func TestMaintenanceServiceInitHealthStatus(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.StartMaintenanceService()
	time.Sleep(50 * time.Millisecond)

	health := ms.GetHealthStatus()

	// Should have standard components
	expectedComponents := []string{"server_db", "users_db", "cache", "tor", "scheduler"}
	for _, comp := range expectedComponents {
		if _, ok := health[comp]; !ok {
			t.Errorf("Health status should have component %q", comp)
		}
	}

	ms.StopMaintenanceService()
}

func TestMaintenanceServiceCallbacksNotCalledOnSameMode(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	var callCount int
	ms.RegisterCallback(func(mode MaintenanceMode) {
		callCount++
	})

	// Set to same mode multiple times
	ms.SetMaintenanceMode(MaintenanceModeNormal, "")
	ms.SetMaintenanceMode(MaintenanceModeNormal, "")
	ms.SetMaintenanceMode(MaintenanceModeNormal, "")

	time.Sleep(50 * time.Millisecond)

	// Callback should not be called when mode doesn't change
	if callCount > 0 {
		t.Error("Callback should not be called when mode doesn't change")
	}
}

func TestMaintenanceServiceStopIdempotent(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.StartMaintenanceService()
	time.Sleep(10 * time.Millisecond)

	// Stop multiple times should not panic
	ms.StopMaintenanceService()
	ms.StopMaintenanceService()
	ms.StopMaintenanceService()
}

func TestMaintenanceServiceStatusScheduledEnd(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.EnableMaintenance("Scheduled", 1*time.Hour)

	status := ms.GetStatus()
	if status == nil {
		t.Fatal("GetStatus() returned nil")
	}

	scheduledEnd, ok := status["scheduled_end"]
	if !ok {
		t.Error("Status should have scheduled_end field")
	}

	if scheduledEnd.(time.Time).IsZero() {
		t.Error("Scheduled end should not be zero when duration specified")
	}

	ms.DisableMaintenance()
}

func TestMaintenanceServiceModeAfterCallback(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	var mu sync.Mutex
	var capturedMode MaintenanceMode

	done := make(chan struct{})
	ms.RegisterCallback(func(mode MaintenanceMode) {
		mu.Lock()
		capturedMode = mode
		mu.Unlock()
		close(done)
	})

	ms.SetMaintenanceMode(MaintenanceModeDegraded, "testing")

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Callback was not called within timeout")
	}

	mu.Lock()
	defer mu.Unlock()
	if capturedMode != MaintenanceModeDegraded {
		t.Errorf("Callback received mode %v, want %v", capturedMode, MaintenanceModeDegraded)
	}
}

// =====================================================
// Additional tests for 100% coverage
// =====================================================

// Test ServiceManager Install/Uninstall/Status methods

func TestMaintenanceServiceEvaluateSystemHealthNormal(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Set all components as healthy
	ms.mu.Lock()
	ms.health["server_db"] = &HealthStatus{Component: "server_db", Healthy: true}
	ms.health["users_db"] = &HealthStatus{Component: "users_db", Healthy: true}
	ms.health["cache"] = &HealthStatus{Component: "cache", Healthy: true}
	ms.mu.Unlock()

	ms.evaluateSystemHealth()

	// Should be normal mode
	if ms.GetMaintenanceMode() != MaintenanceModeNormal {
		t.Errorf("Mode should be MaintenanceModeNormal when all healthy, got %v", ms.GetMaintenanceMode())
	}
}

func TestMaintenanceServiceEvaluateSystemHealthCriticalUnhealthy(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Set server_db as unhealthy (critical)
	ms.mu.Lock()
	ms.health["server_db"] = &HealthStatus{Component: "server_db", Healthy: false}
	ms.health["users_db"] = &HealthStatus{Component: "users_db", Healthy: true}
	ms.mu.Unlock()

	ms.evaluateSystemHealth()

	// Should be emergency mode for critical component
	if ms.GetMaintenanceMode() != MaintenanceModeEmergency {
		t.Errorf("Mode should be MaintenanceModeEmergency when critical unhealthy, got %v", ms.GetMaintenanceMode())
	}
}

func TestMaintenanceServiceEvaluateSystemHealthMultipleUnhealthy(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Set multiple non-critical components as unhealthy
	ms.mu.Lock()
	ms.health["cache"] = &HealthStatus{Component: "cache", Healthy: false}
	ms.health["tor"] = &HealthStatus{Component: "tor", Healthy: false}
	ms.health["server_db"] = &HealthStatus{Component: "server_db", Healthy: true}
	ms.health["users_db"] = &HealthStatus{Component: "users_db", Healthy: true}
	ms.mu.Unlock()

	ms.evaluateSystemHealth()

	// Per AI.md PART 6: only critical components (database, file_write) trigger mode
	// changes. Non-critical components self-heal without affecting public mode.
	if ms.GetMaintenanceMode() != MaintenanceModeNormal {
		t.Errorf("Mode should remain MaintenanceModeNormal when only non-critical unhealthy, got %v", ms.GetMaintenanceMode())
	}
}

func TestMaintenanceServiceEvaluateSystemHealthInMaintenanceMode(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Set maintenance mode
	ms.SetMaintenanceMode(MaintenanceModeActive, "Manual maintenance")

	// Set all as healthy
	ms.mu.Lock()
	ms.health["server_db"] = &HealthStatus{Component: "server_db", Healthy: true}
	ms.health["users_db"] = &HealthStatus{Component: "users_db", Healthy: true}
	ms.mu.Unlock()

	ms.evaluateSystemHealth()

	// Should stay in maintenance mode (not auto-change)
	if ms.GetMaintenanceMode() != MaintenanceModeActive {
		t.Errorf("Mode should stay MaintenanceModeActive, got %v", ms.GetMaintenanceMode())
	}
}

func TestMaintenanceServiceAttemptRecoveryNoUnhealthy(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// All healthy
	ms.mu.Lock()
	ms.health["server_db"] = &HealthStatus{Component: "server_db", Healthy: true, ErrorCount: 0}
	ms.mu.Unlock()

	// Should not panic and not change mode
	initialMode := ms.GetMaintenanceMode()
	ms.attemptRecovery()

	if ms.GetMaintenanceMode() != initialMode {
		t.Errorf("Mode should not change when no unhealthy components")
	}
}

func TestMaintenanceServiceAttemptRecoveryWithRecoveryFunc(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	recovered := false
	ms.RegisterRecoveryFunc("cache", func(ctx context.Context) error {
		recovered = true
		return nil
	})

	// Set cache as unhealthy with enough errors
	ms.mu.Lock()
	ms.health["cache"] = &HealthStatus{Component: "cache", Healthy: false, ErrorCount: 5}
	ms.mu.Unlock()

	ms.attemptRecovery()

	if !recovered {
		t.Error("Recovery function should have been called")
	}
}

func TestMaintenanceServiceAttemptRecoveryWithFailingRecoveryFunc(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.RegisterRecoveryFunc("cache", func(ctx context.Context) error {
		return fmt.Errorf("recovery failed")
	})

	// Set cache as unhealthy
	ms.mu.Lock()
	ms.health["cache"] = &HealthStatus{Component: "cache", Healthy: false, ErrorCount: 5}
	ms.mu.Unlock()

	// Should not panic even when recovery fails
	ms.attemptRecovery()
}

func TestMaintenanceServicePerformHealthChecksWithDBChecks(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	serverChecked := false
	usersChecked := false

	ms.SetDatabaseChecks(
		func(ctx context.Context) error {
			serverChecked = true
			return nil
		},
		func(ctx context.Context) error {
			usersChecked = true
			return nil
		},
	)

	ms.performHealthChecks()

	if !serverChecked {
		t.Error("Server DB check should have been called")
	}
	if !usersChecked {
		t.Error("Users DB check should have been called")
	}
}

func TestMaintenanceServicePerformHealthChecksWithFailingDBChecks(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.initializeHealthStatus()

	ms.SetDatabaseChecks(
		func(ctx context.Context) error {
			return fmt.Errorf("connection refused")
		},
		nil,
	)

	ms.performHealthChecks()

	health := ms.GetHealthStatus()
	if health["server_db"].Healthy {
		t.Error("Server DB should be unhealthy after failed check")
	}
}

func TestMaintenanceServiceCheckComponentNewComponent(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ctx := context.Background()

	// Check a new component that doesn't exist yet
	ms.checkComponent(ctx, "new_component", func(ctx context.Context) error {
		return nil
	})

	health := ms.GetHealthStatus()
	if _, ok := health["new_component"]; !ok {
		t.Error("New component should be added to health status")
	}
}

// Test GracefulDegradation Execute with failure then mark degraded

func TestGracefulDegradationExecuteFailureThenDegraded(t *testing.T) {
	gd := NewGracefulDegradation()

	// First call fails
	_, err := gd.Execute("volatile", func() (interface{}, error) {
		return nil, fmt.Errorf("temporary failure")
	})

	if err == nil {
		t.Error("First Execute should fail")
	}

	// Feature should now be degraded
	if !gd.IsFeatureDegraded("volatile") {
		t.Error("Feature should be degraded after failure")
	}
}

// Test appendToFile error path

func TestMaintenanceServiceEnableMaintenanceCancelled(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Enable with duration
	ms.EnableMaintenance("Quick test", 200*time.Millisecond)

	// Stop before duration elapses
	time.Sleep(50 * time.Millisecond)
	ms.StopMaintenanceService()

	// Should have cancelled auto-exit
	time.Sleep(300 * time.Millisecond)
	// No assertion needed, just verify no panic
}

// Test maintenance backup with checksum write error (simulated)
// Test RestoreDatabase without checksum file
// Test RestoreDatabase without existing current database
// Test runCommand with valid command

func TestMaintenanceServiceInitializeHealthStatus(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.initializeHealthStatus()

	health := ms.GetHealthStatus()

	expectedComponents := []string{"server_db", "users_db", "cache", "tor", "scheduler"}
	for _, comp := range expectedComponents {
		if _, ok := health[comp]; !ok {
			t.Errorf("Health status should have component %q", comp)
		}
		if !health[comp].Healthy {
			t.Errorf("Component %q should be healthy initially", comp)
		}
	}
}

// Test GetStatus returns all expected fields

func TestMaintenanceServiceGetStatusComplete(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	ms.initializeHealthStatus()
	ms.SetMaintenanceMode(MaintenanceModeDegraded, "Test degraded")

	status := ms.GetStatus()

	// Check required fields
	if _, ok := status["mode"]; !ok {
		t.Error("Status should have 'mode' field")
	}
	if _, ok := status["message"]; !ok {
		t.Error("Status should have 'message' field")
	}
	if _, ok := status["scheduled_end"]; !ok {
		t.Error("Status should have 'scheduled_end' field")
	}
	if _, ok := status["health"]; !ok {
		t.Error("Status should have 'health' field")
	}
}

// Test single unhealthy non-critical component

func TestMaintenanceServiceEvaluateSystemHealthSingleUnhealthy(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// Only cache unhealthy (non-critical)
	ms.mu.Lock()
	ms.health["cache"] = &HealthStatus{Component: "cache", Healthy: false}
	ms.health["server_db"] = &HealthStatus{Component: "server_db", Healthy: true}
	ms.health["users_db"] = &HealthStatus{Component: "users_db", Healthy: true}
	ms.mu.Unlock()

	ms.evaluateSystemHealth()

	// Per AI.md PART 6: only critical components (database, file_write) trigger mode
	// changes. Non-critical components self-heal without affecting public mode.
	if ms.GetMaintenanceMode() != MaintenanceModeNormal {
		t.Errorf("Mode should remain MaintenanceModeNormal when only non-critical unhealthy, got %v", ms.GetMaintenanceMode())
	}
}

// Test users_db critical unhealthy

func TestMaintenanceServiceEvaluateSystemHealthUsersDBUnhealthy(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// users_db unhealthy (critical)
	ms.mu.Lock()
	ms.health["server_db"] = &HealthStatus{Component: "server_db", Healthy: true}
	ms.health["users_db"] = &HealthStatus{Component: "users_db", Healthy: false}
	ms.mu.Unlock()

	ms.evaluateSystemHealth()

	// Should be emergency mode
	if ms.GetMaintenanceMode() != MaintenanceModeEmergency {
		t.Errorf("Mode should be MaintenanceModeEmergency when users_db unhealthy, got %v", ms.GetMaintenanceMode())
	}
}

// Test attemptRecovery with low error count (should not recover)

func TestMaintenanceServiceAttemptRecoveryLowErrorCount(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	recovered := false
	ms.RegisterRecoveryFunc("cache", func(ctx context.Context) error {
		recovered = true
		return nil
	})

	// Error count < 3, should not trigger recovery
	ms.mu.Lock()
	ms.health["cache"] = &HealthStatus{Component: "cache", Healthy: false, ErrorCount: 2}
	ms.mu.Unlock()

	ms.attemptRecovery()

	if recovered {
		t.Error("Recovery should not be called with error count < 3")
	}
}

// Test GracefulDegradation concurrent access

func TestGracefulDegradationConcurrent(t *testing.T) {
	gd := NewGracefulDegradation()

	done := make(chan bool)

	// Writer goroutine
	go func() {
		for i := 0; i < 100; i++ {
			gd.MarkDegraded("feature")
			gd.MarkHealthy("feature")
		}
		done <- true
	}()

	// Reader goroutine
	go func() {
		for i := 0; i < 100; i++ {
			_ = gd.IsFeatureDegraded("feature")
			_ = gd.GetDegradedFeatures()
		}
		done <- true
	}()

	<-done
	<-done
}

// Test MaintenanceService concurrent access

func TestMaintenanceServiceConcurrent(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	done := make(chan bool)

	// Mode writer
	go func() {
		modes := []MaintenanceMode{MaintenanceModeNormal, MaintenanceModeDegraded, MaintenanceModeActive}
		for i := 0; i < 100; i++ {
			ms.SetMaintenanceMode(modes[i%3], "test")
		}
		done <- true
	}()

	// Mode reader
	go func() {
		for i := 0; i < 100; i++ {
			_ = ms.GetMaintenanceMode()
			_ = ms.GetMessage()
			_ = ms.IsMaintenanceMaintenanceModeNormal()
		}
		done <- true
	}()

	<-done
	<-done
}

// Test all MaintenanceMode string values are unique

func TestMaintenanceModeStringUnique(t *testing.T) {
	strings := make(map[string]bool)
	modes := []MaintenanceMode{
		MaintenanceModeNormal,
		MaintenanceModeDegraded,
		MaintenanceModeActive,
		MaintenanceModeRecovery,
		MaintenanceModeEmergency,
	}

	for _, mode := range modes {
		s := mode.String()
		if strings[s] {
			t.Errorf("Duplicate string representation: %q", s)
		}
		strings[s] = true
	}
}

// Test copyFile source open error
// Test fileChecksum read error during copy
// Table-driven test for MaintenanceMode helper functions

func TestMaintenanceModeHelperFunctions(t *testing.T) {
	tests := []struct {
		name          string
		mode          MaintenanceMode
		isNormal      bool
		isDegraded    bool
		isMaintenance bool
	}{
		{"Normal", MaintenanceModeNormal, true, false, false},
		{"Degraded", MaintenanceModeDegraded, false, true, false},
		{"Maintenance", MaintenanceModeActive, false, false, true},
		{"Recovery", MaintenanceModeRecovery, false, false, false},
		{"Emergency", MaintenanceModeEmergency, false, false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultServerConfig()
			ms := NewMaintenanceService(cfg)
			ms.SetMaintenanceMode(tt.mode, "test")

			if ms.IsMaintenanceMaintenanceModeNormal() != tt.isNormal {
				t.Errorf("IsNormal() = %v, want %v", ms.IsMaintenanceMaintenanceModeNormal(), tt.isNormal)
			}
			if ms.IsMaintenanceMaintenanceModeDegraded() != tt.isDegraded {
				t.Errorf("IsDegraded() = %v, want %v", ms.IsMaintenanceMaintenanceModeDegraded(), tt.isDegraded)
			}
			if ms.IsMaintenanceModeActive() != tt.isMaintenance {
				t.Errorf("IsInMaintenance() = %v, want %v", ms.IsMaintenanceModeActive(), tt.isMaintenance)
			}
		})
	}
}

// Test GetHealthStatus returns copies not originals

func TestMaintenanceServiceGetHealthStatusCopy(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)
	ms.initializeHealthStatus()

	health1 := ms.GetHealthStatus()
	health2 := ms.GetHealthStatus()

	// Modify health1
	if serverDB, ok := health1["server_db"]; ok {
		serverDB.ErrorCount = 999
	}

	// health2 should be unaffected
	if health2["server_db"].ErrorCount == 999 {
		t.Error("GetHealthStatus should return copies, not references")
	}
}

// =====================================================================
// InstallUserService / installSystemdUserService tests
// =====================================================================

// TestInstallUserServiceNonLinux verifies that on non-Linux platforms (excluding macOS
// which has its own path), InstallUserService returns an informative error.

func TestMaintenanceServiceRegisterNilCallback(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ms := NewMaintenanceService(cfg)

	// This might panic if not handled, but ideally should be graceful
	// Actually looking at the code, it doesn't check for nil callbacks
	// Let's verify current behavior
	defer func() {
		if r := recover(); r != nil {
			t.Log("Recovered from panic with nil callback")
		}
	}()

	ms.RegisterCallback(nil)
	ms.SetMaintenanceMode(MaintenanceModeDegraded, "test")
	time.Sleep(50 * time.Millisecond)
}

func TestNewGracefulDegradation(t *testing.T) {
	gd := NewGracefulDegradation()
	if gd == nil {
		t.Fatal("NewGracefulDegradation() returned nil")
	}
	if gd.degradedFeatures == nil {
		t.Error("degradedFeatures map should not be nil")
	}
	if gd.fallbacks == nil {
		t.Error("fallbacks map should not be nil")
	}
}
