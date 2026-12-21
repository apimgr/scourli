package app

import (
	"errors"
	"strings"
	"testing"
)

func TestRestoreStartCommandLineIncludesDetectedCommand(t *testing.T) {
	const command = "systemctl start scourli"
	got := restoreStartCommandLine(command, nil)
	if !strings.Contains(got, command) {
		t.Fatalf("restoreStartCommandLine() = %q, want detected command %q", got, command)
	}
}

func TestRestoreStartCommandLineOmitsCommandWhenUndetected(t *testing.T) {
	got := restoreStartCommandLine("", errors.New("service manager not found"))
	if got != "" {
		t.Fatalf("restoreStartCommandLine() = %q, want no fabricated command", got)
	}
}
