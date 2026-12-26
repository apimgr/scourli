//go:build linux

package update

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/svcmgr"
)

// restartService restarts the service on Linux.
// Per AI.md PART 22, restart through the host's detected service manager.
func restartService() error {
	if !config.StartedElevated() && userServiceInstalled() {
		cmd := exec.Command("systemctl", "--user", "restart", config.ProjectName)
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("restart user service %s: %w: %s", config.ProjectName, err, string(output))
		}
		return nil
	}
	if err := svcmgr.NewServiceManager(config.DefaultServerConfig()).RestartAllServices(); err != nil {
		return fmt.Errorf("restart service %s: %w", config.InternalName, err)
	}
	return nil
}

func stopService() error {
	if !ServiceInstalled() {
		return nil
	}
	if !config.StartedElevated() && userServiceInstalled() {
		cmd := exec.Command("systemctl", "--user", "stop", config.ProjectName)
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("stop user service %s: %w: %s", config.ProjectName, err, string(output))
		}
		return nil
	}
	return svcmgr.NewServiceManager(config.DefaultServerConfig()).StopAllServices()
}

// serviceManaged reports whether systemd started this process.
// systemd exports INVOCATION_ID (and JOURNAL_STREAM when logging is captured)
// into every unit it launches.
func serviceManaged() bool {
	return os.Getenv("INVOCATION_ID") != "" || os.Getenv("JOURNAL_STREAM") != ""
}

// serviceInstalled reports whether a unit or init script exists for the project
func serviceInstalled() bool {
	if _, err := exec.LookPath("systemctl"); err == nil {
		if err := exec.Command("systemctl", "cat", config.ProjectName).Run(); err == nil {
			return true
		}
	}
	for _, path := range []string{"/etc/init.d/" + config.ProjectName, "/etc/sv/" + config.ProjectName} {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return userServiceInstalled()
}

func userServiceInstalled() bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	return exec.Command("systemctl", "--user", "cat", config.ProjectName).Run() == nil
}
