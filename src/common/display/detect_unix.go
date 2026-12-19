//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly
// +build linux darwin freebsd openbsd netbsd dragonfly

package display

import (
	"os"
	"runtime"
	"strings"
)

var getGOOSFunc = func() string { return runtime.GOOS }

// detectPlatformDisplay detects display availability on Unix-like systems
func (e *DisplayEnv) detectPlatformDisplay() {
	switch getGOOSFunc() {
	case "darwin":
		e.detectMacOSDisplay()
	default:
		e.detectUnixDisplay()
	}
}

func platformSupportsUTF8() bool {
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		locale := os.Getenv(name)
		if locale == "" {
			continue
		}
		locale = strings.ToUpper(locale)
		return strings.Contains(locale, "UTF-8") || strings.Contains(locale, "UTF8")
	}
	return false
}

// detectUnixDisplay detects display on Linux/BSD systems
func (e *DisplayEnv) detectUnixDisplay() {
	// Check for Wayland first (preferred over X11)
	if waylandDisplay := os.Getenv("WAYLAND_DISPLAY"); waylandDisplay != "" {
		e.HasDisplay = true
		e.DisplayType = DisplayTypeWayland
		return
	}

	// Check for X11
	if xDisplay := os.Getenv("DISPLAY"); xDisplay != "" {
		e.HasDisplay = true
		e.DisplayType = DisplayTypeX11
		return
	}

	// No display available
	e.HasDisplay = false
	e.DisplayType = DisplayTypeNone
}
