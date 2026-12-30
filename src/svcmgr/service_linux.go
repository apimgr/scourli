//go:build linux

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

	"github.com/apimgr/scourli/src/config"
)

// initSystem identifies the detected Linux init system.
// Per AI.md PART 23 "Service Installation Logic": systemd, OpenRC, runit, s6;
// PART 24 additionally specifies SysVinit for legacy hosts.
type initSystem string

const (
	initRunit     initSystem = "runit"
	initS6        initSystem = "s6"
	initOpenRC    initSystem = "openrc"
	initSystemd   initSystem = "systemd"
	initSysVinit  initSystem = "sysvinit"
	initContainer initSystem = "container"
	initNone      initSystem = "none"
)

// detectInitSystem resolves which init system manages this host.
// Per AI.md PART 24, an installed systemctl does not override the running init.
func (sm *ServiceManager) detectInitSystem() initSystem {
	return selectLinuxInitSystem(sm.hasSystemd(), sm.hasOpenRC(), sm.hasRunit(), sm.hasS6(), hasExplicitApplicationContainerMarker() || hasContainerSupervisorParent(), sm.hasSysVinit())
}

func selectLinuxInitSystem(systemd, openRC, runit, s6, applicationContainer, sysVinit bool) initSystem {
	switch {
	case systemd:
		return initSystemd
	case openRC:
		return initOpenRC
	case runit:
		return initRunit
	case s6:
		return initS6
	case applicationContainer:
		return initContainer
	case sysVinit:
		return initSysVinit
	default:
		return initNone
	}
}

// IsContainerServiceManager reports app-container execution while respecting
// active systemd/OpenRC and explicit runit/s6 service evidence.
func isContainerServiceManager() bool {
	return (&ServiceManager{}).detectInitSystem() == initContainer
}

func hasExplicitApplicationContainerMarker() bool {
	for _, path := range []string{"/.dockerenv", "/run/.containerenv", "/dev/lxc"} {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	if os.Getenv("container") != "" || os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	if data, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		content := string(data)
		if strings.Contains(content, "docker") || strings.Contains(content, "kubepods") || strings.Contains(content, "lxc") {
			return true
		}
	}
	return false
}

func hasContainerSupervisorParent() bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", os.Getppid()))
	if err != nil {
		return false
	}
	return isContainerSupervisorName(strings.TrimSpace(string(data)))
}

func isContainerSupervisorName(name string) bool {
	switch name {
	case "tini", "dumb-init", "s6-svscan", "runsv", "runsvdir", "catatonit", config.ProjectName:
		return true
	default:
		return false
	}
}

// UpdateNeedsManualRestart reports whether exit status 75 requires an
// operator-driven restart to apply a staged update on the detected init
// system.
func (sm *ServiceManager) UpdateNeedsManualRestart() bool {
	return updateNeedsManualRestart(sm.detectInitSystem())
}

func updateNeedsManualRestart(system initSystem) bool {
	return system == initOpenRC || system == initSysVinit
}

func (sm *ServiceManager) installationState() (bool, bool, string, error) {
	switch sm.detectInitSystem() {
	case initSystemd:
		for _, path := range []string{
			filepath.Join("/etc/systemd/system", config.InternalName+".service"),
			filepath.Join("/usr/lib/systemd/system", config.InternalName+".service"),
			filepath.Join("/lib/systemd/system", config.InternalName+".service"),
		} {
			if _, err := os.Stat(path); err == nil {
				enabled, err := systemdUnitEnabled(false, config.InternalName)
				if err != nil {
					return true, false, "unknown", err
				}
				state, err := systemdUnitState(false, config.InternalName)
				return true, enabled, state, err
			} else if !errors.Is(err, os.ErrNotExist) {
				return false, false, "unknown", err
			}
		}
		if home, err := os.UserHomeDir(); err == nil {
			path := systemdUserUnitFile(home, config.InternalName)
			if _, err := os.Stat(path); err == nil {
				enabled, err := systemdUnitEnabled(true, config.InternalName)
				if err != nil {
					return true, false, "unknown", err
				}
				state, err := systemdUnitState(true, config.InternalName)
				return true, enabled, state, err
			} else if !errors.Is(err, os.ErrNotExist) {
				return false, false, "unknown", err
			}
		}
		return false, false, "stopped", nil
	case initOpenRC:
		if !regularFileExists(filepath.Join("/etc/init.d", config.InternalName)) {
			return false, false, "stopped", nil
		}
		enabledOutput, err := exec.Command("rc-update", "show", "default").Output()
		if err != nil {
			return true, false, "unknown", fmt.Errorf("read OpenRC autostart state: %w", err)
		}
		enabled := serviceNameInListing(string(enabledOutput), config.InternalName)
		state, err := sm.statusOpenRC()
		return true, enabled, state, err
	case initRunit:
		serviceDir := sm.getRunitServiceDir()
		if !regularFileExists(filepath.Join(serviceDir, "run")) {
			return false, false, "stopped", nil
		}
		linkPath := filepath.Join(sm.getRunitActiveDir(), config.InternalName)
		_, linkErr := os.Lstat(linkPath)
		enabled := linkErr == nil
		if linkErr != nil && !errors.Is(linkErr, os.ErrNotExist) {
			return true, false, "unknown", linkErr
		}
		state, err := sm.statusRunit()
		return true, enabled, state, err
	case initS6:
		if !regularFileExists(filepath.Join(sm.getS6ServiceDir(), "run")) {
			return false, false, "stopped", nil
		}
		_, linkErr := os.Lstat(sm.getS6ActivePath())
		enabled := linkErr == nil
		if linkErr != nil && !errors.Is(linkErr, os.ErrNotExist) {
			return true, false, "unknown", linkErr
		}
		state, err := sm.statusS6()
		return true, enabled, state, err
	case initSysVinit:
		if !regularFileExists(sysVInitScriptPath) {
			return false, false, "stopped", nil
		}
		enabled, err := sysVinitEnabled(config.InternalName)
		if err != nil {
			return true, false, "unknown", err
		}
		state, err := sm.statusSysVinit()
		return true, enabled, state, err
	default:
		return false, false, "unknown", ErrNoServiceManager
	}
}

