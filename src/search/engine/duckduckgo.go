package engine

import (
	"context"
	"encoding/json"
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

// DuckDuckGo implements DuckDuckGo search engine
type DuckDuckGo struct {
	*search.BaseEngine
	client *http.Client
}

// NewDuckDuckGo creates a new DuckDuckGo engine
func NewDuckDuckGo() *DuckDuckGo {
	config := model.NewEngineConfig("duckduckgo")
	config.DisplayName = "DuckDuckGo"
	// Highest priority (default engine)
	config.Priority = 100
	config.Categories = []string{"general", "images", "videos", "news"}
	config.SupportsTor = true

	return &DuckDuckGo{
		BaseEngine: search.NewBaseEngine(config),
		client: commonhttputil.RetryingClient(&http.Client{
			Timeout:   time.Duration(config.GetTimeout()) * time.Second,
			Transport: SearchEngineTransport(),
		}),
	}
}

// Search performs a DuckDuckGo search
func (e *DuckDuckGo) Search(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	switch query.Category {
	case model.CategoryImages:
		return e.searchImages(ctx, query)
	case model.CategoryVideos:
		return e.searchVideos(ctx, query)
	case model.CategoryNews:
		return e.searchNews(ctx, query)
	default:
		return e.searchGeneral(ctx, query)
	}
}

// searchGeneral performs a general web search using DuckDuckGo's HTML endpoint.
// Uses POST (mimicking a browser form submit) — GET triggers bot-detection CAPTCHAs.
func (e *DuckDuckGo) searchGeneral(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	form := url.Values{}
	form.Set("q", query.Text)
	form.Set("b", "")
	form.Set("kl", "us-en")
	form.Set("df", "")

	switch query.SafeSearch {
	case 0:
		// Off
		form.Set("kp", "-2")
	case 2:
		// Strict
		form.Set("kp", "1")
	default:
		// Moderate
		form.Set("kp", "-1")
	}

	body := strings.NewReader(form.Encode())

	req, err := requestid.NewRequestWithContext(ctx, "POST", "https://html.duckduckgo.com/html/", body)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.5")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://html.duckduckgo.com")
	req.Header.Set("Referer", "https://html.duckduckgo.com/")
	req.Header.Set("DNT", "1")
	req.Header.Set("Connection", "keep-alive")
	req.Header.Set("Upgrade-Insecure-Requests", "1")

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("duckduckgo rate-limited: status %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("duckduckgo returned status %d", resp.StatusCode)
	}

	respBody, err := ReadBody(resp)
	if err != nil {
		return nil, err
	}

	bodyStr := string(respBody)
	// Detect CAPTCHA / bot-challenge pages — DDG returns these from VPS IPs.
	// Treating them as errors lets the circuit-breaker pause DDG and surface
	// other engines (Brave) instead of silently returning 0 results.
	if isDDGBotChallenge(bodyStr) {
		return nil, fmt.Errorf("duckduckgo bot challenge detected")
	}

	return e.parseWebResults(bodyStr, query)
}

var (
	ddgTitleRe   = regexp.MustCompile(`(?i)<a[^>]+class="result__a"[^>]+href="([^"]*)"[^>]*>([\s\S]*?)</a>`)
	ddgSnippetRe = regexp.MustCompile(`(?i)class="result__snippet"[^>]*>([\s\S]*?)</(?:a|div|p)>`)
	ddgTagRe     = regexp.MustCompile(`<[^>]+>`)
)

func (e *DuckDuckGo) parseWebResults(html string, query *model.Query) ([]model.SearchResult, error) {
	titleMatches := ddgTitleRe.FindAllStringSubmatch(html, -1)
	snippetMatches := ddgSnippetRe.FindAllStringSubmatch(html, -1)

	maxResults := e.GetConfig().GetMaxResults()
	results := make([]model.SearchResult, 0, min(len(titleMatches), maxResults))

	for i, m := range titleMatches {
		if len(results) >= maxResults {
			break
		}

		realURL := ddgDecodeRedirect(m[1])
		if realURL == "" {
			continue
		}

		title := ddgStripHTML(m[2])
		snippet := ""
		if i < len(snippetMatches) {
			snippet = ddgStripHTML(snippetMatches[i][1])
		}

		results = append(results, model.SearchResult{
			Title:    title,
			URL:      realURL,
			Content:  snippet,
			Engine:   e.Name(),
			Category: model.CategoryGeneral,
			Score:    calculateScore(e.GetPriority(), len(results), 1),
			Position: len(results),
		})
	}

	return results, nil
}

