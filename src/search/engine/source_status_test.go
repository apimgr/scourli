package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProviderHTTPStatusErrorOmitsSearchQuery(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "https://provider.example.test/search?q=private+query&language=en", nil)
	response := &http.Response{StatusCode: http.StatusGone, Request: request}
	err := providerHTTPStatusError("provider", response)
	statusError, ok := err.(interface {
		SourceFailureStatus() int
		SourceFailureURL() string
	})
	if !ok {
		t.Fatalf("provider status error has type %T, want source failure details", err)
	}
	if statusError.SourceFailureStatus() != http.StatusGone {
		t.Fatalf("status = %d, want %d", statusError.SourceFailureStatus(), http.StatusGone)
	}
	if got := statusError.SourceFailureURL(); got != "https://provider.example.test/search" || strings.Contains(got, "private") {
		t.Fatalf("source URL = %q, want query-free endpoint", got)
	}
}
