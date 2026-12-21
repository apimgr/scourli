package graphql

import (
	"context"
	"time"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/direct"
	"github.com/apimgr/scourli/src/health"
	"github.com/apimgr/scourli/src/instant"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
	"github.com/apimgr/scourli/src/search/engine"
	"github.com/apimgr/scourli/src/widget"
	"github.com/go-chi/chi/v5"
	gql "github.com/graphql-go/graphql"
)

type graphqlTestEngine struct{ config *model.EngineConfig }

type graphqlTestHealthProvider struct{ mode string }

func (provider graphqlTestHealthProvider) HealthSnapshot() api.HealthSnapshot {
	return api.HealthSnapshot{
		Status:     "healthy",
		Project:    api.ProjectInfo{Name: "Fixture Search", Tagline: "Private search", Description: "GraphQL fixture"},
		Version:    config.Version,
		GoVersion:  "go-test",
		Build:      api.BuildInfo{Commit: "fixture", Date: "2026-12-03T00:00:00Z"},
		Uptime:     "1s",
		Mode:       provider.mode,
		DBType:     "unknown",
		DBLocality: "unknown",
		Timestamp:  time.Date(2026, time.December, 3, 0, 0, 0, 0, time.UTC),
		Features: api.FeaturesInfo{
			Tor:   api.TorInfo{State: "disabled", Status: "disabled"},
			I2P:   api.I2PInfo{State: "disabled", Status: "disabled"},
			GeoIP: "active",
		},
		Checks: api.ChecksInfo{
			Database: "ok", Cache: "ok", Disk: "ok", Scheduler: "ok",
			Extra: []health.Check{{Key: "search_engine", Status: "ok"}},
		},
		StatsExtra: []health.Stat{{Key: "engines", Value: 2}},
	}
}

func (e graphqlTestEngine) Name() string                                  { return e.config.Name }
func (e graphqlTestEngine) DisplayName() string                           { return e.config.DisplayName }
func (e graphqlTestEngine) IsEnabled() bool                               { return true }
func (e graphqlTestEngine) GetPriority() int                              { return 1 }
func (e graphqlTestEngine) SupportsCategory(category model.Category) bool { return true }
func (e graphqlTestEngine) GetConfig() *model.EngineConfig                { return e.config }
func (e graphqlTestEngine) Search(_ context.Context, query *model.Query) ([]model.SearchResult, error) {
	return []model.SearchResult{{Title: "Fixture result", URL: "https://example.test/", Content: query.Text, Engine: e.config.Name, Category: query.Category, Thumbnail: "https://images.example.test/thumb.jpg", ImageURL: "https://images.example.test/full.jpg", ImageWidth: 800, ImageHeight: 600, ImageFormat: "jpg", FileSize: 4096, Duration: 634, ViewCount: 1000, Author: "Fixture Channel", EmbedURL: "https://www.youtube-nocookie.com/embed/fixture"}}, nil
}

func testGraphQLDependencies() Dependencies {
	engineConfig := model.NewEngineConfig("fixture")
	fixture := graphqlTestEngine{config: engineConfig}
	aggregator := search.NewAggregatorSimple([]search.Engine{fixture}, 0)
	dependencies := Dependencies{
		Aggregator: aggregator,
		Direct:     direct.NewManager(),
		Instant:    instant.NewManager(nil),
		Widgets:    widget.NewManager(nil),
		Preferences: func() interface{} {
			return map[string]interface{}{"storage": "client-side", "fields": []string{"theme"}}
		},
		Autocomplete: func(_ context.Context, query string) []string {
			return []string{query + " fixture"}
		},
		RelatedSearches: func(_ context.Context, query string, limit int) ([]string, error) {
			return []string{query + " guide", query + " examples"}[:min(limit, 2)], nil
		},
		EngineInventory: func() []api.EngineInfo {
			return []api.EngineInfo{{ID: "fixture", Name: "Fixture", Enabled: true, Categories: []string{"general"}}}
		},
	}
	dependencies.API = newGraphQLTestAPI(config.DefaultServerConfig(), dependencies)
	return dependencies
}

func newGraphQLTestAPI(cfg *config.ServerConfig, dependencies Dependencies) *api.Handler {
	if cfg == nil {
		cfg = config.DefaultServerConfig()
	}
	engineConfig := model.NewEngineConfig("fixture")
	registry := engine.NewRegistry()
	registry.Register(graphqlTestEngine{config: engineConfig})
	googleConfig := model.NewEngineConfig("google")
	googleConfig.Enabled = true
	registry.Register(graphqlTestEngine{config: googleConfig})
	apiHandler := api.NewHandler(cfg, registry, dependencies.Aggregator)
	apiHandler.SetDirectManager(dependencies.Direct)
	apiHandler.SetInstantManager(dependencies.Instant)
	apiHandler.SetWidgetManager(dependencies.Widgets)
	apiHandler.SetHealthProvider(graphqlTestHealthProvider{mode: cfg.Server.Mode})
	apiHandler.SetSecurityPagesProvider(graphqlTestSecurityPages{})
	apiHandler.SetSuggestionProviders(dependencies.Autocomplete, dependencies.RelatedSearches)
	apiHandler.SetThumbnailRewriter(dependencies.ThumbnailRewriter)
	apiHandler.RegisterRoutes(chi.NewRouter())
	return apiHandler
}

func testResolverParams(args map[string]interface{}) gql.ResolveParams {
	dependencies := testGraphQLDependencies()
	dependencies.API = nil
	ctx := context.WithValue(context.Background(), dependenciesContextKey{}, dependencies)
	return gql.ResolveParams{Context: ctx, Args: args}
}
