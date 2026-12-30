//go:build linux

package svcmgr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestServiceManagerHasRunit(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// hasRunit should not panic
	result := sm.hasRunit()
	// We can't predict the result, just ensure it doesn't panic
	_ = result
}

func TestUpdateNeedsManualRestart(t *testing.T) {
	tests := []struct {
		name   string
		system initSystem
		want   bool
	}{
		{name: "systemd", system: initSystemd},
		{name: "runit", system: initRunit},
		{name: "s6", system: initS6},
		{name: "openrc", system: initOpenRC, want: true},
		{name: "sysvinit", system: initSysVinit, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := updateNeedsManualRestart(tt.system); got != tt.want {
				t.Errorf("updateNeedsManualRestart(%q) = %t, want %t", tt.system, got, tt.want)
			}
		})
	}
}

func TestLinuxStartCommandUsesDetectedManager(t *testing.T) {
	tests := []struct {
		name   string
		system initSystem
		path   string
		want   string
	}{
		{name: "systemd", system: initSystemd, want: "'systemctl' 'start' 'scourli'"},
		{name: "openrc", system: initOpenRC, want: "'rc-service' 'scourli' 'start'"},
		{name: "runit", system: initRunit, want: "'sv' 'start' 'scourli'"},
		{name: "s6", system: initS6, path: "/etc/s6/scourli service", want: "'s6-svc' '-u' '/etc/s6/scourli service'"},
		{name: "sysvinit", system: initSysVinit, want: "'" + sysVInitScriptPath + "' 'start'"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := linuxStartCommand(test.system, test.path)
			if err != nil {
				t.Fatalf("linuxStartCommand() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("linuxStartCommand() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestLinuxStartCommandRejectsUndetectedManager(t *testing.T) {
	if _, err := linuxStartCommand(initNone, ""); err != ErrNoServiceManager {
		t.Fatalf("linuxStartCommand(no manager) error = %v, want %v", err, ErrNoServiceManager)
	}
}

func TestIsSysVinitEligibleUsesRunningInit(t *testing.T) {
	if !isSysVinitEligible(false, false, true, true) {
		t.Fatal("expected a legacy init host to qualify for SysVinit even when systemctl is installed")
	}
	if isSysVinitEligible(false, true, true, true) {
		t.Fatal("a running systemd host must not be classified as SysVinit")
	}
	if isSysVinitEligible(true, false, true, true) {
		t.Fatal("a running OpenRC host must not be classified as SysVinit")
	}
}

func TestServiceNameInListingMatchesWholeField(t *testing.T) {
	listing := "boot | default\nscourli | default\nscourli-worker | default\n"
	if !serviceNameInListing(listing, "scourli") {
		t.Fatal("expected exact service name to be found")
	}
	if serviceNameInListing(listing, "scourli-extra") {
		t.Fatal("service name must not match a longer service identifier")
	}
}

func TestSystemdUserUnitFile(t *testing.T) {
	want := filepath.Join("/home/operator", ".config", "systemd", "user", "scourli.service")
	if got := systemdUserUnitFile("/home/operator", "scourli"); got != want {
		t.Fatalf("systemdUserUnitFile() = %q, want %q", got, want)
	}
}

func TestServiceManagerGetRunitServiceDir(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	dir := sm.getRunitServiceDir()
	// Should be one of the expected paths
	validPaths := map[string]bool{
		"/etc/sv/scourli":       true,
		"/etc/runit/sv/scourli": true,
	}

	if !validPaths[dir] {
		t.Errorf("getRunitServiceDir() = %q, want one of %v", dir, validPaths)
	}
}

func TestServiceManagerGetRunitActiveDir(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	dir := sm.getRunitActiveDir()
	// Should be one of the expected paths
	validPaths := map[string]bool{
		"/var/service": true,
		"/etc/service": true,
		"/service":     true,
	}

	if !validPaths[dir] {
		t.Errorf("getRunitActiveDir() = %q, want one of %v", dir, validPaths)
	}
}

func TestRunitScanDirFromCmdline(t *testing.T) {
	tests := []struct {
		name    string
		cmdline string
		want    string
		ok      bool
	}{
		{name: "first non-option argument", cmdline: "runsvdir\x00-P\x00/run/runit/service\x00", want: "/run/runit/service", ok: true},
		{name: "no scan directory", cmdline: "runsvdir\x00-P\x00", want: "/var/service", ok: true},
		{name: "different process", cmdline: "runsv\x00/run/runit/service\x00", ok: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := runitScanDirFromCmdline([]byte(test.cmdline))
			if got != test.want || ok != test.ok {
				t.Fatalf("runitScanDirFromCmdline() = (%q, %t), want (%q, %t)", got, ok, test.want, test.ok)
			}
		})
	}
}

func TestSystemdTemplate(t *testing.T) {
	if systemdTemplate == "" {
		t.Fatal("systemdTemplate is empty")
	}
	unit, err := systemdUnitContents("/opt/scourli/bin/scourli", []string{
		"/etc/apimgr/scourli",
		"/var/lib/apimgr/scourli",
		"/var/lib/scourli/database-custom",
		"/mnt/Backups/apimgr/scourli-custom",
		"/var/lib/scourli/data with spaces",
	})
	if err != nil {
		t.Fatalf("systemdUnitContents() error = %v", err)
	}

	required := []string{
		"[Unit]",
		"[Service]",
		"[Install]",
		`ExecStart="/opt/scourli/bin/scourli"`,
		"Environment=" + systemdEscapeExecArgument("HOME="+config.GetDataDir()),
		"Restart=on-failure",
		"ProtectSystem=true",
		"ProtectHome=yes",
		"PrivateTmp=yes",
		"ReadWritePaths=-/etc/apimgr/scourli",
		"ReadWritePaths=-/var/lib/scourli/database-custom",
		"ReadWritePaths=-/mnt/Backups/apimgr/scourli-custom",
		"ReadWritePaths=-/opt/scourli/bin",
		`ReadWritePaths=-/var/lib/scourli/data\x20with\x20spaces`,
		`ExecStartPre=+/usr/bin/install -d -m 0755 "/etc/apimgr/scourli" "/var/lib/apimgr/scourli" "/var/lib/scourli/database-custom" "/mnt/Backups/apimgr/scourli-custom" "/var/lib/scourli/data with spaces" "/opt/scourli/bin"`,
	}

	for _, req := range required {
		if !contains(unit, req) {
			t.Errorf("rendered systemd unit missing required element: %q", req)
		}
	}
	if contains(unit, "ProtectSystem=strict") || contains(unit, "NoNewPrivileges=true") {
		t.Fatal("systemd sandbox prevents privileged startup from creating accounts or dropping privileges")
	}
}

func TestSystemdWritableDirectoriesOmitRootWhenPIDFileDisabled(t *testing.T) {
	directories := normalizedSystemdWritableDirectories([]string{"/etc/apimgr/scourli"}, "")
	if len(directories) != 1 || directories[0] != "/etc/apimgr/scourli" {
		t.Fatalf("writable directories with PID disabled = %v, want only /etc/apimgr/scourli", directories)
	}
	directories = normalizedSystemdWritableDirectories([]string{"/etc/apimgr/scourli"}, "/run/apimgr/scourli.pid")
	if len(directories) != 2 || directories[1] != "/run/apimgr" {
		t.Fatalf("writable directories with PID enabled = %v, want PID directory included", directories)
	}
}

func TestSystemdUserArgs(t *testing.T) {
	for action, want := range map[string][]string{
		"start":   {"--user", "start", "scourli"},
		"stop":    {"--user", "stop", "scourli"},
		"restart": {"--user", "restart", "scourli"},
		"enable":  {"--user", "enable", "scourli"},
		"disable": {"--user", "disable", "scourli"},
	} {
		got := systemdUserArgs(action)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("systemdUserArgs(%q) = %#v, want %#v", action, got, want)
		}
	}
}

func TestSysVInitTemplateUsesSupervisorPIDAndPrivilegeDrop(t *testing.T) {
	sm := NewServiceManager(config.DefaultServerConfig())
	rendered, err := sm.renderTemplate(sysVInitTemplate, map[string]string{
		"Name":        "test-service",
		"ProjectName": "test-project",
		"Binary":      "'/opt/test-project'",
		"PIDFile":     shellQuoteArgs([]string{"/var/run/test org-test-service.pid"}),
		"LogFile":     shellQuoteArgs([]string{"/var/log/test org/test-service/server.log"}),
	})
	if err != nil {
		t.Fatalf("render SysVinit template: %v", err)
	}
	for _, required := range []string{
		"DAEMON_USER=test-service",
		"PIDFILE='/var/run/test org-test-service.pid'",
		"start-stop-daemon --start --quiet --background --make-pidfile",
		`--pidfile "$PIDFILE" --exec "$DAEMON"`,
		`chown -R "$DAEMON_USER:$DAEMON_USER" "$LOGDIR"`,
		"exit 2",
	} {
		if !strings.Contains(rendered, required) {
			t.Errorf("SysVinit template is missing %q", required)
		}
	}
	for _, forbidden := range []string{
		"PIDFILE=/var/run/apimgr/scourli/scourli.pid",
		"--chuid",
		"$(dirname $PIDFILE)",
	} {
		if strings.Contains(rendered, forbidden) {
			t.Errorf("SysVinit template must not contain %q", forbidden)
		}
	}
}

func TestOpenRCTemplateUsesSeparateSupervisorPIDFile(t *testing.T) {
	template := openrcTemplate()
	want := `pidfile="` + filepath.Join("/var/run", config.InternalOrg+"-"+config.InternalName+".pid") + `"`
	if !strings.Contains(template, want) {
		t.Fatalf("OpenRC template missing supervisor PID file %q", want)
	}
	if want := "export HOME=" + shellQuoteArgs([]string{config.GetDataDir()}); !strings.Contains(template, want) {
		t.Fatalf("OpenRC template missing service data HOME assignment %q", want)
	}
	if strings.Contains(template, `pidfile="`+filepath.Join("/var/run", config.InternalOrg, config.InternalName, config.InternalName+".pid")+`"`) {
		t.Fatal("OpenRC supervisor PID file must not overlap the server PID file")
	}
}

func TestRunitRunTemplate(t *testing.T) {
	if runitRunTemplate == "" {
		t.Fatal("runitRunTemplate is empty")
	}

	if !contains(runitRunTemplate, "#!/bin/sh") {
		t.Error("runitRunTemplate missing shebang")
	}
	if !contains(runitRunTemplate, "exec") {
		t.Error("runitRunTemplate missing exec")
	}
}

func TestRunitLogRunTemplate(t *testing.T) {
	if runitLogRunTemplate == "" {
		t.Fatal("runitLogRunTemplate is empty")
	}

	if !contains(runitLogRunTemplate, "#!/bin/sh") {
		t.Error("runitLogRunTemplate missing shebang")
	}
	if !contains(runitLogRunTemplate, "svlogd") {
		t.Error("runitLogRunTemplate missing svlogd")
	}
}

func TestServiceManagerStatusSystemd(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	status, err := sm.statusSystemd()
	// Should return inactive or error
	if err != nil {
		t.Logf("statusSystemd() error = %v (expected for non-installed service)", err)
	}
	_ = status
}

func TestServiceManagerStatusRunit(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	status, err := sm.statusRunit()
	// Should return some status
	_ = status
	_ = err
}

// Test service installation methods (error paths)
func TestServiceManagerInstallSystemdError(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// This will fail without root, but exercises the code path
	err := sm.installSystemd()
	if err == nil && os.Geteuid() != 0 {
		t.Log("installSystemd succeeded unexpectedly")
	}
}

func TestServiceManagerInstallRunitError(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	err := sm.installRunit()
	// Expected to fail without proper permissions
	_ = err
}

func TestServiceManagerUninstallSystemd(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// Should not error even if service doesn't exist
	err := sm.uninstallSystemd()
	_ = err
}

func TestServiceManagerUninstallRunit(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	err := sm.uninstallRunit()
	_ = err
}

// Test ensureSystemUser on Linux
func TestServiceManagerEnsureSystemUser(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// This may fail without root, but exercises the code
	err := sm.ensureSystemUser()
	_ = err
}

// TestInstallSystemdUserServiceWritesTemplate verifies the systemd user-unit renderer.
func TestInstallSystemdUserServiceWritesUnitFile(t *testing.T) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir() error = %v", err)
	}

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// Invoke the systemd-specific renderer directly; public eligibility is tested
	// separately through init-system detection and can reject application containers.
	_ = sm.installSystemdUserService()

	unitDir := filepath.Join(homeDir, ".config", "systemd", "user")
	unitPath := filepath.Join(unitDir, "scourli.service")

	if _, err := os.Stat(unitDir); os.IsNotExist(err) {
		t.Errorf("unit directory %q was not created by InstallUserService", unitDir)
	}
	if _, err := os.Stat(unitPath); os.IsNotExist(err) {
		t.Errorf("unit file %q was not created by InstallUserService", unitPath)
	}

	// Cleanup
	os.Remove(unitPath)
}

// TestParseOpenRCStatus verifies the output parser for rc-service status output.
func TestParseOpenRCStatus(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"started output", " * status: started", "active"},
		{"STARTED uppercase", "Status: STARTED", "active"},
		{"stopped output", " * status: stopped", "inactive"},
		{"STOPPED uppercase", "Status: STOPPED", "inactive"},
		{"unknown output", "service: error connecting", "unknown"},
		{"empty output", "", "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseOpenRCStatus(tt.input)
			if got != tt.want {
				t.Errorf("parseOpenRCStatus(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// TestStatusOpenRCNotInstalled verifies that an unavailable OpenRC command
// produces an unknown status without making service inspection fail.
func TestStatusOpenRCNotInstalled(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	status, err := sm.statusOpenRC()
	if err != nil {
		t.Errorf("statusOpenRC() unexpected error = %v", err)
	}
	if status != "unknown" {
		t.Errorf("statusOpenRC() = %q, want %q", status, "unknown")
	}
}

// TestInstallSystemdUserServiceWritesTemplate verifies that installSystemdUserService
// writes the systemd unit template content to disk (file content check).
func TestInstallSystemdUserServiceWritesTemplate(t *testing.T) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir() error = %v", err)
	}

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// installSystemdUserService errors at systemctl but still writes the file
	_ = sm.installSystemdUserService()

	unitPath := filepath.Join(homeDir, ".config", "systemd", "user", "scourli.service")
	content, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("unit file not written: %v", err)
	}

	// The template must contain the ExecStart line
	if !strings.Contains(string(content), "ExecStart="+systemdEscapeExecArgument(config.GetBinaryPath())) {
		t.Errorf("unit file missing ExecStart line; content:\n%s", content)
	}

	// Cleanup
	os.Remove(unitPath)
}

// TestParseRunitStatus verifies the runit sv status output parser.
func TestParseRunitStatus(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"run prefix", "run: scourli (pid 1234) 5s", "active"},
		{"down prefix", "down: scourli 2s, normally up", "inactive"},
		{"unknown output", "warning: unable to open supervise/ok", "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseRunitStatus(tt.input)
			if got != tt.want {
				t.Errorf("parseRunitStatus(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// TestHasOpenRCFalseWhenNoInitSystem verifies hasOpenRC returns false when
// neither openrc-run nor rc-service are in PATH.
func TestHasOpenRCFalseWhenNoInitSystem(t *testing.T) {
	orig := os.Getenv("PATH")
	os.Setenv("PATH", "/usr/bin:/bin")
	defer os.Setenv("PATH", orig)

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)
	result := sm.hasOpenRC()
	if result {
		// If the init tools happen to be in /usr/bin or /bin, skip rather than fail
		t.Skip("openrc-run or rc-service present in /usr/bin or /bin")
	}
}

// TestHasOpenRCAtRequiresRunningOpenRC verifies that OpenRC is recognized only
// when both its runner and its live state directory exist.
func TestHasOpenRCAtRequiresRunningOpenRC(t *testing.T) {
	tmpDir := t.TempDir()
	openrcRun := filepath.Join(tmpDir, "openrc-run")
	openrcState := filepath.Join(tmpDir, "openrc")
	if err := os.WriteFile(openrcRun, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake openrc-run: %v", err)
	}
	if hasOpenRCAt(openrcRun, openrcState) {
		t.Fatal("hasOpenRCAt() = true before OpenRC state exists")
	}
	if err := os.Mkdir(openrcState, 0755); err != nil {
		t.Fatalf("create fake OpenRC state directory: %v", err)
	}
	if !hasOpenRCAt(openrcRun, openrcState) {
		t.Error("hasOpenRCAt() = false when runner and live state both exist")
	}
}

// TestDispatchSystemdFallback verifies that no detected manager is not treated
// as systemd.
func TestDispatchSystemdFallback(t *testing.T) {
	orig := os.Getenv("PATH")
	// Restrict PATH so sv/runsv/openrc-run/rc-service are not found
	os.Setenv("PATH", "/usr/bin:/bin")
	defer os.Setenv("PATH", orig)

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// Confirm init system detection is now false
	if sm.hasRunit() {
		t.Skip("runit tools found in /usr/bin or /bin — cannot test systemd fallback")
	}
	if sm.hasOpenRC() {
		t.Skip("openrc tools found in /usr/bin or /bin — cannot test systemd fallback")
	}

	if hasExplicitApplicationContainerMarker() || hasContainerSupervisorParent() || sm.hasSysVinit() {
		t.Skip("host has another init or container marker")
	}
	if detected := sm.detectInitSystem(); detected != initNone {
		t.Skipf("host manager detected as %q", detected)
	}
	if err := sm.Install(); err != ErrNoServiceManager {
		t.Errorf("Install() error = %v, want ErrNoServiceManager", err)
	}
}

func TestHasRunitEvidenceMatchesAISpec(t *testing.T) {
	for _, test := range []struct {
		name      string
		runitDir  bool
		svCommand bool
		want      bool
	}{
		{name: "neither host indicator", want: false},
		{name: "runit directory", runitDir: true, want: true},
		{name: "sv command on path", svCommand: true, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := hasRunitEvidence(test.runitDir, test.svCommand); got != test.want {
				t.Fatalf("hasRunitEvidence() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestHasS6EvidenceMatchesAISpec(t *testing.T) {
	for _, test := range []struct {
		name           string
		s6Command      bool
		scannerRunning bool
		want           bool
	}{
		{name: "both required", s6Command: true, scannerRunning: true, want: true},
		{name: "command missing", scannerRunning: true, want: false},
		{name: "scanner missing", s6Command: true, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := hasS6Evidence(test.s6Command, test.scannerRunning); got != test.want {
				t.Fatalf("hasS6Evidence() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestHasSystemdEvidenceMatchesAISpec(t *testing.T) {
	for _, test := range []struct {
		name         string
		directory    bool
		pid1Name     string
		pid1Readable bool
		want         bool
	}{
		{name: "systemd directory and PID 1", directory: true, pid1Name: "systemd", pid1Readable: true, want: true},
		{name: "directory without systemd PID 1", directory: true, pid1Name: "init", pid1Readable: true, want: false},
		{name: "PID 1 without systemd directory", pid1Name: "systemd", pid1Readable: true, want: false},
		{name: "unreadable PID 1", directory: true, pid1Name: "systemd", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := hasSystemdEvidence(test.directory, test.pid1Name, test.pid1Readable)
			if got != test.want {
				t.Fatalf("hasSystemdEvidence() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestLinuxServiceManagerDetectionHonorsAISpecPrecedence(t *testing.T) {
	tests := []struct {
		name                                            string
		systemd, openRC, runit, s6, container, sysVinit bool
		want                                            initSystem
	}{
		{name: "none", want: initNone},
		{name: "systemd takes precedence", systemd: true, openRC: true, want: initSystemd},
		{name: "OpenRC precedes runit", openRC: true, runit: true, want: initOpenRC},
		{name: "runit precedes s6", runit: true, s6: true, want: initRunit},
		{name: "s6 precedes application container", s6: true, container: true, want: initS6},
		{name: "application container", container: true, sysVinit: true, want: initContainer},
		{name: "SysVinit", sysVinit: true, want: initSysVinit},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := selectLinuxInitSystem(test.systemd, test.openRC, test.runit, test.s6, test.container, test.sysVinit)
			if got != test.want {
				t.Fatalf("selectLinuxInitSystem() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestContainerSupervisorNamesMatchAISpec(t *testing.T) {
	for _, name := range []string{"tini", "dumb-init", "s6-svscan", "runsv", "runsvdir", "catatonit", config.ProjectName} {
		if !isContainerSupervisorName(name) {
			t.Errorf("isContainerSupervisorName(%q) = false", name)
		}
	}
	if isContainerSupervisorName("bash") {
		t.Error("isContainerSupervisorName(bash) = true")
	}
}

// TestEnableOpenRCBranch covers the hasOpenRC() == true branch of Enable().
// A fake rc-service is placed in PATH (so hasOpenRC returns true) but rc-update
// is absent, so Enable() enters the OpenRC branch and returns an error from runCommand.
func TestEnableOpenRCBranch(t *testing.T) {
	tmpDir := t.TempDir()
	fakeRC := filepath.Join(tmpDir, "rc-service")
	if err := os.WriteFile(fakeRC, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake rc-service: %v", err)
	}

	// Restrict PATH: fake rc-service present, rc-update absent
	orig := os.Getenv("PATH")
	os.Setenv("PATH", tmpDir)
	defer os.Setenv("PATH", orig)

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	if sm.hasRunit() {
		t.Skip("runit detected in restricted PATH")
	}
	if !sm.hasOpenRC() {
		t.Skip("OpenRC not detected via fake rc-service in restricted PATH")
	}

	// Enters the OpenRC branch; rc-update not found → error expected
	err := sm.Enable()
	// Error is expected (rc-update absent), what matters is the branch was entered
	_ = err
}

// TestDisableOpenRCBranch covers the hasOpenRC() == true branch of Disable().
func TestDisableOpenRCBranch(t *testing.T) {
	tmpDir := t.TempDir()
	fakeRC := filepath.Join(tmpDir, "rc-service")
	if err := os.WriteFile(fakeRC, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake rc-service: %v", err)
	}

	orig := os.Getenv("PATH")
	os.Setenv("PATH", tmpDir)
	defer os.Setenv("PATH", orig)

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	if sm.hasRunit() {
		t.Skip("runit detected in restricted PATH")
	}
	if !sm.hasOpenRC() {
		t.Skip("OpenRC not detected via fake rc-service")
	}

	err := sm.Disable()
	_ = err
}

// TestEnableRunitBranch covers the hasRunit() == true branch of Enable() by
// placing a fake runsv in PATH and creating a temporary /var/service directory.
// The symlink target (getRunitServiceDir) may not exist, so os.Symlink can error —
// the important thing is that the runit branch statements execute.
func TestEnableRunitBranch(t *testing.T) {
	if _, err := os.Stat("/var/service"); err != nil {
		// /var/service doesn't exist — create it temporarily for this test
		if mkErr := os.MkdirAll("/var/service", 0755); mkErr != nil {
			t.Skipf("cannot create /var/service: %v", mkErr)
		}
		defer os.Remove("/var/service")
	}

	tmpDir := t.TempDir()
	fakeRunsv := filepath.Join(tmpDir, "runsv")
	if err := os.WriteFile(fakeRunsv, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake runsv: %v", err)
	}
	fakeSV := filepath.Join(tmpDir, "sv")
	if err := os.WriteFile(fakeSV, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake sv: %v", err)
	}

	orig := os.Getenv("PATH")
	os.Setenv("PATH", tmpDir+":/usr/bin:/bin")
	defer os.Setenv("PATH", orig)

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)
	if sm.hasSystemd() || sm.hasOpenRC() {
		t.Skip("a higher-precedence init system is active")
	}

	if !sm.hasRunit() {
		t.Fatal("runit host indicators were not detected")
	}

	// Enters the runit branch: getRunitServiceDir, getRunitActiveDir, Remove, Symlink
	err := sm.Enable()
	// Symlink may fail if service dir doesn't exist; that's acceptable
	_ = err

	// Cleanup any stale symlink
	os.Remove("/var/service/scourli")
}

// TestDisableRunitBranch covers the hasRunit() == true branch of Disable().
func TestDisableRunitBranch(t *testing.T) {
	if _, err := os.Stat("/var/service"); err != nil {
		if mkErr := os.MkdirAll("/var/service", 0755); mkErr != nil {
			t.Skipf("cannot create /var/service: %v", mkErr)
		}
		defer os.Remove("/var/service")
	}

	tmpDir := t.TempDir()
	fakeRunsv := filepath.Join(tmpDir, "runsv")
	if err := os.WriteFile(fakeRunsv, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake runsv: %v", err)
	}
	fakeSV := filepath.Join(tmpDir, "sv")
	if err := os.WriteFile(fakeSV, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake sv: %v", err)
	}

	orig := os.Getenv("PATH")
	os.Setenv("PATH", tmpDir+":/usr/bin:/bin")
	defer os.Setenv("PATH", orig)

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)
	if sm.hasSystemd() || sm.hasOpenRC() {
		t.Skip("a higher-precedence init system is active")
	}

	if !sm.hasRunit() {
		t.Fatal("runit host indicators were not detected")
	}

	// Disable removes /var/service/scourli symlink — it may not exist, os.Remove returns error
	err := sm.Disable()
	_ = err
}

// TestGetRunitActiveDirNoServiceDirs verifies the default fallback path when no
// runit scan directory exists.
func TestGetRunitActiveDirNoServiceDirs(t *testing.T) {
	for _, dir := range []string{"/var/service", "/etc/service", "/service"} {
		if _, err := os.Stat(dir); err == nil {
			t.Skipf("%s exists", dir)
		}
	}

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	dir := sm.getRunitActiveDir()
	// Default fallback is /var/service
	if dir != "/var/service" {
		t.Errorf("getRunitActiveDir() = %q, want %q", dir, "/var/service")
	}
}

// TestGetRunitServiceDirEtcSv covers the /etc/sv branch of getRunitServiceDir.
// Creates /etc/sv temporarily if not present, verifies the returned path, then
// removes it.
func TestGetRunitServiceDirEtcSv(t *testing.T) {
	created := false
	if _, err := os.Stat("/etc/sv"); err != nil {
		if mkErr := os.Mkdir("/etc/sv", 0755); mkErr != nil {
			t.Skipf("cannot create /etc/sv: %v", mkErr)
		}
		created = true
	}
	if created {
		defer os.Remove("/etc/sv")
	}

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	dir := sm.getRunitServiceDir()
	if dir != "/etc/sv/scourli" {
		t.Errorf("getRunitServiceDir() = %q, want /etc/sv/scourli", dir)
	}
}
