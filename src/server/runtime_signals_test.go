package server

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/logging"
)

func TestReopenLogsRequiresManager(t *testing.T) {
	var server *Server
	if err := server.ReopenLogs(); err == nil {
		t.Fatal("ReopenLogs() error = nil for an unavailable log manager")
	}
}

func TestDumpStatusWritesCredentialFreeSnapshot(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	server := &Server{healthResponseSnapshot: &HealthResponse{
		Status:  "degraded",
		Version: "1.2.3",
		Mode:    "production",
		Uptime:  "2h",
		Checks: ChecksInfo{
			Database:  "ok",
			Cache:     "error",
			Disk:      "ok",
			Scheduler: "ok",
		},
	}}
	server.DumpStatus()

	for _, expected := range []string{"Server status", "status=degraded", "database=ok", "cache=error"} {
		if !strings.Contains(output.String(), expected) {
			t.Errorf("DumpStatus() output %q does not contain %q", output.String(), expected)
		}
	}
	for _, forbidden := range []string{"token", "secret", "password"} {
		if strings.Contains(strings.ToLower(output.String()), forbidden) {
			t.Errorf("DumpStatus() output contains sensitive field %q: %s", forbidden, output.String())
		}
	}
}

func TestReopenLogsRotatesConfiguredOutputs(t *testing.T) {
	manager := logging.NewManager(t.TempDir())
	defer func() { _ = manager.Close() }()
	server := &Server{logManager: manager}
	if err := server.ReopenLogs(); err != nil {
		t.Fatalf("ReopenLogs() error = %v", err)
	}
}
