package mode

import (
	"os"
	"runtime"
	"strings"

	"github.com/apimgr/scourli/src/config"
)

var (
	currentMode          = AppModeProduction
	debugEnabled         = false
	debugExplicit        = false
	blockProfileRate     = 1
	mutexProfileFraction = 1
)

// AppMode represents the application operational mode
// Per AI.md PART 6: Application Modes
type AppMode int

const (
	AppModeProduction AppMode = iota
	AppModeDevelopment
	AppModeDebug
)

func (m AppMode) String() string {
	switch m {
	case AppModeDevelopment:
		return "development"
	case AppModeDebug:
		return "debug"
	default:
		return "production"
	}
}

// SetAppMode sets the application mode
// Per AI.md PART 6: Mode shortcuts (dev/devel/development, prod/production, debug)
func SetAppMode(m string) {
	debugDefault := false
	switch strings.ToLower(m) {
	case "dev", "devel", "development":
		currentMode = AppModeDevelopment
	case "debug":
		currentMode = AppModeDebug
		debugDefault = true
	default:
		currentMode = AppModeProduction
	}
	setDebugDefault(debugDefault)
	updateAppModeProfilingSettings()
}

// SetDebugEnabled sets the debug flag explicitly; this always wins over MODE=debug.
// Per AI.md PART 6: Debug Flag
func SetDebugEnabled(enabled bool) {
	debugExplicit = true
	debugEnabled = enabled
	updateAppModeProfilingSettings()
}

// setDebugDefault applies the MODE=debug default unless an explicit flag was set.
func setDebugDefault(enabled bool) {
	if !debugExplicit {
		debugEnabled = enabled
		updateAppModeProfilingSettings()
	}
}

// updateAppModeProfilingSettings enables/disables profiling based on debug flag
func updateAppModeProfilingSettings() {
	if debugEnabled {
		runtime.SetBlockProfileRate(blockProfileRate)
		runtime.SetMutexProfileFraction(mutexProfileFraction)
	} else {
		runtime.SetBlockProfileRate(0)
		runtime.SetMutexProfileFraction(0)
	}
}

// SetProfilingRates applies the configured sampling rates while debugging is enabled.
func SetProfilingRates(blockRate, mutexFraction int) {
	if blockRate < 0 {
		blockRate = 1
	}
	if mutexFraction < 0 {
		mutexFraction = 1
	}
	blockProfileRate = blockRate
	mutexProfileFraction = mutexFraction
	updateAppModeProfilingSettings()
}

// GetCurrentAppMode returns the current application mode
func GetCurrentAppMode() AppMode {
	return currentMode
}

// IsAppModeDev returns true in development mode and in debug mode.
// Per AI.md PART 1: Intent-revealing names required
func IsAppModeDev() bool {
	return currentMode == AppModeDevelopment || currentMode == AppModeDebug
}

// IsAppModeProd returns true if in production mode
// Per AI.md PART 1: Intent-revealing names required
func IsAppModeProd() bool {
	return currentMode == AppModeProduction
}

// IsDebugEnabled returns true if debug mode is enabled (--debug or DEBUG=true)
// Per AI.md PART 6: Debug Flag
func IsDebugEnabled() bool {
	return debugEnabled
}

// GetAppModeString returns mode string with debug suffix if enabled
func GetAppModeString() string {
	s := currentMode.String()
	if debugEnabled {
		s += " [debugging]"
	}
	return s
}

// FromEnv sets mode and debug from environment variables.
// Per AI.md PART 6: MODE=debug selects debug mode and defaults the debug flag
// to on, but a non-empty DEBUG env var (truthy OR falsy) wins over that default.
// MODE=debug DEBUG=false runs debug mode with debug off; DEBUG="" uses the default.
// The --debug CLI flag (applied after this) wins over both.
func FromEnv() {
	debugExplicit = false
	if m := os.Getenv("MODE"); m != "" {
		SetAppMode(m)
	}
	// A non-empty DEBUG overrides the mode default; an empty value behaves as
	// unset. MODE=debug DEBUG=false runs debug mode with debug off.
	if v, set := os.LookupEnv("DEBUG"); set && strings.TrimSpace(v) != "" {
		SetDebugEnabled(config.ParseBoolOrDefault("DEBUG", v, false))
	}
}
