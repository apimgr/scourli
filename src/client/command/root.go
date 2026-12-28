// Package cmd implements CLI commands for the search client
// Per AI.md PART 32: CLI Client implementation
package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"
	"golang.org/x/term"

	"github.com/apimgr/scourli/src/client/api"
	"github.com/apimgr/scourli/src/client/clicfg"
	"github.com/apimgr/scourli/src/client/gui"
	"github.com/apimgr/scourli/src/client/path"
	"github.com/apimgr/scourli/src/client/setup"
	"github.com/apimgr/scourli/src/client/surface"
	"github.com/apimgr/scourli/src/client/tui"
	clientupdate "github.com/apimgr/scourli/src/client/update"
	"github.com/apimgr/scourli/src/common/display"
	"github.com/apimgr/scourli/src/config"
)

var (
	ProjectName  = "scourli"
	Version      = "devel"
	CommitID     = "N/A"
	BuildDate    = "N/A"
	BuildEpoch   = "0"
	OfficialSite = ""

	cfgFile string
	server  string
	token   string
	// Per AI.md PART 32: --token-file flag
	tokenFile string
	// Per AI.md PART 32: --user flag for user/org context
	userCtx string
	output  string
	// Per AI.md PART 8: --color {auto|on|off} (not --no-color bool)
	colorMode string
	// Per AI.md PART 8: --shell flag for shell completions
	shellFlag string
	// Per AI.md PART 8: --lang flag for output language
	langFlag    string
	updateFlag  string
	timeout     int
	debugMode   bool
	showHelp    bool
	showVersion bool
	page        int
	limit       int

	apiClient             *api.Client
	responseCacheProvider func() api.ResponseCache
	runtimeInitializer    func() error
	auditRecorder         func(string, map[string]string) error
)

// SetRuntimeInitializer installs the main package's logger/cache initializer.
// It runs after flags and cli.yml have been parsed, before command execution.
func SetRuntimeInitializer(initializer func() error) {
	runtimeInitializer = initializer
}

func SetResponseCacheProvider(provider func() api.ResponseCache) {
	responseCacheProvider = provider
}

// SetAuditRecorder installs the CLI audit writer from the main package.
func SetAuditRecorder(recorder func(string, map[string]string) error) {
	auditRecorder = recorder
}

// SetBuildInfo applies metadata embedded in the CLI binary's main package.
func SetBuildInfo(version, commitID, buildEpoch, buildDate, officialSite string) {
	Version = version
	CommitID = commitID
	BuildEpoch = buildEpoch
	BuildDate = buildDate
	OfficialSite = officialSite
	api.ProjectName = ProjectName
	api.Version = version
}

// command describes a CLI command in the stdlib-flag command tree.
// It replaces the previous cobra.Command usage while preserving the metadata
// fields the tests inspect (Use, Short, Long) and flag lookup behavior.
type command struct {
	// Use is the usage string (e.g. "status" or "search [query]").
	Use string
	// Short is a one-line description.
	Short string
	// Long is the full help text.
	Long string
	// run executes the command with the remaining positional args.
	run func(args []string) error
	// flags holds the persistent flags registered on the root command.
	flags *flag.FlagSet
	// localFlags holds command-local flags such as --version and --help.
	localFlags *flag.FlagSet
	// subcommands maps a subcommand name to its command.
	subcommands map[string]*command
}

type truthyBoolFlag struct {
	value *bool
}

func (flag truthyBoolFlag) String() string {
	if flag.value == nil {
		return "false"
	}
	return strconv.FormatBool(*flag.value)
}

func (flag truthyBoolFlag) Set(value string) error {
	parsed, err := config.ParseBool(value, false)
	if err != nil {
		return err
	}
	*flag.value = parsed
	return nil
}

func normalizeBooleanFlagArguments(args []string) []string {
	booleanFlags := map[string]bool{
		"--debug": true, "--help": true, "-h": true, "--version": true, "-v": true,
	}
	normalized := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		argument := args[index]
		flagName, _, hasValue := strings.Cut(argument, "=")
		if !booleanFlags[flagName] {
			normalized = append(normalized, argument)
			continue
		}
		if hasValue {
			normalized = append(normalized, argument)
			continue
		}
		if index+1 < len(args) {
			if _, err := config.ParseBool(args[index+1], false); err == nil {
				normalized = append(normalized, argument+"="+args[index+1])
				index++
				continue
			}
		}
		normalized = append(normalized, argument+"=true")
	}
	return normalized
}

// PersistentFlags returns the persistent flag set, mirroring the cobra method
// used by the tests to verify registered flags.
func (c *command) PersistentFlags() *flag.FlagSet {
	return c.flags
}

// Flags returns the command-local flag set, mirroring the cobra method used by
// the tests to verify --version and --help registration.
func (c *command) Flags() *flag.FlagSet {
	return c.localFlags
}

// Commands returns the registered subcommands, mirroring the cobra method used
// by the tests to verify command registration.
func (c *command) Commands() []*command {
	cmds := make([]*command, 0, len(c.subcommands))
	for _, sub := range c.subcommands {
		cmds = append(cmds, sub)
	}
	return cmds
}

// rootCmd is the top-level CLI command.
var rootCmd = newRootCommand()

