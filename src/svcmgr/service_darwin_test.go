//go:build darwin

package svcmgr

import (
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestServiceManagerGetLaunchdPath(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	path := sm.getLaunchdPath()
	// Per AI.md PART 24: macOS plist uses reverse DNS format: io.github.apimgr.scourli
	if path != "/Library/LaunchDaemons/io.github.apimgr.scourli.plist" {
		t.Errorf("getLaunchdPath() = %q, want %q", path, "/Library/LaunchDaemons/io.github.apimgr.scourli.plist")
	}
}

func TestLaunchdTemplate(t *testing.T) {
	if launchdTemplate == "" {
		t.Fatal("launchdTemplate is empty")
	}

	required := []string{
		"<?xml",
		"<plist",
		"{{.Label}}",
		"{{.Binary}}",
		"RunAtLoad",
		"KeepAlive",
	}

	for _, req := range required {
		if !contains(launchdTemplate, req) {
			t.Errorf("launchdTemplate missing required element: %q", req)
		}
	}
}

func TestPopulateLaunchdLogPaths(t *testing.T) {
	plist := populateLaunchdLogPaths(launchdTemplate, "/Library/Logs/scourli")
	if strings.Contains(plist, "{stdout_path}") || strings.Contains(plist, "{stderr_path}") {
		t.Fatal("launchd plist retained an unresolved log path")
	}
	for _, path := range []string{
		"/Library/Logs/scourli/stdout.log",
		"/Library/Logs/scourli/stderr.log",
	} {
		if !strings.Contains(plist, path) {
			t.Errorf("launchd plist missing log path %q", path)
		}
	}
}

func TestLaunchdUserAgentTemplateUsesUserLogPaths(t *testing.T) {
	if !contains(launchdUserAgentTemplate, "{stdout_path}") || !contains(launchdUserAgentTemplate, "{stderr_path}") {
		t.Fatal("LaunchAgent template must use configured user log paths")
	}
	if contains(launchdUserAgentTemplate, "/tmp/") {
		t.Fatal("LaunchAgent template must not write logs under /tmp")
	}
	if got := escapePlistText(`/Users/ops/Library/Logs/a&b/scourli`); got != `/Users/ops/Library/Logs/a&amp;b/scourli` {
		t.Errorf("escapePlistText() = %q", got)
	}
}

func TestLaunchdUserArgs(t *testing.T) {
	path := "/Users/ops/Library/LaunchAgents/io.github.apimgr.scourli.plist"
	tests := []struct {
		action string
		want   []string
	}{
		{action: "start", want: []string{"load", "-w", path}},
		{action: "stop", want: []string{"unload", path}},
		{action: "enable", want: []string{"load", "-w", path}},
		{action: "disable", want: []string{"unload", "-w", path}},
	}
	for _, tt := range tests {
		got := launchdUserArgs(tt.action, path)
		if strings.Join(got, " ") != strings.Join(tt.want, " ") {
			t.Errorf("launchdUserArgs(%q) = %#v, want %#v", tt.action, got, tt.want)
		}
	}
}

func TestLaunchdEnabledState(t *testing.T) {
	if enabled, known := launchdEnabledState(`"io.github.apimgr.scourli" => enabled`, launchdLabel()); !known || !enabled {
		t.Fatalf("launchdEnabledState(enabled) = %v, %v, want true, true", enabled, known)
	}
	if enabled, known := launchdEnabledState(`"io.github.apimgr.scourli" => disabled`, launchdLabel()); !known || enabled {
		t.Fatalf("launchdEnabledState(disabled) = %v, %v, want false, true", enabled, known)
	}
	if _, known := launchdEnabledState(`"io.github.other" => enabled`, launchdLabel()); known {
		t.Fatal("launchdEnabledState must not infer state from another label")
	}
}

func TestLaunchdJobNotLoaded(t *testing.T) {
	if !launchdJobNotLoaded("Could not find service \"io.github.apimgr.scourli\"") {
		t.Fatal("expected explicit absent launchd job response")
	}
	if launchdJobNotLoaded("Operation not permitted") {
		t.Fatal("permission failure must remain unknown")
	}
}

func TestServiceManagerStatusLaunchd(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	status, err := sm.statusLaunchd()
	_ = status
	_ = err
}

func TestServiceManagerInstallLaunchdError(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	err := sm.installLaunchd()
	_ = err
}

func TestServiceManagerUninstallLaunchd(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	err := sm.uninstallLaunchd()
	_ = err
}
