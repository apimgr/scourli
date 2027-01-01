package app

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/apimgr/scourli/src/backup"
	cachebackend "github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/common/display"
	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/netutil"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/email"
	"github.com/apimgr/scourli/src/mode"
	"github.com/apimgr/scourli/src/server"
	sigsvc "github.com/apimgr/scourli/src/signal"
	"github.com/apimgr/scourli/src/svcmgr"
	"github.com/apimgr/scourli/src/update"

	_ "modernc.org/sqlite"
)

// CLI flags (per AI.md PART 8: SERVER BINARY CLI)
var (
	flagVersion     bool
	flagHelp        bool
	flagStatus      bool
	flagDaemon      bool
	flagDebug       bool
	flagService     string
	flagMaintenance string
	flagUpdate      string
	flagShell       string

	// Required flags per AI.md PART 6 (NON-NEGOTIABLE)
	flagMode              string
	flagData              string
	flagConfig            string
	flagCache             string
	flagLog               string
	flagBackup            string
	flagPID               string
	flagAddress           string
	flagPort              string
	flagBaseURL           string
	flagColor             string
	flagLang              string
	flagBackupIncludeSSL  bool
	flagBackupIncludeData bool
)

// exitFunc is the function used to exit the process.
// Overriding this in tests prevents os.Exit from terminating the test process.
var exitFunc = os.Exit

var statusContainerDetector = config.IsRunningInContainer

func init() {
	// Simple commands
	flag.Var(config.NewBooleanFlag("--version", &flagVersion, false, false), "version", "Show version information")
	flag.Var(config.NewBooleanFlag("--version", &flagVersion, false, false), "v", "Show version information (shorthand)")
	flag.Var(config.NewBooleanFlag("--help", &flagHelp, false, false), "help", "Show help message")
	flag.Var(config.NewBooleanFlag("--help", &flagHelp, false, false), "h", "Show help message (shorthand)")
	flag.Var(config.NewBooleanFlag("--status", &flagStatus, false, false), "status", "Show server status")
	flag.Var(config.NewBooleanFlag("--daemon", &flagDaemon, false, false), "daemon", "Daemonize (detach from terminal)")
	flag.Var(config.NewBooleanFlag("DEBUG", &flagDebug, false, true), "debug", "Enable debug mode (verbose logging, debug endpoints)")

	// Commands with optional arguments
	flag.StringVar(&flagService, "service", "", "Service management: start|stop|restart|reload|--install|--uninstall|--disable|--help")
	flag.StringVar(&flagMaintenance, "maintenance", "", "Maintenance: backup|restore|update|mode|setup|pgp|security|secret|token|data|compliance|scheduler|config|email|tor|--help")
	flag.Var(config.NewBooleanFlag("--include-ssl", &flagBackupIncludeSSL, false, false), "include-ssl", "Include optional SSL files in a maintenance backup")
	flag.Var(config.NewBooleanFlag("--include-data", &flagBackupIncludeData, false, false), "include-data", "Include optional data files in a maintenance backup")
	flag.StringVar(&flagUpdate, "update", "", "Update management: check|yes|branch")
	flag.StringVar(&flagShell, "shell", "", "Shell integration: completions|init|--help")

	// Configuration override flags (NON-NEGOTIABLE per AI.md PART 6)
	flag.StringVar(&flagMode, "mode", "", "Set application mode (production|development|debug)")
	flag.StringVar(&flagData, "data", "", "Set data directory")
	flag.StringVar(&flagConfig, "config", "", "Set config directory")
	flag.StringVar(&flagCache, "cache", "", "Set cache directory")
	flag.StringVar(&flagLog, "log", "", "Set log directory")
	flag.StringVar(&flagBackup, "backup", "", "Set backup directory")
	flag.StringVar(&flagPID, "pid", "", "Set PID file path")
	flag.StringVar(&flagAddress, "address", "", "Set listen address")
	flag.StringVar(&flagPort, "port", "", "Set one port, HTTP,HTTPS / HTTP:HTTPS, or 0:HTTPS")
	flag.StringVar(&flagBaseURL, "baseurl", "", "Set URL path prefix for reverse proxy (default: /)")
	// Per AI.md PART 8: --color {auto|on|off}
	flag.StringVar(&flagColor, "color", "auto", "Set color output mode (auto|on|off)")
	// Per AI.md PART 8: --lang sets language for output (default: auto, from LANG env)
	flag.StringVar(&flagLang, "lang", "", "Set language for output (default: auto)")
}

var (
	processContext     context.Context
	loadedServerConfig *config.ServerConfig
	processRawArgs     []string
)

func Run(ctx context.Context, serverConfig *config.ServerConfig) error {
	if serverConfig == nil {
		return errors.New("application configuration is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	config.SetBuildInfo(serverConfig.Version, serverConfig.CommitID, serverConfig.BuildEpoch, serverConfig.BuildDate, serverConfig.OfficialSite)
	if serverConfig.Process.Mode != "" {
		mode.SetAppMode(serverConfig.Process.Mode)
	} else {
		mode.FromEnv()
	}
	if serverConfig.Process.DebugSet {
		mode.SetDebugEnabled(serverConfig.Process.Debug)
	}
	processContext = ctx
	loadedServerConfig = serverConfig
	options := serverConfig.Process
	if needsUnprivilegedCLI(options) {
		if err := prepareRootCommandPrivileges(); err != nil {
			return fmt.Errorf("prepare unprivileged command: %w", err)
		}
	}
	flagVersion, flagHelp, flagStatus = options.Version, options.Help, options.Status
	flagDaemon, flagDebug = options.Daemon, options.Debug
	flagService, flagMaintenance = options.Service, options.Maintenance
	flagUpdate, flagShell = options.Update, options.Shell
	flagMode, flagData, flagConfig = options.Mode, options.Data, options.ConfigPath
	flagCache, flagLog, flagBackup = options.Cache, options.Log, options.Backup
	flagPID, flagAddress, flagPort = options.PID, options.Address, options.Port
	flagBaseURL, flagColor, flagLang = options.BaseURL, options.Color, options.Lang
	flagBackupIncludeSSL, flagBackupIncludeData = options.BackupIncludeSSL, options.BackupIncludeData
	processRawArgs = append([]string{}, options.RawArgs...)
	runProcess()
	return nil
}

func needsUnprivilegedCLI(options config.ProcessOptions) bool {
	if options.Update == "check" || options.Update == "branch" {
		return true
	}
	if options.Maintenance == "" {
		return false
	}
	if options.Maintenance != "update" {
		return true
	}
	for index, argument := range options.RawArgs {
		if argument == "--maintenance" && index+2 < len(options.RawArgs) && options.RawArgs[index+1] == "update" {
			return options.RawArgs[index+2] != "yes"
		}
	}
	return false
}

type rootCommandPrivilegeHooks struct {
	containerMode     bool
	createServiceUser func() (*svcmgr.SystemUser, error)
	ensureSystemDirs  func() error
	ensureRuntimeDirs func() error
	setDirectoryOwner func() error
	setServiceHome    func() error
	dropPrivileges    func(string) error
	verifyPrivileges  func() error
}

func runRootCommandPrivilegeSetup(hooks rootCommandPrivilegeHooks) error {
	if hooks.createServiceUser == nil || hooks.ensureRuntimeDirs == nil || hooks.setDirectoryOwner == nil || hooks.setServiceHome == nil || hooks.dropPrivileges == nil || hooks.verifyPrivileges == nil {
		return errors.New("root command privilege setup is incomplete")
	}
	serviceUser, err := hooks.createServiceUser()
	if err != nil {
		return fmt.Errorf("create service account: %w", err)
	}
	if serviceUser == nil || serviceUser.Name == "" {
		return errors.New("create service account returned no user")
	}
	if !hooks.containerMode {
		if hooks.ensureSystemDirs == nil {
			return errors.New("system directory setup is unavailable")
		}
		if err := hooks.ensureSystemDirs(); err != nil {
			return fmt.Errorf("create system directories: %w", err)
		}
	}
	if err := hooks.ensureRuntimeDirs(); err != nil {
		return fmt.Errorf("create runtime directories: %w", err)
	}
	if err := hooks.setDirectoryOwner(); err != nil {
		return fmt.Errorf("set runtime directory ownership: %w", err)
	}
	if err := hooks.setServiceHome(); err != nil {
		return fmt.Errorf("set service home: %w", err)
	}
	if err := hooks.dropPrivileges(serviceUser.Name); err != nil {
		return fmt.Errorf("drop privileges: %w", err)
	}
	if err := hooks.verifyPrivileges(); err != nil {
		return fmt.Errorf("verify privilege drop: %w", err)
	}
	return nil
}

func prepareRootCommandPrivileges() error {
	if runtime.GOOS == "windows" || !svcmgr.IsRunningAsRoot() {
		return nil
	}
	containerMode := config.IsRunningInContainer()
	return runRootCommandPrivilegeSetup(rootCommandPrivilegeHooks{
		containerMode: containerMode,
		createServiceUser: func() (*svcmgr.SystemUser, error) {
			return svcmgr.CreateSystemUser(config.InternalName)
		},
		ensureSystemDirs:  func() error { return config.EnsureSystemDirectories(config.InternalName) },
		ensureRuntimeDirs: config.EnsureDirectories,
		setDirectoryOwner: func() error { return config.ChownRuntimeDirectories(config.InternalName) },
		setServiceHome:    func() error { return os.Setenv("HOME", config.GetDataDir()) },
		dropPrivileges:    svcmgr.DropPrivileges,
		verifyPrivileges:  svcmgr.VerifyPrivilegesDropped,
	})
}

func processArguments() []string {
	if processRawArgs != nil {
		return append([]string(nil), processRawArgs...)
	}
	if len(os.Args) > 1 {
		return append([]string(nil), os.Args[1:]...)
	}
	return nil
}

func processArgumentsFrom(index int) []string {
	arguments := processArguments()
	start := index - 1
	if start < 0 {
		start = 0
	}
	if start >= len(arguments) {
		return nil
	}
	return append([]string(nil), arguments[start:]...)
}

func processArgument(index int) string {
	if index == 0 {
		if len(os.Args) == 0 {
			return config.InternalName
		}
		return os.Args[0]
	}
	arguments := processArguments()
	if index-1 < 0 || index-1 >= len(arguments) {
		return ""
	}
	return arguments[index-1]
}

func processBinaryName() string {
	if loadedServerConfig != nil && loadedServerConfig.Process.BinaryName != "" {
		return loadedServerConfig.Process.BinaryName
	}
	return filepath.Base(processArgument(0))
}

func positionalArguments() []string {
	if loadedServerConfig != nil {
		return append([]string(nil), loadedServerConfig.Process.Args...)
	}
	return nil
}

func runProcess() {
	// Custom usage function
	flag.Usage = func() {
		printHelpTo(os.Stderr)
	}
	flag.CommandLine.SetOutput(os.Stderr)
	if command, ok := commandHelp(processArguments(), "shell", "service", "maintenance", "update"); ok {
		printCommandHelp(command)
		return
	}
	if explicitHelp(processArguments()) {
		printHelp()
		return
	}
	if (flagBackupIncludeSSL || flagBackupIncludeData) && flagMaintenance != "backup" {
		fmt.Fprintln(os.Stderr, serverCLIText("server_cli.maintenance.backup_flags_only"))
		exitFunc(2)
		return
	}

	// Initialize display output (colors and emojis) based on NO_COLOR, TERM, and --color flag
	// Per AI.md PART 8: Must be called early, before any output
	display.InitOutput(config.NormalizeOutputColorOrAuto("--color", flagColor))

	// Handle commands
	switch {
	case flagVersion:
		printVersion()
		return
	case flagHelp:
		printHelp()
		return
	case flagStatus:
		showStatus()
		return
	case flagService != "":
		runService(flagService)
		return
	case flagMaintenance != "":
		runMaintenance(flagMaintenance)
		return
	case flagUpdate != "" || (len(processArguments()) > 0 && processArgument(1) == "--update"):
		subCmd := flagUpdate
		if subCmd == "" {
			subCmd = "yes"
		}
		runUpdate(subCmd)
		return
	case flagShell != "" || (len(processArguments()) > 0 && processArgument(1) == "--shell"):
		subCmd := flagShell
		if subCmd == "" && len(processArguments()) > 1 {
			subCmd = processArgument(2)
		}
		if subCmd == "" {
			subCmd = "--help"
		}
		runShell(subCmd)
		return
	case len(processArguments()) > 0 && processArgument(1) == "tor":
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.unknown_subcommand", "command", processArgument(1)))
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.root_usage", "binary", processBinaryName()))
		exitFunc(2)
		return
	}

	// Handle legacy argument style (for backwards compatibility)
	// Skip if runtime flags are set (--port, --address, --mode, etc. are handled by flag.Parse())
	if len(processArguments()) > 0 && strings.HasPrefix(processArgument(1), "--") && !strings.Contains(processArgument(1), "=") {
		// Don't call handleLegacyArgs for runtime configuration flags
		// These are already handled by flag.Parse() and applyCliOverrides()
		runtimeFlags := map[string]bool{
			"--port": true, "--address": true, "--mode": true, "--data": true,
			"--config": true, "--cache": true, "--log": true, "--backup": true,
			"--pid": true, "--debug": true, "--daemon": true,
			"--baseurl": true, "--color": true, "--lang": true,
		}
		if !runtimeFlags[processArgument(1)] {
			handleLegacyArgs()
			return
		}
	}
	if args := positionalArguments(); len(args) > 0 {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.unknown_subcommand", "command", args[0]))
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.root_usage", "binary", processBinaryName()))
		exitFunc(2)
		return
	}

	// Start server
	if loadedServerConfig != nil {
		runServer()
	}
}

// applyCliOverrides applies CLI flag overrides to the config system
// Per AI.md PART 6: Directory flags MUST create directories if they don't exist
func applyCliOverrides() {
	// Set mode from CLI flag or environment
	// Per AI.md PART 6: Mode Detection Priority
	if flagMode != "" {
		if err := os.Setenv("MODE", flagMode); err != nil {
			slog.Warn("failed to set MODE", "error", err)
		}
		mode.SetAppMode(flagMode)
	} else {
		// Initialize mode from environment
		mode.FromEnv()
	}

	// An explicitly supplied --debug boolean overrides DEBUG and MODE=debug,
	// including when the operator passes --debug=false.
	debugFlagProvided := flagDebug
	flag.Visit(func(parsed *flag.Flag) {
		if parsed.Name == "debug" {
			debugFlagProvided = true
		}
	})
	if debugFlagProvided {
		debugValue := strconv.FormatBool(flagDebug)
		if err := os.Setenv("DEBUG", debugValue); err != nil {
			slog.Warn("failed to set DEBUG", "error", err)
		}
		mode.SetDebugEnabled(flagDebug)
	}
	if err := validateCLIPathOverrides(); err != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.path_override_failed", "error", err))
		exitFunc(2)
		return
	}

	if flagData != "" {
		config.SetDataDirOverride(flagData)
	}
	if flagConfig != "" {
		config.SetConfigDirOverride(flagConfig)
	}
	if flagCache != "" {
		config.SetCacheDirOverride(flagCache)
	}
	if flagLog != "" {
		config.SetLogDirOverride(flagLog)
	}
	if flagBackup != "" {
		config.SetBackupDirOverride(flagBackup)
	}
	if flagPID != "" {
		config.SetPIDFileOverride(flagPID)
	}
	if flagPort != "" {
		if err := os.Setenv("PORT", flagPort); err != nil {
			slog.Warn("failed to set PORT", "error", err)
		}
	}
	if flagAddress != "" {
		if err := os.Setenv("LISTEN", flagAddress); err != nil {
			slog.Warn("failed to set LISTEN", "error", err)
		}
	}
	// Per AI.md PART 6: --baseurl sets URL path prefix for reverse proxy
	if flagBaseURL != "" {
		config.SetBaseURLOverride(flagBaseURL)
	}
	// Per AI.md PART 8: --lang sets language for CLI output
	if flagLang != "" {
		if err := os.Setenv("LANG", flagLang); err != nil {
			slog.Warn("failed to set LANG", "error", err)
		}
	}

	// Ensure directories exist after CLI overrides are applied
	// Per AI.md PART 6: All directory flags MUST create directories if they don't exist
	if flagData != "" || flagConfig != "" || flagCache != "" || flagLog != "" || flagBackup != "" || flagPID != "" {
		configureStartupPIDFile()
		if err := config.EnsureDirectories(); err != nil {
			slog.Warn("Failed to create directories", "err", err)
		}
	}
}

func validateCLIPathOverrides() error {
	paths := []struct {
		name  string
		value *string
	}{
		{"--config", &flagConfig},
		{"--data", &flagData},
		{"--cache", &flagCache},
		{"--log", &flagLog},
		{"--backup", &flagBackup},
		{"--pid", &flagPID},
	}
	for _, path := range paths {
		if *path.value == "" {
			continue
		}
		safe, err := config.ResolveDirPath(*path.value)
		if err != nil {
			return fmt.Errorf("invalid %s path: %w", path.name, err)
		}
		*path.value = safe
	}
	for _, envPath := range []struct {
		name    string
		flagSet bool
	}{
		{"CONFIG_DIR", flagConfig != ""},
		{"DATA_DIR", flagData != ""},
		{"LOG_DIR", flagLog != ""},
		{"DATABASE_DIR", false},
		{"BACKUP_DIR", flagBackup != ""},
		{"CACHE_DIR", flagCache != ""},
		{"PID_FILE", flagPID != ""},
	} {
		if envPath.flagSet {
			continue
		}
		value := os.Getenv(envPath.name)
		if value == "" {
			continue
		}
		safe, err := config.ResolveDirPath(value)
		if err != nil {
			slog.Warn("invalid directory environment override; ignoring this layer", "setting", envPath.name, "error", err)
			if unsetErr := os.Unsetenv(envPath.name); unsetErr != nil {
				return fmt.Errorf("ignore invalid %s path: %w", envPath.name, unsetErr)
			}
			continue
		}
		if err := os.Setenv(envPath.name, safe); err != nil {
			return fmt.Errorf("normalize %s path: %w", envPath.name, err)
		}
	}
	return nil
}

func commandHelp(args []string, commands ...string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		next := args[i+1]
		if next != "--help" && next != "-h" && next != "help" {
			continue
		}
		for _, command := range commands {
			if args[i] == "--"+command {
				return command, true
			}
		}
	}
	return "", false
}

