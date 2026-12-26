// Package setup implements the first-run configuration wizard for the client.
// Per AI.md PART 32: the CLI must be usable immediately after install; when no
// server is configured the wizard collects the minimum settings and writes
// cli.yml with 0600 permissions.
package setup

import (
	"bufio"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/apimgr/scourli/src/client/api"
	"github.com/apimgr/scourli/src/client/clicfg"
	"github.com/apimgr/scourli/src/client/gui"
	"github.com/apimgr/scourli/src/client/surface"
	"github.com/apimgr/scourli/src/common/display"
)

// ErrNoTerminal is returned when the wizard is required but the process has no
// interactive terminal to prompt on (headless mode is an error per PART 32).
var ErrNoTerminal error = noTerminalError{}

type noTerminalError struct{}

func (noTerminalError) Error() string {
	return surface.Text("client.setup.no_terminal")
}

// SetupMode names the interface the wizard runs in.
type SetupMode string

const (
	// SetupModeTUI is the terminal wizard, used on SSH/Mosh sessions and local TTYs.
	SetupModeTUI SetupMode = "tui"
	// SetupModeGUI is the graphical wizard, only reachable in gui-tagged builds.
	SetupModeGUI SetupMode = "gui"
	// SetupModeNone means no interactive interface is available.
	SetupModeNone SetupMode = "none"
)

// SelectSetupMode picks the wizard interface for the current environment.
// Per AI.md PART 32: remote sessions always use the TUI even when a display is
// advertised, a local display prefers the GUI, and a bare TTY uses the TUI.
func SelectSetupMode(env display.DisplayEnv) SetupMode {
	if env.IsSSH || env.IsMosh {
		return SetupModeTUI
	}
	if env.HasDisplay {
		return SetupModeGUI
	}
	if env.IsTerminal {
		return SetupModeTUI
	}
	return SetupModeNone
}

// IsConfigured reports whether a server address is already known.
func IsConfigured() bool {
	return strings.TrimSpace(clicfg.GetString("server.primary")) != ""
}

// EnsureConfigured runs the setup wizard when no server is configured.
// It is a no-op once a server address is present.
func EnsureConfigured() error {
	if IsConfigured() {
		return nil
	}
	return RunSetupWizard()
}

// RunSetupWizard prompts for the client settings and persists them to cli.yml.
func RunSetupWizard() error {
	env := display.DetectDisplayEnv()
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		if !hasInteractiveTerminal() {
			return ErrNoTerminal
		}
		return runWizard(os.Stdin, os.Stdout)
	}
	override := strings.ToLower(strings.TrimSpace(clicfg.GetString("display.mode")))
	if override == "gui" {
		if !env.HasDisplay || env.IsSSH || env.IsMosh || !gui.IsGUIAvailable() {
			return fmt.Errorf("%s", surface.Text("client.setup.gui_requires_local_display"))
		}
		return gui.Configure()
	}
	if override == "tui" {
		if !hasInteractiveTerminal() {
			return fmt.Errorf("%s", surface.Text("client.setup.tui_requires_terminal"))
		}
		if !clicfg.GetBool("tui.enabled") {
			return fmt.Errorf("%s", surface.Text("client.setup.tui_disabled"))
		}
		return runSetupInterface()
	}
	if override != "" && override != "auto" && override != "tui" {
		return fmt.Errorf("%s", surface.Textf("client.setup.invalid_display_mode", "mode", override))
	}
	switch SelectSetupMode(env) {
	case SetupModeGUI:
		if gui.IsGUIAvailable() {
			return gui.Configure()
		}
		if !hasInteractiveTerminal() {
			return ErrNoTerminal
		}
	case SetupModeNone:
		return ErrNoTerminal
	}
	if !hasInteractiveTerminal() {
		return ErrNoTerminal
	}
	return runSetupInterface()
}

func runSetupInterface() error {
	columns, _, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil {
		columns = 0
	}
	if needsInlineWizard(os.Getenv("TERM"), columns) {
		return runWizard(os.Stdin, os.Stdout)
	}
	return runTUIWizard()
}

func hasInteractiveTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

func needsInlineWizard(termName string, columns int) bool {
	return termName == "dumb" || columns < 40
}

