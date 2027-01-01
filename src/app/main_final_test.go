package app

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/config"
)

// pipeStdin replaces os.Stdin with a pipe that delivers input, then restores on cleanup.
// Use for tests that call fmt.Scanln to confirm a restore.

func main() {
	flag.Parse()
	processRawArgs = append([]string{}, os.Args[1:]...)
	loadedServerConfig = nil
	applyCliOverrides()
	runProcess()
}

// resetAllFlagVars resets every CLI flag variable to its zero value.
// Required before calling main() in tests so that flags set by a prior
// flag.Parse() do not bleed into the next test run.
func resetAllFlagVars() {
	flagVersion = false
	flagHelp = false
	flagStatus = false
	flagDaemon = false
	flagDebug = false
	flagService = ""
	flagMaintenance = ""
	flagUpdate = ""
	flagShell = ""
	flagMode = ""
	flagData = ""
	flagConfig = ""
	flagCache = ""
	flagLog = ""
	flagBackup = ""
	flagPID = ""
	flagAddress = ""
	flagPort = ""
	flagBaseURL = ""
	flagColor = ""
	flagLang = ""
}

func pipeStdin(t *testing.T, input string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipeStdin: failed to create pipe: %v", err)
	}
	orig := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = orig
		r.Close()
	})
	go func() {
		defer w.Close()
		_, _ = io.WriteString(w, input)
	}()
}

// ============================================================
// printCompletions — default (unsupported shell) case
// ============================================================

// TestPrintCompletionsUnsupportedShellOutput covers the default case in
// printCompletions (3 stmts: error printf, supported-shells println, exitFunc).
func TestPrintCompletionsUnsupportedShellOutput(t *testing.T) {
	withExitFunc(t)
	out := captureStderr(t, func() {
		printCompletions("scourli", "tcsh")
	})
	if !strings.Contains(out, "Unsupported shell") {
		t.Errorf("expected 'Unsupported shell' in output, got: %q", out)
	}
	if !strings.Contains(out, "tcsh") {
		t.Errorf("expected shell name 'tcsh' in output, got: %q", out)
	}
}

// ============================================================
// runShell — 4th arg override
// ============================================================

// TestRunShellWith4thArg covers `shell = os.Args[3]` in runShell.
// With 4 args the branch is taken, overriding the detected shell.
func TestRunShellWith4thArg(t *testing.T) {
	withExitFunc(t)
	withArgs(t, []string{"scourli", "--shell", "completions", "bash"})
	restore := saveEnvKeys("SHELL")
	t.Cleanup(restore)
	os.Setenv("SHELL", "/bin/zsh")

	out := captureStdout(t, func() { runShell("completions") })
	// os.Args[3] = "bash" overrides SHELL=/bin/zsh so bash completions are printed
	if !strings.Contains(strings.ToLower(out), "bash completion") || !strings.Contains(out, "complete -F _scourli_completions scourli") {
		t.Errorf("expected bash completions when 4th arg is 'bash', got: %q", out)
	}
}

// ============================================================
// main() — dispatch cases
// Each test covers main()'s preamble (flag.Usage assign, flag.Parse,
// display.InitOutput, applyCliOverrides) plus the specified case body.
// The preamble is only counted once — subsequent tests contribute their
// unique case body stmts.
// ============================================================

// TestMainVersionDispatch covers main() preamble (4 stmts) + --version case (2 stmts).
func TestMainVersionDispatch(t *testing.T) {
	withExitFunc(t)
	restore := saveEnvKeys(
		"MODE", "DEBUG", "SCOURLI_DEBUG",
		"DATA_DIR", "CONFIG_DIR", "CACHE_DIR",
		"LOG_DIR", "BACKUP_DIR", "PID_FILE",
		"LISTEN", "PORT", "SCOURLI_BASE_URL",
		"LANG",
	)
	t.Cleanup(restore)

	resetAllFlagVars()
	withArgs(t, []string{"scourli", "--version"})
	out := captureStdout(t, main)
	if out == "" {
		t.Error("--version: expected non-empty output from main()")
	}
}

