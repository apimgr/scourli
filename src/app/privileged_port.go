package app

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/svcmgr"
)

func privilegedPortPromptRequired(port int, elevated, escalationAvailable, interactive bool) bool {
	return port > 0 && port < 1024 && !elevated && escalationAvailable && interactive
}

func portPromptAccepted(response string, readErr error) bool {
	if readErr != nil {
		return false
	}
	accepted, err := config.ParseBool(response, true)
	return err == nil && accepted
}

func readBooleanConfirmation(reader *bufio.Reader, output io.Writer, prompt string, defaultValue bool) (bool, error) {
	for {
		if _, err := fmt.Fprint(output, prompt); err != nil {
			return false, err
		}
		answer, readErr := reader.ReadString('\n')
		accepted, parseErr := config.ParseBool(answer, defaultValue)
		if parseErr == nil {
			return accepted, nil
		}
		if readErr != nil {
			return false, readErr
		}
	}
}

func maybeEscalateForPrivilegedPort() error {
	if config.IsPrivileged() || config.IsRunningInContainer() {
		return nil
	}
	cfg, err := earlyPortConfig()
	if err != nil {
		return nil
	}
	port := privilegedPort(cfg.Server.Port, cfg.Server.HTTPSPort)
	if !privilegedPortPromptRequired(
		port,
		false,
		svcmgr.CanEscalate(),
		term.IsTerminal(int(os.Stdin.Fd())),
	) {
		return nil
	}
	prompt := i18n.Tf(serverCLILanguage(), "server_cli.main.privileged_port_prompt", "port", port)
	accepted, err := readBooleanConfirmation(bufio.NewReader(os.Stdin), os.Stdout, prompt, true)
	if err != nil {
		return fmt.Errorf("read privileged port confirmation: %w", err)
	}
	if !accepted {
		return nil
	}
	args := privilegedPortReexecArgs(processArguments(), cfg.Server.Port, cfg.Server.HTTPSPort)
	if err := svcmgr.ReExecWithPrivilegesArgs(args); err != nil {
		return fmt.Errorf("privileged port elevation failed: %w", err)
	}
	return svcmgr.ErrEscalationHandled
}

func privilegedPort(httpPort, httpsPort int) int {
	for _, port := range []int{httpPort, httpsPort} {
		if port > 0 && port < 1024 {
			return port
		}
	}
	return 0
}

func hasPortFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--port" || strings.HasPrefix(arg, "--port=") || arg == "-port" || strings.HasPrefix(arg, "-port=") {
			return true
		}
	}
	return false
}

func privilegedPortReexecArgs(args []string, httpPort, httpsPort int) []string {
	result := append([]string(nil), args...)
	if hasPortFlag(result) {
		return result
	}
	requested := strconv.Itoa(httpPort)
	if httpsPort > 0 {
		requested += "," + strconv.Itoa(httpsPort)
	}
	return append(result, "--port", requested)
}
