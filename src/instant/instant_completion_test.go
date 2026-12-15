package instant

import (
	"context"
	"strings"
	"testing"
)

func TestNormalizeCompletionPrefix(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  string
	}{
		{name: "prefixed query", query: "#2 + 2", want: "2 + 2"},
		{name: "leading whitespace", query: "  #2 + 2  ", want: "2 + 2"},
		{name: "unprefixed query", query: "2 + 2", want: "2 + 2"},
		{name: "unprefixed alternative phrase remains a query", query: "alt mailman", want: "alt mailman"},
		{name: "marker only", query: "#", want: ""},
		{name: "single marker only", query: "##2 + 2", want: "#2 + 2"},
		{name: "alternative software shortcut", query: "#alt mailman", want: "alternatives to mailman software"},
		{name: "case-insensitive alternative shortcut", query: "#ALT Mailman", want: "alternatives to Mailman software"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := NormalizeCompletionPrefix(test.query); got != test.want {
				t.Errorf("NormalizeCompletionPrefix(%q) = %q, want %q", test.query, got, test.want)
			}
		})
	}
}

func TestCompletionSuggestionsCoverWidgetAnswers(t *testing.T) {
	manager := NewManager(nil)
	suggestions := manager.CompletionSuggestions("#")
	if len(suggestions) < 25 {
		t.Fatalf("CompletionSuggestions(#) returned %d entries, want at least 25 widget answers", len(suggestions))
	}

	seen := make(map[string]bool, len(suggestions))
	for _, suggestion := range suggestions {
		if !strings.HasPrefix(suggestion, "#") {
			t.Errorf("completion %q is missing the # prefix", suggestion)
		}
		if seen[suggestion] {
			t.Errorf("duplicate completion %q", suggestion)
		}
		seen[suggestion] = true
		query := NormalizeCompletionPrefix(suggestion)
		if strings.HasPrefix(strings.ToLower(suggestion), "#alt ") {
			if !strings.HasPrefix(strings.ToLower(query), "alternatives to ") {
				t.Errorf("search shortcut %q normalized to %q", suggestion, query)
			}
			continue
		}
		matched := false
		for _, handler := range manager.GetHandlers() {
			if handler.CanHandle(query) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("completion %q does not match a registered instant-answer handler", suggestion)
		}
	}
	for _, prefix := range []string{"#we", "#cal", "#alt"} {
		filtered := manager.CompletionSuggestions(prefix)
		if len(filtered) == 0 {
			t.Errorf("CompletionSuggestions(%q) returned no matching entries", prefix)
		}
		for _, suggestion := range filtered {
			if !strings.HasPrefix(strings.ToLower(suggestion), strings.ToLower(prefix)) {
				t.Errorf("completion %q does not match prefix %q", suggestion, prefix)
			}
		}
	}
	if got := manager.CompletionSuggestions("weather"); len(got) != 0 {
		t.Errorf("CompletionSuggestions without # returned %v, want no prefix-triggered list", got)
	}
}

func TestGenerateInstantAnswerAcceptsOptionalCompletionPrefix(t *testing.T) {
	manager := NewManager(nil)
	for _, query := range []string{"2 + 2", "#2 + 2", "#ff0000", "ff0000"} {
		answer, err := manager.GenerateInstantAnswer(context.Background(), query)
		if err != nil {
			t.Fatalf("GenerateInstantAnswer(%q) error = %v", query, err)
		}
		wantType := AnswerTypeMath
		if strings.Contains(query, "ff0000") {
			wantType = AnswerTypeColor
		}
		if answer == nil || answer.Type != wantType {
			t.Fatalf("GenerateInstantAnswer(%q) = %#v, want %s answer", query, answer, wantType)
		}
		if wantType == AnswerTypeMath && !strings.Contains(answer.Content, "4") {
			t.Errorf("GenerateInstantAnswer(%q) content = %q, want result 4", query, answer.Content)
		}
	}
}
