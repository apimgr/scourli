package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/direct"
	"github.com/apimgr/scourli/src/instant"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
	"github.com/apimgr/scourli/src/security"
	xhtml "golang.org/x/net/html"
)

func newHTMLPageRequest(method, target string, body io.Reader) *http.Request {
	request := contentNegotiationRequest(method, target, body)
	request.Header.Set("Accept", "text/html")
	return request
}

func ownerTokenRevealAuditCount(t *testing.T, server *Server) int64 {
	t.Helper()
	table := database.ServerTableName(server.dbManager.ServerDB(), "audit_log")
	var count int64
	if err := server.dbManager.ServerDB().QueryRow(context.Background(), "SELECT COUNT(*) FROM "+table+" WHERE action = ?", "token.revealed").Scan(&count); err != nil {
		t.Fatalf("count token reveal audit events: %v", err)
	}
	return count
}

func ownerTokenTouchState(t *testing.T, server *Server, token string) (sql.NullInt64, sql.NullInt64) {
	t.Helper()
	identity, err := server.ownerManager.ResolveReadOnly(context.Background(), token)
	if err != nil {
		t.Fatalf("resolve owner token without touching state: %v", err)
	}
	db := server.dbManager.ServerDB()
	tokenTable := database.ServerTableName(db, "api_tokens")
	ownersTable := database.ServerTableName(db, "owners")
	var tokenLastUsed, ownerLastSeen sql.NullInt64
	if err := db.QueryRow(context.Background(), "SELECT last_used_at FROM "+tokenTable+" WHERE id = ?", identity.TokenID).Scan(&tokenLastUsed); err != nil {
		t.Fatalf("read owner token activity: %v", err)
	}
	if err := db.QueryRow(context.Background(), "SELECT last_seen_at FROM "+ownersTable+" WHERE id = ?", identity.OwnerID).Scan(&ownerLastSeen); err != nil {
		t.Fatalf("read owner activity: %v", err)
	}
	return tokenLastUsed, ownerLastSeen
}

func TestSearchFormUsesShareableGETResults(t *testing.T) {
	s := newTestServer(t)
	router := s.setupRoutes()
	pageRequest := newHTMLPageRequest(http.MethodGet, "/", nil)
	page := httptest.NewRecorder()
	router.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want %d", page.Code, http.StatusOK)
	}
	document, err := xhtml.Parse(strings.NewReader(page.Body.String()))
	if err != nil {
		t.Fatalf("parse homepage: %v", err)
	}
	searchForms := 0
	var checkForms func(*xhtml.Node)
	checkForms = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode && node.Data == "form" && htmlNodeAttributeValue(node, "action") == "/search" {
			searchForms++
			if !strings.EqualFold(htmlNodeAttributeValue(node, "method"), http.MethodGet) {
				t.Errorf("search form %d method = %q, want GET", searchForms, htmlNodeAttributeValue(node, "method"))
			}
			if findHTMLNode(node, "input", "name", "submit_id") != nil || findHTMLNode(node, "input", "name", "csrf_token") != nil {
				t.Errorf("search form %d includes state-changing POST fields", searchForms)
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			checkForms(child)
		}
	}
	checkForms(document)
	if searchForms != 1 {
		t.Fatalf("homepage rendered %d search forms for /search, want one unified GET form", searchForms)
	}

	request := newHTMLPageRequest(http.MethodGet, "/search?category=general&q=privacy+search", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /search status = %d, want %d; body=%q", response.Code, http.StatusOK, response.Body.String())
	}
}

