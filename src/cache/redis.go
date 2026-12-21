package cache

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/apimgr/scourli/src/config"
)

// RedisCache implements Cache interface using Valkey/Redis
// Per AI.md PART 18: Uses github.com/redis/go-redis/v9
type RedisCache struct {
	client                  redis.UniversalClient
	prefix                  string
	mu                      sync.Mutex
	stats                   Stats
	diagnostic              DiagnosticObserver
	lastDiagnosticEvictions int64
}

// RedisConfig holds Redis/Valkey connection configuration
type RedisConfig struct {
	// Type: "redis" or "valkey" (same library, just for clarity)
	Type string

	// Connection URL (takes precedence over host/port)
	// Format: redis://user:password@host:port/db or valkey://...
	URL string

	// Individual connection settings
	Host                   string
	Port                   int
	Username               string
	Password               string
	DB                     int
	TLS                    bool
	TLSSkipVerify          bool
	TLSCA, TLSCert, TLSKey string
	SSLDir                 string

	// Pool settings
	PoolSize int
	MinIdle  int
	Timeout  time.Duration

	// Key prefix
	Prefix string
}

// NewRedisCache creates a new Redis/Valkey cache
func NewRedisCache(cfg *RedisConfig) (*RedisCache, error) {
	if cfg == nil {
		cfg = &RedisConfig{
			Host:     "localhost",
			Port:     6379,
			DB:       0,
			PoolSize: 10,
			MinIdle:  2,
			Timeout:  5 * time.Second,
			Prefix:   "scourli:",
		}
	}

	var client redis.UniversalClient

	var err error
	var tlsEnabled bool
	var skipVerify = cfg.TLSSkipVerify
	if cfg.URL != "" {
		parsedURL, parseErr := url.Parse(strings.TrimSpace(cfg.URL))
		if parseErr != nil {
			return nil, fmt.Errorf("failed to parse cache URL: %w", parseErr)
		}
		if strings.EqualFold(parsedURL.Scheme, "unix") {
			opts, err := parseRedisUnixSocketURL(cfg.URL, cfg.Timeout)
			if err != nil {
				return nil, fmt.Errorf("failed to parse cache URL: %w", err)
			}
			if cfg.PoolSize > 0 {
				opts.PoolSize = cfg.PoolSize
			}
			if cfg.MinIdle > 0 {
				opts.MinIdleConns = cfg.MinIdle
			}
			newClient, err := newRedisClient(opts, cfg)
			if err != nil {
				return nil, err
			}
			client = newClient
		} else {
			client, err = newRedisURLClient(cfg, &tlsEnabled, &skipVerify)
			if err != nil {
				return nil, err
			}
		}
	} else {
		// Host/port based connection
		tlsEnabled = cfg.TLS || cfg.TLSCA != "" || cfg.TLSCert != "" || cfg.TLSKey != ""
		opts := &redis.Options{
			Addr:         fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
			Username:     cfg.Username,
			Password:     cfg.Password,
			DB:           cfg.DB,
			PoolSize:     cfg.PoolSize,
			MinIdleConns: cfg.MinIdle,
			DialTimeout:  cfg.Timeout,
			ReadTimeout:  cfg.Timeout,
			WriteTimeout: cfg.Timeout,
		}
		if strings.HasPrefix(strings.ToLower(cfg.Host), "unix://") {
			socketURL, parseErr := url.Parse(strings.TrimSpace(cfg.Host))
			if parseErr != nil || !strings.EqualFold(socketURL.Scheme, "unix") || socketURL.Host != "" || socketURL.RawQuery != "" || socketURL.Fragment != "" || !filepath.IsAbs(socketURL.Path) || socketURL.Path == "/" {
				return nil, fmt.Errorf("cache host must be an absolute Unix socket path")
			}
			opts.Network = "unix"
			opts.Addr = filepath.Clean(socketURL.Path)
		}
		if tlsEnabled {
			opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: skipVerify}
		}
		newClient, err := newRedisClient(opts, cfg)
		if err != nil {
			return nil, err
		}
		client = newClient
	}

	return &RedisCache{
		client: client,
		prefix: cfg.Prefix,
		stats:  Stats{Backend: cfg.Type},
	}, nil
}

