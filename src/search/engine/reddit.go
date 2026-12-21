package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
)

// Reddit implements Reddit search engine
type Reddit struct {
	*search.BaseEngine
	client *http.Client

	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time
}

// NewReddit creates a new Reddit search engine
func NewReddit() *Reddit {
	config := model.NewEngineConfig("reddit")
	config.DisplayName = "Reddit"
	config.Priority = 45
	config.Categories = []string{"general", "social"}
	config.SupportsTor = true

	return &Reddit{
		BaseEngine: search.NewBaseEngine(config),
		client: commonhttputil.RetryingClient(&http.Client{
			Timeout:   time.Duration(config.GetTimeout()) * time.Second,
			Transport: SearchEngineTransport(),
		}),
	}
}

// redditListing is the JSON shape returned by Reddit's OAuth API.
type redditListing struct {
	Data struct {
		Children []struct {
			Data struct {
				Title       string  `json:"title"`
				Permalink   string  `json:"permalink"`
				Selftext    string  `json:"selftext"`
				Subreddit   string  `json:"subreddit"`
				Score       int     `json:"score"`
				NumComments int     `json:"num_comments"`
				URL         string  `json:"url"`
				CreatedUTC  float64 `json:"created_utc"`
				IsSelf      bool    `json:"is_self"`
			} `json:"data"`
		} `json:"children"`
	} `json:"data"`
}

// userAgent returns the descriptive, contactable identifier required by Reddit.
func (e *Reddit) userAgent() string {
	contact := e.GetConfig().GetSetting("contact_username")
	if contact != "" {
		contact = strings.TrimPrefix(contact, "/u/")
		contact = strings.TrimPrefix(contact, "u/")
		return fmt.Sprintf("web:search:1.0 (by /u/%s)", contact)
	}
	return "web:search:1.0 (contact not configured)"
}

// getAccessToken obtains (and caches) an OAuth2 client-credentials access
// token from Reddit's OAuth app-only API flow.
func (e *Reddit) getAccessToken(ctx context.Context, clientID, clientSecret string) (string, error) {
	e.tokenMu.Lock()
	defer e.tokenMu.Unlock()

	if e.accessToken != "" && time.Now().Before(e.tokenExpiry) {
		return e.accessToken, nil
	}

	tokenURL := "https://www.reddit.com/api/v1/access_token"
	body := strings.NewReader("grant_type=client_credentials")

	req, err := requestid.NewRequestWithContext(ctx, "POST", tokenURL, body)
	if err != nil {
		return "", err
	}

	creds := base64.StdEncoding.EncodeToString([]byte(clientID + ":" + clientSecret))
	req.Header.Set("Authorization", "Basic "+creds)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", e.userAgent())

	resp, err := e.client.Do(req)
	if err != nil {
		return "", err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Reddit access_token request returned status %d", resp.StatusCode)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokenResp); err != nil {
		return "", fmt.Errorf("failed to parse Reddit access_token response: %w", err)
	}
	if tokenResp.AccessToken == "" {
		return "", fmt.Errorf("Reddit access_token response missing access_token")
	}

	e.accessToken = tokenResp.AccessToken
	e.tokenExpiry = time.Now().Add(time.Duration(tokenResp.ExpiresIn)*time.Second - 30*time.Second)

	return e.accessToken, nil
}

// Search performs a Reddit search
func (e *Reddit) Search(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	clientID := e.GetConfig().GetSetting("client_id")
	clientSecret := e.GetConfig().GetSetting("client_secret")
	if clientID == "" || clientSecret == "" || e.GetConfig().GetSetting("contact_username") == "" {
		return nil, fmt.Errorf("Reddit search requires client_id, client_secret, and contact_username")
	}
	listing, err := e.searchAuthenticated(ctx, query, clientID, clientSecret)
	if err != nil {
		return nil, err
	}

	return e.listingToResults(listing, query.Category), nil
}

// searchAuthenticated queries the OAuth2 app-only oauth.reddit.com API using
// an operator-configured client_id/client_secret, avoiding the aggressive
// rate limiting/blocking seen on the public endpoint.
func (e *Reddit) searchAuthenticated(ctx context.Context, query *model.Query, clientID, clientSecret string) (*redditListing, error) {
	token, err := e.getAccessToken(ctx, clientID, clientSecret)
	if err != nil {
		return nil, err
	}

	searchURL := "https://oauth.reddit.com/search"

	params := url.Values{}
	params.Set("q", query.Text)
	params.Set("sort", "relevance")
	pageSize := e.GetConfig().GetMaxResults()
	if pageSize > 100 {
		pageSize = 100
	}
	params.Set("limit", fmt.Sprintf("%d", pageSize))
	params.Set("type", "link")

	reqURL := fmt.Sprintf("%s?%s", searchURL, params.Encode())

	req, err := requestid.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", e.userAgent())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Reddit API returned status %d", resp.StatusCode)
	}

	var data redditListing
	if err := json.NewDecoder(io.LimitReader(resp.Body, 5<<20)).Decode(&data); err != nil {
		return nil, err
	}

	return &data, nil
}

// listingToResults converts a Reddit "Listing" JSON payload into search results.
func (e *Reddit) listingToResults(data *redditListing, category model.Category) []model.SearchResult {
	results := make([]model.SearchResult, 0)

	for i, child := range data.Data.Children {
		if i >= e.GetConfig().GetMaxResults() {
			break
		}

		item := child.Data

		// Build the full URL using old.reddit.com for consistency
		postURL := fmt.Sprintf("https://old.reddit.com%s", item.Permalink)

		// Build content
		content := fmt.Sprintf("r/%s | ⬆ %d | 💬 %d",
			item.Subreddit, item.Score, item.NumComments)

		// Add a snippet of selftext if available
		if item.Selftext != "" && len(item.Selftext) > 0 {
			snippet := item.Selftext
			if len(snippet) > 400 {
				snippet = snippet[:400] + "..."
			}
			content += " | " + snippet
		}

		results = append(results, model.SearchResult{
			Title:    item.Title,
			URL:      postURL,
			Content:  content,
			Engine:   e.Name(),
			Category: category,
			Score:    calculateScore(e.GetPriority(), i, 1),
			Position: i,
		})
	}

	return results
}
