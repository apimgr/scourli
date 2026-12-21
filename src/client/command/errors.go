package cmd

import (
	"errors"
	"os"

	"github.com/apimgr/scourli/src/client/api"
	clientupdate "github.com/apimgr/scourli/src/client/update"
)

type localizedSentinel string

func (sentinel localizedSentinel) Error() string { return localizedCLIText(string(sentinel)) }

type localizedFailure struct {
	message string
	cause   error
}

func (failure localizedFailure) Error() string { return failure.message }
func (failure localizedFailure) Unwrap() error { return failure.cause }

// Sentinel errors used to select the CLI process exit code.
// Per AI.md PART 32 Exit Codes table.
var (
	// ErrConfiguration indicates missing/invalid client configuration (exit 78).
	ErrConfiguration        error = localizedSentinel("configuration error")
	ErrClientUpdateRequired error = localizedSentinel("client update required")
	// ErrUsage indicates invalid command-line arguments (exit 2).
	ErrUsage error = localizedSentinel("usage error")
	// ErrNoProgrammableCompletion indicates a shell without programmable completions (exit 2).
	ErrNoProgrammableCompletion error = localizedSentinel("shell has no programmable completion")
)

// ExitCodeForError maps an error returned from ExecuteClientCLI to the exit
// code documented in AI.md PART 32's Exit Codes table.
func ExitCodeForError(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrUsage):
		return 2
	case errors.Is(err, ErrNoProgrammableCompletion):
		return 2
	case errors.Is(err, api.ErrNotFound):
		return 66
	case errors.Is(err, api.ErrAuthentication):
		return 77
	case errors.Is(err, api.ErrConnection):
		return 69
	case errors.Is(err, ErrConfiguration):
		return 78
	case errors.Is(err, api.ErrInvalidInput):
		return 65
	case errors.Is(err, clientupdate.ErrConnection):
		return 69
	case errors.Is(err, clientupdate.ErrPermission):
		return 77
	case errors.Is(err, clientupdate.ErrIO):
		return 74
	case errors.Is(err, os.ErrPermission):
		return 77
	case errors.Is(err, ErrClientUpdateRequired):
		return 1
	default:
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return 74
		}
		return 1
	}
}
