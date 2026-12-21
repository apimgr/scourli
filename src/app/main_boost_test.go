package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/config"
)

// ============================================================
// handleLegacyArgs
// Covers the --help, --version, --config-info, --status,
// --service/missing-subcommand, --maintenance/missing-subcommand,
// --update, --shell, --daemon and default branches.
// ============================================================

func TestHandleLegacyArgsHelp(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--help"})
	out := captureStdout(t, handleLegacyArgs)
	if !strings.Contains(out, "--version") {
		t.Errorf("handleLegacyArgs(--help) missing --version in output: %q", out)
	}
}

func TestHandleLegacyArgsVersion(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--version"})
	out := captureStdout(t, handleLegacyArgs)
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(--version) produced no output")
	}
}

func TestHandleLegacyArgsShortVersion(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "-v"})
	out := captureStdout(t, handleLegacyArgs)
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(-v) produced no output")
	}
}

func TestHandleLegacyArgsShortHelp(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "-h"})
	out := captureStdout(t, handleLegacyArgs)
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(-h) produced no output")
	}
}

func TestHandleLegacyArgsStatus(t *testing.T) {
	// showStatus() calls exitFunc(1) when no server is running; without this
	// the real os.Exit(1) would kill the whole test binary.
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--status"})
	out := captureStderr(t, handleLegacyArgs)
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(--status) produced no output")
	}
}

func TestHandleLegacyArgsServiceMissingSubcmd(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service"})
	// No panic is the contract; the function logs to slog.Error (stderr)
	handleLegacyArgs()
}

func TestHandleLegacyArgsServiceWithSubcmd(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--service", "--help"})
	out := captureStdout(t, handleLegacyArgs)
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(--service --help) produced no output")
	}
}

func TestHandleLegacyArgsMaintenanceMissingSubcmd(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance"})
	// No panic is the contract; the function logs to slog.Error (stderr)
	handleLegacyArgs()
}

func TestHandleLegacyArgsMaintenanceWithSubcmd(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "--help"})
	out := captureStdout(t, handleLegacyArgs)
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(--maintenance help) produced no output")
	}
}

func TestHandleLegacyArgsUpdateCheck(t *testing.T) {
	// Use "check" (read-only) instead of bare --update which defaults to "yes"
	// and would attempt a real download+install when running as root in Docker.
	withArgs(t, []string{"scourli", "--update", "check"})
	withExitFunc(t)
	out := captureStdout(t, handleLegacyArgs)
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(--update check) produced no output")
	}
}

func TestHandleLegacyArgsUpdateWithSubcmd(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "help"})
	out := captureStdout(t, handleLegacyArgs)
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(--update help) produced no output")
	}
}

func TestHandleLegacyArgsShellDefault(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--shell"})
	out := captureStdout(t, handleLegacyArgs)
	// --help path; output expected
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(--shell) produced no output")
	}
}

func TestHandleLegacyArgsShellWithSubcmd(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--shell", "--help"})
	out := captureStdout(t, handleLegacyArgs)
	if strings.TrimSpace(out) == "" {
		t.Error("handleLegacyArgs(--shell --help) produced no output")
	}
}

// TestHandleLegacyArgsDaemon is intentionally omitted.
// The --daemon path in handleLegacyArgs calls daemonize() then runServer().
// _DAEMON_CHILD=1 makes daemonize() return nil (child path), which causes
// runServer() to start a real HTTP server that never exits — hanging the test.
// The daemonize() function itself is covered by TestDaemonizeAlreadyChild.

func TestHandleLegacyArgsUnknown(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--completely-unknown-flag-xyz"})
	// Logs to slog.Error; no panic
	handleLegacyArgs()
}

// ============================================================
// runUpdate — check, branch, and help branches
// These may make network calls; we only verify no panic + some output.
// ============================================================

func TestRunUpdateHelp(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "help"})
	out := captureStdout(t, func() { runUpdate("help") })
	if !strings.Contains(out, "check") {
		t.Errorf("runUpdate(help) expected 'check' in output, got: %q", out)
	}
}

func TestRunUpdateHelpAlias(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "--help"})
	out := captureStdout(t, func() { runUpdate("--help") })
	if strings.TrimSpace(out) == "" {
		t.Error("runUpdate(--help) produced no output")
	}
}

func TestRunUpdateRejectsRollbackSubcommand(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "rollback"})
	out := captureStderr(t, func() { runUpdate("rollback") })
	if !strings.Contains(out, "Unknown subcommand") {
		t.Errorf("runUpdate(rollback) output = %q, want unknown subcommand", out)
	}
}

