//go:build gui && !freebsd && !netbsd && !openbsd

// Package gui implements the native client interface for local displays.
package gui

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/gogpu/gg"
	_ "github.com/gogpu/gg/gpu"
	"github.com/gogpu/gg/integration/ggcanvas"
	"github.com/gogpu/gogpu"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/core/button"
	"github.com/gogpu/ui/core/dialog"
	"github.com/gogpu/ui/core/scrollview"
	"github.com/gogpu/ui/core/textfield"
	"github.com/gogpu/ui/primitives"
	"github.com/gogpu/ui/render"
	"github.com/gogpu/ui/state"
	"github.com/gogpu/ui/theme/material3"
	"github.com/gogpu/ui/widget"

	"github.com/apimgr/scourli/src/client/api"
	"github.com/apimgr/scourli/src/client/clicfg"
	"github.com/apimgr/scourli/src/client/surface"
)

// Available reports whether this build includes native GUI support.
func IsGUIAvailable() bool { return true }

// Screens returns GUI command screens in the same order as CLI root help.
func Screens() []surface.Command { return surface.Commands() }

func commandMenuDescription(command surface.Command) string {
	return surface.DescriptionText(command)
}

type dialogRequest struct {
	title   string
	message string
	trigger widget.Widget
}

func commandChangesServerData(command surface.Command) bool {
	switch strings.Join(command.Path, " ") {
	case "alerts create", "alerts update", "alerts delete", "preferences set":
		return true
	default:
		return false
	}
}

func showMessageDialog(ui *app.App, request dialogRequest, theme *material3.Theme, onClose func()) *dialog.Widget {
	ctx := ui.Window().Context()
	messageDialog := dialog.New(
		dialog.Title(request.title),
		dialog.Content(primitives.Text(request.message).FontSize(14)),
		dialog.Actions(dialog.Action{
			Label:   surface.Text("common.ok"),
			Variant: dialog.VariantFilled,
			Default: true,
		}),
		dialog.DismissibleOpt(false),
		dialog.EscapeToCloseOpt(true),
		dialog.PainterOpt(material3.DialogPainter{Theme: theme}),
		dialog.OnClose(func() {
			if request.trigger != nil {
				ctx.RequestFocus(request.trigger)
			}
			if onClose != nil {
				onClose()
			}
		}),
	)
	ctx.RequestFocus(messageDialog)
	messageDialog.Show(ctx)
	return messageDialog
}

