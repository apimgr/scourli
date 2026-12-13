//go:build e2e

// Tier 3 — full browser, JavaScript enabled. Per AI.md PART 28, this tier
// must pass with zero console errors and zero failed asset/XHR requests on
// every page visited; a feature that only works here and not in nojs_test.go
// is a PART 14 progressive-enhancement violation, not a passing test.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

func TestBrowserWordDirectAnswerUpdatesStatistics(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var initialPercentage, updatedPercentage, updatedWords string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/direct/word/one%20two%20one"),
		chromedp.WaitVisible(`[data-live-word-input]`, chromedp.ByQuery),
		chromedp.Evaluate(`Array.from(document.querySelectorAll('[data-live-word-stats] tr')).find(row => row.cells[0].textContent === 'Unique words percentage').cells[1].textContent`, &initialPercentage),
		chromedp.SetValue(`[data-live-word-input]`, "one two", chromedp.ByQuery),
		chromedp.Evaluate(`Array.from(document.querySelectorAll('[data-live-word-stats] tr')).find(row => row.cells[0].textContent === 'Unique words percentage').cells[1].textContent`, &updatedPercentage),
		chromedp.Evaluate(`Array.from(document.querySelectorAll('[data-live-word-stats] tr')).find(row => row.cells[0].textContent === 'Words').cells[1].textContent`, &updatedWords),
	); err != nil {
		t.Fatalf("exercise live word statistics: %v", err)
	}
	if initialPercentage != "66.7%" {
		t.Errorf("initial unique-word percentage = %q, want 66.7%%", initialPercentage)
	}
	if updatedPercentage != "100.0%" || updatedWords != "2" {
		t.Errorf("updated unique-word percentage/count = %q/%q, want 100.0%%/2", updatedPercentage, updatedWords)
	}
	console, loads := pf.snapshot()
	if len(console) != 0 || len(loads) != 0 {
		t.Errorf("browser console errors=%q, failed asset loads=%q", console, loads)
	}
}

