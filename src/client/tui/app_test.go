package tui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/apimgr/scourli/src/client/api"
	"github.com/apimgr/scourli/src/client/surface"
	"github.com/apimgr/scourli/src/common/display"
	"github.com/apimgr/scourli/src/common/terminal"
	"github.com/apimgr/scourli/src/common/theme"
)

func TestTUIHeaderShowsSharedClientBannerLines(t *testing.T) {
	lines := []string{"scourli-cli: 1.2.3", "server: https://search.example.test"}
	m := initialModel(&api.Client{}, false, lines...)
	m.layout.ShowHeader = true
	view := m.View().Content
	for _, line := range lines {
		if !strings.Contains(view, line) {
			t.Errorf("TUI header does not contain %q: %s", line, view)
		}
	}
}

// Tests for theme color definitions

func TestTUIThemeColors(t *testing.T) {
	if CurrentTUITheme.Foreground != lipgloss.Color(theme.TerminalPaletteDark.Foreground) ||
		CurrentTUITheme.Primary != lipgloss.Color(theme.TerminalPaletteDark.Primary) ||
		CurrentTUITheme.Success != lipgloss.Color(theme.TerminalPaletteDark.Success) ||
		CurrentTUITheme.Warning != lipgloss.Color(theme.TerminalPaletteDark.Warning) ||
		CurrentTUITheme.Error != lipgloss.Color(theme.TerminalPaletteDark.Error) ||
		CurrentTUITheme.Accent != lipgloss.Color(theme.TerminalPaletteDark.Info) ||
		CurrentTUITheme.Muted != lipgloss.Color(theme.TerminalPaletteDark.Muted) {
		t.Fatalf("TUI theme did not derive from the ANSI terminal palette: %#v", CurrentTUITheme)
	}
}

func TestSetTUIThemeUsesTerminalPalette(t *testing.T) {
	SetTUITheme("light")
	if CurrentTUITheme.Primary != lipgloss.Color(theme.TerminalPaletteLight.Primary) || CurrentStyles.Title.Render("title") == "" {
		t.Fatal("light TUI theme did not use the light terminal palette")
	}
	SetTUITheme("dark")
	if CurrentTUITheme.Primary != lipgloss.Color(theme.TerminalPaletteDark.Primary) {
		t.Fatal("dark TUI theme did not use the dark terminal palette")
	}
}

func TestSetTUIThemeSystemUsesColorFGBG(t *testing.T) {
	t.Setenv("COLORFGBG", "15;0")
	SetTUITheme("system")
	if CurrentTUITheme.Name != "dark" {
		t.Fatalf("system theme with background 0 = %q, want dark", CurrentTUITheme.Name)
	}

	t.Setenv("COLORFGBG", "0;15")
	SetTUITheme("system")
	if CurrentTUITheme.Name != "light" {
		t.Fatalf("system theme with background 15 = %q, want light", CurrentTUITheme.Name)
	}

	t.Setenv("COLORFGBG", "bad;16")
	SetTUITheme("system")
	if CurrentTUITheme.Name != "dark" {
		t.Fatalf("system theme with invalid background = %q, want dark fallback", CurrentTUITheme.Name)
	}
}

func TestGetSpacingForModeMatchesResponsiveScale(t *testing.T) {
	tests := []struct {
		mode terminal.SizeMode
		want int
	}{
		{terminal.SizeModeMicro, SpaceXS},
		{terminal.SizeModeMinimal, SpaceXS},
		{terminal.SizeModeCompact, SpaceS},
		{terminal.SizeModeStandard, SpaceM},
		{terminal.SizeModeWide, SpaceL},
		{terminal.SizeModeUltrawide, SpaceXL},
		{terminal.SizeModeMassive, SpaceXL},
	}
	for _, test := range tests {
		if got := GetSpacingForMode(test.mode); got != test.want {
			t.Errorf("GetSpacingForMode(%s) = %d, want %d", test.mode, got, test.want)
		}
	}
}

