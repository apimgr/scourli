package widget

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
)

// RSSFetcher fetches items from user-configured RSS feeds
type RSSFetcher struct {
	client *http.Client
	config *config.RSSWidgetConfig
}

// RSSData represents RSS widget data
type RSSData struct {
	Items []RSSItemData `json:"items"`
}

// RSSItemData represents a single RSS item
type RSSItemData struct {
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Source      string    `json:"source"`
	PublishedAt time.Time `json:"published_at"`
	Summary     string    `json:"summary,omitempty"`
}

// NewRSSFetcher creates a new RSS fetcher
func NewRSSFetcher(cfg *config.RSSWidgetConfig) *RSSFetcher {
	return &RSSFetcher{
		client: newWidgetPublicHTTPClient(15 * time.Second),
		config: cfg,
	}
}

// WidgetType returns the widget type
func (f *RSSFetcher) WidgetType() WidgetType {
	return WidgetRSS
}

// CacheDuration returns how long to cache the data
func (f *RSSFetcher) CacheDuration() time.Duration {
	return 30 * time.Minute
}

// HealthSourceNames returns the source ID used by user-configured RSS feeds.
func (f *RSSFetcher) HealthSourceNames() []string {
	return []string{"widget_rss"}
}

// Fetch fetches items from user-configured RSS feeds
func (f *RSSFetcher) Fetch(ctx context.Context, params map[string]string) (*WidgetData, error) {
	// Get feeds from params (user-configured via localStorage)
	feedsStr := params["feeds"]
	if feedsStr == "" {
		return &WidgetData{
			Type:      WidgetRSS,
			Data:      &RSSData{Items: []RSSItemData{}},
			UpdatedAt: time.Now(),
		}, nil
	}

	feeds := strings.Split(feedsStr, ",")
	for i := range feeds {
		feeds[i] = strings.TrimSpace(feeds[i])
	}

	// Limit number of feeds
	maxFeeds := 0
	maxItems := 0
	if f.config != nil {
		maxFeeds = f.config.MaxFeeds
		maxItems = f.config.MaxItems
	}
	if maxFeeds <= 0 {
		maxFeeds = 5
	}
	if len(feeds) > maxFeeds {
		feeds = feeds[:maxFeeds]
	}

	if maxItems <= 0 {
		maxItems = 10
	}

	// Filter out empty feeds first
	nonEmptyFeeds := make([]string, 0, len(feeds))
	for _, feedURL := range feeds {
		if feedURL != "" {
			nonEmptyFeeds = append(nonEmptyFeeds, feedURL)
		}
	}

	// If no valid feeds, return empty result
	if len(nonEmptyFeeds) == 0 {
		return &WidgetData{
			Type:      WidgetRSS,
			Data:      &RSSData{Items: []RSSItemData{}},
			UpdatedAt: time.Now(),
		}, nil
	}

	// Fetch all feeds concurrently
	type fetchResult struct {
		items []RSSItemData
		err   error
	}

	results := make(chan fetchResult, len(nonEmptyFeeds))
	for _, feedURL := range nonEmptyFeeds {
		go func(url string) {
			items, err := f.fetchSingleFeed(ctx, url)
			results <- fetchResult{items: items, err: err}
		}(feedURL)
	}

	// Collect results
	var allItems []RSSItemData
	for range nonEmptyFeeds {
		result := <-results
		if result.err == nil {
			allItems = append(allItems, result.items...)
		}
	}

	// Sort by published date (newest first)
	sort.Slice(allItems, func(i, j int) bool {
		return allItems[i].PublishedAt.After(allItems[j].PublishedAt)
	})

	// Limit to max items
	if len(allItems) > maxItems {
		allItems = allItems[:maxItems]
	}

	return &WidgetData{
		Type:      WidgetRSS,
		Data:      &RSSData{Items: allItems},
		UpdatedAt: time.Now(),
	}, nil
}

// fetchSingleFeed fetches and parses a single RSS/Atom feed
func (f *RSSFetcher) fetchSingleFeed(ctx context.Context, feedURL string) ([]RSSItemData, error) {
	parsedURL, err := url.Parse(feedURL)
	if err != nil || parsedURL.Scheme != "https" || parsedURL.Hostname() == "" || parsedURL.User != nil || parsedURL.Fragment != "" {
		return nil, fmt.Errorf("feed URL must use credential-free HTTPS without a fragment")
	}
	req, err := requestid.NewRequestWithContext(ctx, "GET", feedURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", version.ServerUserAgent())
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml")

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		recordWidgetHTTPFailure("widget_rss", resp.StatusCode, feedURL)
		return nil, fmt.Errorf("feed returned status %d", resp.StatusCode)
	}

	// Try parsing as RSS
	var rssFeed RSSFeed
	body, err := readWidgetProviderResponse(resp.Body)
	if err != nil {
		return nil, err
	}
	if err := xml.NewDecoder(bytes.NewReader(body)).Decode(&rssFeed); err == nil && len(rssFeed.Channel.Items) > 0 {
		clearWidgetHTTPFailure("widget_rss")
		return f.convertRSSItems(rssFeed.Channel), nil
	}

	var atomFeed AtomFeed
	if err := xml.NewDecoder(bytes.NewReader(body)).Decode(&atomFeed); err == nil && len(atomFeed.Entries) > 0 {
		clearWidgetHTTPFailure("widget_rss")
		return f.convertAtomEntries(atomFeed), nil
	}

	return nil, fmt.Errorf("failed to parse feed")
}

// convertRSSItems converts RSS items to RSSItemData
func (f *RSSFetcher) convertRSSItems(channel RSSChannel) []RSSItemData {
	items := make([]RSSItemData, 0, len(channel.Items))
	sourceName := extractSourceName(channel.Title)

	for _, item := range channel.Items {
		pubDate := parseRSSDate(item.PubDate)
		items = append(items, RSSItemData{
			Title:       cleanText(item.Title),
			URL:         item.Link,
			Source:      sourceName,
			PublishedAt: pubDate,
			Summary:     truncateSummary(cleanText(item.Description)),
		})
	}

	return items
}

// convertAtomEntries converts Atom entries to RSSItemData
func (f *RSSFetcher) convertAtomEntries(feed AtomFeed) []RSSItemData {
	items := make([]RSSItemData, 0, len(feed.Entries))
	sourceName := extractSourceName(feed.Title)

	for _, entry := range feed.Entries {
		pubDate := parseAtomDate(entry.Published)
		if pubDate.IsZero() {
			pubDate = parseAtomDate(entry.Updated)
		}

		link := entry.Link.Href
		if link == "" {
			link = entry.ID
		}

		items = append(items, RSSItemData{
			Title:       cleanText(entry.Title),
			URL:         link,
			Source:      sourceName,
			PublishedAt: pubDate,
			Summary:     truncateSummary(cleanText(entry.Summary)),
		})
	}

	return items
}
