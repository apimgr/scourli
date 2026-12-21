//go:build linux

package svcmgr

import (
	"errors"
	"strings"
	"testing"
)

func TestLinuxCreateAccountTools(t *testing.T) {
	tests := []struct {
		name      string
		tools     map[string]string
		wantGroup string
		wantUser  string
		wantErr   bool
	}{
		{name: "shadow tools", tools: map[string]string{"groupadd": "/usr/sbin/groupadd", "useradd": "/usr/sbin/useradd"}, wantGroup: "/usr/sbin/groupadd", wantUser: "/usr/sbin/useradd"},
		{name: "busybox tools", tools: map[string]string{"addgroup": "/bin/addgroup", "adduser": "/bin/adduser"}, wantGroup: "/bin/addgroup", wantUser: "/bin/adduser"},
		{name: "unsupported", tools: map[string]string{}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			group, user, err := linuxCreateAccountTools(func(command string) (string, error) {
				if path, ok := test.tools[command]; ok {
					return path, nil
				}
				return "", errors.New("not found")
			})
			if (err != nil) != test.wantErr {
				t.Fatalf("linuxCreateAccountTools() error = %v, wantErr %v", err, test.wantErr)
			}
			if group != test.wantGroup || user != test.wantUser {
				t.Fatalf("linuxCreateAccountTools() = (%q, %q), want (%q, %q)", group, user, test.wantGroup, test.wantUser)
			}
		})
	}
}

func TestLinuxDeleteAccountTools(t *testing.T) {
	tests := []struct {
		name      string
		tools     map[string]string
		wantUser  string
		wantGroup string
		wantErr   bool
	}{
		{name: "shadow tools", tools: map[string]string{"userdel": "/usr/sbin/userdel", "groupdel": "/usr/sbin/groupdel"}, wantUser: "/usr/sbin/userdel", wantGroup: "/usr/sbin/groupdel"},
		{name: "busybox tools", tools: map[string]string{"deluser": "/bin/deluser", "delgroup": "/bin/delgroup"}, wantUser: "/bin/deluser", wantGroup: "/bin/delgroup"},
		{name: "unsupported", tools: map[string]string{}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			user, group, err := linuxDeleteAccountTools(func(command string) (string, error) {
				if path, ok := test.tools[command]; ok {
					return path, nil
				}
				return "", errors.New("not found")
			})
			if (err != nil) != test.wantErr {
				t.Fatalf("linuxDeleteAccountTools() error = %v, wantErr %v", err, test.wantErr)
			}
			if user != test.wantUser || group != test.wantGroup {
				t.Fatalf("linuxDeleteAccountTools() = (%q, %q), want (%q, %q)", user, group, test.wantUser, test.wantGroup)
			}
		})
	}
}

func TestValidateLinuxExistingServiceAccount(t *testing.T) {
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
			account, err := validateLinuxExistingServiceAccount("scourli", test.uid, test.gid, "/var/lib/scourli", test.shell)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateLinuxExistingServiceAccount() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && account.Shell != test.shell {
				t.Fatalf("existing shell = %q, want exact shell %q", account.Shell, test.shell)
			}
		})
	}
}

func TestCreateLinuxSystemUserRejectsRootAccount(t *testing.T) {
	if _, err := createLinuxSystemUser("root"); err == nil || !strings.Contains(err.Error(), `account "root"`) {
		t.Fatalf("createLinuxSystemUser(root) error = %v, want named service-account conflict", err)
	}
}
