package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/model"
	xhtml "golang.org/x/net/html"
)

func TestSearchResultsRenderRelatedSuggestionsFromServerData(t *testing.T) {
	server := newTestServer(t)
	results := model.NewSearchResults("cats", model.CategoryGeneral)
	request := newHTMLPageRequest(http.MethodGet, "/search?q=cats", nil)
	suggestions := make(chan []string, 1)
	suggestions <- []string{"dogs & cats"}
	request = request.WithContext(context.WithValue(request.Context(), relatedSearchSuggestionsContextKey{}, (<-chan []string)(suggestions)))
	data := server.buildSearchPageData(httptest.NewRecorder(), request, "cats", results, "general", nil)
	if len(data.RelatedSearches) != 1 || data.RelatedSearches[0] != "dogs & cats" {
		t.Fatalf("related suggestions = %#v, want server-provided suggestion", data.RelatedSearches)
	}

	var rendered strings.Builder
	if err := server.renderer.RenderContext(request.Context(), &rendered, "search", data); err != nil {
		t.Fatalf("render search page: %v", err)
	}
	document, err := xhtml.Parse(strings.NewReader(rendered.String()))
	if err != nil {
		t.Fatalf("parse search page: %v", err)
	}
	section := findHTMLClassNode(document, "related-searches")
	if section == nil {
		t.Fatalf("search page is missing server-rendered related searches (label=%t, suggestion=%t)", strings.Contains(rendered.String(), "Related searches"), strings.Contains(rendered.String(), "dogs"))
	}
	link := findHTMLNode(section, "a", "class", "hub-link related-item")
	if link == nil || !strings.Contains(htmlNodeAttributeValue(link, "href"), "q=dogs+%26+cats") {
		t.Fatalf("related search link = %#v, want a query-encoded server-rendered link", link)
	}
}

func TestNoJSSearchRendersRelatedSuggestionsFromServerData(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	request := newHTMLPageRequest(http.MethodGet, "/search?q=cats", nil)
	server.renderNoJSSearch(response, request, &SearchPageData{
		PageData:        PageData{Lang: "en"},
		Query:           "cats",
		Category:        "general",
		Results:         []model.SearchResult{},
		RelatedSearches: []string{"dogs & cats"},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("render no-JavaScript search page: status = %d", response.Code)
	}
	document, err := xhtml.Parse(response.Body)
	if err != nil {
		t.Fatalf("parse no-JavaScript search page: %v", err)
	}
	section := findHTMLClassNode(document, "related-searches")
	if section == nil {
		t.Fatal("no-JavaScript search page is missing related searches")
	}
	link := findHTMLNode(section, "a", "class", "hub-link related-item")
	if link == nil || !strings.Contains(htmlNodeAttributeValue(link, "href"), "q=dogs+%26+cats") {
		t.Fatalf("no-JavaScript related search link = %#v, want a query-encoded link", link)
	}
}

func TestSearchResultsDoNotWaitPastRelatedSuggestionDeadline(t *testing.T) {
	server := newTestServer(t)
	results := model.NewSearchResults("cats", model.CategoryGeneral)
	request := newHTMLPageRequest(http.MethodGet, "/search?q=cats", nil)
	suggestions := make(chan []string)
	request = request.WithContext(context.WithValue(request.Context(), relatedSearchSuggestionsContextKey{}, (<-chan []string)(suggestions)))
	started := time.Now()
	server.buildSearchPageData(httptest.NewRecorder(), request, "cats", results, "general", nil)
	if elapsed := time.Since(started); elapsed > 750*time.Millisecond {
		t.Fatalf("search page waited %s for related suggestions, want at most 750ms", elapsed)
	}
}

func TestSearchResultsExposeEditableSearchToolbar(t *testing.T) {
	server := newTestServer(t)
	results := model.NewSearchResults("cats & dogs", model.CategoryGeneral)
	results.PerPage = 10
	request := newHTMLPageRequest(http.MethodGet, "/search?q=cats+%26+dogs&page=3&lang=en&engines=alpha&engines=beta", nil)
	response := httptest.NewRecorder()
	server.renderSearchResultsWithInstant(response, request, "cats & dogs", results, "general", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("render search results: status = %d", response.Code)
	}

	body := response.Body.String()
	document, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse search results: %v", err)
	}
	toolbar := findHTMLClassNode(document, "search-results-toolbar")
	if toolbar == nil {
		t.Fatal("search results are missing the query-editing toolbar")
	}
	form := findHTMLNode(toolbar, "form", "action", "/search")
	if form == nil {
		t.Fatal("search results toolbar is missing a same-origin search form")
	}
	if method := htmlNodeAttributeValue(form, "method"); method != "GET" {
		t.Errorf("results search form method = %q, want GET", method)
	}
	if role := htmlNodeAttributeValue(form, "role"); role != "search" {
		t.Errorf("results search form role = %q, want search", role)
	}
	query := findHTMLNode(form, "input", "name", "q")
	if query == nil {
		t.Fatal("results search form is missing its query input")
	}
	if htmlNodeAttributeValue(query, "type") != "search" {
		t.Errorf("query input type = %q, want search", htmlNodeAttributeValue(query, "type"))
	}
	if value := htmlNodeAttributeValue(query, "value"); value != "cats & dogs" {
		t.Errorf("query input value = %q, want prior query", value)
	}
	if got := countHTMLNodesByAttribute(document, "form", "action", "/search"); got != 1 {
		t.Errorf("search results render %d /search forms, want one combined GET filter form", got)
	}
	categoryGroup := findHTMLNode(form, "fieldset", "role", "radiogroup")
	if categoryGroup == nil {
		t.Fatal("search results form is missing its category radio group")
	}
	if got := countHTMLNodesByAttribute(categoryGroup, "input", "name", "category"); got != 10 {
		t.Errorf("search results category group has %d radios, want 10", got)
	}
	selectedCategory := findHTMLNode(categoryGroup, "input", "value", "general")
	if selectedCategory == nil || !hasHTMLAttribute(selectedCategory, "checked", "") {
		t.Error("search results category group must select the current category")
	}
	if findHTMLClassNode(document, "search-categories") != nil || findHTMLClassNode(document, "category-link") != nil {
		t.Error("search results still render the obsolete category-link block")
	}
	if findHTMLClassNode(form, "filter-bar") == nil {
		t.Error("search results category radios are outside the filter bar")
	}
	if findHTMLClassNode(toolbar, "create-alert-link") == nil {
		t.Error("search results toolbar is missing the create-alert action")
	}
	for _, filter := range []string{`name="lang" value="en"`, `name="engines" value="alpha"`, `name="engines" value="beta"`} {
		if !strings.Contains(body, filter) {
			t.Errorf("results search form did not preserve active filter %q", filter)
		}
	}
	if strings.Contains(response.Body.String(), `name="page" value="3"`) {
		t.Error("new query form retained the previous page number")
	}
}

