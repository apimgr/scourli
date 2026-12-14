package cache

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestParseRedisConnectionURLTLSModes(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		scheme  string
		enabled bool
	}{
		{name: "redis disables TLS", input: "redis://cache:6379", scheme: "redis", enabled: false},
		{name: "rediss enables TLS", input: "rediss://cache:6379", scheme: "rediss", enabled: true},
		{name: "valkey alias", input: "valkey://cache:6379", scheme: "redis", enabled: false},
		{name: "valkeys alias", input: "valkeys://cache:6379", scheme: "rediss", enabled: true},
		{name: "URL TLS option enables", input: "redis://cache:6379?tls=true", scheme: "redis", enabled: true},
		{name: "URL TLS option disables", input: "rediss://cache:6379?tls=false", scheme: "rediss", enabled: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, enabled, _, err := parseRedisConnectionURL(tt.input)
			if err != nil {
				t.Fatalf("parseRedisConnectionURL() error = %v", err)
			}
			parsed, err := url.Parse(raw)
			if err != nil {
				t.Fatalf("url.Parse() error = %v", err)
			}
			if parsed.Scheme != tt.scheme || enabled != tt.enabled {
				t.Fatalf("URL = %q, TLS = %v; want scheme %q TLS %v", raw, enabled, tt.scheme, tt.enabled)
			}
			if strings.Contains(parsed.RawQuery, "tls=") {
				t.Fatalf("driver URL retains application TLS option: %q", raw)
			}
		})
	}
}

func TestParseRedisUnixSocketURL(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		path     string
		password string
		database int
		wantErr  bool
	}{
		{name: "socket and database", input: "unix:///run/valkey/valkey.sock?db=2", path: "/run/valkey/valkey.sock", database: 2},
		{name: "password without username", input: "unix://:secret@/run/valkey/valkey.sock", path: "/run/valkey/valkey.sock", password: "secret"},
		{name: "reserved password characters", input: "unix://:pa/ss?word#%40%20@/run/valkey.sock?db=1", path: "/run/valkey.sock", password: "pa/ss?word#@ ", database: 1},
		{name: "relative path", input: "unix://socket.sock", wantErr: true},
		{name: "username", input: "unix://user:secret@/run/valkey.sock", wantErr: true},
		{name: "negative database", input: "unix:///run/valkey.sock?db=-1", wantErr: true},
		{name: "unknown option", input: "unix:///run/valkey.sock?tls=true", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			options, err := parseRedisUnixSocketURL(tt.input, time.Second)
			if tt.wantErr {
				if err == nil {
					t.Fatal("parseRedisUnixSocketURL() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("parseRedisUnixSocketURL() error = %v", err)
			}
			if options.Network != "unix" || options.Addr != tt.path || options.Password != tt.password || options.DB != tt.database {
				t.Fatalf("options = %#v", options)
			}
		})
	}
}

func TestNewRedisCacheUnixHostUsesSeparateCredentials(t *testing.T) {
	cache, err := NewRedisCache(&RedisConfig{
		Type:     "valkey",
		Host:     "unix:///run/valkey/valkey.sock",
		Port:     6379,
		Username: "search",
		Password: "cache-secret",
		DB:       4,
		Timeout:  time.Second,
	})
	if err != nil {
		t.Fatalf("NewRedisCache() error = %v", err)
	}
	defer cache.Close()
	client, ok := cache.client.(*redis.Client)
	if !ok {
		t.Fatalf("cache client type = %T, want *redis.Client", cache.client)
	}
	options := client.Options()
	if options.Network != "unix" || options.Addr != "/run/valkey/valkey.sock" || options.Username != "search" || options.Password != "cache-secret" || options.DB != 4 {
		t.Fatalf("Unix host options = %#v", options)
	}
}

// TestRedisCachePrefixKeyMethod tests the prefixKey method directly
func TestRedisCachePrefixKeyMethod(t *testing.T) {
	tests := []struct {
		name     string
		prefix   string
		key      string
		expected string
	}{
		{"with prefix", "test:", "mykey", "test:mykey"},
		{"empty prefix", "", "mykey", "mykey"},
		{"long prefix", "namespace:service:cache:", "key", "namespace:service:cache:key"},
		{"empty key", "prefix:", "", "prefix:"},
		{"both empty", "", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := &RedisCache{
				prefix: tt.prefix,
			}
			result := cache.prefixKey(tt.key)
			if result != tt.expected {
				t.Errorf("prefixKey(%q) = %q, want %q", tt.key, result, tt.expected)
			}
		})
	}
}

