package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
)

const rateLimitCacheTimeout = 100 * time.Millisecond

type rateCounter struct {
	Count       int64
	Previous    int64
	WindowStart int64
	UpdatedAt   int64
	Window      int64
}

const rateLimitRetentionSeconds int64 = int64((48 * time.Hour) / time.Second)

type reportTokenBucket struct {
	Tokens    float64
	UpdatedAt time.Time
}

type requestFloodEvent struct {
	At    time.Time
	Class string
}

type requestFloodCounter struct {
	Events    []requestFloodEvent
	Total     int64
	Read      int64
	Write     int64
	Health    int64
	Triggered bool
}

// RateLimiter keeps weighted aligned-window counters and periodically stores
// them in server.db. The counter map contains only keyed identities.
type RateLimiter struct {
	mu                 sync.Mutex
	cfgMu              sync.RWMutex
	entries            map[string]rateCounter
	reportBuckets      map[string]reportTokenBucket
	floodCounters      map[string]requestFloodCounter
	temporaryIPBlocks  map[string]time.Time
	legacyTable        bool
	config             *config.RateLimitConfig
	db                 *database.DB
	external           cache.AtomicRateLimitCache
	key                []byte
	stop               chan struct{}
	done               chan struct{}
	closed             bool
	logger             *slog.Logger
	fallback           atomic.Bool
	storageUnavailable atomic.Bool
	warnOnce           sync.Once
	metrics            *Metrics
	now                func() time.Time
}

// NewRateLimiter creates an always-on weighted-window limiter.
func NewRateLimiter(cfg *config.RateLimitConfig) *RateLimiter {
	return newPersistentRateLimiter(cfg, nil, nil, nil)
}

// SetMetrics attaches the server's bounded rate-limit metrics collector.
func (rl *RateLimiter) SetMetrics(metrics *Metrics) { rl.metrics = metrics }

// SetConfig applies the currently loaded server rate-limit tunables.
func (rl *RateLimiter) SetConfig(cfg *config.RateLimitConfig) {
	rl.cfgMu.Lock()
	rl.config = cfg
	rl.cfgMu.Unlock()
}

func (rl *RateLimiter) currentConfig() *config.RateLimitConfig {
	rl.cfgMu.RLock()
	defer rl.cfgMu.RUnlock()
	return rl.config
}

// ConfigurePersistence restores counters from server.db and selects an atomic
// external cache backend when one is available.
func (rl *RateLimiter) ConfigurePersistence(db *database.DB, key []byte, backend cache.Cache, logger *slog.Logger) error {
	rl.mu.Lock()
	rl.db = db
	rl.key = append([]byte(nil), key...)
	rl.logger = logger
	rl.mu.Unlock()
	if atomicBackend, ok := backend.(cache.AtomicRateLimitCache); ok {
		rl.external = atomicBackend
	}
	if db == nil {
		return nil
	}
	if err := rl.load(context.Background()); err != nil {
		rl.storageUnavailable.Store(true)
		return err
	}
	if err := rl.loadTemporaryIPBlocks(context.Background()); err != nil {
		rl.storageUnavailable.Store(true)
		return err
	}
	rl.storageUnavailable.Store(false)
	return nil
}

func newPersistentRateLimiter(cfg *config.RateLimitConfig, db *database.DB, key []byte, logger *slog.Logger) *RateLimiter {
	if cfg == nil {
		cfg = &config.RateLimitConfig{}
	}
	rl := &RateLimiter{entries: make(map[string]rateCounter), floodCounters: make(map[string]requestFloodCounter), temporaryIPBlocks: make(map[string]time.Time), config: cfg, db: db, key: append([]byte(nil), key...), stop: make(chan struct{}), done: make(chan struct{}), logger: logger, now: time.Now}
	if db != nil {
		if err := rl.load(context.Background()); err != nil && logger != nil {
			logger.Warn("failed to load persisted rate-limit counters", "error", err)
		}
	}
	go rl.flushLoop()
	return rl
}

func (rl *RateLimiter) counterKey(identity, class string) string {
	mac := hmac.New(sha256.New, rl.key)
	_, _ = mac.Write([]byte(identity))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(class))
	return hex.EncodeToString(mac.Sum(nil))
}