func TestServerPageConformance(t *testing.T) {
	s := newTestServer(t)
	previousConsent := s.config.Privacy.Consent
	s.config.Privacy.Consent.ShowPreferences = true
	t.Cleanup(func() {
		s.config.Privacy.Consent = previousConsent
	})
	previousAggregator := s.aggregator
	engineConfig := model.NewEngineConfig("page-conformance")
	engineConfig.Categories = []string{"general", "images", "videos", "news", "maps", "files", "music", "science", "it", "social"}
	capture := &queryCaptureEngine{BaseEngine: search.NewBaseEngine(engineConfig), queries: make(chan model.Query, 1)}
	s.aggregator = search.NewAggregator([]search.Engine{capture}, search.AggregatorConfig{})
	t.Cleanup(func() { s.aggregator = previousAggregator })
	router := s.setupRoutes()
	paths := []string{
		"/",
		"/search?q=page+conformance",
		"/direct/ascii/Hello",
		"/alerts/new",
		"/server/about",
		"/server/privacy",
		"/server/contact?type=abuse",
		"/server/dpo",
		"/server/help",
		"/server/terms",
		"/server/security",
		"/server/security/policy",
		"/server/security/thanks",
		"/server/preferences",
		"/server/healthz",
		"/server/docs/swagger",
		"/server/docs/graphql",
	}
	subpages := map[string]bool{
		"/server/security/policy": true,
		"/server/security/thanks": true,
	}
	for _, page := range s.preferencesPages() {
		paths = append(paths, page.Path)
		subpages[page.Path] = true
	}
	for _, page := range s.helpPages(newHTMLPageRequest(http.MethodGet, "/server/help", nil)) {
		paths = append(paths, page.Path)
		subpages[page.Path] = true
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			request := newHTMLPageRequest(http.MethodGet, path, nil)
			request.Header.Set("Accept", "text/html")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK && (path != "/server/healthz" || response.Code != http.StatusServiceUnavailable) {
				t.Fatalf("GET %s status = %d, want %d; body=%q", path, response.Code, http.StatusOK, response.Body.String())
			}
			assertServerPageConformance(t, path, response.Body.String(), subpages[path])
			if path == "/server/contact" {
				assertContactHoneypotPattern(t, response.Body.String())
			}
			if path == "/server/preferences/tokens" {
				assertOwnerTokenRestoreDisclosure(t, response.Body.String())
			}
			assertInternalLinksResolve(t, router, path, response.Body.String())
			if path == "/server/healthz" {
				assertHealthPageStructure(t, response.Body.String())
			}
			assertSharedPageComponents(t, path, response.Body.String())
			if path == "/server/preferences" {
				assertPreferenceSectionsVisible(t, response.Body.String())
			}
			if path == "/server/preferences/tools" && !strings.Contains(response.Body.String(), `<div id="custom-bangs-empty-state" class="empty-state">`) {
				t.Error("custom-bangs empty state is not rendered visibly before JavaScript runs")
			}
			if path == "/server/preferences/tokens" {
				for _, required := range []string{
					`id="new-token"`, `action="/server/preferences/token/create"`,
					`id="restore"`, `action="/server/preferences/token/restore"`,
				} {
					if !strings.Contains(response.Body.String(), required) {
						t.Errorf("owner tokens page without an identity is missing %q", required)
					}
				}
			}
			if path == "/server/help/mcp" {
				for _, required := range []string{
					`<table class="data-table">`,
					`scope="col">Tool</th>`,
					`scope="col">Description</th>`,
					`id="mcp-alias-0"`,
					`data-copy-target="mcp-alias-0"`,
				} {
					if !strings.Contains(response.Body.String(), required) {
						t.Errorf("MCP help page is missing required tool table or URL copy control %q", required)
					}
				}
			}
			if strings.Contains(response.Body.String(), `class="page-content`) {
				t.Errorf("GET %s rendered the nested page-content wrapper; server page content must use the shared section-card components", path)
			}
			if path == "/server/privacy" {
				for _, required := range []string{
					`<article class="privacy-policy">`, `class="last-updated"`,
					`datetime="` + version.HealthBuildDate() + `"`,
					`class="key-points"`, `class="key-point"`, `aria-hidden="true">🔒`,
					`id="cookie-preferences-modal"`,
					`id="cookie-preferences"`,
					`href="/server/privacy#cookie-preferences"`,
					`data-action="cookie-preferences"`,
					`id="pref-preferences"`,
					`id="pref-analytics"`,
					`name="consent_preferences"`,
					`name="consent_analytics"`,
					`action="/server/consent"`,
				} {
					if !strings.Contains(response.Body.String(), required) {
						t.Errorf("privacy page is missing cookie preference control %q", required)
					}
				}
			}
			if path == "/server/security/thanks" {
				for _, required := range []string{`class="empty-state"`, `class="empty-state-icon"`, `href="/server/security/policy"`} {
					if !strings.Contains(response.Body.String(), required) {
						t.Errorf("security acknowledgments page is missing empty-state component %q", required)
					}
				}
			}
		})
	}

	t.Run("created alert page and management page", func(t *testing.T) {
		if s.alertManager == nil || s.ownerManager == nil {
			t.Fatal("alert and owner stores are required to create the page fixture")
		}

		csrfRequest := newHTMLPageRequest(http.MethodGet, "/alerts/new", nil)
		csrfResponse := httptest.NewRecorder()
		router.ServeHTTP(csrfResponse, csrfRequest)
		if csrfResponse.Code != http.StatusOK {
			t.Fatalf("GET /alerts/new fixture status = %d, want %d", csrfResponse.Code, http.StatusOK)
		}
		csrfToken := conformanceInputValue(t, csrfResponse.Body.String(), "csrf_token")
		csrfCookieName := s.config.Server.Security.CSRF.CookieName
		if csrfCookieName == "" {
			csrfCookieName = "csrf_token"
		}
		var csrfCookie *http.Cookie
		for _, cookie := range csrfResponse.Result().Cookies() {
			if cookie.Name == csrfCookieName {
				csrfCookie = cookie
				break
			}
		}
		if csrfCookie == nil {
			t.Fatalf("GET /alerts/new did not issue %q cookie", csrfCookieName)
		}

		form := url.Values{
			s.config.Server.Security.CSRF.FieldName: {csrfToken},
			"query":                                 {"page conformance"},
			"category":                              {"general"},
			"language":                              {"en"},
			"safe_search":                           {"1"},
			"frequency":                             {"daily"},
			"email":                                 {"conformance@example.test"},
			"deliver_rss":                           {"on"},
		}
		if s.config.Server.Security.CSRF.FieldName == "" {
			form.Set("csrf_token", csrfToken)
		}
		createRequest := contentNegotiationRequest(http.MethodPost, "/alerts", strings.NewReader(form.Encode()))
		createRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		createRequest.RemoteAddr = csrfRequest.RemoteAddr
		createRequest.AddCookie(csrfCookie)
		createResponse := httptest.NewRecorder()
		router.ServeHTTP(createResponse, createRequest)
		if createResponse.Code != http.StatusSeeOther {
			t.Fatalf("POST /alerts fixture status = %d, want %d; body=%q", createResponse.Code, http.StatusSeeOther, createResponse.Body.String())
		}
		if got := createResponse.Header().Get("Location"); got != "/alerts/created" {
			t.Fatalf("POST /alerts redirect = %q, want /alerts/created", got)
		}
		var alertResultCookie, alertOwnerCookie, alertViewCookie *http.Cookie
		for _, cookie := range createResponse.Result().Cookies() {
			switch cookie.Name {
			case alertCreateResultCookie:
				alertResultCookie = cookie
			case ownerTokenCookie:
				alertOwnerCookie = cookie
			case ownerTokenViewCookie:
				alertViewCookie = cookie
			}
		}
		if alertResultCookie == nil || strings.Contains(alertResultCookie.Value, "conformance@example.test") {
			t.Fatal("POST /alerts did not issue an encrypted one-use result cookie")
		}
		if alertOwnerCookie == nil || alertOwnerCookie.Value == "" || alertViewCookie == nil || alertViewCookie.Path != "/alerts/created" {
			t.Fatalf("POST /alerts did not issue owner and destination-scoped view cookies: owner=%v view=%v", alertOwnerCookie != nil, alertViewCookie)
		}
		missingResult := httptest.NewRecorder()
		router.ServeHTTP(missingResult, newHTMLPageRequest(http.MethodGet, "/alerts/created", nil))
		if missingResult.Code != http.StatusSeeOther || missingResult.Header().Get("Location") != "/alerts/new" {
			t.Fatal("GET /alerts/created without its result cookie must redirect safely to /alerts/new")
		}
		createdRequest := newHTMLPageRequest(http.MethodGet, "/alerts/created", nil)
		createdRequest.Header.Set("Accept", "text/html")
		createdRequest.AddCookie(alertResultCookie)
		createdRequest.AddCookie(alertOwnerCookie)
		createdRequest.AddCookie(alertViewCookie)
		headCreatedRequest := newHTMLPageRequest(http.MethodHead, "/alerts/created", nil)
		headCreatedRequest.AddCookie(alertResultCookie)
		headCreatedRequest.AddCookie(alertOwnerCookie)
		headCreatedRequest.AddCookie(alertViewCookie)
		revealsBeforeHead := ownerTokenRevealAuditCount(t, s)
		headCreatedResponse := httptest.NewRecorder()
		router.ServeHTTP(headCreatedResponse, headCreatedRequest)
		if headCreatedResponse.Code != http.StatusOK || headCreatedResponse.Body.Len() != 0 || len(headCreatedResponse.Result().Cookies()) != 0 {
			t.Fatalf("HEAD /alerts/created response = status %d, body %q, cookies %v", headCreatedResponse.Code, headCreatedResponse.Body.String(), headCreatedResponse.Result().Cookies())
		}
		if got := ownerTokenRevealAuditCount(t, s); got != revealsBeforeHead {
			t.Fatalf("HEAD /alerts/created recorded %d token reveals, want none", got-revealsBeforeHead)
		}
		createdResponse := httptest.NewRecorder()
		router.ServeHTTP(createdResponse, createdRequest)
		if createdResponse.Code != http.StatusOK {
			t.Fatalf("GET /alerts/created fixture status = %d, want %d; body=%q", createdResponse.Code, http.StatusOK, createdResponse.Body.String())
		}
		if createdResponse.Header().Get("Cache-Control") != "no-store" || createdResponse.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("GET /alerts/created must prevent caching and referrer disclosure")
		}
		if !strings.Contains(createdResponse.Body.String(), `class="copy-value"`) || !strings.Contains(createdResponse.Body.String(), alertOwnerCookie.Value) {
			t.Fatal("GET /alerts/created did not display the newly issued owner token from its one-use view cookie")
		}
		managePath := conformanceLinkPath(t, createdResponse.Body.String(), "/alerts/manage/")
		manageToken := strings.TrimPrefix(managePath, "/alerts/manage/")
		if manageToken == "" {
			t.Fatal("created alert page has an empty manage token")
		}
		t.Cleanup(func() {
			if err := s.alertManager.DeleteAlert(context.Background(), manageToken); err != nil {
				t.Errorf("delete conformance alert fixture: %v", err)
			}
		})

		assertServerPageConformance(t, "/alerts/created", createdResponse.Body.String(), false)
		assertInternalLinksResolve(t, router, "/alerts/created", createdResponse.Body.String())
		for _, required := range []string{`aria-labelledby="alert-created-heading"`, `class="section-card"`} {
			if !strings.Contains(createdResponse.Body.String(), required) {
				t.Errorf("created alert page is missing shared card markup %q", required)
			}
		}
		clearedCookie := false
		for _, cookie := range createdResponse.Result().Cookies() {
			if cookie.Name == alertCreateResultCookie && cookie.MaxAge < 0 {
				clearedCookie = true
			}
		}
		if !clearedCookie {
			t.Fatal("GET /alerts/created did not clear the one-use result cookie")
		}

		manageRequest := newHTMLPageRequest(http.MethodGet, managePath, nil)
		manageRequest.Header.Set("Accept", "text/html")
		manageResponse := httptest.NewRecorder()
		router.ServeHTTP(manageResponse, manageRequest)
		if manageResponse.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want %d; body=%q", managePath, manageResponse.Code, http.StatusOK, manageResponse.Body.String())
		}
		assertServerPageConformance(t, managePath, manageResponse.Body.String(), false)
		assertInternalLinksResolve(t, router, managePath, manageResponse.Body.String())
		for _, required := range []string{`aria-labelledby="alert-manage-heading"`, `class="input"`, `class="btn btn-danger"`} {
			if !strings.Contains(manageResponse.Body.String(), required) {
				t.Errorf("alert management page is missing shared component %q", required)
			}
		}
		if !strings.Contains(manageResponse.Body.String(), `id="delete-alert-popover"`) ||
			!strings.Contains(manageResponse.Body.String(), `action="/alerts/`+manageToken+`/delete"`) {
			t.Fatalf("alert deletion must be behind a native confirmation popover with a CSRF-protected POST form: %s", manageResponse.Body.String())
		}
	})

	t.Run("CCPA section follows sale configuration", func(t *testing.T) {
		previous := s.config.Privacy.Data.Sold
		defer func() { s.config.Privacy.Data.Sold = previous }()

		s.config.Privacy.Data.Sold = false
		request := newHTMLPageRequest(http.MethodGet, "/server/privacy", nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /server/privacy status = %d, want %d", response.Code, http.StatusOK)
		}
		if strings.Contains(response.Body.String(), `id="ccpa-opt-out"`) {
			t.Fatal("privacy page rendered CCPA opt-out while data.sold is false")
		}
		if !strings.Contains(response.Body.String(), `id="ccpa-notice"`) || !strings.Contains(response.Body.String(), "We do not sell your personal information.") {
			t.Fatal("privacy page omitted the not-sold CCPA notice")
		}

		s.config.Privacy.Data.Sold = true
		request = newHTMLPageRequest(http.MethodGet, "/server/privacy", nil)
		response = httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /server/privacy with data.sold status = %d, want %d", response.Code, http.StatusOK)
		}
		if !strings.Contains(response.Body.String(), `id="ccpa-opt-out"`) {
			t.Fatal("privacy page omitted CCPA opt-out while data.sold is true")
		}
		if strings.Contains(response.Body.String(), `id="ccpa-notice"`) {
			t.Fatal("privacy page rendered the not-sold CCPA notice while data.sold is true")
		}
	})

	t.Run("privacy page reflects storage, sharing, and request security", func(t *testing.T) {
		privacy := &s.config.Privacy
		previousStored := privacy.Data.StoredOnServer
		previousSharing := privacy.Data.Sharing
		defer func() {
			privacy.Data.StoredOnServer = previousStored
			privacy.Data.Sharing = previousSharing
		}()
		privacy.Data.StoredOnServer = false
		privacy.Data.Sharing = []config.PrivacySharingCondition{{Condition: "test", When: "an operator action occurs", Data: "the selected record"}}

		for _, test := range []struct {
			name       string
			url        string
			forwarded  string
			wantSecure string
			wantOther  string
		}{
			{name: "direct TLS", url: "https://example.test/server/privacy", wantSecure: "Connections are encrypted with HTTPS/TLS."},
			{name: "trusted proxy TLS", url: "http://example.test/server/privacy", forwarded: "https", wantSecure: "Connections are encrypted with HTTPS/TLS."},
			{name: "plain HTTP", url: "http://example.test/server/privacy", wantOther: "This site is currently served without TLS."},
		} {
			t.Run(test.name, func(t *testing.T) {
				request := newHTMLPageRequest(http.MethodGet, test.url, nil)
				if test.forwarded != "" {
					request.RemoteAddr = "127.0.0.1:1234"
					request.Header.Set("X-Forwarded-Proto", test.forwarded)
				}
				response := httptest.NewRecorder()
				router.ServeHTTP(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s status = %d, want %d", test.url, response.Code, http.StatusOK)
				}
				body := response.Body.String()
				if test.wantSecure != "" && !strings.Contains(body, test.wantSecure) {
					t.Errorf("privacy page omitted secure connection text %q", test.wantSecure)
				}
				if test.wantOther != "" && !strings.Contains(body, test.wantOther) {
					t.Errorf("privacy page omitted insecure connection text %q", test.wantOther)
				}
				for _, expected := range []string{"Some data is stored with third-party services", "an operator action occurs", "the selected record"} {
					if !strings.Contains(body, expected) {
						t.Errorf("privacy page omitted configured disclosure %q", expected)
					}
				}
			})
		}
	})

	t.Run("privacy contact uses the DPO address when configured", func(t *testing.T) {
		previous := s.config.Server.Contact.DPO.Email
		defer func() { s.config.Server.Contact.DPO.Email = previous }()
		request := newHTMLPageRequest(http.MethodGet, "/server/privacy", nil)
		response := httptest.NewRecorder()
		s.config.Server.Contact.DPO.Email = "privacy@example.test"
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /server/privacy with DPO contact status = %d", response.Code)
		}
		if !strings.Contains(response.Body.String(), `href="mailto:privacy@example.test"`) {
			t.Fatal("privacy page omitted configured DPO email")
		}

		s.config.Server.Contact.DPO.Email = ""
		request = newHTMLPageRequest(http.MethodGet, "/server/privacy", nil)
		response = httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if !strings.Contains(response.Body.String(), `href="/server/security"`) {
			t.Fatal("privacy page omitted security contact fallback")
		}
	})

	t.Run("privacy page renders built-in and configured third-party disclosures", func(t *testing.T) {
		previous := s.config.Privacy.ThirdParty.Services
		defer func() { s.config.Privacy.ThirdParty.Services = previous }()
		s.config.Privacy.ThirdParty.Services = collectPrivacyThirdPartyServices(nil, nil, "simple", config.SafeSearchConfig{
			GoogleSafeBrowsingAPIKey: "test-google-key",
			PhishTankAPIKey:          "test-phishtank-key",
		}, false)
		request := newHTMLPageRequest(http.MethodGet, "/server/privacy", nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /server/privacy status = %d, want %d", response.Code, http.StatusOK)
		}
		body := response.Body.String()
		for _, expected := range []string{
			"Datamuse API", "ABC Thesaurus", "Wiktionary", "npm", "PyPI", "Go Module Proxy",
			"pkg.go.dev", "crates.io", "RubyGems", "man.cx", "cheat.sh", "IETF Datatracker",
			"Urban Dictionary", "Wayback Machine", "Archive.today", "Common Crawl", "Requested webpage", "crt.sh", "NVD",
			"Google Safe Browsing", "PhishTank", `href="https://www.datamuse.com/api/"`,
		} {
			if !strings.Contains(body, expected) {
				t.Errorf("privacy page omitted third-party disclosure %q", expected)
			}
		}
		if !strings.Contains(body, "No provider policy is available") {
			t.Fatal("privacy page does not explain missing provider policy URLs")
		}

		torRequest := newHTMLPageRequest(http.MethodGet, "http://scourli-test.onion/server/privacy", nil)
		torRequest = httputil.WithOverlayURLContext(torRequest, "scourli-test.onion", "", false)
		torResponse := httptest.NewRecorder()
		router.ServeHTTP(torResponse, torRequest)
		if torResponse.Code != http.StatusOK {
			t.Fatalf("Tor GET /server/privacy status = %d, want %d", torResponse.Code, http.StatusOK)
		}
		torBody := torResponse.Body.String()
		if !strings.Contains(torBody, "Datamuse API") || !strings.Contains(torBody, "https://www.datamuse.com/api/") {
			t.Fatal("Tor privacy page omitted the provider name or plain-text policy URL")
		}
		if strings.Contains(torBody, `href="https://www.datamuse.com/api/"`) {
			t.Fatal("Tor privacy page linked to a clearnet provider policy")
		}
	})

	t.Run("configured header content is the final header child", func(t *testing.T) {
		original := s.config.Branding.Content
		defer func() { s.config.Branding.Content = original }()
		s.config.Branding.Content = nil
		baselineRequest := newHTMLPageRequest(http.MethodGet, "/server/about", nil)
		baselineRequest.Header.Set("Accept", "text/html")
		baselineResponse := httptest.NewRecorder()
		router.ServeHTTP(baselineResponse, baselineRequest)
		if baselineResponse.Code != http.StatusOK {
			t.Fatalf("GET /server/about without configured header status = %d", baselineResponse.Code)
		}
		baselineDocument, err := xhtml.Parse(strings.NewReader(baselineResponse.Body.String()))
		if err != nil {
			t.Fatal(err)
		}
		baselineHeader := findHTMLNode(baselineDocument, "header", "class", "site-header")
		if baselineHeader == nil {
			t.Fatal("public header not rendered without configured content")
		}
		baselineSignature := headerCoreSignature(baselineHeader)
		s.config.Branding.Content = map[string]config.BrandingPageContent{
			"header": {Format: "html", Body: `<p id="configured-header-fragment">Configured notice</p>`},
		}
		request := newHTMLPageRequest(http.MethodGet, "/server/about", nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /server/about with configured header status = %d", response.Code)
		}
		document, err := xhtml.Parse(strings.NewReader(response.Body.String()))
		if err != nil {
			t.Fatal(err)
		}
		assertHeaderConformance(t, "configured header page", document, true)
		header := findHTMLNode(document, "header", "class", "site-header")
		if header == nil {
			t.Fatal("public header not rendered")
		}
		if configuredSignature := headerCoreSignature(header); configuredSignature != baselineSignature {
			t.Errorf("configured header content changed shared header elements\nbefore: %s\nafter:  %s", baselineSignature, configuredSignature)
		}
		lastElement := (*xhtml.Node)(nil)
		for child := header.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == xhtml.ElementNode {
				lastElement = child
			}
		}
		if lastElement == nil || !hasHTMLAttribute(lastElement, "id", "configured-header-fragment") {
			t.Fatalf("last header element is not the configured fragment: %#v", lastElement)
		}
		if findHTMLNode(header, "a", "class", "site-brand") == nil || findHTMLNode(header, "nav", "class", "nav-links") == nil || findHTMLNode(header, "div", "class", "site-header-actions") == nil {
			t.Fatal("configured header replaced required shared header elements")
		}
	})

	for _, hub := range []struct {
		path  string
		pages []HubPage
	}{
		{path: "/server/preferences", pages: s.preferencesPages()},
		{path: "/server/help", pages: s.helpPages(newHTMLPageRequest(http.MethodGet, "/server/help", nil))},
	} {
		t.Run("hub registry "+hub.path, func(t *testing.T) {
			request := newHTMLPageRequest(http.MethodGet, hub.path, nil)
			request.Header.Set("Accept", "text/html")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want %d", hub.path, response.Code, http.StatusOK)
			}
			for _, page := range hub.pages {
				if count := strings.Count(response.Body.String(), `href="`+page.Path+`"`); count != 1 {
					t.Errorf("hub %s links registered page %s %d times, want once", hub.path, page.Path, count)
				}
			}
			if hub.path == "/server/help" {
				request := contentNegotiationRequest(http.MethodGet, "/api/"+version.APIVersion+"/server/help", nil)
				request.Header.Set("Accept", "application/json")
				apiResponse := httptest.NewRecorder()
				router.ServeHTTP(apiResponse, request)
				if apiResponse.Code != http.StatusOK {
					t.Fatalf("GET /api/%s/server/help status = %d, want %d", version.APIVersion, apiResponse.Code, http.StatusOK)
				}
				var payload struct {
					Data struct {
						Pages []struct {
							Path string `json:"path"`
						} `json:"pages"`
					} `json:"data"`
				}
				if err := json.Unmarshal(apiResponse.Body.Bytes(), &payload); err != nil {
					t.Fatalf("decode help API response: %v", err)
				}
				apiPaths := make(map[string]bool, len(payload.Data.Pages))
				for _, page := range payload.Data.Pages {
					apiPaths[page.Path] = true
				}
				for _, page := range hub.pages {
					if !apiPaths[page.Path] {
						t.Errorf("help API omits registered page %s", page.Path)
					}
				}
			}
		})
	}

	t.Run("unmatched route error page", func(t *testing.T) {
		request := newHTMLPageRequest(http.MethodGet, "/server/missing-page", nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusNotFound {
			t.Fatalf("missing page status = %d, want %d", response.Code, http.StatusNotFound)
		}
		assertInternalLinksResolve(t, router, "error page", response.Body.String())
		assertServerPageConformance(t, "error page", response.Body.String(), false)
	})

	for _, status := range []int{
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
	} {
		t.Run("rendered error status "+http.StatusText(status), func(t *testing.T) {
			request := newHTMLPageRequest(http.MethodGet, "/server/error-test", nil)
			request.Header.Set("Accept", "text/html")
			response := httptest.NewRecorder()
			s.handleError(response, request, status, http.StatusText(status), "A safe, helpful error message.")
			if response.Code != status {
				t.Fatalf("rendered error status = %d, want %d", response.Code, status)
			}
			assertServerPageConformance(t, "error status "+http.StatusText(status), response.Body.String(), false)
			assertInternalLinksResolve(t, router, "error status "+http.StatusText(status), response.Body.String())
		})
	}

	t.Run("development error omits token-bearing path", func(t *testing.T) {
		previousMode := s.config.Server.Mode
		s.config.Server.Mode = "development"
		t.Cleanup(func() { s.config.Server.Mode = previousMode })
		request := newHTMLPageRequest(http.MethodGet, "/alerts/manage/secret-path-token", nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		s.handleError(response, request, http.StatusInternalServerError, "Error", "A safe message.")
		if strings.Contains(response.Body.String(), "secret-path-token") {
			safeBody := strings.ReplaceAll(response.Body.String(), "secret-path-token", "[redacted]")
			t.Fatalf("development error page exposed a token-bearing request path: %q", safeBody)
		}
		response = httptest.NewRecorder()
		s.renderAlertError(response, request, http.StatusNotFound, "alerts.error_unavailable_title", "alerts.error_storage_unavailable")
		if strings.Contains(response.Body.String(), "secret-path-token") {
			t.Fatal("development alert error page exposed a token-bearing request path")
		}
	})

	t.Run("valid security report status page", func(t *testing.T) {
		if s.dbManager == nil || s.dbManager.ServerDB() == nil {
			t.Fatal("server database is unavailable")
		}
		trackingID, err := security.GenerateTrackingID()
		if err != nil {
			t.Fatal(err)
		}
		rawToken, tokenHash, err := security.GenerateReportToken()
		if err != nil {
			t.Fatal(err)
		}
		table := database.ServerTableName(s.dbManager.ServerDB(), "security_reports")
		if _, err := s.dbManager.ServerDB().Exec(context.Background(), fmt.Sprintf("INSERT INTO %s (tracking_id, id_window, severity, component, status, body_enc, body_alg, token_hash, researcher_comment, disclosure_date) VALUES (?, 0, 'low', 'test', 'received', X'', 'none', ?, ?, ?)", table), trackingID, tokenHash, "A researcher-visible update.", "2030-01-02"); err != nil {
			t.Fatalf("insert security report fixture: %v", err)
		}
		t.Cleanup(func() {
			_, _ = s.dbManager.ServerDB().Exec(context.Background(), fmt.Sprintf("DELETE FROM %s WHERE tracking_id = ?", table), trackingID)
		})
		statusURL := "/server/security/report/" + trackingID + "?token=" + url.QueryEscape(rawToken)
		headRequest := newHTMLPageRequest(http.MethodHead, statusURL, nil)
		headResponse := httptest.NewRecorder()
		router.ServeHTTP(headResponse, headRequest)
		if headResponse.Code != http.StatusOK {
			t.Fatalf("valid security report HEAD status = %d, want %d; body=%q", headResponse.Code, http.StatusOK, headResponse.Body.String())
		}
		if headResponse.Body.Len() != 0 {
			t.Errorf("security report HEAD returned %d body bytes", headResponse.Body.Len())
		}
		if cookies := headResponse.Header().Values("Set-Cookie"); len(cookies) != 0 {
			t.Errorf("security report HEAD set cookies: %#v", cookies)
		}
		request := newHTMLPageRequest(http.MethodGet, statusURL, nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("valid security report status = %d, want %d; body=%q", response.Code, http.StatusOK, response.Body.String())
		}
		assertServerPageConformance(t, "security report status", response.Body.String(), true)
		assertInternalLinksResolve(t, router, "security report status", response.Body.String())
		if response.Header().Get("Referrer-Policy") != "no-referrer" || response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("security report status headers = Referrer-Policy %q, Cache-Control %q; want no-referrer/no-store", response.Header().Get("Referrer-Policy"), response.Header().Get("Cache-Control"))
		}
		for _, required := range []string{"A researcher-visible update.", "2030-01-02"} {
			if !strings.Contains(response.Body.String(), required) {
				t.Errorf("security report status omitted researcher-facing field %q", required)
			}
		}
		usedStatus, err := security.LookupReportStatus(context.Background(), s.dbManager.ServerDB(), trackingID)
		if err != nil {
			t.Fatalf("read security report after status page access: %v", err)
		}
		if want := time.Now().UTC().Format("2006-01-02"); usedStatus.LastAccessDate != want {
			t.Fatalf("security report access date = %q, want %q", usedStatus.LastAccessDate, want)
		}
		usedTokenHead := newHTMLPageRequest(http.MethodHead, statusURL, nil)
		usedTokenResponse := httptest.NewRecorder()
		router.ServeHTTP(usedTokenResponse, usedTokenHead)
		if usedTokenResponse.Code != http.StatusNotFound {
			t.Errorf("used security report token HEAD status = %d, want %d", usedTokenResponse.Code, http.StatusNotFound)
		}
		reusedTokenRequest := newHTMLPageRequest(http.MethodGet, statusURL, nil)
		reusedTokenResponse := httptest.NewRecorder()
		router.ServeHTTP(reusedTokenResponse, reusedTokenRequest)
		if reusedTokenResponse.Code != http.StatusNotFound {
			t.Errorf("same-day security report token reuse status = %d, want %d", reusedTokenResponse.Code, http.StatusNotFound)
		}
	})

	t.Run("security report status page rejects invalid one-shot token", func(t *testing.T) {
		request := newHTMLPageRequest(http.MethodGet, "/server/security/report/unknown?token=invalid", nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusNotFound {
			t.Fatalf("invalid security report token status = %d, want %d", response.Code, http.StatusNotFound)
		}
		assertServerPageConformance(t, "security report status denial", response.Body.String(), false)
	})
}

// assertHTMLTagIndentation enforces the PART 14 two-space indentation rule on
// rendered page markup while leaving literal pre/code and script/style content
// untouched. It checks tag depth rather than applying a whitespace rewrite.
func assertHTMLTagIndentation(t *testing.T, source string) {
	t.Helper()
	tagPattern := regexp.MustCompile(`<\s*(/)?\s*([A-Za-z][A-Za-z0-9:-]*)\b[^>]*>`)
	voidElements := map[string]bool{
		"area": true, "base": true, "br": true, "col": true, "embed": true,
		"hr": true, "img": true, "input": true, "link": true, "meta": true,
		"param": true, "source": true, "track": true, "wbr": true,
	}
	var stack []string
	var rawElement string
	inComment := false
	inTemplateAction := false
	for lineNumber, line := range strings.Split(source, "\n") {
		line = stripTemplateActions(line, &inTemplateAction)
		if inComment {
			if strings.Contains(line, "-->") {
				inComment = false
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "<!--") {
			if !strings.Contains(trimmed, "-->") {
				inComment = true
			}
			continue
		}
		if rawElement != "" {
			lowerLine := strings.ToLower(line)
			if closeOffset := strings.Index(lowerLine, "</"+rawElement); closeOffset >= 0 {
				closingTail := line[closeOffset:]
				closingTags := tagPattern.FindAllStringSubmatch(closingTail, -1)
				for _, match := range closingTags {
					name := strings.ToLower(match[2])
					for index := len(stack) - 1; index >= 0; index-- {
						if stack[index] == name {
							stack = stack[:index]
							break
						}
					}
				}
				for index := len(stack) - 1; index >= 0; index-- {
					if stack[index] == rawElement {
						stack = stack[:index]
						break
					}
				}
				rawElement = ""
			}
			continue
		}
		matches := tagPattern.FindAllStringSubmatch(line, -1)
		if len(matches) == 0 {
			continue
		}
		first := matches[0]
		firstIsClosing := first[1] == "/"
		expectedDepth := len(stack)
		if firstIsClosing && expectedDepth > 0 {
			expectedDepth--
		}
		prefixLength := len(line) - len(strings.TrimLeft(line, " \t"))
		prefix := line[:prefixLength]
		indent := len(prefix)
		if strings.Contains(prefix, "\t") || indent != expectedDepth*2 {
			t.Errorf("HTML line %d indentation = %d spaces, want %d for tag depth %d: %s", lineNumber+1, indent, expectedDepth*2, expectedDepth, trimmed)
		}
		for _, match := range matches {
			closing := match[1] == "/"
			name := strings.ToLower(match[2])
			tag := match[0]
			if closing {
				for index := len(stack) - 1; index >= 0; index-- {
					if stack[index] == name {
						stack = stack[:index]
						break
					}
				}
				if rawElement == name {
					rawElement = ""
				}
				continue
			}
			if voidElements[name] || strings.HasSuffix(strings.TrimSpace(tag), "/>") {
				continue
			}
			stack = append(stack, name)
			if name == "pre" || name == "code" || name == "script" || name == "style" {
				rawElement = name
			}
		}
	}
}

func stripTemplateActions(line string, inAction *bool) string {
	var result strings.Builder
	for len(line) > 0 {
		if *inAction {
			end := strings.Index(line, "}}")
			if end < 0 {
				return result.String()
			}
			line = line[end+2:]
			*inAction = false
			continue
		}
		start := strings.Index(line, "{{")
		if start < 0 {
			result.WriteString(line)
			return result.String()
		}
		result.WriteString(line[:start])
		line = line[start+2:]
		*inAction = true
	}
	return result.String()
}

func TestEmbeddedTemplatesUseTwoSpaceHTMLIndentation(t *testing.T) {
	err := fs.WalkDir(EmbeddedFS, "template", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".tmpl") {
			return nil
		}
		source, err := EmbeddedFS.ReadFile(path)
		if err != nil {
			return err
		}
		t.Run(strings.TrimPrefix(path, "template/"), func(t *testing.T) {
			assertHTMLTagIndentation(t, string(source))
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded templates: %v", err)
	}
}

func TestSearchEmptyStatePageConformance(t *testing.T) {
	s := newTestServer(t)
	engineConfig := model.NewEngineConfig("empty-page-conformance")
	engineConfig.Categories = []string{"general"}
	base := &queryCaptureEngine{BaseEngine: search.NewBaseEngine(engineConfig), queries: make(chan model.Query, 1)}
	s.aggregator = search.NewAggregator([]search.Engine{emptyPageConformanceEngine{queryCaptureEngine: base}}, search.AggregatorConfig{})
	response := httptest.NewRecorder()
	s.setupRoutes().ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/search?q=missing+page", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /search empty state status = %d, want %d", response.Code, http.StatusOK)
	}
	html := response.Body.String()
	for _, required := range []string{
		`class="empty-state"`, `class="empty-state-icon"`, `class="empty-state-title"`,
		`class="empty-state-message"`, `class="btn btn-secondary"`,
	} {
		if !strings.Contains(html, required) {
			t.Errorf("empty search state is missing required markup %q", required)
		}
	}
	document, err := xhtml.Parse(strings.NewReader(html))
	if err != nil {
		t.Fatalf("parse empty search page: %v", err)
	}
	emptyState := findHTMLClassNode(document, "empty-state")
	if emptyState == nil {
		t.Fatal("search page is missing the empty state")
	}
	clearLink := findHTMLTag(emptyState, "a")
	if clearLink == nil {
		t.Fatal("empty search state is missing its clear action")
	}
	got := htmlNodeAttributeValue(clearLink, "href")
	parsed, err := url.Parse(got)
	if err != nil || parsed.Path != "/search" || parsed.Query().Get("q") != "missing page" || parsed.Query().Get("engines") != "" || parsed.Query().Get("time_range") != "" {
		t.Errorf("empty search action = %q, want query-preserving link with filters cleared", got)
	}
	if !strings.Contains(html, `<h2 class="empty-state-title">`) {
		t.Error("empty search state must use a heading level directly below the page title")
	}
	if strings.Contains(html, `class="no-results`) {
		t.Error("empty search state uses obsolete page-specific no-results styles")
	}
}

func TestSearchResultCategoryRendering(t *testing.T) {
	categories := []string{"general", "images", "videos", "news", "maps", "files", "music", "science", "it", "social"}
	for _, category := range categories {
		t.Run(category, func(t *testing.T) {
			s := newTestServer(t)
			previousAggregator := s.aggregator
			t.Cleanup(func() { s.aggregator = previousAggregator })
			engineConfig := model.NewEngineConfig("category-page-conformance")
			engineConfig.Categories = categories
			result := model.SearchResult{Title: "Fixture result", URL: "https://example.test/result?full=destination", Content: "Safe fixture snippet", Engine: "fixture", Category: model.ParseCategory(category), Thumbnail: "https://example.test/image.png", ImageURL: "https://example.test/image.png", Author: "Fixture author", PublishedAt: time.Date(2026, time.April, 23, 0, 0, 0, 0, time.UTC), Domain: "example.test", ImageWidth: 640, ImageHeight: 480, ImageFormat: "webp", Duration: 75, ViewCount: 1200, FileSize: 1536, FileType: "webp", DuplicateCount: 2, Language: "en", EmbedURL: "https://example.test/embed", PreviewURL: "/media/fixture.webm"}
			s.aggregator = search.NewAggregator([]search.Engine{fixedPageConformanceEngine{BaseEngine: search.NewBaseEngine(engineConfig), result: result}}, search.AggregatorConfig{})
			response := httptest.NewRecorder()
			s.setupRoutes().ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/search?q=fixture&category="+category, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("GET /search category=%s status = %d", category, response.Code)
			}
			body := response.Body.String()
			want := `class="results-list"`
			switch category {
			case "images":
				want = `class="image-results"`
			case "videos":
				want = `class="video-results"`
			}
			if !strings.Contains(body, want) || !strings.Contains(body, "Fixture result") {
				t.Fatalf("search category %s omitted its result layout %q: %s", category, want, body)
			}
			if !strings.Contains(body, `id="search-category-`+category+`" value="`+category+`" checked`) {
				t.Errorf("search category %s is not selected in the GET filter form", category)
			}
			for _, detail := range []string{"class=\"result-details\"", "Fixture author", "example.test", "https://example.test/result?full=destination", "1.5 kilobytes"} {
				if !strings.Contains(body, detail) {
					t.Errorf("search category %s omitted result detail %q", category, detail)
				}
			}
			assertServerPageConformance(t, "/search?category="+category, body, false)
		})
	}
}

