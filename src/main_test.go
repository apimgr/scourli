package main

import (
	"bytes"
	"errors"
	"testing"
)

func TestWriteMainErrorPrefixesProgramName(t *testing.T) {
	var output bytes.Buffer
	if err := writeMainError(&output, "renamed-scourli", errors.New("configuration failed")); err != nil {
		t.Fatalf("writeMainError() error: %v", err)
	}
	if got, want := output.String(), "renamed-scourli: configuration failed\n"; got != want {
		t.Fatalf("main error = %q, want %q", got, want)
	}
}

func TestWriteMainErrorDoesNotDuplicateProgramName(t *testing.T) {
	var output bytes.Buffer
	if err := writeMainError(&output, "scourli", errors.New("scourli: startup failed")); err != nil {
		t.Fatalf("writeMainError() error: %v", err)
	}
	if got, want := output.String(), "scourli: startup failed\n"; got != want {
		t.Fatalf("main error = %q, want %q", got, want)
	}
}

type failingMainErrorWriter struct{}

func (failingMainErrorWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestWriteMainErrorReturnsDestinationFailure(t *testing.T) {
	if err := writeMainError(failingMainErrorWriter{}, "scourli", errors.New("startup failed")); err == nil {
		t.Fatal("writeMainError() error = nil, want destination write error")
	}
}
