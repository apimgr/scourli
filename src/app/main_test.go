package app

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/mode"
)

func TestExplicitHelp(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "long help", args: []string{"--help"}, want: true},
		{name: "short help", args: []string{"-h"}, want: true},
		{name: "no help", args: []string{"--status"}},
		{name: "helpful is a different flag", args: []string{"--helpful"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := explicitHelp(tt.args); got != tt.want {
				t.Fatalf("explicitHelp(%q) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestMissingLegacyCommandUsesUsageExit(t *testing.T) {
	tests := []struct {
		name string
		arg  string
		want string
	}{
		{name: "service", arg: "--service", want: "service action is required"},
		{name: "maintenance", arg: "--maintenance", want: "maintenance action is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldArgs, oldStderr, oldExit := os.Args, os.Stderr, exitFunc
			readPipe, writePipe, err := os.Pipe()
			if err != nil {
				t.Fatalf("create stderr pipe: %v", err)
			}
			os.Args = []string{"scourli", tt.arg}
			os.Stderr = writePipe
			var exitCode int
			exitFunc = func(code int) { exitCode = code }
			t.Cleanup(func() {
				os.Args, os.Stderr, exitFunc = oldArgs, oldStderr, oldExit
				if err := writePipe.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
					t.Errorf("close stderr writer: %v", err)
				}
				if err := readPipe.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
					t.Errorf("close stderr reader: %v", err)
				}
			})

			handleLegacyArgs()
			if err := writePipe.Close(); err != nil {
				t.Fatalf("close stderr writer: %v", err)
			}
			stderr, err := io.ReadAll(readPipe)
			if err != nil {
				t.Fatalf("read stderr: %v", err)
			}
			if exitCode != 2 {
				t.Fatalf("exit code = %d, want 2", exitCode)
			}
			if !strings.Contains(string(stderr), tt.want) || !strings.Contains(string(stderr), "Usage:") {
				t.Fatalf("stderr = %q, want localized error and usage hint", stderr)
			}
		})
	}
}

func TestUnknownServiceActionIsUsageError(t *testing.T) {
	oldArgs, oldStderr, oldExit := os.Args, os.Stderr, exitFunc
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stderr pipe: %v", err)
	}
	os.Args = []string{"renamed-search"}
	os.Stderr = writePipe
	var exitCode int
	exitFunc = func(code int) { exitCode = code }
	t.Cleanup(func() {
		os.Args, os.Stderr, exitFunc = oldArgs, oldStderr, oldExit
		if err := writePipe.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close stderr writer: %v", err)
		}
		if err := readPipe.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close stderr reader: %v", err)
		}
	})

	stdout := captureStdout(t, func() { runService("invalid") })
	if err := writePipe.Close(); err != nil {
		t.Fatalf("close stderr writer: %v", err)
	}
	stderr, err := io.ReadAll(readPipe)
	if err != nil {
		t.Fatalf("read stderr: %v", err)
	}
	if exitCode != 2 {
		t.Fatalf("unknown service action exit code = %d, want 2", exitCode)
	}
	if stdout != "" {
		t.Fatalf("unknown service action wrote to stdout: %q", stdout)
	}
	if !strings.Contains(string(stderr), "Unknown service action") || !strings.Contains(string(stderr), "Usage: renamed-search --service --help") {
		t.Fatalf("stderr = %q, want error and usage hint", stderr)
	}
}

func TestMaintenanceBackupConfigRejectsInitializationFailure(t *testing.T) {
	wantErr := errors.New("invalid server.yml")
	cfg, err := maintenanceBackupConfig(func() (*config.ServerConfig, error) {
		return nil, wantErr
	})
	if cfg != nil {
		t.Fatal("maintenanceBackupConfig() returned config after initialization failure")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("maintenanceBackupConfig() error = %v, want wrapped %v", err, wantErr)
	}
}

func TestMaintenanceBackupConfigRejectsNilConfiguration(t *testing.T) {
	cfg, err := maintenanceBackupConfig(func() (*config.ServerConfig, error) { return nil, nil })
	if cfg != nil || err == nil {
		t.Fatalf("maintenanceBackupConfig() = (%v, %v), want (nil, error)", cfg, err)
	}
}