func TestInstantAnswerRenderingUsesStandardSearchShell(t *testing.T) {
	s := newTestServer(t)
	previousAggregator, previousInstantManager := s.aggregator, s.instantManager
	t.Cleanup(func() {
		s.aggregator = previousAggregator
		s.instantManager = previousInstantManager
	})
	s.instantManager = instant.NewManager(nil)
	engineConfig := model.NewEngineConfig("instant-page-conformance")
	engineConfig.Categories = []string{"general"}
	s.aggregator = search.NewAggregator([]search.Engine{fixedPageConformanceEngine{BaseEngine: search.NewBaseEngine(engineConfig), result: model.SearchResult{Title: "Fixture result", URL: "https://example.test/result", Engine: "fixture", Category: model.CategoryGeneral}}}, search.AggregatorConfig{})
	response := httptest.NewRecorder()
	s.setupRoutes().ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/search?q=2+%2B+2", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `class="instant-answer-box"`) {
		t.Fatalf("instant answer did not render in the search page shell: status=%d body=%s", response.Code, response.Body.String())
	}
	assertServerPageConformance(t, "/search instant answer", response.Body.String(), false)
}

func TestSearchPageSanitizesInstantAnswerMarkupAndKeepsSafeControls(t *testing.T) {
	s := newTestServer(t)
	results := model.NewSearchResults("fixture", model.CategoryGeneral)
	results.PerPage = 10
	answer := &instant.Answer{
		Type: instant.AnswerTypeQR, Title: "Fixture QR",
		Content: `<div data-copy="safe" data-js-admin-action="delete"><p>Safe answer</p><a href="/search?token=fixture-secret">Private query</a><script>alert(1)</script><img src="data:image/png;base64,AAAA" onerror="alert(1)"><form action="/direct/qr" method="post"><input type="hidden" name="csrf_token" value="fixture"><button type="submit">Apply</button></form><svg viewBox="0 0 100 40"><polyline points="1,2 3,4" fill="none"></polyline><script>alert(2)</script></svg></div>`,
	}
	request := newHTMLPageRequest(http.MethodGet, "/search?q=fixture", nil)
	response := httptest.NewRecorder()
	s.renderSearchResultsWithInstant(response, request, "fixture", results, "general", answer)
	body := response.Body.String()
	for _, forbidden := range []string{"<script>alert(1)", "<script>alert(2)", "onerror=", "data:image/png;base64,AAAA", "fixture-secret", "data-js-admin-action"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("search page retained unsafe answer markup %q", forbidden)
		}
	}
	if !strings.Contains(response.Body.String(), `data-copy="safe"`) {
		t.Error("search answer removed an allowed generated data-copy control")
	}
	for _, required := range []string{`<form action="/direct/qr" method="post">`, `<button type="submit">Apply</button>`, `<svg`, `<polyline`} {
		if !strings.Contains(body, required) {
			t.Errorf("search page removed safe answer control %q", required)
		}
	}
}

func TestDirectAnswerPageSanitizesMarkupAndKeepsSafeControls(t *testing.T) {
	s := newTestServer(t)
	answer := &direct.Answer{
		Type: direct.AnswerTypeQR, Term: "fixture", Title: "Fixture QR",
		Content: `<div data-copy="safe" data-js-admin-action="delete"><p>Safe answer</p><a href="/search?secret=fixture-secret">Private query</a><script>alert(1)</script><img src="data:image/svg+xml;base64,AAAA" onerror="alert(1)"><form action="/direct/qr" method="post"><input type="hidden" name="csrf_token" value="fixture"><button type="submit">Apply</button></form><svg viewBox="0 0 100 40"><polyline points="1,2 3,4" fill="none"></polyline><script>alert(2)</script></svg></div>`,
	}
	request := newHTMLPageRequest(http.MethodGet, "/direct/qr/fixture", nil)
	response := httptest.NewRecorder()
	s.renderDirectAnswer(response, request, answer, "fixture")
	body := response.Body.String()
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("direct answer Cache-Control = %q, want no-store", got)
	}
	for _, forbidden := range []string{"<script>alert(1)", "<script>alert(2)", "onerror=", "data:image/svg+xml", "fixture-secret", "data-js-admin-action"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("direct page retained unsafe answer markup %q", forbidden)
		}
	}
	if !strings.Contains(response.Body.String(), `data-copy="safe"`) {
		t.Error("direct answer removed an allowed generated data-copy control")
	}
	for _, required := range []string{`<form action="/direct/qr" method="post">`, `<button type="submit">Apply</button>`, `<svg`, `<polyline`} {
		if !strings.Contains(body, required) {
			t.Errorf("direct page removed safe answer control %q", required)
		}
	}
}

func TestDirectAnswerTypesRenderStandardShellAndHeadingHierarchy(t *testing.T) {
	manager := direct.NewManager()
	for _, answerType := range manager.GetHandlerTypes() {
		t.Run(string(answerType), func(t *testing.T) {
			s := newTestServer(t)
			previousCSRF := s.csrf
			testCSRF := NewCSRFMiddleware(s.config)
			setTestCSRFSecret(testCSRF)
			s.csrf = testCSRF
			t.Cleanup(func() { s.csrf = previousCSRF })
			answer := &direct.Answer{
				Type: answerType, Term: "fixture", Title: "Fixture " + string(answerType),
				Content: `<h1>Fixture ` + string(answerType) + `</h1><h3>Section</h3><h5>Nested section</h5><p><a href="https://example.test" rel="noopener noreferrer">Safe link</a></p><script>alert(1)</script>`,
			}
			inputText := "fixture"
			if answerType == direct.AnswerTypeWord {
				inputText = "<script>alert(1)</script>"
			}
			request := newHTMLPageRequest(http.MethodGet, "/direct/"+string(answerType)+"/fixture", nil)
			response := httptest.NewRecorder()
			s.renderDirectAnswer(response, request, answer, inputText)
			if response.Code != http.StatusOK {
				t.Fatalf("direct type %s status = %d", answerType, response.Code)
			}
			body := response.Body.String()
			assertServerPageConformance(t, "/direct/"+string(answerType)+"/fixture", body, false)
			assertInternalLinksResolve(t, s.setupRoutes(), "/direct/"+string(answerType)+"/fixture", body)
			if strings.Contains(body, "<script>alert(1)</script>") {
				t.Fatal("sanitized direct fixture retained script markup")
			}
			if answerType == direct.AnswerTypeWord && (!strings.Contains(body, `<textarea class="input" id="word-live-input" data-live-word-input data-word-time-seconds="`) || !strings.Contains(body, `data-word-time-minutes="`) || !strings.Contains(body, `data-word-unit-characters="`) || !strings.Contains(body, `rows="6">&lt;script&gt;alert(1)&lt;/script&gt;</textarea>`) || strings.Contains(body, `rows="6"><script>`)) {
				t.Fatal("word page must render an escaped live input through its trusted template")
			}
			document, err := xhtml.Parse(strings.NewReader(body))
			if err != nil {
				t.Fatalf("parse direct page: %v", err)
			}
			if countDescendants(document, "h1") != 1 || countDescendants(document, "h2") < 1 || countDescendants(document, "h3") != 1 || countDescendants(document, "h4") != 1 {
				t.Fatalf("direct page %s heading counts: h1=%d h2=%d h3=%d h4=%d", answerType, countDescendants(document, "h1"), countDescendants(document, "h2"), countDescendants(document, "h3"), countDescendants(document, "h4"))
			}
		})
	}
}

type fixedPageConformanceEngine struct {
	*search.BaseEngine
	result model.SearchResult
}

func (e fixedPageConformanceEngine) Search(context.Context, *model.Query) ([]model.SearchResult, error) {
	return []model.SearchResult{e.result}, nil
}

func TestCustomSecurityPolicyPageUsesSanitizedMarkdown(t *testing.T) {
	s := newTestServer(t)
	previousPolicy := s.config.Web.Security.Policy
	defer func() { s.config.Web.Security.Policy = previousPolicy }()
	s.config.Web.Security.Policy = "Custom disclosure policy.\n\n<script>alert(1)</script>\n\n[Safe link](https://policy.example.test)"
	router := s.setupRoutes()
	response := httptest.NewRecorder()
	router.ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/server/security/policy", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET custom security policy status = %d, want %d", response.Code, http.StatusOK)
	}
	body := response.Body.String()
	assertServerPageConformance(t, "/server/security/policy custom", body, true)
	if strings.Contains(body, "<script>alert(1)</script>") || strings.Contains(body, "javascript:") || !strings.Contains(body, "Custom disclosure policy.") {
		t.Errorf("custom security policy render safety failed: custom=%v injected-script=%v javascript=%v", strings.Contains(body, "Custom disclosure policy."), strings.Contains(body, "<script>alert(1)</script>"), strings.Contains(body, "javascript:"))
	}
	if !strings.Contains(body, `href="https://policy.example.test" rel="noopener noreferrer nofollow ugc"`) {
		t.Errorf("custom security policy safe Markdown link is missing security attributes: %s", body)
	}
}

func TestPreferencesSyncMalformedFormUsesNoStoreRedirect(t *testing.T) {
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/server/preferences/sync?redirect=%2Fserver%2Fpreferences%2Ftools", strings.NewReader("%"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	s.handlePreferencesSync(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("malformed preference sync POST status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	if got := response.Header().Get("Location"); got != "/server/preferences/tools" {
		t.Errorf("malformed preference sync redirect = %q, want validated local path", got)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("malformed preference sync Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
	}
	if strings.Contains(response.Body.String(), "invalid URL escape") || strings.Contains(response.Body.String(), "ParseForm") {
		t.Errorf("malformed preference sync response exposed a parser error: %q", response.Body.String())
	}
}

type emptyPageConformanceEngine struct {
	*queryCaptureEngine
}

func (emptyPageConformanceEngine) Search(context.Context, *model.Query) ([]model.SearchResult, error) {
	return nil, nil
}

func TestPrivacyRetentionUsesResolvedLanguage(t *testing.T) {
	s := newTestServer(t)
	s.config.Privacy.Retention.Period = map[string]any{
		"fr":      "Durée de conservation localisée.",
		"default": "Default retention period.",
	}
	router := s.setupRoutes()
	request := newHTMLPageRequest(http.MethodGet, "/server/privacy?lang=fr", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/privacy?lang=fr status = %d, want %d", response.Code, http.StatusOK)
	}
	if !strings.Contains(response.Body.String(), "Durée de conservation localisée.") {
		t.Fatal("privacy page did not use the resolved-language retention text")
	}
}

func TestDPOPageSecurityLinkOnlyWhenNoPublicAddress(t *testing.T) {
	s := newTestServer(t)
	router := s.setupRoutes()
	for _, test := range []struct {
		name       string
		email      string
		wantSecURL bool
	}{
		{name: "email configured", email: "privacy@example.test"},
		{name: "no public address", wantSecURL: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s.config.Server.Contact.DPO.Email = test.email
			s.config.Server.Contact.General.Email = ""
			response := httptest.NewRecorder()
			router.ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/server/dpo", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("GET /server/dpo status = %d, want %d", response.Code, http.StatusOK)
			}
			got := strings.Contains(response.Body.String(), `href="/server/security"`)
			if got != test.wantSecURL {
				t.Errorf("security link present = %v, want %v", got, test.wantSecURL)
			}
			if !strings.Contains(response.Body.String(), `href="/server/privacy"`) {
				t.Error("DPO page must always link to the privacy page")
			}
		})
	}
}