// Launch opens the native Scourli client window.
func Launch(client *api.Client, titleLines ...string) error {
	if client == nil {
		return fmt.Errorf("%s", surface.Text("client.surface.api_client_missing"))
	}
	commands := Screens()
	workspaceDirection := state.NewSignal(primitives.DirectionVertical)
	contentDirection := state.NewSignal(primitives.DirectionVertical)
	commandDirection := state.NewSignal(primitives.DirectionVertical)
	window, initialLayout := createGUIWindow(surface.Text("client.surface.title"), 1000, 720)
	workspaceDirection.Set(initialLayout.workspaceDirection())
	contentDirection.Set(initialLayout.contentDirection())
	commandDirection.Set(initialLayout.commandDirection())
	fontSize := func(size float32) float32 { return size * float32(initialLayout.fontScale) }
	selected := state.NewSignal(0)
	status := state.NewSignal(surface.Text("client.surface.choose_command"))
	theme := systemTheme()
	maxArguments := 0
	for _, command := range commands {
		if len(command.Arguments) > maxArguments {
			maxArguments = len(command.Arguments)
		}
	}
	values := make([]state.Signal[string], maxArguments)
	labels := make([]state.Signal[string], maxArguments)
	fields := make([]widget.Widget, 0, len(values))
	for i := range values {
		values[i] = state.NewSignal("")
		labels[i] = state.NewSignal("")
		field := textfield.New(
			textfield.A11yLabel(surface.Text("client.surface.argument_accessibility")),
			textfield.Placeholder(surface.Text("client.surface.enter_value")),
			textfield.ValueSignal(values[i]),
			textfield.PainterOpt(material3.TextFieldPainter{Theme: theme}),
		).Padding(10)
		fields = append(fields, primitives.Box(primitives.TextFn(func() string { return labels[i].Get() }), field))
	}
	var runID atomic.Uint64
	dialogRequests := make(chan dialogRequest, 8)
	var runButton *button.Widget
	selectCommand := func(index int) {
		if index < 0 || index >= len(commands) {
			return
		}
		selected.Set(index)
		for i := range values {
			values[i].Set("")
			labels[i].Set("")
		}
		command := commands[index]
		for i, argument := range command.Arguments {
			label := surface.Text(argument.Label)
			if argument.Required {
				label = surface.Textf("client.surface.required", "value", label)
			}
			labels[i].Set(label)
		}
		status.Set(surface.DescriptionText(command))
	}
	menuItems := make([]widget.Widget, 0, len(commands))
	for i, command := range commands {
		index := i
		menuItems = append(menuItems, primitives.Box(button.New(
			button.TextOpt(command.Name()),
			button.A11yHint(surface.DescriptionText(command)),
			button.OnClick(func() { selectCommand(index) }),
			button.PainterOpt(material3.ButtonPainter{Theme: theme}),
		), primitives.Text(commandMenuDescription(command)).FontSize(12)).Gap(5))
	}
	menu := scrollview.New(primitives.Box(menuItems...).Gap(8), scrollview.DirectionOpt(scrollview.Vertical))
	menuPane := primitives.Box(menu).Width(float32(initialLayout.sidebarW))
	run := func() {
		index := selected.Get()
		command := commands[index]
		arguments := make(map[string]string, len(command.Arguments))
		for i, argument := range command.Arguments {
			arguments[argument.Name] = values[i].Get()
		}
		request := runID.Add(1)
		status.Set(surface.Textf("client.surface.running_command", "command", command.Name()))
		go func() {
			output, err := surface.ExecuteClientSurfaceCommand(context.Background(), client, command, arguments)
			if runID.Load() != request {
				return
			}
			if err != nil {
				status.Set(surface.Textf("client.surface.command_failed", "error", err.Error()) + "\n\n" + output)
				dialogRequests <- dialogRequest{
					title:   surface.Text("common.error"),
					message: api.ErrorMessage(err),
					trigger: runButton,
				}
				return
			}
			status.Set(output)
			if commandChangesServerData(command) {
				dialogRequests <- dialogRequest{
					title:   surface.Text("common.success"),
					message: output,
					trigger: runButton,
				}
			}
		}()
	}
	form := primitives.Box(fields...).Gap(8)
	result := scrollview.New(primitives.TextFn(func() string { return status.Get() }).FontSize(fontSize(14)), scrollview.DirectionOpt(scrollview.Vertical))
	runButton = button.New(button.TextOpt(surface.Text("client.surface.run")), button.A11yHint(surface.Text("client.surface.run_accessibility")), button.OnClick(run), button.PainterOpt(material3.ButtonPainter{Theme: theme}))
	headerItems := make([]widget.Widget, 0, len(titleLines)+2)
	for index, line := range titleLines {
		font := fontSize(20)
		if index == 0 {
			font = fontSize(28)
		}
		headerItems = append(headerItems, primitives.Text(line).FontSize(font).Bold())
	}
	if len(titleLines) == 0 {
		headerItems = append(headerItems, primitives.Text(surface.Text("client.surface.title")).FontSize(fontSize(28)).Bold())
	}
	headerItems = append(headerItems, primitives.Text(surface.Text("client.surface.instructions")).FontSize(fontSize(15)))
	header := primitives.Box(headerItems...).Gap(8)
	commandForm := primitives.Box(
		primitives.TextFn(func() string { return commands[selected.Get()].Name() }).FontSize(fontSize(20)).Bold(),
		form,
		runButton,
	).Gap(12)
	commandPanel := primitives.Box(header, commandForm).Gap(18).DirectionSignal(commandDirection)
	content := primitives.Box(commandPanel, result).Gap(18).DirectionSignal(contentDirection)
	workspace := primitives.Box(menuPane, content).Gap(18).DirectionSignal(workspaceDirection)
	root := primitives.Box(
		workspace,
	).Padding(28)

	return runWindow(window, root, status, theme, dialogRequests, workspaceDirection, contentDirection, commandDirection, menuPane)
}

