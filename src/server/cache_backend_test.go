package server

import (
	"context"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/search"
)

func TestDefaultCacheConfigurationCreatesProbeableMemoryBackend(t *testing.T) {
	cfg := config.DefaultServerConfig()
	if cfg.Server.Cache.Type != "memory" {
		t.Fatalf("default cache type = %q, want memory", cfg.Server.Cache.Type)
	}
	backend := newMemoryCacheBackend(cfg.Server.Cache.TTL)
	defer func() {
		if err := backend.Close(); err != nil {
			t.Errorf("close memory cache: %v", err)
		}
	}()
	resultCache := search.NewResultCache(backend, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := resultCache.Probe(ctx); err != nil {
		t.Fatalf("default memory cache probe failed: %v", err)
	}
	if exists, err := backend.Exists(context.Background(), "healthz:probe"); err != nil {
		t.Fatalf("probe key existence check failed: %v", err)
	} else if exists {
		t.Fatal("default memory cache retains the health probe key")
	}
}

func TestCacheNoneDisablesSearchResultsAndKeepsHealthProbe(t *testing.T) {
	if searchResultCachingEnabled("none") {
		t.Fatal("cache type none must disable search-result caching")
	}
	aggregator := search.NewAggregator(nil, search.AggregatorConfig{
		CacheEnabled: searchResultCachingEnabled("none"),
	})
	if aggregator.Cache() != nil {
		t.Fatal("cache type none unexpectedly created a search-result cache")
	}

	probeBackend := newMemoryCacheBackend(60)
	defer func() {
		if err := probeBackend.Close(); err != nil {
			t.Errorf("close local health probe backend: %v", err)
		}
	}()
	registry := newHealthRegistry(&Server{cacheProbeBackend: search.NewResultCache(probeBackend, time.Second)})
	registry.RefreshCore()
	for _, check := range registry.CoreChecks() {
		if check.Key == "cache" {
			if check.Status != "ok" {
				t.Fatalf("health cache probe = %q, want ok with local memory backend", check.Status)
			}
			return
		}
	}
	t.Fatal("health registry omitted the cache check")
}

func TestConfiguredCacheWithoutProbeBackendReportsFailure(t *testing.T) {
	registry := newHealthRegistry(&Server{})
	registry.RefreshCore()
	for _, check := range registry.CoreChecks() {
		if check.Key == "cache" {
			if check.Status != "error" {
				t.Fatalf("health cache check = %q, want error when configured backend cannot be initialized", check.Status)
			}
			return
		}
	}
	t.Fatal("health registry omitted the cache check")
}
