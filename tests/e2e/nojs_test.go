//go:build e2e

// Tier 2 — no-JS browser. A real headless Chromium tab with script execution
// disabled via CDP before any navigation (AI.md PART 28). This is the
// progressive-enhancement gate (PART 14): every core flow this project ships
// must work through native form POSTs, plain links, and full-page redirects,
// because the same server has to serve users with JavaScript off, on a text
// browser, or on a screen reader that never runs the enhancement layer.
//
// A feature that only works in browser_test.go (Tier 3, JS on) is not a pass
// per PART 28 — it is exactly the violation this tier exists to catch.
package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestNoJSSingleLinkNavigationStaysInline(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var links []string
	var drawerElements int64
	if err := chromedp.Run(ctx,
		emulation.SetScriptExecutionDisabled(true),
		emulation.SetDeviceMetricsOverride(390, 844, 1, false),
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(`Array.from(document.querySelectorAll('#navigation a')).map(link => link.getAttribute('href'))`, &links),
		chromedp.Evaluate(`document.querySelectorAll('#nav-toggle, #nav-panel, .nav-overlay, label[for="nav-toggle"]').length`, &drawerElements),
	); err != nil {
		t.Fatalf("inspect no-JS Home-only navigation: %v", err)
	}
	if drawerElements != 0 || len(links) != 0 {
		t.Fatalf("no-JS Home-only navigation has %d drawer elements and links=%v; want no navigation links", drawerElements, links)
	}
}

// runNoJS is the Tier 2 entry point: launches a tab, disables JS, and hands
// the caller a context to drive with chromedp.Run.
func runNoJS(t *testing.T, steps ...chromedp.Action) string {
	t.Helper()

	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable script execution: %v", err)
	}

	var html string
	full := append(steps, chromedp.OuterHTML("html", &html))
	if err := chromedp.Run(ctx, full...); err != nil {
		t.Fatalf("chromedp run: %v", err)
	}
	return html
}

func TestNoJSRegisteredPagesRender(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContextWithTimeout(t, 3*time.Minute)
	var responseMu sync.Mutex
	expectedURL := ""
	documentStatus := 0
	chromedp.ListenTarget(ctx, func(event interface{}) {
		response, ok := event.(*network.EventResponseReceived)
		if !ok || response.Type != network.ResourceTypeDocument {
			return
		}
		responseMu.Lock()
		if response.Response.URL == expectedURL {
			documentStatus = int(response.Response.Status)
		}
		responseMu.Unlock()
	})
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true), network.Enable()); err != nil {
		t.Fatalf("disable script execution: %v", err)
	}

	for _, path := range registeredLayoutPaths() {
		t.Run(path, func(t *testing.T) {
			targetURL := site.URL + path
			responseMu.Lock()
			expectedURL = targetURL
			documentStatus = 0
			responseMu.Unlock()

			var bodyText string
			if err := chromedp.Run(ctx,
				network.SetExtraHTTPHeaders(layoutHeaders(path)),
				chromedp.Navigate(targetURL),
				chromedp.WaitReady("body", chromedp.ByQuery),
				chromedp.Text("body", &bodyText, chromedp.ByQuery),
			); err != nil {
				t.Fatalf("render %s without JavaScript: %v", path, err)
			}
			responseMu.Lock()
			status := documentStatus
			responseMu.Unlock()
			wantStatus := 200
			if path == "/__layout_not_found__" {
				wantStatus = 404
			} else if path == "/debug/error500" {
				wantStatus = 500
			}
			if status != wantStatus {
				t.Errorf("%s returned HTTP %d without JavaScript; want %d", path, status, wantStatus)
			}
			if strings.TrimSpace(bodyText) == "" {
				t.Errorf("%s rendered an empty body without JavaScript", path)
			}
		})
	}
}

func trustedE2EOriginHeaders(t *testing.T, rawURL string) network.Headers {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse E2E server URL: %v", err)
	}
	host := "search.example.com"
	if port := parsed.Port(); port != "" {
		host += ":" + port
	}
	return network.Headers{"X-Forwarded-Host": host, "X-Forwarded-Proto": parsed.Scheme}
}

