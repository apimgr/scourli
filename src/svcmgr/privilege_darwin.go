//go:build darwin

package svcmgr

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/config"
)

// GetServiceUser returns the canonical service account name.
// Per AI.md PART 23, the account name is the frozen internal name on every OS.
func GetServiceUser(serviceName string) string {
	return serviceName
}

// GetServiceGroup returns the canonical service group name.
func GetServiceGroup(serviceName string) string {
	return serviceName
}

// FindAvailableSystemID finds an available UID/GID in the macOS safe range (200–399).
// Per AI.md PART 24: macOS uses dscl and a separate ID range from Linux/BSD.
func FindAvailableSystemID() (int, error) {
	return findAvailableMacOSSystemID()
}

// CreateSystemUser creates a macOS service account.
// Per AI.md PART 24: System user creation logic.
func CreateSystemUser(name string) (*SystemUser, error) {
	created, err := createMacOSServiceAccount(name)
	if err != nil {
		return nil, err
	}
	if created.Created {
		if err := markSystemUserOwned(name); err != nil {
			return nil, err
		}
	}
	return created, nil
}

// findAvailableMacOSSystemID finds an available ID in the macOS safe range.
// Per AI.md PART 24: macOS safe range is 200–399.
func findAvailableMacOSSystemID() (int, error) {
	usedIDs := make(map[int]bool)

	for id := range reservedSystemIDs {
		usedIDs[id] = true
	}

	usersOutput, err := exec.Command("dscl", ".", "-list", "/Users", "UniqueID").Output()
	if err != nil {
		return 0, fmt.Errorf("list macOS user IDs: %w", err)
	}
	groupsOutput, err := exec.Command("dscl", ".", "-list", "/Groups", "PrimaryGroupID").Output()
	if err != nil {
		return 0, fmt.Errorf("list macOS group IDs: %w", err)
	}
	for id := range parseMacOSAccountIDs(string(usersOutput), string(groupsOutput)) {
		usedIDs[id] = true
	}

	// Scan descending to prefer higher IDs.
	// Per AI.md PART 23: highest available safe ID selected first.
	for id := 399; id >= 200; id-- {
		if !usedIDs[id] {
			return id, nil
		}
	}
	return 0, fmt.Errorf("no available system ID in range 200-399")
}

func parseMacOSAccountIDs(usersOutput, groupsOutput string) map[int]bool {
	ids := make(map[int]bool)
	for _, listing := range []string{usersOutput, groupsOutput} {
		for _, line := range strings.Split(listing, "\n") {
			parts := strings.Fields(line)
			if len(parts) < 2 {
				continue
			}
			id, err := strconv.Atoi(parts[len(parts)-1])
			if err == nil {
				ids[id] = true
			}
		}
	}
	return ids
}

// createMacOSServiceAccount creates a macOS service account via dscl.
// Per AI.md PART 23: the account uses the frozen internal name and is hidden from login.
func createMacOSServiceAccount(name string) (*SystemUser, error) {
	svcName := name
	if account, err := user.Lookup(svcName); err == nil {
		attributes, err := exec.Command("dscl", ".", "-read", "/Users/"+svcName, "UniqueID", "PrimaryGroupID", "UserShell").Output()
		if err != nil {
			return nil, fmt.Errorf("existing account %q conflicts with the required service account: could not verify its UID, primary GID, or shell: %w", svcName, err)
		}
		uid, gid, shell, err := parseMacOSServiceAccountAttributes(string(attributes))
		if err != nil {
			return nil, fmt.Errorf("existing account %q conflicts with the required service account: %w", svcName, err)
		}
		return validateMacOSExistingServiceAccount(svcName, uid, gid, account.HomeDir, shell)
	} else if _, unknown := err.(user.UnknownUserError); !unknown {
		return nil, fmt.Errorf("existing account %q conflicts with the required service account: could not verify account identity: %w", svcName, err)
	}

	homeDir := config.GetDataDir()
	if homeDir == "" {
		return nil, fmt.Errorf("data directory is unavailable for the macOS service account home")
	}
	if err := os.MkdirAll(homeDir, 0755); err != nil {
		return nil, fmt.Errorf("create macOS service account home %s: %w", homeDir, err)
	}

	id, err := FindAvailableSystemID()
	if err != nil {
		return nil, fmt.Errorf("failed to find available ID: %w", err)
	}

	cmds := [][]string{
		{"dscl", ".", "-create", "/Groups/" + svcName},
		{"dscl", ".", "-create", "/Groups/" + svcName, "PrimaryGroupID", strconv.Itoa(id)},
		{"dscl", ".", "-create", "/Groups/" + svcName, "Password", "*"},
	}
	for _, args := range cmds {
		cmd := exec.Command(args[0], args[1:]...)
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("failed to create group: %w", err)
		}
	}

	cmds = [][]string{
		{"dscl", ".", "-create", "/Users/" + svcName},
		{"dscl", ".", "-create", "/Users/" + svcName, "UniqueID", strconv.Itoa(id)},
		{"dscl", ".", "-create", "/Users/" + svcName, "PrimaryGroupID", strconv.Itoa(id)},
		{"dscl", ".", "-create", "/Users/" + svcName, "UserShell", "/usr/bin/false"},
		{"dscl", ".", "-create", "/Users/" + svcName, "NFSHomeDirectory", homeDir},
		{"dscl", ".", "-create", "/Users/" + svcName, "RealName", name + " service account"},
		{"dscl", ".", "-create", "/Users/" + svcName, "IsHidden", "1"},
	}
	for _, args := range cmds {
		cmd := exec.Command(args[0], args[1:]...)
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("failed to create user: %w", err)
		}
	}

	return &SystemUser{
		Name:    svcName,
		UID:     id,
		GID:     id,
		Home:    homeDir,
		Shell:   "/usr/bin/false",
		Created: true,
	}, nil
}

func parseMacOSServiceAccountAttributes(output string) (uid, gid int, shell string, err error) {
	values := make(map[string]string, 3)
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if ok {
			values[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	uid, uidErr := strconv.Atoi(values["UniqueID"])
	gid, gidErr := strconv.Atoi(values["PrimaryGroupID"])
	shell = values["UserShell"]
	if uidErr != nil || gidErr != nil || shell == "" {
		return 0, 0, "", fmt.Errorf("could not parse account UID, primary GID, or shell")
	}
	return uid, gid, shell, nil
}

func validateMacOSExistingServiceAccount(name string, uid, gid int, home, shell string) (*SystemUser, error) {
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

// DeleteSystemUser removes the macOS service account and group created by the
// server. Per AI.md PART 23 uninstall: dscl . -delete entries are the inverse
// of the dscl . -create commands.
func DeleteSystemUser(name string) error {
	if !systemUserOwned(name) {
		return nil
	}
	var lastErr error
	for _, args := range macOSAccountDeleteCommands(name) {
		cmd := exec.Command(args[0], args[1:]...)
		if err := cmd.Run(); err != nil {
			lastErr = fmt.Errorf("%s %s: %w", args[0], strings.Join(args[1:], " "), err)
		}
	}
	if lastErr != nil && UserExists(name) {
		return lastErr
	}
	return clearSystemUserOwnership(name)
}

func macOSAccountDeleteCommands(name string) [][]string {
	return [][]string{
		{"dscl", ".", "-delete", "/Users/" + name},
		{"dscl", ".", "-delete", "/Groups/" + name},
	}
}
