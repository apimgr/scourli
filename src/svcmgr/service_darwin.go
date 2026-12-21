//go:build darwin

package svcmgr

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/config"
)

func isContainerServiceManager() bool {
	return config.IsRunningInContainer()
}

// Install installs the launchd service on macOS.
func (sm *ServiceManager) Install() error {
	return sm.installLaunchd()
}

// Uninstall removes the launchd service on macOS.
func (sm *ServiceManager) Uninstall() error {
	return sm.uninstallLaunchd()
}

// Status returns the launchd service status on macOS.
func (sm *ServiceManager) Status() (string, error) {
	if sm.hasLaunchdUserAgent() {
		return sm.statusLaunchdUserAgent()
	}
	return sm.statusLaunchd()
}

func (sm *ServiceManager) installationState() (bool, bool, string, error) {
	systemPath := sm.getLaunchdPath()
	userPath, userPathErr := sm.getLaunchdUserAgentPath()
	path := systemPath
	userAgent := false
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && userPathErr == nil {
		path = userPath
		userAgent = true
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, false, "unknown", err
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, false, "stopped", nil
		}
		return false, false, "unknown", err
	}
	domain := "system"
	if userAgent {
		domain = "gui/" + strconv.Itoa(os.Getuid())
	}
	output, err := exec.Command("launchctl", "print-disabled", domain).CombinedOutput()
	if err != nil {
		return true, false, "unknown", fmt.Errorf("query launchd autostart state: %w", err)
	}
	enabled, known := launchdEnabledState(string(output), launchdLabel())
	if !known {
		return true, false, "unknown", fmt.Errorf("launchd did not report autostart state for %s", launchdLabel())
	}
	state := "stopped"
	if userAgent {
		out, err := exec.Command("launchctl", "print", domain+"/"+launchdLabel()).CombinedOutput()
		if err != nil && !launchdJobNotLoaded(string(out)) {
			return true, enabled, "unknown", fmt.Errorf("query launchd user-agent state: %w", err)
		}
		if err == nil && strings.Contains(string(out), "state = running") {
			state = "running"
		}
	} else {
		state, err = sm.statusLaunchd()
		if err != nil {
			return true, enabled, "unknown", err
		}
		if state == "active" {
			state = "running"
		} else {
			state = "stopped"
		}
	}
	return true, enabled, state, nil
}

func launchdEnabledState(output, label string) (bool, bool) {
	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, label) {
			continue
		}
		if strings.Contains(line, "=> disabled") {
			return false, true
		}
		if strings.Contains(line, "=> enabled") {
			return true, true
		}
	}
	return false, false
}

func launchdJobNotLoaded(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "could not find service") || strings.Contains(lower, "service not found") || strings.Contains(lower, "no such process")
}

// StartAllServices starts the service on macOS.
func (sm *ServiceManager) StartAllServices() error {
	if sm.hasLaunchdUserAgent() {
		path, err := sm.getLaunchdUserAgentPath()
		if err != nil {
			return err
		}
		return runCommand("launchctl", launchdUserArgs("start", path)...)
	}
	return runCommand("launchctl", "load", sm.getLaunchdPath())
}

func (sm *ServiceManager) startCommand() (string, error) {
	if isContainerServiceManager() {
		return shellCommand(config.ProjectName, "--service", "start"), nil
	}
	installed, _, _, err := sm.installationState()
	if err != nil {
		return "", err
	}
	if !installed {
		return "", ErrServiceNotInstalled
	}
	if sm.hasLaunchdUserAgent() {
		path, err := sm.getLaunchdUserAgentPath()
		if err != nil {
			return "", err
		}
		return shellCommand(append([]string{"launchctl"}, launchdUserArgs("start", path)...)...), nil
	}
	return shellCommand("launchctl", "load", sm.getLaunchdPath()), nil
}