func (rl *RateLimiter) RecordRequestFlood(ip, class string, classLimit, classWindow, globalLimit int) (bool, string) {
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return false, ""
	}
	ip = parsedIP.String()
	now := rl.now()
	key := rl.counterKey("ip:"+ip, "request_flood")

	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.floodCounters == nil {
		rl.floodCounters = make(map[string]requestFloodCounter)
	}
	counter := rl.floodCounters[key]
	cutoff := now.Add(-60 * time.Second)
	first := 0
	for first < len(counter.Events) && !counter.Events[first].At.After(cutoff) {
		first++
	}
	if first > 0 {
		for _, event := range counter.Events[:first] {
			switch event.Class {
			case "read":
				counter.Read--
			case "write":
				counter.Write--
			case "health":
				counter.Health--
			}
		}
		counter.Total -= int64(first)
		counter.Events = counter.Events[first:]
		if len(counter.Events) == 0 {
			counter.Triggered = false
			counter.Events = nil
		}
	}
	if counter.Triggered {
		rl.floodCounters[key] = counter
		return false, ""
	}
	counter.Events = append(counter.Events, requestFloodEvent{At: now, Class: class})
	counter.Total++
	var classCount int64
	switch class {
	case "read":
		counter.Read++
		classCount = counter.Read
	case "write":
		counter.Write++
		classCount = counter.Write
	case "health":
		counter.Health++
		classCount = counter.Health
	}

	if classCount > 0 && classLimit > 0 && classWindow > 0 {
		normalizedLimit := int64(math.Ceil(float64(classLimit) * 60 / float64(classWindow)))
		threshold := normalizedLimit * 10
		if classCount > threshold {
			counter.Triggered = true
			rl.floodCounters[key] = counter
			return true, fmt.Sprintf("request flood exceeded %s class threshold (%d requests; threshold %d in 60 seconds)", class, classCount, threshold)
		}
	}
	if globalLimit > 0 {
		threshold := int64(globalLimit) * 10
		if counter.Total > threshold {
			counter.Triggered = true
			rl.floodCounters[key] = counter
			return true, fmt.Sprintf("request flood exceeded global threshold (%d requests; threshold %d in 60 seconds)", counter.Total, threshold)
		}
	}
	rl.floodCounters[key] = counter
	return false, ""
}

func (rl *RateLimiter) resetRequestFloodTrigger(ip string) {
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return
	}
	key := rl.counterKey("ip:"+parsedIP.String(), "request_flood")
	rl.mu.Lock()
	counter := rl.floodCounters[key]
	counter.Triggered = false
	rl.floodCounters[key] = counter
	rl.mu.Unlock()
}

func (rl *RateLimiter) loadTemporaryIPBlocks(ctx context.Context) error {
	if rl.db == nil {
		return nil
	}
	table := database.ServerTableName(rl.db, "ip_blocks")
	if _, err := rl.db.ExecWithTimeout(ctx, database.TimeoutSimpleQuery, "DELETE FROM "+table+" WHERE type = ? AND expires_at IS NOT NULL AND expires_at <= CURRENT_TIMESTAMP", "temporary"); err != nil {
		return fmt.Errorf("remove expired temporary IP blocks on load: %w", err)
	}
	rows, err := rl.db.Query(ctx, "SELECT ip, expires_at FROM "+table+" WHERE type = ? AND expires_at > CURRENT_TIMESTAMP", "temporary")
	if err != nil {
		return fmt.Errorf("load temporary IP blocks: %w", err)
	}
	defer closeutil.Close(rows)
	loaded := make(map[string]time.Time)
	for rows.Next() {
		var ip string
		var expiresAt time.Time
		if err := rows.Scan(&ip, &expiresAt); err != nil {
			return fmt.Errorf("read temporary IP block: %w", err)
		}
		if parsedIP := net.ParseIP(ip); parsedIP != nil {
			loaded[parsedIP.String()] = expiresAt.UTC()
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("finish loading temporary IP blocks: %w", err)
	}
	rl.mu.Lock()
	rl.temporaryIPBlocks = loaded
	rl.mu.Unlock()
	return nil
}

func (rl *RateLimiter) IsTemporaryIPBlocked(ip string) bool {
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return false
	}
	ip = parsedIP.String()
	now := rl.now()
	rl.mu.Lock()
	expiresAt, exists := rl.temporaryIPBlocks[ip]
	if exists && !now.Before(expiresAt) {
		delete(rl.temporaryIPBlocks, ip)
		exists = false
	}
	rl.mu.Unlock()
	return exists
}

