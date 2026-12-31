//go:build linux

package theme

import "testing"

func TestDetectLinuxDarkUsesOnlySpecifiedOSSetting(t *testing.T) {
	original := readLinuxColorScheme
	readLinuxColorScheme = func() (string, error) { return "'prefer-light'", nil }
	t.Cleanup(func() { readLinuxColorScheme = original })
	t.Setenv("GTK_THEME", "Adwaita:dark")
	t.Setenv("KDE_SESSION_VERSION", "6")
	if detectLinuxDark() {
		t.Fatal("undeclared GTK/KDE environment hints must not override the OS color-scheme result")
	}
}