// StopAllServices stops the service on macOS.
func (sm *ServiceManager) StopAllServices() error {
	if sm.hasLaunchdUserAgent() {
		path, err := sm.getLaunchdUserAgentPath()
		if err != nil {
			return err
		}
		return runCommand("launchctl", launchdUserArgs("stop", path)...)
	}
	return runCommand("launchctl", "unload", sm.getLaunchdPath())
}

// RestartAllServices restarts the service on macOS.
func (sm *ServiceManager) RestartAllServices() error {
	if err := sm.StopAllServices(); err != nil {
		return fmt.Errorf("stop service before restart: %w", err)
	}
	return sm.StartAllServices()
}

// Reload reloads the service on macOS (no native reload; use restart).
func (sm *ServiceManager) Reload() error {
	return sm.RestartAllServices()
}

// Enable enables the service to start on boot on macOS.
func (sm *ServiceManager) Enable() error {
	if sm.hasLaunchdUserAgent() {
		path, err := sm.getLaunchdUserAgentPath()
		if err != nil {
			return err
		}
		return runCommand("launchctl", launchdUserArgs("enable", path)...)
	}
	return runCommand("launchctl", "load", "-w", sm.getLaunchdPath())
}

// Disable disables the service from starting on boot on macOS.
func (sm *ServiceManager) Disable() error {
	if sm.hasLaunchdUserAgent() {
		path, err := sm.getLaunchdUserAgentPath()
		if err != nil {
			return err
		}
		return runCommand("launchctl", launchdUserArgs("disable", path)...)
	}
	return runCommand("launchctl", "unload", "-w", sm.getLaunchdPath())
}

// InstallUserService installs a user-level LaunchAgent on macOS.
// Per AI.md PART 23: Fallback when user cannot or declines to escalate.
func (sm *ServiceManager) InstallUserService() error {
	return sm.installLaunchdUserAgent()
}

// ensureSystemUser creates the macOS service account if it doesn't exist.
func (sm *ServiceManager) ensureSystemUser() error {
	_, err := CreateSystemUser(config.InternalName)
	return err
}

func (sm *ServiceManager) getLaunchdPath() string {
	return filepath.Join("/Library/LaunchDaemons", launchdLabel()+".plist")
}

func launchdLabel() string {
	return "io.github." + config.InternalOrg + "." + config.InternalName
}

func (sm *ServiceManager) getLaunchdUserAgentPath() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to determine home directory: %w", err)
	}
	return filepath.Join(homeDir, "Library", "LaunchAgents", launchdLabel()+".plist"), nil
}

