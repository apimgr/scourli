package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/client/clicfg"
	clientgui "github.com/apimgr/scourli/src/client/gui"
	clientpath "github.com/apimgr/scourli/src/client/path"

	"github.com/apimgr/scourli/src/client/api"
	"github.com/apimgr/scourli/src/common/display"
	"github.com/apimgr/scourli/src/common/version"
)

// TestMain sets up HOME environment for all tests in this package.
// Per AI.md PART 13: Test data goes to temp directories, NEVER project directory.
func TestMain(m *testing.M) {
	// Save original HOME
	origHome := os.Getenv("HOME")

	// Create temp dir for tests and set HOME
	tempDir, err := os.MkdirTemp("", "search-cmd-test-")
	if err != nil {
		os.Exit(1)
	}
	os.Setenv("HOME", tempDir)

	// Run tests
	code := m.Run()

	// Restore HOME and cleanup
	if origHome != "" {
		os.Setenv("HOME", origHome)
	} else {
		os.Unsetenv("HOME")
	}
	os.RemoveAll(tempDir)

	os.Exit(code)
}

// Tests for package variables

func TestProjectName(t *testing.T) {
	if ProjectName != "scourli" {
		t.Errorf("ProjectName = %q, want %q", ProjectName, "scourli")
	}
}

func TestPaginationDefaultPrecedence(t *testing.T) {
	originalPage, originalLimit := page, limit
	defer func() {
		page, limit = originalPage, originalLimit
		clicfg.Reset()
	}()

	t.Run("flag wins", func(t *testing.T) {
		clicfg.Reset()
		clicfg.SetCLIConfigValue("defaults.page", 4)
		clicfg.SetCLIConfigValue("defaults.limit", 12)
		t.Setenv("SCOURLI_PAGE", "6")
		t.Setenv("SCOURLI_LIMIT", "30")
		page, limit = 2, 7
		if err := applyPaginationDefaults([]string{"--page", "2", "--limit=7"}); err != nil {
			t.Fatal(err)
		}
		if page != 2 || limit != 7 {
			t.Fatalf("page/limit = %d/%d, want explicit flags 2/7", page, limit)
		}
	})

	t.Run("undeclared pagination environment variables are ignored", func(t *testing.T) {
		clicfg.Reset()
		clicfg.SetCLIConfigValue("defaults.page", 4)
		clicfg.SetCLIConfigValue("defaults.limit", 12)
		t.Setenv("SCOURLI_PAGE", "6")
		t.Setenv("SCOURLI_LIMIT", "30")
		page, limit = 0, 0
		if err := applyPaginationDefaults(nil); err != nil {
			t.Fatal(err)
		}
		if page != 4 || limit != 12 {
			t.Fatalf("page/limit = %d/%d, want config 4/12", page, limit)
		}
	})

	t.Run("config wins over hardcoded default", func(t *testing.T) {
		clicfg.Reset()
		clicfg.SetCLIConfigValue("defaults.page", 3)
		clicfg.SetCLIConfigValue("defaults.limit", 17)
		t.Setenv("SCOURLI_PAGE", "")
		t.Setenv("SCOURLI_LIMIT", "")
		page, limit = 0, 0
		if err := applyPaginationDefaults(nil); err != nil {
			t.Fatal(err)
		}
		if page != 3 || limit != 17 {
			t.Fatalf("page/limit = %d/%d, want config 3/17", page, limit)
		}
	})

	t.Run("hardcoded default", func(t *testing.T) {
		clicfg.Reset()
		t.Setenv("SCOURLI_PAGE", "")
		t.Setenv("SCOURLI_LIMIT", "")
		page, limit = 0, 0
		if err := applyPaginationDefaults(nil); err != nil {
			t.Fatal(err)
		}
		if page != 1 || limit != 20 {
			t.Fatalf("page/limit = %d/%d, want hardcoded defaults 1/20", page, limit)
		}
	})
}

func TestVersion(t *testing.T) {
	if Version == "" {
		t.Error("Version should not be empty")
	}
}

func TestCommitID(t *testing.T) {
	if CommitID == "" {
		t.Error("CommitID should not be empty")
	}
}

func TestBuildDate(t *testing.T) {
	if BuildDate == "" {
		t.Error("BuildDate should not be empty")
	}
}

func TestVersionStringStartsWithCanonicalBuildMetadata(t *testing.T) {
	previousServer, previousOfficialSite, previousLanguage := server, OfficialSite, langFlag
	t.Cleanup(func() {
		server, OfficialSite = previousServer, previousOfficialSite
		langFlag = previousLanguage
		clicfg.Reset()
	})
	server, OfficialSite = "", ""
	langFlag = "en"
	clicfg.Reset()
	t.Setenv("SCOURLI_SERVER_PRIMARY", "")
	t.Setenv("DOMAIN", "")
	t.Setenv("PORT", "")

	lines := strings.Split(strings.TrimSuffix(versionString(), "\n"), "\n")
	if len(lines) < 4 {
		t.Fatalf("version output has %d lines, expected build metadata", len(lines))
	}
	wantFirst := getBinaryName() + " " + Version + " (" + CommitID + ")"
	if lines[0] != wantFirst {
		t.Fatalf("first version line = %q, want %q", lines[0], wantFirst)
	}
	if !strings.HasPrefix(lines[1], "Built: ") || !strings.HasPrefix(lines[2], "Go: ") || !strings.HasPrefix(lines[3], "OS/Arch: ") {
		t.Fatalf("build metadata lines are not in canonical order: %q", lines[:4])
	}
	if strings.Contains(versionString(), "Build Info:") || strings.Contains(versionString(), "Server: not configured") {
		t.Fatal("version output contains non-canonical labels when no server is configured")
	}
}

