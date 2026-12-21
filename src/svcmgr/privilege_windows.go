//go:build windows

package svcmgr

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/term"

	"github.com/apimgr/scourli/src/common/i18n"
)

// dropPrivilegesUnix is a no-op on Windows
// Windows uses different security model (impersonation, service accounts)
func dropPrivilegesUnix(uid, gid int) error {
	return nil
}

// isElevated returns true when the process runs with administrator privileges.
// Per AI.md PART 7: platform-independent privilege check (Windows variant).
func isElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// canEscalate returns true only when an unelevated process has an interactive
// Windows desktop where the UAC prompt can be shown.
func canEscalate() bool {
	return canRequestWindowsElevation(isElevated(), hasInteractiveDesktop(), hasInteractiveConsole())
}

func canRequestWindowsElevation(elevated, desktop, console bool) bool {
	return !elevated && (desktop || console)
}

func hasInteractiveDesktop() bool {
	session := strings.TrimSpace(os.Getenv("SESSIONNAME"))
	return session != "" && !strings.EqualFold(session, "Services")
}

func hasInteractiveConsole() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && !strings.EqualFold(strings.TrimSpace(os.Getenv("SESSIONNAME")), "Services")
}

// execElevated re-executes the current binary with UAC elevation via ShellExecute.
// Per AI.md PART 7: re-exec self via ShellExecute runas — never call sudo directly in business logic.
func execElevated() error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to resolve executable path: %w", err)
	}
	return execElevatedCommand(self, os.Args[1:], hasInteractiveDesktop(), os.Stdin, os.Stdout, os.Stderr)
}

func execElevatedCommand(executable string, args []string, desktop bool, stdin *os.File, stdout, stderr *os.File) error {
	if desktop {
		workingDirectory, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("resolve working directory for UAC: %w", err)
		}
		return windows.ShellExecute(
			0,
			windows.StringToUTF16Ptr("runas"),
			windows.StringToUTF16Ptr(executable),
			windows.StringToUTF16Ptr(escapeWindowsArguments(args)),
			windows.StringToUTF16Ptr(workingDirectory),
			windows.SW_NORMAL,
		)
	}
	if !term.IsTerminal(int(stdin.Fd())) {
		return fmt.Errorf("Windows runas fallback requires an interactive console")
	}

	fmt.Print(i18n.TDefault("service.runas_account_prompt"))
	var account string
	if _, err := fmt.Fscanln(stdin, &account); err != nil {
		return fmt.Errorf("read Windows runas account: %w", err)
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return fmt.Errorf("Windows runas account cannot be empty")
	}

	command := escapeWindowsArguments(append([]string{executable}, args...))
	cmd := exec.Command("runas", "/user:"+account, command)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	return cmd.Run()
}

func escapeWindowsArguments(args []string) string {
	escaped := make([]string, len(args))
	for index, arg := range args {
		escaped[index] = windows.EscapeArg(arg)
	}
	return strings.Join(escaped, " ")
}

func reExecCurrentProcessWithPrivileges() error {
	return reExecCurrentProcessWithPrivilegesArgs(os.Args[1:])
}

func reExecCurrentProcessWithPrivilegesArgs(args []string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to resolve executable path: %w", err)
	}
	return execElevatedCommand(self, args, hasInteractiveDesktop(), os.Stdin, os.Stdout, os.Stderr)
}

// detectPrivilegeEscalationMethod returns "runas" on Windows (UAC elevation).
// Per AI.md PART 24: Windows uses ShellExecute runas for UAC.
func detectPrivilegeEscalationMethod() string {
	if canEscalate() {
		return "runas"
	}
	return "none"
}

// DropPrivileges is a no-op on Windows (different security model).
// Per AI.md PART 8: Windows uses service accounts, not setuid/setgid.
func DropPrivileges(userName string) error {
	return nil
}

// VerifyPrivilegesDropped is a no-op on Windows.
// Per AI.md PART 8: Windows does not use Unix privilege drop model.
func VerifyPrivilegesDropped() error {
	return nil
}

// GetServiceUser returns the NT Virtual Service Account name for the given service.
// Per AI.md PART 24: Windows uses NT SERVICE\<name> virtual accounts.
func GetServiceUser(serviceName string) string {
	return "NT SERVICE\\" + serviceName
}

// GetServiceGroup returns an empty string on Windows (no group concept for virtual accounts).
// Per AI.md PART 24: Windows virtual service accounts have no separate group.
func GetServiceGroup(serviceName string) string {
	return ""
}

// FindAvailableSystemID returns 0 on Windows — virtual service accounts have no
// traditional UID/GID. Per AI.md PART 24: Windows uses NT SERVICE\ virtual accounts.
func FindAvailableSystemID() (int, error) {
	return 0, nil
}

// CreateSystemUser creates a Windows virtual service account wrapper.
// Per AI.md PART 24: No actual OS-level user is created on Windows.
func CreateSystemUser(name string) (*SystemUser, error) {
	return createWindowsVirtualServiceAccount(name)
}

// DeleteSystemUser is a no-op on Windows. Virtual service accounts
// (NT SERVICE\<name>) are removed automatically when the service is deleted.
// Per AI.md PART 23 uninstall: no inverse account command is required.
func DeleteSystemUser(name string) error {
	return nil
}

// CanEscalate checks if the current process can request UAC elevation.
// Per AI.md PART 23: Smart escalation flow — only prompt if user actually can escalate.
func CanEscalate() bool {
	return canEscalate()
}

// ExecElevated re-executes the given args with UAC elevation via PowerShell ShellExecute.
// Per AI.md PART 23: Re-exec with escalation when user confirms.
func ExecElevated(args []string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to resolve executable path: %w", err)
	}
	argsStr := strings.Join(args, " ")
	cmd := exec.Command("powershell", "-Command",
		fmt.Sprintf("Start-Process -FilePath '%s' -ArgumentList '%s' -Verb RunAs -Wait",
			self, strings.ReplaceAll(argsStr, "'", "''")))
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