func newRedisURLClient(cfg *RedisConfig, tlsEnabled *bool, skipVerify *bool) (redis.UniversalClient, error) {
	connectionURL, enabled, skipOverride, err := parseRedisConnectionURL(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse cache URL: %w", err)
	}
	*tlsEnabled = enabled
	if skipOverride != nil {
		*skipVerify = *skipOverride
	}
	opts, err := redis.ParseURL(connectionURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse cache URL: %w", err)
	}
	if cfg.PoolSize > 0 {
		opts.PoolSize = cfg.PoolSize
	}
	if cfg.MinIdle > 0 {
		opts.MinIdleConns = cfg.MinIdle
	}
	if !*tlsEnabled {
		opts.TLSConfig = nil
	}
	if *tlsEnabled {
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: *skipVerify}
	}
	return newRedisClient(opts, cfg)
}

func parseRedisUnixSocketURL(raw string, timeout time.Duration) (*redis.Options, error) {
	value := strings.TrimSpace(raw)
	if len(value) < len("unix://") || !strings.EqualFold(value[:len("unix://")], "unix://") {
		return nil, fmt.Errorf("unsupported cache URL scheme")
	}
	pathAndQuery := value[len("unix://"):]
	password := ""
	if delimiter := strings.LastIndex(pathAndQuery, "@"); delimiter >= 0 {
		userinfo := pathAndQuery[:delimiter]
		pathAndQuery = pathAndQuery[delimiter+1:]
		if strings.Contains(userinfo, ":") {
			username, rawPassword, _ := strings.Cut(userinfo, ":")
			if username != "" {
				return nil, fmt.Errorf("unix cache URL does not support a username")
			}
			password = decodeURLUserInfo(rawPassword)
		} else {
			password = decodeURLUserInfo(userinfo)
		}
	}
	u, err := url.Parse("unix://" + pathAndQuery)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(u.Scheme, "unix") || u.Host != "" || !filepath.IsAbs(u.Path) || u.Path == "/" {
		return nil, fmt.Errorf("unix cache URL must contain an absolute socket path")
	}
	query := u.Query()
	databaseIndex := 0
	if values, exists := query["db"]; exists {
		if len(values) != 1 {
			return nil, fmt.Errorf("unix cache URL db option must appear once")
		}
		databaseIndex, err = strconv.Atoi(values[0])
		if err != nil || databaseIndex < 0 {
			return nil, fmt.Errorf("unix cache URL db option must be a nonnegative integer")
		}
		query.Del("db")
	}
	if len(query) != 0 || u.Fragment != "" {
		return nil, fmt.Errorf("unix cache URL has unsupported options")
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &redis.Options{
		Network:      "unix",
		Addr:         filepath.Clean(u.Path),
		Password:     password,
		DB:           databaseIndex,
		DialTimeout:  timeout,
		ReadTimeout:  timeout,
		WriteTimeout: timeout,
	}, nil
}

func decodeURLUserInfo(value string) string {
	var decoded strings.Builder
	decoded.Grow(len(value))
	for index := 0; index < len(value); index++ {
		if value[index] == '%' && index+2 < len(value) {
			if high, highErr := strconv.ParseUint(value[index+1:index+2], 16, 8); highErr == nil {
				if low, lowErr := strconv.ParseUint(value[index+2:index+3], 16, 8); lowErr == nil {
					decoded.WriteByte(byte(high<<4 | low))
					index += 2
					continue
				}
			}
		}
		decoded.WriteByte(value[index])
	}
	return decoded.String()
}

func parseRedisConnectionURL(raw string) (string, bool, *bool, error) {
	// URL-based connection
	u, err := url.Parse(raw)
	if err != nil {
		return "", false, nil, err
	}
	switch strings.ToLower(u.Scheme) {
	case "valkey":
		u.Scheme = "redis"
	case "valkeys":
		u.Scheme = "rediss"
	case "redis", "rediss":
	default:
		return "", false, nil, fmt.Errorf("unsupported cache URL scheme %q", u.Scheme)
	}
	enabled := u.Scheme == "rediss"
	query := u.Query()
	if values, exists := query["tls"]; exists {
		if len(values) != 1 {
			return "", false, nil, fmt.Errorf("cache URL tls option must appear once")
		}
		var parseErr error
		enabled, parseErr = config.ParseBool(values[0], enabled)
		if parseErr != nil {
			return "", false, nil, fmt.Errorf("invalid cache URL tls option: %w", parseErr)
		}
		query.Del("tls")
	}
	var skipOverride *bool
	if values, exists := query["skip_verify"]; exists {
		if len(values) != 1 {
			return "", false, nil, fmt.Errorf("cache URL skip_verify option must appear once")
		}
		value, parseErr := config.ParseBool(values[0], false)
		if parseErr != nil {
			return "", false, nil, fmt.Errorf("invalid cache URL skip_verify option: %w", parseErr)
		}
		skipOverride = &value
		query.Del("skip_verify")
	}
	u.RawQuery = query.Encode()
	return u.String(), enabled, skipOverride, nil
}

func newRedisClient(opts *redis.Options, cfg *RedisConfig) (redis.UniversalClient, error) {
	if opts.TLSConfig != nil {
		if cfg.TLSCA != "" {
			// A configured private CA is an explicit verify-full request.
			opts.TLSConfig.InsecureSkipVerify = false
			path, err := resolveSSLPath(cfg.SSLDir, cfg.TLSCA)
			if err != nil {
				return nil, err
			}
			pem, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("read cache TLS CA file: %w", err)
			}
			pool, err := x509.SystemCertPool()
			if err != nil || pool == nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("cache TLS CA file contains no certificates")
			}
			opts.TLSConfig.RootCAs = pool
		}
		if cfg.TLSCert != "" || cfg.TLSKey != "" {
			if cfg.TLSCert == "" || cfg.TLSKey == "" {
				return nil, fmt.Errorf("cache TLS client certificate requires both tls_cert and tls_key")
			}
			certPath, err := resolveSSLPath(cfg.SSLDir, cfg.TLSCert)
			if err != nil {
				return nil, err
			}
			keyPath, err := resolveSSLPath(cfg.SSLDir, cfg.TLSKey)
			if err != nil {
				return nil, err
			}
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				return nil, fmt.Errorf("load cache TLS client certificate: %w", err)
			}
			opts.TLSConfig.Certificates = []tls.Certificate{cert}
		}
	}
	return redis.NewClient(opts), nil
}

