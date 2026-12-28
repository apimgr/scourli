// Package server: exported access to the fully wired HTTP handler.
//
// Per AI.md PART 28, the browser E2E suite lives in tests/e2e/ behind the
// `e2e` build tag. Those tests drive the real router rather than a
// reconstructed subset, so the handler has to be reachable from outside the
// package: they wrap it in an httptest.Server instead of shelling out to a
// compiled binary.
//
// setupRoutes wires the server's route registry, which is shared with API
// handlers. Build it once so concurrent requests cannot mutate that registry.
package server

import "net/http"

// Handler returns the server's complete HTTP handler: every page, API, PWA,
// and well-known route with the full middleware chain already applied.
//
// It is intended for tests and for embedding the server in another process;
// a running service reaches the same handler through Start.
func (s *Server) Handler() http.Handler {
	s.handlerOnce.Do(func() {
		s.handlerMu.Lock()
		s.handler = s.overlayURLContext(s.setupRoutes())
		s.handlerMu.Unlock()
	})
	s.handlerMu.RLock()
	defer s.handlerMu.RUnlock()
	return s.handler
}

func (s *Server) rebuildHTTPHandler() http.Handler {
	handler := s.overlayURLContext(s.setupRoutes())
	s.handlerMu.Lock()
	s.handler = handler
	s.handlerMu.Unlock()
	return s.databaseSyncMiddleware(handler)
}
