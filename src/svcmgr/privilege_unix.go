//go:build !windows

package svcmgr

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/term"
)

// dropPrivilegesUnix drops privileges using setgid/setuid syscalls
// Per AI.md PART 8: Step 8g - drop privileges to the dedicated service user.
// Order matters: setgroups, setgid, then setuid
func dropPrivilegesUnix(uid, gid int) error {
	// Clear supplementary groups first
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return fmt.Errorf("failed to set supplementary groups: %w", err)
	}

	// Set GID before UID (can't change GID after dropping root)
	if err := syscall.Setgid(gid); err != nil {
		return fmt.Errorf("failed to setgid(%d): %w", gid, err)
	}

	// Set UID last
	if err := syscall.Setuid(uid); err != nil {
		return fmt.Errorf("failed to setuid(%d): %w", uid, err)
	}

	return nil
}

// isElevated returns true when the process effective UID is 0 (root).
// Per AI.md PART 7: platform-independent privilege check (Unix variant).
func isElevated() bool {
	return os.Geteuid() == 0
}

// canEscalate reports whether a detected privilege method is actually usable.
// A su executable alone never counts because the operator's root-password
// knowledge cannot be detected.
func canEscalate() bool {
	return len(detectedPrivilegeEscalationMethods()) != 0
}

// execElevated tries every detected method in platform order, then tries su
// only as an interactive last resort after a detected method was available.
func execElevated() error {
	return reExecCurrentProcessWithPrivileges()
}

func reExecCurrentProcessWithPrivileges() error {
	return reExecCurrentProcessWithPrivilegesArgs(os.Args[1:])
}

func reExecCurrentProcessWithPrivilegesArgs(args []string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to resolve executable path: %w", err)
	}
	command := append([]string{self}, args...)
	return runDetectedEscalation(command)
}

// detectPrivilegeEscalationMethod returns the first method that passed the
// availability checks required by AI.md PART 23.
func detectPrivilegeEscalationMethod() string {
	methods := detectedPrivilegeEscalationMethods()
	if len(methods) == 0 {
		return "none"
	}
	return methods[0]
}

func detectedPrivilegeEscalationMethods() []string {
	if os.Geteuid() == 0 {
		return nil
	}
	return availablePrivilegeEscalationMethods(
		escalationMethodOrder(),
		hasPrivilegedGroupMembership(),
		hasGraphicalSession(),
		exec.LookPath,
		func(name string, args ...string) bool {
			return exec.Command(name, args...).Run() == nil
		},
	)
}

func availablePrivilegeEscalationMethods(order []string, privilegedGroup, graphical bool, lookPath func(string) (string, error), commandSucceeds func(string, ...string) bool) []string {
	var methods []string
	for _, method := range order {
		if method == "su" {
			continue
		}
		if method == "sudo" && privilegedGroup {
			methods = append(methods, method)
			continue
		}
		if _, err := lookPath(method); err != nil {
			continue
		}
		switch method {
		case "sudo":
			if commandSucceeds("sudo", "-n", "true") {
				methods = append(methods, method)
			}
		case "doas":
			if commandSucceeds("doas", "-n", "true") || commandSucceeds("doas", "-C", "/etc/doas.conf", "true") {
				methods = append(methods, method)
			}
		case "pkexec", "osascript":
			if graphical {
				methods = append(methods, method)
			}
		}
	}
	return methods
}

func hasGraphicalSession() bool {
	if runtime.GOOS == "darwin" {
		output, err := exec.Command("launchctl", "managername").Output()
		return err == nil && macOSGraphicalSession(string(output), os.Getenv("SSH_TTY"))
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func macOSGraphicalSession(managerName, sshTTY string) bool {
	return strings.TrimSpace(managerName) == "Aqua" && sshTTY == ""
}

func runDetectedEscalation(args []string) error {
	methods := detectedPrivilegeEscalationMethods()
	if len(methods) == 0 {
		return fmt.Errorf("no privilege escalation method available")
	}
	return tryEscalationMethods(methods, args, term.IsTerminal(int(os.Stdin.Fd())), runEscalationMethod)
}

func tryEscalationMethods(methods, args []string, terminal bool, run func(string, []string) error) error {
	var failures []error
	for _, method := range methods {
		if err := run(method, args); err == nil {
			return nil
		} else {
			failures = append(failures, fmt.Errorf("%s: %w", method, err))
		}
	}
	if terminal {
		if err := run("su", args); err == nil {
			return nil
		} else {
			failures = append(failures, fmt.Errorf("su: %w", err))
		}
	}
	return fmt.Errorf("all detected privilege escalation methods failed: %w", errors.Join(failures...))
}

func runEscalationMethod(method string, args []string) error {
	var cmd *exec.Cmd
	switch method {
	case "sudo", "doas", "pkexec":
		cmd = exec.Command(method, args...)
	case "su":
		cmd = exec.Command("su", "-c", shellCommandLine(args))
	case "osascript":
		cmd = exec.Command("osascript", "-e", appleScriptCommand(args))
	default:
		return fmt.Errorf("unsupported privilege escalation method %q", method)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func escalationMethodOrder() []string {
	return escalationMethodOrderFor(runtime.GOOS)
}

func escalationMethodOrderFor(goos string) []string {
	switch goos {
	case "darwin":
		return []string{"sudo", "osascript"}
	case "freebsd", "openbsd", "netbsd", "dragonfly":
		return []string{"doas", "sudo"}
	default:
		return []string{"sudo", "doas", "pkexec"}
	}
}

func hasPrivilegedGroupMembership() bool {
	current, err := user.Current()
	if err != nil {
		return false
	}
	gids, err := current.GroupIds()
	if err != nil {
		return false
	}
	privilegedGroups := map[string]bool{"wheel": true, "sudo": true, "admin": true}
	for _, gid := range gids {
		group, err := user.LookupGroupId(gid)
		if err == nil && privilegedGroups[group.Name] {
			return true
		}
	}
	return false
}

func shellCommandLine(args []string) string {
	return shellQuoteArgs(args)
}

// DropPrivileges drops from root to the specified user.
// Per AI.md PART 8: Step 8g - drop privileges to the dedicated service user.
func DropPrivileges(userName string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	u, err := user.Lookup(userName)
	if err != nil {
		return fmt.Errorf("failed to lookup user %s: %w", userName, err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return fmt.Errorf("invalid UID for user %s: %w", userName, err)
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return fmt.Errorf("invalid GID for user %s: %w", userName, err)
	}
	return dropPrivilegesUnix(uid, gid)
}

// VerifyPrivilegesDropped verifies that privileges have been dropped.
// Per AI.md PART 8: Step 8h - Verify privilege drop succeeded.
func VerifyPrivilegesDropped() error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("privilege drop failed: still running as root (euid=0)")
	}
	return nil
}

// CanEscalate checks if the current user can escalate privileges.
// Per AI.md PART 23: Smart escalation flow — only prompt if user actually can escalate.
func CanEscalate() bool {
	return canEscalate()
}

// ExecElevated re-executes the given binary path with the provided args under sudo/doas.
// Per AI.md PART 23: Re-exec with escalation tool when user confirms escalation.
func ExecElevated(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("no command supplied for privilege escalation")
	}
	if isElevated() {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	return runDetectedEscalation(args)
}