// newRootCommand constructs the root command, registers all flags, and wires
// the search/TUI behavior. Per AI.md PART 32: bare args = search term,
// no args + interactive terminal = TUI mode.
func newRootCommand() *command {
	c := &command{
		Use:         getBinaryName() + " [args] [flags]",
		Short:       "CLI client for Scourli API",
		Long:        `scourli-cli is a command-line interface for interacting with the Scourli API server.`,
		subcommands: make(map[string]*command),
	}

	// Persistent flags (apply to the root command and subcommands).
	fs := flag.NewFlagSet(getBinaryName(), flag.ContinueOnError)
	// Suppress flag package's default error printing; we report errors ourselves.
	fs.SetOutput(os.Stderr)
	fs.StringVar(&cfgFile, "config", "", "config file path")
	fs.StringVar(&server, "server", "", "server address")
	fs.StringVar(&token, "token", "", "API token")
	fs.StringVar(&tokenFile, "token-file", "", "read token from file")
	fs.StringVar(&userCtx, "user", "", "user or org context (@user, +org, or auto-detect)")
	fs.StringVar(&output, "output", "", "output format: table, json, plain")
	// Per AI.md PART 8: --color {auto|on|off} (not --no-color bool).
	fs.StringVar(&colorMode, "color", "auto", "color output: auto, on, off")
	// Per AI.md PART 8: --shell flag for shell completions (mirrors server binary)
	fs.StringVar(&shellFlag, "shell", "", "shell integration: completions|init|--help")
	// Per AI.md PART 8: --lang flag for output language
	fs.StringVar(&langFlag, "lang", "", "output language code (e.g. en, es, zh, fr, ar, de, ja)")
	fs.StringVar(&updateFlag, "update", "", "check for or install a client update: check|yes")
	fs.IntVar(&timeout, "timeout", 0, "request timeout in seconds")
	fs.Var(truthyBoolFlag{value: &debugMode}, "debug", "enable debug output")
	fs.IntVar(&page, "page", 1, "page number")
	fs.IntVar(&limit, "limit", 20, "results per page")
	fs.Var(truthyBoolFlag{value: &showHelp}, "help", "show help")
	fs.Var(truthyBoolFlag{value: &showHelp}, "h", "show help")
	fs.Var(truthyBoolFlag{value: &showVersion}, "version", "show version")
	fs.Var(truthyBoolFlag{value: &showVersion}, "v", "show version")
	c.flags = fs

	// Command-local flags: -h/--help and -v/--version.
	// Per AI.md PART 32 line 42627: -h and -v are FLAGS, not commands.
	lfs := flag.NewFlagSet("root-local", flag.ContinueOnError)
	lfs.Bool("version", false, "Show version")
	lfs.Bool("v", false, "Show version")
	lfs.Bool("help", false, "Show help")
	lfs.Bool("h", false, "Show help")
	c.localFlags = lfs

	c.run = func(args []string) error {
		// Display mode is selected from the local environment or cli.yml.
		// Remote sessions always remain in the terminal, even when a display
		// forwarding variable is present.
		if len(args) == 0 {
			return runInteractive()
		}
		return runSearch(strings.Join(args, " "))
	}

	return c
}

// addCommand registers a subcommand under the root command.
func (c *command) addCommand(name string, sub *command) {
	c.subcommands[name] = sub
}

// versionString renders the extended version output per AI.md PART 32.
// It reports the binary build info, the configured server and its version with
// a compatibility verdict, and the Go toolchain and platform.
// The server lookup is best-effort: an unreachable or unconfigured server never
// turns --version into a failure.
func versionString() string {
	var sb strings.Builder
	sb.WriteString(localizedCLITextf("{binary} {version} ({commit})", "binary", getBinaryName(), "version", Version, "commit", CommitID) + "\n")
	sb.WriteString(localizedCLITextf("Built: {date}", "date", BuildDate) + "\n")
	sb.WriteString(localizedCLITextf("Go: {version}", "version", runtime.Version()) + "\n")
	sb.WriteString(localizedCLITextf("OS/Arch: {os}/{arch}", "os", runtime.GOOS, "arch", runtime.GOARCH) + "\n")

	serverAddr, _ := resolveServerAddress()
	if serverAddr != "" {
		sb.WriteString("\n")
		sb.WriteString(localizedCLITextf("Server: {address}", "address", serverAddr) + "\n")
		sb.WriteString(localizedCLITextf("Server Version: {version}", "version", serverVersionLine(serverAddr)) + "\n")
	}
	return sb.String()
}

// serverVersionLine queries the server version and appends a compatibility
// verdict. Per AI.md PART 32 the CLI warns when the major versions differ.
func serverVersionLine(serverAddr string) string {
	api.ProjectName = ProjectName
	api.Version = Version
	tokenValue, tokenErr := getToken()
	if tokenErr != nil {
		return localizedCLIText("unavailable")
	}
	c := newAPIClient(serverAddr, tokenValue, versionProbeTimeout)
	remote, err := c.GetVersion()
	if err != nil || remote == "" {
		return localizedCLIText("unavailable")
	}
	return localizedCLITextf("{version} ({compatibility})", "version", remote, "compatibility", compatibilityVerdict(Version, remote))
}

// versionProbeTimeout bounds the --version server lookup in seconds so the
// command stays responsive when the server is unreachable.
const versionProbeTimeout = 3

// compatibilityVerdict compares the local and remote versions.
// Equal versions are "compatible"; a differing major component is
// "incompatible"; minor and patch drift do not trigger a warning.
func compatibilityVerdict(local, remote string) string {
	if local == remote {
		return localizedCLIText("compatible")
	}
	if versionKind(local) != "stable" || versionKind(remote) != "stable" {
		return localizedCLIText("unverified")
	}
	if semver.Major(normalizeSemver(local)) != semver.Major(normalizeSemver(remote)) {
		return localizedCLIText("incompatible")
	}
	return localizedCLIText("compatible")
}

// runInteractive selects the native GUI or terminal UI from display mode.
func runInteractive() error {
	return runInteractiveWithEnv(display.DetectDisplayEnv())
}

func runInteractiveWithEnv(env display.DisplayEnv) error {
	return runInteractiveWithDependencies(env, resolveVerifiedServerAddress, setup.RunSetupWizard)
}

func runInteractiveWithDependencies(
	env display.DisplayEnv,
	resolveServer func() (string, bool, []string, error),
	runSetup func() error,
) error {
	mode := env.DetectDisplayMode()
	override := strings.ToLower(strings.TrimSpace(clicfg.GetString("display.mode")))
	dumbTerminal := os.Getenv("TERM") == "dumb"
	switch override {
	case "", "auto":
	case "gui":
		if !dumbTerminal {
			mode = display.DisplayModeGUI
		}
	case "tui":
		if dumbTerminal {
			return fmt.Errorf("%s", localizedCLIText("TUI mode requires an interactive terminal"))
		}
		mode = display.DisplayModeTUI
	default:
		return fmt.Errorf("%s", localizedCLITextf("invalid display.mode {mode} in cli.yml; use auto, gui, or tui", "mode", override))
	}
	if mode == display.DisplayModeGUI && override != "gui" && !gui.IsGUIAvailable() {
		if env.IsTerminal && !dumbTerminal {
			mode = display.DisplayModeTUI
		} else {
			mode = display.DisplayModeHeadless
		}
	}
	switch mode {
	case display.DisplayModeGUI:
		if !env.HasDisplay || env.IsSSH || env.IsMosh {
			return fmt.Errorf("%s", localizedCLIText("GUI mode requires a local display"))
		}
		if gui.IsGUIAvailable() {
			return runGUI()
		}
		if override == "gui" {
			return fmt.Errorf("%s", localizedCLIText("GUI mode is not included in this build"))
		}
		if env.IsTerminal {
			return runTUI()
		}
		return fmt.Errorf("%s", localizedCLIText("native GUI support is not included in this build"))
	case display.DisplayModeTUI:
		if !env.IsTerminal {
			return fmt.Errorf("%s", localizedCLIText("TUI mode requires an interactive terminal"))
		}
		if !clicfg.GetBool("tui.enabled") {
			return fmt.Errorf("%s", localizedCLIText("TUI mode is disabled by tui.enabled in cli.yml"))
		}
		return runTUI()
	default:
		if dumbTerminal && env.IsTerminal {
			serverAddr, _, _, err := resolveServer()
			if err != nil {
				return err
			}
			if serverAddr == "" {
				return runSetup()
			}
		}
		return fmt.Errorf("%w: %s\n%s\n  %s [args] [flags]", ErrUsage, localizedCLIText("no search query provided"), localizedCLIText("Usage:"), getBinaryName())
	}
}

