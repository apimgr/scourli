package app

import (
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/common/i18n"
)

func TestServerCLIOutputUsesSelectedLocaleAcrossCommandFamilies(t *testing.T) {
	previousLanguage := flagLang
	t.Cleanup(func() { flagLang = previousLanguage })
	flagLang = "es"

	for _, key := range []string{
		"server_cli.tor.help_usage",
		"server_cli.maintenance.backup_test_password_prompt",
		"server_cli.pgp.generate_heading",
		"server_cli.main.shell_help_setup",
		"server_cli.main.stdout_write_failed",
		"server_cli.main.failed_create_system_user",
	} {
		got := serverCLIText(key)
		want := i18n.T("es", key)
		if got != want {
			t.Errorf("serverCLIText(%q) = %q, want Spanish value %q", key, got, want)
		}
		if got == i18n.T("en", key) || strings.Contains(got, key) {
			t.Errorf("serverCLIText(%q) did not resolve to a translated Spanish value: %q", key, got)
		}
	}

	got := serverCLITf("server_cli.main.shell_help_heading", "binary", "scourli")
	want := i18n.Tf("es", "server_cli.main.shell_help_heading", "binary", "scourli")
	if got != want || got == i18n.Tf("en", "server_cli.main.shell_help_heading", "binary", "scourli") {
		t.Errorf("serverCLITf shell heading = %q, want translated Spanish value %q", got, want)
	}
}