func systemdUnitEnabled(userUnit bool, name string) (bool, error) {
	args := []string{"is-enabled", name}
	if userUnit {
		args = append([]string{"--user"}, args...)
	}
	output, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		if strings.TrimSpace(string(output)) == "disabled" {
			return false, nil
		}
		return false, fmt.Errorf("query systemd autostart state: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output)) == "enabled" || strings.TrimSpace(string(output)) == "enabled-runtime", nil
}

func systemdUnitState(userUnit bool, name string) (string, error) {
	args := []string{"is-active", name}
	if userUnit {
		args = append([]string{"--user"}, args...)
	}
	output, err := exec.Command("systemctl", args...).CombinedOutput()
	state := strings.TrimSpace(string(output))
	if err != nil && state != "inactive" && state != "failed" {
		return "unknown", fmt.Errorf("query systemd service state: %w: %s", err, state)
	}
	if state == "active" {
		return "running", nil
	}
	if state == "inactive" || state == "failed" {
		return "stopped", nil
	}
	return "unknown", nil
}

func regularFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func serviceNameInListing(listing, name string) bool {
	for _, line := range strings.Split(listing, "\n") {
		for _, field := range strings.Fields(line) {
			if strings.TrimRight(field, "*") == name {
				return true
			}
		}
	}
	return false
}

func sysVinitEnabled(name string) (bool, error) {
	entries, err := filepath.Glob("/etc/rc[2345].d/S??" + name)
	if err != nil {
		return false, fmt.Errorf("inspect SysVinit autostart links: %w", err)
	}
	return len(entries) > 0, nil
}

// Install installs the system service on Linux.
func (sm *ServiceManager) Install() error {
	switch sm.detectInitSystem() {
	case initRunit:
		return sm.installRunit()
	case initS6:
		return sm.installS6()
	case initOpenRC:
		return sm.installOpenRC()
	case initSysVinit:
		return sm.installSysVinit()
	case initContainer, initNone:
		return ErrNoServiceManager
	default:
		return sm.installSystemd()
	}
}

// Uninstall removes the system service on Linux.
func (sm *ServiceManager) Uninstall() error {
	switch sm.detectInitSystem() {
	case initRunit:
		return sm.uninstallRunit()
	case initS6:
		return sm.uninstallS6()
	case initOpenRC:
		return sm.uninstallOpenRC()
	case initSysVinit:
		return sm.uninstallSysVinit()
	case initContainer, initNone:
		return ErrNoServiceManager
	default:
		return sm.uninstallSystemd()
	}
}

// Status returns the service status on Linux.
func (sm *ServiceManager) Status() (string, error) {
	if sm.hasSystemdUserService() {
		out, err := exec.Command("systemctl", systemdUserArgs("is-active")...).Output()
		if err != nil {
			return "inactive", nil
		}
		return strings.TrimSpace(string(out)), nil
	}
	switch sm.detectInitSystem() {
	case initRunit:
		return sm.statusRunit()
	case initS6:
		return sm.statusS6()
	case initOpenRC:
		return sm.statusOpenRC()
	case initSysVinit:
		return sm.statusSysVinit()
	case initContainer, initNone:
		return "", ErrNoServiceManager
	default:
		return sm.statusSystemd()
	}
}

// StartAllServices starts the service on Linux.
func (sm *ServiceManager) StartAllServices() error {
	if sm.hasSystemdUserService() {
		return runCommand("systemctl", systemdUserArgs("start")...)
	}
	switch sm.detectInitSystem() {
	case initRunit:
		return runCommand("sv", "start", config.InternalName)
	case initS6:
		return runCommand("s6-svc", "-u", sm.getS6ActivePath())
	case initOpenRC:
		return runCommand("rc-service", config.InternalName, "start")
	case initSysVinit:
		return runCommand(sysVInitScriptPath, "start")
	case initContainer, initNone:
		return ErrNoServiceManager
	default:
		return runCommand("systemctl", "start", config.InternalName)
	}
}

func (sm *ServiceManager) startCommand() (string, error) {
	if sm.hasSystemdUserService() {
		return shellCommand(append([]string{"systemctl"}, systemdUserArgs("start")...)...), nil
	}
	system := sm.detectInitSystem()
	if system == initContainer {
		return shellCommand(config.ProjectName, "--service", "start"), nil
	}
	installed, _, _, err := sm.installationState()
	if err != nil {
		return "", err
	}
	if !installed {
		return "", ErrServiceNotInstalled
	}
	return linuxStartCommand(system, sm.getS6ActivePath())
}

func linuxStartCommand(system initSystem, s6ActivePath string) (string, error) {
	switch system {
	case initSystemd:
		return shellCommand("systemctl", "start", config.InternalName), nil
	case initOpenRC:
		return shellCommand("rc-service", config.InternalName, "start"), nil
	case initRunit:
		return shellCommand("sv", "start", config.InternalName), nil
	case initS6:
		return shellCommand("s6-svc", "-u", s6ActivePath), nil
	case initSysVinit:
		return shellCommand(sysVInitScriptPath, "start"), nil
	default:
		return "", ErrNoServiceManager
	}
}

// StopAllServices stops the service on Linux.
func (sm *ServiceManager) StopAllServices() error {
	if sm.hasSystemdUserService() {
		return runCommand("systemctl", systemdUserArgs("stop")...)
	}
	switch sm.detectInitSystem() {
	case initRunit:
		return runCommand("sv", "stop", config.InternalName)
	case initS6:
		return runCommand("s6-svc", "-d", sm.getS6ActivePath())
	case initOpenRC:
		return runCommand("rc-service", config.InternalName, "stop")
	case initSysVinit:
		return runCommand(sysVInitScriptPath, "stop")
	case initContainer, initNone:
		return ErrNoServiceManager
	default:
		return runCommand("systemctl", "stop", config.InternalName)
	}
}

// RestartAllServices restarts the service on Linux.
func (sm *ServiceManager) RestartAllServices() error {
	if sm.hasSystemdUserService() {
		return runCommand("systemctl", systemdUserArgs("restart")...)
	}
	switch sm.detectInitSystem() {
	case initRunit:
		return runCommand("sv", "restart", config.InternalName)
	case initS6:
		return runCommand("s6-svc", "-r", sm.getS6ActivePath())
	case initOpenRC:
		return runCommand("rc-service", config.InternalName, "restart")
	case initSysVinit:
		return runCommand(sysVInitScriptPath, "restart")
	case initContainer, initNone:
		return ErrNoServiceManager
	default:
		return runCommand("systemctl", "restart", config.InternalName)
	}
}

// Reload reloads the service configuration on Linux.
func (sm *ServiceManager) Reload() error {
	if sm.hasSystemdUserService() {
		return runCommand("systemctl", systemdUserArgs("restart")...)
	}
	switch sm.detectInitSystem() {
	case initRunit:
		return runCommand("sv", "hup", config.InternalName)
	case initS6:
		return runCommand("s6-svc", "-h", sm.getS6ActivePath())
	case initOpenRC:
		// OpenRC doesn't have a reload command; use restart
		return runCommand("rc-service", config.InternalName, "restart")
	case initSysVinit:
		// The SysVinit script implements restart as its reload equivalent
		return runCommand(sysVInitScriptPath, "restart")
	case initContainer, initNone:
		return ErrNoServiceManager
	default:
		return runCommand("systemctl", "reload", config.InternalName)
	}
}

// Enable enables the service to start on boot on Linux.
func (sm *ServiceManager) Enable() error {
	if sm.hasSystemdUserService() {
		return runCommand("systemctl", systemdUserArgs("enable")...)
	}
	switch sm.detectInitSystem() {
	case initRunit:
		serviceDir := sm.getRunitServiceDir()
		activeDir := sm.getRunitActiveDir()
		linkPath := filepath.Join(activeDir, config.InternalName)
		if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove existing runit service link: %w", err)
		}
		return os.Symlink(serviceDir, linkPath)
	case initS6:
		return sm.enableS6()
	case initOpenRC:
		return runCommand("rc-update", "add", config.InternalName, "default")
	case initSysVinit:
		return enableSysVinit()
	case initContainer, initNone:
		return ErrNoServiceManager
	default:
		return runCommand("systemctl", "enable", config.InternalName)
	}
}