func resolveSSLPath(sslDir, value string) (string, error) {
	if filepath.IsAbs(value) {
		return value, nil
	}
	if strings.TrimSpace(sslDir) == "" {
		return "", fmt.Errorf("cache TLS file %q requires the config SSL directory", value)
	}
	clean := filepath.Clean(value)
	if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("cache TLS file path %q must stay inside the config SSL directory", value)
	}
	return filepath.Join(sslDir, clean), nil
}

// prefixKey adds the configured prefix to a key
func (c *RedisCache) prefixKey(key string) string {
	return c.prefix + key
}

// SetDiagnosticObserver installs a callback for debug-only cache events.
func (c *RedisCache) SetDiagnosticObserver(observer DiagnosticObserver) {
	c.mu.Lock()
	c.diagnostic = observer
	c.mu.Unlock()
	if observer != nil {
		if stats, err := c.Stats(context.Background()); err == nil {
			c.mu.Lock()
			c.lastDiagnosticEvictions = stats.Evictions
			c.mu.Unlock()
		}
	}
}

func (c *RedisCache) reportDiagnostic(ctx context.Context, operation, outcome string, started time.Time) {
	c.mu.Lock()
	observer := c.diagnostic
	c.mu.Unlock()
	if observer == nil {
		return
	}
	var evictions int64
	if operation == "set" || operation == "rate_limit_increment" {
		if stats, err := c.Stats(ctx); err == nil {
			c.mu.Lock()
			if stats.Evictions > c.lastDiagnosticEvictions {
				evictions = stats.Evictions - c.lastDiagnosticEvictions
			}
			c.lastDiagnosticEvictions = stats.Evictions
			c.mu.Unlock()
		}
	}
	observer(operation, outcome, time.Since(started), evictions)
}

