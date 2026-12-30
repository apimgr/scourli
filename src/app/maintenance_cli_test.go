package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/owner"
)

func TestSystemOwnerCannotBeDeletedByMaintenanceData(t *testing.T) {
	dataOwner := personalDataOwner{ID: owner.SystemOwnerID}
	if err := deletePersonalData(context.Background(), nil, dataOwner, true); err == nil {
		t.Fatal("maintenance data deletion accepted the system owner")
	}
	if _, err := deleteOwnerData(context.Background(), nil, owner.SystemOwnerID); err == nil {
		t.Fatal("owner data deletion accepted the system owner")
	}
}

func captureMaintenanceOutput(t *testing.T, fn func()) (string, string, int) {
	t.Helper()

	originalStdout, originalStderr, originalExit := os.Stdout, os.Stderr, exitFunc
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		t.Fatalf("create stderr pipe: %v", err)
	}
	os.Stdout, os.Stderr = stdoutWriter, stderrWriter
	exitCode := 0
	exitFunc = func(code int) { exitCode = code }
	t.Cleanup(func() {
		os.Stdout, os.Stderr, exitFunc = originalStdout, originalStderr, originalExit
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
	})

	stdoutDone := make(chan string, 1)
	stderrDone := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(stdoutReader)
		stdoutDone <- string(data)
	}()
	go func() {
		data, _ := io.ReadAll(stderrReader)
		stderrDone <- string(data)
	}()

	fn()
	_ = stdoutWriter.Close()
	_ = stderrWriter.Close()
	stdout, stderr := <-stdoutDone, <-stderrDone
	return stdout, stderr, exitCode
}

func TestMaintenanceUsageErrorsUseStderrAndExitTwo(t *testing.T) {
	tests := []struct {
		name string
		call func()
	}{
		{
			name: "unknown secret action",
			call: func() { runMaintenanceSecret("unknown", "") },
		},
		{
			name: "unknown secret name",
			call: func() { runMaintenanceSecret("rotate", "unknown_secret") },
		},
		{
			name: "unknown token action",
			call: func() { runMaintenanceToken("unknown", "") },
		},
		{
			name: "missing token prefix",
			call: func() { runMaintenanceToken("revoke", "") },
		},
		{
			name: "unknown data action",
			call: func() { runMaintenanceData("unknown", nil) },
		},
		{
			name: "malformed data options",
			call: func() { runMaintenanceData("export", []string{"--unknown"}) },
		},
		{
			name: "unknown compliance action",
			call: func() { runMaintenanceCompliance("unknown") },
		},
		{
			name: "missing configured mode",
			call: func() {
				withArgs(t, []string{"scourli", "--maintenance", "mode"})
				runMaintenance("mode")
			},
		},
		{
			name: "unknown configured mode",
			call: func() {
				withArgs(t, []string{"scourli", "--maintenance", "mode", "staging"})
				runMaintenance("mode")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, stderr, exitCode := captureMaintenanceOutput(t, tt.call)
			if stdout != "" {
				t.Errorf("usage error wrote to stdout: %q", stdout)
			}
			if strings.TrimSpace(stderr) == "" {
				t.Error("usage error did not write a diagnostic and usage to stderr")
			}
			if exitCode != 2 {
				t.Errorf("usage error exit code = %d, want 2", exitCode)
			}
		})
	}
}

func TestMaintenanceModeAuthorization(t *testing.T) {
	tests := []struct {
		name       string
		token      string
		root       bool
		service    bool
		presented  string
		wantAccess bool
	}{
		{name: "root is authorized", root: true, wantAccess: true},
		{name: "service user with token", token: "operator-token", service: true, presented: "operator-token", wantAccess: true},
		{name: "service user with invalid token", token: "operator-token", service: true, presented: "wrong"},
		{name: "service user without token", service: true},
		{name: "other user denied even with token", token: "operator-token", presented: "operator-token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := maintenanceModeAuthorized(tt.token, tt.root, tt.service, tt.presented); got != tt.wantAccess {
				t.Errorf("maintenanceModeAuthorized() = %t, want %t", got, tt.wantAccess)
			}
		})
	}
}

func TestMaintenanceModeConfigFailureUsesExitCode78(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config-as-file")
	if err := os.WriteFile(configPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("create config path blocker: %v", err)
	}
	config.SetConfigDirOverride(configPath)
	t.Cleanup(func() { config.SetConfigDirOverride("") })
	withArgs(t, []string{"scourli", "--maintenance", "mode", "development"})

	_, stderr, exitCode := captureMaintenanceOutput(t, func() { runMaintenance("mode") })
	if exitCode != 78 {
		t.Fatalf("config failure exit code = %d, want 78; stderr=%q", exitCode, stderr)
	}
	if strings.TrimSpace(stderr) == "" {
		t.Fatal("config failure did not print a diagnostic to stderr")
	}
}

