package server

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/i18n"
)

func newSubmitOnceRequest(server *Server, path, body string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.RemoteAddr = "192.0.2.10:1234"
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: "csrf-session-fixture"})
	return request
}

func TestSubmitOnceReplaysResponseDuringRetentionWindow(t *testing.T) {
	server := newTestServer(t)
	var calls atomic.Int32
	handler := server.submitOnce(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.SetCookie(w, &http.Cookie{Name: "saved", Value: "yes", Path: "/"})
		http.Redirect(w, r, "/done", http.StatusSeeOther)
	}))
	body := url.Values{"choice": {"accept"}}.Encode()
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, newSubmitOnceRequest(server, "/consent", body))
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, newSubmitOnceRequest(server, "/consent", body))

	if calls.Load() != 1 {
		t.Fatalf("action calls = %d, want 1", calls.Load())
	}
	for _, response := range []*httptest.ResponseRecorder{first, second} {
		if response.Code != http.StatusSeeOther {
			t.Errorf("status = %d, want %d", response.Code, http.StatusSeeOther)
		}
		if got := response.Header().Get("Location"); got != "/done" {
			t.Errorf("Location = %q, want /done", got)
		}
		if got := response.Header().Get("Set-Cookie"); !strings.Contains(got, "saved=yes") {
			t.Errorf("Set-Cookie = %q, want saved=yes", got)
		}
	}
}

func TestSubmitOnceSerializesConcurrentDuplicateSubmissions(t *testing.T) {
	server := newTestServer(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	handler := server.submitOnce(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		close(started)
		<-release
		w.WriteHeader(http.StatusSeeOther)
		_, _ = fmt.Fprint(w, "/done")
	}))
	body := url.Values{"choice": {"save"}}.Encode()
	first := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		handler.ServeHTTP(first, newSubmitOnceRequest(server, "/consent", body))
		close(firstDone)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first submission did not start")
	}
	second := httptest.NewRecorder()
	secondDone := make(chan struct{})
	go func() {
		handler.ServeHTTP(second, newSubmitOnceRequest(server, "/consent", body))
		close(secondDone)
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	for name, done := range map[string]<-chan struct{}{"first": firstDone, "duplicate": secondDone} {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("%s submission did not finish", name)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("action calls = %d, want 1", calls.Load())
	}
	if second.Code != http.StatusSeeOther || second.Body.String() != "/done" {
		t.Fatalf("duplicate response = %d %q, want original response", second.Code, second.Body.String())
	}
}

func TestSubmitOnceKeyIncludesIdentityMethodPathAndBody(t *testing.T) {
	server := newTestServer(t)
	base := newSubmitOnceRequest(server, "/preferences", "theme=dark")
	key := server.submitOnceKey(base, sha256.Sum256([]byte("theme=dark")))
	otherSession := newSubmitOnceRequest(server, "/preferences", "theme=dark")
	otherSession.Header.Set("Cookie", "csrf_token=other-session")
	otherPath := newSubmitOnceRequest(server, "/preferences/widgets", "theme=dark")
	otherBody := newSubmitOnceRequest(server, "/preferences", "theme=light")
	otherMethod := httptest.NewRequest(http.MethodPut, "/preferences", strings.NewReader("theme=dark"))
	for name, testCase := range map[string]struct {
		request *http.Request
		body    string
	}{
		"session": {request: otherSession, body: "theme=dark"},
		"path":    {request: otherPath, body: "theme=dark"},
		"body":    {request: otherBody, body: "theme=light"},
		"method":  {request: otherMethod, body: "theme=dark"},
	} {
		if got := server.submitOnceKey(testCase.request, sha256.Sum256([]byte(testCase.body))); got == key {
			t.Errorf("%s did not change submit key", name)
		}
	}
}

type submitOnceReadError struct{}

func (submitOnceReadError) Read([]byte) (int, error) { return 0, fmt.Errorf("read failure") }

func TestSubmitOnceReadErrorsUseLocalizedMessages(t *testing.T) {
	server := newTestServer(t)
	for _, test := range []struct {
		name       string
		path       string
		body       io.ReadCloser
		status     int
		messageKey string
	}{
		{name: "invalid form body", path: "/preferences", body: io.NopCloser(submitOnceReadError{}), status: http.StatusBadRequest, messageKey: "errors.validation_failed"},
		{name: "oversized contact body", path: "/server/contact", body: io.NopCloser(strings.NewReader(strings.Repeat("x", int(maxContactBodyBytes+1)))), status: http.StatusRequestEntityTooLarge, messageKey: "errors.request_too_large"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, test.path, nil)
			request.Body = test.body
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response := httptest.NewRecorder()
			server.submitOnce(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d", response.Code, test.status)
			}
			want := i18n.RequestString(request, test.messageKey) + "\n"
			if response.Body.String() != want {
				t.Errorf("error message = %q, want localized response %q", response.Body.String(), want)
			}
		})
	}
}

func TestSubmitOnceAllowsSubmissionsAfterRetentionExpires(t *testing.T) {
	server := newTestServer(t)
	request := newSubmitOnceRequest(server, "/preferences", "theme=dark")
	key := server.submitOnceKey(request, sha256.Sum256([]byte("theme=dark")))
	entry, duplicate := server.claimSubmitOnce(key)
	if duplicate {
		t.Fatal("first submission unexpectedly matched an existing entry")
	}
	server.completeSubmitOnce(key, entry, submitOnceResult{status: http.StatusNoContent, header: make(http.Header)})
	server.submitOnceMu.Lock()
	entry.expiresAt = time.Now().Add(-time.Second)
	server.submitOnceMu.Unlock()
	if _, duplicate := server.claimSubmitOnce(key); duplicate {
		t.Fatal("submission inside expired retention window was treated as duplicate")
	}
}

func TestSubmitOnceIgnoresNonFormRequests(t *testing.T) {
	server := &Server{}
	var calls atomic.Int32
	handler := server.submitOnce(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/search", strings.NewReader(`{"query":"hello"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted || calls.Load() != 1 {
		t.Fatalf("non-form request = %d, action calls %d; want accepted and one call", response.Code, calls.Load())
	}
}