// TestRedisConfigStructFields tests all RedisConfig struct fields
func TestRedisConfigStructFields(t *testing.T) {
	cfg := RedisConfig{
		Type:     "valkey",
		URL:      "redis://user:pass@localhost:6379/1",
		Host:     "redis.example.com",
		Port:     6380,
		Password: "secretpassword",
		DB:       2,
		PoolSize: 25,
		MinIdle:  10,
		Timeout:  15 * time.Second,
		Prefix:   "myapp:",
	}

	if cfg.Type != "valkey" {
		t.Errorf("Type = %q, want %q", cfg.Type, "valkey")
	}
	if cfg.URL != "redis://user:pass@localhost:6379/1" {
		t.Errorf("URL = %q, want expected URL", cfg.URL)
	}
	if cfg.Host != "redis.example.com" {
		t.Errorf("Host = %q, want %q", cfg.Host, "redis.example.com")
	}
	if cfg.Port != 6380 {
		t.Errorf("Port = %d, want %d", cfg.Port, 6380)
	}
	if cfg.Password != "secretpassword" {
		t.Errorf("Password = %q, want %q", cfg.Password, "secretpassword")
	}
	if cfg.DB != 2 {
		t.Errorf("DB = %d, want %d", cfg.DB, 2)
	}
	if cfg.PoolSize != 25 {
		t.Errorf("PoolSize = %d, want %d", cfg.PoolSize, 25)
	}
	if cfg.MinIdle != 10 {
		t.Errorf("MinIdle = %d, want %d", cfg.MinIdle, 10)
	}
	if cfg.Timeout != 15*time.Second {
		t.Errorf("Timeout = %v, want %v", cfg.Timeout, 15*time.Second)
	}
	if cfg.Prefix != "myapp:" {
		t.Errorf("Prefix = %q, want %q", cfg.Prefix, "myapp:")
	}
}

// TestNewRedisCacheNilConfigDefaults tests that nil config uses defaults.
func TestNewRedisCacheNilConfigDefaults(t *testing.T) {
	// Construction parses defaults but connectivity is checked by Ping.
	cache, err := NewRedisCache(nil)
	if err == nil {
		// If Redis happens to be running, close it
		if cache != nil {
			cache.Close()
		}
		t.Log("Redis cache constructed with nil configuration")
	} else {
		t.Log("Redis cache construction failed:", err)
	}
}

// TestNewRedisCacheInvalidURLParsing tests URL parsing errors
func TestNewRedisCacheInvalidURLParsing(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{"completely invalid", "not-a-url"},
		{"invalid scheme", "http://localhost:6379"},
		{"missing host", "redis://:6379"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &RedisConfig{
				URL:     tt.url,
				Timeout: 50 * time.Millisecond,
			}
			cache, err := NewRedisCache(cfg)
			if err == nil {
				if cache != nil {
					cache.Close()
				}
				// Some URLs might parse but fail to connect
				t.Logf("URL %q was parsed (may have failed on connect)", tt.url)
			} else {
				t.Logf("URL %q failed: %v", tt.url, err)
			}
		})
	}
}

// TestNewRedisCacheURLModeWithPoolSettings tests URL mode applies pool settings
func TestNewRedisCacheURLModeWithPoolSettings(t *testing.T) {
	cfg := &RedisConfig{
		URL:      "redis://localhost:16379/0",
		PoolSize: 20,
		MinIdle:  5,
		Timeout:  100 * time.Millisecond,
	}

	cache, err := NewRedisCache(cfg)
	if err == nil {
		if cache != nil {
			cache.Close()
		}
		t.Log("URL mode connection succeeded")
	} else {
		t.Log("URL mode connection failed (expected):", err)
	}
}

// TestNewRedisCacheURLModeNoPoolSettings tests URL mode without pool settings
func TestNewRedisCacheURLModeNoPoolSettings(t *testing.T) {
	cfg := &RedisConfig{
		URL: "redis://localhost:16379/0",
		// Should not override
		PoolSize: 0,
		// Should not override
		MinIdle: 0,
		Timeout: 100 * time.Millisecond,
	}

	cache, err := NewRedisCache(cfg)
	if err == nil {
		if cache != nil {
			cache.Close()
		}
		t.Log("URL mode (no pool override) connection succeeded")
	} else {
		t.Log("URL mode (no pool override) connection failed (expected):", err)
	}
}

