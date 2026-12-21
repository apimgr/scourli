package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"net/http"
	"net/url"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
)

// HackerNews implements Hacker News search engine using the Algolia API
type HackerNews struct {
	*search.BaseEngine
	client *http.Client
}

// NewHackerNews creates a new Hacker News search engine
func NewHackerNews() *HackerNews {
	config := model.NewEngineConfig("hackernews")
	config.DisplayName = "Hacker News"
	config.Priority = 48
	config.Categories = []string{"general", "news"}
	config.SupportsTor = true

	return &HackerNews{
		BaseEngine: search.NewBaseEngine(config),
		client: commonhttputil.RetryingClient(&http.Client{
			Timeout:   time.Duration(config.GetTimeout()) * time.Second,
			Transport: SearchEngineTransport(),
		}),
	}
}

// Search performs a Hacker News search using the Algolia API
func (e *HackerNews) Search(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	// HN Algolia API
	searchURL := "https://hn.algolia.com/api/v1/search"

	params := url.Values{}
	params.Set("query", query.Text)
	params.Set("tags", "story")
	pageSize := e.GetConfig().GetMaxResults()
	if pageSize > 100 {
		pageSize = 100
	}
	params.Set("hitsPerPage", fmt.Sprintf("%d", pageSize))
	params.Set("page", fmt.Sprintf("%d", max(query.Page, 1)-1))

	reqURL := fmt.Sprintf("%s?%s", searchURL, params.Encode())

	req, err := requestid.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hacker news API returned status %d", resp.StatusCode)
	}

	var data struct {
		Hits []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Author      string `json:"author"`
			Points      int    `json:"points"`
			NumComments int    `json:"num_comments"`
			CreatedAt   string `json:"created_at"`
			ObjectID    string `json:"objectID"`
			StoryText   string `json:"story_text"`
		} `json:"hits"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, err
	}

	results := make([]model.SearchResult, 0)

	for i, item := range data.Hits {
		if i >= e.GetConfig().GetMaxResults() {
			break
		}

		// Build the URL - use original URL if available, otherwise link to HN
		resultURL := item.URL
		if resultURL == "" {
			// For Ask HN, Show HN, etc. that don't have external URLs
			resultURL = fmt.Sprintf("https://news.ycombinator.com/item?id=%s", item.ObjectID)
		}

		// Build content with points and comments
		content := fmt.Sprintf("by %s | %d points | %d comments",
			item.Author, item.Points, item.NumComments)

		// Add a snippet of story text if available (for Ask HN, Show HN, etc.)
		if item.StoryText != "" && len(item.StoryText) > 0 {
			snippet := item.StoryText
			if len(snippet) > 400 {
				snippet = snippet[:400] + "..."
			}
			content += " | " + snippet
		}

		// Parse the published date
		var publishedAt time.Time
		if item.CreatedAt != "" {
			if parsed, err := time.Parse(time.RFC3339, item.CreatedAt); err == nil {
				publishedAt = parsed
			}
		}

		results = append(results, model.SearchResult{
			Title:       item.Title,
			URL:         resultURL,
			Content:     content,
			Engine:      e.Name(),
			Category:    model.CategoryGeneral,
			Author:      item.Author,
			PublishedAt: publishedAt,
			Score:       calculateScore(e.GetPriority(), i, 1),
			Position:    i,
		})
	}

	return results, nil
}
