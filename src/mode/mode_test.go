package mode

import (
	"os"
	"runtime"
	"testing"
)

func TestSetProfilingRates(t *testing.T) {
	previousMode := currentMode
	previousDebug := debugEnabled
	previousExplicit := debugExplicit
	previousBlockRate := blockProfileRate
	previousMutexFraction := mutexProfileFraction
	t.Cleanup(func() {
		currentMode = previousMode
		debugEnabled = previousDebug
		debugExplicit = previousExplicit
		blockProfileRate = previousBlockRate
		mutexProfileFraction = previousMutexFraction
		updateAppModeProfilingSettings()
	})

	SetDebugEnabled(false)
	SetProfilingRates(3, 4)
	if blockProfileRate != 3 || mutexProfileFraction != 4 {
		t.Fatalf("configured profile rates = %d/%d, want 3/4", blockProfileRate, mutexProfileFraction)
	}
	if got := runtime.SetMutexProfileFraction(-1); got != 0 {
		t.Fatalf("mutex profiling fraction while debug is off = %d, want 0", got)
	}

	SetDebugEnabled(true)
	if got := runtime.SetMutexProfileFraction(-1); got != 4 {
		t.Fatalf("mutex profiling fraction while debug is on = %d, want 4", got)
	}
	SetDebugEnabled(false)
	if got := runtime.SetMutexProfileFraction(-1); got != 0 {
		t.Fatalf("mutex profiling fraction after disabling debug = %d, want 0", got)
	}
	SetProfilingRates(-1, -1)
	if blockProfileRate != 1 || mutexProfileFraction != 1 {
		t.Fatalf("negative profile rates did not use defaults: %d/%d", blockProfileRate, mutexProfileFraction)
	}
}

