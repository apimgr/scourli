package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/widget"
	xhtml "golang.org/x/net/html"
)

func postWidgetOrder(t *testing.T, values url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/server/preferences/widgets", strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	newTestServer(t).handleWidgetOrderSave(response, request)
	return response
}

func widgetCookieFromResponse(response *httptest.ResponseRecorder) *http.Cookie {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == widgetCookieName {
			return cookie
		}
	}
	return nil
}

func TestHandleWidgetOrderSaveMovesAdjacentEnabledWidgetAndRedirects(t *testing.T) {
	tests := []struct {
		name      string
		widget    string
		direction string
		want      string
	}{
		{name: "up", widget: "weather", direction: "up", want: "clock,weather,calculator,notes"},
		{name: "down", widget: "calculator", direction: "down", want: "clock,weather,calculator,notes"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := postWidgetOrder(t, url.Values{
				"widget":    {test.widget},
				"direction": {test.direction},
			}, &http.Cookie{Name: widgetCookieName, Value: "clock,calculator,weather,notes"}, &http.Cookie{
				Name: "cookie_consent", Value: url.PathEscape(`{"essential":true,"preferences":true,"analytics":false,"timestamp":1704067200}`),
			})
			if response.Code != http.StatusSeeOther {
				t.Fatalf("widget-order status = %d, want PRG status %d; body: %s", response.Code, http.StatusSeeOther, response.Body.String())
			}
			if response.Header().Get("Location") == "" {
				t.Fatal("widget-order response is missing its PRG Location")
			}
			cookie := widgetCookieFromResponse(response)
			if cookie == nil {
				t.Fatal("widget-order response did not persist the reordered selection")
			}
			if cookie.Value != test.want {
				t.Errorf("widget cookie = %q, want adjacent reorder %q", cookie.Value, test.want)
			}
		})
	}
}

func TestHandleWidgetOrderSaveIgnoresBoundaryAndInvalidMoves(t *testing.T) {
	initial := "clock,calculator,weather,notes"
	tests := []struct {
		name      string
		widget    string
		direction string
	}{
		{name: "first widget up", widget: "clock", direction: "up"},
		{name: "last widget down", widget: "notes", direction: "down"},
		{name: "unknown widget", widget: "unknown", direction: "up"},
		{name: "unknown direction", widget: "weather", direction: "sideways"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := postWidgetOrder(t, url.Values{
				"widget":    {test.widget},
				"direction": {test.direction},
			}, &http.Cookie{Name: widgetCookieName, Value: initial}, &http.Cookie{
				Name: "cookie_consent", Value: url.PathEscape(`{"essential":true,"preferences":true,"analytics":false,"timestamp":1704067200}`),
			})
			if cookie := widgetCookieFromResponse(response); cookie != nil && cookie.Value != initial {
				t.Errorf("invalid move changed widget order to %q, want %q", cookie.Value, initial)
			}
		})
	}
}

func TestHandleWidgetOrderSaveDoesNotPersistWithoutPreferenceConsent(t *testing.T) {
	response := postWidgetOrder(t, url.Values{
		"widget":    {"weather"},
		"direction": {"up"},
	}, &http.Cookie{Name: widgetCookieName, Value: "clock,calculator,weather,notes"}, &http.Cookie{
		Name: "cookie_consent", Value: url.PathEscape(`{"essential":true,"preferences":false,"analytics":true,"timestamp":1704067200}`),
	})
	if response.Code != http.StatusSeeOther {
		t.Fatalf("widget-order status = %d, want PRG status %d; body: %s", response.Code, http.StatusSeeOther, response.Body.String())
	}
	if cookie := widgetCookieFromResponse(response); cookie != nil {
		t.Errorf("widget-order persisted cookie without preference consent: %#v", cookie)
	}
}

func TestWidgetNameHelperReturnsHumanEnglishLabels(t *testing.T) {
	server := newTestServer(t)
	if server.renderer == nil || server.renderer.i18nManager == nil {
		t.Fatal("test server does not have the real embedded English i18n catalog")
	}
	functions := server.renderer.newFuncMap(server.renderer.languageFuncMap("en"))
	widgetName, ok := functions["widgetName"].(func(string) string)
	if !ok {
		t.Fatal("template widgetName helper is unavailable")
	}

	for widgetType := range knownWidgetTypes {
		label := strings.TrimSpace(widgetName(widgetType))
		if label == "" {
			t.Errorf("widgetName(%q) returned an empty label", widgetType)
			continue
		}
		if label == widgetType || label == widgetI18nKey(widgetType) || strings.Contains(label, "widget_name_") || strings.ContainsAny(label, "_.") {
			t.Errorf("widgetName(%q) returned a key or identifier instead of a human label: %q", widgetType, label)
		}
	}
}

