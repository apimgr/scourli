//go:build windows

package update

import (
	"fmt"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/apimgr/scourli/src/config"
)

// restartService restarts the Windows service through the SCM
// per AI.md PART 22
func restartService() error {
	if err := stopService(); err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to Windows service manager: %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(config.ProjectName)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.Start(); err != nil {
		return fmt.Errorf("start Windows service %s: %w", config.ProjectName, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		status, err := s.Query()
		if err != nil {
			return err
		}
		if status.State == svc.Running {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("Windows service %s did not start before timeout", config.ProjectName)
}

// serviceManaged reports whether the SCM started this process
func serviceManaged() bool {
	isService, err := svc.IsWindowsService()
	if err != nil {
		return false
	}
	return isService
}

// serviceInstalled reports whether the service is registered with the SCM
func serviceInstalled() bool {
	m, err := mgr.Connect()
	if err != nil {
		return false
	}
	defer m.Disconnect()

	s, err := m.OpenService(config.ProjectName)
	if err != nil {
		return false
	}
	s.Close()
	return true
}
