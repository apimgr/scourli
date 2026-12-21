package api

import (
	"github.com/apimgr/scourli/src/apiroute"
)

// CanonicalRouteDefinitions returns the API route declarations used by the
// router and OpenAPI generator. The returned handlers are never called by the
// generator.
func CanonicalRouteDefinitions() []apiroute.Route {
	return (&Handler{}).routeDefinitions()
}

// RegisteredRoutes returns the routes mounted on this API handler.
func (h *Handler) RegisteredRoutes() []apiroute.Route {
	if h == nil || h.routeRegistry == nil {
		return CanonicalRouteDefinitions()
	}
	return h.routeRegistry.Routes()
}