func TestHomepageWidgetPanelsUseNativeDetailsAndTwoReorderForms(t *testing.T) {
	server := newTestServer(t)
	widgetTypes := make([]string, 0, len(knownWidgetTypes))
	for widgetType := range knownWidgetTypes {
		widgetTypes = append(widgetTypes, widgetType)
	}
	sort.Strings(widgetTypes)
	request := newHTMLPageRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: widgetCookieName, Value: strings.Join(widgetTypes, ",")})
	response := httptest.NewRecorder()
	server.handleHome(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("homepage status = %d, want %d; body: %s", response.Code, http.StatusOK, response.Body.String())
	}

	document, err := xhtml.Parse(response.Body)
	if err != nil {
		t.Fatalf("parse homepage: %v", err)
	}
	panels := widgetOrderTestElements(document, func(node *xhtml.Node) bool {
		return node.Type == xhtml.ElementNode && node.Data == "details" && widgetOrderTestHasClass(node, "widget")
	})
	if len(panels) != len(widgetTypes) {
		t.Fatalf("homepage rendered %d native widget panels, want %d", len(panels), len(widgetTypes))
	}
	for index, panel := range panels {
		widgetType := htmlNodeAttributeValue(panel, "data-widget")
		if widgetType != widgetTypes[index] {
			t.Errorf("panel %d data-widget = %q, want %q", index, widgetType, widgetTypes[index])
		}
		summaries := widgetOrderTestElements(panel, func(node *xhtml.Node) bool {
			return node.Type == xhtml.ElementNode && node.Data == "summary"
		})
		if len(summaries) != 1 {
			t.Errorf("widget %q has %d summaries, want one", widgetType, len(summaries))
		} else {
			interactive := widgetOrderTestElements(summaries[0], func(node *xhtml.Node) bool {
				if node.Type != xhtml.ElementNode {
					return false
				}
				switch node.Data {
				case "a", "button", "input", "select", "textarea":
					return true
				default:
					return false
				}
			})
			if len(interactive) != 0 {
				t.Errorf("widget %q summary contains %d nested interactive controls", widgetType, len(interactive))
			}
		}
		forms := widgetOrderTestElements(panel, func(node *xhtml.Node) bool {
			return node.Type == xhtml.ElementNode && node.Data == "form" &&
				strings.HasPrefix(htmlNodeAttributeValue(node, "id"), "widget-order-")
		})
		if len(forms) != 2 {
			t.Errorf("widget %q has %d reorder forms, want separate up and down forms", widgetType, len(forms))
			continue
		}
		directions := make(map[string]bool, 2)
		for _, form := range forms {
			if method := strings.ToUpper(htmlNodeAttributeValue(form, "method")); method != http.MethodPost {
				t.Errorf("widget %q reorder form method = %q, want POST", widgetType, method)
			}
			if action := htmlNodeAttributeValue(form, "action"); !strings.HasSuffix(action, "/server/preferences/widgets") {
				t.Errorf("widget %q reorder form action = %q, want widget-order route", widgetType, action)
			}
			widgetInput := findHTMLNode(form, "input", "name", "widget")
			directionInput := findHTMLNode(form, "input", "name", "direction")
			if widgetInput == nil || htmlNodeAttributeValue(widgetInput, "value") != widgetType {
				t.Errorf("widget %q reorder form does not submit its own widget ID", widgetType)
			}
			if directionInput == nil {
				t.Errorf("widget %q reorder form is missing its direction", widgetType)
				continue
			}
			directions[htmlNodeAttributeValue(directionInput, "value")] = true
		}
		if !directions["up"] || !directions["down"] {
			t.Errorf("widget %q reorder directions = %v, want up and down", widgetType, directions)
		}
	}
}