// Get retrieves a value from Redis
func (c *RedisCache) GetCacheValue(ctx context.Context, key string) ([]byte, error) {
	started := time.Now()
	val, err := c.client.Get(ctx, c.prefixKey(key)).Bytes()
	if err != nil {
		c.mu.Lock()
		if err == redis.Nil {
			c.stats.Misses++
			c.mu.Unlock()
			c.reportDiagnostic(ctx, "get", "miss", started)
			return nil, fmt.Errorf("key not found: %s", key)
		}
		c.stats.Misses++
		c.mu.Unlock()
		c.reportDiagnostic(ctx, "get", "error", started)
		return nil, err
	}
	c.mu.Lock()
	c.stats.Hits++
	c.mu.Unlock()
	c.reportDiagnostic(ctx, "get", "hit", started)
	return val, nil
}

// Set stores a value in Redis with TTL
func (c *RedisCache) SetCacheValue(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	started := time.Now()
	err := c.client.Set(ctx, c.prefixKey(key), value, ttl).Err()
	outcome := "stored"
	if err != nil {
		outcome = "error"
	}
	c.reportDiagnostic(ctx, "set", outcome, started)
	return err
}

// Delete removes a value from Redis
func (c *RedisCache) DeleteCacheValue(ctx context.Context, key string) error {
	started := time.Now()
	err := c.client.Del(ctx, c.prefixKey(key)).Err()
	outcome := "deleted"
	if err != nil {
		outcome = "error"
	}
	c.reportDiagnostic(ctx, "delete", outcome, started)
	return err
}

// Exists checks if a key exists in Redis
func (c *RedisCache) Exists(ctx context.Context, key string) (bool, error) {
	started := time.Now()
	count, err := c.client.Exists(ctx, c.prefixKey(key)).Result()
	if err != nil {
		c.reportDiagnostic(ctx, "exists", "error", started)
		return false, err
	}
	outcome := "miss"
	if count > 0 {
		outcome = "hit"
	}
	c.reportDiagnostic(ctx, "exists", outcome, started)
	return count > 0, nil
}

// Clear removes all keys matching a pattern
func (c *RedisCache) Clear(ctx context.Context, pattern string) error {
	started := time.Now()
	// Use SCAN for production-safe key iteration
	iter := c.client.Scan(ctx, 0, c.prefixKey(pattern), 100).Iterator()
	var keys []string

	for iter.Next(ctx) {
		keys = append(keys, iter.Val())
		// Delete in batches
		if len(keys) >= 100 {
			if err := c.client.Del(ctx, keys...).Err(); err != nil {
				c.reportDiagnostic(ctx, "clear", "error", started)
				return err
			}
			keys = keys[:0]
		}
	}

	if err := iter.Err(); err != nil {
		c.reportDiagnostic(ctx, "clear", "error", started)
		return err
	}

	// Delete remaining keys
	if len(keys) > 0 {
		err := c.client.Del(ctx, keys...).Err()
		outcome := "cleared"
		if err != nil {
			outcome = "error"
		}
		c.reportDiagnostic(ctx, "clear", outcome, started)
		return err
	}
	c.reportDiagnostic(ctx, "clear", "cleared", started)
	return nil
}

// Close closes the Redis connection
func (c *RedisCache) Close() error {
	c.mu.Lock()
	c.stats.Connected = false
	c.mu.Unlock()
	return c.client.Close()
}

// Ping checks Redis connectivity
func (c *RedisCache) Ping(ctx context.Context) error {
	err := c.client.Ping(ctx).Err()
	c.mu.Lock()
	c.stats.Connected = err == nil
	c.mu.Unlock()
	return err
}

// Stats returns cache statistics
func (c *RedisCache) Stats(ctx context.Context) (*Stats, error) {
	// Copy base stats
	c.mu.Lock()
	stats := c.stats
	c.mu.Unlock()

	// Get key count
	dbSize, err := c.client.DBSize(ctx).Result()
	if err == nil {
		stats.Keys = dbSize
	}
	// Get memory usage from INFO
	info, err := c.client.Info(ctx, "memory").Result()
	if err == nil {
		// Parse used_memory from INFO output
		// Format: "used_memory:12345\r\n"
		var memUsed int64
		if _, err := fmt.Sscanf(info, "# Memory\r\nused_memory:%d", &memUsed); err == nil && memUsed > 0 {
			stats.MemoryUsed = memUsed
		}
	}

	// Redis and Valkey expose the cumulative eviction count in INFO stats.
	info, err = c.client.Info(ctx, "stats").Result()
	if err == nil {
		for _, line := range strings.Split(info, "\r\n") {
			if strings.HasPrefix(line, "evicted_keys:") {
				if _, scanErr := fmt.Sscanf(strings.TrimPrefix(line, "evicted_keys:"), "%d", &stats.Evictions); scanErr != nil {
					stats.Evictions = 0
				}
				break
			}
		}
	}

	return &stats, nil
}