func printCommandHelp(command string) {
	switch command {
	case "shell":
		printShellHelp(processBinaryName())
	case "service":
		printServiceHelp()
	case "maintenance":
		runMaintenance("--help")
	case "update":
		runUpdate("--help")
	}
}

// handleLegacyArgs handles old-style arguments for backwards compatibility
func handleLegacyArgs() {
	switch processArgument(1) {
	case "--version", "-v":
		printVersion()
	case "--help", "-h":
		printHelp()
	case "--status":
		showStatus()
	case "--service":
		if len(processArguments()) > 1 {
			runService(processArgument(2))
		} else {
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.main.service_action_required"))
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.main.valid_service_actions"))
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.service_usage", "binary", processBinaryName()))
			exitFunc(2)
		}
	case "--maintenance":
		if len(processArguments()) > 1 {
			runMaintenance(processArgument(2))
		} else {
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.main.maintenance_action_required"))
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.maintenance_usage", "binary", processBinaryName()))
			exitFunc(2)
		}
	case "--update":
		subCmd := "yes"
		if len(processArguments()) > 1 {
			subCmd = processArgument(2)
		}
		runUpdate(subCmd)
	case "--shell":
		subCmd := "--help"
		if len(processArguments()) > 1 {
			subCmd = processArgument(2)
		}
		runShell(subCmd)
	case "--daemon":
		// Per AI.md PART 8: Only -h and -v may have short flags
		flagDaemon = true
		runServer()
	default:
		slog.Error("Unknown command", "cmd", processArgument(1), "hint", "Use --help for usage information")
	}
}

var startServerBody = runServerServiceBody

var (
	startupListeners        map[int]net.Listener
	startupRedirectListener net.Listener
)

func configureStartupPIDFile() {
	if config.IsRunningInContainer() {
		config.SetPIDFileEnabled(false)
		return
	}
	if flagPID != "" || os.Getenv("PID_FILE") != "" {
		config.SetPIDFileEnabled(true)
		return
	}
	enabled, found, err := config.PeekServerPIDFile(config.GetConfigPath())
	if err == nil && found {
		config.SetPIDFileEnabled(enabled)
		return
	}
	// A malformed early config file is reported during full config loading;
	// keep the documented default until that load produces the full error.
	config.SetPIDFileEnabled(true)
}

func runServer() {
	// Per AI.md PART 24: when the Service Control Manager starts the process,
	// run the server under the SCM state machine instead of returning.
	// IsWindowsService is a no-op (false) on non-Windows builds.
	if svcmgr.IsWindowsService() {
		if err := svcmgr.RunAsWindowsService(func() error {
			startServerBody()
			return nil
		}, func() {
			// Trigger the same graceful shutdown path signal handling uses.
			if !sigsvc.IsShuttingDown() {
				if p, err := os.FindProcess(os.Getpid()); err == nil {
					if err := p.Signal(os.Interrupt); err != nil {
						slog.Error("failed to signal Windows service shutdown", "error", err)
					}
				} else {
					slog.Error("failed to find Windows service process", "error", err)
				}
			}
		}); err != nil {
			slog.Error("Windows service exited with error", "err", err)
			exitFunc(1)
		}
		return
	}

	// Unix-like platforms and ordinary Windows processes enter the same
	// long-running server startup path. Only the Windows Service Control
	// Manager wraps that path in its platform service state machine.
	startServerBody()
}

func bindPrivilegedListeners(cfg *config.ServerConfig) (map[int]net.Listener, net.Listener, error) {
	if cfg == nil {
		return nil, nil, fmt.Errorf("configuration is required")
	}

	ports := []int{cfg.Server.GetHTTPPort()}
	if cfg.Server.IsDualPortMode() {
		ports = append(ports, cfg.Server.GetHTTPSPort())
	}
	var redirectPort int
	if cfg.Server.SSL.AutoTLS && !cfg.Server.IsDualPortMode() {
		redirectPort = 80
	}

	listeners := make(map[int]net.Listener)
	closeListeners := func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}
	for _, port := range ports {
		if port <= 0 || port >= 1024 {
			continue
		}
		if _, exists := listeners[port]; exists {
			continue
		}
		addr := netutil.JoinHostPort(cfg.Server.Address, fmt.Sprint(port))
		listener, err := netutil.ListenTCP(cfg.Server.Address, port)
		if err != nil {
			closeListeners()
			return nil, nil, fmt.Errorf("bind %s: %w", addr, err)
		}
		listeners[port] = listener
	}

	var redirectListener net.Listener
	if redirectPort > 0 {
		addr := netutil.JoinHostPort(cfg.Server.Address, fmt.Sprint(redirectPort))
		listener, err := netutil.ListenTCP(cfg.Server.Address, redirectPort)
		if err != nil {
			closeListeners()
			return nil, nil, fmt.Errorf("bind AutoTLS redirect %s: %w", addr, err)
		}
		redirectListener = listener
	}
	return listeners, redirectListener, nil
}

func earlyPortConfig() (*config.ServerConfig, error) {
	cfg := config.DefaultServerConfig()
	env := config.LoadRuntimeFromEnv()
	portValue := strings.TrimSpace(env.Port)
	if flagPort != "" {
		portValue = flagPort
	}
	var port, httpsPort int
	if portValue != "" {
		var err error
		port, httpsPort, err = config.ParsePortValue(portValue)
		if err != nil {
			if flagPort != "" && strings.TrimSpace(flagPort) != "0" {
				return nil, fmt.Errorf("invalid --port value: %w", err)
			}
			setting := "PORT"
			if flagPort != "" {
				setting = "--port"
			}
			slog.Warn("invalid port override, using random port", "setting", setting, "value", portValue)
			port = config.GetRandomPort()
			httpsPort = 0
		} else if port == 0 && httpsPort == 0 {
			slog.Warn("invalid zero port, using random port", "setting", "PORT", "value", portValue)
			port = config.GetRandomPort()
			httpsPort = 0
		}
		if flagPort != "" {
			flagPort = strconv.Itoa(port)
			if httpsPort > 0 {
				flagPort += "," + strconv.Itoa(httpsPort)
			}
		}
		if flagPort == "" {
			normalizedPort := strconv.Itoa(port)
			if httpsPort > 0 {
				normalizedPort += "," + strconv.Itoa(httpsPort)
			}
			if err := os.Setenv("PORT", normalizedPort); err != nil {
				return nil, fmt.Errorf("persist normalized PORT override: %w", err)
			}
		}
	} else {
		var found bool
		var err error
		port, httpsPort, found, err = config.PeekServerPort(config.GetConfigPath())
		if err != nil {
			port = config.GetRandomPort()
			httpsPort = 0
		}
		if !found || (port == 0 && httpsPort == 0) {
			if err == nil && !found && config.IsRunningInContainer() {
				port = 80
			} else if port == 0 && httpsPort == 0 {
				port = config.GetRandomPort()
			}
			if err := os.Setenv("PORT", strconv.Itoa(port)); err != nil {
				return nil, fmt.Errorf("persist early random port for config initialization: %w", err)
			}
		}
	}
	cfg.Server.Port = port
	cfg.Server.HTTPSPort = httpsPort
	listenAddress := strings.TrimSpace(flagAddress)
	if listenAddress == "" {
		listenAddress = strings.TrimSpace(env.Listen)
	}
	if listenAddress == "" {
		address, found, err := config.PeekServerAddress(config.GetConfigPath())
		if err != nil {
			return nil, err
		}
		if found {
			listenAddress = address
		}
	}
	if listenAddress != "" {
		cfg.Server.Address = listenAddress
	}
	return cfg, nil
}

func runRootStartupSetup(containerMode bool, createServiceUser, createSystemDirectories, createRuntimeDirectories, setDirectoryOwnership func() error) (string, error) {
	steps := []struct {
		name string
		run  func() error
	}{
		{name: "create service account", run: createServiceUser},
	}
	if !containerMode {
		steps = append(steps, struct {
			name string
			run  func() error
		}{name: "create system directories", run: createSystemDirectories})
	}
	steps = append(steps,
		struct {
			name string
			run  func() error
		}{name: "create runtime directories", run: createRuntimeDirectories},
		struct {
			name string
			run  func() error
		}{name: "set directory ownership", run: setDirectoryOwnership},
	)
	for _, step := range steps {
		if err := step.run(); err != nil {
			return step.name, err
		}
	}
	return "", nil
}

func runServerServiceBody() {
	var updateFailure string
	var failedVersion string
	if err := maybeEscalateForPrivilegedPort(); err != nil {
		if errors.Is(err, svcmgr.ErrEscalationHandled) {
			exitFunc(0)
			return
		}
		slog.Warn("privileged port escalation did not complete; continuing with current privileges", "err", err)
	}
	dataDir, logDir, cacheDir, backupDir, err := config.PeekConfigDirectories(config.GetConfigPath())
	if err != nil {
		slog.Warn("could not read early directory settings", "error", err)
	} else {
		config.SetConfigDirectoryValues(dataDir, cacheDir, logDir, backupDir)
	}
	// Handle daemonization per AI.md PART 6
	// Read only server.daemonize here so re-execution happens before root binds.
	daemonizeFromConfig := false
	if !config.IsRunningInContainer() {
		if enabled, found, err := config.PeekServerDaemonize(config.GetConfigPath()); err != nil {
			slog.Warn("could not read early daemonize setting", "error", err)
		} else {
			daemonizeFromConfig = found && enabled
		}
	}
	if (flagDaemon || daemonizeFromConfig) && !config.IsRunningInContainer() && os.Getenv("_DAEMON_CHILD") != "1" {
		if err := daemonize(); err != nil {
			slog.Error("Failed to daemonize", "err", err)
			exitFunc(1)
		}
		// Parent exits in daemonize(), only child continues
	}
	configureStartupPIDFile()
	pidFile := config.GetPIDFile()
	if pidFile != "" {
		running, existingPID, pidErr := server.ReadPIDFileStatus(pidFile)
		if pidErr != nil {
			slog.Error("PID file check failed", "err", pidErr)
			exitFunc(1)
			return
		}
		if running {
			slog.Error("Server already running", "pid", existingPID)
			exitFunc(1)
			return
		}
	}
	if err := config.ResetInstallationForStartup(clearResetCacheKeys); err != nil {
		slog.Error("installation reset failed", "err", err)
		exitFunc(1)
		return
	}

	// Resolve pending updates before changing privilege or applying another
	// staged version. A corrupt pending record fails startup closed.
	updateManager := update.NewManager()
	updateRecovery, recoveryErr := updateManager.RecoverPendingUpdate()
	if recoveryErr != nil {
		slog.Error("pending update recovery failed; refusing startup", "err", recoveryErr)
		exitFunc(1)
		return
	}
	updateCandidate := updateRecovery.Attempt
	if updateRecovery.FailureStage != "" {
		slog.Warn("unhealthy update was rolled back", "previous_version", updateRecovery.PreviousVersion, "attempted_version", updateRecovery.AttemptedVersion, "failure_stage", updateRecovery.FailureStage, "reason", updateRecovery.Reason)
	}
	// PART 8 step 7b: the root-started process applies service-user staged
	// updates before creating users, changing ownership, binding ports, or
	// dropping privileges.
	if config.StartedElevated() && !updateCandidate {
		applied, err := updateManager.ApplyStagedUpdate()
		if err != nil {
			slog.Error("staged update could not be applied; continuing with current binary", "err", err)
			updateFailure = err.Error()
			var failedUpdate *update.StagedUpdateFailure
			if errors.As(err, &failedUpdate) && failedUpdate.Version != "" {
				failedVersion = failedUpdate.Version
			}
		} else if applied {
			return
		}
	}
	configureStartupPIDFile()

	// Per AI.md PART 8 and PART 26: root performs privileged setup and then
	// drops to the dedicated service account on hosts and inside containers.
	if svcmgr.IsRunningAsRoot() {
		containerMode := config.IsRunningInContainer()
		slog.Info("Running as root - performing privileged setup")

		var svcUser *svcmgr.SystemUser
		failedStep, setupErr := runRootStartupSetup(containerMode,
			func() error {
				var err error
				svcUser, err = svcmgr.CreateSystemUser(config.InternalName)
				if err == nil {
					slog.Info("System user ready", "user", svcUser.Name, "uid", svcUser.UID, "gid", svcUser.GID)
				}
				return err
			},
			func() error {
				if err := config.EnsureSystemDirectories(config.InternalName); err != nil {
					return err
				}
				slog.Info("System directories created")
				return nil
			},
			config.EnsureDirectories,
			func() error { return config.ChownRuntimeDirectories(config.InternalName) },
		)
		if setupErr != nil {
			switch failedStep {
			case "create service account":
				slog.Error(serverCLIText("server_cli.main.failed_create_system_user"), "err", setupErr)
			case "create system directories":
				slog.Error("Failed to create system directories", "err", setupErr)
			case "create runtime directories":
				slog.Error("Failed to create runtime directories", "err", setupErr)
			case "set directory ownership":
				slog.Error("Failed to chown runtime directories", "err", setupErr)
			}
			exitFunc(1)
			return
		}
		if err := prepareSystemAuditLogPermissions(config.GetLogDir(), svcUser.UID, svcUser.GID); err != nil {
			slog.Error("Failed to prepare audit log permissions; continuing with degraded audit logging", "err", err)
		}

		// HOME points to the resolved data directory after privilege dropping.
		if err := os.Setenv("HOME", config.GetDataDir()); err != nil {
			slog.Warn("failed to set service HOME", "error", err)
		}

		// Read only the effective port before binding privileged sockets. The
		// full configuration load happens after PID handling below.
		cfg, err := earlyPortConfig()
		if err != nil {
			slog.Error("Early port resolution failed", "err", err)
			exitFunc(1)
			return
		}
		listeners, redirectListener, err := bindPrivilegedListeners(cfg)
		if err != nil {
			slog.Error("Failed to bind privileged ports", "err", err)
			exitFunc(1)
			return
		}
		startupListeners = listeners
		startupRedirectListener = redirectListener

		// Step 8g: Drop privileges to the dedicated service user.
		slog.Info("Dropping privileges", "user", svcUser.Name)
		if err := svcmgr.DropPrivileges(svcUser.Name); err != nil {
			slog.Error("Failed to drop privileges", "err", err)
			exitFunc(1)
		}

		// Step 8h: Verify privilege drop succeeded
		if err := svcmgr.VerifyPrivilegesDropped(); err != nil {
			slog.Error("Privilege verification failed", "err", err)
			exitFunc(1)
		}
		slog.Info("Privileges dropped successfully")
	}

	if err := config.EnsureDirectories(); err != nil {
		slog.Error("Failed to create runtime directories", "err", err)
		exitFunc(1)
		return
	}
	bootstrapLog, bootstrapLogErr := initializeBootstrapLogging()
	if bootstrapLogErr != nil {
		slog.Warn("could not initialize startup logging; continuing with console logging", "err", bootstrapLogErr)
	}
	defer func() {
		if bootstrapLog != nil {
			_ = bootstrapLog.Close()
		}
	}()

	// Step 11: Check PID file for existing running instance (stale PID detection)
	// Per AI.md PART 8: Startup sequence step 11 — check before writing
	if pidFile := config.GetPIDFile(); pidFile != "" {
		if err := server.WritePIDFile(pidFile); err != nil {
			slog.Error("Failed to write PID file", "err", err)
			exitFunc(1)
		}
		defer func() {
			if err := server.RemovePIDFile(pidFile); err != nil {
				slog.Warn("failed to remove server PID file", "error", err)
			}
		}()
	}

	// config.Load resolves process options only. Load file-backed configuration
	// here, after directory setup, privilege handling, logging and PID handling.
	processConfig := loadedServerConfig
	cfg, err := config.InitializeServerConfig()
	if err != nil {
		slog.Error("Configuration failed", "err", err)
		exitFunc(78)
		return
	}
	if processConfig != nil {
		cfg.Process = processConfig.Process
	}
	applyLoadedConfigMode(cfg)
	loadedServerConfig = cfg
	environmentColor := ""
	if os.Getenv("SCOURLI_OUTPUT_COLOR") != "" {
		environmentColor = config.NormalizeOutputColorOrAuto("SCOURLI_OUTPUT_COLOR", os.Getenv("SCOURLI_OUTPUT_COLOR"))
	}
	display.ApplyOutputConfig(environmentColor, cfg.Output.Color, config.OutputEmojiOverrideFromEnv(os.Getenv("SCOURLI_OUTPUT_EMOJI"), cfg.Output.EmojiOverride()))

	// Show the operator token once, at first creation, so it can be saved.
	setupToken := setupTokenForBanner(cfg.Server.Token, cfg.ServerTokenRegenerated())
	if cfg.Server.Backup.EncryptionPassword == "" && !cfg.Server.Compliance.AnyEnabled() {
		slog.Warn("backup encryption is not configured; backup archives are unencrypted", "setting", "backup.encryption.password")
	}

	// Create server (initialises DB, scheduler, etc. — steps 13-16 per AI.md PART 8)
	srv := server.NewServer(cfg)
	configWatcherContext, stopConfigWatcher := context.WithCancel(processContext)
	defer stopConfigWatcher()
	if err := cfg.StartWatcher(configWatcherContext); err != nil {
		slog.Error("Configuration file watcher could not start; configuration hot-reload is unavailable", "err", err)
	}
	if bootstrapLog != nil {
		if err := bootstrapLog.Close(); err != nil {
			slog.Warn("could not close bootstrap server log", "err", err)
		}
		bootstrapLog = nil
	}
	srv.SetPreboundListeners(startupListeners, startupRedirectListener)
	startupListeners = nil
	startupRedirectListener = nil

	// Steps 17-18: Start Tor then bind HTTP socket in a goroutine.
	// readyCh is closed once the TCP socket is accepting connections.
	// Per AI.md PART 8: banner (step 20) must be printed after binding (step 18).
	readyCh := make(chan struct{})
	serverErrCh := make(chan error, 1)
	go func() {
		if err := srv.StartHTTPServer(readyCh); err != nil {
			serverErrCh <- err
		}
		close(serverErrCh)
	}()

	// Candidate updates get a strict 60-second readiness deadline; ordinary
	// startup retains the longer Tor bootstrap allowance.
	startupDeadline := 5 * time.Minute
	if updateCandidate {
		startupDeadline = 60 * time.Second
	}
	select {
	case <-readyCh:
		// Socket is bound and accepting connections
	case err := <-serverErrCh:
		if err != nil {
			slog.Error("Server failed to start", "err", err)
		}
		exitFunc(1)
	case <-time.After(startupDeadline):
		slog.Error("Server failed to become ready before startup deadline", "timeout", startupDeadline)
		exitFunc(1)
		return
	}
	if updateCandidate {
		if err := checkLocalUpdateReadiness(cfg); err != nil {
			slog.Error("updated server failed its local readiness check", "err", err)
			exitFunc(1)
			return
		}
		if err := updateManager.MarkUpdateReady(updateRecovery.AttemptedVersion); err != nil {
			slog.Error("updated server could not record readiness", "err", err)
			exitFunc(1)
			return
		}
	}
	if rollbackNotification, err := updateManager.ConsumeRollbackNotification(); err != nil {
		slog.Error("could not consume update rollback notification", "err", err)
		exitFunc(1)
		return
	} else if rollbackNotification != nil {
		updateRecovery = *rollbackNotification
	}
	// Step 19: Register signal handlers after the listener is ready.
	shutdownDone := sigsvc.Setup(sigsvc.ShutdownConfig{
		ShutdownFunc: srv.Shutdown,
		PIDFile:      config.GetPIDFile(),
		OnReopenLogs: func() {
			if err := srv.ReopenLogs(); err != nil {
				slog.Error("log reopen failed", "err", err)
			}
		},
		OnDumpStatus: srv.DumpStatus,
	})

	// Finish startup initialization before the one final startup banner write.
	// The server is already listening; wait up to five seconds for overlay identity files.
	srv.WaitForOverlayAddresses(5 * time.Second)
	bannerInfo := server.BuildBannerInfo(cfg, srv.TorAddress())
	bannerInfo.Language = serverCLILanguage()
	bannerInfo.I2PAddr = srv.I2PAddress()
	bannerInfo.Debug = serverBannerDebugEnabled(cfg)
	if bannerInfo.HTTPAddr == "" && bannerInfo.HTTPSAddr == "" {
		slog.Warn("public hostname is unresolved; set DOMAIN to configure the startup URL")
	}
	bannerInfo.SetupToken = setupToken

	hostname, _ := os.Hostname()
	srv.NotifyStartup(hostname)
	if updateCandidate && updateRecovery.PreviousVersion != "" && updateRecovery.AttemptedVersion != "" {
		srv.NotifyUpdateInstalled(updateRecovery.PreviousVersion, updateRecovery.AttemptedVersion)
	}
	if updateFailure != "" {
		notifyUpdateFailure(srv, failedVersion, updateFailure)
	}
	if updateRecovery.FailureStage != "" {
		srv.NotifyUpdateRollback(updateRecovery.PreviousVersion, updateRecovery.AttemptedVersion, updateRecovery.FailureStage, updateRecovery.Reason, updateRecovery.FailureStage == "rollback")
	}
	if cfg.Scheduler.BlocklistUpdate.Enabled {
		srv.StartBlocklistUpdateIfMissing()
	}
	if cfg.Scheduler.CVEUpdate.Enabled {
		srv.StartCVEUpdateIfMissing()
	}
	listeningAddresses := make([]string, 0, 2)
	for _, port := range []int{cfg.Server.Port, cfg.Server.HTTPSPort} {
		if port > 0 {
			listeningAddresses = append(listeningAddresses, net.JoinHostPort(strings.Trim(cfg.Server.Address, "[]"), strconv.Itoa(port)))
		}
	}
	emitStartupConsoleOutput(
		func() { server.PrintBanner(bannerInfo) },
		srv.LogStartupConsoleInfo,
		listeningAddresses, cfg.Server.Mode, srv.TorAddress(), srv.I2PAddress(),
	)

	// Step 21: Wait for an OS signal or the caller's cancellation context.
	// Per AI.md PART 7: os.Exit() belongs only in main().
	cancelled := false
	ctx := processContext
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-shutdownDone:
	case <-ctx.Done():
		cancelled = true
		shutdownContext, cancelShutdown := context.WithTimeout(context.Background(), 30*time.Second)
		if err := srv.Shutdown(shutdownContext); err != nil {
			slog.Error("Server shutdown after context cancellation failed", "err", err)
		}
		cancelShutdown()
	}
	if err, ok := <-serverErrCh; ok && err != nil {
		slog.Error("Server stopped with an error", "err", err)
		exitFunc(1)
		return
	}
	if !cancelled {
		exitFunc(sigsvc.ShutdownExitCode())
	}
}

