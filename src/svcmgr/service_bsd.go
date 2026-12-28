//go:build freebsd || openbsd || netbsd

package svcmgr

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/apimgr/scourli/src/config"
)

func isContainerServiceManager() bool {
	return config.IsRunningInContainer()
}

// Install installs the rc.d service on BSD.
func (sm *ServiceManager) Install() error {
	return sm.installRCd()
}

// Uninstall removes the rc.d service on BSD.
func (sm *ServiceManager) Uninstall() error {
	return sm.uninstallRCd()
}

// Status returns the rc.d service status on BSD.
func (sm *ServiceManager) Status() (string, error) {
	return sm.statusRCd()
}

func (sm *ServiceManager) installationState() (bool, bool, string, error) {
	path := filepath.Join("/usr/local/etc/rc.d", config.InternalName)
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, false, "stopped", nil
		}
		return false, false, "unknown", err
	}
	if !info.Mode().IsRegular() {
		return false, false, "unknown", fmt.Errorf("rc.d service file is not regular")
	}
	enabled, err := bsdAutostartEnabled(config.InternalName)
	if err != nil {
		return true, false, "unknown", err
	}
	state, err := sm.statusRCd()
	if err != nil {
		return true, enabled, "unknown", err
	}
	if state == "active" {
		state = "running"
	} else {
		state = "stopped"
	}
	return true, enabled, state, nil
}

func bsdAutostartEnabled(name string) (bool, error) {
	key := name + "_enable"
	for _, path := range []string{"/etc/rc.conf", "/etc/rc.conf.local"} {
		file, err := os.Open(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return false, fmt.Errorf("read BSD autostart config %s: %w", path, err)
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			if enabled, found := parseBSDServiceEnabled(scanner.Text(), key); found {
				closeErr := file.Close()
				return enabled, closeErr
			}
		}
		scanErr := scanner.Err()
		closeErr := file.Close()
		if err := errors.Join(scanErr, closeErr); err != nil {
			return false, fmt.Errorf("read BSD autostart config %s: %w", path, err)
		}
	}
	return false, nil
}

func parseBSDServiceEnabled(line, key string) (bool, bool) {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "#") {
		return false, false
	}
	field, value, ok := strings.Cut(line, "=")
	if !ok || strings.TrimSpace(field) != key {
		return false, false
	}
	value = strings.Trim(strings.TrimSpace(value), "\"'")
	enabled, err := config.ParseBool(value, false)
	return enabled, err == nil
}

// StartAllServices starts the service on BSD.
func (sm *ServiceManager) StartAllServices() error {
	return runCommand("service", config.InternalName, "start")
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
	return shellCommand("service", config.InternalName, "start"), nil
}

// StopAllServices stops the service on BSD.
func (sm *ServiceManager) StopAllServices() error {
	return runCommand("service", config.InternalName, "stop")
}

// RestartAllServices restarts the service on BSD.
func (sm *ServiceManager) RestartAllServices() error {
	return runCommand("service", config.InternalName, "restart")
}

// Reload reloads the service configuration on BSD.
func (sm *ServiceManager) Reload() error {
	return runCommand("service", config.InternalName, "reload")
}

// Enable enables the service to start on boot on BSD.
func (sm *ServiceManager) Enable() error {
	return appendToFile("/etc/rc.conf", config.InternalName+"_enable=\"YES\"\n")
}

// Disable disables the service from starting on boot on BSD.
func (sm *ServiceManager) Disable() error {
	return runCommand("sysrc", config.InternalName+"_enable=NO")
}

// InstallUserService reports that BSD has no per-user service manager.
func (sm *ServiceManager) InstallUserService() error {
	return ErrNoUserServiceAvailable
}

// ensureSystemUser creates the BSD service user if it doesn't exist.
func (sm *ServiceManager) ensureSystemUser() error {
	_, err := CreateSystemUser(config.InternalName)
	return err
}

// rcdTemplate is the BSD rc.d service script. The daemon process supervises
// and restarts the foreground server after staged updates.
const rcdTemplate = `#!/bin/sh

# PROVIDE: {{.Name}}
# REQUIRE: NETWORKING
# KEYWORD: shutdown

. /etc/rc.subr

name="{{.Name}}"
rcvar="{{.Name}}_enable"
# daemon(8)'s supervisor PID file is separate from the server's own PID file.
pidfile="{{.PIDFile}}"
command="/usr/sbin/daemon"
command_args="-P ${pidfile} -r -f {{.Binary}}"
start_precmd="{{.Name}}_prestart"

{{.Name}}_prestart()
{
    install -d -m 0755 {{.RunDir}} {{.LogDir}}
}

load_rc_config $name
run_rc_command "$1"
`

func (sm *ServiceManager) installRCd() error {
	if err := sm.prepareSystemServiceDirectories(); err != nil {
		return fmt.Errorf("failed to prepare service directories and account: %w", err)
	}

	rcPath := filepath.Join("/usr/local/etc/rc.d", config.InternalName)
	content, err := sm.renderTemplate(rcdTemplate, map[string]string{
		"Name":    config.InternalName,
		"PIDFile": filepath.Join("/var/run", config.InternalOrg+"-"+config.InternalName+".pid"),
		"Binary":  config.GetBinaryPath(),
		"RunDir":  filepath.Join("/var/run", config.InternalOrg, config.InternalName),
		"LogDir":  config.GetLogDir(),
	})
	if err != nil {
		return fmt.Errorf("failed to render rc.d script: %w", err)
	}
	if err := os.WriteFile(rcPath, []byte(content), 0755); err != nil {
		return fmt.Errorf("failed to write rc script: %w", err)
	}
	return nil
}

func (sm *ServiceManager) uninstallRCd() error {
	status, err := sm.statusRCd()
	if err != nil {
		return fmt.Errorf("failed to check rc.d service before uninstall: %w", err)
	}
	if status == "active" {
		if err := runCmd("service", config.InternalName, "stop"); err != nil {
			return fmt.Errorf("failed to stop rc.d service: %w", err)
		}
	}
	if err := os.Remove(filepath.Join("/usr/local/etc/rc.d", config.InternalName)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove rc.d service file: %w", err)
	}
	return nil
}

func (sm *ServiceManager) statusRCd() (string, error) {
	out, err := exec.Command("service", config.InternalName, "status").Output()
	if err != nil {
		return "inactive", nil
	}
	if strings.Contains(string(out), "running") {
		return "active", nil
	}
	return "inactive", nil
}