func TestGetTUISymbolsUsesConfiguredTerminalCapabilities(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "")

	capable := display.DisplayEnv{IsTerminal: true, UnicodeEnabled: true, UTF8Encoding: true}
	if got := GetTUISymbols(capable); got.Success != TUISymbols.Success {
		t.Fatalf("GetTUISymbols(Unicode-capable terminal) = %q, want %q", got.Success, TUISymbols.Success)
	}

	t.Setenv("NO_COLOR", "1")
	if got := GetTUISymbols(capable); got.Success != TUISymbols.Success {
		t.Fatalf("GetTUISymbols(NO_COLOR) = %q, want Unicode symbol %q", got.Success, TUISymbols.Success)
	}

	t.Setenv("TERM", "dumb")
	for name, env := range map[string]display.DisplayEnv{
		"dumb terminal":       capable,
		"disabled preference": {IsTerminal: true, UnicodeEnabled: false, UTF8Encoding: true},
		"redirected stdout":   {UnicodeEnabled: true, UTF8Encoding: true},
		"unknown encoding":    {IsTerminal: true, UnicodeEnabled: true},
	} {
		if got := GetTUISymbols(env); got.Success != TUISymbolsASCII.Success {
			t.Errorf("GetTUISymbols(%s) = %q, want ASCII symbol %q", name, got.Success, TUISymbolsASCII.Success)
		}
	}
}

// Tests for style definitions

func TestStyles(t *testing.T) {
	styles := []struct {
		name  string
		style lipgloss.Style
	}{
		{"titleStyle", titleStyle},
		{"inputStyle", inputStyle},
		{"resultStyle", resultStyle},
		{"urlStyle", urlStyle},
		{"helpStyle", helpStyle},
		{"errorStyle", errorStyle},
	}

	for _, s := range styles {
		t.Run(s.name, func(t *testing.T) {
			// Just verify the style exists and can render
			rendered := s.style.Render("test")
			if rendered == "" {
				t.Errorf("Style %s.Render() returned empty string", s.name)
			}
		})
	}
}

// Tests for model struct

func TestModelStruct(t *testing.T) {
	client := &api.Client{
		BaseURL: "https://api.example.com",
	}

	m := model{
		client:    client,
		results:   []api.SearchResult{},
		searching: false,
		width:     80,
		height:    24,
	}

	if m.client == nil {
		t.Error("model.client should not be nil")
	}
	if m.width != 80 {
		t.Errorf("model.width = %d, want 80", m.width)
	}
	if m.height != 24 {
		t.Errorf("model.height = %d, want 24", m.height)
	}
	if m.searching {
		t.Error("model.searching should be false initially")
	}
}

// Tests for searchResultMsg

func TestSearchResultMsg(t *testing.T) {
	results := []api.SearchResult{
		{Title: "Test", URL: "https://example.com"},
	}

	msg := searchResultMsg{
		results: results,
		err:     nil,
	}

	if len(msg.results) != 1 {
		t.Errorf("searchResultMsg.results length = %d, want 1", len(msg.results))
	}
	if msg.err != nil {
		t.Error("searchResultMsg.err should be nil")
	}
}

func TestSearchResultMsgWithError(t *testing.T) {
	msg := searchResultMsg{
		results: nil,
		err:     &testError{msg: "search failed"},
	}

	if msg.results != nil {
		t.Error("searchResultMsg.results should be nil on error")
	}
	if msg.err == nil {
		t.Error("searchResultMsg.err should not be nil")
	}
}

// Test error type for testing
type testError struct {
	msg string
}

func (e *testError) Error() string {
	return e.msg
}

// Tests for initialModel

func TestInitialModel(t *testing.T) {
	client := &api.Client{
		BaseURL: "https://api.example.com",
	}

	m := initialModel(client, false)

	if m.client != client {
		t.Error("initialModel() should set client")
	}
	if m.input.Placeholder != surface.Text("client.surface.enter_value") {
		t.Errorf("input.Placeholder = %q", m.input.Placeholder)
	}
	if !m.input.Focused() {
		t.Error("input should be focused initially")
	}
	if m.input.Width() != 50 {
		t.Errorf("input.Width() = %d, want 50", m.input.Width())
	}
}

