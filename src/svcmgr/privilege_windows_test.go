//go:build windows

package svcmgr

import (
	"os"
	"strings"
	"testing"
)

func TestEscapeWindowsArguments(t *testing.T) {
	got := escapeWindowsArguments([]string{`C:\Program Files\scourli.exe`, "--config", `C:\Users\Test User\config`})
	want := `"C:\Program Files\scourli.exe" --config "C:\Users\Test User\config"`
	if got != want {
		t.Fatalf("escapeWindowsArguments() = %q, want %q", got, want)
	}
}

func TestCanRequestWindowsElevation(t *testing.T) {
	tests := []struct {
		name     string
		elevated bool
		desktop  bool
		console  bool
		want     bool
	}{
		{name: "already elevated", elevated: true, desktop: true, console: true},
		{name: "interactive desktop", desktop: true, want: true},
		{name: "interactive console", console: true, want: true},
		{name: "background process"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := canRequestWindowsElevation(test.elevated, test.desktop, test.console); got != test.want {
				t.Fatalf("canRequestWindowsElevation() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestExecElevatedCommandRejectsNonInteractiveFallback(t *testing.T) {
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open null device: %v", err)
	}
	defer stdin.Close()

	err = execElevatedCommand("scourli.exe", []string{"--service", "--install"}, false, stdin, os.Stdout, os.Stderr)
	if err == nil || !strings.Contains(err.Error(), "interactive console") {
		t.Fatalf("execElevatedCommand() error = %v, want interactive-console error", err)
	}
}
