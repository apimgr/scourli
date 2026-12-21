package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
)

// WikipediaEngine implements Wikipedia search engine
type WikipediaEngine struct {
	*search.BaseEngine
}

// NewWikipediaEngine creates a new Wikipedia search engine
func NewWikipediaEngine() *WikipediaEngine {
	config := model.NewEngineConfig("wikipedia")
	config.DisplayName = "Wikipedia"
	config.Categories = []string{"general"}
	config.Priority = 70

	return &WikipediaEngine{
		BaseEngine: search.NewBaseEngine(config),
	}
}

// wikipediaExtractsResponse is the response from the generator+extracts API.
// Pages are keyed by pageid (as string) in an unordered map, so relevance
// order must be recovered from each page's Index field (the search-relevance
// rank assigned by generator=search) rather than map iteration order.
type wikipediaExtractsResponse struct {
	Query struct {
		Pages map[string]struct {
			Title   string `json:"title"`
			PageID  int    `json:"pageid"`
			Extract string `json:"extract"`
			Index   int    `json:"index"`
		} `json:"pages"`
	} `json:"query"`
}

// Search performs a Wikipedia search using the generator+extracts API which
// returns the first 3 sentences of each article intro as plain text.
func (e *WikipediaEngine) Search(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	params := url.Values{}
	params.Set("action", "query")
	params.Set("format", "json")
	// generator=search discovers pages matching the query
	params.Set("generator", "search")
	params.Set("gsrsearch", query.Text)
	pageSize := e.GetConfig().GetMaxResults()
	if pageSize > 100 {
		pageSize = 100
	}
	params.Set("gsrlimit", fmt.Sprintf("%d", pageSize))
	params.Set("gsroffset", fmt.Sprintf("%d", (max(query.Page, 1)-1)*pageSize))
	// prop=extracts gives the article text
	params.Set("prop", "extracts")
	// exintro=true limits to the intro section only
	params.Set("exintro", "true")
	// explaintext=true strips HTML from the extract
	params.Set("explaintext", "true")
	// exsentences=3 returns only the first 3 sentences
	params.Set("exsentences", "3")

	searchURL := "https://en.wikipedia.org/w/api.php?" + params.Encode()

	req, err := requestid.NewRequestWithContext(ctx, "GET", searchURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", UserAgent)

	client := commonhttputil.RetryingClient(&http.Client{Timeout: 10 * time.Second, Transport: SearchEngineTransport()})
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("wikipedia returned status %d", resp.StatusCode)
	}

	var wikiResp wikipediaExtractsResponse
	if err := json.NewDecoder(resp.Body).Decode(&wikiResp); err != nil {
		return nil, err
	}

	// Map iteration order is random; recover the API's true relevance
	// order by sorting on each page's Index before building results.
	pages := make([]struct {
		Title   string `json:"title"`
		PageID  int    `json:"pageid"`
		Extract string `json:"extract"`
		Index   int    `json:"index"`
	}, 0, len(wikiResp.Query.Pages))
	for _, page := range wikiResp.Query.Pages {
		pages = append(pages, page)
	}
	sort.Slice(pages, func(i, j int) bool {
		return pages[i].Index < pages[j].Index
	})

	results := make([]model.SearchResult, 0, len(pages))
	position := 0
	for _, page := range pages {
		extract := page.Extract
		if len(extract) > 500 {
			extract = extract[:500] + "…"
		}
		results = append(results, model.SearchResult{
			Title:       page.Title,
			URL:         fmt.Sprintf("https://en.wikipedia.org/?curid=%d", page.PageID),
			Content:     extract,
			Engine:      e.Name(),
			Category:    query.Category,
			PublishedAt: time.Now(),
			Score:       calculateScore(e.GetPriority(), position, 1),
			Position:    position,
		})
		position++
		if position >= e.GetConfig().GetMaxResults() {
			break
		}
	}

	return results, nil
}
