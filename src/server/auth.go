// Package server: bearer-token authentication for the operator API.
//
// Per AI.md: there is NO admin web UI, NO sessions, NO user accounts.
// Two-tier auth:
//
//  1. Operator/server token — configured via server.token in server.yml
//     (auto-generated on first run). Sent as: Authorization: Bearer <token>
//     Compared via SHA-256 + subtle.ConstantTimeCompare.
//
//  2. Per-resource owner tokens — stored as SHA-256 in the api_tokens table.
//     (Handled at the resource layer, not here.)
//
// All API mutations that require operator privilege must call ValidateOperatorToken.
package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
)

// ValidateOperatorToken returns true when the request carries a valid operator
// token in the Authorization header. Comparison is constant-time over the
// SHA-256 digests so that timing leaks do not reveal token bytes.
//
// Returns false (without error) if:
//   - server.token is empty in the configuration (no operator configured)
//   - the Authorization header is missing or malformed
//   - the token does not match
func ValidateOperatorToken(r *http.Request, cfg *config.ServerConfig) bool {
	if cfg == nil {
		return false
	}
	expected := cfg.GetServerSettingsSnapshot().Token
	if expected == "" {
		return false
	}

	presented, ok := extractBearerToken(r)
	if !ok {
		return false
	}

	expectedSum := sha256.Sum256([]byte(expected))
	presentedSum := sha256.Sum256([]byte(presented))
	return subtle.ConstantTimeCompare(expectedSum[:], presentedSum[:]) == 1
}

// extractBearerToken pulls the token value from an Authorization header of the
// form `Bearer <token>`. Whitespace around the token is trimmed.
func extractBearerToken(r *http.Request) (string, bool) {
	hdr := r.Header.Get("Authorization")
	if hdr == "" {
		return "", false
	}
	const prefix = "Bearer "
	if len(hdr) <= len(prefix) || !strings.EqualFold(hdr[:len(prefix)], prefix) {
		return "", false
	}
	tok := strings.TrimSpace(hdr[len(prefix):])
	if tok == "" {
		return "", false
	}
	return tok, true
}

func rejectedCLITokenHash(r *http.Request) (string, bool) {
	if r == nil || !strings.HasPrefix(strings.ToLower(r.UserAgent()), "scourli-cli/") {
		return "", false
	}
	token, ok := extractBearerToken(r)
	if !ok {
		return "", false
	}
	digest := sha256.Sum256([]byte(token))
	return fmt.Sprintf("%x", digest[:4]), true
}

// RequireOperator wraps an http.HandlerFunc and rejects requests that do not
// present a valid operator token. Per AI.md PART 10: logs auth attempts to audit log.
func (s *Server) RequireOperator(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authStarted := time.Now()
		clientIP := getClientIPSimple(r)
		if !ValidateOperatorToken(r, s.config) {
			authReason := "invalid_token"
			if s.config == nil || s.config.GetServerSettingsSnapshot().Token == "" {
				authReason = "operator_token_unconfigured"
			} else if _, present := extractBearerToken(r); !present {
				authReason = "bearer_token_missing_or_malformed"
			}
			if s.rateLimiter != nil {
				s.rateLimiter.RecordAuthFailure("ip:" + s.middleware.clientIdentity(r))
			}
			if s.metrics != nil {
				s.metrics.RecordAuthAttempt("operator_token", "failure")
			}
			if delay := 100*time.Millisecond - time.Since(authStarted); delay > 0 {
				time.Sleep(delay)
			}
			// Log failed auth attempt to audit log
			if s.logManager != nil && s.logManager.Audit() != nil {
				s.logManager.Audit().Log(logging.AuditEntry{
					Event:    logging.AuditActionInvalidToken,
					Category: logging.AuditCategorySecurity,
					Severity: logging.AuditSeverityWarning,
					Actor: logging.AuditActor{
						Type:      "anonymous",
						IP:        clientIP,
						UserAgent: r.UserAgent(),
					},
					Target: &logging.AuditTarget{
						Type: "endpoint",
						ID:   requestLogPath(r),
					},
					Result: "failure",
					Details: map[string]any{
						"method": r.Method,
					},
				})
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="operator"`)
			localizedHTTPError(w, withErrorDebugContext(r, map[string]any{"check": "authentication", "reason": authReason}), http.StatusUnauthorized, "errors.unauthorized")
			return
		}
		if s.metrics != nil {
			s.metrics.RecordAuthAttempt("operator_token", "success")
		}
		// Log successful auth to audit log
		if s.logManager != nil && s.logManager.Audit() != nil {
			s.logManager.Audit().Log(logging.AuditEntry{
				Event:    logging.AuditActionConfigChange,
				Category: logging.AuditCategorySecurity,
				Severity: logging.AuditSeverityInfo,
				Actor: logging.AuditActor{
					Type:      "operator",
					IP:        clientIP,
					UserAgent: r.UserAgent(),
				},
				Target: &logging.AuditTarget{
					Type: "endpoint",
					ID:   requestLogPath(r),
				},
				Result: "success",
				Details: map[string]any{
					"method": r.Method,
				},
			})
		}
		next(w, r)
	}
}

// getClientIPSimple extracts the client IP address from a request.
// Delegates to httputil.GetClientIP which applies the trusted-proxy gate per AI.md PART 12.
// Priority (from trusted proxy only): CF-Connecting-IP → True-Client-IP → X-Real-IP → X-Forwarded-For → X-Client-IP → RemoteAddr
func getClientIPSimple(r *http.Request) string {
	return httputil.GetClientIP(r)
}
