package config

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/common/display"
	"github.com/apimgr/scourli/src/common/i18n"
)

type ProcessOptions struct {
	Version           bool
	Help              bool
	Status            bool
	Daemon            bool
	Debug             bool
	DebugSet          bool
	Service           string
	Maintenance       string
	Update            string
	Shell             string
	Mode              string
	Data              string
	ConfigPath        string
	Cache             string
	Log               string
	Backup            string
	PID               string
	Address           string
	Port              string
	BaseURL           string
	Color             string
	Lang              string
	BackupIncludeSSL  bool
	BackupIncludeData bool
	RawArgs           []string
	Args              []string
	BinaryName        string
}

// Load parses process arguments and environment overrides and resolves runtime
// paths. File-backed configuration is loaded by app.Run at startup step 13.
func Load(arguments []string) (*ServerConfig, error) {
	options, err := parseProcessOptions(arguments)
	if err != nil {
		language := cliErrorLanguage(arguments)
		return nil, &processLoadError{
			message: i18n.Tf(language, "server_cli.main.argument_parse_failed", "error", err),
			usage:   i18n.Tf(language, "server_cli.main.root_usage", "binary", filepath.Base(os.Args[0])),
			cause:   err,
		}
	}
	options.BinaryName = filepath.Base(os.Args[0])
	options.Color = NormalizeOutputColorOrAuto("--color", options.Color)
	if err := applyProcessOptions(options); err != nil {
		return nil, &processLoadError{message: i18n.Tf(cliErrorLanguage(arguments), "server_cli.main.path_override_failed", "error", err), cause: err}
	}
	display.InitOutput(options.Color)
	environmentColor := ""
	if os.Getenv("SCOURLI_OUTPUT_COLOR") != "" {
		environmentColor = NormalizeOutputColorOrAuto("SCOURLI_OUTPUT_COLOR", os.Getenv("SCOURLI_OUTPUT_COLOR"))
	}
	display.ApplyOutputConfig(environmentColor, "", OutputEmojiOverrideFromEnv(os.Getenv("SCOURLI_OUTPUT_EMOJI"), nil))

	serverConfig := DefaultServerConfig()
	serverConfig.Version = Version
	serverConfig.CommitID = CommitID
	serverConfig.BuildEpoch = BuildEpoch
	serverConfig.BuildDate = BuildDate
	serverConfig.OfficialSite = OfficialSite
	serverConfig.Process = options
	return serverConfig, nil
}

type processLoadError struct {
	message string
	usage   string
	cause   error
}

func (e *processLoadError) Error() string { return e.message }

func (e *processLoadError) Unwrap() error { return e.cause }

// UsageHint returns the localized usage hint for a command-line parse failure.
func (e *processLoadError) UsageHint() string { return e.usage }

func cliErrorLanguage(arguments []string) string {
	for index, argument := range arguments {
		if strings.HasPrefix(argument, "--lang=") {
			return supportedCLILanguage(strings.TrimPrefix(argument, "--lang="))
		}
		if argument == "--lang" && index+1 < len(arguments) {
			return supportedCLILanguage(arguments[index+1])
		}
	}
	for _, name := range []string{"LC_ALL", "LANG"} {
		if value := os.Getenv(name); value != "" {
			return supportedCLILanguage(value)
		}
	}
	return "en"
}

func supportedCLILanguage(value string) string {
	lang := strings.ToLower(strings.TrimSpace(value))
	if cut, _, ok := strings.Cut(lang, "."); ok {
		lang = cut
	}
	if cut, _, ok := strings.Cut(lang, "_"); ok {
		lang = cut
	}
	if i18n.IsValidLanguageCode(lang) {
		return lang
	}
	return "en"
}