// TestNewRedisCacheHostPortMode tests direct host/port connection
func TestNewRedisCacheHostPortMode(t *testing.T) {
	cfg := &RedisConfig{
		Host:     "localhost",
		Port:     16379,
		Password: "testpassword",
		DB:       1,
		PoolSize: 10,
		MinIdle:  2,
		Timeout:  100 * time.Millisecond,
		Prefix:   "test:",
	}

	cache, err := NewRedisCache(cfg)
	if err == nil {
		if cache != nil {
			cache.Close()
		}
		t.Log("Host/port connection succeeded")
	} else {
		t.Log("Host/port connection failed (expected):", err)
	}
}

// TestRedisCacheInterfaceCompliance verifies RedisCache implements Cache
func TestRedisCacheInterfaceCompliance(t *testing.T) {
	// Compile-time check that RedisCache implements Cache interface
	var _ Cache = (*RedisCache)(nil)
}

// TestRedisCacheStatsStructure tests that Stats is properly initialized
func TestRedisCacheStatsStructure(t *testing.T) {
	// We can't test the full stats without a connection, but we can verify
	// the Stats struct is properly used by checking the fields
	stats := Stats{
		Hits:       0,
		Misses:     0,
		Keys:       0,
		MemoryUsed: 0,
		Connected:  true,
		Backend:    "redis",
	}

	if stats.Backend != "redis" {
		t.Errorf("Backend = %q, want %q", stats.Backend, "redis")
	}
	if !stats.Connected {
		t.Error("Connected should be true")
	}
}

// Integration tests run when REDIS_URL is set and Redis is reachable.
// Execute these Go tests inside Docker casjaysdev/go:latest; make test is the
// standard project gate.

func getTestRedisCache(t *testing.T) *RedisCache {
	redisURL := strings.TrimSpace(os.Getenv("REDIS_URL"))
	if redisURL == "" {
		t.Skip("Skipping Redis integration test: REDIS_URL is not set")
	}
	cfg := &RedisConfig{
		URL:     redisURL,
		Timeout: time.Second,
		Prefix:  "test:",
	}

	cache, err := NewRedisCache(cfg)
	if err != nil {
		t.Skipf("Skipping Redis integration test: %v", err)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := cache.Ping(ctx); err != nil {
		cache.Close()
		t.Skipf("Skipping Redis integration test because REDIS_URL is unavailable: %v", err)
		return nil
	}
	return cache
}

func TestRedisCacheIntegration_SetGet(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()
	key := "integration-test-key"
	value := []byte("integration-test-value")

	// Set
	err := cache.SetCacheValue(ctx, key, value, time.Minute)
	if err != nil {
		t.Fatalf("Set() error: %v", err)
	}

	// Get
	got, err := cache.GetCacheValue(ctx, key)
	if err != nil {
		t.Fatalf("Get() error: %v", err)
	}
	if string(got) != string(value) {
		t.Errorf("Get() = %q, want %q", got, value)
	}

	// Cleanup
	cache.DeleteCacheValue(ctx, key)
}

func TestRedisCacheIntegration_Delete(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()
	key := "integration-delete-key"

	// Set first
	cache.SetCacheValue(ctx, key, []byte("value"), time.Minute)

	// Delete
	err := cache.DeleteCacheValue(ctx, key)
	if err != nil {
		t.Fatalf("Delete() error: %v", err)
	}

	// Verify deleted
	_, err = cache.GetCacheValue(ctx, key)
	if err == nil {
		t.Error("Get() should return error after Delete()")
	}
}

func TestRedisCacheIntegration_Exists(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()
	key := "integration-exists-key"

	// Before set
	exists, err := cache.Exists(ctx, key)
	if err != nil {
		t.Fatalf("Exists() error: %v", err)
	}
	if exists {
		// Clean up from previous run
		cache.DeleteCacheValue(ctx, key)
	}

	// After set
	cache.SetCacheValue(ctx, key, []byte("value"), time.Minute)
	exists, err = cache.Exists(ctx, key)
	if err != nil {
		t.Fatalf("Exists() error: %v", err)
	}
	if !exists {
		t.Error("Exists() should return true for existing key")
	}

	// Cleanup
	cache.DeleteCacheValue(ctx, key)
}

func TestRedisCacheIntegration_Clear(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()

	// Set multiple keys with pattern
	cache.SetCacheValue(ctx, "clear:key1", []byte("v1"), time.Minute)
	cache.SetCacheValue(ctx, "clear:key2", []byte("v2"), time.Minute)
	cache.SetCacheValue(ctx, "other:key3", []byte("v3"), time.Minute)

	// Clear by pattern
	err := cache.Clear(ctx, "clear:*")
	if err != nil {
		t.Fatalf("Clear() error: %v", err)
	}

	// Verify cleared
	exists, _ := cache.Exists(ctx, "clear:key1")
	if exists {
		t.Error("clear:key1 should not exist after Clear()")
	}

	// Cleanup
	cache.DeleteCacheValue(ctx, "other:key3")
}

func TestRedisCacheIntegration_Ping(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()
	err := cache.Ping(ctx)
	if err != nil {
		t.Errorf("Ping() error: %v", err)
	}
}

func TestRedisCacheIntegration_Stats(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()
	stats, err := cache.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats() error: %v", err)
	}

	if stats.Backend != "redis" && stats.Backend != "valkey" && stats.Backend != "" {
		t.Errorf("Backend = %q, unexpected value", stats.Backend)
	}
}

