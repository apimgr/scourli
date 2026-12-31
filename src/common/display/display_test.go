package display

import (
	"os"
	"runtime"
	"testing"
)

func TestDetect(t *testing.T) {
	env := DetectDisplayEnv()

	// OS should always be set
	if env.OS != runtime.GOOS {
		t.Errorf("OS = %q, want %q", env.OS, runtime.GOOS)
	}

	// DisplayType should be a valid value
	validTypes := map[DisplayType]bool{
		DisplayTypeNone:    true,
		DisplayTypeX11:     true,
		DisplayTypeWayland: true,
		DisplayTypeWindows: true,
		DisplayTypeMacOS:   true,
	}
	if !validTypes[env.DisplayType] {
		t.Errorf("DisplayType = %q, not a valid type", env.DisplayType)
	}
}

func TestDisplayTypeConstants(t *testing.T) {
	// Just verify the constants are defined
	if DisplayTypeNone != "none" {
		t.Errorf("DisplayTypeNone = %q, want %q", DisplayTypeNone, "none")
	}
	if DisplayTypeX11 != "x11" {
		t.Errorf("DisplayTypeX11 = %q, want %q", DisplayTypeX11, "x11")
	}
	if DisplayTypeWayland != "wayland" {
		t.Errorf("DisplayTypeWayland = %q, want %q", DisplayTypeWayland, "wayland")
	}
	if DisplayTypeWindows != "windows" {
		t.Errorf("DisplayTypeWindows = %q, want %q", DisplayTypeWindows, "windows")
	}
	if DisplayTypeMacOS != "macos" {
		t.Errorf("DisplayTypeMacOS = %q, want %q", DisplayTypeMacOS, "macos")
	}
}

func TestEnvFields(t *testing.T) {
	env := DetectDisplayEnv()

	// Verify struct fields are accessible and have sensible values
	_ = env.HasDisplay
	_ = env.IsTerminal
	_ = env.Cols
	_ = env.Rows
	_ = env.IsSSH
	_ = env.IsMosh
	_ = env.IsScreen
	_ = env.IsTmux
}

func TestPlatformSupportsUTF8UsesFirstNonemptyUnixLocale(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses the console output code page")
	}

	tests := []struct {
		name    string
		lcAll   string
		lcCtype string
		lang    string
		want    bool
	}{
		{name: "LC_ALL wins even when it is not UTF-8", lcAll: "C", lcCtype: "en_US.UTF-8", lang: "en_US.UTF-8"},
		{name: "LC_CTYPE UTF8 marker", lcCtype: "en_US.utf8", lang: "C", want: true},
		{name: "LANG UTF-8 marker", lang: "en_US.UTF-8", want: true},
		{name: "missing encoding", lang: "C"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("LC_ALL", test.lcAll)
			t.Setenv("LC_CTYPE", test.lcCtype)
			t.Setenv("LANG", test.lang)
			if got := platformSupportsUTF8(); got != test.want {
				t.Fatalf("platformSupportsUTF8() = %t, want %t", got, test.want)
			}
		})
	}
}

// Tests for DisplayMode.String()

func TestModeString(t *testing.T) {
	tests := []struct {
		mode DisplayMode
		want string
	}{
		{DisplayModeHeadless, "headless"},
		{DisplayModeCLI, "cli"},
		{DisplayModeTUI, "tui"},
		{DisplayModeGUI, "gui"},
		{DisplayMode(99), "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := tt.mode.String()
			if got != tt.want {
				t.Errorf("DisplayMode.String() = %q, want %q", got, tt.want)
			}
		})
	}
}

// Tests for DisplayMode.SupportsInteraction()

