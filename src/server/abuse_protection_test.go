package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/logging"
)

func TestRequestFloodThresholdsCountRejectedRequests(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	defer limiter.Close()
	limiter.key = []byte("request-flood-test-secret")
	limiter.now = func() time.Time { return now }

	for request := 1; request <= 20; request++ {
		if detected, _ := limiter.RecordRequestFlood("192.0.2.20", "read", 2, 60, 240); detected {
			t.Fatalf("request %d triggered the 10x threshold at 20 requests", request)
		}
	}
	if detected, reason := limiter.RecordRequestFlood("192.0.2.20", "read", 2, 60, 240); !detected || reason == "" {
		t.Fatalf("request 21 flood = (%t, %q), want triggered with a reason", detected, reason)
	}
	if detected, _ := limiter.RecordRequestFlood("192.0.2.20", "read", 2, 60, 240); detected {
		t.Fatal("request flood triggered more than once in one abuse window")
	}
	key := limiter.counterKey("ip:192.0.2.20", "request_flood")
	if got := len(limiter.floodCounters[key].Events); got != 21 {
		t.Fatalf("triggered counter retained %d events, want no growth after the threshold", got)
	}

	now = now.Add(time.Minute)
	for request := 1; request <= 20; request++ {
		if detected, _ := limiter.RecordRequestFlood("192.0.2.20", "read", 2, 60, 240); detected {
			t.Fatalf("new-window request %d triggered before the threshold", request)
		}
	}
	if detected, _ := limiter.RecordRequestFlood("192.0.2.20", "read", 2, 60, 240); !detected {
		t.Fatal("request flood counter did not reset after its 60-second window")
	}
}

func TestRequestFloodGlobalThresholdCountsAllClasses(t *testing.T) {
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	defer limiter.Close()
	limiter.key = []byte("request-flood-global-test-secret")
	limiter.now = func() time.Time { return time.Unix(1_800_000_000, 0) }

	for request := 1; request <= 20; request++ {
		if detected, _ := limiter.RecordRequestFlood("192.0.2.21", "other", 0, 0, 2); detected {
			t.Fatalf("request %d triggered the global threshold at 20 requests", request)
		}
	}
	if detected, _ := limiter.RecordRequestFlood("192.0.2.21", "other", 0, 0, 2); !detected {
		t.Fatal("global request threshold did not include unclassified methods")
	}
}

func TestRequestFloodUsesSlidingWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	defer limiter.Close()
	limiter.key = []byte("request-flood-sliding-test-secret")
	limiter.now = func() time.Time { return now }
	for request := 0; request < 5; request++ {
		limiter.RecordRequestFlood("192.0.2.25", "read", 1, 60, 100)
	}
	now = now.Add(30 * time.Second)
	for request := 0; request < 5; request++ {
		if detected, _ := limiter.RecordRequestFlood("192.0.2.25", "read", 1, 60, 100); detected {
			t.Fatalf("request %d triggered at the threshold rather than above it", request+1)
		}
	}
	if detected, _ := limiter.RecordRequestFlood("192.0.2.25", "read", 1, 60, 100); !detected {
		t.Fatal("sliding-window threshold did not combine requests across the minute boundary")
	}
}

func TestRequestFloodSlidingWindowPreservesSubsecondPrecision(t *testing.T) {
	now := time.Unix(1_800_000_000, 900_000_000)
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	defer limiter.Close()
	limiter.key = []byte("request-flood-precision-test-secret")
	limiter.now = func() time.Time { return now }
	for request := 0; request < 10; request++ {
		if detected, _ := limiter.RecordRequestFlood("192.0.2.26", "read", 1, 60, 100); detected {
			t.Fatalf("request %d triggered at the threshold", request+1)
		}
	}

	// These events are 59.2 seconds old and must still count in the 60-second window.
	now = now.Add(59*time.Second + 200*time.Millisecond)
	if detected, _ := limiter.RecordRequestFlood("192.0.2.26", "read", 1, 60, 100); !detected {
		t.Fatal("request flood counter discarded events before the 60-second window elapsed")
	}
}