func TestNoJSSearchCategoriesShareGETForm(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	request := newHTMLPageRequest(http.MethodGet, "/search?q=cats&category=images", nil)
	server.renderNoJSSearch(response, request, &SearchPageData{
		PageData:     PageData{Lang: "en", PrefsQuery: "lang=fr"},
		Query:        "cats",
		Category:     "images",
		PerPage:      10,
		SafeSearch:   2,
		FilterFields: []SearchFilterField{{Name: "lang", Value: "fr"}, {Name: "engines", Value: "alpha"}},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("render no-JavaScript search page: status = %d", response.Code)
	}
	document, err := xhtml.Parse(strings.NewReader(response.Body.String()))
	if err != nil {
		t.Fatalf("parse no-JavaScript search page: %v", err)
	}
	form := findHTMLNode(document, "form", "action", "/search")
	if form == nil || htmlNodeAttributeValue(form, "method") != "GET" {
		t.Fatal("no-JavaScript search page is missing its GET search form")
	}
	if got := countHTMLNodesByAttribute(document, "form", "action", "/search"); got != 1 {
		t.Errorf("no-JavaScript search page renders %d /search forms, want one combined filter form", got)
	}
	categoryGroup := findHTMLNode(form, "fieldset", "role", "radiogroup")
	if categoryGroup == nil {
		t.Fatal("no-JavaScript search page is missing its category radio group")
	}
	if got := countHTMLNodesByAttribute(categoryGroup, "input", "name", "category"); got != 10 {
		t.Errorf("no-JavaScript search page has %d category radios, want 10", got)
	}
	selectedCategory := findHTMLNode(categoryGroup, "input", "value", "images")
	if selectedCategory == nil || !hasHTMLAttribute(selectedCategory, "checked", "") {
		t.Error("no-JavaScript search page must select the current category")
	}
	for _, filter := range []string{`name="per_page" value="10"`, `name="safe_search" value="2"`, `name="lang" value="fr"`, `name="engines" value="alpha"`, `name="prefs" value="lang=fr"`} {
		if !strings.Contains(response.Body.String(), filter) {
			t.Errorf("no-JavaScript GET form did not preserve filter %q", filter)
		}
	}
	if findHTMLNode(document, "nav", "aria-label", "Search categories") != nil {
		t.Error("no-JavaScript search page still renders an external category navigation block")
	}
}

func TestHomepageAdvancedSearchIsOutsidePrimarySearchRow(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.setupRoutes().ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("render homepage: status = %d", response.Code)
	}

	document, err := xhtml.Parse(response.Body)
	if err != nil {
		t.Fatalf("parse homepage: %v", err)
	}
	if got := countHTMLNodesByAttribute(document, "form", "action", "/search"); got != 1 {
		t.Errorf("homepage renders %d search forms, want exactly one coherent GET form", got)
	}
	if findHTMLNode(document, "dialog", "id", "advancedSearchModal") != nil {
		t.Error("homepage renders the obsolete separate advanced-search form")
	}
	form := findHTMLClassNode(document, "home-search")
	if form == nil {
		t.Fatal("homepage is missing its search form")
	}
	if !hasClass(htmlNodeAttributeValue(form, "class"), "search-form--lead") {
		t.Error("homepage search form is missing the constrained lead variant")
	}
	if got := countDescendants(form, "form"); got != 1 {
		t.Errorf("homepage search form subtree contains %d forms, want only its root form", got)
	}
	if findHTMLClassNode(form, "category-tabs") == nil {
		t.Fatal("homepage search form is missing its category tabs")
	}
	for _, name := range []string{"q", "category", "as_allwords", "as_exactphrase", "as_anywords", "as_nonewords", "as_site", "as_filetype", "as_time", "as_lang", "as_region"} {
		if findHTMLNode(form, "input", "name", name) == nil && findHTMLNode(form, "select", "name", name) == nil {
			t.Errorf("homepage GET form is missing filter %q", name)
		}
	}
	searchBox := findHTMLClassNode(form, "search-box")
	if searchBox == nil {
		t.Fatal("homepage search form is missing its search box")
	}
	primaryRow := findHTMLClassNode(searchBox, "search-form-row")
	if primaryRow == nil {
		t.Fatal("homepage search box is missing its primary search row")
	}
	advanced := findHTMLClassNode(searchBox, "advanced-search-trigger")
	if advanced == nil {
		t.Fatal("homepage search box is missing the advanced-search control")
	}
	if advanced.Parent == primaryRow {
		t.Error("advanced-search control is squeezed into the query and submit row")
	}
	submit := findHTMLNode(primaryRow, "button", "type", "submit")
	if submit == nil {
		t.Error("primary search row is missing its submit button")
	} else if label := htmlNodeAttributeValue(submit, "aria-label"); label == "" || htmlNodeAttributeValue(submit, "title") != label {
		t.Error("primary search icon must have matching aria-label and title")
	}
	if label := htmlNodeAttributeValue(advanced, "aria-label"); label == "" || htmlNodeAttributeValue(advanced, "title") != label {
		t.Error("advanced-search icon must have matching aria-label and title")
	}
	advancedPanel := findHTMLClassNode(form, "advanced-search-fallback")
	if advancedPanel == nil {
		t.Fatal("homepage is missing the advanced-search panel")
	}
	advancedSubmit := findHTMLNode(advancedPanel, "button", "type", "submit")
	if advancedSubmit == nil || !nodeHasAttribute(advancedSubmit, "formnovalidate") {
		t.Error("advanced search submit must allow an empty primary query")
	}
}

