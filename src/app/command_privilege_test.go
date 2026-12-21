package app

import (
	"reflect"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/svcmgr"
)

func TestNeedsUnprivilegedCLI(t *testing.T) {
	tests := []struct {
		name    string
		options config.ProcessOptions
		want    bool
	}{
		{name: "update check", options: config.ProcessOptions{Update: "check"}, want: true},
		{name: "update branch", options: config.ProcessOptions{Update: "branch"}, want: true},
		{name: "update install", options: config.ProcessOptions{Update: "yes"}},
		{name: "maintenance backup", options: config.ProcessOptions{Maintenance: "backup"}, want: true},
		{name: "maintenance update check", options: config.ProcessOptions{Maintenance: "update", RawArgs: []string{"--maintenance", "update", "check"}}, want: true},
		{name: "maintenance update branch", options: config.ProcessOptions{Maintenance: "update", RawArgs: []string{"--maintenance", "update", "branch", "beta"}}, want: true},
		{name: "maintenance update install", options: config.ProcessOptions{Maintenance: "update", RawArgs: []string{"--maintenance", "update"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := needsUnprivilegedCLI(test.options); got != test.want {
				t.Fatalf("needsUnprivilegedCLI() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestRunRootCommandPrivilegeSetupOrder(t *testing.T) {
	var calls []string
	add := func(name string) func() error {
		return func() error {
			calls = append(calls, name)
			return nil
		}
	}
	err := runRootCommandPrivilegeSetup(rootCommandPrivilegeHooks{
		createServiceUser: func() (*svcmgr.SystemUser, error) {
			calls = append(calls, "account")
			return &svcmgr.SystemUser{Name: "scourli"}, nil
		},
		ensureSystemDirs:  add("system-directories"),
		ensureRuntimeDirs: add("runtime-directories"),
		setDirectoryOwner: add("directory-ownership"),
		setServiceHome:    add("service-home"),
		dropPrivileges: func(userName string) error {
			calls = append(calls, "drop:"+userName)
			return nil
		},
		verifyPrivileges: add("verify"),
	})
	if err != nil {
		t.Fatalf("runRootCommandPrivilegeSetup() error = %v", err)
	}
	want := []string{"account", "system-directories", "runtime-directories", "directory-ownership", "service-home", "drop:scourli", "verify"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("setup order = %v, want %v", calls, want)
	}
}

func TestRunRootCommandPrivilegeSetupSkipsSystemDirectoriesInContainer(t *testing.T) {
	var calls []string
	add := func(name string) func() error {
		return func() error {
			calls = append(calls, name)
			return nil
		}
	}
	err := runRootCommandPrivilegeSetup(rootCommandPrivilegeHooks{
		containerMode: true,
		createServiceUser: func() (*svcmgr.SystemUser, error) {
			calls = append(calls, "account")
			return &svcmgr.SystemUser{Name: "scourli"}, nil
		},
		ensureRuntimeDirs: add("runtime-directories"),
		setDirectoryOwner: add("directory-ownership"),
		setServiceHome:    add("service-home"),
		dropPrivileges: func(string) error {
			calls = append(calls, "drop")
			return nil
		},
		verifyPrivileges: add("verify"),
	})
	if err != nil {
		t.Fatalf("runRootCommandPrivilegeSetup() error = %v", err)
	}
	want := []string{"account", "runtime-directories", "directory-ownership", "service-home", "drop", "verify"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("container setup order = %v, want %v", calls, want)
	}
}
