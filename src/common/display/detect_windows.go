//go:build windows
// +build windows

package display

import (
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// detectPlatformDisplay detects display availability on Windows
func (e *DisplayEnv) detectPlatformDisplay() {
	// Check if running as a Windows Service
	// Services typically have no interactive session
	if isWindowsService() {
		e.HasDisplay = false
		e.DisplayType = DisplayTypeNone
		return
	}

	// Check if running over SSH (OpenSSH for Windows)
	if e.IsSSH || e.IsMosh {
		e.HasDisplay = false
		e.DisplayType = DisplayTypeNone
		return
	}

	// Windows always has a display in interactive sessions
	e.HasDisplay = true
	e.DisplayType = DisplayTypeWindows
}

func platformSupportsUTF8() bool {
	codePage, err := windows.GetConsoleOutputCP()
	return err == nil && codePage == 65001
}

// isWindowsService attempts to detect if running as a Windows Service
func isWindowsService() bool {
	inService, err := svc.IsWindowsService()
	return windowsServiceState(inService, err)
}

func windowsServiceState(inService bool, err error) bool {
	return err == nil && inService
}
