//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/server"
)

func TestRunningServerExercisesCanonicalAPIRouteInventory(t *testing.T) {
	site := newTestSite(t)
	seen := make(map[string]struct{})
	routes := append(api.CanonicalRouteDefinitions(), server.CanonicalServerRouteDefinitions()...)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	checked := 0
	for _, route := range routes {
		if route.Internal || route.DebugOnly {
			continue
		}
		key := route.Method + " " + route.Path
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		path := inventoryPath(route.Path)
		requestURL := site.URL + path
		if route.Method == http.MethodGet || route.Method == http.MethodHead {
			if strings.HasSuffix(route.Path, "/graphql") {
				requestURL += "?query=%7Bhealth%7Bstatus%7D%7D"
			} else {
				requestURL += "?q=e2e&query=e2e&term=2%2B2&lang=en&format=json&category=general"
			}
		}
		var body io.Reader
		if strings.HasSuffix(route.Path, "/mcp") && route.Method == http.MethodPost {
			body = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
		} else if route.Request != nil && route.Method != http.MethodGet && route.Method != http.MethodHead && route.Method != http.MethodDelete {
			encoded, err := json.Marshal(route.Request)
			if err != nil {
				t.Errorf("marshal request fixture for %s: %v", key, err)
				continue
			}
			body = bytes.NewReader(encoded)
		}
		request, err := http.NewRequest(route.Method, requestURL, body)
		if err != nil {
			t.Errorf("create inventory request for %s: %v", key, err)
			continue
		}
		request.Header.Set("Accept", "application/json")
		if body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := client.Do(request)
		if err != nil {
			t.Errorf("request canonical route %s: %v", key, err)
			continue
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		checked++
		if route.Auth != "none" {
			if response.StatusCode != http.StatusUnauthorized {
				t.Errorf("protected route %s without credentials returned %d, want 401", key, response.StatusCode)
			}
			continue
		}
		if strings.HasSuffix(route.Path, "/alerts/created") {
			if response.StatusCode != http.StatusNotFound {
				t.Errorf("stateful route %s without its one-use cookie returned %d, want 404", key, response.StatusCode)
			}
			continue
		}
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			t.Errorf("public route %s unexpectedly required credentials: HTTP %d", key, response.StatusCode)
		}
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			continue
		}
		if response.StatusCode == http.StatusBadRequest || response.StatusCode == http.StatusConflict || response.StatusCode == http.StatusUnprocessableEntity {
			continue
		}
		if response.StatusCode == http.StatusNotFound && strings.Contains(route.Path, "{") {
			continue
		}
		t.Errorf("route %s returned unexpected HTTP %d", key, response.StatusCode)
	}
	if checked == 0 {
		t.Fatal("canonical API route inventory was empty")
	}
	t.Logf("exercised %d canonical API and server routes", checked)
}

func inventoryPath(routePath string) string {
	segments := strings.Split(routePath, "/")
	for index, segment := range segments {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			name := strings.Trim(segment, "{}")
			switch name {
			case "type":
				segments[index] = "math"
			case "term":
				segments[index] = url.PathEscape("2+2")
			case "filename":
				segments[index] = "scourli-cli-linux-amd64"
			default:
				segments[index] = url.PathEscape("e2e-fixture")
			}
		}
	}
	return strings.Join(segments, "/")
}