func TestParseMaintenanceBackupOptions(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    maintenanceBackupOptions
		wantErr bool
	}{
		{name: "defaults", args: nil, want: maintenanceBackupOptions{}},
		{name: "optional contents", args: []string{"snapshot", "--include-ssl", "--include-data"}, want: maintenanceBackupOptions{Filename: "snapshot", IncludeSSL: true, IncludeData: true}},
		{name: "unknown option", args: []string{"--other"}, wantErr: true},
		{name: "multiple filenames", args: []string{"first", "second"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMaintenanceBackupOptions(tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseMaintenanceBackupOptions() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("parseMaintenanceBackupOptions() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestMaintenanceBackupTestTargetsIncludeRollingIncrementals(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "primary")
	fallback := filepath.Join(root, "data", "backup")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fallback, 0o700); err != nil {
		t.Fatal(err)
	}
	config.SetBackupDirOverride(directory)
	config.SetDataDirOverride(filepath.Join(root, "data"))
	defer func() {
		config.SetBackupDirOverride("")
		config.SetDataDirOverride("")
	}()
	files := []struct {
		directory string
		filename  string
	}{
		{directory, config.InternalName + "_backup_2026-11-27.tar.gz"},
		{fallback, config.InternalName + "-daily.tar.gz.enc"},
		{fallback, config.InternalName + "-hourly.tar.gz"},
	}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(file.directory, file.filename), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	targets, err := maintenanceBackupTestTargets(backup.NewManager(), directory, "")
	if err != nil {
		t.Fatalf("maintenanceBackupTestTargets(): %v", err)
	}
	want := []string{
		filepath.Join(directory, files[0].filename),
		filepath.Join(fallback, files[1].filename),
		filepath.Join(fallback, files[2].filename),
	}
	if strings.Join(targets, "\n") != strings.Join(want, "\n") {
		t.Fatalf("maintenanceBackupTestTargets() = %q, want %q", targets, want)
	}
}

func TestBackupPasswordFromEnvironment(t *testing.T) {
	t.Setenv("SCOURLI_BACKUP_PASSWORD", "provided-without-logging")
	if got := backupPasswordFromEnvironment(); got != "provided-without-logging" {
		t.Fatalf("backupPasswordFromEnvironment() = %q, want environment value", got)
	}
}

func TestResolveScheduledBackupPassword(t *testing.T) {
	password, err := resolveScheduledBackupPassword("environment-password", true, nil, nil)
	if err != nil || password != "environment-password" {
		t.Fatalf("environment password = (%q, %v)", password, err)
	}

	promptCalls := 0
	password, err = resolveScheduledBackupPassword("", false, func() string {
		promptCalls++
		return "new-password"
	}, func() string {
		promptCalls++
		return "new-password"
	})
	if err != nil || password != "new-password" || promptCalls != 2 {
		t.Fatalf("prompted password = (%q, %v), prompt calls %d", password, err, promptCalls)
	}

	if _, err := resolveScheduledBackupPassword("", true, nil, nil); err == nil {
		t.Fatal("empty environment password was accepted")
	}
	if _, err := resolveScheduledBackupPassword("", false, func() string { return "first" }, func() string { return "second" }); err == nil {
		t.Fatal("mismatched prompted passwords were accepted")
	}
}

func TestPrepareRestoredBackupPasswordEncryptsStagedSecret(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := config.DefaultServerConfig().SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("create staged config: %v", err)
	}
	if err := prepareRestoredBackupPassword(configDir, "new-scheduled-password"); err != nil {
		t.Fatalf("prepareRestoredBackupPassword(): %v", err)
	}
	secrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read staged secrets: %v", err)
	}
	if strings.Contains(string(secrets), "new-scheduled-password") || !strings.Contains(string(secrets), "enc:v1:") {
		t.Fatalf("scheduled-backup password was not encrypted: %s", secrets)
	}
	restored, err := config.LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("reload staged config: %v", err)
	}
	if restored.Server.Backup.EncryptionPassword != "new-scheduled-password" {
		t.Fatalf("loaded scheduled-backup password = %q", restored.Server.Backup.EncryptionPassword)
	}
}

