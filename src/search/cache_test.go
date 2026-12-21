package search

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/model"
)

func TestResultCacheProbeWritesReadsAndRemovesProbeKey(t *testing.T) {
	backend := cache.NewMemoryCache(10, time.Minute)
	defer func() {
		if err := backend.Close(); err != nil {
			t.Errorf("close cache backend: %v", err)
		}
	}()
	resultCache := NewResultCache(backend, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := resultCache.Probe(ctx); err != nil {
		t.Fatalf("Probe(): %v", err)
	}
	if exists, err := backend.Exists(context.Background(), "healthz:probe"); err != nil {
		t.Fatalf("Exists(healthz:probe): %v", err)
	} else if exists {
		t.Fatal("health probe key remains after successful probe")
	}
}

type cacheMetricsRecorder struct {
	mu     sync.Mutex
	hits   []string
	misses []string
}

func (r *cacheMetricsRecorder) RecordCacheHit(name string) {
	r.mu.Lock()
	r.hits = append(r.hits, name)
	r.mu.Unlock()
}

func (r *cacheMetricsRecorder) RecordCacheMiss(name string) {
	r.mu.Lock()
	r.misses = append(r.misses, name)
	r.mu.Unlock()
}

// newTestCache creates a ResultCache backed by a fast in-memory cache for tests.
func newTestCache(ttl time.Duration) *ResultCache {
	if ttl <= 0 {
		ttl = time.Minute
	}
	backend := cache.NewMemoryCache(1000, ttl)
	return NewResultCache(backend, ttl)
}

func TestNewResultCache(t *testing.T) {
	rc := newTestCache(5 * time.Minute)
	if rc == nil {
		t.Fatal("NewResultCache() returned nil")
	}
	if rc.ttl != 5*time.Minute {
		t.Errorf("ttl = %v, want 5m", rc.ttl)
	}
}

func TestNewResultCacheDefaults(t *testing.T) {
	// Zero TTL should default to 5 minutes
	backend := cache.NewMemoryCache(1000, 0)
	rc := NewResultCache(backend, 0)
	if rc.ttl != 5*time.Minute {
		t.Errorf("default ttl = %v, want 5m", rc.ttl)
	}
}

func TestNewResultCacheNilBackend(t *testing.T) {
	rc := NewResultCache(nil, time.Minute)
	if rc == nil {
		t.Fatal("NewResultCache() with nil backend returned nil")
	}
	// Should behave as disabled (Get returns nil, Set is no-op)
	rc.StoreSearchResults("key1", &model.SearchResults{Query: "test"})
	if rc.GetCachedSearchResults("key1") != nil {
		t.Error("nil backend should not cache anything")
	}
}

func TestResultCacheSetGet(t *testing.T) {
	rc := newTestCache(time.Minute)

	results := &model.SearchResults{
		Query:   "test",
		Results: []model.SearchResult{{URL: "https://example.com", Title: "Test"}},
	}

	rc.StoreSearchResults("key1", results)

	got := rc.GetCachedSearchResults("key1")
	if got == nil {
		t.Fatal("Get() returned nil for existing key")
	}
	if got.Query != "test" {
		t.Errorf("Query = %q, want test", got.Query)
	}
	if len(got.Results) != 1 {
		t.Errorf("Results count = %d, want 1", len(got.Results))
	}
}

func TestResultCacheRevalidatesLegacyDestinationURLs(t *testing.T) {
	rc := newTestCache(time.Minute)
	results := &model.SearchResults{
		Query:        "fixture",
		TotalResults: 2,
		Results: []model.SearchResult{
			{Title: "Broken local route", URL: "/go/v1/encrypted-token"},
			{Title: "Valid destination", URL: "https://example.com/path"},
		},
	}
	for _, entry := range []struct {
		name  string
		value any
	}{
		{name: "enveloped", value: cachedSearchResults{SavedAt: time.Now().UTC(), Results: results}},
		{name: "legacy-raw", value: results},
	} {
		t.Run(entry.name, func(t *testing.T) {
			encoded, err := json.Marshal(entry.value)
			if err != nil {
				t.Fatalf("marshal cache entry: %v", err)
			}
			if err := rc.backend.SetCacheValue(context.Background(), cacheKey(entry.name), encoded, time.Minute); err != nil {
				t.Fatalf("store cache entry: %v", err)
			}

			got := rc.GetCachedSearchResults(entry.name)
			if got == nil {
				t.Fatal("cached results are missing")
			}
			if len(got.Results) != 1 || got.Results[0].URL != "https://example.com/path" {
				t.Fatalf("cached results = %#v, want only the valid destination", got.Results)
			}
			if got.TotalResults != 1 {
				t.Fatalf("cached total results = %d, want 1", got.TotalResults)
			}
		})
	}
}

func TestResultCacheReportsBoundedMetricsLabels(t *testing.T) {
	rc := newTestCache(time.Minute)
	metrics := &cacheMetricsRecorder{}
	rc.SetMetrics(metrics)
	rc.GetCachedSearchResults("query-hash-is-not-a-label")
	rc.StoreSearchResults("another-query-hash", &model.SearchResults{Query: "private query"})
	rc.GetCachedSearchResults("another-query-hash")

	metrics.mu.Lock()
	defer metrics.mu.Unlock()
	if len(metrics.misses) != 1 || metrics.misses[0] != "search" {
		t.Fatalf("miss labels = %#v, want [search]", metrics.misses)
	}
	if len(metrics.hits) != 1 || metrics.hits[0] != "search" {
		t.Fatalf("hit labels = %#v, want [search]", metrics.hits)
	}
}

func TestResultCacheGetNotFound(t *testing.T) {
	rc := newTestCache(time.Minute)

	got := rc.GetCachedSearchResults("nonexistent")
	if got != nil {
		t.Error("Get() should return nil for nonexistent key")
	}
}

func TestResultCacheGetExpired(t *testing.T) {
	rc := newTestCache(10 * time.Millisecond)

	results := &model.SearchResults{Query: "test"}
	rc.StoreSearchResults("key1", results)

	time.Sleep(50 * time.Millisecond)

	got := rc.GetCachedSearchResults("key1")
	if got != nil {
		t.Error("Get() should return nil for expired item")
	}
}

func TestResultCacheGetStaleAfterFreshExpiry(t *testing.T) {
	rc := newTestCache(10 * time.Millisecond)

	results := &model.SearchResults{Query: "test"}
	rc.StoreSearchResults("key1", results)

	time.Sleep(25 * time.Millisecond)

	fresh := rc.GetCachedSearchResults("key1")
	if fresh != nil {
		t.Fatal("fresh cache entry should have expired")
	}

	stale, age := rc.GetStale("key1")
	if stale == nil {
		t.Fatal("expected stale cache entry to remain available")
	}
	if stale.Query != "test" {
		t.Fatalf("stale query = %q, want test", stale.Query)
	}
	if age < 0 {
		t.Fatalf("stale age = %v, want >= 0", age)
	}
}

func TestResultCacheDelete(t *testing.T) {
	rc := newTestCache(time.Minute)

	results := &model.SearchResults{Query: "test"}
	rc.StoreSearchResults("key1", results)

	rc.DeleteCachedSearchResults("key1")

	got := rc.GetCachedSearchResults("key1")
	if got != nil {
		t.Error("Get() should return nil after Delete()")
	}
}

func TestResultCacheDeleteNonExistent(t *testing.T) {
	rc := newTestCache(time.Minute)
	// Should not panic
	rc.DeleteCachedSearchResults("nonexistent")
}

func TestResultCacheClear(t *testing.T) {
	rc := newTestCache(time.Minute)

	rc.StoreSearchResults("key1", &model.SearchResults{Query: "test1"})
	rc.StoreSearchResults("key2", &model.SearchResults{Query: "test2"})

	rc.Clear()

	if rc.GetCachedSearchResults("key1") != nil {
		t.Error("Get() should return nil after Clear()")
	}
	if rc.GetCachedSearchResults("key2") != nil {
		t.Error("Get() should return nil after Clear()")
	}
}

func TestResultCacheClearResetsStats(t *testing.T) {
	rc := newTestCache(time.Minute)

	rc.StoreSearchResults("key1", &model.SearchResults{Query: "test"})
	// hit
	rc.GetCachedSearchResults("key1")
	// miss
	rc.GetCachedSearchResults("nonexistent")

	rc.Clear()

	stats := rc.Stats()
	if stats.Hits != 0 || stats.Misses != 0 {
		t.Errorf("Clear should reset stats, Hits=%d, Misses=%d", stats.Hits, stats.Misses)
	}
}

func TestResultCacheStats(t *testing.T) {
	rc := newTestCache(time.Minute)

	rc.StoreSearchResults("key1", &model.SearchResults{Query: "test"})

	// hit
	rc.GetCachedSearchResults("key1")
	// hit
	rc.GetCachedSearchResults("key1")
	// miss
	rc.GetCachedSearchResults("nonexistent")

	stats := rc.Stats()

	if stats.Hits != 2 {
		t.Errorf("stats.Hits = %d, want 2", stats.Hits)
	}
	if stats.Misses != 1 {
		t.Errorf("stats.Misses = %d, want 1", stats.Misses)
	}
	expectedHitRate := 2.0 / 3.0
	if stats.HitRate < expectedHitRate-0.01 || stats.HitRate > expectedHitRate+0.01 {
		t.Errorf("stats.HitRate = %f, want %f", stats.HitRate, expectedHitRate)
	}
}

func TestResultCacheStatsZeroTotal(t *testing.T) {
	rc := newTestCache(time.Minute)

	stats := rc.Stats()
	if stats.HitRate != 0 {
		t.Errorf("HitRate with no gets = %f, want 0", stats.HitRate)
	}
}

func TestResultCacheSetOverwrite(t *testing.T) {
	rc := newTestCache(time.Minute)

	rc.StoreSearchResults("key1", &model.SearchResults{Query: "original"})
	rc.StoreSearchResults("key1", &model.SearchResults{Query: "updated"})

	got := rc.GetCachedSearchResults("key1")
	if got.Query != "updated" {
		t.Errorf("Set should overwrite, Query = %q, want 'updated'", got.Query)
	}
}

func TestResultCacheSetWithEmptyResults(t *testing.T) {
	rc := newTestCache(time.Minute)

	results := &model.SearchResults{
		Query:   "test",
		Results: []model.SearchResult{},
	}
	rc.StoreSearchResults("key1", results)

	got := rc.GetCachedSearchResults("key1")
	if got == nil {
		t.Fatal("Should be able to cache empty results")
	}
	if len(got.Results) != 0 {
		t.Errorf("Results count = %d, want 0", len(got.Results))
	}
}

func TestResultCacheStatsAfterOperations(t *testing.T) {
	rc := newTestCache(time.Minute)

	rc.StoreSearchResults("key1", &model.SearchResults{Query: "test1"})
	rc.StoreSearchResults("key2", &model.SearchResults{Query: "test2"})
	// hit
	rc.GetCachedSearchResults("key1")
	// hit
	rc.GetCachedSearchResults("key2")
	// miss
	rc.GetCachedSearchResults("key3")
	// miss
	rc.GetCachedSearchResults("key4")
	rc.DeleteCachedSearchResults("key1")
	// miss (after delete)
	rc.GetCachedSearchResults("key1")

	stats := rc.Stats()

	if stats.Hits != 2 {
		t.Errorf("Hits = %d, want 2", stats.Hits)
	}
	if stats.Misses != 3 {
		t.Errorf("Misses = %d, want 3", stats.Misses)
	}
}

func TestCacheStatsStruct(t *testing.T) {
	stats := CacheStats{
		Hits:    200,
		Misses:  50,
		HitRate: 0.8,
	}

	if stats.Hits != 200 {
		t.Errorf("Hits = %d, want 200", stats.Hits)
	}
	if stats.HitRate != 0.8 {
		t.Errorf("HitRate = %f, want 0.8", stats.HitRate)
	}
}

func TestCacheKeyFormat(t *testing.T) {
	key := cacheKey("abc123")
	if key != cache.Key("search", "abc123") {
		t.Errorf("cacheKey = %q, want versioned search key", key)
	}
}
