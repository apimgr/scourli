//go:build gui && !freebsd && !netbsd && !openbsd

package gui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	searchapi "github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/client/api"
	"github.com/apimgr/scourli/src/client/surface"
	"github.com/gogpu/ui/primitives"
)

func TestCommandMenuDescriptionIsLocalized(t *testing.T) {
	t.Setenv("LANG", "es")
	command := surface.Command{Path: []string{"answer"}, Description: "client.surface.command_description"}
	want := "Ejecuta el comando answer en el servidor configurado."
	if got := commandMenuDescription(command); got != want {
		t.Fatalf("commandMenuDescription() = %q, want %q", got, want)
	}
}

func TestCalculateGUILayoutUsesResponsiveBreakpoints(t *testing.T) {
	tests := []struct {
		width              int
		mode               string
		cols               int
		sidebar            bool
		workspaceDirection primitives.Direction
		contentDirection   primitives.Direction
		commandDirection   primitives.Direction
	}{
		{800, "mobile", 1, false, primitives.DirectionVertical, primitives.DirectionVertical, primitives.DirectionVertical},
		{1279, "mobile", 1, false, primitives.DirectionVertical, primitives.DirectionVertical, primitives.DirectionVertical},
		{1280, "compact", 1, true, primitives.DirectionVertical, primitives.DirectionVertical, primitives.DirectionVertical},
		{1920, "standard", 2, true, primitives.DirectionHorizontal, primitives.DirectionVertical, primitives.DirectionVertical},
		{2560, "wide", 3, true, primitives.DirectionHorizontal, primitives.DirectionHorizontal, primitives.DirectionVertical},
		{3840, "dashboard", 4, true, primitives.DirectionHorizontal, primitives.DirectionHorizontal, primitives.DirectionHorizontal},
	}
	for _, test := range tests {
		layout := calculateGUILayout(test.width, 900, 96)
		if layout.mode != test.mode || layout.columns != test.cols || layout.sidebar != test.sidebar || layout.workspaceDirection() != test.workspaceDirection || layout.contentDirection() != test.contentDirection || layout.commandDirection() != test.commandDirection || layout.paneCount() != test.cols {
			t.Errorf("calculateGUILayout(%d) = (%q, %d, %t, %v, %v, %v, %d panes), want (%q, %d, %t, %v, %v, %v, %d panes)", test.width, layout.mode, layout.columns, layout.sidebar, layout.workspaceDirection(), layout.contentDirection(), layout.commandDirection(), layout.paneCount(), test.mode, test.cols, test.sidebar, test.workspaceDirection, test.contentDirection, test.commandDirection, test.cols)
		}
	}
}

func TestCalculateGUILayoutScalesMinimumsAndSidebarForDPI(t *testing.T) {
	layout := calculateGUILayout(1920, 1080, 192)
	if layout.minWidthPx != 1600 || layout.minHeightPx != 1200 || layout.sidebarW != 500 || layout.fontScale != 2 {
		t.Fatalf("calculateGUILayout(HiDPI) = %+v, want scaled minimums/sidebar/fonts", layout)
	}
}

func TestLogicalWindowMinimumDoesNotDoubleScale(t *testing.T) {
	for _, dpi := range []float64{96, 120, 144, 192, 288} {
		layout := calculateGUILayout(1920, 1080, dpi)
		width, height := logicalWindowMinimum(layout, dpi)
		if width != 800 || height != 600 {
			t.Errorf("logicalWindowMinimum(dpi=%g) = (%d, %d), want (800, 600)", dpi, width, height)
		}
	}
}

func TestGUIFontScaleUpdatesRegisteredTextWidgets(t *testing.T) {
	scaler := newGUIFontScale(1)
	staticText := scaler.Text("Static", 14)
	dynamicText := scaler.TextFn(func() string { return "Dynamic" }, 20)
	if staticText.Style().FontSize != 14 || dynamicText.Style().FontSize != 20 {
		t.Fatalf("initial font sizes = (%g, %g), want (14, 20)", staticText.Style().FontSize, dynamicText.Style().FontSize)
	}

	scaler.SetScale(2)
	if staticText.Style().FontSize != 28 || dynamicText.Style().FontSize != 40 {
		t.Fatalf("HiDPI font sizes = (%g, %g), want (28, 40)", staticText.Style().FontSize, dynamicText.Style().FontSize)
	}
}

func TestCalculateGUILayoutKeepsPhysicalWidthTierAcrossDPI(t *testing.T) {
	for _, test := range []struct {
		width int
		mode  string
	}{
		{1279, "mobile"},
		{1280, "compact"},
		{1919, "compact"},
		{1920, "standard"},
		{2559, "standard"},
		{2560, "wide"},
		{3839, "wide"},
		{3840, "dashboard"},
	} {
		for _, dpi := range []float64{96, 144, 192, 288} {
			layout := calculateGUILayout(test.width, 2160, dpi)
			if layout.mode != test.mode {
				t.Errorf("calculateGUILayout(width=%d, dpi=%g) mode = %q, want %q", test.width, dpi, layout.mode, test.mode)
			}
		}
	}
}

func TestValidateSetupConnectionChecksProvidedToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/autodiscover":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"name": "scourli"}})
		case searchapi.APIPrefix + "/server/healthz":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"version": "1.2.3"}})
		case searchapi.APIPrefix + "/server/auth/check":
			if r.Header.Get("Authorization") != "Bearer owner-token" {
				http.Error(w, `{"ok":false,"error":"UNAUTHORIZED"}`, http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"kind": "owner"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := api.NewClient(server.URL, "owner-token", 10)
	version, kind, err := validateSetupConnection(client, "owner-token")
	if err != nil {
		t.Fatalf("validateSetupConnection(valid token): %v", err)
	}
	if version != "1.2.3" || kind != "owner" {
		t.Fatalf("validateSetupConnection() = (%q, %q), want (1.2.3, owner)", version, kind)
	}

	client = api.NewClient(server.URL, "invalid-token", 10)
	if _, _, err := validateSetupConnection(client, "invalid-token"); err == nil {
		t.Fatal("validateSetupConnection accepted a rejected API token")
	}
}