func TestMaintenanceBackupTestUsesOnePasswordForEncryptedSet(t *testing.T) {
	paths := []string{"full.tar.gz.enc", config.ProjectName + "-daily.tar.gz.enc", config.ProjectName + "-hourly.tar.gz"}
	promptCalls := 0
	password, err := maintenanceBackupTestPassword(paths, "", func() string {
		promptCalls++
		return "one-password"
	})
	if err != nil || password != "one-password" || promptCalls != 1 {
		t.Fatalf("maintenanceBackupTestPassword() = (%q, %v), prompt calls %d", password, err, promptCalls)
	}
	password, err = maintenanceBackupTestPassword(paths, "environment-password", func() string {
		t.Fatal("prompt called when environment password is set")
		return ""
	})
	if err != nil || password != "environment-password" {
		t.Fatalf("maintenanceBackupTestPassword() = (%q, %v), want environment password", password, err)
	}
}

func TestMaintenanceBackupTestContinuesAfterPasswordMismatch(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backup")
	for _, directory := range []string{configDir, dataDir, backupDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	config.SetConfigDirOverride(configDir)
	config.SetDataDirOverride(dataDir)
	config.SetBackupDirOverride(backupDir)
	defer func() {
		config.SetConfigDirOverride("")
		config.SetDataDirOverride("")
		config.SetBackupDirOverride("")
	}()

	manager := backup.NewManager()
	manager.SetPassword("shared-password")
	baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if _, err := manager.CreateEncryptedAt(config.InternalName+"_backup_2026-12-01.tar.gz", baseTime); err != nil {
		t.Fatalf("create restorable full backup: %v", err)
	}
	if _, err := manager.CreateEncryptedIncrementalAt(config.InternalName+"-daily.tar.gz", baseTime.Add(24*time.Hour)); err != nil {
		t.Fatalf("create daily incremental: %v", err)
	}
	if _, err := manager.CreateEncryptedIncrementalAt(config.InternalName+"-hourly.tar.gz", baseTime.Add(25*time.Hour)); err != nil {
		t.Fatalf("create hourly incremental: %v", err)
	}
	manager.SetPassword("different-password")
	if _, err := manager.CreateEncryptedAt(config.InternalName+"_backup_2026-12-02.tar.gz", baseTime.Add(48*time.Hour)); err != nil {
		t.Fatalf("create full backup with different password: %v", err)
	}

	paths, err := maintenanceBackupTestTargets(manager, backupDir, "")
	if err != nil {
		t.Fatalf("select backup test targets: %v", err)
	}
	results := verifyMaintenanceBackupArchives(manager, paths, "shared-password")
	if len(results) != 3 {
		t.Fatalf("verified %d archives, want latest full and both incrementals", len(results))
	}
	if results[0].Result == nil || results[0].Result.AllPassed || !strings.Contains(strings.Join(results[0].Result.Errors, ","), "password_mismatch") {
		t.Fatalf("latest full verification = %+v, want password_mismatch", results[0])
	}
	for _, result := range results[1:] {
		if result.Err != nil || result.Result == nil || !result.Result.AllPassed {
			t.Errorf("incremental %s was not verified after mismatch: result=%+v error=%v", filepath.Base(result.Path), result.Result, result.Err)
		}
	}
}

func TestBackupRestoreVersionMismatches(t *testing.T) {
	directory := t.TempDir()
	config.SetBackupDirOverride(directory)
	defer config.SetBackupDirOverride("")
	mgr := backup.NewManager()
	path, err := mgr.CreateBackup("")
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}

	mismatches, err := backupRestoreVersionMismatches(mgr, path, "different-version")
	if err != nil {
		t.Fatalf("backupRestoreVersionMismatches(): %v", err)
	}
	if len(mismatches) != 1 || mismatches[0] != config.Version {
		t.Fatalf("mismatches = %q, want [%q]", mismatches, config.Version)
	}

	mismatches, err = backupRestoreVersionMismatches(mgr, path, config.Version)
	if err != nil {
		t.Fatalf("backupRestoreVersionMismatches() for matching version: %v", err)
	}
	if len(mismatches) != 0 {
		t.Fatalf("matching versions produced mismatches %q", mismatches)
	}
}