// runWizard drives the prompt loop against explicit streams so the flow is
// testable without a controlling terminal.
func runWizard(in io.Reader, out io.Writer) error {
	reader := bufio.NewReader(in)

	if _, err := fmt.Fprintln(out, surface.Text("client.setup.wizard_title")); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, surface.Text("client.setup.wizard_intro")); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out); err != nil {
		return err
	}

	serverAddr, err := promptServer(reader, out)
	if err != nil {
		return err
	}
	tokenVal, err := promptSecret(in, out)
	if err != nil {
		return err
	}
	saveConfig, err := promptChoice(reader, out, surface.Text("client.setup.save_config_prompt"), "yes", []string{"yes", "no"})
	if err != nil {
		return err
	}
	setDefault, err := promptChoice(reader, out, surface.Text("client.setup.default_server_prompt"), "no", []string{"yes", "no"})
	if err != nil {
		return err
	}
	for {
		probe := newSetupAPIClient(serverAddr, tokenVal, 10)
		if discovery, err := probe.VerifyProjectServer(); err == nil {
			if tokenVal != "" {
				kind, authErr := probe.CheckAuth()
				if authErr != nil {
					if _, writeErr := fmt.Fprintln(out, surface.Textf("client.setup.auth_failed", "error", authErr)); writeErr != nil {
						return writeErr
					}
					retry, promptErr := promptChoice(reader, out, surface.Text("client.setup.retry_server_token"), "yes", []string{"yes", "no"})
					if promptErr != nil {
						return promptErr
					}
					if retry == "no" {
						return fmt.Errorf("%s", surface.Text("client.setup.invalid_token_cancelled"))
					}
					serverAddr, err = promptServer(reader, out)
					if err != nil {
						return err
					}
					tokenVal, err = promptSecret(in, out)
					if err != nil {
						return err
					}
					continue
				}
				if _, writeErr := fmt.Fprintln(out, surface.Textf("client.setup.auth_valid", "token_type", kind)); writeErr != nil {
					return writeErr
				}
			}
			if _, writeErr := fmt.Fprintln(out, surface.Textf("client.setup.server_version", "version", discovery.Version)); writeErr != nil {
				return writeErr
			}
			break
		} else {
			if _, err := fmt.Fprintln(out, surface.Textf("client.setup.connection_failed", "error", err)); err != nil {
				return err
			}
			retry, promptErr := promptChoice(reader, out, surface.Text("client.setup.retry_server"), "yes", []string{"yes", "no"})
			if promptErr != nil {
				return promptErr
			}
			if retry == "no" {
				return fmt.Errorf("%s", surface.Text("client.setup.server_unreachable_cancelled"))
			}
			serverAddr, err = promptServer(reader, out)
			if err != nil {
				return err
			}
			tokenVal, err = promptSecret(in, out)
			if err != nil {
				return err
			}
		}
	}
	if err := clicfg.SaveServerConfiguration(serverAddr, tokenVal, saveConfig == "yes", setDefault == "yes"); err != nil {
		return fmt.Errorf("%s: %w", surface.Text("client.setup.persist_failed"), err)
	}
	if saveConfig == "yes" {
		configPath, err := clicfg.ConfigFilePath()
		if err != nil {
			return fmt.Errorf("%s: %w", surface.Text("client.setup.resolve_config_failed"), err)
		}
		_, err = fmt.Fprint(out, "\n"+surface.Textf("client.setup.config_saved", "path", configPath)+"\n")
		return err
	}
	_, err = fmt.Fprintln(out, "\n"+surface.Text("client.setup.config_not_saved"))
	return err
}

func newSetupAPIClient(serverAddr, token string, timeout int) *api.Client {
	retries, delay := clicfg.RetryPolicy()
	return api.NewClientWithRetry(serverAddr, token, timeout, retries, delay)
}

func promptSecret(in io.Reader, out io.Writer) (string, error) {
	if _, err := fmt.Fprint(out, surface.Text("client.setup.token_prompt"), ": "); err != nil {
		return "", err
	}
	if file, ok := in.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		value, err := term.ReadPassword(int(file.Fd()))
		_, writeErr := fmt.Fprintln(out)
		if err != nil {
			return "", err
		}
		if writeErr != nil {
			return "", writeErr
		}
		return strings.TrimSpace(string(value)), nil
	}
	reader := bufio.NewReader(in)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		if err == io.EOF {
			return "", ErrNoTerminal
		}
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// promptServer asks for the server URL until a syntactically valid one is given.
func promptServer(reader *bufio.Reader, out io.Writer) (string, error) {
	for {
		answer, err := prompt(reader, out, surface.Text("client.setup.server_url_prompt"), "")
		if err != nil {
			return "", err
		}
		if answer == "" {
			if _, err := fmt.Fprintln(out, surface.Text("client.setup.server_url_required")); err != nil {
				return "", err
			}
			continue
		}
		if !strings.Contains(answer, "://") {
			answer = "https://" + answer
		}
		parsed, perr := url.Parse(answer)
		if perr != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			if _, err := fmt.Fprintln(out, surface.Text("client.setup.invalid_url_retry")); err != nil {
				return "", err
			}
			continue
		}
		return strings.TrimRight(answer, "/"), nil
	}
}

// promptChoice asks a question restricted to a set of allowed answers.
func promptChoice(reader *bufio.Reader, out io.Writer, question, def string, allowed []string) (string, error) {
	label := surface.Textf("client.setup.choice_label", "question", question, "choices", strings.Join(allowed, "/"))
	for {
		answer, err := prompt(reader, out, label, def)
		if err != nil {
			return "", err
		}
		answer = strings.ToLower(answer)
		switch answer {
		case "y":
			answer = "yes"
		case "n":
			answer = "no"
		}
		for _, a := range allowed {
			if answer == a {
				return answer, nil
			}
		}
		if _, err := fmt.Fprintln(out, surface.Textf("client.setup.choose_one", "choices", strings.Join(allowed, ", "))); err != nil {
			return "", err
		}
	}
}

// prompt reads one line, returning def when the answer is empty.
func prompt(reader *bufio.Reader, out io.Writer, question, def string) (string, error) {
	if def != "" {
		if _, err := fmt.Fprint(out, surface.Textf("client.setup.prompt_default", "question", question, "default", def)); err != nil {
			return "", err
		}
	} else {
		if _, err := fmt.Fprint(out, surface.Textf("client.setup.prompt", "question", question)); err != nil {
			return "", err
		}
	}
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		if err == io.EOF {
			return "", ErrNoTerminal
		}
		return "", err
	}
	answer := strings.TrimSpace(line)
	if answer == "" {
		return def, nil
	}
	return answer, nil
}
