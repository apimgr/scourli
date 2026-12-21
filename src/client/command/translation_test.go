package cmd

import (
	"testing"

	"github.com/apimgr/scourli/src/common/i18n"
)

func TestCLIHelpStringsUseRequestedLocale(t *testing.T) {
	previous := langFlag
	t.Cleanup(func() { langFlag = previous })
	for _, lang := range i18n.DefaultSupportedLanguages() {
		if lang == "en" {
			continue
		}
		t.Run(lang, func(t *testing.T) {
			langFlag = lang
			got := localizedCLIText("Search the index")
			if got == "Search the index" {
				t.Errorf("CLI help description was not translated for %s", lang)
			}
		})
	}
}

func TestRootFlagDescriptionsExistInEveryLocale(t *testing.T) {
	sources := []string{
		"config file path",
		"server address",
		"API token",
		"read token from file",
		"user or org context (@user, +org, or auto-detect)",
		"output format: table, json, plain",
		"color output: auto, on, off",
		"shell integration: completions|init|--help",
		"output language code (e.g. en, es, zh, fr, ar, de, ja)",
		"check for or install a client update: check|yes",
		"request timeout in seconds",
		"enable debug output",
		"page number",
		"results per page",
	}
	for _, source := range sources {
		key := cliTranslationKey(source)
		for _, language := range i18n.DefaultSupportedLanguages() {
			if got := i18n.T(language, key); got == key {
				t.Errorf("root flag description %q is missing from locale %s", source, language)
			}
		}
	}
}

func TestCLIOutputStringsResolveFormattedCatalogValues(t *testing.T) {
	previous := langFlag
	t.Cleanup(func() { langFlag = previous })
	langFlag = "en"
	got := localizedCLITextf("no client update is available for {platform}", "platform", "linux-amd64")
	if got != "no client update is available for linux-amd64" {
		t.Fatalf("localizedCLITextf() = %q, want formatted English catalog value", got)
	}
	if got := localizedCLITextf("Total: {total} results (page {page} of {pages})", "total", 12, "page", 2, "pages", 4); got != "Total: 12 results (page 2 of 4)" {
		t.Fatalf("localizedCLITextf() summary = %q, want formatted pagination summary", got)
	}
	for _, test := range []struct {
		source string
		count  int
		want   string
	}{
		{"Total: {count} engines", 8, "Total: 8 engines"},
		{"Total: {count} categories", 6, "Total: 6 categories"},
		{"Total: {count} bangs", 4, "Total: 4 bangs"},
		{"Total: {count} widgets", 3, "Total: 3 widgets"},
	} {
		if got := localizedCLITextf(test.source, "count", test.count); got != test.want {
			t.Errorf("localizedCLITextf(%q) = %q, want %q", test.source, got, test.want)
		}
	}
}

func TestCLIStartupWarningsAreTranslatedInEveryLocale(t *testing.T) {
	sources := []string{
		"Warning: could not create CLI directories; continuing with defaults.",
		"Warning: could not resolve the selected config path; continuing with defaults.",
	}
	for _, source := range sources {
		key := cliTranslationKey(source)
		for _, language := range i18n.DefaultSupportedLanguages() {
			if got := i18n.T(language, key); got == key {
				t.Errorf("translation %q is missing for locale %s", key, language)
			}
		}
	}
}
