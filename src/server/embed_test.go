package server

import (
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
)

func TestFormatSearchDate(t *testing.T) {
	if got := formatSearchDate(time.Time{}); got != "" {
		t.Fatalf("formatSearchDate(zero) = %q, want empty string", got)
	}

	value := time.Date(2026, time.April, 23, 22, 4, 44, 0, time.UTC)
	if got := formatSearchDate(value); got != "2026-04-23" {
		t.Fatalf("formatSearchDate() = %q, want 2026-04-23", got)
	}
}

func TestPrefixPagePath(t *testing.T) {
	tests := []struct {
		name     string
		basePath string
		value    string
		want     string
	}{
		{name: "no prefix", value: "/search?q=go", want: "/search?q=go"},
		{name: "root prefix", basePath: "/", value: "/search", want: "/search"},
		{name: "configured prefix", basePath: "/scourli-app/", value: "/search?q=go#results", want: "/scourli-app/search?q=go#results"},
		{name: "external URL", basePath: "/scourli-app", value: "https://example.com/search", want: "https://example.com/search"},
		{name: "protocol-relative URL", basePath: "/scourli-app", value: "//example.com/search", want: "//example.com/search"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := prefixPagePath(test.basePath, test.value); got != test.want {
				t.Errorf("prefixPagePath(%q, %q) = %q, want %q", test.basePath, test.value, got, test.want)
			}
		})
	}
}

func TestFormatSearchFileSize(t *testing.T) {
	for _, test := range []struct {
		size int64
		want string
	}{
		{size: 0, want: ""},
		{size: 512, want: "512 bytes"},
		{size: 1536, want: "1.5 kilobytes"},
	} {
		if got := formatSearchFileSize(test.size); got != test.want {
			t.Errorf("formatSearchFileSize(%d) = %q, want %q", test.size, got, test.want)
		}
	}
}

func TestMarkdownToHTMLSanitizesRenderedContent(t *testing.T) {
	got := string(markdownToHTML("<script>alert(1)</script><style>body{display:none}</style>\n\n[unsafe](javascript:alert(1))\n\n[Search](https://example.com)\n\n| A | B |\n| --- | --- |\n| one | two |\n\n- first\n- second\n\n```go\nfmt.Println(\"safe\")\n```"))
	for _, forbidden := range []string{"<script", "<style", `href="javascript:`, "onclick"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("markdown output contains %q: %s", forbidden, got)
		}
	}
	if !strings.Contains(got, `<a href="https://example.com" rel="noopener noreferrer nofollow ugc">Search</a>`) {
		t.Fatalf("safe external link missing required attributes: %s", got)
	}
	for _, allowed := range []string{"<table>", "<ul>", `<code class="language-go">`, "fmt.Println"} {
		if !strings.Contains(got, allowed) {
			t.Errorf("allowed Markdown output is missing %q: %s", allowed, got)
		}
	}
}

func TestOperatorContentHeadingsStayBelowCardHeading(t *testing.T) {
	got := string(sanitizeOperatorHTMLWithHeadingFloor("<h1>Page title</h1><h2>Section</h2><h4>Subsection</h4>", false, operatorContentHeadingFloor("about")))
	for _, want := range []string{"<h3>Page title</h3>", "<h4>Section</h4>", "<h5>Subsection</h5>"} {
		if !strings.Contains(got, want) {
			t.Errorf("operator content heading output %q missing %q", got, want)
		}
	}
	if strings.Contains(got, "<h1>") || strings.Contains(got, "<h2>") {
		t.Errorf("operator content retained a page or card heading: %s", got)
	}
}

func TestOperatorContentHeadingsRelevelFromShallowestWithoutSkipping(t *testing.T) {
	got := string(sanitizeOperatorHTMLWithHeadingFloor("<h2>First</h2><h5>Deep</h5><h6>Deeper</h6>", false, operatorContentHeadingFloor("privacy")))
	for _, want := range []string{"<h3>First</h3>", "<h4>Deep</h4>", "<h5>Deeper</h5>"} {
		if !strings.Contains(got, want) {
			t.Errorf("operator content heading output %q missing %q", got, want)
		}
	}
}

func TestOperatorHTMLResolvesAndSanitizesPrivacyExtension(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Branding.Content = map[string]config.BrandingPageContent{
		"privacy": {Format: "html", Body: "<p>{project_name}</p><script>alert(1)</script>"},
	}
	server := &Server{config: cfg}
	request := httptest.NewRequest("GET", "/api/v1/server/privacy", nil)
	got := string(server.operatorHTML(request, "privacy"))
	if strings.Contains(got, "<script") || !strings.Contains(got, "<p>scourli</p>") {
		t.Fatalf("operatorHTML() = %q, want sanitized resolved privacy extension", got)
	}
}