func clearResetCacheKeys(settings config.CacheConfig) error {
	cacheType := strings.ToLower(strings.TrimSpace(settings.Type))
	if cacheType == "" && settings.URL != "" {
		switch strings.ToLower(strings.TrimSpace(strings.SplitN(settings.URL, ":", 2)[0])) {
		case "valkey", "valkeys":
			cacheType = "valkey"
		case "redis", "rediss":
			cacheType = "redis"
		}
	}
	if cacheType != "redis" && cacheType != "valkey" {
		return nil
	}
	timeout := 5 * time.Second
	if value := strings.TrimSpace(settings.Timeout); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("parse cache timeout: %w", err)
		}
		timeout = parsed
	}
	store, err := cachebackend.NewRedisCache(&cachebackend.RedisConfig{
		Type: cacheType, URL: settings.URL, Host: settings.Host, Port: settings.Port,
		Username: settings.Username, Password: settings.Password, DB: settings.DB,
		TLS: settings.TLS, TLSSkipVerify: settings.TLSSkipVerify,
		TLSCA: settings.TLSCA, TLSCert: settings.TLSCert, TLSKey: settings.TLSKey,
		SSLDir: config.GetSSLDir(), PoolSize: settings.PoolSize, MinIdle: settings.MinIdle,
		Timeout: timeout, Prefix: settings.Prefix,
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	clearErr := store.Clear(ctx, "*")
	closeErr := store.Close()
	return errors.Join(clearErr, closeErr)
}

type updateFailureNotifier interface {
	NotifyUpdateFailed(version, reason string)
}

func notifyUpdateFailure(notifier updateFailureNotifier, version, reason string) {
	if notifier == nil || reason == "" {
		return
	}
	notifier.NotifyUpdateFailed(version, reason)
}

func checkLocalUpdateReadiness(cfg *config.ServerConfig) error {
	url, err := localUpdateReadinessURL(cfg)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("request local /readyz endpoint: %w", err)
	}
	defer closeutil.Close(response.Body)
	if _, err := io.Copy(io.Discard, io.LimitReader(response.Body, 4096)); err != nil {
		return fmt.Errorf("read local /readyz response: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("local /readyz returned HTTP %d", response.StatusCode)
	}
	return nil
}

func localUpdateReadinessURL(cfg *config.ServerConfig) (string, error) {
	if cfg == nil {
		return "", errors.New("HTTP listener port is unavailable for the local readiness check")
	}
	port := cfg.Server.Port
	scheme := "http"
	if port == 0 && cfg.Server.HTTPSPort > 0 {
		port = cfg.Server.GetHTTPSPort()
		scheme = "https"
	} else if cfg.Server.SSL.Enabled && !cfg.Server.IsDualPortMode() {
		scheme = "https"
	}
	if port < 1 || port > 65535 {
		return "", errors.New("listener port is unavailable for the local readiness check")
	}
	host := strings.Trim(strings.TrimSpace(cfg.Server.Address), "[]")
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	baseURL := cfg.Server.BaseURL
	if override, ok := config.GetBaseURLOverride(); ok {
		baseURL = override
	}
	basePath := strings.Trim(baseURL, "/")
	readinessPath := "/readyz"
	if basePath != "" {
		readinessPath = "/" + basePath + readinessPath
	}
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port)) + readinessPath, nil
}

func emitStartupConsoleOutput(writeBanner func(), logStartupInfo func(string), listeningAddresses []string, mode, torAddress, i2pAddress string) {
	writeBanner()
	for _, address := range listeningAddresses {
		logStartupInfo("Listening on " + address)
	}
	logStartupInfo("Mode: " + mode)
	if torAddress != "" {
		logStartupInfo("Tor: " + torAddress)
	}
	if i2pAddress != "" {
		logStartupInfo("I2P: " + i2pAddress)
	}
}

func prepareSystemAuditLogPermissions(logDir string, serviceUID, serviceGID int) error {
	filename, groupName, err := config.PeekServerAuditSettings(config.GetConfigPath())
	if err != nil {
		slog.Warn("could not read early audit permission settings", "err", err)
		filename, groupName = "audit.log", ""
	}
	trimmedGroupName := strings.TrimSpace(groupName)
	if trimmedGroupName != groupName {
		slog.Warn("configured audit reader group is malformed; treating it as unset", "group", groupName)
		groupName = ""
	}
	groupID := serviceGID
	readerGroupValid := false
	if groupName != "" {
		group, lookupErr := user.LookupGroup(groupName)
		if lookupErr != nil {
			slog.Warn("configured audit reader group does not exist; treating it as unset", "group", groupName)
		} else if parsedID, parseErr := strconv.Atoi(group.Gid); parseErr != nil {
			slog.Warn("configured audit reader group has an invalid id; treating it as unset", "group", groupName)
		} else {
			groupID = parsedID
			readerGroupValid = true
		}
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	logMode, fileMode := os.FileMode(0o755), os.FileMode(0o600)
	if readerGroupValid {
		logMode, fileMode = 0o2750, 0o640
	}
	if err := os.Chown(logDir, serviceUID, groupID); err != nil {
		return fmt.Errorf("set service ownership on log directory: %w", err)
	}
	if err := os.Chmod(logDir, logMode); err != nil {
		return fmt.Errorf("set log directory mode: %w", err)
	}
	auditPath := filepath.Join(logDir, filename)
	file, err := os.OpenFile(auditPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, fileMode)
	if err != nil {
		return fmt.Errorf("create audit log: %w", err)
	}
	closeErr := file.Close()
	if closeErr != nil {
		return fmt.Errorf("close audit log: %w", closeErr)
	}
	if err := os.Chown(auditPath, serviceUID, groupID); err != nil {
		return fmt.Errorf("set service ownership on audit log: %w", err)
	}
	if err := os.Chmod(auditPath, fileMode); err != nil {
		return fmt.Errorf("set audit log mode: %w", err)
	}
	return nil
}

func initializeBootstrapLogging() (*os.File, error) {
	path := filepath.Join(config.GetLogDir(), "server.log")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, file), &slog.HandlerOptions{Level: slog.LevelInfo})))
	slog.Info("Server starting, version " + config.Version)
	return file, nil
}

func applyLoadedConfigMode(cfg *config.ServerConfig) {
	if cfg == nil {
		return
	}
	mode.SetAppMode(cfg.Server.Mode)
	if cfg.Process.DebugSet {
		mode.SetDebugEnabled(cfg.Process.Debug)
		return
	}
	if value, set := os.LookupEnv("DEBUG"); set && strings.TrimSpace(value) != "" {
		mode.SetDebugEnabled(config.ParseBoolOrDefault("DEBUG", value, false))
	}
}

func setupTokenForBanner(token string, generated bool) string {
	if !generated {
		return ""
	}
	return token
}

func serverBannerDebugEnabled(cfg *config.ServerConfig) bool {
	return cfg != nil && mode.IsDebugEnabled()
}

func printVersion() {
	// Per AI.md PART 13: --version format
	// Format:
	//   {binary} {version}
	//   Built: {BUILD_DATE}
	//   Go: {GO_VERSION}
	//   OS/Arch: {GOOS}/{GOARCH}
	// Note: No v prefix in version string
	binaryName := processBinaryName()

	fmt.Println(serverCLITf("server_cli.version.binary", "binary", binaryName, "version", config.Version))
	fmt.Println(serverCLITf("server_cli.version.built", "date", config.BuildDate))
	fmt.Println(serverCLITf("server_cli.version.go", "version", runtime.Version()))
	fmt.Println(serverCLITf("server_cli.version.os_arch", "os", runtime.GOOS, "arch", runtime.GOARCH))
}

func printHelp() {
	printHelpTo(os.Stdout)
}

func printHelpTo(w io.Writer) {
	// Per AI.md PART 6: Use actual binary name in help.
	binaryName := processBinaryName()
	if _, err := fmt.Fprintln(w, serverCLITf("server_cli.help.full", "binary", binaryName)); err != nil {
		return
	}
}

func explicitHelp(args []string) bool {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" || arg == "--help=true" || arg == "-h=true" {
			return true
		}
	}
	return false
}

