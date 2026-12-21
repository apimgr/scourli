package server

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/logging"
)

func TestMaintenanceStatePersistsAndClaimsOnce(t *testing.T) {
	dataDir := t.TempDir()
	startedAt := time.Date(2026, time.December, 13, 12, 30, 0, 0, time.FixedZone("test", -5*60*60))
	created, err := storeMaintenanceState(dataDir, "database_schema_migration", startedAt)
	if err != nil {
		t.Fatalf("store maintenance state: %v", err)
	}
	if !created {
		t.Fatal("store maintenance state did not create the marker")
	}
	info, err := os.Stat(filepath.Join(dataDir, maintenanceStateFilename))
	if err != nil {
		t.Fatalf("stat maintenance state: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("maintenance state permissions = %04o, want 0600", info.Mode().Perm())
	}

	claimed, found, err := claimMaintenanceState(dataDir)
	if err != nil {
		t.Fatalf("claim maintenance state: %v", err)
	}
	if !found || claimed == nil {
		t.Fatal("claim did not return the persisted maintenance state")
	}
	if claimed.Reason != "database_schema_migration" || !claimed.StartedAt.Equal(startedAt.UTC()) {
		t.Fatalf("claimed state = %#v, want persisted reason and UTC start time", claimed)
	}
	claimed, found, err = claimMaintenanceState(dataDir)
	if err != nil {
		t.Fatalf("claim maintenance state a second time: %v", err)
	}
	if found || claimed != nil {
		t.Fatal("maintenance state was claimed more than once")
	}
}

func TestStoreMaintenanceStateDoesNotReplaceExistingMarker(t *testing.T) {
	dataDir := t.TempDir()
	first := time.Date(2026, time.December, 13, 12, 30, 0, 0, time.UTC)
	created, err := storeMaintenanceState(dataDir, "first", first)
	if err != nil || !created {
		t.Fatalf("store first marker: created=%t err=%v", created, err)
	}
	created, err = storeMaintenanceState(dataDir, "second", first.Add(time.Minute))
	if err != nil {
		t.Fatalf("store second marker: %v", err)
	}
	if created {
		t.Fatal("store replaced an existing maintenance marker")
	}
	state, found, err := claimMaintenanceState(dataDir)
	if err != nil || !found {
		t.Fatalf("claim original marker: found=%t err=%v", found, err)
	}
	if state.Reason != "first" || !state.StartedAt.Equal(first) {
		t.Fatalf("stored marker changed: %#v", state)
	}
}

func TestClaimMaintenanceStatePreservesMalformedMarker(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, maintenanceStateFilename)
	if err := os.WriteFile(path, []byte(`{"started_at":"bad","reason":"operator"}`), 0o600); err != nil {
		t.Fatalf("write malformed marker: %v", err)
	}
	_, found, err := claimMaintenanceState(dataDir)
	if err == nil || found {
		t.Fatalf("claim malformed marker: found=%t err=%v", found, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("malformed marker was removed: %v", err)
	}
}

func TestClaimMaintenanceStateRejectsSymlinkWithoutRemovingTarget(t *testing.T) {
	dataDir := t.TempDir()
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "sentinel.json")
	contents := []byte(`{"started_at":"2026-12-13T12:30:00Z","reason":"operator"}`)
	if err := os.WriteFile(target, contents, 0o600); err != nil {
		t.Fatalf("write external sentinel: %v", err)
	}
	marker := filepath.Join(dataDir, maintenanceStateFilename)
	if err := os.Symlink(target, marker); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}

	_, found, err := claimMaintenanceState(dataDir)
	if err == nil || found {
		t.Fatalf("claim symlink marker: found=%t err=%v, want rejection", found, err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("external sentinel was removed: %v", err)
	}
	if string(got) != string(contents) {
		t.Fatalf("external sentinel changed: got %q, want %q", got, contents)
	}
	if _, err := os.Lstat(marker); err != nil {
		t.Fatalf("symlink marker was unexpectedly removed: %v", err)
	}
}

