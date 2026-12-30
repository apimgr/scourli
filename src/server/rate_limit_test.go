package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
)

type trackedRateLimitBody struct {
	reader *strings.Reader
	read   bool
}

func (body *trackedRateLimitBody) Read(target []byte) (int, error) {
	body.read = true
	return body.reader.Read(target)
}

func (*trackedRateLimitBody) Close() error { return nil }

type countingAtomicRateLimitCache struct {
	calls      int
	tokenCalls int
}

type blockingAtomicRateLimitCache struct{}

func (blockingAtomicRateLimitCache) IncrementRateLimit(ctx context.Context, _ string, _, _, _ int64) (cache.RateLimitCounter, bool, int64, error) {
	<-ctx.Done()
	return cache.RateLimitCounter{}, false, 0, ctx.Err()
}

func (blockingAtomicRateLimitCache) GetRateLimit(ctx context.Context, _ string) (cache.RateLimitCounter, error) {
	<-ctx.Done()
	return cache.RateLimitCounter{}, ctx.Err()
}

func (blockingAtomicRateLimitCache) ConsumeTokenBucket(ctx context.Context, _ string, _, _, _ int64) (bool, int64, float64, error) {
	<-ctx.Done()
	return false, 0, 0, ctx.Err()
}

func TestRateLimiterExternalCacheTimeoutFallsBackToMemory(t *testing.T) {
	limiter := NewRateLimiter(&config.RateLimitConfig{AuthFailures: config.RateLimitEndpointConfig{Requests: 5, Window: 900}})
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	limiter.external = blockingAtomicRateLimitCache{}

	started := time.Now()
	allowed, _ := limiter.RecordAuthFailure("ip:192.0.2.82")
	if !allowed {
		t.Fatal("first authentication failure was unexpectedly limited")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("external cache timeout took %s, want under one second", elapsed)
	}
	if got := len(limiter.entries); got != 2 {
		t.Fatalf("in-memory fallback entries = %d, want IP and global counters", got)
	}
}

func TestRecordAuthFailureAppliesPrefixAndGlobalBudgets(t *testing.T) {
	limiter := NewRateLimiter(&config.RateLimitConfig{AuthFailures: config.RateLimitEndpointConfig{
		Requests: 100, Window: 60, PrefixRequests: 2, GlobalRequests: 4,
	}})
	defer limiter.Close()
	base := time.Unix(1_700_000_000, 0)
	limiter.now = func() time.Time { return base }

	for attempt := 1; attempt <= 2; attempt++ {
		if allowed, _ := limiter.RecordAuthFailure("ip:192.0.2.1", "own_abcd"); !allowed {
			t.Fatalf("prefix attempt %d was limited before its budget", attempt)
		}
	}
	if allowed, _ := limiter.RecordAuthFailure("ip:192.0.2.2", "own_abcd"); allowed {
		t.Fatal("third failed comparison for one token prefix was not limited")
	}
	if allowed, _ := limiter.RecordAuthFailure("ip:192.0.2.3", "own_efgh"); !allowed {
		t.Fatal("a different token prefix was limited by the first prefix budget")
	}
	if allowed, _ := limiter.RecordAuthFailure("ip:192.0.2.4", "own_ijkl"); allowed {
		t.Fatal("failed authentication exceeded the server-wide budget without being limited")
	}
}

func TestValidCredentialDoesNotConsumeGlobalOrPrefixAuthBudgets(t *testing.T) {
	limiter := NewRateLimiter(&config.RateLimitConfig{AuthFailures: config.RateLimitEndpointConfig{
		Requests: 100, Window: 60, PrefixRequests: 1, GlobalRequests: 1,
	}})
	defer limiter.Close()
	if allowed, _ := limiter.RecordAuthFailure("ip:192.0.2.1", "own_abcd"); !allowed {
		t.Fatal("first invalid credential was unexpectedly limited")
	}
	if allowed, _ := limiter.RecordAuthFailureForValidCredential("ip:192.0.2.2"); !allowed {
		t.Fatal("valid credential was limited by global or prefix budget")
	}
	if allowed, _ := limiter.RecordAuthFailure("ip:192.0.2.3", "own_efgh"); allowed {
		t.Fatal("invalid credential exceeded the global budget without being limited")
	}
}