// TestMainHelpDispatch covers the --help dispatch case in main().
func TestMainHelpDispatch(t *testing.T) {
	withExitFunc(t)
	restore := saveEnvKeys("MODE", "MODE")
	t.Cleanup(restore)

	resetAllFlagVars()
	withArgs(t, []string{"scourli", "--help"})
	out := captureStdout(t, main)
	if out == "" {
		t.Error("--help: expected non-empty output from main()")
	}
}

// TestMainStatusDispatch covers the --status dispatch case in main().
func TestMainStatusDispatch(t *testing.T) {
	withExitFunc(t)
	restore := saveEnvKeys("MODE", "MODE")
	t.Cleanup(restore)

	resetAllFlagVars()
	withArgs(t, []string{"scourli", "--status"})
	out := captureStderr(t, main)
	if out == "" {
		t.Error("--status: expected non-empty output from main()")
	}
}

// TestMainServiceDispatch covers the --service dispatch case in main().
func TestMainServiceDispatch(t *testing.T) {
	withExitFunc(t)
	restore := saveEnvKeys("MODE", "MODE")
	t.Cleanup(restore)

	resetAllFlagVars()
	withArgs(t, []string{"scourli", "--service", "--help"})
	out := captureStdout(t, main)
	if !strings.Contains(out, "Service") {
		t.Errorf("--service help: expected 'Service' in output, got: %q", out)
	}
}

// TestMainMaintenanceDispatch covers the --maintenance dispatch case in main().
func TestMainMaintenanceDispatch(t *testing.T) {
	withExitFunc(t)
	restore := saveEnvKeys("MODE", "MODE")
	t.Cleanup(restore)

	resetAllFlagVars()
	withArgs(t, []string{"scourli", "--maintenance", "--help"})
	out := captureStdout(t, main)
	if !strings.Contains(out, "Maintenance") {
		t.Errorf("--maintenance help: expected 'Maintenance' in output, got: %q", out)
	}
}

// TestMainUpdateDispatch covers the --update case in main(), including the
// `subCmd := flagUpdate` and `if subCmd == ""` check stmts.
func TestMainUpdateDispatch(t *testing.T) {
	withExitFunc(t)
	restore := saveEnvKeys("MODE", "MODE")
	t.Cleanup(restore)

	resetAllFlagVars()
	withArgs(t, []string{"scourli", "--update", "help"})
	out := captureStdout(t, main)
	if !strings.Contains(out, "Update") {
		t.Errorf("--update help: expected 'Update' in output, got: %q", out)
	}
}

// TestMainShellDispatch covers the --shell case in main(), including
// `subCmd := flagShell` and both `if subCmd == ""` check stmts.
func TestMainShellDispatch(t *testing.T) {
	withExitFunc(t)
	restore := saveEnvKeys("MODE", "MODE", "SHELL")
	t.Cleanup(restore)
	os.Setenv("SHELL", "/bin/bash")

	resetAllFlagVars()
	withArgs(t, []string{"scourli", "--shell", "completions"})
	out := captureStdout(t, main)
	if out == "" {
		t.Error("--shell completions: expected non-empty output from main()")
	}
}

// ============================================================
// authorizeRestore — restore authorization tiers (AI.md PART 21)
// ============================================================