func TestCompleteMaintenanceRecoveryLogsExitOnceWithCauseAndDuration(t *testing.T) {
	dataDir := newProjectTempDir(t)
	config.SetDataDirOverride(dataDir)
	t.Cleanup(func() { config.SetDataDirOverride("") })
	logDir := filepath.Join(dataDir, "logs")
	manager := logging.NewManager(logDir)
	managerClosed := false
	t.Cleanup(func() {
		if !managerClosed {
			if err := manager.Close(); err != nil {
				t.Errorf("close audit log manager: %v", err)
			}
		}
	})

	serverConfig := config.DefaultServerConfig()
	serverConfig.Server.Maintenance.Notify.OnExit = false
	server := &Server{config: serverConfig, logManager: manager}
	startedAt := time.Now().UTC().Add(-42 * time.Second).Truncate(time.Second)
	server.reportedMaintenanceSince.Store(startedAt.UnixNano())
	server.recordMaintenanceEntry("operator")
	server.completeMaintenanceRecovery("operator_restart", "healthy", false)
	server.completeMaintenanceRecovery("operator_restart", "healthy", false)

	if err := manager.Close(); err != nil {
		t.Fatalf("flush audit log manager: %v", err)
	}
	managerClosed = true
	file, err := os.Open(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatalf("open audit log: %v", err)
	}
	defer file.Close()

	var exits []logging.AuditEntry
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var entry logging.AuditEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatalf("decode audit entry: %v", err)
		}
		if entry.Event == logging.AuditActionMaintenanceExited {
			exits = append(exits, entry)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	if len(exits) != 1 {
		t.Fatalf("maintenance exit events = %d, want exactly one", len(exits))
	}
	exit := exits[0]
	if got := exit.Details["cause"]; got != "operator_restart" {
		t.Errorf("maintenance exit cause = %v, want operator_restart", got)
	}
	duration, ok := exit.Details["duration"].(string)
	if !ok {
		t.Fatalf("maintenance exit duration = %T (%v), want duration string", exit.Details["duration"], exit.Details["duration"])
	}
	parsedDuration, err := time.ParseDuration(duration)
	if err != nil || parsedDuration < 42*time.Second {
		t.Errorf("maintenance exit duration = %q, want at least 42s (err %v)", duration, err)
	}
}

func TestSchemaRecoveryExhaustionRecordsMissingAdminNotification(t *testing.T) {
	dataDir := newProjectTempDir(t)
	config.SetDataDirOverride(dataDir)
	t.Cleanup(func() { config.SetDataDirOverride("") })
	logDir := filepath.Join(dataDir, "logs")
	manager := logging.NewManager(logDir)
	managerClosed := false
	t.Cleanup(func() {
		if !managerClosed {
			if err := manager.Close(); err != nil {
				t.Errorf("close audit log manager: %v", err)
			}
		}
	})

	var logOutput strings.Builder
	originalLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logOutput, nil)))
	t.Cleanup(func() { slog.SetDefault(originalLogger) })

	serverConfig := config.DefaultServerConfig()
	serverConfig.Server.Contact.Admin.Email = ""
	server := &Server{config: serverConfig, logManager: manager}
	retry := database.StartRecoveryRetry(context.Background(), time.Millisecond, 1,
		func(context.Context) error { return context.DeadlineExceeded }, nil, nil)
	server.reportSchemaRecoveryExhaustion(retry)

	if !strings.Contains(logOutput.String(), "self-healing exhaustion email not sent: contact.admin.email is not configured") {
		t.Fatalf("missing administrator email was not logged: %s", logOutput.String())
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("flush audit log manager: %v", err)
	}
	managerClosed = true
	file, err := os.Open(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatalf("open audit log: %v", err)
	}
	defer file.Close()

	var found bool
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var entry logging.AuditEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatalf("decode audit entry: %v", err)
		}
		if entry.Event != logging.AuditActionSelfHealingExhausted {
			continue
		}
		found = true
		if got := entry.Details["notification_reason"]; got != "contact.admin.email is not configured" {
			t.Errorf("notification reason = %v, want missing contact.admin.email", got)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	if !found {
		t.Fatal("self-healing exhaustion audit event was not recorded")
	}
}
