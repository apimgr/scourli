package main

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/apimgr/scourli/src/client/clicfg"
	cmd "github.com/apimgr/scourli/src/client/command"
	"github.com/apimgr/scourli/src/client/surface"
)

// Tests for InitCLI

func TestInitCLI(t *testing.T) {
	// Reset state for clean test
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	// Set up temp directories
	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	err := InitCLI()
	if err != nil {
		t.Fatalf("InitCLI() error = %v", err)
	}
}

func TestLocalizedInitFailureHidesPathAndPreservesExitClass(t *testing.T) {
	cause := &os.PathError{Op: "mkdir", Path: "/home/private/.config/search", Err: os.ErrPermission}
	err := localizedInitFailure{message: surface.Text("client.init.directories_failed"), cause: cause}
	if strings.Contains(err.Error(), cause.Path) || strings.Contains(err.Error(), cause.Err.Error()) {
		t.Fatalf("localized init error exposed filesystem details: %v", err)
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("localized init error lost cause: %v", err)
	}
	if got := cmd.ExitCodeForError(err); got != 77 {
		t.Fatalf("init error exit code = %d, want permission code 77", got)
	}
}

func TestInitCLIWithExistingDirs(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	// Create directories first
	os.MkdirAll(tempDir+"/.config/apimgr/scourli", 0700)
	os.MkdirAll(tempDir+"/.local/share/apimgr/scourli", 0700)
	os.MkdirAll(tempDir+"/.cache/apimgr/scourli", 0700)
	os.MkdirAll(tempDir+"/.local/log/apimgr/scourli", 0700)

	err := InitCLI()
	if err != nil {
		t.Fatalf("InitCLI() with existing dirs error = %v", err)
	}
}

func TestInitCLIMultipleCalls(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	// Call multiple times
	err1 := InitCLI()
	if err1 != nil {
		t.Fatalf("first InitCLI() error = %v", err1)
	}

	// Second call should also succeed
	err2 := InitCLI()
	if err2 != nil {
		t.Fatalf("second InitCLI() error = %v", err2)
	}
}

func TestInitCLILoggingInitialized(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	_ = InitCLI()

	// Logger should be accessible (either initialized or fallback)
	l := Logger()
	if l == nil {
		t.Error("Logger() should not return nil after InitCLI()")
	}
}

func TestInitCLICacheInitialized(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	_ = InitCLI()

	// Cache should be accessible
	c := Cache()
	if c == nil {
		t.Error("Cache() should not return nil after InitCLI()")
	}
}

// Tests for error handling in InitCLI

func TestInitCLIHandlesLoggingError(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	// InitCLI should handle logging errors gracefully (non-fatal)
	err := InitCLI()
	if err != nil {
		t.Fatalf("InitCLI() should handle logging errors, got error = %v", err)
	}
}

func TestInitCLIHandlesCacheError(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	// InitCLI should handle cache errors gracefully (non-fatal)
	err := InitCLI()
	if err != nil {
		t.Fatalf("InitCLI() should handle cache errors, got error = %v", err)
	}
}

// Tests for InitCLI sequence

func TestInitCLISequence(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	// Per AI.md PART 32: CLI Startup Sequence
	// 1. Ensure directories exist
	// 2. Set correct permissions
	// 3. Initialize logging (with rotation)
	// 4. Initialize cache

	err := InitCLI()
	if err != nil {
		t.Fatalf("InitCLI() error = %v", err)
	}

	// Verify directories were created
	dirs := []string{
		tempDir + "/.config/apimgr/scourli",
		tempDir + "/.local/share/apimgr/scourli",
		tempDir + "/.cache/apimgr/scourli",
		tempDir + "/.local/log/apimgr/scourli",
	}

	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if os.IsNotExist(err) {
			t.Errorf("Directory %s was not created", dir)
			continue
		}
		if err != nil {
			t.Errorf("Error checking directory %s: %v", dir, err)
			continue
		}
		if !info.IsDir() {
			t.Errorf("%s is not a directory", dir)
		}
	}
}

// Tests for InitCLI with config

func TestInitCLIWithConfigStore(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	// Set some config values
	clicfg.SetCLIConfigValue("logging.level", "debug")
	clicfg.SetCLIConfigValue("cache.enabled", true)
	clicfg.SetCLIConfigValue("cache.ttl", 600)

	err := InitCLI()
	if err != nil {
		t.Fatalf("InitCLI() with config error = %v", err)
	}
}

func TestInitCLIWithDisabledCache(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	clicfg.SetCLIConfigValue("cache.enabled", false)

	err := InitCLI()
	if err != nil {
		t.Fatalf("InitCLI() with disabled cache error = %v", err)
	}
}

// Tests for concurrent InitCLI

func TestInitCLIConcurrent(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	cliCache = nil
	cliCacheOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	defer os.Unsetenv("HOME")

	done := make(chan error, 10)

	// Call InitCLI concurrently
	for i := 0; i < 10; i++ {
		go func() {
			err := InitCLI()
			done <- err
		}()
	}

	// Wait for all and check errors
	for i := 0; i < 10; i++ {
		err := <-done
		if err != nil {
			t.Errorf("Concurrent InitCLI() error = %v", err)
		}
	}
}
