//go:build gui && windows

package gui

import (
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

func setAutostart(enabled bool, executable string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if !enabled {
		err := key.DeleteValue("scourli-cli")
		if err == registry.ErrNotExist {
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
	return key.SetStringValue("scourli-cli", `"`+executable+`"`)
}

func autostartEnabled() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	_, _, err = key.GetStringValue("scourli-cli")
	return err == nil
}
