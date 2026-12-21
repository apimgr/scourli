// Package main provides CLI cache configuration and implementation
// Per AI.md PART 32: Cache configuration (lines 42756-42760)
package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/client/clicfg"
	"github.com/apimgr/scourli/src/client/path"
	"github.com/apimgr/scourli/src/config"
)

// CacheConfig holds cache configuration
// Per AI.md PART 32 lines 42756-42760
type CacheConfig struct {
	// Enable response caching (default: true)
	Enabled bool
	// Cache TTL in seconds (default: 300 = 5 minutes)
	TTL int
	// Max cache size in MB (default: 100)
	MaxSize int
}

// GetCacheConfig returns cache configuration from the config store
func GetCacheConfig() CacheConfig {
	return CacheConfig{
		Enabled: clicfg.GetBool("cache.enabled"),
		TTL:     cacheTTLSeconds(clicfg.GetString("cache.ttl")),
		MaxSize: cacheSizeMB(clicfg.GetString("cache.max_size")),
	}
}

func cacheTTLSeconds(value string) int {
	if value == "" {
		return clicfg.GetInt("cache.ttl")
	}
	seconds, err := config.ParseDuration(value)
	if err != nil || seconds < 0 {
		return 0
	}
	return seconds
}

func cacheSizeMB(value string) int {
	if value == "" {
		size := clicfg.GetInt("cache.max_size")
		if size < 0 || int64(size) > maxCacheSizeMB() {
			return 0
		}
		return size
	}
	value = strings.TrimSpace(strings.ToUpper(value))
	unit := int64(1)
	for suffix, multiplier := range map[string]int64{"MB": 1, "GB": 1024} {
		if strings.HasSuffix(value, suffix) {
			value = strings.TrimSpace(strings.TrimSuffix(value, suffix))
			unit = multiplier
			break
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 || n > maxCacheSizeMB()/unit || n > int64(^uint(0)>>1)/unit {
		return 0
	}
	return int(n * unit)
}

func maxCacheSizeMB() int64 {
	return int64(^uint64(0)>>1) / (1024 * 1024)
}

// CacheEntry represents a cached item
type CacheEntry struct {
	Data      []byte    `json:"data"`
	ExpiresAt time.Time `json:"expires_at"`
}

// CLICache provides in-memory and file-based caching for CLI responses
// Per AI.md PART 32: Response caching for performance
type CLICache struct {
	mu     sync.RWMutex
	memory map[string]CacheEntry
	ttl    time.Duration
	// bytes
	maxSize   int64
	cacheDir  string
	enabled   bool
	totalSize int64
	diskSize  int64
}

var (
	cliCache     *CLICache
	cliCacheOnce sync.Once
)

// InitCache initializes the CLI cache
func InitCache() error {
	cfg := GetCacheConfig()

	// Default TTL is 300 seconds (5 minutes)
	ttl := cfg.TTL
	if ttl == 0 {
		ttl = 300
	}

	// Default max size is 100 MB
	maxSize := cfg.MaxSize
	if maxSize == 0 {
		maxSize = 100
	}

	// Default enabled is true
	enabled := cfg.Enabled
	if !clicfg.IsSet("cache.enabled") {
		enabled = true
	}

	cacheDir, err := path.CacheDir()
	if err != nil {
		return fmt.Errorf("resolve cache dir: %w", err)
	}

	cliCacheOnce.Do(func() {
		cliCache = &CLICache{
			memory: make(map[string]CacheEntry),
			ttl:    time.Duration(ttl) * time.Second,
			// MB to bytes
			maxSize:  int64(maxSize) * 1024 * 1024,
			cacheDir: cacheDir,
			enabled:  enabled,
		}
	})

	// Ensure cache directory exists
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return err
	}
	cliCache.mu.Lock()
	cliCache.reconcileDiskCache()
	cliCache.mu.Unlock()

	return nil
}

// Cache returns the CLI cache instance
func Cache() *CLICache {
	if cliCache == nil {
		if err := InitCache(); err != nil {
			slog.Error("failed to initialize CLI cache", "error", err)
		}
	}
	return cliCache
}

// Get retrieves a cached value
func (c *CLICache) GetCLIResponseCache(key string) ([]byte, bool) {
	if !c.enabled {
		return nil, false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// Check memory cache first
	if entry, ok := c.memory[key]; ok {
		if time.Now().Before(entry.ExpiresAt) {
			return entry.Data, true
		}
		// Expired - will be cleaned up later
	}

	// Check file cache
	return c.getFromFile(key)
}

// Set stores a value in cache
func (c *CLICache) StoreCLIResponseCache(key string, data []byte) {
	c.StoreCLIResponseCacheWithTTL(key, data, c.ttl)
}

// StoreCLIResponseCacheWithTTL stores a response without extending its
// server-declared freshness lifetime beyond the configured cache TTL.
func (c *CLICache) StoreCLIResponseCacheWithTTL(key string, data []byte, ttl time.Duration) {
	if !c.enabled {
		return
	}
	if ttl <= 0 {
		return
	}
	if c.ttl > 0 && ttl > c.ttl {
		ttl = c.ttl
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	dataSize := int64(len(data))
	if dataSize > c.maxSize {
		return
	}
	if previous, exists := c.memory[key]; exists {
		c.totalSize -= int64(len(previous.Data))
	}
	if c.totalSize+dataSize > c.maxSize {
		c.evictOldest(dataSize)
	}
	if c.totalSize+dataSize > c.maxSize {
		return
	}

	entry := CacheEntry{
		Data:      append([]byte(nil), data...),
		ExpiresAt: time.Now().Add(ttl),
	}

	c.memory[key] = entry
	c.totalSize += dataSize

	// Also persist to file for larger responses
	// > 1KB
	if len(data) > 1024 {
		c.saveToFile(key, entry)
	} else {
		c.deleteFile(key)
	}
}

// Delete removes a cached value
func (c *CLICache) DeleteCLIResponseCache(key string) {
	if !c.enabled {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if entry, ok := c.memory[key]; ok {
		c.totalSize -= int64(len(entry.Data))
		delete(c.memory, key)
	}

	// Remove from file cache
	c.deleteFile(key)
}

// Clear removes all cached values
func (c *CLICache) Clear() {
	if !c.enabled {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.memory = make(map[string]CacheEntry)
	c.totalSize = 0
	c.diskSize = 0

	// Clear file cache
	if err := os.RemoveAll(c.cacheDir); err != nil {
		slog.Warn("failed to clear CLI cache directory", "error", err)
	}
	if err := os.MkdirAll(c.cacheDir, 0700); err != nil {
		slog.Warn("failed to recreate CLI cache directory", "error", err)
	}
}

// Cleanup removes expired entries
func (c *CLICache) Cleanup() {
	if !c.enabled {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	for key, entry := range c.memory {
		if now.After(entry.ExpiresAt) {
			c.totalSize -= int64(len(entry.Data))
			delete(c.memory, key)
			c.deleteFile(key)
		}
	}
}

// evictOldest removes oldest entries to make room for new data
func (c *CLICache) evictOldest(needed int64) {
	// Simple eviction: remove oldest by expiration time
	for c.totalSize+needed > c.maxSize && len(c.memory) > 0 {
		var oldestKey string
		var oldestTime time.Time
		first := true

		for key, entry := range c.memory {
			if first || entry.ExpiresAt.Before(oldestTime) {
				oldestKey = key
				oldestTime = entry.ExpiresAt
				first = false
			}
		}

		if oldestKey != "" {
			entry := c.memory[oldestKey]
			c.totalSize -= int64(len(entry.Data))
			delete(c.memory, oldestKey)
			c.deleteFile(oldestKey)
		}
	}
}

// getFromFile retrieves cached data from file
func (c *CLICache) getFromFile(key string) ([]byte, bool) {
	filePath := c.cacheFilePath(key)
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, false
	}

	var entry CacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, false
	}

	if time.Now().After(entry.ExpiresAt) {
		c.deleteFile(key)
		return nil, false
	}

	return entry.Data, true
}

// saveToFile persists cache entry to file
func (c *CLICache) saveToFile(key string, entry CacheEntry) {
	filePath := c.cacheFilePath(key)
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	if int64(len(data)) > c.maxSize {
		return
	}
	c.deleteFile(key)
	c.trimDiskCache(filePath, int64(len(data)))
	if c.diskSize+int64(len(data)) > c.maxSize {
		return
	}
	if err := os.WriteFile(filePath, data, 0600); err != nil {
		slog.Warn("failed to persist CLI cache entry", "error", err)
		return
	}
	c.diskSize += int64(len(data))
}

// deleteFile removes a cache file
func (c *CLICache) deleteFile(key string) {
	filePath := c.cacheFilePath(key)
	if info, err := os.Stat(filePath); err == nil {
		c.diskSize -= info.Size()
		if c.diskSize < 0 {
			c.diskSize = 0
		}
	}
	if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
		slog.Warn("failed to remove CLI cache entry", "error", err)
	}
}

type diskCacheFile struct {
	path    string
	modTime time.Time
	size    int64
}

func (c *CLICache) reconcileDiskCache() {
	files, err := os.ReadDir(c.cacheDir)
	if err != nil {
		slog.Warn("failed to inspect CLI cache directory", "error", err)
		return
	}
	entries := make([]diskCacheFile, 0, len(files))
	c.diskSize = 0
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".cache" {
			continue
		}
		path := filepath.Join(c.cacheDir, file.Name())
		info, err := file.Info()
		if err != nil {
			continue
		}
		var entry CacheEntry
		data, readErr := os.ReadFile(path)
		if readErr == nil && json.Unmarshal(data, &entry) != nil {
			if removeErr := os.Remove(path); removeErr != nil && !os.IsNotExist(removeErr) {
				slog.Warn("failed to remove invalid CLI cache entry", "error", removeErr)
			}
			continue
		}
		if readErr == nil && time.Now().After(entry.ExpiresAt) {
			if removeErr := os.Remove(path); removeErr != nil && !os.IsNotExist(removeErr) {
				slog.Warn("failed to remove expired CLI cache entry", "error", removeErr)
			}
			continue
		}
		entries = append(entries, diskCacheFile{path: path, modTime: info.ModTime(), size: info.Size()})
		c.diskSize += info.Size()
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].modTime.Before(entries[j].modTime) })
	for _, entry := range entries {
		if c.diskSize <= c.maxSize {
			break
		}
		if err := os.Remove(entry.path); err != nil && !os.IsNotExist(err) {
			slog.Warn("failed to trim CLI cache directory", "error", err)
			continue
		}
		c.diskSize -= entry.size
	}
}