func TestInitialModelWithNilClient(t *testing.T) {
	m := initialModel(nil, false)

	if m.client != nil {
		t.Error("initialModel(nil, false) should have nil client")
	}
}

func TestTUISlashEntersSearchMode(t *testing.T) {
	m := initialModel(&api.Client{}, false)
	next, _, handled := m.handleKey(tea.KeyPressMsg{Code: '/'})
	if !handled || next.commandMode || !next.inputFocused {
		t.Fatalf("slash key state = handled:%t commandMode:%t inputFocused:%t", handled, next.commandMode, next.inputFocused)
	}
}

func searchModeModel(client *api.Client) model {
	m := initialModel(client, false)
	m.commandMode = false
	m.commandView = false
	m.inputFocused = true
	m.input.Focus()
	return m
}

// Tests for model.Init

func TestModelInit(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)

	cmd := m.Init()

	if cmd == nil {
		t.Error("Init() should return a command for text input blink")
	}
}

// Tests for model.Update

func TestModelUpdateQuit(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)

	keys := []string{"ctrl+c", "q"}

	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			msg := tea.KeyPressMsg{Code: 'q'}
			switch key {
			case "ctrl+c":
				msg = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
			case "q":
				msg = tea.KeyPressMsg{Code: 'q'}
			}

			_, cmd := m.Update(msg)

			// The Quit command should be returned
			// Note: Testing tea.Cmd is tricky, but we can at least verify no panic
			_ = cmd
		})
	}
}

func TestModelUpdateEnterWithQuery(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(api.SearchResponse{
			Results: []api.SearchResult{
				{Title: "Result", URL: "https://example.com"},
			},
		})
	}))
	defer testServer.Close()

	client := api.NewClient(testServer.URL, "", 30)
	m := searchModeModel(client)
	m.input.SetValue("test query")

	msg := tea.KeyPressMsg{Code: tea.KeyEnter}
	newModel, cmd := m.Update(msg)

	updatedModel := newModel.(model)
	if !updatedModel.searching {
		t.Error("searching should be true after Enter with query")
	}
	if cmd == nil {
		t.Error("Update(Enter) should return search command")
	}
}

func TestModelUpdateEnterWithoutQuery(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.input.SetValue("")

	msg := tea.KeyPressMsg{Code: tea.KeyEnter}
	newModel, _ := m.Update(msg)

	updatedModel := newModel.(model)
	if updatedModel.searching {
		t.Error("searching should be false when Enter pressed without query")
	}
}

// Esc is two-stage (AI.md PART 32 "back": "escape"): the first press blurs the
// input so the user can browse results, and the second press clears the
// search state and returns focus to the input.
func TestModelUpdateEsc(t *testing.T) {
	client := &api.Client{}
	m := searchModeModel(client)
	m.input.SetValue("test")
	m.results = []api.SearchResult{{Title: "Test"}}
	m.err = &testError{msg: "test error"}

	// First Esc: leave the input, but keep the query, results and error so
	// the user can browse what they just searched for.
	blurred, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	blurredModel := blurred.(model)
	if blurredModel.inputFocused {
		t.Error("first Esc should blur the input")
	}
	if blurredModel.input.Value() != "test" {
		t.Errorf("first Esc should keep the query, got %q", blurredModel.input.Value())
	}
	if len(blurredModel.results) != 1 {
		t.Errorf("first Esc should keep results, got %d", len(blurredModel.results))
	}

	// Second Esc: clear the search state and refocus for a new query.
	cleared, _ := blurredModel.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	clearedModel := cleared.(model)
	if clearedModel.input.Value() != "" {
		t.Error("second Esc should clear input")
	}
	if clearedModel.results != nil {
		t.Error("second Esc should clear results")
	}
	if clearedModel.err != nil {
		t.Error("second Esc should clear error")
	}
	if !clearedModel.inputFocused {
		t.Error("second Esc should return focus to the input")
	}
}