func TestRunUpdateBranchDailyAliasStoresCanonicalChannel(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "branch", "daily"})
	parent := filepath.Join(os.TempDir(), config.ProjectOrg)
	if err := os.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	configDir, err := os.MkdirTemp(parent, config.InternalName+"-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(configDir); err != nil {
			t.Errorf("remove test config directory: %v", err)
		}
	})
	if err := config.DefaultServerConfig().SaveServerConfigToFile(filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatal(err)
	}
	config.SetConfigDirOverride(configDir)
	t.Cleanup(func() { config.SetConfigDirOverride("") })
	out := captureStdout(t, func() { runUpdate("branch") })
	if !strings.Contains(out, "devel (nightly build") {
		t.Errorf("runUpdate(branch daily) expected canonical devel description, got: %q", out)
	}
}

// ============================================================
// runMaintenance — pgp sub-branches
// ============================================================

func TestRunMaintenancePGPHelp(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "help"})
	out := captureStdout(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp help) produced no output")
	}
}

func TestRunMaintenancePGPEmpty(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp"})
	out := captureStdout(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp) with no subcommand produced no output")
	}
}

func TestRunMaintenancePGPGenerate(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "generate"})
	out := captureStdout(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp generate) produced no output")
	}
}

func TestRunMaintenancePGPRotate(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "rotate"})
	out := captureStdout(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp rotate) produced no output")
	}
}

func TestRunMaintenancePGPPublish(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "publish"})
	out := captureStdout(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp publish) produced no output")
	}
}

func TestRunMaintenancePGPExportPublic(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "export", "public"})
	out := captureStdout(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp export public) produced no output")
	}
}

func TestRunMaintenancePGPExportPrivate(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "export", "private"})
	out := captureStderr(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp export private) produced no output")
	}
}

func TestRunMaintenancePGPExportNoKeyType(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "export"})
	out := captureStderr(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp export) with no key type produced no output")
	}
}

func TestRunMaintenancePGPImport(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "import"})
	out := captureStderr(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp import) produced no output")
	}
}

func TestRunMaintenancePGPDelete(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "delete"})
	out := captureStdout(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp delete) produced no output")
	}
}

func TestRunMaintenancePGPUnknown(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "unknown-action"})
	out := captureStderr(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp unknown-action) produced no output")
	}
}

func TestRunMaintenancePGPHelpFlag(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "pgp", "--help"})
	out := captureStdout(t, func() { runMaintenance("pgp") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(pgp --help) produced no output")
	}
}

func TestRunMaintenanceHelpFlag(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "--help"})
	out := captureStdout(t, func() { runMaintenance("--help") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(--help) produced no output")
	}
}

// ============================================================
// daemonize — Windows early-return and already-daemon-child paths
// ============================================================

func TestDaemonizeWindowsNoop(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific path")
	}
	// On Windows daemonize() just prints a warning and returns nil
	err := daemonize()
	if err != nil {
		t.Errorf("daemonize() on Windows returned error: %v", err)
	}
}

func TestDaemonizeAlreadyChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-only path")
	}
	orig, had := os.LookupEnv("_DAEMON_CHILD")
	os.Setenv("_DAEMON_CHILD", "1")
	t.Cleanup(func() {
		if had {
			os.Setenv("_DAEMON_CHILD", orig)
		} else {
			os.Unsetenv("_DAEMON_CHILD")
		}
	})
	err := daemonize()
	if err != nil {
		t.Errorf("daemonize() as daemon child returned error: %v", err)
	}
}

// ============================================================
// runShell — help alias ("help" without leading --)
// ============================================================

func TestRunShellHelpAlias(t *testing.T) {
	withArgs(t, []string{"scourli", "--shell", "help"})
	out := captureStdout(t, func() { runShell("help") })
	if strings.TrimSpace(out) == "" {
		t.Error("runShell(help) produced no output")
	}
}

// ============================================================
// printShellInit — unsupported shell
// ============================================================

func TestPrintShellInitUnsupported(t *testing.T) {
	withExitFunc(t)
	out := captureStderr(t, func() { printShellInit("search", "tcsh") })
	if strings.TrimSpace(out) == "" {
		t.Error("printShellInit(tcsh) expected error output, got none")
	}
}

// ============================================================
// runMaintenance — update alias (delegates to runUpdate("yes"))
// ============================================================

func TestRunMaintenanceUpdateAlias(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "update"})
	out := captureStdout(t, func() { runMaintenance("update") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(update) produced no output")
	}
}

// ============================================================
// runMaintenance — setup when not first-run and not root
// ============================================================

