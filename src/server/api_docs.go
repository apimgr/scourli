package server

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/common/httputil"
	graphqlpkg "github.com/apimgr/scourli/src/graphql"
	swaggerpkg "github.com/apimgr/scourli/src/swagger"
)

func (s *Server) renderGraphQLDocs(w http.ResponseWriter, r *http.Request, query, response string) {
	data := s.newPageData(w, r, "GraphQL Explorer", "graphql")
	basePath := strings.TrimRight(httputil.GetBaseURLFromRequest(r), "/")
	graphqlPath := basePath + api.APIBasePath(s.config) + "/server/graphql"
	data.Data = map[string]interface{}{
		"Query":    query,
		"Response": response,
		"Schema":   graphqlpkg.GeneratedSchemaSDL,
		"APIURL":   graphqlPath,
		"APIAlias": basePath + "/api/graphql",
	}
	if err := s.renderer.RenderContext(r.Context(), w, "graphql", data); err != nil {
		s.handleInternalError(w, r, "GraphQL documentation template", err)
	}
}

func (s *Server) handleSwaggerThemeCSS(w http.ResponseWriter, r *http.Request) {
	writeGeneratedThemeCSS(w, r, swaggerpkg.ThemeCSS(GetTheme(r)))
}

func (s *Server) handleGraphQLThemeCSS(w http.ResponseWriter, r *http.Request) {
	writeGeneratedThemeCSS(w, r, graphqlpkg.ThemeCSS(GetTheme(r)))
}

func generatedThemeCSSVersion(page, mode string) string {
	switch page {
	case "swagger":
		return swaggerpkg.ThemeCSSVersion(mode)
	case "graphql":
		return graphqlpkg.ThemeCSSVersion(mode)
	default:
		return ""
	}
}

func writeGeneratedThemeCSS(w http.ResponseWriter, r *http.Request, content string) {
	digest := sha256.Sum256([]byte(content))
	etag := `"` + hex.EncodeToString(digest[:]) + `"`
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, no-cache")
	w.Header().Set("ETag", etag)
	for _, candidate := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || candidate == etag || strings.TrimPrefix(candidate, "W/") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	_, _ = w.Write([]byte(content))
}

func (s *Server) handleSwaggerDocs(w http.ResponseWriter, r *http.Request) {
	data := s.newPageData(w, r, "API Documentation", "swagger")
	basePath := strings.TrimRight(httputil.GetBaseURLFromRequest(r), "/")
	data.Data = map[string]interface{}{
		"SpecURL":  basePath + api.APIBasePath(s.config) + "/server/swagger",
		"APIAlias": basePath + "/api/swagger",
	}
	if err := s.renderer.RenderContext(r.Context(), w, "swagger", data); err != nil {
		s.handleInternalError(w, r, "Swagger documentation template", err)
	}
}
