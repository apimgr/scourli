package app

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestShowStatusContainerUsesHealthWithoutPID(t *testing.T) {
	tests := []struct {
		name          string
		statusCode    int
		body          string
		containerMode bool
		wantExit      int
		wantStatus    string
		wantHealth    string
		wantError     bool
	}{
		{name: "healthy container", statusCode: http.StatusOK, body: `{"status":"healthy"}`, containerMode: true, wantExit: 0, wantStatus: serverCLIText("server_cli.status.server_running"), wantHealth: serverCLIText("health.healthy")},
		{name: "degraded container", statusCode: http.StatusServiceUnavailable, body: `{"status":"degraded"}`, containerMode: true, wantExit: 1, wantStatus: serverCLIText("health.degraded"), wantHealth: serverCLIText("health.degraded"), wantError: true},
		{name: "missing container health endpoint", containerMode: true, wantExit: 1, wantStatus: serverCLIText("server_cli.status.server_not_running"), wantError: true},
		{name: "healthy health endpoint without PID", statusCode: http.StatusOK, body: `{"status":"healthy"}`, wantExit: 0, wantStatus: serverCLIText("server_cli.status.server_not_running"), wantHealth: serverCLIText("health.healthy")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			port := listener.Addr().(*net.TCPAddr).Port
			if test.body == "" {
				if err := listener.Close(); err != nil {
					t.Fatalf("close unused listener: %v", err)
				}
			} else {
				server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
					writer.Header().Set("Content-Type", "application/json")
					writer.WriteHeader(test.statusCode)
					_, _ = writer.Write([]byte(test.body))
				})}
				go func() { _ = server.Serve(listener) }()
				t.Cleanup(func() { _ = server.Close() })
			}

			root := t.TempDir()
			config.SetConfigDirOverride(filepath.Join(root, "config"))
			config.SetDataDirOverride(filepath.Join(root, "data"))
			config.SetLogDirOverride(filepath.Join(root, "log"))
			config.SetCacheDirOverride(filepath.Join(root, "cache"))
			config.SetDatabaseDirOverride(filepath.Join(root, "database"))
			config.SetBackupDirOverride(filepath.Join(root, "backup"))
			missingPID := filepath.Join(root, "missing.pid")
			config.SetPIDFileOverride(missingPID)
			t.Cleanup(func() {
				config.SetConfigDirOverride("")
				config.SetDataDirOverride("")
				config.SetLogDirOverride("")
				config.SetCacheDirOverride("")
				config.SetDatabaseDirOverride("")
				config.SetBackupDirOverride("")
				config.SetPIDFileOverride("")
			})
			if _, err := config.InitializeServerConfig(); err != nil {
				t.Fatalf("initialize temporary config: %v", err)
			}
			cfg, err := config.LoadServerConfigFromFile(config.GetConfigPath())
			if err != nil {
				t.Fatalf("load temporary config: %v", err)
			}
			cfg.Server.Port = port
			if err := cfg.SaveServerConfigToFile(config.GetConfigPath()); err != nil {
				t.Fatalf("save temporary config: %v", err)
			}
			if _, err := os.Stat(missingPID); !os.IsNotExist(err) {
				t.Fatalf("PID path should be absent, stat error = %v", err)
			}

			originalContainerDetector := statusContainerDetector
			statusContainerDetector = func() bool { return test.containerMode }
			t.Cleanup(func() { statusContainerDetector = originalContainerDetector })
			withExitFunc(t)
			withArgs(t, []string{"scourli", "--status"})
			exitCode := -1
			originalExit := exitFunc
			exitFunc = func(code int) { exitCode = code }
			t.Cleanup(func() { exitFunc = originalExit })
			var standardError string
			standardOutput := captureStdout(t, func() {
				standardError = captureStderr(t, showStatus)
			})
			if exitCode != test.wantExit {
				t.Errorf("exit code = %d, want %d; stdout=%q stderr=%q", exitCode, test.wantExit, standardOutput, standardError)
			}
			if !strings.Contains(standardOutput, test.wantStatus) {
				t.Errorf("stdout %q does not contain status %q", standardOutput, test.wantStatus)
			}
			if test.wantHealth != "" && !strings.Contains(standardOutput, test.wantHealth) {
				t.Errorf("stdout %q does not contain health %q", standardOutput, test.wantHealth)
			}
			if test.containerMode && (strings.Contains(standardOutput, serverCLIText("server_cli.status.pid")) || strings.Contains(standardOutput, serverCLIText("server_cli.status.uptime"))) {
				t.Errorf("container status printed PID/uptime: %q", standardOutput)
			}
			if test.wantError != (standardError != "") {
				t.Errorf("stderr = %q, wantError %v", standardError, test.wantError)
			}
		})
	}
}