// runGUI initializes the API client and opens the native application.
func runGUI() error {
	if err := initClient(); err != nil {
		return fmt.Errorf("%s: %w", localizedCLIText("failed to initialize client"), err)
	}
	lines := clientTitleLines()
	return gui.Launch(apiClient, lines...)
}

// runTUI launches the TUI interface
// Per AI.md PART 32: TUI mode when no args in interactive terminal
func runTUI() error {
	// Initialize client before launching TUI
	if err := initClient(); err != nil {
		return fmt.Errorf("%s: %w", localizedCLIText("failed to initialize client"), err)
	}
	lines := clientTitleLines()
	return tui.RunTUIApp(apiClient, clicfg.GetString("tui.theme"), clicfg.GetBool("tui.unicode"), debugMode, lines...)
}

func clientTitleLines() []string {
	return []string{
		localizedCLITextf("{binary}: {version}", "binary", getBinaryName(), "version", Version),
		localizedCLITextf("Server: {address}", "address", apiClient.BaseURL),
	}
}

// runSearch performs a search with the given query
func runSearch(query string) error {
	return runSearchWithOptions(api.SearchOptions{Query: query, Page: page, Limit: limit})
}

func runSearchWithOptions(options api.SearchOptions) error {
	// Initialize client if not already done
	if apiClient == nil {
		if err := initClient(); err != nil {
			return err
		}
	}

	result, err := apiClient.SearchWithOptions(options)
	if err != nil {
		return fmt.Errorf("%s: %w", localizedCLIText("search failed"), err)
	}

	rows := make([][]string, 0, len(result.Results))
	plain := make([]string, 0, len(result.Results)*3)
	for _, r := range result.Results {
		rows = append(rows, []string{
			truncateCell(r.Title, 50),
			r.URL,
			strconv.FormatFloat(r.Score, 'f', 2, 64),
		})
		plain = append(plain, r.Title, r.URL, "")
	}

	return render(getOutputFormat(), view{
		Data:    result,
		Headers: []string{"TITLE", "URL", "SCORE"},
		Rows:    rows,
		Plain:   plain,
		Footer: localizedCLITextf("Total: {total} results (page {page} of {pages})",
			"total", result.Pagination.Total, "page", result.Pagination.Page, "pages", result.Pagination.Pages),
	})
}

// initClient initializes the API client
func initClient() error {
	api.ProjectName = ProjectName
	serverAddr, shouldSave, tried, resolveErr := resolveVerifiedServerAddress()
	if resolveErr != nil {
		return resolveErr
	}
	if serverAddr == "" {
		if err := setup.RunSetupWizard(); err != nil {
			message := localizedCLIText("no server configured; set server.primary in cli.yml or run the setup wizard")
			if len(tried) > 0 {
				return fmt.Errorf("%w: %s; %s; %v", ErrConfiguration, strings.Join(tried, "; "), message, err)
			}
			return fmt.Errorf("%w: %s (%v)", ErrConfiguration, message, err)
		}
		serverAddr, resolveErr = api.NormalizeServerURL(clicfg.GetString("server.primary"))
		if resolveErr != nil {
			return fmt.Errorf("%w: %s", ErrConfiguration, localizedCLITextf("no server configured; set server.primary in cli.yml or run '{binary}' to complete setup", "binary", getBinaryName()))
		}
		shouldSave = false
	}

	// Per AI.md PART 32 line 41436-41469: Token sources (priority order)
	tokenVal, err := getToken()
	if err != nil {
		return localizedFailure{message: surface.Text("client.api.token_file_failed"), cause: err}
	}

	// Timeout resolution (highest to lowest): --timeout flag → SCOURLI_SERVER_TIMEOUT env → server.timeout config → default.
	// Per AI.md PART 32: env var mapping {PROJECT_NAME}_SERVER_TIMEOUT.
	timeoutVal := clicfg.GetInt("server.timeout")
	if envTimeout := os.Getenv("SCOURLI_SERVER_TIMEOUT"); envTimeout != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(envTimeout)); err == nil && n > 0 {
			timeoutVal = n
		}
	}
	if timeout > 0 {
		timeoutVal = timeout
	}
	if timeoutVal == 0 {
		timeoutVal = 30
	}

	api.ProjectName = ProjectName
	api.Version = Version
	apiClient = newAPIClient(serverAddr, tokenVal, timeoutVal)
	if responseCacheProvider != nil {
		if responseCache := responseCacheProvider(); responseCache != nil {
			apiClient.SetResponseCache(responseCache)
		}
	}
	if token != "" {
		if err := persistSuppliedToken(serverAddr, timeoutVal); err != nil {
			return localizedFailure{message: localizedClientSetupText("persist_failed"), cause: err}
		}
	}

	// Per AI.md PART 32: debug mode enables verbose request/response tracing.
	apiClient.SetDebug(debugMode)

	// Set user context if provided
	if userCtx != "" {
		apiClient.SetUserContext(userCtx)
	}

	// Per AI.md PART 32 line 42834: Save --server flag to config if empty
	if shouldSave {
		if err := saveServerToConfig(serverAddr); err != nil {
			return localizedFailure{message: localizedClientSetupText("persist_failed"), cause: err}
		}
	}

	// Per AI.md PART 32: check the configured server version before issuing commands.
	if updateFlag == "" {
		if err := backgroundAutodiscover(); err != nil {
			return err
		}
	}

	return nil
}

func newAPIClient(serverAddr, tokenValue string, timeoutSeconds int) *api.Client {
	retries, retryDelay := clicfg.RetryPolicy()
	client := api.NewClientWithRetry(serverAddr, tokenValue, timeoutSeconds, retries, retryDelay)
	if configured := strings.TrimSpace(clicfg.GetString("server.api_version")); configured != "" {
		client.APIVersion = configured
	}
	return client
}

