// Package cmd implements CLI commands for the search client
// Per AI.md PART 32: Shell completion support
package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/scourli/src/common/i18n"
)

func shellText(key string) string {
	return i18n.T(cliLanguage(), "client_cli.shell."+key)
}

func shellTextf(key string, args ...interface{}) string {
	return i18n.Tf(cliLanguage(), "client_cli.shell."+key, args...)
}

// shellCmd is the "shell" subcommand handling completions and init scripts.
var shellCmd = newShellCommand()

// newShellCommand constructs the shell subcommand. It dispatches to its own
// "completions" and "init" sub-actions based on the first positional argument,
// preserving the previous cobra command tree behavior.
func newShellCommand() *command {
	return &command{
		Use:   "shell [completions|init] [SHELL]",
		Short: "Shell integration commands",
		Long:  `Shell integration for completions and init scripts.`,
		run: func(args []string) error {
			if len(args) == 0 {
				printShellHelp()
				return nil
			}
			action := args[0]
			shell := detectShell()
			if len(args) > 1 {
				shell = args[1]
			}
			switch action {
			case "completions":
				return printCompletions(shell)
			case "init":
				return printInit(shell)
			case "--help", "-h", "help":
				printShellHelp()
				return nil
			default:
				return fmt.Errorf("%s", shellTextf("unknown_action", "action", action))
			}
		},
	}
}

func init() {
	rootCmd.addCommand("shell", shellCmd)
}

// printShellHelp prints usage for the shell subcommand.
func printShellHelp() {
	fmt.Println(shellText("help_heading"))
	fmt.Println("")
	fmt.Println("  completions [SHELL]  " + shellText("help_completions"))
	fmt.Println("  init [SHELL]         " + shellText("help_init"))
	fmt.Println("")
	fmt.Println(shellText("supported_shells"))
	fmt.Println("")
	fmt.Println(shellText("examples"))
	fmt.Printf("  %s --shell completions bash > ~/.local/share/bash-completion/completions/%s\n", getBinaryName(), getBinaryName())
	fmt.Printf("  eval \"$(%s --shell init)\"\n", getBinaryName())
}

// detectShell auto-detects shell from $SHELL environment variable
// Per AI.md PART 32 line 43135-43141
func detectShell() string {
	shellPath := os.Getenv("SHELL")
	if shellPath == "" {
		// Default fallback
		return "bash"
	}
	// Handle both Unix forward slash and Windows backslash separators
	base := filepath.Base(shellPath)
	if idx := strings.LastIndex(base, "\\"); idx >= 0 {
		base = base[idx+1:]
	}
	return strings.TrimSuffix(strings.ToLower(base), ".exe")
}

// printCompletions generates and prints a shell completion script.
// The scripts are hand-written (replacing cobra's generators) and cover the
// subcommands and flags exposed by the CLI.
// Per AI.md PART 32 line 43143-43159
func printCompletions(shell string) error {
	binaryName := getBinaryName()

	switch shell {
	case "bash":
		fmt.Print(bashCompletion(binaryName))
		return nil
	case "zsh":
		fmt.Print(zshCompletion(binaryName))
		return nil
	case "fish":
		fmt.Print(fishCompletion(binaryName))
		return nil
	case "powershell", "pwsh":
		fmt.Print(powershellCompletion(binaryName))
		return nil
	case "sh", "dash", "ksh":
		return fmt.Errorf("%w: %s", ErrNoProgrammableCompletion, shellTextf("no_programmable_completion", "shell", shell))
	default:
		return fmt.Errorf("%s", shellTextf("unsupported_shell", "shell", shell))
	}
}

// completionFlags lists the flags offered for completion (without leading --).
var completionFlags = []string{
	"config", "server", "token", "token-file", "user", "output",
	"color", "shell", "lang", "timeout", "debug", "page", "limit",
	"maintenance", "update", "help", "version",
}

// completionSubcommands lists the subcommands offered for completion.
var completionSubcommands = []string{"alerts", "answer", "autocomplete", "bangs", "categories", "engines", "health", "info", "instant", "metrics", "preferences", "search", "shell", "widget", "widgets"}

// bashCompletion returns a hand-written bash completion script.
func bashCompletion(bin string) string {
	flags := ""
	for _, f := range completionFlags {
		flags += "--" + f + " "
	}
	subs := strings.Join(completionSubcommands, " ")
	script := fmt.Sprintf(`@@BASH_HEADER@@
_%[1]s_completions() {
    local cur prev
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    local subcommands="%[2]s"
    local flags="%[3]s"
    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "$flags" -- "$cur") )
        return 0
    fi
    if [[ "$prev" == "--output" ]]; then
        COMPREPLY=( $(compgen -W "json table plain" -- "$cur") )
        return 0
    fi
    if [[ "$prev" == "--color" ]]; then
        COMPREPLY=( $(compgen -W "auto yes no" -- "$cur") )
        return 0
    fi
    if [[ "$prev" == "--update" ]]; then
        COMPREPLY=( $(compgen -W "check yes" -- "$cur") )
        return 0
    fi
    if [[ "$prev" == "--shell" ]]; then
        COMPREPLY=( $(compgen -W "completions init --help" -- "$cur") )
        return 0
    fi
    if [[ "${COMP_WORDS[COMP_CWORD-2]}" == "--shell" && ( "$prev" == "completions" || "$prev" == "init" ) ]]; then
        COMPREPLY=( $(compgen -W "bash zsh fish sh dash ksh powershell pwsh" -- "$cur") )
        return 0
    fi
    COMPREPLY=( $(compgen -W "$subcommands $flags" -- "$cur") )
    return 0
}
complete -F _%[1]s_completions %[1]s
`, bin, subs, strings.TrimSpace(flags))
	return strings.ReplaceAll(script, "@@BASH_HEADER@@", shellTextf("bash_header", "binary", bin))
}

