package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
)

// metricsServiceNames are the three metrics services defined by AI.md PART 20.
// Each has its own bearer token so rotating one never breaks the others.
const (
	metricsServicePrometheus = "prometheus"
	metricsServiceGrafana    = "grafana"
	metricsServiceLoki       = "loki"
)

// metricsAuth wraps a metrics service handler with mandatory per-service
// bearer-token authentication per AI.md PART 20 "Authentication":
//   - auth.allow_unauthenticated (default false) skips the check entirely; it is
//     a firewalled-internal-network escape hatch only
//   - an empty token is an invalid startup state and fails closed with 403
//   - the token travels in the Authorization header only; query-string tokens
//     are FORBIDDEN because they leak into access logs and proxies
//   - comparison is constant-time and never logs or echoes the token
func (s *Server) metricsAuth(service string, next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := s.config.Server.Metrics.Auth

		// Firewalled-internal-network escape hatch only (default false)
		if auth.AllowUnauthenticated {
			next.ServeHTTP(w, r)
			return
		}

		token := metricsServiceToken(s, service)
		if token == "" {
			// Empty token = service disabled: 403 with an empty body
			w.WriteHeader(http.StatusForbidden)
			return
		}

		header := r.Header.Get("Authorization")
		const prefix = "Bearer "
		recordFailure := func() bool {
			allowed, retry := s.recordAuthFailure(r)
			if !allowed {
				setRateLimitRetryAfter(w, retry)
				writeRateLimitResponse(w, r)
				return false
			}
			return true
		}
		if !strings.HasPrefix(header, prefix) {
			if !recordFailure() {
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
			localizedHTTPError(w, r, http.StatusUnauthorized, "errors.unauthorized")
			return
		}

		// Compare over fixed-length SHA-256 digests so timing leaks neither the
		// token value nor its length.
		presented := sha256.Sum256([]byte(strings.TrimPrefix(header, prefix)))
		expected := sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare(presented[:], expected[:]) != 1 {
			if !recordFailure() {
				return
			}
			localizedHTTPError(w, r, http.StatusUnauthorized, "errors.invalid_token")
			return
		}

		next.ServeHTTP(w, r)
	}
}

// metricsServiceToken returns the configured bearer token for a metrics service.
// The value is never logged, echoed, or included in any response.
func metricsServiceToken(s *Server, service string) string {
	tokens := s.config.Server.Metrics.Auth.Tokens
	switch service {
	case metricsServicePrometheus:
		return tokens.Prometheus
	case metricsServiceGrafana:
		return tokens.Grafana
	case metricsServiceLoki:
		return tokens.Loki
	}
	return ""
}

// registerMetricsRoutes mounts the canonical metrics endpoint set per AI.md
// PART 20 "Endpoints". Every alias invokes the SAME handler and is never a
// redirect, because redirects break Prometheus scrapers.
func (s *Server) registerMetricsRoutes(r chi.Router) {
	if s.config == nil {
		s.config = config.DefaultServerConfig()
	}
	if s.apiHandler == nil {
		s.apiHandler = &api.Handler{}
	}
	for _, route := range s.routeDefinitions() {
		if route.Internal && strings.Contains(route.Path, "/metrics") {
			r.Method(route.Method, route.Path, route.Handler)
		}
	}
}

func (s *Server) metricsHandler(service string) http.HandlerFunc {
	var next http.Handler
	switch service {
	case metricsServicePrometheus:
		next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.refreshTorMetrics()
			s.metrics.Handler().ServeHTTP(w, r)
		})
	case metricsServiceGrafana:
		next = s.metricsGrafanaHandler()
	case metricsServiceLoki:
		next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			status := logging.LokiDeliveryStatus{Enabled: false, State: "disabled", QueueDepth: 0}
			if s.logManager != nil {
				status = s.logManager.LokiStatus()
			}
			respondJSON(w, http.StatusOK, status)
		})
	default:
		return func(w http.ResponseWriter, r *http.Request) {
			localizedHTTPError(w, r, http.StatusNotFound, "errors.not_found")
		}
	}
	return s.metricsAuth(service, next)
}

func (s *Server) metricsServicePathHandler(w http.ResponseWriter, r *http.Request) {
	service := chi.URLParam(r, "service")
	if service == "" {
		service = "prometheus"
	}
	s.metricsHandler(service).ServeHTTP(w, r)
}

func (s *Server) refreshTorMetrics() {
	if s.metrics == nil || s.config == nil {
		return
	}
	status := map[string]any{"running": false, "circuit_established": false}
	if s.torService != nil {
		status = s.torService.ControlStatus()
	}
	s.setTorMetrics(status)
}

func (s *Server) setTorMetrics(status map[string]any) {
	if s.metrics == nil || s.config == nil {
		return
	}
	running, _ := status["running"].(bool)
	circuitEstablished, _ := status["circuit_established"].(bool)
	enabled := s.torService != nil && s.torService.IsTorServiceAvailable()
	s.metrics.SetTorState(enabled, running, circuitEstablished)
}
