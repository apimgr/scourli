package server

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/logging"
)

func TestServerSlogRouteWritesOnlyToServerLog(t *testing.T) {
	manager := logging.NewManager(t.TempDir())
	defer manager.Close()

	previousStdout := os.Stdout
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writePipe
	defer func() { os.Stdout = previousStdout }()

	restore := installServerSlogRoute(manager)
	slog.Info("scheduler activity regression", "api_token", "must-not-appear")
	restore()

	if err := writePipe.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = previousStdout
	consoleOutput, err := io.ReadAll(readPipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := readPipe.Close(); err != nil {
		t.Fatal(err)
	}
	if len(consoleOutput) != 0 {
		t.Fatalf("structured server log reached console: %q", consoleOutput)
	}

	contents, err := os.ReadFile(filepath.Join(manager.LogDir(), "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "scheduler activity regression") {
		t.Fatalf("server.log does not contain structured log record: %s", contents)
	}
	if strings.Contains(string(contents), "must-not-appear") {
		t.Fatalf("server.log contains an unredacted token: %s", contents)
	}
}
