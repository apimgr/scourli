package tui

import (
	"image/color"
	"os"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/apimgr/scourli/src/common/theme"
)

// TUITheme maps semantic TUI roles to ANSI indices, never literal hex colors.
type TUITheme struct {
	Name       string
	Background color.Color
	Foreground color.Color
	Primary    color.Color
	Secondary  color.Color
	Accent     color.Color
	Error      color.Color
	Success    color.Color
	Warning    color.Color
	Muted      color.Color
}

func tuiThemeFromPalette(name string, palette theme.TerminalPalette) TUITheme {
	return TUITheme{
		Name:       name,
		Background: lipgloss.Color(palette.Foreground),
		Foreground: lipgloss.Color(palette.Foreground),
		Primary:    lipgloss.Color(palette.Primary),
		Secondary:  lipgloss.Color(palette.Muted),
		Accent:     lipgloss.Color(palette.Info),
		Error:      lipgloss.Color(palette.Error),
		Success:    lipgloss.Color(palette.Success),
		Warning:    lipgloss.Color(palette.Warning),
		Muted:      lipgloss.Color(palette.Muted),
	}
}

// TUIThemeDark is derived from the ANSI dark terminal palette.
var TUIThemeDark = tuiThemeFromPalette("dark", theme.TerminalPaletteDark)

// TUIThemeLight is derived from the ANSI light terminal palette.
var TUIThemeLight = tuiThemeFromPalette("light", theme.TerminalPaletteLight)

// CurrentTUITheme is the active theme selected from cli.yml.
var CurrentTUITheme = TUIThemeDark

// SetTUITheme selects the active TUI theme by name.
func SetTUITheme(name string) {
	if terminalThemeMode(name) == "light" {
		CurrentTUITheme = TUIThemeLight
		CurrentStyles = StylesFromTerminalPalette(theme.TerminalPaletteLight)
	} else {
		CurrentTUITheme = TUIThemeDark
		CurrentStyles = StylesFromTerminalPalette(theme.TerminalPaletteDark)
	}
	refreshStyles()
}

func terminalThemeMode(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "light":
		return "light"
	case "dark":
		return "dark"
	case "system":
		parts := strings.Split(os.Getenv("COLORFGBG"), ";")
		background, err := strconv.Atoi(strings.TrimSpace(parts[len(parts)-1]))
		if err == nil && background >= 7 && background <= 15 {
			return "light"
		}
	}
	return "dark"
}
