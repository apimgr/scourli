package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/go-chi/chi/v5"
)

func TestHomepageRouteReturnsCanonicalDefaults(t *testing.T) {
	handler := newTestHandler()
	router := chi.NewRouter()
	handler.RegisterRoutes(router)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/homepage", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	var payload struct {
		OK   bool            `json:"ok"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !payload.OK {
		t.Fatal("response is not successful")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload.Data, &fields); err != nil {
		t.Fatalf("decode homepage data: %v", err)
	}
	if len(fields) != 7 {
		t.Fatalf("homepage data fields = %v, want exactly title, description, badge, lead_component, actions, stats, sections", fields)
	}
	var homepage HomepageResponse
	if err := json.Unmarshal(payload.Data, &homepage); err != nil {
		t.Fatalf("decode homepage: %v", err)
	}
	if homepage.Title != "Search" || homepage.Description != "Search the web privately with scourli." || homepage.Badge != nil || homepage.LeadComponent == nil || *homepage.LeadComponent != "Search form and suggestions" || homepage.Actions == nil || len(homepage.Actions) != 0 || len(homepage.Stats) != 0 || len(homepage.Sections) != 2 {
		t.Fatalf("homepage defaults = %#v, want localized copy, search lead, empty optional arrays, and declared sections", homepage)
	}
	if homepage.Sections[0].ID != "history" || homepage.Sections[0].Component != "Search history" || homepage.Sections[0].Items != nil {
		t.Fatalf("homepage history component = %#v", homepage.Sections[0])
	}
}

func TestHomepageRouteUsesRequestLocale(t *testing.T) {
	handler := newTestHandler()
	router := chi.NewRouter()
	handler.RegisterRoutes(router)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/homepage", nil)
	request.Header.Set("Accept-Language", "fr")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var payload struct {
		Data HomepageResponse `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode localized homepage: %v", err)
	}
	if payload.Data.Title != "Rechercher" || payload.Data.Description != "Recherchez le Web en privé avec scourli." {
		t.Fatalf("localized homepage = %#v", payload.Data)
	}
}

func TestLocalizedHomepageHasCompleteTranslations(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatalf("load locale catalog: %v", err)
	}
	for _, language := range manager.SupportedLanguageCodes() {
		homepage := LocalizedHomepage(manager, language, "scourli")
		wantTitle := manager.T(language, "homepage.sections.search.title")
		if homepage.Title != wantTitle {
			t.Errorf("%s homepage title = %q, want localized search title %q", language, homepage.Title, wantTitle)
		}
		if strings.Contains(homepage.Description, "{") || strings.Contains(homepage.Description, "}") {
			t.Errorf("%s homepage description has an unresolved placeholder: %q", language, homepage.Description)
		}
		if homepage.Description == "homepage.description" || homepage.Sections == nil || homepage.Actions == nil {
			t.Errorf("%s homepage data is incomplete: %#v", language, homepage)
		}
		for _, section := range homepage.Sections {
			if section.Title == "homepage.sections."+section.ID+".title" || section.Description == "homepage.sections."+section.ID+".description" {
				t.Errorf("%s homepage section translation is missing: %#v", language, section)
			}
		}
	}
}

func TestValidateHomepageSectionIDsAndURLs(t *testing.T) {
	tests := []struct {
		name     string
		sections []HomepageSection
		wantErr  bool
	}{
		{name: "valid local and HTTPS URLs", sections: []HomepageSection{{ID: "getting-started", Title: "Start", Items: []HomepageItem{{ID: "local", Label: "Local", URL: "/docs"}, {ID: "remote", Label: "Remote", URL: "https://example.org/docs"}}}}},
		{name: "duplicate IDs", sections: []HomepageSection{{ID: "links", Items: []HomepageItem{}}, {ID: "links", Items: []HomepageItem{}}}, wantErr: true},
		{name: "invalid ID", sections: []HomepageSection{{ID: "Bad ID", Items: []HomepageItem{}}}, wantErr: true},
		{name: "invalid item ID", sections: []HomepageSection{{ID: "links", Items: []HomepageItem{{ID: "Bad ID", Label: "Bad", URL: "/docs"}}}}, wantErr: true},
		{name: "duplicate item IDs", sections: []HomepageSection{{ID: "links", Items: []HomepageItem{{ID: "same", Label: "One", URL: "/one"}, {ID: "same", Label: "Two", URL: "/two"}}}}, wantErr: true},
		{name: "protocol relative URL", sections: []HomepageSection{{ID: "links", Items: []HomepageItem{{ID: "bad", Label: "Bad", URL: "//example.org"}}}}, wantErr: true},
		{name: "non HTTPS URL", sections: []HomepageSection{{ID: "links", Items: []HomepageItem{{ID: "bad", Label: "Bad", URL: "http://example.org"}}}}, wantErr: true},
		{name: "HTTPS URL with credentials", sections: []HomepageSection{{ID: "links", Items: []HomepageItem{{ID: "bad", Label: "Bad", URL: "https://user@example.org"}}}}, wantErr: true},
		{name: "valid component", sections: []HomepageSection{{ID: "search", Title: "Search", Component: "Search form and suggestions"}}},
		{name: "component and items", sections: []HomepageSection{{ID: "search", Component: "Search form and suggestions", Items: []HomepageItem{{ID: "local", Label: "Local", URL: "/docs"}}}}, wantErr: true},
		{name: "unknown component", sections: []HomepageSection{{ID: "search", Component: "Unknown component"}}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			homepage := HomepageResponse{Title: "Search", Actions: []HomepageAction{}, Sections: test.sections}
			homepage.Stats = []HomepageStat{}
			err := ValidateHomepage(homepage)
			if (err != nil) != test.wantErr {
				t.Fatalf("ValidateHomepage() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestValidateHomepageActions(t *testing.T) {
	tests := []struct {
		name    string
		actions []HomepageAction
		wantErr bool
	}{
		{name: "empty actions", actions: []HomepageAction{}},
		{name: "two actions with primary first", actions: []HomepageAction{{ID: "search", Label: "Search", URL: "/search", Primary: true}, {ID: "about", Label: "About", URL: "/server/about"}}},
		{name: "primary after first", actions: []HomepageAction{{ID: "search", Label: "Search", URL: "/search"}, {ID: "about", Label: "About", URL: "/server/about", Primary: true}}, wantErr: true},
		{name: "too many", actions: []HomepageAction{{ID: "one", Label: "One", URL: "/one"}, {ID: "two", Label: "Two", URL: "/two"}, {ID: "three", Label: "Three", URL: "/three"}}, wantErr: true},
		{name: "duplicate ids", actions: []HomepageAction{{ID: "same", Label: "One", URL: "/one"}, {ID: "same", Label: "Two", URL: "/two"}}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateHomepage(HomepageResponse{Title: "Search", Actions: test.actions, Stats: []HomepageStat{}, Sections: []HomepageSection{}})
			if (err != nil) != test.wantErr {
				t.Fatalf("ValidateHomepage() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}