// SetNX sets a key only if it doesn't exist (for distributed locking)
func (c *RedisCache) SetNX(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	return c.client.SetNX(ctx, c.prefixKey(key), value, ttl).Result()
}

// Publish publishes a message to a channel (for pub/sub)
func (c *RedisCache) Publish(ctx context.Context, channel string, message []byte) error {
	return c.client.Publish(ctx, c.prefix+channel, message).Err()
}

// Subscribe subscribes to a channel
func (c *RedisCache) Subscribe(ctx context.Context, channel string) *redis.PubSub {
	return c.client.Subscribe(ctx, c.prefix+channel)
}

// Incr increments a key
func (c *RedisCache) Incr(ctx context.Context, key string) (int64, error) {
	return c.client.Incr(ctx, c.prefixKey(key)).Result()
}

// Expire sets TTL on an existing key
func (c *RedisCache) Expire(ctx context.Context, key string, ttl time.Duration) error {
	return c.client.Expire(ctx, c.prefixKey(key), ttl).Err()
}

// HSet sets a hash field
func (c *RedisCache) HSet(ctx context.Context, key, field string, value []byte) error {
	return c.client.HSet(ctx, c.prefixKey(key), field, value).Err()
}

// HGet gets a hash field
func (c *RedisCache) HGet(ctx context.Context, key, field string) ([]byte, error) {
	return c.client.HGet(ctx, c.prefixKey(key), field).Bytes()
}

// HGetAll gets all fields in a hash
func (c *RedisCache) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	return c.client.HGetAll(ctx, c.prefixKey(key)).Result()
}

var weightedRateLimitScript = redis.NewScript(`
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local limit = tonumber(ARGV[3])
local current_start = math.floor(now / window) * window
local count = tonumber(redis.call('HGET', KEYS[1], 'count') or '0')
local previous = tonumber(redis.call('HGET', KEYS[1], 'prev_count') or '0')
local stored_start = tonumber(redis.call('HGET', KEYS[1], 'window_start') or '0')
if stored_start ~= current_start then
  if stored_start == current_start - window then
    previous = count
  else
    previous = 0
  end
  count = 0
end
count = count + 1
local elapsed = now - current_start
local weighted = previous * (window - elapsed) / window + count
local updated = now
redis.call('HSET', KEYS[1], 'count', count, 'prev_count', previous,
  'window_start', current_start, 'updated_at', updated)
redis.call('EXPIRE', KEYS[1], 172800)
local allowed = 0
if weighted <= limit then allowed = 1 end
return {count, previous, current_start, updated, allowed, current_start + window - now}
`)

var reportTokenBucketScript = redis.NewScript(`
local now = tonumber(ARGV[1])
local rate_per_minute = tonumber(ARGV[2])
local capacity = tonumber(ARGV[3])
local tokens = tonumber(redis.call('HGET', KEYS[1], 'tokens'))
local updated = tonumber(redis.call('HGET', KEYS[1], 'updated_ms'))
if tokens == nil then tokens = capacity end
if updated == nil then updated = now end
local elapsed = math.max(0, now - updated)
tokens = math.min(capacity, tokens + elapsed * rate_per_minute / 60000)
local allowed = 0
if tokens >= 1 then allowed = 1 end
tokens = tokens - 1
local retry_ms = math.ceil(math.max(0, 1 - tokens) * 60000 / rate_per_minute)
redis.call('HSET', KEYS[1], 'tokens', tokens, 'updated_ms', now)
local ttl_seconds = math.max(1, math.ceil((capacity - tokens) * 60 / rate_per_minute))
redis.call('EXPIRE', KEYS[1], ttl_seconds)
return {allowed, retry_ms, string.format('%.9f', tokens)}
`)

