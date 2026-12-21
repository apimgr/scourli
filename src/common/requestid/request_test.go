package requestid

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/scourli/src/common/version"
)

func TestNewRequestWithContextPropagatesCanonicalID(t *testing.T) {
	const expected = "550e8400-e29b-41d4-a716-446655440000"
	var received string
	downstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		received = request.Header.Get(Header)
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer downstream.Close()

	request, err := NewRequestWithContext(WithID(context.Background(), expected), http.MethodGet, downstream.URL, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext(): %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Do(): %v", err)
	}
	response.Body.Close()
	if received != expected {
		t.Fatalf("downstream X-Request-ID = %q, want %q", received, expected)
	}
	if got := request.Header.Get("User-Agent"); got != version.ServerUserAgent() {
		t.Fatalf("User-Agent = %q, want %q", got, version.ServerUserAgent())
	}
}

func TestNewRequestWithContextOmitsIDWithoutRequestContext(t *testing.T) {
	request, err := NewRequestWithContext(context.Background(), http.MethodGet, "https://example.test/", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext(): %v", err)
	}
	if got := request.Header.Get(Header); got != "" {
		t.Fatalf("X-Request-ID = %q, want empty", got)
	}
	if got := request.Header.Get("User-Agent"); got != version.ServerUserAgent() {
		t.Fatalf("User-Agent = %q, want %q", got, version.ServerUserAgent())
	}
}
