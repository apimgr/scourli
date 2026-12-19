package direct

import (
	"reflect"
	"strings"
	"testing"
)

func TestRelatedSlangTermsCollectsProviderCrossLinks(t *testing.T) {
	defs := []urbanDictionaryEntry{
		{
			Word:       "YEET",
			Definition: "Use [no cap] with [Rizz]. Also [no cap].",
			Example:    "The [simp] did it.",
		},
		{Definition: "[RIZZ] appears again."},
	}

	got := relatedSlangTerms("yeet", defs)
	want := []string{"no cap", "Rizz", "simp"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("relatedSlangTerms() = %#v, want %#v", got, want)
	}
}

func TestSlangHTMLDisplaysEscapedRelatedTerms(t *testing.T) {
	handler := NewSlangHandler()
	content := handler.formatSlangHTML("yeet", []urbanDictionaryEntry{
		{Word: "yeet", Definition: "A term related to [bad & <term>]"},
	})

	if !strings.Contains(content, "<h2>Related slang terms</h2>") {
		t.Fatal("related slang terms heading is missing")
	}
	if !strings.Contains(content, "href=\"/search?q=slang:bad+%26+%3Cterm%3E\"") {
		t.Fatal("related term link is missing or was not URL-escaped")
	}
	if !strings.Contains(content, "bad &amp; &lt;term&gt;") {
		t.Fatal("related term text was not HTML-escaped")
	}
}
