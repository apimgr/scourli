package app

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
)

const (
	startupChildEnv = "SCOURLI_STARTUP_TEST_CHILD"
	startupRootEnv  = "SCOURLI_STARTUP_TEST_ROOT"
	startupPortEnv  = "SCOURLI_STARTUP_TEST_PORT"
)

func TestStartupConsoleOutputProductionChild(t *testing.T) {
	if os.Getenv(startupChildEnv) != "1" {
		return
	}

	root := os.Getenv(startupRootEnv)
	port := os.Getenv(startupPortEnv)
	if root == "" || port == "" {
		t.Fatal("startup child requires temporary paths and a listener port")
	}
	serverConfig, err := config.Load([]string{
		"--config", filepath.Join(root, "config"),
		"--data", filepath.Join(root, "data"),
		"--cache", filepath.Join(root, "cache"),
		"--log", filepath.Join(root, "log"),
		"--backup", filepath.Join(root, "backup"),
		"--pid", filepath.Join(root, "server.pid"),
		"--address", "127.0.0.1",
		"--port", port,
		"--mode", "production",
	})
	if err != nil {
		t.Fatalf("load temporary server configuration: %v", err)
	}

	previousExit := exitFunc
	exitFunc = func(int) {}
	defer func() { exitFunc = previousExit }()
	if err := Run(context.Background(), serverConfig); err != nil {
		t.Fatalf("run production server startup path: %v", err)
	}
}

func TestStartupConsoleOutputCapturesProductionPath(t *testing.T) {
	if !config.IsRunningInContainer() {
		t.Skip("production startup subprocess is restricted to the disposable Docker test container")
	}

	organizationTempRoot := filepath.Join("/tmp", "apimgr")
	if err := os.MkdirAll(organizationTempRoot, 0o755); err != nil {
		t.Fatalf("create organization-scoped startup test temp root: %v", err)
	}
	if err := os.Chmod(organizationTempRoot, 0o755); err != nil {
		t.Fatalf("make organization-scoped startup test temp root traversable: %v", err)
	}
	temporaryBase := filepath.Join(organizationTempRoot, "scourli")
	if err := os.MkdirAll(temporaryBase, 0o700); err != nil {
		t.Fatalf("create project-scoped startup test temp root: %v", err)
	}
	if err := os.Chmod(temporaryBase, 0o755); err != nil {
		t.Fatalf("make project-scoped startup test temp root traversable: %v", err)
	}
	temporaryRoot, err := os.MkdirTemp(temporaryBase, "startup-")
	if err != nil {
		t.Fatalf("create isolated startup test paths: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(temporaryRoot); err != nil {
			t.Errorf("remove isolated startup test paths: %v", err)
		}
	})
	if err := os.Chmod(temporaryRoot, 0o755); err != nil {
		t.Fatalf("make temporary root traversable by the service account: %v", err)
	}
	port := reserveStartupTestPort(t)
	outputPath := filepath.Join(temporaryRoot, "console.log")
	outputFile, err := os.Create(outputPath)
	if err != nil {
		t.Fatalf("create temporary console capture: %v", err)
	}
	defer func() {
		if err := outputFile.Close(); err != nil {
			t.Errorf("close temporary console capture: %v", err)
		}
	}()

	command := exec.Command(os.Args[0], "-test.run=^TestStartupConsoleOutputProductionChild$")
	command.Env = []string{
		startupChildEnv + "=1",
		startupRootEnv + "=" + temporaryRoot,
		startupPortEnv + "=" + strconv.Itoa(port),
		"CONFIG_DIR=" + filepath.Join(temporaryRoot, "config"),
		"DATA_DIR=" + filepath.Join(temporaryRoot, "data"),
		"CACHE_DIR=" + filepath.Join(temporaryRoot, "cache"),
		"LOG_DIR=" + filepath.Join(temporaryRoot, "log"),
		"BACKUP_DIR=" + filepath.Join(temporaryRoot, "backup"),
		"DATABASE_DIR=" + filepath.Join(temporaryRoot, "data", "db"),
		"PID_FILE=" + filepath.Join(temporaryRoot, "server.pid"),
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + temporaryRoot,
		"LANG=C.UTF-8",
		"NO_COLOR=1",
		"TERM=dumb",
		"DOMAIN=scourli.com",
		"INVOCATION_ID=startup-output-test",
	}
	command.Stdout = outputFile
	command.Stderr = outputFile
	if err := command.Start(); err != nil {
		t.Fatalf("start isolated server test process: %v", err)
	}

	waitResult := make(chan error, 1)
	go func() { waitResult <- command.Wait() }()
	childReaped := false
	defer func() {
		if childReaped {
			return
		}
		if command.Process != nil {
			_ = command.Process.Kill()
		}
		<-waitResult
	}()

	listeningLine := "Listening on 127.0.0.1:" + strconv.Itoa(port)
	startupDeadline := time.NewTimer(2 * time.Minute)
	defer startupDeadline.Stop()
	for {
		select {
		case childErr := <-waitResult:
			childReaped = true
			t.Fatalf("server subprocess exited before step 21 was observable (err=%v):\n%s", childErr, redactStartupConsoleSecrets(readStartupConsole(t, outputPath)))
		default:
		}

		output := readStartupConsole(t, outputPath)
		if strings.Contains(output, listeningLine) && strings.Contains(output, "Mode: production") {
			break
		}

		select {
		case <-startupDeadline.C:
			_ = command.Process.Kill()
			childErr := <-waitResult
			childReaped = true
			t.Fatalf("server subprocess did not emit step 21 before timeout (err=%v):\n%s", childErr, redactStartupConsoleSecrets(readStartupConsole(t, outputPath)))
		case <-time.After(50 * time.Millisecond):
		}
	}

	if err := command.Process.Signal(os.Interrupt); err != nil {
		select {
		case childErr := <-waitResult:
			childReaped = true
			t.Fatalf("server subprocess ended before controlled shutdown: signal error=%v, process error=%v", err, childErr)
		default:
		}
		t.Fatalf("signal server subprocess at step 21: %v", err)
	}

	shutdownDeadline := time.NewTimer(60 * time.Second)
	defer shutdownDeadline.Stop()
	select {
	case childErr := <-waitResult:
		childReaped = true
		if childErr != nil {
			t.Fatalf("server subprocess failed during controlled shutdown: %v\n%s", childErr, redactStartupConsoleSecrets(readStartupConsole(t, outputPath)))
		}
	case <-shutdownDeadline.C:
		_ = command.Process.Kill()
		childErr := <-waitResult
		childReaped = true
		t.Fatalf("server subprocess did not stop after interrupt (err=%v)", childErr)
	}

	assertProductionStartupConsoleOrder(t, readStartupConsole(t, outputPath), listeningLine)
}

func reserveStartupTestPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve local startup test port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("release local startup test port: %v", err)
	}
	return port
}

func readStartupConsole(t *testing.T, path string) string {
	t.Helper()
	output, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read temporary console capture: %v", err)
	}
	return string(output)
}

func assertProductionStartupConsoleOrder(t *testing.T, output, listeningLine string) {
	t.Helper()
	banner := strings.Index(output, "Scourli: ")
	listeningMarker := strings.Index(output, "] [INFO] "+listeningLine)
	listening := -1
	if listeningMarker >= 0 {
		listening = strings.LastIndex(output[:listeningMarker], "\n") + 1
	}
	mode := strings.Index(output, "Mode: production")
	startup := strings.Index(output, "Server starting, version ")
	if startup < 0 || banner <= startup || listening <= banner || mode <= listening {
		t.Fatalf("production startup events were out of order (startup=%d banner=%d listening=%d mode=%d):\n%s", startup, banner, listening, mode, redactStartupConsoleSecrets(output))
	}
	token := strings.Index(output[banner:listening], "token: ")
	setupURL := strings.Index(output[banner:listening], "http://scourli.com")
	if token < 0 || setupURL < 0 || setupURL <= token {
		t.Fatalf("first-start token and setup URL are missing or out of order in the startup banner: %s", redactStartupConsoleSecrets(output[banner:listening]))
	}
	if strings.Count(output, "token: ") != 1 {
		t.Fatalf("first-start token appears %d times in console output, want once", strings.Count(output, "token: "))
	}
	if strings.Contains(output, "I2P:") {
		t.Fatal("default start emitted an I2P line")
	}
	for _, outsideBanner := range []string{output[:banner], output[listening:]} {
		for _, marker := range []string{"⚠", "✅", "📡", "🕐"} {
			if strings.Contains(outsideBanner, marker) {
				t.Fatalf("decorated startup output appeared outside the banner (%s)", marker)
			}
		}
	}
	for _, message := range []string{
		"Server starting, version ", listeningLine, "Mode: production",
	} {
		if count := strings.Count(output, message); count != 1 {
			t.Fatalf("production startup message %q appears %d times, want once", message, count)
		}
	}

	seenLogs := make(map[string]struct{})
	preBannerLogs := 0
	for _, line := range strings.Split(output, "\n") {
		if !isStartupConsoleLogLine(line) {
			continue
		}
		if strings.Contains(output[banner:listening], line) {
			t.Fatalf("a log line split the production startup banner: %s", line)
		}
		if at := strings.Index(output, line); at < banner {
			preBannerLogs++
		} else if at < listening {
			t.Fatalf("a log line appeared between the banner and step 21: %s", line)
		}
		if _, exists := seenLogs[line]; exists {
			t.Fatalf("duplicate production log record appeared: %s", line)
		}
		seenLogs[line] = struct{}{}
	}
	if preBannerLogs == 0 {
		t.Fatal("production startup emitted no step 1–19 console log records before the banner")
	}
}

func redactStartupConsoleSecrets(output string) string {
	lines := strings.Split(output, "\n")
	for index, line := range lines {
		if token := strings.Index(line, "token: "); token >= 0 {
			end := strings.Index(line[token:], " (shown once)")
			if end >= 0 {
				lines[index] = line[:token] + "token: xxxxx (shown once)" + line[token+end+len(" (shown once)"):]
			} else {
				lines[index] = line[:token] + "token: xxxxx"
			}
		}
	}
	return strings.Join(lines, "\n")
}

func isStartupConsoleLogLine(line string) bool {
	if strings.HasPrefix(line, "[AUDIT] ") || strings.Contains(line, " level=") {
		return true
	}
	for _, level := range []string{"DEBUG", "INFO", "WARN", "ERROR"} {
		if strings.Contains(line, "] ["+level+"] ") {
			return true
		}
	}
	return false
}
