//go:build freebsd || openbsd || netbsd

package svcmgr

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// GetServiceUser returns the service user name for BSD (matches the service name).
// Per AI.md PART 24: BSD uses bare service name, no prefix.
func GetServiceUser(serviceName string) string {
	return serviceName
}

// GetServiceGroup returns the service group name for BSD (matches the service name).
// Per AI.md PART 24: BSD uses bare service name for the group.
func GetServiceGroup(serviceName string) string {
	return serviceName
}

// FindAvailableSystemID finds an available UID/GID in the safe system range on BSD.
// Per AI.md PART 24: delegates to the shared Unix scanner (range 200–899).
func FindAvailableSystemID() (int, error) {
	return findAvailableUnixSystemID()
}

// CreateSystemUser creates a BSD system user for the service.
// Per AI.md PART 24: System user creation logic.
func CreateSystemUser(name string) (*SystemUser, error) {
	created, err := createFreeBSDSystemUser(name)
	if err != nil || !created.Created {
		return created, err
	}
	if err := markSystemUserOwned(name); err != nil {
		return nil, err
	}
	return created, nil
}

// createFreeBSDSystemUser creates a FreeBSD/BSD system user via pw(8).
func createFreeBSDSystemUser(name string) (*SystemUser, error) {
	if u, err := user.Lookup(name); err == nil {
		uid, uidErr := strconv.Atoi(u.Uid)
		gid, gidErr := strconv.Atoi(u.Gid)
		shell, shellErr := bsdAccountShell(name)
		if uidErr != nil || gidErr != nil || shellErr != nil {
			return nil, fmt.Errorf("existing account %q conflicts with the required service account: could not verify its UID, primary GID, or shell", name)
		}
		return validateBSDExistingServiceAccount(name, uid, gid, u.HomeDir, shell)
	} else if _, unknown := err.(user.UnknownUserError); !unknown {
		return nil, fmt.Errorf("existing account %q conflicts with the required service account: could not verify account identity: %w", name, err)
	}

	id, err := FindAvailableSystemID()
	if err != nil {
		return nil, fmt.Errorf("failed to find available ID: %w", err)
	}

	homeDir, err := serviceAccountHome()
	if err != nil {
		return nil, err
	}
	return createBSDSystemAccount(name, id, homeDir, func(args ...string) error {
		return runCmd("pw", args...)
	})
}

func createBSDSystemAccount(name string, id int, homeDir string, run func(args ...string) error) (*SystemUser, error) {
	idArg := strconv.Itoa(id)
	if err := run("groupadd", "-n", name, "-g", idArg); err != nil {
		return nil, fmt.Errorf("failed to create group: %w", err)
	}
	if err := run("useradd", "-n", name,
		"-u", idArg,
		"-g", idArg,
		"-d", homeDir,
		"-s", "/usr/sbin/nologin",
		"-c", name+" service account"); err != nil {
		userErr := fmt.Errorf("failed to create user: %w", err)
		if cleanupErr := run("groupdel", name); cleanupErr != nil {
			return nil, errors.Join(userErr, fmt.Errorf("failed to remove group after user creation failed: %w", cleanupErr))
		}
		return nil, userErr
	}

	return &SystemUser{
		Name:    name,
		UID:     id,
		GID:     id,
		Home:    homeDir,
		Shell:   "/usr/sbin/nologin",
		Created: true,
	}, nil
}

func bsdAccountShell(name string) (string, error) {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) == 7 && fields[0] == name {
			return fields[6], nil
		}
	}
	return "", fmt.Errorf("account %q is not present in /etc/passwd", name)
}

func validateBSDExistingServiceAccount(name string, uid, gid int, home, shell string) (*SystemUser, error) {
	switch filepath.Clean(shell) {
	case "/sbin/nologin", "/usr/sbin/nologin", "/bin/false", "/usr/bin/false":
	default:
		return nil, fmt.Errorf("existing account %q conflicts with the required service account: UID, primary GID, or login shell is not safe", name)
	}
	if uid < 1 || uid > 999 || gid < 1 || gid > 999 {
		return nil, fmt.Errorf("existing account %q conflicts with the required service account: UID, primary GID, or login shell is not safe", name)
	}
	return &SystemUser{Name: name, UID: uid, GID: gid, Home: home, Shell: shell}, nil
}

// DeleteSystemUser removes the BSD system user and group created by the
// server. Per AI.md PART 23 uninstall: pw userdel/pw groupdel are the inverse
// of the pw useradd creation commands.
func DeleteSystemUser(name string) error {
	if !systemUserOwned(name) {
		return nil
	}
	if err := exec.Command("pw", "userdel", name, "-r").Run(); err != nil {
		if _, lookErr := user.Lookup(name); lookErr != nil {
			if _, grpErr := user.LookupGroup(name); grpErr != nil {
				return nil
			}
		}
		return fmt.Errorf("failed to delete user: %w", err)
	}
	if err := exec.Command("pw", "groupdel", name).Run(); err != nil {
		if _, grpErr := user.LookupGroup(name); grpErr == nil {
			return fmt.Errorf("failed to delete group: %w", err)
		}
	}
	return clearSystemUserOwnership(name)
}