func runClientUpdate(action string) error {
	if err := initClient(); err != nil {
		return err
	}
	info, err := apiClient.Autodiscover()
	if err != nil {
		return fmt.Errorf("%s: %w", localizedCLIText("check client update"), err)
	}
	latest, ok := info.CLIVersions[api.CurrentPlatform()]
	if !ok || latest.Version == "" {
		return fmt.Errorf("%s", localizedCLITextf("no client update is available for {platform}", "platform", api.CurrentPlatform()))
	}
	if !versionLessThan(Version, latest.Version) {
		if _, err := fmt.Fprintln(os.Stdout, localizedCLITextf("{binary} is up to date ({version}).", "binary", getBinaryName(), "version", Version)); err != nil {
			return fmt.Errorf("%s: %w", localizedCLIText("write client update status"), err)
		}
		return nil
	}
	if action == "check" {
		if _, err := fmt.Fprintln(os.Stdout, localizedCLITextf("Update available: {current} → {latest}", "current", Version, "latest", latest.Version)); err != nil {
			return fmt.Errorf("%s: %w", localizedCLIText("write client update status"), err)
		}
		return nil
	}
	return installClientUpdate(latest, false)
}

type updateCompletionMarker struct {
	OldVersion string `json:"old_version"`
	NewVersion string `json:"new_version"`
	OSArch     string `json:"os_arch"`
}

func updateCompletionMarkerPath() (string, error) {
	dataDir, err := path.DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dataDir, "client-update-pending.json"), nil
}

func writeUpdateCompletionMarker(oldVersion, newVersion, osArch string) (string, error) {
	markerPath, err := updateCompletionMarkerPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(markerPath), 0700); err != nil {
		return "", err
	}
	data, err := json.Marshal(updateCompletionMarker{OldVersion: oldVersion, NewVersion: newVersion, OSArch: osArch})
	if err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(filepath.Dir(markerPath), ".client-update-*.tmp")
	if err != nil {
		return "", err
	}
	tempPath := temp.Name()
	defer func() {
		if err := os.Remove(tempPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("failed to remove client update marker temp file", "error", err)
		}
	}()
	if err := temp.Chmod(0600); err != nil {
		_ = temp.Close()
		return "", err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return "", err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return "", err
	}
	if err := temp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tempPath, markerPath); err != nil {
		return "", err
	}
	return markerPath, nil
}

func consumeUpdateCompletionMarker() error {
	markerPath, err := updateCompletionMarkerPath()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(markerPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var marker updateCompletionMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		if removeErr := os.Remove(markerPath); removeErr != nil && !os.IsNotExist(removeErr) {
			return errors.Join(err, removeErr)
		}
		return nil
	}
	if marker.NewVersion != Version {
		return nil
	}
	if err := recordCLIEvent("cli.update_completed", map[string]string{"old_version": marker.OldVersion, "new_version": marker.NewVersion, "os_arch": marker.OSArch}); err != nil {
		return err
	}
	return os.Remove(markerPath)
}

func recordCLIEvent(event string, fields map[string]string) error {
	if auditRecorder == nil {
		return nil
	}
	return auditRecorder(event, fields)
}

func installClientUpdate(latest api.CLIBinaryInfo, quiet bool) error {
	if latest.SHA256 == "" {
		return fmt.Errorf("%s", localizedCLITextf("server did not provide a SHA-256 checksum for client update {version}", "version", latest.Version))
	}
	markerPath, err := writeUpdateCompletionMarker(Version, latest.Version, api.CurrentPlatform())
	if err != nil {
		return localizedFailure{message: localizedCLIText("client update could not be installed because of a local file error"), cause: err}
	}
	assetName := ProjectName + "-cli-" + api.CurrentPlatform()
	if runtime.GOOS == "windows" {
		assetName += ".exe"
	}
	if !quiet {
		fmt.Fprintln(os.Stderr, localizedCLITextf("Updating {binary} from {current} to {latest}…", "binary", getBinaryName(), "current", Version, "latest", latest.Version))
	}
	installedPath, err := clientupdate.DownloadAndInstallForVersion(context.Background(), apiClient.HTTPClient, apiClient.BaseURL, apiClient.Token, assetName, latest.SHA256, apiClient.APIVersion)
	if err != nil {
		if removeErr := os.Remove(markerPath); removeErr != nil && !os.IsNotExist(removeErr) {
			slog.Warn("failed to clear pending client update marker", "error", removeErr)
		}
		if errors.Is(err, clientupdate.ErrInvalidArtifact) {
			if auditErr := recordCLIEvent("cli.update_checksum_invalid", map[string]string{"current_version": Version, "new_version": latest.Version, "os_arch": api.CurrentPlatform()}); auditErr != nil {
				slog.Error("failed to record CLI update audit event", "event", "cli.update_checksum_invalid", "error", auditErr)
			}
		}
		return localizedClientUpdateFailure(err)
	}
	if !quiet {
		fmt.Fprintln(os.Stderr, localizedCLITextf("Client update installed; restarting {binary}.", "binary", getBinaryName()))
	}
	if err := clientupdate.Restart(installedPath); err != nil {
		if errors.Is(err, clientupdate.ErrRestartStarted) {
			return err
		}
		if removeErr := os.Remove(markerPath); removeErr != nil && !os.IsNotExist(removeErr) {
			slog.Warn("failed to clear pending client update marker", "error", removeErr)
		}
		return localizedFailure{message: localizedCLIText("client update restart failed"), cause: err}
	}
	return nil
}

func localizedClientUpdateFailure(err error) error {
	message := "client update failed"
	switch {
	case errors.Is(err, clientupdate.ErrConnection):
		return localizedFailure{message: api.ErrConnection.Error(), cause: err}
	case errors.Is(err, clientupdate.ErrInvalidArtifact):
		message = "client update could not be verified"
	case errors.Is(err, clientupdate.ErrPermission), errors.Is(err, os.ErrPermission):
		message = "you do not have permission to replace the installed client"
	case errors.Is(err, clientupdate.ErrIO):
		message = "client update could not be installed because of a local file error"
	}
	return localizedFailure{message: localizedCLIText(message), cause: err}
}

// resolveServerAddress returns the highest-priority unverified address for display.
func resolveServerAddress() (string, bool) {
	candidates := serverAddressCandidates()
	if len(candidates) == 0 || candidates[0].prepareErr != nil {
		return "", false
	}
	return candidates[0].address, candidates[0].save
}

type serverAddressCandidate struct {
	address    string
	source     string
	explicit   bool
	save       bool
	prepareErr error
}

func serverAddressCandidates() []serverAddressCandidate {
	if server != "" {
		primary := strings.TrimSpace(clicfg.GetString("server.primary"))
		_, primaryErr := api.NormalizeServerURL(primary)
		return []serverAddressCandidate{{address: server, source: "--server", explicit: true, save: primary == "" || primaryErr != nil}}
	}
	if envServer := strings.TrimSpace(os.Getenv("SCOURLI_SERVER_PRIMARY")); envServer != "" {
		return []serverAddressCandidate{{address: envServer, source: "SCOURLI_SERVER_PRIMARY", explicit: true}}
	}
	if domain := strings.TrimSpace(os.Getenv("DOMAIN")); domain != "" {
		address, err := domainServerAddress(domain, os.Getenv("PORT"))
		if err != nil {
			address = domain
		}
		return []serverAddressCandidate{{address: address, source: "DOMAIN", explicit: true, prepareErr: err}}
	}

	var candidates []serverAddressCandidate
	if primary := strings.TrimSpace(clicfg.GetString("server.primary")); primary != "" {
		candidates = append(candidates, serverAddressCandidate{address: primary, source: "server.primary"})
	}
	if site := strings.TrimSpace(OfficialSite); site != "" {
		candidates = append(candidates, serverAddressCandidate{address: site, source: "OfficialSite"})
	}
	return candidates
}

