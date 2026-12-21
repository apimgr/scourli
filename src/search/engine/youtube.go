package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
)

// errYouTubeSchemaDrift indicates that YouTube's ytInitialData JSON envelope
// (contents -> twoColumnSearchResultsRenderer -> primaryContents ->
// sectionListRenderer -> contents) did not match the shape this parser
// expects. That envelope is undocumented and YouTube changes it without
// notice; failing to navigate it is a schema-drift signal distinct from a
// query that legitimately returned zero videos (which still yields this
// envelope, just with empty/non-video section contents).
var errYouTubeSchemaDrift = errors.New("youtube: ytInitialData schema drift detected")

var youtubeVideoIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

// YouTube implements YouTube Search engine
type YouTube struct {
	*search.BaseEngine
	client *http.Client
}

// NewYouTubeEngine creates a new YouTube search engine
func NewYouTubeEngine() *YouTube {
	config := model.NewEngineConfig("youtube")
	config.DisplayName = "YouTube"
	config.Priority = 65
	config.Categories = []string{"videos", "music"}
	config.SupportsTor = false

	return &YouTube{
		BaseEngine: search.NewBaseEngine(config),
		client: commonhttputil.RetryingClient(&http.Client{
			Timeout:   time.Duration(config.GetTimeout()) * time.Second,
			Transport: SearchEngineTransport(),
		}),
	}
}