// ddgDecodeRedirect extracts the real destination URL from a DDG redirect href.
// DDG wraps outbound links as: //duckduckgo.com/l/?uddg=<encoded_url>&rut=...
func ddgDecodeRedirect(href string) string {
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	} else if strings.HasPrefix(href, "/") {
		href = "https://duckduckgo.com" + href
	}

	u, err := url.Parse(href)
	if err != nil {
		return ""
	}

	if uddg := u.Query().Get("uddg"); uddg != "" {
		return uddg
	}

	// Not a redirect — return only if it's an external URL
	if u.Host != "" && u.Host != "duckduckgo.com" {
		return href
	}

	return ""
}

// ddgStripHTML removes HTML tags and decodes common entities.
func ddgStripHTML(s string) string {
	s = ddgTagRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = strings.ReplaceAll(s, "&quot;", `"`)
	s = strings.ReplaceAll(s, "&#39;", "'")
	s = strings.ReplaceAll(s, "&#x27;", "'")
	s = strings.ReplaceAll(s, "&#x2F;", "/")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	return strings.TrimSpace(s)
}

// isDDGBotChallenge returns true when DDG returned a CAPTCHA or bot-detection
// page instead of real search results. We treat this as a transient failure so
// the circuit-breaker can pause DDG and let other engines take over.
func isDDGBotChallenge(body string) bool {
	lower := strings.ToLower(body)
	markers := []string{
		"captcha",
		"are you a human",
		"i'm not a robot",
		"please verify",
		"access denied",
		"robot check",
		"automated access",
	}
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// searchImages performs an image search using DuckDuckGo images
func (e *DuckDuckGo) searchImages(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	// First, get a VQD token
	vqd, err := e.getVQDToken(ctx, query.Text)
	if err != nil {
		return nil, err
	}

	// DuckDuckGo Image API
	apiURL := "https://duckduckgo.com/i.js"

	params := url.Values{}
	params.Set("q", query.Text)
	params.Set("o", "json")
	params.Set("vqd", vqd)
	params.Set("f", ",,,,,")
	params.Set("p", "1")

	// Safe search
	switch query.SafeSearch {
	case 0:
		// Off
		params.Set("p", "-1")
	case 2:
		// Strict
		params.Set("p", "1")
	default:
		// Moderate (default)
		params.Set("p", "1")
	}

	// Image size filter
	if query.ImageSize != "" {
		sizeMap := map[string]string{
			"small":  "Small",
			"medium": "Medium",
			"large":  "Large",
			"xlarge": "Wallpaper",
		}
		if s, ok := sizeMap[query.ImageSize]; ok {
			params.Set("iaf", fmt.Sprintf("size:%s", s))
		}
	}

	// Image type filter
	if query.ImageType != "" {
		typeMap := map[string]string{
			"photo":    "photo",
			"clipart":  "clipart",
			"animated": "gif",
		}
		if t, ok := typeMap[query.ImageType]; ok {
			params.Set("iaf", fmt.Sprintf("type:%s", t))
		}
	}

	reqURL := fmt.Sprintf("%s?%s", apiURL, params.Encode())

	req, err := requestid.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://duckduckgo.com/")

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DuckDuckGo images returned status %d", resp.StatusCode)
	}

	var data struct {
		Results []struct {
			Title string `json:"title"`
			// Page URL
			URL string `json:"url"`
			// Full image URL
			Image string `json:"image"`
			// Thumbnail URL
			Thumbnail string `json:"thumbnail"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
			Source    string `json:"source"`
		} `json:"results"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, err
	}

	results := make([]model.SearchResult, 0, len(data.Results))

	for i, img := range data.Results {
		if i >= e.GetConfig().GetMaxResults() {
			break
		}

		results = append(results, model.SearchResult{
			Title:       img.Title,
			URL:         img.URL,
			Thumbnail:   img.Thumbnail,
			ImageURL:    img.Image,
			ImageFormat: imageFormatFromURL(img.Image),
			Content:     fmt.Sprintf("%dx%d - %s", img.Width, img.Height, img.Source),
			Engine:      e.Name(),
			Category:    model.CategoryImages,
			ImageWidth:  img.Width,
			ImageHeight: img.Height,
			Score:       calculateScore(e.GetPriority(), i, 1),
			Position:    i,
			Metadata: map[string]interface{}{
				"full_image": img.Image,
				"source":     img.Source,
			},
		})
	}

	return results, nil
}

// getVQDToken gets the VQD token required for DuckDuckGo image/video search
func (e *DuckDuckGo) getVQDToken(ctx context.Context, query string) (string, error) {
	reqURL := fmt.Sprintf("https://duckduckgo.com/?q=%s", url.QueryEscape(query))

	req, err := requestid.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return "", err
	}

	req.Header.Set("User-Agent", UserAgent)

	resp, err := e.client.Do(req)
	if err != nil {
		return "", err
	}
	defer closeutil.Close(resp.Body)

	// Read body to extract vqd token
	body, err := ReadBody(resp)
	if err != nil {
		return "", fmt.Errorf("reading body: %w", err)
	}
	html := string(body)

	// Extract vqd from response
	// Format: vqd="3-xxxxxxxxxxxx..."
	vqdStart := "vqd=\""
	if idx := findSubstring(html, vqdStart); idx != -1 {
		start := idx + len(vqdStart)
		end := findSubstring(html[start:], "\"")
		if end != -1 {
			return html[start : start+end], nil
		}
	}

	// Alternative: vqd='3-xxxxxxxxxxxx...'
	vqdStart = "vqd='"
	if idx := findSubstring(html, vqdStart); idx != -1 {
		start := idx + len(vqdStart)
		end := findSubstring(html[start:], "'")
		if end != -1 {
			return html[start : start+end], nil
		}
	}

	return "", fmt.Errorf("failed to extract VQD token")
}

