//go:build darwin

package update

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/svcmgr"
)

// launchdLabel is the launchd job label per AI.md PART 23-24
const launchdLabel = "io.github.apimgr.scourli"

// launchdPlistPath is the system LaunchDaemon plist installed by --service --install
const launchdPlistPath = "/Library/LaunchDaemons/" + launchdLabel + ".plist"

// restartService restarts the service on macOS.
// Per AI.md PART 22: launchctl kickstart -k stops the running job and starts
// it again in one step.
func restartService() error {
	if !config.StartedElevated() && userLaunchAgentInstalled() {
		cmd := exec.Command("launchctl", "kickstart", "-k", fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel))
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("restart user launch agent %s: %w: %s", launchdLabel, err, string(out))
		}
		return nil
	}
	cmd := exec.Command("launchctl", "kickstart", "-k", "system/"+launchdLabel)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl kickstart %s failed: %w: %s", launchdLabel, err, string(out))
	}
	return nil
}

// serviceManaged reports whether launchd started this process.
// launchd sets XPC_SERVICE_NAME to the job label; interactive shells inherit
// the placeholder "0" instead.
func serviceManaged() bool {
	name := os.Getenv("XPC_SERVICE_NAME")
	return name != "" && name != "0"
}

// serviceInstalled reports whether the LaunchDaemon plist exists
func serviceInstalled() bool {
	_, err := os.Stat(launchdPlistPath)
	return err == nil || userLaunchAgentInstalled()
}

func userLaunchAgentInstalled() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist"))
	return err == nil
}

func stopService() error {
	if !ServiceInstalled() {
		return nil
	}
	if !config.StartedElevated() && userLaunchAgentInstalled() {
		cmd := exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel))
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("stop user launch agent %s: %w: %s", launchdLabel, err, string(out))
		}
		return nil
	}
	return svcmgr.NewServiceManager(config.DefaultServerConfig()).StopAllServices()
}