func TestDefaultSecurityPolicyIncludesConfiguredScopeAndRequiredTerms(t *testing.T) {
	s := newTestServer(t)
	originalFQDN := s.config.Server.FQDN
	defer func() { s.config.Server.FQDN = originalFQDN }()
	s.config.Server.FQDN = "search.example.test,secondary.example.test"
	router := s.setupRoutes()
	request := newHTMLPageRequest(http.MethodGet, "http://search.example.test/server/security/policy", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/security/policy status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, required := range []string{
		"search.example.test", "secondary.example.test", "90 days", "Automated scanner output",
		"Missing best-practice headers", "stops once demonstrated", "/server/security",
	} {
		if !strings.Contains(response.Body.String(), required) {
			t.Errorf("default security policy omitted required content %q", required)
		}
	}
	manager := s.getI18nManager()
	markdown := defaultSecurityPolicyMarkdown("en", manager.Tf, "search.example.test", []string{"secondary.example.test"}, "example.onion", "example.b32.i2p")
	for _, required := range []string{"example.onion", "example.b32.i2p", "Automated scanner output", "Missing best-practice headers", "/server/security"} {
		if !strings.Contains(markdown, required) {
			t.Errorf("API default security policy omitted required content %q", required)
		}
	}
}

func TestAboutPageKeepsTaglineAndDescriptionDistinct(t *testing.T) {
	s := newTestServer(t)
	originalTagline := s.config.Branding.Tagline
	originalBrandDescription := s.config.Branding.Description
	originalDescription := s.config.Server.Description
	defer func() {
		s.config.Branding.Tagline = originalTagline
		s.config.Branding.Description = originalBrandDescription
		s.config.Server.Description = originalDescription
	}()
	s.config.Branding.Tagline = "Concise tagline"
	s.config.Branding.Description = "Long-form product description."
	s.config.Server.Description = "Fallback server description."
	response := httptest.NewRecorder()
	s.setupRoutes().ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/server/about", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/about status = %d, want %d", response.Code, http.StatusOK)
	}
	body := response.Body.String()
	if !strings.Contains(body, `<h1 class="page-title">About</h1>`) {
		t.Fatal("about page heading must name the page instead of repeating the brand")
	}
	if !strings.Contains(body, `<p class="tagline">Concise tagline</p>`) || !strings.Contains(body, `<p class="page-lead">Long-form product description.</p>`) {
		t.Fatal("about page must render configured tagline and description in distinct elements")
	}
	if strings.Contains(body, `tagline">Long-form product description.`) || strings.Contains(body, `<p class="page-lead">Fallback server description.</p>`) {
		t.Fatal("about page reused or replaced the distinct configured branding fields")
	}
	if !strings.Contains(body, `<a href="https://db-ip.com/">IP Geolocation by DB-IP</a>`) {
		t.Fatal("about page omitted the required DB-IP attribution")
	}
	if strings.Contains(body, "Number Resource Organization") || strings.Contains(body, "CC BY 4.0") {
		t.Fatal("about page attributed PDDL country and ASN data under an incorrect license")
	}
	if !strings.Contains(body, `<strong>Original content:</strong> Scourli branding assets are owned by the project owner and are public. No license or copyright is claimed.`) {
		t.Fatal("about page omitted the owner-provided branding asset provenance")
	}
	if !strings.Contains(body, "The Rules of the Internet records are original content owned by apimgr") {
		t.Fatal("about page omitted the owner-declared Rules of the Internet attribution")
	}
}

func TestSEOVerificationTagsRenderValidatedMetadata(t *testing.T) {
	s := newTestServer(t)
	previous := s.config.SEO.Verification
	previousDescription := s.config.Branding.Description
	t.Cleanup(func() {
		s.config.SEO.Verification = previous
		s.config.Branding.Description = previousDescription
	})
	s.config.Branding.Description = `safe</script><script>alert(1)</script>`
	s.config.SEO.Verification = config.SEOVerificationConfig{
		Google:    "google-code",
		Bing:      "BING123",
		Yandex:    "yandex123",
		Baidu:     "baidu123",
		Pinterest: "abc123",
		Facebook:  "facebook123",
		Custom: []config.SEOCustomVerificationTag{
			{Name: "norton-safeweb-site-verification", Content: `quoted<&"value`},
			{Property: "fb:app_id", Content: "123456789"},
		},
	}
	response := httptest.NewRecorder()
	s.setupRoutes().ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/server/about", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/about status = %d, want %d", response.Code, http.StatusOK)
	}
	body := response.Body.String()
	for _, want := range []string{
		`<meta name="google-site-verification" content="google-code">`,
		`<meta name="msvalidate.01" content="BING123">`,
		`<meta name="yandex-verification" content="yandex123">`,
		`<meta name="baidu-site-verification" content="baidu123">`,
		`<meta name="p:domain_verify" content="abc123">`,
		`<meta property="fb:domain_verification" content="facebook123">`,
		`<meta name="norton-safeweb-site-verification"`,
		`<meta property="fb:app_id" content="123456789">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("SEO verification metadata missing %q", want)
		}
	}
	if strings.Contains(body, `content="quoted<&"value"`) {
		t.Fatal("custom verification content was not escaped in HTML attributes")
	}
	if strings.Contains(body, `</script><script>alert(1)</script>`) {
		t.Fatal("structured data allowed a description to terminate its script element")
	}
	start := strings.Index(body, `<script type="application/ld+json">`)
	if start < 0 {
		t.Fatal("page has no JSON-LD structured data")
	}
	start += len(`<script type="application/ld+json">`)
	end := strings.Index(body[start:], `</script>`)
	if end < 0 {
		t.Fatal("JSON-LD script element is not closed")
	}
	var structured map[string]string
	if err := json.Unmarshal([]byte(body[start:start+end]), &structured); err != nil {
		t.Fatalf("JSON-LD is invalid JSON: %v", err)
	}
	if structured["@context"] != "https://schema.org" || structured["@type"] != "WebSite" || structured["description"] != s.config.Branding.Description || structured["url"] == "" {
		t.Fatalf("JSON-LD fields = %#v", structured)
	}
}

func TestSEOIndexingFailsClosedOutsidePublicPages(t *testing.T) {
	s := newTestServer(t)
	router := s.setupRoutes()
	for _, test := range []struct {
		path      string
		wantIndex bool
	}{
		{path: "/server/about", wantIndex: true},
		{path: "/server/contact?type=privacy"},
		{path: "/server/preferences"},
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, newHTMLPageRequest(http.MethodGet, test.path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want %d", test.path, response.Code, http.StatusOK)
		}
		body := response.Body.String()
		if test.wantIndex {
			if !strings.Contains(body, `<meta name="robots" content="index,follow">`) || response.Header().Get("X-Robots-Tag") != "" {
				t.Errorf("public page %s is not indexable", test.path)
			}
			continue
		}
		if !strings.Contains(body, `<meta name="robots" content="noindex,nofollow">`) || response.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
			t.Errorf("non-public page %s is missing noindex directives", test.path)
		}
	}

	s.config.SEO.NoIndex = true
	response := httptest.NewRecorder()
	router.ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/server/about", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `<meta name="robots" content="noindex,nofollow">`) || response.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Error("site-wide noindex setting did not mark public pages as non-indexable")
	}
}

func TestTermsPageUsesRequiredFiveSectionDefault(t *testing.T) {
	s := newTestServer(t)
	response := httptest.NewRecorder()
	s.setupRoutes().ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/server/terms", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/terms status = %d, want %d", response.Code, http.StatusOK)
	}
	body := response.Body.String()
	for _, required := range []string{
		`id="terms-acceptance-heading"`,
		`id="terms-acceptable-use-heading"`,
		`id="terms-liability-heading"`,
		`id="terms-changes-heading"`,
		`id="terms-governing-law-heading"`,
		`The current text on this page applies from the moment it is published.`,
		`/server/security/policy`,
		`The laws of the United States apply without regard to conflict-of-law rules`,
	} {
		if !strings.Contains(body, required) {
			t.Errorf("default terms page omitted required content %q", required)
		}
	}
	if strings.Contains(body, `id="terms-description-heading"`) || strings.Contains(body, `id="terms-user-conduct-heading"`) || strings.Contains(body, `Last updated:`) {
		t.Fatal("default terms page contains legacy sections or an unsupported last-updated claim")
	}
}

func TestHelpOverlayAccessSectionsRequirePublishedAddresses(t *testing.T) {
	s := newTestServer(t)
	originalTorEnabled := s.config.Server.Tor.Enabled
	originalTorExpose := s.config.Server.Tor.Expose
	originalI2PExpose := s.config.Server.I2P.Expose
	defer func() {
		s.config.Server.Tor.Enabled = originalTorEnabled
		s.config.Server.Tor.Expose = originalTorExpose
		s.config.Server.I2P.Expose = originalI2PExpose
	}()
	render := func(t *testing.T, withAddresses bool) string {
		t.Helper()
		s.config.Server.Tor.Enabled = withAddresses
		s.config.Server.Tor.Expose = withAddresses
		s.config.Server.I2P.Expose = withAddresses
		request := newHTMLPageRequest(http.MethodGet, "/server/help", nil)
		response := httptest.NewRecorder()
		data := s.newPageData(response, request, "", "help")
		data.Title = s.getI18nManager().T(data.Lang, "help.page_title")
		data.Data = map[string]interface{}{"helpPages": s.helpPages(request), "bangs": s.bangManager.GetAll()}
		if withAddresses {
			data.TorEnabled = true
			data.TorRunning = true
			data.I2PEnabled = true
			data.I2PRunning = true
			data.OnionAddress = "exampleonionaddress.onion"
			data.I2PAddress = "exampleb32address.b32.i2p"
		}
		if err := s.renderer.Render(response, "help", data); err != nil {
			t.Fatalf("render help page: %v", err)
		}
		return response.Body.String()
	}

	off := render(t, false)
	if strings.Contains(off, `id="tor-access"`) || strings.Contains(off, `id="i2p-access"`) {
		t.Fatal("overlay access sections must be hidden when no published address is available")
	}
	if strings.Contains(off, `</strong>`) == false || strings.Contains(off, `</strong></span>`) {
		t.Fatal("help privacy list markup must close its strong elements correctly")
	}
	on := render(t, true)
	for _, required := range []string{
		`id="tor-access"`, `id="i2p-access"`, `exampleonionaddress.onion`, `exampleb32address.b32.i2p`,
		`class="code-block"`, `data-copy="exampleonionaddress.onion"`, `data-copy="exampleb32address.b32.i2p"`,
		`id="troubleshooting"`,
	} {
		if !strings.Contains(on, required) {
			t.Errorf("help page with published overlay addresses omitted %q", required)
		}
	}
}

func TestOwnerTokenPageHasPrimaryRevokeConfirmation(t *testing.T) {
	s := newTestServer(t)
	_, token, err := s.ownerManager.IssueWithSource(context.Background(), "issue")
	if err != nil {
		t.Fatalf("IssueWithSource() error = %v", err)
	}
	if _, err := s.ownerManager.Resolve(context.Background(), token); err != nil {
		t.Fatalf("newly issued primary token did not resolve: %v", err)
	}
	router := s.setupRoutes()
	request := newHTMLPageRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: token})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/preferences/tokens status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, required := range []string{
		`id="revoke-primary"`, `id="revoke-primary-popover"`,
		`action="/server/preferences/token/revoke"`, `name="confirm"`,
		`class="responsive-grid responsive-grid-desktop"`,
		`class="responsive-grid responsive-grid-tablet"`,
		`class="section-card owner-token-card responsive-grid-left"`,
		`class="section-card owner-token-linked-column responsive-grid-right"`,
	} {
		if !strings.Contains(response.Body.String(), required) {
			t.Errorf("owner token page is missing %q", required)
		}
	}
	if !strings.Contains(response.Body.String(), token[len(token)-4:]) {
		t.Error("primary confirmation copy does not name the current token's last four characters")
	}
	if !strings.Contains(response.Body.String(), `class="empty-state"`) || !strings.Contains(response.Body.String(), `href="#create-token"`) {
		t.Error("owner token page is missing the linked-token empty state and next action")
	}
	body := response.Body.String()
	orderedCards := []string{`id="primary"`, `id="linked-tokens"`, `id="create-token"`, `id="this-browser"`, `id="revoke-primary"`}
	previous := -1
	for _, marker := range orderedCards {
		position := strings.Index(body, marker)
		if position < 0 || position <= previous {
			t.Errorf("owner token cards do not follow the required order at %s", marker)
			break
		}
		previous = position
	}
}

func TestOperatorOwnerTokenPageHidesPrimaryActionsAndRestoreReplacesCookie(t *testing.T) {
	s := newTestServer(t)
	ctx := context.Background()
	if err := s.ownerManager.EnsureSystemOwner(ctx); err != nil {
		t.Fatalf("initialize system owner: %v", err)
	}
	previousOperatorToken := s.config.GetServerSettingsSnapshot().Token
	operatorToken := "adm_" + "Abcdefgh23456789Abcdefgh23456789"
	s.config.Server.Token = operatorToken
	t.Cleanup(func() { s.config.Server.Token = previousOperatorToken })
	otherIdentity, otherToken, err := s.ownerManager.IssueWithSource(ctx, "issue")
	if err != nil {
		t.Fatalf("issue another owner's primary token: %v", err)
	}
	router := s.setupRoutes()
	request := newHTMLPageRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: operatorToken})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("operator token page status = %d, want %d", response.Code, http.StatusOK)
	}
	body := response.Body.String()
	if !strings.Contains(body, "adm_••") || !strings.Contains(body, operatorToken[len(operatorToken)-4:]) {
		t.Fatal("operator token page did not show the masked operator primary")
	}
	for _, action := range []string{
		`action="/server/preferences/token/reveal"`,
		`action="/server/preferences/token/rotate"`,
		`action="/server/preferences/token/revoke"`,
	} {
		if strings.Contains(body, action) {
			t.Errorf("operator token page exposes primary action %s", action)
		}
	}
	form := url.Values{"owner_token": {operatorToken}}
	restoreRequest := httptest.NewRequest(http.MethodPost, "/server/preferences/token/restore", strings.NewReader(form.Encode()))
	restoreRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	restoreRequest.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: otherToken})
	restoreResponse := httptest.NewRecorder()
	s.handleOwnerRestore(restoreResponse, restoreRequest)
	if restoreResponse.Code != http.StatusSeeOther {
		t.Fatalf("operator restore status = %d, want %d", restoreResponse.Code, http.StatusSeeOther)
	}
	restored := false
	for _, cookie := range restoreResponse.Result().Cookies() {
		if cookie.Name == ownerTokenCookie && cookie.Value == operatorToken {
			restored = true
		}
	}
	if !restored {
		t.Fatal("operator restore did not replace the saved owner cookie")
	}
	tokens := database.ServerTableName(s.dbManager.ServerDB(), "api_tokens")
	var existingOwnerTokens, systemTokens int
	if err := s.dbManager.ServerDB().QueryRow(ctx, "SELECT COUNT(*) FROM "+tokens+" WHERE owner_id = ?", otherIdentity.OwnerID).Scan(&existingOwnerTokens); err != nil {
		t.Fatalf("count original owner's tokens: %v", err)
	}
	if err := s.dbManager.ServerDB().QueryRow(ctx, "SELECT COUNT(*) FROM "+tokens+" WHERE owner_id = ?", "system").Scan(&systemTokens); err != nil {
		t.Fatalf("count system-owner tokens: %v", err)
	}
	if existingOwnerTokens != 1 || systemTokens != 0 {
		t.Fatalf("owner token counts after operator restore = %d and %d; want 1 and 0", existingOwnerTokens, systemTokens)
	}
}