func showStatus() {
	// Per AI.md PART 8 - --status output format.
	var pid int
	var startTime time.Time
	var pidActive bool
	var serviceState string
	var serviceStatusError error

	containerMode := statusContainerDetector()
	if runtime.GOOS == "windows" {
		serviceState, serviceStatusError = svcmgr.NewServiceManager(config.DefaultServerConfig()).Status()
	} else {
		if !containerMode {
			isRunning, foundPID, err := server.ReadPIDFileStatus(config.GetPIDFile())
			if err == nil {
				pid = foundPID
				pidActive = isRunning
				if pidActive {
					startTime = getProcessStartTime(pid)
				}
			}
		}
	}

	// Load config to show settings
	var port int
	var mode string
	var torEnabled bool
	var torAddress string
	var i2pEnabled bool
	var baseurl string
	var fqdn string

	configPath := config.GetConfigPath()
	if cfg, err := config.LoadServerConfigFromFile(configPath); err == nil {
		port = configuredControlPort(cfg)
		mode = cfg.Server.Mode
		torEnabled = cfg.Server.Tor.Enabled
		torAddress = cfg.Server.Tor.OnionAddress
		i2pEnabled = cfg.I2PEnabled()
		baseurl = cfg.Server.BaseURL
		fqdn = cfg.Server.FQDN
	} else {
		// Try to get from env or defaults
		port = 64580
		mode = "production"
	}

	// Calculate uptime
	uptime := "unknown"
	if !startTime.IsZero() {
		uptime = formatStartupUptime(time.Since(startTime))
	}

	if runtime.GOOS != "windows" && !containerMode {
		if pidActive {
			fmt.Println(serverCLITf("server_cli.status.pid", "pid", pid))
		}
	}
	fmt.Println(serverCLITf("server_cli.status.port", "port", port))
	fmt.Println(serverCLITf("server_cli.status.mode", "mode", mode))
	if runtime.GOOS != "windows" && !containerMode {
		fmt.Println(serverCLITf("server_cli.status.uptime", "uptime", uptime))
	}
	if runtime.GOOS == "windows" {
		state := serverCLIText("server_cli.main.service_status_unknown")
		if serviceStatusError == nil {
			switch strings.ToLower(strings.TrimSpace(serviceState)) {
			case "active", "running", "started":
				state = serverCLIText("server_cli.main.service_status_running")
			case "inactive", "stopped", "disabled":
				state = serverCLIText("server_cli.main.service_status_stopped")
			}
		} else {
			state += " (" + serviceStatusFailureClass(serviceStatusError) + ")"
		}
		fmt.Println(state)
	} else if !containerMode {
		if pidActive {
			fmt.Println(serverCLIText("server_cli.status.server_running"))
		} else {
			fmt.Println(serverCLIText("server_cli.status.server_not_running"))
		}
	}
	fmt.Println()

	// Instance mode follows the single-instance deployment model in AI.md.
	fmt.Println(serverCLIText("server_cli.status.mode_standalone"))
	fmt.Println()

	// Tor Hidden Service status
	if torEnabled {
		if torAddress != "" {
			fmt.Println(serverCLIText("server_cli.status.tor_connected"))
			// Truncate address for display
			displayAddr := torAddress
			if len(torAddress) > 16 {
				displayAddr = torAddress[:8] + "..." + torAddress[len(torAddress)-10:]
			}
			fmt.Println(serverCLITf("server_cli.status.tor_address", "address", displayAddr))
		} else {
			fmt.Println(serverCLIText("server_cli.status.tor_waiting"))
		}
	} else {
		fmt.Println(serverCLIText("server_cli.status.tor_disabled"))
	}

	healthy, health, healthQueryError := queryInternalHealth(port, baseurl, fqdn)
	i2pState := "disabled"
	i2pProvider, i2pAddress := "none", ""
	if health != nil {
		i2pState = health.Features.I2P.State
		i2pProvider = health.Features.I2P.Provider
		i2pAddress = health.Features.I2P.Hostname
	}
	for _, line := range formatI2PStatusLines(i2pEnabled, i2pState, i2pProvider, i2pAddress) {
		fmt.Println(line)
	}
	printPersistedUpdateStatus()

	if health == nil {
		if containerMode {
			fmt.Println(serverCLIText("server_cli.status.server_not_running"))
		}
		failure := serverCLIText("server_cli.status.health_not_responding")
		if healthQueryError != nil {
			failure = healthQueryError.Error()
		}
		fmt.Fprintln(os.Stderr, serverCLIText("error")+": "+failure)
		binaryName := processBinaryName()
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.status.start_server", "binary", binaryName))
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.status.install_service", "binary", binaryName))
		exitFunc(1)
		return
	}
	if containerMode {
		fmt.Println()
		fmt.Println(serverCLIText("server_cli.status.server_running"))
	}
	state := strings.ToLower(strings.TrimSpace(health.Status))
	if state == "" {
		fmt.Fprintln(os.Stderr, serverCLIText("error")+": "+serverCLIText("server_cli.status.health_not_responding"))
		exitFunc(1)
		return
	}
	fmt.Println(serverCLIText("health." + state))
	if healthy && state == "healthy" {
		exitFunc(0)
		return
	}
	fmt.Fprintln(os.Stderr, serverCLIText("error")+": "+serverCLIText("health."+state))
	exitFunc(1)
}

func serviceStatusFailureClass(err error) string {
	if err == nil {
		return "query failed"
	}
	if errors.Is(err, svcmgr.ErrServiceNotInstalled) {
		return "service not installed"
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "access denied"), strings.Contains(message, "access is denied"):
		return "access denied"
	case strings.Contains(message, "rpc"):
		return "RPC error"
	case strings.Contains(message, "1060"), strings.Contains(message, "does not exist as an installed service"):
		return "service not installed"
	default:
		return "query failed"
	}
}

func updateStatusLines(state *database.UpdateCheckState, now time.Time) []string {
	status := "unknown"
	if state != nil && !state.CheckedAt.IsZero() && now.Sub(state.CheckedAt) <= 48*time.Hour && state.CurrentVersion == config.Version {
		if state.Available {
			status = "available"
		} else {
			status = "current"
		}
	}
	lines := []string{serverCLIText("server_cli.update.heading") + ": " + status}
	if state == nil {
		return lines
	}
	if !state.CheckedAt.IsZero() {
		lines = append(lines, serverCLIText("health.last_check")+": "+localizedformat.FormatTimeInZone(state.CheckedAt, serverCLILanguage(), localizedformat.ClientLocation()))
	}
	if state.TaskStatus == "failed" {
		failure := serverCLIText("server_cli.maintenance.scheduler_status_failed")
		if state.TaskError != "" {
			failure += ": " + state.TaskError
		}
		lines = append(lines, failure)
	}
	return lines
}

func printPersistedUpdateStatus() {
	var state *database.UpdateCheckState
	if cfg, err := config.LoadServerConfigFromFile(config.GetConfigPath()); err == nil {
		manager, managerErr := database.NewDatabaseManager(config.DatabaseRuntimeConfig(cfg.Database, config.GetDatabaseDir()))
		if managerErr == nil {
			loaded, loadErr := manager.ServerDB().LoadUpdateCheckState(context.Background())
			if loadErr == nil {
				state = loaded
			} else {
				slog.Warn("could not load persisted update status", "err", loadErr)
			}
			if closeErr := manager.Close(); closeErr != nil {
				slog.Warn("could not close update status database", "err", closeErr)
			}
		} else {
			slog.Warn("could not open update status database", "err", managerErr)
		}
	} else {
		slog.Warn("could not load update status configuration", "err", err)
	}
	for _, line := range updateStatusLines(state, time.Now().UTC()) {
		fmt.Println(line)
	}
}

func formatI2PStatusLines(enabled bool, state, provider, address string) []string {
	if state == "" {
		if enabled {
			state = "no_provider"
		} else {
			state = "disabled"
		}
	}
	switch state {
	case "disabled", "no_provider", "starting", "building", "running", "error":
	default:
		state = "error"
	}
	label := serverCLIText("server_cli.status.i2p_label")
	line := label + " " + state
	if state == "running" && provider != "" {
		line += " (" + provider + ")"
	}
	lines := []string{line}
	if state == "running" && address != "" {
		lines = append(lines, serverCLITf("server_cli.status.i2p_address", "address", address))
	}
	return lines
}

// queryInternalHealth performs the internal health request made by --status.
// It returns true only when the server answers /server/healthz with a 2xx
// status. The request goes over loopback, so the server certificate is
// verified against the configured FQDN (its actual subject) rather than
// 127.0.0.1. TLS verification is never disabled: a certificate-verification
// error means the TLS server answered, which satisfies "running and
// responding" per AI.md PART 8. A successful poll writes no server log
// entry (PART 13 log suppression).
type internalHealthStatus struct {
	Status string `json:"status"`
	Checks struct {
		Database  string `json:"database"`
		Cache     string `json:"cache"`
		Disk      string `json:"disk"`
		Scheduler string `json:"scheduler"`
	} `json:"checks"`
	Features struct {
		I2P struct {
			State    string `json:"state"`
			Provider string `json:"provider"`
			Hostname string `json:"hostname"`
		} `json:"i2p"`
	} `json:"features"`
}

func queryInternalHealth(port int, baseurl, fqdn string) (bool, *internalHealthStatus, error) {
	url := func(scheme string) string {
		return fmt.Sprintf("%s://127.0.0.1:%d%s/server/healthz", scheme, port, baseurl)
	}
	poll := func(client *http.Client, scheme string) (healthy, alive bool, status *internalHealthStatus, pollError error) {
		req, err := http.NewRequest(http.MethodGet, url(scheme), nil)
		if err != nil {
			return false, false, nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Accept-Language", serverCLILanguage())
		req.Header.Set("User-Agent", version.ServerUserAgent())
		resp, err := client.Do(req)
		if err != nil {
			// A certificate-verification error is proof the TLS server is
			// listening and completed a handshake with us.
			if strings.Contains(err.Error(), "certificate") ||
				strings.Contains(err.Error(), "x509") {
				return false, true, nil, err
			}
			return false, false, nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if readErr != nil {
			slog.Debug("failed to read server health response", "error", readErr)
		}
		closeutil.Close(resp.Body)
		if readErr != nil {
			return false, true, nil, fmt.Errorf("read health response: %w", readErr)
		}
		var result internalHealthStatus
		if err := json.Unmarshal(body, &result); err != nil {
			return false, true, nil, fmt.Errorf("decode health response: %w", err)
		}
		status = &result
		return isHealthyStatus(resp.StatusCode, status), true, status, nil
	}

	// Plain HTTP first when that listener is configured; HTTPS-only mode skips
	// the HTTP probe and checks the TLS listener directly.
	httpClient := &http.Client{Timeout: 5 * time.Second}
	healthy, alive, status, httpError := poll(httpClient, "http")
	if healthy || alive {
		return healthy, status, httpError
	}

	// HTTPS with real verification against the FQDN.
	tlsClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{ServerName: fqdn, MinVersion: tls.VersionTLS12},
		},
	}
	healthy, alive, status, tlsError := poll(tlsClient, "https")
	if healthy {
		return true, status, nil
	}
	if alive || status != nil {
		return false, status, tlsError
	}
	return false, nil, errors.Join(httpError, tlsError)
}

func isHealthyStatus(statusCode int, status *internalHealthStatus) bool {
	return statusCode >= 200 && statusCode < 300 && status != nil && strings.EqualFold(strings.TrimSpace(status.Status), "healthy")
}

// isProcessRunning checks if a process with given PID exists
func isProcessRunning(pid int) bool {
	if runtime.GOOS == "windows" {
		// On Windows, try to open the process
		process, err := os.FindProcess(pid)
		if err != nil {
			return false
		}
		// On Windows, FindProcess always succeeds, so we need another check
		// Try to send signal 0 (doesn't work on Windows, but process handle is valid)
		return process != nil
	}

	// On Unix, send signal 0 to check if process exists
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	return err == nil
}

// getProcessStartTime attempts to get the start time of a process
func getProcessStartTime(pid int) time.Time {
	if runtime.GOOS == "linux" {
		// Read /proc/{pid}/stat to get start time
		statPath := fmt.Sprintf("/proc/%d/stat", pid)
		data, err := os.ReadFile(statPath)
		if err != nil {
			return time.Time{}
		}

		// Parse stat file - field 22 is starttime in clock ticks since boot
		fields := strings.Fields(string(data))
		if len(fields) < 22 {
			return time.Time{}
		}

		// Get system uptime
		uptimeData, err := os.ReadFile("/proc/uptime")
		if err != nil {
			return time.Time{}
		}
		uptimeFields := strings.Fields(string(uptimeData))
		if len(uptimeFields) == 0 {
			return time.Time{}
		}
		systemUptime, err := strconv.ParseFloat(uptimeFields[0], 64)
		if err != nil {
			return time.Time{}
		}

		// Parse process start time (in clock ticks)
		startTicks, err := strconv.ParseInt(fields[21], 10, 64)
		if err != nil {
			return time.Time{}
		}

		// Convert to seconds (assuming 100 Hz clock, sysconf(_SC_CLK_TCK) is usually 100)
		clkTck := int64(100)
		processStartSeconds := float64(startTicks) / float64(clkTck)

		// Calculate actual start time
		bootTime := time.Now().Add(-time.Duration(systemUptime * float64(time.Second)))
		return bootTime.Add(time.Duration(processStartSeconds * float64(time.Second)))
	}

	// For other platforms, return zero time (uptime will show as "unknown")
	return time.Time{}
}

func runService(action string) {
	runServiceWithRuntime(action, svcmgr.IsContainerServiceManager, runServer)
}

func runServiceWithRuntime(action string, isContainer func() bool, startServer func()) {
	switch action {
	case "--install", "--uninstall", "start", "stop", "restart", "reload", "--disable", "--help":
		if action == "--help" {
			printServiceHelp()
			return
		}
	default:
		fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.unknown_service_action", "action", action))
		fmt.Fprintln(os.Stderr, serverCLIText("server_cli.main.valid_service_actions"))
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.service_help_usage", "binary", processBinaryName()))
		exitFunc(2)
		return
	}
	if action == "start" && isContainer() {
		startServer()
		return
	}
	fmt.Print(display.Emoji("🔧", "[*]") + " " + serverCLITf("server_cli.main.service_heading", "action", action) + "\n\n")

	// Load configuration
	cfg, err := config.InitializeServerConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_load_config", "error", err))
		exitFunc(78)
		return
	}

	// Create service manager
	sm := svcmgr.NewServiceManager(cfg)

	switch action {
	case "--install":
		// Per AI.md PART 23 Service Installation Logic: privileged → system
		// service; unprivileged → prompt via HandleEscalation (which re-execs
		// elevated or falls back), then a user service. HandleEscalation returns
		// nil when the operator declines or no escalation is available, and a
		// sentinel when an elevated child completed the requested operation.
		if !config.IsPrivileged() {
			fmt.Println(serverCLITf("server_cli.main.installing_service", "os", runtime.GOOS))
			if err := svcmgr.HandleEscalation(); err != nil {
				if errors.Is(err, svcmgr.ErrEscalationHandled) {
					return
				}
				fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.privilege_escalation_failed", "error", err))
				exitFunc(77)
				return
			}
			if !config.IsPrivileged() {
				fmt.Println(serverCLIText("server_cli.main.installing_user_service"))
				if err := sm.InstallUserService(); err != nil {
					if errors.Is(err, svcmgr.ErrNoUserServiceAvailable) {
						exitFunc(reportNoUserServiceAvailable(os.Stderr, processBinaryName()))
						return
					}
					fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_install_user_service", "error", err))
					exitFunc(serviceOperationExitCode(err))
					return
				}
				if err := sm.StartAllServices(); err != nil {
					fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_start_user_service", "error", err))
					exitFunc(serviceOperationExitCode(err))
					return
				}
				fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.main.user_service_installed"))
				return
			}
		}
		fmt.Println(serverCLITf("server_cli.main.installing_service", "os", runtime.GOOS))
		if err := sm.Install(); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_install_service", "error", err))
			exitFunc(serviceOperationExitCode(err))
			return
		}
		if err := sm.StartAllServices(); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_start_service", "error", err))
			exitFunc(serviceOperationExitCode(err))
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.main.service_installed"))

	case "--uninstall":
		// Per AI.md PART 23 Service Uninstall Logic: stop, disable, remove the
		// unit, delete ALL data (config/data/cache/log/backup dirs + PID file),
		// delete the system user and group, then point the operator at the
		// binary. Confirmation is required before the destructive action.
		if !config.IsPrivileged() {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.main.requires_elevated_privileges"))
			exitFunc(77)
			return
		}
		accepted, err := readBooleanConfirmation(bufio.NewReader(os.Stdin), os.Stdout, i18n.TDefault("service.confirm_uninstall"), false)
		if err != nil {
			slog.Warn("failed to read uninstall confirmation", "error", err)
			return
		}
		if !accepted {
			fmt.Println(i18n.TDefault("service.uninstall_cancelled"))
			return
		}
		fmt.Println(serverCLIText("server_cli.main.uninstalling_service"))
		if err := sm.Uninstall(); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_uninstall_service", "error", err))
			exitFunc(serviceOperationExitCode(err))
			return
		}
		// Account ownership is recorded in the configuration directory, so
		// remove an app-created service account before deleting that directory.
		var cleanupErrors []error
		if err := svcmgr.DeleteSystemUser(config.InternalName); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("%s: %w", serverCLIText("server_cli.main.delete_system_user"), err))
		}
		// Step 4: delete all data directories and the PID file.
		for _, dir := range []string{
			config.GetConfigDir(), config.GetDataDir(), config.GetCacheDir(),
			config.GetLogDir(), config.GetBackupDir(),
		} {
			if dir != "" {
				if err := os.RemoveAll(dir); err != nil {
					cleanupErrors = append(cleanupErrors, fmt.Errorf("%s: %w", serverCLITf("server_cli.main.remove_directory", "path", dir), err))
				}
			}
		}
		if pidFile := config.GetPIDFile(); pidFile != "" {
			if err := os.Remove(pidFile); err != nil && !os.IsNotExist(err) {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("%s: %w", serverCLITf("server_cli.main.remove_pid_file", "path", pidFile), err))
			}
		}
		if err := errors.Join(cleanupErrors...); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.service_uninstall_incomplete", "error", err))
			exitFunc(serviceOperationExitCode(err))
			return
		}
		fmt.Println(i18n.TfDefault("service.uninstalled_remove_binary", "binary_path", config.GetBinaryPath()))

	case "start":
		fmt.Println(serverCLIText("server_cli.main.starting_service"))
		if err := sm.StartAllServices(); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_start_service", "error", err))
			exitFunc(serviceOperationExitCode(err))
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.main.service_started"))

	case "stop":
		fmt.Println(serverCLIText("server_cli.main.stopping_service"))
		if err := sm.StopAllServices(); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_stop_service", "error", err))
			exitFunc(serviceOperationExitCode(err))
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.main.service_stopped"))

	case "restart":
		fmt.Println(serverCLIText("server_cli.main.restarting_service"))
		if err := sm.RestartAllServices(); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_restart_service", "error", err))
			exitFunc(serviceOperationExitCode(err))
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.main.service_restarted"))

	case "reload":
		fmt.Println(serverCLIText("server_cli.main.reloading_service"))
		if err := sm.Reload(); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_reload_service", "error", err))
			exitFunc(serviceOperationExitCode(err))
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.main.service_reloaded"))

	case "--disable":
		status, err := sm.Status()
		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.main.service_status_unavailable")+": "+err.Error())
			exitFunc(serviceOperationExitCode(err))
			return
		}
		if status == "active" || status == "running" || status == "started" {
			fmt.Println(serverCLIText("server_cli.main.stopping_service"))
			if err := sm.StopAllServices(); err != nil {
				fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_stop_service", "error", err))
				exitFunc(serviceOperationExitCode(err))
				return
			}
		}
		fmt.Println(serverCLIText("server_cli.main.disabling_service"))
		if err := sm.Disable(); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.failed_disable_service", "error", err))
			exitFunc(serviceOperationExitCode(err))
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.main.service_disabled"))
	}
}

