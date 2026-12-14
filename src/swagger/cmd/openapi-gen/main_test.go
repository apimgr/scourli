package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunWritesOpenAPISpec(t *testing.T) {
	output := filepath.Join(t.TempDir(), "openapi.json")
	if code := run([]string{"-output", output}, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
		t.Fatalf("run() = %d, want 0", code)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read generated spec: %v", err)
	}
	if !json.Valid(data) {
		t.Fatal("generated spec is not valid JSON")
	}
}

func TestRunReportsOpenAPIWriteFailure(t *testing.T) {
	output := filepath.Join(t.TempDir(), "missing", "openapi.json")
	var stderr bytes.Buffer
	if code := run([]string{"-output", output}, &bytes.Buffer{}, &stderr); code != 1 {
		t.Fatalf("run() = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "write OpenAPI spec") {
		t.Fatalf("stderr = %q, want write context", stderr.String())
	}
}

func TestRunReportsUsageErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-unknown"}, &stdout, &stderr); code != 2 {
		t.Fatalf("run() = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "Usage: openapi-gen") {
		t.Fatalf("stderr = %q, want a usage hint", stderr.String())
	}
}

func TestRunHelpWritesToStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-h"}, &stdout, &stderr); code != 0 {
		t.Fatalf("run() = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "Usage: openapi-gen") || stderr.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q; want help on stdout only", stdout.String(), stderr.String())
	}
}