func TestRemoveSQLiteRestoreSnapshot(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "server.db")
	for _, path := range []string{databasePath, databasePath + "-wal", databasePath + "-shm"} {
		if err := os.WriteFile(path, []byte("snapshot"), 0o600); err != nil {
			t.Fatalf("write snapshot artifact: %v", err)
		}
	}
	if err := removeSQLiteRestoreSnapshot(databasePath); err != nil {
		t.Fatalf("removeSQLiteRestoreSnapshot(): %v", err)
	}
	for _, path := range []string{databasePath, databasePath + "-wal", databasePath + "-shm"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("snapshot artifact %q remains or returned unexpected error: %v", path, err)
		}
	}
	if err := removeSQLiteRestoreSnapshot(databasePath); err != nil {
		t.Fatalf("removeSQLiteRestoreSnapshot() for absent artifacts: %v", err)
	}
}

// TestRunServerStartsBodyOnRegularProcess ensures non-service invocations
// enter the long-running server path instead of returning successfully.
func TestRunServerStartsBodyOnRegularProcess(t *testing.T) {
	original := startServerBody
	called := false
	startServerBody = func() { called = true }
	t.Cleanup(func() { startServerBody = original })

	runServer()
	if !called {
		t.Fatal("runServer() did not start the server body")
	}
}

func TestServerBannerDebugStateUsesConfigMode(t *testing.T) {
	previousMode := mode.GetCurrentAppMode()
	previousDebug := mode.IsDebugEnabled()
	t.Cleanup(func() {
		mode.SetAppMode(previousMode.String())
		mode.SetDebugEnabled(previousDebug)
	})
	debugValue, debugSet := os.LookupEnv("DEBUG")
	if err := os.Unsetenv("DEBUG"); err != nil {
		t.Fatalf("unset DEBUG: %v", err)
	}
	t.Cleanup(func() {
		if debugSet {
			if err := os.Setenv("DEBUG", debugValue); err != nil {
				t.Errorf("restore DEBUG: %v", err)
			}
			return
		}
		if err := os.Unsetenv("DEBUG"); err != nil {
			t.Errorf("restore unset DEBUG: %v", err)
		}
	})

	cfg := config.DefaultServerConfig()
	cfg.Server.Mode = "debug"
	applyLoadedConfigMode(cfg)
	if !serverBannerDebugEnabled(cfg) {
		t.Fatal("server banner did not enable debug state from server.mode=debug")
	}
}

func TestApplyLoadedConfigModeUsesFileBackedModeAndDebugState(t *testing.T) {
	t.Setenv("MODE", "production")
	mode.FromEnv()
	previousMode := mode.GetCurrentAppMode()
	previousDebug := mode.IsDebugEnabled()
	t.Cleanup(func() {
		mode.SetAppMode(previousMode.String())
		mode.SetDebugEnabled(previousDebug)
	})
	debugValue, debugSet := os.LookupEnv("DEBUG")
	if err := os.Unsetenv("DEBUG"); err != nil {
		t.Fatalf("unset DEBUG: %v", err)
	}
	t.Cleanup(func() {
		if debugSet {
			if err := os.Setenv("DEBUG", debugValue); err != nil {
				t.Errorf("restore DEBUG: %v", err)
			}
		}
	})

	cfg := config.DefaultServerConfig()
	cfg.Server.Mode = "development"
	applyLoadedConfigMode(cfg)
	if mode.GetCurrentAppMode() != mode.AppModeDevelopment || mode.IsDebugEnabled() {
		t.Fatalf("development config mapped to mode=%s debug=%t", mode.GetCurrentAppMode(), mode.IsDebugEnabled())
	}

	cfg.Server.Mode = "debug"
	applyLoadedConfigMode(cfg)
	if mode.GetCurrentAppMode() != mode.AppModeDebug || !mode.IsDebugEnabled() {
		t.Fatalf("debug config mapped to mode=%s debug=%t", mode.GetCurrentAppMode(), mode.IsDebugEnabled())
	}
}

// ============================================================
// filterDaemonFlag
// ============================================================

