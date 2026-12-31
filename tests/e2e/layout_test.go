//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

func registeredLayoutPaths() []string {
	return []string{
		"/",
		"/search?q=core+search+fixture+layout+contract",
		"/direct/qr/hello",
		"/direct/word/the%20quick%20brown%20fox",
		"/alerts/new?q=layout+contract",
		"/alerts/created",
		"/alerts/manage/layout-contract-token",
		"/server/about",
		"/server/privacy",
		"/server/contact",
		"/server/help",
		"/server/help/mcp",
		"/server/terms",
		"/server/dpo",
		"/server/healthz",
		"/server/security",
		"/server/security/policy",
		"/server/security/thanks",
		"/server/security/report/layout-contract?token=invalid",
		"/server/preferences",
		"/server/preferences/tools",
		"/server/preferences/sync",
		"/server/preferences/tokens",
		"/server/docs/swagger",
		"/server/docs/graphql",
		"/__layout_not_found__",
		"/debug/error500",
	}
}

func registeredLayoutExpectedStatus(path string) int {
	switch path {
	case "/debug/error500":
		return 500
	case "/__layout_not_found__", "/alerts/manage/layout-contract-token", "/server/security/report/layout-contract?token=invalid":
		return 404
	default:
		return 200
	}
}

func layoutHeaders(path string) network.Headers {
	if path == "/debug/error500" {
		return network.Headers{"Authorization": "Bearer " + e2eOperatorToken}
	}
	return network.Headers{}
}