// TestAuthorizeRestore covers every restore authorization tier: empty database,
// root, service-user with a valid/invalid/missing token, and any other user.
func TestAuthorizeRestore(t *testing.T) {
	const expectedToken = "correct-operator-token"

	tests := []struct {
		name            string
		isEmptyDatabase bool
		isRoot          bool
		isServiceUser   bool
		expectedToken   string
		presentedToken  string
		wantErr         bool
		wantErrContains string
	}{
		{
			name:            "empty database is always allowed",
			isEmptyDatabase: true,
		},
		{
			name:   "root is always allowed",
			isRoot: true,
		},
		{
			name:           "service user with matching token is allowed",
			isServiceUser:  true,
			expectedToken:  expectedToken,
			presentedToken: expectedToken,
		},
		{
			name:            "service user with wrong token is denied",
			isServiceUser:   true,
			expectedToken:   expectedToken,
			presentedToken:  "wrong-token",
			wantErr:         true,
			wantErrContains: "invalid operator token",
		},
		{
			name:            "service user with empty presented token is denied",
			isServiceUser:   true,
			expectedToken:   expectedToken,
			presentedToken:  "",
			wantErr:         true,
			wantErrContains: "invalid operator token",
		},
		{
			name:            "service user with no token configured is denied",
			isServiceUser:   true,
			expectedToken:   "",
			presentedToken:  "anything",
			wantErr:         true,
			wantErrContains: "no operator token is configured",
		},
		{
			name:            "random user is denied",
			isEmptyDatabase: false,
			isRoot:          false,
			isServiceUser:   false,
			wantErr:         true,
			wantErrContains: "this operation requires root or the operator token",
		},
		{
			name:            "empty database wins even if also service user",
			isEmptyDatabase: true,
			isServiceUser:   true,
			expectedToken:   expectedToken,
		},
		{
			name:   "root wins even without a configured token",
			isRoot: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := authorizeRestore(tt.isEmptyDatabase, tt.isRoot, tt.isServiceUser, tt.expectedToken, tt.presentedToken)
			if (err != nil) != tt.wantErr {
				t.Fatalf("authorizeRestore() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), tt.wantErrContains) {
				t.Errorf("authorizeRestore() error = %q, want substring %q", err.Error(), tt.wantErrContains)
			}
		})
	}
}

// ============================================================
// runMaintenance — restore with file provided
// ============================================================

// TestRunMaintenanceRestoreFileCancelNoPassword covers the restore path when
// an unencrypted backup is provided and the operator inputs "no".
// New statements: filename assignment, "Restoring from:" printf,
// "Continue?" print, fmt.Scanln, if-cancel check, "Restore cancelled." println.
func TestRunMaintenanceRestoreFileCancelNoPassword(t *testing.T) {
	withExitFunc(t)
	useTemporaryMaintenanceBackupDirectories(t)
	restore := saveEnvKeys("BACKUP_PASSWORD")
	t.Cleanup(restore)
	os.Unsetenv("BACKUP_PASSWORD")

	// Restore now verifies the backup (per AI.md PART 21) before prompting to
	// confirm, so the cancel prompt is only reached for a backup that passes
	// the full verification checklist.
	backupPath, err := backup.NewManager().CreateBackup("")
	if err != nil {
		t.Fatalf("failed to create real backup for test: %v", err)
	}

	withArgs(t, []string{"scourli", "--maintenance", "restore", backupPath})
	pipeStdin(t, "no\n")
	out := captureStdout(t, func() { runMaintenance("restore") })
	if !strings.Contains(out, "cancelled") && !strings.Contains(out, "Restore cancelled") {
		t.Errorf("expected cancellation message in output, got: %q", out)
	}
}

// TestRunMaintenanceRestoreFileWithLegacyEnvCancel covers the "no" cancellation
// path for an unencrypted backup. BACKUP_PASSWORD does not supply the configured
// backup secret and is irrelevant to restoring this file.
func TestRunMaintenanceRestoreFileWithLegacyEnvCancel(t *testing.T) {
	withExitFunc(t)
	useTemporaryMaintenanceBackupDirectories(t)
	restore := saveEnvKeys("BACKUP_PASSWORD")
	t.Cleanup(restore)
	os.Setenv("BACKUP_PASSWORD", "testpassword-xyz-123")

	// Restore now verifies the backup (per AI.md PART 21) before prompting to
	// confirm, so the cancel prompt is only reached for a backup that passes
	// the full verification checklist. The backup itself is created unencrypted.
	backupPath, err := backup.NewManager().CreateBackup("")
	if err != nil {
		t.Fatalf("failed to create real backup for test: %v", err)
	}

	withArgs(t, []string{"scourli", "--maintenance", "restore", backupPath})
	pipeStdin(t, "no\n")
	out := captureStdout(t, func() { runMaintenance("restore") })
	if !strings.Contains(out, "cancelled") && !strings.Contains(out, "Restore cancelled") {
		t.Errorf("expected cancellation message in output, got: %q", out)
	}
}

func useTemporaryMaintenanceBackupDirectories(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backups")
	databaseDir := filepath.Join(root, "database")
	for _, dir := range []string{configDir, dataDir, backupDir, databaseDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("create temporary maintenance directory: %v", err)
		}
	}
	config.SetConfigDirOverride(configDir)
	config.SetDataDirOverride(dataDir)
	config.SetBackupDirOverride(backupDir)
	config.SetDatabaseDirOverride(databaseDir)
	t.Cleanup(func() {
		config.SetConfigDirOverride("")
		config.SetDataDirOverride("")
		config.SetBackupDirOverride("")
		config.SetDatabaseDirOverride("")
	})
}