func TestModeSupportsInteraction(t *testing.T) {
	tests := []struct {
		mode DisplayMode
		want bool
	}{
		{DisplayModeHeadless, false},
		{DisplayModeCLI, false},
		{DisplayModeTUI, true},
		{DisplayModeGUI, true},
	}

	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			got := tt.mode.SupportsInteraction()
			if got != tt.want {
				t.Errorf("SupportsInteraction() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Tests for DisplayMode.SupportsColors()

func TestModeSupportsColors(t *testing.T) {
	tests := []struct {
		mode DisplayMode
		want bool
	}{
		{DisplayModeHeadless, false},
		{DisplayModeCLI, true},
		{DisplayModeTUI, true},
		{DisplayModeGUI, true},
	}

	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			got := tt.mode.SupportsColors()
			if got != tt.want {
				t.Errorf("SupportsColors() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Tests for DisplayMode.SupportsRichOutput()

func TestModeSupportsRichOutput(t *testing.T) {
	tests := []struct {
		mode DisplayMode
		want bool
	}{
		{DisplayModeHeadless, false},
		{DisplayModeCLI, false},
		{DisplayModeTUI, true},
		{DisplayModeGUI, true},
	}

	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			got := tt.mode.SupportsRichOutput()
			if got != tt.want {
				t.Errorf("SupportsRichOutput() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Tests for DisplayMode.IsDisplayModeInteractive()

func TestModeIsInteractive(t *testing.T) {
	tests := []struct {
		mode DisplayMode
		want bool
	}{
		{DisplayModeHeadless, false},
		{DisplayModeCLI, false},
		{DisplayModeTUI, true},
		{DisplayModeGUI, true},
	}

	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			got := tt.mode.IsDisplayModeInteractive()
			if got != tt.want {
				t.Errorf("IsDisplayModeInteractive() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Tests for DisplayMode.IsDisplayModeHeadless()

func TestModeIsDaemon(t *testing.T) {
	tests := []struct {
		mode DisplayMode
		want bool
	}{
		{DisplayModeHeadless, true},
		{DisplayModeCLI, false},
		{DisplayModeTUI, false},
		{DisplayModeGUI, false},
	}

	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			got := tt.mode.IsDisplayModeHeadless()
			if got != tt.want {
				t.Errorf("IsDisplayModeHeadless() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Tests for DisplayEnv.DetectDisplayMode()

func TestEnvGetMode(t *testing.T) {
	tests := []struct {
		name string
		env  DisplayEnv
		want DisplayMode
	}{
		{
			name: "headless - no terminal no display",
			env:  DisplayEnv{IsTerminal: false, HasDisplay: false},
			want: DisplayModeHeadless,
		},
		{
			name: "gui - has display not remote",
			env:  DisplayEnv{IsTerminal: true, HasDisplay: true, IsSSH: false, IsMosh: false},
			want: DisplayModeGUI,
		},
		{
			name: "tui - terminal over ssh",
			env:  DisplayEnv{IsTerminal: true, HasDisplay: true, IsSSH: true},
			want: DisplayModeTUI,
		},
		{
			name: "tui - terminal over mosh",
			env:  DisplayEnv{IsTerminal: true, HasDisplay: true, IsMosh: true},
			want: DisplayModeTUI,
		},
		{
			name: "tui - terminal no display",
			env:  DisplayEnv{IsTerminal: true, HasDisplay: false},
			want: DisplayModeTUI,
		},
		{
			name: "cli - no terminal but has display",
			env:  DisplayEnv{IsTerminal: false, HasDisplay: true, IsSSH: false},
			want: DisplayModeGUI,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.env.DetectDisplayMode()
			if got != tt.want {
				t.Errorf("DetectDisplayMode() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Tests for DisplayEnv.IsDisplayEnvironmentRemoteSession()

func TestEnvIsRemote(t *testing.T) {
	tests := []struct {
		name string
		env  DisplayEnv
		want bool
	}{
		{
			name: "not remote",
			env:  DisplayEnv{IsSSH: false, IsMosh: false},
			want: false,
		},
		{
			name: "ssh",
			env:  DisplayEnv{IsSSH: true, IsMosh: false},
			want: true,
		},
		{
			name: "mosh",
			env:  DisplayEnv{IsSSH: false, IsMosh: true},
			want: true,
		},
		{
			name: "both",
			env:  DisplayEnv{IsSSH: true, IsMosh: true},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.env.IsDisplayEnvironmentRemoteSession()
			if got != tt.want {
				t.Errorf("IsDisplayEnvironmentRemoteSession() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Tests for DisplayEnv.IsTerminalMultiplexerActive()

func TestEnvIsMultiplexed(t *testing.T) {
	tests := []struct {
		name string
		env  DisplayEnv
		want bool
	}{
		{
			name: "not multiplexed",
			env:  DisplayEnv{IsScreen: false, IsTmux: false},
			want: false,
		},
		{
			name: "screen",
			env:  DisplayEnv{IsScreen: true, IsTmux: false},
			want: true,
		},
		{
			name: "tmux",
			env:  DisplayEnv{IsScreen: false, IsTmux: true},
			want: true,
		},
		{
			name: "both",
			env:  DisplayEnv{IsScreen: true, IsTmux: true},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.env.IsTerminalMultiplexerActive()
			if got != tt.want {
				t.Errorf("IsTerminalMultiplexerActive() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Tests for DisplayEnv.TerminalSize()

func TestEnvTerminalSize(t *testing.T) {
	tests := []struct {
		name     string
		env      DisplayEnv
		wantCols int
		wantRows int
	}{
		{
			name:     "has size",
			env:      DisplayEnv{Cols: 120, Rows: 40},
			wantCols: 120,
			wantRows: 40,
		},
		{
			name:     "no size - default",
			env:      DisplayEnv{Cols: 0, Rows: 0},
			wantCols: 80,
			wantRows: 24,
		},
		{
			name:     "only cols - default",
			env:      DisplayEnv{Cols: 100, Rows: 0},
			wantCols: 80,
			wantRows: 24,
		},
		{
			name:     "only rows - default",
			env:      DisplayEnv{Cols: 0, Rows: 30},
			wantCols: 80,
			wantRows: 24,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cols, rows := tt.env.TerminalSize()
			if cols != tt.wantCols {
				t.Errorf("TerminalSize() cols = %d, want %d", cols, tt.wantCols)
			}
			if rows != tt.wantRows {
				t.Errorf("TerminalSize() rows = %d, want %d", rows, tt.wantRows)
			}
		})
	}
}

// Tests for DisplayMode constants

func TestModeConstants(t *testing.T) {
	// Verify the ordering of constants is correct
	if DisplayModeHeadless >= DisplayModeCLI {
		t.Error("DisplayModeHeadless should be < DisplayModeCLI")
	}
	if DisplayModeCLI >= DisplayModeTUI {
		t.Error("DisplayModeCLI should be < DisplayModeTUI")
	}
	if DisplayModeTUI >= DisplayModeGUI {
		t.Error("DisplayModeTUI should be < DisplayModeGUI")
	}
}

// Tests for DisplayEnv struct

func TestEnvStruct(t *testing.T) {
	env := DisplayEnv{
		HasDisplay:  true,
		DisplayType: DisplayTypeX11,
		IsTerminal:  true,
		Cols:        80,
		Rows:        24,
		IsSSH:       false,
		IsMosh:      false,
		IsScreen:    false,
		IsTmux:      false,
		OS:          "linux",
	}

	if !env.HasDisplay {
		t.Error("HasDisplay should be true")
	}
	if env.DisplayType != DisplayTypeX11 {
		t.Errorf("DisplayType = %v, want %v", env.DisplayType, DisplayTypeX11)
	}
	if !env.IsTerminal {
		t.Error("IsTerminal should be true")
	}
	if env.Cols != 80 {
		t.Errorf("Cols = %d, want 80", env.Cols)
	}
	if env.Rows != 24 {
		t.Errorf("Rows = %d, want 24", env.Rows)
	}
}

// restoreEnv restores an environment variable or unsets it if it was empty
func restoreEnv(key, value string) {
	if value == "" {
		os.Unsetenv(key)
	} else {
		os.Setenv(key, value)
	}
}

// Tests for DisplayEnv.detectUnixDisplay() - only runs on Unix systems

func TestDetectUnixDisplay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping Unix display test on Windows")
	}

	// Save original environment
	origWayland := os.Getenv("WAYLAND_DISPLAY")
	origDisplay := os.Getenv("DISPLAY")

	// Cleanup after tests
	defer func() {
		restoreEnv("WAYLAND_DISPLAY", origWayland)
		restoreEnv("DISPLAY", origDisplay)
	}()

	tests := []struct {
		name            string
		waylandDisplay  string
		xDisplay        string
		wantHasDisplay  bool
		wantDisplayType DisplayType
	}{
		{
			name:            "Wayland display",
			waylandDisplay:  "wayland-0",
			xDisplay:        "",
			wantHasDisplay:  true,
			wantDisplayType: DisplayTypeWayland,
		},
		{
			name:            "X11 display",
			waylandDisplay:  "",
			xDisplay:        ":0",
			wantHasDisplay:  true,
			wantDisplayType: DisplayTypeX11,
		},
		{
			name:            "Wayland takes precedence over X11",
			waylandDisplay:  "wayland-0",
			xDisplay:        ":0",
			wantHasDisplay:  true,
			wantDisplayType: DisplayTypeWayland,
		},
		{
			name:            "No display",
			waylandDisplay:  "",
			xDisplay:        "",
			wantHasDisplay:  false,
			wantDisplayType: DisplayTypeNone,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Clear display env vars
			os.Unsetenv("WAYLAND_DISPLAY")
			os.Unsetenv("DISPLAY")

			// Set specific env vars for this test
			if tt.waylandDisplay != "" {
				os.Setenv("WAYLAND_DISPLAY", tt.waylandDisplay)
			}
			if tt.xDisplay != "" {
				os.Setenv("DISPLAY", tt.xDisplay)
			}

			env := &DisplayEnv{}
			env.detectUnixDisplay()

			if env.HasDisplay != tt.wantHasDisplay {
				t.Errorf("HasDisplay = %v, want %v", env.HasDisplay, tt.wantHasDisplay)
			}
			if env.DisplayType != tt.wantDisplayType {
				t.Errorf("DisplayType = %v, want %v", env.DisplayType, tt.wantDisplayType)
			}
		})
	}
}

// Tests for DisplayEnv.detectMacOSDisplay() - runs on darwin

func TestDetectMacOSDisplay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping macOS display test on Windows")
	}

	// Save original environment
	origSSHClient := os.Getenv("SSH_CLIENT")
	origSSHTTY := os.Getenv("SSH_TTY")
	origSSHConnection := os.Getenv("SSH_CONNECTION")
	origMosh := os.Getenv("MOSH")
	origMoshIP := os.Getenv("MOSH_IP")
	origMoshKey := os.Getenv("MOSH_KEY")

	// Cleanup after tests
	defer func() {
		restoreEnv("SSH_CLIENT", origSSHClient)
		restoreEnv("SSH_TTY", origSSHTTY)
		restoreEnv("SSH_CONNECTION", origSSHConnection)
		restoreEnv("MOSH", origMosh)
		restoreEnv("MOSH_IP", origMoshIP)
		restoreEnv("MOSH_KEY", origMoshKey)
	}()
	oldGUIAvailable := macOSGUIAvailableFunc
	t.Cleanup(func() { macOSGUIAvailableFunc = oldGUIAvailable })

	tests := []struct {
		name            string
		isSSH           bool
		isMosh          bool
		wantHasDisplay  bool
		wantDisplayType DisplayType
	}{
		{
			name:            "SSH disables display",
			isSSH:           true,
			isMosh:          false,
			wantHasDisplay:  false,
			wantDisplayType: DisplayTypeNone,
		},
		{
			name:            "Mosh disables display",
			isSSH:           false,
			isMosh:          true,
			wantHasDisplay:  false,
			wantDisplayType: DisplayTypeNone,
		},
		{
			name:            "GUI session has display",
			isSSH:           false,
			isMosh:          false,
			wantHasDisplay:  true,
			wantDisplayType: DisplayTypeMacOS,
		},
		{
			name:            "LaunchDaemon has no display",
			isSSH:           false,
			isMosh:          false,
			wantHasDisplay:  false,
			wantDisplayType: DisplayTypeNone,
		},
		{
			name:            "SSH and Mosh both suppress display",
			isSSH:           true,
			isMosh:          true,
			wantHasDisplay:  false,
			wantDisplayType: DisplayTypeNone,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			macOSGUIAvailableFunc = func() bool { return tt.name != "LaunchDaemon has no display" }
			// Clear relevant env vars
			os.Unsetenv("SSH_CLIENT")
			os.Unsetenv("SSH_TTY")
			os.Unsetenv("SSH_CONNECTION")
			os.Unsetenv("MOSH")
			os.Unsetenv("MOSH_IP")
			os.Unsetenv("MOSH_KEY")
			env := &DisplayEnv{
				IsSSH:  tt.isSSH,
				IsMosh: tt.isMosh,
			}
			env.detectMacOSDisplay()

			if env.HasDisplay != tt.wantHasDisplay {
				t.Errorf("HasDisplay = %v, want %v", env.HasDisplay, tt.wantHasDisplay)
			}
			if env.DisplayType != tt.wantDisplayType {
				t.Errorf("DisplayType = %v, want %v", env.DisplayType, tt.wantDisplayType)
			}
		})
	}
}

// Tests for DisplayEnv.detectPlatformDisplay() - dispatches based on OS

func TestDetectPlatformDisplay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping platform display test on Windows")
	}

	// Save original environment
	origWayland := os.Getenv("WAYLAND_DISPLAY")
	origDisplay := os.Getenv("DISPLAY")

	// Cleanup after tests
	defer func() {
		restoreEnv("WAYLAND_DISPLAY", origWayland)
		restoreEnv("DISPLAY", origDisplay)
	}()

	// Clear display env vars for consistent test
	os.Unsetenv("WAYLAND_DISPLAY")
	os.Unsetenv("DISPLAY")

	env := &DisplayEnv{
		OS: runtime.GOOS,
	}
	env.detectPlatformDisplay()

	// On darwin, expect macOS display type if not SSH/mosh
	// On other Unix, expect no display without DISPLAY/WAYLAND_DISPLAY
	if runtime.GOOS == "darwin" {
		// Unless SSH/mosh, should have display
		if !env.IsSSH && !env.IsMosh {
			if env.DisplayType != DisplayTypeMacOS {
				t.Errorf("On darwin, expected DisplayTypeMacOS, got %v", env.DisplayType)
			}
		}
	} else {
		// Linux/BSD without DISPLAY or WAYLAND_DISPLAY
		if env.HasDisplay {
			t.Errorf("On %s without DISPLAY/WAYLAND_DISPLAY, expected no display", runtime.GOOS)
		}
		if env.DisplayType != DisplayTypeNone {
			t.Errorf("On %s without display, expected DisplayTypeNone, got %v", runtime.GOOS, env.DisplayType)
		}
	}
}

// Tests for DisplayEnv.DetectDisplayMode() - additional edge cases

func TestEnvGetModeCLI(t *testing.T) {
	// Test case: no terminal, has display, but over SSH -> should fall through to CLI
	env := DisplayEnv{
		IsTerminal: false,
		HasDisplay: true,
		IsSSH:      true,
	}
	got := env.DetectDisplayMode()
	if got != DisplayModeCLI {
		t.Errorf("DetectDisplayMode() = %v, want %v (CLI mode for non-terminal with SSH)", got, DisplayModeCLI)
	}
}

func TestEnvGetModeMoshCLI(t *testing.T) {
	// Test case: no terminal, has display, but over mosh -> should fall through to CLI
	env := DisplayEnv{
		IsTerminal: false,
		HasDisplay: true,
		IsMosh:     true,
	}
	got := env.DetectDisplayMode()
	if got != DisplayModeCLI {
		t.Errorf("DetectDisplayMode() = %v, want %v (CLI mode for non-terminal with Mosh)", got, DisplayModeCLI)
	}
}

// Tests for DetectDisplayEnv() with environment manipulation

func TestDetectWithEnvironment(t *testing.T) {
	// Save original environment
	origSSHClient := os.Getenv("SSH_CLIENT")
	origSSHTTY := os.Getenv("SSH_TTY")
	origSSHConnection := os.Getenv("SSH_CONNECTION")
	origMosh := os.Getenv("MOSH")
	origMoshIP := os.Getenv("MOSH_IP")
	origMoshKey := os.Getenv("MOSH_KEY")
	origSTY := os.Getenv("STY")
	origTMUX := os.Getenv("TMUX")

	// Cleanup after tests
	defer func() {
		restoreEnv("SSH_CLIENT", origSSHClient)
		restoreEnv("SSH_TTY", origSSHTTY)
		restoreEnv("SSH_CONNECTION", origSSHConnection)
		restoreEnv("MOSH", origMosh)
		restoreEnv("MOSH_IP", origMoshIP)
		restoreEnv("MOSH_KEY", origMoshKey)
		restoreEnv("STY", origSTY)
		restoreEnv("TMUX", origTMUX)
	}()

	t.Run("SSH detection via SSH_CLIENT", func(t *testing.T) {
		os.Unsetenv("SSH_CLIENT")
		os.Unsetenv("SSH_TTY")
		os.Unsetenv("SSH_CONNECTION")
		os.Setenv("SSH_CLIENT", "192.168.1.1 12345 22")

		env := DetectDisplayEnv()
		if !env.IsSSH {
			t.Error("IsSSH should be true when SSH_CLIENT is set")
		}
	})

	t.Run("SSH detection via SSH_TTY", func(t *testing.T) {
		os.Unsetenv("SSH_CLIENT")
		os.Unsetenv("SSH_TTY")
		os.Unsetenv("SSH_CONNECTION")
		os.Setenv("SSH_TTY", "/dev/pts/0")

		env := DetectDisplayEnv()
		if !env.IsSSH {
			t.Error("IsSSH should be true when SSH_TTY is set")
		}
	})

	t.Run("SSH detection via SSH_CONNECTION", func(t *testing.T) {
		os.Unsetenv("SSH_CLIENT")
		os.Unsetenv("SSH_TTY")
		os.Unsetenv("SSH_CONNECTION")
		os.Setenv("SSH_CONNECTION", "192.168.1.1 12345 192.168.1.2 22")

		env := DetectDisplayEnv()
		if !env.IsSSH {
			t.Error("IsSSH should be true when SSH_CONNECTION is set")
		}
	})

	t.Run("Mosh detection via MOSH", func(t *testing.T) {
		os.Unsetenv("MOSH")
		os.Unsetenv("MOSH_IP")
		os.Unsetenv("MOSH_KEY")
		os.Setenv("MOSH", "1")

		env := DetectDisplayEnv()
		if !env.IsMosh {
			t.Error("IsMosh should be true when MOSH is set")
		}
	})

	t.Run("Mosh detection via MOSH_IP", func(t *testing.T) {
		os.Unsetenv("MOSH")
		os.Unsetenv("MOSH_IP")
		os.Setenv("MOSH_IP", "192.168.1.1")

		env := DetectDisplayEnv()
		if !env.IsMosh {
			t.Error("IsMosh should be true when MOSH_IP is set")
		}
	})

	t.Run("Mosh detection via MOSH_KEY", func(t *testing.T) {
		os.Unsetenv("MOSH")
		os.Unsetenv("MOSH_IP")
		os.Setenv("MOSH_KEY", "session-key")

		env := DetectDisplayEnv()
		if !env.IsMosh {
			t.Error("IsMosh should be true when MOSH_KEY is set")
		}
	})

	t.Run("Screen detection", func(t *testing.T) {
		os.Unsetenv("STY")
		os.Setenv("STY", "12345.pts-0.hostname")

		env := DetectDisplayEnv()
		if !env.IsScreen {
			t.Error("IsScreen should be true when STY is set")
		}
	})

	t.Run("Tmux detection", func(t *testing.T) {
		os.Unsetenv("TMUX")
		os.Setenv("TMUX", "/tmp/tmux-1000/default,12345,0")

		env := DetectDisplayEnv()
		if !env.IsTmux {
			t.Error("IsTmux should be true when TMUX is set")
		}
	})

	t.Run("No remote session", func(t *testing.T) {
		os.Unsetenv("SSH_CLIENT")
		os.Unsetenv("SSH_TTY")
		os.Unsetenv("SSH_CONNECTION")
		os.Unsetenv("MOSH")
		os.Unsetenv("MOSH_IP")
		os.Unsetenv("MOSH_KEY")
		os.Unsetenv("STY")
		os.Unsetenv("TMUX")

		env := DetectDisplayEnv()
		if env.IsSSH {
			t.Error("IsSSH should be false when no SSH env vars are set")
		}
		if env.IsMosh {
			t.Error("IsMosh should be false when no Mosh env vars are set")
		}
		if env.IsScreen {
			t.Error("IsScreen should be false when STY is not set")
		}
		if env.IsTmux {
			t.Error("IsTmux should be false when TMUX is not set")
		}
	})
}

// Tests for DisplayMode type edge cases

func TestModeEdgeCases(t *testing.T) {
	// Test negative mode value
	negativeMode := DisplayMode(-1)
	if negativeMode.String() != "unknown" {
		t.Errorf("DisplayMode(-1).String() = %q, want %q", negativeMode.String(), "unknown")
	}

	// Test very large mode value
	largeMode := DisplayMode(1000)
	if largeMode.String() != "unknown" {
		t.Errorf("DisplayMode(1000).String() = %q, want %q", largeMode.String(), "unknown")
	}

	// Test SupportsInteraction for edge cases
	if negativeMode.SupportsInteraction() {
		t.Error("DisplayMode(-1).SupportsInteraction() should be false")
	}

	// Test SupportsColors for edge cases
	if negativeMode.SupportsColors() {
		t.Error("DisplayMode(-1).SupportsColors() should be false")
	}

	// Test SupportsRichOutput for edge cases
	if negativeMode.SupportsRichOutput() {
		t.Error("DisplayMode(-1).SupportsRichOutput() should be false")
	}

	// Test IsDisplayModeInteractive for edge cases
	if negativeMode.IsDisplayModeInteractive() {
		t.Error("DisplayMode(-1).IsDisplayModeInteractive() should be false")
	}

	// Test IsDisplayModeHeadless for edge cases
	if negativeMode.IsDisplayModeHeadless() {
		t.Error("DisplayMode(-1).IsDisplayModeHeadless() should be false")
	}
}

// Tests for DisplayEnv with various display types

func TestEnvWithDisplayTypes(t *testing.T) {
	tests := []struct {
		name        string
		displayType DisplayType
	}{
		{"none", DisplayTypeNone},
		{"x11", DisplayTypeX11},
		{"wayland", DisplayTypeWayland},
		{"windows", DisplayTypeWindows},
		{"macos", DisplayTypeMacOS},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := DisplayEnv{
				DisplayType: tt.displayType,
			}
			if env.DisplayType != tt.displayType {
				t.Errorf("DisplayType = %v, want %v", env.DisplayType, tt.displayType)
			}
		})
	}
}

// Test DetectDisplayEnv function returns consistent OS

func TestDetectOS(t *testing.T) {
	env := DetectDisplayEnv()
	expectedOS := runtime.GOOS
	if env.OS != expectedOS {
		t.Errorf("OS = %q, want %q", env.OS, expectedOS)
	}
}

// Tests for DetectDisplayMode with all possible combinations

func TestGetModeAllCombinations(t *testing.T) {
	tests := []struct {
		name       string
		isTerminal bool
		hasDisplay bool
		isSSH      bool
		isMosh     bool
		want       DisplayMode
	}{
		// Headless cases
		{"headless: no terminal, no display", false, false, false, false, DisplayModeHeadless},
		{"headless: no terminal, no display, SSH", false, false, true, false, DisplayModeHeadless},
		{"headless: no terminal, no display, Mosh", false, false, false, true, DisplayModeHeadless},

		// GUI cases
		{"gui: terminal, display, local", true, true, false, false, DisplayModeGUI},
		{"gui: no terminal, display, local", false, true, false, false, DisplayModeGUI},

		// TUI cases
		{"tui: terminal, display, SSH", true, true, true, false, DisplayModeTUI},
		{"tui: terminal, display, Mosh", true, true, false, true, DisplayModeTUI},
		{"tui: terminal, display, SSH+Mosh", true, true, true, true, DisplayModeTUI},
		{"tui: terminal, no display", true, false, false, false, DisplayModeTUI},
		{"tui: terminal, no display, SSH", true, false, true, false, DisplayModeTUI},

		// CLI cases
		{"cli: no terminal, display, SSH", false, true, true, false, DisplayModeCLI},
		{"cli: no terminal, display, Mosh", false, true, false, true, DisplayModeCLI},
		{"cli: no terminal, display, SSH+Mosh", false, true, true, true, DisplayModeCLI},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := DisplayEnv{
				IsTerminal: tt.isTerminal,
				HasDisplay: tt.hasDisplay,
				IsSSH:      tt.isSSH,
				IsMosh:     tt.isMosh,
			}
			got := env.DetectDisplayMode()
			if got != tt.want {
				t.Errorf("DetectDisplayMode() = %v (%s), want %v (%s)", got, got.String(), tt.want, tt.want.String())
			}
		})
	}
}
