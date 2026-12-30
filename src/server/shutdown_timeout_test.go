package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/scheduler"
)

func TestServerShutdownDrainsHTTPBeforeWaitingForScheduler(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	var releaseRequestOnce sync.Once
	releaseHTTP := func() { releaseRequestOnce.Do(func() { close(releaseRequest) }) }
	httpDrainStarted := make(chan struct{})
	httpServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(requestStarted)
		<-releaseRequest
		_, _ = io.WriteString(w, "done")
	})}
	httpServer.RegisterOnShutdown(func() { close(httpDrainStarted) })
	go func() { _ = httpServer.Serve(listener) }()
	t.Cleanup(func() {
		releaseHTTP()
		_ = httpServer.Close()
	})

	taskStarted := make(chan struct{})
	releaseTask := make(chan struct{})
	var releaseTaskOnce sync.Once
	finishTask := func() { releaseTaskOnce.Do(func() { close(releaseTask) }) }
	scheduled := scheduler.NewScheduler(nil, "shutdown-order-test")
	if err := scheduled.Register(&scheduler.Task{
		ID:       "shutdown.order",
		Name:     "Shutdown order",
		Schedule: "@every 1h",
		Run: func(context.Context) error {
			close(taskStarted)
			<-releaseTask
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	scheduled.StartTaskScheduler()
	t.Cleanup(func() {
		finishTask()
		scheduled.StopTaskScheduler()
	})
	if err := scheduled.RunNow("shutdown.order"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-taskStarted:
	case <-time.After(time.Second):
		finishTask()
		scheduled.StopTaskScheduler()
		t.Fatal("scheduler task did not start")
	}

	requestDone := make(chan error, 1)
	go func() {
		response, requestErr := http.Get("http://" + listener.Addr().String())
		if requestErr == nil {
			_ = response.Body.Close()
		}
		requestDone <- requestErr
	}()
	select {
	case <-requestStarted:
	case <-time.After(time.Second):
		finishTask()
		releaseHTTP()
		scheduled.StopTaskScheduler()
		t.Fatal("HTTP request did not reach the blocking handler")
	}

	server := &Server{config: config.DefaultServerConfig(), scheduler: scheduled, httpServer: httpServer}
	shutdownDone := make(chan error, 1)
	shutdownFinished := make(chan struct{})
	go func() {
		defer close(shutdownFinished)
		shutdownDone <- server.Shutdown(context.Background())
	}()
	t.Cleanup(func() {
		releaseHTTP()
		finishTask()
		_ = httpServer.Close()
		select {
		case <-shutdownFinished:
		case <-time.After(3 * time.Second):
		}
		scheduled.StopTaskScheduler()
	})

	select {
	case <-httpDrainStarted:
	case <-time.After(time.Second):
		t.Fatal("HTTP draining did not start while the scheduler task was running")
	}
	releaseHTTP()
	select {
	case requestErr := <-requestDone:
		if requestErr != nil {
			t.Fatalf("in-flight HTTP request failed during drain: %v", requestErr)
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight HTTP request did not finish during drain")
	}
	finishTask()
	select {
	case shutdownErr := <-shutdownDone:
		if shutdownErr != nil {
			t.Fatalf("Server.Shutdown() error = %v", shutdownErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server shutdown did not finish after HTTP and scheduler work completed")
	}
}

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