func (rl *RateLimiter) BlockTemporaryIP(ctx context.Context, ip, reason string, duration time.Duration) (bool, error) {
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return false, fmt.Errorf("temporary IP block requires a valid IP address")
	}
	ip = parsedIP.String()
	now := rl.now().UTC()
	expiresAt := now.Add(duration)
	rl.mu.Lock()
	if existingExpiry, exists := rl.temporaryIPBlocks[ip]; exists && now.Before(existingExpiry) {
		rl.mu.Unlock()
		return false, nil
	}
	rl.mu.Unlock()

	if rl.db != nil {
		table := database.ServerTableName(rl.db, "ip_blocks")
		err := rl.db.Write(ctx, func(tx database.Tx) error {
			result, err := tx.Exec("UPDATE "+table+" SET type = ?, reason = ?, blocked_at = ?, expires_at = ?, offense_count = offense_count + 1, auto_blocked = ? WHERE ip = ?", "temporary", reason, now, expiresAt, true, ip)
			if err != nil {
				return err
			}
			updated, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if updated > 0 {
				return nil
			}
			_, err = tx.Exec("INSERT INTO "+table+" (ip, cidr, type, reason, blocked_at, expires_at, offense_count, auto_blocked) VALUES (?, NULL, ?, ?, ?, ?, ?, ?)", ip, "temporary", reason, now, expiresAt, 1, true)
			return err
		})
		if err != nil {
			return false, fmt.Errorf("persist temporary IP block: %w", err)
		}
	}

	rl.mu.Lock()
	if rl.temporaryIPBlocks == nil {
		rl.temporaryIPBlocks = make(map[string]time.Time)
	}
	rl.temporaryIPBlocks[ip] = expiresAt
	rl.mu.Unlock()
	return true, nil
}

func (rl *RateLimiter) ReleaseTemporaryIPBlock(ctx context.Context, ip string) error {
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return nil
	}
	ip = parsedIP.String()
	rl.mu.Lock()
	_, exists := rl.temporaryIPBlocks[ip]
	rl.mu.Unlock()
	if !exists {
		return nil
	}
	if rl.db != nil {
		table := database.ServerTableName(rl.db, "ip_blocks")
		if _, err := rl.db.ExecWithTimeout(ctx, database.TimeoutSimpleQuery, "DELETE FROM "+table+" WHERE ip = ? AND type = ? AND auto_blocked = ?", ip, "temporary", true); err != nil {
			return fmt.Errorf("release allowlisted temporary IP block: %w", err)
		}
	}
	rl.mu.Lock()
	delete(rl.temporaryIPBlocks, ip)
	rl.mu.Unlock()
	return nil
}

func (rl *RateLimiter) allow(identity, class string, limit, window int, count bool) (bool, time.Duration) {
	if limit <= 0 || window <= 0 || identity == "" {
		return true, 0
	}
	now := rl.now().Unix()
	width := int64(window)
	start := now / width * width
	key := rl.counterKey(identity, class)
	rl.mu.Lock()
	defer rl.mu.Unlock()
	counter := rl.entries[key]
	if counter.WindowStart != start {
		if counter.WindowStart == start-width {
			counter.Previous = counter.Count
		} else {
			counter.Previous = 0
		}
		counter.Count = 0
		counter.WindowStart = start
	}
	used := float64(counter.Previous)*float64(width-(now-start))/float64(width) + float64(counter.Count)
	allowed := used < float64(limit)
	if count {
		counter.Count++
		counter.UpdatedAt = now
		counter.Window = width
		rl.entries[key] = counter
	}
	remaining := time.Duration(start+width-now) * time.Second
	return allowed, remaining
}