// TestBrowserHomeSearchFlow drives the real JS-enhanced search box end to
// end: type a query, submit, and assert the results page that comes back
// carries the query the user actually typed with no console errors along
// the way.
func TestBrowserHomeSearchFlow(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)

	var pageURL, html, referrerPolicy string
	var resultCount int
	var titles []string
	var categories []string
	var detailsOpened bool
	var detailsClosed bool
	var detailsText string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#searchQuery`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load homepage: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.SendKeys(`#searchQuery`, "core search fixture browser"),
	); err != nil {
		t.Fatalf("enter homepage search query: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.search-btn`); err != nil {
		t.Fatalf("submit homepage search: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.Location(&pageURL)); err != nil {
		t.Fatalf("read homepage search URL: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`[data-search-results]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("wait for homepage search results at %q: %v", pageURL, err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Location(&pageURL),
		chromedp.OuterHTML("html", &html),
		chromedp.Evaluate(`document.querySelectorAll('.result-item').length`, &resultCount),
		chromedp.Evaluate(`Array.from(document.querySelectorAll('.result-title')).map(node => node.innerText.trim())`, &titles),
		chromedp.Evaluate(`Array.from(document.querySelectorAll('.category-link')).map(node => new URL(node.href).searchParams.get('category'))`, &categories),
		chromedp.Evaluate(`document.querySelector('meta[name="referrer"]')?.content || ''`, &referrerPolicy),
	); err != nil {
		t.Fatalf("read homepage search results at %q: %v", pageURL, err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(`.result-item .result-details-summary`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.result-item details').open`, &detailsOpened),
		chromedp.Evaluate(`document.querySelector('.result-item details').innerText`, &detailsText),
		chromedp.Click(`.result-item .result-details-summary`, chromedp.ByQuery),
		chromedp.Evaluate(`!document.querySelector('.result-item details').open`, &detailsClosed),
	); err != nil {
		t.Fatalf("toggle expanded result details: %v", err)
	}

	if !strings.Contains(pageURL, "q=core+search+fixture") {
		t.Errorf("search flow landed on %q, want the submitted query in the URL", pageURL)
	}
	if resultCount != 3 {
		t.Errorf("rendered %d results, want 3 unique results after cross-engine deduplication", resultCount)
	}
	for _, category := range []string{"general", "images", "videos", "news", "maps", "files", "music", "science", "it", "social"} {
		found := false
		for _, rendered := range categories {
			if rendered == category {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("search category navigation is missing %q: %v", category, categories)
		}
	}
	if strings.Count(html, "Shared fixture result") != 1 {
		t.Errorf("duplicate result was not merged into one rendered result")
	}
	position := func(title string) int {
		for index, candidate := range titles {
			if candidate == title {
				return index
			}
		}
		return -1
	}
	if position("Higher priority fixture result") < 0 || position("Lower priority fixture result") < 0 || position("Higher priority fixture result") >= position("Lower priority fixture result") {
		t.Errorf("results are missing or not priority-ranked: %v", titles)
	}
	if !strings.Contains(html, "DuckDuckGo") || !strings.Contains(html, "Wikipedia") {
		t.Error("successful results from both fixture engines were not rendered after the Google failure")
	}
	if referrerPolicy != "no-referrer" || !strings.Contains(html, `rel="noopener noreferrer"`) {
		t.Errorf("search result navigation does not suppress referrer leakage (policy=%q)", referrerPolicy)
	}
	if !detailsOpened || !detailsClosed ||
		!strings.Contains(detailsText, "Show less") ||
		!strings.Contains(detailsText, "Destination URL") ||
		!strings.Contains(detailsText, "https://") {
		t.Errorf("result Show more disclosure did not open, reveal the destination URL, and close (opened=%t closed=%t text=%q)", detailsOpened, detailsClosed, detailsText)
	}
	requireNoFailures(t, pf, "/ -> /search")
}

func TestBrowserCookieConsentBannerCanBeDeclined(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContextWithoutConsent(t)
	var consentCookieSet bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#cookie-consent`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load cookie consent banner: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.cookie-buttons form:first-child button[type="submit"]`); err != nil {
		t.Fatalf("decline cookie consent: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Poll(`!document.querySelector('#cookie-consent')`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`document.cookie.includes('cookie_consent=')`, &consentCookieSet),
	); err != nil {
		t.Fatalf("verify cookie consent decline: %v", err)
	}
	if !consentCookieSet {
		t.Error("declining optional cookies did not persist the consent choice")
	}
}

func TestBrowserSearchFiltersBlockedDomains(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	var html string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/search?q=core+search+fixture+blocked+domain&engines=duckduckgo"),
		chromedp.WaitVisible(`[data-search-results]`, chromedp.ByQuery),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		t.Fatalf("load blocked-domain search results: %v", err)
	}
	if !strings.Contains(html, "Allowed domain fixture result") {
		t.Fatal("browser search page omitted the allowed result")
	}
	if strings.Contains(html, "Blocked domain fixture result") || strings.Contains(html, "blocked.example.test") {
		t.Fatal("browser search page exposed a result from a blocked domain")
	}
}

func TestBrowserVideoSearchRendersPeerTubePreviewMetadata(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	var html string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/search?q=fixture+clip&category=videos"),
		chromedp.WaitVisible(`.video-result`, chromedp.ByQuery),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		t.Fatalf("load PeerTube video results: %v", err)
	}
	for _, marker := range []string{`data-video-preview-url="/media/preview/peertube/fixture.mp4"`, `data-video-duration="120"`, "Fixture PeerTube clip", "Fixture channel"} {
		if !strings.Contains(html, marker) {
			t.Errorf("browser video results omitted %q", marker)
		}
	}
}

func TestBrowserServiceWorkerServesOfflineFallback(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var controlled bool
	var stored bool
	var offline bool
	var body string
	var document string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/?lang=de"),
		chromedp.Poll(`navigator.serviceWorker.controller !== null`, &controlled,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Poll(`caches.open('search-offline-strings').then(cache => cache.match('/offline-strings.json')).then(response => response !== undefined)`, &stored,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("service worker setup: %v", err)
	}
	if !controlled {
		t.Fatal("page did not become controlled by the service worker")
	}
	if !stored {
		t.Fatal("page did not store translated offline strings for the service worker")
	}
	otherCtx, cancelOther := chromedp.NewContext(ctx)
	t.Cleanup(cancelOther)
	var otherControlled bool
	var otherOnline bool
	if err := chromedp.Run(otherCtx,
		chromedp.Navigate(site.URL+"/?lang=de"),
		chromedp.Poll(`navigator.serviceWorker.controller !== null`, &otherControlled,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Poll(`navigator.onLine === true`, &otherOnline,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("online client setup: %v", err)
	}
	if !otherControlled || !otherOnline {
		t.Fatal("second page was not a controlled online client")
	}
	if err := chromedp.Run(ctx,
		network.Enable(),
		network.OverrideNetworkState(true, 0, -1, -1),
		chromedp.Poll(`navigator.onLine === false`, &offline,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("set browser offline: %v", err)
	}
	if !offline {
		t.Fatal("browser did not enter offline mode before service worker navigation")
	}
	var otherConnectivityAcknowledged bool
	if err := chromedp.Run(otherCtx,
		chromedp.Evaluate(`window.__connectivityAcknowledged = false;
			const channel = new MessageChannel();
			channel.port1.onmessage = event => {
				window.__connectivityAcknowledged = event.data.type === 'CLIENT_CONNECTIVITY_ACK' && event.data.online === true;
			};
			navigator.serviceWorker.controller.postMessage(
				{ type: 'CLIENT_CONNECTIVITY', online: navigator.onLine }, [channel.port2]);
		`, nil),
		chromedp.Poll(`window.__connectivityAcknowledged === true`, &otherConnectivityAcknowledged,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("online client connectivity report: %v", err)
	}
	if !otherConnectivityAcknowledged {
		t.Fatal("service worker did not acknowledge the other client's online state")
	}
	var offlinePageRendered bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/__e2e/offline-navigation"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Poll(`document.body.textContent.includes('Sie sind offline')`, &offlinePageRendered,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Text("body", &body, chromedp.ByQuery),
		chromedp.OuterHTML("html", &document, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("service worker offline navigation: %v", err)
	}
	if !offlinePageRendered {
		t.Fatal("service worker did not render the translated offline page")
	}
	if !strings.Contains(body, "Sie sind offline") || !strings.Contains(document, `lang="de" dir="ltr"`) {
		t.Errorf("navigation fallback was not rendered from stored German strings: body=%q html=%q", body, document)
	}
}

func TestBrowserServiceWorkerRetriesAndDistinguishesUnavailableFromOffline(t *testing.T) {
	site := newTestSite(t)
	resetResponse, err := http.Post(site.URL+"/__e2e/reset", "", nil)
	if err != nil {
		t.Fatalf("reset E2E browser fixture counters: %v", err)
	}
	_ = resetResponse.Body.Close()
	ctx := newBrowserContext(t)
	var controlled bool
	var title string
	var body string
	var document string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Poll(`navigator.serviceWorker.controller !== null`, &controlled,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("service worker setup: %v", err)
	}
	if !controlled {
		t.Fatal("page did not become controlled by the service worker")
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/__e2e/retry-navigation"),
		chromedp.Title(&title),
	); err != nil {
		t.Fatalf("service worker did not recover on its navigation retry: %v", err)
	}
	counts := readE2EBrowserFixtureCounts(t, site)
	if title != "Retry succeeded" || counts["retry"] != 2 {
		t.Fatalf("navigation retries = %d and title = %q; want a retry followed by the page", counts["retry"], title)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/__e2e/unavailable-navigation"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Text("body", &body, chromedp.ByQuery),
		chromedp.OuterHTML("html", &document, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("service worker unavailable fallback: %v", err)
	}
	counts = readE2EBrowserFixtureCounts(t, site)
	if counts["unavailable"] < 2 {
		t.Fatalf("failed navigation requests = %d, want initial attempt and one retry", counts["unavailable"])
	}
	for _, marker := range []string{"The site did not respond", `name="color-scheme" content="dark light"`, `http-equiv="refresh" content="10"`} {
		if !strings.Contains(document, marker) && !strings.Contains(body, marker) {
			t.Errorf("online failure fallback omitted %q", marker)
		}
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/__e2e/timeout-navigation"),
		chromedp.Text("body", &body, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("service worker timeout fallback: %v", err)
	}
	counts = readE2EBrowserFixtureCounts(t, site)
	if counts["timeout"] != 1 || !strings.Contains(body, "The site did not respond") {
		t.Fatalf("timed out navigation requests = %d and body = %q, want no retry and the unavailable fallback", counts["timeout"], body)
	}
}

func readE2EBrowserFixtureCounts(t *testing.T, site *httptest.Server) map[string]int32 {
	t.Helper()
	response, err := http.Get(site.URL + "/__e2e/state")
	if err != nil {
		t.Fatalf("read E2E browser fixture counters: %v", err)
	}
	defer response.Body.Close()
	var counts map[string]int32
	if err := json.NewDecoder(response.Body).Decode(&counts); err != nil {
		t.Fatalf("decode E2E browser fixture counters: %v", err)
	}
	return counts
}

func TestBrowserServiceWorkerLeavesAPIAliasesNetworkOnly(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var controlled bool
	var results string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.Poll(`navigator.serviceWorker.controller !== null`, &controlled,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("service worker setup: %v", err)
	}
	if !controlled {
		t.Fatal("page did not become controlled by the service worker")
	}
	if err := chromedp.Run(ctx,
		network.Enable(),
		network.OverrideNetworkState(true, 0, -1, -1),
		chromedp.Poll(`Promise.all([
			'/api/v1/server/healthz', '/graphql', '/api/graphql', '/mcp', '/api/mcp'
		].map(path => {
			const controller = new AbortController();
			setTimeout(() => controller.abort(), 100);
			return fetch(path, {signal: controller.signal}).then(response => 'response:' + response.status).catch(() => 'network-error');
		})).then(values => JSON.stringify(values))`, &results,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("request API aliases while offline: %v", err)
	}
	if results != `["response:200","response:404","response:200","response:405","response:405"]` {
		t.Fatalf("API aliases did not return their origin responses while offline: %s", results)
	}
}

func TestBrowserServiceWorkerCachesPublicPageByThemeLanguageAndConsent(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	setVariantCookies := func(theme string) chromedp.Action {
		return chromedp.Tasks{
			network.SetCookie("theme", theme).WithURL(site.URL).WithPath("/"),
			network.SetCookie("lang", "de").WithURL(site.URL).WithPath("/"),
			network.SetCookie("cookie_consent", acceptedConsentCookie).WithURL(site.URL).WithPath("/"),
		}
	}
	var variants int
	var controlled bool
	countVariants := `caches.keys().then(async names => {
		const name = names.find(value => value.startsWith('search-cache-'));
		if (!name) return 0;
		const keys = await (await caches.open(name)).keys();
		return keys.filter(key => {
			const path = new URL(key.url).pathname;
			return path.startsWith('/__offline/') && path !== '/__offline/current-variant';
		}).length;
	})`
	if err := chromedp.Run(ctx,
		network.Enable(),
		chromedp.Navigate(site.URL+"/"),
		chromedp.Poll(`navigator.serviceWorker.controller !== null`, &controlled,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
		setVariantCookies("dark"),
		chromedp.Navigate(site.URL+"/server/about"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Poll(countVariants, &variants, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("cache first public page variant: %v", err)
	}
	if !controlled {
		t.Fatal("page did not become controlled by the service worker")
	}
	if variants != 1 {
		t.Fatalf("cached public page variants = %d, want 1", variants)
	}
	if err := chromedp.Run(ctx,
		setVariantCookies("light"),
		chromedp.Navigate(site.URL+"/server/about"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Poll(countVariants, &variants, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("cache second public page variant: %v", err)
	}
	if variants != 2 {
		t.Fatalf("cached public page variants = %d, want separate dark and light entries", variants)
	}
	var document string
	if err := chromedp.Run(ctx,
		network.OverrideNetworkState(true, 0, -1, -1),
		chromedp.Navigate(site.URL+"/server/about"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.OuterHTML("html", &document, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("serve matching public page variant offline: %v", err)
	}
	if !strings.Contains(document, "theme-light") || !strings.Contains(document, `lang="de"`) {
		t.Fatalf("offline page did not match the current theme/language variant: %q", document)
	}
	if err := chromedp.Run(ctx,
		network.SetCookie("theme", "dark").WithURL(site.URL).WithPath("/"),
		chromedp.Navigate(site.URL+"/server/about"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.OuterHTML("html", &document, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("serve alternate public page variant offline: %v", err)
	}
	if !strings.Contains(document, "theme-dark") || !strings.Contains(document, `lang="de"`) {
		t.Fatalf("offline page did not select the alternate theme/language variant: %q", document)
	}
}

func TestBrowserIOSInstallInstructions(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	failures := watchForFailures(ctx)
	var installSection string
	var installActionHidden bool
	userAgent := "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
	if err := chromedp.Run(ctx,
		emulation.SetUserAgentOverride(userAgent),
		chromedp.Navigate(site.URL+"/server/help"),
		chromedp.WaitVisible(`#install`, chromedp.ByQuery),
		chromedp.OuterHTML(`#install`, &installSection, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('[data-install-action]').hidden`, &installActionHidden),
	); err != nil {
		t.Fatalf("show iOS install instructions: %v", err)
	}
	for _, marker := range []string{"Safari", "Home Screen"} {
		if !strings.Contains(installSection, marker) {
			t.Errorf("static iOS install section is missing %q: %s", marker, installSection)
		}
	}
	if !installActionHidden {
		t.Error("install action is visible for iOS without a beforeinstallprompt event")
	}
	requireNoFailures(t, failures, "static iOS install instructions")
}

func TestBrowserInstallPromptControl(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	failures := watchForFailures(ctx)
	var eventWasPrevented bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/server/help"),
		chromedp.Evaluate(`(() => {
			const event = new Event('beforeinstallprompt', {cancelable: true});
			event.prompt = () => Promise.resolve();
			event.userChoice = Promise.resolve({outcome: 'accepted'});
			window.dispatchEvent(event);
			return event.defaultPrevented;
		})()`, &eventWasPrevented),
		chromedp.WaitVisible(`button[data-install-action]`, chromedp.ByQuery),
		chromedp.Click(`button[data-install-action]:not([hidden])`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('[data-install-action]').hidden`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(2*time.Second)),
	); err != nil {
		t.Fatalf("use native install prompt control: %v", err)
	}
	if !eventWasPrevented {
		t.Error("beforeinstallprompt was not prevented for the custom install button")
	}
	requireNoFailures(t, failures, "native install prompt control")
}

func TestCapturePWAInstallScreenshots(t *testing.T) {
	outputDir := strings.TrimSpace(os.Getenv("PWA_SCREENSHOT_DIR"))
	if outputDir == "" {
		t.Skip("set PWA_SCREENSHOT_DIR to capture install dialog screenshots")
	}
	if err := os.MkdirAll(outputDir, 0o700); err != nil {
		t.Fatalf("create screenshot output directory: %v", err)
	}

	site := newTestSite(t)
	for _, viewport := range []struct {
		name   string
		width  int64
		height int64
	}{
		{name: "desktop.png", width: 1280, height: 720},
		{name: "mobile.png", width: 750, height: 1334},
	} {
		ctx := newBrowserContext(t)
		var screenshot []byte
		if err := chromedp.Run(ctx,
			emulation.SetDeviceMetricsOverride(viewport.width, viewport.height, 1, false),
			chromedp.Navigate(site.URL+"/"),
			chromedp.WaitVisible(`#searchQuery`, chromedp.ByQuery),
			chromedp.CaptureScreenshot(&screenshot),
		); err != nil {
			t.Fatalf("capture %s PWA screenshot: %v", viewport.name, err)
		}
		if err := os.WriteFile(filepath.Join(outputDir, viewport.name), screenshot, 0o600); err != nil {
			t.Fatalf("write %s PWA screenshot: %v", viewport.name, err)
		}
	}
}

func TestBrowserRelatedSearchSuggestions(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	failures := watchForFailures(ctx)
	query := "browser related fixture"
	var body string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/api/v1/search/related?q="+url.QueryEscape(query)),
		chromedp.Text("body", &body, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load related-search response: %v", err)
	}
	assertRelatedSuggestions(t, body, query)
	requireNoFailures(t, failures, "related-search API response")
}

func TestBrowserAutocompleteSuggestions(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	failures := watchForFailures(ctx)
	query := "browser autocomplete"
	var body string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/autocomplete?q="+url.QueryEscape(query)),
		chromedp.Text("body", &body, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load autocomplete response: %v", err)
	}
	assertAutocompleteSuggestions(t, body, query)
	requireNoFailures(t, failures, "autocomplete API response")
}

func TestBrowserSearchBarWidgetGETForm(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var pageURL string
	form := fmt.Sprintf(`(() => {
		const widget = document.createElement('form');
		widget.action = %q + '/search';
		widget.method = 'get';
		widget.setAttribute('role', 'search');
		widget.innerHTML = '<label for="widget-query">Search</label><input id="widget-query" type="search" name="q" required><button type="submit">Search</button>';
		document.body.appendChild(widget);
		widget.querySelector('input').value = 'widget integration';
		widget.requestSubmit();
	})()`, site.URL)
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(form, nil),
		chromedp.WaitVisible(`[data-search-results]`, chromedp.ByQuery),
		chromedp.Location(&pageURL),
	); err != nil {
		t.Fatalf("Search Bar widget form submission: %v", err)
	}
	if !strings.Contains(pageURL, "/search?q=widget+integration") {
		t.Fatalf("Search Bar widget landed on %q, want its native GET query", pageURL)
	}
	requireNoFailures(t, pf, "Search Bar widget GET form")
}

func TestBrowserKeyboardSearchAndHelpShortcuts(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var searchFocused, searchCleared, helpOpened, helpClosed bool
	var searchAfterEscape, pageURL string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(`document.dispatchEvent(new KeyboardEvent('keydown', {key: '/', bubbles: true}))`, nil),
		chromedp.Evaluate(`document.activeElement === document.querySelector('#searchQuery')`, &searchFocused),
		chromedp.SetValue(`#searchQuery`, "clear this search", chromedp.ByQuery),
		chromedp.Evaluate(`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`, nil),
		chromedp.Evaluate(`JSON.stringify({value: document.querySelector('#searchQuery').value, blurred: document.activeElement !== document.querySelector('#searchQuery')})`, &searchAfterEscape),
		chromedp.Evaluate(`document.dispatchEvent(new KeyboardEvent('keydown', {key: 's', bubbles: true}))`, nil),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Location(&pageURL),
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(`document.activeElement.blur(); document.dispatchEvent(new KeyboardEvent('keydown', {key: '?', bubbles: true}))`, nil),
		chromedp.WaitVisible(`#keyboard-help-modal`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#keyboard-help-modal')?.open === true`, &helpOpened),
		chromedp.Evaluate(`document.querySelector('#keyboard-help-modal')?.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`, nil),
		chromedp.WaitNotPresent(`#keyboard-help-modal`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#keyboard-help-modal') === null`, &helpClosed),
	); err != nil {
		t.Fatalf("keyboard shortcut flow: %v", err)
	}
	searchCleared = strings.Contains(searchAfterEscape, `"value":""`) && strings.Contains(searchAfterEscape, `"blurred":true`)
	if !searchFocused || !searchCleared || !strings.Contains(pageURL, "/server/preferences") || !helpOpened || !helpClosed {
		t.Fatalf("keyboard shortcut results: focused=%t searchCleared=%t preferencesURL=%q helpOpened=%t helpClosed=%t", searchFocused, searchCleared, pageURL, helpOpened, helpClosed)
	}
	requireNoFailures(t, pf, "keyboard search and help shortcuts")
}

func TestBrowserKeyboardResultNavigationShortcuts(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var stateJSON string
	setup := `
		window.__keyboardClicks = [];
		window.__keyboardOpened = [];
		window.open = function(href, target, features) {
			window.__keyboardOpened.push({href: href, target: target, features: features});
		};
		document.body.insertAdjacentHTML('beforeend', ` + "`" + `
			<div class="search-result" data-keyboard-result="one"><h3>One</h3><a href="/keyboard/one">One</a></div>
			<div class="search-result" data-keyboard-result="two"><h3>Two</h3><a href="/keyboard/two">Two</a></div>
			<div class="search-result" data-keyboard-result="three"><h3>Three</h3><a href="/keyboard/three">Three</a></div>
			<a class="pagination-prev" href="/keyboard/prev" data-keyboard-page="prev">Previous</a>
			<a class="pagination-next" href="/keyboard/next" data-keyboard-page="next">Next</a>
		` + "`" + `);
		document.querySelectorAll('[data-keyboard-result] a, [data-keyboard-page]').forEach(function(link) {
			link.addEventListener('click', function(event) {
				event.preventDefault();
				var result = link.closest('[data-keyboard-result]');
				window.__keyboardClicks.push((result && result.dataset.keyboardResult) || link.dataset.keyboardPage);
			});
		});
		window.__dispatchKeyboard = function(key, shiftKey) {
			document.dispatchEvent(new KeyboardEvent('keydown', {key: key, shiftKey: !!shiftKey, bubbles: true}));
		};
	`
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/search?q=keyboard"),
		chromedp.Evaluate(setup, nil),
		chromedp.Evaluate(`__dispatchKeyboard('j'); __dispatchKeyboard('j'); __dispatchKeyboard('k'); __dispatchKeyboard('g'); __dispatchKeyboard('g'); __dispatchKeyboard('G'); __dispatchKeyboard('k')`, nil),
		chromedp.Evaluate(`JSON.stringify({selected: Array.from(document.querySelectorAll('.search-result')).map(function(node) { return node.classList.contains('is-keyboard-selected'); }), clicks: window.__keyboardClicks.slice(), opened: window.__keyboardOpened.slice()})`, &stateJSON),
	); err != nil {
		t.Fatalf("keyboard result navigation: %v", err)
	}
	var state struct {
		Selected []bool   `json:"selected"`
		Clicks   []string `json:"clicks"`
		Theme    string   `json:"theme"`
		Opened   []struct {
			Href     string `json:"href"`
			Target   string `json:"target"`
			Features string `json:"features"`
		} `json:"opened"`
	}
	if err := json.Unmarshal([]byte(stateJSON), &state); err != nil {
		t.Fatalf("decode keyboard navigation state %q: %v", stateJSON, err)
	}
	if len(state.Selected) != 3 || state.Selected[1] != true || state.Selected[0] || state.Selected[2] {
		t.Fatalf("j/k, gg, G did not leave the second result selected: %s", stateJSON)
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`__dispatchKeyboard('Enter'); __dispatchKeyboard('o'); __dispatchKeyboard('O'); __dispatchKeyboard('1'); __dispatchKeyboard('2', true); __dispatchKeyboard('h'); __dispatchKeyboard('l'); __dispatchKeyboard('t')`, nil),
		chromedp.Evaluate(`JSON.stringify({clicks: window.__keyboardClicks, opened: window.__keyboardOpened, theme: document.documentElement.getAttribute('data-theme-mode')})`, &stateJSON),
	); err != nil {
		t.Fatalf("keyboard result actions: %v", err)
	}
	if err := json.Unmarshal([]byte(stateJSON), &state); err != nil {
		t.Fatalf("decode keyboard action state %q: %v", stateJSON, err)
	}
	wantClicks := []string{"two", "two", "one", "prev", "next"}
	if strings.Join(state.Clicks, ",") != strings.Join(wantClicks, ",") {
		t.Errorf("Enter/o/quick jump/pagination clicks = %v, want %v", state.Clicks, wantClicks)
	}
	if len(state.Opened) != 2 {
		t.Errorf("O and shifted quick jump should each open a new tab, got %+v", state.Opened)
	} else {
		for _, opened := range state.Opened {
			if opened.Href != site.URL+"/keyboard/two" || opened.Target != "_blank" || !strings.Contains(opened.Features, "noopener") {
				t.Errorf("new-tab shortcut should safely open the selected result, got %+v", opened)
			}
		}
	}
	if state.Theme != "light" {
		t.Errorf("t should toggle the default dark theme to light, got %q", state.Theme)
	}
	requireNoFailures(t, pf, "keyboard result navigation shortcuts")
}

func TestBrowserCustomBangCanBeCreatedSuggestedAndUsed(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var pageURL string
	var bangCount, invalidBangCount int
	var urlValid bool
	var autocompleteText, saveStatus string
	runStage := func(name string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, actions...); err != nil {
			t.Fatalf("custom bang %s: %v", name, err)
		}
	}
	runStage("create preferences",
		chromedp.Navigate(site.URL+"/server/preferences/tools"),
	)
	runStage("store custom shortcut",
		chromedp.SetValue(`#bang-shortcut`, "fixture", chromedp.ByQuery),
		chromedp.SetValue(`#bang-name`, "Fixture Search", chromedp.ByQuery),
		chromedp.SetValue(`#bang-url`, site.URL+"/search?q={query}", chromedp.ByQuery),
		chromedp.SetValue(`#bang-category`, "testing", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#bang-url').validity.valid`, &urlValid),
		chromedp.Click(`#add-custom-bang button[type=button]`, chromedp.ByQuery),
		chromedp.Evaluate(`JSON.parse(localStorage.getItem('search_custom_bangs') || '[]').length`, &bangCount),
		chromedp.Evaluate(`document.querySelector('#save-status')?.textContent || ''`, &saveStatus),
	)
	if bangCount != 1 || !urlValid {
		t.Fatalf("custom bang was not stored: count=%d valid=%t status=%q", bangCount, urlValid, saveStatus)
	}
	runStage("reject unsafe custom target",
		chromedp.SetValue(`#bang-shortcut`, "unsafe", chromedp.ByQuery),
		chromedp.SetValue(`#bang-name`, "Unsafe Search", chromedp.ByQuery),
		chromedp.SetValue(`#bang-url`, "javascript:alert(1)", chromedp.ByQuery),
		chromedp.Click(`#add-custom-bang button[type=button]`, chromedp.ByQuery),
		chromedp.Evaluate(`JSON.parse(localStorage.getItem('search_custom_bangs') || '[]').length`, &invalidBangCount),
	)
	if invalidBangCount != 1 {
		t.Fatalf("unsafe custom bang target was stored or valid bang was lost: count=%d", invalidBangCount)
	}
	runStage("show autocomplete",
		chromedp.Navigate(site.URL+"/"),
		chromedp.SendKeys(`#searchQuery`, "!", chromedp.ByQuery),
		chromedp.Poll(`(() => {
			const suggestion = document.querySelector('.autocomplete-bang');
			return !!suggestion && suggestion.textContent.includes('!fixture') && suggestion.textContent.includes('Fixture Search');
		})()`, nil, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`document.querySelector('.autocomplete-bang')?.textContent || ''`, &autocompleteText),
	)
	if !strings.Contains(autocompleteText, "!fixture") || !strings.Contains(autocompleteText, "Fixture Search") {
		t.Fatalf("custom bang suggestion for ! = %q", autocompleteText)
	}
	runStage("filter autocomplete by shortcut",
		chromedp.SendKeys(`#searchQuery`, "fixture", chromedp.ByQuery),
		chromedp.Poll(`(() => {
			const suggestion = document.querySelector('.autocomplete-bang');
			return !!suggestion && suggestion.textContent.includes('!fixture') && suggestion.textContent.includes('Fixture Search');
		})()`, nil, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`document.querySelector('.autocomplete-bang')?.textContent || ''`, &autocompleteText),
	)
	if !strings.Contains(autocompleteText, "!fixture") || !strings.Contains(autocompleteText, "Fixture Search") {
		t.Fatalf("custom bang shortcut autocomplete suggestion = %q", autocompleteText)
	}
	runStage("submit custom shortcut",
		waitForClickTarget(`.autocomplete-bang`),
	)
	runStage("select custom shortcut", chromedp.Click(`.autocomplete-bang`, chromedp.ByQuery))
	runStage("enter custom shortcut query", chromedp.SendKeys(`#searchQuery`, "cats & dogs", chromedp.ByQuery))
	if err := clickAndWaitForMainFrameNavigation(ctx, `.search-btn`); err != nil {
		t.Fatalf("custom bang submit search: %v", err)
	}
	runStage("read custom shortcut target", chromedp.Location(&pageURL))
	parsed, err := url.Parse(pageURL)
	if err != nil {
		t.Fatalf("parse custom bang destination %q: %v", pageURL, err)
	}
	if parsed.Path != "/search" || parsed.Query().Get("q") != "cats & dogs" {
		t.Fatalf("custom bang destination=%q, want local search for cats & dogs", pageURL)
	}
	runStage("submit suffix custom shortcut",
		chromedp.Navigate(site.URL+"/"),
		chromedp.SetValue(`#searchQuery`, "cats & dogs !fixture", chromedp.ByQuery),
	)
	if err := clickAndWaitForMainFrameNavigation(ctx, `.search-btn`); err != nil {
		t.Fatalf("custom bang suffix submit search: %v", err)
	}
	runStage("read suffix custom shortcut target", chromedp.Location(&pageURL))
	parsed, err = url.Parse(pageURL)
	if err != nil {
		t.Fatalf("parse suffix custom bang destination %q: %v", pageURL, err)
	}
	if parsed.Path != "/search" || parsed.Query().Get("q") != "cats & dogs" {
		t.Fatalf("suffix custom bang destination=%q, want local search for cats & dogs", pageURL)
	}
	requireNoFailures(t, pf, "custom bang create, autocomplete, and redirect")
}

func TestBrowserAdvancedSearchSubmitsFilters(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var pageURL string
	runStage := func(name string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, actions...); err != nil {
			t.Fatalf("advanced search %s: %v", name, err)
		}
	}
	runStage("load homepage", chromedp.Navigate(site.URL+"/"))
	runStage("open dialog", chromedp.Click(`#advancedSearchBtn`, chromedp.ByQuery))
	if err := chromedp.Run(ctx, chromedp.Poll(`document.querySelector('#adv-main') !== null`, nil,
		chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second))); err != nil {
		var state string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify({ready:document.readyState, button:!!document.querySelector('#advancedSearchBtn'), dialog:!!document.querySelector('#advanced-search-modal'), advancedSearch:typeof window.AdvancedSearch, offlineStrings:typeof window.storeOfflineStrings, scripts:Array.from(document.scripts).map(script => script.src)})`, &state))
		console, loads := pf.snapshot()
		t.Fatalf("advanced search wait for form: %v; page=%s; console=%q; failed loads=%q", err, state, console, loads)
	}
	runStage("set query fields",
		chromedp.SetValue(`#adv-main`, "privacy search"),
		chromedp.SetValue(`#adv-exact`, "private results"),
		chromedp.SetValue(`#adv-any`, "engine source"),
		chromedp.SetValue(`#adv-exclude`, "tracking ads"),
		chromedp.SetValue(`#adv-site`, "example.org"),
		chromedp.SetValue(`#adv-filetype`, "pdf"),
		chromedp.SetValue(`#adv-time`, "week"),
		chromedp.SetValue(`#adv-lang`, "de"),
		chromedp.SetValue(`#adv-region`, "de"),
	)
	if err := clickAndWaitForMainFrameNavigation(ctx, `.advanced-search-modal [data-action="search"]`); err != nil {
		t.Fatalf("advanced search navigation: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.Location(&pageURL)); err != nil {
		t.Fatalf("read advanced search URL: %v", err)
	}
	parsed, err := url.Parse(pageURL)
	if err != nil {
		t.Fatalf("parse advanced search URL: %v", err)
	}
	params := parsed.Query()
	for name, want := range map[string]string{
		"q":          `privacy search "private results" (engine OR source) -tracking -ads site:example.org filetype:pdf`,
		"time_range": "week",
		"lang":       "de",
		"region":     "de",
	} {
		if got := params.Get(name); got != want {
			t.Errorf("advanced search parameter %s = %q, want %q", name, got, want)
		}
	}
	requireNoFailures(t, pf, "advanced search form")
}

func TestBrowserCrossDevicePreferenceSync(t *testing.T) {
	site := newTestSite(t)
	source := newBrowserContext(t)
	if err := chromedp.Run(source,
		chromedp.ActionFunc(func(ctx context.Context) error {
			if err := grantPreferenceConsent(ctx, site.URL); err != nil {
				return err
			}
			for _, cookie := range []struct{ name, value string }{
				{"theme", "light"},
				{"lang", "de"},
				{"search_pref_category", "images"},
				{"search_pref_infinite_scroll", "0"},
				{"search_pref_font_size", "large"},
				{"search_pref_results_density", "compact"},
				{"search_pref_accent_color", "#456def"},
				{"search_pref_custom_css", "html{--custom-css-sync-fixture:blue}"},
			} {
				if err := network.SetCookie(cookie.name, cookie.value).WithURL(site.URL).WithPath("/").Do(ctx); err != nil {
					return err
				}
			}
			return nil
		}),
		chromedp.Navigate(site.URL+"/server/preferences/sync"),
		chromedp.WaitVisible(`#sync-code`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("export preferences from source device: %v", err)
	}
	var syncCode string
	if err := chromedp.Run(source, chromedp.Text(`#sync-code`, &syncCode, chromedp.ByQuery)); err != nil {
		t.Fatalf("read exported preference code: %v", err)
	}
	if syncCode == "" {
		t.Fatal("preferences page did not render the export code")
	}

	receiver := newBrowserContext(t)
	pf := watchForFailures(receiver)
	var homepage string
	var infiniteScrollEnabled bool
	if err := chromedp.Run(receiver,
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/server/preferences/sync"),
		chromedp.SetValue(`#sync-code-input`, syncCode, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare preference import on receiver device: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(receiver, `form[action="/server/preferences/sync"] button[type="submit"]`); err != nil {
		t.Fatalf("submit preference import on receiver device: %v", err)
	}
	if err := chromedp.Run(receiver,
		chromedp.WaitVisible(`#sync-code`, chromedp.ByQuery),
		chromedp.Navigate(site.URL+"/"),
		chromedp.OuterHTML("html", &homepage),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.Evaluate(`document.querySelector('#infinite-scroll').checked`, &infiniteScrollEnabled),
	); err != nil {
		t.Fatalf("import preferences on receiver device: %v", err)
	}
	if !strings.Contains(homepage, "theme-light") || !strings.Contains(homepage, `<html lang="de"`) {
		t.Errorf("receiver did not apply imported theme and language: %s", snippet(homepage, `<html`))
	}
	for _, marker := range []string{`font-size-large`, `results-density-compact`, `/static/css/runtime.css`, `/static/css/custom.css`} {
		if !strings.Contains(homepage, marker) {
			t.Errorf("receiver did not apply imported visual preference %q: %s", marker, snippet(homepage, `<html`))
		}
	}
	if infiniteScrollEnabled {
		t.Error("receiver did not apply disabled infinite-scroll preference")
	}
	requireNoFailures(t, pf, "cross-device preference import")
}

func TestBrowserInfiniteScrollPreservesSearchFilters(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	requests := make(chan url.Values, 1)
	document := fmt.Sprintf(`<!doctype html><html lang="en" data-api-base="/api/v1"><head><meta charset="utf-8"><title>Search fixture</title></head><body><div data-search-results data-query="filter fixture" data-category="general" data-page="1" data-per-page="1" data-safe-search="1" data-lang="de" data-region="fr" data-time-range="week" data-time-from="2025-01-01" data-time-to="2025-01-31"></div><div class="results-list" id="results-container"></div><div id="scroll-trigger"></div><div id="loading-indicator" class="hidden"></div><div id="end-indicator" class="hidden"></div><script type="module" src="%s/static/js/app.js"></script></body></html>`, site.URL)
	fixture := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/":
			writer.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintln(writer, document)
		case request.URL.Path == "/api/v1/search":
			select {
			case requests <- request.URL.Query():
			default:
			}
			writer.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = fmt.Fprintln(writer, `{"ok":true,"data":{"results":[{"title":"Loaded fixture result","url":"https://fixture.example/page-two","description":"Fixture result loaded by infinite scroll","engine":"fixture"}],"pagination":{"page":2,"limit":1,"total":2,"pages":2}}}`)
		case strings.HasPrefix(request.URL.Path, "/locales/"):
			writer.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = fmt.Fprintln(writer, `{}`)
		default:
			http.NotFound(writer, request)
		}
	}))
	t.Cleanup(fixture.Close)
	if err := chromedp.Run(ctx,
		chromedp.Navigate(fixture.URL),
		chromedp.WaitVisible(`#scroll-trigger`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#scroll-trigger').scrollIntoView()`, nil),
		chromedp.WaitVisible(`.result-item`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("trigger infinite-scroll request: %v", err)
	}
	var params url.Values
	select {
	case params = <-requests:
	case <-time.After(5 * time.Second):
		t.Fatal("infinite scroll did not request the next result page")
	}
	for name, want := range map[string]string{
		"lang":       "de",
		"region":     "fr",
		"time_range": "week",
		"time_from":  "2025-01-01",
		"time_to":    "2025-01-31",
	} {
		if got := params.Get(name); got != want {
			t.Errorf("infinite-scroll parameter %s = %q, want %q", name, got, want)
		}
	}
	requireNoFailures(t, pf, "infinite-scroll filter preservation")
}

func TestBrowserInfiniteScrollVideoResultsRetainPreviewMetadata(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	document := fmt.Sprintf(`<!doctype html><html lang="en" data-api-base="/api/v1"><head><meta charset="utf-8"><title>Video search fixture</title></head><body><div data-search-results data-query="video fixture" data-category="videos" data-page="1" data-per-page="1" data-safe-search="1"></div><div class="results-list" id="results-container"></div><div id="scroll-trigger"></div><div id="loading-indicator" class="hidden"></div><div id="end-indicator" class="hidden"></div><script type="module" src="%s/static/js/app.js"></script></body></html>`, site.URL)
	fixture := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/" {
			writer.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintln(writer, document)
			return
		}
		if request.URL.Path != "/api/v1/search" {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = fmt.Fprintln(writer, `{"ok":true,"data":{"results":[{"title":"Loaded fixture video","url":"https://youtube.com/watch?v=abc123XYZ_9","description":"Video loaded by infinite scroll","engine":"fixture","duration":120,"embed_url":"https://www.youtube-nocookie.com/embed/abc123XYZ_9"}],"pagination":{"page":2,"limit":1,"total":2,"pages":2}}}`)
	}))
	t.Cleanup(fixture.Close)
	var embedURL, duration string
	steps := []struct {
		name   string
		action chromedp.Action
	}{
		{name: "navigate to video fixture", action: chromedp.Navigate(fixture.URL)},
		{name: "trigger infinite scroll", action: chromedp.Evaluate(`document.querySelector('#scroll-trigger').scrollIntoView()`, nil)},
		{name: "wait for paginated video card", action: chromedp.WaitVisible(`.video-result[data-video-embed]`, chromedp.ByQuery)},
		{name: "read video embed", action: chromedp.Evaluate(`document.querySelector('.video-result').dataset.videoEmbed`, &embedURL)},
		{name: "read video duration", action: chromedp.Evaluate(`document.querySelector('.video-result').dataset.videoDuration`, &duration)},
	}
	for _, step := range steps {
		if err := chromedp.Run(ctx, step.action); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
	}
	if embedURL != "https://www.youtube-nocookie.com/embed/abc123XYZ_9" || duration != "120" {
		t.Errorf("paginated video metadata embed=%q duration=%q", embedURL, duration)
	}
	requireNoFailures(t, pf, "infinite-scroll video metadata")
}

func TestBrowserSearchHistoryIsLocalAndClearable(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var stored, query string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#searchQuery`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load homepage for browser-local search history: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.SendKeys(`#searchQuery`, "core search fixture browser")); err != nil {
		t.Fatalf("enter browser-local history query: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.search-btn`); err != nil {
		t.Fatalf("submit browser-local history query: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`[data-search-results]`, chromedp.ByQuery),
		chromedp.Evaluate(`localStorage.getItem('search_history')`, &stored),
	); err != nil {
		t.Fatalf("record browser-local search history: %v", err)
	}
	if !strings.Contains(stored, `"query":"core search fixture browser"`) {
		t.Fatalf("localStorage search_history = %q, want the submitted query", stored)
	}

	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.Poll(`document.querySelector('#search-history-list a') !== null`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		var state string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify({history:localStorage.getItem('search_history'), saveHistory:document.cookie.match(/search_pref_save_history=([^;]*)/)?.[1], sectionHidden:document.querySelector('#search-history')?.hidden, linkCount:document.querySelectorAll('#search-history-list a').length, ready:document.readyState})`, &state))
		console, loads := pf.snapshot()
		t.Fatalf("render recent search link: %v; page=%s; console=%q; failed loads=%q", err, state, console, loads)
	}
	if err := chromedp.Run(ctx, chromedp.Text(`#search-history-list a`, &query, chromedp.ByQuery)); err != nil {
		t.Fatalf("read recent search link: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `#search-history-list a`); err != nil {
		t.Fatalf("open a recent search: %v", err)
	}
	if query != "core search fixture browser" {
		t.Fatalf("recent search link text = %q", query)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#clear-search-history`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector("#clear-search-history").addEventListener("click", () => { window.__clearClicked = true; })`, nil),
		chromedp.Click(`#clear-search-history`, chromedp.ByQuery),
		chromedp.WaitNotPresent(`#search-history-list a`, chromedp.ByQuery),
		chromedp.Evaluate(`JSON.stringify({value:localStorage.getItem('search_history'), clicked:window.__clearClicked})`, &stored),
	); err != nil {
		t.Fatalf("clear browser-local search history: %v", err)
	}
	if stored != `{"value":null,"clicked":true}` {
		t.Fatalf("search_history after clear = %q, want null", stored)
	}
	requireNoFailures(t, pf, "local search history create, read, and clear")
}

func TestBrowserAlertLifecycle(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var managePath, value, pageURL, deliveryState string
	if err := chromedp.Run(ctx,
		network.SetExtraHTTPHeaders(trustedE2EOriginHeaders(t, site.URL)),
		chromedp.Navigate(site.URL+"/alerts/new?q=browser%20alert%20original&category=general"),
		chromedp.WaitVisible(`form[action="/alerts"]`, chromedp.ByQuery),
		chromedp.SetValue("#email", "alerts@example.test", chromedp.ByQuery),
		chromedp.Click(`input[name="deliver_webhook"]`, chromedp.ByQuery),
		chromedp.SetValue(`#webhook_url`, "https://203.0.113.10/fixture", chromedp.ByQuery),
		chromedp.Click(`form[action="/alerts"] button[type=submit]`, chromedp.ByQuery),
		chromedp.WaitVisible("a[href*='/alerts/manage/']", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector("a[href*='/alerts/manage/']").getAttribute('href')`, &managePath),
	); err != nil {
		t.Fatalf("create accountless alert in browser: %v", err)
	}
	if managePath == "" {
		t.Fatal("created alert page did not expose a manage link")
	}
	manageURL, err := url.Parse(managePath)
	if err != nil {
		t.Fatalf("parse alert manage link: %v", err)
	}
	if manageURL.IsAbs() {
		managePath = manageURL.RequestURI()
	}

	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+managePath),
		chromedp.WaitVisible(`form[action$="/update"]`, chromedp.ByQuery),
		chromedp.Value("#query", &value, chromedp.ByQuery),
		chromedp.Evaluate(`[document.querySelector('input[name="deliver_webhook"]').checked, document.querySelector('#webhook_url').value].join('|')`, &deliveryState),
	); err != nil {
		t.Fatalf("open alert manage page: %v", err)
	}
	if value != "browser alert original" {
		t.Fatalf("managed alert query = %q, want original query", value)
	}
	if deliveryState != "true|https://203.0.113.10/fixture" {
		t.Fatalf("managed webhook alert state = %q", deliveryState)
	}

	if err := chromedp.Run(ctx,
		chromedp.SetValue("#query", "browser alert updated", chromedp.ByQuery),
		chromedp.SetValue("#frequency", "weekly", chromedp.ByQuery),
		chromedp.Click(`form[action$="/update"] button[type=submit]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.alert-success[role="status"]`, chromedp.ByQuery),
		chromedp.Value("#query", &value, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("update alert in browser: %v", err)
	}
	if value != "browser alert updated" {
		t.Fatalf("updated alert query = %q", value)
	}

	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action$="/pause"] button`); err != nil {
		t.Fatalf("pause alert in browser: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`form[action$="/update"]`, chromedp.ByQuery),
		chromedp.Value(`form[action$="/pause"] input[name=paused]`, &value, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("read paused alert state: %v", err)
	}
	if value != "0" {
		t.Fatalf("paused alert next-action value = %q, want resume value 0", value)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action$="/pause"] button`); err != nil {
		t.Fatalf("resume alert in browser: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`form[action$="/update"]`, chromedp.ByQuery),
		chromedp.Value(`form[action$="/pause"] input[name=paused]`, &value, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("read resumed alert state: %v", err)
	}
	if value != "1" {
		t.Fatalf("resumed alert next-action value = %q, want pause value 1", value)
	}

	if err := chromedp.Run(ctx, chromedp.Click(`button[popovertarget="delete-alert-popover"]`, chromedp.ByQuery)); err != nil {
		t.Fatalf("open alert deletion confirmation: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.Poll(`document.querySelector('#delete-alert-popover')?.matches(':popover-open')`, nil,
		chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second))); err != nil {
		t.Fatalf("show alert deletion confirmation: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `form[action$="/delete"] button[type=submit]`); err != nil {
		t.Fatalf("submit alert deletion in browser: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitReady(`form[action="/alerts"]`, chromedp.ByQuery),
		chromedp.Poll(`location.pathname === "/alerts/new"`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Location(&pageURL),
	); err != nil {
		t.Fatalf("delete alert in browser: %v", err)
	}
	if !strings.Contains(pageURL, "/alerts/new") {
		t.Fatalf("deleted alert redirected to %q, want alert creation page", pageURL)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+managePath),
		chromedp.WaitVisible(".error-container", chromedp.ByQuery),
		chromedp.Text(".error-container .page-title", &value, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("verify deleted alert token is revoked: %v", err)
	}
	if value != "404" {
		t.Fatalf("deleted alert manage link returned status %q, want 404", value)
	}
	requireNoFailures(t, pf, "alert create, update, pause, resume, delete, and revoked manage link")
}

func TestBrowserOwnerLinkedTokenManagement(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var primary, linked, rotated, status string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/alerts/new?q=browser%20owner%20fixture&category=general"),
		chromedp.SetValue("#email", "alerts@example.test", chromedp.ByQuery),
		chromedp.Click(`form[action="/alerts"] button[type=submit]`, chromedp.ByQuery),
		chromedp.WaitVisible("#created-owner-token-value", chromedp.ByQuery),
		chromedp.Text("#created-owner-token-value", &primary, chromedp.ByQuery),
		chromedp.Navigate(site.URL+"/server/preferences/tokens"),
		chromedp.SetValue(`form[action="/server/preferences/tokens"] input[name=name]`, "browser-linked", chromedp.ByQuery),
		chromedp.SetValue(`form[action="/server/preferences/tokens"] select[name=expires_at]`, "7d", chromedp.ByQuery),
		chromedp.Click(`form[action="/server/preferences/tokens"] button[type=submit]`, chromedp.ByQuery),
		chromedp.WaitVisible("#linked-tokens .owner-token-item code[id^='token-value-']", chromedp.ByQuery),
		chromedp.Text("#linked-tokens .owner-token-item code[id^='token-value-']", &linked, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("create owner and linked token in browser: %v", err)
	}
	if primary == "" || linked == "" || primary == linked {
		t.Fatal("owner and linked credentials were not issued distinctly")
	}
	var linkedName string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/server/preferences/tokens"),
		chromedp.Click(`.owner-token-edit > summary`, chromedp.ByQuery),
		chromedp.SetValue(`.owner-token-item form[action$="/update"] input[name=name]`, "browser-renamed", chromedp.ByQuery),
		chromedp.SetValue(`.owner-token-item form[action$="/update"] select[name=expires_at]`, "30d", chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare linked-token update in browser: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.owner-token-item form[action$="/update"] button[type=submit]`); err != nil {
		t.Fatalf("submit linked-token update in browser: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`.owner-token-item h3`, chromedp.ByQuery),
		chromedp.Text(`.owner-token-item h3`, &linkedName, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("update linked token in browser: %v", err)
	}
	if linkedName != "browser-renamed" {
		t.Fatalf("linked-token name = %q after update", linkedName)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`.owner-token-item form[action$="/reveal"] button`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare linked-token reveal in browser: %v", err)
	}
	if err := pressEnterAndWaitForMainFrameNavigation(ctx, `.owner-token-item form[action$="/reveal"] button`); err != nil {
		t.Fatalf("submit linked-token reveal with keyboard in browser: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitReady(`#linked-tokens .owner-token-item code[id^='token-value-']`, chromedp.ByQuery),
		chromedp.Text(`#linked-tokens .owner-token-item code[id^='token-value-']`, &status, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("reveal linked token in browser: %v", err)
	}
	if status != linked {
		t.Fatal("revealed linked token differs from issued token")
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/server/preferences/tokens"),
		chromedp.ScrollIntoView(`.owner-token-item details[id^="rotate-token-"] > summary`, chromedp.ByQuery),
		chromedp.Click(`.owner-token-item details[id^="rotate-token-"] > summary`, chromedp.ByQuery),
		chromedp.Sleep(50*time.Millisecond),
	); err != nil {
		t.Fatalf("open linked-token rotation confirmation: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.owner-token-item form[action$="/rotate"] button[type="submit"]`); err != nil {
		t.Fatalf("submit linked-token rotation: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitReady(`#linked-tokens .owner-token-item code[id^='token-value-']`, chromedp.ByQuery),
		chromedp.Text(`#linked-tokens .owner-token-item code[id^='token-value-']`, &rotated, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("rotate linked token in browser: %v", err)
	}
	if rotated == "" || rotated == linked {
		t.Fatal("linked token rotation did not replace the credential")
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/server/preferences/tokens"),
	); err != nil {
		t.Fatalf("prepare linked token revocation: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.ScrollIntoView(`.owner-token-item details[id^="revoke-token-"] > summary`, chromedp.ByQuery),
		chromedp.Click(`.owner-token-item details[id^="revoke-token-"] > summary`, chromedp.ByQuery),
		chromedp.Sleep(50*time.Millisecond),
	); err != nil {
		t.Fatalf("open linked-token revoke confirmation: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.owner-token-item form[action$="/revoke"] button[type="submit"]`); err != nil {
		t.Fatalf("submit linked token revocation: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitReady(`.owner-token-item .owner-token-status`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('.owner-token-item .owner-token-status')?.textContent.toLowerCase().includes('revoked')`, nil,
			chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Text(`.owner-token-item .owner-token-status`, &status, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("revoke linked token in browser: %v", err)
	}
	if !strings.Contains(strings.ToLower(status), "revoked") {
		t.Fatalf("linked token status after revoke = %q", status)
	}
	requireNoFailures(t, pf, "owner-token create, update, reveal, rotate, revoke")
}

func TestBrowserImagePreviewAndDownloadActions(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var state string
	var open bool
	fixture := `<section class="image-result" data-full-url="https://source.example/photo" data-preview-url="data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==" data-image-title="Fixture image" data-image-width="800" data-image-height="600" data-image-format="gif"><a href="https://source.example/photo" data-image-preview><img src="data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==" alt="Fixture image"></a></section><dialog id="image-preview-dialog" aria-labelledby="image-preview-title"><h2 data-image-preview-title></h2><form method="dialog"><button type="submit">Close</button></form><figure><img data-image-preview-image alt=""><figcaption data-image-preview-dimensions></figcaption></figure><a href="#" data-image-preview-source>Visit source page</a><a href="#" download data-image-preview-download>Download image</a></dialog>`
	fixtureJSON, err := json.Marshal(fixture)
	if err != nil {
		t.Fatalf("encode image-preview fixture: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#searchQuery`, chromedp.ByQuery),
		chromedp.Evaluate(`document.body.insertAdjacentHTML('beforeend', `+string(fixtureJSON)+`)`, nil),
		chromedp.Click(`.image-result [data-image-preview] img`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#image-preview-dialog').open`, &open, chromedp.WithPollingInterval(20*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`JSON.stringify({title:document.querySelector('[data-image-preview-title]').textContent,alt:document.querySelector('[data-image-preview-image]').alt,src:document.querySelector('[data-image-preview-image]').src,dimensions:document.querySelector('[data-image-preview-dimensions]').textContent,source:document.querySelector('[data-image-preview-source]').href,download:document.querySelector('[data-image-preview-download]').download})`, &state),
	); err != nil {
		t.Fatalf("open image preview: %v", err)
	}
	for _, expected := range []string{`"title":"Fixture image"`, `"alt":"Fixture image"`, `"dimensions":"Image dimensions: 800 × 600 px"`, `"source":"https://source.example/photo"`, `"download":"Fixture image.gif"`} {
		if !strings.Contains(state, expected) {
			t.Errorf("preview state %s does not contain %s", state, expected)
		}
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(`#image-preview-dialog button[type=submit]`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector('#image-preview-dialog').open`, &open, chromedp.WithPollingInterval(20*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("close image preview: %v", err)
	}
	requireNoFailures(t, pf, "image preview, metadata, source link, download, and close")
}

// TestBrowserThemeToggleChangesComputedStyle exercises PART 16's native
// theme form and verifies that the server-rendered theme changes computed
// styles after the POST navigation.
func TestBrowserThemeToggleChangesComputedStyle(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)

	var before, after, expectedTheme string
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`.theme-toggle-form button.theme-button`, chromedp.ByQuery),
		chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &before),
		chromedp.Evaluate(`document.querySelector('.theme-toggle-form input[name="theme"]').value`, &expectedTheme),
		chromedp.Click(`.theme-toggle-form button.theme-button`, chromedp.ByQuery),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`.theme-toggle-form button.theme-button`, chromedp.ByQuery),
		chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &after),
	); err != nil {
		t.Fatalf("chromedp run: %v", err)
	}

	if before == after {
		t.Errorf("theme toggle click did not change body background-color (still %q)", before)
	}
	requireNoFailures(t, pf, "/ (theme toggle)")
}

func TestBrowserAutoThemeTracksSystemColorScheme(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var light, dark, updatedLight string
	if err := chromedp.Run(ctx,
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "light"}}),
		chromedp.ActionFunc(func(ctx context.Context) error {
			return network.SetCookie("theme", "auto").WithURL(site.URL).WithPath("/").Do(ctx)
		}),
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &light),
		chromedp.Evaluate(`window.__e2eLightBackground = getComputedStyle(document.body).backgroundColor`, nil),
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}),
		chromedp.Poll(`window.matchMedia('(prefers-color-scheme: dark)').matches && getComputedStyle(document.body).backgroundColor !== window.__e2eLightBackground`, nil, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &dark),
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "light"}}),
		chromedp.Poll(`!window.matchMedia('(prefers-color-scheme: dark)').matches && getComputedStyle(document.body).backgroundColor === window.__e2eLightBackground`, nil, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &updatedLight),
	); err != nil {
		t.Fatalf("auto theme color-scheme emulation: %v", err)
	}
	if light == dark || light != updatedLight {
		t.Errorf("auto theme did not follow system scheme and return: light=%q dark=%q light-again=%q", light, dark, updatedLight)
	}
}

func TestBrowserLanguagePreferenceChangesRenderedStrings(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var language, searchLabel, visualClass, accentStyle, fontSize string
	var runtimeStylesheetEnabled bool
	var videoPreviewsEnabled bool
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.WaitVisible(`#general-settings`, chromedp.ByQuery),
		chromedp.SetValue(`#lang`, "de", chromedp.ByQuery),
		chromedp.SetValue(`#font-size`, "small", chromedp.ByQuery),
		chromedp.SetValue(`#results-density`, "spacious", chromedp.ByQuery),
		chromedp.SetValue(`#accent-color`, "#a1b2c3", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#video-previews').checked = false`, nil),
		chromedp.Click(`#save-preferences`, chromedp.ByQuery),
		chromedp.WaitVisible(`#searchQuery`, chromedp.ByQuery),
		chromedp.Evaluate(`document.documentElement.lang`, &language),
		chromedp.Evaluate(`document.querySelector('#searchQuery').getAttribute('aria-label')`, &searchLabel),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.Evaluate(`document.querySelector('#video-previews').checked`, &videoPreviewsEnabled),
		chromedp.Evaluate(`document.documentElement.className`, &visualClass),
		chromedp.Evaluate(`getComputedStyle(document.documentElement).getPropertyValue('--color-primary').trim()`, &accentStyle),
		chromedp.Evaluate(`!!document.querySelector('link[href*="/static/css/runtime.css"]')`, &runtimeStylesheetEnabled),
		chromedp.Evaluate(`getComputedStyle(document.documentElement).fontSize`, &fontSize),
	); err != nil {
		t.Fatalf("save language preference in browser: %v", err)
	}
	if language != "de" || searchLabel != "Suchen" {
		t.Fatalf("language preference rendered lang=%q search label=%q, want de/Suchen", language, searchLabel)
	}
	if videoPreviewsEnabled {
		t.Fatal("JavaScript preferences save did not persist the disabled video preview preference")
	}
	if !strings.Contains(visualClass, "font-size-small") || !strings.Contains(visualClass, "results-density-spacious") || accentStyle == "" || !runtimeStylesheetEnabled || fontSize != "14px" {
		t.Fatalf("JavaScript visual preferences did not persist: class=%q accent=%q font_size=%q", visualClass, accentStyle, fontSize)
	}
	requireNoFailures(t, pf, "language preference save and localized homepage")
}

func TestBrowserCustomCSSPreferencePersistsAndImports(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var firstValue, importedValue, savedCSS, customCSSCookie, cssResponse string
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.WaitVisible(`#custom-css`, chromedp.ByQuery),
		chromedp.SetValue(`#custom-css`, `html{--custom-css-fixture:red}`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("prepare custom CSS preference: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `#save-preferences`); err != nil {
		t.Fatalf("save custom CSS preference: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`#searchQuery`, chromedp.ByQuery),
		chromedp.Evaluate(`getComputedStyle(document.documentElement).getPropertyValue('--custom-css-fixture').trim()`, &firstValue),
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(`getComputedStyle(document.documentElement).getPropertyValue('--custom-css-fixture').trim()`, &savedCSS),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.SetValue(`#custom-css`, `html{--custom-css-fixture:blue}`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("reload and replace custom CSS preference: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `#save-preferences`); err != nil {
		t.Fatalf("save replacement custom CSS preference: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`#searchQuery`, chromedp.ByQuery),
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(`getComputedStyle(document.documentElement).getPropertyValue('--custom-css-fixture').trim()`, &importedValue),
		chromedp.Evaluate(`document.cookie.split('; ').find(function(cookie) { return cookie.indexOf('search_pref_custom_css=') === 0; }) || ''`, &customCSSCookie),
		chromedp.Evaluate(`(() => { const sheet = Array.from(document.styleSheets).find(function(item) { return item.href && item.href.includes('/static/css/custom.css'); }); return sheet ? Array.from(sheet.cssRules).map(function(rule) { return rule.cssText; }).join('') : ''; })()`, &cssResponse),
	); err != nil {
		t.Fatalf("custom CSS preference flow: %v", err)
	}
	if firstValue != "red" || savedCSS != "red" || importedValue != "blue" {
		t.Errorf("custom CSS values after save, reload, and replacement = %q, %q, %q (cookie %q; response %q)", firstValue, savedCSS, importedValue, customCSSCookie, cssResponse)
	}
	requireNoFailures(t, pf, "custom CSS preference save and import")
}

func TestBrowserResetPreferencesRequiresConfirmationAndClearsLocalData(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var resetComplete bool
	var resetButtonForm string
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		network.SetCookie("theme", "light").WithURL(site.URL),
		network.SetCookie("search_pref_font_size", "large").WithURL(site.URL),
		network.SetCookie("search_pref_custom_css", ".x{color:red}").WithURL(site.URL),
		network.SetCookie("search_widgets", "none").WithURL(site.URL),
		network.SetCookie("search_widget_weather_units", "imperial").WithURL(site.URL),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.Evaluate(`(() => { localStorage.setItem('search_custom_css', '.fixture { color: red; }'); localStorage.setItem('search_history', '[{"query":"private fixture"}]'); localStorage.setItem('search_custom_bangs', '[{"name":"fixture"}]'); })()`, nil),
	); err != nil {
		t.Fatalf("prepare browser preference reset: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(`#reset-prefs`, chromedp.ByQuery),
		chromedp.WaitVisible(`#reset-preferences:popover-open`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const button = document.querySelector('#reset-preferences button[type="submit"]'); return JSON.stringify({form: button.form && button.form.id, name: button.name, value: button.value}) })()`, &resetButtonForm),
	); err != nil {
		t.Fatalf("open preference reset confirmation: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `#reset-preferences button[type=submit]`); err != nil {
		t.Fatalf("confirm browser preference reset: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Poll(`[!document.cookie.includes('theme='), !document.cookie.includes('search_pref_font_size='), !document.cookie.includes('search_pref_custom_css='), !document.cookie.includes('search_widgets='), !document.cookie.includes('search_widget_weather_units='), localStorage.getItem('search_custom_css') === null, localStorage.getItem('search_history') === null, localStorage.getItem('search_custom_bangs') === null].every(Boolean)`, &resetComplete, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		var resetState string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify({cookies:document.cookie, css:localStorage.getItem('search_custom_css'), history:localStorage.getItem('search_history'), bangs:localStorage.getItem('search_custom_bangs')})`, &resetState))
		t.Fatalf("verify browser preference reset: %v; submitter=%s; state=%s", err, resetButtonForm, resetState)
	}
	if !resetComplete {
		t.Error("confirmed preference reset left preference cookies or local data behind")
	}
	requireNoFailures(t, pf, "confirmed preference reset")
}

func TestBrowserOpenSearchCanBeCopiedFromPreferences(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.com")
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var copiedURL, displayedURL string
	if err := chromedp.Run(ctx,
		network.SetExtraHTTPHeaders(trustedE2EOriginHeaders(t, site.URL)),
		chromedp.Navigate(site.URL+"/server/preferences/tools"),
		chromedp.WaitReady(`#copy-opensearch`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const input = document.querySelector('#custom-engine-name'); input.value = 'Fixture Search'; input.dispatchEvent(new Event('input', {bubbles: true})); })()`, nil),
		chromedp.Evaluate(`Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: value => { window.__copiedOpenSearchURL = value; return Promise.resolve(); }}})`, nil),
		chromedp.Evaluate(`document.querySelector('#copy-opensearch').click()`, nil),
		chromedp.Poll(`typeof window.__copiedOpenSearchURL === 'string'`, nil, chromedp.WithPollingInterval(20*time.Millisecond), chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate(`window.__copiedOpenSearchURL`, &copiedURL),
		chromedp.Text(`#opensearch-url`, &displayedURL, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("copy OpenSearch URL from preferences: %v", err)
	}
	wantURL := site.URL + "/opensearch.xml?name=Fixture%20Search"
	if copiedURL != wantURL || displayedURL != wantURL {
		t.Fatalf("OpenSearch URLs: copied=%q displayed=%q, want %q", copiedURL, displayedURL, wantURL)
	}
	requireNoFailures(t, pf, "OpenSearch browser integration")
}

func TestBrowserEnginePreferencesPersistSelectionAndPriority(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var state string
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.WaitVisible(`#engine-preference-list`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const list = document.querySelector('#engine-preference-list');
			const items = Array.from(list.querySelectorAll('[data-engine-id]'));
			const source = items.find(item => item.getAttribute('draggable') === 'true');
			const target = items.slice().reverse().find(item => item !== source && item.getAttribute('draggable') === 'true');
			const checkbox = source && source.querySelector('input[name="search_pref_engine"][value$=":general"]:not(:disabled)');
			if (!source || !target || !checkbox) return 'missing-engine-control';
			list.querySelectorAll('input[name="search_pref_engine"][value$=":general"]').forEach(input => { input.checked = false; });
			checkbox.checked = true;
			const before = items.map(item => item.dataset.engineId).join(',');
			const transfer = new DataTransfer();
			source.dispatchEvent(new DragEvent('dragstart', {bubbles: true, dataTransfer: transfer}));
			const bounds = target.getBoundingClientRect();
			target.dispatchEvent(new DragEvent('dragover', {bubbles: true, cancelable: true, dataTransfer: transfer, clientY: bounds.bottom + 1}));
			target.dispatchEvent(new DragEvent('drop', {bubbles: true, cancelable: true, dataTransfer: transfer}));
			source.dispatchEvent(new DragEvent('dragend', {bubbles: true, dataTransfer: transfer}));
			return JSON.stringify({before, after: document.querySelector('#search-pref-engine-order').value, selected: source.dataset.engineId});
		})()`, &state),
	); err != nil {
		t.Fatalf("configure engine preferences: %v", err)
	}
	if state == "missing-engine-control" {
		t.Fatal("preferences page did not render available engine category and drag controls")
	}
	var configured struct {
		Before   string `json:"before"`
		After    string `json:"after"`
		Selected string `json:"selected"`
	}
	if err := json.Unmarshal([]byte(state), &configured); err != nil {
		t.Fatalf("decode engine preferences state %q: %v", state, err)
	}
	if configured.Before == configured.After {
		t.Fatalf("drag reorder did not update the engine priority form value: %s", state)
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(`#save-preferences`, chromedp.ByQuery),
		chromedp.WaitVisible(`#searchQuery`, chromedp.ByQuery),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.WaitVisible(`#engine-preference-list`, chromedp.ByQuery),
		chromedp.Evaluate(`JSON.stringify({order: document.querySelector('#search-pref-engine-order').value, selected: Array.from(document.querySelectorAll('input[name="search_pref_engine"][value$=":general"]:checked')).map(input => input.value.split(':')[0])})`, &state),
	); err != nil {
		t.Fatalf("reload saved engine preferences: %v", err)
	}
	var saved struct {
		Order    string   `json:"order"`
		Selected []string `json:"selected"`
	}
	if err := json.Unmarshal([]byte(state), &saved); err != nil {
		t.Fatalf("decode saved engine preferences %q: %v", state, err)
	}
	if saved.Order != configured.After || len(saved.Selected) != 1 || saved.Selected[0] != configured.Selected {
		t.Fatalf("saved engine preferences = %#v, want order %q and only %q selected", saved, configured.After, configured.Selected)
	}
	requireNoFailures(t, pf, "engine preferences and priority ordering")
}

func TestBrowserDisabledVideoPreviewsSkipPreviewSetup(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	if err := chromedp.Run(ctx, network.SetCookie("search_pref_video_previews", "0").WithURL(site.URL).WithPath("/")); err != nil {
		t.Fatalf("set disabled video preview preference: %v", err)
	}
	var previewContainerMissing bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL),
		chromedp.Evaluate(`(() => { const result = document.createElement('a'); result.className = 'video-result'; result.dataset.videoEmbed = 'https://www.youtube-nocookie.com/embed/abc123XYZ_9'; document.body.appendChild(result); result.dispatchEvent(new MouseEvent('mouseenter', {bubbles: true})); })()`, nil),
		chromedp.Sleep(700*time.Millisecond),
		chromedp.Evaluate(`document.querySelector('#video-preview-container') === null`, &previewContainerMissing),
	); err != nil {
		t.Fatalf("disabled video preview setup: %v", err)
	}
	if !previewContainerMissing {
		t.Fatal("disabled video previews initialized the preview container")
	}
}

func TestBrowserVideoPreviewFallsBackWithoutLocalClip(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var previewVisible bool
	var localPreviewState string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL),
		chromedp.Evaluate(`(() => {
            const result = document.createElement('article');
            result.className = 'video-result';
            result.dataset.videoEmbed = 'https://www.youtube-nocookie.com/embed/abc123XYZ_9';
            result.dataset.videoDuration = '120';
            result.dataset.videoPreviewUrl = 'https://media.example.test/clip.mp4';
            result.innerHTML = '<div class="video-thumbnail-container"><img class="video-thumbnail" alt="Static fallback"></div><h3 class="video-title">Fixture clip</h3>';
            document.body.appendChild(result);
            window.__videoPreviewAccepted = window.VideoPreview.show(result);
        })()`, nil),
		chromedp.Evaluate(`window.__videoPreviewAccepted && !!document.querySelector('#video-preview-container.visible')`, &previewVisible),
	); err != nil {
		t.Fatalf("video preview fallback behavior: %v", err)
	}
	if previewVisible {
		t.Error("preview without a same-origin WebM/MP4 clip did not fall back to the static thumbnail")
	}
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => {
        HTMLMediaElement.prototype.play = function() { return Promise.resolve(); };
        const result = document.createElement('article');
        result.className = 'video-result';
        result.dataset.videoPreviewUrl = new URL('/fixtures/preview.webm', location.href).href;
        result.dataset.videoDuration = '90';
        result.innerHTML = '<div class="video-thumbnail-container"></div><h3 class="video-title">Local clip</h3>';
        document.body.appendChild(result);
        const accepted = window.VideoPreview.show(result);
        const video = document.querySelector('#video-preview-container video');
        let currentTime = 0;
        Object.defineProperty(video, 'currentTime', {configurable:true, get:() => currentTime, set:value => {currentTime = value;}});
        video.pause = function() {};
        video.play = function() { return Promise.resolve(); };
        currentTime = 10;
        video.dispatchEvent(new Event('timeupdate'));
        return [accepted, video && video.src.startsWith(location.origin), video && video.muted, !!document.querySelector('#video-preview-container iframe'), currentTime === 0].join(':');
    })()`, &localPreviewState)); err != nil {
		t.Fatalf("same-origin video preview setup: %v", err)
	}
	if localPreviewState != "true:true:true:false:true" {
		t.Errorf("same-origin clip preview state = %q, want accepted/local/muted/no iframe/10-second limit", localPreviewState)
	}
}

func TestBrowserVideoPreviewMobileSwipeScrubsTimeline(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var state string
	if err := chromedp.Run(ctx,
		emulation.SetDeviceMetricsOverride(390, 844, 1, false),
		chromedp.Navigate(site.URL),
		chromedp.Evaluate(`(() => {
            HTMLMediaElement.prototype.play = function() { return Promise.resolve(); };
            const result = document.createElement('article');
            result.className = 'video-result';
            result.dataset.videoPreviewUrl = new URL('/fixtures/preview.webm', location.href).href;
            result.dataset.videoDuration = '8';
            result.innerHTML = '<a class="video-thumbnail-link" href="#"><div class="video-thumbnail-container" style="width:200px;height:100px"><img class="video-thumbnail" alt="Fixture thumbnail"></div></a><h3 class="video-title">Mobile fixture clip</h3>';
            document.body.appendChild(result);
        })()`, nil),
		chromedp.Click(`.video-result .video-thumbnail-link`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
            const result = document.querySelector('.video-result');
            const thumbnail = result.querySelector('.video-thumbnail-container');
            const video = document.querySelector('#video-preview-container video');
            if (!video) return 'preview-missing';
            let currentTime = 0;
            Object.defineProperty(video, 'currentTime', {configurable:true, get:() => currentTime, set:value => {currentTime = value;}});
            video.pause = function() {};
            const touch = (type, x) => {
                const event = new Event(type, {bubbles:true, cancelable:true});
                Object.defineProperty(event, 'touches', {value: type === 'touchend' ? [] : [{clientX:x}]});
                thumbnail.dispatchEvent(event);
            };
            const left = thumbnail.getBoundingClientRect().left;
            touch('touchstart', left + 10);
            touch('touchmove', left + 180);
            touch('touchend', left + 180);
            return [window.matchMedia('(max-width: 767px)').matches, currentTime > 0 && currentTime < 8, Number(document.querySelector('.video-preview-progress').getAttribute('aria-valuenow')) > 0].join(':');
        })()`, &state),
	); err != nil {
		t.Fatalf("mobile video preview swipe: %v", err)
	}
	if state != "true:true:true" {
		t.Errorf("mobile swipe state = %q, want touch viewport to seek and update accessible progress", state)
	}
}

func TestBrowserVideoPreviewDesktopHoverStartsMutedClip(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var state string
	if err := chromedp.Run(ctx,
		emulation.SetDeviceMetricsOverride(1280, 800, 1, false),
		chromedp.Navigate(site.URL),
		chromedp.Evaluate(`(() => {
            HTMLMediaElement.prototype.play = function() { return Promise.resolve(); };
            const result = document.createElement('article');
            result.className = 'video-result';
            result.dataset.videoPreviewUrl = new URL('/fixtures/preview.webm', location.href).href;
            result.innerHTML = '<div class="video-thumbnail-container" style="width:200px;height:100px"></div><h3 class="video-title">Desktop fixture clip</h3>';
            document.body.appendChild(result);
            result.dispatchEvent(new MouseEvent('mouseenter', {bubbles:true}));
        })()`, nil),
		chromedp.Sleep(600*time.Millisecond),
		chromedp.Evaluate(`(() => { const video=document.querySelector('#video-preview-container video'); return [!!video, video && video.muted, video && video.src.startsWith(location.origin)].join(':'); })()`, &state),
	); err != nil {
		t.Fatalf("desktop video hover preview: %v", err)
	}
	if state != "true:true:true" {
		t.Errorf("desktop hover state = %q, want a muted same-origin preview clip", state)
	}
}

func TestBrowserVideoPreviewMobileDoubleTapOpensVideoPage(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var pageURL string
	if err := chromedp.Run(ctx,
		emulation.SetDeviceMetricsOverride(390, 844, 1, false),
		chromedp.Navigate(site.URL),
		chromedp.Evaluate(`(() => {
            HTMLMediaElement.prototype.play = function() { return Promise.resolve(); };
            const result = document.createElement('article');
            result.className = 'video-result';
            result.dataset.videoPreviewUrl = new URL('/fixtures/preview.webm', location.href).href;
            result.innerHTML = '<a class="video-thumbnail-link" href="/server/about"><div class="video-thumbnail-container" style="width:200px;height:100px"></div></a><h3 class="video-title">Mobile fixture clip</h3>';
            document.body.appendChild(result);
        })()`, nil),
		chromedp.Click(`.video-result .video-thumbnail-link`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("first mobile video tap: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.video-result .video-thumbnail-link`); err != nil {
		t.Fatalf("second mobile video tap: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.Location(&pageURL)); err != nil {
		t.Fatalf("read full video destination: %v", err)
	}
	if !strings.HasSuffix(pageURL, "/server/about") {
		t.Errorf("double tap destination = %q, want /server/about", pageURL)
	}
}

// TestBrowserHomepageWidgets covers the dashboard's collapse, removal, and
// persistence interactions through the actual homepage UI.
func TestBrowserHomepageWidgets(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var state string
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#widget-grid [data-widget="clock"] .widget-collapse`, chromedp.ByQuery),
		chromedp.Click(`#widget-grid [data-widget="clock"] .widget-collapse`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const w=document.querySelector('[data-widget="clock"]'); return w.classList.contains('widget-collapsed') + ':' + w.querySelector('.widget-collapse').getAttribute('aria-expanded'); })()`, &state),
	); err != nil {
		t.Fatalf("homepage widget collapse: %v", err)
	}
	if state != "true:false" {
		t.Errorf("collapsed widget state = %q, want true:false", state)
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(`#widget-grid [data-widget="clock"] .widget-menu`, chromedp.ByQuery),
		chromedp.WaitVisible(`.widget-dropdown-menu [data-menu-action="remove"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("open homepage widget menu: %v", err)
	}
	var saved bool
	if err := chromedp.Run(ctx,
		chromedp.Click(`.widget-dropdown-menu [data-menu-action="remove"]`, chromedp.ByQuery),
		chromedp.WaitNotPresent(`#widget-grid [data-widget="clock"]`, chromedp.ByQuery),
		chromedp.Poll(`(() => { const item = document.cookie.split('; ').find(value => value.startsWith('search_widgets=')); return !!item && !decodeURIComponent(item.split('=')[1]).split(',').includes('clock'); })()`, &saved, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("remove homepage widget: %v", err)
	}
	if !saved {
		t.Errorf("widget removal did not update the preference cookie")
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(`(document.querySelector('#widget-grid [data-widget="clock"]') === null).toString()`, &state),
	); err != nil {
		t.Fatalf("reload widget dashboard: %v", err)
	}
	if state != "true" {
		t.Errorf("removed widget did not persist after reload: %s", state)
	}
	requireNoFailures(t, pf, "homepage widget controls")
}

func TestBrowserNotesMigrateToIndexedDBWithoutDataLoss(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var notesValue, migratedSettings, clearedValue string
	var migrationFailureKeptNote, migrationLoadedNote, noLocalStorageFallback bool
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			return network.SetCookie("search_widgets", "notes").WithURL(site.URL).WithPath("/").Do(ctx)
		}),
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := page.AddScriptToEvaluateOnNewDocument(`(() => {
				const nativeIndexedDB = window.indexedDB;
				const failOpen = {
					open: function() {
						const request = {};
						setTimeout(function() {
							request.error = new Error('IndexedDB fixture failure');
							if (request.onerror) request.onerror(new Event('error'));
						}, 0);
						return request;
					}
				};
				Object.defineProperty(window, 'indexedDB', {
					configurable: true,
					get: function() {
						return localStorage.getItem('failNotesIndexedDB') === '1' ? failOpen : nativeIndexedDB;
					}
				});
			})()`).Do(ctx)
			return err
		}),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#widget-grid [data-widget="notes"] [data-widget-notes]`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			localStorage.setItem('search_widget_notes', JSON.stringify({notes: 'legacy offline note'}));
			localStorage.setItem('failNotesIndexedDB', '1');
		})()`, nil),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#widget-grid [data-widget="notes"] [data-widget-notes]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('[data-widget-notes]')?.value === 'legacy offline note'`, &migrationFailureKeptNote, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`JSON.parse(localStorage.getItem('search_widget_notes') || '{}').notes || ''`, &notesValue),
	); err != nil {
		t.Fatalf("retain Notes when IndexedDB migration fails: %v", err)
	}
	if notesValue != "legacy offline note" {
		t.Fatalf("legacy notes after failed migration = %q, want note preserved", notesValue)
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`localStorage.removeItem('failNotesIndexedDB')`, nil),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#widget-grid [data-widget="notes"] [data-widget-notes]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('[data-widget-notes]')?.value === 'legacy offline note'`, &migrationLoadedNote, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`JSON.stringify({legacy: JSON.parse(localStorage.getItem('search_widget_notes') || '{}'), value: document.querySelector('[data-widget-notes]').value})`, &migratedSettings),
	); err != nil {
		t.Fatalf("migrate Notes into IndexedDB: %v", err)
	}
	if strings.Contains(migratedSettings, `"notes":"legacy offline note"`) {
		t.Fatalf("migrated note remains in localStorage: %s", migratedSettings)
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`new Promise((resolve, reject) => {
			const request = indexedDB.open('search-offline-data', 1);
			request.onerror = () => reject(request.error);
			request.onsuccess = () => {
				const database = request.result;
				const transaction = database.transaction('widgets', 'readwrite');
				transaction.objectStore('widgets').delete('notes');
				transaction.oncomplete = () => { database.close(); resolve(true); };
				transaction.onerror = () => reject(transaction.error);
			};
		})`, nil),
		chromedp.Reload(),
		chromedp.Poll(`document.querySelector('[data-widget-notes]')?.value === ''`, &noLocalStorageFallback, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`document.querySelector('[data-widget-notes]').value`, &clearedValue),
	); err != nil {
		t.Fatalf("verify Notes no longer fall back to localStorage: %v", err)
	}
	if clearedValue != "" {
		t.Errorf("notes value after clearing IndexedDB = %q, want empty without legacy fallback", clearedValue)
	}
}

func TestBrowserHomepageWidgetReorderPersists(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var initialJSON, reorderedJSON, storedOrder, persistedJSON string
	if err := chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error { return grantPreferenceConsent(ctx, site.URL) }),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#widget-grid [data-widget]`, chromedp.ByQuery),
		chromedp.Evaluate(`JSON.stringify(Array.from(document.querySelectorAll('#widget-grid [data-widget]'), function(widget) { return widget.dataset.widget; }))`, &initialJSON),
		chromedp.Evaluate(`(() => {
			const grid = document.getElementById('widget-grid');
			const widget = grid.querySelector('[data-widget]');
			const dataTransfer = new DataTransfer();
			widget.dispatchEvent(new DragEvent('dragstart', {bubbles: true, dataTransfer: dataTransfer}));
			grid.dispatchEvent(new DragEvent('dragover', {bubbles: true, cancelable: true, dataTransfer: dataTransfer, clientY: 1000000}));
			grid.dispatchEvent(new DragEvent('drop', {bubbles: true, cancelable: true, dataTransfer: dataTransfer}));
			widget.dispatchEvent(new DragEvent('dragend', {bubbles: true, dataTransfer: dataTransfer}));
			return JSON.stringify(Array.from(grid.querySelectorAll('[data-widget]'), function(item) { return item.dataset.widget; }));
		})()`, &reorderedJSON),
		chromedp.Poll(`(() => {
			const cookie = document.cookie.split('; ').find(function(value) { return value.startsWith('search_widgets='); });
			return cookie ? decodeURIComponent(cookie.slice('search_widgets='.length)) : '';
		})()`, &storedOrder, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`#widget-grid [data-widget]`, chromedp.ByQuery),
		chromedp.Evaluate(`JSON.stringify(Array.from(document.querySelectorAll('#widget-grid [data-widget]'), function(widget) { return widget.dataset.widget; }))`, &persistedJSON),
	); err != nil {
		t.Fatalf("homepage widget reorder: %v", err)
	}
	var initial, reordered, persisted []string
	if err := json.Unmarshal([]byte(initialJSON), &initial); err != nil {
		t.Fatalf("decode initial widget order %q: %v", initialJSON, err)
	}
	if err := json.Unmarshal([]byte(reorderedJSON), &reordered); err != nil {
		t.Fatalf("decode reordered widget order %q: %v", reorderedJSON, err)
	}
	if err := json.Unmarshal([]byte(persistedJSON), &persisted); err != nil {
		t.Fatalf("decode persisted widget order %q: %v", persistedJSON, err)
	}
	if len(initial) < 2 {
		t.Fatalf("widget reorder requires at least two enabled widgets, got %v", initial)
	}
	want := append(append([]string{}, initial[1:]...), initial[0])
	if strings.Join(reordered, ",") != strings.Join(want, ",") {
		t.Errorf("dragged widget order = %v, want %v", reordered, want)
	}
	if strings.Trim(storedOrder, `"`) != strings.Join(want, ",") {
		t.Errorf("widget order cookie = %q, want %q", storedOrder, strings.Join(want, ","))
	}
	if strings.Join(persisted, ",") != strings.Join(want, ",") {
		t.Errorf("reordered widgets after reload = %v, want %v", persisted, want)
	}
	requireNoFailures(t, pf, "homepage widget reorder")
}

// TestBrowserSwaggerDocsRender loads the Swagger UI page (PART 14 API docs
// requirement) and asserts the JS-rendered widget actually mounts, with no
// console errors — a common failure mode for embedded doc viewers is a CSP
// or asset-path break that only shows up as a silent blank page.
func TestBrowserSwaggerDocsRender(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)

	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/server/docs/swagger"),
		chromedp.WaitVisible(`body`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("chromedp run: %v", err)
	}

	requireNoFailures(t, pf, "/server/docs/swagger")
}

func TestBrowserGraphQLExplorerMounts(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	if err := chromedp.Run(ctx, chromedp.Navigate(site.URL+"/server/docs/graphql"), chromedp.WaitVisible("body", chromedp.ByQuery)); err != nil {
		t.Fatalf("navigate to GraphQL docs page: %v", err)
	}
	var initialState string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify({url: location.href, readyState: document.readyState, ready: window.__graphqlExplorerReady === true, container: !!document.querySelector('.graphiql-container'), query: !!document.querySelector('#query'), scripts: Array.from(document.scripts).map(script => ({src: script.src, type: script.type}))})`, &initialState)); err != nil {
		t.Fatalf("inspect GraphQL docs page after load: %v", err)
	}
	readyErr := chromedp.Run(ctx,
		chromedp.Poll(`window.__graphqlExplorerReady === true`, nil, chromedp.WithPollingInterval(100*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.WaitVisible(`.monaco-editor`, chromedp.ByQuery),
		chromedp.WaitVisible(`.graphiql-execute-button`, chromedp.ByQuery),
	)
	if readyErr != nil {
		var state string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify({url: location.href, ready: window.__graphqlExplorerReady === true, container: !!document.querySelector('.graphiql-container'), editor: !!document.querySelector('.graphiql-query-editor'), monaco: !!document.querySelector('.monaco-editor'), query: !!document.querySelector('#query'), runButton: !!document.querySelector('.graphiql-execute-button'), scripts: Array.from(document.scripts).map(script => ({src: script.src, type: script.type}))})`, &state))
		console, loads := pf.snapshot()
		t.Fatalf("mount GraphQL explorer in browser: %v; initial=%s state=%s console=%v failed loads=%v", readyErr, initialState, state, console, loads)
	}
	requireNoFailures(t, pf, "/server/docs/graphql")
}

// TestBrowserDirectQRDownloadsRender checks the full-page QR downloads in the
// real browser and guards against frontend asset or console failures.
func TestBrowserDirectQRDownloadsRender(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)

	var downloads int64
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/direct/qr/hello%20world"),
		chromedp.WaitVisible(`[data-type="qr"]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll('[data-type="qr"] a[download]').length`, &downloads),
	); err != nil {
		t.Fatalf("chromedp run: %v", err)
	}
	if downloads < 7 {
		t.Errorf("full-page QR download links = %d, want PNG sizes and SVG variants", downloads)
	}
	requireNoFailures(t, pf, "/direct/qr/hello world")
}

// TestBrowserQRCustomizationSubmitsAndRendersInBrowser covers the full-JS
// tier for the QR generator's server-backed option controls.
func TestBrowserQRCustomizationSubmitsAndRendersInBrowser(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContextWithTimeout(t, 90*time.Second)
	pf := watchForFailures(ctx)
	var pageURL, imageWidth, csrfState, formAction string
	if err := chromedp.Run(ctx, chromedp.Navigate(site.URL+"/direct/qr/hello%20world"), chromedp.AttributeValue(`[data-type="qr"] form[method="post"]`, "action", &formAction, nil), chromedp.Evaluate(`(() => { const field = document.querySelector('input[name="csrf_token"]')?.value || ''; const cookie = document.cookie.split('; ').find(v => v.startsWith('csrf_token='))?.slice(11) || ''; return field && cookie && field === cookie ? 'match' : 'mismatch field=' + !!field + ' cookie=' + !!cookie })()`, &csrfState)); err != nil {
		t.Fatalf("load QR page for CSRF check: %v", err)
	}
	if csrfState != "match" {
		t.Fatalf("QR browser CSRF state = %q", csrfState)
	}
	if !strings.HasPrefix(formAction, "/direct/qr?url=") {
		t.Fatalf("QR form action = %q, want query-based URL target", formAction)
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`(() => {
			const size = document.querySelector('select[name="size"]');
			const level = document.querySelector('select[name="level"]');
			const background = document.querySelector('input[name="background"]');
			size.value = "XL";
			level.value = "H";
			background.value = "#ABCDEF";
			size.dispatchEvent(new Event("change", {bubbles: true}));
			level.dispatchEvent(new Event("change", {bubbles: true}));
			background.dispatchEvent(new Event("input", {bubbles: true}));
		})()`, nil),
	); err != nil {
		t.Fatalf("prepare browser QR customization: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `[data-type="qr"] form[method="post"] button[type="submit"]`); err != nil {
		t.Fatalf("submit browser QR customization: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`[data-type="qr"]`, chromedp.ByQuery),
		chromedp.Location(&pageURL), chromedp.AttributeValue(`[data-type="qr"] img`, "width", &imageWidth, nil),
	); err != nil {
		t.Fatalf("read browser QR customization: %v", err)
	}
	parsedURL, err := url.Parse(pageURL)
	if err != nil || parsedURL.Path != "/direct/qr" || parsedURL.Query().Get("url") != "hello world" {
		t.Errorf("QR customization navigated to unexpected URL %q", pageURL)
	}
	if imageWidth != "1024" {
		t.Errorf("selected XL QR image width = %q, want 1024", imageWidth)
	}
	requireNoFailures(t, pf, "/direct/qr customization")
}

// TestBrowserLocalDirectAnswerFeatures exercises every deterministic
// direct-answer page in a full browser and rejects frontend errors.
func TestBrowserLocalInstantAnswerFeatures(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContextWithTimeout(t, 5*time.Minute)
	pf := watchForFailures(ctx)
	for _, tc := range localInstantAnswerPages {
		t.Run(tc.name, func(t *testing.T) {
			var html string
			if err := chromedp.Run(ctx,
				chromedp.Navigate(site.URL+"/search?q="+url.QueryEscape(tc.query)),
				chromedp.WaitVisible(`.instant-answer-box[data-type="`+tc.typeName+`"]`, chromedp.ByQuery),
				chromedp.OuterHTML("html", &html),
			); err != nil {
				t.Fatalf("browser %s: %v", tc.name, err)
			}
			if !strings.Contains(html, `class="instant-answer-content"`) {
				t.Errorf("browser %s returned no answer content", tc.name)
			}
			assertInstantAnswerFixture(t, tc.typeName, html)
		})
	}
	requireNoFailures(t, pf, "deterministic instant-answer scenarios")
}

func TestBrowserLocalDirectAnswerFeatures(t *testing.T) {
	site := newTestSite(t)
	for _, tc := range localDirectAnswerPages {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newBrowserContext(t)
			pf := watchForFailures(ctx)
			var answerText string
			if err := chromedp.Run(ctx, chromedp.Navigate(site.URL+tc.path)); err != nil {
				t.Fatalf("browser %s navigation: %v", tc.name, err)
			}
			var pageHTML string
			if err := chromedp.Run(ctx,
				chromedp.OuterHTML("html", &pageHTML),
				chromedp.Evaluate(`document.querySelector('.direct-content')?.innerText || ''`, &answerText),
			); err != nil {
				t.Fatalf("browser %s page: %v", tc.name, err)
			}
			if !strings.Contains(pageHTML, `<body class="page-direct"`) || !strings.Contains(pageHTML, `data-type="`+tc.typeName+`"`) {
				t.Fatalf("browser %s unexpected page: %s", tc.name, snippet(pageHTML, `<main`))
			}
			if len(strings.TrimSpace(answerText)) < 20 {
				t.Errorf("browser %s answer is empty or incomplete: %q", tc.name, answerText)
			}
			assertDirectAnswerFixture(t, tc.typeName, tc.path, answerText)
			if tc.typeName == "cve" && !strings.Contains(pageHTML, `<h1 class="page-title">CVE-2021-44228</h1>`) {
				t.Error("CVE identifier is missing from the page title")
			}
			assertFormatterHighlighting(t, tc.typeName, tc.path, pageHTML)
			if tc.typeName == "man" {
				assertManPageControls(t, pageHTML)
				var seeAlsoHidden, detailsOpen, detailsCanCollapse bool
				var modernCopy, fallbackCopy string
				if err := chromedp.Run(ctx,
					chromedp.Evaluate(`(() => { const field = document.querySelector('[data-man-search]'); field.value = 'SEE ALSO'; field.dispatchEvent(new Event('input', {bubbles:true})); return document.querySelector('#man-name-1').closest('.man-section').hidden; })()`, &seeAlsoHidden),
					chromedp.Evaluate(`document.querySelector('#man-see-also-5').closest('details').open`, &detailsOpen),
					chromedp.Evaluate(`(() => { window.__manCopied = ''; Object.defineProperty(navigator, 'clipboard', {configurable:true, value:{writeText: async text => {window.__manCopied = text;}}}); document.querySelector('#man-see-also-5').closest('details').querySelector('[data-man-copy]').click(); return true; })()`, nil),
					chromedp.Evaluate(`window.__manCopied`, &modernCopy),
					chromedp.Evaluate(`(() => { window.__manCopiedFallback = ''; Object.defineProperty(navigator, 'clipboard', {configurable:true, value:undefined}); document.execCommand = command => {window.__manCopiedFallback = document.activeElement.value; return command === 'copy';}; document.querySelector('#man-see-also-5').closest('details').querySelector('[data-man-copy]').click(); return window.__manCopiedFallback; })()`, &fallbackCopy),
					chromedp.Evaluate(`(() => { const details = document.querySelector('#man-see-also-5').closest('details'); details.querySelector('summary').click(); return !details.open; })()`, &detailsCanCollapse),
				); err != nil {
					t.Fatalf("man page controls: %v", err)
				}
				if !seeAlsoHidden || !detailsOpen || !detailsCanCollapse || modernCopy != `echo "hi" --quiet` || fallbackCopy != modernCopy {
					t.Errorf("man page interaction state = hidden %v, search-open %v, native-collapse %v, modern-copy %q, fallback-copy %q", seeAlsoHidden, detailsOpen, detailsCanCollapse, modernCopy, fallbackCopy)
				}
			}
			if strings.Contains(tc.name, "Wikipedia") {
				assertFullWikipediaFixture(t, pageHTML)
				if strings.Contains(tc.name, "localized") && !strings.Contains(pageHTML, `value="de" selected`) {
					t.Error("localized Wikipedia answer did not preserve the selected language")
				}
			}
			requireNoFailures(t, pf, tc.path)
		})
	}
}

func TestBrowserDirectoryScanPagination(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	if err := chromedp.Run(ctx, network.SetBypassServiceWorker(true)); err != nil {
		t.Fatalf("bypass service worker for isolated directory pagination flow: %v", err)
	}
	var rangeText, firstFile, lastFile string
	var nextPagePresent bool
	if err := chromedp.Run(ctx, chromedp.Navigate(site.URL+"/direct/directory/fixture")); err != nil {
		t.Fatalf("open directory listing: %v", err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.directory-scan-link`); err != nil {
		t.Fatalf("open scanned directory page: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`.directory-file-range`, chromedp.ByQuery),
	); err != nil {
		var pageURL, pageText string
		_ = chromedp.Run(ctx,
			chromedp.Location(&pageURL),
			chromedp.Evaluate(`document.querySelector('.direct-content')?.innerText || ''`, &pageText),
		)
		t.Fatalf("first directory page did not render; URL %q, page text %q: %v", pageURL, pageText, err)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.directory-page-link[data-page-direction="next"]`); err != nil {
		t.Fatalf("navigate to second directory page: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`.directory-file-range`, chromedp.ByQuery),
		chromedp.Text(`.directory-file-range`, &rangeText, chromedp.ByQuery),
		chromedp.Text(`.directory-files li:first-child a`, &firstFile, chromedp.ByQuery),
		chromedp.Text(`.directory-files li:last-child a`, &lastFile, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("page through directory scan: %v", err)
	}
	if !strings.Contains(rangeText, "501–1000 of 1201") || firstFile != "file-0499.bin" || lastFile != "file-0998.bin" {
		t.Fatalf("second directory page = %q, %q through %q", rangeText, firstFile, lastFile)
	}
	if err := clickAndWaitForMainFrameNavigation(ctx, `.directory-page-link[data-page-direction="next"]`); err != nil {
		t.Fatalf("navigate to final directory page: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`.directory-file-range`, chromedp.ByQuery),
		chromedp.Evaluate(`!!document.querySelector('.directory-page-link[data-page-direction="next"]')`, &nextPagePresent),
	); err != nil {
		t.Fatalf("load final directory page: %v", err)
	}
	if nextPagePresent {
		t.Fatal("final directory page still offered a next-page control")
	}
	requireNoFailures(t, pf, "directory scan pagination")
}

func TestBrowserChmodPermissionGridUpdatesOutput(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var octal, symbolic, command string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/direct/chmod/700"),
		chromedp.WaitVisible(`[data-chmod-calculator]`, chromedp.ByQuery),
		chromedp.Click(`.chmod-toggle[data-principal="g"][data-permission="read"]`, chromedp.ByQuery),
		chromedp.Text(`[data-chmod-octal]`, &octal, chromedp.ByQuery),
		chromedp.Text(`[data-chmod-symbolic]`, &symbolic, chromedp.ByQuery),
		chromedp.Text(`[data-chmod-command]`, &command, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("update chmod grid: %v", err)
	}
	if octal != "740" || symbolic != "rwxr-----" || command != "chmod 740 filename" {
		t.Errorf("chmod grid outputs = octal %q symbolic %q command %q, want 740 rwxr----- chmod 740 filename", octal, symbolic, command)
	}
	for _, selector := range []string{
		`.chmod-toggle[data-principal="g"][data-permission="write"]`,
		`.chmod-toggle[data-principal="g"][data-permission="execute"]`,
		`.chmod-toggle[data-principal="o"][data-permission="read"]`,
		`.chmod-toggle[data-principal="o"][data-permission="write"]`,
		`.chmod-toggle[data-principal="o"][data-permission="execute"]`,
	} {
		if err := chromedp.Run(ctx, chromedp.Click(selector, chromedp.ByQuery)); err != nil {
			t.Fatalf("enable permission %s: %v", selector, err)
		}
	}
	var warningVisible bool
	if err := chromedp.Run(ctx,
		chromedp.Text(`[data-chmod-octal]`, &octal, chromedp.ByQuery),
		chromedp.Evaluate(`!document.querySelector('[data-chmod-warning]').hidden`, &warningVisible),
	); err != nil {
		t.Fatalf("read chmod security warning: %v", err)
	}
	if octal != "777" || !warningVisible {
		t.Errorf("chmod mode = %q with warning visible=%t, want 777 with warning", octal, warningVisible)
	}
	requireNoFailures(t, pf, "interactive chmod calculator")
}

func TestBrowserArchiveTimelineSliderUpdatesSelection(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	var initial, updated, content string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/direct/cache/8.8.8.8"),
		chromedp.WaitVisible(`.archive-timeline input[type="range"]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.archive-timeline output').textContent`, &initial),
		chromedp.Evaluate(`(() => { const range = document.querySelector('.archive-timeline input[type="range"]'); range.value = '1'; range.dispatchEvent(new Event('input', {bubbles: true})); return document.querySelector('.archive-timeline output').textContent + '|' + document.querySelector('.archive-timeline select[name="snapshot_id"]').selectedIndex; })()`, &updated),
		chromedp.Click(`.archive-timeline button[type="submit"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.direct-content`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.direct-content')?.innerText || ''`, &content),
	); err != nil {
		t.Fatalf("archive timeline interaction: %v", err)
	}
	if initial == updated || !strings.Contains(updated, "2020-01-01T00:00:00Z · Wayback Machine|1") {
		t.Errorf("timeline label did not update to the selected capture: initial=%q updated=%q", initial, updated)
	}
	if !strings.Contains(content, "Archived fixture page older capture") {
		t.Errorf("submitted timeline did not render the selected capture: %q", content)
	}
}

// TestBrowserResponsiveViewportNoHorizontalScroll covers PART 16's mobile
// rule at the 375x812 viewport the spec names explicitly: the document must
// not overflow horizontally, which is the most common broken-responsive
// symptom (a fixed-width element wider than the viewport).
func TestBrowserResponsiveViewportNoHorizontalScroll(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)

	var scrollWidth, clientWidth int64
	var bareSVGCount int
	var largestBareSVG float64
	var homeLogoWidth float64
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`body`, chromedp.ByQuery),
		chromedp.Evaluate(`document.documentElement.scrollWidth`, &scrollWidth),
		chromedp.Evaluate(`document.documentElement.clientWidth`, &clientWidth),
		chromedp.Evaluate(`(() => { const icons = Array.from(document.querySelectorAll('svg:not([width]):not([height])')); return icons.length })()`, &bareSVGCount),
		chromedp.Evaluate(`(() => Math.max(0, ...Array.from(document.querySelectorAll('svg:not([width]):not([height])')).flatMap(icon => { const rect = icon.getBoundingClientRect(); return [rect.width, rect.height] })))()`, &largestBareSVG),
		chromedp.Evaluate(`document.querySelector('.home-logo-img')?.getBoundingClientRect().width || 0`, &homeLogoWidth),
	); err != nil {
		t.Fatalf("chromedp run: %v", err)
	}

	if scrollWidth > clientWidth {
		t.Errorf("375px viewport: scrollWidth=%d > clientWidth=%d, page overflows horizontally", scrollWidth, clientWidth)
	}
	if bareSVGCount == 0 || largestBareSVG > 20 {
		t.Errorf("homepage has %d undimensioned SVG icons with largest dimension %gpx, want icons bounded to the 20px default", bareSVGCount, largestBareSVG)
	}
	if homeLogoWidth > 50 {
		t.Errorf("mobile homepage logo width is %gpx, want the 50px mobile variant", homeLogoWidth)
	}
	requireNoFailures(t, pf, "/ (375x812 viewport)")
}

func TestBrowserMobileSearchAndNavigationControls(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	if err := chromedp.Run(ctx, network.SetBypassServiceWorker(true)); err != nil {
		t.Fatalf("bypass service worker for isolated mobile navigation flow: %v", err)
	}
	var overflow, searchWidth, searchContentWidth, minTarget float64
	var navToggle, categoriesAvailable, resultLayout, preferencesLinkAvailable bool
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`.search-form`, chromedp.ByQuery),
		chromedp.Evaluate(`document.documentElement.scrollWidth - document.documentElement.clientWidth`, &overflow),
		chromedp.Evaluate(`document.querySelector('.search-form')?.getBoundingClientRect().width || 0`, &searchWidth),
		chromedp.Evaluate(`(() => { const card = document.querySelector('.section-card'); if (!card) return 0; const style = getComputedStyle(card); return card.clientWidth - parseFloat(style.paddingInlineStart) - parseFloat(style.paddingInlineEnd) })()`, &searchContentWidth),
		chromedp.Evaluate(`!!document.querySelector('label[for="nav-toggle"]')`, &navToggle),
		chromedp.Evaluate(`!!document.querySelector('.category-tabs')`, &categoriesAvailable),
		chromedp.Evaluate(`!!document.querySelector('.site-header-actions a[href="/server/preferences"]')`, &preferencesLinkAvailable),
		chromedp.Evaluate(`(() => { const els = Array.from(document.querySelectorAll('.nav-toggle, .search-form button, .category-tab')); const sizes = els.map(e => e.getBoundingClientRect()).filter(r => r.width > 0 && r.height > 0).map(r => Math.min(r.width, r.height)); return sizes.length ? Math.min(...sizes) : 0 })()`, &minTarget),
		chromedp.Navigate(site.URL+"/search?q=mobile+layout"),
		chromedp.WaitVisible(`[data-search-results]`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const list = document.querySelector('.results-list'); return !!list && getComputedStyle(list).flexDirection !== 'row' })()`, &resultLayout),
	); err != nil {
		t.Fatalf("mobile search layout: %v", err)
	}
	if overflow > 0 || searchWidth < searchContentWidth*0.95 {
		t.Errorf("mobile layout overflow=%g search width=%g card content width=%g", overflow, searchWidth, searchContentWidth)
	}
	if navToggle || !categoriesAvailable {
		t.Error("Home-only navigation must have no drawer, and search categories must remain available")
	}
	if !preferencesLinkAvailable {
		t.Error("mobile header is missing its single preferences link")
	}
	if minTarget > 0 && minTarget < 44 {
		t.Errorf("smallest visible interactive target is %gpx, want at least 44px", minTarget)
	}
	if !resultLayout {
		t.Error("mobile results list is missing or laid out horizontally")
	}
	requireNoFailures(t, pf, "/search (375x812 mobile layout)")
}

func TestBrowserMobilePreferencesOpensBottomSheet(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	if err := chromedp.Run(ctx, network.SetBypassServiceWorker(true)); err != nil {
		t.Fatalf("bypass service worker for mobile preferences flow: %v", err)
	}
	var pageURL string
	var dialogOpen bool
	var sheetReady bool
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(site.URL+"/"),
		chromedp.WaitVisible(`.site-header-actions a[href="/server/preferences"]`, chromedp.ByQuery),
		chromedp.Click(`.site-header-actions a[href="/server/preferences"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("open mobile preferences bottom sheet: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Poll(`document.querySelector('dialog[data-js-mobile-preferences]')?.open === true`, &dialogOpen,
			chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		var pageState string
		if inspectErr := chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify({url: location.href, ready: document.readyState, content: document.querySelector('[data-js-mobile-preferences-content]')?.innerText, app: !!document.querySelector('script[src*="app.js"]')})`, &pageState)); inspectErr != nil {
			t.Fatalf("mobile preferences sheet did not open: %v (page inspection failed: %v)", err, inspectErr)
		}
		t.Fatalf("mobile preferences sheet did not open: %v (%s)", err, pageState)
	}
	if err := chromedp.Run(ctx,
		chromedp.Poll(`(() => { const dialog = document.querySelector('dialog[data-js-mobile-preferences]'); return !!dialog?.querySelector('#general-settings') && Math.abs(dialog.getBoundingClientRect().bottom - window.innerHeight) < 2 })()`, &sheetReady,
			chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Location(&pageURL),
	); err != nil {
		t.Fatalf("mobile preferences form did not load into a bottom sheet: %v", err)
	}
	if !dialogOpen {
		t.Fatal("mobile preferences dialog did not open")
	}
	if !sheetReady {
		var sheetContent string
		if err := chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector('[data-js-mobile-preferences-content]')?.innerText || ''`, &sheetContent)); err != nil {
			t.Fatalf("inspect mobile preferences sheet content: %v", err)
		}
		t.Fatalf("mobile preferences form did not load into a bottom sheet: %q", sheetContent)
	}
	if !strings.HasSuffix(pageURL, "/") {
		t.Errorf("opening mobile preferences navigated to %q, want to remain on the current page", pageURL)
	}
	if !dialogOpen {
		t.Error("mobile preferences dialog is not open")
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(`dialog[data-js-mobile-preferences] .modal-close`, chromedp.ByQuery),
		chromedp.WaitNotPresent(`dialog[data-js-mobile-preferences][open]`, chromedp.ByQuery),
		chromedp.Location(&pageURL),
	); err != nil {
		t.Fatalf("close mobile preferences bottom sheet: %v", err)
	}
	if !strings.HasSuffix(pageURL, "/") {
		t.Errorf("closing mobile preferences navigated to %q, want to remain on the current page", pageURL)
	}
	requireNoFailures(t, pf, "/ (375x812 mobile preferences sheet)")
}

// TestBrowserErrorPageNoConsoleErrors loads a 404 to make sure the themed
// error page (PART 16) itself doesn't throw — error pages are frequently
// undertested because the happy-path crawl never hits them.
func TestBrowserErrorPageNoConsoleErrors(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)

	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/this-route-does-not-exist"),
		chromedp.WaitVisible(`body`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("chromedp run: %v", err)
	}

	// The 404 status itself is asserted at Tier 1 (ssr_test.go); this test's
	// job is only the console/asset cleanliness of the rendered error page.
	requireNoFailures(t, pf, "/this-route-does-not-exist (404 page)")
}

func TestBrowserRecoveredPanicShowsLastResortErrorPage(t *testing.T) {
	site := newPanicTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var html string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/__e2e/panic"),
		chromedp.WaitVisible(`main h1`, chromedp.ByQuery),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		t.Fatalf("browser recovery page: %v", err)
	}
	for _, marker := range []string{`<html lang="en">`, `<title>500 Internal Server Error</title>`, `<h1>500 Internal Server Error</h1>`, `href="/"`} {
		if !strings.Contains(html, marker) {
			t.Errorf("browser last-resort recovery page is missing %q", marker)
		}
	}
	if strings.Contains(html, "e2e panic sentinel") || strings.Contains(html, "goroutine ") {
		t.Fatal("browser last-resort recovery page leaked panic details or a stack trace")
	}
	requireNoFailures(t, pf, "/__e2e/panic (500 page)")
}

func TestBrowserDebug500ShowsThemedErrorPage(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var body, html string
	if err := chromedp.Run(ctx,
		network.SetExtraHTTPHeaders(network.Headers{"Authorization": "Bearer " + e2eOperatorToken}),
		chromedp.Navigate(site.URL+"/debug/error500"),
		chromedp.WaitVisible(`.error-container`, chromedp.ByQuery),
		chromedp.Evaluate(`document.body.className`, &body),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		t.Fatalf("browser themed error page: %v", err)
	}
	for _, marker := range []string{`theme-dark`, `error-container`, `500`, `href="/"`} {
		if !strings.Contains(body+html, marker) {
			t.Errorf("browser themed error page is missing %q", marker)
		}
	}
	if strings.Contains(html, "/debug/error500") || strings.Contains(html, "goroutine ") {
		t.Fatal("browser themed error page exposed the request path or a stack trace")
	}
	requireNoFailures(t, pf, "/debug/error500 (themed 500 page)")
}

// TestBrowserInstantAnswersInteract exercises generated instant-answer HTML
// through the same delegated browser controls users click on the search page.
func TestBrowserInstantAnswersInteract(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)

	var beforeUUID, afterUUID, stopwatchTime string
	var lapCount int64
	var timerFinished bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/search?q=stopwatch"),
		chromedp.WaitVisible(`.instant-answer-content .stopwatch-widget`, chromedp.ByQuery),
		chromedp.Click(`.stopwatch-start`, chromedp.ByQuery),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Click(`.stopwatch-lap`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.stopwatch-laps').children.length`, &lapCount),
		chromedp.Click(`.stopwatch-stop`, chromedp.ByQuery),
		chromedp.Click(`.stopwatch-reset`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.stopwatch-display').textContent`, &stopwatchTime),
		chromedp.Navigate(site.URL+"/search?q=timer+1+second"),
		chromedp.WaitVisible(`.instant-answer-content .timer-widget`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const timer = document.querySelector('.timer-widget'); timer.addEventListener('timercomplete', () => { timer.dataset.completed = 'true'; }); })()`, nil),
		chromedp.Click(`.timer-start`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('.timer-widget').dataset.completed === 'true'`, &timerFinished, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Navigate(site.URL+"/search?q=uuid"),
		chromedp.WaitVisible(`.instant-answer-content .uuid-result`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('[data-uuid-format="standard"]').textContent`, &beforeUUID),
		chromedp.Click(`[data-action="uuid-regenerate"]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('[data-uuid-format="standard"]').textContent`, &afterUUID),
	); err != nil {
		t.Fatalf("chromedp run: %v", err)
	}
	if lapCount != 1 {
		t.Errorf("stopwatch lap count = %d, want 1", lapCount)
	}
	if stopwatchTime != "00:00:00" {
		t.Errorf("stopwatch reset display = %q, want 00:00:00", stopwatchTime)
	}
	if !timerFinished {
		t.Error("countdown timer did not dispatch its completion event")
	}
	if beforeUUID == "" || afterUUID == "" || beforeUUID == afterUUID {
		t.Errorf("UUID regenerate did not produce a different value: before=%q after=%q", beforeUUID, afterUUID)
	}
	requireNoFailures(t, pf, "instant-answer stopwatch and UUID controls")
}

// TestBrowserInstantAnswerCopyControls verifies the delegated copy buttons
// write each answer value through the browser Clipboard API.
func TestBrowserInstantAnswerCopyControls(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	for _, query := range []string{
		"sqrt(144)", "sha256 hello", "base64 encode hello", "url encode hello world",
		"generate uuid", "generate password", "#ff0000", "lorem ipsum 3 paragraphs",
	} {
		t.Run(query, func(t *testing.T) {
			var expected, copied string
			if err := chromedp.Run(ctx,
				chromedp.Navigate(site.URL+"/search?q="+url.QueryEscape(query)),
				chromedp.WaitVisible(`.instant-answer-content .copy-btn`, chromedp.ByQuery),
				chromedp.Evaluate(`(() => { Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: value => {window.__e2eCopied = value; return Promise.resolve();}}}); return document.querySelector('.instant-answer-content .copy-btn').dataset.copy; })()`, &expected),
				chromedp.Click(`.instant-answer-content .copy-btn`, chromedp.ByQuery),
				chromedp.Evaluate(`window.__e2eCopied || ''`, &copied),
			); err != nil {
				t.Fatalf("copy control for %q: %v", query, err)
			}
			if expected == "" || copied != expected {
				t.Errorf("copy control wrote %q, want %q", copied, expected)
			}
		})
	}
	requireNoFailures(t, pf, "instant-answer copy controls")
}

// TestBrowserInstantAnswerControls exercises additional in-page widgets with
// JavaScript enabled while the E2E Docker network blocks all public egress.
func TestBrowserInstantAnswerControls(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)

	var initialColor, changedColor, oldPassword, newPassword, calculatorText string
	var qrImageCount, qrDownloadCount, randomBefore, randomAfter int64
	if err := chromedp.Run(ctx,
		chromedp.Navigate(site.URL+"/search?q=%23ff5733"),
		chromedp.WaitVisible(`.color-result`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('[data-color-value="hex"]').textContent`, &initialColor),
		chromedp.Evaluate(`(() => { const input = document.querySelector('.color-preview'); const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set; setter.call(input, '#00ff00'); input.dispatchEvent(new Event('input', {bubbles:true})); return document.querySelector('[data-color-value="hex"]').textContent; })()`, &changedColor),
		chromedp.Navigate(site.URL+"/search?q=password+16"),
		chromedp.WaitVisible(`.password-result`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.password-value').textContent`, &oldPassword),
		chromedp.Click(`[data-action="regenerate-password"]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.password-value').textContent`, &newPassword),
		chromedp.Navigate(site.URL+"/search?q=qr+offline+test"),
		chromedp.WaitVisible(`.instant-answer-content .qr-code-preview`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll('.instant-answer-content .qr-code-preview').length`, &qrImageCount),
		chromedp.Evaluate(`document.querySelectorAll('.instant-answer-content a[download]').length`, &qrDownloadCount),
		chromedp.Navigate(site.URL+"/search?q=2%2B2"),
		chromedp.WaitVisible(`.instant-answer-content`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.instant-answer-content').innerText`, &calculatorText),
		chromedp.Navigate(site.URL+"/search?q=roll+d20"),
		chromedp.WaitVisible(`.random-result`, chromedp.ByQuery),
		chromedp.Evaluate(`parseInt(document.querySelector('.random-value').textContent, 10)`, &randomBefore),
		chromedp.Click(`[data-action="roll-again"]`, chromedp.ByQuery),
		chromedp.Evaluate(`parseInt(document.querySelector('.random-value').textContent, 10)`, &randomAfter),
	); err != nil {
		t.Fatalf("chromedp run: %v", err)
	}
	if initialColor != "#FF5733" || changedColor != "#00FF00" {
		t.Errorf("color picker values = %q then %q, want #FF5733 then #00FF00", initialColor, changedColor)
	}
	if oldPassword == "" || newPassword == "" || oldPassword == newPassword {
		t.Errorf("password regenerate did not produce a new value: before=%q after=%q", oldPassword, newPassword)
	}
	if qrImageCount != 1 || qrDownloadCount < 2 {
		t.Errorf("QR output has %d preview images and %d download links, want one image and at least two downloads", qrImageCount, qrDownloadCount)
	}
	if !strings.Contains(calculatorText, "4") {
		t.Errorf("calculator answer does not show 4: %q", calculatorText)
	}
	if randomBefore < 1 || randomBefore > 20 || randomAfter < 1 || randomAfter > 20 {
		t.Errorf("d20 roll values = %d and %d, want values in [1,20]", randomBefore, randomAfter)
	}
	requireNoFailures(t, pf, "instant-answer calculator, color, password, random, and QR controls")
}

func TestBrowserSearchHistoryOptOutClearsStoredHistory(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	pf := watchForFailures(ctx)
	var stored string
	if err := chromedp.Run(ctx,
		network.SetCookie("search_pref_save_history", "0").WithURL(site.URL),
		chromedp.Navigate(site.URL+"/server/preferences"),
		chromedp.Evaluate(`localStorage.setItem('search_history', '[{"query":"must be removed","category":"general"}]')`, nil),
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(`localStorage.getItem('search_history') || ''`, &stored),
	); err != nil {
		t.Fatalf("load homepage with history disabled: %v", err)
	}
	if stored != "" {
		t.Fatalf("stored history after opt-out = %q, want empty", stored)
	}
	requireNoFailures(t, pf, "history opt-out clears stored queries")
}
