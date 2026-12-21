package app

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestRootStartupSetupCreatesAccountBeforeDirectories(t *testing.T) {
	tests := []struct {
		name         string
		container    bool
		wantSequence []string
	}{
		{
			name: "host",
			wantSequence: []string{
				"account",
				"system directories",
				"runtime directories",
				"ownership",
			},
		},
		{
			name:      "container",
			container: true,
			wantSequence: []string{
				"account",
				"runtime directories",
				"ownership",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var sequence []string
			callback := func(name string) func() error {
				return func() error {
					sequence = append(sequence, name)
					return nil
				}
			}
			if _, err := runRootStartupSetup(
				test.container,
				callback("account"),
				callback("system directories"),
				callback("runtime directories"),
				callback("ownership"),
			); err != nil {
				t.Fatalf("runRootStartupSetup() error = %v", err)
			}
			if !reflect.DeepEqual(sequence, test.wantSequence) {
				t.Fatalf("startup sequence = %v, want %v", sequence, test.wantSequence)
			}
		})
	}
}

func TestPrepareSystemAuditLogPermissionsUsesRestrictedDefaults(t *testing.T) {
	configDir := t.TempDir()
	config.SetConfigDirOverride(configDir)
	defer config.SetConfigDirOverride("")
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  logs:\n    audit:\n      filename: audit-custom.jsonl\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(t.TempDir(), "logs")
	if err := prepareSystemAuditLogPermissions(logDir, os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("prepareSystemAuditLogPermissions() error = %v", err)
	}
	directoryInfo, err := os.Stat(logDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := directoryInfo.Mode().Perm(); got != 0o755 {
		t.Fatalf("log directory mode = %04o, want 0755", got)
	}
	fileInfo, err := os.Stat(filepath.Join(logDir, "audit-custom.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("audit file mode = %04o, want 0600", got)
	}
	stat := reflect.ValueOf(fileInfo.Sys())
	if stat.Kind() == reflect.Pointer {
		stat = stat.Elem()
	}
	uid, gid := stat.FieldByName("Uid"), stat.FieldByName("Gid")
	if !uid.IsValid() || !gid.IsValid() {
		t.Fatal("audit file stat has no ownership metadata")
	}
	if int(uid.Uint()) != os.Getuid() || int(gid.Uint()) != os.Getgid() {
		t.Fatalf("audit file ownership = %d:%d, want service identity %d:%d", uid.Uint(), gid.Uint(), os.Getuid(), os.Getgid())
	}
}

func TestInitializeBootstrapLoggingWritesStartupLine(t *testing.T) {
	logDir := t.TempDir()
	config.SetLogDirOverride(logDir)
	defer config.SetLogDirOverride("")
	previousLogger := slog.Default()
	defer slog.SetDefault(previousLogger)

	file, err := initializeBootstrapLogging()
	if err != nil {
		t.Fatalf("initializeBootstrapLogging() error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(logDir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "Server starting, version "+config.Version) {
		t.Fatalf("bootstrap server log missing startup line: %s", contents)
	}
}

func TestRootStartupSetupStopsAfterAccountFailure(t *testing.T) {
	wantErr := errors.New("account creation failed")
	called := false
	step, err := runRootStartupSetup(
		false,
		func() error { return wantErr },
		func() error { called = true; return nil },
		func() error { called = true; return nil },
		func() error { called = true; return nil },
	)
	if step != "create service account" || !errors.Is(err, wantErr) {
		t.Fatalf("runRootStartupSetup() = (%q, %v), want account creation error", step, err)
	}
	if called {
		t.Fatal("directory setup continued after service-account creation failed")
	}
}
