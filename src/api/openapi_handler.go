package api

import (
	"net/http"

	"github.com/apimgr/scourli/src/swagger"
)

// ServeOpenAPISpec serves the generated OpenAPI JSON specification.
// Exposed for callers that need the spec handler directly.
func (h *Handler) ServeOpenAPISpec(w http.ResponseWriter, r *http.Request) {
	swagger.SpecHandler(h.config)(w, r)
}

// ServeSwaggerUI serves the standalone Swagger UI fallback. The normal web
// route is rendered by the server package using its shared page shell.
func (h *Handler) ServeSwaggerUI(w http.ResponseWriter, r *http.Request) {
	swagger.UIHandler(h.config)(w, r)
}