// Allow applies the global burst limit for a client identity.
func (rl *RateLimiter) Allow(identity string) bool {
	cfg := rl.currentConfig()
	if cfg == nil {
		return true
	}
	return rl.AllowClass(identity, "global_burst", cfg.GlobalBurst, 60)
}

// AllowClass consumes one request from an endpoint-class counter.
func (rl *RateLimiter) AllowClass(identity, class string, limit, window int) bool {
	allowed, _ := rl.CheckClass(identity, class, limit, window)
	return allowed
}

// CheckClass consumes one request and returns its decision and retry delay.
func (rl *RateLimiter) CheckClass(identity, class string, limit, window int) (bool, time.Duration) {
	status := "allowed"
	if rl.storageUnavailable.Load() && (rl.external == nil || len(rl.key) == 0) {
		if rl.metrics != nil {
			rl.metrics.RecordRateLimit(rateMetricLabel(class), "limited")
		}
		return false, 30 * time.Second
	}
	if rl.external != nil && len(rl.key) > 0 && limit > 0 && window > 0 {
		key := rl.counterKey(identity, class)
		ctx, cancel := context.WithTimeout(context.Background(), rateLimitCacheTimeout)
		counter, allowed, retry, err := rl.external.IncrementRateLimit(ctx, key, rl.now().Unix(), int64(window), int64(limit))
		cancel()
		if err == nil {
			rl.fallback.Store(false)
			rl.mu.Lock()
			rl.entries[key] = rateCounter{Count: counter.Count, Previous: counter.Previous, WindowStart: counter.WindowStart, UpdatedAt: counter.UpdatedAt, Window: int64(window)}
			rl.mu.Unlock()
			if !allowed {
				status = "limited"
			}
			if rl.metrics != nil {
				rl.metrics.RecordRateLimit(rateMetricLabel(class), status)
			}
			return allowed, time.Duration(maxInt64(0, retry)) * time.Second
		}
		rl.fallback.Store(true)
		if rl.storageUnavailable.Load() {
			if rl.metrics != nil {
				rl.metrics.RecordRateLimit(rateMetricLabel(class), "limited")
			}
			return false, 30 * time.Second
		}
		rl.warnOnce.Do(func() {
			if rl.logger != nil {
				rl.logger.Warn("rate-limit cache unavailable; using persisted memory counters", "error", err)
			}
		})
	}
	allowed, retry := rl.allow(identity, class, limit, window, true)
	if !allowed {
		status = "limited"
	}
	if rl.metrics != nil {
		rl.metrics.RecordRateLimit(rateMetricLabel(class), status)
	}
	return allowed, retry
}