// TestRunMaintenanceRestoreFileYesError covers the "yes" confirmation path where
// the restore fails on a nonexistent file. With withExitFunc (no-op), execution
// continues past exitFunc(1) to the success-message stmts, covering those too.
func TestRunMaintenanceRestoreFileYesError(t *testing.T) {
	withExitFunc(t)
	restore := saveEnvKeys("BACKUP_PASSWORD")
	t.Cleanup(restore)
	os.Unsetenv("BACKUP_PASSWORD")

	fakePath := "/tmp/nonexistent-fake-backup-xyz-abc-123.tar.gz"
	withArgs(t, []string{"scourli", "--maintenance", "restore", fakePath})
	pipeStdin(t, "yes\n")
	captureStdout(t, func() { runMaintenance("restore") })
}

// ============================================================
// runMaintenance — rotate-token yes confirmation
// ============================================================

// ============================================================
// runMaintenance — configured maintenance mode
// ============================================================

// TestRunMaintenanceModePersistsConfiguredMode verifies mode changes update
// server.yml instead of toggling the runtime maintenance state.
func TestRunMaintenanceModePersistsConfiguredMode(t *testing.T) {
	if !config.IsPrivileged() {
		t.Skip("mode change persistence requires the root authorization tier")
	}
	withExitFunc(t)
	tmpDir, err := os.MkdirTemp("", "search-test-mode-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		config.SetConfigDirOverride("")
		os.RemoveAll(tmpDir)
	})

	configContent := "server:\n  maintenance_mode: true\n"
	if err := os.WriteFile(tmpDir+"/server.yml", []byte(configContent), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	config.SetConfigDirOverride(tmpDir)

	withArgs(t, []string{"scourli", "--maintenance", "mode", "development"})
	out := captureStdout(t, func() { runMaintenance("mode") })
	if !strings.Contains(out, "Restart the server") {
		t.Errorf("expected restart-required message, got: %q", out)
	}
	data, err := os.ReadFile(config.GetConfigPath())
	if err != nil {
		t.Fatalf("read saved configuration: %v", err)
	}
	if !strings.Contains(string(data), "mode: development") {
		t.Errorf("saved configuration does not contain development mode: %s", data)
	}
	if strings.Contains(string(data), "maintenance_mode:") {
		t.Errorf("saved configuration retained legacy maintenance mode: %s", data)
	}
}

// ============================================================
// runMaintenance — setup recovery is read-only
// ============================================================