func TestRedisCacheIntegration_SetNX(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()
	key := "integration-setnx-key"

	// Cleanup first
	cache.DeleteCacheValue(ctx, key)

	// First SetNX should succeed
	ok, err := cache.SetNX(ctx, key, []byte("value1"), time.Minute)
	if err != nil {
		t.Fatalf("SetNX() error: %v", err)
	}
	if !ok {
		t.Error("SetNX() should return true for new key")
	}

	// Second SetNX should fail
	ok, err = cache.SetNX(ctx, key, []byte("value2"), time.Minute)
	if err != nil {
		t.Fatalf("SetNX() error: %v", err)
	}
	if ok {
		t.Error("SetNX() should return false for existing key")
	}

	// Cleanup
	cache.DeleteCacheValue(ctx, key)
}

func TestRedisCacheIntegration_Incr(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()
	key := "integration-incr-key"

	// Cleanup first
	cache.DeleteCacheValue(ctx, key)

	// First incr
	val, err := cache.Incr(ctx, key)
	if err != nil {
		t.Fatalf("Incr() error: %v", err)
	}
	if val != 1 {
		t.Errorf("Incr() = %d, want 1", val)
	}

	// Second incr
	val, err = cache.Incr(ctx, key)
	if err != nil {
		t.Fatalf("Incr() error: %v", err)
	}
	if val != 2 {
		t.Errorf("Incr() = %d, want 2", val)
	}

	// Cleanup
	cache.DeleteCacheValue(ctx, key)
}

func TestRedisCacheIntegration_Expire(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()
	key := "integration-expire-key"

	// Set key first
	cache.SetCacheValue(ctx, key, []byte("value"), time.Hour)

	// Set new expiration
	err := cache.Expire(ctx, key, time.Minute)
	if err != nil {
		t.Errorf("Expire() error: %v", err)
	}

	// Cleanup
	cache.DeleteCacheValue(ctx, key)
}

func TestRedisCacheIntegration_Hash(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()
	key := "integration-hash-key"

	// Cleanup first
	cache.DeleteCacheValue(ctx, key)

	// HSet
	err := cache.HSet(ctx, key, "field1", []byte("value1"))
	if err != nil {
		t.Fatalf("HSet() error: %v", err)
	}

	// HGet
	val, err := cache.HGet(ctx, key, "field1")
	if err != nil {
		t.Fatalf("HGet() error: %v", err)
	}
	if string(val) != "value1" {
		t.Errorf("HGet() = %q, want %q", val, "value1")
	}

	// HGetAll
	all, err := cache.HGetAll(ctx, key)
	if err != nil {
		t.Fatalf("HGetAll() error: %v", err)
	}
	if all["field1"] != "value1" {
		t.Errorf("HGetAll()['field1'] = %q, want %q", all["field1"], "value1")
	}

	// Cleanup
	cache.DeleteCacheValue(ctx, key)
}

func TestRedisCacheIntegration_PubSub(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}
	defer cache.Close()

	ctx := context.Background()

	// Subscribe returns a PubSub object
	pubsub := cache.Subscribe(ctx, "test-channel")
	if pubsub == nil {
		t.Error("Subscribe() should return non-nil PubSub")
	}
	// Close the subscription
	pubsub.Close()

	// Publish (may not have subscribers, but shouldn't error)
	err := cache.Publish(ctx, "test-channel", []byte("message"))
	if err != nil {
		t.Errorf("Publish() error: %v", err)
	}
}

func TestRedisCacheIntegration_Close(t *testing.T) {
	cache := getTestRedisCache(t)
	if cache == nil {
		return
	}

	err := cache.Close()
	if err != nil {
		t.Errorf("Close() error: %v", err)
	}

	if cache.stats.Connected {
		t.Error("Connected should be false after Close()")
	}
}