// Search performs a YouTube search
func (e *YouTube) Search(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	searchURL := "https://www.youtube.com/results"

	params := url.Values{}
	searchText := query.Text
	if query.Category == model.CategoryMusic {
		searchText += " music"
	}
	params.Set("search_query", searchText)

	reqURL := fmt.Sprintf("%s?%s", searchURL, params.Encode())

	req, err := requestid.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("youtube returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	return e.parseResults(string(body), query)
}

func (e *YouTube) parseResults(html string, query *model.Query) ([]model.SearchResult, error) {
	maxResults := e.GetConfig().GetMaxResults()

	// YouTube embeds search results in a JSON object within the page
	// Look for ytInitialData
	jsonPattern := regexp.MustCompile(`var ytInitialData = (\{.+?\});`)
	jsonMatch := jsonPattern.FindStringSubmatch(html)

	if len(jsonMatch) < 2 {
		// Try alternative pattern
		altPattern := regexp.MustCompile(`ytInitialData"\s*:\s*(\{.+?\})\s*,`)
		jsonMatch = altPattern.FindStringSubmatch(html)
	}

	switch {
	case len(jsonMatch) >= 2:
		// The JSON structure YouTube ships is undocumented and changes without
		// notice. If decoding fails (e.g. the non-greedy regex above truncated
		// the object early) or the expected renderer path yields nothing (schema
		// drift), fall back to scanning the raw HTML for /watch?v= links instead
		// of surfacing zero results.
		results, err := e.parseJSON(jsonMatch[1], query, maxResults)
		switch {
		case err == nil && len(results) > 0:
			return results, nil
		case errors.Is(err, errYouTubeSchemaDrift):
			log.Print("youtube: schema drift detected in ytInitialData renderer path; falling back to HTML link scraping")
		case err != nil:
			log.Printf("youtube: failed to decode ytInitialData JSON: %v; falling back to HTML link scraping", err)
		}
	default:
		// Neither pattern matched at all, meaning YouTube stopped embedding
		// ytInitialData under either of the known markers - a stronger signal
		// of schema/template drift than a failed nested-field navigation.
		log.Print("youtube: ytInitialData marker not found in response; falling back to HTML link scraping")
	}

	// Fallback to HTML parsing
	return e.parseHTML(html, query, maxResults)
}

func (e *YouTube) parseJSON(jsonStr string, query *model.Query, maxResults int) ([]model.SearchResult, error) {
	var results []model.SearchResult

	var data map[string]interface{}
	if err := json.Unmarshal([]byte(jsonStr), &data); err != nil {
		return nil, err
	}

	// Navigate the complex YouTube JSON envelope. A cast failure at any of
	// these five levels means the top-level page structure itself changed
	// (schema drift) - even a genuinely empty search still ships this
	// envelope, just with empty/non-video section contents below it.
	contents, ok := data["contents"].(map[string]interface{})
	if !ok {
		return results, errYouTubeSchemaDrift
	}

	twoColumn, ok := contents["twoColumnSearchResultsRenderer"].(map[string]interface{})
	if !ok {
		return results, errYouTubeSchemaDrift
	}

	primaryContents, ok := twoColumn["primaryContents"].(map[string]interface{})
	if !ok {
		return results, errYouTubeSchemaDrift
	}

	sectionList, ok := primaryContents["sectionListRenderer"].(map[string]interface{})
	if !ok {
		return results, errYouTubeSchemaDrift
	}

	sectionContents, ok := sectionList["contents"].([]interface{})
	if !ok {
		return results, errYouTubeSchemaDrift
	}

	for _, section := range sectionContents {
		sectionMap, ok := section.(map[string]interface{})
		if !ok {
			continue
		}

		itemSection, ok := sectionMap["itemSectionRenderer"].(map[string]interface{})
		if !ok {
			continue
		}

		items, ok := itemSection["contents"].([]interface{})
		if !ok {
			continue
		}

		for _, item := range items {
			if len(results) >= maxResults {
				break
			}

			itemMap, ok := item.(map[string]interface{})
			if !ok {
				continue
			}

			videoRenderer, ok := itemMap["videoRenderer"].(map[string]interface{})
			if !ok {
				continue
			}

			result := e.parseVideoRenderer(videoRenderer, query, len(results))
			if result != nil {
				results = append(results, *result)
			}
		}
	}

	return results, nil
}

func (e *YouTube) parseVideoRenderer(video map[string]interface{}, query *model.Query, position int) *model.SearchResult {
	// Extract video ID
	videoID, ok := video["videoId"].(string)
	if !ok || !youtubeVideoIDPattern.MatchString(videoID) {
		return nil
	}

	// Extract title
	title := ""
	if titleObj, ok := video["title"].(map[string]interface{}); ok {
		if runs, ok := titleObj["runs"].([]interface{}); ok && len(runs) > 0 {
			if run, ok := runs[0].(map[string]interface{}); ok {
				title, _ = run["text"].(string)
			}
		}
	}

	// Extract description
	description := ""
	if descObj, ok := video["descriptionSnippet"].(map[string]interface{}); ok {
		if runs, ok := descObj["runs"].([]interface{}); ok {
			for _, run := range runs {
				if runMap, ok := run.(map[string]interface{}); ok {
					if text, ok := runMap["text"].(string); ok {
						description += text
					}
				}
			}
		}
	}

	// Extract thumbnail
	thumbnail := ""
	if thumbObj, ok := video["thumbnail"].(map[string]interface{}); ok {
		if thumbs, ok := thumbObj["thumbnails"].([]interface{}); ok && len(thumbs) > 0 {
			if thumb, ok := thumbs[len(thumbs)-1].(map[string]interface{}); ok {
				thumbnail, _ = thumb["url"].(string)
			}
		}
	}

	// Extract channel name
	channel := ""
	if ownerObj, ok := video["ownerText"].(map[string]interface{}); ok {
		if runs, ok := ownerObj["runs"].([]interface{}); ok && len(runs) > 0 {
			if run, ok := runs[0].(map[string]interface{}); ok {
				channel, _ = run["text"].(string)
			}
		}
	}

	// Extract view count
	viewCount := ""
	if viewObj, ok := video["viewCountText"].(map[string]interface{}); ok {
		viewCount, _ = viewObj["simpleText"].(string)
	}
	views := parseYouTubeViewCount(viewCount)
	duration := ""
	if durationObj, ok := video["lengthText"].(map[string]interface{}); ok {
		duration, _ = durationObj["simpleText"].(string)
	}
	if duration == "" {
		if overlays, ok := video["thumbnailOverlays"].([]interface{}); ok {
			for _, overlay := range overlays {
				container, ok := overlay.(map[string]interface{})
				if !ok {
					continue
				}
				status, ok := container["thumbnailOverlayTimeStatusRenderer"].(map[string]interface{})
				if !ok {
					continue
				}
				text, _ := status["text"].(map[string]interface{})
				duration, _ = text["simpleText"].(string)
				if duration != "" {
					break
				}
			}
		}
	}

	// Extract published time
	published := ""
	if pubObj, ok := video["publishedTimeText"].(map[string]interface{}); ok {
		published, _ = pubObj["simpleText"].(string)
	}

	// Build result
	videoURL := fmt.Sprintf("https://www.youtube.com/watch?v=%s", videoID)

	// Combine metadata into description
	if published != "" {
		if description != "" {
			description = published + " | " + description
		} else {
			description = published
		}
	}

	return &model.SearchResult{
		Title:     title,
		URL:       videoURL,
		Content:   description,
		Thumbnail: thumbnail,
		Author:    channel,
		ViewCount: views,
		Duration:  parseYouTubeDuration(duration),
		EmbedURL:  "https://www.youtube-nocookie.com/embed/" + videoID,
		Engine:    e.Name(),
		Category:  query.Category,
		Score:     calculateScore(e.GetPriority(), position, 1),
	}
}

func parseYouTubeDuration(value string) int {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0
	}
	values := make([]int, len(parts))
	for i, part := range parts {
		parsed, err := strconv.Atoi(part)
		if err != nil || parsed < 0 {
			return 0
		}
		values[i] = parsed
	}
	if values[len(values)-1] >= 60 || (len(values) == 3 && values[1] >= 60) {
		return 0
	}
	if len(values) == 2 {
		return values[0]*60 + values[1]
	}
	return values[0]*3600 + values[1]*60 + values[2]
}

