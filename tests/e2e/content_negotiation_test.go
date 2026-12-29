//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestPublicPagesContentNegotiation(t *testing.T) {
	site := newCoreSearchTestSite(t)
	paths := make([]string, 0, len(publicPages)+10)
	seen := make(map[string]struct{}, cap(paths))
	addPath := func(path string) {
		if _, exists := seen[path]; exists {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	for _, page := range publicPages {
		addPath(page.path)
	}
	for _, path := range []string{
		"/",
		"/search?q=uuid",
		"/search?q=core+search+fixture+negotiation&category=videos",
		"/alerts/new?q=negotiation",
		"/alerts/created",
		"/alerts/manage/invalid-token",
		"/direct/qr/hello",
		"/server/preferences/sync/import",
		"/server",
	} {
		addPath(path)
	}
	for _, path := range paths {
		for _, format := range []struct {
			name, accept, contentType string
		}{
			{name: "html", accept: "text/html", contentType: "text/html"},
			{name: "json", accept: "application/json", contentType: "application/json"},
			{name: "text", accept: "text/plain", contentType: "text/plain"},
		} {
			t.Run(fmt.Sprintf("%s/%s", path, format.name), func(t *testing.T) {
				request, err := http.NewRequest(http.MethodGet, site.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Accept", format.accept)
				response, err := http.DefaultClient.Do(request)
				if err != nil {
					t.Fatalf("GET %s: %v", path, err)
				}
				defer response.Body.Close()
				wantStatus := http.StatusOK
				if path == "/alerts/manage/invalid-token" {
					wantStatus = http.StatusNotFound
				}
				if format.name == "json" {
					switch path {
					case "/server", "/server/docs/swagger", "/server/docs/graphql":
						wantStatus = http.StatusNotAcceptable
					case "/alerts/created":
						wantStatus = http.StatusNotFound
					case "/server/preferences/tokens":
						wantStatus = http.StatusNotAcceptable
					}
				}
				if response.StatusCode != wantStatus {
					t.Fatalf("GET %s with Accept %q: status %d, want %d", path, format.accept, response.StatusCode, wantStatus)
				}
				if got := response.Header.Get("Content-Type"); !strings.HasPrefix(got, format.contentType) {
					t.Errorf("GET %s with Accept %q: Content-Type %q, want prefix %q", path, format.accept, got, format.contentType)
				}
			})
		}
	}
}
