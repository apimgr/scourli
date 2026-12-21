//go:build gui && linux

package gui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func setAutostart(enabled bool, executable string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	file := filepath.Join(home, ".config", "autostart", "scourli-cli.desktop")
	if !enabled {
		err := os.Remove(file)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !filepath.IsAbs(executable) {
		executable, err = filepath.Abs(executable)
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return err
	}
	quote := strings.ReplaceAll(strings.ReplaceAll(executable, "\\", "\\\\"), "\"", "\\\"")
	content := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=scourli-cli\nExec=\"%s\"\nX-GNOME-Autostart-enabled=true\n", quote)
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		return err
	}
	return os.Chmod(file, 0600)
}

func autostartEnabled() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(home, ".config", "autostart", "scourli-cli.desktop"))
	return err == nil
}