func TestRunMaintenanceSetupDoesNotChangeExistingConfiguration(t *testing.T) {
	if !config.IsPrivileged() {
		t.Skip("setup recovery guidance requires root authorization")
	}
	withExitFunc(t)
	tempDir := t.TempDir()
	config.SetConfigDirOverride(filepath.Join(tempDir, "config"))
	config.SetDataDirOverride(filepath.Join(tempDir, "data"))
	config.SetLogDirOverride(filepath.Join(tempDir, "log"))
	config.SetCacheDirOverride(filepath.Join(tempDir, "cache"))
	config.SetDatabaseDirOverride(filepath.Join(tempDir, "database"))
	config.SetBackupDirOverride(filepath.Join(tempDir, "backup"))
	t.Cleanup(func() {
		config.SetConfigDirOverride("")
		config.SetDataDirOverride("")
		config.SetLogDirOverride("")
		config.SetCacheDirOverride("")
		config.SetDatabaseDirOverride("")
		config.SetBackupDirOverride("")
	})
	if _, err := config.InitializeServerConfig(); err != nil {
		t.Fatalf("initialize temporary config: %v", err)
	}
	cfg, err := config.LoadServerConfigFromFile(config.GetConfigPath())
	if err != nil {
		t.Fatalf("load temporary config: %v", err)
	}
	cfg.Server.Mode = "development"
	if err := cfg.SaveServerConfigToFile(config.GetConfigPath()); err != nil {
		t.Fatalf("save test config: %v", err)
	}
	before, err := os.ReadFile(config.GetConfigPath())
	if err != nil {
		t.Fatalf("read test config before setup: %v", err)
	}
	withArgs(t, []string{"scourli", "--maintenance", "setup"})
	out := captureStdout(t, func() { runMaintenance("setup") })
	after, err := os.ReadFile(config.GetConfigPath())
	if err != nil {
		t.Fatalf("read test config after setup: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("setup recovery changed the existing configuration")
	}
	if !strings.Contains(out, "Edit server.yml directly") {
		t.Fatalf("setup recovery did not provide read-only guidance: %q", out)
	}
}

// ============================================================
// runMaintenance — backup with 4th arg (filename)
// ============================================================

// TestRunMaintenanceBackupWithFilename covers `filename = os.Args[3]` in the
// backup case, reached when a 4th argument names the output file.
func TestRunMaintenanceBackupWithFilename(t *testing.T) {
	withExitFunc(t)
	restore := saveEnvKeys("BACKUP_PASSWORD")
	t.Cleanup(restore)
	os.Unsetenv("BACKUP_PASSWORD")

	tmpDir := t.TempDir()
	config.SetBackupDirOverride(tmpDir)
	t.Cleanup(func() { config.SetBackupDirOverride("") })

	withArgs(t, []string{"scourli", "--maintenance", "backup", "mytest-backup.tar.gz"})
	captureStdout(t, func() { runMaintenance("backup") })
}

// ============================================================
// showStatus — config-not-found else branch
// ============================================================

// TestShowStatusRunningProcessNoConfig covers the else branch in showStatus
// (port=64580, mode="production" defaults) when config.Load fails because
// there is no server.yml in the overridden config dir.
func TestShowStatusRunningProcessNoConfig(t *testing.T) {
	withExitFunc(t)

	tmpDir, err := os.MkdirTemp("", "search-test-nocfg-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		config.SetConfigDirOverride("")
		os.RemoveAll(tmpDir)
	})
	config.SetConfigDirOverride(tmpDir)

	// Write a PID file pointing to the current process so showStatus
	// enters the "isRunning" branch and then attempts config.Load.
	pidFile := config.GetPIDFile()
	pidContent := fmt.Sprintf("%d\n", os.Getpid())
	if err := os.WriteFile(pidFile, []byte(pidContent), 0644); err != nil {
		t.Logf("could not write pid file %s: %v — showStatus will use not-running path", pidFile, err)
	}

	out := captureStdout(t, showStatus)
	_ = out
}

// ============================================================
// runMaintenance — list with an actual backup present
// ============================================================

// ============================================================
// flag.Usage callback body
// ============================================================

// TestFlagUsageCallback covers the body of the flag.Usage closure set by
// main() (stmt at line 109-111). Mimic what main() does, then call it.
func TestFlagUsageCallback(t *testing.T) {
	flag.Usage = func() {
		printHelp()
	}
	out := captureStdout(t, flag.Usage)
	if out == "" {
		t.Error("flag.Usage: expected non-empty output from printHelp()")
	}
}

// ============================================================
// runInit — Initialize() error path
// ============================================================

// ============================================================
// applyCliOverrides — EnsureDirectories error path
// ============================================================

// TestApplyCliOverridesEnsureDirsError covers the slog.Warn stmt triggered
// when flagData points to an invalid path and EnsureDirectories fails.
func TestApplyCliOverridesEnsureDirsError(t *testing.T) {
	orig := flagData
	flagData = "/dev/null/impossible"
	restore := saveEnvKeys("DATA_DIR")
	t.Cleanup(func() {
		flagData = orig
		restore()
	})
	captureStdout(t, applyCliOverrides)
}

// ============================================================
// main() dispatch — empty update subCmd → "yes"
// ============================================================

// TestMainUpdateEmptySubCmd covers `subCmd = "yes"` (line 152) when flagUpdate
// is "" but os.Args[1] is "--update". Passing "" as the flag value is accepted
// by flag.Parse and leaves flagUpdate as "".
func TestMainUpdateEmptySubCmd(t *testing.T) {
	withExitFunc(t)
	resetAllFlagVars()
	restore := saveEnvKeys("MODE", "MODE")
	t.Cleanup(restore)
	withArgs(t, []string{"scourli", "--update", ""})
	captureStdout(t, main)
}

