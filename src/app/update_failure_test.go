package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type capturedUpdateFailure struct {
	version string
	reason  string
	calls   int
}

func (failure *capturedUpdateFailure) NotifyUpdateFailed(version, reason string) {
	failure.version = version
	failure.reason = reason
	failure.calls++
}

func TestUpdateFailureNotificationUsesLocalStartupState(t *testing.T) {
	notifier := &capturedUpdateFailure{}
	notifyUpdateFailure(notifier, "2.0.0", "staged update could not be applied")
	if notifier.calls != 1 || notifier.version != "2.0.0" || notifier.reason != "staged update could not be applied" {
		t.Fatalf("notification = %#v, want one call with local version and reason", notifier)
	}

	notifyUpdateFailure(notifier, "", "")
	if notifier.calls != 1 {
		t.Fatalf("empty update failure emitted a notification: %#v", notifier)
	}
}

func TestUpdateFailureStartupUsesNoUndeclaredEnvironmentMarkers(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate test source")
	}
	source, err := os.ReadFile(filepath.Join(filepath.Dir(sourceFile), "runner.go"))
	if err != nil {
		t.Fatalf("read runner.go: %v", err)
	}
	for _, marker := range []string{"_SCOURLI_UPDATE_FAILED", "_SCOURLI_UPDATE_FAILED_VERSION"} {
		if strings.Contains(string(source), marker) {
			t.Errorf("runner.go still uses undeclared environment marker %q", marker)
		}
	}
}
