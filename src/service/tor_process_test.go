package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/cretz/bine/control"
)

func TestWaitControlPortWaitsForCompleteLoopbackLine(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "control_port")
	if err := os.WriteFile(filename, []byte("PORT=127.0.0.1:"), 0o600); err != nil {
		t.Fatal(err)
	}
	process := &torProcess{done: make(chan struct{})}
	output := &lockedBuffer{}
	go func() {
		time.Sleep(5 * time.Second)
		_ = os.WriteFile(filename, []byte("PORT=127.0.0.1:45678\n"), 0o600)
	}()
	address, err := waitControlPort(context.Background(), process, output, filename, 7*time.Second)
	if err != nil {
		t.Fatalf("waitControlPort() error = %v", err)
	}
	if address != "127.0.0.1:45678" {
		t.Errorf("waitControlPort() = %q, want loopback address", address)
	}
}

func TestRetryTorRuntimeLossUsesBoundedBackoff(t *testing.T) {
	wantDelays := []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second}
	var delays []time.Duration
	var restarts, failures int
	complete := retryTorRuntimeLoss(context.Background(), func(_ context.Context, delay time.Duration) bool {
		delays = append(delays, delay)
		return true
	}, func() error {
		restarts++
		return errors.New("restart failed")
	}, func(attempt int, err error) {
		if attempt != failures+1 || err == nil {
			t.Errorf("failure callback attempt=%d error=%v", attempt, err)
		}
		failures++
	})
	if complete {
		t.Fatal("retryTorRuntimeLoss() = true after all retries failed")
	}
	if restarts != 3 || failures != 3 {
		t.Fatalf("restart/failure callbacks = %d/%d, want 3/3", restarts, failures)
	}
	if len(delays) != len(wantDelays) {
		t.Fatalf("delays = %v, want %v", delays, wantDelays)
	}
	for index, want := range wantDelays {
		if delays[index] != want {
			t.Errorf("delay[%d] = %s, want %s", index, delays[index], want)
		}
	}
}

func TestRetryTorRuntimeLossStopsAfterSuccess(t *testing.T) {
	var delays []time.Duration
	restarts := 0
	complete := retryTorRuntimeLoss(context.Background(), func(_ context.Context, delay time.Duration) bool {
		delays = append(delays, delay)
		return true
	}, func() error {
		restarts++
		if restarts == 2 {
			return nil
		}
		return errors.New("restart failed")
	}, nil)
	if !complete || restarts != 2 || len(delays) != 2 || delays[0] != 5*time.Second || delays[1] != 15*time.Second {
		t.Fatalf("recovery result=%v restarts=%d delays=%v", complete, restarts, delays)
	}
}

func TestStartTorCommandCapturesOutputAndWaits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell command fixture is Unix-specific")
	}
	filename := filepath.Join(t.TempDir(), "fake-tor")
	if err := os.WriteFile(filename, []byte("printf 'stdout'; printf 'stderr' >&2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	output := &lockedBuffer{}
	logPath := filepath.Join(t.TempDir(), "logs", "tor.log")
	process, err := startTorCommand("sh", filename, output, logPath)
	if err != nil {
		t.Fatalf("startTorCommand() error = %v", err)
	}
	select {
	case <-process.done:
	case <-time.After(2 * time.Second):
		t.Fatal("Tor command did not exit")
	}
	if process.error() != nil {
		t.Errorf("Tor command exit error = %v", process.error())
	}
	if got := output.String(); !strings.Contains(got, "stdout") || !strings.Contains(got, "stderr") {
		t.Errorf("captured output = %q, want stdout and stderr", got)
	}
	logInfo, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("Tor log was not written: %v", err)
	}
	if logInfo.Mode().Perm() != 0o600 {
		t.Errorf("Tor log mode = %04o, want 0600", logInfo.Mode().Perm())
	}
	logContent, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(logContent), "stdout") || !strings.Contains(string(logContent), "stderr") {
		t.Errorf("Tor log content = %q, error = %v; want captured stdout and stderr", logContent, err)
	}
}

func TestWaitControlPortReportsChildExitAndOutput(t *testing.T) {
	output := &lockedBuffer{}
	_, _ = output.Write([]byte("tor failed"))
	exitErr := errors.New("exit status 1")
	process := &torProcess{done: make(chan struct{}), err: exitErr}
	close(process.done)
	_, err := waitControlPort(context.Background(), process, output, filepath.Join(t.TempDir(), "missing"), time.Second)
	if err == nil || !strings.Contains(err.Error(), "tor failed") || !strings.Contains(err.Error(), exitErr.Error()) {
		t.Errorf("waitControlPort() error = %v, want exit status and captured output", err)
	}
}

func TestWaitControlPortRejectsStaleAndNonLoopbackFiles(t *testing.T) {
	for _, content := range []string{
		"",
		"PORT=127.0.0.1:12345",
		"PORT=0.0.0.0:12345\n",
		"PORT=127.0.0.1:0\n",
		"PORT=127.0.0.1:65536\n",
	} {
		t.Run(strings.ReplaceAll(content, "/", "_"), func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "control_port")
			if err := os.WriteFile(filename, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			process := &torProcess{done: make(chan struct{})}
			_, err := waitControlPort(context.Background(), process, &lockedBuffer{}, filename, 20*time.Millisecond)
			if err == nil {
				t.Fatalf("waitControlPort() accepted invalid file %q", content)
			}
		})
	}
}

