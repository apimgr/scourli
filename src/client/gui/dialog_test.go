//go:build gui && !freebsd && !netbsd && !openbsd

package gui

import (
	"testing"

	"github.com/apimgr/scourli/src/client/surface"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/core/button"
	"github.com/gogpu/ui/event"
)

func TestMessageDialogTakesAndRestoresFocus(t *testing.T) {
	trigger := button.New(button.TextOpt(surface.Text("client.surface.run")))
	ui := app.New()
	ui.SetRoot(trigger)
	ctx := ui.Window().Context()
	ctx.RequestFocus(trigger)

	message := showMessageDialog(ui, dialogRequest{
		title:   surface.Text("common.error"),
		message: "The server rejected the request.",
		trigger: trigger,
	}, systemTheme(), newGUIFontScale(1), nil)
	if !message.IsOpen() {
		t.Fatal("message dialog is not visible after opening")
	}
	if ctx.FocusedWidget() != message || !message.IsFocused() {
		t.Fatal("message dialog did not take focus")
	}

	ui.HandleEvent(event.NewKeyEvent(event.KeyPress, event.KeyEscape, 0, event.ModNone))
	if message.IsOpen() {
		t.Fatal("Escape did not close the message dialog")
	}
	if ctx.FocusedWidget() != trigger || !trigger.IsFocused() {
		t.Fatal("closing the dialog did not restore focus to the triggering control")
	}
}

func TestCommandChangesServerData(t *testing.T) {
	for _, path := range [][]string{
		{"alerts", "create"},
		{"alerts", "update"},
		{"alerts", "delete"},
		{"preferences", "set"},
	} {
		if !commandChangesServerData(surface.Command{Path: path}) {
			t.Errorf("command %q is not marked as data-changing", path)
		}
	}
	if commandChangesServerData(surface.Command{Path: []string{"search"}}) {
		t.Error("read-only search command is marked as data-changing")
	}
}