// Disable disables the service from starting on boot on Linux.
func (sm *ServiceManager) Disable() error {
	if sm.hasSystemdUserService() {
		return runCommand("systemctl", systemdUserArgs("disable")...)
	}
	switch sm.detectInitSystem() {
	case initRunit:
		activeDir := sm.getRunitActiveDir()
		return os.Remove(filepath.Join(activeDir, config.InternalName))
	case initS6:
		return sm.disableS6()
	case initOpenRC:
		return runCommand("rc-update", "del", config.InternalName, "default")
	case initSysVinit:
		return disableSysVinit()
	case initContainer, initNone:
		return ErrNoServiceManager
	default:
		return runCommand("systemctl", "disable", config.InternalName)
	}
}

// InstallUserService installs a user-level systemd service unit on Linux.
// Per AI.md PART 23: Fallback when user cannot or declines to escalate.
func (sm *ServiceManager) InstallUserService() error {
	if sm.detectInitSystem() != initSystemd {
		return ErrNoUserServiceAvailable
	}
	return sm.installSystemdUserService()
}

func systemdUserArgs(action string) []string {
	return []string{"--user", action, config.InternalName}
}

func (sm *ServiceManager) hasSystemdUserService() bool {
	if sm.detectInitSystem() != initSystemd {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	return regularFileExists(systemdUserUnitFile(home, config.InternalName))
}

func systemdUserUnitFile(home, name string) string {
	return filepath.Join(home, ".config", "systemd", "user", name+".service")
}

// hasRunit checks the host-level runit indicators required at install time.
func (sm *ServiceManager) hasRunit() bool {
	_, dirErr := os.Stat("/etc/runit")
	_, commandErr := exec.LookPath("sv")
	return hasRunitEvidence(dirErr == nil, commandErr == nil)
}

func hasRunitEvidence(runitDirectory, svCommand bool) bool {
	return runitDirectory || svCommand
}

// hasOpenRC checks if OpenRC is the init system.
func (sm *ServiceManager) hasOpenRC() bool {
	return hasOpenRCAt("/sbin/openrc-run", "/run/openrc")
}

func hasOpenRCAt(openrcRunPath, openrcStatePath string) bool {
	_, commandErr := os.Stat(openrcRunPath)
	_, stateErr := os.Stat(openrcStatePath)
	return commandErr == nil && stateErr == nil
}

// hasS6 checks for the s6 service command and a running s6 supervisor.
func (sm *ServiceManager) hasS6() bool {
	_, commandErr := exec.LookPath("s6-svc")
	_, scannerRunning := s6ScannerProcess()
	return hasS6Evidence(commandErr == nil, scannerRunning)
}

func hasS6Evidence(s6Command, scannerRunning bool) bool {
	return s6Command && scannerRunning
}

// hasSystemd checks if systemd manages this host.
func (sm *ServiceManager) hasSystemd() bool {
	_, err := os.Stat("/run/systemd/system")
	data, readErr := os.ReadFile("/proc/1/comm")
	return hasSystemdEvidence(err == nil, strings.TrimSpace(string(data)), readErr == nil)
}

func hasSystemdEvidence(systemdDirectory bool, pid1Name string, pid1Readable bool) bool {
	return systemdDirectory && pid1Readable && pid1Name == "systemd"
}

// hasSysVinit checks for a legacy SysVinit host after checking the running init.
// An installed systemctl binary does not exclude a SysVinit host.
func (sm *ServiceManager) hasSysVinit() bool {
	info, initDirErr := os.Stat("/etc/init.d")
	_, updateRCErr := exec.LookPath("update-rc.d")
	_, chkconfigErr := exec.LookPath("chkconfig")
	return isSysVinitEligible(
		sm.hasOpenRC(),
		sm.hasSystemd(),
		initDirErr == nil && info.IsDir(),
		updateRCErr == nil || chkconfigErr == nil,
	)
}

func isSysVinitEligible(hasOpenRC, hasSystemd, hasInitDir, hasBootTool bool) bool {
	return !hasOpenRC && !hasSystemd && hasInitDir && hasBootTool
}

// ensureSystemUser creates the system user and group if they don't exist.
// Per AI.md PART 23/25: System user keyed on the frozen {internal_name}
// identity, with home in /var/lib/{internal_org}/{internal_name}.
func (sm *ServiceManager) ensureSystemUser() error {
	// CreateSystemUser applies PART 23's account rules and records ownership
	// when this application creates the account, so uninstall can remove only
	// an account the application owns.
	if _, err := CreateSystemUser(config.InternalName); err != nil {
		return err
	}
	return nil
}

func (sm *ServiceManager) getRunitServiceDir() string {
	if _, err := os.Stat("/etc/sv"); err == nil {
		return filepath.Join("/etc/sv", config.InternalName)
	}
	return filepath.Join("/etc/runit/sv", config.InternalName)
}

func (sm *ServiceManager) getRunitActiveDir() string {
	if dir, ok := runitScannerProcess(); ok {
		return dir
	}
	for _, dir := range []string{"/var/service", "/etc/service", "/service"} {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
	}
	return "/var/service"
}

func runitScannerProcess() (string, bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return "", false
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := fmt.Sscanf(entry.Name(), "%d", new(int)); err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		if dir, ok := runitScanDirFromCmdline(cmdline); ok {
			return dir, true
		}
	}
	return "", false
}