func TestStoredOperatorAndMetricsPrefixesShareFailureBudget(t *testing.T) {
	for _, test := range []struct {
		name   string
		prefix string
		set    func(*config.ServerConfig, string)
	}{
		{name: "operator", prefix: "adm_", set: func(cfg *config.ServerConfig, token string) { cfg.Server.Token = token }},
		{name: "metrics", prefix: "mtr_", set: func(cfg *config.ServerConfig, token string) { cfg.Server.Metrics.Auth.Tokens.Prometheus = token }},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.DefaultServerConfig()
			cfg.Server.RateLimit.AuthFailures = config.RateLimitEndpointConfig{Requests: 100, Window: 60, PrefixRequests: 1, GlobalRequests: 100}
			stored := test.prefix + "AAAA" + strings.Repeat("A", 28)
			presented := test.prefix + "AAAA" + strings.Repeat("B", 28)
			test.set(cfg, stored)
			limiter := NewRateLimiter(&cfg.Server.RateLimit)
			defer limiter.Close()
			server := &Server{config: cfg, rateLimiter: limiter, middleware: &Middleware{config: cfg}}
			for attempt := 1; attempt <= 2; attempt++ {
				request := httptest.NewRequest(http.MethodGet, "/server/metrics", nil)
				request.RemoteAddr = "192.0.2." + strconv.Itoa(attempt) + ":1234"
				request.Header.Set("Authorization", "Bearer "+presented)
				allowed, _ := server.recordAuthFailure(request)
				if allowed != (attempt == 1) {
					t.Fatalf("invalid %s credential attempt %d allowed = %t, want %t", test.name, attempt, allowed, attempt == 1)
				}
			}
		})
	}
}

func TestValidStoredOperatorCredentialDoesNotConsumeSharedPrefixBudget(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.RateLimit.AuthFailures = config.RateLimitEndpointConfig{Requests: 100, Window: 60, PrefixRequests: 1, GlobalRequests: 100}
	stored := "adm_AAAA" + strings.Repeat("A", 28)
	cfg.Server.Token = stored
	limiter := NewRateLimiter(&cfg.Server.RateLimit)
	defer limiter.Close()
	server := &Server{config: cfg, rateLimiter: limiter, middleware: &Middleware{config: cfg}}
	validRequest := httptest.NewRequest(http.MethodGet, "/server/metrics", nil)
	validRequest.RemoteAddr = "192.0.2.10:1234"
	validRequest.Header.Set("Authorization", "Bearer "+stored)
	if allowed, _ := server.recordAuthFailure(validRequest); !allowed {
		t.Fatal("valid operator credential was blocked by auth-failure budgets")
	}
	invalidRequest := httptest.NewRequest(http.MethodGet, "/server/metrics", nil)
	invalidRequest.RemoteAddr = "192.0.2.11:1234"
	invalidRequest.Header.Set("Authorization", "Bearer adm_AAAA"+strings.Repeat("B", 28))
	if allowed, _ := server.recordAuthFailure(invalidRequest); !allowed {
		t.Fatal("valid credential consumed the shared prefix budget")
	}
}

func (cacheBackend *countingAtomicRateLimitCache) IncrementRateLimit(_ context.Context, _ string, now, window, _ int64) (cache.RateLimitCounter, bool, int64, error) {
	cacheBackend.calls++
	return cache.RateLimitCounter{Count: 1, WindowStart: now / window * window, UpdatedAt: now}, true, window, nil
}

func (cacheBackend *countingAtomicRateLimitCache) GetRateLimit(context.Context, string) (cache.RateLimitCounter, error) {
	return cache.RateLimitCounter{}, nil
}

func (cacheBackend *countingAtomicRateLimitCache) ConsumeTokenBucket(context.Context, string, int64, int64, int64) (bool, int64, float64, error) {
	cacheBackend.tokenCalls++
	return true, 0, 1, nil
}

func TestRateLimiterExternalRequestIncrementsOnce(t *testing.T) {
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	backend := &countingAtomicRateLimitCache{}
	limiter.external = backend
	allowed, _ := limiter.CheckClass("owner:opaque", "read", 5, 60)
	if !allowed {
		t.Fatal("first request was unexpectedly limited")
	}
	if backend.calls != 1 {
		t.Fatalf("external increment calls = %d, want one per request", backend.calls)
	}
}