func TestOwnerTokenCreationUsesOneUseViewCookie(t *testing.T) {
	s := newTestServer(t)
	router := s.setupRoutes()
	initialRequest := newHTMLPageRequest(http.MethodGet, "/server/preferences/tokens", nil)
	initial := httptest.NewRecorder()
	router.ServeHTTP(initial, initialRequest)
	if initial.Code != http.StatusOK {
		t.Fatalf("GET /server/preferences/tokens status = %d, want %d", initial.Code, http.StatusOK)
	}
	csrfToken := conformanceInputValue(t, initial.Body.String(), "csrf_token")
	csrfCookieName := s.config.Server.Security.CSRF.CookieName
	if csrfCookieName == "" {
		csrfCookieName = "csrf_token"
	}
	var csrfCookie *http.Cookie
	for _, cookie := range initial.Result().Cookies() {
		if cookie.Name == csrfCookieName {
			csrfCookie = cookie
			break
		}
	}
	if csrfCookie == nil {
		t.Fatalf("GET /server/preferences/tokens did not set CSRF cookie %q", csrfCookieName)
	}
	form := url.Values{}
	csrfField := s.config.Server.Security.CSRF.FieldName
	if csrfField == "" {
		csrfField = "csrf_token"
	}
	form.Set(csrfField, csrfToken)
	request := contentNegotiationRequest(http.MethodPost, "/server/preferences/token/create", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.RemoteAddr = initialRequest.RemoteAddr
	request.AddCookie(csrfCookie)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("POST /server/preferences/token/create status = %d, want %d; body=%q", response.Code, http.StatusSeeOther, response.Body.String())
	}
	if got := response.Header().Get("Location"); got != "/server/preferences/tokens#primary" {
		t.Fatalf("create redirect = %q, want token page primary anchor", got)
	}
	var ownerCookie, viewCookie *http.Cookie
	for _, cookie := range response.Result().Cookies() {
		switch cookie.Name {
		case ownerTokenCookie:
			ownerCookie = cookie
		case ownerTokenViewCookie:
			viewCookie = cookie
		}
	}
	if ownerCookie == nil || ownerCookie.Value == "" || viewCookie == nil {
		t.Fatalf("create response missing owner/view cookies: owner=%v view=%v", ownerCookie != nil, viewCookie != nil)
	}
	if !strings.HasPrefix(viewCookie.Value, "primary.") || viewCookie.Value == ownerCookie.Value || !viewCookie.HttpOnly || viewCookie.SameSite != http.SameSiteStrictMode || viewCookie.Path != "/server/preferences/tokens" || viewCookie.MaxAge != 60 {
		t.Fatalf("invalid one-use view cookie: %+v", viewCookie)
	}
	if strings.Contains(response.Header().Get("Location"), ownerCookie.Value) || strings.Contains(response.Body.String(), ownerCookie.Value) {
		t.Fatal("raw primary token appeared in the redirect or response body")
	}
	if got := s.verifyOwnerTokenView(newHTMLPageRequest(http.MethodGet, "/alerts/created", nil), viewCookie.Value, "/alerts/created"); got != "" {
		t.Fatalf("token-view cookie was accepted for a different destination page: %q", got)
	}

	headViewRequest := newHTMLPageRequest(http.MethodHead, "/server/preferences/tokens", nil)
	headViewRequest.AddCookie(ownerCookie)
	headViewRequest.AddCookie(viewCookie)
	revealsBeforeHead := ownerTokenRevealAuditCount(t, s)
	tokenUsedBeforeHead, ownerSeenBeforeHead := ownerTokenTouchState(t, s, ownerCookie.Value)
	headViewResponse := httptest.NewRecorder()
	router.ServeHTTP(headViewResponse, headViewRequest)
	if headViewResponse.Code != http.StatusOK || headViewResponse.Body.Len() != 0 || len(headViewResponse.Result().Cookies()) != 0 {
		t.Fatalf("HEAD /server/preferences/tokens response = status %d, body %q, cookies %v", headViewResponse.Code, headViewResponse.Body.String(), headViewResponse.Result().Cookies())
	}
	if headViewResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HEAD token-view response Cache-Control = %q, want no-store", headViewResponse.Header().Get("Cache-Control"))
	}
	if got := ownerTokenRevealAuditCount(t, s); got != revealsBeforeHead {
		t.Fatalf("HEAD /server/preferences/tokens recorded %d token reveals, want none", got-revealsBeforeHead)
	}
	tokenUsedAfterHead, ownerSeenAfterHead := ownerTokenTouchState(t, s, ownerCookie.Value)
	if tokenUsedAfterHead != tokenUsedBeforeHead || ownerSeenAfterHead != ownerSeenBeforeHead {
		t.Fatalf("HEAD changed owner activity: token last-used %#v -> %#v, owner last-seen %#v -> %#v", tokenUsedBeforeHead, tokenUsedAfterHead, ownerSeenBeforeHead, ownerSeenAfterHead)
	}

	viewRequest := newHTMLPageRequest(http.MethodGet, "/server/preferences/tokens", nil)
	viewRequest.AddCookie(ownerCookie)
	viewRequest.AddCookie(viewCookie)
	viewResponse := httptest.NewRecorder()
	router.ServeHTTP(viewResponse, viewRequest)
	if viewResponse.Code != http.StatusOK || !strings.Contains(viewResponse.Body.String(), ownerCookie.Value) {
		t.Fatalf("one-use token page did not render the issued token: status=%d", viewResponse.Code)
	}
	if viewResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("revealed token page Cache-Control = %q, want no-store", viewResponse.Header().Get("Cache-Control"))
	}
	cleared := false
	for _, cookie := range viewResponse.Result().Cookies() {
		if cookie.Name == ownerTokenViewCookie && cookie.MaxAge <= 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("token page did not clear the one-use view cookie")
	}

	replayRequest := newHTMLPageRequest(http.MethodGet, "/server/preferences/tokens", nil)
	replayRequest.AddCookie(ownerCookie)
	replayRequest.AddCookie(viewCookie)
	replayResponse := httptest.NewRecorder()
	router.ServeHTTP(replayResponse, replayRequest)
	if replayResponse.Code != http.StatusOK || strings.Contains(replayResponse.Body.String(), ownerCookie.Value) {
		t.Fatalf("replayed one-use view cookie revealed the token: status=%d", replayResponse.Code)
	}

	tamperedCookie := *viewCookie
	tamperedCookie.Value += "x"
	tamperedRequest := newHTMLPageRequest(http.MethodGet, "/server/preferences/tokens", nil)
	tamperedRequest.AddCookie(ownerCookie)
	tamperedRequest.AddCookie(&tamperedCookie)
	tamperedResponse := httptest.NewRecorder()
	router.ServeHTTP(tamperedResponse, tamperedRequest)
	if tamperedResponse.Code != http.StatusOK || strings.Contains(tamperedResponse.Body.String(), ownerCookie.Value) {
		t.Fatalf("tampered view cookie must not reveal the token: status=%d", tamperedResponse.Code)
	}

	reloadRequest := newHTMLPageRequest(http.MethodGet, "/server/preferences/tokens", nil)
	reloadRequest.AddCookie(ownerCookie)
	reloadResponse := httptest.NewRecorder()
	router.ServeHTTP(reloadResponse, reloadRequest)
	if reloadResponse.Code != http.StatusOK || strings.Contains(reloadResponse.Body.String(), ownerCookie.Value) {
		t.Fatalf("token reload must return to masked value: status=%d", reloadResponse.Code)
	}
}

func TestContactPageTypeSpecificForms(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	router := s.setupRoutes()

	for _, test := range []struct {
		path     string
		want     []string
		forbid   []string
		required []string
	}{
		{
			path:   "/server/contact",
			forbid: []string{"name", "email", "type", "reported_url", "reason", "copyrighted_work", "request_kind", "subject", "message", "captcha_answer"},
		},
		{
			path:     "/server/contact?type=abuse",
			want:     []string{"type", "name", "email", "reported_url", "reason", "subject", "message", "captcha_answer"},
			forbid:   []string{"copyrighted_work", "good_faith_statement", "accuracy_statement", "signature", "request_kind"},
			required: []string{"name", "email", "reported_url", "reason", "subject", "message", "captcha_answer"},
		},
		{
			path:     "/server/contact?type=dmca",
			want:     []string{"type", "name", "email", "reported_url", "copyrighted_work", "good_faith_statement", "accuracy_statement", "signature", "subject", "message", "captcha_answer"},
			forbid:   []string{"reason", "request_kind"},
			required: []string{"name", "email", "reported_url", "copyrighted_work", "good_faith_statement", "accuracy_statement", "signature", "subject", "message", "captcha_answer"},
		},
		{
			path:     "/server/contact?type=privacy",
			want:     []string{"type", "name", "email", "request_kind", "subject", "message", "captcha_answer"},
			forbid:   []string{"reported_url", "reason", "copyrighted_work", "good_faith_statement", "accuracy_statement", "signature"},
			required: []string{"name", "email", "request_kind", "subject", "message", "captcha_answer"},
		},
		{
			path:   "/server/contact?type=unknown",
			forbid: []string{"name", "email", "type", "reported_url", "reason", "copyrighted_work", "request_kind", "subject", "message", "captcha_answer"},
		},
	} {
		t.Run(test.path, func(t *testing.T) {
			request := newHTMLPageRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Accept", "text/html")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want %d", test.path, response.Code, http.StatusOK)
			}
			assertContactPageFormFields(t, response.Body.String(), test.want, test.forbid, test.required)
			if test.path == "/server/contact" || test.path == "/server/contact?type=unknown" {
				for _, chooserLink := range []string{
					`href="/server/contact?type=abuse"`,
					`href="/server/contact?type=dmca"`,
					`href="/server/contact?type=privacy"`,
				} {
					if !strings.Contains(response.Body.String(), chooserLink) {
						t.Errorf("contact chooser is missing %s", chooserLink)
					}
				}
				for _, sectionID := range []string{"contact-security-heading", "contact-abuse-heading"} {
					if got := strings.Count(response.Body.String(), `aria-labelledby="`+sectionID+`"`); got != 1 {
						t.Errorf("contact chooser section %q appears %d times, want exactly once", sectionID, got)
					}
				}
			}
			if strings.Contains(test.path, "type=abuse") || strings.Contains(test.path, "type=dmca") {
				if !strings.Contains(response.Body.String(), "https://example.com/...") {
					t.Errorf("GET %s did not show the request host in the reported-URL help text", test.path)
				}
			}
		})
	}
}

func TestContactExternalCaptchaHasNoJSFallbackChallenge(t *testing.T) {
	s := newTestServer(t)
	previousCaptcha := s.config.Server.Pages.Contact.Captcha
	previousSiteKey := s.config.Server.Pages.Contact.CaptchaSiteKey
	previousSecret := s.config.Server.Pages.Contact.CaptchaSecret
	defer func() {
		s.config.Server.Pages.Contact.Captcha = previousCaptcha
		s.config.Server.Pages.Contact.CaptchaSiteKey = previousSiteKey
		s.config.Server.Pages.Contact.CaptchaSecret = previousSecret
	}()
	s.config.Server.Pages.Contact.Captcha = "recaptcha"
	s.config.Server.Pages.Contact.CaptchaSiteKey = "public-site-key"
	s.config.Server.Pages.Contact.CaptchaSecret = "server-secret"
	router := s.setupRoutes()
	request := newHTMLPageRequest(http.MethodGet, "/server/contact?type=privacy", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/contact with reCAPTCHA status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, expected := range []string{
		`class="g-recaptcha"`,
		`<noscript>`,
		`name="captcha_id"`,
		`name="captcha_answer"`,
	} {
		if !strings.Contains(response.Body.String(), expected) {
			t.Errorf("reCAPTCHA contact form is missing no-JavaScript fallback element %q", expected)
		}
	}
	if strings.Contains(response.Body.String(), `src="https://www.google.com/recaptcha/api.js"`) || strings.Contains(response.Body.String(), `src="https://js.hcaptcha.com/1/api.js"`) {
		t.Fatal("contact page rendered an extra CAPTCHA script element instead of using the shared app module")
	}

	form := url.Values{
		"captcha_id":     {conformanceInputValue(t, response.Body.String(), "captcha_id")},
		"captcha_answer": {conformanceCaptchaAnswer(t, response.Body.String())},
	}
	verifyRequest := httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form.Encode()))
	verifyRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if !s.verifyConfiguredContactCaptcha(verifyRequest) {
		t.Error("configured reCAPTCHA mode rejected a valid simple no-JavaScript fallback proof")
	}
}

func conformanceCaptchaAnswer(t *testing.T, body string) string {
	t.Helper()
	question := regexp.MustCompile(`What is (\d+) ([+-]) (\d+)\?`).FindStringSubmatch(stdhtml.UnescapeString(body))
	if len(question) != 4 {
		start := strings.Index(body, "<noscript")
		end := min(len(body), start+300)
		if start < 0 {
			start, end = 0, min(len(body), 300)
		}
		t.Fatalf("contact form has no parseable English arithmetic challenge: %q", body[start:end])
	}
	left, err := strconv.Atoi(question[1])
	if err != nil {
		t.Fatalf("parse CAPTCHA operand: %v", err)
	}
	right, err := strconv.Atoi(question[3])
	if err != nil {
		t.Fatalf("parse CAPTCHA operand: %v", err)
	}
	if question[2] == "-" {
		return strconv.Itoa(left - right)
	}
	return strconv.Itoa(left + right)
}

func TestContactTypeSurvivesReviewEdit(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	previousCaptcha := s.config.Server.Pages.Contact.Captcha
	s.config.Server.Pages.Contact.Captcha = "simple"
	defer func() { s.config.Server.Pages.Contact.Captcha = previousCaptcha }()
	s.config.Server.Pages.Contact.Antispam.MinFillSeconds = 0
	router := s.setupRoutes()
	get := httptest.NewRecorder()
	request := newHTMLPageRequest(http.MethodGet, "http://example.com/server/contact?type=dmca", nil)
	router.ServeHTTP(get, request)
	if get.Code != http.StatusOK {
		t.Fatalf("GET DMCA form status = %d, want %d", get.Code, http.StatusOK)
	}
	csrfToken := conformanceInputValue(t, get.Body.String(), "csrf_token")
	contactDocument, err := xhtml.Parse(strings.NewReader(get.Body.String()))
	if err != nil {
		t.Fatalf("parse DMCA form page: %v", err)
	}
	contactForm := findHTMLNode(contactDocument, "form", "class", "section-card contact-form")
	if contactForm == nil {
		t.Fatal("non-committing contact form is missing")
	}
	csrfCookieName := s.config.Server.Security.CSRF.CookieName
	if csrfCookieName == "" {
		csrfCookieName = "csrf_token"
	}
	var csrfCookie *http.Cookie
	for _, cookie := range get.Result().Cookies() {
		if cookie.Name == csrfCookieName {
			csrfCookie = cookie
			break
		}
	}
	if csrfCookie == nil {
		t.Fatalf("GET DMCA form did not issue %q cookie", csrfCookieName)
	}
	csrfField := s.config.Server.Security.CSRF.FieldName
	if csrfField == "" {
		csrfField = "csrf_token"
	}
	form := url.Values{
		csrfField:              {csrfToken},
		"website":              {""},
		"form_token":           {conformanceInputValue(t, get.Body.String(), "form_token")},
		"captcha_id":           {conformanceInputValue(t, get.Body.String(), "captcha_id")},
		"captcha_answer":       {conformanceCaptchaAnswer(t, get.Body.String())},
		"type":                 {"dmca"},
		"name":                 {"Example Reporter"},
		"email":                {"reporter@example.test"},
		"reported_url":         {"https://example.com/server/security"},
		"copyrighted_work":     {"Example work"},
		"good_faith_statement": {"true"},
		"accuracy_statement":   {"true"},
		"signature":            {"Example Reporter"},
		"subject":              {"Copyright notice"},
		"message":              {"The reported page contains this work."},
	}
	post := func(values url.Values) *httptest.ResponseRecorder {
		req := contentNegotiationRequest(http.MethodPost, "http://example.com/server/contact", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("Accept", "text/html")
		req.AddCookie(csrfCookie)
		req.RemoteAddr = request.RemoteAddr
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)
		return recorder
	}
	review := post(form)
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), "Review your report") {
		t.Fatalf("POST DMCA submit status/body = %d/%q, want rendered review", review.Code, review.Body.String())
	}
	assertContactReviewSteps(t, review.Body.String())
	editForm := url.Values{}
	for key, values := range form {
		editForm[key] = append([]string(nil), values...)
	}
	editForm.Set("step", "edit")
	edit := post(editForm)
	if edit.Code != http.StatusOK {
		t.Fatalf("POST DMCA edit status = %d, want %d; body=%q", edit.Code, http.StatusOK, edit.Body.String())
	}
	assertContactPageFormFields(t, edit.Body.String(), []string{"type", "name", "email", "reported_url", "copyrighted_work", "good_faith_statement", "accuracy_statement", "signature", "subject", "message", "captcha_answer"}, []string{"reason", "request_kind"}, []string{"name", "email", "reported_url", "copyrighted_work", "good_faith_statement", "accuracy_statement", "signature", "subject", "message", "captcha_answer"})
	if !strings.Contains(edit.Body.String(), `value="Example Reporter"`) {
		t.Error("edited DMCA form did not preserve submitted values")
	}
}

func assertContactReviewSteps(t *testing.T, body string) {
	t.Helper()
	document, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse contact review: %v", err)
	}
	forms := make([]*xhtml.Node, 0, 2)
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode && node.Data == "form" && htmlNodeAttributeValue(node, "action") == "/server/contact" {
			forms = append(forms, node)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(document)
	if len(forms) != 2 {
		t.Fatalf("contact review has %d forms, want confirm and edit forms", len(forms))
	}
	confirm := findHTMLNode(forms[0], "input", "value", "confirm") != nil
	edit := findHTMLNode(forms[1], "button", "value", "edit") != nil
	if !confirm || !edit {
		t.Fatalf("contact review steps are incorrect: confirm=%v edit=%v", confirm, edit)
	}
}