func runitScanDirFromCmdline(cmdline []byte) (string, bool) {
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	if len(args) == 0 || filepath.Base(args[0]) != "runsvdir" {
		return "", false
	}
	for _, arg := range args[1:] {
		if arg != "" && !strings.HasPrefix(arg, "-") {
			return arg, true
		}
	}
	for _, dir := range []string{"/var/service", "/etc/service", "/service"} {
		if _, err := os.Stat(dir); err == nil {
			return dir, true
		}
	}
	return "/var/service", true
}

// systemdTemplate follows AI.md PART 24 so startup can create the service
// account before dropping privileges.
// Service starts elevated, then the binary drops to {internal_name} after port binding.
const systemdTemplate = `[Unit]
Description={{.ProjectName}} service
Documentation=https://{{.InternalOrg}}.github.io/{{.ProjectName}}
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart={{.Binary}}
Restart=on-failure
RestartSec=5
StandardOutput=journal
StandardError=journal
Environment={{.HomeEnvironment}}

# Security hardening (binary drops privileges after port binding)
ProtectSystem=true
ProtectHome=yes
PrivateTmp=yes
ExecStartPre=+/usr/bin/install -d -m 0755 {{.CreateDirectoriesCommand}}
{{range .WritablePaths}}ReadWritePaths=-{{.}}
{{end}}

[Install]
WantedBy=multi-user.target
`

type systemdUnitData struct {
	ProjectName              string
	InternalOrg              string
	Binary                   string
	HomeEnvironment          string
	CreateDirectoriesCommand string
	WritablePaths            []string
}

func systemdWritableDirectories() []string {
	candidates := []string{
		config.GetConfigDir(),
		config.GetDataDir(),
		config.GetCacheDir(),
		config.GetLogDir(),
		"/usr/local/bin",
		filepath.Join("/mnt/Backups", config.InternalOrg, config.InternalName),
		filepath.Dir(config.GetBinaryPath()),
	}
	dataDir := config.GetDataDir()
	for _, path := range []string{config.GetDatabaseDir(), config.GetBackupDir()} {
		if !pathWithinDirectory(path, dataDir) {
			candidates = append(candidates, path)
		}
	}
	return normalizedSystemdWritableDirectories(candidates, config.GetPIDFile())
}