func TestNoJSSearchFormsRenderInstantAnswerCompletions(t *testing.T) {
	server := newTestServer(t)
	server.Handler()
	csrfToken := setNoJSTestCSRFSecret(t, server)
	completions := []string{"#calculator", "#weather"}

	homeResponse := httptest.NewRecorder()
	server.renderNoJSHome(homeResponse, httptest.NewRequest(http.MethodGet, "/", nil), &PageData{
		Lang:                     "en",
		CSRFToken:                csrfToken,
		InstantAnswerCompletions: completions,
		Homepage:                 api.HomepageResponse{Title: "Scourli", Description: "Search"},
	})
	searchResponse := httptest.NewRecorder()
	server.renderNoJSSearch(searchResponse, httptest.NewRequest(http.MethodGet, "/search?q=fixture", nil), &SearchPageData{
		PageData: PageData{Lang: "en", CSRFToken: csrfToken, InstantAnswerCompletions: completions},
		Query:    "fixture",
		Category: "general",
		Results:  []model.SearchResult{},
	})

	for name, body := range map[string]string{
		"homepage":       homeResponse.Body.String(),
		"search results": searchResponse.Body.String(),
	} {
		if !strings.Contains(body, `list="nojs-search-suggestions"`) {
			t.Errorf("%s form is missing its server-rendered suggestions list", name)
		}
		for _, completion := range completions {
			if !strings.Contains(body, `value="`+completion+`"`) {
				t.Errorf("%s form is missing instant-answer completion %q", name, completion)
			}
		}
	}
}