func reportNoUserServiceAvailable(stderr io.Writer, binary string) int {
	_, _ = fmt.Fprintln(stderr, serverCLITf("server_cli.main.no_user_service_available", "binary", binary))
	return 0
}

func serviceOperationExitCode(err error) int {
	if errors.Is(err, svcmgr.ErrNoServiceManager) {
		return 69
	}
	if errors.Is(err, os.ErrPermission) {
		return 77
	}
	return 1
}

func printServiceHelp() {
	// Per AI.md PART 23 "Service Help Output": --install is what re-enables
	// a disabled service, so there is no separate --enable action.
	fmt.Println(serverCLIText("server_cli.main.service_help"))
	status, err := svcmgr.NewServiceManager(config.DefaultServerConfig()).HelpStatus()
	if err != nil {
		unknown := serverCLIText("server_cli.main.service_status_unknown")
		fmt.Println(serverCLITf("server_cli.main.service_help_status", "installed", unknown, "state", unknown, "autostart", unknown, "pid", ""))
		fmt.Println(serverCLIText("server_cli.main.service_status_unavailable"))
		return
	}
	installed := serverCLIText("server_cli.main.service_status_not_installed")
	if status.Installed {
		installed = serverCLIText("server_cli.main.service_status_installed")
	}
	state := serverCLIText("server_cli.main.service_status_unknown")
	switch status.State {
	case "running", "active", "started":
		state = serverCLIText("server_cli.main.service_status_running")
	case "stopped", "inactive":
		state = serverCLIText("server_cli.main.service_status_stopped")
	case "disabled":
		state = serverCLIText("server_cli.main.service_status_disabled")
	}
	autostart := serverCLIText("server_cli.main.service_status_unknown")
	if status.EnabledKnown {
		autostart = serverCLIText("server_cli.main.service_status_disabled")
		if status.Enabled {
			autostart = serverCLIText("server_cli.main.service_status_enabled")
		}
	}
	pid := ""
	if state == serverCLIText("server_cli.main.service_status_running") && status.PID != "" {
		pid = "\n" + serverCLITf("server_cli.main.service_status_pid", "pid", status.PID)
	}
	fmt.Println(serverCLITf("server_cli.main.service_help_status", "installed", installed, "state", state, "autostart", autostart, "pid", pid))
}

// authorizeRestore implements the AI.md PART 8 restore authorization tiers:
// an empty database and root are always allowed; the service user
// must present a valid operator token; every other caller is denied. It is a
// pure function so the tiering can be unit tested without real root/user state.
func authorizeRestore(isEmptyDatabase, isRoot, isServiceUser bool, expectedToken, presentedToken string) error {
	switch {
	case isEmptyDatabase:
		return nil
	case isRoot:
		return nil
	case isServiceUser:
		if expectedToken == "" {
			return errors.New("no operator token is configured")
		}
		expectedSum := sha256.Sum256([]byte(expectedToken))
		presentedSum := sha256.Sum256([]byte(presentedToken))
		if presentedToken == "" || subtle.ConstantTimeCompare(expectedSum[:], presentedSum[:]) != 1 {
			return errors.New("invalid operator token")
		}
		return nil
	default:
		return errors.New("this operation requires root or the operator token")
	}
}

// readBackupPassword resolves an interactive restore password. Backup creation
// uses the configured secret and never prompts.
func printBackupEncryptionWarning() {
	fmt.Println(serverCLIText("server_cli.maintenance.backup_encryption_warning"))
}

func readBackupPassword(prompt string) string {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return ""
	}
	fmt.Print(prompt)
	passwordBytes, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return ""
	}
	return string(passwordBytes)
}

// maintenanceArg returns processArgument(i) or "" when the operator omitted it, so a
// --maintenance subcommand can print its own help instead of panicking.
func maintenanceArg(i int) string {
	if len(processArguments())+1 > i {
		return processArgument(i)
	}
	return ""
}

func maintenanceArgs(start int) []string {
	if len(processArguments()) < start {
		return nil
	}
	return append([]string(nil), processArgumentsFrom(start)...)
}

func maintenanceModeAuthorized(expectedToken string, isRoot, isServiceUser bool, presentedToken string) bool {
	if isRoot {
		return true
	}
	if !isServiceUser || expectedToken == "" || presentedToken == "" {
		return false
	}
	expected := sha256.Sum256([]byte(expectedToken))
	got := sha256.Sum256([]byte(presentedToken))
	return subtle.ConstantTimeCompare(expected[:], got[:]) == 1
}

func runMaintenance(action string) {
	helpRequested := action == "--help" || action == "help" || (action == "email" && (maintenanceArg(3) == "help" || maintenanceArg(3) == "--help"))
	switch action {
	case "pgp", "secret", "token", "data", "compliance", "scheduler":
		subcommand := maintenanceArg(3)
		helpRequested = subcommand == "" || subcommand == "help" || subcommand == "--help" || subcommand == "-h"
	case "security":
		helpRequested = true
	case "tor":
		subcommand := maintenanceArg(3)
		helpRequested = subcommand == "help" || subcommand == "--help" || subcommand == "-h"
	case "update":
		helpRequested = maintenanceArg(3) == "help" || maintenanceArg(3) == "--help"
	}
	if !helpRequested && !maintenanceUsageError(action) && (action != "data" || !maintenanceDataWritesStdout(maintenanceArgs(4))) {
		fmt.Println(display.Emoji("🔧", "[*]") + " " + serverCLITf("server_cli.maintenance.heading", "action", action))
		fmt.Println()
	}

	bm := backup.NewManager()

	switch action {
	case "backup":
		backupArgs := maintenanceArgs(3)
		if len(backupArgs) > 0 && backupArgs[0] == "test" {
			if len(backupArgs) > 2 || (len(backupArgs) == 2 && strings.HasPrefix(backupArgs[1], "-")) {
				fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.maintenance.backup_test_arguments"))
				fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.backup_test_usage", "binary", processBinaryName()))
				exitFunc(2)
				return
			}
			filename := maintenanceArg(4)
			if err := runMaintenanceBackupTest(filename); err != nil {
				fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.backup_test_failed", "error", err))
				exitFunc(1)
				return
			}
			fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.maintenance.backup_test_passed"))
			return
		}
		backupOptions, optionsErr := parseMaintenanceBackupOptions(backupArgs)
		if optionsErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.backup_options_failed", "error", optionsErr))
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.backup_usage", "binary", processBinaryName()))
			exitFunc(2)
			return
		}
		backupOptions.IncludeSSL = backupOptions.IncludeSSL || flagBackupIncludeSSL
		backupOptions.IncludeData = backupOptions.IncludeData || flagBackupIncludeData
		filename := backupOptions.Filename

		// Per AI.md PART 21: configured backup key material enables encryption;
		// backup creation never prompts.
		cfg, cfgErr := maintenanceBackupConfig(config.InitializeServerConfig)
		if cfgErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.backup_config_failed", "error", cfgErr))
			exitFunc(78)
			return
		}
		dbMgr, dbErr := database.NewDatabaseManager(config.DatabaseRuntimeConfig(cfg.Database, config.GetDatabaseDir()))
		if dbErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.backup_database_open_failed", "error", dbErr))
			exitFunc(1)
			return
		}
		defer func() {
			if err := dbMgr.Close(); err != nil {
				slog.Warn("failed to close maintenance backup database", "err", err)
			}
		}()
		if err := database.InitSchema(context.Background(), dbMgr); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.backup_database_init_failed", "error", err))
			exitFunc(1)
			return
		}
		if dbMgr.ServerDB().Driver() == "sqlite" {
			bm.SetServerDatabaseSnapshotter(dbMgr.ServerDB())
		}
		bm.SetSourceDriver(dbMgr.ServerDB().Driver())
		appSecrets, secretErr := database.ExportAppSecrets(context.Background(), dbMgr.ServerDB())
		if secretErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.backup_secrets_export_failed", "error", secretErr))
			exitFunc(1)
			return
		}
		appSecretsJSON, marshalErr := json.Marshal(appSecrets)
		if marshalErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.backup_secrets_encode_failed", "error", marshalErr))
			exitFunc(1)
			return
		}
		if err := bm.SetAppSecretsJSON(appSecretsJSON); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.backup_secrets_set_failed", "error", err))
			exitFunc(1)
			return
		}
		bm.SetIncludeSSL(backupOptions.IncludeSSL)
		bm.SetIncludeData(backupOptions.IncludeData)
		complianceEnabled := cfg.Server.Compliance.AnyEnabled()
		password := cfg.Server.Backup.EncryptionPassword
		if complianceEnabled && password == "" {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.maintenance.backup_compliance_encryption_required"))
			fmt.Fprintln(os.Stderr, "   "+serverCLIText("server_cli.maintenance.backup_compliance_password_hint"))
			exitFunc(1)
			return
		}
		if password != "" {
			fmt.Println(display.Emoji("🔐", "[ENCRYPTED]") + " " + serverCLIText("server_cli.maintenance.backup_encryption_enabled"))
			bm.SetPassword(password)
		} else {
			fmt.Println(display.Emoji("🔓", "[PLAIN]") + " " + serverCLIText("server_cli.maintenance.backup_encryption_disabled"))
			printBackupEncryptionWarning()
		}

		fmt.Println(serverCLIText("server_cli.maintenance.backup_creating"))
		// Per AI.md PART 21: every backup must pass the full verification
		// checklist immediately after creation — a failed backup is deleted
		// and any existing backups are preserved.
		var backupPath string
		var verifyResult *backup.VerificationResult
		var err error
		if password != "" {
			backupPath, verifyResult, err = bm.CreateEncryptedAndVerify(filename)
		} else {
			backupPath, verifyResult, err = bm.CreateAndVerify(filename)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.backup_failed", "error", err))
			exitFunc(1)
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLITf("server_cli.maintenance.backup_created", "path", backupPath))
		if verifyResult != nil {
			fmt.Println("   " + serverCLITf("server_cli.maintenance.backup_verified", "file", verifyResult.FileExists, "size", verifyResult.SizeValid, "checksum", verifyResult.ChecksumValid, "manifest", verifyResult.ManifestValid, "decrypt", verifyResult.DecryptValid))
		}

		// Show backup info. GetMetadata reads the manifest via a plain gzip
		// reader, so it cannot be used on an encrypted (.enc) archive.
		if !backup.IsEncrypted(backupPath) {
			metadata, err := bm.GetMetadata(backupPath)
			if err == nil {
				fmt.Println("   " + serverCLITf("server_cli.maintenance.backup_version", "version", metadata.Version))
				fmt.Println("   " + serverCLITf("server_cli.maintenance.backup_files", "count", len(metadata.Contents)))
				fmt.Println("   " + serverCLIText("server_cli.maintenance.backup_not_encrypted"))
			}
		} else {
			fmt.Println("   " + serverCLIText("server_cli.maintenance.backup_encrypted"))
		}

	case "restore":
		filename := processArgument(3)
		if filename == "" {
			var err error
			filename, err = bm.NewestFullBackupPath()
			if err != nil {
				fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_newest_backup_failed", "error", err))
				exitFunc(66)
				return
			}
		}

		// Per AI.md PART 8 Restore Authorization: restore is destructive and requires
		// authorization — an empty database or root is allowed; the service
		// user needs the operator token (server.operator_token); any other user is denied.
		authCfg, err := config.InitializeServerConfig()
		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_config_failed", "error", err))
			exitFunc(78)
			return
		}
		restoreLimits, limitsErr := backup.RestoreLimitsFromConfig(authCfg.Server.Restore)
		if limitsErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_limits_failed", "error", limitsErr))
			exitFunc(1)
			return
		}
		bm.SetRestoreLimits(restoreLimits)
		dbMgr, dbErr := database.NewDatabaseManager(config.DatabaseRuntimeConfig(authCfg.Database, config.GetDatabaseDir()))
		if dbErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_database_open_failed", "error", dbErr))
			exitFunc(1)
			return
		}
		hasRestoreResources, emptyErr := database.HasRestoreResources(context.Background(), dbMgr.ServerDB())
		closeErr := dbMgr.Close()
		if emptyErr != nil || closeErr != nil {
			failure := errors.Join(emptyErr, closeErr)
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_database_open_failed", "error", failure))
			exitFunc(1)
			return
		}
		isEmptyDatabase := !hasRestoreResources
		isRoot := config.IsPrivileged()
		isServiceUser := false
		if currentUser, userErr := user.Current(); userErr == nil {
			isServiceUser = currentUser.Username == config.InternalName
		}

		// Only the service-user tier requires an interactive prompt; the other
		// tiers are decided without any further input.
		var presentedToken string
		if isServiceUser && !isEmptyDatabase && !isRoot {
			presentedToken = readBackupPassword(serverCLIText("server_cli.maintenance.restore_operator_token_prompt"))
		}

		if authErr := authorizeRestore(isEmptyDatabase, isRoot, isServiceUser, authCfg.Server.Token, presentedToken); authErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_denied", "error", authErr))
			exitFunc(1)
			return
		}

		fmt.Println(serverCLITf("server_cli.maintenance.restore_from", "path", filename))

		// Per AI.md PART 21: restore prompts for an encrypted archive password;
		// the configured backup password is never used to restore.
		isEncryptedFile := backup.IsEncrypted(filename)
		var password string
		var scheduledBackupPassword string
		if isEncryptedFile {
			password = backupPasswordFromEnvironment()
			if password == "" {
				password = readBackupPassword(serverCLIText("server_cli.maintenance.restore_password_prompt"))
			}
			if password == "" {
				fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.maintenance.restore_password_required"))
				fmt.Fprintln(os.Stderr, "   "+serverCLIText("server_cli.maintenance.restore_password_hint"))
				exitFunc(1)
				return
			}
			bm.SetPassword(password)
			environmentPassword, environmentSet := newScheduledBackupPasswordFromEnvironment()
			scheduledBackupPassword, err = resolveScheduledBackupPassword(environmentPassword, environmentSet,
				func() string {
					return readBackupPassword(serverCLIText("server_cli.maintenance.restore_new_password_prompt"))
				},
				func() string {
					return readBackupPassword(serverCLIText("server_cli.maintenance.restore_new_password_confirm"))
				},
			)
			if err != nil {
				fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+err.Error())
				exitFunc(1)
				return
			}
		}

		// Per AI.md PART 21: every check in the restore verification checklist
		// must pass before the restore proceeds.
		fmt.Println(serverCLIText("server_cli.maintenance.restore_verifying"))
		verifyResult, err := bm.VerifyBackup(filename)
		if err != nil || verifyResult == nil || !verifyResult.AllPassed {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.maintenance.restore_verification_failed"))
			if err != nil {
				fmt.Fprintln(os.Stderr, "   "+serverCLITf("server_cli.maintenance.restore_verification_error", "error", err))
			}
			if verifyResult != nil {
				for _, verifyErr := range verifyResult.Errors {
					fmt.Fprintln(os.Stderr, "   - "+serverCLITf("server_cli.maintenance.restore_verification_item", "error", verifyErr))
				}
			}
			exitFunc(1)
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.maintenance.restore_verification_ok"))
		versionMismatches, versionErr := backupRestoreVersionMismatches(bm, filename, config.Version)
		if versionErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_verification_error", "error", versionErr))
			exitFunc(1)
			return
		}
		for _, backupVersion := range versionMismatches {
			fmt.Fprintln(os.Stderr, display.Emoji("⚠️", "[WARN]")+" "+serverCLITf("server_cli.maintenance.restore_version_mismatch", "backup_version", backupVersion, "current_version", config.Version))
		}

		// Confirm restore
		confirmed, err := readBooleanConfirmation(bufio.NewReader(os.Stdin), os.Stdout, serverCLIText("server_cli.maintenance.restore_confirm"), false)
		if err != nil {
			slog.Warn("failed to read restore confirmation", "error", err)
			return
		}
		if !confirmed {
			fmt.Println(serverCLIText("server_cli.maintenance.restore_cancelled"))
			return
		}
		restoreDB, dbErr := database.NewDatabaseManager(config.DatabaseRuntimeConfig(authCfg.Database, config.GetDatabaseDir()))
		if dbErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_database_open_failed", "error", dbErr))
			exitFunc(1)
			return
		}
		if err := database.InitSchema(context.Background(), restoreDB); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_database_init_failed", "error", err))
			if closeErr := restoreDB.Close(); closeErr != nil {
				slog.Warn("failed to close restore database after schema error", "err", closeErr)
			}
			exitFunc(1)
			return
		}
		if restoreDB.ServerDB().Driver() == "sqlite" {
			bm.SetServerDatabaseSnapshotter(restoreDB.ServerDB())
		}
		preRestoreSecrets, secretErr := database.ExportAppSecrets(context.Background(), restoreDB.ServerDB())
		if secretErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_secrets_export_failed", "error", secretErr))
			exitFunc(1)
			return
		}
		preRestoreSecretsJSON, marshalErr := json.Marshal(preRestoreSecrets)
		if marshalErr != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_secrets_encode_failed", "error", marshalErr))
			exitFunc(1)
			return
		}
		if err := bm.SetAppSecretsJSON(preRestoreSecretsJSON); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_secrets_set_failed", "error", err))
			exitFunc(1)
			return
		}
		if restoreDB.ServerDB().Driver() != "sqlite" {
			bm.SetRemoteKeyMaterialCheck(func(ctx context.Context, archivedSecrets []byte, stagedConfigDir string) ([]string, error) {
				return remoteRestoreKeyMaterialMismatches(ctx, restoreDB.ServerDB(), preRestoreSecrets, archivedSecrets, stagedConfigDir)
			})
		}
		if isEncryptedFile {
			bm.SetRestorePreparation(func(configDir string) error {
				return prepareRestoredBackupPassword(configDir, scheduledBackupPassword)
			})
		}
		bm.SetAppSecretsRestorer(func(ctx context.Context, data []byte, sqliteDatabasePath string) error {
			var secrets []database.AppSecret
			if err := json.Unmarshal(data, &secrets); err != nil {
				return fmt.Errorf("decode app_secrets.json: %w", err)
			}
			restoredConfig, err := config.LoadServerConfigFromFile(config.GetConfigPath())
			if err != nil {
				return fmt.Errorf("load restored database configuration: %w", err)
			}
			restoredDB, err := database.NewDatabaseManager(config.DatabaseRuntimeConfig(restoredConfig.Database, config.GetDatabaseDir()))
			if err != nil {
				return fmt.Errorf("open restored database for secrets: %w", err)
			}
			if err := database.InitSchema(ctx, restoredDB); err != nil {
				return errors.Join(fmt.Errorf("initialize restored database for secrets: %w", err), restoredDB.Close())
			}
			remote := restoredDB.ServerDB().Driver() != "sqlite"
			if remote && sqliteDatabasePath != "" {
				_, err = database.RestoreServerDatabaseFromSQLite(ctx, sqliteDatabasePath, restoredDB.ServerDB(), secrets)
				closeErr := restoredDB.Close()
				if restoreErr := errors.Join(err, closeErr); restoreErr != nil {
					return restoreErr
				}
				if err := removeSQLiteRestoreSnapshot(sqliteDatabasePath); err != nil {
					return err
				}
				return nil
			}
			onlyIfEmpty := remote
			importErr := database.ImportAppSecrets(ctx, restoredDB.ServerDB(), secrets, onlyIfEmpty)
			closeErr := restoredDB.Close()
			return errors.Join(importErr, closeErr)
		})
		bm.SetBeforeRestore(func() error {
			err := restoreDB.Close()
			restoreDB = nil
			return err
		})
		defer func() {
			if restoreDB != nil {
				if err := restoreDB.Close(); err != nil {
					slog.Warn("failed to close restore database", "err", err)
				}
			}
		}()

		fmt.Println(serverCLIText("server_cli.maintenance.restore_running"))
		if isEncryptedFile {
			err = bm.RestoreEncrypted(filename)
		} else {
			err = bm.Restore(filename)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.restore_failed", "error", err))
			exitFunc(1)
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.maintenance.restore_succeeded"))
		startCommand, commandErr := svcmgr.NewServiceManager(authCfg).StartCommand()
		if commandErr != nil {
			slog.Warn("could not detect service start command after restore", "err", commandErr)
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.maintenance.restore_start_command_unavailable"))
		} else {
			fmt.Println(restoreStartCommandLine(startCommand, nil))
		}

	// Per AI.md PART 22: --maintenance update [cmd] is an alias for
	// --update [cmd] and accepts the same subcommands, defaulting to "yes"
	case "update":
		sub := "yes"
		if len(processArguments()) > 2 {
			sub = processArgument(3)
		}
		runUpdate(sub)

	case "mode":
		requestedMode := maintenanceArg(3)
		if maintenanceUsageError(action) {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.maintenance.mode_expected"))
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.mode_usage", "binary", processBinaryName()))
			exitFunc(2)
			return
		}
		cfg, err := config.InitializeServerConfig()
		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.mode_config_failed", "error", err))
			exitFunc(78)
			return
		}
		currentUser, userErr := user.Current()
		isServiceUser := userErr == nil && currentUser.Username == config.InternalName
		presentedToken := ""
		if isServiceUser && !config.IsPrivileged() {
			presentedToken = readBackupPassword(serverCLIText("server_cli.maintenance.restore_operator_token_prompt"))
		}
		if !maintenanceModeAuthorized(cfg.Server.Token, config.IsPrivileged(), isServiceUser, presentedToken) {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.maintenance.mode_denied"))
			exitFunc(1)
			return
		}
		if config.IsPrivileged() {
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.maintenance.mode_security_warning"))
		}
		cfg.Server.Mode = requestedMode
		if err := cfg.SaveServerConfigToFile(config.GetConfigPath()); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.mode_save_failed", "error", err))
			exitFunc(1)
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLITf("server_cli.maintenance.mode_configured", "mode", requestedMode))
		fmt.Println("   " + serverCLIText("server_cli.maintenance.mode_restart_hint"))

	// Per AI.md PART 11 "Secret Rotation" (AI.md:14034):
	// --maintenance secret rotate {installation_secret|encryption_key}
	case "secret":
		runMaintenanceSecret(maintenanceArg(3), maintenanceArg(4))

	// Per AI.md PART 11 (AI.md:11864): --maintenance token list|revoke <prefix>
	case "token":
		runMaintenanceToken(maintenanceArg(3), maintenanceArg(4))

	// Per AI.md PART 12: owner-scoped data export and deletion use --owner.
	case "data":
		runMaintenanceData(maintenanceArg(3), maintenanceArgs(4))

	// Per AI.md PART 12 "Compliance Routes": --maintenance compliance report
	case "compliance":
		runMaintenanceCompliance(maintenanceArg(3))

	case "security":
		runMaintenanceSecurity(maintenanceArg(3), maintenanceArgs(4))

	case "email":
		runMaintenanceEmail(maintenanceArg(3), maintenanceArgs(4))

	case "scheduler":
		runMaintenanceScheduler(maintenanceArg(3), maintenanceArg(4))
	case "config":
		runMaintenanceConfig(maintenanceArg(3))
	case "tor":
		runTor(maintenanceArgs(3))

	case "setup":
		// Per AI.md PART 8: setup initializes missing first-run state or provides
		// root-only, read-only recovery guidance for an existing configuration.
		configPath := config.GetConfigPath()
		cfg, err := config.LoadServerConfigFromFile(configPath)
		isFirstRun := errors.Is(err, os.ErrNotExist)
		if isFirstRun {
			cfg, err = config.InitializeServerConfig()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.maintenance.setup_config_failed", "error", err))
			exitFunc(78)
			return
		}
		isFirstRun = cfg.IsFirstRun()
		isRoot := config.IsPrivileged()

		if !isFirstRun && !isRoot {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.maintenance.setup_already_completed"))
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.maintenance.setup_reconfigure"))
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.maintenance.setup_reconfigure_edit"))
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.setup_reconfigure_command", "binary", processBinaryName()))
			exitFunc(1)
			return
		}

		if !isFirstRun {
			fmt.Println(serverCLIText("server_cli.maintenance.setup_already_completed"))
			fmt.Println(serverCLIText("server_cli.maintenance.setup_reconfigure_edit"))
			fmt.Println(serverCLITf("server_cli.maintenance.setup_config_path", "path", configPath))
			return
		}

		fmt.Println(serverCLITf("server_cli.maintenance.setup_config_path", "path", configPath))

	case "pgp":
		// Per AI.md PART 8 and SECURITY.txt spec: PGP keypair management
		// Subcommands: generate, rotate, publish, export, import, delete
		pgpAction := ""
		if len(processArguments()) > 2 {
			pgpAction = processArgument(3)
		}

		switch pgpAction {
		case "generate":
			runPGPGenerate()

		case "rotate":
			runPGPRotate()

		case "publish":
			runPGPPublish()

		case "export":
			keyType := ""
			if len(processArguments()) > 3 {
				keyType = processArgument(4)
			}
			exportPath := ""
			if len(processArguments()) > 4 {
				exportPath = processArgument(5)
			}
			switch keyType {
			case "public":
				runPGPExportPublic(exportPath)
			case "private":
				runPGPExportPrivate(exportPath)
			default:
				fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.pgp.export_key_type_required"))
				fmt.Fprintln(os.Stderr, serverCLITf("server_cli.pgp.export_usage", "project", config.ProjectName))
				exitFunc(2)
			}

		case "import":
			importFile := ""
			if len(processArguments()) > 3 {
				importFile = processArgument(4)
			}
			runPGPImport(importFile)

		case "delete":
			runPGPDelete()

		case "help", "--help", "":
			fmt.Println(serverCLITf("server_cli.pgp.help", "project", config.ProjectName, "config_dir", config.GetConfigDir()))

		default:
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.pgp.unknown_action", "action", pgpAction))
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.pgp.valid_actions"))
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.pgp.help_usage", "binary", processBinaryName()))
			exitFunc(2)
		}

	// Help text follows AI.md PART 8 "Maintenance Help Output" (AI.md:31554)
	// verbatim, extended with the pgp/secret/token/data/compliance actions
	// that the frozen --maintenance flag list (AI.md:10204) also carries.
	case "--help", "help":
		if _, err := fmt.Fprintln(os.Stdout, serverCLITf("server_cli.maintenance.help_full", "binary", processBinaryName(), "backup_dir", config.GetBackupDir())); err != nil {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.error", "error", err))
			exitFunc(1)
		}

	default:
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.unknown_action", "action", action))
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.help_usage", "binary", processBinaryName()))
		exitFunc(2)
	}
}