func pathWithinDirectory(path, directory string) bool {
	if path == "" || directory == "" {
		return false
	}
	path, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return false
	}
	directory, err = filepath.Abs(filepath.Clean(directory))
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(directory, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func normalizedSystemdWritableDirectories(candidates []string, pidFile string) []string {
	if pidFile != "" {
		candidates = append(candidates, filepath.Dir(pidFile))
	}
	seen := make(map[string]bool, len(candidates))
	directories := make([]string, 0, len(candidates))
	for _, path := range candidates {
		if path == "" {
			continue
		}
		path = filepath.Clean(path)
		if !filepath.IsAbs(path) {
			path = filepath.Clean(filepath.Join(string(filepath.Separator), path))
		}
		if !seen[path] {
			seen[path] = true
			directories = append(directories, path)
		}
	}
	return directories
}

func systemdUnitContents(binary string, directories []string) (string, error) {
	binary, err := systemdAbsolutePath(binary)
	if err != nil {
		return "", fmt.Errorf("binary path: %w", err)
	}
	data := systemdUnitData{
		ProjectName: config.ProjectName,
		InternalOrg: config.InternalOrg,
		Binary:      systemdEscapeExecArgument(binary),
		HomeEnvironment: systemdEscapeExecArgument(
			"HOME=" + config.GetDataDir(),
		),
	}
	allDirectories := append(append([]string(nil), directories...), filepath.Dir(binary))
	seen := make(map[string]bool, len(allDirectories))
	for _, rawPath := range allDirectories {
		path, err := systemdAbsolutePath(rawPath)
		if err != nil {
			return "", fmt.Errorf("writable directory: %w", err)
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		if data.CreateDirectoriesCommand != "" {
			data.CreateDirectoriesCommand += " "
		}
		data.CreateDirectoriesCommand += systemdEscapeExecArgument(path)
		data.WritablePaths = append(data.WritablePaths, systemdEscapeUnitPath(path))
	}
	if len(data.WritablePaths) == 0 {
		return "", fmt.Errorf("no writable paths configured")
	}
	var unit strings.Builder
	if err := template.Must(template.New("systemd").Parse(systemdTemplate)).Execute(&unit, data); err != nil {
		return "", err
	}
	return unit.String(), nil
}

func systemdAbsolutePath(path string) (string, error) {
	if path == "" || strings.ContainsAny(path, "\x00\n\r") {
		return "", fmt.Errorf("empty or invalid path")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(string(filepath.Separator), path)
	}
	return filepath.Clean(path), nil
}

func systemdEscapeExecArgument(value string) string {
	escaped := strings.NewReplacer("%", "%%", `\`, `\\`, `"`, `\"`).Replace(value)
	return `"` + escaped + `"`
}

func systemdEscapeUnitPath(value string) string {
	return strings.NewReplacer("%", "%%", `\`, `\x5c`, " ", `\x20`, "\t", `\x09`, `"`, `\x22`).Replace(value)
}

func (sm *ServiceManager) installSystemd() error {
	if err := sm.prepareSystemServiceDirectories(); err != nil {
		return fmt.Errorf("failed to prepare service directories and account: %w", err)
	}

	unit, err := systemdUnitContents(config.GetBinaryPath(), systemdWritableDirectories())
	if err != nil {
		return fmt.Errorf("failed to render systemd service: %w", err)
	}
	servicePath := filepath.Join("/etc/systemd/system", config.InternalName+".service")
	if err := os.WriteFile(servicePath, []byte(unit), 0644); err != nil {
		return fmt.Errorf("failed to write service file: %w", err)
	}
	if err := runCommand("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("failed to reload systemd: %w", err)
	}
	if err := runCommand("systemctl", "enable", config.InternalName); err != nil {
		return fmt.Errorf("failed to enable service: %w", err)
	}
	return nil
}

func (sm *ServiceManager) uninstallSystemd() error {
	var errs []error
	for _, args := range [][]string{{"stop", config.InternalName}, {"disable", config.InternalName}} {
		if err := runCommand("systemctl", args...); err != nil {
			errs = append(errs, err)
		}
	}
	if err := os.Remove(filepath.Join("/etc/systemd/system", config.InternalName+".service")); err != nil && !os.IsNotExist(err) {
		errs = append(errs, err)
	}
	if err := runCommand("systemctl", "daemon-reload"); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (sm *ServiceManager) statusSystemd() (string, error) {
	out, err := exec.Command("systemctl", "is-active", config.InternalName).Output()
	if err != nil {
		return "inactive", nil
	}
	return strings.TrimSpace(string(out)), nil
}

// runitRunTemplate follows AI.md PART 24 "runit (Linux)".
// The binary starts elevated and drops to the service user after port binding,
// so the run script must not pre-drop privileges.
const runitRunTemplate = `#!/bin/sh
exec {{.Binary}} 2>&1
`

const runitLogRunTemplate = `#!/bin/sh
exec svlogd -tt {{.LogDir}}
`

func (sm *ServiceManager) installRunit() error {
	if err := sm.prepareSystemServiceDirectories(); err != nil {
		return fmt.Errorf("failed to prepare service directories and account: %w", err)
	}

	serviceDir := sm.getRunitServiceDir()
	logDir := filepath.Join(serviceDir, "log")

	data := map[string]string{
		"User":      config.InternalName,
		"Group":     config.InternalName,
		"Binary":    shellQuoteArgs([]string{config.GetBinaryPath()}),
		"ConfigDir": config.GetConfigDir(),
		"LogDir":    shellQuoteArgs([]string{config.GetLogDir()}),
	}

	if err := os.MkdirAll(serviceDir, 0755); err != nil {
		return fmt.Errorf("failed to create service directory: %w", err)
	}
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log directory: %w", err)
	}
	if err := os.MkdirAll(config.GetLogDir(), 0755); err != nil {
		return fmt.Errorf("failed to create log storage directory: %w", err)
	}

	runContent, err := sm.renderTemplate(runitRunTemplate, data)
	if err != nil {
		return err
	}
	runPath := filepath.Join(serviceDir, "run")
	if err := os.WriteFile(runPath, []byte(runContent), 0755); err != nil {
		return fmt.Errorf("failed to write run script: %w", err)
	}

	logRunContent, err := sm.renderTemplate(runitLogRunTemplate, data)
	if err != nil {
		return err
	}
	logRunPath := filepath.Join(logDir, "run")
	if err := os.WriteFile(logRunPath, []byte(logRunContent), 0755); err != nil {
		return fmt.Errorf("failed to write log run script: %w", err)
	}

	activeDir := sm.getRunitActiveDir()
	linkPath := filepath.Join(activeDir, config.InternalName)
	if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove existing runit service link: %w", err)
	}
	if err := os.Symlink(serviceDir, linkPath); err != nil {
		return fmt.Errorf("failed to enable service (symlink): %w", err)
	}
	return nil
}

func (sm *ServiceManager) uninstallRunit() error {
	if err := runCommand("sv", "stop", config.InternalName); err != nil {
		slog.Warn("failed to stop runit service", "error", err)
	}
	activeDir := sm.getRunitActiveDir()
	if err := os.Remove(filepath.Join(activeDir, config.InternalName)); err != nil && !os.IsNotExist(err) {
		return err
	}
	serviceDir := sm.getRunitServiceDir()
	return os.RemoveAll(serviceDir)
}

// parseRunitStatus maps raw sv status output to a canonical status string.
func parseRunitStatus(output string) string {
	if strings.HasPrefix(output, "run:") {
		return "active"
	}
	if strings.HasPrefix(output, "down:") {
		return "inactive"
	}
	return "unknown"
}

func (sm *ServiceManager) statusRunit() (string, error) {
	out, err := exec.Command("sv", "status", config.InternalName).CombinedOutput()
	state := parseRunitStatus(string(out))
	if err != nil && state == "unknown" {
		return state, fmt.Errorf("query runit service state: %w", err)
	}
	return state, nil
}

// openrcTemplate returns the OpenRC init script.
// Per AI.md PART 24 "OpenRC (Alpine, Gentoo, Devuan)" — EXACT MATCH to spec.
func openrcTemplate() string {
	name := config.InternalName
	owner := name + ":" + name
	runDir := filepath.Join("/var/run", config.InternalOrg, name)
	logDir := filepath.Join("/var/log", config.InternalOrg, name)
	return fmt.Sprintf(`#!/sbin/openrc-run
# Service identity comes from %[1]s so config_dir/data_dir paths stay
# stable across binary renames.

name="%[1]s"
description="%[2]s"
# actual binary (may differ from %[1]s after rename)
command="/usr/local/bin/%[3]s"
command_args=""
export HOME=%[10]s
pidfile="%[9]s"
command_background=true
output_log="%[6]s/server.log"
error_log="%[6]s/error.log"

depend() {
    need net
    after firewall
    use dns logger
}

start_pre() {
    checkpath -d -m 0755 %[7]s
    checkpath -d -m 0755 %[8]s
    checkpath -d -m 0755 -o %[4]s %[5]s
    checkpath -d -m 0755 -o %[4]s %[6]s
}
`, name, appDisplayName, config.ProjectName, owner, runDir, logDir, filepath.Dir(runDir), filepath.Dir(logDir), filepath.Join("/var/run", config.InternalOrg+"-"+name+".pid"), shellQuoteArgs([]string{config.GetDataDir()}))
}

func (sm *ServiceManager) installOpenRC() error {
	if err := sm.prepareSystemServiceDirectories(); err != nil {
		return fmt.Errorf("failed to prepare service directories and account: %w", err)
	}

	logDir := config.GetLogDir()
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log directory: %w", err)
	}

	initPath := filepath.Join("/etc/init.d", config.InternalName)
	if err := os.WriteFile(initPath, []byte(openrcTemplate()), 0755); err != nil {
		return fmt.Errorf("failed to write init script: %w", err)
	}
	if err := runCommand("rc-update", "add", config.InternalName, "default"); err != nil {
		return fmt.Errorf("failed to add service to default runlevel: %w", err)
	}
	return nil
}

func (sm *ServiceManager) uninstallOpenRC() error {
	if err := runCommand("rc-service", config.InternalName, "stop"); err != nil {
		slog.Warn("failed to stop OpenRC service", "error", err)
	}
	if err := runCommand("rc-update", "del", config.InternalName, "default"); err != nil {
		slog.Warn("failed to remove OpenRC service from default runlevel", "error", err)
	}
	if err := os.Remove(filepath.Join("/etc/init.d", config.InternalName)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// parseOpenRCStatus maps raw rc-service output to a canonical status string.
func parseOpenRCStatus(output string) string {
	lower := strings.ToLower(output)
	if strings.Contains(lower, "started") {
		return "active"
	}
	if strings.Contains(lower, "stopped") {
		return "inactive"
	}
	return "unknown"
}

func (sm *ServiceManager) statusOpenRC() (string, error) {
	out, err := exec.Command("rc-service", config.InternalName, "status").CombinedOutput()
	state := parseOpenRCStatus(string(out))
	if errors.Is(err, exec.ErrNotFound) {
		return "unknown", nil
	}
	if err != nil && state == "unknown" {
		return state, fmt.Errorf("query OpenRC service state: %w", err)
	}
	return state, nil
}

// systemdUserTemplate is the systemd user service unit template.
// Per AI.md PART 23/24: User service runs as calling user, ports >1024 only.
const systemdUserTemplate = `[Unit]
Description={{.ProjectName}} service
After=network.target

[Service]
Type=simple
ExecStart={{.Binary}}
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
`

// installSystemdUserService installs a systemd --user service unit.
// Per AI.md PART 23/24: the user unit filename uses {internal_name}.service.
func (sm *ServiceManager) installSystemdUserService() error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to determine home directory: %w", err)
	}

	unitDir := filepath.Join(homeDir, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0755); err != nil {
		return fmt.Errorf("failed to create systemd user unit directory: %w", err)
	}

	unitPath := filepath.Join(unitDir, config.InternalName+".service")
	content, err := sm.renderTemplate(systemdUserTemplate, struct {
		ProjectName string
		Binary      string
	}{
		ProjectName: config.ProjectName,
		Binary:      systemdEscapeExecArgument(config.GetBinaryPath()),
	})
	if err != nil {
		return fmt.Errorf("failed to render user service unit: %w", err)
	}
	if err := os.WriteFile(unitPath, []byte(content), 0644); err != nil {
		return fmt.Errorf("failed to write user service unit: %w", err)
	}
	if err := runCommand("systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("failed to reload systemd user daemon: %w", err)
	}
	if err := runCommand("systemctl", "--user", "enable", config.InternalName); err != nil {
		return fmt.Errorf("failed to enable user service: %w", err)
	}
	return nil
}

// appDisplayName is the human-readable service description used by the
// OpenRC and SysVinit scripts ({app_name} in AI.md PART 24).
var appDisplayName = config.ProjectName

// sysVInitScriptPath is the SysVinit install path.
// Per AI.md PART 24: /etc/init.d/{internal_name} — the same path OpenRC uses;
// only one of the two is installed per host, selected by detection.
var sysVInitScriptPath = filepath.Join("/etc/init.d", config.InternalName)

// sysVInitTemplate per AI.md PART 24 "SysVinit (legacy Linux, init.d)" —
// EXACT MATCH to spec.
const sysVInitTemplate = `#!/bin/sh
### BEGIN INIT INFO
# Provides:          {{.Name}}
# Required-Start:    $network $remote_fs $syslog
# Required-Stop:     $network $remote_fs $syslog
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: {{.ProjectName}}
# Description:       {{.ProjectName}} daemon
### END INIT INFO

NAME={{.Name}}
DAEMON={{.Binary}}
DAEMON_USER={{.Name}}
# The supervisor's pid file is separate from the server's own PID file.
PIDFILE={{.PIDFile}}
LOGFILE={{.LogFile}}

case "$1" in
    start)
        echo "Starting $NAME..."
        # The supervisor owns its PID file; only the app log directory is handed to the service user.
        LOGDIR=$(dirname "$LOGFILE")
        mkdir -p "$LOGDIR"
        chown -R "$DAEMON_USER:$DAEMON_USER" "$LOGDIR"
        # The binary binds configured ports before dropping privileges itself.
        start-stop-daemon --start --quiet --background --make-pidfile \
            --pidfile "$PIDFILE" --exec "$DAEMON" \
            --no-close >> "$LOGFILE" 2>&1
        ;;
    stop)
        echo "Stopping $NAME..."
        start-stop-daemon --stop --quiet --pidfile "$PIDFILE" --retry 30
        rm -f "$PIDFILE"
        ;;
    restart)
        $0 stop
        sleep 1
        $0 start
        ;;
    status)
        if [ -f "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
            echo "$NAME is running (pid $(cat "$PIDFILE"))"
            exit 0
        else
            echo "$NAME is stopped"
            exit 3
        fi
        ;;
    *)
        echo "Usage: $0 {start|stop|restart|status}" >&2
        exit 2
        ;;
esac
exit 0
`

// enableSysVinit registers the init script for boot.
// Per AI.md PART 24 SysVinit "Commands": update-rc.d on Debian-style hosts,
// chkconfig on RHEL-style hosts.
func enableSysVinit() error {
	if _, err := exec.LookPath("update-rc.d"); err == nil {
		return runCommand("update-rc.d", config.InternalName, "defaults")
	}
	if _, err := exec.LookPath("chkconfig"); err == nil {
		if err := runCommand("chkconfig", "--add", config.InternalName); err != nil {
			return err
		}
		return runCommand("chkconfig", config.InternalName, "on")
	}
	return fmt.Errorf("no SysVinit boot manager found (update-rc.d or chkconfig required)")
}

// disableSysVinit removes the init script from boot.
func disableSysVinit() error {
	if _, err := exec.LookPath("update-rc.d"); err == nil {
		return runCommand("update-rc.d", "-f", config.InternalName, "remove")
	}
	if _, err := exec.LookPath("chkconfig"); err == nil {
		return runCommand("chkconfig", config.InternalName, "off")
	}
	return fmt.Errorf("no SysVinit boot manager found (update-rc.d or chkconfig required)")
}

func (sm *ServiceManager) installSysVinit() error {
	if err := sm.prepareSystemServiceDirectories(); err != nil {
		return fmt.Errorf("failed to prepare service directories and account: %w", err)
	}

	logDir := filepath.Join("/var/log", config.InternalOrg, config.InternalName)
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log directory: %w", err)
	}
	runDir := filepath.Join("/var/run", config.InternalOrg)
	if err := os.MkdirAll(runDir, 0755); err != nil {
		return fmt.Errorf("failed to create run directory: %w", err)
	}

	initScript, err := sm.renderTemplate(sysVInitTemplate, map[string]string{
		"Name":        config.InternalName,
		"ProjectName": config.ProjectName,
		"Binary":      shellQuoteArgs([]string{config.GetBinaryPath()}),
		"PIDFile":     shellQuoteArgs([]string{filepath.Join("/var/run", config.InternalOrg+"-"+config.InternalName+".pid")}),
		"LogFile":     shellQuoteArgs([]string{filepath.Join(logDir, "server.log")}),
	})
	if err != nil {
		return fmt.Errorf("failed to render init script: %w", err)
	}
	if err := os.WriteFile(sysVInitScriptPath, []byte(initScript), 0755); err != nil {
		return fmt.Errorf("failed to write init script: %w", err)
	}
	if err := enableSysVinit(); err != nil {
		return fmt.Errorf("failed to enable service at boot: %w", err)
	}
	return nil
}

func (sm *ServiceManager) uninstallSysVinit() error {
	if err := runCommand(sysVInitScriptPath, "stop"); err != nil {
		slog.Warn("failed to stop SysVinit service", "error", err)
	}
	if err := disableSysVinit(); err != nil {
		slog.Warn("failed to disable SysVinit service", "error", err)
	}
	if err := os.Remove(sysVInitScriptPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// parseSysVinitStatus maps init script status output to a canonical status.
func parseSysVinitStatus(output string) string {
	lower := strings.ToLower(output)
	if strings.Contains(lower, "is running") {
		return "active"
	}
	if strings.Contains(lower, "is stopped") {
		return "inactive"
	}
	return "unknown"
}

func (sm *ServiceManager) statusSysVinit() (string, error) {
	out, err := exec.Command(sysVInitScriptPath, "status").CombinedOutput()
	state := parseSysVinitStatus(string(out))
	if err != nil && state == "unknown" {
		return state, fmt.Errorf("query SysVinit service state: %w", err)
	}
	return state, nil
}

// s6DefaultScanDir is used only when the running scanner command line is unavailable.
const s6DefaultScanDir = "/run/service"

// s6RunTemplate is the s6 supervised run script.
// Per AI.md PART 23 (s6 is a supported Linux init system) and PART 24's
// privilege model: the binary starts elevated and drops privileges itself.
const s6RunTemplate = `#!/bin/sh
exec 2>&1
exec {{.Binary}}
`

// s6LogRunTemplate is the s6 logger run script.
const s6LogRunTemplate = `#!/bin/sh
exec s6-log n10 s1000000 {{.LogDir}}
`

// getS6ServiceDir returns the s6 service definition directory.
func (sm *ServiceManager) getS6ServiceDir() string {
	return filepath.Join("/etc/s6/sv", config.InternalName)
}

// getS6ScanDir returns the active s6 scan directory.
func (sm *ServiceManager) getS6ScanDir() string {
	if dir, ok := s6ScannerProcess(); ok {
		return dir
	}
	return s6DefaultScanDir
}

func s6ScannerProcess() (string, bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return "", false
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := fmt.Sscanf(entry.Name(), "%d", new(int)); err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		if len(args) == 0 || filepath.Base(args[0]) != "s6-svscan" {
			continue
		}
		for index := len(args) - 1; index >= 1; index-- {
			if args[index] != "" && !strings.HasPrefix(args[index], "-") {
				return args[index], true
			}
		}
		return s6DefaultScanDir, true
	}
	return "", false
}

// getS6ActivePath returns the supervised service path inside the scan directory.
func (sm *ServiceManager) getS6ActivePath() string {
	return filepath.Join(sm.getS6ScanDir(), config.InternalName)
}

// enableS6 links the service definition into the scan directory and tells the
// running s6-svscan to pick it up.
func (sm *ServiceManager) enableS6() error {
	linkPath := sm.getS6ActivePath()
	if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove existing service link: %w", err)
	}
	if err := os.Symlink(sm.getS6ServiceDir(), linkPath); err != nil {
		return fmt.Errorf("failed to enable service (symlink): %w", err)
	}
	// Non-fatal: s6-svscan may not be running yet during an offline install
	if err := runCommand("s6-svscanctl", "-a", sm.getS6ScanDir()); err != nil {
		slog.Debug("Failed to notify s6-svscan (non-fatal, scanner may not be running)", "error", err)
	}
	return nil
}

// disableS6 removes the service from the scan directory.
func (sm *ServiceManager) disableS6() error {
	if err := os.Remove(sm.getS6ActivePath()); err != nil {
		return err
	}
	if err := runCommand("s6-svscanctl", "-a", sm.getS6ScanDir()); err != nil {
		slog.Debug("Failed to notify s6-svscan (non-fatal, scanner may not be running)", "error", err)
	}
	return nil
}

func (sm *ServiceManager) installS6() error {
	if err := sm.prepareSystemServiceDirectories(); err != nil {
		return fmt.Errorf("failed to prepare service directories and account: %w", err)
	}

	serviceDir := sm.getS6ServiceDir()
	logServiceDir := filepath.Join(serviceDir, "log")
	if err := os.MkdirAll(logServiceDir, 0755); err != nil {
		return fmt.Errorf("failed to create service directory: %w", err)
	}
	logDir := config.GetLogDir()
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log directory: %w", err)
	}

	data := map[string]string{
		"Binary": shellQuoteArgs([]string{config.GetBinaryPath()}),
		"LogDir": shellQuoteArgs([]string{logDir}),
	}
	runScript, err := sm.renderTemplate(s6RunTemplate, data)
	if err != nil {
		return fmt.Errorf("failed to render s6 run script: %w", err)
	}
	if err := os.WriteFile(filepath.Join(serviceDir, "run"), []byte(runScript), 0755); err != nil {
		return fmt.Errorf("failed to write run script: %w", err)
	}
	logRunScript, err := sm.renderTemplate(s6LogRunTemplate, data)
	if err != nil {
		return fmt.Errorf("failed to render s6 log run script: %w", err)
	}
	if err := os.WriteFile(filepath.Join(logServiceDir, "run"), []byte(logRunScript), 0755); err != nil {
		return fmt.Errorf("failed to write log run script: %w", err)
	}

	return sm.enableS6()
}

func (sm *ServiceManager) uninstallS6() error {
	if err := runCommand("s6-svc", "-d", sm.getS6ActivePath()); err != nil {
		slog.Warn("failed to stop s6 service", "error", err)
	}
	if err := os.Remove(sm.getS6ActivePath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := runCommand("s6-svscanctl", "-a", sm.getS6ScanDir()); err != nil {
		slog.Warn("failed to reload s6 service directory", "error", err)
	}
	return os.RemoveAll(sm.getS6ServiceDir())
}

// parseS6Status maps raw s6-svstat output to a canonical status string.
func parseS6Status(output string) string {
	trimmed := strings.TrimSpace(output)
	if strings.HasPrefix(trimmed, "up") {
		return "active"
	}
	if strings.HasPrefix(trimmed, "down") {
		return "inactive"
	}
	return "unknown"
}

func (sm *ServiceManager) statusS6() (string, error) {
	out, err := exec.Command("s6-svstat", sm.getS6ActivePath()).CombinedOutput()
	state := parseS6Status(string(out))
	if err != nil && state == "unknown" {
		return state, fmt.Errorf("query s6 service state: %w", err)
	}
	return state, nil
}
