//go:build gui && darwin

package gui

import (
	"os"
	"path/filepath"
	"strings"
)

func setAutostart(enabled bool, executable string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	file := filepath.Join(home, "Library", "LaunchAgents", "apimgr.scourli-cli.plist")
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
	content := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\"><dict><key>Label</key><string>apimgr.scourli-cli</string><key>ProgramArguments</key><array><string>" + xmlEscape(executable) + "</string></array><key>RunAtLoad</key><true/></dict></plist>\n"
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
	_, err = os.Stat(filepath.Join(home, "Library", "LaunchAgents", "apimgr.scourli-cli.plist"))
	return err == nil
}

func xmlEscape(value string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&apos;")
	return replacer.Replace(value)
}