// findSubstring finds substring index (simple implementation)
func findSubstring(s, substr string) int {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}

// searchVideos performs a video search using DuckDuckGo
func (e *DuckDuckGo) searchVideos(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	// First, get a VQD token
	vqd, err := e.getVQDToken(ctx, query.Text)
	if err != nil {
		return nil, err
	}

	// DuckDuckGo Video API
	apiURL := "https://duckduckgo.com/v.js"

	params := url.Values{}
	params.Set("q", query.Text)
	params.Set("o", "json")
	params.Set("vqd", vqd)

	// Safe search
	switch query.SafeSearch {
	case 0:
		params.Set("p", "-1")
	case 2:
		params.Set("p", "1")
	default:
		params.Set("p", "1")
	}

	// Video duration filter
	if query.VideoLength != "" {
		durationMap := map[string]string{
			// < 5 min
			"short": "short",
			// 5-20 min
			"medium": "medium",
			// > 20 min
			"long": "long",
		}
		if d, ok := durationMap[query.VideoLength]; ok {
			params.Set("duration", d)
		}
	}

	// Video quality filter
	if query.VideoQuality == "hd" {
		params.Set("hd", "1")
	}

	reqURL := fmt.Sprintf("%s?%s", apiURL, params.Encode())

	req, err := requestid.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://duckduckgo.com/")

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DuckDuckGo videos returned status %d", resp.StatusCode)
	}

	var data struct {
		Results []struct {
			Title string `json:"title"`
			// Video page URL
			URL         string `json:"content"`
			Description string `json:"description"`
			Duration    string `json:"duration"`
			ViewCount   int64  `json:"views"`
			Published   string `json:"published"`
			Publisher   string `json:"publisher"`
			Thumbnail   string `json:"images"`
		} `json:"results"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, err
	}

	results := make([]model.SearchResult, 0, len(data.Results))

	for i, vid := range data.Results {
		if i >= e.GetConfig().GetMaxResults() {
			break
		}

		// Parse duration to seconds
		duration := parseDuration(vid.Duration)

		results = append(results, model.SearchResult{
			Title:     vid.Title,
			URL:       vid.URL,
			Content:   vid.Description,
			Thumbnail: vid.Thumbnail,
			Author:    vid.Publisher,
			Engine:    e.Name(),
			Category:  model.CategoryVideos,
			Duration:  duration,
			ViewCount: vid.ViewCount,
			Score:     calculateScore(e.GetPriority(), i, 1),
			Position:  i,
			Metadata: map[string]interface{}{
				"published": vid.Published,
				"publisher": vid.Publisher,
			},
		})
	}

	return results, nil
}

// searchNews performs a news search using DuckDuckGo
func (e *DuckDuckGo) searchNews(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	// First, get a VQD token
	vqd, err := e.getVQDToken(ctx, query.Text)
	if err != nil {
		return nil, err
	}

	// DuckDuckGo News API
	apiURL := "https://duckduckgo.com/news.js"

	params := url.Values{}
	params.Set("q", query.Text)
	params.Set("o", "json")
	params.Set("vqd", vqd)

	// Time filter
	switch query.TimeRange {
	case "day":
		params.Set("df", "d")
	case "week":
		params.Set("df", "w")
	case "month":
		params.Set("df", "m")
	}

	reqURL := fmt.Sprintf("%s?%s", apiURL, params.Encode())

	req, err := requestid.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://duckduckgo.com/")

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DuckDuckGo news returned status %d", resp.StatusCode)
	}

	var data struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Excerpt string `json:"excerpt"`
			Source  string `json:"source"`
			Image   string `json:"image"`
			// Unix timestamp
			Date int64 `json:"date"`
		} `json:"results"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, err
	}

	results := make([]model.SearchResult, 0, len(data.Results))

	for i, news := range data.Results {
		if i >= e.GetConfig().GetMaxResults() {
			break
		}

		publishedAt := time.Unix(news.Date, 0)

		results = append(results, model.SearchResult{
			Title:       news.Title,
			URL:         news.URL,
			Content:     news.Excerpt,
			Thumbnail:   news.Image,
			Author:      news.Source,
			PublishedAt: publishedAt,
			Engine:      e.Name(),
			Category:    model.CategoryNews,
			Score:       calculateScore(e.GetPriority(), i, 1),
			Position:    i,
		})
	}

	return results, nil
}

