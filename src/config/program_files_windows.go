//go:build windows

package config

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func programFilesDirectory() string {
	path, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err == nil && filepath.IsAbs(path) {
		return path
	}
	windowsDirectory, err := windows.GetWindowsDirectory()
	if err == nil && filepath.IsAbs(windowsDirectory) {
		return filepath.Join(filepath.Dir(windowsDirectory), "Program Files")
	}
	return `C:\Program Files`
}
