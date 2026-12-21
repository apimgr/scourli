package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/instant"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
)

func TestHandleSearchRendersInstantAnswersForEveryCategory(t *testing.T) {
	categories := []string{"general", "images", "videos", "news", "maps", "files", "music", "science", "it", "social"}
	for _, category := range categories {
		t.Run(category, func(t *testing.T) {
			server := newTestServer(t)
			previousAggregator := server.aggregator
			previousInstantManager := server.instantManager
			engineConfig := model.NewEngineConfig("instant-category-fixture")
			engineConfig.Categories = categories
			capture := &queryCaptureEngine{BaseEngine: search.NewBaseEngine(engineConfig), queries: make(chan model.Query, 1)}
			server.aggregator = search.NewAggregator([]search.Engine{capture}, search.AggregatorConfig{})
			server.instantManager = instant.NewManager(nil)
			t.Cleanup(func() {
				server.aggregator = previousAggregator
				server.instantManager = previousInstantManager
			})

			request := httptest.NewRequest(http.MethodGet, "/search?q=%232+%2B+2&category="+category, nil)
			response := httptest.NewRecorder()
			server.handleSearch(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("handleSearch status = %d, want %d; body: %s", response.Code, http.StatusOK, response.Body.String())
			}
			if body := response.Body.String(); !strings.Contains(body, `class="instant-answer-box"`) || !strings.Contains(body, `data-type="math"`) || !strings.Contains(body, "4") {
				t.Fatalf("category %q response lacks the math instant answer: %s", category, body)
			}
			if query := <-capture.queries; query.Category != model.ParseCategory(category) {
				t.Errorf("search category = %q, want %q", query.Category, model.ParseCategory(category))
			}
		})
	}
}