// Configure opens the first-run wizard, validates the server, and stores
// credentials with owner-only permissions.
func Configure() error {
	server := state.NewSignal("https://")
	token := state.NewSignal("")
	saveConfig := state.NewSignal(true)
	setDefault := state.NewSignal(false)
	autostart := state.NewSignal(AutostartEnabled())
	status := state.NewSignal(surface.Text("client.surface.setup.initial_status"))
	dialogRequests := make(chan dialogRequest, 8)
	var connected atomic.Bool
	theme := systemTheme()
	window, initialLayout := createGUIWindow(surface.Text("client.surface.setup.window_title"), 800, 640)
	fontSize := func(size float32) float32 { return size * float32(initialLayout.fontScale) }
	var connectButton *button.Widget
	reportError := func(message string) {
		status.Set(message)
		dialogRequests <- dialogRequest{
			title:   surface.Text("common.error"),
			message: message,
			trigger: connectButton,
		}
	}
	connect := func() {
		address := strings.TrimSpace(server.Get())
		parsed, err := url.Parse(address)
		if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			reportError(surface.Text("client.surface.setup.invalid_url"))
			return
		}
		address = strings.TrimRight(address, "/")
		tokenValue := strings.TrimSpace(token.Get())
		retries, retryDelay := clicfg.RetryPolicy()
		client := api.NewClientWithRetry(address, tokenValue, 10, retries, retryDelay)
		version, tokenKind, err := validateSetupConnection(client, tokenValue)
		if err != nil {
			reportError(api.ErrorMessage(err))
			return
		}
		if tokenValue != "" {
			status.Set(surface.Textf("client.setup.auth_valid", "token_type", tokenKind) + " " + surface.Textf("client.setup.server_version", "version", version))
		}
		if err := clicfg.SaveServerConfiguration(address, tokenValue, saveConfig.Get(), setDefault.Get()); err != nil {
			reportError(surface.Textf("client.surface.setup.save_failed", "error", err.Error()))
			return
		}
		if err := SetAutostart(autostart.Get()); err != nil {
			autostart.Set(false)
			reportError(surface.Textf("client.surface.setup.autostart_failed", "error", err.Error()))
			return
		}
		connected.Store(true)
		status.Set(surface.Text("client.surface.setup.connected"))
	}
	connectButton = button.New(
		button.TextOpt(surface.Text("client.surface.setup.connect_button")),
		button.A11yHint(surface.Text("client.surface.setup.connect_accessibility")),
		button.OnClick(connect),
		button.PainterOpt(material3.ButtonPainter{Theme: theme}),
	)
	root := primitives.Box(
		primitives.Text(surface.Text("client.surface.setup.title")).FontSize(fontSize(28)).Bold(),
		primitives.Text(surface.Text("client.surface.setup.instructions")).FontSize(fontSize(15)),
		primitives.Text(surface.Text("client.surface.setup.server_label")).FontSize(fontSize(14)),
		textfield.New(
			textfield.A11yLabel(surface.Text("client.surface.setup.server_label")),
			textfield.Placeholder(surface.Text("client.surface.setup.server_placeholder")),
			textfield.ValueSignal(server),
			textfield.PainterOpt(material3.TextFieldPainter{Theme: theme}),
		).Padding(12),
		button.New(button.TextOpt(surface.Text("client.surface.setup.save_option")+": "+toggleLabel(saveConfig.Get())), button.OnClick(func() { saveConfig.Set(!saveConfig.Get()) }), button.PainterOpt(material3.ButtonPainter{Theme: theme})),
		button.New(button.TextOpt(surface.Text("client.surface.setup.default_option")+": "+toggleLabel(setDefault.Get())), button.OnClick(func() { setDefault.Set(!setDefault.Get()) }), button.PainterOpt(material3.ButtonPainter{Theme: theme})),
		button.New(button.TextOpt(surface.Text("client.surface.setup.autostart_option")+": "+toggleLabel(autostart.Get())), button.OnClick(func() { autostart.Set(!autostart.Get()) }), button.PainterOpt(material3.ButtonPainter{Theme: theme})),
		primitives.Text(surface.Text("client.surface.setup.token_label")).FontSize(fontSize(14)),
		textfield.New(
			textfield.A11yLabel(surface.Text("client.surface.setup.token_label")),
			textfield.Placeholder(surface.Text("client.surface.setup.token_placeholder")),
			textfield.InputTypeOpt(textfield.TypePassword),
			textfield.ValueSignal(token),
			textfield.PainterOpt(material3.TextFieldPainter{Theme: theme}),
		).Padding(12),
		connectButton,
		primitives.TextFn(func() string { return status.Get() }).FontSize(fontSize(14)).MaxLines(5),
	).Padding(28).Gap(14)
	if err := runWindow(window, root, status, theme, dialogRequests, nil, nil, nil, nil); err != nil {
		return err
	}
	if !connected.Load() {
		return fmt.Errorf("%s", surface.Text("client.surface.setup.closed"))
	}
	return nil
}

func validateSetupConnection(client *api.Client, token string) (version, tokenKind string, err error) {
	if _, err = client.VerifyProjectServer(); err != nil {
		return "", "", err
	}
	version, err = client.GetVersion()
	if err != nil || strings.TrimSpace(token) == "" {
		return version, "", err
	}
	tokenKind, err = client.CheckAuth()
	return version, tokenKind, err
}

func toggleLabel(enabled bool) string {
	if enabled {
		return surface.Text("client.surface.setup.enabled")
	}
	return surface.Text("client.surface.setup.disabled")
}