// parseDuration converts duration string to seconds
func parseDuration(d string) int {
	// Common formats: "1:23", "1:23:45"
	parts := make([]int, 0)
	current := 0
	for _, c := range d {
		if c >= '0' && c <= '9' {
			current = current*10 + int(c-'0')
		} else if c == ':' {
			parts = append(parts, current)
			current = 0
		}
	}
	parts = append(parts, current)

	switch len(parts) {
	case 1:
		return parts[0]
	case 2:
		return parts[0]*60 + parts[1]
	case 3:
		return parts[0]*3600 + parts[1]*60 + parts[2]
	default:
		return 0
	}
}

// calculateScore calculates result score based on priority, position, and duplicates
func calculateScore(priority, position, duplicates int) float64 {
	return float64(priority*100) + float64(100-position) + float64(duplicates*50)
}

// extractTitle extracts title from DuckDuckGo result text
// DuckDuckGo results often have format "Title - Site Name" or "Title | Site Name"
func extractTitle(text string) string {
	text = strings.TrimSpace(text)

	// Try to find title before common separators
	// Check for " - " separator (most common)
	if idx := strings.Index(text, " - "); idx > 10 && idx < len(text)-5 {
		// Only split if we have meaningful content on both sides
		title := strings.TrimSpace(text[:idx])
		if len(title) > 5 {
			return title
		}
	}

	// Check for " | " separator
	if idx := strings.Index(text, " | "); idx > 10 && idx < len(text)-5 {
		title := strings.TrimSpace(text[:idx])
		if len(title) > 5 {
			return title
		}
	}

	// Check for " :: " separator (used by some sites)
	if idx := strings.Index(text, " :: "); idx > 10 && idx < len(text)-5 {
		title := strings.TrimSpace(text[:idx])
		if len(title) > 5 {
			return title
		}
	}

	// No separator found or too short - truncate if needed
	if len(text) > 100 {
		// Try to break at a word boundary
		truncated := text[:100]
		if lastSpace := strings.LastIndex(truncated, " "); lastSpace > 50 {
			return truncated[:lastSpace] + "..."
		}
		return truncated + "..."
	}

	return text
}