func assertContactHoneypotPattern(t *testing.T, body string) {
	t.Helper()
	document, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse contact page for honeypot conformance: %v", err)
	}
	input := findHTMLNode(document, "input", "id", "website")
	if input == nil {
		t.Fatal("contact form is missing its website honeypot")
	}
	container := input.Parent
	if container == nil || !hasHTMLAttribute(container, "aria-hidden", "true") || !strings.Contains(" "+htmlNodeAttributeValue(container, "class")+" ", " contact-honeypot ") {
		t.Fatal("website honeypot is not inside its aria-hidden contact-honeypot container")
	}
	if htmlNodeAttributeValue(input, "tabindex") != "-1" || htmlNodeAttributeValue(input, "autocomplete") != "off" {
		t.Errorf("website honeypot tabindex=%q autocomplete=%q; want -1 and off", htmlNodeAttributeValue(input, "tabindex"), htmlNodeAttributeValue(input, "autocomplete"))
	}
	for _, attribute := range input.Attr {
		if attribute.Key == "disabled" {
			t.Error("website honeypot must remain part of form submission")
		}
	}
	label := findHTMLNode(container, "label", "for", "website")
	if label == nil || strings.TrimSpace(textContent(label)) == "" {
		t.Error("website honeypot has no associated non-empty label")
	}
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if node != container && node != input && node.Type == xhtml.ElementNode {
			focusable := node.Data == "a" && nodeHasAttribute(node, "href") || node.Data == "button" || node.Data == "select" || node.Data == "textarea"
			if node.Data == "input" && htmlNodeAttributeValue(node, "type") != "hidden" {
				focusable = true
			}
			if focusable || nodeHasAttribute(node, "tabindex") {
				t.Errorf("aria-hidden honeypot contains another focusable element <%s>", node.Data)
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(container)
}

func assertContactPageFormFields(t *testing.T, body string, want, forbid, required []string) {
	t.Helper()
	document, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse contact page: %v", err)
	}
	main := findHTMLTag(document, "main")
	if main == nil {
		t.Fatal("contact page has no main element")
	}
	fields := make(map[string]bool)
	requiredFields := make(map[string]bool)
	missingSharedControls := make([]string, 0)
	forms := 0
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode && node.Data == "dialog" {
			return
		}
		if node.Type == xhtml.ElementNode {
			if node.Data == "form" {
				forms++
			}
			if node.Data == "input" || node.Data == "textarea" || node.Data == "select" {
				inputType := nodeAttribute(node, "type")
				if (node.Data != "input" || (inputType != "hidden" && inputType != "checkbox")) && !strings.Contains(" "+nodeAttribute(node, "class")+" ", " input ") {
					missingSharedControls = append(missingSharedControls, nodeAttribute(node, "name"))
				}
				for _, attribute := range node.Attr {
					if attribute.Key == "name" {
						fields[attribute.Val] = true
						if nodeHasAttribute(node, "required") {
							requiredFields[attribute.Val] = true
						}
					}
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(main)
	if len(want) == 0 && forms != 0 {
		t.Errorf("chooser rendered %d forms; want none", forms)
	}
	for _, name := range want {
		if !fields[name] {
			t.Errorf("contact form is missing required field %q", name)
		}
	}
	for _, name := range forbid {
		if fields[name] {
			t.Errorf("contact form rendered forbidden field %q", name)
		}
	}
	for _, name := range required {
		if !requiredFields[name] {
			t.Errorf("contact form field %q is missing the required attribute", name)
		}
	}
	if len(missingSharedControls) > 0 {
		t.Errorf("contact form controls lack the shared input class: %s", strings.Join(missingSharedControls, ", "))
	}
}

func findHTMLTag(root *xhtml.Node, tag string) *xhtml.Node {
	if root.Type == xhtml.ElementNode && root.Data == tag {
		return root
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if match := findHTMLTag(child, tag); match != nil {
			return match
		}
	}
	return nil
}

func nodeText(node *xhtml.Node) string {
	if node == nil {
		return ""
	}
	if node.Type == xhtml.TextNode {
		return node.Data
	}
	var text strings.Builder
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		text.WriteString(nodeText(child))
	}
	return text.String()
}

func assertHealthPageStructure(t *testing.T, html string) {
	t.Helper()
	if strings.Contains(html, "health.check.unknown") {
		t.Error("health page rendered the generic unknown-check label")
	}
	if !strings.Contains(html, "<title>"+config.ProjectName+" - Health Status</title>") {
		t.Error("health page is missing its page-specific document title")
	}
	if got := strings.Count(html, `class="info-list`); got != 3 {
		t.Errorf("health page has %d info-list blocks, want 3 for version, runtime and stats", got)
	}
	for _, marker := range []string{`class="info-list stats-grid"`, `<a href="">Refresh</a>`, `Last checked: <time datetime=`, `<template id="health-auto-refresh-template"><p class="auto-refresh">Auto-refreshing in <span id="countdown">30</span>s`, `class="btn btn-secondary" data-health-refresh-toggle data-pause-label="Pause" data-resume-label="Resume" aria-pressed="false">Pause</button></p></template>`} {
		if !strings.Contains(html, marker) {
			t.Errorf("health page is missing refresh/statistics contract %q", marker)
		}
	}
	if !strings.Contains(html, `class="feature-list"`) {
		t.Error("health page is missing the required feature list")
	}
	if !strings.Contains(html, "Cache fallback") {
		t.Error("health page is missing the cache fallback feature state")
	}
	if !strings.Contains(html, `class="table-wrapper"`) || !strings.Contains(html, `class="data-table"`) {
		t.Error("health checks must use the shared wrapped data table")
	}
	document, err := xhtml.Parse(strings.NewReader(html))
	if err != nil {
		t.Fatalf("parse health page: %v", err)
	}
	table := findHTMLClassNode(document, "data-table")
	if table == nil {
		t.Fatal("health page is missing its component status table")
	}
	tbody := findHTMLTag(table, "tbody")
	if tbody == nil {
		t.Fatal("health component table is missing its body")
	}
	for row := tbody.FirstChild; row != nil; row = row.NextSibling {
		if row.Type != xhtml.ElementNode || row.Data != "tr" {
			continue
		}
		var cells []*xhtml.Node
		for cell := row.FirstChild; cell != nil; cell = cell.NextSibling {
			if cell.Type == xhtml.ElementNode && cell.Data == "td" {
				cells = append(cells, cell)
			}
		}
		if len(cells) != 2 {
			t.Errorf("health component row has %d cells, want 2", len(cells))
			continue
		}
		status := findHTMLClassNode(cells[1], "status")
		if status == nil {
			t.Errorf("health component %q has no status span", strings.TrimSpace(nodeText(cells[0])))
			continue
		}
		className := htmlNodeAttributeValue(status, "class")
		wantIcon := map[string]string{"status status-ok": "✅", "status status-warning": "⚠️", "status status-error": "❌"}[className]
		if wantIcon == "" || !strings.HasPrefix(strings.TrimSpace(nodeText(status)), wantIcon) {
			t.Errorf("health component %q status class/text = %q / %q; want one status class and its icon", strings.TrimSpace(nodeText(cells[0])), className, strings.TrimSpace(nodeText(status)))
		}
	}
	stats := findHTMLClassNode(document, "stats-grid")
	if stats == nil {
		t.Fatal("health page is missing the statistics grid")
	}
	statCount := 0
	var checkStatLabels func(*xhtml.Node)
	checkStatLabels = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode && node.Data == "dt" {
			statCount++
			label := strings.TrimSpace(nodeText(node))
			if !strings.HasPrefix(label, "📥") && !strings.HasPrefix(label, "📅") && !strings.HasPrefix(label, "🔌") && !strings.HasPrefix(label, "📊") {
				t.Errorf("health statistic label has no required emoji: %q", label)
			}
			if strings.HasSuffix(label, ":") {
				t.Errorf("health statistic label ends with a colon: %q", label)
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			checkStatLabels(child)
		}
	}
	checkStatLabels(stats)
	if statCount < 3 {
		t.Errorf("health statistics grid has %d labels, want at least 3", statCount)
	}
	if got := strings.Count(html, `class="section-card-title"`); got < 5 || got > 7 {
		t.Errorf("health page has %d section-card title hooks, want 5 base sections and at most 2 conditional sections", got)
	}
	for _, forbidden := range []string{`class="component-list"`, `class="health-info"`, `class="info-row"`} {
		if strings.Contains(html, forbidden) {
			t.Errorf("health page still renders obsolete page-specific structure %q", forbidden)
		}
	}
}

func assertSharedPageComponents(t *testing.T, path, html string) {
	t.Helper()
	var required []string
	switch path {
	case "/":
		required = []string{`class="search-form home-search search-form--lead"`, `class="search-box"`, `class="category-tabs"`, `id="advanced-search-fallback"`}
		document, err := xhtml.Parse(strings.NewReader(html))
		if err != nil {
			t.Fatalf("parse homepage for tool placement: %v", err)
		}
		searchForm := findHTMLClassNode(document, "home-search")
		if searchForm == nil {
			t.Fatal("homepage is missing its lead search form")
		}
		for parent := searchForm.Parent; parent != nil; parent = parent.Parent {
			if parent.Type == xhtml.ElementNode && hasClass(htmlNodeAttribute(parent, "class"), "section-card") {
				t.Fatal("homepage wrapped the search tool in a section card")
			}
		}
	case "/server/about":
		required = []string{`class="section-card"`, `class="hub-list"`, `class="info-list"`}
	case "/server/help":
		required = []string{`class="section-card"`, `class="hub-list"`, `class="hub-link"`}
	case "/server/security/thanks":
		required = []string{`class="section-card"`, `class="empty-state"`, `class="btn btn-secondary"`}
	case "/server/preferences":
		required = []string{`class="input"`, `class="toggle"`, `popover-panel`, `class="hub-list"`}
	case "/server/preferences/tokens":
		required = []string{`class="section-card`}
	case "/server/preferences/tools":
		required = []string{`id="custom-bangs-empty-state"`, `class="empty-state-icon"`, `href="#add-custom-bang"`}
	case "/alerts/new":
		required = []string{`aria-labelledby="alert-create-heading"`, `class="input"`, `class="btn btn-primary"`}
	}
	for _, component := range required {
		if !strings.Contains(html, component) {
			t.Errorf("GET %s is missing shared component %q", path, component)
		}
	}
}

func TestDefaultPublicFooterIncludesRequiredLinks(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.setupRoutes().ServeHTTP(response, newHTMLPageRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("render homepage: status = %d, want %d", response.Code, http.StatusOK)
	}
	document, err := xhtml.Parse(strings.NewReader(response.Body.String()))
	if err != nil {
		t.Fatalf("parse homepage: %v", err)
	}
	for _, link := range []struct {
		path  string
		label string
	}{
		{path: "/server/about", label: "About"},
		{path: "/server/privacy", label: "Privacy Policy"},
		{path: "/server/terms", label: "Terms"},
		{path: "/server/help", label: "Help"},
		{path: "/server/docs/swagger", label: "API"},
		{path: NewPageData(server.config, "", "home").DocsURL, label: "Docs"},
	} {
		anchor := findHTMLNode(document, "a", "href", link.path)
		label := ""
		if anchor != nil {
			label = strings.TrimSpace(nodeText(anchor))
		}
		if label != link.label {
			t.Errorf("footer link %q = %q, want %q", link.path, label, link.label)
		}
	}
}

func TestPublicFooterOmitsDocsWithoutCanonicalURL(t *testing.T) {
	server := newTestServer(t)
	data := NewPageData(server.config, "", "home")
	data.DocsURL = ""

	var rendered strings.Builder
	if err := server.renderer.RenderContext(context.Background(), &rendered, "index", data); err != nil {
		t.Fatalf("render homepage without a docs URL: %v", err)
	}
	document, err := xhtml.Parse(strings.NewReader(rendered.String()))
	if err != nil {
		t.Fatalf("parse homepage without a docs URL: %v", err)
	}
	if anchor := findHTMLNode(document, "a", "href", "https://apimgr.github.io/scourli/"); anchor != nil {
		t.Fatal("footer rendered a Docs link without a canonical docs URL")
	}
	if strings.Contains(nodeText(findHTMLNode(document, "footer", "class", "site-footer")), "Docs") {
		t.Fatal("footer rendered Docs text without a canonical docs URL")
	}
}

func assertPreferenceSectionsVisible(t *testing.T, html string) {
	t.Helper()
	document, err := xhtml.Parse(strings.NewReader(html))
	if err != nil {
		t.Fatalf("parse preferences page: %v", err)
	}
	sections := 0
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode && node.Data == "section" && hasClass(nodeAttribute(node, "class"), "section-card") {
			sections++
			if nodeHasAttribute(node, "hidden") {
				t.Errorf("preferences section %q is hidden in the rendered page", nodeAttribute(node, "aria-labelledby"))
			}
			if nodeAttribute(node, "aria-hidden") == "true" {
				t.Errorf("preferences section %q is hidden from assistive technology", nodeAttribute(node, "aria-labelledby"))
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(document)
	if sections < 7 {
		t.Errorf("preferences page renders %d visible sections, want at least 7", sections)
	}
	for _, staleHook := range []string{"data-preference-tabs", "data-preference-tab-panel", "preferences-tab-"} {
		if strings.Contains(html, staleHook) {
			t.Errorf("preferences page still renders obsolete tab hook %q", staleHook)
		}
	}
}

func nodeAttribute(node *xhtml.Node, name string) string {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return attribute.Val
		}
	}
	return ""
}

func nodeHasAttribute(node *xhtml.Node, name string) bool {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return true
		}
	}
	return false
}

func conformanceInputValue(t *testing.T, body, name string) string {
	t.Helper()
	document, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse page form: %v", err)
	}
	var value string
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if value != "" {
			return
		}
		if node.Type == xhtml.ElementNode && node.Data == "input" && hasHTMLAttribute(node, "name", name) {
			for _, attribute := range node.Attr {
				if attribute.Key == "value" {
					value = attribute.Val
					return
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(document)
	if value == "" {
		t.Fatalf("page has no input value for %q", name)
	}
	return value
}

func conformanceLinkPath(t *testing.T, body, prefix string) string {
	t.Helper()
	document, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse page links: %v", err)
	}
	var path string
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if path != "" {
			return
		}
		if node.Type == xhtml.ElementNode && node.Data == "a" {
			for _, attribute := range node.Attr {
				if attribute.Key != "href" {
					continue
				}
				parsed, parseErr := url.Parse(attribute.Val)
				if parseErr == nil && strings.HasPrefix(parsed.Path, prefix) {
					path = parsed.RequestURI()
					return
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(document)
	if path == "" {
		t.Fatalf("page has no link with path prefix %q", prefix)
	}
	return path
}

func TestDemoteDirectContentHeadings(t *testing.T) {
	content, err := demoteDirectContentHeadings(`<h1>Page title</h1><h1>Answer section</h1><h2>Subsection</h2><h5>Deep section</h5>`, "Page title")
	if err != nil {
		t.Fatalf("demote direct content headings: %v", err)
	}
	document, err := xhtml.Parse(strings.NewReader(content))
	if err != nil {
		t.Fatalf("parse normalized direct content: %v", err)
	}
	if countDescendants(document, "h1") != 0 || countDescendants(document, "h2") != 0 {
		t.Fatalf("normalized direct content retained page-level headings: %s", content)
	}
	if countDescendants(document, "h3") != 1 || countDescendants(document, "h4") != 1 || countDescendants(document, "h5") != 1 {
		t.Fatalf("normalized direct content headings are incorrect: %s", content)
	}
	jumped, err := demoteDirectContentHeadings(`<h1>Answer</h1><h3>Section</h3><h5>Nested section</h5>`, "Different page title")
	if err != nil {
		t.Fatalf("normalize skipped direct headings: %v", err)
	}
	jumpedDocument, err := xhtml.Parse(strings.NewReader(jumped))
	if err != nil {
		t.Fatalf("parse normalized skipped headings: %v", err)
	}
	if countDescendants(jumpedDocument, "h3") != 1 || countDescendants(jumpedDocument, "h4") != 1 || countDescendants(jumpedDocument, "h5") != 1 {
		t.Fatalf("generated content heading jumps were not normalized: %s", jumped)
	}
	h2Only, err := demoteDirectContentHeadings(`<h2>Generated section</h2><p>Body</p>`, "Generated answer")
	if err != nil {
		t.Fatalf("demote h2-only direct content: %v", err)
	}
	h2Document, err := xhtml.Parse(strings.NewReader(h2Only))
	if err != nil {
		t.Fatalf("parse normalized h2-only content: %v", err)
	}
	if countDescendants(h2Document, "h2") != 0 || countDescendants(h2Document, "h3") != 1 {
		t.Fatalf("h2-only direct content must begin at h3 inside the card: %s", h2Only)
	}
}

func TestAppJSDoesNotHardcodeAPIVersion(t *testing.T) {
	data, err := EmbeddedFS.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatalf("read embedded app.js: %v", err)
	}
	if strings.Contains(string(data), "/api/v1/") {
		t.Fatal("app.js hardcodes the API version instead of using the SSR API base path")
	}
}

func TestHealthAutoRefreshIsAccessibleAndProgressive(t *testing.T) {
	app, err := EmbeddedFS.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatalf("read embedded app.js: %v", err)
	}
	for _, marker := range []string{
		"function setupHealthRefresh()",
		"template.content.cloneNode(true)",
		"mount.append(template.content.cloneNode(true))",
		"window.matchMedia('(prefers-reduced-motion: reduce)').matches",
		"let paused = reducedMotion",
		"toggle.dataset.resumeLabel",
		"toggle.dataset.pauseLabel",
		"toggle.setAttribute('aria-pressed', String(paused))",
		"window.setInterval(() => {",
		"window.location.reload()",
	} {
		if !strings.Contains(string(app), marker) {
			t.Errorf("health refresh enhancement is missing %q", marker)
		}
	}
	if strings.Contains(string(app), "aria-live") {
		t.Error("health refresh countdown must not be announced as a live region")
	}
}

func TestPWARecoveryContractsArePresentInEmbeddedAssets(t *testing.T) {
	layout, err := EmbeddedFS.ReadFile("template/layout/base.tmpl")
	if err != nil {
		t.Fatalf("read base layout: %v", err)
	}
	if !strings.Contains(string(layout), `data-build="{{buildStamp}}"`) {
		t.Fatal("base page layout does not expose its rendered build stamp")
	}
	head, err := EmbeddedFS.ReadFile("template/partial/head.tmpl")
	if err != nil {
		t.Fatalf("read public head partial: %v", err)
	}
	if !strings.Contains(string(head), `name="offline-reload"`) {
		t.Fatal("public head partial does not expose the offline reload label")
	}
	app, err := EmbeddedFS.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatalf("read embedded app.js: %v", err)
	}
	worker, err := EmbeddedFS.ReadFile("static/sw.js")
	if err != nil {
		t.Fatalf("read embedded service worker: %v", err)
	}
	for _, marker := range []string{"FETCH_TIMEOUT_MS = 30000", "BOOT_RECOVERY_TIMEOUT_MS = 10000", "X-Build", "search_recovered", "hasDirtyForm", "Retry-After", "getRegistrations()", "window.caches.keys()", "renderBootFailure", "var retryDelay = 1000", "Math.min(30000, retryDelay * 2)", "window.setTimeout(refresh, jitteredDelay)", "function isInstalledApp()", "if (!isInstalledApp())", "worker.postMessage({ type: 'SKIP_WAITING' })", "showUpdateNotification(newWorker)"} {
		if !strings.Contains(string(app), marker) {
			t.Errorf("app.js is missing restart recovery marker %q", marker)
		}
	}
	dock, err := EmbeddedFS.ReadFile("template/partial/banner_dock.tmpl")
	if err != nil {
		t.Fatalf("read banner dock template: %v", err)
	}
	if !strings.Contains(string(dock), `data-translation-key="pwa.reconnecting"`) {
		t.Error("banner dock does not render the localized reconnecting status")
	}
	for _, marker := range []string{"NAV_TIMEOUT_MS = 8000", "FETCH_TIMEOUT_MS = 30000", "fetchWithTimeout(request, NAV_TIMEOUT_MS)", "new AbortController()", "offlineFallbackResponse(request, event.clientId)", "strings.reload", "MAX_CACHE_BYTES = 50 * 1024 * 1024", "STATIC_CACHE_MAX_AGE_MS = 7 * 24 * 60 * 60 * 1000", "navigator.storage.estimate()", "X-Offline-Expires-At", "putBoundedCacheResponse", "API_PATH_ALIASES = new Set(['/graphql', '/api/graphql', '/mcp', '/api/mcp'])"} {
		if !strings.Contains(string(worker), marker) {
			t.Errorf("service worker is missing bounded-fetch marker %q", marker)
		}
	}
	if strings.Contains(string(app), "fetch(") {
		t.Error("app.js contains a direct fetch call outside fetchWithTimeout")
	}
	if strings.Contains(string(worker), "withTimeout(fetch(") {
		t.Error("service worker has a non-aborting navigation timeout")
	}
}

func TestConsentAndCCPACookiesAreServerOwned(t *testing.T) {
	app, err := EmbeddedFS.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatalf("read embedded app.js: %v", err)
	}
	for _, forbidden := range []string{"document.cookie = 'cookie_consent=", "document.cookie = 'ccpa_opt_out=", "writeConsentCookie", "saveAndApplyConsent"} {
		if strings.Contains(string(app), forbidden) {
			t.Errorf("app.js contains a client-side consent write path: %q", forbidden)
		}
	}
	consentTemplate, err := EmbeddedFS.ReadFile("template/partial/cookie_consent.tmpl")
	if err != nil {
		t.Fatalf("read embedded cookie consent template: %v", err)
	}
	if !strings.Contains(string(consentTemplate), `method="post" action="{{ path "/server/consent" }}"`) {
		t.Fatal("cookie consent choices must use the server-owned POST form")
	}
	privacyTemplate, err := EmbeddedFS.ReadFile("template/page/privacy.tmpl")
	if err != nil {
		t.Fatalf("read embedded privacy template: %v", err)
	}
	if !strings.Contains(string(privacyTemplate), `method="post" action="{{ path "/server/ccpa" }}"`) {
		t.Fatal("CCPA choices must use the server-owned POST form")
	}
}

