//go:build freebsd || openbsd || netbsd

package svcmgr

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestCreateBSDSystemAccountCreatesGroupBeforeUser(t *testing.T) {
	var calls [][]string
	account, err := createBSDSystemAccount("scourli", 812, "/custom/data/scourli", func(args ...string) error {
		calls = append(calls, append([]string(nil), args...))
		return nil
	})
	if err != nil {
		t.Fatalf("createBSDSystemAccount() error = %v", err)
	}
	want := [][]string{
		{"groupadd", "-n", "scourli", "-g", "812"},
		{"useradd", "-n", "scourli", "-u", "812", "-g", "812", "-d", "/custom/data/scourli", "-s", "/usr/sbin/nologin", "-c", "scourli service account"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("pw calls = %#v, want %#v", calls, want)
	}
	if account.UID != 812 || account.GID != 812 || account.Home != "/custom/data/scourli" || !account.Created {
		t.Fatalf("created account = %#v, want matching ID and resolved data directory", account)
	}
}

func TestCreateBSDSystemAccountRemovesGroupWhenUserCreationFails(t *testing.T) {
	userErr := errors.New("user creation failed")
	var calls [][]string
	account, err := createBSDSystemAccount("scourli", 812, "/data/scourli", func(args ...string) error {
		calls = append(calls, append([]string(nil), args...))
		if args[0] == "useradd" {
			return userErr
		}
		return nil
	})
	if account != nil || !errors.Is(err, userErr) {
		t.Fatalf("createBSDSystemAccount() = (%#v, %v), want nil account and user creation error", account, err)
	}
	want := [][]string{
		{"groupadd", "-n", "scourli", "-g", "812"},
		{"useradd", "-n", "scourli", "-u", "812", "-g", "812", "-d", "/data/scourli", "-s", "/usr/sbin/nologin", "-c", "scourli service account"},
		{"groupdel", "scourli"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("pw calls = %#v, want %#v", calls, want)
	}
}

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