func TestBrowserLayoutContract(t *testing.T) {
	site := newCoreSearchTestSite(t)
	ctx := newBrowserContextWithTimeout(t, 2*time.Hour)
	failures := watchForFailures(ctx)
	var warningMu sync.Mutex
	var consoleWarnings []string
	chromedp.ListenTarget(ctx, func(event interface{}) {
		called, ok := event.(*runtime.EventConsoleAPICalled)
		if !ok || called.Type != runtime.APITypeWarning {
			return
		}
		parts := make([]string, 0, len(called.Args))
		for _, argument := range called.Args {
			if argument.Value != nil {
				parts = append(parts, fmt.Sprint(argument.Value))
			} else if argument.Description != "" {
				parts = append(parts, argument.Description)
			}
		}
		warningMu.Lock()
		consoleWarnings = append(consoleWarnings, strings.Join(parts, " "))
		warningMu.Unlock()
	})
	viewports := [][2]int{{320, 640}, {375, 812}, {390, 844}, {639, 800}, {640, 800}, {767, 900}, {768, 1024}, {820, 1180}, {1023, 768}, {1024, 768}, {1279, 800}, {1280, 800}, {1440, 900}, {1920, 1080}}
	paths := registeredLayoutPaths()
	axeSource, err := os.ReadFile("vendor/axe.min.js")
	if err != nil {
		t.Fatalf("read pinned axe-core accessibility engine: %v", err)
	}

	for _, viewport := range viewports {
		for _, path := range paths {
			t.Run(fmt.Sprintf("%dx%d%s", viewport[0], viewport[1], path), func(t *testing.T) {
				if err := chromedp.Run(ctx,
					emulation.SetDeviceMetricsOverride(int64(viewport[0]), int64(viewport[1]), 1, false),
					network.SetExtraHTTPHeaders(layoutHeaders(path)),
					chromedp.Navigate(site.URL+path),
					chromedp.Evaluate(`document.activeElement.blur()`, nil),
				); err != nil {
					t.Fatalf("load %s: %v", path, err)
				}
				if path == "/server/docs/graphql" {
					var ready bool
					if err := chromedp.Run(ctx, chromedp.Poll(`window.__graphqlExplorerReady === true`, &ready, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(15*time.Second))); err != nil {
						t.Fatalf("wait for GraphiQL editor readiness: %v", err)
					}
				}
				var result struct {
					Width       int      `json:"width"`
					InnerWidth  int      `json:"innerWidth"`
					BodyWidth   int      `json:"bodyWidth"`
					BodyScroll  int      `json:"bodyScroll"`
					BodyAfter   string   `json:"bodyAfter"`
					WideContent []string `json:"wideContent"`
					BadElements []string `json:"badElements"`
					BadFields   []string `json:"badFields"`
					EmptySelect []string `json:"emptySelect"`
				}
				if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => {
					document.documentElement.style.setProperty('overflow-x', 'visible', 'important');
					document.body.style.setProperty('overflow-x', 'visible', 'important');
					const visible = element => {
						const style = getComputedStyle(element);
						return !element.matches('.skip-link:not(:focus)') && !element.closest('[aria-hidden="true"],[inert],.monaco-aria-container,.monaco-alert,.monaco-status') && style.display !== 'none' && style.visibility !== 'hidden' && style.opacity !== '0' && element.getClientRects().length > 0;
					};
					return {
						width: document.documentElement.scrollWidth,
						innerWidth: window.innerWidth,
						bodyWidth: Math.round(document.body.getBoundingClientRect().width),
						bodyScroll: document.body.scrollWidth,
						bodyAfter: getComputedStyle(document.body, '::after').content,
						wideContent: Array.from(document.body.querySelectorAll('*')).filter(e => e.scrollWidth > e.clientWidth + 1).map(e => {
							const r = e.getBoundingClientRect();
							return e.tagName.toLowerCase() + '.' + (e.getAttribute('class') || '') + '@' + Math.round(r.left) + ':' + Math.round(r.right) + ' scroll=' + e.scrollWidth + '/' + e.clientWidth;
						}).slice(0, 12),
						badElements: Array.from(document.body.querySelectorAll('*')).filter(visible).filter(element => {
							const wrapper = element.closest('.table-wrapper');
							if (wrapper && getComputedStyle(wrapper).overflowX === 'auto') return false;
						const codeBlock = element.closest('.code-block');
						if (codeBlock && getComputedStyle(codeBlock).overflowX === 'auto') return false;
							const rect = element.getBoundingClientRect();
							return rect.left < -1 || rect.right > window.innerWidth + 1;
						}).map(element => {
							const rect = element.getBoundingClientRect();
							const classes = typeof element.className === 'string' ? '.' + element.className.trim().split(/\s+/).filter(Boolean).join('.') : '';
							return element.tagName.toLowerCase() + (element.id ? '#' + element.id : '') + classes + '@' + Math.round(rect.left) + ':' + Math.round(rect.right) + ' aria-hidden=' + element.getAttribute('aria-hidden');
						}).slice(0, 12),
					badFields: Array.from(document.querySelectorAll('input:not([type="hidden"]),select,textarea')).filter(element => element.getAttribute('aria-hidden') !== 'true' && !element.labels?.length && !element.getAttribute('aria-label')).map(element => element.id || element.outerHTML.slice(0, 80)),
						emptySelect: Array.from(document.querySelectorAll('select')).filter(element => !element.options.length).map(element => element.id || 'unnamed select')
					};
				})()`, &result)); err != nil {
					t.Fatalf("inspect layout: %v", err)
				}
				if result.Width > result.InnerWidth {
					t.Errorf("document overflows horizontally: scrollWidth=%d innerWidth=%d bodyWidth=%d bodyScroll=%d bodyAfter=%q elements=%v wideContent=%v", result.Width, result.InnerWidth, result.BodyWidth, result.BodyScroll, result.BodyAfter, result.BadElements, result.WideContent)
				}
				if len(result.BadElements) != 0 {
					t.Errorf("elements extend beyond viewport: %v", result.BadElements)
				}
				if len(result.BadFields) != 0 {
					t.Errorf("form controls have no label: %v", result.BadFields)
				}
				if len(result.EmptySelect) != 0 {
					t.Errorf("selects have no options: %v", result.EmptySelect)
				}
			})
		}
	}

	for _, textZoom := range []bool{false, true} {
		for _, viewport := range [][2]int{{320, 640}, {768, 1024}, {1280, 800}} {
			for _, theme := range []string{"dark", "light", "auto"} {
				for _, language := range []string{"en", "ar"} {
					for _, path := range paths {
						if textZoom && viewport[0] != 320 {
							continue
						}
						zoomLabel := ""
						if textZoom {
							zoomLabel = "-text-zoom-200"
						}
						t.Run(fmt.Sprintf("%dx%d-%s-%s%s%s", viewport[0], viewport[1], theme, language, zoomLabel, path), func(t *testing.T) {
							if err := chromedp.Run(ctx,
								emulation.SetDeviceMetricsOverride(int64(viewport[0]), int64(viewport[1]), 1, false),
								network.SetCookie("theme", theme).WithURL(site.URL),
								network.SetCookie("lang", language).WithURL(site.URL),
								network.SetExtraHTTPHeaders(layoutHeaders(path)),
							); err != nil {
								t.Fatalf("set viewport and theme: %v", err)
							}
							url := site.URL + path
							if language == "ar" {
								separator := "?"
								if strings.Contains(url, "?") {
									separator = "&"
								}
								url += separator + "lang=ar"
							}
							var result struct {
								Width       int      `json:"width"`
								InnerWidth  int      `json:"innerWidth"`
								Direction   string   `json:"direction"`
								Theme       string   `json:"theme"`
								Overflow    []string `json:"overflow"`
								RawText     []string `json:"rawText"`
								SmallHit    []string `json:"smallHit"`
								Overlaps    []string `json:"overlaps"`
								BadParts    []string `json:"badParts"`
								BadGaps     []string `json:"badGaps"`
								WideBoxes   []string `json:"wideBoxes"`
								LayoutShift float64  `json:"layoutShift"`
							}
							if err := chromedp.Run(ctx,
								chromedp.Navigate(url),
								chromedp.Evaluate(`document.activeElement.blur()`, nil),
							); err != nil {
								t.Fatalf("load layout variant: %v", err)
							}
							if textZoom {
								if err := chromedp.Run(ctx, chromedp.Evaluate(`document.documentElement.style.fontSize = '200%'`, nil)); err != nil {
									t.Fatalf("set 200%% text zoom: %v", err)
								}
							}
							if err := chromedp.Run(ctx, chromedp.Evaluate(`(() => {
								const visible = e => { const r = e.getBoundingClientRect(); const s = getComputedStyle(e); return !e.matches('.skip-link:not(:focus),.swagger-ui__skip-link:not(:focus)') && !e.closest('details:not([open])') && !e.closest('[aria-hidden="true"],[inert],.monaco-aria-container,.monaco-alert,.monaco-status') && r.width > 0 && r.height > 0 && s.display !== 'none' && s.visibility !== 'hidden' && s.opacity !== '0' };
							const describe = e => e.tagName.toLowerCase() + (e.id ? '#' + e.id : '') + (typeof e.className === 'string' && e.className.trim() ? '.' + e.className.trim().split(/\s+/).join('.') : '') + (e instanceof HTMLAnchorElement ? '[' + e.getAttribute('href') + '|' + e.textContent.trim().slice(0, 48) + ']' : '');
								const visibleElements = Array.from(document.body.querySelectorAll('*')).filter(visible);
							const rawPattern = /^(accessibility|admin|alerts|common|contact|direct|errors|health|help|home|mcp|nav|preferences|privacy|search|security|terms|widgets)\.[a-z0-9_]+(?:\.[a-z0-9_]+)*$/;
							const rawText = visibleElements.flatMap(e => Array.from(e.childNodes).filter(n => n.nodeType === Node.TEXT_NODE && (rawPattern.test(n.textContent.trim()) || /\b(?:undefined|null|NaN)\b|\[object Object\]|{{|TODO/.test(n.textContent))).map(n => { const match = n.textContent.match(/\b(?:undefined|null|NaN)\b|\[object Object\]|{{|TODO/); return describe(e) + ':match=' + (match ? match[0] : 'translation-key') + ':' + n.textContent.trim().slice(0, 300); })).slice(0, 12);
							const controls = Array.from(document.querySelectorAll('a,button,input,select,textarea,summary,label.check,label.toggle,label.widget-toggle,[role="button"],[role="switch"],[role="radio"],[role="tab"]')).filter(e => !e.matches('.nav-checkbox,.check-box,input[type="radio"].visually-hidden') && !(e.matches('input[type="checkbox"]') && e.closest('label.check,label.toggle,label.widget-toggle')));
							const radioLabels = Array.from(document.querySelectorAll('input[type="radio"].visually-hidden')).map(input => input.labels?.[0]).filter(Boolean);
							const smallHit = Array.from(new Set([...controls, ...radioLabels])).filter(visible).filter(e => {
								const r = e.getBoundingClientRect();
								const required = innerWidth < 768 || e.matches('[role="switch"],[role="radio"],[role="tab"]') ? 44 : 24;
								return Math.min(r.width, r.height) < required;
							}).map(e => describe(e) + ':' + Math.round(e.getBoundingClientRect().width) + 'x' + Math.round(e.getBoundingClientRect().height) + ':' + e.outerHTML.slice(0, 120)).slice(0, 12);
								const boxes = visibleElements.filter(e => !e.closest('.monaco-editor') && e.matches('a,button,input,select,textarea,[role],h1,h2,h3,h4,p,li,td,th,label,legend'));
								const overlaps = [];
								for (let i = 0; i < boxes.length && overlaps.length < 12; i++) for (let j = i + 1; j < boxes.length && overlaps.length < 12; j++) {
									const a = boxes[i], b = boxes[j];
									if (a.contains(b) || b.contains(a) || a.closest('dialog[open],.nav-panel,.toast-container,[popover]:popover-open') || b.closest('dialog[open],.nav-panel,.toast-container,[popover]:popover-open')) continue;
									const x = a.getBoundingClientRect(), y = b.getBoundingClientRect();
									if (Math.min(x.right, y.right) - Math.max(x.left, y.left) > 1 && Math.min(x.bottom, y.bottom) - Math.max(x.top, y.top) > 1) overlaps.push(describe(a) + '@' + Math.round(x.left) + ',' + Math.round(x.top) + ':' + Math.round(x.right) + ',' + Math.round(x.bottom) + ':' + a.textContent.trim().slice(0, 40) + ':' + getComputedStyle(a).position + '/' + getComputedStyle(a).display + '/' + a.parentElement.tagName + '.' + a.parentElement.className + '@' + Math.round(a.parentElement.getBoundingClientRect().top) + ':' + Math.round(a.parentElement.getBoundingClientRect().bottom) + '/open=' + a.parentElement.open + ' <> ' + describe(b) + '@' + Math.round(y.left) + ',' + Math.round(y.top) + ':' + Math.round(y.right) + ',' + Math.round(y.bottom) + ':' + b.textContent.trim().slice(0, 40) + ':' + getComputedStyle(b).position + '/' + getComputedStyle(b).display + '/' + b.parentElement.tagName + '.' + b.parentElement.className + '@' + Math.round(b.parentElement.getBoundingClientRect().top) + ':' + Math.round(b.parentElement.getBoundingClientRect().bottom) + '/open=' + b.parentElement.open);
								}
								const badParts = Array.from(document.querySelectorAll('.toggle-track,.tile,.segmented-option')).filter(e => visible(e) && !e.closest('.graphiql-container') && (() => { const r = e.getBoundingClientRect(); const c = e.parentElement?.getBoundingClientRect(); return !c || r.width === 0 || r.height === 0 || r.left < c.left - 1 || r.right > c.right + 1 || r.top < c.top - 1 || r.bottom > c.bottom + 1 })()).map(describe).slice(0, 12);
							const badGaps = [];
							const separatedBy = (a, b) => { const x = a.getBoundingClientRect(), y = b.getBoundingClientRect(); if (x.bottom <= y.top) return y.top - x.bottom; if (y.bottom <= x.top) return x.top - y.bottom; if (x.right <= y.left) return y.left - x.right; if (y.right <= x.left) return x.left - y.right; return 0; };
							for (const selector of ['.section-card','section:not(.section-card)']) {
								const groups = new Map();
								for (const element of document.querySelectorAll(selector)) if (visible(element)) { const group = groups.get(element.parentElement) || []; group.push(element); groups.set(element.parentElement, group); }
								for (const siblings of groups.values()) for (let i = 1; i < siblings.length; i++) if (separatedBy(siblings[i - 1], siblings[i]) < 24) badGaps.push(describe(siblings[i - 1]) + ' -> ' + describe(siblings[i]));
							}
							const formGroups = Array.from(document.querySelectorAll('.form-group')).filter(visible);
							for (let i = 1; i < formGroups.length; i++) if (formGroups[i - 1].parentElement === formGroups[i].parentElement && separatedBy(formGroups[i - 1], formGroups[i]) < 16) badGaps.push(describe(formGroups[i - 1]) + ' -> ' + describe(formGroups[i]));
							for (const row of document.querySelectorAll('.form-actions,.actions,.btn-row,.button-row,.search-actions,.preferences-actions,.error-actions,.owner-token-actions,.modal-actions')) {
								const next = row.nextElementSibling;
								if (visible(row) && next && visible(next) && next.getBoundingClientRect().top >= row.getBoundingClientRect().bottom && separatedBy(row, next) < 24) badGaps.push(describe(row) + ' -> ' + describe(next));
							}
								const layoutShift = performance.getEntriesByType('layout-shift').filter(e => !e.hadRecentInput).reduce((sum, e) => sum + e.value, 0);
								const wideBoxes = Array.from(document.querySelectorAll('body,main,.container,.container-lg,.section-card,.table-wrapper,#advanced-search-fallback,#advanced-search-fallback > form,.widget-grid,#homepage-section-widgets,#homepage-section-title-widgets,#graphiql,.graphiql-container,.graphiql-session,.graphiql-editor-column,.graphiql-response-column')).map(e => {
									const r = e.getBoundingClientRect();
									const style = getComputedStyle(e);
									return describe(e) + '@' + Math.round(r.left) + ':' + Math.round(r.right) + ' scroll=' + e.scrollWidth + '/' + e.clientWidth + ' width=' + style.width + ' box=' + style.boxSizing + ' pad=' + style.paddingInline + ' overflow=' + style.overflowInline;
								});
								const overflow = visibleElements.filter(e => {
									const r = e.getBoundingClientRect();
									if (!(r.left < -1 || r.right > innerWidth + 1)) return false;
									const wrapper = e.closest('.table-wrapper');
									return !(wrapper && getComputedStyle(wrapper).overflowX === 'auto');
								}).map(e => { const r = e.getBoundingClientRect(); return describe(e) + '@' + Math.round(r.left) + ':' + Math.round(r.right); }).slice(0, 40);
								return {width: document.documentElement.scrollWidth, innerWidth, direction: document.documentElement.dir, theme: document.documentElement.dataset.themeMode,
									overflow, rawText, smallHit, overlaps, badParts, badGaps: badGaps.slice(0, 12), wideBoxes, layoutShift};
								})()`, &result)); err != nil {
								t.Fatalf("load layout variant: %v", err)
							}
							if path == "/server/docs/graphql" {
								var ready bool
								if err := chromedp.Run(ctx, chromedp.Poll(`window.__graphqlExplorerReady === true`, &ready, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(15*time.Second))); err != nil {
									t.Fatalf("wait for GraphiQL editor readiness: %v", err)
								}
							}
							if err := chromedp.Run(ctx, chromedp.Evaluate(string(axeSource)+";true", nil)); err != nil {
								t.Fatalf("inject pinned axe-core: %v", err)
							}
							if err := chromedp.Run(ctx, chromedp.Evaluate(`axe.run(document, {runOnly: {type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa']}}).then(result => { window.__axeViolations = result.violations.map(violation => violation.id + ': ' + violation.nodes.map(node => node.target.join(' ') + ' ' + (node.any || []).map(check => check.data && check.data.fgColor ? 'fg=' + check.data.fgColor + ' bg=' + check.data.bgColor + ' ratio=' + check.data.contrastRatio : '').filter(Boolean).join(' ')).join(', ')); })`, nil)); err != nil {
								t.Fatalf("run axe-core accessibility checks: %v", err)
							}
							var axeReady bool
							if err := chromedp.Run(ctx, chromedp.Poll(`window.__axeViolations !== undefined`, &axeReady, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(15*time.Second))); err != nil {
								t.Fatalf("wait for axe-core accessibility checks: %v", err)
							}
							var axeViolations []string
							if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__axeViolations`, &axeViolations)); err != nil {
								t.Fatalf("read axe-core accessibility violations: %v", err)
							}
							if len(axeViolations) > 0 {
								t.Errorf("WCAG 2.1 AA violations: %s", strings.Join(axeViolations, "; "))
							}
							if len(result.RawText) > 0 || len(result.SmallHit) > 0 || len(result.Overlaps) > 0 || len(result.BadParts) > 0 || len(result.BadGaps) > 0 || result.LayoutShift >= 0.1 {
								t.Errorf("visual/accessibility criteria failed: raw text=%v small hit areas=%v overlaps=%v malformed parts=%v spacing=%v CLS=%.3f", result.RawText, result.SmallHit, result.Overlaps, result.BadParts, result.BadGaps, result.LayoutShift)
							}
							wantDirection := "ltr"
							if language == "ar" {
								wantDirection = "rtl"
							}
							if result.Width > result.InnerWidth || result.Direction != wantDirection || result.Theme != theme {
								t.Errorf("layout variant failed: width=%d innerWidth=%d direction=%q theme=%q overflowing elements=%v boxes=%v", result.Width, result.InnerWidth, result.Direction, result.Theme, result.Overflow, result.WideBoxes)
							}
						})
					}
				}
			}
		}
	}

	var navigationState struct {
		Links    int  `json:"links"`
		Checkbox bool `json:"checkbox"`
		Panel    bool `json:"panel"`
		Overlay  bool `json:"overlay"`
	}
	if err := chromedp.Run(ctx,
		emulation.SetDeviceMetricsOverride(390, 844, 1, false),
		chromedp.Navigate(site.URL+"/"),
		chromedp.Evaluate(`(() => ({
			links: document.querySelectorAll('#navigation a').length,
			checkbox: !!document.querySelector('#nav-toggle'),
			panel: !!document.querySelector('#nav-panel'),
			overlay: !!document.querySelector('.nav-overlay')
		}))()`, &navigationState),
	); err != nil {
		t.Fatalf("inspect Home-only mobile navigation: %v", err)
	}
	if navigationState.Links != 0 || navigationState.Checkbox || navigationState.Panel || navigationState.Overlay {
		t.Errorf("Home-only navigation must remain empty on the homepage without a drawer: %+v", navigationState)
	}
	consoleErrors, _ := failures.snapshot()
	warningMu.Lock()
	warnings := append([]string(nil), consoleWarnings...)
	warningMu.Unlock()
	if len(consoleErrors) > 0 || len(warnings) > 0 {
		t.Errorf("browser console reported errors=%v warnings=%v", consoleErrors, warnings)
	}
}

func TestBrowserComponentGalleryDeclaredSizes(t *testing.T) {
	site := newTestSite(t)
	ctx := newBrowserContext(t)
	for _, viewport := range [][2]int{{320, 640}, {1280, 800}} {
		t.Run(fmt.Sprintf("%dx%d", viewport[0], viewport[1]), func(t *testing.T) {
			var sizes []struct {
				Selector  string  `json:"selector"`
				Dimension string  `json:"dimension"`
				Value     float64 `json:"value"`
			}
			if err := chromedp.Run(ctx,
				emulation.SetDeviceMetricsOverride(int64(viewport[0]), int64(viewport[1]), 1, false),
				network.SetExtraHTTPHeaders(network.Headers{"Authorization": "Bearer " + e2eOperatorToken}),
				chromedp.Navigate(site.URL+"/debug/components"),
				chromedp.WaitVisible(`.component-gallery__variant`, chromedp.ByQuery),
				chromedp.Evaluate(`(() => {
					const root = '.component-gallery__variant ';
					const measure = (selector, dimension, property) => { const element = document.querySelector(root + selector); const style = element && getComputedStyle(element); return {selector, dimension, value: style ? parseFloat(style[property]) || 0 : 0}; };
					return [
						measure('.btn-sm','minHeight','minHeight'), measure('.btn-primary:not(.btn-sm):not(.btn-lg):not(.btn-xl)','minHeight','minHeight'), measure('.btn-lg','minHeight','minHeight'), measure('.btn-xl','minHeight','minHeight'),
						measure('.input-sm','minBlockSize','minBlockSize'), measure('.input:not(.input-sm):not(.input-lg)','minBlockSize','minBlockSize'), measure('.input-lg','minBlockSize','minBlockSize'),
						measure('.tile-sm','minBlockSize','minBlockSize'), measure('.tile:not(.tile-sm):not(.tile-lg):not(.tile-xl)','minBlockSize','minBlockSize'), measure('.tile-lg','minBlockSize','minBlockSize'), measure('.tile-xl','minBlockSize','minBlockSize'),
						measure('.toggle-sm .toggle-track','blockSize','blockSize'), measure('.toggle .toggle-track','inlineSize','inlineSize'), measure('.toggle-lg .toggle-track','blockSize','blockSize'),
						measure('.badge-sm','fontSize','fontSize'), measure('.badge:not(.badge-sm):not(.badge-lg)','fontSize','fontSize'), measure('.badge-lg','fontSize','fontSize'),
						measure('.icon-sm','inlineSize','inlineSize'), measure('.icon:not(.icon-sm):not(.icon-lg):not(.icon-xl)','inlineSize','inlineSize'), measure('.icon-lg','inlineSize','inlineSize'), measure('.icon-xl','inlineSize','inlineSize')
					];
				})()`, &sizes),
			); err != nil {
				t.Fatalf("inspect operator component gallery sizes: %v", err)
			}
			small := 32.0
			if viewport[0] < 768 {
				small = 44
			}
			badgeDefault := 12.0
			if viewport[0] >= 768 {
				badgeDefault = 14
			}
			want := map[string]float64{
				".btn-sm|minHeight": small, ".btn-primary:not(.btn-sm):not(.btn-lg):not(.btn-xl)|minHeight": 44, ".btn-lg|minHeight": 52, ".btn-xl|minHeight": 60,
				".input-sm|minBlockSize": small, ".input:not(.input-sm):not(.input-lg)|minBlockSize": 44, ".input-lg|minBlockSize": 52,
				".tile-sm|minBlockSize": small, ".tile:not(.tile-sm):not(.tile-lg):not(.tile-xl)|minBlockSize": 44, ".tile-lg|minBlockSize": 52, ".tile-xl|minBlockSize": 60,
				".toggle-sm .toggle-track|blockSize": 24, ".toggle .toggle-track|inlineSize": 40, ".toggle-lg .toggle-track|blockSize": 39,
				".badge-sm|fontSize": 12, ".badge:not(.badge-sm):not(.badge-lg)|fontSize": badgeDefault, ".badge-lg|fontSize": 16,
				".icon-sm|inlineSize": 16, ".icon:not(.icon-sm):not(.icon-lg):not(.icon-xl)|inlineSize": 20, ".icon-lg|inlineSize": 24, ".icon-xl|inlineSize": 32,
			}
			for _, size := range sizes {
				key := size.Selector + "|" + size.Dimension
				if expected, ok := want[key]; !ok || size.Value != expected {
					t.Errorf("component %s %s is %.0fpx, want %.0fpx", size.Selector, size.Dimension, size.Value, expected)
				}
				delete(want, key)
			}
			for key := range want {
				t.Errorf("component gallery did not render size sample %s", key)
			}
		})
	}
}