func TestAppModeString(t *testing.T) {
	tests := []struct {
		mode AppMode
		want string
	}{
		{AppModeProduction, "production"},
		{AppModeDevelopment, "development"},
		{AppModeDebug, "debug"},
		// Invalid mode should return default "production"
		{AppMode(99), "production"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := tt.mode.String()
			if got != tt.want {
				t.Errorf("AppMode.String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSetAppMode(t *testing.T) {
	// Save original
	orig := currentMode
	origDebug := debugEnabled
	origExplicit := debugExplicit
	defer func() {
		currentMode = orig
		debugEnabled, debugExplicit = origDebug, origExplicit
	}()

	tests := []struct {
		input string
		want  AppMode
	}{
		{"dev", AppModeDevelopment},
		{"development", AppModeDevelopment},
		{"Development", AppModeDevelopment},
		{"DEV", AppModeDevelopment},
		{"debug", AppModeDebug},
		{"DEBUG", AppModeDebug},
		{"prod", AppModeProduction},
		{"production", AppModeProduction},
		{"Production", AppModeProduction},
		{"PRODUCTION", AppModeProduction},
		{"", AppModeProduction},
		{"invalid", AppModeProduction},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			SetAppMode(tt.input)
			got := GetCurrentAppMode()
			if got != tt.want {
				t.Errorf("SetAppMode(%q) -> GetCurrentAppMode() = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestSetDebugEnabled(t *testing.T) {
	// Save original
	orig := debugEnabled
	origExplicit := debugExplicit
	defer func() { debugEnabled, debugExplicit = orig, origExplicit }()

	SetDebugEnabled(true)
	if !IsDebugEnabled() {
		t.Error("SetDebugEnabled(true) -> IsDebugEnabled() = false, want true")
	}

	SetDebugEnabled(false)
	if IsDebugEnabled() {
		t.Error("SetDebugEnabled(false) -> IsDebugEnabled() = true, want false")
	}
}

func TestGetCurrentAppMode(t *testing.T) {
	// Save original
	orig := currentMode
	defer func() { currentMode = orig }()

	currentMode = AppModeDevelopment
	if GetCurrentAppMode() != AppModeDevelopment {
		t.Error("GetCurrentAppMode() should return AppModeDevelopment")
	}

	currentMode = AppModeProduction
	if GetCurrentAppMode() != AppModeProduction {
		t.Error("GetCurrentAppMode() should return AppModeProduction")
	}
}

func TestIsAppModeDev(t *testing.T) {
	orig := currentMode
	defer func() { currentMode = orig }()

	currentMode = AppModeDevelopment
	if !IsAppModeDev() {
		t.Error("IsAppModeDev() should return true in development mode")
	}

	currentMode = AppModeProduction
	if IsAppModeDev() {
		t.Error("IsAppModeDev() should return false in production mode")
	}
}

func TestIsAppModeProd(t *testing.T) {
	orig := currentMode
	defer func() { currentMode = orig }()

	currentMode = AppModeProduction
	if !IsAppModeProd() {
		t.Error("IsAppModeProd() should return true in production mode")
	}

	currentMode = AppModeDevelopment
	if IsAppModeProd() {
		t.Error("IsAppModeProd() should return false in development mode")
	}
}

func TestGetAppModeString(t *testing.T) {
	origMode := currentMode
	origDebug := debugEnabled
	defer func() {
		currentMode = origMode
		debugEnabled = origDebug
	}()

	tests := []struct {
		name  string
		mode  AppMode
		debug bool
		want  string
	}{
		{"production without debug", AppModeProduction, false, "production"},
		{"production with debug", AppModeProduction, true, "production [debugging]"},
		{"development without debug", AppModeDevelopment, false, "development"},
		{"development with debug", AppModeDevelopment, true, "development [debugging]"},
		{"debug without debugging", AppModeDebug, false, "debug"},
		{"debug with debugging", AppModeDebug, true, "debug [debugging]"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			currentMode = tt.mode
			debugEnabled = tt.debug
			got := GetAppModeString()
			if got != tt.want {
				t.Errorf("GetAppModeString() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFromEnv(t *testing.T) {
	// Save original state
	origMode := currentMode
	origDebug := debugEnabled
	origModeEnv := os.Getenv("MODE")
	origDebugEnv := os.Getenv("DEBUG")
	defer func() {
		currentMode = origMode
		debugEnabled = origDebug
		os.Setenv("MODE", origModeEnv)
		os.Setenv("DEBUG", origDebugEnv)
	}()

	tests := []struct {
		name      string
		modeEnv   string
		debugEnv  string
		wantMode  AppMode
		wantDebug bool
	}{
		{
			name:      "no environment variables",
			modeEnv:   "",
			debugEnv:  "",
			wantMode:  AppModeProduction,
			wantDebug: false,
		},
		{
			name:      "MODE=dev",
			modeEnv:   "dev",
			debugEnv:  "",
			wantMode:  AppModeDevelopment,
			wantDebug: false,
		},
		{
			name:      "MODE=development",
			modeEnv:   "development",
			debugEnv:  "",
			wantMode:  AppModeDevelopment,
			wantDebug: false,
		},
		{
			name:      "MODE=prod",
			modeEnv:   "prod",
			debugEnv:  "",
			wantMode:  AppModeProduction,
			wantDebug: false,
		},
		{
			name:      "MODE=production",
			modeEnv:   "production",
			debugEnv:  "",
			wantMode:  AppModeProduction,
			wantDebug: false,
		},
		{
			name:      "DEBUG=true",
			modeEnv:   "",
			debugEnv:  "true",
			wantMode:  AppModeProduction,
			wantDebug: true,
		},
		{
			name:      "DEBUG=1",
			modeEnv:   "",
			debugEnv:  "1",
			wantMode:  AppModeProduction,
			wantDebug: true,
		},
		{
			name:      "DEBUG=yes",
			modeEnv:   "",
			debugEnv:  "yes",
			wantMode:  AppModeProduction,
			wantDebug: true,
		},
		{
			name:      "DEBUG=false (not truthy)",
			modeEnv:   "",
			debugEnv:  "false",
			wantMode:  AppModeProduction,
			wantDebug: false,
		},
		{
			name:      "MODE=dev and DEBUG=true",
			modeEnv:   "dev",
			debugEnv:  "true",
			wantMode:  AppModeDevelopment,
			wantDebug: true,
		},
		{
			name:      "MODE=production and DEBUG=1",
			modeEnv:   "production",
			debugEnv:  "1",
			wantMode:  AppModeProduction,
			wantDebug: true,
		},
		{
			name:      "MODE=debug defaults the debug flag on",
			modeEnv:   "debug",
			debugEnv:  "",
			wantMode:  AppModeDebug,
			wantDebug: true,
		},
		{
			name:      "MODE=debug and DEBUG=false runs debug mode with debug off",
			modeEnv:   "debug",
			debugEnv:  "false",
			wantMode:  AppModeDebug,
			wantDebug: false,
		},
		{
			name:      "MODE=debug and DEBUG=true",
			modeEnv:   "debug",
			debugEnv:  "true",
			wantMode:  AppModeDebug,
			wantDebug: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Reset state before each test
			currentMode = AppModeProduction
			debugEnabled = false

			// Set environment variables; an empty case value means "unset",
			// which FromEnv treats differently from an explicitly empty DEBUG
			os.Setenv("MODE", tt.modeEnv)
			if tt.debugEnv == "" {
				os.Unsetenv("DEBUG")
			} else {
				os.Setenv("DEBUG", tt.debugEnv)
			}

			// Call FromEnv
			FromEnv()

			// Verify results
			if currentMode != tt.wantMode {
				t.Errorf("FromEnv() currentMode = %v, want %v", currentMode, tt.wantMode)
			}
			if debugEnabled != tt.wantDebug {
				t.Errorf("FromEnv() debugEnabled = %v, want %v", debugEnabled, tt.wantDebug)
			}
		})
	}
}

func TestFromEnvModeNotSet(t *testing.T) {
	// Save original state
	origMode := currentMode
	origDebug := debugEnabled
	origModeEnv := os.Getenv("MODE")
	origDebugEnv := os.Getenv("DEBUG")
	defer func() {
		currentMode = origMode
		debugEnabled = origDebug
		os.Setenv("MODE", origModeEnv)
		os.Setenv("DEBUG", origDebugEnv)
	}()

	// Test that MODE="" doesn't change existing mode
	currentMode = AppModeDevelopment
	debugEnabled = false
	os.Setenv("MODE", "")
	os.Setenv("DEBUG", "")

	FromEnv()

	// Mode should remain unchanged when MODE env is empty
	if currentMode != AppModeDevelopment {
		t.Errorf("FromEnv() with empty MODE should not change currentMode, got %v want %v", currentMode, AppModeDevelopment)
	}
}

func TestDebugModeDefaultAndExplicitOverride(t *testing.T) {
	originalMode, originalDebug, originalExplicit := currentMode, debugEnabled, debugExplicit
	defer func() {
		currentMode, debugEnabled, debugExplicit = originalMode, originalDebug, originalExplicit
		updateAppModeProfilingSettings()
	}()

	debugExplicit = false
	SetAppMode("debug")
	if !IsDebugEnabled() || !IsAppModeDev() || GetAppModeString() != "debug [debugging]" {
		t.Fatalf("debug mode default = (%t, %t, %q), want enabled, dev, debug [debugging]", IsDebugEnabled(), IsAppModeDev(), GetAppModeString())
	}

	debugExplicit = false
	SetDebugEnabled(false)
	SetAppMode("debug")
	if IsDebugEnabled() || !IsAppModeDev() || GetAppModeString() != "debug" {
		t.Fatalf("explicit debug-off override = (%t, %t, %q), want disabled, dev, debug", IsDebugEnabled(), IsAppModeDev(), GetAppModeString())
	}
}

func TestUpdateAppModeProfilingSettings(t *testing.T) {
	// Save original
	origDebug := debugEnabled
	defer func() {
		debugEnabled = origDebug
		// Reset profiling to default state
		updateAppModeProfilingSettings()
	}()

	// Test debug enabled path - profiling should be enabled
	debugEnabled = true
	updateAppModeProfilingSettings()
	// Function sets runtime.SetBlockProfileRate(1) and runtime.SetMutexProfileFraction(1)
	// We can't easily verify the runtime state, but we verify the function doesn't panic

	// Test debug disabled path - profiling should be disabled
	debugEnabled = false
	updateAppModeProfilingSettings()
	// Function sets runtime.SetBlockProfileRate(0) and runtime.SetMutexProfileFraction(0)
}