func resolveVerifiedServerAddress() (string, bool, []string, error) {
	var tried []string
	for _, candidate := range serverAddressCandidates() {
		address := candidate.address
		err := candidate.prepareErr
		if err == nil {
			address, err = api.NormalizeServerURL(address)
		}
		if err == nil {
			probe := newAPIClient(address, "", 10)
			_, err = probe.VerifyProjectServer()
		}
		if err != nil {
			detail := fmt.Sprintf("%s=%s: %v", candidate.source, safeServerAddress(candidate.address), err)
			if candidate.explicit {
				return "", false, tried, fmt.Errorf("%w: %s", ErrConfiguration, detail)
			}
			tried = append(tried, detail)
			continue
		}
		shouldSave := candidate.save
		if candidate.source == "--server" && !shouldSave {
			configuredAddress, normalizeErr := api.NormalizeServerURL(clicfg.GetString("server.primary"))
			if normalizeErr == nil {
				probe := newAPIClient(configuredAddress, "", 10)
				_, verifyErr := probe.VerifyProjectServer()
				shouldSave = verifyErr != nil
			}
		}
		return address, shouldSave, tried, nil
	}
	return "", false, tried, nil
}

func safeServerAddress(address string) string {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	parsed, err := url.Parse(address)
	if err != nil {
		return "[invalid URL]"
	}
	parsed.User = nil
	parsed.Path = ""
	parsed.RawPath = ""
	parsed.RawQuery = ""
	parsed.Fragment = ""
	if (parsed.Scheme == "" && parsed.Host == "") || ((parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Hostname() == "") {
		return "[invalid URL]"
	}
	return parsed.String()
}

func domainServerAddress(domain, port string) (string, error) {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return "", nil
	}
	if strings.Contains(domain, "://") {
		return api.NormalizeServerURL(domain)
	}
	if strings.ContainsAny(domain, "/?#@") {
		return "", api.ErrInvalidServerURL
	}
	hostInput := domain
	if strings.Count(domain, ":") > 1 && !strings.HasPrefix(domain, "[") {
		hostInput = "[" + domain + "]"
	}
	parsed, err := url.Parse("https://" + hostInput)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" {
		return "", api.ErrInvalidServerURL
	}
	selectedPort := strings.TrimSpace(port)
	if selectedPort == "" {
		selectedPort = parsed.Port()
	}
	scheme := "https"
	if selectedPort != "" {
		portNumber, parseErr := strconv.Atoi(selectedPort)
		if parseErr != nil || portNumber < 1 || portNumber > 65535 {
			return "", api.ErrInvalidServerURL
		}
		if portNumber == 80 {
			scheme = "http"
		}
	}
	host := parsed.Hostname()
	if selectedPort != "" {
		host = net.JoinHostPort(host, selectedPort)
	} else if net.ParseIP(host) != nil && strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if host == "" {
		return "", api.ErrInvalidServerURL
	}
	return api.NormalizeServerURL(scheme + "://" + host)
}

// saveServerToConfig saves server address to config file
// Per AI.md PART 32 line 42834: Save --server to server.primary
func saveServerToConfig(serverAddr string) error {
	clicfg.SetCLIConfigValue("server.primary", serverAddr)
	configPath, err := path.ConfigFile()
	if err != nil {
		return err
	}
	return clicfg.WriteConfigAs(configPath)
}

// backgroundAutodiscover performs autodiscovery and checks for CLI updates.
// Per AI.md PART 32: CLI checks cli_versions on every start; if current < available, notify user.
func backgroundAutodiscover() error {
	if apiClient == nil {
		return nil
	}

	info, err := apiClient.Autodiscover()
	if err != nil || info == nil {
		return nil
	}

	// Per AI.md PART 32: check cli_min_version — refuse further requests if too old
	if info.CLIMinVersion != "" {
		if versionLessThan(Version, info.CLIMinVersion) {
			platformKey := api.CurrentPlatform()
			if latest, ok := info.CLIVersions[platformKey]; ok && latest.Version != "" && versionLessThan(Version, latest.Version) {
				if clicfg.GetBool("update.auto") && !term.IsTerminal(int(os.Stdin.Fd())) {
					return installClientUpdate(latest, true)
				}
				if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd())) {
					fmt.Fprintln(os.Stderr, localizedCLITextf("A newer version of {binary} is available: {latest} (you have {current}). Run '{binary} --update yes' to upgrade.", "binary", getBinaryName(), "latest", latest.Version, "current", Version))
					fmt.Fprint(os.Stderr, localizedCLIText("Install this update now? [y/N] "))
					confirmed, readErr := readCLIConfirmation(bufio.NewReader(os.Stdin), os.Stderr)
					if readErr != nil {
						return fmt.Errorf("%s: %w", localizedCLIText("read update confirmation"), readErr)
					}
					if confirmed {
						return installClientUpdate(latest, false)
					}
				}
			}
			msg := localizedCLITextf("this CLI is too old; the server requires {version} — run '{binary} --update yes' to upgrade.",
				"version", info.CLIMinVersion, "binary", getBinaryName())
			if auditErr := recordCLIEvent("cli.update_forced", map[string]string{"current_version": Version, "minimum_version": info.CLIMinVersion}); auditErr != nil {
				slog.Error("failed to record CLI update audit event", "event", "cli.update_forced", "error", auditErr)
			}
			return fmt.Errorf("%w: %s", ErrClientUpdateRequired, msg)
		}
	}

	// Per AI.md PART 32: notify user if a newer version is available for this platform
	if len(info.CLIVersions) == 0 {
		return nil
	}
	platformKey := api.CurrentPlatform()
	if latest, ok := info.CLIVersions[platformKey]; ok {
		if versionLessThan(Version, latest.Version) {
			if clicfg.GetBool("update.auto") && !term.IsTerminal(int(os.Stdin.Fd())) {
				return installClientUpdate(latest, true)
			}
			fmt.Fprintln(os.Stderr, localizedCLITextf("A newer version of {binary} is available: {latest} (you have {current}). Run '{binary} --update yes' to upgrade.",
				"binary", getBinaryName(), "latest", latest.Version, "current", Version))
			if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd())) {
				fmt.Fprint(os.Stderr, localizedCLIText("Install this update now? [y/N] "))
				confirmed, readErr := readCLIConfirmation(bufio.NewReader(os.Stdin), os.Stderr)
				if readErr != nil {
					return fmt.Errorf("%s: %w", localizedCLIText("read update confirmation"), readErr)
				}
				if confirmed {
					return installClientUpdate(latest, false)
				}
			}
		}
	}
	return nil
}

