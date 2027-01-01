// Package server: bearer-token authentication for the operator API.
//
// Per AI.md: there is NO admin web UI, NO sessions, NO user accounts.
// Two-tier auth:
//
//  1. Operator/server token — configured via server.operator_token in server.yml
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
	"log/slog"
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
//   - server.operator_token is empty in the configuration (no operator configured)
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

func validStoredBearerToken(token, prefix string) bool {
	if len(token) != 36 || !strings.HasPrefix(token, prefix) {
		return false
	}
	for _, character := range token[4:] {
		if !strings.ContainsRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", character) {
			return false
		}
	}
	return true
}

func hasMatchingStoredBearerPrefix(presented, stored, tokenKind string) bool {
	if !validStoredBearerToken(presented, tokenKind) || !validStoredBearerToken(stored, tokenKind) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(presented[:8]), []byte(stored[:8])) == 1
}

// RequireOperator wraps an http.HandlerFunc and rejects requests that do not
// present a valid operator token. Failed checks go to the audit log; valid
// checks go to the authentication log.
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
			authAllowed, authRetry := s.recordAuthFailure(r)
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
			if !authAllowed {
				setRateLimitRetryAfter(w, authRetry)
				writeRateLimitResponse(w, r)
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="operator"`)
			localizedHTTPError(w, withErrorDebugContext(r, map[string]any{"check": "authentication", "reason": authReason}), http.StatusUnauthorized, "errors.unauthorized")
			return
		}
		if s.metrics != nil {
			s.metrics.RecordAuthAttempt("operator_token", "success")
		}
		if s.logManager != nil && s.logManager.Auth() != nil {
			s.logManager.Auth().LogAuthSuccess("operator", "operator", clientIP)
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

func (s *Server) recordAuthFailure(r *http.Request) (bool, time.Duration) {
	if s == nil || s.rateLimiter == nil {
		return true, 0
	}
	token, ok := extractBearerToken(r)
	if !ok {
		if cookie, err := r.Cookie(ownerTokenCookie); err == nil {
			token = cookie.Value
		}
	}
	identity := "ip:" + s.middleware.clientIdentity(r)
	if token != "" {
		if ok && ValidateOperatorToken(r, s.config) {
			return s.rateLimiter.RecordAuthFailureForValidCredential(identity)
		}
		if manager := s.currentOwnerManager(); manager != nil {
			if _, err := manager.ResolveReadOnly(r.Context(), token); err == nil {
				return s.rateLimiter.RecordAuthFailureForValidCredential(identity)
			}
		}
		if ok {
			presented := sha256.Sum256([]byte(token))
			for _, service := range []string{metricsServicePrometheus, metricsServiceGrafana, metricsServiceLoki} {
				expectedToken := metricsServiceToken(s, service)
				if expectedToken == "" {
					continue
				}
				expected := sha256.Sum256([]byte(expectedToken))
				if subtle.ConstantTimeCompare(presented[:], expected[:]) == 1 {
					return s.rateLimiter.RecordAuthFailureForValidCredential(identity)
				}
			}
		}
	}
	prefix := ""
	if manager := s.currentOwnerManager(); manager != nil && token != "" {
		matched, err := manager.HasStoredTokenPrefix(r.Context(), token)
		if err != nil {
			slog.Warn("failed to check owner-token prefix for authentication rate limiting", "error", err)
		} else if matched {
			prefix = token[:8]
		}
	}
	if prefix == "" && s.config != nil && token != "" {
		if hasMatchingStoredBearerPrefix(token, s.config.GetServerSettingsSnapshot().Token, "adm_") {
			prefix = token[:8]
		} else {
			for _, service := range []string{metricsServicePrometheus, metricsServiceGrafana, metricsServiceLoki} {
				if hasMatchingStoredBearerPrefix(token, metricsServiceToken(s, service), "mtr_") {
					prefix = token[:8]
					break
				}
			}
		}
	}
	return s.rateLimiter.RecordAuthFailure(identity, prefix)
}