func parseYouTubeViewCount(value string) int64 {
	fields := strings.Fields(strings.TrimSpace(value))
	if len(fields) == 0 {
		return 0
	}
	count := strings.ReplaceAll(fields[0], ",", "")
	multiplier := float64(1)
	if len(count) > 0 {
		suffix := strings.ToLower(count[len(count)-1:])
		switch suffix {
		case "k":
			multiplier, count = 1_000, count[:len(count)-1]
		case "m":
			multiplier, count = 1_000_000, count[:len(count)-1]
		case "b":
			multiplier, count = 1_000_000_000, count[:len(count)-1]
		}
	}
	numeric, err := strconv.ParseFloat(count, 64)
	if err != nil || numeric < 0 || numeric*multiplier > float64(^uint64(0)>>1) {
		return 0
	}
	return int64(numeric * multiplier)
}

func (e *YouTube) parseHTML(html string, query *model.Query, maxResults int) ([]model.SearchResult, error) {
	var results []model.SearchResult

	// Fallback HTML parsing for when JSON extraction fails
	videoPattern := regexp.MustCompile(`/watch\?v=([a-zA-Z0-9_-]{11})`)

	seen := make(map[string]bool)
	matches := videoPattern.FindAllStringSubmatch(html, 30)

	for _, match := range matches {
		if len(results) >= maxResults {
			break
		}

		if len(match) < 2 {
			continue
		}

		videoID := match[1]
		if seen[videoID] {
			continue
		}
		seen[videoID] = true

		videoURL := fmt.Sprintf("https://www.youtube.com/watch?v=%s", videoID)
		thumbnail := fmt.Sprintf("https://img.youtube.com/vi/%s/mqdefault.jpg", videoID)

		results = append(results, model.SearchResult{
			Title:     fmt.Sprintf("YouTube Video %s", videoID),
			URL:       videoURL,
			Thumbnail: thumbnail,
			Engine:    e.Name(),
			Category:  query.Category,
			Score:     calculateScore(e.GetPriority(), len(results), 1),
		})
	}

	return results, nil
}