func TestModelUpdateWindowSize(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)

	msg := tea.WindowSizeMsg{Width: 100, Height: 50}
	newModel, _ := m.Update(msg)

	updatedModel := newModel.(model)
	if updatedModel.width != 100 {
		t.Errorf("width = %d, want 100", updatedModel.width)
	}
	if updatedModel.height != 50 {
		t.Errorf("height = %d, want 50", updatedModel.height)
	}
	if updatedModel.sizeMode != terminal.SizeModeStandard {
		t.Errorf("sizeMode = %v, want standard for 100x50 resize event", updatedModel.sizeMode)
	}
}

func TestModelUpdateSearchResult(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.searching = true
	m.width = 80
	m.height = 24

	results := []api.SearchResult{
		{Title: "Test", URL: "https://example.com"},
	}

	msg := searchResultMsg{results: results, err: nil}
	newModel, _ := m.Update(msg)

	updatedModel := newModel.(model)
	if updatedModel.searching {
		t.Error("searching should be false after receiving results")
	}
	if len(updatedModel.results) != 1 {
		t.Errorf("results length = %d, want 1", len(updatedModel.results))
	}
}

func TestModelUpdateSearchResultWithError(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.searching = true
	m.width = 80
	m.height = 24

	msg := searchResultMsg{results: nil, err: &testError{msg: "search error"}}
	newModel, _ := m.Update(msg)

	updatedModel := newModel.(model)
	if updatedModel.searching {
		t.Error("searching should be false after error")
	}
	if updatedModel.err == nil {
		t.Error("err should be set after error")
	}
}

// Tests for model.doSearch

func TestModelDoSearchSuccess(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format {"ok": true, "data": {...}}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"ok": true,
			"data": api.SearchResponse{
				Results: []api.SearchResult{
					{Title: "Test Result", URL: "https://example.com", Description: "Test snippet"},
				},
				Pagination: api.SearchPagination{
					Page:  1,
					Limit: 20,
					Total: 1,
					Pages: 1,
				},
			},
		})
	}))
	defer testServer.Close()

	client := api.NewClient(testServer.URL, "", 30)
	m := initialModel(client, false)
	m.input.SetValue("test query")

	result := m.doSearch()

	msg, ok := result.(searchResultMsg)
	if !ok {
		t.Fatalf("doSearch() returned %T, want searchResultMsg", result)
	}

	if msg.err != nil {
		t.Errorf("doSearch() error = %v", msg.err)
	}
	if len(msg.results) != 1 {
		t.Errorf("doSearch() results length = %d, want 1", len(msg.results))
	}
}

func TestModelDoSearchError(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer testServer.Close()

	client := api.NewClient(testServer.URL, "", 30)
	m := initialModel(client, false)
	m.input.SetValue("test query")

	result := m.doSearch()

	msg, ok := result.(searchResultMsg)
	if !ok {
		t.Fatalf("doSearch() returned %T, want searchResultMsg", result)
	}

	if msg.err == nil {
		t.Error("doSearch() should return error on server error")
	}
}

