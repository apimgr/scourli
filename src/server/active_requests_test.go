package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestMaxActiveRequestsRejectsImmediately(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Limits.MaxActiveRequests = 1
	middleware := NewMiddleware(cfg, nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	handler := middleware.MaxActiveRequests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))

	firstResponse := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		handler.ServeHTTP(firstResponse, httptest.NewRequest(http.MethodGet, "/", nil))
		close(firstDone)
	}()
	<-entered

	secondResponse := httptest.NewRecorder()
	handler.ServeHTTP(secondResponse, httptest.NewRequest(http.MethodGet, "/", nil))
	if secondResponse.Code != http.StatusServiceUnavailable {
		t.Fatalf("over-cap response status = %d, want 503", secondResponse.Code)
	}
	if got := secondResponse.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}

	close(release)
	<-firstDone
	if firstResponse.Code != http.StatusNoContent {
		t.Fatalf("accepted request status = %d, want 204", firstResponse.Code)
	}
}

func TestActiveRequestLimitReloadPreservesInFlightAccounting(t *testing.T) {
	limiter := newActiveRequestLimiter(2)
	firstAccepted := limiter.TryAcquire()
	secondAccepted := limiter.TryAcquire()
	if !firstAccepted || !secondAccepted {
		t.Fatal("initial limit did not admit two requests")
	}
	limiter.SetLimit(1)
	if limiter.TryAcquire() {
		t.Fatal("lowered limit admitted new work while two handlers were active")
	}
	limiter.Release()
	if limiter.TryAcquire() {
		t.Fatal("lowered limit admitted work while one handler was active")
	}
	limiter.Release()
	if !limiter.TryAcquire() {
		t.Fatal("request was rejected after in-flight handlers drained below the new limit")
	}
	limiter.Release()
}

func TestMaxBodySizeReloadAppliesToExistingMiddleware(t *testing.T) {
	middleware := NewMiddleware(nil, nil)
	middleware.SetMaxBodySize(3)
	handler := middleware.MaxBodySize(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	request := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("four")))
		return recorder
	}
	if response := request(); response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("response before reload = %d, want 413", response.Code)
	}
	middleware.SetMaxBodySize(4)
	if response := request(); response.Code != http.StatusNoContent {
		t.Fatalf("response after reload = %d, want 204", response.Code)
	}
}
