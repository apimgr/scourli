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

// GitHub implements GitHub search engine
type GitHub struct {
	*search.BaseEngine
	client *http.Client
}

// NewGitHub creates a new GitHub search engine
func NewGitHub() *GitHub {
	config := model.NewEngineConfig("github")
	config.DisplayName = "GitHub"
	config.Priority = 50
	config.Categories = []string{"general", "it"}
	config.SupportsTor = true

	return &GitHub{
		BaseEngine: search.NewBaseEngine(config),
		client: commonhttputil.RetryingClient(&http.Client{
			Timeout:   time.Duration(config.GetTimeout()) * time.Second,
			Transport: SearchEngineTransport(),
		}),
	}
}

// Search performs a GitHub search
func (e *GitHub) Search(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	// GitHub Scourli API
	searchURL := "https://api.github.com/search/repositories"

	params := url.Values{}
	params.Set("q", query.Text)
	params.Set("sort", "stars")
	params.Set("order", "desc")
	pageSize := e.GetConfig().GetMaxResults()
	if pageSize > 100 {
		pageSize = 100
	}
	params.Set("per_page", fmt.Sprintf("%d", pageSize))
	params.Set("page", fmt.Sprintf("%d", max(query.Page, 1)))

	reqURL := fmt.Sprintf("%s?%s", searchURL, params.Encode())

	req, err := requestid.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	// An operator-configured token raises the rate limit from 10 req/min
	// (unauthenticated) to 30 req/min (authenticated).
	if token := e.GetConfig().GetSetting("api_key"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	var data struct {
		Items []struct {
			FullName    string `json:"full_name"`
			HTMLURL     string `json:"html_url"`
			Description string `json:"description"`
			Stars       int    `json:"stargazers_count"`
			Forks       int    `json:"forks_count"`
			Language    string `json:"language"`
			UpdatedAt   string `json:"updated_at"`
		} `json:"items"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return nil, err
	}

	results := make([]model.SearchResult, 0)

	for i, item := range data.Items {
		if i >= e.GetConfig().GetMaxResults() {
			break
		}

		// Truncate long repository descriptions before adding metadata suffixes.
		desc := item.Description
		if len(desc) > 200 {
			desc = desc[:197] + "..."
		}
		content := desc
		if item.Language != "" {
			content = fmt.Sprintf("[%s] %s", item.Language, content)
		}
		if item.Stars > 0 {
			content = fmt.Sprintf("%s (★ %d)", content, item.Stars)
		}

		results = append(results, model.SearchResult{
			Title:    item.FullName,
			URL:      item.HTMLURL,
			Content:  content,
			Engine:   e.Name(),
			Category: query.Category,
			Score:    calculateScore(e.GetPriority(), i, 1),
			Position: i,
		})
	}

	return results, nil
}