func readCLIConfirmation(reader *bufio.Reader, output io.Writer) (bool, error) {
	for {
		answer, readErr := reader.ReadString('\n')
		confirmed, parseErr := config.ParseBool(answer, false)
		if parseErr == nil {
			return confirmed, nil
		}
		message := strings.ReplaceAll(localizedClientSetupText("choose_one"), "{choices}", "yes, no")
		if _, err := fmt.Fprintln(output, message); err != nil {
			return false, err
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return false, nil
			}
			return false, readErr
		}
	}
}

// versionLessThan compares the project's three published version formats.
// Incomparable formats and distinct devel commit IDs require an update.
func versionLessThan(a, b string) bool {
	kindA, kindB := versionKind(a), versionKind(b)
	if kindA != kindB {
		return true
	}
	switch kindA {
	case "stable":
		return semver.Compare(normalizeSemver(a), normalizeSemver(b)) < 0
	case "beta-semver":
		baseA := normalizeSemver(strings.TrimSuffix(a, "-beta"))
		baseB := normalizeSemver(strings.TrimSuffix(b, "-beta"))
		return semver.Compare(baseA, baseB) < 0
	case "beta-timestamp":
		return a[:14] < b[:14]
	default:
		return a != b
	}
}

func normalizeSemver(value string) string {
	value = strings.TrimPrefix(strings.TrimPrefix(value, "v"), "V")
	return "v" + value
}

func versionKind(value string) string {
	if len(value) == 19 && strings.HasSuffix(value, "-beta") {
		if _, err := time.Parse("20060102150405", value[:14]); err == nil {
			return "beta-timestamp"
		}
	}
	if strings.HasSuffix(value, "-beta") {
		base := normalizeSemver(strings.TrimSuffix(value, "-beta"))
		if semver.IsValid(base) && semver.Prerelease(base) == "" && semver.Build(base) == "" {
			return "beta-semver"
		}
	}
	if normalized := normalizeSemver(value); semver.IsValid(normalized) && semver.Prerelease(normalized) == "" {
		return "stable"
	}
	if len(value) == 7 {
		for _, character := range value {
			if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
				return "unknown"
			}
		}
		return "devel"
	}
	return "unknown"
}

// getToken returns the API token following PART 32 priority order
// Per AI.md PART 32 line 41436-41469
func getToken() (string, error) {
	// 1. --token flag (explicit)
	if token != "" {
		return token, nil
	}

	// 2. --token-file flag (file path)
	if tokenFile != "" {
		data, err := os.ReadFile(tokenFile)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(data)), nil
	}

	// 3. Environment variable: SCOURLI_TOKEN
	if envToken := os.Getenv("SCOURLI_TOKEN"); envToken != "" {
		return envToken, nil
	}
	if envToken := os.Getenv("TOKEN"); envToken != "" {
		return envToken, nil
	}

	// 4. Config file: cli.yml -> auth.token
	if cfgToken := clicfg.GetString("auth.token"); cfgToken != "" {
		return cfgToken, nil
	}

	// No token (anonymous access if allowed)
	return "", nil
}

// persistSuppliedToken saves --token only after the server confirms it is
// valid, and replaces an existing token only after that token is rejected.
func persistSuppliedToken(serverAddr string, timeout int) error {
	configuredToken := strings.TrimSpace(clicfg.GetString("auth.token"))
	if configuredToken != "" && validClientTokenSyntax(configuredToken) {
		_, configuredErr := newAPIClient(serverAddr, configuredToken, timeout).CheckAuth()
		if configuredErr == nil {
			return nil
		}
		if !errors.Is(configuredErr, api.ErrAuthentication) {
			return nil
		}
	}
	if _, err := newAPIClient(serverAddr, token, timeout).CheckAuth(); err != nil {
		return nil
	}
	return saveTokenToConfig(token)
}

// validClientTokenSyntax recognizes the project's operator and owner token
// formats so an obviously malformed configured value can be replaced without
// relying on a network response.
func validClientTokenSyntax(value string) bool {
	if len(value) != len("own_")+32 {
		return false
	}
	if !strings.HasPrefix(value, "own_") && !strings.HasPrefix(value, "adm_") {
		return false
	}
	for _, character := range value[4:] {
		if (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') {
			return false
		}
	}
	return true
}

// saveTokenToConfig writes a token only to the active cli.yml with private
// permissions. Environment and token-file credentials never use this helper.
func saveTokenToConfig(value string) error {
	clicfg.SetCLIConfigValue("auth.token", value)
	configFile, err := clicfg.ConfigFilePath()
	if err != nil {
		return err
	}
	return clicfg.WriteConfigAs(configFile)
}

// saveIssuedOwnerToken persists the owner identity created by an anonymous
// resource-creation request and discloses only the config-file location.
func saveIssuedOwnerToken(value string) error {
	if strings.TrimSpace(clicfg.GetString("auth.token")) != "" {
		return nil
	}
	configFile, err := clicfg.ConfigFilePath()
	if err != nil {
		return err
	}
	if err := saveTokenToConfig(value); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(os.Stderr, "Saved your owner token to %s\n", configFile); err != nil {
		return err
	}
	return nil
}

// ExecuteClientCLI is the CLI entry point. It parses os.Args, applies global
// configuration, dispatches to a subcommand if present, and otherwise runs the
// root search/TUI behavior. It returns an error on failure (handled by main).
func ExecuteClientCLI() error {
	return executeArgs(os.Args[1:])
}