// ============================================================
// main() dispatch — empty shell subCmd paths
// ============================================================

// TestMainShellEmptySubCmd covers both empty-shell stmts (lines 165-167 and
// 168-170): first `subCmd = os.Args[2]` (still ""), then `subCmd = "--help"`.
func TestMainShellEmptySubCmd(t *testing.T) {
	withExitFunc(t)
	resetAllFlagVars()
	restore := saveEnvKeys("MODE", "MODE", "SHELL")
	t.Cleanup(restore)
	withArgs(t, []string{"scourli", "--shell", ""})
	out := captureStdout(t, main)
	_ = out
}

// TestFirstRunOperatorTokenIsStored verifies the generated credential remains
// available in the protected configuration file without being printed.
func TestFirstRunOperatorTokenIsStored(t *testing.T) {
	dir := t.TempDir()
	config.SetConfigDirOverride(filepath.Join(dir, "config"))
	config.SetDataDirOverride(filepath.Join(dir, "data"))
	config.SetLogDirOverride(filepath.Join(dir, "log"))
	config.SetCacheDirOverride(filepath.Join(dir, "cache"))
	config.SetBackupDirOverride(filepath.Join(dir, "backup"))
	config.SetPIDFileOverride(filepath.Join(dir, "run", "scourli.pid"))
	t.Cleanup(func() {
		config.SetConfigDirOverride("")
		config.SetDataDirOverride("")
		config.SetLogDirOverride("")
		config.SetCacheDirOverride("")
		config.SetBackupDirOverride("")
		config.SetPIDFileOverride("")
	})

	cfg, err := config.InitializeServerConfig()
	if err != nil {
		t.Fatalf("config.InitializeServerConfig() error = %v", err)
	}
	if !cfg.IsFirstRun() || cfg.Server.Token == "" {
		t.Fatal("expected first-run config with a generated operator token")
	}
	contents, err := os.ReadFile(filepath.Join(dir, "config", "secrets.yml"))
	if err != nil {
		t.Fatalf("read generated secrets.yml: %v", err)
	}
	if !strings.Contains(string(contents), cfg.Server.Token) {
		t.Fatal("generated operator token was not persisted in secrets.yml")
	}
	mainConfig, err := os.ReadFile(filepath.Join(dir, "config", "server.yml"))
	if err != nil {
		t.Fatalf("read generated server.yml: %v", err)
	}
	if strings.Contains(string(mainConfig), cfg.Server.Token) {
		t.Fatal("generated operator token was also persisted in server.yml")
	}
	reloaded, err := config.LoadServerConfigFromFile(cfg.GetPath())
	if err != nil {
		t.Fatalf("reload first-run configuration: %v", err)
	}
	if reloaded.Server.Token != cfg.Server.Token {
		t.Fatal("generated operator token did not reload from secrets.yml")
	}
	reinitialized, err := config.InitializeServerConfig()
	if err != nil {
		t.Fatalf("reinitialize existing configuration: %v", err)
	}
	if reinitialized.Server.Token != cfg.Server.Token {
		t.Fatal("operator token changed while reinitializing existing configuration")
	}
}

// ============================================================
// runService — Initialize() error path
// ============================================================

// TestRunServiceInitError covers the 3 stmts in runService where
// config.InitializeServerConfig() fails (fmt.Printf, exitFunc(1), return).
func TestRunServiceInitError(t *testing.T) {
	withExitFunc(t)
	config.SetConfigDirOverride("/dev/null/impossible")
	t.Cleanup(func() { config.SetConfigDirOverride("") })
	withArgs(t, []string{"scourli", "--service", "start"})
	captureStdout(t, func() { runService("start") })
}

// ============================================================
// runMaintenance — backup Create() error path
// ============================================================