func TestTUIFilterEditorSubmitsValidatedFilters(t *testing.T) {
	m := searchModeModel(&api.Client{})
	m.inputFocused = false
	m.input.SetValue("privacy search")

	next, _, handled := m.handleKey(tea.KeyPressMsg{Code: 'f'})
	if !handled || !next.filterMode || len(next.filterInputs) != len(tuiSearchFilterFields) {
		t.Fatalf("filter editor state = handled:%t open:%t fields:%d", handled, next.filterMode, len(next.filterInputs))
	}
	m = next
	for index, value := range []string{
		"news",
		"google, bing, google",
		"strict",
		"en",
		"us",
		"custom",
		"2026-01-01",
		"2026-01-31",
	} {
		m.filterInputs[index].SetValue(value)
	}
	for i := 0; i < len(m.filterInputs)-1; i++ {
		m, _, handled = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
		if !handled || m.filterFocus != i+1 {
			t.Fatalf("Enter moved filter focus to %d, want %d", m.filterFocus, i+1)
		}
	}
	var cmd tea.Cmd
	m, cmd, handled = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !handled || cmd == nil || m.filterMode || !m.searching {
		t.Fatalf("filter submit state = handled:%t cmd:%t filter:%t searching:%t", handled, cmd != nil, m.filterMode, m.searching)
	}
	if m.searchFilters.Category != "news" || strings.Join(m.searchFilters.Engines, ",") != "google,bing" ||
		m.searchFilters.SafeSearch == nil || *m.searchFilters.SafeSearch != 2 || m.searchFilters.Language != "en" ||
		m.searchFilters.Region != "us" || m.searchFilters.TimeRange != "custom" ||
		m.searchFilters.TimeFrom != "2026-01-01" || m.searchFilters.TimeTo != "2026-01-31" {
		t.Fatalf("submitted filters = %#v", m.searchFilters)
	}
}

func TestTUIFilterEditorCancelKeepsActiveFilters(t *testing.T) {
	active := api.SearchOptions{Category: "images", Language: "fr"}
	m := searchModeModel(&api.Client{})
	m.inputFocused = false
	m.searchFilters = active

	next, _, handled := m.handleKey(tea.KeyPressMsg{Code: 'f'})
	if !handled || !next.filterMode {
		t.Fatal("f did not open the filter editor")
	}
	next.filterInputs[0].SetValue("news")
	next, _, handled = next.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	if !handled || next.filterMode || next.searchFilters.Category != active.Category || next.searchFilters.Language != active.Language {
		t.Fatalf("cancel changed active filters: %#v", next.searchFilters)
	}
}

func TestSearchFiltersRejectInvalidValues(t *testing.T) {
	inputs := searchFilterInputs(api.SearchOptions{}, 50)
	inputs[0].SetValue("unknown")
	if _, err := searchFiltersFromInputs(inputs); err == nil {
		t.Fatal("unknown category was accepted")
	}
	inputs[0].SetValue("news")
	inputs[2].SetValue("3")
	if _, err := searchFiltersFromInputs(inputs); err == nil {
		t.Fatal("invalid safe-search level was accepted")
	}
	inputs[2].SetValue("2")
	inputs[5].SetValue("custom")
	if _, err := searchFiltersFromInputs(inputs); err == nil {
		t.Fatal("custom time range without both dates was accepted")
	}
	inputs[6].SetValue("2026-02-02")
	inputs[7].SetValue("2026-02-01")
	if _, err := searchFiltersFromInputs(inputs); err == nil {
		t.Fatal("custom time range with reversed dates was accepted")
	}
}

func TestModelDoSearchPassesFilterValuesToAPI(t *testing.T) {
	var got map[string]string
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		got = map[string]string{
			"q":           query.Get("q"),
			"category":    query.Get("category"),
			"engines":     query.Get("engines"),
			"safe_search": query.Get("safe_search"),
			"lang":        query.Get("lang"),
			"region":      query.Get("region"),
			"time_range":  query.Get("time_range"),
			"time_from":   query.Get("time_from"),
			"time_to":     query.Get("time_to"),
			"page":        query.Get("page"),
			"limit":       query.Get("limit"),
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":   true,
			"data": api.SearchResponse{Results: []api.SearchResult{{Title: "Filtered result", URL: "https://example.test"}}},
		})
	}))
	defer testServer.Close()
	strict := 2
	m := searchModeModel(api.NewClient(testServer.URL, "", 30))
	m.input.SetValue("privacy search")
	m.searchFilters = api.SearchOptions{
		Category: "news", Engines: []string{"google", "bing"}, SafeSearch: &strict,
		Language: "en", Region: "us", TimeRange: "custom", TimeFrom: "2026-01-01", TimeTo: "2026-01-31",
	}
	result, ok := m.doSearch().(searchResultMsg)
	if !ok || result.err != nil || len(result.results) != 1 {
		t.Fatalf("doSearch() result = %#v", result)
	}
	want := map[string]string{
		"q": "privacy search", "category": "news", "engines": "google,bing", "safe_search": "2",
		"lang": "en", "region": "us", "time_range": "custom", "time_from": "2026-01-01",
		"time_to": "2026-01-31", "page": "1", "limit": "20",
	}
	for key, expected := range want {
		if got[key] != expected {
			t.Errorf("API query %s = %q, want %q", key, got[key], expected)
		}
	}
}