func createGUIWindow(title string, width, height int) (*gogpu.App, guiLayout) {
	probe := gogpu.NewApp(gogpu.DefaultConfig().WithTitle(title).WithSize(width, height))
	initialScale := probe.ScaleFactor()
	if initialScale <= 0 {
		initialScale = 1
	}
	initialLayout := calculateGUILayout(int(float64(width)*initialScale), int(float64(height)*initialScale), initialScale*96)
	if width < initialLayout.minWidth {
		width = initialLayout.minWidth
	}
	if height < initialLayout.minHeight {
		height = initialLayout.minHeight
	}
	window := gogpu.NewApp(gogpu.DefaultConfig().WithTitle(title).WithSize(width, height).WithMinSize(initialLayout.minWidth, initialLayout.minHeight))
	return window, initialLayout
}

func runWindow(window *gogpu.App, root *primitives.BoxWidget, status state.Signal[string], theme *material3.Theme, dialogRequests <-chan dialogRequest, workspaceDirection, contentDirection, commandDirection state.Signal[primitives.Direction], menuPane *primitives.BoxWidget) error {
	ui := app.New(
		app.WithWindowProvider(window),
		app.WithPlatformProvider(window),
		app.WithEventSource(window.EventSource()),
	)
	ui.SetRoot(root)
	var canvas *ggcanvas.Canvas
	var activeDialog *dialog.Widget
	var lastLayout guiLayout
	window.OnDraw(func(dc *gogpu.Context) {
		w, h := dc.Width(), dc.Height()
		if w <= 0 || h <= 0 {
			return
		}
		if workspaceDirection != nil {
			scale := dc.ScaleFactor()
			if scale <= 0 {
				scale = 1
			}
			layout := calculateGUILayout(w, h, scale*96)
			if layout != lastLayout {
				workspaceDirection.Set(layout.workspaceDirection())
				contentDirection.Set(layout.contentDirection())
				commandDirection.Set(layout.commandDirection())
				if menuPane != nil {
					menuWidth := float32(0)
					if layout.sidebar {
						menuWidth = float32(layout.sidebarW)
					}
					menuPane.Width(menuWidth)
				}
				lastLayout = layout
			}
		}
		if canvas == nil {
			provider := window.GPUContextProvider()
			if provider == nil {
				return
			}
			var err error
			canvas, err = ggcanvas.New(provider, w, h)
			if err != nil {
				status.Set(surface.Textf("client.surface.display_init_failed", "error", err.Error()))
				return
			}
		}
		if activeDialog == nil {
			select {
			case request := <-dialogRequests:
				activeDialog = showMessageDialog(ui, request, theme, func() { activeDialog = nil })
			default:
			}
		}
		ui.Frame()
		cw, ch := canvas.Size()
		if cw != w || ch != h {
			if err := canvas.Resize(w, h); err != nil {
				status.Set(surface.Textf("client.surface.display_resize_failed", "error", err.Error()))
				return
			}
			cw, ch = canvas.Size()
		}
		var fillErr error
		if err := canvas.Draw(func(ctx *gg.Context) {
			background := theme.Colors.Background
			ctx.SetRGBA(float64(background.R), float64(background.G), float64(background.B), float64(background.A))
			ctx.DrawRectangle(0, 0, float64(cw), float64(ch))
			if fillErr = ctx.Fill(); fillErr != nil {
				return
			}
			ui.Window().DrawTo(render.NewCanvas(ctx, cw, ch))
		}); err != nil {
			status.Set(surface.Textf("client.surface.display_render_failed", "error", err.Error()))
			return
		}
		if fillErr != nil {
			status.Set(surface.Textf("client.surface.display_render_failed", "error", fillErr.Error()))
			return
		}
		if err := canvas.Render(dc.RenderTarget()); err != nil {
			status.Set(surface.Textf("client.surface.display_render_failed", "error", err.Error()))
		}
	})
	window.OnClose(func() { gg.CloseAccelerator() })
	return window.Run()
}

func systemTheme() *material3.Theme {
	seed := systemAccentSeed()
	if !systemUsesDarkTheme() {
		return material3.New(seed)
	}
	return material3.NewDark(seed)
}

func systemUsesDarkTheme() bool {
	switch runtime.GOOS {
	case "linux":
		output, err := exec.Command("gsettings", "get", "org.gnome.desktop.interface", "color-scheme").Output()
		return err != nil || strings.Contains(strings.ToLower(string(output)), "dark")
	case "darwin":
		output, err := exec.Command("defaults", "read", "-g", "AppleInterfaceStyle").Output()
		return err != nil || strings.Contains(strings.ToLower(string(output)), "dark")
	case "windows":
		output, err := exec.Command("reg", "query", `HKCU\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, "/v", "AppsUseLightTheme").Output()
		return err != nil || strings.Contains(strings.ToLower(string(output)), "0x0")
	default:
		return true
	}
}
