package engine

import (
	"context"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
)

// Pre-compiled regexes for Yandex HTML parsing.
//
// Strategy: locate title anchors by the stable class fragment "OrganicTitle-Link"
// (Yandex's 2024+ "Organic" result markup, replacing the older
// "organic__title-link" BEM naming), then search ahead in the HTML for the
// nearest snippet. Fall back to any <a href="..."> that directly wraps an
// <h2>, since that structural relationship has held across Yandex's class
// renames even when the class names themselves drift.
var (
	// yandexAnchorRe captures the full opening <a> tag and inner content for
	// title anchors. Group 1 = opening tag (used to extract href).
	// Group 2 = inner HTML (stripped to get title text).
	yandexAnchorRe = regexp.MustCompile(`(?s)(<a\b[^>]*\bclass="[^"]*\bOrganicTitle-Link\b[^"]*"[^>]*>)([\s\S]{0,600}?)</a>`)

	// yandexH2Re is a structural fallback: an <a href="..."> directly
	// wrapping an <h2>, regardless of class names.
	yandexH2Re = regexp.MustCompile(`(?s)<a\b[^>]*\bhref="(https?://[^"]{5,400})"[^>]*>[\s\S]{0,80}?<h2[^>]*>([\s\S]{0,300}?)</h2>[\s\S]{0,80}?</a>`)

	// yandexHrefRe extracts href from an opening <a> tag.
	yandexHrefRe = regexp.MustCompile(`\bhref="(https?://[^"]{5,500})"`)

	// yandexSnipRe matches the snippet <span> using several stable class
	// fragments observed across Yandex markup revisions.
	yandexSnipRe = regexp.MustCompile(`(?s)<span[^>]+class="[^"]*(?:OrganicTextContentSpan|organic__text|TextContainer)[^"]*"[^>]*>([\s\S]{0,1000}?)</span>`)

	// yandexTagRe strips HTML tags for plain-text extraction.
	yandexTagRe = regexp.MustCompile(`<[^>]+>`)

	// yandexSpaceRe collapses runs of whitespace left behind after inline
	// tags (e.g. <b>...</b> around matched query terms) are stripped.
	yandexSpaceRe = regexp.MustCompile(`\s+`)
)

// Yandex implements Yandex search engine
type Yandex struct {
	*search.BaseEngine
	client *http.Client
}

// NewYandex creates a new Yandex search engine
func NewYandex() *Yandex {
	config := model.NewEngineConfig("yandex")
	config.DisplayName = "Yandex"
	config.Priority = 70
	config.Categories = []string{"general", "images", "news", "videos"}
	// Yandex blocks Tor exit nodes
	config.SupportsTor = false

	return &Yandex{
		BaseEngine: search.NewBaseEngine(config),
		client: commonhttputil.RetryingClient(&http.Client{
			Timeout:   time.Duration(config.GetTimeout()) * time.Second,
			Transport: SearchEngineTransport(),
		}),
	}
}

// Search performs a Yandex search
func (e *Yandex) Search(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	searchURL := "https://yandex.com/search/"
	params := url.Values{}
	params.Set("text", query.Text)

	switch query.Category {
	case model.CategoryImages:
		searchURL = "https://yandex.com/images/search"
	case model.CategoryNews:
		searchURL = "https://yandex.com/news/search"
	case model.CategoryVideos:
		searchURL = "https://yandex.com/video/search"
	}

	switch query.SafeSearch {
	case 2:
		params.Set("family", "yes")
	case 0:
		params.Set("family", "no")
	}
	if query.Language != "" {
		params.Set("lr", getYandexRegion(query.Language))
	}
	if query.Page > 1 {
		params.Set("p", fmt.Sprintf("%d", query.Page-1))
	}

	req, err := requestid.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s?%s", searchURL, params.Encode()), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("DNT", "1")

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		closeutil.Close(resp.Body)
		return nil, fmt.Errorf("yandex returned status %d", resp.StatusCode)
	}

	body, err := ReadBody(resp)
	if err != nil {
		return nil, err
	}

	bodyStr := string(body)
	if blockErr := detectBlockPage("yandex", bodyStr); blockErr != nil {
		return nil, blockErr
	}

	return e.parseResults(bodyStr, query.Category)
}

