//go:build windows

package svcmgr

import (
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestPrepareWindowsServiceDirectoriesCreatesThenGrantsVSAAccess(t *testing.T) {
	var actions []string
	makeDir := func(path string, mode os.FileMode) error {
		actions = append(actions, fmt.Sprintf("mkdir:%s:%o", path, mode.Perm()))
		return nil
	}
	run := func(name string, args ...string) error {
		actions = append(actions, name+":"+fmt.Sprint(args))
		return nil
	}
	paths := []string{`C:\ProgramData\org\scourli\config`, `C:\ProgramData\org\scourli\data`}
	if err := prepareWindowsServiceDirectories(`NT SERVICE\scourli`, paths, makeDir, run); err != nil {
		t.Fatalf("prepareWindowsServiceDirectories() error = %v", err)
	}
	want := []string{
		`mkdir:C:\ProgramData\org\scourli\config:755`,
		`icacls[C:\ProgramData\org\scourli\config /grant NT SERVICE\scourli:(OI)(CI)F /T]`,
		`mkdir:C:\ProgramData\org\scourli\data:755`,
		`icacls[C:\ProgramData\org\scourli\data /grant NT SERVICE\scourli:(OI)(CI)F /T]`,
	}
	if !reflect.DeepEqual(actions, want) {
		t.Fatalf("directory preparation actions = %#v, want %#v", actions, want)
	}
}

func TestServiceManagerStatusWindowsService(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	status, err := sm.statusWindowsService()
	_ = status
	_ = err
}

func TestWindowsServiceAutostartAndStateParsing(t *testing.T) {
	enabled, known := windowsServiceAutostart("START_TYPE : 2   AUTO_START")
	if !known || !enabled {
		t.Fatalf("windowsServiceAutostart(auto) = %v, %v, want true, true", enabled, known)
	}
	enabled, known = windowsServiceAutostart("START_TYPE : 3   DEMAND_START")
	if !known || enabled {
		t.Fatalf("windowsServiceAutostart(demand) = %v, %v, want false, true", enabled, known)
	}
	if got := windowsServiceState("STATE : 4 RUNNING"); got != "running" {
		t.Fatalf("windowsServiceState(running) = %q", got)
	}
	if got := windowsServiceState("STATE : 1 STOPPED"); got != "stopped" {
		t.Fatalf("windowsServiceState(stopped) = %q", got)
	}
	if got := windowsServiceState("STATE : 2 START_PENDING"); got != "unknown" {
		t.Fatalf("windowsServiceState(pending) = %q, want unknown", got)
	}
}

func TestWindowsInstallationMissingDetection(t *testing.T) {
	if !windowsServiceMissing("[SC] OpenService FAILED 1060: The specified service does not exist as an installed service.") {
		t.Fatal("expected explicit missing service error to be recognized")
	}
	if !windowsTaskMissing("ERROR: The system cannot find the file specified.") {
		t.Fatal("expected explicit missing task error to be recognized")
	}
	if windowsServiceMissing("Access is denied") || windowsTaskMissing("Access is denied") {
		t.Fatal("access errors must not be classified as an absent service")
	}
}

func TestServiceManagerInstallWindowsServiceError(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	err := sm.installWindowsService()
	_ = err
}

func TestServiceManagerUninstallWindowsService(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	err := sm.uninstallWindowsService()
	_ = err
}

func TestHasInteractiveDesktop(t *testing.T) {
	tests := []struct {
		name    string
		session string
		want    bool
	}{
		{name: "console session", session: "Console", want: true},
		{name: "remote interactive session", session: "RDP-Tcp#1", want: true},
		{name: "service session", session: "Services", want: false},
		{name: "missing session", session: "", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("SESSIONNAME", test.session)
			if got := hasInteractiveDesktop(); got != test.want {
				t.Fatalf("hasInteractiveDesktop() = %v, want %v", got, test.want)
			}
		})
	}
}
