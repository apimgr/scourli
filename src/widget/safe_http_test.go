package widget

import (
	"context"
	"net/http"
	"testing"

	"github.com/apimgr/scourli/src/common/sourcehealth"
	"github.com/apimgr/scourli/src/config"
)

func TestRSSFeedURLRejectsUnsafeURLs(t *testing.T) {
	fetcher := NewRSSFetcher(nil)
	for _, rawURL := range []string{
		"file:///etc/passwd",
		"ftp://example.com/feed.xml",
		"http://example.com/feed.xml",
		"http://user:password@example.com/feed.xml",
		"https://user:password@example.com/feed.xml",
		"https://example.com/feed.xml#fragment",
		"//example.com/feed.xml",
		"https://127.0.0.1/feed.xml",
	} {
		t.Run(rawURL, func(t *testing.T) {
			if _, err := fetcher.fetchSingleFeed(context.Background(), rawURL); err == nil {
				t.Fatalf("fetchSingleFeed(%q) unexpectedly succeeded", rawURL)
			}
		})
	}
}

func TestWidgetHTTPFailureRecordsSanitizedSourceHealth(t *testing.T) {
	const sourceID = "widget_failure_test"
	sourcehealth.ClearFailure(sourceID)
	t.Cleanup(func() { sourcehealth.ClearFailure(sourceID) })

	requestURL := "https://provider.example.test/v1/lookup?api_key=private&query=private"
	recordWidgetHTTPFailure(sourceID, http.StatusGone, requestURL)
	failure := sourceFailure(sourceID)
	if failure == nil || failure.Kind != "gone" || failure.Status != http.StatusGone || failure.URL != "https://provider.example.test" {
		t.Fatalf("recorded source failure = %#v", failure)
	}
	if sourcehealth.Status(sourceID) != "error" {
		t.Fatalf("source status = %q, want error", sourcehealth.Status(sourceID))
	}
	clearWidgetHTTPFailure(sourceID)
	if sourcehealth.Status(sourceID) != "ok" {
		t.Fatalf("recovered source status = %q, want ok", sourcehealth.Status(sourceID))
	}
}

func sourceFailure(sourceID string) *sourcehealth.Failure {
	for _, failure := range sourcehealth.FailureDetails() {
		if failure.SourceID == sourceID {
			return &failure
		}
	}
	return nil
}

func TestManagerListsRemoteWidgetSourcesBySourceID(t *testing.T) {
	manager := NewManager(&config.WidgetsConfig{})
	defer manager.Close()
	manager.RegisterFetcher(NewDictionaryFetcher())
	manager.RegisterFetcher(NewCurrencyFetcher())
	manager.RegisterFetcher(NewCryptoFetcher(&config.CryptoWidgetConfig{}))
	manager.RegisterFetcher(NewStocksFetcher(&config.StocksWidgetConfig{}))
	manager.RegisterFetcher(NewSportsFetcher(&config.SportsWidgetConfig{}))
	manager.RegisterFetcher(NewWeatherFetcher(&config.WeatherWidgetConfig{}))
	manager.RegisterFetcher(NewTranslateFetcher())
	manager.RegisterFetcher(NewWikipediaFetcher())
	manager.RegisterFetcher(NewNutritionFetcher(""))
	manager.RegisterFetcher(NewRSSFetcher(&config.RSSWidgetConfig{}))
	manager.RegisterFetcher(NewTrackingFetcherWithConfig(&TrackingConfig{APIKey: "configured"}))
	manager.RegisterFetcher(NewNewsFetcher(&config.NewsWidgetConfig{}))

	want := map[string]bool{
		"widget_dictionary_api_dictionaryapi_dev":     true,
		"widget_currency_api_frankfurter_dev":         true,
		"widget_crypto_api_coingecko_com":             true,
		"widget_stocks_query1_finance_yahoo_com":      true,
		"widget_sports_www_thesportsdb_com":           true,
		"widget_weather_nominatim_openstreetmap_org":  true,
		"widget_weather_geocoding_api_open_meteo_com": true,
		"widget_weather_api_open_meteo_com":           true,
		"widget_translate_lingva_ml":                  true,
		"widget_wikipedia":                            true,
		"widget_nutrition_api_nal_usda_gov":           true,
		"widget_nutrition_world_openfoodfacts_org":    true,
		"widget_rss":                      true,
		"widget_tracking_api_17track_net": true,
		"widget_news_bbc_world":           true,
		"widget_news_nyt_world":           true,
	}
	for _, id := range manager.HealthSourceNames() {
		delete(want, id)
	}
	if len(want) != 0 {
		t.Fatalf("missing health source IDs: %#v", want)
	}
}