func TestFilterDaemonFlag(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "empty slice",
			args: []string{},
			want: []string{},
		},
		{
			name: "only daemon flag",
			args: []string{"--daemon"},
			want: []string{},
		},
		{
			name: "daemon flag removed from start",
			args: []string{"--daemon", "--port", "8080"},
			want: []string{"--port", "8080"},
		},
		{
			name: "daemon flag removed from middle",
			args: []string{"--mode", "production", "--daemon", "--port", "8080"},
			want: []string{"--mode", "production", "--port", "8080"},
		},
		{
			name: "daemon flag removed from end",
			args: []string{"--port", "8080", "--daemon"},
			want: []string{"--port", "8080"},
		},
		{
			name: "multiple daemon flags removed",
			args: []string{"--daemon", "--port", "8080", "--daemon"},
			want: []string{"--port", "8080"},
		},
		{
			name: "no daemon flag leaves args untouched",
			args: []string{"--port", "8080", "--mode", "production"},
			want: []string{"--port", "8080", "--mode", "production"},
		},
		{
			name: "partial match not removed",
			args: []string{"--daemonize", "--port", "9090"},
			want: []string{"--daemonize", "--port", "9090"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterDaemonFlag(tt.args)
			if len(got) != len(tt.want) {
				t.Errorf("filterDaemonFlag(%v) = %v, want %v", tt.args, got, tt.want)
				return
			}
			for i, v := range got {
				if v != tt.want[i] {
					t.Errorf("filterDaemonFlag(%v)[%d] = %q, want %q", tt.args, i, v, tt.want[i])
				}
			}
		})
	}
}

// ============================================================
// formatBytes
// ============================================================

// ============================================================
// detectShell
// ============================================================

func TestDetectShell(t *testing.T) {
	// Save original SHELL env var and restore it after all sub-tests
	origShell, origHad := os.LookupEnv("SHELL")
	t.Cleanup(func() {
		if origHad {
			os.Setenv("SHELL", origShell)
		} else {
			os.Unsetenv("SHELL")
		}
	})

	tests := []struct {
		name       string
		shellEnv   string
		unsetShell bool
		wantFn     func(got string) bool
		wantDescr  string
	}{
		{
			name:      "bash from full path",
			shellEnv:  "/bin/bash",
			wantFn:    func(got string) bool { return got == "bash" },
			wantDescr: "bash",
		},
		{
			name:      "zsh from full path",
			shellEnv:  "/usr/bin/zsh",
			wantFn:    func(got string) bool { return got == "zsh" },
			wantDescr: "zsh",
		},
		{
			name:      "fish from full path",
			shellEnv:  "/usr/bin/fish",
			wantFn:    func(got string) bool { return got == "fish" },
			wantDescr: "fish",
		},
		{
			name:      "POSIX shell from path",
			shellEnv:  "/bin/dash",
			wantFn:    func(got string) bool { return got == "dash" },
			wantDescr: "dash",
		},
		{
			name:      "Korn shell from path",
			shellEnv:  "/bin/ksh",
			wantFn:    func(got string) bool { return got == "ksh" },
			wantDescr: "ksh",
		},
		{
			name:      "powershell bare name",
			shellEnv:  "powershell",
			wantFn:    func(got string) bool { return got == "powershell" },
			wantDescr: "powershell",
		},
		{
			name:      "pwsh bare name",
			shellEnv:  "pwsh",
			wantFn:    func(got string) bool { return got == "pwsh" },
			wantDescr: "pwsh",
		},
		{
			name:      "unknown shell remains available for unsupported-shell error",
			shellEnv:  "/bin/tcsh",
			wantFn:    func(got string) bool { return got == "tcsh" },
			wantDescr: "tcsh",
		},
		{
			name:       "empty SHELL falls back to platform default",
			unsetShell: true,
			wantFn: func(got string) bool {
				if runtime.GOOS == "windows" {
					return got == "powershell"
				}
				return got == "bash"
			},
			wantDescr: "bash (linux/darwin) or powershell (windows)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.unsetShell {
				os.Unsetenv("SHELL")
			} else {
				os.Setenv("SHELL", tt.shellEnv)
			}
			got := detectShell()
			if !tt.wantFn(got) {
				t.Errorf("detectShell() = %q, want %s", got, tt.wantDescr)
			}
		})
	}
}

