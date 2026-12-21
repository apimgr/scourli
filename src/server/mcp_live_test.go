package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
)

func TestMCPUnauthorizedRequestReturnsPromptly(t *testing.T) {
	runningServer := newTestServer(t)
	runningServer.config.Server.Security.Allowlist = []config.AllowlistEntry{{CIDR: "127.0.0.1/32", Description: "Docker integration test loopback"}}
	server := httptest.NewServer(runningServer.Handler())
	t.Cleanup(server.Close)
	client := &http.Client{Timeout: 3 * time.Second}
	body := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	request, err := http.NewRequest(http.MethodPost, server.URL+"/api/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("MCP-Protocol-Version", "2026-07-28")
	request.Header.Set("Mcp-Method", "ping")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("unauthenticated MCP request did not return promptly: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated MCP status = %d, want %d", response.StatusCode, http.StatusUnauthorized)
	}
}
