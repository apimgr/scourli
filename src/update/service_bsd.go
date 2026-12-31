//go:build freebsd || openbsd || netbsd

package update

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/apimgr/scourli/src/config"
)

// restartService restarts the service on BSD via the rc.d script
// per AI.md PART 22
func restartService() error {
	cmd := exec.Command("service", config.ProjectName, "restart")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("service %s restart failed: %w: %s", config.ProjectName, err, string(out))
	}
	return nil
}

func stopService() error {
	if !ServiceInstalled() {
		return nil
	}
	cmd := exec.Command("service", config.ProjectName, "stop")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("service %s stop failed: %w: %s", config.ProjectName, err, string(out))
	}
	return nil
}

// serviceManaged reports whether this process is known to be rc.d-managed.
// Installed rc.d services are detected by serviceInstalled.
func serviceManaged() bool {
	return false
}

// serviceInstalled reports whether the rc.d script exists
func serviceInstalled() bool {
	for _, path := range []string{"/usr/local/etc/rc.d/" + config.ProjectName, "/etc/rc.d/" + config.ProjectName} {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}