// AllowBrowserReport consumes one shared per-IP report token and returns debug-safe counter data.
func (rl *RateLimiter) AllowBrowserReport(identity string, ratePerMinute, capacity int) (bool, time.Duration, map[string]any) {
	if ratePerMinute <= 0 {
		ratePerMinute = 60
	}
	if capacity <= 0 {
		capacity = 10
	}
	if identity == "" {
		return false, time.Second, reportRateLimitDebugContext(0, capacity, ratePerMinute, time.Second)
	}
	if rl.storageUnavailable.Load() && (rl.external == nil || len(rl.key) == 0) {
		return false, 30 * time.Second, reportRateLimitDebugContext(0, capacity, ratePerMinute, 30*time.Second)
	}
	key := rl.counterKey(identity, "browser_reports")
	now := rl.now()
	if rl.external != nil && len(rl.key) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), rateLimitCacheTimeout)
		allowed, retryMilliseconds, tokens, err := rl.external.ConsumeTokenBucket(ctx, key, now.UnixMilli(), int64(ratePerMinute), int64(capacity))
		cancel()
		if err == nil {
			rl.fallback.Store(false)
			if rl.metrics != nil {
				outcome := "allowed"
				if !allowed {
					outcome = "limited"
				}
				rl.metrics.RecordRateLimit("per_endpoint", outcome)
			}
			retry := time.Duration(retryMilliseconds) * time.Millisecond
			return allowed, retry, reportRateLimitDebugContext(float64(capacity)-tokens, capacity, ratePerMinute, retry)
		}
		rl.fallback.Store(true)
		if rl.storageUnavailable.Load() {
			return false, 30 * time.Second, reportRateLimitDebugContext(0, capacity, ratePerMinute, 30*time.Second)
		}
		rl.warnOnce.Do(func() {
			if rl.logger != nil {
				rl.logger.Warn("report rate-limit cache unavailable; using process-local token bucket", "error", err)
			}
		})
	}
	key = "memory:" + key
	rl.mu.Lock()
	if rl.reportBuckets == nil {
		rl.reportBuckets = make(map[string]reportTokenBucket)
	}
	for storedKey, storedBucket := range rl.reportBuckets {
		refillSeconds := (float64(capacity) - storedBucket.Tokens) * 60 / float64(ratePerMinute)
		if now.Sub(storedBucket.UpdatedAt).Seconds() >= refillSeconds {
			delete(rl.reportBuckets, storedKey)
		}
	}
	bucket, exists := rl.reportBuckets[key]
	if !exists {
		bucket = reportTokenBucket{Tokens: float64(capacity), UpdatedAt: now}
	}
	elapsed := now.Sub(bucket.UpdatedAt).Seconds()
	if elapsed < 0 {
		elapsed = 0
	}
	bucket.Tokens = math.Min(float64(capacity), bucket.Tokens+elapsed*float64(ratePerMinute)/60)
	allowed := bucket.Tokens >= 1
	bucket.Tokens--
	bucket.UpdatedAt = now
	retry := time.Duration(math.Ceil(math.Max(0, 1-bucket.Tokens)*60/float64(ratePerMinute)*1000)) * time.Millisecond
	rl.reportBuckets[key] = bucket
	rl.mu.Unlock()
	if rl.metrics != nil {
		outcome := "allowed"
		if !allowed {
			outcome = "limited"
		}
		rl.metrics.RecordRateLimit("per_endpoint", outcome)
	}
	return allowed, retry, reportRateLimitDebugContext(float64(capacity)-bucket.Tokens, capacity, ratePerMinute, retry)
}

func reportRateLimitDebugContext(count float64, capacity, ratePerMinute int, retry time.Duration) map[string]any {
	return map[string]any{
		"check": "rate_limit", "rate_limit_class": "browser_reports",
		"rate_limit_count": math.Ceil(count), "rate_limit_window_seconds": 60,
		"rate_limit_threshold": capacity, "rate_limit_refill_per_minute": ratePerMinute,
		"rate_limit_reset_seconds": int64(math.Ceil(retry.Seconds())),
	}
}