// parseResults parses HTML results from Yandex.
func (e *Yandex) parseResults(html string, category model.Category) ([]model.SearchResult, error) {
	// Collect (url, title, matchEnd) for all title anchors.
	type hit struct {
		rawURL   string
		title    string
		matchEnd int
	}

	var hits []hit

	// Primary: class="OrganicTitle-Link" anchors.
	for _, m := range yandexAnchorRe.FindAllStringSubmatchIndex(html, -1) {
		openTag := html[m[2]:m[3]]
		inner := html[m[4]:m[5]]

		hrefM := yandexHrefRe.FindStringSubmatch(openTag)
		if hrefM == nil {
			continue
		}
		rawURL := hrefM[1]
		// Skip Yandex-internal URLs.
		if strings.Contains(rawURL, "yandex.") {
			continue
		}
		title := yandexCleanText(inner)
		if title == "" {
			continue
		}
		hits = append(hits, hit{rawURL: rawURL, title: title, matchEnd: m[1]})
	}

	// Fallback: structural <a href="..."><h2>...</h2></a>.
	if len(hits) == 0 {
		for _, m := range yandexH2Re.FindAllStringSubmatchIndex(html, -1) {
			rawURL := html[m[2]:m[3]]
			block := html[m[4]:m[5]]
			if strings.Contains(rawURL, "yandex.") {
				continue
			}
			title := yandexCleanText(block)
			if title == "" {
				continue
			}
			hits = append(hits, hit{rawURL: rawURL, title: title, matchEnd: m[1]})
		}
	}

	maxResults := e.GetConfig().GetMaxResults()
	results := make([]model.SearchResult, 0, len(hits))

	for i, h := range hits {
		// Search for snippet in HTML between this result and the next.
		snippetEnd := len(html)
		if i+1 < len(hits) {
			snippetEnd = hits[i+1].matchEnd
		}
		if snippetEnd > h.matchEnd+6000 {
			snippetEnd = h.matchEnd + 6000
		}
		block := html[h.matchEnd:snippetEnd]

		content := ""
		if sm := yandexSnipRe.FindStringSubmatch(block); sm != nil {
			content = yandexCleanText(sm[1])
		}

		results = append(results, model.SearchResult{
			Title:    h.title,
			URL:      h.rawURL,
			Content:  content,
			Engine:   e.Name(),
			Category: category,
			Score:    calculateScore(e.GetPriority(), i, 1),
			Position: i,
		})

		if len(results) >= maxResults {
			break
		}
	}

	return results, nil
}

// yandexCleanText strips HTML tags from a fragment, decodes HTML entities,
// and collapses the whitespace left behind by removed inline tags (e.g.
// <b>...</b> around matched query terms) into single spaces.
func yandexCleanText(s string) string {
	stripped := yandexTagRe.ReplaceAllString(s, " ")
	collapsed := yandexSpaceRe.ReplaceAllString(stripped, " ")
	return strings.TrimSpace(unescapeHTML(collapsed))
}

// getYandexRegion maps language codes to Yandex region codes.
func getYandexRegion(lang string) string {
	regions := map[string]string{
		// USA
		"en": "84",
		// Russia
		"ru": "225",
		// UK
		"uk": "187",
		// Germany
		"de": "96",
		// France
		"fr": "124",
		// Spain
		"es": "203",
		// Italy
		"it": "205",
		// Turkey
		"tr": "983",
		// Kazakhstan
		"kz": "159",
		// Belarus
		"by": "149",
		// Ukraine
		"ua": "187",
	}
	if region, ok := regions[lang]; ok {
		return region
	}
	// default: USA
	return "84"
}

// extractYandexURL extracts the actual URL from a Yandex /clck/ redirect.
// Kept for backwards compatibility with existing tests.
func extractYandexURL(redirectURL string) string {
	parsed, err := url.Parse(redirectURL)
	if err != nil {
		return ""
	}
	if u := parsed.Query().Get("url"); u != "" {
		decoded, err := url.QueryUnescape(u)
		if err == nil {
			return decoded
		}
	}
	return ""
}
