package server

import (
	"testing"

	"github.com/apimgr/scourli/src/common/sourcehealth"
	searchengine "github.com/apimgr/scourli/src/search/engine"
	"github.com/apimgr/scourli/src/widget"
)

func TestSearchEngineSourceHealthCheckExposesOnlyStatus(t *testing.T) {
	engine := searchengine.NewDuckDuckGo()
	sourceID := engine.Name()
	sourcehealth.ClearFailure(sourceID)
	t.Cleanup(func() { sourcehealth.ClearFailure(sourceID) })
	sourcehealth.RecordFailure(sourceID, "configuration", 403, "https://provider.example.test/search?q=private")
	registry := searchengine.NewRegistry()
	registry.Register(engine)

	healthRegistry := newHealthRegistry(&Server{registry: registry})
	for _, check := range healthRegistry.Checks() {
		if check.Key != "engine_duckduckgo" {
			continue
		}
		if check.Status != "error" || check.Critical {
			t.Fatalf("search source health check = %#v, want noncritical error status", check)
		}
		return
	}
	t.Fatal("health response is missing the search source check")
}

func TestWidgetSourceHealthChecksExposeOnlyStatus(t *testing.T) {
	manager := widget.NewManager(nil)
	manager.RegisterFetcher(widget.NewNewsFetcher(nil))
	sourceIDs := manager.HealthSourceNames()
	if len(sourceIDs) != 2 {
		t.Fatalf("widget source IDs = %v, want the two default news feeds", sourceIDs)
	}
	for _, id := range sourceIDs {
		sourcehealth.ClearFailure(id)
		sourcehealth.RecordFailure(id, "gone", 410, "https://feed.example.test/rss")
		t.Cleanup(func() { sourcehealth.ClearFailure(id) })
	}

	registry := newHealthRegistry(&Server{widgetManager: manager})
	checks := registry.Checks()
	for _, id := range sourceIDs {
		found := false
		for _, check := range checks {
			if check.Key != id {
				continue
			}
			found = true
			if check.Status != "error" || check.Critical {
				t.Errorf("source health check = %#v, want noncritical error status", check)
			}
		}
		if !found {
			t.Errorf("health response is missing source check %q", id)
		}
	}

	for _, id := range sourceIDs {
		sourcehealth.ClearFailure(id)
	}
	registry.Refresh()
	for _, check := range registry.Checks() {
		for _, id := range sourceIDs {
			if check.Key == id && check.Status != "ok" {
				t.Errorf("recovered source check %q status = %q, want ok", id, check.Status)
			}
		}
	}
}
