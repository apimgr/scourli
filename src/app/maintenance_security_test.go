package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/email"
)

func TestValidSecurityTrackingID(t *testing.T) {
	for _, id := range []string{"sec_0123456789abcdef", "sec_ABCDEF0123456789"} {
		if !validSecurityTrackingID(id) {
			t.Errorf("validSecurityTrackingID(%q) = false", id)
		}
	}
	for _, id := range []string{"", "sec_0123456789abcdeg", "sec_0123456789abcdef00", "../sec_0123456789ab"} {
		if validSecurityTrackingID(id) {
			t.Errorf("validSecurityTrackingID(%q) = true", id)
		}
	}
}

func TestSecurityStatusNoticeUsesLocalizedTemplateAndStatus(t *testing.T) {
	subject, body, err := email.NewEmailTemplate().RenderLocalized(email.TemplateSecurityReportStatus, "en", map[string]string{
		"tracking_id": "sec_0123456789abcdef",
		"status":      "Triaged",
	})
	if err != nil {
		t.Fatalf("render status template: %v", err)
	}
	if subject != "Security report status updated" {
		t.Fatalf("subject = %q, want localized security-report status subject", subject)
	}
	if body != "The status of security report sec_0123456789abcdef is now Triaged." {
		t.Fatalf("body = %q, want localized status notice without report content", body)
	}
	if strings.Contains(strings.ToLower(body), "summary") || strings.Contains(strings.ToLower(body), "endpoint") {
		t.Fatalf("body = %q, must not contain report content", body)
	}
}

func TestSecurityMaintenanceUsageValidation(t *testing.T) {
	previousLanguage := flagLang
	flagLang = "en"
	t.Cleanup(func() { flagLang = previousLanguage })
	validID := "sec_0123456789abcdef"
	tests := []struct {
		name   string
		action string
		args   []string
		want   string
	}{
		{name: "unknown action", action: "remove", want: "unknown security action"},
		{name: "missing show id", action: "show", want: "show requires one tracking ID"},
		{name: "invalid list status", action: "list", args: []string{"--status", "unknown"}, want: "invalid status"},
		{name: "missing export id", action: "export", want: "export requires a tracking ID"},
		{name: "update without fields", action: "update", args: []string{validID}, want: "at least one field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reason, usage, invalid := securityMaintenanceUsageError(tt.action, tt.args)
			if !invalid || !strings.Contains(reason, tt.want) {
				t.Fatalf("securityMaintenanceUsageError(%q, %q) = (%q, %q, %v), want reason containing %q", tt.action, tt.args, reason, usage, invalid, tt.want)
			}
			if !strings.HasPrefix(usage, "Usage:") {
				t.Fatalf("usage = %q, want usage hint", usage)
			}
		})
	}
	if reason, usage, invalid := securityMaintenanceUsageError("show", []string{validID}); invalid || reason != "" || usage != "" {
		t.Fatalf("valid show arguments returned (%q, %q, %v)", reason, usage, invalid)
	}
}

func TestValidateSecurityUpdateFields(t *testing.T) {
	valid := func(status, comment, disclosure, severity string) error {
		return validateSecurityUpdateFields(status, comment, disclosure, severity)
	}
	tests := []struct {
		name       string
		status     string
		comment    string
		disclosure string
		severity   string
		wantError  bool
	}{
		{name: "valid fields", status: "triaged", comment: "reviewed", disclosure: "2026-12-01", severity: "high"},
		{name: "invalid status", status: "unknown", wantError: true},
		{name: "comment too long", comment: strings.Repeat("x", 2001), wantError: true},
		{name: "invalid disclosure date", disclosure: "2026-13-01", wantError: true},
		{name: "invalid severity", severity: "urgent", wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := valid(test.status, test.comment, test.disclosure, test.severity)
			if (err != nil) != test.wantError {
				t.Fatalf("validateSecurityUpdateFields() error = %v, wantError %v", err, test.wantError)
			}
			if test.wantError && !errors.Is(err, errInvalidSecurityUpdate) {
				t.Errorf("error = %v, want errInvalidSecurityUpdate", err)
			}
		})
	}
}

func TestSecurityUpdateExitCode(t *testing.T) {
	if got := securityUpdateExitCode(fmt.Errorf("wrapped: %w", errInvalidSecurityUpdate)); got != 65 {
		t.Errorf("securityUpdateExitCode(invalid update) = %d, want 65", got)
	}
	if got := securityUpdateExitCode(errors.New("database failure")); got != 1 {
		t.Errorf("securityUpdateExitCode(runtime failure) = %d, want 1", got)
	}
}

func TestSecurityMaintenanceUsageGoesToStderrAndExitsTwo(t *testing.T) {
	previousLanguage := flagLang
	flagLang = "en"
	t.Cleanup(func() { flagLang = previousLanguage })
	oldArgs, oldStderr, oldExit := os.Args, os.Stderr, exitFunc
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stderr pipe: %v", err)
	}
	os.Args = []string{"scourli", "--maintenance", "security", "remove"}
	os.Stderr = writePipe
	var exitCode int
	exitFunc = func(code int) { exitCode = code }
	t.Cleanup(func() {
		os.Args, os.Stderr, exitFunc = oldArgs, oldStderr, oldExit
		if err := writePipe.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close stderr writer: %v", err)
		}
		if err := readPipe.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close stderr reader: %v", err)
		}
	})

	stdout := captureStdout(t, func() { runMaintenance("security") })
	if err := writePipe.Close(); err != nil {
		t.Fatalf("close stderr writer: %v", err)
	}
	stderr, err := io.ReadAll(readPipe)
	if err != nil {
		t.Fatalf("read stderr: %v", err)
	}
	if exitCode != 2 {
		t.Fatalf("exit code = %d, want 2", exitCode)
	}
	if stdout != "" {
		t.Fatalf("usage error wrote to stdout: %q", stdout)
	}
	if !strings.Contains(string(stderr), "Error: unknown security action") || !strings.Contains(string(stderr), "Usage:") {
		t.Fatalf("stderr = %q, want problem and usage hint", stderr)
	}
}
