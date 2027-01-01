package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/go-chi/chi/v5"
)

func TestMCPToolsUseCallableRouteRegistryEntries(t *testing.T) {
	handler := &Handler{config: config.DefaultServerConfig()}
	handler.RegisterRoutes(chi.NewRouter())
	request := httptest.NewRequest("POST", "/mcp", nil)
	tools := handler.baseMCPTools(request)
	got := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		got[tool.Method+" "+tool.Path] = struct{}{}
	}
	for _, route := range handler.RegisteredRoutes() {
		if route.OperationID == "" || route.Internal || route.Auth == "service" ||
			!strings.HasPrefix(route.Path, APIPrefix+"/") ||
			strings.Contains(route.Path, "/server/preferences/tokens") || strings.Contains(route.Path, "/server/mcp") {
			continue
		}
		if route.Auth == "operator" || route.Auth == "operator_or_owner" {
			continue
		}
		key := route.Method + " " + route.Path
		if _, exists := got[key]; !exists {
			t.Errorf("MCP tools omit callable registry route %s", key)
		}
	}
}