func TestNoJSResultDetailsDisclosure(t *testing.T) {
	site := newCoreSearchTestSite(t)
	var detailsOpened bool
	var detailsClosed bool
	var detailsText string
	var destinationURL string
	runNoJS(t,
		chromedp.Navigate(site.URL+"/search?q=core+search+fixture+nojs"),
		chromedp.WaitVisible(`.result-item .result-details-summary`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.result-item .result-link')?.href || ''`, &destinationURL),
		chromedp.Click(`.result-item .result-details-summary`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.result-item details').open`, &detailsOpened),
		chromedp.Evaluate(`document.querySelector('.result-item details').innerText`, &detailsText),
		chromedp.Click(`.result-item .result-details-summary`, chromedp.ByQuery),
		chromedp.Evaluate(`!document.querySelector('.result-item details').open`, &detailsClosed),
	)
	if !detailsOpened || !detailsClosed {
		t.Errorf("no-JS result disclosure did not open and close (opened=%t closed=%t)", detailsOpened, detailsClosed)
	}
	for _, detail := range []string{"Show less", "Destination URL"} {
		if !strings.Contains(detailsText, detail) {
			t.Errorf("no-JS result disclosure omitted %q: %q", detail, detailsText)
		}
	}
	if destinationURL == "" || !strings.Contains(detailsText, destinationURL) {
		t.Errorf("no-JS result disclosure omitted its destination URL %q: %q", destinationURL, detailsText)
	}
}

func TestNoJSCustomBangsExplainBrowserOnlyAvailability(t *testing.T) {
	site := newTestSite(t)
	html := runNoJS(t, chromedp.Navigate(site.URL+"/server/preferences/tools"))
	for _, required := range []string{
		"Custom bangs are unavailable without JavaScript; core search still works.",
		`id="custom-bangs-list" class="custom-bangs-list" hidden`,
		`id="add-custom-bang" class="add-bang-form" hidden`,
	} {
		if !strings.Contains(html, required) {
			t.Errorf("no-JS tools page is missing %q", required)
		}
	}
}

// TestNoJSHomeSearchFormSubmitsNatively verifies the core search flow (the
// only feature IDEA.md defines, "Core Search") works as a plain GET form:
// typing a query and clicking submit must navigate to /search?q=... with no
// script running at all.
func TestNoJSHomeSearchFormSubmitsNatively(t *testing.T) {
	site := newCoreSearchTestSite(t)

	var url, html string
	html = runNoJS(t,
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#searchQuery`, chromedp.ByQuery),
		chromedp.SendKeys(`#searchQuery`, "core search fixture nojs"),
		chromedp.Click(`.search-btn`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-search-results]`, chromedp.ByQuery),
		chromedp.Location(&url),
		chromedp.OuterHTML("html", &html),
	)

	if !strings.Contains(url, "/search") || !strings.Contains(url, "q=core+search+fixture") {
		t.Errorf("no-JS search submit navigated to %q, want the submitted query", url)
	}
	if strings.Count(html, `<article class="result-item">`) != 3 || strings.Count(html, "Shared fixture result") != 1 {
		t.Errorf("no-JS search did not render three deduplicated engine results")
	}
	for _, title := range []string{"Higher priority fixture result", "Lower priority fixture result", "DuckDuckGo", "Wikipedia"} {
		if !strings.Contains(html, title) {
			t.Errorf("no-JS search results are missing %q", title)
		}
	}
}

func TestNoJSSearchFiltersBlockedDomains(t *testing.T) {
	site := newCoreSearchTestSite(t)
	html := runNoJS(t,
		chromedp.Navigate(site.URL+"/search?q=core+search+fixture+blocked+domain&engines=duckduckgo"),
		chromedp.WaitVisible(`[data-search-results]`, chromedp.ByQuery),
	)
	if !strings.Contains(html, "Allowed domain fixture result") {
		t.Fatal("no-JS search page omitted the allowed result")
	}
	if strings.Contains(html, "Blocked domain fixture result") || strings.Contains(html, "blocked.example.test") {
		t.Fatal("no-JS search page exposed a result from a blocked domain")
	}
}

func TestNoJSVideoSearchRendersPeerTubePreviewMetadata(t *testing.T) {
	site := newCoreSearchTestSite(t)
	html := runNoJS(t,
		chromedp.Navigate(site.URL+"/search?q=fixture+clip&category=videos"),
		chromedp.WaitVisible(`.video-result`, chromedp.ByQuery),
	)
	for _, marker := range []string{`data-video-preview-url="/media/preview/peertube/fixture.mp4"`, `data-video-duration="120"`, "Fixture PeerTube clip", "Fixture channel"} {
		if !strings.Contains(html, marker) {
			t.Errorf("no-JS video results omitted %q", marker)
		}
	}
}

func TestNoJSGraphQLExplorerSubmitsNativeQueryForm(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/server/docs/graphql"),
		chromedp.WaitVisible(`#query`, chromedp.ByQuery),
		chromedp.SetValue(`#query`, `{ health { status version } }`),
	); err != nil {
		t.Fatalf("prepare no-JS GraphQL query: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `#run-btn`); err != nil {
		t.Fatalf("submit native GraphQL form: %v", err)
	}
	var body string
	if err := chromedp.Run(ctx, chromedp.Text("body", &body, chromedp.ByQuery)); err != nil {
		t.Fatalf("read native GraphQL response: %v", err)
	}
	if !strings.Contains(body, `"data"`) || !strings.Contains(body, `"status"`) || !strings.Contains(body, `"version"`) {
		t.Fatalf("native GraphQL form response lacks query data: %s", body)
	}
}

func TestNoJSRelatedSearchSuggestions(t *testing.T) {
	site := newTestSite(t)
	query := "nojs related fixture"
	var body string
	runNoJS(t,
		chromedp.Navigate(site.URL+"/api/v1/search/related?q="+url.QueryEscape(query)),
		chromedp.Text("body", &body, chromedp.ByQuery),
	)
	assertRelatedSuggestions(t, body, query)
}

func TestNoJSAutocompleteSuggestions(t *testing.T) {
	site := newTestSite(t)
	query := "nojs autocomplete"
	var body string
	runNoJS(t,
		chromedp.Navigate(site.URL+"/autocomplete?q="+url.QueryEscape(query)),
		chromedp.Text("body", &body, chromedp.ByQuery),
	)
	assertAutocompleteSuggestions(t, body, query)
}

func TestNoJSKeyboardShortcutGuideRemainsReadable(t *testing.T) {
	site := newTestSite(t)
	html := runNoJS(t,
		chromedp.Navigate(site.URL+"/server/help"),
		chromedp.WaitVisible(`#keyboard-shortcuts`, chromedp.ByQuery),
	)
	for _, marker := range []string{`<kbd>/</kbd>`, `<kbd>s</kbd>`, "Settings", `<kbd>Escape</kbd>`} {
		if !strings.Contains(html, marker) {
			t.Errorf("no-JS shortcut guide is missing %q", marker)
		}
	}
}

func TestNoJSSearchCategoryCanBeSelectedNatively(t *testing.T) {
	site := newTestSite(t)
	var pageURL, category, html, referrerPolicy string
	runNoJS(t,
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#categoryInput`, chromedp.ByQuery),
		chromedp.OuterHTML(`#categoryInput`, &html, chromedp.ByQuery),
		chromedp.SetValue(`#categoryInput`, "images", chromedp.ByQuery),
		chromedp.SendKeys(`#searchQuery`, "mountain landscape"),
		chromedp.Click(`.search-btn`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-search-results]`, chromedp.ByQuery),
		chromedp.Location(&pageURL),
		chromedp.AttributeValue(`[data-search-results]`, `data-category`, &category, nil, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('meta[name="referrer"]')?.content || ''`, &referrerPolicy),
	)
	if !strings.Contains(pageURL, "category=images") || category != "images" {
		t.Fatalf("no-JS category search used URL %q and rendered category %q", pageURL, category)
	}
	if referrerPolicy != "no-referrer" {
		t.Errorf("no-JS search referrer policy = %q, want no-referrer", referrerPolicy)
	}
	for _, value := range []string{"general", "images", "videos", "news", "maps", "files", "music", "science", "it", "social"} {
		if !strings.Contains(html, `value="`+value+`"`) {
			t.Errorf("no-JS category selector is missing %q", value)
		}
	}
}

func TestNoJSAdvancedSearchUsesNativeForm(t *testing.T) {
	site := newTestSite(t)
	var pageURL, query, language, region, timeRange string
	runNoJS(t,
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#advanced-search-fallback form`, chromedp.ByQuery),
		chromedp.SetValue(`#nojs-as-allwords`, "golang testing", chromedp.ByQuery),
		chromedp.SetValue(`#nojs-as-exactphrase`, "unit tests", chromedp.ByQuery),
		chromedp.SetValue(`#nojs-as-anywords`, "fast secure", chromedp.ByQuery),
		chromedp.SetValue(`#nojs-as-nonewords`, "java ruby", chromedp.ByQuery),
		chromedp.SetValue(`#nojs-as-site`, "example.com", chromedp.ByQuery),
		chromedp.SetValue(`#nojs-as-filetype`, "pdf", chromedp.ByQuery),
		chromedp.SetValue(`#nojs-as-time`, "week", chromedp.ByQuery),
		chromedp.SetValue(`#nojs-as-lang`, "fr", chromedp.ByQuery),
		chromedp.SetValue(`#nojs-as-region`, "uk", chromedp.ByQuery),
		chromedp.Click(`#advanced-search-fallback form button[type=submit]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-search-results]`, chromedp.ByQuery),
		chromedp.Location(&pageURL),
		chromedp.AttributeValue(`[data-search-results]`, `data-query`, &query, nil, chromedp.ByQuery),
		chromedp.AttributeValue(`[data-search-results]`, `data-lang`, &language, nil, chromedp.ByQuery),
		chromedp.AttributeValue(`[data-search-results]`, `data-region`, &region, nil, chromedp.ByQuery),
		chromedp.AttributeValue(`[data-search-results]`, `data-time-range`, &timeRange, nil, chromedp.ByQuery),
	)
	for _, fragment := range []string{"as_allwords=golang", "as_exactphrase", "as_site=example.com", "as_filetype=pdf", "as_time=week", "as_lang=fr", "as_region=uk"} {
		if !strings.Contains(pageURL, fragment) {
			t.Errorf("native advanced-search URL %q is missing %q", pageURL, fragment)
		}
	}
	if !strings.Contains(query, `"unit tests"`) || !strings.Contains(query, `(fast OR secure)`) || language != "fr" || region != "uk" || timeRange != "week" {
		t.Fatalf("native advanced filters resolved incorrectly: query=%q language=%q region=%q time=%q", query, language, region, timeRange)
	}
}

func TestNoJSAlertCreationActivatesWithoutEmailVerification(t *testing.T) {
	site := newTestSite(t)
	html := runNoJS(t,
		network.SetExtraHTTPHeaders(trustedE2EOriginHeaders(t, site.URL)),
		chromedp.Navigate(site.URL+"/alerts/new?q=accountless%20monitor&category=general"),
		chromedp.WaitVisible(`form[action="/alerts"]`, chromedp.ByQuery),
		chromedp.SetValue("#email", "alerts@example.test", chromedp.ByQuery),
		chromedp.Click(`form[action="/alerts"] button[type=submit]`, chromedp.ByQuery),
		chromedp.WaitVisible("a[href*='/alerts/manage/']", chromedp.ByQuery),
	)
	if !strings.Contains(html, "Your alert is active.") {
		t.Fatalf("created alert did not report active state: %s", snippet(html, "<body"))
	}
	if strings.Contains(strings.ToLower(html), "check your email") || strings.Contains(strings.ToLower(html), "confirm and activate") {
		t.Fatalf("created alert page still requests email verification: %s", snippet(html, "<body"))
	}
	if !strings.Contains(html, "/alerts/manage/") || !strings.Contains(html, ".rss") {
		t.Fatalf("created alert page is missing manage or private RSS links: %s", snippet(html, "<body"))
	}
}

func TestNoJSAlertManageLifecycle(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable JavaScript: %v", err)
	}
	var managePath, value, pageURL, deliveryState string
	if err := chromedp.Run(ctx,
		network.SetExtraHTTPHeaders(trustedE2EOriginHeaders(t, site.URL)),
		chromedp.Navigate(site.URL+"/alerts/new?q=nojs%20alert%20original&category=general"),
		chromedp.WaitVisible(`form[action="/alerts"]`, chromedp.ByQuery),
		chromedp.SetValue("#email", "alerts@example.test", chromedp.ByQuery),
		chromedp.Click(`input[name="deliver_webhook"]`, chromedp.ByQuery),
		chromedp.SetValue(`#webhook_url`, "https://93.184.216.34/fixture", chromedp.ByQuery),
		chromedp.Click(`form[action="/alerts"] button[type=submit]`, chromedp.ByQuery),
		chromedp.WaitVisible("a[href*='/alerts/manage/']", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector("a[href*='/alerts/manage/']").getAttribute('href')`, &managePath),
	); err != nil {
		t.Fatalf("create accountless alert without JavaScript: %v", err)
	}
	if managePath == "" {
		t.Fatal("created no-JS alert did not expose its manage link")
	}
	parsedManageURL, err := url.Parse(managePath)
	if err != nil {
		t.Fatalf("parse alert manage link: %v", err)
	}
	if parsedManageURL.IsAbs() {
		managePath = parsedManageURL.RequestURI()
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+managePath),
		chromedp.WaitVisible(`form[action$="/update"]`, chromedp.ByQuery),
		chromedp.Value("#query", &value, chromedp.ByQuery),
		chromedp.Evaluate(`[document.querySelector('input[name="deliver_webhook"]').checked, document.querySelector('#webhook_url').value].join('|')`, &deliveryState),
	); err != nil {
		t.Fatalf("open no-JS alert management page: %v", err)
	}
	if value != "nojs alert original" {
		t.Fatalf("managed alert query = %q, want original query", value)
	}
	if deliveryState != "true|https://93.184.216.34/fixture" {
		t.Fatalf("managed webhook alert state = %q", deliveryState)
	}
	if err := chromedp.Run(ctx,
		chromedp.SetValue("#query", "nojs alert updated", chromedp.ByQuery),
		chromedp.SetValue("#frequency", "weekly", chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare no-JS alert update: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action$="/update"] button[type=submit]`); err != nil {
		t.Fatalf("submit no-JS alert update: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Poll(`document.querySelector('#query')?.value === 'nojs alert updated'`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Value("#query", &value, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("verify no-JS alert update: %v", err)
	}
	if value != "nojs alert updated" {
		t.Fatalf("updated alert query = %q", value)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action$="/pause"] button`); err != nil {
		t.Fatalf("submit no-JS alert pause: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitReady(`form[action$="/update"]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('form[action$="/pause"] input[name=paused]')?.value === "0"`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Value(`form[action$="/pause"] input[name=paused]`, &value, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("pause alert without JavaScript: %v", err)
	}
	if value != "0" {
		t.Fatalf("paused alert next-action value = %q, want resume value 0", value)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action$="/pause"] button`); err != nil {
		t.Fatalf("submit no-JS alert resume: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitReady(`form[action$="/update"]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('form[action$="/pause"] input[name=paused]')?.value === "1"`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Value(`form[action$="/pause"] input[name=paused]`, &value, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("resume alert without JavaScript: %v", err)
	}
	if value != "1" {
		t.Fatalf("resumed alert next-action value = %q, want pause value 1", value)
	}
	if err := chromedp.Run(ctx, chromedp.Click(`button[popovertarget="delete-alert-popover"]`, chromedp.ByQuery)); err != nil {
		t.Fatalf("open no-JS alert deletion confirmation: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.Poll(`document.querySelector('#delete-alert-popover')?.matches(':popover-open')`, nil,
		chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second))); err != nil {
		t.Fatalf("show no-JS alert deletion confirmation: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action$="/delete"] button[type=submit]`); err != nil {
		t.Fatalf("submit no-JS alert deletion: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitReady(`form[action="/alerts"]`, chromedp.ByQuery),
		chromedp.Poll(`location.pathname === "/alerts/new"`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Location(&pageURL),
	); err != nil {
		t.Fatalf("delete alert without JavaScript: %v", err)
	}
	if !strings.Contains(pageURL, "/alerts/new") {
		t.Fatalf("deleted alert redirected to %q, want alert creation page", pageURL)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+managePath),
		chromedp.WaitVisible(".error-container", chromedp.ByQuery),
		chromedp.Text(".page-title", &value, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("verify deleted no-JS alert token is revoked: %v", err)
	}
	if value != "404" {
		t.Fatalf("deleted alert manage link returned status %q, want 404", value)
	}
}

func TestNoJSOwnerTokenManagementLifecycle(t *testing.T) {
	site := newTestSite(t)
	var primary, linked, updated, rotated string
	var status string
	var managementHidden bool
	primary = createAPIAlertOwner(t, site, "owner token nojs fixture")
	ctx := newBrowserContextWithTimeout(t, 5*time.Minute)
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable script execution: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			err := network.SetCookie("search_owner_token_xJ5yCXLv", primary).
				WithURL(site.URL).WithPath("/").WithHTTPOnly(true).
				WithSameSite(network.CookieSameSiteStrict).Do(ctx)
			return err
		}),
		chromedp.Navigate(site.URL+"/server/preferences/tokens"),
		chromedp.WaitVisible(`.container-lg h1.page-title`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load API-created owner in a no-JS browser: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/server/preferences/tokens"),
		chromedp.SetValue(`form[action="/server/preferences/tokens"] input[name=name]`, "nojs-linked", chromedp.ByQuery),
		chromedp.SetValue(`form[action="/server/preferences/tokens"] select[name=expires_at]`, "7d", chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare linked token creation without JavaScript: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action="/server/preferences/tokens"] button[type=submit]`); err != nil {
		t.Fatalf("submit linked token creation without JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible("#linked-tokens .owner-token-item code[id^='token-value-']", chromedp.ByQuery),
		chromedp.Text("#linked-tokens .owner-token-item code[id^='token-value-']", &linked, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("create linked token without JavaScript: %v", err)
	}
	if primary == "" || linked == "" || primary == linked {
		t.Fatalf("issued tokens invalid: primary present=%t linked present=%t equal=%t", primary != "", linked != "", primary == linked)
	}
	request, err := http.NewRequest(http.MethodPost, site.URL+"/api/v1/server/preferences/tokens", strings.NewReader("name=forbidden"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+linked)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("linked-token management request: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("linked token management request status = %d, want 403", response.StatusCode)
	}
	var action string
	var editOpenAfterClick bool
	var editOpenAfterFields bool
	openActionCtx, cancelOpenAction := context.WithTimeout(ctx, 5*time.Second)
	err = chromedp.Run(openActionCtx,
		chromedp.ScrollIntoView(`.owner-token-edit > summary`, chromedp.ByQuery),
		chromedp.Focus(`.owner-token-edit > summary`, chromedp.ByQuery),
		chromedp.KeyEvent(kb.Enter),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate(`document.querySelector('.owner-token-edit').open`, &editOpenAfterClick),
	)
	cancelOpenAction()
	if err != nil {
		t.Fatalf("click linked-token edit disclosure without JavaScript: %v", err)
	}
	openStateCtx, cancelOpenState := context.WithTimeout(ctx, 5*time.Second)
	err = chromedp.Run(openStateCtx,
		chromedp.Evaluate(`document.querySelector('.owner-token-item form[action$="/update"]').action`, &action),
		chromedp.SetValue(`.owner-token-item form[action$="/update"] input[name=name]`, "nojs-renamed", chromedp.ByQuery),
		chromedp.SetValue(`.owner-token-item form[action$="/update"] select[name=expires_at]`, "30d", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.owner-token-edit').open`, &editOpenAfterFields),
	)
	cancelOpenState()
	if err != nil {
		t.Fatalf("prepare linked-token update without JavaScript: %v", err)
	}
	if !editOpenAfterClick {
		var state string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`(() => { const details = document.querySelector('.owner-token-edit'); const summary = details?.querySelector(':scope > summary'); const rect = summary?.getBoundingClientRect(); const point = rect && document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2); return JSON.stringify({open: !!details?.open, summary: summary?.outerHTML, width: rect?.width, height: rect?.height, top: point?.tagName + '.' + point?.className}); })()`, &state))
		t.Fatalf("linked-token edit disclosure did not open without JavaScript: %s", state)
	}
	var linkedUpdateState string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => { const details = document.querySelector('.owner-token-edit'); const form = details?.querySelector('form[action$="/update"]'); return JSON.stringify({open: !!details?.open, valid: !!form?.checkValidity(), name: form?.querySelector('[name=name]')?.value, expiry: form?.querySelector('[name=expires_at]')?.value}); })()`, &linkedUpdateState)); err != nil {
		t.Fatalf("validate linked-token update form without JavaScript: %v", err)
	}
	if !strings.Contains(linkedUpdateState, `"open":true`) || !strings.Contains(linkedUpdateState, `"valid":true`) {
		t.Fatalf("linked-token update form is closed or invalid without JavaScript: open_after_fields=%t state=%s", editOpenAfterFields, linkedUpdateState)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.owner-token-item form[action$="/update"] button[type=submit]`); err != nil {
		t.Fatalf("submit linked-token update without JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitReady(`.owner-token-item h3`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('.owner-token-item h3')?.textContent.trim() === 'nojs-renamed'`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Text(`.owner-token-item h3`, &updated, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("rename and update linked-token expiry without JavaScript: %v", err)
	}
	if updated != "nojs-renamed" {
		t.Fatalf("linked token name after update = %q", updated)
	}
	var linkedRotationOpen bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector('.owner-token-item details[id^="rotate-token-"]').open`, &linkedRotationOpen)); err != nil {
		t.Fatalf("open linked-token rotation confirmation without JavaScript: %v", err)
	}
	if !linkedRotationOpen {
		if err := chromedp.Run(ctx,
			chromedp.ScrollIntoView(`.owner-token-item details[id^="rotate-token-"] > summary`, chromedp.ByQuery),
			chromedp.Focus(`.owner-token-item details[id^="rotate-token-"] > summary`, chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter),
			chromedp.Sleep(100*time.Millisecond),
			chromedp.Evaluate(`document.querySelector('.owner-token-item details[id^="rotate-token-"]').open`, &linkedRotationOpen),
		); err != nil {
			t.Fatalf("open linked-token rotation confirmation without JavaScript: %v", err)
		}
	}
	if !linkedRotationOpen {
		t.Fatal("linked-token rotation confirmation did not open without JavaScript")
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.owner-token-item form[action$="/rotate"] button[type=submit]`); err != nil {
		t.Fatalf("submit linked-token rotation without JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible("#linked-tokens .owner-token-item code[id^='token-value-']", chromedp.ByQuery),
		chromedp.Text("#linked-tokens .owner-token-item code[id^='token-value-']", &rotated, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("rotate linked token without JavaScript: %v", err)
	}
	if rotated == "" || rotated == linked {
		t.Fatalf("linked token rotation did not replace credential: old=%t new=%t", linked != "", rotated != "")
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(site.URL+"/server/preferences/tokens")); err != nil {
		t.Fatalf("reload preferences before revealing owner token: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action="/server/preferences/token/reveal"] button`); err != nil {
		t.Fatalf("submit primary-token reveal without JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible("#primary-token-value", chromedp.ByQuery),
		chromedp.Text("#primary-token-value", &status, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("reveal primary token without JavaScript: %v", err)
	}
	if status != primary {
		t.Fatalf("revealed primary token does not match issued token")
	}
	var linkedID string
	var linkedStatus string
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`document.querySelector('.owner-token-item form[action$="/revoke"]').action.split('/').slice(-2, -1)[0]`, &linkedID),
	); err != nil {
		t.Fatalf("read linked-token revoke route: %v", err)
	}
	var linkedRevokeOpen bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector('.owner-token-item details[id^="revoke-token-"]').open`, &linkedRevokeOpen)); err != nil {
		t.Fatalf("open linked-token revoke confirmation: %v", err)
	}
	if !linkedRevokeOpen {
		if err := chromedp.Run(ctx,
			chromedp.ScrollIntoView(`.owner-token-item details[id^="revoke-token-"] > summary`, chromedp.ByQuery),
			chromedp.Focus(`.owner-token-item details[id^="revoke-token-"] > summary`, chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter),
			chromedp.Sleep(100*time.Millisecond),
			chromedp.Evaluate(`document.querySelector('.owner-token-item details[id^="revoke-token-"]').open`, &linkedRevokeOpen),
		); err != nil {
			t.Fatalf("open linked-token revoke confirmation: %v", err)
		}
	}
	if !linkedRevokeOpen {
		t.Fatal("linked-token revoke confirmation did not open without JavaScript")
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.owner-token-item form[action$="/revoke"] button[type="submit"]`); err != nil {
		t.Fatalf("submit linked-token revoke without JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`.owner-token-item`, chromedp.ByQuery),
		chromedp.Text(`.owner-token-item .owner-token-status`, &linkedStatus, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("revoke linked token without JavaScript: %v", err)
	}
	if linkedID == "" {
		t.Fatal("linked token revoke route had no ID")
	}
	if !strings.Contains(strings.ToLower(linkedStatus), "revoked") {
		t.Fatalf("linked token after revocation has status %q", linkedStatus)
	}
	var primaryPopoverOpen bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector('#rotate-primary-popover')?.matches(':popover-open') === true`, &primaryPopoverOpen)); err != nil {
		t.Fatalf("wait for primary-token rotation confirmation: %v", err)
	}
	if !primaryPopoverOpen {
		if err := chromedp.Run(ctx,
			chromedp.ScrollIntoView(`button[popovertarget="rotate-primary-popover"]`, chromedp.ByQuery),
			chromedp.Focus(`button[popovertarget="rotate-primary-popover"]`, chromedp.ByQuery),
			chromedp.KeyEvent(kb.Enter),
			chromedp.Sleep(50*time.Millisecond),
			chromedp.Evaluate(`document.querySelector('#rotate-primary-popover')?.matches(':popover-open') === true`, &primaryPopoverOpen),
		); err != nil {
			t.Fatalf("open primary-token rotation confirmation: %v", err)
		}
	}
	if !primaryPopoverOpen {
		var popoverState string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`(() => { const button = document.querySelector('button[popovertarget="rotate-primary-popover"]'); const popover = document.querySelector('#rotate-primary-popover'); const rect = button?.getBoundingClientRect(); const center = rect && document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2); return JSON.stringify({supported: 'showPopover' in HTMLElement.prototype, open: !!popover?.matches(':popover-open'), attribute: popover?.getAttribute('popover'), button: button?.outerHTML, center: center?.outerHTML.slice(0, 160)}); })()`, &popoverState))
		t.Fatalf("primary-token rotation confirmation did not open without JavaScript: %s", popoverState)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action="/server/preferences/token/rotate"] button[type="submit"]`); err != nil {
		t.Fatalf("submit primary-token rotation without JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible("#primary-token-value", chromedp.ByQuery),
		chromedp.Text("#primary-token-value", &rotated, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("rotate primary token without JavaScript: %v", err)
	}
	if rotated == "" || rotated == primary {
		t.Fatal("primary token rotation did not replace credential")
	}
	request, err = http.NewRequest(http.MethodGet, site.URL+"/api/v1/server/preferences/tokens", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+primary)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("request with rotated primary token: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("rotated primary token status = %d, want 401", response.StatusCode)
	}
	if err := chromedp.Run(ctx, network.ClearBrowserCookies()); err != nil {
		t.Fatalf("clear owner-token browser cookie without JavaScript: %v", err)
	}
	if err := setEssentialConsent(ctx); err != nil {
		t.Fatalf("restore essential-only consent after clearing owner cookie: %v", err)
	}
	restorePageCtx, cancelRestorePage := context.WithTimeout(ctx, 10*time.Second)
	err = chromedp.Run(restorePageCtx,
		chromedp.Navigate(site.URL+"/server/preferences/tokens"),
		chromedp.WaitVisible(`.container-lg h1.page-title`, chromedp.ByQuery),
	)
	cancelRestorePage()
	if err != nil {
		t.Fatalf("load restore-only owner-token page without JavaScript: %v", err)
	}
	var restoredPageState string
	inspectRestoreCtx, cancelInspectRestore := context.WithTimeout(ctx, 5*time.Second)
	err = chromedp.Run(inspectRestoreCtx,
		chromedp.Evaluate(`JSON.stringify({restoreSection: !!document.querySelector('.owner-token-restore'), restoreDetails: !!document.querySelector('.owner-token-restore details'), restoreInput: !!document.querySelector('#restore-owner-token'), ownerPrimary: !!document.querySelector('#primary-token-value') || !!document.querySelector('.owner-token-actions')})`, &restoredPageState),
	)
	cancelInspectRestore()
	if err != nil {
		t.Fatalf("inspect restore-only owner-token page: %v", err)
	}
	if !strings.Contains(restoredPageState, `"restoreInput":true`) {
		t.Fatalf("restore-only owner-token page is missing its form: %s", restoredPageState)
	}
	openRestoreCtx, cancelOpenRestore := context.WithTimeout(ctx, 10*time.Second)
	err = chromedp.Run(openRestoreCtx,
		chromedp.ScrollIntoView(`.owner-token-restore details > summary`, chromedp.ByQuery),
		chromedp.Focus(`.owner-token-restore details > summary`, chromedp.ByQuery),
		chromedp.KeyEvent(kb.Enter),
		chromedp.Poll(`document.querySelector('.owner-token-restore details')?.open === true`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.WaitVisible(`#restore-owner-token`, chromedp.ByQuery),
		chromedp.SetValue(`#restore-owner-token`, rotated, chromedp.ByQuery),
	)
	cancelOpenRestore()
	if err != nil {
		t.Fatalf("prepare restored owner token without JavaScript: %v (page state %s)", err, restoredPageState)
	}
	navigated := make(chan struct{}, 1)
	chromedp.ListenTarget(ctx, func(event interface{}) {
		if frameEvent, ok := event.(*page.EventFrameNavigated); ok && frameEvent.Frame.ParentID == "" {
			select {
			case navigated <- struct{}{}:
			default:
			}
		}
	})
	var restoreButtonState string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => { const details = document.querySelector('.owner-token-restore details'); const form = document.querySelector('form[action="/server/preferences/token/restore"]'); const button = form?.querySelector('button[type="submit"]'); const rect = button?.getBoundingClientRect(); return JSON.stringify({open: !!details?.open, valid: !!form?.checkValidity(), button: !!button, disabled: !!button?.disabled, width: rect?.width, height: rect?.height, top: rect?.top, bottom: rect?.bottom}); })()`, &restoreButtonState)); err != nil {
		t.Fatalf("inspect restore submit control: %v", err)
	}
	restoreButton := `form[action="/server/preferences/token/restore"] button[type="submit"]`
	for _, action := range []struct {
		name   string
		action chromedp.Action
	}{
		{name: "wait for submit button", action: chromedp.WaitVisible(restoreButton, chromedp.ByQuery)},
		{name: "focus submit button", action: chromedp.Focus(restoreButton, chromedp.ByQuery)},
		{name: "activate submit button", action: chromedp.KeyEvent(kb.Enter)},
	} {
		actionCtx, cancelAction := context.WithTimeout(ctx, 5*time.Second)
		err = chromedp.Run(actionCtx, action.action)
		cancelAction()
		if err != nil {
			t.Fatalf("%s without JavaScript: %v", action.name, err)
		}
	}
	select {
	case <-navigated:
	case <-time.After(5 * time.Second):
		t.Fatal("restored owner-token submission did not navigate")
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`.container-lg h1.page-title`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("restore rotated primary token without JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.ScrollIntoView(`button[popovertarget="forget-owner-popover"]`, chromedp.ByQuery),
		waitForClickTarget(`button[popovertarget="forget-owner-popover"]`),
		chromedp.Click(`button[popovertarget="forget-owner-popover"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("open saved-token forget confirmation without JavaScript: %v", err)
	}
	if err := pressEnterAndWaitForMainFrameNavigation(ctx, `form[action="/server/preferences/token/forget"] button[type="submit"]`); err != nil {
		t.Fatalf("forget saved owner token without JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`#restore-owner-token`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#linked-tokens') === null`, &managementHidden),
	); err != nil {
		t.Fatalf("verify restore-only state after forgetting browser token: %v", err)
	}
	if !managementHidden {
		t.Fatal("owner-token page showed management content after forgetting the browser token")
	}
}

func createAPIAlertOwner(t *testing.T, site *httptest.Server, query string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{
		"query": query, "category": "general", "language": "en", "safe_search": 1,
		"frequency": "daily", "email": "alerts@example.test", "deliver_rss": "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, site.URL+"/api/v1/alerts", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("create API alert owner: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("create API alert owner returned %d: %s", response.StatusCode, snippet(string(body), `"error"`))
	}
	var result struct {
		Data struct {
			OwnerToken string `json:"owner_token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatalf("decode API owner token: %v", err)
	}
	if result.Data.OwnerToken == "" {
		t.Fatal("API alert creation returned no owner token")
	}
	return result.Data.OwnerToken
}

func TestNoJSQRShorteningUsesEncryptedLocalRedirect(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable script execution: %v", err)
	}
	target := "https://example.test/privacy"
	pageURL := site.URL + "/direct/qr?url=" + url.QueryEscape(target)
	var html string
	if err := chromedp.Run(ctx, chromedp.Navigate(pageURL), chromedp.WaitVisible("#shorten_url", chromedp.ByQuery), chromedp.OuterHTML("html", &html)); err != nil {
		t.Fatalf("load no-JS QR options: %v", err)
	}
	if !strings.Contains(html, `method="post"`) || !strings.Contains(html, `name="shorten_url"`) || !strings.Contains(html, `action="/direct/qr?url=`) {
		t.Fatalf("QR shortener is not available as a native form: %s", snippet(html, "<form"))
	}

	csrfSession := newSessionOnSite(t, site)
	requestHost := func(request *http.Request) {
		request.Host = "search.example.test"
	}
	token, csrfCookie := csrfSession.csrfTokenFor("/direct/qr?url="+url.QueryEscape(target), requestHost)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range map[string]string{"csrf_token": token, "shorten_url": "1"} {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, pageURL, &body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("User-Agent", browserUserAgent)
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.Header.Set("Sec-Fetch-Mode", "navigate")
	request.Header.Set("Sec-Fetch-Dest", "document")
	request.Header.Set("Origin", "http://search.example.test")
	request.Header.Set("Referer", "http://search.example.test/direct/qr?url="+url.QueryEscape(target))
	requestHost(request)
	request.AddCookie(csrfCookie)
	response, err := csrfSession.client.Do(request)
	if err != nil {
		t.Fatalf("submit QR shortening form: %v", err)
	}
	defer response.Body.Close()
	result, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read shortened QR response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("QR shortening returned %d with Location %q; response: %s", response.StatusCode, response.Header.Get("Location"), snippet(string(result), `class="error-container"`))
	}
	shortLinkStart := strings.Index(string(result), `<a class="btn btn-secondary" href="/s/`)
	if shortLinkStart < 0 {
		encodedAt := strings.Index(string(result), `<pre class="code-block" tabindex="0"><code>`)
		encoded := "missing"
		if encodedAt >= 0 {
			encodedAt += len(`<pre class="code-block" tabindex="0"><code>`)
			encodedEnd := strings.Index(string(result)[encodedAt:], `</code>`)
			if encodedEnd >= 0 {
				encoded = string(result[encodedAt : encodedAt+encodedEnd])
			}
		}
		t.Fatalf("QR page did not show the local short URL; encoded=%q; checkbox=%t", encoded, strings.Contains(string(result), `name="shorten_url"`))
	}
	hrefStart := strings.Index(string(result)[shortLinkStart:], `href="`)
	if hrefStart < 0 {
		t.Fatal("short URL link has no href")
	}
	hrefStart += shortLinkStart + len(`href="`)
	hrefEnd := strings.IndexByte(string(result)[hrefStart:], '"')
	shortURL := string(result[hrefStart : hrefStart+hrefEnd])
	parsed, err := url.Parse(shortURL)
	if err != nil || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/s/") {
		t.Fatalf("short URL link = %q, want an origin-relative /s/ path", shortURL)
	}
	encodedStart := strings.Index(string(result)[shortLinkStart:], `<pre class="code-block" tabindex="0"><code>`)
	if encodedStart < 0 {
		t.Fatal("shortened QR content is missing")
	}
	encodedStart += shortLinkStart + len(`<pre class="code-block" tabindex="0"><code>`)
	encodedEnd := strings.Index(string(result)[encodedStart:], `</code>`)
	encoded := ""
	if encodedEnd >= 0 {
		encoded = string(result[encodedStart : encodedStart+encodedEnd])
	}
	resolvedShortURL := "http://search.example.test" + parsed.RequestURI()
	if encodedEnd < 0 || encoded != resolvedShortURL {
		t.Fatalf("QR content = %q, want resolved short URL %q", encoded, resolvedShortURL)
	}
	client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	redirect, err := client.Get(site.URL + parsed.RequestURI())
	if err != nil {
		t.Fatalf("request local short link: %v", err)
	}
	defer redirect.Body.Close()
	if redirect.StatusCode != http.StatusFound || redirect.Header.Get("Location") != target {
		t.Fatalf("short-link response = %d, Location %q; want 302 to original target", redirect.StatusCode, redirect.Header.Get("Location"))
	}
	if redirect.Header.Get("Cache-Control") != "private, no-store" || redirect.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("short-link response is missing privacy headers: %v", redirect.Header)
	}
}

func TestNoJSThemeFormAppliesWithoutScript(t *testing.T) {
	site := newTestSite(t)

	html := runNoJS(t,
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`form.theme-toggle-form button.theme-button`, chromedp.ByQuery),
		chromedp.Click(`form.theme-toggle-form button.theme-button`, chromedp.ByQuery),
		chromedp.WaitVisible(`html.theme-light`, chromedp.ByQuery),
	)

	if !strings.Contains(html, `class="theme-light`) {
		t.Errorf("no-JS theme form: page did not switch to theme-light: %s", snippet(html, `class="theme-`))
	}
}

// TestNoJSPreferencesFormSavesWithoutScript exercises the "User Preferences"
// feature's localStorage-free path: the settings form must still round-trip
// through a real POST when there is no script to intercept it.
func TestNoJSPreferencesFormSavesWithoutScript(t *testing.T) {
	site := newTestSite(t)

	var html string
	var preferencesHTML string
	var enginePreferencesState string
	var videoPreviewsEnabled bool
	ctx := newBrowserContextWithTimeout(t, 2*time.Minute)
	if err := chromedp.Run(ctx,
		emulation.SetScriptExecutionDisabled(true),
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.WaitVisible(`#general-settings`, chromedp.ByQuery),
		chromedp.SetValue(`#theme`, "light", chromedp.ByQuery),
		chromedp.SetValue(`#font-size`, "large", chromedp.ByQuery),
		chromedp.SetValue(`#results-density`, "compact", chromedp.ByQuery),
		chromedp.SetValue(`#accent-color`, "#123abc", chromedp.ByQuery),
		chromedp.SetValue(`#lang`, "de", chromedp.ByQuery),
		chromedp.SetValue(`#weather-units`, "metric", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#video-previews').checked = false`, nil),
		chromedp.Evaluate(`(() => { const controls = Array.from(document.querySelectorAll('input[name="search_pref_engine"][value$=":general"]')); controls.forEach(input => { input.checked = false; }); if (controls[0]) controls[0].checked = true; })()`, nil),
		chromedp.Evaluate(`document.querySelector('#widget-toggles input[name="widget"][value="clock"]').checked = false`, nil),
	); err != nil {
		t.Fatalf("prepare no-JS preferences: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `#save-preferences`); err != nil {
		t.Fatalf("save preferences without JavaScript: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.OuterHTML("html", &html),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.OuterHTML("html", &preferencesHTML),
		chromedp.Evaluate(`document.querySelector('#video-previews').checked`, &videoPreviewsEnabled),
		chromedp.Evaluate(`JSON.stringify(Array.from(document.querySelectorAll('input[name="search_pref_engine"][value$=":general"]:checked')).map(input => input.value.split(':')[0]))`, &enginePreferencesState),
	); err != nil {
		t.Fatalf("read back no-JS preferences: %v", err)
	}
	if strings.Contains(html, `data-widget="clock"`) {
		t.Errorf("no-JS saved widget selection still renders the removed clock widget")
	}
	if !strings.Contains(html, `class="theme-light`) {
		t.Errorf("no-JS saved theme did not persist to homepage")
	}
	if !strings.Contains(html, `font-size-large results-density-compact`) || !strings.Contains(html, `/static/css/runtime.css`) {
		t.Errorf("no-JS visual preferences did not persist to homepage: %s", snippet(html, `<html`))
	}
	if !strings.Contains(html, `<html lang="de"`) || !strings.Contains(html, `aria-label="Suchen"`) {
		t.Errorf("no-JS saved language did not localize the homepage: %s", snippet(html, `<html`))
	}
	if !strings.Contains(preferencesHTML, `id="weather-units"`) || !strings.Contains(preferencesHTML, `value="metric" selected`) {
		t.Errorf("no-JS weather unit override did not persist: %s", snippet(preferencesHTML, `id="weather-units"`))
	}
	for _, marker := range []string{`id="font-size"`, `value="large" selected`, `id="results-density"`, `value="compact" selected`, `id="accent-color" name="search_pref_accent_color" value="#123abc"`} {
		if !strings.Contains(preferencesHTML, marker) {
			t.Errorf("no-JS visual preference did not persist; missing %q", marker)
		}
	}
	if videoPreviewsEnabled {
		t.Errorf("no-JS video preview preference did not persist as disabled")
	}
	var selectedEngines []string
	if err := json.Unmarshal([]byte(enginePreferencesState), &selectedEngines); err != nil {
		t.Fatalf("decode no-JS engine preferences %q: %v", enginePreferencesState, err)
	}
	if len(selectedEngines) != 1 {
		t.Errorf("no-JS engine selection did not persist: %#v", selectedEngines)
	}
	for _, marker := range []string{`id="custom-css"`, `name="search_pref_custom_css"`, `maxlength="64"`, `action="/server/preferences"`} {
		if !strings.Contains(preferencesHTML, marker) {
			t.Errorf("no-JS preferences page omitted custom CSS control %q", marker)
		}
	}
}

func TestNoJSPreferencesResetUsesNativePost(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var cookies string
	if err := chromedp.Run(ctx,
		emulation.SetScriptExecutionDisabled(true),
		network.SetCookie("theme", "light").WithURL(site.URL),
		network.SetCookie("lang", "de").WithURL(site.URL),
		network.SetCookie("search_pref_font_size", "large").WithURL(site.URL),
		network.SetCookie("search_widgets", "none").WithURL(site.URL),
		network.SetCookie("search_widget_weather_units", "imperial").WithURL(site.URL),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.WaitVisible(`#reset-prefs`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare no-JS preference reset: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.Click(`#reset-prefs`, chromedp.ByQuery)); err != nil {
		t.Fatalf("open no-JS preference reset confirmation: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `#reset-preferences button[type=submit]`); err != nil {
		t.Fatalf("submit no-JS preference reset: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.Evaluate(`document.cookie`, &cookies)); err != nil {
		t.Fatalf("read no-JS reset cookies: %v", err)
	}
	for _, name := range []string{"theme=", "lang=", "search_pref_font_size=", "search_widgets=", "search_widget_weather_units="} {
		if strings.Contains(cookies, name) {
			t.Errorf("no-JS reset left %s in browser cookies: %q", name, cookies)
		}
	}
}

func TestNoJSCookieConsentSettingsSaveFromPreferences(t *testing.T) {
	site := newTestSite(t)
	var preferencesHTML string
	ctx := newBrowserContextWithTimeout(t, 2*time.Minute)
	if err := chromedp.Run(ctx,
		emulation.SetScriptExecutionDisabled(true),
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.WaitVisible(`#general-settings`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#consent-preferences').checked = true`, nil),
		chromedp.Evaluate(`document.querySelector('#consent-analytics').checked = false`, nil),
	); err != nil {
		t.Fatalf("prepare no-JS cookie consent settings: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `#save-preferences`); err != nil {
		t.Fatalf("submit no-JS cookie consent settings: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(site.URL+"/server/preferences"), chromedp.WaitVisible(`#general-settings`, chromedp.ByQuery), chromedp.OuterHTML("html", &preferencesHTML)); err != nil {
		t.Fatalf("read no-JS cookie consent settings: %v", err)
	}
	if !strings.Contains(preferencesHTML, `id="consent-preferences" name="consent_preferences" value="on" form="general-settings" role="switch" aria-checked="true" checked`) {
		t.Errorf("saved preference-cookie consent is not checked: %s", snippet(preferencesHTML, `id="consent-preferences"`))
	}
	if !strings.Contains(preferencesHTML, `id="consent-analytics" name="consent_analytics" value="on" form="general-settings" role="switch" aria-checked="false"`) {
		t.Errorf("saved analytics consent is not unchecked: %s", snippet(preferencesHTML, `id="consent-analytics"`))
	}
}

func TestNoJSMobilePreferencesLinkNavigatesToFullSettings(t *testing.T) {
	site := newTestSite(t)
	var pageURL string
	runNoJS(t,
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(site.URL+"/"),
		chromedp.Click(`.site-header-actions a[href="/server/preferences"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`#general-settings`, chromedp.ByQuery),
		chromedp.Location(&pageURL),
	)
	if !strings.Contains(pageURL, "/server/preferences") {
		t.Fatalf("no-JS mobile preferences link navigated to %q, want full settings", pageURL)
	}
}

func TestNoJSCrossDevicePreferenceSyncUsesNativeForm(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	code := base64.RawURLEncoding.EncodeToString([]byte("theme=light&lang=de&search_pref_category=images&search_pref_font_size=large&search_pref_results_density=compact&search_pref_accent_color=%23123abc&search_pref_custom_css=html%7B--custom-css-sync-fixture%3Ablue%7D"))
	var homepage, preferencePage string
	if err := chromedp.Run(ctx,
		emulation.SetScriptExecutionDisabled(true),
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/server/preferences/sync"),
		chromedp.SetValue(`#sync-code-input`, code, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare no-JS cross-device preference import: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action="/server/preferences/sync"] button[type="submit"]`); err != nil {
		t.Fatalf("submit no-JS cross-device preference import: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.OuterHTML("html", &homepage),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.OuterHTML("html", &preferencePage),
	); err != nil {
		t.Fatalf("no-JS cross-device preference import: %v", err)
	}
	if !strings.Contains(homepage, `class="theme-light`) || !strings.Contains(homepage, `<html lang="de"`) {
		t.Fatalf("imported theme/language were not applied on the receiving device: %s", snippet(homepage, `<html`))
	}
	for _, marker := range []string{`font-size-large`, `results-density-compact`, `/static/css/runtime.css`, `/static/css/custom.css`} {
		if !strings.Contains(homepage, marker) {
			t.Errorf("no-JS sync did not apply visual preference %q: %s", marker, snippet(homepage, `<html`))
		}
	}
	if !strings.Contains(preferencePage, `value="images" selected`) {
		t.Fatal("imported search category did not persist")
	}
}

// TestNoJSInstantAnswersRenderServerSide verifies answer content and QR
// downloads are present in the first response when JavaScript is disabled.
func TestNoJSInstantAnswersRenderServerSide(t *testing.T) {
	site := newTestSite(t)
	html := runNoJS(t,
		chromedp.Navigate(site.URL+"/search?q=qr+offline+fixture"),
		chromedp.WaitVisible(`.instant-answer-content .qr-result`, chromedp.ByQuery),
	)
	for _, marker := range []string{`class="qr-result"`, `download="qr-256.png"`, `download="qr.svg"`} {
		if !strings.Contains(html, marker) {
			t.Errorf("no-JS QR answer is missing %q", marker)
		}
	}
}

// TestNoJSDirectQRDownloadsRender verifies the full-page QR generator is
// server-rendered and its download choices remain ordinary links without JS.
func TestNoJSDirectQRDownloadsRender(t *testing.T) {
	site := newTestSite(t)
	html := runNoJS(t,
		chromedp.Navigate(site.URL+"/direct/qr/hello%20world"),
		chromedp.WaitVisible(`[data-type="qr"]`, chromedp.ByQuery),
	)
	for _, marker := range []string{`download="qr-128.png"`, `download="qr-256.png"`, `download="qr-512.png"`, `download="qr-1024.png"`} {
		if !strings.Contains(html, marker) {
			t.Errorf("no-JS full-page QR answer is missing %q", marker)
		}
	}
}

// TestNoJSQRCustomizationSubmitsNatively verifies QR size, error correction,
// and color customization through the native server-rendered POST form.
func TestNoJSQRCustomizationSubmitsNatively(t *testing.T) {
	site := newTestSite(t)
	var pageURL, html string
	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx,
		emulation.SetScriptExecutionDisabled(true),
		chromedp.Navigate(site.URL+"/direct/qr/hello%20world"),
		chromedp.SetValue(`select[name="size"]`, "S", chromedp.ByQuery),
		chromedp.SetValue(`select[name="level"]`, "Q", chromedp.ByQuery),
		chromedp.SetValue(`input[name="foreground"]`, "#123456", chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare no-JS QR customization: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `[data-type="qr"] form[method="post"] button[type="submit"]`); err != nil {
		t.Fatalf("submit no-JS QR customization: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`[data-type="qr"]`, chromedp.ByQuery),
		chromedp.Location(&pageURL),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		t.Fatalf("no-JS QR customization: %v", err)
	}
	parsedURL, err := url.Parse(pageURL)
	if err != nil || parsedURL.Path != "/direct/qr" || parsedURL.Query().Get("url") != "hello world" {
		t.Errorf("QR form navigated to unexpected URL %q", pageURL)
	}
	for _, marker := range []string{`value="S" selected`, `value="Q" selected`, `value="#123456"`, `width="128" height="128"`} {
		if !strings.Contains(html, marker) {
			t.Errorf("customized QR HTML missing %q", marker)
		}
	}
}

// TestNoJSLocalInstantAnswerFeatures verifies deterministic instant answers
// stay available with script execution disabled.
func TestNoJSLocalInstantAnswerFeatures(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContextWithTimeout(t, 5*time.Minute)
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable script execution: %v", err)
	}
	for _, tc := range localInstantAnswerPages {
		t.Run(tc.name, func(t *testing.T) {
			var html string
			if err := chromedp.Run(ctx,
				chromedp.Navigate(site.URL+"/search?q="+url.QueryEscape(tc.query)),
				chromedp.WaitVisible(`.instant-answer-box[data-type="`+tc.typeName+`"]`, chromedp.ByQuery),
				chromedp.OuterHTML("html", &html),
			); err != nil {
				t.Fatalf("no-JS %s: %v", tc.name, err)
			}
			if !strings.Contains(html, `class="instant-answer-content"`) {
				t.Errorf("no-JS %s returned no answer content", tc.name)
			}
			assertInstantAnswerFixture(t, tc.typeName, html)
		})
	}
}

// TestNoJSLocalDirectAnswerFeatures verifies deterministic direct-answer pages
// render their answer content with script execution disabled.
func TestNoJSLocalDirectAnswerFeatures(t *testing.T) {
	site := newTestSite(t)
	for _, tc := range localDirectAnswerPages {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newBrowserContext(t)
			if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
				t.Fatalf("disable script execution: %v", err)
			}
			var answerText string
			if err := chromedp.Run(ctx, chromedp.Navigate(site.URL+tc.path)); err != nil {
				t.Fatalf("no-JS %s navigation: %v", tc.name, err)
			}
			var pageHTML string
			var chmodFormAction string
			var chmodSubmitPresent bool
			if err := chromedp.Run(ctx,
				chromedp.OuterHTML("html", &pageHTML),
				chromedp.Evaluate(`document.querySelector('.direct-content')?.innerText || ''`, &answerText),
				chromedp.Evaluate(`document.querySelector('.chmod-form')?.getAttribute('action') || ''`, &chmodFormAction),
				chromedp.Evaluate(`!!document.querySelector('.chmod-submit')`, &chmodSubmitPresent),
			); err != nil {
				t.Fatalf("no-JS %s page: %v", tc.name, err)
			}
			if !strings.Contains(pageHTML, `<body class="page-direct"`) || !strings.Contains(pageHTML, `data-type="`+tc.typeName+`"`) {
				t.Fatalf("no-JS %s unexpected page: %s", tc.name, snippet(pageHTML, "<body"))
			}
			if len(strings.TrimSpace(answerText)) < 20 {
				t.Errorf("no-JS %s answer is empty or incomplete: %q", tc.name, answerText)
			}
			assertDirectAnswerFixture(t, tc.typeName, tc.path, answerText)
			if tc.typeName == "cve" && !strings.Contains(pageHTML, `<h1 class="page-title">CVE-2021-44228</h1>`) {
				t.Error("no-JS CVE identifier is missing from the page title")
			}
			assertFormatterHighlighting(t, tc.typeName, tc.path, pageHTML)
			if tc.typeName == "chmod" && strings.Count(pageHTML, `class="chmod-toggle"`) != 9 {
				t.Errorf("no-JS %s rendered %d permission controls, want 9", tc.name, strings.Count(pageHTML, `class="chmod-toggle"`))
			}
			if tc.typeName == "chmod" && (chmodFormAction != "/direct/chmod" || !chmodSubmitPresent) {
				t.Errorf("no-JS %s is missing its native permission update form", tc.name)
			}
			if tc.typeName == "man" {
				assertManPageControls(t, pageHTML)
			}
			if strings.Contains(tc.name, "Wikipedia") {
				assertFullWikipediaFixture(t, pageHTML)
				if strings.Contains(tc.name, "localized") && !strings.Contains(pageHTML, `value="de" selected`) {
					t.Error("localized Wikipedia answer did not preserve the selected language")
				}
			}
		})
	}
}

func TestNoJSDirectoryScanPagination(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable script execution: %v", err)
	}
	navigated := make(chan struct{}, 1)
	chromedp.ListenTarget(ctx, func(event interface{}) {
		frameEvent, ok := event.(*page.EventFrameNavigated)
		if ok && frameEvent.Frame.ParentID == "" {
			select {
			case navigated <- struct{}{}:
			default:
			}
		}
	})
	if err := chromedp.Run(ctx, chromedp.Navigate(site.URL+"/direct/directory/fixture")); err != nil {
		t.Fatalf("open directory listing: %v", err)
	}
	loadPage := func(selector, expectedRange string) {
		t.Helper()
	drainNavigationEvents:
		for {
			select {
			case <-navigated:
			default:
				break drainNavigationEvents
			}
		}
		err := chromedp.Run(ctx, chromedp.Click(selector, chromedp.ByQuery))
		if err != nil {
			select {
			case <-navigated:
			default:
				t.Fatalf("submit no-JS directory page: %v", err)
			}
		}
		select {
		case <-navigated:
		case <-time.After(5 * time.Second):
			t.Fatal("no-JS directory form did not navigate")
		}
		if err := chromedp.Run(ctx,
			chromedp.WaitReady("body", chromedp.ByQuery),
			chromedp.Poll(`document.querySelector('.directory-file-range')?.textContent.includes("`+expectedRange+`") === true`, nil,
				chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		); err != nil {
			t.Fatalf("no-JS directory page %q did not render: %v", expectedRange, err)
		}
	}
	loadPage(`.directory-scan-link`, "Scanned files 1–500 of 1201")
	loadPage(`.directory-page-link[data-page-direction="next"]`, "Scanned files 501–1000 of 1201")
	var firstFile, lastFile string
	if err := chromedp.Run(ctx,
		chromedp.Text(`.directory-files li:first-child a`, &firstFile, chromedp.ByQuery),
		chromedp.Text(`.directory-files li:last-child a`, &lastFile, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("read no-JS directory page: %v", err)
	}
	if firstFile != "file-0499.bin" || lastFile != "file-0998.bin" {
		t.Fatalf("no-JS second page contains %q through %q", firstFile, lastFile)
	}
	loadPage(`.directory-page-link[data-page-direction="next"]`, "Scanned files 1001–1201 of 1201")
}

func TestNoJSChmodPermissionFormSubmits(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx,
		emulation.SetScriptExecutionDisabled(true),
		chromedp.Navigate(site.URL+"/direct/chmod/700"),
		chromedp.WaitVisible(`.chmod-form`, chromedp.ByQuery),
		chromedp.Click(`.chmod-toggle[data-principal="g"][data-permission="read"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare no-JS chmod form: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.chmod-submit`); err != nil {
		t.Fatalf("submit no-JS chmod form: %v", err)
	}
	var result struct {
		Octal    string `json:"octal"`
		Symbolic string `json:"symbolic"`
		Command  string `json:"command"`
		URL      string `json:"url"`
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`[data-chmod-calculator]`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const text = selector => document.querySelector(selector)?.textContent.trim() || '';
			return {octal: text('[data-chmod-octal]'), symbolic: text('[data-chmod-symbolic]'), command: text('[data-chmod-command]'), url: location.href};
		})()`, &result),
	); err != nil {
		t.Fatalf("read no-JS chmod result: %v", err)
	}
	if result.Octal != "740" || result.Symbolic != "rwxr-----" || result.Command != "chmod 740 filename" || !strings.Contains(result.URL, "grid=1") {
		t.Errorf("no-JS chmod result = %q, %q, %q at %q; want 740, rwxr-----, chmod 740 filename, and grid query", result.Octal, result.Symbolic, result.Command, result.URL)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/direct/chmod/740"),
		chromedp.WaitVisible(`.chmod-form`, chromedp.ByQuery),
		chromedp.Click(`.chmod-toggle[data-principal="g"][data-permission="write"]`, chromedp.ByQuery),
		chromedp.Click(`.chmod-toggle[data-principal="g"][data-permission="execute"]`, chromedp.ByQuery),
		chromedp.Click(`.chmod-toggle[data-principal="o"][data-permission="read"]`, chromedp.ByQuery),
		chromedp.Click(`.chmod-toggle[data-principal="o"][data-permission="write"]`, chromedp.ByQuery),
		chromedp.Click(`.chmod-toggle[data-principal="o"][data-permission="execute"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare dangerous no-JS chmod mode: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.chmod-submit`); err != nil {
		t.Fatalf("submit dangerous no-JS chmod mode: %v", err)
	}
	var dangerousResult string
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`[data-chmod-warning]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('[data-chmod-octal]')?.textContent.trim() || ''`, &dangerousResult),
	); err != nil {
		t.Fatalf("read dangerous no-JS chmod result: %v", err)
	}
	if dangerousResult != "777" {
		t.Errorf("no-JS chmod form produced mode %q, want 777 with warning", dangerousResult)
	}
}

func TestNoJSArchiveSnapshotFormSelectsCapture(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable script execution: %v", err)
	}
	var content string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/direct/cache/8.8.8.8"),
		chromedp.Evaluate(`document.querySelector('.archive-snapshot-selector select[name="snapshot_id"]').selectedIndex = 1`, nil),
	); err != nil {
		t.Fatalf("prepare no-JS archive snapshot: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.archive-snapshot-selector button[type="submit"]`); err != nil {
		t.Fatalf("submit no-JS archive snapshot: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Poll(`document.querySelector('.direct-content')?.innerText.includes('Archived fixture page older capture') === true`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`document.querySelector('.direct-content')?.innerText || ''`, &content),
	); err != nil {
		t.Fatalf("read no-JS archive timeline result: %v", err)
	}
	if !strings.Contains(content, "Archived fixture page older capture") {
		t.Fatalf("no-JS archive form did not select the older capture: %q", content)
	}
}

// TestNoJSPaginationLinksNavigate exercises search result pagination
// ("Core Search") as plain <a href> links, per PART 28 → "Universal
// Coverage": pagination has to work without JS.
func TestNoJSPaginationLinksNavigate(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable JavaScript: %v", err)
	}
	var url string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/search?q=core+search+fixture+pagination&category=general&per_page=1"),
		chromedp.WaitVisible(`.pagination-next`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load first no-JS results page: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.pagination-next`); err != nil {
		t.Fatalf("follow no-JS next-page link: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Location(&url),
		chromedp.WaitVisible(`[data-search-results][data-page="2"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load second no-JS results page: %v", err)
	}
	if !strings.Contains(url, "page=2") {
		t.Errorf("no-JS pagination URL = %q, want page=2", url)
	}
}

func TestNoJSBuiltInBangRedirectsToSearchEngine(t *testing.T) {
	s := newSession(t).withUserAgent(textBrowserUserAgent).withoutRedirects()
	response, _ := s.get("/search?q=%21ddg+cats")
	requireStatus(t, response, http.StatusFound)
	target, err := url.Parse(response.Header.Get("Location"))
	if err != nil || target.Host != "duckduckgo.com" || target.Path != "/" || target.Query().Get("q") != "cats" {
		t.Fatalf("no-JS bang redirect target = %q, want DuckDuckGo search for cats", response.Header.Get("Location"))
	}
}

// snippet returns up to 200 chars of body around the first occurrence of
// marker, for readable failure messages instead of dumping the full page.
func snippet(body, marker string) string {
	i := strings.Index(body, marker)
	if i < 0 {
		return "(marker not found)"
	}
	end := i + 200
	if end > len(body) {
		end = len(body)
	}
	return body[i:end]
}
