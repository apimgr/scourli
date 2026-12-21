//go:build freebsd || openbsd || netbsd

package svcmgr

import (
	"strings"
	"testing"
)

func TestValidateBSDExistingServiceAccount(t *testing.T) {
	tests := []struct {
		name    string
		uid     int
		gid     int
		shell   string
		wantErr bool
	}{
		{name: "safe system account", uid: 300, gid: 300, shell: "/usr/sbin/nologin"},
		{name: "root uid", uid: 0, gid: 10, shell: "/usr/sbin/nologin", wantErr: true},
		{name: "root gid", uid: 10, gid: 0, shell: "/usr/sbin/nologin", wantErr: true},
		{name: "human uid", uid: 1000, gid: 1000, shell: "/usr/sbin/nologin", wantErr: true},
		{name: "login shell", uid: 300, gid: 300, shell: "/bin/sh", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			account, err := validateBSDExistingServiceAccount("scourli", test.uid, test.gid, "/var/lib/scourli", test.shell)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateBSDExistingServiceAccount() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && account.Shell != test.shell {
				t.Fatalf("existing shell = %q, want exact shell %q", account.Shell, test.shell)
			}
		})
	}
}

func TestCreateFreeBSDSystemUserRejectsRootAccount(t *testing.T) {
	if _, err := createFreeBSDSystemUser("root"); err == nil || !strings.Contains(err.Error(), `account "root"`) {
		t.Fatalf("createFreeBSDSystemUser(root) error = %v, want named service-account conflict", err)
	}
}