func TestPreferencesRenderOneAccessibleSwitchPerWidget(t *testing.T) {
	server := newTestServer(t)
	widgetTypes := make([]string, 0, len(knownWidgetTypes))
	for widgetType := range knownWidgetTypes {
		widgetTypes = append(widgetTypes, widgetType)
	}
	sort.Strings(widgetTypes)
	request := newHTMLPageRequest(http.MethodGet, "/server/preferences", nil)
	request.AddCookie(&http.Cookie{Name: widgetCookieName, Value: strings.Join(widgetTypes, ",")})
	response := httptest.NewRecorder()
	server.handlePreferences(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preferences status = %d, want %d; body: %s", response.Code, http.StatusOK, response.Body.String())
	}

	document, err := xhtml.Parse(response.Body)
	if err != nil {
		t.Fatalf("parse preferences page: %v", err)
	}
	switches := widgetOrderTestElements(document, func(node *xhtml.Node) bool {
		return node.Type == xhtml.ElementNode && node.Data == "input" &&
			strings.HasPrefix(htmlNodeAttributeValue(node, "id"), "widget-") &&
			htmlNodeAttributeValue(node, "role") == "switch"
	})
	if len(switches) != len(widgetTypes) {
		t.Fatalf("preferences page rendered %d widget switches, want %d", len(switches), len(widgetTypes))
	}
	for _, widgetType := range widgetTypes {
		id := "widget-" + widgetType
		inputs := widgetOrderTestElements(document, func(node *xhtml.Node) bool {
			return node.Type == xhtml.ElementNode && node.Data == "input" && htmlNodeAttributeValue(node, "id") == id
		})
		if len(inputs) != 1 {
			t.Errorf("widget %q has %d inputs, want exactly one", widgetType, len(inputs))
			continue
		}
		if role := htmlNodeAttributeValue(inputs[0], "role"); role != "switch" {
			t.Errorf("widget %q input role = %q, want switch", widgetType, role)
		}
		if inputType := htmlNodeAttributeValue(inputs[0], "type"); inputType != "checkbox" {
			t.Errorf("widget %q input type = %q, want checkbox", widgetType, inputType)
		}
		labels := widgetOrderTestElements(document, func(node *xhtml.Node) bool {
			return node.Type == xhtml.ElementNode && node.Data == "label" && htmlNodeAttributeValue(node, "for") == id
		})
		if len(labels) != 1 {
			t.Errorf("widget %q has %d labels, want exactly one", widgetType, len(labels))
		}
	}
}

func widgetOrderTestElements(root *xhtml.Node, match func(*xhtml.Node) bool) []*xhtml.Node {
	var matches []*xhtml.Node
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if match(node) {
			matches = append(matches, node)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	return matches
}

func widgetOrderTestHasClass(node *xhtml.Node, class string) bool {
	for _, item := range strings.Fields(htmlNodeAttributeValue(node, "class")) {
		if item == class {
			return true
		}
	}
	return false
}

type homepageWidgetTestFetcher struct {
	calls int
}

func (fetcher *homepageWidgetTestFetcher) Fetch(context.Context, map[string]string) (*widget.WidgetData, error) {
	fetcher.calls++
	return &widget.WidgetData{
		Type: widget.WidgetNews,
		Data: map[string]any{"items": []any{map[string]any{"title": "Headline"}}},
	}, nil
}

func (*homepageWidgetTestFetcher) CacheDuration() time.Duration {
	return time.Minute
}

func (*homepageWidgetTestFetcher) WidgetType() widget.WidgetType {
	return widget.WidgetNews
}

func TestHomepageWidgetDataUsesNativeServerRequest(t *testing.T) {
	server := newTestServer(t)
	previousManager := server.widgetManager
	manager := widget.NewManager(nil)
	t.Cleanup(func() {
		server.widgetManager = previousManager
		manager.Close()
	})
	fetcher := &homepageWidgetTestFetcher{}
	manager.RegisterFetcher(fetcher)
	server.widgetManager = manager
	widgetCookie := &http.Cookie{Name: widgetCookieName, Value: "news,weather"}

	initialRequest := newHTMLPageRequest(http.MethodGet, "/", nil)
	initialRequest.AddCookie(widgetCookie)
	initialResponse := httptest.NewRecorder()
	server.handleHome(initialResponse, initialRequest)
	if initialResponse.Code != http.StatusOK {
		t.Fatalf("initial homepage status = %d, want %d", initialResponse.Code, http.StatusOK)
	}
	if fetcher.calls != 0 || strings.Contains(initialResponse.Body.String(), "Headline") {
		t.Fatal("initial homepage fetched or rendered widget data before a user request")
	}
	if !strings.Contains(initialResponse.Body.String(), `name="load_widget" value="news"`) {
		t.Fatal("initial homepage did not render the native widget data form")
	}
	if strings.Contains(initialResponse.Body.String(), `name="load_widget" value="weather"`) || !strings.Contains(initialResponse.Body.String(), "data-weather-controls") {
		t.Fatal("weather should retain its explicit browser geolocation controls")
	}

	loadRequest := newHTMLPageRequest(http.MethodGet, "/?load_widget=news", nil)
	loadRequest.AddCookie(widgetCookie)
	loadResponse := httptest.NewRecorder()
	server.handleHome(loadResponse, loadRequest)
	if loadResponse.Code != http.StatusOK {
		t.Fatalf("widget load status = %d, want %d", loadResponse.Code, http.StatusOK)
	}
	if fetcher.calls != 1 || !strings.Contains(loadResponse.Body.String(), "Headline") {
		t.Fatal("server did not render the requested widget data")
	}
	if !strings.Contains(loadResponse.Body.String(), `data-server-rendered="true"`) {
		t.Fatal("data-backed widget is not marked as server-rendered")
	}
}
