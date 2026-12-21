package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/common/prefsync"
	"github.com/apimgr/scourli/src/config"
)

func TestAccentThemeColorsMeetContrastThreshold(t *testing.T) {
	dark, light, ok := accentThemeColors("#8250df")
	if !ok {
		t.Fatal("valid accent color was rejected")
	}
	for _, color := range []struct {
		name                                  string
		value                                 string
		backgroundR, backgroundG, backgroundB float64
	}{
		{name: "dark", value: dark, backgroundR: 40.0 / 255, backgroundG: 42.0 / 255, backgroundB: 54.0 / 255},
		{name: "light", value: light, backgroundR: 1, backgroundG: 1, backgroundB: 1},
	} {
		t.Run(color.name, func(t *testing.T) {
			rgb, err := strconv.ParseUint(strings.TrimPrefix(color.value, "#"), 16, 24)
			if err != nil {
				t.Fatal(err)
			}
			r, g, b := float64(rgb>>16)/255, float64((rgb>>8)&0xff)/255, float64(rgb&0xff)/255
			if contrastRatio(r, g, b, color.backgroundR, color.backgroundG, color.backgroundB) < 4.5 {
				t.Fatalf("accent %s contrast is below 4.5:1", color.value)
			}
		})
	}
}

func TestRuntimeStylesheetHandler(t *testing.T) {
	server := &Server{}
	server.config = &config.ServerConfig{}
	server.config.Web.UI.Accent = "#8250df"
	server.config.Server.Notifications.WebUI.Duration = 3
	server.config.Server.Notifications.WebUI.WarningDuration = 5
	response := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/static/css/runtime.css", nil)
	server.handleRuntimeCSS(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "@layer tokens") || !strings.Contains(response.Body.String(), "html.theme-light") || !strings.Contains(response.Body.String(), "theme-auto") {
		t.Fatalf("runtime stylesheet response = %d %q", response.Code, response.Body.String())
	}
	if response.Header().Get("ETag") == "" {
		t.Fatal("runtime stylesheet is missing its ETag")
	}
	request.Header.Set("If-None-Match", response.Header().Get("ETag"))
	response = httptest.NewRecorder()
	server.handleRuntimeCSS(response, request)
	if response.Code != http.StatusNotModified {
		t.Fatalf("conditional runtime stylesheet status = %d, want 304", response.Code)
	}
	server.config.Web.UI.Accent = ""
	response = httptest.NewRecorder()
	server.handleRuntimeCSS(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("default runtime stylesheet status = %d, want 404", response.Code)
	}
}

func TestGeneratedThemeStylesheetsUseVersionedETags(t *testing.T) {
	for _, test := range []struct {
		name    string
		page    string
		handler func(*Server, http.ResponseWriter, *http.Request)
	}{
		{name: "swagger", page: "swagger", handler: (*Server).handleSwaggerThemeCSS},
		{name: "graphql", page: "graphql", handler: (*Server).handleGraphQLThemeCSS},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := &Server{}
			request := httptest.NewRequest(http.MethodGet, "/static/css/"+test.name+"-theme.css", nil)
			request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
			response := httptest.NewRecorder()
			test.handler(server, response, request)
			version := generatedThemeCSSVersion(test.page, "light")
			if response.Code != http.StatusOK || response.Header().Get("ETag") != `"`+version+`"` {
				t.Fatalf("theme response = %d ETag %q, want version %q", response.Code, response.Header().Get("ETag"), version)
			}
			request.Header.Set("If-None-Match", response.Header().Get("ETag"))
			response = httptest.NewRecorder()
			test.handler(server, response, request)
			if response.Code != http.StatusNotModified {
				t.Fatalf("conditional theme response = %d, want 304", response.Code)
			}
		})
	}
}

func TestCustomCSSPreferenceValidationAndStylesheet(t *testing.T) {
	for _, test := range []struct {
		value string
		valid bool
	}{
		{value: ".x{color:red}", valid: true},
		{value: strings.Repeat("a", 64), valid: true},
		{value: strings.Repeat("a", 65), valid: false},
		{value: ".x{background:url(x)}", valid: false},
		{value: "@import", valid: false},
		{value: "", valid: false},
	} {
		if got := prefsync.ValidCustomCSS(test.value); got != test.valid {
			t.Errorf("ValidCustomCSS(%q) = %t, want %t", test.value, got, test.valid)
		}
	}

	server := &Server{}
	request := httptest.NewRequest("GET", "/static/css/custom.css", nil)
	request.AddCookie(&http.Cookie{Name: "search_pref_custom_css", Value: ".x{color:red}"})
	response := httptest.NewRecorder()
	server.handleCustomCSS(response, request)
	if response.Code != 200 || response.Body.String() != ".x{color:red}" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("custom stylesheet response = %d %q headers=%v", response.Code, response.Body.String(), response.Header())
	}
}