// executeArgs runs the command tree against the provided argument slice.
// It is separated from ExecuteClientCLI so behavior can be exercised in tests.
func executeArgs(args []string) error {
	page, limit = 1, 20
	output = ""
	showHelp, showVersion = false, false
	for index, arg := range args {
		if arg == "--lang" && index+1 < len(args) {
			langFlag = args[index+1]
		} else if strings.HasPrefix(arg, "--lang=") {
			langFlag = strings.TrimPrefix(arg, "--lang=")
		}
	}
	if err := rootCmd.flags.Parse(normalizeBooleanFlagArguments(args)); err != nil {
		return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("invalid command-line arguments"))
	}

	// Parse flags before touching client state, then load configuration and
	// initialize runtime services in the specified startup order.
	if err := initConfig(); err != nil {
		return err
	}
	if runtimeInitializer != nil {
		if err := runtimeInitializer(); err != nil {
			return err
		}
	}
	if err := consumeUpdateCompletionMarker(); err != nil {
		return localizedFailure{message: localizedCLIText("client update failed"), cause: err}
	}
	if handled, err := HandleShellFlag(append([]string{"scourli-cli"}, args...)); handled {
		return err
	}
	if showHelp {
		return printRootHelp()
	}
	if showVersion {
		fmt.Print(versionString())
		return nil
	}
	if hasLongFlag(args, "output") && !supportedOutputFormat(output) {
		return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("--output must be table, json, or plain"))
	}
	if err := applyPaginationDefaults(args); err != nil {
		return err
	}
	if updateFlag != "" {
		if updateFlag != "check" && updateFlag != "yes" {
			return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("--update must be check or yes"))
		}
		return runClientUpdate(updateFlag)
	}

	rest := rootCmd.flags.Args()

	// Dispatch to a subcommand if the first positional matches one.
	if len(rest) > 0 {
		if sub, ok := rootCmd.subcommands[rest[0]]; ok {
			return sub.run(rest[1:])
		}
	}

	return rootCmd.run(rest)
}

func applyPaginationDefaults(args []string) error {
	for _, setting := range []struct {
		flagName string
		key      string
		fallback int
		value    *int
	}{
		{flagName: "page", key: "defaults.page", fallback: 1, value: &page},
		{flagName: "limit", key: "defaults.limit", fallback: 20, value: &limit},
	} {
		if hasLongFlag(args, setting.flagName) {
			continue
		}
		configured := clicfg.GetInt(setting.key)
		if configured < 1 {
			configured = setting.fallback
		}
		*setting.value = configured
	}
	return nil
}

func hasLongFlag(args []string, name string) bool {
	flagName := "--" + name
	for _, arg := range args {
		if arg == flagName || strings.HasPrefix(arg, flagName+"=") {
			return true
		}
	}
	return false
}

// printRootHelp prints the root command usage and flag descriptions.
func printRootHelp() error {
	fmt.Printf("%s %s - CLI for %s\n\n", getBinaryName(), Version, ProjectName)
	fmt.Printf("%s\n  %s [args] [flags]\n  %s\n\n%s:\n", localizedCLIText("Usage:"), getBinaryName(), localizedCLIText("Run without arguments for interactive TUI mode."), localizedCLIText("Flags"))
	shortNames := map[string]string{"help": "h", "version": "v"}
	argumentNames := map[string]string{
		"config": "NAME", "server": "URL", "token": "TOKEN", "token-file": "FILE",
		"user": "USER", "output": "FORMAT", "color": "MODE", "shell": "ACTION [SHELL]",
		"lang": "CODE", "update": "check|yes", "timeout": "SECONDS", "page": "N", "limit": "N",
	}
	var writeErr error
	rootCmd.flags.VisitAll(func(flag *flag.Flag) {
		if writeErr != nil {
			return
		}
		if flag.Name == "h" || flag.Name == "v" {
			return
		}
		name := "--" + flag.Name
		if short := shortNames[flag.Name]; short != "" {
			name = "-" + short + ", " + name
		}
		if argument := argumentNames[flag.Name]; argument != "" {
			name += " " + argument
		}
		usage := localizedCLIText(flag.Usage)
		if flag.Name == "server" {
			if strings.TrimSpace(OfficialSite) != "" {
				usage += " (default: " + strings.TrimSpace(OfficialSite) + ")"
			} else {
				usage += " (default: from cli.yml)"
			}
		} else if flag.Name == "output" {
			usage += " (default: from output.format in cli.yml; table)"
		} else if flag.Name == "lang" {
			usage += " (default: auto-detect from LANG)"
		} else if flag.Name == "timeout" {
			usage += " (default: from server.timeout in cli.yml)"
		} else if flag.DefValue != "" && flag.DefValue != "false" && flag.DefValue != "0" && flag.Name != "shell" && flag.Name != "update" {
			usage += " (default: " + flag.DefValue + ")"
		}
		_, writeErr = fmt.Fprintf(os.Stdout, "%-40s %s\n", name, usage)
	})
	if writeErr != nil {
		return writeErr
	}
	if len(rootCmd.subcommands) > 0 {
		fmt.Printf("\n%s:\n", localizedCLIText("Commands"))
		names := make([]string, 0, len(rootCmd.subcommands))
		for name := range rootCmd.subcommands {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			sub := rootCmd.subcommands[name]
			fmt.Printf("  %-12s %s\n", name, localizedCLIText(sub.Short))
		}
	}
	return nil
}

