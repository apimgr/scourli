package setup

import (
	"bufio"
	"bytes"
	"strings"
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

func TestPromptBooleanUsesSharedVocabularyAndRetriesInvalidInput(t *testing.T) {
	tests := []struct {
		name         string
		input        string
		defaultValue bool
		want         bool
	}{
		{name: "truthy word", input: "always\n", want: true},
		{name: "falsey word", input: "none\n", defaultValue: true, want: false},
		{name: "invalid answer retries", input: "perhaps\nokay\n", want: true},
		{name: "empty answer uses default", input: "\n", defaultValue: true, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			got, err := promptBoolean(bufio.NewReader(strings.NewReader(test.input)), &output, "Enable setting?", test.defaultValue)
			if err != nil {
				t.Fatalf("promptBoolean() error = %v", err)
			}
			if got != test.want {
				t.Errorf("promptBoolean() = %t, want %t", got, test.want)
			}
		})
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
