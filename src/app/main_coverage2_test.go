package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/config"
)

// withExitFunc overrides exitFunc to a no-op during the test.
func withExitFunc(t *testing.T) {
	t.Helper()
	orig := exitFunc
	exitFunc = func(int) {}
	t.Cleanup(func() { exitFunc = orig })
}

// withArgs sets os.Args for the duration of a test, restoring on cleanup.
func withArgs(t *testing.T, args []string) {
	t.Helper()
	orig := os.Args
	origRawArgs := processRawArgs
	os.Args = args
	processRawArgs = append([]string(nil), args[1:]...)
	t.Cleanup(func() {
		os.Args = orig
		processRawArgs = origRawArgs
	})
}

// TestShowStatusNotRunning verifies showStatus produces output without panicking.
func TestShowStatusNotRunning(t *testing.T) {
	// showStatus() calls exitFunc(1) when no server is running; without this
	// the real os.Exit(1) would kill the whole test binary.
	withExitFunc(t)
	withArgs(t, []string{"scourli"})
	pidFile := filepath.Join(t.TempDir(), "missing.pid")
	config.SetPIDFileOverride(pidFile)
	t.Cleanup(func() { config.SetPIDFileOverride("") })
	var standardError string
	standardOutput := captureStdout(t, func() {
		standardError = captureStderr(t, showStatus)
	})
	if strings.TrimSpace(standardOutput) == "" {
		t.Error("showStatus produced no stdout status report")
	}
	if standardError == "" {
		t.Error("showStatus produced no stderr reason")
	}
}

// TestRunShellCompletions verifies runShell("completions") calls printCompletions.
func TestRunShellCompletions(t *testing.T) {
	withArgs(t, []string{"scourli", "--shell", "completions"})
	out := captureStdout(t, func() { runShell("completions") })
	if out == "" {
		t.Error("runShell(completions) produced no output")
	}
}

// TestRunShellInit verifies runShell("init") calls printShellInit.
func TestRunShellInit(t *testing.T) {
	withArgs(t, []string{"scourli", "--shell", "init"})
	out := captureStdout(t, func() { runShell("init") })
	if out == "" {
		t.Error("runShell(init) produced no output")
	}
}

// TestRunShellHelp verifies runShell("--help") calls printShellHelp.
func TestRunShellHelp(t *testing.T) {
	withArgs(t, []string{"scourli", "--shell", "--help"})
	out := captureStdout(t, func() { runShell("--help") })
	if out == "" {
		t.Error("runShell(--help) produced no output")
	}
}

// TestRunShellUnknown verifies runShell with an unknown subcommand prints an error.
func TestRunShellUnknown(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--shell", "unknown-xyz"})
	out := captureStderr(t, func() { runShell("unknown-xyz") })
	if out == "" {
		t.Error("runShell(unknown-xyz) expected error output, got none")
	}
}

// TestRunMaintenanceHelp verifies runMaintenance("--help") prints maintenance commands.
func TestRunMaintenanceHelp(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "--help"})
	out := captureStdout(t, func() { runMaintenance("--help") })
	if out == "" {
		t.Error("runMaintenance(help) produced no output")
	}
	for _, want := range []string{
		"backup test [file]",
		"newest full backup",
		"password of an encrypted backup",
		"never reset existing configuration",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("maintenance help is missing %q", want)
		}
	}
	for _, obsolete := range []string{"[--include-ssl]", "[--include-data]", "Reset server configuration"} {
		if strings.Contains(out, obsolete) {
			t.Errorf("maintenance help contains obsolete text %q", obsolete)
		}
	}
}

// TestRunMaintenanceDefault verifies runMaintenance with unknown action prints an error.
func TestRunMaintenanceDefault(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "unknown-xyz-action"})
	out := captureStderr(t, func() { runMaintenance("unknown-xyz-action") })
	if out == "" {
		t.Error("runMaintenance(unknown-xyz-action) expected error output, got none")
	}
}

// TestRunMaintenanceRestoreNoFile verifies runMaintenance("restore") with no filename prints usage.
func TestRunMaintenanceRestoreNoFile(t *testing.T) {
	withExitFunc(t)
	useTemporaryMaintenanceBackupDirectories(t)
	if _, err := backup.NewManager().CreateBackup(""); err != nil {
		t.Fatalf("create temporary restore backup: %v", err)
	}
	withArgs(t, []string{"scourli", "--maintenance", "restore"})
	pipeStdin(t, "no\n")
	out := captureStdout(t, func() { runMaintenance("restore") })
	if !strings.Contains(out, "Restore cancelled") {
		t.Errorf("runMaintenance(restore) without a file did not select the newest backup: %q", out)
	}
}

// TestRunMaintenanceBackupNoPassword verifies runMaintenance("backup") runs without panicking.
func TestRunMaintenanceBackupNoPassword(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "backup"})
	os.Unsetenv("BACKUP_PASSWORD")
	out := captureStdout(t, func() { runMaintenance("backup") })
	if out == "" {
		t.Error("runMaintenance(backup) produced no output")
	}
}