func TestTorControlAuthenticationRetriesOnceAfterRemovingCookie(t *testing.T) {
	dataDir := t.TempDir()
	cookiePath := filepath.Join(dataDir, "control_auth_cookie")
	if err := os.WriteFile(cookiePath, []byte("stale-cookie"), 0o600); err != nil {
		t.Fatal(err)
	}
	launches := 0
	connections := 0
	session, err := authenticateTorProcessWithRetry(dataDir, func() (*torProcess, *lockedBuffer, string, error) {
		launches++
		output := &lockedBuffer{}
		_, _ = output.Write([]byte("attempt-" + strconv.Itoa(launches)))
		return nil, output, "127.0.0.1:12345", nil
	}, func(string) (*control.Conn, error) {
		connections++
		return nil, errors.New("cookie rejected")
	})
	if err == nil || !strings.Contains(err.Error(), "cookie rejected") || !strings.Contains(err.Error(), "attempt-2") {
		t.Fatalf("authentication error = %v, want second rejection with process output", err)
	}
	if session != nil {
		t.Fatalf("session = %#v, want nil after rejection", session)
	}
	if launches != 2 || connections != 2 {
		t.Errorf("launches/connections = %d/%d, want exactly 2/2 (one restart)", launches, connections)
	}
	if _, err := os.Stat(cookiePath); !os.IsNotExist(err) {
		t.Errorf("stale cookie remains after retry: %v", err)
	}
}

func TestStopTorProcessReapsChildWithoutControlConnection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell command fixture is Unix-specific")
	}
	filename := filepath.Join(t.TempDir(), "fake-tor")
	if err := os.WriteFile(filename, []byte("exec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	process, err := startTorCommand("sh", filename, &lockedBuffer{})
	if err != nil {
		t.Fatalf("startTorCommand() error = %v", err)
	}
	if err := stopTorProcess(process, nil, nil); err != nil {
		t.Fatalf("stopTorProcess() error = %v", err)
	}
	select {
	case <-process.done:
	case <-time.After(2 * time.Second):
		t.Fatal("Tor child was not reaped")
	}
}

func TestFailedTorStartupCleanupReapsProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell command fixture is Unix-specific")
	}
	filename := filepath.Join(t.TempDir(), "fake-tor")
	if err := os.WriteFile(filename, []byte("exec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	process, err := startTorCommand("sh", filename, &lockedBuffer{})
	if err != nil {
		t.Fatalf("startTorCommand() error = %v", err)
	}
	service := newTestTorService(t, nil)
	service.process = process
	service.cleanupFailedTorProcess(process)
	if service.process != nil || service.ctrl != nil || service.eventCtrl != nil {
		t.Fatal("failed startup cleanup retained Tor process or control connections")
	}
	select {
	case <-process.done:
	case <-time.After(2 * time.Second):
		t.Fatal("failed startup cleanup did not reap Tor child")
	}
}

func TestWaitForDescriptorUploadEvents(t *testing.T) {
	const onionID = "abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuvwxyz2345"
	events := make(chan control.Event, 3)
	events <- &control.HSDescEvent{Action: "UPLOADED", Address: "wrong-address"}
	events <- &control.HSDescEvent{Action: "FAILED", Address: onionID, Reason: "UPLOAD_REJECTED"}
	events <- &control.HSDescEvent{Action: "UPLOADED", Address: onionID}
	warnings := make([]string, 0, 1)
	if !waitForDescriptorUploadEvents(context.Background(), events, nil, onionID, time.Second, func(reason string) {
		warnings = append(warnings, reason)
	}) {
		t.Fatal("matching UPLOADED event was not recognized")
	}
	if len(warnings) != 1 || warnings[0] != "UPLOAD_REJECTED" {
		t.Fatalf("descriptor failure warnings = %v, want UPLOAD_REJECTED", warnings)
	}
}

func TestWaitForDescriptorUploadEventsTimesOut(t *testing.T) {
	if waitForDescriptorUploadEvents(context.Background(), make(chan control.Event), nil, "onion", 10*time.Millisecond, nil) {
		t.Fatal("descriptor wait succeeded without an UPLOADED event")
	}
}

func TestTorConfigUsesOwnedProcessControlContract(t *testing.T) {
	cfg := config.DefaultServerConfig()
	ts := newTestTorService(t, cfg)
	ts.backendPort = 45678
	content := ts.getTorConfig()
	for _, required := range []string{
		"DataDirectory " + ts.dataDir,
		"ControlPort 127.0.0.1:auto",
		"ControlPortWriteToFile " + filepath.Join(ts.dataDir, "control_port"),
		"CookieAuthentication 1",
		"DisableNetwork 1",
		fmt.Sprintf("__OwningControllerProcess %d", os.Getpid()),
		"MaxClientCircuitsPending 32",
		"LearnCircuitBuildTimeout 0",
		"CircuitBuildTimeout 60",
		"HiddenServiceNumIntroductionPoints 3",
		"HiddenServiceMaxStreams 100",
		"HiddenServiceMaxStreamsCloseCircuit 1",
	} {
		if !strings.Contains(content, required) {
			t.Errorf("getTorConfig() missing %q", required)
		}
	}
}
