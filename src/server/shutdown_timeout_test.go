package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
)

func TestShutdownCompletesCleanupAfterHTTPDrainTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	block := make(chan struct{})
	serverHTTP := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-block
		_, _ = io.WriteString(w, "done")
	})}
	reloadable := startReloadableHTTPServer(listener, serverHTTP, func(server *http.Server, listener net.Listener) error {
		return server.Serve(listener)
	})
	t.Cleanup(func() {
		close(block)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = reloadable.Shutdown(ctx)
	})

	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		response, requestErr := http.Get("http://" + listener.Addr().String())
		if requestErr == nil {
			_ = response.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("HTTP request did not reach the blocking handler")
	}

	logDir := t.TempDir()
	logManager := logging.NewManager(logDir)
	pidFile := filepath.Join(t.TempDir(), "scourli.pid")
	if err := os.WriteFile(pidFile, []byte("123"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		config:           config.DefaultServerConfig(),
		logManager:       logManager,
		httpServerReload: reloadable,
		pidFile:          pidFile,
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	shutdownErr := server.Shutdown(ctx)
	if shutdownErr == nil {
		t.Fatal("Shutdown() error = nil after the in-flight request exceeded its deadline")
	}
	select {
	case <-requestDone:
	case <-time.After(time.Second):
		t.Fatal("HTTP connection remained open after shutdown deadline")
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("PID file remains after shutdown cleanup: stat error = %v", err)
	}
	logBytes, err := os.ReadFile(filepath.Join(logDir, "server.log"))
	if err != nil {
		t.Fatalf("read server log after shutdown: %v", err)
	}
	if !strings.Contains(string(logBytes), "Server stopped gracefully") {
		t.Fatalf("shutdown did not reach log cleanup after HTTP timeout: %s", logBytes)
	}
}