// TestRunUpdateDefault verifies runUpdate with unknown subcommand prints an error.
func TestRunUpdateDefault(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "unknown-xyz"})
	out := captureStdout(t, func() { runUpdate("unknown-xyz") })
	if out == "" {
		t.Error("runUpdate(unknown-xyz) expected error output, got none")
	}
}

// TestRunUpdateBranchNoArgs verifies runUpdate("branch") with no branch name prints usage.
func TestRunUpdateBranchNoArgs(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "branch"})
	out := captureStdout(t, func() { runUpdate("branch") })
	if out == "" {
		t.Error("runUpdate(branch) with no args expected usage output, got none")
	}
}

// TestRunUpdateBranchStable verifies runUpdate("branch") with stable branch succeeds.
func TestRunUpdateBranchStable(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "branch", "stable"})
	out := captureStdout(t, func() { runUpdate("branch") })
	if !strings.Contains(out, "stable") {
		t.Errorf("runUpdate(branch stable) unexpected output: %q", out)
	}
}

// TestRunUpdateBranchBeta verifies runUpdate("branch") with beta branch succeeds.
func TestRunUpdateBranchBeta(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "branch", "beta"})
	out := captureStdout(t, func() { runUpdate("branch") })
	if !strings.Contains(out, "beta") {
		t.Errorf("runUpdate(branch beta) unexpected output: %q", out)
	}
}

// TestRunUpdateBranchInvalid verifies runUpdate("branch") with invalid branch name prints error.
func TestRunUpdateBranchInvalid(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "branch", "invalid-branch"})
	out := captureStdout(t, func() { runUpdate("branch") })
	if out == "" {
		t.Error("runUpdate(branch invalid-branch) expected error output, got none")
	}
}

// TestRunUpdateNotPrivileged verifies runUpdate("yes") runs without panicking.
func TestRunUpdateNotPrivileged(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "yes"})
	out := captureStdout(t, func() { runUpdate("yes") })
	if out == "" {
		t.Error("runUpdate(yes) produced no output")
	}
}

// TestRunServiceHelp verifies runService("--help") prints service commands.
func TestRunServiceHelp(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "--help"})
	out := captureStdout(t, func() { runService("--help") })
	if out == "" {
		t.Error("runService(--help) produced no output")
	}
}

// TestRunServiceDefault verifies runService with unknown action prints an error.
func TestRunServiceDefault(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "unknown-xyz"})
	out := captureStderr(t, func() { runService("unknown-xyz") })
	if out == "" {
		t.Error("runService(unknown-xyz) expected error output, got none")
	}
}

// TestRunServiceRejectsUnlistedStatus verifies service status is available through --status, not --service status.
func TestRunServiceRejectsUnlistedStatus(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "status"})
	out := captureStderr(t, func() { runService("status") })
	if !strings.Contains(out, "status") {
		t.Errorf("runService(status) did not report the unsupported action: %q", out)
	}
}

// TestRunServiceInstallNotPrivileged verifies install checks for privileges.
func TestRunServiceInstallNotPrivileged(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "--install"})
	out := captureStdout(t, func() { runService("--install") })
	if out == "" {
		t.Error("runService(--install) produced no output")
	}
}

// TestRunServiceStart verifies runService("start") runs without panic.
func TestRunServiceStart(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "start"})
	started := false
	captureStdout(t, func() {
		runServiceWithRuntime("start", func() bool { return true }, func() { started = true })
	})
	if !started {
		t.Fatal("container service start did not run the server in the foreground")
	}
}

// TestRunServiceStop verifies runService("stop") runs without panic.
func TestRunServiceStop(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "stop"})
	captureStdout(t, func() { runService("stop") })
}

// TestRunServiceRestart verifies runService("restart") runs without panic.
func TestRunServiceRestart(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "restart"})
	captureStdout(t, func() { runService("restart") })
}

// TestRunServiceReload verifies runService("reload") runs without panic.
func TestRunServiceReload(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "reload"})
	captureStdout(t, func() { runService("reload") })
}

// TestRunServiceUninstall verifies runService("--uninstall") checks privileges.
func TestRunServiceUninstall(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "--uninstall"})
	out := captureStdout(t, func() { runService("--uninstall") })
	if out == "" {
		t.Error("runService(uninstall) produced no output")
	}
}

// TestRunServiceEnableIsRejected verifies that no separate enable action exists.
func TestRunServiceEnableIsRejected(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "enable"})
	out := captureStderr(t, func() { runService("enable") })
	if !strings.Contains(out, "Unknown service action") {
		t.Fatalf("runService(enable) output = %q, want unsupported-action message", out)
	}
}

// TestRunServiceDisable verifies runService("--disable") checks privileges.
func TestRunServiceDisable(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "--disable"})
	captureStdout(t, func() { runService("--disable") })
}

// TestRunMaintenanceMode verifies the configured-mode command returns safely.
func TestRunMaintenanceMode(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "mode", "development"})
	captureStdout(t, func() { runMaintenance("mode") })
}