func TestWeatherGeolocationIsOneShotAndNotRetained(t *testing.T) {
	app, err := EmbeddedFS.ReadFile("static/js/components/homepage-widget-panels.js")
	if err != nil {
		t.Fatalf("read embedded homepage widget script: %v", err)
	}
	for _, marker := range []string{
		"function setupWeatherLocation(widget, apiBase)",
		"data-weather-fetch",
		"navigator.geolocation.getCurrentPosition",
		"url.searchParams.set('lat', String(position.coords.latitude))",
		"url.searchParams.set('lon', String(position.coords.longitude))",
	} {
		if !strings.Contains(string(app), marker) {
			t.Errorf("homepage widget script is missing one-time geolocation contract %q", marker)
		}
	}
	for _, forbidden := range []string{
		"settings.lat =",
		"settings.lon =",
		"setting-lat",
		"setting-lon",
		"position.coords.latitude.toFixed",
		"position.coords.longitude.toFixed",
	} {
		if strings.Contains(string(app), forbidden) {
			t.Errorf("homepage widget script retains or displays precise coordinates through %q", forbidden)
		}
	}
	privacy, err := EmbeddedFS.ReadFile("template/page/privacy.tmpl")
	if err != nil {
		t.Fatalf("read privacy template: %v", err)
	}
	if !strings.Contains(string(privacy), `{{t "privacy.weather_geolocation_notice"}}`) {
		t.Fatal("privacy page omits the localized weather geolocation disclosure")
	}
}

func TestNotesUseIndexedDBForOfflineStorage(t *testing.T) {
	app, err := EmbeddedFS.ReadFile("static/js/components/homepage-widget-notes.js")
	if err != nil {
		t.Fatalf("read embedded homepage notes script: %v", err)
	}
	for _, marker := range []string{
		"openWidgetNotes('scourli-offline-data')",
		"createObjectStore('widgets')",
		"objectStore('widgets').get('notes')",
		"put(value, 'notes')",
		"textarea.addEventListener('input'",
	} {
		if !strings.Contains(string(app), marker) {
			t.Errorf("homepage widget notes script is missing IndexedDB storage contract %q", marker)
		}
	}
	if strings.Contains(string(app), "localStorage") || strings.Contains(string(app), "search-offline-data") {
		t.Fatal("homepage widget notes script reads previous localStorage or IndexedDB storage")
	}
}

func TestContactAndSecurityPagesUseTranslations(t *testing.T) {
	s := newTestServer(t)
	router := s.setupRoutes()

	for _, tc := range []struct {
		path string
		want []string
		bad  []string
	}{
		{
			path: "/server/contact?lang=es",
			want: []string{"Este formulario es solo", "Informar de abuso"},
			bad:  []string{"This form is only", "Report abuse or a terms violation"},
		},
		{
			path: "/server/security?lang=es",
			want: []string{"Informar de abuso o de una infracción", "Enviar un aviso DMCA", "Enviar una solicitud de privacidad"},
			bad:  []string{"Report abuse or a terms violation", "Send a DMCA notice", "Submit a privacy request"},
		},
	} {
		t.Run(tc.path, func(t *testing.T) {
			request := newHTMLPageRequest(http.MethodGet, tc.path, nil)
			request.Header.Set("Accept", "text/html")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want %d", tc.path, response.Code, http.StatusOK)
			}
			for _, expected := range tc.want {
				if !strings.Contains(response.Body.String(), expected) {
					t.Errorf("GET %s is missing translated text %q", tc.path, expected)
				}
			}
			for _, unexpected := range tc.bad {
				if strings.Contains(response.Body.String(), unexpected) {
					t.Errorf("GET %s still contains untranslated text %q", tc.path, unexpected)
				}
			}
		})
	}
}