func (sm *ServiceManager) statusLaunchdUserAgent() (string, error) {
	output, err := exec.Command("launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+launchdLabel()).CombinedOutput()
	if err != nil {
		if launchdJobNotLoaded(string(output)) {
			return "inactive", nil
		}
		return "unknown", fmt.Errorf("query launchd user-agent state: %w", err)
	}
	if strings.Contains(string(output), "state = running") {
		return "active", nil
	}
	return "inactive", nil
}

func (sm *ServiceManager) hasLaunchdUserAgent() bool {
	path, err := sm.getLaunchdUserAgentPath()
	if err != nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func launchdUserArgs(action, plistPath string) []string {
	switch action {
	case "start", "enable":
		return []string{"load", "-w", plistPath}
	case "stop":
		return []string{"unload", plistPath}
	case "disable":
		return []string{"unload", "-w", plistPath}
	default:
		return nil
	}
}

// launchdTemplate is the macOS launchd plist template.
// Per AI.md PART 25: the service drops to {internal_name} after port binding.
const launchdTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>{{.Label}}</string>
    <key>ProgramArguments</key>
    <array>
        <string>{{.Binary}}</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>{stdout_path}</string>
    <key>StandardErrorPath</key>
    <string>{stderr_path}</string>
</dict>
</plist>
`

func (sm *ServiceManager) installLaunchd() error {
	if err := sm.prepareSystemServiceDirectories(); err != nil {
		return fmt.Errorf("failed to prepare service directories and account: %w", err)
	}

	logDir := config.GetLogDir()
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log directory: %w", err)
	}

	plistPath := sm.getLaunchdPath()
	plist, err := sm.renderTemplate(launchdTemplate, struct {
		Label  string
		Binary string
	}{launchdLabel(), escapePlistText(config.GetBinaryPath())})
	if err != nil {
		return fmt.Errorf("failed to render launchd plist: %w", err)
	}
	plist = populateLaunchdLogPaths(plist, logDir)
	if err := os.WriteFile(plistPath, []byte(plist), 0644); err != nil {
		return fmt.Errorf("failed to write plist file: %w", err)
	}
	return nil
}

func populateLaunchdLogPaths(plist, logDir string) string {
	plist = strings.ReplaceAll(plist, "{stdout_path}", escapePlistText(filepath.Join(logDir, "stdout.log")))
	return strings.ReplaceAll(plist, "{stderr_path}", escapePlistText(filepath.Join(logDir, "stderr.log")))
}

func (sm *ServiceManager) uninstallLaunchd() error {
	plistPath := sm.getLaunchdPath()
	status, err := sm.statusLaunchd()
	if err != nil {
		return fmt.Errorf("failed to check launchd service before uninstall: %w", err)
	}
	if status == "active" {
		if err := runCmd("launchctl", "unload", plistPath); err != nil {
			return fmt.Errorf("failed to stop launchd service: %w", err)
		}
	}
	if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove launchd plist: %w", err)
	}
	return nil
}

func (sm *ServiceManager) statusLaunchd() (string, error) {
	label := launchdLabel()
	out, err := exec.Command("launchctl", "list", label).CombinedOutput()
	if err != nil {
		if launchdJobNotLoaded(string(out)) {
			return "inactive", nil
		}
		return "unknown", fmt.Errorf("query launchd service state: %w", err)
	}
	if strings.Contains(string(out), label) {
		return "active", nil
	}
	return "inactive", nil
}

// launchdUserAgentTemplate is the macOS LaunchAgent plist template.
// Per AI.md PART 23/24: User agent runs as calling user under ~/Library/LaunchAgents.
const launchdUserAgentTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>{{.Label}}</string>
	<key>ProgramArguments</key>
	<array>
		<string>{{.Binary}}</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
    <string>{stdout_path}</string>
	<key>StandardErrorPath</key>
    <string>{stderr_path}</string>
</dict>
</plist>
`

// installLaunchdUserAgent installs a macOS LaunchAgent (user-level).
// Per AI.md PART 23/24: ~/Library/LaunchAgents/io.github.apimgr.scourli.plist
func (sm *ServiceManager) installLaunchdUserAgent() error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to determine home directory: %w", err)
	}

	agentDir := filepath.Join(homeDir, "Library", "LaunchAgents")
	if err := os.MkdirAll(agentDir, 0755); err != nil {
		return fmt.Errorf("failed to create LaunchAgents directory: %w", err)
	}
	logDir := config.GetLogDir()
	if err := os.MkdirAll(logDir, config.GetDirectoryPermissions()); err != nil {
		return fmt.Errorf("failed to create user service log directory: %w", err)
	}

	plistPath := filepath.Join(homeDir, "Library", "LaunchAgents", launchdLabel()+".plist")
	plist, err := sm.renderTemplate(launchdUserAgentTemplate, struct {
		Label  string
		Binary string
	}{launchdLabel(), escapePlistText(config.GetBinaryPath())})
	if err != nil {
		return fmt.Errorf("failed to render LaunchAgent plist: %w", err)
	}
	plist = strings.ReplaceAll(plist, "{stdout_path}", escapePlistText(filepath.Join(logDir, "stdout.log")))
	plist = strings.ReplaceAll(plist, "{stderr_path}", escapePlistText(filepath.Join(logDir, "stderr.log")))
	if err := os.WriteFile(plistPath, []byte(plist), 0644); err != nil {
		return fmt.Errorf("failed to write LaunchAgent plist: %w", err)
	}
	return nil
}

func escapePlistText(value string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&apos;").Replace(value)
}
