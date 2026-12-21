package svcmgr

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/config"
)

// ErrNoServiceManager means this platform environment has no supported system service manager.
var ErrNoServiceManager = errors.New("no supported service manager is available")

// ErrServiceNotInstalled means no service definition exists for this server.
var ErrServiceNotInstalled = errors.New("service is not installed")

// ErrNoUserServiceAvailable means the current platform has no per-user service manager.
var ErrNoUserServiceAvailable = errors.New("no user service is available on this platform")

// ErrEscalationHandled means the elevated child completed the requested operation.
var ErrEscalationHandled = errors.New("elevated child handled the requested operation")

// IsContainerServiceManager reports whether the process is managed by an application container runtime.
func IsContainerServiceManager() bool {
	return isContainerServiceManager()
}

// ServiceManager handles system service installation
type ServiceManager struct {
	config *config.ServerConfig
}

// HelpStatus describes the installed service state shown by --service --help.
type HelpStatus struct {
	Installed    bool
	Enabled      bool
	EnabledKnown bool
	State        string
	PID          string
}

// HelpStatus returns the service installation and runtime state using the
// host service manager and the configured PID file.
func (sm *ServiceManager) HelpStatus() (HelpStatus, error) {
	installed, enabled, state, err := sm.installationState()
	if err != nil {
		return HelpStatus{}, err
	}
	status := HelpStatus{Installed: installed, Enabled: enabled, EnabledKnown: installed, State: "stopped"}
	if installed {
		status.State = state
		if !enabled && state != "active" && state != "running" && state != "started" {
			status.State = "disabled"
		}
	}
	if pidPath := config.GetPIDFile(); pidPath != "" {
		if data, err := os.ReadFile(pidPath); err == nil {
			pid := strings.TrimSpace(string(data))
			if pid != "" {
				status.PID = pid
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return HelpStatus{}, fmt.Errorf("read service PID file: %w", err)
		}
	}
	return status, nil
}

// NewServiceManager creates a new service manager
func NewServiceManager(cfg *config.ServerConfig) *ServiceManager {
	return &ServiceManager{config: cfg}
}

// StartCommand returns a safely quoted command for starting the detected
// service without invoking the service manager.
func (sm *ServiceManager) StartCommand() (string, error) {
	return sm.startCommand()
}

func shellCommand(arguments ...string) string {
	quoted := make([]string, len(arguments))
	for index, argument := range arguments {
		quoted[index] = "'" + strings.ReplaceAll(argument, "'", "'\"'\"'") + "'"
	}
	return strings.Join(quoted, " ")
}

// mkdirAll is a wrapper for os.MkdirAll enabling test injection
var mkdirAll = os.MkdirAll

// runCmd is a wrapper for runCommand enabling test injection
var runCmd = runCommand

// createServiceDirectories creates directories needed by the service.
// Per AI.md PART 23: config, data, cache, log at 0755; security/, ssl/, tor/
// inside the config dir at 0700 (sensitive key material).
func (sm *ServiceManager) createServiceDirectories() error {
	configDir := config.GetConfigDir()

	// Standard directories at 0755
	dirs := []string{
		configDir,
		config.GetDataDir(),
		config.GetCacheDir(),
		config.GetLogDir(),
	}

	for _, dir := range dirs {
		if err := mkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("failed to create %s: %w", dir, err)
		}
	}

	// Security-sensitive subdirectories at 0700 per AI.md PART 23
	secureDirs := []string{
		filepath.Join(configDir, "security"),
		filepath.Join(configDir, "ssl"),
		filepath.Join(configDir, "tor"),
	}

	for _, dir := range secureDirs {
		if err := mkdirAll(dir, 0700); err != nil {
			return fmt.Errorf("failed to create %s: %w", dir, err)
		}
	}

	return nil
}

func (sm *ServiceManager) chownServiceDirectories() {
	configDir := config.GetConfigDir()
	dirs := []string{configDir, config.GetDataDir(), config.GetCacheDir(), config.GetLogDir(), filepath.Join(configDir, "security"), filepath.Join(configDir, "ssl"), filepath.Join(configDir, "tor")}
	for _, dir := range dirs {
		if err := runCmd("chown", "-R", config.InternalName+":"+config.InternalName, dir); err != nil {
			slog.Debug("Failed to chown service directory (non-fatal, expected when not root)", "dir", dir, "error", err)
		}
	}
}

func (sm *ServiceManager) prepareSystemServiceDirectories() error {
	if err := sm.createServiceDirectories(); err != nil {
		return err
	}
	if err := sm.ensureSystemUser(); err != nil {
		return err
	}
	sm.chownServiceDirectories()
	return nil
}

func (sm *ServiceManager) renderTemplate(tmpl string, data interface{}) (string, error) {
	t, err := template.New("service").Parse(tmpl)
	if err != nil {
		return "", err
	}

	var buf strings.Builder
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}

	return buf.String(), nil
}

func runCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func appendToFile(path, content string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer closeutil.Close(f)
	_, err = f.WriteString(content)
	return err
}

// GetServiceStatus returns formatted service status information
func GetServiceStatus() string {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	status, err := sm.Status()
	if err != nil {
		return fmt.Sprintf("Service status: unknown (%v)", err)
	}

	return fmt.Sprintf("Service status: %s", status)
}