func TestBrowserReportTokenBucketUsesBurstAndRefill(t *testing.T) {
	now := time.Unix(120, 0)
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	limiter.now = func() time.Time { return now }
	for attempt := 0; attempt < 2; attempt++ {
		allowed, _, _ := limiter.AllowBrowserReport("ip:192.0.2.80", 60, 2)
		if !allowed {
			t.Fatalf("burst request %d was limited", attempt+1)
		}
	}
	allowed, retry, _ := limiter.AllowBrowserReport("ip:192.0.2.80", 60, 2)
	if allowed || retry != 2*time.Second {
		t.Fatalf("exhausted bucket = (%t, %s), want denied with two-second debt refill", allowed, retry)
	}
	now = now.Add(3 * time.Second)
	allowed, _, _ = limiter.AllowBrowserReport("ip:192.0.2.80", 60, 2)
	if !allowed {
		t.Fatal("token bucket did not recover after refill")
	}
	for key := range limiter.reportBuckets {
		if strings.Contains(key, "192.0.2.80") {
			t.Fatal("raw IP address was stored in the report token bucket")
		}
	}
}

func TestBrowserReportTokenBucketUsesAtomicSharedCache(t *testing.T) {
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	backend := &countingAtomicRateLimitCache{}
	limiter.external = backend
	allowed, _, _ := limiter.AllowBrowserReport("ip:192.0.2.81", 60, 10)
	if !allowed || backend.tokenCalls != 1 {
		t.Fatalf("shared bucket result = (%t, calls=%d), want allowed with one atomic consume", allowed, backend.tokenCalls)
	}
}

func TestBrowserReportMiddlewareUsesSharedBucketAndEmptyLimitBody(t *testing.T) {
	configValue := config.DefaultServerConfig()
	configValue.Web.Reports = config.WebReportsConfig{RateLimitPerMinute: 60, RateLimitPerIPBurst: 1}
	limiter := NewRateLimiter(&configValue.Server.RateLimit)
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	limiter.now = func() time.Time { return time.Unix(120, 0) }
	middleware := NewMiddleware(configValue, nil)
	server := &Server{config: configValue}
	called := 0
	handler := Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	}), middleware.RateLimit(limiter), server.normalizeRequestInputs)
	var bodies []*trackedRateLimitBody
	for attempt := 0; attempt < 2; attempt++ {
		request := httptest.NewRequest(http.MethodPost, "http://search.example.test/api/v1/server/reports/csp", nil)
		request.Header.Set("Content-Type", "application/json")
		body := &trackedRateLimitBody{reader: strings.NewReader(`{"message":"report"}`)}
		bodies = append(bodies, body)
		request.Body = body
		request.ContentLength = int64(len(`{"message":"report"}`))
		request.RemoteAddr = "192.0.2.90:1234"
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if attempt == 0 && response.Code != http.StatusNoContent {
			t.Fatalf("first report status = %d, want 204", response.Code)
		}
		if attempt == 1 && (response.Code != http.StatusTooManyRequests || response.Body.Len() != 0 || response.Header().Get("Retry-After") == "") {
			t.Fatalf("limited report response = %d %q Retry-After=%q", response.Code, response.Body.String(), response.Header().Get("Retry-After"))
		}
	}
	if called != 1 {
		t.Fatalf("report handler calls = %d, want one", called)
	}
	if !bodies[0].read || bodies[1].read {
		t.Fatalf("report body read states = [%t %t], want [true false]", bodies[0].read, bodies[1].read)
	}
}

func TestRateLimiterWeightedAlignedWindow(t *testing.T) {
	now := time.Unix(120, 0)
	limiter := NewRateLimiter(&config.RateLimitConfig{
		Read: config.RateLimitEndpointConfig{Requests: 2, Window: 60},
	})
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	limiter.now = func() time.Time { return now }

	if !limiter.AllowClass("ip:192.0.2.1", "read", 2, 60) {
		t.Fatal("first request was limited")
	}
	now = time.Unix(130, 0)
	if !limiter.AllowClass("ip:192.0.2.1", "read", 2, 60) {
		t.Fatal("second request was limited")
	}
	now = time.Unix(180, 0)
	if limiter.AllowClass("ip:192.0.2.1", "read", 2, 60) {
		t.Fatal("previous-window traffic was not weighted")
	}
	now = time.Unix(240, 0)
	if !limiter.AllowClass("ip:192.0.2.1", "read", 2, 60) {
		t.Fatal("request was still limited after weighted history decayed")
	}
	for key := range limiter.entries {
		if strings.Contains(key, "192.0.2.1") {
			t.Fatal("raw IP address was stored as a rate-limit key")
		}
	}
	partial := NewRateLimiter(&config.RateLimitConfig{})
	defer partial.Close()
	partial.key = []byte("test-installation-secret")
	partial.now = func() time.Time { return now }
	now = time.Unix(120, 0)
	partial.AllowClass("ip:192.0.2.2", "read", 2, 60)
	now = time.Unix(130, 0)
	partial.AllowClass("ip:192.0.2.2", "read", 2, 60)
	now = time.Unix(181, 0)
	if !partial.AllowClass("ip:192.0.2.2", "read", 2, 60) {
		t.Fatal("weighted previous-window usage did not decay inside the current window")
	}
}