func removeSQLiteRestoreSnapshot(path string) error {
	for _, snapshotPath := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(snapshotPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove SQLite snapshot after restoring remote database: %w", err)
		}
	}
	return nil
}

func maintenanceUsageError(action string) bool {
	switch action {
	case "backup":
		args := maintenanceArgs(3)
		if len(args) > 0 && args[0] == "test" {
			return len(args) > 2 || (len(args) == 2 && strings.HasPrefix(args[1], "-"))
		}
		_, err := parseMaintenanceBackupOptions(args)
		return err != nil
	case "restore":
		return len(processArguments()) < 2
	case "update":
		subcommand := maintenanceArg(3)
		if subcommand == "branch" {
			branch := updateBranchArg()
			return branch == "" || !update.IsValidBranch(branch)
		}
		return subcommand != "" && subcommand != "check" && subcommand != "yes" && subcommand != "help" && subcommand != "--help"
	case "pgp":
		subcommand := maintenanceArg(3)
		if subcommand == "export" {
			keyType := maintenanceArg(4)
			if keyType != "public" && keyType != "private" {
				return true
			}
			return keyType == "private" && maintenanceArg(5) == ""
		}
		if subcommand == "import" {
			return maintenanceArg(4) == ""
		}
		return subcommand != "" && subcommand != "generate" && subcommand != "rotate" && subcommand != "publish" && subcommand != "export" && subcommand != "import" && subcommand != "delete" && subcommand != "help" && subcommand != "--help"
	case "email":
		subcommand := maintenanceArg(3)
		if subcommand == "" || subcommand == "help" || subcommand == "--help" {
			return false
		}
		if subcommand != "test" {
			return true
		}
		_, _, err := parseMaintenanceEmailArgs(maintenanceArgs(4))
		return err != nil
	case "secret":
		subcommand, name := maintenanceArg(3), maintenanceArg(4)
		if subcommand == "" || subcommand == "help" || subcommand == "--help" {
			return false
		}
		return subcommand != "rotate" || (name != database.SecretInstallation && name != "encryption_key")
	case "token":
		subcommand, prefix := maintenanceArg(3), maintenanceArg(4)
		if subcommand == "" || subcommand == "help" || subcommand == "--help" {
			return false
		}
		return subcommand != "list" && (subcommand != "revoke" || prefix == "")
	case "data":
		subcommand := maintenanceArg(3)
		if subcommand == "" || subcommand == "help" || subcommand == "--help" || subcommand == "-h" {
			return false
		}
		if subcommand != "export" && subcommand != "delete" {
			return true
		}
		flags, err := parseDataActionFlags(subcommand, maintenanceArgs(4))
		return err != nil || flags.help || flags.ownerPrefix == "" || (subcommand == "export" && flags.yes) || (subcommand == "delete" && flags.output != "")
	case "compliance":
		subcommand := maintenanceArg(3)
		return subcommand != "" && subcommand != "help" && subcommand != "--help" && subcommand != "report"
	case "scheduler":
		subcommand, taskID := maintenanceArg(3), maintenanceArg(4)
		if subcommand == "" || subcommand == "help" || subcommand == "--help" {
			return false
		}
		needsID := subcommand == "show" || subcommand == "run" || subcommand == "enable" || subcommand == "disable" || subcommand == "history"
		return subcommand != "list" && !needsID || needsID != (taskID != "")
	case "security":
		return false
	case "mode":
		requestedMode := maintenanceArg(3)
		return (requestedMode != "production" && requestedMode != "development" && requestedMode != "debug") || len(processArguments()) != 3
	case "tor":
		args := make([]string, 0, len(processArguments())+1)
		for _, arg := range maintenanceArgs(3) {
			if arg != "--yes" {
				args = append(args, arg)
			}
		}
		if len(args) == 0 {
			return true
		}
		if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
			return false
		}
		switch args[0] {
		case "status", "validate", "restart", "regenerate":
			return len(args) != 1
		case "import-keys":
			return len(args) != 2
		case "vanity":
			if len(args) < 2 {
				return true
			}
			switch args[1] {
			case "start":
				_, _, err := parseTorVanityStartArgs(args[2:])
				return err != nil
			case "apply":
				return len(args) > 3
			case "stop":
				return len(args) > 2
			default:
				return true
			}
		default:
			return true
		}
	case "--help", "help", "setup", "":
		return false
	default:
		return true
	}
}

// updateBranchArg returns the value following the "branch" subcommand token on
// the command line. It scans os.Args so both invocation forms work:
// "--update branch beta" and the "--maintenance update branch beta" alias.
func updateBranchArg() string {
	arguments := processArguments()
	for index, argument := range arguments {
		if argument == "branch" && index+1 < len(arguments) {
			return arguments[index+1]
		}
	}
	return ""
}

// configuredUpdateBranch returns the release channel from server.yml.
// The config file is the single source of truth for the channel per AI.md
// PART 22; an unreadable config falls back to the stable default.
func configuredUpdateBranch() string {
	cfg, err := config.LoadServerConfigFromFile(config.GetConfigPath())
	if err != nil {
		return update.BranchStable
	}
	return update.NormalizeBranch(cfg.Server.Update.Branch)
}