func TestHeadlessWithoutCommandReturnsUsageError(t *testing.T) {
	clicfg.Reset()
	clicfg.SetCLIConfigValue("display.mode", "auto")
	t.Setenv("TERM", "dumb")
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("SSH_CLIENT", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("MOSH", "")
	t.Setenv("MOSH_IP", "")
	t.Setenv("MOSH_KEY", "")
	t.Cleanup(clicfg.Reset)
	if env := display.DetectDisplayEnv(); env.HasDisplay || env.IsTerminal {
		t.Skip("test requires a headless, non-interactive environment")
	}

	err := runInteractive()
	if err == nil || ExitCodeForError(err) != 2 {
		t.Fatalf("runInteractive() error = %v, exit code = %d; want usage error (2)", err, ExitCodeForError(err))
	}
	if !strings.Contains(err.Error(), localizedCLIText("Usage:")) || !strings.Contains(err.Error(), "[args] [flags]") {
		t.Fatalf("headless usage error lacks command syntax: %v", err)
	}
}

func TestDumbTerminalDoesNotLaunchConfiguredGUIOrTUI(t *testing.T) {
	for _, test := range []struct {
		mode      string
		message   string
		wantUsage bool
	}{
		{mode: "auto", message: "no search query provided", wantUsage: true},
		{mode: "gui", message: "no search query provided", wantUsage: true},
		{mode: "tui", message: "TUI mode requires an interactive terminal"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			clicfg.Reset()
			t.Cleanup(clicfg.Reset)
			clicfg.SetCLIConfigValue("display.mode", test.mode)
			t.Setenv("TERM", "dumb")

			resolveServer := func() (string, bool, []string, error) {
				return "https://server.example.test", false, nil, nil
			}
			runSetup := func() error {
				t.Fatal("setup wizard ran despite a valid server candidate")
				return nil
			}
			err := runInteractiveWithDependencies(display.DisplayEnv{IsTerminal: true, HasDisplay: true}, resolveServer, runSetup)
			wantErrText := localizedCLIText(test.message)
			if err == nil || !strings.Contains(err.Error(), wantErrText) {
				t.Fatalf("runInteractiveWithDependencies(%q) error = %v, want %q", test.mode, err, wantErrText)
			}
			if test.wantUsage && !errors.Is(err, ErrUsage) {
				t.Fatalf("runInteractiveWithDependencies(%q) error = %v, want usage error", test.mode, err)
			}
		})
	}
}

func TestDumbTerminalRunsInlineSetupWithoutServerCandidate(t *testing.T) {
	clicfg.Reset()
	t.Cleanup(clicfg.Reset)
	clicfg.SetCLIConfigValue("display.mode", "auto")
	t.Setenv("TERM", "dumb")

	wizardCalled := false
	err := runInteractiveWithDependencies(
		display.DisplayEnv{IsTerminal: true},
		func() (string, bool, []string, error) { return "", false, nil, nil },
		func() error {
			wizardCalled = true
			return nil
		},
	)
	if err != nil {
		t.Fatalf("runInteractiveWithDependencies() error = %v, want successful inline setup", err)
	}
	if !wizardCalled {
		t.Fatal("runInteractiveWithDependencies() did not run the setup wizard when no server resolved")
	}
}

func TestDefaultClientMapsUnsupportedGUIToHeadlessWithoutTerminal(t *testing.T) {
	if clientgui.IsGUIAvailable() {
		t.Skip("GUI-enabled builds open the native application")
	}
	clicfg.Reset()
	t.Cleanup(clicfg.Reset)
	clicfg.SetCLIConfigValue("display.mode", "auto")
	t.Setenv("TERM", "xterm")

	err := runInteractiveWithDependencies(
		display.DisplayEnv{HasDisplay: true},
		func() (string, bool, []string, error) {
			t.Fatal("server resolution ran in headless mode")
			return "", false, nil, nil
		},
		func() error {
			t.Fatal("setup wizard ran without an interactive terminal")
			return nil
		},
	)
	if !errors.Is(err, ErrUsage) {
		t.Fatalf("runInteractiveWithDependencies() error = %v, want headless usage error", err)
	}
}

func TestSetBuildInfo(t *testing.T) {
	previous := [5]string{Version, CommitID, BuildEpoch, BuildDate, OfficialSite}
	previousAPIName, previousAPIVersion := api.ProjectName, api.Version
	t.Cleanup(func() {
		Version, CommitID, BuildEpoch, BuildDate, OfficialSite = previous[0], previous[1], previous[2], previous[3], previous[4]
		api.ProjectName, api.Version = previousAPIName, previousAPIVersion
	})

	SetBuildInfo("1.2.3", "abc1234", "1765112713", "2025-12-07T09:05:13Z", "https://scour.li")
	if Version != "1.2.3" || CommitID != "abc1234" || BuildEpoch != "1765112713" || BuildDate != "2025-12-07T09:05:13Z" || OfficialSite != "https://scour.li" {
		t.Fatalf("SetBuildInfo() did not update CLI build metadata")
	}
	if api.ProjectName != ProjectName || api.Version != Version {
		t.Fatalf("SetBuildInfo() did not synchronize API metadata")
	}
}

// Tests for resolveServerAddress

func TestResolveServerAddressFromFlag(t *testing.T) {
	clicfg.Reset()
	server = "https://flag.example.com"

	addr, shouldSave := resolveServerAddress()

	if addr != "https://flag.example.com" {
		t.Errorf("resolveServerAddress() = %q, want 'https://flag.example.com'", addr)
	}
	if !shouldSave {
		t.Error("shouldSave should be true when config is empty")
	}

	server = ""
}

