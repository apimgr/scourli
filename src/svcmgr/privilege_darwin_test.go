//go:build darwin

package svcmgr

import (
	"reflect"
	"testing"
)

func TestDarwinServiceAccountUsesInternalName(t *testing.T) {
	const internalName = "scourli"
	if got := GetServiceUser(internalName); got != internalName {
		t.Fatalf("GetServiceUser(%q) = %q, want the exact internal name", internalName, got)
	}
	if got := GetServiceGroup(internalName); got != internalName {
		t.Fatalf("GetServiceGroup(%q) = %q, want the exact internal name", internalName, got)
	}
}

// Test findAvailableMacOSSystemID directly
func TestFindAvailableMacOSSystemID(t *testing.T) {
	id, err := findAvailableMacOSSystemID()
	if err != nil {
		t.Logf("findAvailableMacOSSystemID() error = %v (may be expected)", err)
		return
	}

	// ID should be in valid range (200-399)
	if id < 200 || id >= 400 {
		t.Errorf("ID %d not in range 200-399", id)
	}
}

func TestParseMacOSAccountIDsIncludesUserAndGroupIDs(t *testing.T) {
	got := parseMacOSAccountIDs("system-account 398\nscourli 397\n", "system-account 396\nscourli 395\n")
	want := map[int]bool{395: true, 396: true, 397: true, 398: true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseMacOSAccountIDs() = %#v, want %#v", got, want)
	}
}

func TestParseMacOSServiceAccountAttributes(t *testing.T) {
	uid, gid, shell, err := parseMacOSServiceAccountAttributes("UniqueID: 300\nPrimaryGroupID: 300\nUserShell: /usr/bin/false\n")
	if err != nil {
		t.Fatalf("parseMacOSServiceAccountAttributes() error = %v", err)
	}
	if uid != 300 || gid != 300 || shell != "/usr/bin/false" {
		t.Fatalf("parsed account = (%d, %d, %q), want (300, 300, /usr/bin/false)", uid, gid, shell)
	}
	if _, _, _, err := parseMacOSServiceAccountAttributes("UniqueID: 300\n"); err == nil {
		t.Fatal("parseMacOSServiceAccountAttributes() accepted incomplete account data")
	}
}

func TestValidateMacOSExistingServiceAccount(t *testing.T) {
	tests := []struct {
		name    string
		uid     int
		gid     int
		shell   string
		wantErr bool
	}{
		{name: "safe system account", uid: 300, gid: 300, shell: "/usr/bin/false"},
		{name: "root uid", uid: 0, gid: 10, shell: "/usr/bin/false", wantErr: true},
		{name: "root gid", uid: 10, gid: 0, shell: "/usr/bin/false", wantErr: true},
		{name: "human uid", uid: 1000, gid: 1000, shell: "/usr/bin/false", wantErr: true},
		{name: "login shell", uid: 300, gid: 300, shell: "/bin/sh", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			account, err := validateMacOSExistingServiceAccount("scourli", test.uid, test.gid, "/var/lib/scourli", test.shell)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateMacOSExistingServiceAccount() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && account.Shell != test.shell {
				t.Fatalf("existing shell = %q, want exact shell %q", account.Shell, test.shell)
			}
		})
	}
}

func TestMacOSAccountDeleteCommandsUseCanonicalName(t *testing.T) {
	got := macOSAccountDeleteCommands("scourli")
	want := [][]string{
		{"dscl", ".", "-delete", "/Users/scourli"},
		{"dscl", ".", "-delete", "/Groups/scourli"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("macOSAccountDeleteCommands() = %#v, want %#v", got, want)
	}
}