func runUpdate(subCmd string) {
	fmt.Println(display.Emoji("🔄", "[UPDATE]") + " " + serverCLIText("server_cli.update.heading"))
	fmt.Println()

	um := update.NewManager()

	switch subCmd {
	case "check":
		branch := configuredUpdateBranch()
		fmt.Println(serverCLIText("server_cli.update.checking"))
		fmt.Println(serverCLITf("server_cli.update.current_version", "version", config.Version))
		fmt.Println(serverCLITf("server_cli.update.channel", "channel", branch))
		fmt.Println()

		// Per AI.md PART 22: a manual check always sees the true latest
		// release; defer_days gates only the scheduled update_check task
		info, err := um.CheckForUpdates(branch)
		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.update.check_failed", "error", err))
			exitFunc(1)
			return
		}
		if err := persistSuccessfulUpdateCheck(info, branch); err != nil {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.update.check_failed", "error", err))
			exitFunc(1)
			return
		}

		if !info.Available {
			fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.update.latest"))
		} else {
			fmt.Println(serverCLITf("server_cli.update.new_version", "version", info.LatestVersion))
			fmt.Println(serverCLITf("server_cli.update.published", "date", localizedformat.FormatDateInZone(info.PublishedAt, serverCLILanguage(), localizedformat.ClientLocation())))
			if info.AssetSize > 0 {
				fmt.Println(serverCLITf("server_cli.update.size", "size", fmt.Sprintf("%.1f", float64(info.AssetSize)/(1024*1024))))
			}
			fmt.Println()
			fmt.Println(serverCLIText("server_cli.update.release_notes"))
			fmt.Println(info.ReleaseNotes)
			fmt.Println()
			fmt.Println(serverCLITf("server_cli.update.install_hint", "binary", processBinaryName()))
		}

	case "yes", "":
		branch := configuredUpdateBranch()
		fmt.Println(serverCLIText("server_cli.update.checking"))
		fmt.Println(serverCLITf("server_cli.update.channel", "channel", branch))
		info, err := um.CheckForUpdates(branch)
		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.update.check_failed", "error", err))
			exitFunc(1)
			return
		}

		if !info.Available {
			fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.update.latest"))
			return
		}

		if info.DownloadURL == "" {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.update.no_binary", "version", info.LatestVersion, "os", runtime.GOOS, "arch", runtime.GOARCH))
			exitFunc(1)
			return
		}

		fmt.Println(serverCLITf("server_cli.update.downloading", "version", info.LatestVersion))

		downloadPath, err := um.DownloadUpdate(info.DownloadURL, func(downloaded, total int64) {
			if total > 0 {
				pct := float64(downloaded) / float64(total) * 100
				fmt.Print("\r" + serverCLITf("server_cli.update.progress", "percent", fmt.Sprintf("%.1f", pct)))
			}
		})
		fmt.Println()

		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.update.download_failed", "error", err))
			notifyManualUpdateFailure(config.Version, info.LatestVersion, "download", "release download failed")
			exitFunc(1)
			return
		}

		fmt.Println(serverCLIText("server_cli.update.installing"))
		if err := um.InstallUpdate(downloadPath, info.AssetName, info.ChecksumURL, info.LatestVersion); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.update.install_failed", "error", err))
			stage, reason := "replace", "binary installation failed"
			if strings.Contains(strings.ToLower(err.Error()), "checksum") {
				stage, reason = "checksum", "release checksum verification failed"
			}
			notifyManualUpdateFailure(config.Version, info.LatestVersion, stage, reason)
			exitFunc(1)
			return
		}

		fmt.Println(serverCLIText("server_cli.update.restarting"))
		// The installed candidate must become ready before success is reported;
		// the update manager supervises service restart and rollback.
		if err := um.RestartAfterUpdate(info.LatestVersion); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("⚠️", "[WARN]")+" "+serverCLITf("server_cli.update.restart_failed", "error", err))
			if !strings.Contains(err.Error(), "rolled back after readiness timeout") {
				stage, reason := "replace", "supervised update restart failed"
				if strings.Contains(strings.ToLower(err.Error()), "rollback") || strings.Contains(strings.ToLower(err.Error()), "previous binary") {
					stage, reason = "rollback", "previous binary recovery failed"
				}
				notifyManualUpdateFailure(config.Version, info.LatestVersion, stage, reason)
			}
			exitFunc(1)
			return
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.update.installed"))

	case "branch":
		branch := updateBranchArg()
		if branch == "" {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLIText("server_cli.update.branch_required"))
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.update.branch_usage", "binary", processBinaryName()))
			exitFunc(2)
			return
		}
		if !update.IsValidBranch(branch) {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.update.invalid_branch", "branch", branch))
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.update.valid_branches"))
			exitFunc(2)
			return
		}

		// Per AI.md PART 22: the config file is the single source of truth for
		// the channel; there is no separate CLI-side state
		configPath := config.GetConfigPath()
		cfg, err := config.LoadServerConfigFromFile(configPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.update.load_config_failed", "path", configPath, "error", err))
			exitFunc(78)
			return
		}
		branch = update.NormalizeBranch(branch)
		cfg.Server.Update.Branch = branch
		if err := cfg.SaveServerConfigToFile(configPath); err != nil {
			fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.update.write_config_failed", "path", configPath, "error", err))
			exitFunc(1)
			return
		}

		descriptions := map[string]string{
			"stable": serverCLIText("server_cli.update.channel_stable"),
			"beta":   serverCLIText("server_cli.update.channel_beta"),
			"devel":  serverCLIText("server_cli.update.channel_devel"),
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLITf("server_cli.update.branch_set", "description", descriptions[branch]))
		fmt.Println("   " + serverCLITf("server_cli.update.branch_written", "path", configPath))

	case "help", "--help":
		fmt.Println(serverCLIText("server_cli.update.help_heading"))
		fmt.Println()
		fmt.Println(serverCLIText("server_cli.update.help_check"))
		fmt.Println(serverCLIText("server_cli.update.help_yes"))
		fmt.Println(serverCLIText("server_cli.update.help_branch"))
		fmt.Println(serverCLIText("server_cli.update.help_help"))
		fmt.Println()
		fmt.Println(serverCLIText("server_cli.update.help_examples"))
		fmt.Println(serverCLITf("server_cli.update.example_check", "binary", processBinaryName()))
		fmt.Println(serverCLITf("server_cli.update.example_yes", "binary", processBinaryName()))
		fmt.Println(serverCLITf("server_cli.update.example_branch", "binary", processBinaryName()))

	default:
		fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.update.unknown_action", "action", subCmd))
		fmt.Fprintln(os.Stderr, serverCLIText("server_cli.update.valid_actions"))
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.update.usage", "binary", processBinaryName()))
		exitFunc(2)
	}
}

func notifyManualUpdateFailure(previousVersion, attemptedVersion, stage, reason string) {
	cfg, err := config.LoadServerConfigFromFile(config.GetConfigPath())
	if err != nil || cfg == nil {
		return
	}
	mailer, configured, err := email.BootstrapMailer(cfg)
	if err != nil || !configured || mailer == nil {
		return
	}
	detail := fmt.Sprintf("previous_version=%s; attempted_version=%s; %s", previousVersion, attemptedVersion, reason)
	if err := mailer.SendUpdateFailed(attemptedVersion, stage, detail); err != nil {
		slog.Error("failed to send manual update failure notification", "err", err)
	}
}

func persistSuccessfulUpdateCheck(info *update.UpdateInfo, branch string) error {
	if info == nil {
		return errors.New("update check returned no result")
	}
	cfg, err := config.LoadServerConfigFromFile(config.GetConfigPath())
	if err != nil {
		return fmt.Errorf("load database configuration: %w", err)
	}
	manager, err := database.NewDatabaseManager(config.DatabaseRuntimeConfig(cfg.Database, config.GetDatabaseDir()))
	if err != nil {
		return fmt.Errorf("open server database: %w", err)
	}
	defer func() {
		if closeErr := manager.Close(); closeErr != nil {
			slog.Error("failed to close update state database", "err", closeErr)
		}
	}()
	if err := database.InitSchema(context.Background(), manager); err != nil {
		return fmt.Errorf("initialize server database: %w", err)
	}
	return manager.ServerDB().SaveUpdateCheckState(context.Background(), database.UpdateCheckState{
		Branch:         update.NormalizeBranch(branch),
		CurrentVersion: info.CurrentVersion,
		LatestVersion:  info.LatestVersion,
		Available:      info.Available,
		CheckedAt:      time.Now().UTC(),
	})
}

// buildListenURLs builds the list of URLs the server is listening on
func buildListenURLs(cfg *config.ServerConfig) []string {
	var urls []string
	if cfg == nil {
		return urls
	}
	// Primary HTTP URL - use GetHTTPPort which resolves port 0 based on environment
	// Per AI.md PART 27: Container defaults to port 80, local dev to random 64xxx
	port := cfg.Server.GetHTTPPort()
	httputil.ConfigureStartupURLResolverForPorts(cfg, port, cfg.Server.HTTPSPort)
	if cfg.Server.HTTPSPort == 0 && (cfg.Server.SSL.Enabled || port == 443) {
		if address, ok := httputil.BuildStartupURLForListener("", true); ok {
			urls = append(urls, address)
		}
	} else {
		if port > 0 {
			if address, ok := httputil.BuildStartupURLForListener("", false); ok {
				urls = append(urls, address)
			}
		}
	}

	// Add HTTPS if configured
	if cfg.Server.HTTPSPort > 0 {
		if address, ok := httputil.BuildStartupURLForListener("", true); ok {
			urls = append(urls, address)
		}
	}

	// Add Tor onion address if available
	if cfg.Server.Tor.Enabled && cfg.Server.Tor.OnionAddress != "" {
		urls = append(urls, fmt.Sprintf("http://%s", cfg.Server.Tor.OnionAddress))
	}

	return urls
}

// ============================================================
// ============================================================
// Daemonize (per AI.md PART 8)
// ============================================================

func daemonize() error {
	// Windows doesn't support traditional Unix daemonization
	if runtime.GOOS == "windows" {
		fmt.Fprintln(os.Stderr, serverCLIText("server_cli.main.daemon_unsupported_windows"))
		fmt.Fprintln(os.Stderr, serverCLIText("server_cli.main.daemon_windows_service_hint"))
		// Continue in foreground on Windows
		return nil
	}

	// Already daemonized? Check if parent is init (PID 1)
	if os.Getppid() == 1 {
		return nil
	}

	// Check if we're already a daemon child
	if os.Getenv("_DAEMON_CHILD") == "1" {
		return nil
	}

	// Get executable path
	execPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("getting executable path: %w", err)
	}

	// Build command with same args (minus --daemon to prevent loop)
	args := filterDaemonFlag(processArguments())

	cmd := exec.Command(execPath, args...)
	cmd.Env = append(os.Environ(), "_DAEMON_CHILD=1")
	configureDaemonCommand(cmd)

	// Detach from parent's file descriptors
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil

	// Start child process
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting daemon: %w", err)
	}

	// Parent exits, child continues
	fmt.Println(serverCLITf("server_cli.main.daemon_started", "pid", cmd.Process.Pid))
	exitFunc(0)
	return nil
}

// filterDaemonFlag removes --daemon from args to prevent infinite loop
// Per AI.md PART 8: Only -h and -v may have short flags, so no -d
func filterDaemonFlag(args []string) []string {
	filtered := make([]string, 0, len(args))
	for _, arg := range args {
		if arg != "--daemon" {
			filtered = append(filtered, arg)
		}
	}
	return filtered
}

// ============================================================
// Shell Integration (per AI.md PART 8)
// ============================================================

// runShell handles shell integration commands
// Per AI.md PART 8: --shell completions [SHELL], --shell init [SHELL]
func runShell(subCmd string) {
	binaryName := processBinaryName()

	// Determine shell type
	shell := detectShell()
	if len(processArguments()) > 2 {
		shell = processArgument(3)
	}

	switch subCmd {
	case "completions":
		printCompletions(binaryName, shell)
	case "init":
		printShellInit(binaryName, shell)
	case "help", "--help":
		printShellHelp(binaryName)
	default:
		fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.unknown_shell_action", "action", subCmd))
		fmt.Fprintln(os.Stderr, serverCLIText("server_cli.main.valid_shell_actions"))
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.shell_usage", "binary", binaryName))
		exitFunc(2)
	}
}

// detectShell detects the current shell from environment
func detectShell() string {
	// Check SHELL environment variable
	shell := os.Getenv("SHELL")
	if shell != "" {
		shell = filepath.Base(shell)
		if idx := strings.LastIndex(shell, "\\"); idx >= 0 {
			shell = shell[idx+1:]
		}
		return strings.TrimSuffix(strings.ToLower(shell), ".exe")
	}

	// Check parent process on Unix
	if runtime.GOOS != "windows" {
		// Default to bash
		return "bash"
	}

	// Windows default
	return "powershell"
}