// initConfig sets defaults, loads the config file, and applies lang/color.
// Per AI.md PART 32: CLI Startup Sequence (NON-NEGOTIABLE).
func initConfig() error {
	// Per AI.md PART 8: apply --lang flag through the standard locale variable.
	if langFlag != "" {
		if err := os.Setenv("LANG", langFlag); err != nil {
			slog.Warn("failed to set LANG", "error", err)
		}
	}

	// Ensure all CLI directories exist with correct permissions after parsing
	// the arguments and before reading or writing any client files.
	if err := path.EnsureDirs(); err != nil {
		return localizedFailure{message: surface.Text("client.init.directories_failed"), cause: errors.Join(ErrConfiguration, err)}
	}

	if cfgFile != "" {
		// Resolve config path (handles relative/absolute paths and extensions).
		resolvedPath, err := path.ResolveConfigPath(cfgFile)
		if err != nil {
			return localizedFailure{message: surface.Text("client.init.config_invalid"), cause: errors.Join(ErrConfiguration, err)}
		} else {
			clicfg.SetConfigFile(resolvedPath)
		}
	} else {
		// Per AI.md PART 32 "Directory Structure": the client config is stored under the user config directory.
		configDir, err := path.ConfigDir()
		if err != nil {
			return localizedFailure{message: surface.Text("client.init.directories_failed"), cause: errors.Join(ErrConfiguration, err)}
		}
		clicfg.AddConfigPath(configDir)
		clicfg.SetConfigName("cli")
		clicfg.SetConfigType("yaml")
	}

	// Per AI.md PART 32 "cli.yml Configuration": configure the client defaults.
	// Server connection defaults.
	clicfg.SetDefault("server.primary", "")
	clicfg.SetDefault("update.auto", false)
	clicfg.SetDefault("server.api_version", "v1")
	clicfg.SetDefault("server.timeout", 30)
	clicfg.SetDefault("server.retry", 3)
	clicfg.SetDefault("server.retry_delay", "1s")

	// Authentication defaults.
	clicfg.SetDefault("auth.token", "")

	// Output preferences defaults.
	clicfg.SetDefault("output.format", "table")
	clicfg.SetDefault("output.color", "auto")
	clicfg.SetDefault("output.pager", "auto")
	clicfg.SetDefault("output.quiet", false)
	clicfg.SetDefault("output.verbose", false)
	clicfg.SetDefault("defaults.page", 1)
	clicfg.SetDefault("defaults.limit", 20)

	// TUI preferences defaults.
	clicfg.SetDefault("display.mode", "auto")
	clicfg.SetDefault("tui.enabled", true)
	clicfg.SetDefault("tui.theme", "dark")
	clicfg.SetDefault("tui.mouse", true)
	clicfg.SetDefault("tui.unicode", true)

	// Logging defaults - Per AI.md PART 32 lines 42749-42755.
	clicfg.SetDefault("log.level", "warn")
	clicfg.SetDefault("log.file", "")
	clicfg.SetDefault("log.rotate", "weekly,50MB")
	clicfg.SetDefault("log.keep", "none")

	// Cache defaults - Per AI.md PART 32 lines 42756-42760.
	clicfg.SetDefault("cache.enabled", true)
	clicfg.SetDefault("cache.ttl", 300)
	clicfg.SetDefault("cache.max_size", 100)

	// Debug default.
	clicfg.SetDefault("debug", false)

	configPath, err := clicfg.ConfigFilePath()
	if err != nil {
		return localizedFailure{message: surface.Text("client.init.config_invalid"), cause: errors.Join(ErrConfiguration, err)}
	}
	configReadableByOthers := false
	if _, statErr := os.Stat(configPath); statErr == nil {
		configReadableByOthers, err = path.ValidateConfigFileMode(configPath)
		if err != nil {
			return localizedFailure{message: surface.Text("client.init.config_invalid"), cause: errors.Join(ErrConfiguration, err)}
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return localizedFailure{message: surface.Text("client.init.config_invalid"), cause: errors.Join(ErrConfiguration, statErr)}
	}

	if err := clicfg.ReadInConfig(); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Debug("failed to read CLI configuration", "error", err)
		return localizedFailure{message: surface.Text("client.init.config_invalid"), cause: errors.Join(ErrConfiguration, err)}
	}
	if configReadableByOthers && clicfg.HasSensitiveConfigValue() {
		slog.Warn("CLI configuration contains credentials and is readable by group or others", "path", configPath)
	}
	if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
		withinConfigDir, pathErr := path.IsWithinConfigDir(configPath)
		if pathErr != nil {
			return localizedFailure{message: surface.Text("client.init.config_invalid"), cause: errors.Join(ErrConfiguration, pathErr)}
		}
		if !withinConfigDir {
			missingConfigErr := fmt.Errorf("explicit config file outside the user config directory must already exist")
			return localizedFailure{message: surface.Text("client.init.config_invalid"), cause: errors.Join(ErrConfiguration, missingConfigErr)}
		}
		if _, err := clicfg.CreateConfigIfMissing(configPath); err != nil {
			return localizedFailure{message: surface.Text("client.init.config_create_failed"), cause: err}
		}
		if err := clicfg.ReadInConfig(); err != nil {
			return localizedFailure{message: surface.Text("client.init.config_invalid"), cause: errors.Join(ErrConfiguration, err)}
		}
	} else if err != nil {
		return localizedFailure{message: surface.Text("client.init.config_invalid"), cause: errors.Join(ErrConfiguration, err)}
	}

	// Apply color after loading cli.yml so config output.color participates in
	// the AI.md PART 8 priority chain: --color, config, NO_COLOR, then TTY.
	applyColorMode()

	// Per AI.md PART 32: apply --debug/SCOURLI_DEBUG priority chain.
	// Debug mode enables verbose request/response tracing and TUI resize logging.
	applyDebugMode()
	return nil
}

func getBinaryName() string {
	return filepath.Base(os.Args[0])
}

// getOutputFormat resolves the output format (highest to lowest priority):
// --output flag → SCOURLI_OUTPUT_FORMAT env → output.format config.
// Per AI.md PART 32: env var mapping {PROJECT_NAME}_OUTPUT_FORMAT.
func getOutputFormat() string {
	if output != "" {
		return output
	}
	if envFormat := os.Getenv("SCOURLI_OUTPUT_FORMAT"); envFormat != "" {
		return strings.TrimSpace(envFormat)
	}
	if configured := strings.TrimSpace(clicfg.GetString("output.format")); configured != "" {
		return configured
	}
	return "table"
}

func supportedOutputFormat(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "table", "json", "plain":
		return true
	default:
		return false
	}
}

// applyColorMode applies the output policy to the shared display package.
func applyColorMode() {
	configColor := clicfg.GetString("output.color")
	environmentColor := os.Getenv("SCOURLI_OUTPUT_COLOR")
	display.InitOutput(config.NormalizeOutputColorOrAuto("--color", colorMode))
	if environmentColor != "" {
		environmentColor = config.NormalizeOutputColorOrAuto("SCOURLI_OUTPUT_COLOR", environmentColor)
	}
	if configColor != "" {
		configColor = config.NormalizeOutputColorOrAuto("output.color", configColor)
	}
	display.ApplyOutputConfig(environmentColor, configColor, config.OutputEmojiOverrideFromEnv(os.Getenv("SCOURLI_OUTPUT_EMOJI"), outputEmojiOverride()))
}

func outputEmojiOverride() *bool {
	if !clicfg.IsSet("output.emoji") {
		return nil
	}
	emoji, err := config.ParseBool(clicfg.GetString("output.emoji"), false)
	if err != nil {
		slog.Warn("invalid output.emoji setting; using automatic behavior", "setting", "output.emoji")
		return nil
	}
	return &emoji
}

// applyDebugMode applies the --debug/SCOURLI_DEBUG priority chain per AI.md PART 32.
// Priority: --debug flag → SCOURLI_DEBUG env var → config debug key → default false.
// Sets SCOURLI_DEBUG env so downstream packages (api client, TUI) pick it up.
func applyDebugMode() bool {
	resolved := debugMode

	// 2. SCOURLI_DEBUG env var (only when --debug flag not explicitly set).
	if !resolved {
		if envDebug := os.Getenv("SCOURLI_DEBUG"); envDebug != "" {
			parsed, err := config.ParseBool(envDebug, false)
			if err == nil {
				resolved = parsed
			}
		}
	}

	// 3. Config file: debug key.
	if !resolved {
		resolved = clicfg.GetBool("debug")
	}

	if resolved {
		if err := os.Setenv("SCOURLI_DEBUG", "1"); err != nil {
			slog.Warn("failed to enable SCOURLI_DEBUG", "error", err)
		}
	} else {
		if err := os.Setenv("SCOURLI_DEBUG", "0"); err != nil {
			slog.Warn("failed to disable SCOURLI_DEBUG", "error", err)
		}
	}

	debugMode = resolved
	return resolved
}