func TestResolveServerAddressFromFlagWithExistingConfig(t *testing.T) {
	clicfg.Reset()
	clicfg.SetCLIConfigValue("server.primary", "https://existing.example.com")
	server = "https://flag.example.com"

	addr, shouldSave := resolveServerAddress()

	if addr != "https://flag.example.com" {
		t.Errorf("resolveServerAddress() = %q", addr)
	}
	if shouldSave {
		t.Error("shouldSave should be false when config already has value")
	}

	server = ""
}

func TestResolveServerAddressFromPrimary(t *testing.T) {
	clicfg.Reset()
	server = ""
	clicfg.SetCLIConfigValue("server.primary", "https://primary.example.com")

	addr, shouldSave := resolveServerAddress()

	if addr != "https://primary.example.com" {
		t.Errorf("resolveServerAddress() = %q", addr)
	}
	if shouldSave {
		t.Error("shouldSave should be false for config value")
	}
}

func TestResolveServerAddressFromLegacy(t *testing.T) {
	clicfg.Reset()
	server = ""
	clicfg.SetCLIConfigValue("server.address", "https://legacy.example.com")
	savedSite := OfficialSite
	OfficialSite = ""
	defer func() { OfficialSite = savedSite }()

	addr, shouldSave := resolveServerAddress()

	if addr != "" {
		t.Errorf("resolveServerAddress() = %q, want legacy key ignored", addr)
	}
	if shouldSave {
		t.Error("shouldSave should be false for legacy config")
	}
}

func TestResolveServerAddressEmpty(t *testing.T) {
	clicfg.Reset()
	server = ""
	// Clear env and compiled default so the empty-case test remains meaningful
	t.Setenv("SCOURLI_SERVER_PRIMARY", "")
	t.Setenv("DOMAIN", "")
	t.Setenv("PORT", "")
	savedSite := OfficialSite
	OfficialSite = ""
	defer func() { OfficialSite = savedSite }()

	addr, shouldSave := resolveServerAddress()

	if addr != "" {
		t.Errorf("resolveServerAddress() = %q, want empty", addr)
	}
	if shouldSave {
		t.Error("shouldSave should be false when no server")
	}
}

// Tests for getToken

func TestGetTokenFromFlag(t *testing.T) {
	clicfg.Reset()
	token = "flag-token"

	// Set HOME to temp directory per AI.md PART 13 (test data goes to temp dirs)
	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	// HOME restored by TestMain

	result, err := getToken()
	if err != nil {
		t.Fatal(err)
	}

	if result != "flag-token" {
		t.Errorf("getToken() = %q, want 'flag-token'", result)
	}

	token = ""
}

func TestGetTokenFromFile(t *testing.T) {
	clicfg.Reset()
	token = ""

	tempDir := t.TempDir()
	tokenPath := filepath.Join(tempDir, "testtoken")
	os.WriteFile(tokenPath, []byte("file-token\n"), 0o600)
	tokenFile = tokenPath

	// Set HOME to temp directory per AI.md PART 13 (test data goes to temp dirs)
	os.Setenv("HOME", tempDir)
	// HOME restored by TestMain

	result, err := getToken()
	if err != nil {
		t.Fatal(err)
	}

	if result != "file-token" {
		t.Errorf("getToken() = %q, want 'file-token'", result)
	}

	tokenFile = ""
}

func TestValidClientTokenSyntax(t *testing.T) {
	for _, test := range []struct {
		value string
		valid bool
	}{
		{"adm_0123456789abcdefghijklmnopqrstuv", true},
		{"own_0123456789abcdefghijklmnopqrstuv", true},
		{"adm_short", false},
		{"other_0123456789abcdefghijklmnopqrstuv", false},
		{"own_0123456789abcdefghijklmnopqrstuv/", false},
	} {
		if got := validClientTokenSyntax(test.value); got != test.valid {
			t.Errorf("validClientTokenSyntax(%q) = %v, want %v", test.value, got, test.valid)
		}
	}
}