func TestParseMaintenanceEmailArgs(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantDryRun bool
		wantTo     string
		wantErr    bool
	}{
		{name: "defaults", args: []string{}},
		{name: "dry run", args: []string{"--dry-run"}, wantDryRun: true},
		{name: "recipient", args: []string{"--to", "operator@example.com"}, wantTo: "operator@example.com"},
		{name: "combined", args: []string{"--to", "operator@example.com", "--dry-run"}, wantDryRun: true, wantTo: "operator@example.com"},
		{name: "missing recipient", args: []string{"--to"}, wantErr: true},
		{name: "unknown option", args: []string{"--force"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotDryRun, gotTo, err := parseMaintenanceEmailArgs(tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseMaintenanceEmailArgs() error = %v, wantErr %t", err, tt.wantErr)
			}
			if gotDryRun != tt.wantDryRun || gotTo != tt.wantTo {
				t.Fatalf("parseMaintenanceEmailArgs() = (%t, %q), want (%t, %q)", gotDryRun, gotTo, tt.wantDryRun, tt.wantTo)
			}
		})
	}
}

func TestMaintenanceAuditActorIsOperator(t *testing.T) {
	if got := maintenanceAuditActor().Type; got != "operator" {
		t.Fatalf("maintenanceAuditActor().Type = %q, want operator", got)
	}
}

func TestSchedulerTaskStateAuditUsesCanonicalEventsAndTransitionDetails(t *testing.T) {
	for _, tt := range []struct {
		action     string
		oldEnabled bool
		newEnabled bool
		wantEvent  logging.AuditAction
	}{
		{action: "enable", oldEnabled: false, newEnabled: true, wantEvent: logging.AuditActionSchedulerTaskEnabled},
		{action: "disable", oldEnabled: true, newEnabled: false, wantEvent: logging.AuditActionSchedulerTaskDisabled},
	} {
		event, details := schedulerTaskStateAudit(tt.action, tt.oldEnabled, tt.newEnabled)
		if event != tt.wantEvent {
			t.Errorf("schedulerTaskStateAudit(%q) event = %q, want %q", tt.action, event, tt.wantEvent)
		}
		if details["source"] != "cli" || details["old_enabled"] != tt.oldEnabled || details["new_enabled"] != tt.newEnabled {
			t.Errorf("schedulerTaskStateAudit(%q) details = %#v", tt.action, details)
		}
	}
}

func TestSchedulerTaskConfigIncludesDatabaseCheck(t *testing.T) {
	tasks := &config.SchedulerConfig{DatabaseCheck: config.TaskConfig{Enabled: true}}
	got, err := schedulerTaskConfig(tasks, "database_check")
	if err != nil {
		t.Fatalf("schedulerTaskConfig(database_check): %v", err)
	}
	if got != &tasks.DatabaseCheck || !got.Enabled {
		t.Fatalf("database_check config = %#v, want configured DatabaseCheck value %#v", got, tasks.DatabaseCheck)
	}
}

func TestSchedulerTaskConfigIncludesPublicIPRefresh(t *testing.T) {
	tasks := &config.SchedulerConfig{PublicIPRefresh: config.TaskConfig{Enabled: true}}
	got, err := schedulerTaskConfig(tasks, "public_ip_refresh")
	if err != nil {
		t.Fatalf("schedulerTaskConfig(public_ip_refresh): %v", err)
	}
	if got != &tasks.PublicIPRefresh || !got.Enabled {
		t.Fatalf("public_ip_refresh config = %#v, want configured PublicIPRefresh value %#v", got, tasks.PublicIPRefresh)
	}
}

func TestMaintenanceSchedulerStatusUsesCanonicalValues(t *testing.T) {
	for _, status := range []string{"success", "failed", "skipped", "running", "interrupted"} {
		if got := maintenanceSchedulerStatus(status); got == serverCLIText("server_cli.maintenance.scheduler_status_unknown") {
			t.Errorf("maintenanceSchedulerStatus(%q) returned unknown label", status)
		}
	}
	for _, status := range []string{"", "retrying", "future-status"} {
		if got := maintenanceSchedulerStatus(status); got != serverCLIText("server_cli.maintenance.scheduler_status_unknown") {
			t.Errorf("maintenanceSchedulerStatus(%q) = %q, want localized unknown label", status, got)
		}
	}
}