func TestRunMaintenanceSetupNotFirstRunNotRoot(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "setup"})
	out := captureStdout(t, func() { runMaintenance("setup") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(setup) produced no output")
	}
}

// ============================================================
// runUpdate — check branch (network; ok if error)
// ============================================================

func TestRunUpdateCheck(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "check"})
	out := captureStdout(t, func() { runUpdate("check") })
	if strings.TrimSpace(out) == "" {
		t.Error("runUpdate(check) produced no output")
	}
}

func TestRunUpdateListIsRejected(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--update", "list"})
	out := captureStderr(t, func() { runUpdate("list") })
	if !strings.Contains(out, "Unknown subcommand") {
		t.Fatalf("runUpdate(list) output = %q, want unsupported-subcommand message", out)
	}
}

// ============================================================
// runMaintenance backup — legacy BACKUP_PASSWORD is ignored
// ============================================================

func TestRunMaintenanceBackupWithPassword(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--maintenance", "backup"})

	orig, had := os.LookupEnv("BACKUP_PASSWORD")
	os.Setenv("BACKUP_PASSWORD", "test-secret-password")
	t.Cleanup(func() {
		if had {
			os.Setenv("BACKUP_PASSWORD", orig)
		} else {
			os.Unsetenv("BACKUP_PASSWORD")
		}
	})

	out := captureStdout(t, func() { runMaintenance("backup") })
	if strings.TrimSpace(out) == "" {
		t.Error("runMaintenance(backup) with legacy BACKUP_PASSWORD produced no output")
	}
	if !strings.Contains(out, "Backup encryption: DISABLED") {
		t.Errorf("legacy BACKUP_PASSWORD enabled backup encryption without the configured secret: %q", out)
	}
}

// ============================================================
// showStatus — running process path
// Write the current test process's PID into a temp file, then override
// a PID file override so showStatus finds the current process.
// ============================================================

func TestShowStatusRunningProcess(t *testing.T) {
	if config.IsRunningInContainer() {
		t.Skip("PID files are disabled in containers by specification")
	}
	withArgs(t, []string{"scourli"})
	withExitFunc(t)

	pid := os.Getpid()
	tmpDir := t.TempDir()
	pidFile := tmpDir + "/test.pid"

	// Write "pid\n" without importing fmt — use Sprintf via the existing fmt import
	pidStr := pidIntToString(pid)
	if err := os.WriteFile(pidFile, []byte(pidStr+"\n"), 0644); err != nil {
		t.Skip("cannot write PID file: " + err.Error())
	}

	config.SetPIDFileOverride(pidFile)
	t.Cleanup(func() { config.SetPIDFileOverride("") })
	originalPIDEnabled := config.PIDFileEnabled()
	config.SetPIDFileEnabled(true)
	t.Cleanup(func() { config.SetPIDFileEnabled(originalPIDEnabled) })

	out := captureStdout(t, showStatus)
	if strings.TrimSpace(out) == "" {
		t.Error("showStatus produced no output even with PID file present")
	}
	// When the PID is found and alive, status must say "Running"
	if !strings.Contains(out, "Running") {
		t.Errorf("showStatus expected 'Running' when current PID is in file, got: %q", out)
	}
}

func TestIsHealthyStatusDistinguishesDegradedAndUnhealthy(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		code       int
		status     *internalHealthStatus
		wantHealth bool
	}{
		{name: "healthy", code: 200, status: &internalHealthStatus{Status: "healthy"}, wantHealth: true},
		{name: "degraded", code: 200, status: &internalHealthStatus{Status: "degraded"}},
		{name: "unhealthy response", code: 503, status: &internalHealthStatus{Status: "unhealthy"}},
		{name: "missing report", code: 200},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := isHealthyStatus(testCase.code, testCase.status); got != testCase.wantHealth {
				t.Fatalf("isHealthyStatus() = %t, want %t", got, testCase.wantHealth)
			}
		})
	}
}

// pidIntToString converts an int PID to its decimal string representation
// without importing strconv (which the project forbids for bool parsing but
// is fine for ints; we avoid it here for simplicity).
func pidIntToString(pid int) string {
	if pid == 0 {
		return "0"
	}
	digits := make([]byte, 0, 10)
	for pid > 0 {
		digits = append([]byte{byte('0' + pid%10)}, digits...)
		pid /= 10
	}
	return string(digits)
}

// ============================================================
// runMaintenance restore — no file but with backups listed
// ============================================================

func TestRunMaintenanceRestoreNoFileShowsHelp(t *testing.T) {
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