func assertInternalLinksResolve(t *testing.T, router http.Handler, sourcePath, body string) {
	t.Helper()
	document, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse links from %s: %v", sourcePath, err)
	}
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode && node.Data == "a" {
			for _, attribute := range node.Attr {
				if attribute.Key != "href" || attribute.Val == "" {
					continue
				}
				target, parseErr := url.Parse(attribute.Val)
				if parseErr != nil || target.IsAbs() || target.Host != "" || strings.HasPrefix(attribute.Val, "#") || target.Path == "" {
					continue
				}
				request := newHTMLPageRequest(http.MethodGet, target.RequestURI(), nil)
				request.Header.Set("Accept", "text/html")
				response := httptest.NewRecorder()
				router.ServeHTTP(response, request)
				// This fixture's health check is intentionally degraded; its 503 confirms the linked route resolves.
				expectedDegradedHealth := target.Path == "/server/healthz" && response.Code == http.StatusServiceUnavailable
				expectedEmptySearchValidation := target.Path == "/search" && target.Query().Get("q") == "" && response.Code == http.StatusBadRequest
				if response.Code >= http.StatusBadRequest && !expectedDegradedHealth && !expectedEmptySearchValidation {
					t.Errorf("internal link %q from %s returned HTTP %d", attribute.Val, sourcePath, response.Code)
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(document)
}

func findHTMLNode(root *xhtml.Node, tag, attribute, value string) *xhtml.Node {
	if root.Type == xhtml.ElementNode && root.Data == tag && hasHTMLAttribute(root, attribute, value) {
		return root
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if match := findHTMLNode(child, tag, attribute, value); match != nil {
			return match
		}
	}
	return nil
}

func documentElement(root *xhtml.Node, tag string) *xhtml.Node {
	if root.Type == xhtml.ElementNode && root.Data == tag {
		return root
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if match := documentElement(child, tag); match != nil {
			return match
		}
	}
	return nil
}

func renderedPageBasePath(document *xhtml.Node) string {
	pageRoot := documentElement(document, "html")
	if pageRoot == nil {
		return ""
	}
	return htmlNodeAttributeValue(pageRoot, "data-base-path")
}

func hasHTMLAttribute(node *xhtml.Node, name, value string) bool {
	for _, attribute := range node.Attr {
		if attribute.Key == name && attribute.Val == value {
			return true
		}
	}
	return false
}

func TestTrackingNoscriptIsAfterDialogsBeforeFinalScript(t *testing.T) {
	s := newTestServer(t)
	previousTracking := s.config.Server.Tracking
	s.config.Server.Tracking = config.TrackingConfig{Type: "simple"}
	t.Cleanup(func() { s.config.Server.Tracking = previousTracking })
	request := newHTMLPageRequest(http.MethodGet, "/server/about", nil)
	request.AddCookie(&http.Cookie{
		Name:  "cookie_consent",
		Value: url.PathEscape(`{"essential":true,"preferences":true,"analytics":true,"timestamp":1704067200}`),
	})
	response := httptest.NewRecorder()
	s.setupRoutes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/about with analytics consent status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Header().Get("X-Offline-Variant"); got != "dark.en.p1a1" {
		t.Errorf("X-Offline-Variant = %q, want rendered variant dark.en.p1a1", got)
	}
	if !strings.Contains(response.Body.String(), `<meta name="offline-variant" content="dark.en.p1a1">`) {
		t.Error("public page omitted the offline variant meta tag")
	}
	document, err := xhtml.Parse(strings.NewReader(response.Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	assertBodyChromeConformance(t, "/server/about with tracking", document)
	body := findHTMLTag(document, "body")
	var toastIndex, noscriptIndex, scriptIndex, lastDialogIndex int
	toastIndex, noscriptIndex, scriptIndex, lastDialogIndex = -1, -1, -1, -1
	elementIndex := 0
	for child := body.FirstChild; child != nil; child = child.NextSibling {
		if child.Type != xhtml.ElementNode {
			continue
		}
		switch child.Data {
		case "div":
			if hasHTMLAttribute(child, "id", "toast-container") {
				toastIndex = elementIndex
			}
		case "dialog":
			lastDialogIndex = elementIndex
		case "noscript":
			noscriptIndex = elementIndex
		case "script":
			scriptIndex = elementIndex
		}
		elementIndex++
	}
	if noscriptIndex <= toastIndex || noscriptIndex <= lastDialogIndex || noscriptIndex >= scriptIndex || scriptIndex != elementIndex-1 {
		t.Fatalf("body chrome indexes toast=%d dialog=%d noscript=%d script=%d total=%d; want noscript after toast/dialogs and before final script", toastIndex, lastDialogIndex, noscriptIndex, scriptIndex, elementIndex)
	}
}

func assertServerPageConformance(t *testing.T, path, body string, subpage bool) {
	t.Helper()
	assertHTMLTagIndentation(t, body)
	if !strings.HasPrefix(strings.TrimSpace(body), "<!DOCTYPE html>") {
		t.Errorf("%s does not begin with the HTML5 doctype", path)
	}
	document, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse %s HTML: %v", path, err)
	}
	pageRoot := documentElement(document, "html")
	basePath := renderedPageBasePath(document)
	wantAPIBase := prefixPagePath(basePath, version.APIPrefix)
	gotAPIBase := ""
	if pageRoot != nil {
		gotAPIBase = htmlNodeAttributeValue(pageRoot, "data-api-base")
	}
	if gotAPIBase != wantAPIBase {
		t.Errorf("%s HTML API base path = %q, want %q", path, gotAPIBase, wantAPIBase)
	}
	assertHeaderConformance(t, path, document, false)
	assertBodyChromeConformance(t, path, document)
	mainCount, h1Count, titleCount, containerCount, breadcrumbCount := 0, 0, 0, 0, 0
	csrfForms := make([]bool, 0)
	formsWithSubmitID := make([]bool, 0)
	labelIDs := make(map[string]bool)
	tables := make([]*xhtml.Node, 0)
	cards := make([]*xhtml.Node, 0)
	styles, inlineHandlers := 0, 0
	inlineScripts := 0
	focusableLinks := make([]string, 0, 2)
	missingImageAlt := 0
	type formControl struct {
		id             string
		ariaLabel      string
		ariaLabelledBy string
		insideLabel    bool
	}
	controls := make([]formControl, 0)
	var walk func(*xhtml.Node, bool, bool)
	walk = func(node *xhtml.Node, inForm, insideLabel bool) {
		if node.Type == xhtml.ElementNode {
			insideLabel = insideLabel || node.Data == "label"
			switch node.Data {
			case "main":
				mainCount++
			case "h1":
				h1Count++
				for _, attr := range node.Attr {
					if attr.Key == "class" && hasClass(attr.Val, "page-title") {
						titleCount++
					}
				}
			case "style":
				styles++
			case "script":
				hasSource, isJSONLD := false, false
				for _, attr := range node.Attr {
					if attr.Key == "src" {
						hasSource = true
					}
					if attr.Key == "type" && attr.Val == "application/ld+json" {
						isJSONLD = true
					}
				}
				if !hasSource && !isJSONLD && strings.TrimSpace(textContent(node)) != "" {
					inlineScripts++
				}
			case "table":
				tables = append(tables, node)
			case "img":
				altPresent := false
				for _, attr := range node.Attr {
					if attr.Key == "alt" {
						altPresent = true
						break
					}
				}
				if !altPresent {
					missingImageAlt++
				}
			case "label":
				for _, attr := range node.Attr {
					if attr.Key == "for" {
						labelIDs[attr.Val] = true
					}
				}
			case "form":
				method := "get"
				for _, attr := range node.Attr {
					if attr.Key == "method" {
						method = strings.ToLower(attr.Val)
					}
				}
				csrfForms = append(csrfForms, method != http.MethodPost)
				formsWithSubmitID = append(formsWithSubmitID, false)
				inForm = true
			case "input", "select", "textarea":
				if inForm {
					name, inputType, id, ariaLabel, ariaLabelledBy := "", "", "", "", ""
					for _, attr := range node.Attr {
						switch attr.Key {
						case "name":
							name = attr.Val
						case "type":
							inputType = strings.ToLower(attr.Val)
						case "id":
							id = attr.Val
						case "aria-label":
							ariaLabel = attr.Val
						case "aria-labelledby":
							ariaLabelledBy = attr.Val
						}
					}
					if name == "csrf_token" {
						for index := range csrfForms {
							if !csrfForms[index] {
								csrfForms[index] = true
								break
							}
						}
					}
					if name == "submit_id" {
						for index := range formsWithSubmitID {
							if !formsWithSubmitID[index] {
								formsWithSubmitID[index] = true
								break
							}
						}
					}
					if node.Data != "input" || (inputType != "hidden" && inputType != "submit" && inputType != "button") {
						controls = append(controls, formControl{id: id, ariaLabel: ariaLabel, ariaLabelledBy: ariaLabelledBy, insideLabel: insideLabel})
					}
				}
			}
			for _, attr := range node.Attr {
				if attr.Key != "class" {
					continue
				}
				if hasClass(attr.Val, "container") {
					containerCount++
					widths := 0
					for _, modifier := range []string{"container-sm", "container-md", "container-lg"} {
						if hasClass(attr.Val, modifier) {
							widths++
						}
					}
					if widths != 1 && (path != "/" || widths != 0) {
						t.Errorf("%s container has %d width modifiers, want one", path, widths)
					}
				}
				if hasClass(attr.Val, "breadcrumb") {
					breadcrumbCount++
				}
				if hasClass(attr.Val, "section-card") {
					cards = append(cards, node)
				}
			}
			for _, attr := range node.Attr {
				if attr.Key == "style" {
					styles++
				}
				if strings.HasPrefix(strings.ToLower(attr.Key), "on") {
					inlineHandlers++
				}
			}
			if node.Data == "a" {
				for _, attr := range node.Attr {
					if attr.Key == "href" && len(focusableLinks) < 2 {
						focusableLinks = append(focusableLinks, attr.Val)
					}
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child, inForm, insideLabel)
		}
	}
	walk(document, false, false)
	if mainCount != 1 {
		t.Errorf("%s has %d main elements, want one", path, mainCount)
	}
	if h1Count != 1 {
		t.Errorf("%s has %d h1 headings, want exactly one", path, h1Count)
	}
	if titleCount != 1 {
		t.Errorf("%s has %d page-title headings, want one", path, titleCount)
	}
	if containerCount != 1 {
		t.Errorf("%s has %d content containers, want one", path, containerCount)
	}
	wantBreadcrumbs := 0
	if subpage {
		wantBreadcrumbs = 1
	}
	if breadcrumbCount != wantBreadcrumbs {
		t.Errorf("%s has %d breadcrumbs, want %d", path, breadcrumbCount, wantBreadcrumbs)
	}
	if styles != 0 {
		t.Errorf("%s contains %d inline style attributes/elements", path, styles)
	}
	if inlineHandlers != 0 {
		t.Errorf("%s contains %d inline event handlers", path, inlineHandlers)
	}
	if inlineScripts != 0 {
		t.Errorf("%s contains %d executable inline scripts", path, inlineScripts)
	}
	if missingImageAlt != 0 {
		t.Errorf("%s contains %d images without alt attributes", path, missingImageAlt)
	}
	if len(focusableLinks) < 2 || focusableLinks[0] != "#main-content" || focusableLinks[1] != "#navigation" {
		t.Errorf("%s first focusable links = %v, want skip links to #main-content then #navigation", path, focusableLinks)
	}
	for index, formHasCSRF := range csrfForms {
		if !formHasCSRF {
			t.Errorf("%s POST form %d has no csrf_token", path, index+1)
		}
	}
	for index, formHasSubmitID := range formsWithSubmitID {
		if formHasSubmitID {
			t.Errorf("%s form %d has a removed submit_id field", path, index+1)
		}
	}
	for _, control := range controls {
		if strings.TrimSpace(control.ariaLabel) == "" && strings.TrimSpace(control.ariaLabelledBy) == "" && !control.insideLabel && (control.id == "" || !labelIDs[control.id]) {
			t.Errorf("%s form control id %q has no accessible label", path, control.id)
		}
	}
	for _, table := range tables {
		if !hasDescendant(table, "thead") {
			t.Errorf("%s has a table without a thead", path)
		}
		if !hasClassAncestor(table, "table-wrapper") {
			t.Errorf("%s has a table outside .table-wrapper", path)
		}
	}
	for _, card := range cards {
		headingCount := 0
		var countCardHeadings func(*xhtml.Node)
		countCardHeadings = func(node *xhtml.Node) {
			if node.Type == xhtml.ElementNode && node.Data == "dialog" {
				return
			}
			if node != card && node.Type == xhtml.ElementNode && hasClass(htmlNodeAttribute(node, "class"), "section-card") {
				return
			}
			if node.Type == xhtml.ElementNode && node.Data == "h2" {
				headingCount++
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				countCardHeadings(child)
			}
		}
		countCardHeadings(card)
		if headingCount != 1 {
			t.Errorf("%s section card has %d card-local h2 headings, want exactly one", path, headingCount)
		}
	}
	if strings.HasPrefix(path, "/alerts") {
		for _, forbiddenClass := range []string{"page-section", "alert-page"} {
			if findHTMLClassNode(document, forbiddenClass) != nil {
				t.Errorf("%s rendered a page-specific wrapper class %q", path, forbiddenClass)
			}
		}
	}
}

func TestPublicNavigationRendersOneBodyLevelDrawerToggle(t *testing.T) {
	s := newTestServer(t)
	data := NewPageData(s.config, "About", "about")
	data.NavigationLinks = []NavigationLink{
		{URL: "/", TranslationKey: "nav.home"},
		{URL: "/search", TranslationKey: "nav.search"},
	}

	var rendered bytes.Buffer
	if err := s.renderer.Render(&rendered, "about", data); err != nil {
		t.Fatalf("render public page with multiple navigation links: %v", err)
	}
	document, err := xhtml.Parse(strings.NewReader(rendered.String()))
	if err != nil {
		t.Fatalf("parse rendered public page: %v", err)
	}
	body := findHTMLTag(document, "body")
	if body == nil {
		t.Fatal("rendered public page has no body")
	}
	toggle := findHTMLNode(document, "input", "id", "nav-toggle")
	if toggle == nil || toggle.Parent != body {
		t.Fatal("drawer toggle must be a body-level sibling of the header")
	}
	if got := countHTMLNodesByAttribute(document, "input", "id", "nav-toggle"); got != 1 {
		t.Fatalf("rendered %d drawer toggles, want exactly one", got)
	}
	if findHTMLNode(document, "label", "for", "nav-toggle") == nil {
		t.Fatal("drawer toggle has no associated label")
	}
}

func countHTMLNodesByAttribute(root *xhtml.Node, tag, key, value string) int {
	count := 0
	if root.Type == xhtml.ElementNode && root.Data == tag && hasHTMLAttribute(root, key, value) {
		count++
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		count += countHTMLNodesByAttribute(child, tag, key, value)
	}
	return count
}

func countDescendants(root *xhtml.Node, tag string) int {
	count := 0
	if root.Type == xhtml.ElementNode && root.Data == tag {
		count++
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		count += countDescendants(child, tag)
	}
	return count
}

func findHTMLClassNode(root *xhtml.Node, class string) *xhtml.Node {
	if root.Type == xhtml.ElementNode {
		for _, attribute := range root.Attr {
			if attribute.Key == "class" && hasClass(attribute.Val, class) {
				return root
			}
		}
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if match := findHTMLClassNode(child, class); match != nil {
			return match
		}
	}
	return nil
}

func assertHeaderConformance(t *testing.T, path string, document *xhtml.Node, hasConfiguredFragment bool) {
	t.Helper()
	header := findHTMLNode(document, "header", "class", "site-header")
	if header == nil {
		t.Errorf("%s has no shared public header", path)
		return
	}
	children := make([]*xhtml.Node, 0, 5)
	for child := header.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == xhtml.ElementNode {
			children = append(children, child)
		}
	}
	wantCount := 3
	if hasConfiguredFragment {
		wantCount++
	}
	if len(children) != wantCount {
		t.Errorf("%s header has %d element children, want %d", path, len(children), wantCount)
	}
	if len(children) < 3 {
		return
	}
	if children[0].Data != "a" || !hasHTMLAttribute(children[0], "class", "site-brand") {
		t.Errorf("%s header child 1 is not the brand link", path)
	}
	if children[1].Data != "nav" || !hasHTMLAttribute(children[1], "class", "nav-links") {
		t.Errorf("%s header child 2 is not the application navigation", path)
	}
	if !hasHTMLAttribute(children[1], "id", "navigation") {
		t.Errorf("%s application navigation has no skip-link target", path)
	}
	if children[2].Data != "div" || !hasHTMLAttribute(children[2], "class", "site-header-actions") {
		t.Errorf("%s header child 3 is not the header actions group", path)
	}
	wantNavLinks := 1
	if path == "/" {
		wantNavLinks = 0
	}
	navLinks := countDescendants(children[1], "a")
	if navLinks != wantNavLinks {
		t.Errorf("%s single-section navigation has %d links, want %d and no drawer", path, navLinks, wantNavLinks)
	}
	if navLinks <= 1 && (findHTMLNode(document, "input", "id", "nav-toggle") != nil || findHTMLNode(document, "label", "class", "nav-toggle") != nil || findHTMLNode(document, "div", "id", "nav-panel") != nil || findHTMLNode(document, "label", "class", "nav-overlay") != nil) {
		t.Errorf("%s rendered mobile drawer controls for navigation with %d links", path, navLinks)
	}
	actions := make([]*xhtml.Node, 0, 2)
	for child := children[2].FirstChild; child != nil; child = child.NextSibling {
		if child.Type == xhtml.ElementNode {
			actions = append(actions, child)
		}
	}
	basePath := renderedPageBasePath(document)
	preferencesPath := prefixPagePath(basePath, "/server/preferences")
	wantActions := 2
	if path == "/server/preferences" {
		wantActions = 1
	}
	if len(actions) != wantActions || actions[0].Data != "a" || !hasHTMLAttribute(actions[0], "href", preferencesPath) {
		t.Errorf("%s header actions must begin with the preferences link and include a theme form only outside the preferences page", path)
	}
	if wantActions == 2 && (actions[1].Data != "form" || !hasHTMLAttribute(actions[1], "class", "theme-toggle-form") || !hasHTMLAttribute(actions[1], "action", preferencesPath)) {
		t.Errorf("%s header actions must contain only the preferences link followed by the theme form", path)
	}
	if wantActions == 2 && len(actions) == 2 {
		var fields []string
		for child := actions[1].FirstChild; child != nil; child = child.NextSibling {
			if child.Type == xhtml.ElementNode && child.Data == "input" {
				fields = append(fields, htmlNodeAttributeValue(child, "name"))
			}
		}
		if len(fields) != 2 || fields[0] != "csrf_token" || fields[1] != "theme" {
			t.Errorf("%s theme form fields = %v, want csrf_token then theme", path, fields)
		}
		themeButton := findHTMLClassNode(actions[1], "theme-button")
		if themeButton == nil || strings.TrimSpace(htmlNodeAttributeValue(themeButton, "aria-label")) == "" || htmlNodeAttributeValue(themeButton, "title") == "" {
			t.Errorf("%s theme toggle needs a translated accessible name and title", path)
		}
		if themeButton != nil && htmlNodeAttributeValue(themeButton, "title") == htmlNodeAttributeValue(themeButton, "aria-label") {
			t.Errorf("%s theme toggle accessible name must include the current theme", path)
		}
	}
	if hasConfiguredFragment && len(children) >= 4 && !hasHTMLAttribute(children[3], "id", "configured-header-fragment") {
		t.Errorf("%s configured branding content is not the last header child", path)
	}
}

func assertBodyChromeConformance(t *testing.T, path string, document *xhtml.Node) {
	t.Helper()
	body := findHTMLTag(document, "body")
	if body == nil {
		t.Errorf("%s has no body", path)
		return
	}
	if len(body.Attr) != 1 || body.Attr[0].Key != "class" {
		t.Errorf("%s body attributes = %v, want class only", path, body.Attr)
	}
	children := make([]*xhtml.Node, 0, 12)
	for child := body.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == xhtml.ElementNode {
			children = append(children, child)
		}
	}
	if len(children) < 8 {
		t.Errorf("%s body has %d element children, want at least 8", path, len(children))
		return
	}
	if children[0].Data != "a" || !hasHTMLAttribute(children[0], "href", "#main-content") || children[1].Data != "a" || !hasHTMLAttribute(children[1], "href", "#navigation") {
		t.Errorf("%s body does not start with the two skip links", path)
	}
	index := 2
	for index < len(children) && hasClass(htmlNodeAttributeValue(children[index], "class"), "site-banner") {
		index++
	}
	if index >= len(children) || !hasHTMLAttribute(children[index], "class", "banner-dock") {
		t.Errorf("%s body does not place the banner dock after announcements", path)
		return
	}
	index++
	if index >= len(children) || children[index].Data != "header" || !hasHTMLAttribute(children[index], "class", "site-header") {
		t.Errorf("%s body does not place the site header after the banner dock", path)
		return
	}
	index++
	if index >= len(children) || children[index].Data != "main" || !hasHTMLAttribute(children[index], "id", "main-content") || !hasClass(htmlNodeAttributeValue(children[index], "class"), "site-main") {
		t.Errorf("%s body does not place its main content after the header", path)
		return
	}
	if path == "/" && !hasClass(htmlNodeAttributeValue(children[index], "class"), "page-home") {
		t.Errorf("%s main element is missing the required page-home class", path)
	}
	index++
	if index >= len(children) || children[index].Data != "footer" || !hasHTMLAttribute(children[index], "class", "site-footer") {
		t.Errorf("%s body does not place its footer after main content", path)
		return
	}
	index++
	if index >= len(children) || !hasHTMLAttribute(children[index], "id", "toast-container") {
		t.Errorf("%s body does not place the toast region directly after the footer", path)
		return
	}
	index++
	scriptCount := 0
	noscriptSeen := false
	scriptSeen := false
	for ; index < len(children); index++ {
		if children[index].Data == "script" {
			scriptCount++
			scriptSeen = true
			deferred := false
			for _, attribute := range children[index].Attr {
				if attribute.Key == "defer" {
					deferred = true
					break
				}
			}
			if htmlNodeAttributeValue(children[index], "src") == "" || !deferred {
				t.Errorf("%s has a page script without an external deferred source", path)
			}
			continue
		}
		if scriptSeen {
			t.Errorf("%s body has a non-script child after its scripts", path)
		}
		if children[index].Data == "noscript" {
			if noscriptSeen {
				t.Errorf("%s body has more than one tracking noscript pixel", path)
			}
			noscriptSeen = true
			continue
		}
		if children[index].Data != "dialog" {
			t.Errorf("%s has unexpected body child %q after the toast region", path, children[index].Data)
			continue
		}
		if noscriptSeen {
			t.Errorf("%s body renders a dialog after the tracking noscript pixel", path)
		}
		for _, forbidden := range []string{"header", "main", "footer"} {
			if hasDescendant(children[index], forbidden) {
				t.Errorf("%s dialog contains forbidden <%s> structure", path, forbidden)
			}
		}
	}
	if children[len(children)-1].Data != "script" {
		t.Errorf("%s body does not end with its page scripts", path)
	}
	if scriptCount == 0 {
		t.Errorf("%s body has no external page scripts", path)
	}
}

func assertOwnerTokenRestoreDisclosure(t *testing.T, body string) {
	t.Helper()
	document, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse owner-token page: %v", err)
	}
	restore := findHTMLNode(document, "section", "id", "restore")
	if restore == nil {
		t.Fatal("owner-token page has no restore section")
	}
	details := findHTMLTag(restore, "details")
	if details == nil {
		t.Fatal("owner-token restore form is not inside native details")
	}
	for _, attribute := range details.Attr {
		if attribute.Key == "open" {
			t.Error("owner-token restore details are open by default")
		}
	}
	input := findHTMLNode(restore, "input", "name", "owner_token")
	if input == nil {
		t.Fatal("owner-token restore input does not use name=owner_token")
	}
	for _, attribute := range input.Attr {
		if attribute.Key == "placeholder" {
			t.Error("owner-token restore input has placeholder text")
		}
	}
}

func htmlNodeAttributeValue(node *xhtml.Node, name string) string {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return attribute.Val
		}
	}
	return ""
}

func headerCoreSignature(header *xhtml.Node) string {
	var signature strings.Builder
	count := 0
	for child := header.FirstChild; child != nil && count < 3; child = child.NextSibling {
		if child.Type != xhtml.ElementNode {
			continue
		}
		appendHeaderNodeSignature(&signature, child)
		count++
	}
	return signature.String()
}

func appendHeaderNodeSignature(signature *strings.Builder, node *xhtml.Node) {
	if node.Type == xhtml.TextNode {
		signature.WriteString(node.Data)
		return
	}
	if node.Type != xhtml.ElementNode {
		return
	}
	signature.WriteByte('<')
	signature.WriteString(node.Data)
	for _, attribute := range node.Attr {
		if node.Data == "input" && attribute.Key == "value" && hasHTMLAttribute(node, "name", "csrf_token") {
			continue
		}
		signature.WriteByte(' ')
		signature.WriteString(attribute.Key)
		signature.WriteByte('=')
		signature.WriteString(attribute.Val)
	}
	signature.WriteByte('>')
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		appendHeaderNodeSignature(signature, child)
	}
	signature.WriteString("</")
	signature.WriteString(node.Data)
	signature.WriteByte('>')
}

func textContent(node *xhtml.Node) string {
	var content strings.Builder
	var walk func(*xhtml.Node)
	walk = func(current *xhtml.Node) {
		if current.Type == xhtml.TextNode {
			content.WriteString(current.Data)
		}
		for child := current.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(node)
	return content.String()
}

func hasClass(value, class string) bool {
	for _, candidate := range strings.Fields(value) {
		if candidate == class {
			return true
		}
	}
	return false
}

func hasDescendant(node *xhtml.Node, tag string) bool {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == xhtml.ElementNode && child.Data == tag || hasDescendant(child, tag) {
			return true
		}
	}
	return false
}

func hasClassAncestor(node *xhtml.Node, class string) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		if parent.Type != xhtml.ElementNode {
			continue
		}
		for _, attr := range parent.Attr {
			if attr.Key == "class" && hasClass(attr.Val, class) {
				return true
			}
		}
	}
	return false
}

func TestPublicShellRendersConfiguredToastDurations(t *testing.T) {
	server := newTestServer(t)
	server.config.Server.Notifications.WebUI.Duration = 7
	server.config.Server.Notifications.WebUI.WarningDuration = 11
	response := httptest.NewRecorder()
	request := newHTMLPageRequest(http.MethodGet, "/", nil)
	server.Handler().ServeHTTP(response, request)
	body := response.Body.String()
	if !strings.Contains(body, `data-toast-duration="7"`) || !strings.Contains(body, `data-toast-warning-duration="11"`) {
		t.Fatalf("page did not expose configured toast durations")
	}
	if !strings.Contains(body, `href="/static/css/runtime.css?v=`) {
		t.Fatalf("page did not load the config-driven runtime stylesheet")
	}
}

func TestRuntimeCSSUsesConfiguredDurations(t *testing.T) {
	server := newTestServer(t)
	server.config.Web.UI.Accent = ""
	server.config.Server.Notifications.WebUI.Duration = 7
	server.config.Server.Notifications.WebUI.WarningDuration = 11
	response := httptest.NewRecorder()
	server.handleRuntimeCSS(response, httptest.NewRequest(http.MethodGet, "/static/css/runtime.css", nil))
	if response.Header().Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatalf("content type = %q", response.Header().Get("Content-Type"))
	}
	for _, token := range []string{"@layer tokens", "--toast-duration:7s", "--toast-duration-warning:11s"} {
		if !strings.Contains(response.Body.String(), token) {
			t.Errorf("runtime stylesheet missing %q: %q", token, response.Body.String())
		}
	}

	server.config.Server.Notifications.WebUI.Duration = 0
	server.config.Server.Notifications.WebUI.WarningDuration = 0
	response = httptest.NewRecorder()
	server.handleRuntimeCSS(response, httptest.NewRequest(http.MethodGet, "/static/css/runtime.css", nil))
	for _, token := range []string{"--toast-duration:0s", "--toast-duration-warning:0s"} {
		if !strings.Contains(response.Body.String(), token) {
			t.Errorf("manual-dismiss stylesheet missing %q: %q", token, response.Body.String())
		}
	}
}