func TestTemporaryIPBlockPersistsAndExpires(t *testing.T) {
	manager, err := database.NewDatabaseManager(&database.DatabaseConfig{Driver: "sqlite", DataDir: newProjectTempDir(t), MaxOpen: 2, MaxIdle: 1, Lifetime: 60})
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

	now := time.Now().UTC().Truncate(time.Second)
	first := NewRateLimiter(&config.RateLimitConfig{})
	first.now = func() time.Time { return now }
	if err := first.ConfigurePersistence(manager.ServerDB(), []byte("request-flood-installation-secret"), nil, nil); err != nil {
		t.Fatalf("configure first limiter: %v", err)
	}
	created, err := first.BlockTemporaryIP(context.Background(), "192.0.2.22", "request flood", time.Hour)
	if err != nil || !created {
		t.Fatalf("create temporary block = (%t, %v), want created without error", created, err)
	}
	if !first.IsTemporaryIPBlocked("192.0.2.22") {
		t.Fatal("new temporary IP block is not active")
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first limiter: %v", err)
	}

	second := NewRateLimiter(&config.RateLimitConfig{})
	second.now = func() time.Time { return now }
	defer second.Close()
	if err := second.ConfigurePersistence(manager.ServerDB(), []byte("request-flood-installation-secret"), nil, nil); err != nil {
		t.Fatalf("configure second limiter: %v", err)
	}
	if !second.IsTemporaryIPBlocked("192.0.2.22") {
		t.Fatal("temporary IP block did not survive restart")
	}
	now = now.Add(2 * time.Hour)
	if second.IsTemporaryIPBlocked("192.0.2.22") {
		t.Fatal("temporary IP block remained active after expiry")
	}
	if _, err := manager.ServerDB().Exec(context.Background(), "DELETE FROM "+database.ServerTableName(manager.ServerDB(), "ip_blocks")); err != nil {
		t.Fatalf("clean temporary block test row: %v", err)
	}
}

func TestRateLimitMiddlewareAutoBlocksAfterCounting429Requests(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.RateLimit.Read = config.RateLimitEndpointConfig{Requests: 1, Window: 60}
	limiter := NewRateLimiter(&cfg.Server.RateLimit)
	defer limiter.Close()
	limiter.key = []byte("request-flood-middleware-secret")
	limiter.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	logDir := filepath.Join(newProjectTempDir(t), "logs")
	logManager := logging.NewManager(logDir)
	t.Cleanup(func() {
		if err := logManager.Close(); err != nil {
			t.Errorf("close log manager: %v", err)
		}
	})
	middleware := NewMiddleware(cfg, logManager)
	called := 0
	handler := middleware.RateLimit(limiter)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	}))

	for request := 1; request <= 11; request++ {
		req := httptest.NewRequest(http.MethodGet, "http://search.example.test/search", nil)
		req.RemoteAddr = "192.0.2.23:1234"
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		want := http.StatusTooManyRequests
		if request == 1 {
			want = http.StatusNoContent
		} else if request == 11 {
			want = http.StatusForbidden
		}
		if response.Code != want {
			t.Fatalf("request %d status = %d, want %d", request, response.Code, want)
		}
	}
	if called != 1 {
		t.Fatalf("downstream handler calls = %d, want one", called)
	}
	if !limiter.IsTemporaryIPBlocked("192.0.2.23") {
		t.Fatal("flooding IP was not temporarily blocked")
	}

	auditFile, err := os.Open(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatalf("open audit log: %v", err)
	}
	var auditEntry logging.AuditEntry
	if err := json.NewDecoder(auditFile).Decode(&auditEntry); err != nil {
		_ = auditFile.Close()
		t.Fatalf("decode request-flood audit entry: %v", err)
	}
	if err := auditFile.Close(); err != nil {
		t.Fatalf("close audit log: %v", err)
	}
	if auditEntry.Event != logging.AuditAction("abuse.request_flood") || auditEntry.Actor.Type != "system" || auditEntry.Target == nil || auditEntry.Target.Name != "192.0.2.23" {
		t.Fatalf("request-flood audit entry = %+v", auditEntry)
	}

	req := httptest.NewRequest(http.MethodGet, "http://search.example.test/search", nil)
	req.RemoteAddr = "192.0.2.23:1234"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusForbidden {
		t.Fatalf("blocked request status = %d, want 403", response.Code)
	}
}

func TestAllowlistedRequestReleasesTemporaryIPBlock(t *testing.T) {
	limiter := NewRateLimiter(&config.RateLimitConfig{})
	defer limiter.Close()
	if created, err := limiter.BlockTemporaryIP(context.Background(), "192.0.2.24", "request flood", time.Hour); err != nil || !created {
		t.Fatalf("create temporary block = (%t, %v), want created without error", created, err)
	}
	middleware := NewMiddleware(config.DefaultServerConfig(), nil)
	handler := middleware.RateLimit(limiter)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "http://search.example.test/search", nil)
	req.RemoteAddr = "192.0.2.24:1234"
	req = req.WithContext(context.WithValue(req.Context(), allowlistedCtxKey{}, true))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusNoContent {
		t.Fatalf("allowlisted response status = %d, want 204", response.Code)
	}
	if limiter.IsTemporaryIPBlocked("192.0.2.24") {
		t.Fatal("allowlisted IP remained temporarily blocked")
	}
}