func TestOperatorContentLinksStayOnOverlayOrigin(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Branding.Content = map[string]config.BrandingPageContent{
		"about":  {Format: "html", Body: `<p><a href="https://search.example.test/policy">Clearnet policy</a> <a href="http://siteexample.onion/about">Onion page</a> <a href="/privacy">Relative page</a></p>`},
		"footer": {Format: "html", Body: `<p><a href="https://search.example.test/policy">Clearnet policy</a> <a href="http://siteexample.onion/footer">Onion footer</a> <a href="/privacy">Relative page</a></p>`},
	}
	request := httptest.NewRequest("GET", "http://siteexample.onion/about", nil)
	request.Host = "siteexample.onion"
	request = httputil.WithOverlayURLContext(request, "siteexample.onion", "", false)
	server := &Server{config: cfg}
	got := string(server.operatorHTML(request, "about"))
	if strings.Contains(got, `href="https://search.example.test/policy"`) || strings.Contains(got, `<a>Clearnet policy</a>`) {
		t.Fatalf("overlay response retained a clearnet link: %s", got)
	}
	for _, expected := range []string{`Clearnet policy`, `href="http://siteexample.onion/about"`, `href="/privacy"`} {
		if !strings.Contains(got, expected) {
			t.Errorf("overlay response %q is missing %q", got, expected)
		}
	}
	footer := string(server.operatorHTML(request, "footer"))
	for _, expected := range []string{`Clearnet policy`, `href="http://siteexample.onion/footer"`, `href="/privacy"`} {
		if !strings.Contains(footer, expected) {
			t.Errorf("overlay footer %q is missing %q", footer, expected)
		}
	}
	if strings.Contains(footer, `href="https://search.example.test/policy"`) {
		t.Fatalf("overlay footer retained a clearnet link: %s", footer)
	}
}

func TestNewPageDataCarriesOverlayOrigin(t *testing.T) {
	request := httptest.NewRequest("GET", "http://siteexample.b32.i2p/", nil)
	request.Host = "siteexample.b32.i2p"
	request = httputil.WithOverlayURLContext(request, "", "siteexample.b32.i2p", true)
	server := &Server{config: config.DefaultServerConfig()}
	page := server.newPageData(httptest.NewRecorder(), request, "", "home")
	if page.OverlayURL.Kind != "i2p" || page.OverlayURL.Host != "siteexample.b32.i2p" {
		t.Fatalf("newPageData() overlay = %+v, want I2P request origin", page.OverlayURL)
	}
}

func TestStrictOperatorFooterBlocksHTTPAndDataURLs(t *testing.T) {
	got := string(sanitizeOperatorHTML(`<p><a href="http://example.test">HTTP</a><a href="https://example.test">HTTPS</a><img src="data:image/png;base64,AAAA" alt="data"><img src="/static/logo.png" alt="local"></p>`, true))
	if strings.Contains(got, `href="http://example.test"`) || strings.Contains(got, `src="data:`) {
		t.Fatalf("strict footer retained a disallowed URL: %s", got)
	}
	if !strings.Contains(got, `href="https://example.test"`) || !strings.Contains(got, `src="/static/logo.png"`) {
		t.Fatalf("strict footer removed an allowed HTTPS or relative URL: %s", got)
	}
}

func TestCookieConsentBannerIsAlwaysPresentInPageData(t *testing.T) {
	configuration := config.DefaultServerConfig()
	configuration.Privacy.Consent.PolicyText = "Custom policy"
	configuration.Privacy.Consent.PolicyURL = "/custom-policy"
	configuration.Privacy.Consent.ButtonsDecline = "No thanks"
	configuration.Privacy.Consent.ButtonsAccept = "Continue"
	page := NewPageData(configuration, "Scourli", "index")
	if page.CookieConsent == nil || !page.CookieConsent.Enabled {
		t.Fatal("cookie consent must always be enabled")
	}
	if page.CookieConsent.PolicyText != "Custom policy" || page.CookieConsent.PolicyURL != "/custom-policy" || page.CookieConsent.DeclineText != "No thanks" || page.CookieConsent.AcceptText != "Continue" {
		t.Fatalf("cookie consent settings were not copied to page data: %+v", page.CookieConsent)
	}
}

// TestGetStringField covers valid field, missing field, and non-string field.
func TestGetStringField(t *testing.T) {
	type sampleStruct struct {
		Name  string
		Count int
	}
	v := reflect.ValueOf(sampleStruct{Name: "  test  ", Count: 42})
	tests := []struct {
		field string
		want  string
	}{
		{"Name", "test"},
		{"Count", ""},
		{"Missing", ""},
	}
	for _, tt := range tests {
		t.Run(tt.field, func(t *testing.T) {
			got := getStringField(v, tt.field)
			if got != tt.want {
				t.Errorf("getStringField(v, %q) = %q, want %q", tt.field, got, tt.want)
			}
		})
	}
}
