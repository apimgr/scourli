//go:build windows

package svcmgr

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/windows/svc"

	"github.com/apimgr/scourli/src/config"
)

func isContainerServiceManager() bool {
	return config.IsRunningInContainer()
}

// windowsService adapts the server lifecycle to the Windows Service Control Manager.
// Per AI.md PART 24: Windows Service integration uses golang.org/x/sys/windows/svc.
type windowsService struct {
	run      func() error
	shutdown func()
}

// Execute implements svc.Handler and drives the SCM state machine.
// Per AI.md PART 24: accept SERVICE_CONTROL_STOP and SERVICE_CONTROL_SHUTDOWN.
func (ws *windowsService) Execute(args []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	s <- svc.Status{State: svc.StartPending}

	runErr := make(chan error, 1)
	go func() { runErr <- ws.run() }()

	s <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}

	for {
		select {
		case err := <-runErr:
			if err != nil {
				slog.Error("Service exited with error", "err", err)
				return false, 1
			}
			return false, 0
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				s <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				s <- svc.Status{State: svc.StopPending}
				ws.shutdown()
				<-runErr
				return false, 0
			}
		}
	}
}

// IsWindowsService reports whether the process was started by the Service Control Manager.
func IsWindowsService() bool {
	inService, err := svc.IsWindowsService()
	if err != nil {
		return false
	}
	return inService
}

// RunAsWindowsService runs the server under the Service Control Manager.
// run blocks until the server stops; shutdown triggers a graceful stop.
// Per AI.md PART 24: Windows Service integration.
func RunAsWindowsService(run func() error, shutdown func()) error {
	return svc.Run(config.InternalName, &windowsService{run: run, shutdown: shutdown})
}

// Install installs the Windows service.
func (sm *ServiceManager) Install() error {
	return sm.installWindowsService()
}

func (sm *ServiceManager) ensureSystemUser() error {
	return nil
}

// Uninstall removes the Windows service.
func (sm *ServiceManager) Uninstall() error {
	return sm.uninstallWindowsService()
}

// Status returns the Windows service status.
func (sm *ServiceManager) Status() (string, error) {
	if sm.hasUserScheduledTask() {
		return sm.statusUserScheduledTask()
	}
	return sm.statusWindowsService()
}

func (sm *ServiceManager) installationState() (bool, bool, string, error) {
	output, err := exec.Command("sc", "qc", config.InternalName).CombinedOutput()
	if err == nil {
		enabled, known := windowsServiceAutostart(string(output))
		if !known {
			return true, false, "unknown", fmt.Errorf("Windows service query did not report startup type")
		}
		stateOutput, stateErr := exec.Command("sc", "query", config.InternalName).CombinedOutput()
		if stateErr != nil {
			return true, enabled, "unknown", fmt.Errorf("query Windows service state: %w", stateErr)
		}
		return true, enabled, windowsServiceState(string(stateOutput)), nil
	}
	taskOutput, taskErr := exec.Command("schtasks", "/Query", "/TN", config.InternalName, "/FO", "LIST").CombinedOutput()
	if taskErr == nil {
		state := "stopped"
		if strings.Contains(strings.ToLower(string(taskOutput)), "running") {
			state = "running"
		}
		return true, true, state, nil
	}
	if !windowsServiceMissing(string(output)) || !windowsTaskMissing(string(taskOutput)) {
		return false, false, "unknown", fmt.Errorf("query Windows service installation: service query: %v; task query: %v", err, taskErr)
	}
	return false, false, "stopped", nil
}

func windowsServiceMissing(output string) bool {
	upper := strings.ToUpper(output)
	return strings.Contains(upper, "1060") || strings.Contains(upper, "DOES NOT EXIST AS AN INSTALLED SERVICE")
}

func windowsTaskMissing(output string) bool {
	upper := strings.ToUpper(output)
	return strings.Contains(upper, "ERROR: THE SYSTEM CANNOT FIND THE FILE SPECIFIED") || strings.Contains(upper, "ERROR: THE SCHEDULED TASK DOES NOT EXIST")
}

func windowsServiceAutostart(output string) (bool, bool) {
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(strings.ToUpper(line), "START_TYPE") {
			value := strings.ToUpper(line)
			if strings.Contains(value, "AUTO_START") {
				return true, true
			}
			if strings.Contains(value, "DISABLED") || strings.Contains(value, "DEMAND_START") || strings.Contains(value, "BOOT_START") || strings.Contains(value, "SYSTEM_START") {
				return false, true
			}
		}
	}
	return false, false
}

func windowsServiceState(output string) string {
	upper := strings.ToUpper(output)
	switch {
	case strings.Contains(upper, "RUNNING"):
		return "running"
	case strings.Contains(upper, "STOPPED"):
		return "stopped"
	default:
		return "unknown"
	}
}

// StartAllServices starts the Windows service.
func (sm *ServiceManager) StartAllServices() error {
	if sm.hasUserScheduledTask() {
		return runCommand("schtasks", "/Run", "/TN", config.InternalName)
	}
	return runCommand("sc", "start", config.InternalName)
}