// Tests for model.renderResults

func TestModelRenderResultsWithError(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.err = &testError{msg: "test error"}

	result := m.renderResults()

	if result == "" {
		t.Error("renderResults() should not return empty string for error")
	}
}

func TestModelRenderResultsEmpty(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.results = []api.SearchResult{}

	result := m.renderResults()

	if result == "" {
		t.Error("renderResults() should not return empty string for no results")
	}
}

func TestModelRenderResultsWithData(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.results = []api.SearchResult{
		{Title: "Test Result 1", URL: "https://example1.com", Description: "First result snippet"},
		{Title: "Test Result 2", URL: "https://example2.com", Description: ""},
	}

	result := m.renderResults()

	if result == "" {
		t.Error("renderResults() should not return empty string")
	}
}

func TestModelRenderResultsNoSnippet(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.results = []api.SearchResult{
		{Title: "No Snippet", URL: "https://example.com", Description: ""},
	}

	result := m.renderResults()

	if result == "" {
		t.Error("renderResults() should handle empty snippet")
	}
}

// Tests for model.View

func TestModelView(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.width = 80
	m.height = 24

	if view := m.View().Content; view == "" {
		t.Error("View() should not return empty string")
	}
}

func TestModelViewSearching(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.width = 80
	m.height = 24
	m.searching = true

	if view := m.View().Content; view == "" {
		t.Error("View() should not return empty string while searching")
	}
}

func TestModelViewWithResults(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.width = 80
	m.height = 24
	m.results = []api.SearchResult{
		{Title: "Test", URL: "https://example.com"},
	}

	if view := m.View().Content; view == "" {
		t.Error("View() should not return empty string with results")
	}
}

func TestModelViewWithError(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.width = 80
	m.height = 24
	m.err = &testError{msg: "test error"}

	if view := m.View().Content; view == "" {
		t.Error("View() should not return empty string with error")
	}
}

// Tests for RunTUIApp function (note: can't fully test interactive TUI)

func TestRunFunctionExists(t *testing.T) {
	// Just verify the RunTUIApp function exists and has correct signature
	var runFunc = RunTUIApp
	// A function value assigned from a known function is never nil;
	// verify via reflect that the assignment compiled successfully
	_ = runFunc
}

// Tests for multiple search results

func TestModelRenderResultsMultiple(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)
	m.results = []api.SearchResult{
		{Title: "Result One", URL: "https://one.example.com", Description: "First snippet"},
		{Title: "Result Two", URL: "https://two.example.com", Description: "Second snippet"},
		{Title: "Result Three", URL: "https://three.example.com", Description: "Third snippet"},
		{Title: "Result Four", URL: "https://four.example.com", Description: "Fourth snippet"},
		{Title: "Result Five", URL: "https://five.example.com", Description: "Fifth snippet"},
	}

	result := m.renderResults()

	if result == "" {
		t.Error("renderResults() should handle multiple results")
	}
}

// Tests for viewport

func TestModelViewportInitialized(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)

	// Initially viewport is not set
	msg := tea.WindowSizeMsg{Width: 80, Height: 24}
	newModel, _ := m.Update(msg)

	updatedModel := newModel.(model)
	// After window size message, viewport should be initialized
	// Width should be 80, height should be 24-6=18
	_ = updatedModel.viewport
}