// IncrementRateLimit updates a weighted sliding-window counter atomically.
func (c *RedisCache) IncrementRateLimit(ctx context.Context, key string, now, window, limit int64) (RateLimitCounter, bool, int64, error) {
	started := time.Now()
	result, err := weightedRateLimitScript.Run(ctx, c.client, []string{c.prefixKey(key)}, now, window, limit).Slice()
	if err != nil {
		c.reportDiagnostic(ctx, "rate_limit_increment", "error", started)
		return RateLimitCounter{}, false, 0, err
	}
	if len(result) != 6 {
		c.reportDiagnostic(ctx, "rate_limit_increment", "error", started)
		return RateLimitCounter{}, false, 0, fmt.Errorf("unexpected weighted rate-limit result")
	}
	values := make([]int64, len(result))
	for index, value := range result {
		parsed, ok := value.(int64)
		if !ok {
			c.reportDiagnostic(ctx, "rate_limit_increment", "error", started)
			return RateLimitCounter{}, false, 0, fmt.Errorf("unexpected weighted rate-limit value")
		}
		values[index] = parsed
	}
	counter := RateLimitCounter{
		Count: values[0], Previous: values[1], WindowStart: values[2], UpdatedAt: values[3],
	}
	allowed := values[4] == 1
	outcome := "limited"
	if allowed {
		outcome = "allowed"
	}
	c.reportDiagnostic(ctx, "rate_limit_increment", outcome, started)
	return counter, allowed, values[5], nil
}

// GetRateLimit reads the current weighted-window state without changing it.
func (c *RedisCache) GetRateLimit(ctx context.Context, key string) (RateLimitCounter, error) {
	started := time.Now()
	values, err := c.client.HGetAll(ctx, c.prefixKey(key)).Result()
	if err != nil {
		c.reportDiagnostic(ctx, "rate_limit_get", "error", started)
		return RateLimitCounter{}, err
	}
	if len(values) == 0 {
		c.reportDiagnostic(ctx, "rate_limit_get", "miss", started)
		return RateLimitCounter{}, nil
	}
	count, err := strconv.ParseInt(values["count"], 10, 64)
	if err != nil {
		c.reportDiagnostic(ctx, "rate_limit_get", "error", started)
		return RateLimitCounter{}, err
	}
	previous, err := strconv.ParseInt(values["prev_count"], 10, 64)
	if err != nil {
		c.reportDiagnostic(ctx, "rate_limit_get", "error", started)
		return RateLimitCounter{}, err
	}
	windowStart, err := strconv.ParseInt(values["window_start"], 10, 64)
	if err != nil {
		c.reportDiagnostic(ctx, "rate_limit_get", "error", started)
		return RateLimitCounter{}, err
	}
	updatedAt, err := strconv.ParseInt(values["updated_at"], 10, 64)
	if err != nil {
		c.reportDiagnostic(ctx, "rate_limit_get", "error", started)
		return RateLimitCounter{}, err
	}
	c.reportDiagnostic(ctx, "rate_limit_get", "hit", started)
	return RateLimitCounter{Count: count, Previous: previous, WindowStart: windowStart, UpdatedAt: updatedAt}, nil
}

// ConsumeTokenBucket atomically refills and spends one shared report token.
func (c *RedisCache) ConsumeTokenBucket(ctx context.Context, key string, nowMilliseconds, ratePerMinute, capacity int64) (bool, int64, float64, error) {
	started := time.Now()
	values, err := reportTokenBucketScript.Run(ctx, c.client, []string{c.prefixKey(key)}, nowMilliseconds, ratePerMinute, capacity).Slice()
	if err != nil {
		c.reportDiagnostic(ctx, "report_rate_limit", "error", started)
		return false, 0, 0, err
	}
	if len(values) != 3 {
		c.reportDiagnostic(ctx, "report_rate_limit", "error", started)
		return false, 0, 0, fmt.Errorf("unexpected report token-bucket result")
	}
	allowedValue, allowedOK := values[0].(int64)
	retryValue, retryOK := values[1].(int64)
	tokens, tokenErr := strconv.ParseFloat(fmt.Sprint(values[2]), 64)
	if !allowedOK || !retryOK || tokenErr != nil {
		c.reportDiagnostic(ctx, "report_rate_limit", "error", started)
		return false, 0, 0, fmt.Errorf("unexpected report token-bucket value")
	}
	outcome := "limited"
	if allowedValue == 1 {
		outcome = "allowed"
	}
	c.reportDiagnostic(ctx, "report_rate_limit", outcome, started)
	return allowedValue == 1, retryValue, tokens, nil
}