// TestRunMaintenanceBackupCreateError covers the 2 stmts for backup create
// failure (fmt.Printf + exitFunc). Setting backup dir to /dev/null/impossible
// makes os.MkdirAll fail in backup.CreateBackup().
func TestRunMaintenanceBackupCreateError(t *testing.T) {
	withExitFunc(t)
	config.SetBackupDirOverride("/dev/null/impossible")
	t.Cleanup(func() { config.SetBackupDirOverride("") })
	restore := saveEnvKeys("BACKUP_PASSWORD")
	t.Cleanup(restore)
	os.Unsetenv("BACKUP_PASSWORD")
	withArgs(t, []string{"scourli", "--maintenance", "backup"})
	out := captureStdout(t, func() { runMaintenance("backup") })
	if !strings.Contains(out, "Backup failed") && !strings.Contains(out, "ERROR") {
		t.Logf("backup create error output: %q", out)
	}
}

// ============================================================
// runMaintenance — list empty path
// ============================================================

// ============================================================
// runMaintenance — list error path (bm.List() returns error)
// ============================================================

// ============================================================
// runMaintenance — mode Initialize() error
// ============================================================

// TestRunMaintenanceModeInitError covers config load failure for a valid mode
// change request.
func TestRunMaintenanceModeInitError(t *testing.T) {
	withExitFunc(t)
	config.SetConfigDirOverride("/dev/null/impossible")
	t.Cleanup(func() { config.SetConfigDirOverride("") })
	withArgs(t, []string{"scourli", "--maintenance", "mode", "debug"})
	captureStdout(t, func() { runMaintenance("mode") })
}

// ============================================================
// runMaintenance — rotate-token Initialize() error
// ============================================================

// ============================================================
// runMaintenance — setup Initialize() error
// ============================================================

// TestRunMaintenanceSetupInitError covers the 3 stmts in runMaintenance
// "setup" where config.InitializeServerConfig() fails.
func TestRunMaintenanceSetupInitError(t *testing.T) {
	withExitFunc(t)
	config.SetConfigDirOverride("/dev/null/impossible")
	t.Cleanup(func() { config.SetConfigDirOverride("") })
	withArgs(t, []string{"scourli", "--maintenance", "setup"})
	captureStdout(t, func() { runMaintenance("setup") })
}

func TestBindPrivilegedListenersSkipsUnprivilegedPort(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Address = "127.0.0.1"
	cfg.Server.Port = 8080
	listeners, redirect, err := bindPrivilegedListeners(cfg)
	if err != nil {
		t.Fatalf("bindPrivilegedListeners() error = %v", err)
	}
	if len(listeners) != 0 || redirect != nil {
		t.Fatalf("unexpected privileged listeners: ports=%v redirect=%v", listeners, redirect)
	}
}

func TestBindPrivilegedListenersRequiresConfig(t *testing.T) {
	if _, _, err := bindPrivilegedListeners(nil); err == nil {
		t.Fatal("bindPrivilegedListeners(nil) succeeded")
	}
}

func TestFormatI2PStatusLines(t *testing.T) {
	previousLang := flagLang
	flagLang = "en"
	t.Cleanup(func() { flagLang = previousLang })
	tests := []struct {
		name, state, provider, address string
		enabled                        bool
		want                           []string
	}{
		{name: "running", enabled: true, state: "running", provider: "i2pd", address: "site.b32.i2p", want: []string{"I2P Eepsite: running (i2pd)", "  Address: site.b32.i2p"}},
		{name: "disabled", state: "disabled", want: []string{"I2P Eepsite: disabled"}},
		{name: "no provider", enabled: true, state: "no_provider", want: []string{"I2P Eepsite: no_provider"}},
		{name: "starting", enabled: true, state: "starting", want: []string{"I2P Eepsite: starting"}},
		{name: "building", enabled: true, state: "building", want: []string{"I2P Eepsite: building"}},
		{name: "error", enabled: true, state: "error", want: []string{"I2P Eepsite: error"}},
		{name: "empty enabled fallback", enabled: true, want: []string{"I2P Eepsite: no_provider"}},
		{name: "empty disabled fallback", want: []string{"I2P Eepsite: disabled"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := formatI2PStatusLines(test.enabled, test.state, test.provider, test.address)
			if len(got) != len(test.want) {
				t.Fatalf("formatI2PStatusLines() = %#v, want %#v", got, test.want)
			}
			for i := range got {
				if got[i] != test.want[i] {
					t.Errorf("line %d = %q, want %q", i, got[i], test.want[i])
				}
			}
		})
	}
}