func (c *CLICache) trimDiskCache(excludedPath string, needed int64) {
	if c.diskSize+needed <= c.maxSize {
		return
	}
	files, err := os.ReadDir(c.cacheDir)
	if err != nil {
		return
	}
	entries := make([]diskCacheFile, 0, len(files))
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".cache" {
			continue
		}
		path := filepath.Join(c.cacheDir, file.Name())
		if path == excludedPath {
			continue
		}
		info, err := file.Info()
		if err != nil {
			continue
		}
		entries = append(entries, diskCacheFile{path: path, modTime: info.ModTime(), size: info.Size()})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].modTime.Before(entries[j].modTime) })
	for _, entry := range entries {
		if c.diskSize+needed <= c.maxSize {
			break
		}
		if err := os.Remove(entry.path); err != nil && !os.IsNotExist(err) {
			slog.Warn("failed to trim CLI cache entry", "error", err)
			continue
		}
		c.diskSize -= entry.size
		if c.diskSize < 0 {
			c.diskSize = 0
		}
	}
}

// cacheFilePath returns the file path for a cache key
func (c *CLICache) cacheFilePath(key string) string {
	// Use a hash of the key to avoid filesystem issues
	hash := simpleHash(key)
	return filepath.Join(c.cacheDir, hash+".cache")
}

// simpleHash creates a simple hash of a string
func simpleHash(s string) string {
	h := uint32(0)
	for _, c := range s {
		h = h*31 + uint32(c)
	}
	return fmt.Sprintf("%08x", h)
}