// zshCompletion returns a hand-written zsh completion script.
func zshCompletion(bin string) string {
	flags := ""
	for _, f := range completionFlags {
		if f == "update" {
			continue
		}
		flags += "'--" + f + "' "
	}
	subs := strings.Join(completionSubcommands, " ")
	script := fmt.Sprintf(`#compdef %[1]s
@@ZSH_HEADER@@
_%[1]s() {
    local -a subcommands flags
    subcommands=(%[2]s)
    flags=(%[3]s)
    _arguments \
        '1: :->cmds' \
		'--update[@@UPDATE_DESC@@]:@@ACTION_LABEL@@:(check yes)' \
		'--shell[@@SHELL_DESC@@]:@@ACTION_LABEL@@:(completions init --help)' \
        '*: :->args'
    case $state in
        cmds)
            _describe '@@COMMAND_LABEL@@' subcommands
            compadd -- $flags
            ;;
        *)
            compadd -- $flags
            ;;
    esac
}
compdef _%[1]s %[1]s
`, bin, subs, strings.TrimSpace(flags))
	return strings.NewReplacer(
		"@@ZSH_HEADER@@", shellTextf("zsh_header", "binary", bin),
		"@@UPDATE_DESC@@", escapeZshCompletionText(shellText("update_action")),
		"@@ACTION_LABEL@@", escapeZshCompletionText(shellText("action_label")),
		"@@SHELL_DESC@@", escapeZshCompletionText(shellText("shell_integration")),
		"@@COMMAND_LABEL@@", escapeZshCompletionText(shellText("command_label")),
	).Replace(script)
}

func escapeZshCompletionText(value string) string {
	value = strings.NewReplacer(`\`, `\\`, `]`, `\]`, `:`, `\:`).Replace(value)
	return strings.ReplaceAll(value, `'`, `'\''`)
}

// fishCompletion returns a hand-written fish completion script.
func fishCompletion(bin string) string {
	var b strings.Builder
	fmt.Fprintln(&b, shellTextf("fish_header", "binary", bin))
	for _, s := range completionSubcommands {
		fmt.Fprintf(&b, "complete -c %s -f -n '__fish_use_subcommand' -a '%s'\n", bin, s)
	}
	for _, f := range completionFlags {
		fmt.Fprintf(&b, "complete -c %s -l %s\n", bin, f)
	}
	fmt.Fprintf(&b, "complete -c %s -n '__fish_seen_argument --update' -a 'check yes'\n", bin)
	fmt.Fprintf(&b, "complete -c %s -n '__fish_seen_argument --shell' -a 'completions init --help'\n", bin)
	return b.String()
}

// powershellCompletion returns a hand-written PowerShell completion script.
func powershellCompletion(bin string) string {
	items := append([]string{}, completionSubcommands...)
	for _, f := range completionFlags {
		items = append(items, "--"+f)
	}
	var quoted []string
	for _, it := range items {
		quoted = append(quoted, "'"+it+"'")
	}
	return fmt.Sprintf(`%[1]s
Register-ArgumentCompleter -Native -CommandName %[2]s -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $items = @(%[3]s)
    if ($commandAst.ToString() -match '--update\s+\S*$') {
        $items = @('check', 'yes')
    } elseif ($commandAst.ToString() -match '--shell\s+\S*$') {
        $items = @('completions', 'init', '--help')
    }
    $items | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
        [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
    }
}
`, shellTextf("powershell_header", "binary", bin), bin, strings.Join(quoted, ", "))
}

// printInit generates shell init command for eval
// Per AI.md PART 32 line 43161-43176
func printInit(shell string) error {
	binaryName := getBinaryName()

	switch shell {
	case "bash":
		fmt.Printf("source <(%s --shell completions bash)\n", binaryName)
	case "zsh":
		fmt.Printf("source <(%s --shell completions zsh)\n", binaryName)
	case "fish":
		fmt.Printf("%s --shell completions fish | source\n", binaryName)
	case "sh", "dash", "ksh":
		fmt.Println(shellTextf("init_noop", "binary", binaryName, "shell", shell))
	case "powershell", "pwsh":
		fmt.Printf("Invoke-Expression (& %s --shell completions powershell)\n", binaryName)
	default:
		return fmt.Errorf("%s", shellTextf("unsupported_shell", "shell", shell))
	}
	return nil
}

// HandleShellFlag processes the --shell flag when used as a flag instead of a
// subcommand. Called from main() before the main parse to support the
// "--shell completions|init" pattern per PART 8.
// Returns (true, nil) on success, (true, err) on failure, (false, nil) when not handled.
// The caller in main() is responsible for calling os.Exit based on the returned values.
func HandleShellFlag(args []string) (bool, error) {
	if len(args) < 2 {
		return false, nil
	}

	// Check for --shell flag pattern
	for i, arg := range args {
		if arg == "--shell" && i+1 < len(args) {
			subCmd := args[i+1]
			shell := ""
			if i+2 < len(args) && !strings.HasPrefix(args[i+2], "-") {
				shell = args[i+2]
			} else {
				shell = detectShell()
			}

			switch subCmd {
			case "completions":
				return true, printCompletions(shell)
			case "init":
				return true, printInit(shell)
			case "--help":
				printShellHelp()
				return true, nil
			default:
				return true, fmt.Errorf("%s", shellTextf("unknown_action", "action", subCmd))
			}
		}
	}
	return false, nil
}
