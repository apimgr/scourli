package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/client/api"
	clientupdate "github.com/apimgr/scourli/src/client/update"
)

// TestExitCodeForError covers every branch of the sentinel-error-to-exit-code
// mapping documented in AI.md PART 32's Exit Codes table.
func TestExitCodeForError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"nil error", nil, 0},
		{"usage error direct", ErrUsage, 2},
		{"usage error wrapped", fmt.Errorf("bad flag: %w", ErrUsage), 2},
		{"shell has no programmable completion", ErrNoProgrammableCompletion, 2},
		{"invalid input", api.ErrInvalidInput, 65},
		{"invalid input wrapped", fmt.Errorf("rejected: %w", api.ErrInvalidInput), 65},
		{"not found direct", api.ErrNotFound, 66},
		{"not found wrapped", fmt.Errorf("lookup failed: %w", api.ErrNotFound), 66},
		{"authentication direct", api.ErrAuthentication, 77},
		{"authentication wrapped", fmt.Errorf("auth failed: %w", api.ErrAuthentication), 77},
		{"connection direct", api.ErrConnection, 69},
		{"connection wrapped", fmt.Errorf("dial failed: %w", api.ErrConnection), 69},
		{"configuration direct", ErrConfiguration, 78},
		{"configuration wrapped", fmt.Errorf("no server: %w", ErrConfiguration), 78},
		{"update connection", clientupdate.ErrConnection, 69},
		{"update permission", clientupdate.ErrPermission, 77},
		{"update I/O failure", clientupdate.ErrIO, 74},
		{"invalid update artifact", clientupdate.ErrInvalidArtifact, 1},
		{"filesystem permission error", &os.PathError{Op: "mkdir", Path: "/tmp/search", Err: os.ErrPermission}, 77},
		{"filesystem I/O error", &os.PathError{Op: "mkdir", Path: "/tmp/search", Err: errors.New("device error")}, 74},
		{"unmapped error falls through to default", errors.New("boom"), 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExitCodeForError(tt.err)
			if got != tt.want {
				t.Errorf("ExitCodeForError(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}

func TestLocalizedClientUpdateFailureKeepsExitClassAndHidesSystemDetails(t *testing.T) {
	cause := fmt.Errorf("replace /home/private/scourli-cli: %w", os.ErrPermission)
	err := localizedClientUpdateFailure(fmt.Errorf("%w: %v", clientupdate.ErrPermission, cause))
	if !errors.Is(err, clientupdate.ErrPermission) {
		t.Fatalf("localized update failure lost permission classification: %v", err)
	}
	if got := ExitCodeForError(err); got != 77 {
		t.Fatalf("localized update failure exit code = %d, want 77", got)
	}
	if strings.Contains(err.Error(), "/home/private/scourli-cli") || strings.Contains(err.Error(), "replace /home/private") {
		t.Fatalf("localized update failure exposed local filesystem details: %v", err)
	}
}

// TestExitCodeForErrorPriorityOrder verifies that when an error could
// plausibly match more than one sentinel, the switch's declared order wins.
// ErrUsage is checked before ErrConfiguration, so a hypothetical error
// wrapping both would resolve to the usage exit code.
func TestExitCodeForErrorPriorityOrder(t *testing.T) {
	wrapped := fmt.Errorf("%w: %w", ErrUsage, ErrConfiguration)
	got := ExitCodeForError(wrapped)
	if got != 2 {
		t.Errorf("ExitCodeForError(usage+configuration) = %d, want 2 (ErrUsage checked first)", got)
	}
}
