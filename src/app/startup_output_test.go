package app

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/server"
)

func TestStartupConsoleOutputCapturesOrderedConsoleStream(t *testing.T) {
	var console bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&console, nil))
	previousLogger := slog.Default()
	slog.SetDefault(logger)
	defer slog.SetDefault(previousLogger)
	slog.Info("startup step 19")
	emitStartupConsoleOutput(
		func() {
			if err := server.WriteBanner(&console, &server.BannerInfo{
				AppName: "Scourli", Version: "1.2.3", Language: "en", Mode: "production",
				HTTPAddr: "http://localhost:8080", SetupToken: "setup-token",
			}); err != nil {
				t.Fatalf("WriteBanner() error: %v", err)
			}
		},
		true, "/tmp/scourli/server.yml", []string{"localhost:8080"}, "production", "test-address.onion", "",
	)

	output := console.String()
	step19 := strings.Index(output, "startup step 19")
	banner := strings.Index(output, "Scourli: 1.2.3")
	setupToken := strings.Index(output, "setup-token")
	firstRun := strings.Index(output, "First-run configuration created")
	listening := strings.Index(output, "Listening on localhost:8080")
	mode := strings.Index(output, "Mode: production")
	tor := strings.Index(output, "Tor: test-address.onion")
	if step19 < 0 || banner <= step19 || setupToken <= banner || firstRun <= setupToken || listening <= firstRun || mode <= listening || tor <= mode {
		t.Fatalf("startup console order is invalid:\n%s", output)
	}
	for _, message := range []string{
		"startup step 19", "First-run configuration created", "Listening on localhost:8080",
		"Mode: production", "Tor: test-address.onion",
	} {
		if count := strings.Count(output, message); count != 1 {
			t.Errorf("console message %q appears %d times, want once", message, count)
		}
	}
	if strings.Contains(output, "I2P:") {
		t.Errorf("disabled I2P emitted a startup line:\n%s", output)
	}
	if strings.Contains(output[:step19], "⚠") || strings.Contains(output[tor+len("Tor: test-address.onion"):], "⚠") {
		t.Errorf("emoji appeared outside the banner:\n%s", output)
	}
	assertStartupConsoleHelperOwnsProductionStep21Logs(t)
}

func assertStartupConsoleHelperOwnsProductionStep21Logs(t *testing.T) {
	t.Helper()
	runnerSource, err := os.ReadFile("runner.go")
	if err != nil {
		t.Fatalf("read runner.go: %v", err)
	}
	source := string(runnerSource)
	if count := strings.Count(source, "emitStartupConsoleOutput("); count != 2 {
		t.Fatalf("emitStartupConsoleOutput references = %d, want one production call and one definition", count)
	}
	helperStart := strings.Index(source, "func emitStartupConsoleOutput(")
	if helperStart < 0 {
		t.Fatal("production startup output helper is missing")
	}
	helperEnd := strings.Index(source[helperStart+len("func emitStartupConsoleOutput("):], "\nfunc ")
	if helperEnd < 0 {
		t.Fatal("could not find the end of the production startup output helper")
	}
	helper := source[helperStart : helperStart+len("func emitStartupConsoleOutput(")+helperEnd]
	for _, message := range []string{
		`slog.Info("First-run configuration created`, `slog.Info("Listening on `,
		`slog.Info("Mode: `, `slog.Info("Tor: `, `slog.Info("I2P: `,
	} {
		if count := strings.Count(source, message); count != 1 {
			t.Errorf("production startup message %q appears %d times, want once", message, count)
		}
		if !strings.Contains(helper, message) {
			t.Errorf("production startup message %q is outside the ordered output helper", message)
		}
	}
}
