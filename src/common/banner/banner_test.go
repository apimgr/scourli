package banner

import (
	"strings"
	"testing"
)

func TestRenderResponsiveLayouts(t *testing.T) {
	b := Banner{
		AppName: "Scourli",
		URLs:    []string{"https://search.example.test"},
		Lines: []Line{
			{Icon: "🚀 📦", Plain: "Scourli: 1.2.3"},
			{Icon: "🔒", Plain: "mode: production"},
			{Icon: "👤", Plain: "running as: search search"},
			{Icon: "🌐", Plain: "https://search.example.test"},
		},
	}
	tests := []struct {
		name  string
		width int
		want  string
		avoid string
	}{
		{name: "small", width: 39, want: "Scourli https://search.example.test"},
		{name: "medium", width: 40, want: "mode: production", avoid: "🔒"},
		{name: "large", width: 60, want: "🔒 mode: production", avoid: "╭"},
		{name: "boxed", width: 80, want: "╭", avoid: "├"},
		{name: "plain", width: 100, want: "mode: production", avoid: "╭"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Render(b, BannerRenderOptions{Width: tt.width, TTY: true, Emoji: true, Plain: tt.name == "plain"})
			if !strings.Contains(got, tt.want) {
				t.Fatalf("Render() does not contain %q: %s", tt.want, got)
			}
			if tt.avoid != "" && strings.Contains(got, tt.avoid) {
				t.Fatalf("Render() unexpectedly contains %q: %s", tt.avoid, got)
			}
		})
	}
}

func TestRenderNeverWrapsAdminToken(t *testing.T) {
	token := "token: " + strings.Repeat("x", 96) + " (shown once)"
	got := Render(Banner{Lines: []Line{{Plain: token, NoWrap: true}}}, BannerRenderOptions{Width: 80, TTY: true, Emoji: true})
	if strings.Count(got, token) != 1 {
		t.Fatalf("token line was split or lost: %s", got)
	}
	if strings.Contains(got, "╭") {
		t.Fatalf("oversized token forced a wrapping box: %s", got)
	}
}

func TestRenderPlainWrapsLongURLWithoutCutting(t *testing.T) {
	url := "https://example.test/" + strings.Repeat("long-path/", 10)
	got := Render(Banner{Lines: []Line{{Plain: url}}}, BannerRenderOptions{Width: 32, Plain: true})
	if strings.Join(strings.Fields(got), "") != url {
		t.Fatalf("wrapped URL changed: %s", got)
	}
}
