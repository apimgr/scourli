package widget

import (
	"sync"
	"time"
)

// CacheItem represents a cached item with expiration
type CacheItem struct {
	Data      *WidgetData
	ExpiresAt time.Time
}

// Cache provides thread-safe caching for widget data
type Cache struct {
	mu       sync.RWMutex
	close    sync.Once
	items    map[string]*CacheItem
	lastGood map[string]*WidgetData
	stop     chan struct{}
}

// NewCache creates a new cache instance
func NewCache() *Cache {
	c := &Cache{
		items:    make(map[string]*CacheItem),
		lastGood: make(map[string]*WidgetData),
		stop:     make(chan struct{}),
	}

	// Start cleanup goroutine
	go c.cleanup()

	return c
}

// Close stops the cleanup goroutine
func (c *Cache) Close() {
	c.close.Do(func() { close(c.stop) })
}

// Get retrieves an item from the cache
func (c *Cache) GetCachedWidgetData(key string) (*WidgetData, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	item, ok := c.items[key]
	if !ok {
		return nil, false
	}

	// Check if expired
	if time.Now().After(item.ExpiresAt) {
		return nil, false
	}

	return item.Data, true
}

// GetLastGoodWidgetData returns the latest successful result, even after its
// ordinary cache TTL has expired.
func (c *Cache) GetLastGoodWidgetData(key string) (*WidgetData, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	data, ok := c.lastGood[key]
	return data, ok
}

// maxCacheItems bounds the widget cache. Keys embed user-controlled params
// (query, text, word — see buildCacheKey), so an unbounded map lets any
// client grow memory indefinitely with unique parameters. On overflow the
// expired entries are dropped first, then arbitrary (map-order) extras.
const maxCacheItems = 10000

// Set stores an item in the cache with TTL
func (c *Cache) StoreWidgetData(key string, data *WidgetData, ttl time.Duration) {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	// Bound memory: drop expired entries, then evict to stay under the cap.
	if len(c.items) >= maxCacheItems {
		now := time.Now()
		for k, item := range c.items {
			if now.After(item.ExpiresAt) {
				delete(c.items, k)
			}
		}
		for k := range c.items {
			if len(c.items) < maxCacheItems {
				break
			}
			delete(c.items, k)
		}
	}

	c.items[key] = &CacheItem{
		Data:      data,
		ExpiresAt: time.Now().Add(ttl),
	}
	if c.lastGood == nil {
		c.lastGood = make(map[string]*WidgetData)
	}
	if len(c.lastGood) >= maxCacheItems {
		if _, exists := c.lastGood[key]; !exists {
			for staleKey := range c.lastGood {
				delete(c.lastGood, staleKey)
				break
			}
		}
	}
	c.lastGood[key] = data
}

// Delete removes an item from the cache
func (c *Cache) DeleteCachedWidgetData(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.items, key)
	delete(c.lastGood, key)
}

// Clear removes all items from the cache
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.items = make(map[string]*CacheItem)
	c.lastGood = make(map[string]*WidgetData)
}

// cleanup periodically removes expired items
func (c *Cache) cleanup() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			c.removeExpired()
		case <-c.stop:
			return
		}
	}
}

// removeExpired removes all expired items from the cache
func (c *Cache) removeExpired() {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	for key, item := range c.items {
		if now.After(item.ExpiresAt) {
			delete(c.items, key)
		}
	}
}

// Size returns the number of items in the cache
func (c *Cache) Size() int {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return len(c.items)
}

// Keys returns all keys in the cache
func (c *Cache) Keys() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	keys := make([]string, 0, len(c.items))
	for k := range c.items {
		keys = append(keys, k)
	}
	return keys
}
