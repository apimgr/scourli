package setup

import (
	"testing"

	"github.com/apimgr/scourli/src/client/clicfg"
)

func TestIsConfiguredUsesCanonicalServerPrimary(t *testing.T) {
	clicfg.Reset()
	t.Cleanup(clicfg.Reset)

	clicfg.SetCLIConfigValue("server.address", "https://legacy.example")
	if IsConfigured() {
		t.Fatal("IsConfigured() accepted the undeclared server.address alias")
	}

	clicfg.SetCLIConfigValue("server.primary", "https://primary.example")
	if !IsConfigured() {
		t.Fatal("IsConfigured() ignored server.primary")
	}
}

func TestNeedsInlineWizard(t *testing.T) {
	tests := []struct {
		name    string
		term    string
		columns int
		want    bool
	}{
		{name: "dumb terminal", term: "dumb", columns: 120, want: true},
		{name: "narrow terminal", term: "xterm-256color", columns: 39, want: true},
		{name: "minimum full screen width", term: "xterm-256color", columns: 40, want: false},
		{name: "wide terminal", term: "xterm-256color", columns: 120, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := needsInlineWizard(test.term, test.columns); got != test.want {
				t.Errorf("needsInlineWizard(%q, %d) = %t, want %t", test.term, test.columns, got, test.want)
			}
		})
	}
}