func TestRateLimiterExpiresMemoryEntryAfterWeightedWindows(t *testing.T) {
	now := time.Unix(120, 0)
	limiter := NewRateLimiter(&config.RateLimitConfig{
		Read: config.RateLimitEndpointConfig{Requests: 2, Window: 60},
	})
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	limiter.now = func() time.Time { return now }
	limiter.AllowClass("ip:192.0.2.50", "read", 2, 60)
	if len(limiter.entries) != 1 {
		t.Fatalf("entry count before expiry = %d, want 1", len(limiter.entries))
	}
	now = time.Unix(240, 0)
	if err := limiter.flush(context.Background()); err != nil {
		t.Fatalf("expire memory counters: %v", err)
	}
	if len(limiter.entries) != 0 {
		t.Fatalf("entry count after both weighted windows = %d, want 0", len(limiter.entries))
	}
}

func TestRateLimitMiddlewareUsesEndpointClassesAndRetryAfter(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.RateLimit.Read = config.RateLimitEndpointConfig{Requests: 1, Window: 60}
	cfg.Server.RateLimit.Write = config.RateLimitEndpointConfig{Requests: 1, Window: 60}
	cfg.Server.RateLimit.Health = config.RateLimitEndpointConfig{Requests: 2, Window: 60}
	cfg.Server.RateLimit.GlobalBurst = 10
	limiter := NewRateLimiter(&cfg.Server.RateLimit)
	defer limiter.Close()
	middleware := NewMiddleware(cfg, nil)
	handler := middleware.RateLimit(limiter)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	request := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = "192.0.2.20:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if got := request(http.MethodGet, "/search"); got.Code != http.StatusNoContent {
		t.Fatalf("first read status = %d", got.Code)
	}
	if got := request(http.MethodPost, "/preferences"); got.Code != http.StatusNoContent {
		t.Fatalf("write class was incorrectly combined with read: status = %d", got.Code)
	}
	limited := request(http.MethodGet, "/search")
	if limited.Code != http.StatusTooManyRequests {
		t.Fatalf("second read status = %d, want 429", limited.Code)
	}
	if limited.Header().Get("Retry-After") == "" {
		t.Fatal("rate-limit response omitted Retry-After")
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if got := request(http.MethodGet, "/server/healthz"); got.Code != http.StatusNoContent {
			t.Fatalf("health request %d status = %d", attempt, got.Code)
		}
	}
	if got := request(http.MethodGet, "/server/healthz"); got.Code != http.StatusTooManyRequests {
		t.Fatalf("third health request status = %d, want 429", got.Code)
	}
}

func TestRateLimitReportingResponseIsEmpty(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Web.Reports.RateLimitPerIPBurst = 1
	limiter := NewRateLimiter(&cfg.Server.RateLimit)
	defer limiter.Close()
	middleware := NewMiddleware(cfg, nil)
	handler := middleware.RateLimit(limiter)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for attempt := 0; attempt < 2; attempt++ {
		path := "/api/v1/server/reports/csp"
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.RemoteAddr = "1.1.1.1:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if attempt == 0 && rec.Code != http.StatusNoContent {
			t.Fatalf("first report response = %d, want 204", rec.Code)
		}
		if attempt == 1 && (rec.Code != http.StatusTooManyRequests || rec.Body.Len() != 0 || rec.Header().Get("Retry-After") == "") {
			t.Fatalf("limited reporting response = (%d, %q), want (429, empty) with Retry-After", rec.Code, rec.Body.String())
		}
	}
}

