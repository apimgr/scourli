//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestE2EServerProcess(t *testing.T) {
	if os.Getenv("SCOURLI_E2E_SERVER_CHILD") != "1" {
		t.Skip("dedicated E2E server child only")
	}

	handler := buildE2EHandler(t)
	listener, port, err := listenE2EServerPort()
	if err != nil {
		t.Fatal(err)
	}
	portFile := os.Getenv("SCOURLI_E2E_SERVER_PORT_FILE")
	if portFile == "" {
		t.Fatal("SCOURLI_E2E_SERVER_PORT_FILE is not set")
	}
	if err := os.WriteFile(portFile, []byte(strconv.Itoa(port)+"\n"), 0600); err != nil {
		t.Fatalf("write E2E server port: %v", err)
	}

	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	select {
	case <-signals:
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Errorf("gracefully stop E2E server: %v", err)
			_ = server.Close()
		}
	case err := <-serveErr:
		if err != nil && err != http.ErrServerClosed {
			t.Errorf("serve E2E application: %v", err)
		}
	}
}

func TestE2EServerUsesOneCapturedPIDAndReservedPort(t *testing.T) {
	if os.Getenv("SCOURLI_E2E_SERVER_CHILD") == "1" {
		t.Skip("parent E2E test process only")
	}
	site := newTestSite(t)
	parsed, err := url.Parse(site.URL)
	if err != nil {
		t.Fatalf("parse dedicated E2E server URL: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port < 64000 || port > 64999 {
		t.Fatalf("E2E server port = %q, want 64000-64999", parsed.Port())
	}
	if e2eServerCmd == nil || e2eServerCmd.Process == nil || e2eServerPID <= 0 || e2eServerCmd.Process.Pid != e2eServerPID {
		t.Fatal("E2E child server process PID was not captured")
	}
}

func listenE2EServerPort() (net.Listener, int, error) {
	start := os.Getpid() % 1000
	for offset := 0; offset < 1000; offset++ {
		port := 64000 + (start+offset)%1000
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			return listener, port, nil
		}
	}
	return nil, 0, fmt.Errorf("no available E2E server port in 64000-64999 (port file %s)", filepath.Clean(os.Getenv("SCOURLI_E2E_SERVER_PORT_FILE")))
}
