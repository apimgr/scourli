// Package main provides CLI initialization functions
// Per AI.md PART 32: CLI initialization order (NON-NEGOTIABLE)
package main

import (
	"fmt"
	"os"

	"github.com/apimgr/scourli/src/client/path"
	"github.com/apimgr/scourli/src/client/surface"
)

type localizedInitFailure struct {
	message string
	cause   error
}

func (failure localizedInitFailure) Error() string { return failure.message }
func (failure localizedInitFailure) Unwrap() error { return failure.cause }

// InitCLI initializes the CLI environment.
// Per AI.md PART 32: CLI Startup Sequence (NON-NEGOTIABLE)
// 1. Ensure directories exist
// 2. Set correct permissions
// 3. Initialize logging (with rotation)
// 4. Initialize cache
func InitCLI() error {
	// Step 1: Create directories with correct permissions
	if err := path.EnsureDirs(); err != nil {
		return localizedInitFailure{message: surface.Text("client.init.directories_failed"), cause: err}
	}
	return InitCLIRuntime()
}

// InitCLIRuntime initializes logging and cache after command flags and cli.yml
// have been parsed by the command package.
func InitCLIRuntime() error {
	// Step 1: Initialize logging with configuration
	// Per AI.md PART 32 lines 42749-42755: Comprehensive logging
	if err := InitLogging(); err != nil {
		// Non-fatal - log to stderr if file fails
		fmt.Fprintln(os.Stderr, surface.Text("client.init.log_unavailable"))
	}

	// Step 2: Initialize cache
	// Per AI.md PART 32 lines 42756-42760: Cache configuration
	if err := InitCache(); err != nil {
		// Non-fatal - cache is optional
		LogWarn(surface.Text("client.init.cache_unavailable"))
	}

	return nil
}