// printCompletions prints shell completions script
func printCompletions(binaryName, shell string) {
	languageChoices := strings.Join(i18n.DefaultSupportedLanguages(), " ")
	powershellLanguageChoices := "'" + strings.Join(i18n.DefaultSupportedLanguages(), "','") + "'"
	switch shell {
	case "bash":
		writeShellOutput(localizeCompletionScript(fmt.Sprintf(`@@server_cli.completions.bash_header@@
@@server_cli.completions.bash_setup@@

_%s_completions() {
    local cur prev opts
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"

    if [[ "${COMP_WORDS[1]}" == "--maintenance" ]]; then
        case "${COMP_WORDS[2]}" in
            email)
                case "${prev}" in
                    email) COMPREPLY=( $(compgen -W "test" -- "${cur}") ); return 0 ;;
                    test) COMPREPLY=( $(compgen -W "--to --dry-run" -- "${cur}") ); return 0 ;;
                esac
                ;;
            backup)
                COMPREPLY=( $(compgen -W "--include-ssl --include-data test" -- "${cur}") )
                return 0
                ;;
            scheduler)
                if [[ "${prev}" == "scheduler" ]]; then
                    COMPREPLY=( $(compgen -W "list show run enable disable history" -- "${cur}") ); return 0
                fi
                ;;
            security)
                case "${prev}" in
                    security) COMPREPLY=( $(compgen -W "list show export update" -- "${cur}") ); return 0 ;;
                    list) COMPREPLY=( $(compgen -W "--status" -- "${cur}") ); return 0 ;;
                    export) COMPREPLY=( $(compgen -W "--output" -- "${cur}") ); return 0 ;;
                    update) COMPREPLY=( $(compgen -W "--status --comment --disclosure-date --severity" -- "${cur}") ); return 0 ;;
                    --status) COMPREPLY=( $(compgen -W "received triaged confirmed patching disclosed wont_fix" -- "${cur}") ); return 0 ;;
                    --severity) COMPREPLY=( $(compgen -W "critical high medium low informational" -- "${cur}") ); return 0 ;;
                esac
                ;;
            tor)
                case "${prev}" in
                    tor) COMPREPLY=( $(compgen -W "status validate restart regenerate vanity import-keys --help" -- "${cur}") ); return 0 ;;
                    vanity) COMPREPLY=( $(compgen -W "start stop apply" -- "${cur}") ); return 0 ;;
                esac
                ;;
        esac
    fi

    opts="--help --version --status --daemon --debug"
    opts="$opts --mode --config --data --cache --log --backup --pid --address --port --baseurl --color --lang"
    opts="$opts --service --maintenance --update --shell"

    case "${prev}" in
        vanity)
            COMPREPLY=( $(compgen -W "start apply" -- ${cur}) )
            return 0
            ;;
        --service)
            COMPREPLY=( $(compgen -W "start stop restart reload --install --uninstall --disable --help" -- ${cur}) )
            return 0
            ;;
        --maintenance)
			COMPREPLY=( $(compgen -W "backup restore update mode setup pgp security secret token data compliance scheduler config email tor help" -- ${cur}) )
            return 0
            ;;
        --update)
            COMPREPLY=( $(compgen -W "check yes branch" -- ${cur}) )
            return 0
            ;;
        --shell)
            COMPREPLY=( $(compgen -W "completions init --help" -- ${cur}) )
            return 0
            ;;
        --mode)
			COMPREPLY=( $(compgen -W "production development debug" -- ${cur}) )
            return 0
            ;;
        --color)
            COMPREPLY=( $(compgen -W "auto on off" -- "${cur}") )
            return 0
            ;;
        --lang)
            COMPREPLY=( $(compgen -W "%s" -- "${cur}") )
            return 0
            ;;
        --config|--data|--cache|--log|--backup)
            COMPREPLY=( $(compgen -d -- ${cur}) )
            return 0
            ;;
        --pid)
            COMPREPLY=( $(compgen -f -- ${cur}) )
            return 0
            ;;
    esac

    COMPREPLY=( $(compgen -W "${opts}" -- ${cur}) )
}
complete -F _%s_completions %s
`, binaryName, languageChoices, binaryName, binaryName), shell))

	case "zsh":
		writeShellOutput(localizeCompletionScript(fmt.Sprintf(`#compdef %s
@@server_cli.completions.zsh_header@@
@@server_cli.completions.zsh_setup@@

_%s() {
    local -a commands
    local -a opts

    opts=(
        '--help[Show help message]'
        '-h[Show help message]'
        '--version[Show version]'
        '-v[Show version]'
        '--status[Show server status]'
        '--daemon[Run as daemon]'
        '--debug[Enable debug mode]'
		'--mode[Application mode]:mode:(production development debug)'
        '--config[Config directory]:directory:_files -/'
        '--data[Data directory]:directory:_files -/'
        '--cache[Cache directory]:directory:_files -/'
        '--log[Log directory]:directory:_files -/'
        '--backup[Backup directory]:directory:_files -/'
        '--pid[PID file]:file:_files'
        '--address[Listen address]:address:'
        '--port[Listen port(s), HTTP,HTTPS / HTTP:HTTPS, or 0:HTTPS]:port:'
        '--baseurl[URL path prefix]:path:'
        '--color[Color output]:mode:(auto on off)'
        '--lang[Language for output]:language:(%s)'
        '--service[Service management]:action:(start stop restart reload --install --uninstall --disable --help)'
        '--maintenance[Maintenance]:action:(backup restore update mode setup pgp security secret token data compliance scheduler config email tor help)'
        '--update[Update management]:action:(check yes branch)'
        '--shell[Shell integration]:subcommand:(completions init --help)'
    )

    if [[ $words[2] == --maintenance && $words[3] == backup ]]; then
        opts+=( '--include-ssl[Include config SSL files]' '--include-data[Include data files]' 'test[Verify a backup without restoring]' )
    elif [[ $words[2] == tor && $words[3] == vanity ]]; then
        opts+=( 'start[Start vanity search]' 'stop[Stop vanity search]' 'apply[Apply a found candidate]' )
    elif [[ $words[2] == tor ]]; then
        opts+=(
            'status[View Tor hidden service status]'
            'validate[Validate Tor configuration]'
            'restart[Restart the Tor process]'
            'regenerate[Regenerate the .onion address]'
            'vanity[Manage vanity address search]'
            'import-keys[Import an existing Tor key directory]'
            '--help[Show Tor maintenance help]'
        )
    elif [[ $words[2] == --maintenance && $words[3] == security && $words[4] == list ]]; then
        opts+=( '--status[Filter by status]:status:(received triaged confirmed patching disclosed wont_fix)' )
    elif [[ $words[2] == --maintenance && $words[3] == security && $words[4] == export ]]; then
        opts+=( '--output[Output path or - for stdout]:file:_files' )
    elif [[ $words[2] == --maintenance && $words[3] == security && $words[4] == update ]]; then
        opts+=( '--status[Set status]:status:(received triaged confirmed patching disclosed wont_fix)' '--comment[Set researcher-visible comment]:comment:' '--disclosure-date[Set expected disclosure date]:date:' '--severity[Set severity]:severity:(critical high medium low informational)' )
    elif [[ $words[2] == --maintenance && $words[3] == security ]]; then
		opts+=( 'list[List coordinated-disclosure reports]' 'show[Show report metadata]' 'export[Export encrypted report]' 'update[Update report triage]' )
    fi

    _arguments -s $opts
}

compdef _%s %s
`, binaryName, binaryName, languageChoices, binaryName, binaryName), shell))

	case "fish":
		writeShellOutput(localizeCompletionScript(strings.ReplaceAll(strings.ReplaceAll(`@@server_cli.completions.fish_header@@
@@server_cli.completions.fish_setup@@

complete -c %s -f
complete -c %s -s h -l help -d 'Show help message'
complete -c %s -s v -l version -d 'Show version'
complete -c %s -l status -d 'Show server status'
complete -c %s -l daemon -d 'Run as daemon'
complete -c %s -l debug -d 'Enable debug mode'
complete -c %s -l mode -d 'Application mode' -xa 'production development debug'
complete -c %s -l config -d 'Config directory' -xa '(__fish_complete_directories)'
complete -c %s -l data -d 'Data directory' -xa '(__fish_complete_directories)'
complete -c %s -l cache -d 'Cache directory' -xa '(__fish_complete_directories)'
complete -c %s -l log -d 'Log directory' -xa '(__fish_complete_directories)'
complete -c %s -l backup -d 'Backup directory' -xa '(__fish_complete_directories)'
complete -c %s -l pid -d 'PID file'
complete -c %s -l address -d 'Listen address'
complete -c %s -l port -d 'Listen port(s), HTTP,HTTPS / HTTP:HTTPS, or 0:HTTPS'
complete -c %s -l baseurl -d 'URL path prefix'
complete -c %s -l color -d 'Color output' -xa 'auto on off'
complete -c %s -l lang -d 'Language for output' -xa '@@LANGUAGE_CODES@@'
complete -c %s -l service -d 'Service management' -xa 'start stop restart reload --install --uninstall --disable --help'
complete -c %s -l maintenance -d 'Maintenance' -xa 'backup restore update mode setup pgp security secret token data compliance scheduler config email tor help'
complete -c %s -n '__fish_seen_subcommand_from backup' -l include-ssl -d 'Include optional config SSL files'
complete -c %s -n '__fish_seen_subcommand_from backup' -l include-data -d 'Include optional data files'
complete -c %s -l update -d 'Update management' -xa 'check yes branch'
complete -c %s -l shell -d 'Shell integration' -xa 'completions init --help'
complete -c %s -n '__fish_seen_subcommand_from tor' -a 'status validate restart regenerate vanity import-keys --help' -d 'Tor maintenance action'
complete -c %s -n '__fish_seen_subcommand_from vanity' -a 'start stop apply' -d 'Tor vanity action'
complete -c %s -n '__fish_seen_subcommand_from security' -a 'list show export update' -d 'Security report action'
complete -c %s -n '__fish_seen_subcommand_from security' -l status -d 'Filter or set report status' -xa 'received triaged confirmed patching disclosed wont_fix'
complete -c %s -n '__fish_seen_subcommand_from security' -l output -d 'Encrypted report output path'
complete -c %s -n '__fish_seen_subcommand_from security' -l comment -d 'Researcher-visible report comment'
complete -c %s -n '__fish_seen_subcommand_from security' -l disclosure-date -d 'Expected disclosure date'
complete -c %s -n '__fish_seen_subcommand_from security' -l severity -d 'Report severity' -xa 'critical high medium low informational'
`, "%s", binaryName), "@@LANGUAGE_CODES@@", languageChoices), shell))

	case "sh", "dash", "ksh":
		fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.completions.no_programmable_completion", "shell", shell))
		exitFunc(2)

	case "powershell", "pwsh":
		writeShellOutput(localizeCompletionScript(fmt.Sprintf(`@@server_cli.completions.powershell_header@@
@@server_cli.completions.powershell_setup@@

Register-ArgumentCompleter -CommandName %s -ScriptBlock {
    param($commandName, $wordToComplete, $cursorPosition, $commandAst, $fakeBoundParameters)

    $commands = @(
        @{Name='--help'; Description='Show help message'}
        @{Name='-h'; Description='Show help message'}
        @{Name='--version'; Description='Show version'}
        @{Name='-v'; Description='Show version'}
        @{Name='--status'; Description='Show server status'}
        @{Name='--daemon'; Description='Run as daemon'}
        @{Name='--debug'; Description='Enable debug mode'}
        @{Name='--mode'; Description='Application mode'}
        @{Name='--config'; Description='Config directory'}
        @{Name='--data'; Description='Data directory'}
        @{Name='--cache'; Description='Cache directory'}
        @{Name='--log'; Description='Log directory'}
        @{Name='--backup'; Description='Backup directory'}
        @{Name='--pid'; Description='PID file'}
        @{Name='--address'; Description='Listen address'}
        @{Name='--port'; Description='Listen port(s), HTTP,HTTPS / HTTP:HTTPS, or 0:HTTPS'}
        @{Name='--baseurl'; Description='URL path prefix'}
        @{Name='--color'; Description='Color output'}
        @{Name='--lang'; Description='Language for output'}
        @{Name='--service'; Description='Service management'}
        @{Name='--maintenance'; Description='Maintenance'}
        @{Name='--update'; Description='Update management'}
        @{Name='--shell'; Description='Shell integration'}
    )

    $languageCodes = @(%s)
    if ($commandAst.ToString() -match '--maintenance backup\s*$') {
        $commands = @(
            @{Name='--include-ssl'; Description='Include optional config SSL files'}
            @{Name='--include-data'; Description='Include optional data files'}
            @{Name='test'; Description='Verify a backup without restoring it'}
        )
    } elseif ($commandAst.ToString() -match '--maintenance tor vanity\s*$') {
        $commands = @(
            @{Name='start'; Description='Start vanity address search'}
            @{Name='stop'; Description='Stop vanity address search'}
            @{Name='apply'; Description='Apply a found vanity candidate'}
        )
    } elseif ($commandAst.ToString() -match '--maintenance tor\s*$') {
        $commands = @(
            @{Name='status'; Description='View Tor hidden service status'}
            @{Name='validate'; Description='Validate Tor configuration'}
            @{Name='restart'; Description='Restart the Tor process'}
            @{Name='regenerate'; Description='Regenerate the .onion address'}
            @{Name='vanity'; Description='Manage vanity address search'}
            @{Name='import-keys'; Description='Import a Tor key directory'}
            @{Name='--help'; Description='Show Tor maintenance help'}
        )
    } elseif ($commandAst.ToString() -match '--mode(?:\s+.*)?$') {
        $commands = @(
            @{Name='production'; Description='Production mode'}
            @{Name='development'; Description='Development mode'}
            @{Name='debug'; Description='Debug mode'}
        )
    } elseif ($commandAst.ToString() -match '--color(?:\s+.*)?$') {
        $commands = @(
            @{Name='auto'; Description='Automatic color output'}
            @{Name='on'; Description='Enable color output'}
            @{Name='off'; Description='Disable color output'}
        )
    } elseif ($commandAst.ToString() -match '--lang(?:\s+.*)?$') {
        $commands = @($languageCodes | ForEach-Object { @{Name=$_; Description=$_} })
    }

    $commands | Where-Object { $_.Name -like "$wordToComplete*" } | ForEach-Object {
        [System.Management.Automation.CompletionResult]::new($_.Name, $_.Name, 'ParameterValue', $_.Description)
    }
}
`, binaryName, powershellLanguageChoices), shell))

	default:
		fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.unsupported_shell", "shell", shell))
		fmt.Fprintln(os.Stderr, serverCLIText("server_cli.main.supported_shells"))
		exitFunc(2)
	}
}

func writeShellOutput(output string) {
	if _, err := io.WriteString(os.Stdout, output); err != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.main.stdout_write_failed", "reason", err))
		exitFunc(74)
	}
}

func localizeCompletionScript(script, shell string) string {
	descriptions := []struct {
		text string
		key  string
	}{
		{"Show help message", "server_cli.completions.show_help"},
		{"Show version", "server_cli.completions.show_version"},
		{"Show server status", "server_cli.completions.show_status"},
		{"Run as daemon", "server_cli.completions.run_daemon"},
		{"Enable debug mode", "server_cli.completions.enable_debug"},
		{"Application mode", "server_cli.completions.application_mode"},
		{"Config directory", "server_cli.completions.config_directory"},
		{"Data directory", "server_cli.completions.data_directory"},
		{"Cache directory", "server_cli.completions.cache_directory"},
		{"Log directory", "server_cli.completions.log_directory"},
		{"Backup directory", "server_cli.completions.backup_directory"},
		{"PID file", "server_cli.completions.pid_file"},
		{"Listen address", "server_cli.completions.listen_address"},
		{"Listen port(s), HTTP,HTTPS / HTTP:HTTPS, or 0:HTTPS", "server_cli.completions.listen_ports"},
		{"Enable the I2P eepsite (default on in application containers)", "server_cli.completions.enable_i2p"},
		{"Service management", "server_cli.completions.service_management"},
		{"Maintenance", "server_cli.completions.maintenance"},
		{"Update management", "server_cli.completions.update_management"},
		{"Shell integration", "server_cli.completions.shell_integration"},
		{"Include config SSL files", "server_cli.completions.include_ssl"},
		{"Include optional config SSL files", "server_cli.completions.include_ssl"},
		{"Include data files", "server_cli.completions.include_data"},
		{"Include optional data files", "server_cli.completions.include_data"},
		{"Verify a backup without restoring", "server_cli.completions.verify_backup"},
		{"Start vanity search", "server_cli.completions.start_vanity"},
		{"Start vanity address search", "server_cli.completions.start_vanity"},
		{"Stop vanity search", "server_cli.completions.stop_vanity"},
		{"Stop vanity address search", "server_cli.completions.stop_vanity"},
		{"Apply a found candidate", "server_cli.completions.apply_vanity"},
		{"Apply a found vanity candidate", "server_cli.completions.apply_vanity"},
		{"View Tor hidden service status", "server_cli.completions.tor_status"},
		{"Validate Tor configuration", "server_cli.completions.tor_validate"},
		{"Restart the Tor process", "server_cli.completions.tor_restart"},
		{"Regenerate the .onion address", "server_cli.completions.tor_regenerate"},
		{"Manage vanity address search", "server_cli.completions.tor_vanity"},
		{"Import an existing Tor key directory", "server_cli.completions.tor_import_keys"},
		{"Import a Tor key directory", "server_cli.completions.tor_import_keys"},
		{"Show Tor maintenance help", "server_cli.completions.tor_help"},
		{"Filter by status", "server_cli.completions.filter_status"},
		{"Filter or set report status", "server_cli.completions.filter_status"},
		{"Output path or - for stdout", "server_cli.completions.output_path"},
		{"Encrypted report output path", "server_cli.completions.output_path"},
		{"Set status", "server_cli.completions.set_status"},
		{"Set researcher-visible comment", "server_cli.completions.set_comment"},
		{"Researcher-visible report comment", "server_cli.completions.set_comment"},
		{"Set expected disclosure date", "server_cli.completions.set_disclosure_date"},
		{"Expected disclosure date", "server_cli.completions.set_disclosure_date"},
		{"Set severity", "server_cli.completions.set_severity"},
		{"Report severity", "server_cli.completions.set_severity"},
		{"List coordinated-disclosure reports", "server_cli.completions.list_security_reports"},
		{"Show report metadata", "server_cli.completions.show_report"},
		{"Export encrypted report", "server_cli.completions.export_report"},
		{"Update report triage", "server_cli.completions.update_report"},
		{"Tor maintenance action", "server_cli.completions.tor_action"},
		{"Tor vanity action", "server_cli.completions.vanity_action"},
		{"Security report action", "server_cli.completions.security_action"},
	}
	for _, item := range descriptions {
		script = strings.ReplaceAll(script, item.text, "@@"+item.key+"@@")
	}
	for _, item := range []struct {
		marker string
		value  string
	}{
		{"@@server_cli.completions.bash_header@@", serverCLITf("server_cli.completions.bash_header", "binary", processBinaryName())},
		{"@@server_cli.completions.bash_setup@@", serverCLITf("server_cli.completions.bash_setup", "binary", processBinaryName())},
		{"@@server_cli.completions.zsh_header@@", serverCLITf("server_cli.completions.zsh_header", "binary", processBinaryName())},
		{"@@server_cli.completions.zsh_setup@@", serverCLITf("server_cli.completions.zsh_setup", "binary", processBinaryName())},
		{"@@server_cli.completions.fish_header@@", serverCLITf("server_cli.completions.fish_header", "binary", processBinaryName())},
		{"@@server_cli.completions.fish_setup@@", serverCLITf("server_cli.completions.fish_setup", "binary", processBinaryName())},
		{"@@server_cli.completions.powershell_header@@", serverCLITf("server_cli.completions.powershell_header", "binary", processBinaryName())},
		{"@@server_cli.completions.powershell_setup@@", serverCLITf("server_cli.completions.powershell_setup", "binary", processBinaryName())},
	} {
		script = strings.ReplaceAll(script, item.marker, item.value)
	}
	for _, item := range descriptions {
		value := serverCLIText(item.key)
		switch shell {
		case "fish":
			value = strings.ReplaceAll(value, `\`, `\\`)
			value = strings.ReplaceAll(value, `'`, `'\''`)
		case "powershell", "pwsh":
			value = strings.ReplaceAll(value, `'`, `''`)
		case "zsh":
			value = strings.NewReplacer(`\`, `\\`, `]`, `\]`, `:`, `\:`).Replace(value)
			value = strings.ReplaceAll(value, `'`, `\'`)
		}
		script = strings.ReplaceAll(script, "@@"+item.key+"@@", value)
	}
	return script
}

// printShellInit prints the shell initialization command
func printShellInit(binaryName, shell string) {
	switch shell {
	case "bash":
		writeShellOutput(fmt.Sprintf("source <(%s --shell completions bash)\n", binaryName))
	case "zsh":
		writeShellOutput(fmt.Sprintf("source <(%s --shell completions zsh)\n", binaryName))
	case "fish":
		writeShellOutput(fmt.Sprintf("%s --shell completions fish | source\n", binaryName))
	case "sh", "dash", "ksh":
		writeShellOutput(serverCLITf("server_cli.completions.init_noop", "binary", binaryName, "shell", shell) + "\n")
	case "powershell", "pwsh":
		writeShellOutput(fmt.Sprintf("Invoke-Expression (&%s --shell completions powershell)\n", binaryName))
	default:
		fmt.Fprintln(os.Stderr, display.Emoji("❌", "[ERROR]")+" "+serverCLITf("server_cli.main.unsupported_shell", "shell", shell))
		fmt.Fprintln(os.Stderr, serverCLIText("server_cli.main.supported_shells"))
		exitFunc(2)
	}
}

// printShellHelp prints shell integration help
func printShellHelp(binaryName string) {
	fmt.Println(serverCLITf("server_cli.main.shell_help_heading", "binary", binaryName))
	fmt.Println()
	fmt.Println(serverCLIText("server_cli.main.shell_help_usage"))
	fmt.Println(serverCLITf("server_cli.main.shell_help_completions", "binary", binaryName))
	fmt.Println(serverCLITf("server_cli.main.shell_help_init", "binary", binaryName))
	fmt.Println(serverCLITf("server_cli.main.shell_help_help", "binary", binaryName))
	fmt.Println()
	fmt.Println(serverCLIText("server_cli.main.supported_shells"))
	fmt.Println()
	fmt.Println(serverCLIText("server_cli.main.shell_help_setup"))
	fmt.Printf("  Bash (~/.bashrc):\n    eval \"$(%s --shell init bash)\"\n", binaryName)
	fmt.Printf("  Zsh (~/.zshrc):\n    eval \"$(%s --shell init zsh)\"\n", binaryName)
	fmt.Printf("  Fish (~/.config/fish/config.fish):\n    %s --shell init fish | source\n", binaryName)
	fmt.Printf("  POSIX shell (~/.profile):\n    eval \"$(%s --shell init sh)\"\n", binaryName)
	fmt.Printf("  PowerShell ($PROFILE):\n    Invoke-Expression (&%s --shell init powershell)\n", binaryName)
	fmt.Println()
	fmt.Println(serverCLIText("server_cli.main.shell_help_auto_detect"))
	fmt.Println()
	fmt.Println("Exit Codes")
	fmt.Println("  74 I/O error: cannot write the requested output")
}