func (rl *RateLimiter) debugContext(identity, class string, limit, window int, retry time.Duration) map[string]any {
	values := map[string]any{
		"check":                     "rate_limit",
		"rate_limit_class":          class,
		"rate_limit_threshold":      limit,
		"rate_limit_window_seconds": window,
		"rate_limit_reset_seconds":  int64(retry.Seconds()),
	}
	if identity == "" || limit <= 0 || window <= 0 {
		return values
	}
	key := rl.counterKey(identity, class)
	rl.mu.Lock()
	counter := rl.entries[key]
	rl.mu.Unlock()
	width := int64(window)
	now := rl.now().Unix()
	start := now / width * width
	previous, current := counter.Previous, counter.Count
	if counter.WindowStart != start {
		if counter.WindowStart == start-width {
			previous = current
		} else {
			previous = 0
		}
		current = 0
	}
	used := float64(previous)*float64(width-(now-start))/float64(width) + float64(current)
	values["rate_limit_count"] = int64(used)
	return values
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func rateMetricLabel(class string) string {
	switch class {
	case "global_burst":
		return "global"
	case "auth_failures":
		return "per_ip"
	case "auth_failures_prefix":
		return "per_ip"
	case "auth_failures_global":
		return "global"
	default:
		return "per_endpoint"
	}
}

// CacheFallback reports whether rate counters currently use the SQLite-backed
// process-memory fallback instead of the configured external cache.
func (rl *RateLimiter) CacheFallback() bool {
	return rl.fallback.Load()
}

// SetCacheFallback marks an externally configured cache that failed at startup.
func (rl *RateLimiter) SetCacheFallback() {
	rl.fallback.Store(true)
}

// AllowStrict counts a sensitive token operation against its dedicated window.
func (rl *RateLimiter) AllowStrict(identity string) (bool, time.Duration) {
	cfg := rl.currentConfig()
	if cfg == nil {
		return true, 0
	}
	return rl.CheckClass(identity, "strict", cfg.Strict.Requests, cfg.Strict.Window)
}

// RecordAuthFailure increments per-IP and server-wide failure windows, plus the
// shared prefix window when tokenPrefix matches a stored bearer-token prefix.
func (rl *RateLimiter) RecordAuthFailure(identity string, tokenPrefix ...string) (bool, time.Duration) {
	cfg := rl.currentConfig()
	if cfg == nil {
		return true, 0
	}
	ipAllowed, retry := rl.CheckClass(identity, "auth_failures", cfg.AuthFailures.Requests, cfg.AuthFailures.Window)
	globalLimit := cfg.AuthFailures.GlobalRequests
	if globalLimit <= 0 {
		globalLimit = 1000
	}
	globalAllowed, globalRetry := rl.CheckClass("auth-failures", "auth_failures_global", globalLimit, cfg.AuthFailures.Window)
	if globalRetry > retry {
		retry = globalRetry
	}
	allowed := ipAllowed && globalAllowed
	if len(tokenPrefix) > 0 && tokenPrefix[0] != "" {
		prefixLimit := cfg.AuthFailures.PrefixRequests
		if prefixLimit <= 0 {
			prefixLimit = 20
		}
		prefixAllowed, prefixRetry := rl.CheckClass("token-prefix:"+tokenPrefix[0], "auth_failures_prefix", prefixLimit, cfg.AuthFailures.Window)
		allowed = allowed && prefixAllowed
		if prefixRetry > retry {
			retry = prefixRetry
		}
	}
	return allowed, retry
}

// RecordAuthFailureForValidCredential applies only the per-IP lockout when a
// valid credential was presented to a route requiring another credential kind.
func (rl *RateLimiter) RecordAuthFailureForValidCredential(identity string) (bool, time.Duration) {
	cfg := rl.currentConfig()
	if cfg == nil {
		return true, 0
	}
	return rl.CheckClass(identity, "auth_failures", cfg.AuthFailures.Requests, cfg.AuthFailures.Window)
}

// AuthLocked reports whether the IP's failed-authentication window is at limit.
func (rl *RateLimiter) AuthLocked(identity string) (bool, time.Duration) {
	cfg := rl.currentConfig()
	if cfg == nil {
		return false, 0
	}
	if rl.storageUnavailable.Load() && (rl.external == nil || len(rl.key) == 0) {
		if rl.metrics != nil {
			rl.metrics.RecordRateLimit("per_ip", "limited")
		}
		return true, 30 * time.Second
	}
	var allowed bool
	var retry time.Duration
	if rl.external != nil && len(rl.key) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), rateLimitCacheTimeout)
		counter, err := rl.external.GetRateLimit(ctx, rl.counterKey(identity, "auth_failures"))
		cancel()
		if err == nil {
			rl.fallback.Store(false)
			allowed, retry = weightedCounterAllowed(counter, rl.now().Unix(), cfg.AuthFailures.Requests, cfg.AuthFailures.Window)
		} else {
			rl.fallback.Store(true)
			if rl.storageUnavailable.Load() && len(rl.key) > 0 {
				return true, 30 * time.Second
			}
			rl.warnOnce.Do(func() {
				if rl.logger != nil {
					rl.logger.Warn("rate-limit cache unavailable; using persisted memory counters", "error", err)
				}
			})
			allowed, retry = rl.allow(identity, "auth_failures", rl.config.AuthFailures.Requests, rl.config.AuthFailures.Window, false)
		}
	} else {
		allowed, retry = rl.allow(identity, "auth_failures", rl.config.AuthFailures.Requests, rl.config.AuthFailures.Window, false)
	}
	status := "allowed"
	if !allowed {
		status = "limited"
	}
	if rl.metrics != nil {
		rl.metrics.RecordRateLimit("per_ip", status)
	}
	return !allowed, retry
}