// ============================================================
// isProcessRunning
// ============================================================

func TestIsProcessRunning(t *testing.T) {
	t.Run("current process is running", func(t *testing.T) {
		pid := os.Getpid()
		if !isProcessRunning(pid) {
			t.Errorf("isProcessRunning(%d) = false, want true for current process", pid)
		}
	})

	t.Run("nonexistent PID returns false", func(t *testing.T) {
		// PID 99999999 is astronomically unlikely to exist on any real system
		if isProcessRunning(99999999) {
			t.Error("isProcessRunning(99999999) = true, want false for nonexistent PID")
		}
	})

	t.Run("PID 0 does not panic", func(t *testing.T) {
		// We only verify no panic — the actual true/false is OS-defined
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("isProcessRunning(0) panicked: %v", r)
			}
		}()
		isProcessRunning(0)
	})
}

// ============================================================
// applyCliOverrides
// ============================================================

// saveEnvKeys captures the current values of a list of env-var names and
// returns a restore function that resets them all to their original state.
func saveEnvKeys(keys ...string) func() {
	saved := make(map[string]string, len(keys))
	unset := make(map[string]bool, len(keys))
	for _, k := range keys {
		v, ok := os.LookupEnv(k)
		if ok {
			saved[k] = v
		} else {
			unset[k] = true
		}
	}
	return func() {
		for _, k := range keys {
			if unset[k] {
				os.Unsetenv(k)
			} else {
				os.Setenv(k, saved[k])
			}
		}
	}
}

// resetFlagVars zeroes all CLI flag variables to their default (zero) values
// so each sub-test starts from a clean state.
func resetFlagVars() {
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
	flagBackupIncludeSSL = false
	flagBackupIncludeData = false
	flagDebug = false
}

func TestApplyCliOverrides(t *testing.T) {
	t.Setenv("MODE", "")
	t.Setenv("DEBUG", "")
	t.Setenv("PORT", "")
	t.Setenv("LISTEN", "")
	t.Setenv("LANG", "")
	t.Run("mode uses canonical environment variable", func(t *testing.T) {
		defer saveEnvKeys("MODE")()
		resetFlagVars()
		flagMode = "development"
		applyCliOverrides()
		if got := os.Getenv("MODE"); got != "development" {
			t.Errorf("MODE = %q, want development", got)
		}
	})
	t.Run("debug uses canonical environment variable", func(t *testing.T) {
		defer saveEnvKeys("DEBUG")()
		resetFlagVars()
		flagDebug = true
		applyCliOverrides()
		if got := os.Getenv("DEBUG"); got != "true" {
			t.Errorf("DEBUG = %q, want true", got)
		}
	})
	t.Run("port uses canonical environment variable", func(t *testing.T) {
		defer saveEnvKeys("PORT")()
		resetFlagVars()
		flagPort = "8080"
		applyCliOverrides()
		if got := os.Getenv("PORT"); got != "8080" {
			t.Errorf("PORT = %q, want 8080", got)
		}
	})
	t.Run("address uses canonical environment variable", func(t *testing.T) {
		defer saveEnvKeys("LISTEN")()
		resetFlagVars()
		flagAddress = "127.0.0.1"
		applyCliOverrides()
		if got := os.Getenv("LISTEN"); got != "127.0.0.1" {
			t.Errorf("LISTEN = %q, want 127.0.0.1", got)
		}
	})
	t.Run("directory flags set config overrides", func(t *testing.T) {
		resetFlagVars()
		dir := t.TempDir()
		flagData = dir
		applyCliOverrides()
		if got := config.GetDataDir(); got != dir {
			t.Errorf("GetDataDir() = %q, want %q", got, dir)
		}
		config.SetDataDirOverride("")
	})
	t.Run("base URL flag sets config override", func(t *testing.T) {
		resetFlagVars()
		flagBaseURL = "/app"
		applyCliOverrides()
		if got := config.GetBaseURL(); got != "/app" {
			t.Errorf("GetBaseURL() = %q, want /app", got)
		}
		config.SetBaseURLOverride("")
	})
	t.Run("language flag sets locale", func(t *testing.T) {
		defer saveEnvKeys("LANG")()
		resetFlagVars()
		flagLang = "es"
		applyCliOverrides()
		if got := os.Getenv("LANG"); got != "es" {
			t.Errorf("LANG = %q, want es", got)
		}
	})
}