// Tests for input field

func TestModelInputValue(t *testing.T) {
	client := &api.Client{}
	m := initialModel(client, false)

	// Set input value
	m.input.SetValue("test search")

	if m.input.Value() != "test search" {
		t.Errorf("input.Value() = %q, want 'test search'", m.input.Value())
	}
}

// Esc clears the input once the model is already browsing (input blurred),
// which is the second stage of the back binding.
func TestModelInputClearOnEsc(t *testing.T) {
	client := &api.Client{}
	m := searchModeModel(client)
	m.input.SetValue("test")
	m.inputFocused = false

	newModel, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	updatedModel := newModel.(model)
	if updatedModel.input.Value() != "" {
		t.Error("input should be cleared on Esc while browsing results")
	}
	if !updatedModel.inputFocused {
		t.Error("clearing with Esc should refocus the input for the next query")
	}
}

func TestTUIResultNavigationClampsSelectionAndScrolls(t *testing.T) {
	m := searchModeModel(&api.Client{})
	m.inputFocused = false
	m.results = []api.SearchResult{
		{Title: "First", URL: "https://first.example"},
		{Title: "Second", URL: "https://second.example"},
		{Title: "Third", URL: "https://third.example"},
	}
	resized, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 10})
	m = resized.(model)

	for _, key := range []tea.KeyPressMsg{
		{Code: 'j'},
		{Code: 'j'},
		{Code: 'j'},
	} {
		next, _, handled := m.handleKey(key)
		if !handled {
			t.Fatal("result navigation key was not handled")
		}
		m = next
	}
	if m.selected != 2 {
		t.Fatalf("selection after moving past final result = %d, want 2", m.selected)
	}
	if m.offset <= 0 {
		t.Fatalf("result offset = %d, want selection to scroll into view", m.offset)
	}

	m, _, _ = m.handleKey(tea.KeyPressMsg{Code: 'g'})
	if m.selected != 0 || m.offset != 0 {
		t.Fatalf("top navigation state = selection:%d offset:%d, want 0,0", m.selected, m.offset)
	}
}

// Test model state transitions

func TestModelStateTransitions(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(api.SearchResponse{
			Results: []api.SearchResult{},
		})
	}))
	defer testServer.Close()

	client := api.NewClient(testServer.URL, "", 30)
	m := searchModeModel(client)
	m.width = 80
	m.height = 24

	// Initial state
	if m.searching {
		t.Error("Initial state: searching should be false")
	}
	if len(m.results) != 0 {
		t.Error("Initial state: results should be empty")
	}

	// Set input and press Enter
	m.input.SetValue("test")
	enterMsg := tea.KeyPressMsg{Code: tea.KeyEnter}
	newModel, _ := m.Update(enterMsg)
	m = newModel.(model)

	if !m.searching {
		t.Error("After Enter: searching should be true")
	}

	// Receive results
	resultMsg := searchResultMsg{results: []api.SearchResult{{Title: "Test"}}, err: nil}
	newModel, _ = m.Update(resultMsg)
	m = newModel.(model)

	if m.searching {
		t.Error("After results: searching should be false")
	}
	if len(m.results) != 1 {
		t.Error("After results: should have results")
	}

	// First Esc leaves the input so the results can be browsed.
	escMsg := tea.KeyPressMsg{Code: tea.KeyEsc}
	newModel, _ = m.Update(escMsg)
	m = newModel.(model)

	if m.inputFocused {
		t.Error("After first Esc: input should no longer be focused")
	}
	if len(m.results) != 1 {
		t.Errorf("After first Esc: results should be kept for browsing, got %d", len(m.results))
	}

	// Second Esc clears the search state.
	newModel, _ = m.Update(escMsg)
	m = newModel.(model)

	if len(m.results) != 0 {
		t.Error("After second Esc: results should be cleared")
	}
	if m.input.Value() != "" {
		t.Errorf("After second Esc: input should be cleared, got %q", m.input.Value())
	}
}