func TestRateLimitAuthLockoutPrecedesValidTokenIdentity(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.RateLimit.AuthFailures = config.RateLimitEndpointConfig{Requests: 1, Window: 900}
	limiter := NewRateLimiter(&cfg.Server.RateLimit)
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	limiter.RecordAuthFailure("ip:192.0.2.30")
	middleware := NewMiddleware(cfg, nil)
	middleware.SetRateIdentityResolver(func(*http.Request) string { return "bearer:valid-token" })
	handler := middleware.RateLimit(limiter)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/search", nil)
	req.RemoteAddr = "192.0.2.30:1234"
	req.Header.Set("Authorization", "Bearer valid-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("locked IP with valid token status = %d, want 429", rec.Code)
	}
}

func TestRateLimiterAuthFailuresLockOutIP(t *testing.T) {
	now := time.Unix(900, 0)
	limiter := NewRateLimiter(&config.RateLimitConfig{
		AuthFailures: config.RateLimitEndpointConfig{Requests: 5, Window: 900},
	})
	defer limiter.Close()
	limiter.key = []byte("test-installation-secret")
	limiter.now = func() time.Time { return now }

	for attempt := 0; attempt < 5; attempt++ {
		limiter.RecordAuthFailure("ip:192.0.2.9")
	}
	if locked, retry := limiter.AuthLocked("ip:192.0.2.9"); !locked || retry <= 0 {
		t.Fatalf("auth lockout = (%v, %s), want locked with a retry delay", locked, retry)
	}
	if locked, _ := limiter.AuthLocked("ip:192.0.2.10"); locked {
		t.Fatal("auth failure lockout leaked across client IPs")
	}
	now = now.Add(901 * time.Second)
	if locked, _ := limiter.AuthLocked("ip:192.0.2.9"); locked {
		t.Fatal("auth lockout remained after its window expired")
	}
}

func TestRateLimitIdentityUsesDedicatedI2PRelayBucket(t *testing.T) {
	cfg := config.DefaultServerConfig()
	middleware := NewMiddleware(cfg, nil)
	middleware.SetI2PRelayResolver(func(r *http.Request) bool {
		return r.RemoteAddr == "127.0.0.1:64000"
	})
	i2pRequest := httptest.NewRequest(http.MethodGet, "http://site.b32.i2p/", nil)
	i2pRequest.RemoteAddr = "127.0.0.1:64000"
	if got := middleware.clientIdentity(i2pRequest); got != "i2p" {
		t.Fatalf("I2P rate-limit identity = %q, want the dedicated bucket", got)
	}
	forgedHost := httptest.NewRequest(http.MethodGet, "http://site.b32.i2p/", nil)
	forgedHost.RemoteAddr = "127.0.0.1:64001"
	if got := middleware.clientIdentity(forgedHost); got == "i2p" {
		t.Fatal("an I2P Host header selected the dedicated relay bucket")
	}
}

func TestRateLimiterFlushesAndRestoresSQLiteCounters(t *testing.T) {
	manager, err := database.NewDatabaseManager(&database.DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 1, MaxIdle: 1, Lifetime: 60})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if err := database.InitSchema(context.Background(), manager); err != nil {
		t.Fatalf("initialize schema: %v", err)
	}
	key := []byte("installation-secret-for-test")
	limitConfig := &config.RateLimitConfig{Read: config.RateLimitEndpointConfig{Requests: 1, Window: 60}}
	first := NewRateLimiter(limitConfig)
	defer first.Close()
	if err := first.ConfigurePersistence(manager.ServerDB(), key, nil, nil); err != nil {
		t.Fatalf("configure persistence: %v", err)
	}
	if !first.AllowClass("ip:192.0.2.41", "read", 1, 60) {
		t.Fatal("first request was limited")
	}
	if err := first.flush(context.Background()); err != nil {
		t.Fatalf("flush counters: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first limiter: %v", err)
	}
	second := NewRateLimiter(limitConfig)
	defer second.Close()
	if err := second.ConfigurePersistence(manager.ServerDB(), key, nil, nil); err != nil {
		t.Fatalf("restore counters: %v", err)
	}
	if second.AllowClass("ip:192.0.2.41", "read", 1, 60) {
		t.Fatal("persisted counter was not restored")
	}
}