func TestCommandHelpPreScan(t *testing.T) {
	for _, command := range []string{"shell", "service", "maintenance", "update"} {
		for _, help := range []string{"--help", "-h", "help"} {
			got, ok := commandHelp([]string{"--" + command, help}, "shell", "service", "maintenance", "update")
			if !ok || got != command {
				t.Errorf("commandHelp(--%s %s) = (%q, %v), want (%q, true)", command, help, got, ok, command)
			}
		}
	}
	if _, ok := commandHelp([]string{"--service", "restart"}, "service"); ok {
		t.Fatal("commandHelp(--service restart) unexpectedly matched help")
	}
}

func TestEarlyPortConfigAcceptsDualPortFlag(t *testing.T) {
	t.Setenv("PORT", "")
	t.Setenv("LISTEN", "")
	originalPort, originalAddress := flagPort, flagAddress
	flagPort, flagAddress = "8080,8443", ""
	t.Cleanup(func() { flagPort, flagAddress = originalPort, originalAddress })

	cfg, err := earlyPortConfig()
	if err != nil {
		t.Fatalf("earlyPortConfig() error = %v", err)
	}
	if cfg.Server.Port != 8080 || cfg.Server.HTTPSPort != 8443 {
		t.Fatalf("earlyPortConfig() ports = (%d, %d), want (8080, 8443)", cfg.Server.Port, cfg.Server.HTTPSPort)
	}
}

func TestEarlyPortConfigPreservesHTTPSOnlyFlag(t *testing.T) {
	t.Setenv("PORT", "")
	t.Setenv("LISTEN", "")
	originalPort, originalAddress := flagPort, flagAddress
	flagPort, flagAddress = "none:8443", ""
	t.Cleanup(func() { flagPort, flagAddress = originalPort, originalAddress })

	cfg, err := earlyPortConfig()
	if err != nil {
		t.Fatalf("earlyPortConfig() error = %v", err)
	}
	if cfg.Server.Port != 0 || cfg.Server.HTTPSPort != 8443 {
		t.Fatalf("earlyPortConfig() ports = (%d, %d), want (0, 8443)", cfg.Server.Port, cfg.Server.HTTPSPort)
	}
	if flagPort != "0,8443" {
		t.Fatalf("normalized --port = %q, want 0,8443", flagPort)
	}
}

func TestEarlyPortConfigRandomizesZeroFlag(t *testing.T) {
	t.Setenv("PORT", "")
	t.Setenv("LISTEN", "127.0.0.1")
	originalPort, originalAddress := flagPort, flagAddress
	flagPort, flagAddress = "0", "127.0.0.1"
	t.Cleanup(func() { flagPort, flagAddress = originalPort, originalAddress })

	cfg, err := earlyPortConfig()
	if err != nil {
		t.Fatalf("earlyPortConfig() error = %v", err)
	}
	if cfg.Server.Port < 64000 || cfg.Server.Port > 64999 || cfg.Server.HTTPSPort != 0 {
		t.Fatalf("earlyPortConfig() ports = (%d, %d), want random 64000–64999 HTTP port only", cfg.Server.Port, cfg.Server.HTTPSPort)
	}
	if flagPort != strconv.Itoa(cfg.Server.Port) {
		t.Fatalf("normalized --port = %q, want %d", flagPort, cfg.Server.Port)
	}
}

func TestCLIPathOverrideValidation(t *testing.T) {
	originalData, originalPID := flagData, flagPID
	t.Cleanup(func() { flagData, flagPID = originalData, originalPID })
	flagData, flagPID = "/var/lib/search", ""
	if err := validateCLIPathOverrides(); err != nil {
		t.Fatalf("valid absolute path rejected: %v", err)
	}
	if flagData != "/var/lib/search" {
		t.Fatalf("absolute path changed to %q", flagData)
	}
	flagData = "../outside"
	if err := validateCLIPathOverrides(); err == nil {
		t.Fatal("path traversal override was accepted")
	}
}
