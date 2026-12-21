package setup

import (
	"fmt"
	"net/url"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/apimgr/scourli/src/client/api"
	"github.com/apimgr/scourli/src/client/clicfg"
	"github.com/apimgr/scourli/src/client/surface"
)

const (
	setupURL = iota
	setupToken
	setupSave
	setupDefault
	setupTest
	setupContinue
	setupCancel
)

type setupModel struct {
	inputs        [2]textinput.Model
	focus         int
	save          bool
	defaultServer bool
	status        string
	width         int
	finished      bool
	canceled      bool
	err           error
}

func runTUIWizard() error {
	model := newSetupModel()
	program := tea.NewProgram(model)
	result, err := program.Run()
	if err != nil {
		return err
	}
	final, ok := result.(*setupModel)
	if !ok {
		return fmt.Errorf("%s", surface.Text("client.setup.tui_failed"))
	}
	if final.err != nil {
		return final.err
	}
	if final.canceled || !final.finished {
		return fmt.Errorf("%s", surface.Text("client.setup.canceled"))
	}
	return nil
}

func newSetupModel() *setupModel {
	server := textinput.New()
	server.Placeholder = surface.Text("client.setup.server_url_prompt")
	server.SetValue("https://")
	server.SetWidth(40)
	server.Focus()

	token := textinput.New()
	token.Placeholder = surface.Text("client.setup.token_prompt")
	token.SetWidth(40)
	token.EchoMode = textinput.EchoPassword
	token.EchoCharacter = '•'
	token.Blur()

	return &setupModel{
		inputs: [2]textinput.Model{server, token},
		save:   true,
		status: surface.Text("client.setup.wizard_intro"),
	}
}

func (m *setupModel) Init() tea.Cmd { return textinput.Blink }

func (m *setupModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		fieldWidth := msg.Width - 8
		if fieldWidth < 20 {
			fieldWidth = 20
		}
		m.inputs[setupURL].SetWidth(fieldWidth)
		m.inputs[setupToken].SetWidth(fieldWidth)
		return m, nil
	case tea.KeyPressMsg:
		key := msg.String()
		switch key {
		case "ctrl+c", "esc":
			m.canceled = true
			return m, tea.Quit
		case "tab", "shift+tab", "up", "down":
			m.moveFocus(key)
			return m, nil
		case "enter", " ":
			switch m.focus {
			case setupSave:
				m.save = !m.save
				return m, nil
			case setupDefault:
				m.defaultServer = !m.defaultServer
				return m, nil
			case setupTest:
				m.status, _ = m.testConnection()
				return m, nil
			case setupContinue:
				status, connected := m.testConnection()
				if !connected {
					m.status = status
					return m, nil
				}
				address := normalizeSetupURL(m.inputs[setupURL].Value())
				if err := clicfg.SaveServerConfiguration(address, strings.TrimSpace(m.inputs[setupToken].Value()), m.save, m.defaultServer); err != nil {
					m.status = surface.Text("client.setup.persist_failed") + ": " + err.Error()
					return m, nil
				}
				m.finished = true
				return m, tea.Quit
			case setupCancel:
				m.canceled = true
				return m, tea.Quit
			case setupURL:
				m.moveFocus("tab")
				return m, nil
			case setupToken:
				m.moveFocus("tab")
				return m, nil
			}
		}
	}
	if m.focus == setupURL || m.focus == setupToken {
		var cmd tea.Cmd
		m.inputs[m.focus], cmd = m.inputs[m.focus].Update(message)
		return m, cmd
	}
	return m, nil
}

func (m *setupModel) moveFocus(key string) {
	if key == "shift+tab" || key == "up" {
		m.focus = (m.focus + setupCancel) % (setupCancel + 1)
	} else {
		m.focus = (m.focus + 1) % (setupCancel + 1)
	}
	for index := range m.inputs {
		if index == m.focus {
			m.inputs[index].Focus()
		} else {
			m.inputs[index].Blur()
		}
	}
}

func (m *setupModel) View() tea.View {
	var view strings.Builder
	lineWidth := m.width - 2
	if lineWidth < 20 {
		lineWidth = 20
	}
	if lineWidth > 68 {
		lineWidth = 68
	}
	divider := strings.Repeat("─", lineWidth)
	fmt.Fprintln(&view, surface.Text("client.setup.wizard_title"))
	fmt.Fprintln(&view, divider)
	fmt.Fprintln(&view, surface.Text("client.setup.wizard_intro"))
	fmt.Fprintln(&view)
	fmt.Fprintf(&view, "%s\n%s\n\n", surface.Text("client.setup.server_url_prompt"), m.fieldView(setupURL))
	fmt.Fprintf(&view, "%s\n%s\n\n", surface.Text("client.setup.token_prompt"), m.fieldView(setupToken))
	fmt.Fprintf(&view, "%s %s\n", m.marker(setupSave), checkbox(m.save)+" "+surface.Text("client.setup.save_config_label"))
	fmt.Fprintf(&view, "%s %s\n\n", m.marker(setupDefault), checkbox(m.defaultServer)+" "+surface.Text("client.setup.default_server_label"))
	fmt.Fprintf(&view, "%s    [%s]\n", m.marker(setupTest), surface.Text("client.setup.tui_test_connection"))
	fmt.Fprintf(&view, "%s    [%s]    %s    [%s]\n\n", m.marker(setupCancel), surface.Text("client.setup.tui_cancel"), m.marker(setupContinue), surface.Text("client.setup.tui_continue"))
	fmt.Fprintln(&view, divider)
	fmt.Fprintln(&view, m.status)
	fmt.Fprintln(&view, surface.Text("client.setup.tui_keyboard_help"))
	result := tea.NewView(view.String())
	result.AltScreen = true
	return result
}

func (m *setupModel) fieldView(index int) string {
	if m.focus == index {
		return "[" + m.inputs[index].View() + "]"
	}
	return "  " + m.inputs[index].View()
}

func (m *setupModel) marker(index int) string {
	if m.focus == index {
		return ">"
	}
	return " "
}

func checkbox(checked bool) string {
	if checked {
		return "[x]"
	}
	return "[ ]"
}

func (m *setupModel) testConnection() (string, bool) {
	address := normalizeSetupURL(m.inputs[setupURL].Value())
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return surface.Text("client.setup.invalid_url_retry"), false
	}
	client := api.NewClient(address, strings.TrimSpace(m.inputs[setupToken].Value()), 10)
	discovery, err := client.VerifyProjectServer()
	if err != nil {
		return surface.Textf("client.setup.connection_failed", "error", err), false
	}
	if strings.TrimSpace(m.inputs[setupToken].Value()) != "" {
		kind, authErr := client.CheckAuth()
		if authErr != nil {
			return surface.Textf("client.setup.auth_failed", "error", authErr), false
		}
		return surface.Textf("client.setup.auth_valid", "token_type", kind) + " " + surface.Textf("client.setup.server_version", "version", discovery.Version), true
	}
	return surface.Text("client.setup.connection_ready") + " " + surface.Textf("client.setup.server_version", "version", discovery.Version), true
}

func normalizeSetupURL(value string) string {
	value = strings.TrimSpace(value)
	if value != "" && !strings.Contains(value, "://") {
		value = "https://" + value
	}
	return strings.TrimRight(value, "/")
}
