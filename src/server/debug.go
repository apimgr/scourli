package server

import (
	"encoding/json"
	"expvar"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"github.com/go-chi/chi/v5"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/mode"
)

// registerDebugRoutes registers debug endpoints under /debug/* (DEBUG=true only).
// Per AI.md PART 6: pprof, expvar, and custom debug endpoints.
func (s *Server) registerDebugRoutes(r chi.Router) {
	if s.config == nil || !mode.IsDebugEnabled() {
		return
	}
	if s.apiHandler == nil {
		s.apiHandler = &api.Handler{}
	}
	for _, route := range s.debugRouteDefinitions(serverRouteAdder) {
		r.Method(route.Method, route.Path, route.Handler)
	}
}

func (s *Server) handleDebugComponents(w http.ResponseWriter, r *http.Request) {
	data := s.newPageData(w, r, "Component Gallery", "debug_components")
	data.GalleryContexts = []ComponentGalleryContext{
		{Theme: "dark", Dir: "ltr", IDPrefix: "gallery-dark-ltr-"},
		{Theme: "light", Dir: "ltr", IDPrefix: "gallery-light-ltr-"},
		{Theme: "dark", Dir: "rtl", IDPrefix: "gallery-dark-rtl-"},
		{Theme: "light", Dir: "rtl", IDPrefix: "gallery-light-rtl-"},
	}
	if err := s.renderer.RenderContext(r.Context(), w, "debug_components", data); err != nil {
		s.handleInternalError(w, r, "component gallery render", err)
	}
}

func (s *Server) handleDebugError(w http.ResponseWriter, r *http.Request) {
	manager := s.getI18nManager()
	lang := manager.DetectLanguage(r)
	s.handleError(w, r, http.StatusInternalServerError,
		manager.T(lang, "errors.server_error_title"),
		manager.T(lang, "errors.server_error_message"))
}

// processBinaryName returns only the executable's base name for diagnostic
// output; process arguments may contain credentials and are never exposed.
func processBinaryName() string {
	if len(os.Args) == 0 {
		return "search"
	}
	name := filepath.Base(os.Args[0])
	if name == "" || name == "." || name == string(filepath.Separator) {
		return "search"
	}
	return name
}

func (s *Server) handleDebugCommandLine(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	writeResponseText(w, processBinaryName()+"\n")
}

func (s *Server) handleDebugVars(w http.ResponseWriter, _ *http.Request) {
	values := make(map[string]any)
	expvar.Do(func(value expvar.KeyValue) {
		if value.Key == "cmdline" {
			values[value.Key] = []string{processBinaryName()}
			return
		}
		var decoded any
		if err := json.Unmarshal([]byte(value.Value.String()), &decoded); err != nil {
			values[value.Key] = value.Value.String()
			return
		}
		values[value.Key] = decoded
	})
	respondJSON(w, http.StatusOK, allowDebugVariableFields(values))
}

func allowDebugVariableFields(values map[string]any) output.FieldMap {
	if memory, ok := values["memory"].(map[string]any); ok {
		values["memory"] = output.AllowFields(memory, "alloc", "total_alloc", "sys", "heap_alloc", "heap_sys")
	}
	return output.AllowFields(values,
		"cmdline", "requests_total", "requests_duration_seconds", "errors_total",
		"uptime_seconds", "goroutines", "memory",
	)
}

// handleDebugConfig returns sanitized configuration
func (s *Server) handleDebugConfig(w http.ResponseWriter, r *http.Request) {
	// Return config with sensitive values redacted
	sanitized := s.config.Sanitized()
	respondOK(w, http.StatusOK, sanitized)
}

// handleDebugRoutes returns all registered routes
func (s *Server) handleDebugRoutes(w http.ResponseWriter, r *http.Request) {
	routes := []output.FieldMap{}

	walkFunc := func(method string, route string, handler http.Handler, middlewares ...func(http.Handler) http.Handler) error {
		routes = append(routes, output.AllowFields(map[string]any{
			"method": method,
			"route":  route,
		}, "method", "route"))
		return nil
	}

	if err := chi.Walk(s.router, walkFunc); err != nil {
		respondError(w, http.StatusInternalServerError, "Failed to walk routes")
		return
	}

	respondOK(w, http.StatusOK, output.AllowFields(map[string]any{
		"count":  len(routes),
		"routes": routes,
	}, "count", "routes"))
}

// handleDebugMemory returns memory statistics
func (s *Server) handleDebugMemory(w http.ResponseWriter, r *http.Request) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	respondOK(w, http.StatusOK, output.AllowFields(map[string]any{
		"alloc_mb":       m.Alloc / 1024 / 1024,
		"total_alloc_mb": m.TotalAlloc / 1024 / 1024,
		"sys_mb":         m.Sys / 1024 / 1024,
		"num_gc":         m.NumGC,
		"heap_objects":   m.HeapObjects,
		"goroutines":     runtime.NumGoroutine(),
	}, "alloc_mb", "total_alloc_mb", "sys_mb", "num_gc", "heap_objects", "goroutines"))
}

// handleDebugGoroutines returns goroutine count and stack traces
func (s *Server) handleDebugGoroutines(w http.ResponseWriter, r *http.Request) {
	// 1MB buffer for stack traces
	buf := make([]byte, 1024*1024)
	// true = include all goroutines
	n := runtime.Stack(buf, true)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf[:n])
}

// handleDebugCache returns cache statistics
func (s *Server) handleDebugCache(w http.ResponseWriter, r *http.Request) {
	if s.cache == nil {
		respondOK(w, http.StatusOK, output.AllowFields(map[string]any{"enabled": false}, "enabled"))
		return
	}
	stats := s.cache.Stats()
	respondOK(w, http.StatusOK, stats)
}

// handleDebugDB returns database statistics
func (s *Server) handleDebugDB(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		respondOK(w, http.StatusOK, output.AllowFields(map[string]any{"enabled": false}, "enabled"))
		return
	}
	stats := s.db.Stats()
	respondOK(w, http.StatusOK, output.AllowFields(map[string]any{
		"open_connections":    stats.OpenConnections,
		"in_use":              stats.InUse,
		"idle":                stats.Idle,
		"wait_count":          stats.WaitCount,
		"wait_duration_ms":    stats.WaitDuration.Milliseconds(),
		"max_idle_closed":     stats.MaxIdleClosed,
		"max_lifetime_closed": stats.MaxLifetimeClosed,
	}, "open_connections", "in_use", "idle", "wait_count", "wait_duration_ms", "max_idle_closed", "max_lifetime_closed"))
}

// handleDebugScheduler returns scheduler task status
func (s *Server) handleDebugScheduler(w http.ResponseWriter, r *http.Request) {
	if s.scheduler == nil {
		respondOK(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	tasks := s.scheduler.Status()
	respondOK(w, http.StatusOK, tasks)
}