func TestRateLimiterPersistenceExpiresRowsByWindowStart(t *testing.T) {
	manager, err := database.NewDatabaseManager(&database.DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 1, MaxIdle: 1, Lifetime: 60})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if err := database.InitSchema(context.Background(), manager); err != nil {
		t.Fatalf("initialize schema: %v", err)
	}
	now := time.Unix(1_800_000_000, 0)
	key := []byte("installation-secret-for-test")
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	limiter.now = func() time.Time { return now }
	if err := limiter.ConfigurePersistence(manager.ServerDB(), key, nil, nil); err != nil {
		t.Fatalf("configure persistence: %v", err)
	}
	counterKey := limiter.counterKey("ip:192.0.2.43", "read")
	table := database.ServerTableName(manager.ServerDB(), "rate_limits")
	if _, err := manager.ServerDB().Exec(context.Background(), "INSERT INTO "+table+" (key,count,prev_count,window_start,updated_at) VALUES (?,?,?,?,?)", counterKey, 1, 0, now.Unix()-rateLimitRetentionSeconds, now.Unix()); err != nil {
		t.Fatalf("insert expired window: %v", err)
	}
	if err := limiter.load(context.Background()); err != nil {
		t.Fatalf("load expired window: %v", err)
	}
	if len(limiter.entries) != 0 {
		t.Fatalf("loaded %d expired counters, want none", len(limiter.entries))
	}
	if err := limiter.flush(context.Background()); err != nil {
		t.Fatalf("flush expired window: %v", err)
	}
	var remaining int
	if err := manager.ServerDB().QueryRow(context.Background(), "SELECT COUNT(*) FROM "+table+" WHERE key=?", counterKey).Scan(&remaining); err != nil {
		t.Fatalf("count expired windows: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("persisted expired rows = %d, want 0", remaining)
	}
	if err := limiter.Close(); err != nil {
		t.Errorf("close limiter: %v", err)
	}
}

func TestRateLimiterMigratesLegacyRawIPCounter(t *testing.T) {
	manager, err := database.NewDatabaseManager(&database.DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 1, MaxIdle: 1, Lifetime: 60})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	db := manager.ServerDB()
	if _, err := db.Exec(context.Background(), `CREATE TABLE rate_limits (ip TEXT NOT NULL, endpoint TEXT NOT NULL, count INTEGER NOT NULL DEFAULT 1, window_start DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, PRIMARY KEY(ip, endpoint))`); err != nil {
		t.Fatalf("create legacy rate-limit table: %v", err)
	}
	if err := database.InitSchema(context.Background(), manager); err != nil {
		t.Fatalf("migrate schema: %v", err)
	}
	now := time.Now().Unix()
	start := now / 60 * 60
	if _, err := db.Exec(context.Background(), `INSERT INTO rate_limits (ip, endpoint, count, window_start, updated_at) VALUES (?, ?, ?, ?, ?)`, "192.0.2.42", "read", 1, start, now); err != nil {
		t.Fatalf("seed legacy counter: %v", err)
	}
	limiter := NewRateLimiter(&config.RateLimitConfig{Read: config.RateLimitEndpointConfig{Requests: 1, Window: 60}})
	defer limiter.Close()
	if err := limiter.ConfigurePersistence(db, []byte("installation-secret-for-test"), nil, nil); err != nil {
		t.Fatalf("load legacy counter: %v", err)
	}
	if limiter.AllowClass("ip:192.0.2.42", "read", 1, 60) {
		t.Fatal("legacy counter did not preserve rate-limit state")
	}
	var remaining int
	if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM rate_limits WHERE ip = ?`, "192.0.2.42").Scan(&remaining); err != nil {
		t.Fatalf("check raw IP removal: %v", err)
	}
	if remaining != 0 {
		t.Fatal("legacy raw IP remains in the rate-limit table")
	}
	if err := limiter.Close(); err != nil {
		t.Fatalf("persist migrated counter: %v", err)
	}
	restored := NewRateLimiter(&config.RateLimitConfig{Read: config.RateLimitEndpointConfig{Requests: 1, Window: 60}})
	defer restored.Close()
	if err := restored.ConfigurePersistence(db, []byte("installation-secret-for-test"), nil, nil); err != nil {
		t.Fatalf("reload migrated counter: %v", err)
	}
	if restored.AllowClass("ip:192.0.2.42", "read", 1, 60) {
		t.Fatal("reloading migrated data changed the counter key")
	}
}