func (sm *ServiceManager) startCommand() (string, error) {
	if isContainerServiceManager() {
		return config.ProjectName + " --service start", nil
	}
	if sm.hasUserScheduledTask() {
		return "schtasks /Run /TN " + config.InternalName, nil
	}
	installed, _, _, err := sm.installationState()
	if err != nil {
		return "", err
	}
	if !installed {
		return "", ErrServiceNotInstalled
	}
	return "sc start " + config.InternalName, nil
}

// StopAllServices stops the Windows service.
func (sm *ServiceManager) StopAllServices() error {
	if sm.hasUserScheduledTask() {
		return runCommand("schtasks", "/End", "/TN", config.InternalName)
	}
	return runCommand("sc", "stop", config.InternalName)
}

// RestartAllServices restarts the Windows service.
func (sm *ServiceManager) RestartAllServices() error {
	status, err := sm.Status()
	if err != nil {
		return fmt.Errorf("query service before restart: %w", err)
	}
	if status == "active" || status == "running" || status == "started" {
		if err := sm.StopAllServices(); err != nil {
			return fmt.Errorf("stop service before restart: %w", err)
		}
	}
	return sm.StartAllServices()
}

// Reload reloads the service on Windows (no native reload; use restart).
func (sm *ServiceManager) Reload() error {
	return sm.RestartAllServices()
}

// Enable enables the Windows service to start automatically.
func (sm *ServiceManager) Enable() error {
	if sm.hasUserScheduledTask() {
		return runCommand("schtasks", "/Change", "/TN", config.InternalName, "/ENABLE")
	}
	return runCommand("sc", "config", config.InternalName, "start=", "auto")
}

// Disable disables automatic start for the Windows service.
func (sm *ServiceManager) Disable() error {
	if sm.hasUserScheduledTask() {
		return runCommand("schtasks", "/Change", "/TN", config.InternalName, "/DISABLE")
	}
	return runCommand("sc", "config", config.InternalName, "start=", "disabled")
}

// InstallUserService creates a per-user logon task without administrator rights.
func (sm *ServiceManager) InstallUserService() error {
	binary := config.GetBinaryPath()
	configDir := config.GetConfigDir()
	command := fmt.Sprintf("\"%s\" --config \"%s\"", binary, configDir)
	return runCommand("schtasks", "/Create", "/SC", "ONLOGON", "/TN", config.InternalName, "/TR", command, "/F")
}

func (sm *ServiceManager) hasUserScheduledTask() bool {
	return exec.Command("schtasks", "/Query", "/TN", config.InternalName).Run() == nil
}

func (sm *ServiceManager) statusUserScheduledTask() (string, error) {
	output, err := exec.Command("schtasks", "/Query", "/TN", config.InternalName, "/FO", "LIST").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("query user service task: %w", err)
	}
	if strings.Contains(strings.ToLower(string(output)), "running") {
		return "active", nil
	}
	return "inactive", nil
}

func (sm *ServiceManager) installWindowsService() error {
	binary := config.GetBinaryPath()
	configDir := config.GetConfigDir()
	if err := sm.prepareWindowsServiceDirectories(); err != nil {
		return fmt.Errorf("prepare Windows service directories: %w", err)
	}
	// Per AI.md PART 23/24: Windows services run under a Virtual Service Account
	// (NT SERVICE\{internal_name}) — never LocalSystem, which sc uses by default.
	return runCommand("sc", "create", config.InternalName,
		"binPath=", fmt.Sprintf("\"%s\" --config \"%s\"", binary, configDir),
		"DisplayName=", config.ProjectName,
		"obj=", "NT SERVICE\\"+config.InternalName,
		"start=", "auto")
}

func (sm *ServiceManager) prepareWindowsServiceDirectories() error {
	account := GetServiceUser(config.InternalName)
	directories := []string{
		config.GetConfigDir(),
		config.GetDataDir(),
		config.GetCacheDir(),
		config.GetLogDir(),
	}
	return prepareWindowsServiceDirectories(account, directories, mkdirAll, runCmd)
}

func prepareWindowsServiceDirectories(account string, directories []string, makeDir func(string, os.FileMode) error, run func(string, ...string) error) error {
	for _, directory := range directories {
		if err := makeDir(directory, 0755); err != nil {
			return fmt.Errorf("create %s: %w", directory, err)
		}
		if err := run("icacls", directory, "/grant", account+":(OI)(CI)F", "/T"); err != nil {
			return fmt.Errorf("grant %s access to %s: %w", account, directory, err)
		}
	}
	return nil
}

func (sm *ServiceManager) uninstallWindowsService() error {
	status, err := sm.statusWindowsService()
	if err != nil {
		return fmt.Errorf("failed to check Windows service before uninstall: %w", err)
	}
	if status == "active" {
		if err := runCmd("sc", "stop", config.InternalName); err != nil {
			return fmt.Errorf("failed to stop Windows service: %w", err)
		}
	}
	return runCommand("sc", "delete", config.InternalName)
}

func (sm *ServiceManager) statusWindowsService() (string, error) {
	out, err := exec.Command("sc", "query", config.InternalName).CombinedOutput()
	if err != nil {
		state := windowsServiceState(string(out))
		if state == "stopped" {
			return state, nil
		}
		return "unknown", fmt.Errorf("query Windows service state: %w", err)
	}
	state := windowsServiceState(string(out))
	if state == "running" {
		return "active", nil
	}
	if state == "stopped" {
		return "inactive", nil
	}
	return "unknown", nil
}