func parseProcessOptions(arguments []string) (ProcessOptions, error) {
	options := ProcessOptions{Color: "auto", RawArgs: append([]string{}, arguments...)}
	flags := flag.NewFlagSet("scourli", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Var(NewBooleanFlag("--version", &options.Version, false, false), "version", "Show version information")
	flags.Var(NewBooleanFlag("--version", &options.Version, false, false), "v", "Show version information")
	flags.Var(NewBooleanFlag("--help", &options.Help, false, false), "help", "Show help message")
	flags.Var(NewBooleanFlag("--help", &options.Help, false, false), "h", "Show help message")
	flags.Var(NewBooleanFlag("--status", &options.Status, false, false), "status", "Show server status")
	flags.Var(NewBooleanFlag("--daemon", &options.Daemon, false, false), "daemon", "Daemonize")
	debugFlag := NewBooleanFlag("DEBUG", &options.Debug, false, true)
	flags.Var(debugFlag, "debug", "Enable debug mode")
	flags.StringVar(&options.Service, "service", "", "Service management action")
	flags.StringVar(&options.Maintenance, "maintenance", "", "Maintenance action")
	flags.Var(NewBooleanFlag("--include-ssl", &options.BackupIncludeSSL, false, false), "include-ssl", "Include SSL files in backup")
	flags.Var(NewBooleanFlag("--include-data", &options.BackupIncludeData, false, false), "include-data", "Include data files in backup")
	flags.StringVar(&options.Update, "update", "", "Update action")
	flags.StringVar(&options.Shell, "shell", "", "Shell integration action")
	flags.StringVar(&options.Mode, "mode", "", "Application mode")
	flags.StringVar(&options.Data, "data", "", "Data directory")
	flags.StringVar(&options.ConfigPath, "config", "", "Configuration directory")
	flags.StringVar(&options.Cache, "cache", "", "Cache directory")
	flags.StringVar(&options.Log, "log", "", "Log directory")
	flags.StringVar(&options.Backup, "backup", "", "Backup directory")
	flags.StringVar(&options.PID, "pid", "", "PID file path")
	flags.StringVar(&options.Address, "address", "", "Listen address")
	flags.StringVar(&options.Port, "port", "", "Listen port")
	flags.StringVar(&options.BaseURL, "baseurl", "", "Reverse proxy base URL")
	flags.StringVar(&options.Color, "color", "auto", "Color output mode")
	flags.StringVar(&options.Lang, "lang", "", "Output language")
	if err := flags.Parse(arguments); err != nil {
		return ProcessOptions{}, err
	}
	options.Args = append([]string(nil), flags.Args()...)
	options.DebugSet = debugFlag.WasSet()
	return options, nil
}

func applyProcessOptions(options ProcessOptions) error {
	pathOverrides := []struct {
		name  string
		value string
		set   func(string)
	}{
		{"--data", options.Data, SetDataDirOverride},
		{"--config", options.ConfigPath, SetConfigDirOverride},
		{"--cache", options.Cache, SetCacheDirOverride},
		{"--log", options.Log, SetLogDirOverride},
		{"--backup", options.Backup, SetBackupDirOverride},
		{"--pid", options.PID, SetPIDFileOverride},
	}
	for _, override := range pathOverrides {
		if override.value == "" {
			continue
		}
		cleanPath, err := ResolveDirPath(override.value)
		if err != nil {
			return err
		}
		override.set(cleanPath)
	}
	environmentPaths := []struct {
		name      string
		flagValue string
	}{
		{"CONFIG_DIR", options.ConfigPath},
		{"DATA_DIR", options.Data},
		{"LOG_DIR", options.Log},
		{"DATABASE_DIR", ""},
		{"BACKUP_DIR", options.Backup},
		{"CACHE_DIR", options.Cache},
		{"PID_FILE", options.PID},
	}
	for _, envPath := range environmentPaths {
		if envPath.flagValue != "" {
			continue
		}
		environmentPath := os.Getenv(envPath.name)
		if environmentPath == "" {
			continue
		}
		cleanPath, err := ResolveDirPath(environmentPath)
		if err != nil {
			warnConfigPathOnce("invalid-directory-env:"+envPath.name, "invalid directory environment override; ignoring this layer", envPath.name)
			if unsetErr := os.Unsetenv(envPath.name); unsetErr != nil {
				return fmt.Errorf("ignore invalid %s path: %w", envPath.name, unsetErr)
			}
			continue
		}
		if err := os.Setenv(envPath.name, cleanPath); err != nil {
			return fmt.Errorf("normalize %s path: %w", envPath.name, err)
		}
	}
	if options.Mode != "" {
		if err := os.Setenv("MODE", options.Mode); err != nil {
			return err
		}
	}
	if options.DebugSet {
		if err := os.Setenv("DEBUG", strconv.FormatBool(options.Debug)); err != nil {
			return err
		}
	}
	if options.Address != "" {
		if err := os.Setenv("LISTEN", options.Address); err != nil {
			return err
		}
	}
	if options.Port != "" {
		if err := os.Setenv("PORT", options.Port); err != nil {
			return err
		}
	}
	if options.BaseURL != "" {
		SetBaseURLOverride(options.BaseURL)
	}
	if options.Lang != "" {
		if err := os.Setenv("LANG", options.Lang); err != nil {
			return err
		}
	}
	if options.Color != "" {
		if !strings.EqualFold(options.Color, "auto") && !strings.EqualFold(options.Color, "on") && !strings.EqualFold(options.Color, "off") {
			return fmt.Errorf("invalid color mode %q", options.Color)
		}
	}
	return nil
}