func weightedCounterAllowed(counter cache.RateLimitCounter, now int64, limit, window int) (bool, time.Duration) {
	if limit <= 0 || window <= 0 {
		return true, 0
	}
	width := int64(window)
	start := now / width * width
	previous, current := counter.Previous, counter.Count
	if counter.WindowStart != start {
		if counter.WindowStart == start-width {
			previous = current
		} else {
			previous = 0
		}
		current = 0
	}
	used := float64(previous)*float64(width-(now-start))/float64(width) + float64(current)
	return used < float64(limit), time.Duration(start+width-now) * time.Second
}

func (rl *RateLimiter) load(ctx context.Context) error {
	if rl.db == nil {
		return nil
	}
	table := database.ServerTableName(rl.db, "rate_limits")
	columns := make(map[string]bool)
	columnRows, err := rl.db.Query(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return err
	}
	for columnRows.Next() {
		var index, notNull, primary int
		var name, kind string
		var defaultValue any
		if err := columnRows.Scan(&index, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
			_ = columnRows.Close()
			return err
		}
		columns[name] = true
	}
	if err := columnRows.Err(); err != nil {
		_ = columnRows.Close()
		return err
	}
	if err := columnRows.Close(); err != nil {
		return err
	}
	legacy := columns["ip"] && columns["endpoint"]
	rl.legacyTable = legacy
	query := "SELECT key, count, prev_count, window_start, updated_at FROM " + table
	if legacy {
		windowEpoch := "CASE WHEN typeof(window_start) IN ('integer','real') THEN CAST(window_start AS INTEGER) ELSE COALESCE(CAST(strftime('%s',window_start) AS INTEGER),0) END"
		query = "SELECT key, ip, endpoint, count, prev_count, " + windowEpoch + ", CASE WHEN updated_at > 0 THEN updated_at ELSE " + windowEpoch + " END FROM " + table
	}
	rows, err := rl.db.Query(ctx, query)
	if err != nil {
		return err
	}
	loaded := make(map[string]rateCounter)
	var migrations []struct {
		ip, endpoint, key string
		counter           rateCounter
	}
	for rows.Next() {
		var key sql.NullString
		var counter rateCounter
		var oldIP, oldEndpoint sql.NullString
		var scanErr error
		if legacy {
			scanErr = rows.Scan(&key, &oldIP, &oldEndpoint, &counter.Count, &counter.Previous, &counter.WindowStart, &counter.UpdatedAt)
		} else {
			scanErr = rows.Scan(&key, &counter.Count, &counter.Previous, &counter.WindowStart, &counter.UpdatedAt)
		}
		if scanErr != nil {
			return errors.Join(scanErr, rows.Close())
		}
		resolvedKey := key.String
		if legacy && oldIP.Valid && oldEndpoint.Valid {
			if key.Valid && key.String == oldIP.String && len(key.String) == 64 {
				resolvedKey = key.String
			} else {
				resolvedKey = rl.counterKey("ip:"+oldIP.String, oldEndpoint.String)
			}
			if key.String != resolvedKey {
				migrations = append(migrations, struct {
					ip, endpoint, key string
					counter           rateCounter
				}{ip: oldIP.String, endpoint: oldEndpoint.String, key: resolvedKey, counter: counter})
			}
		}
		if resolvedKey != "" && counter.WindowStart > rl.now().Unix()-rateLimitRetentionSeconds {
			loaded[resolvedKey] = counter
		}
	}
	if err := rows.Err(); err != nil {
		return errors.Join(err, rows.Close())
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, migration := range migrations {
		if _, err := rl.db.ExecWithTimeout(ctx, database.TimeoutWrite, "UPDATE "+table+" SET key=?,ip=?,endpoint=?,window_start=?,updated_at=? WHERE ip=? AND endpoint=?", migration.key, migration.key, migration.endpoint, migration.counter.WindowStart, migration.counter.UpdatedAt, migration.ip, migration.endpoint); err != nil {
			return err
		}
	}
	if legacy {
		index := database.ServerTableName(rl.db, "idx_rate_limits_key")
		if _, err := rl.db.ExecWithTimeout(ctx, database.TimeoutMigration, "CREATE UNIQUE INDEX IF NOT EXISTS "+index+" ON "+table+"(key)"); err != nil {
			return err
		}
	}
	rl.mu.Lock()
	rl.entries = loaded
	rl.mu.Unlock()
	return nil
}

func (rl *RateLimiter) flushLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	defer close(rl.done)
	for {
		select {
		case <-ticker.C:
			if rl.storageUnavailable.Load() && rl.db != nil && len(rl.key) > 0 {
				if err := rl.load(context.Background()); err == nil {
					rl.storageUnavailable.Store(false)
				}
			}
			if err := rl.flush(context.Background()); err != nil && rl.logger != nil {
				rl.logger.Warn("failed to persist rate-limit counters", "error", err)
			}
		case <-rl.stop:
			if err := rl.flush(context.Background()); err != nil && rl.logger != nil {
				rl.logger.Warn("failed to persist rate-limit counters during shutdown", "error", err)
			}
			return
		}
	}
}