func TestPersistSuppliedTokenRequiresConfirmedValidity(t *testing.T) {
	configFile := clientTestConfigFile(t)
	oldToken := token
	t.Cleanup(func() {
		token = oldToken
		clicfg.Reset()
	})
	token = "new-token"

	t.Run("save only after 200", func(t *testing.T) {
		clicfg.Reset()
		clicfg.SetConfigFile(configFile)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/server/auth/check" {
				t.Errorf("auth check path = %q", r.URL.Path)
			}
			if r.Header.Get("Authorization") != "Bearer new-token" {
				t.Errorf("Authorization = %q, want supplied token", r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"kind":"owner"}}`))
		}))
		defer server.Close()

		if err := persistSuppliedToken(server.URL, 2); err != nil {
			t.Fatal(err)
		}
		if got := clicfg.GetString("auth.token"); got != "new-token" {
			t.Fatalf("auth.token = %q, want confirmed token", got)
		}
	})

	t.Run("do not save on unauthorized or indeterminate response", func(t *testing.T) {
		for _, status := range []int{http.StatusUnauthorized, http.StatusServiceUnavailable} {
			t.Run(http.StatusText(status), func(t *testing.T) {
				clicfg.Reset()
				clicfg.SetConfigFile(configFile)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(status)
				}))
				defer server.Close()
				if err := persistSuppliedToken(server.URL, 2); err != nil {
					t.Fatal(err)
				}
				if got := clicfg.GetString("auth.token"); got != "" {
					t.Fatalf("auth.token = %q, want empty", got)
				}
			})
		}
	})

	t.Run("replace only after configured token gets 401", func(t *testing.T) {
		clicfg.Reset()
		clicfg.SetConfigFile(configFile)
		clicfg.SetCLIConfigValue("auth.token", "old-token")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Header.Get("Authorization") == "Bearer old-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":{"kind":"operator"}}`))
		}))
		defer server.Close()
		if err := persistSuppliedToken(server.URL, 2); err != nil {
			t.Fatal(err)
		}
		if got := clicfg.GetString("auth.token"); got != "new-token" {
			t.Fatalf("auth.token = %q, want replacement token", got)
		}
	})

	t.Run("keep valid configured token when flag supplies another token", func(t *testing.T) {
		clicfg.Reset()
		clicfg.SetConfigFile(configFile)
		clicfg.SetCLIConfigValue("auth.token", "own_0123456789abcdefghijklmnopqrstuv")
		requests := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			if r.Header.Get("Authorization") != "Bearer own_0123456789abcdefghijklmnopqrstuv" {
				t.Errorf("Authorization = %q, want configured token", r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"kind":"owner"}}`))
		}))
		defer server.Close()
		if err := persistSuppliedToken(server.URL, 2); err != nil {
			t.Fatal(err)
		}
		if requests != 1 {
			t.Errorf("auth check requests = %d, want only configured-token validation", requests)
		}
		if got := clicfg.GetString("auth.token"); got != "own_0123456789abcdefghijklmnopqrstuv" {
			t.Errorf("auth.token = %q, want valid configured token preserved", got)
		}
	})

	t.Run("preserve configured token on indeterminate old-token check", func(t *testing.T) {
		clicfg.Reset()
		clicfg.SetConfigFile(configFile)
		clicfg.SetCLIConfigValue("auth.token", "old-token")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()
		if err := persistSuppliedToken(server.URL, 2); err != nil {
			t.Fatal(err)
		}
		if got := clicfg.GetString("auth.token"); got != "old-token" {
			t.Fatalf("auth.token = %q, want preserved configured token", got)
		}
	})
}

func TestSaveIssuedOwnerTokenStoresOnlyWhenConfigIsEmpty(t *testing.T) {
	configFile := clientTestConfigFile(t)
	clicfg.Reset()
	clicfg.SetConfigFile(configFile)
	if err := saveIssuedOwnerToken("own_0123456789abcdefghijklmnopqrstuv"); err != nil {
		t.Fatalf("saveIssuedOwnerToken() error = %v", err)
	}
	if got := clicfg.GetString("auth.token"); got != "own_0123456789abcdefghijklmnopqrstuv" {
		t.Fatalf("auth.token = %q, want issued owner token", got)
	}
	info, err := os.Stat(configFile)
	if err != nil {
		t.Fatalf("stat cli.yml: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("cli.yml mode = %o, want 600", info.Mode().Perm())
	}

	clicfg.SetCLIConfigValue("auth.token", "existing-token")
	if err := saveIssuedOwnerToken("own_replacementtokenmustnotreplace"); err != nil {
		t.Fatal(err)
	}
	if got := clicfg.GetString("auth.token"); got != "existing-token" {
		t.Errorf("auth.token = %q, want existing token preserved", got)
	}
}

func clientTestConfigFile(t *testing.T) string {
	t.Helper()
	dir, err := clientpath.ConfigDir()
	if err != nil {
		t.Fatalf("resolve CLI config directory: %v", err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatalf("create CLI config directory: %v", err)
	}
	return filepath.Join(dir, "cli.yml")
}

func TestGetTokenFromEnv(t *testing.T) {
	clicfg.Reset()
	token = ""
	tokenFile = ""
	os.Setenv("SCOURLI_TOKEN", "env-token")
	defer os.Unsetenv("SCOURLI_TOKEN")

	// Set HOME to temp directory per AI.md PART 13 (test data goes to temp dirs)
	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	// HOME restored by TestMain

	result, err := getToken()
	if err != nil {
		t.Fatal(err)
	}

	if result != "env-token" {
		t.Errorf("getToken() = %q, want 'env-token'", result)
	}
}

func TestGetTokenFromConfig(t *testing.T) {
	clicfg.Reset()
	token = ""
	tokenFile = ""
	os.Unsetenv("SCOURLI_TOKEN")
	clicfg.SetCLIConfigValue("auth.token", "config-token")

	// Set HOME to temp directory per AI.md PART 13 (test data goes to temp dirs)
	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	// HOME restored by TestMain

	result, err := getToken()
	if err != nil {
		t.Fatal(err)
	}

	if result != "config-token" {
		t.Errorf("getToken() = %q, want 'config-token'", result)
	}
}

func TestGetTokenIgnoresUndeclaredLegacySources(t *testing.T) {
	clicfg.Reset()
	token = ""
	tokenFile = ""
	os.Unsetenv("SCOURLI_TOKEN")
	os.Unsetenv("TOKEN")
	clicfg.SetCLIConfigValue("auth.token_file", filepath.Join(t.TempDir(), "legacy-token"))
	clicfg.SetCLIConfigValue("server.token", "operator-token-is-not-a-client-token")

	// Set HOME to temp directory per AI.md PART 13 (test data goes to temp dirs)
	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	// HOME restored by TestMain

	result, err := getToken()
	if err != nil {
		t.Fatal(err)
	}
	if result != "" {
		t.Fatalf("getToken() = %q, want empty; undeclared legacy sources must be ignored", result)
	}
}

func TestGetTokenPriority(t *testing.T) {
	clicfg.Reset()
	token = "flag-token"
	os.Setenv("SCOURLI_TOKEN", "env-token")
	clicfg.SetCLIConfigValue("auth.token", "config-token")
	defer os.Unsetenv("SCOURLI_TOKEN")

	// Set HOME to temp directory per AI.md PART 13 (test data goes to temp dirs)
	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	// HOME restored by TestMain

	result, err := getToken()
	if err != nil {
		t.Fatal(err)
	}

	// Flag should have highest priority
	if result != "flag-token" {
		t.Errorf("getToken() = %q, want 'flag-token'", result)
	}

	token = ""
}

// Tests for getBinaryName

func TestGetBinaryName(t *testing.T) {
	name := getBinaryName()

	if name == "" {
		t.Error("getBinaryName() returned empty string")
	}
}

// Tests for getOutputFormat

func TestGetOutputFormatFromFlag(t *testing.T) {
	clicfg.Reset()
	t.Setenv("SCOURLI_OUTPUT_FORMAT", "plain")
	clicfg.SetCLIConfigValue("output.format", "plain")
	output = "json"

	result := getOutputFormat()

	if result != "json" {
		t.Errorf("getOutputFormat() = %q, want 'json'", result)
	}

	output = ""
}

func TestGetOutputFormatFromConfig(t *testing.T) {
	clicfg.Reset()
	t.Setenv("SCOURLI_OUTPUT_FORMAT", "")
	output = ""
	clicfg.SetCLIConfigValue("output.format", "plain")

	result := getOutputFormat()

	if result != "plain" {
		t.Errorf("getOutputFormat() = %q, want 'plain'", result)
	}
}

func TestGetOutputFormatFromEnvironment(t *testing.T) {
	clicfg.Reset()
	t.Setenv("SCOURLI_OUTPUT_FORMAT", "json")
	clicfg.SetCLIConfigValue("output.format", "plain")
	output = ""

	if result := getOutputFormat(); result != "json" {
		t.Errorf("getOutputFormat() = %q, want 'json'", result)
	}
}

func TestGetOutputFormatDefault(t *testing.T) {
	clicfg.Reset()
	t.Setenv("SCOURLI_OUTPUT_FORMAT", "")
	output = ""

	result := getOutputFormat()
	if result != "table" {
		t.Errorf("getOutputFormat() = %q, want 'table'", result)
	}
}

// Tests for saveServerToConfig

func TestSaveServerToConfig(t *testing.T) {
	clicfg.Reset()
	tempDir := t.TempDir()

	// Set HOME to temp directory per AI.md PART 13 (test data goes to temp dirs)
	os.Setenv("HOME", tempDir)
	// HOME restored by TestMain

	// Set config path
	clicfg.SetCLIConfigValue("server.primary", "")

	if err := saveServerToConfig("https://saved.example.com"); err != nil {
		t.Fatalf("saveServerToConfig() error = %v", err)
	}

	if clicfg.GetString("server.primary") != "https://saved.example.com" {
		t.Error("saveServerToConfig() should set server.primary")
	}
}

// Tests for initClient

func TestInitClientNoServer(t *testing.T) {
	clicfg.Reset()
	server = ""
	apiClient = nil
	// Clear env and compiled default so that no server is found
	t.Setenv("SCOURLI_SERVER_PRIMARY", "")
	t.Setenv("DOMAIN", "")
	t.Setenv("PORT", "")
	savedSite := OfficialSite
	OfficialSite = ""
	defer func() { OfficialSite = savedSite }()

	err := initClient()

	if err == nil {
		t.Error("initClient() should return error when no server configured")
	}
}

func TestInitClientWithServer(t *testing.T) {
	// Create test server
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/autodiscover" {
			json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": map[string]interface{}{"name": "scourli", "version": "1.0.0"}})
		} else {
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil

	err := initClient()
	if err != nil {
		t.Fatalf("initClient() error = %v", err)
	}

	if apiClient == nil {
		t.Error("apiClient should not be nil after initClient()")
	}

	server = ""
}

func TestInitClientWithUserContext(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": map[string]interface{}{"name": "scourli", "version": "1.0.0"}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	userCtx = "@testuser"
	apiClient = nil

	err := initClient()
	if err != nil {
		t.Fatalf("initClient() error = %v", err)
	}

	if apiClient.UserContext != "@testuser" {
		t.Errorf("UserContext = %q, want '@testuser'", apiClient.UserContext)
	}

	server = ""
	userCtx = ""
}

func TestInitClientWithTimeout(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": map[string]interface{}{"name": "scourli", "version": "1.0.0"}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	timeout = 60
	apiClient = nil

	err := initClient()
	if err != nil {
		t.Fatalf("initClient() error = %v", err)
	}

	server = ""
	timeout = 0
}

// Tests for backgroundAutodiscover

func TestBackgroundAutodiscoverNilClient(t *testing.T) {
	apiClient = nil

	// Should not panic
	backgroundAutodiscover()
}

func TestBackgroundAutodiscoverSuccess(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.AutodiscoverResponse{}})
	}))
	defer testServer.Close()

	apiClient = api.NewClient(testServer.URL, "", 30)

	// Should not panic
	backgroundAutodiscover()
}

func TestBackgroundAutodiscoverWithResponse(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := api.AutodiscoverResponse{Name: "scourli", Version: "1.0.0", API: api.AutodiscoverAPIInfo{CurrentVersion: "v1"}}
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": resp})
	}))
	defer testServer.Close()

	clicfg.Reset()
	apiClient = api.NewClient(testServer.URL, "", 30)

	backgroundAutodiscover()
}

func TestBackgroundAutodiscoverRefusesCLIBelowPublishedMinimum(t *testing.T) {
	originalVersion := Version
	originalAuditRecorder := auditRecorder
	originalClient := apiClient
	t.Cleanup(func() {
		Version = originalVersion
		auditRecorder = originalAuditRecorder
		apiClient = originalClient
	})
	Version = "1.0.0"
	auditEvents := 0
	auditRecorder = func(event string, fields map[string]string) error {
		if event != "cli.update_forced" || fields["minimum_version"] != "1.2.0" {
			t.Errorf("forced update audit = %q, %#v", event, fields)
		}
		auditEvents++
		return nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/autodiscover" {
			t.Errorf("request path = %q, want autodiscover", r.URL.Path)
		}
		response := api.AutodiscoverResponse{
			Name:          "scourli",
			CLIMinVersion: "1.2.0",
			CLIVersions:   map[string]api.CLIBinaryInfo{api.CurrentPlatform(): {Version: "1.2.0", SHA256: strings.Repeat("a", 64)}},
		}
		if err := json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": response}); err != nil {
			t.Errorf("encode autodiscover response: %v", err)
		}
	}))
	defer server.Close()
	apiClient = api.NewClient(server.URL, "", 30)

	err := backgroundAutodiscover()
	if !errors.Is(err, ErrClientUpdateRequired) {
		t.Fatalf("backgroundAutodiscover() error = %v, want required update", err)
	}
	if !strings.Contains(err.Error(), "server requires 1.2.0") {
		t.Errorf("forced update error = %q, missing required version", err)
	}
	if auditEvents != 1 {
		t.Errorf("forced update audit events = %d, want 1", auditEvents)
	}
}

func TestReadCLIConfirmationUsesSharedBooleanVocabulary(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{name: "truthy word", input: "always\n", want: true},
		{name: "falsey word", input: "none\n", want: false},
		{name: "invalid answer retries", input: "perhaps\nokay\n", want: true},
		{name: "empty input uses no default", input: "", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			got, err := readCLIConfirmation(bufio.NewReader(strings.NewReader(test.input)), &output)
			if err != nil {
				t.Fatalf("readCLIConfirmation() error = %v", err)
			}
			if got != test.want {
				t.Errorf("readCLIConfirmation() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestCompatibilityVerdictUsesLocalizedLabels(t *testing.T) {
	tests := []struct {
		name   string
		local  string
		remote string
		want   string
	}{
		{name: "matching versions", local: "1.2.3", remote: "1.2.3", want: "compatible"},
		{name: "minor drift", local: "1.2.3", remote: "1.3.0", want: "compatible"},
		{name: "patch drift", local: "1.2.3", remote: "1.2.4", want: "compatible"},
		{name: "major minor drift", local: "1.2.3", remote: "2.0.0", want: "incompatible"},
		{name: "development version", local: "dev", remote: "1.2.3", want: "unverified"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := compatibilityVerdict(test.local, test.remote); got != localizedCLIText(test.want) {
				t.Errorf("compatibilityVerdict(%q, %q) = %q, want localized %q", test.local, test.remote, got, test.want)
			}
		})
	}
}

func TestVersionLessThanUsesPublishedVersionFormats(t *testing.T) {
	tests := []struct {
		name   string
		local  string
		remote string
		want   bool
	}{
		{name: "stable semver older", local: "1.2.3", remote: "1.2.4", want: true},
		{name: "stable semver newer", local: "1.2.4", remote: "1.2.3", want: false},
		{name: "beta timestamp older", local: "20261206120000-beta", remote: "20261207120000-beta", want: true},
		{name: "beta semver compares base version", local: "1.2.3-beta", remote: "1.2.4-beta", want: true},
		{name: "beta timestamp formats are incomparable", local: "20261206120000-beta", remote: "1.2.3-beta", want: true},
		{name: "beta semver accepts uppercase prefix", local: "V1.2.3-beta", remote: "v1.2.3-beta", want: false},
		{name: "stable and beta semver are incomparable", local: "1.2.4", remote: "1.2.3-beta", want: true},
		{name: "matching devel commit", local: "abcdef0", remote: "abcdef0", want: false},
		{name: "different devel commit", local: "abcdef0", remote: "1234567", want: true},
		{name: "stable and beta are incomparable", local: "1.2.3", remote: "20261207120000-beta", want: true},
		{name: "devel sentinel and stable are incomparable", local: "devel", remote: "1.2.3", want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := versionLessThan(test.local, test.remote); got != test.want {
				t.Errorf("versionLessThan(%q, %q) = %v, want %v", test.local, test.remote, got, test.want)
			}
		})
	}
}

// Tests for runSearch

func TestRunSearchSuccess(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == version.APIPrefix+"/search" {
			// Per AI.md PART 14: Wrapped response format {"ok": true, "data": {...}}
			json.NewEncoder(w).Encode(map[string]interface{}{
				"ok": true,
				"data": api.SearchResponse{
					Results: []api.SearchResult{
						{Title: "Test", URL: "https://example.com", Score: 0.9},
					},
					Query: "test",
					Pagination: api.SearchPagination{
						Page:  1,
						Limit: 10,
						Total: 1,
						Pages: 1,
					},
				},
			})
		} else {
			json.NewEncoder(w).Encode(map[string]interface{}{})
		}
	}))
	defer testServer.Close()

	clicfg.Reset()
	apiClient = api.NewClient(testServer.URL, "", 30)
	output = "plain"
	page = 1
	limit = 10

	err := runSearch("test query")
	if err != nil {
		t.Fatalf("runSearch() error = %v", err)
	}

	output = ""
}

func TestRunSearchJSONOutput(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format {"ok": true, "data": {...}}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"ok": true,
			"data": api.SearchResponse{
				Results: []api.SearchResult{},
				Pagination: api.SearchPagination{
					Page:  1,
					Limit: 10,
					Total: 0,
					Pages: 0,
				},
			},
		})
	}))
	defer testServer.Close()

	clicfg.Reset()
	apiClient = api.NewClient(testServer.URL, "", 30)
	output = "json"

	err := runSearch("test")
	if err != nil {
		t.Fatalf("runSearch() with json output error = %v", err)
	}

	output = ""
}

func TestRunSearchTableOutput(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format {"ok": true, "data": {...}}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"ok": true,
			"data": api.SearchResponse{
				Results: []api.SearchResult{
					{Title: "Very Long Title That Should Be Truncated Because It Exceeds Fifty Characters", URL: "https://example.com", Score: 0.5},
				},
				Pagination: api.SearchPagination{
					Page:  1,
					Limit: 10,
					Total: 1,
					Pages: 1,
				},
			},
		})
	}))
	defer testServer.Close()

	clicfg.Reset()
	apiClient = api.NewClient(testServer.URL, "", 30)
	output = "table"

	err := runSearch("test")
	if err != nil {
		t.Fatalf("runSearch() with table output error = %v", err)
	}

	output = ""
}

func TestRunSearchInitializesClient(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format {"ok": true, "data": {...}}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":   true,
			"data": api.SearchResponse{},
		})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "plain"

	err := runSearch("test")
	if err != nil {
		t.Fatalf("runSearch() error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunSearchError(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer testServer.Close()

	clicfg.Reset()
	apiClient = api.NewClient(testServer.URL, "", 30)

	err := runSearch("test")

	if err == nil {
		t.Error("runSearch() should return error on server error")
	}
}

// Tests for initConfig

func TestInitConfig(t *testing.T) {
	clicfg.Reset()
	cfgFile = ""

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	// HOME restored by TestMain

	// Should not panic
	initConfig()
}

func TestInitConfigWithFile(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "test.yml")
	os.WriteFile(configPath, []byte("server:\n  primary: https://test.example.com\n"), 0o600)

	clicfg.Reset()
	cfgFile = configPath

	initConfig()

	cfgFile = ""
}

func TestInitConfigDefaults(t *testing.T) {
	clicfg.Reset()
	cfgFile = ""

	tempDir := t.TempDir()
	os.Setenv("HOME", tempDir)
	// HOME restored by TestMain

	initConfig()

	// Verify defaults are set
	if clicfg.GetInt("server.timeout") != 30 {
		t.Errorf("default server.timeout = %d, want 30", clicfg.GetInt("server.timeout"))
	}
	if clicfg.GetInt("server.retry") != 3 {
		t.Errorf("default server.retry = %d, want 3", clicfg.GetInt("server.retry"))
	}
	if clicfg.GetString("server.retry_delay") != "1s" {
		t.Errorf("default server.retry_delay = %q, want 1s", clicfg.GetString("server.retry_delay"))
	}
	if clicfg.GetString("output.format") != "table" {
		t.Errorf("default output.format = %q, want 'table'", clicfg.GetString("output.format"))
	}
	if clicfg.GetInt("cache.ttl") != 300 {
		t.Errorf("default cache.ttl = %d, want 300", clicfg.GetInt("cache.ttl"))
	}
	if clicfg.IsSet("update.check_interval") {
		t.Error("unsupported update.check_interval default must not be defined")
	}
}

func TestInitConfigCreatesDefaultFileWithPrivateMode(t *testing.T) {
	oldConfig := cfgFile
	t.Cleanup(func() {
		cfgFile = oldConfig
		clicfg.Reset()
	})
	cfgFile = ""
	clicfg.Reset()
	home := t.TempDir()
	t.Setenv("HOME", home)
	configRoot := filepath.Join(home, ".config", "apimgr", "scourli")
	if runtime.GOOS == "windows" {
		appData := t.TempDir()
		t.Setenv("APPDATA", appData)
		configRoot = filepath.Join(appData, "apimgr", "scourli")
	}

	if err := initConfig(); err != nil {
		t.Fatalf("initConfig() error = %v", err)
	}
	configPath := filepath.Join(configRoot, "cli.yml")
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatalf("default config was not created: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("config mode = %04o, want 0600", info.Mode().Perm())
	}
	contents, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read created config: %v", err)
	}
	if !strings.Contains(string(contents), "server:") || !strings.Contains(string(contents), "format: table") {
		t.Fatalf("created config does not contain sane defaults: %s", contents)
	}
}

// Tests for Execute

func TestExecuteHelp(t *testing.T) {
	// Reset rootCmd for testing
	oldArgs := os.Args
	os.Args = []string{"test", "--help"}
	defer func() { os.Args = oldArgs }()

	// Execute with help flag shouldn't error
	// Note: This will print help output
}

func TestRootHelpMatchesClientSpecShape(t *testing.T) {
	previousStdout := os.Stdout
	previousArgs := os.Args
	os.Args = []string{"scourli-cli"}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout capture: %v", err)
	}
	os.Stdout = writer
	t.Cleanup(func() {
		os.Stdout = previousStdout
		os.Args = previousArgs
		_ = writer.Close()
		_ = reader.Close()
	})
	printRootHelp()
	if err := writer.Close(); err != nil {
		t.Fatalf("close stdout capture: %v", err)
	}
	os.Stdout = previousStdout
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read stdout capture: %v", err)
	}
	_ = reader.Close()
	for _, expected := range []string{
		"scourli-cli " + Version + " - CLI for scourli",
		"Usage:\n  scourli-cli [args] [flags]",
		"-h, --help",
		"-v, --version",
		"--token-file FILE",
		"Run without arguments for interactive TUI mode.",
	} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("root help lacks %q", expected)
		}
	}
}

func TestNormalizeBooleanFlagArgumentsUsesProjectTruthyValues(t *testing.T) {
	tests := []struct {
		args []string
		want []string
	}{
		{[]string{"--debug"}, []string{"--debug=true"}},
		{[]string{"--debug", "yes", "search"}, []string{"--debug=yes", "search"}},
		{[]string{"--debug", "no", "search"}, []string{"--debug=no", "search"}},
		{[]string{"--help=off", "search"}, []string{"--help=off", "search"}},
		{[]string{"-h", "query"}, []string{"-h=true", "query"}},
	}
	for _, test := range tests {
		got := normalizeBooleanFlagArguments(test.args)
		if strings.Join(got, "\x00") != strings.Join(test.want, "\x00") {
			t.Errorf("normalizeBooleanFlagArguments(%q) = %q, want %q", test.args, got, test.want)
		}
	}
}

func TestExecuteArgsInitializesRuntimeAfterFlagsAndConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "client.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  primary: https://configured.example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	oldInitializer := runtimeInitializer
	oldConfig := cfgFile
	oldCommand, hadCommand := rootCmd.subcommands["startup-order-test"]
	t.Cleanup(func() {
		runtimeInitializer = oldInitializer
		cfgFile = oldConfig
		if hadCommand {
			rootCmd.subcommands["startup-order-test"] = oldCommand
		} else {
			delete(rootCmd.subcommands, "startup-order-test")
		}
		clicfg.Reset()
	})

	initializerCalled := false
	runtimeInitializer = func() error {
		initializerCalled = true
		if got := clicfg.GetString("server.primary"); got != "https://configured.example" {
			t.Fatalf("runtime initialized before config load: server.primary = %q", got)
		}
		return nil
	}
	rootCmd.subcommands["startup-order-test"] = &command{run: func([]string) error {
		if !initializerCalled {
			t.Fatal("command executed before runtime initialization")
		}
		return nil
	}}

	if err := executeArgs([]string{"--config", configPath, "startup-order-test"}); err != nil {
		t.Fatalf("executeArgs() error = %v", err)
	}
}

func TestInitConfigRejectsMalformedConfigWithoutExposingDetails(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "broken.yml")
	if err := os.WriteFile(configPath, []byte("server: [\n"), 0600); err != nil {
		t.Fatal(err)
	}
	oldConfig := cfgFile
	t.Cleanup(func() {
		cfgFile = oldConfig
		clicfg.Reset()
	})
	cfgFile = configPath
	clicfg.Reset()
	err := initConfig()
	if !errors.Is(err, ErrConfiguration) {
		t.Fatalf("initConfig() error = %v, want ErrConfiguration", err)
	}
	if got := ExitCodeForError(err); got != 78 {
		t.Fatalf("configuration exit code = %d, want 78", got)
	}
	if strings.Contains(err.Error(), configPath) || strings.Contains(err.Error(), "yaml") {
		t.Fatalf("configuration error exposed internal details: %v", err)
	}
}

func TestUpdateCompletionEventIsRecordedOnlyByNewVersion(t *testing.T) {
	oldVersion := Version
	oldRecorder := auditRecorder
	t.Cleanup(func() {
		Version = oldVersion
		auditRecorder = oldRecorder
	})
	markerPath, err := writeUpdateCompletionMarker("1.2.2", "1.2.3", "linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	Version = "1.2.2"
	called := false
	auditRecorder = func(string, map[string]string) error {
		called = true
		return nil
	}
	if err := consumeUpdateCompletionMarker(); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("old process recorded update completion before restart")
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("pending update marker was removed before new process: %v", err)
	}

	Version = "1.2.3"
	var gotEvent string
	var gotFields map[string]string
	auditRecorder = func(event string, fields map[string]string) error {
		gotEvent, gotFields = event, fields
		return nil
	}
	if err := consumeUpdateCompletionMarker(); err != nil {
		t.Fatal(err)
	}
	if gotEvent != "cli.update_completed" {
		t.Fatalf("event = %q, want cli.update_completed", gotEvent)
	}
	if gotFields["old_version"] != "1.2.2" || gotFields["new_version"] != "1.2.3" || gotFields["os_arch"] != "linux-amd64" {
		t.Fatalf("event fields = %#v, want old/new version and os_arch", gotFields)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("pending marker remains after event recording: %v", err)
	}
}

// Tests for rootCmd

func TestRootCmdUse(t *testing.T) {
	if rootCmd.Use == "" {
		t.Error("rootCmd.Use should not be empty")
	}
}

func TestRootCmdShort(t *testing.T) {
	if rootCmd.Short == "" {
		t.Error("rootCmd.Short should not be empty")
	}
}

func TestRootCmdLong(t *testing.T) {
	if rootCmd.Long == "" {
		t.Error("rootCmd.Long should not be empty")
	}
}

func TestRootCmdFlags(t *testing.T) {
	// Verify flags are registered
	// Per AI.md PART 8: shared flags ALL binaries must have include --color, --shell, --lang
	flags := []string{"config", "server", "token", "token-file", "user", "output", "color", "shell", "lang", "timeout", "debug", "page", "limit"}

	for _, flag := range flags {
		if rootCmd.PersistentFlags().Lookup(flag) == nil {
			t.Errorf("Flag --%s should be registered", flag)
		}
	}
}

func TestRootCmdVersionFlag(t *testing.T) {
	flag := rootCmd.Flags().Lookup("version")
	if flag == nil {
		t.Error("Flag --version should be registered")
	}
}

func TestRootCmdHelpFlag(t *testing.T) {
	flag := rootCmd.Flags().Lookup("help")
	if flag == nil {
		t.Error("Flag --help should be registered")
	}
}
