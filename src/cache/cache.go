package cache

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// Key builds a versioned, lowercase hierarchical cache key without embedding
// arbitrary input values in the key itself.
func Key(namespace string, values ...string) string {
	var normalized strings.Builder
	previousColon := false
	for _, char := range strings.ToLower(namespace) {
		switch {
		case char >= 'a' && char <= 'z', char >= '0' && char <= '9':
			normalized.WriteRune(char)
			previousColon = false
		case normalized.Len() > 0 && !previousColon:
			normalized.WriteByte(':')
			previousColon = true
		}
	}
	name := strings.Trim(normalized.String(), ":")
	if name == "" {
		name = "app"
	}
	hash := sha256.New()
	var length [8]byte
	for _, value := range values {
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write([]byte(value))
	}
	return "v1:" + name + ":" + hex.EncodeToString(hash.Sum(nil))
}

// DiagnosticObserver reports a cache operation without exposing its key or value.
type DiagnosticObserver func(operation, outcome string, duration time.Duration, evictions int64)

// DiagnosticCache is implemented by local cache backends that support debug-only
// operation logging.
type DiagnosticCache interface {
	SetDiagnosticObserver(DiagnosticObserver)
}

// Cache is the interface for cache implementations
type Cache interface {
	// GetCacheValue retrieves a value from the cache.
	GetCacheValue(ctx context.Context, key string) ([]byte, error)
	// SetCacheValue stores a value in the cache with a TTL.
	SetCacheValue(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// DeleteCacheValue removes a value from the cache.
	DeleteCacheValue(ctx context.Context, key string) error
	// Exists checks if a key exists
	Exists(ctx context.Context, key string) (bool, error)
	// Clear removes all keys matching a pattern
	Clear(ctx context.Context, pattern string) error
	// Close closes the cache connection
	Close() error
	// Ping checks cache connectivity
	Ping(ctx context.Context) error
	// Stats returns cache statistics
	Stats(ctx context.Context) (*Stats, error)
}

// RateLimitCounter stores the two aligned windows used by the weighted
// sliding-window limiter.
type RateLimitCounter struct {
	Count       int64 `json:"count"`
	Previous    int64 `json:"prev_count"`
	WindowStart int64 `json:"window_start"`
	UpdatedAt   int64 `json:"updated_at"`
}

// AtomicRateLimitCache atomically updates shared limiter state.
// Only shared Valkey/Redis backends implement this interface; process-local
// counters are used when a shared backend is unavailable.
type AtomicRateLimitCache interface {
	IncrementRateLimit(context.Context, string, int64, int64, int64) (RateLimitCounter, bool, int64, error)
	GetRateLimit(context.Context, string) (RateLimitCounter, error)
	// ConsumeTokenBucket atomically spends one token from a shared bucket.
	ConsumeTokenBucket(context.Context, string, int64, int64, int64) (bool, int64, float64, error)
}

// Stats represents cache statistics
type Stats struct {
	Hits       int64  `json:"hits"`
	Misses     int64  `json:"misses"`
	Evictions  int64  `json:"evictions"`
	Keys       int64  `json:"keys"`
	MemoryUsed int64  `json:"memory_used"`
	Connected  bool   `json:"connected"`
	Backend    string `json:"backend"`
}

// CacheConfig holds cache configuration per AI.md PART 18
type CacheConfig struct {
	// Type: none (disabled), memory (default), valkey, redis
	Type string `yaml:"type"`

	// Connection URL (takes precedence over host/port)
	URL string `yaml:"url"`

	// Individual connection settings
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`

	// Pool settings
	PoolSize int           `yaml:"pool_size"`
	MinIdle  int           `yaml:"min_idle"`
	Timeout  time.Duration `yaml:"timeout"`

	// Key prefix
	Prefix string `yaml:"prefix"`

	// Default TTL
	// seconds
	TTL int `yaml:"ttl"`

	// Memory cache specific
	// Max items for memory cache
	MaxSize int `yaml:"max_size"`
}

// DefaultCacheConfig returns default cache configuration
func DefaultCacheConfig() *CacheConfig {
	return &CacheConfig{
		Type:     "memory",
		Host:     "localhost",
		Port:     6379,
		DB:       0,
		PoolSize: 10,
		MinIdle:  2,
		Timeout:  5 * time.Second,
		Prefix:   "scourli:",
		// 1 hour
		TTL:     3600,
		MaxSize: 10000,
	}
}

// NewCache creates a new cache based on configuration
func NewCache(cfg *CacheConfig) (Cache, error) {
	if cfg == nil {
		cfg = DefaultCacheConfig()
	}

	ttl := time.Duration(cfg.TTL) * time.Second
	if ttl == 0 {
		ttl = time.Hour
	}

	switch cfg.Type {
	case "redis", "valkey":
		return NewRedisCache(&RedisConfig{
			Type:     cfg.Type,
			URL:      cfg.URL,
			Host:     cfg.Host,
			Port:     cfg.Port,
			Username: cfg.Username,
			Password: cfg.Password,
			DB:       cfg.DB,
			PoolSize: cfg.PoolSize,
			MinIdle:  cfg.MinIdle,
			Timeout:  cfg.Timeout,
			Prefix:   cfg.Prefix,
		})
	case "none":
		// No-op cache that discards everything
		return NewMemoryCache(1, time.Millisecond), nil
	case "memory", "":
		return NewMemoryCache(cfg.MaxSize, ttl), nil
	default:
		return NewMemoryCache(cfg.MaxSize, ttl), nil
	}
}

// ReadCacheJSON retrieves and unmarshals a JSON value.
func ReadCacheJSON(ctx context.Context, cacheStore Cache, key string, value any) error {
	data, err := cacheStore.GetCacheValue(ctx, key)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

// WriteCacheJSON marshals and stores a JSON value.
func WriteCacheJSON(ctx context.Context, cacheStore Cache, key string, value any, ttl time.Duration) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return cacheStore.SetCacheValue(ctx, key, data, ttl)
}