func (rl *RateLimiter) flush(ctx context.Context) error {
	rl.mu.Lock()
	snapshot := make(map[string]rateCounter, len(rl.entries))
	nowTime := rl.now()
	now := nowTime.Unix()
	cutoff := now - rateLimitRetentionSeconds
	for key, counter := range rl.entries {
		stale := counter.UpdatedAt < cutoff
		if !stale && counter.Window > 0 {
			currentStart := now / counter.Window * counter.Window
			stale = counter.WindowStart < currentStart-counter.Window
		}
		if stale {
			delete(rl.entries, key)
			continue
		}
		snapshot[key] = counter
	}
	floodCutoff := nowTime.Add(-60 * time.Second)
	for key, counter := range rl.floodCounters {
		if len(counter.Events) == 0 || !counter.Events[len(counter.Events)-1].At.After(floodCutoff) {
			delete(rl.floodCounters, key)
		}
	}
	currentTime := time.Unix(now, 0)
	for ip, expiresAt := range rl.temporaryIPBlocks {
		if !currentTime.Before(expiresAt) {
			delete(rl.temporaryIPBlocks, ip)
		}
	}
	rl.mu.Unlock()
	if rl.db == nil {
		return nil
	}
	table := database.ServerTableName(rl.db, "rate_limits")
	return rl.db.Write(ctx, func(tx database.Tx) error {
		for key, counter := range snapshot {
			query := "INSERT INTO " + table + " (key,count,prev_count,window_start,updated_at) VALUES (?,?,?,?,?) ON CONFLICT(key) DO UPDATE SET count=excluded.count,prev_count=excluded.prev_count,window_start=excluded.window_start,updated_at=excluded.updated_at"
			args := []any{key, counter.Count, counter.Previous, counter.WindowStart, counter.UpdatedAt}
			if rl.legacyTable {
				query = "INSERT INTO " + table + " (ip,endpoint,key,count,prev_count,window_start,updated_at) VALUES (?,?,?,?,?,?,?) ON CONFLICT(key) DO UPDATE SET ip=excluded.ip,endpoint=excluded.endpoint,count=excluded.count,prev_count=excluded.prev_count,window_start=excluded.window_start,updated_at=excluded.updated_at"
				args = []any{key, "keyed", key, counter.Count, counter.Previous, counter.WindowStart, counter.UpdatedAt}
			}
			if _, err := tx.Exec(query, args...); err != nil {
				return err
			}
		}
		_, err := tx.Exec("DELETE FROM "+table+" WHERE window_start <= ?", cutoff)
		return err
	})
}

// Close flushes all in-memory counters before the database is shut down.
func (rl *RateLimiter) Close() error {
	rl.mu.Lock()
	if rl.closed {
		rl.mu.Unlock()
		return nil
	}
	rl.closed = true
	rl.mu.Unlock()
	if rl.done != nil {
		close(rl.stop)
		<-rl.done
	}
	return nil
}
