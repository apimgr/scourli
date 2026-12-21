package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/model"
)

// ResultCache wraps cache.Cache to store search results.
// It supports any backend: memory, Valkey, or Redis (PART 9).
// Cache keys follow the PART 9 naming convention: v1:search:{hash}
type ResultCache struct {
	backend  cache.Cache
	ttl      time.Duration
	staleTTL time.Duration
	hits     atomic.Int64
	misses   atomic.Int64
	metrics  CacheMetrics
}

// CacheMetrics is the bounded metrics surface used for search result caching.
type CacheMetrics interface {
	RecordCacheHit(cache string)
	RecordCacheMiss(cache string)
}

// BackendStats returns the configured backend's current size and cumulative
// eviction count for metrics collection. A nil backend is treated as disabled.
func (c *ResultCache) BackendStats(ctx context.Context) (*cache.Stats, error) {
	if c == nil || c.backend == nil {
		return nil, nil
	}
	return c.backend.Stats(ctx)
}

type cachedSearchResults struct {
	SavedAt time.Time            `json:"saved_at"`
	Results *model.SearchResults `json:"results"`
}

// NewResultCache creates a result cache backed by the given cache.Cache.
// If backend is nil a no-op cache is used (caching effectively disabled).
func NewResultCache(backend cache.Cache, ttl time.Duration) *ResultCache {
	if ttl <= 0 {
		// PART 9: page cache default
		ttl = 5 * time.Minute
	}
	return &ResultCache{
		backend:  backend,
		ttl:      ttl,
		staleTTL: staleCacheTTL(ttl),
	}
}

// SetMetrics attaches cache outcome metrics. The cache name is always the
// fixed "search" label; keys and query values are never exported.
func (c *ResultCache) SetMetrics(metrics CacheMetrics) {
	c.metrics = metrics
}

// Get retrieves cached results for a key.
func (c *ResultCache) GetCachedSearchResults(key string) *model.SearchResults {
	results, _, err := c.get(cacheKey(key))
	if err != nil {
		slog.Debug("search result cache read failed", "error", err)
		c.misses.Add(1)
		if c.metrics != nil {
			c.metrics.RecordCacheMiss("search")
		}
		return nil
	}
	c.hits.Add(1)
	if c.metrics != nil {
		c.metrics.RecordCacheHit("search")
	}
	return results
}

// Set stores results in the cache with the configured TTL.
func (c *ResultCache) StoreSearchResults(key string, results *model.SearchResults) {
	if c.backend == nil || results == nil {
		return
	}

	entry := cachedSearchResults{
		SavedAt: time.Now().UTC(),
		Results: results,
	}
	data, err := json.Marshal(entry)
	if err != nil {
		slog.Warn("failed to encode search results for cache", "error", err)
		return
	}

	if err := c.backend.SetCacheValue(context.Background(), cacheKey(key), data, c.ttl); err != nil {
		slog.Debug("failed to write search results cache entry", "error", err)
	}
	if err := c.backend.SetCacheValue(context.Background(), staleCacheKey(key), data, c.staleTTL); err != nil {
		slog.Debug("failed to write stale search results cache entry", "error", err)
	}
}

// Delete removes an item from the cache.
func (c *ResultCache) DeleteCachedSearchResults(key string) {
	if c.backend == nil {
		return
	}
	if err := c.backend.DeleteCacheValue(context.Background(), cacheKey(key)); err != nil {
		slog.Debug("failed to delete search results cache entry", "error", err)
	}
	if err := c.backend.DeleteCacheValue(context.Background(), staleCacheKey(key)); err != nil {
		slog.Debug("failed to delete stale search results cache entry", "error", err)
	}
}

// Clear removes all search result cache entries.
func (c *ResultCache) Clear() {
	if c.backend == nil {
		return
	}
	if err := c.backend.Clear(context.Background(), "v1:search:*"); err != nil {
		slog.Warn("failed to clear search result cache", "error", err)
	}
	c.hits.Store(0)
	c.misses.Store(0)
}

// CacheStats holds cache hit/miss statistics.
type CacheStats struct {
	Hits          int64   `json:"hits"`
	Misses        int64   `json:"misses"`
	HitRate       float64 `json:"hit_rate"`
	StaleTTLHours float64 `json:"stale_ttl_hours"`
}

// Stats returns cache hit/miss statistics.
func (c *ResultCache) Stats() CacheStats {
	hits := c.hits.Load()
	misses := c.misses.Load()
	total := hits + misses
	hitRate := float64(0)
	if total > 0 {
		hitRate = float64(hits) / float64(total)
	}
	return CacheStats{
		Hits:          hits,
		Misses:        misses,
		HitRate:       hitRate,
		StaleTTLHours: c.staleTTL.Hours(),
	}
}

// cacheKey returns the PART 9-compliant key: v1:search:{hash}
func cacheKey(hash string) string {
	return cache.Key("search", hash)
}

// Ping verifies the underlying cache backend responds per AI.md PART 13
// checks.cache. A nil backend (caching disabled) is healthy — it is a
// valid configured state, not a failure.
func (c *ResultCache) Ping(ctx context.Context) error {
	if c.backend == nil {
		return nil
	}
	return c.backend.Ping(ctx)
}

// Probe validates the configured backend with the canonical healthz:probe key.
func (c *ResultCache) Probe(ctx context.Context) (err error) {
	if c == nil || c.backend == nil {
		return nil
	}
	const key = "healthz:probe"
	value := []byte("search-health-probe")
	if err := c.backend.SetCacheValue(ctx, key, value, time.Second); err != nil {
		return err
	}
	defer func() {
		if cleanupErr := c.backend.DeleteCacheValue(ctx, key); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
	}()
	actual, err := c.backend.GetCacheValue(ctx, key)
	if err != nil {
		return err
	}
	if !bytes.Equal(actual, value) {
		return errors.New("cache probe value mismatch")
	}
	return nil
}

// GetStale retrieves the longer-lived fallback copy of cached results.
func (c *ResultCache) GetStale(key string) (*model.SearchResults, time.Duration) {
	results, savedAt, err := c.get(staleCacheKey(key))
	if err != nil || results == nil {
		if err != nil {
			slog.Debug("stale search result cache read failed", "error", err)
		}
		c.misses.Add(1)
		if c.metrics != nil {
			c.metrics.RecordCacheMiss("search")
		}
		return nil, 0
	}
	c.hits.Add(1)
	if c.metrics != nil {
		c.metrics.RecordCacheHit("search")
	}

	return results, time.Since(savedAt)
}

func (c *ResultCache) get(key string) (*model.SearchResults, time.Time, error) {
	if c.backend == nil {
		return nil, time.Time{}, errors.New("cache disabled")
	}

	data, err := c.backend.GetCacheValue(context.Background(), key)
	if err != nil {
		return nil, time.Time{}, err
	}

	var entry cachedSearchResults
	if err := json.Unmarshal(data, &entry); err == nil && entry.Results != nil {
		entry.Results.SanitizeResults()
		return entry.Results, entry.SavedAt, nil
	}

	var results model.SearchResults
	if err := json.Unmarshal(data, &results); err != nil {
		return nil, time.Time{}, err
	}
	results.SanitizeResults()

	return &results, time.Time{}, nil
}

func staleCacheKey(hash string) string {
	return cache.Key("search:stale", hash)
}

func staleCacheTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	if ttl < time.Hour {
		return time.Hour
	}
	return ttl * 12
}
