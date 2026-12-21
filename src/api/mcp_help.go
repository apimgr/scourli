package api

import (
	"net/http"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/version"
)

type MCPHelpTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type MCPHelpInfo struct {
	Enabled                     bool
	URL                         string
	Aliases                     []string
	ProtocolVersion             string
	ProtocolVersions            []string
	Tools                       []MCPHelpTool
	AuthenticatedToolsAvailable bool
	ProjectMarkdown             string
}

func (h *Handler) MCPHelpInfo(r *http.Request) MCPHelpInfo {
	tools := h.mcpTools(r)
	helpTools := make([]MCPHelpTool, 0, len(tools))
	for _, tool := range tools {
		helpTools = append(helpTools, MCPHelpTool{Name: tool.Name, Description: tool.Description})
	}
	authenticatedToolsAvailable := false
	if h.config.Server.Token != "" {
		authenticatedRequest := r.Clone(r.Context())
		authenticatedRequest.Header = r.Header.Clone()
		authenticatedRequest.Header.Set("Authorization", "Bearer "+h.config.Server.Token)
		for _, tool := range h.mcpTools(authenticatedRequest) {
			if !containsMCPTool(tools, tool.Name) {
				authenticatedToolsAvailable = true
				break
			}
		}
	}

	return MCPHelpInfo{
		Enabled:                     true,
		URL:                         httputil.BuildURL(r, version.APIPrefix+"/server/mcp"),
		Aliases:                     []string{httputil.BuildURL(r, "/api/mcp"), httputil.BuildURL(r, "/mcp")},
		ProtocolVersion:             mcpVersions[0],
		ProtocolVersions:            append([]string(nil), mcpVersions...),
		Tools:                       helpTools,
		AuthenticatedToolsAvailable: authenticatedToolsAvailable,
		ProjectMarkdown:             h.config.Server.Pages.Help.MCP,
	}
}

func containsMCPTool(tools []mcpTool, name string) bool {
	for _, tool := range tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func (h *Handler) handleMCPHelp(w http.ResponseWriter, r *http.Request) {
	info := h.MCPHelpInfo(r)
	w.Header().Set("Cache-Control", "no-store")
	h.jsonResponse(w, http.StatusOK, routeAPIResponse[mcpHelpResponse]{
		OK: true,
		Data: mcpHelpResponse{
			Enabled: info.Enabled,
			URL:     info.URL,
			Aliases: info.Aliases,
			Auth:    mcpAuthInfo{Scheme: "Bearer"},
			Tools:   info.Tools,
			Project: info.ProjectMarkdown,
		},
		Meta: &APIMeta{Version: APIVersion},
	})
}
