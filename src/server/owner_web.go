package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/owner"
	"github.com/go-chi/chi/v5"
)

const ownerTokenCookie = "search_owner_token_xJ5yCXLv"

const ownerTokenViewCookie = "search_token_view"
const ownerTokenNoticeCookie = "search_token_notice"

func (s *Server) strictRateLimit(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.rateLimiter != nil {
			identity := "ip:" + getClientIPSimple(r)
			if cookie, err := r.Cookie(ownerTokenCookie); err == nil {
				if manager := s.currentOwnerManager(); manager != nil {
					var resolved owner.Identity
					var resolveErr error
					if isHEADOnlyRequest(r) {
						resolved, resolveErr = manager.ResolveReadOnly(r.Context(), cookie.Value)
					} else {
						resolved, resolveErr = manager.Resolve(r.Context(), cookie.Value)
					}
					if resolveErr == nil {
						identity = "owner:" + resolved.OwnerID
					}
				}
			}
			if allowed, retry := s.rateLimiter.AllowStrict(identity); !allowed {
				setRateLimitRetryAfter(w, retry)
				localizedHTTPError(w, r, http.StatusTooManyRequests, "errors.rate_limit")
				return
			}
		}
		next(w, r)
	}
}

var ownerTokenNotices = map[string]struct{}{
	"preferences.owner_tokens.primary_created":    {},
	"preferences.owner_tokens.primary_revealed":   {},
	"preferences.owner_tokens.primary_rotated":    {},
	"preferences.owner_tokens.primary_revoked":    {},
	"preferences.owner_tokens.restore_success":    {},
	"preferences.owner_tokens.forgot_saved_token": {},
	"preferences.owner_tokens.linked_created":     {},
	"preferences.owner_tokens.linked_revealed":    {},
	"preferences.owner_tokens.linked_rotated":     {},
	"preferences.owner_tokens.linked_revoked":     {},
	"preferences.owner_tokens.linked_updated":     {},
}

func (s *Server) ownerWebIdentity(w http.ResponseWriter, r *http.Request, requirePrimary bool) (owner.Identity, bool, bool) {
	if s.currentOwnerManager() == nil {
		return owner.Identity{}, false, false
	}
	cookie, err := r.Cookie(ownerTokenCookie)
	if err != nil {
		return owner.Identity{}, false, false
	}
	var identity owner.Identity
	operator := false
	if s.config != nil {
		identity, operator = owner.OperatorIdentity(cookie.Value, s.config.GetServerSettingsSnapshot().Token)
	}
	if !operator && isHEADOnlyRequest(r) {
		identity, err = s.currentOwnerManager().ResolveReadOnly(r.Context(), cookie.Value)
	} else if !operator {
		identity, err = s.currentOwnerManager().Resolve(r.Context(), cookie.Value)
	}
	if !operator && err != nil {
		if allowed, retry := s.recordAuthFailure(r); !allowed {
			setRateLimitRetryAfter(w, retry)
			writeRateLimitResponse(w, r)
			return owner.Identity{}, false, true
		}
		if !isHEADOnlyRequest(r) {
			s.clearOwnerCookie(w, r)
		}
		return owner.Identity{}, false, false
	}
	if requirePrimary && !owner.ScopeAllows(identity.Scope, owner.ScopeGlobal) {
		if !isHEADOnlyRequest(r) {
			s.clearOwnerCookie(w, r)
		}
		return owner.Identity{}, false, false
	}
	if operator {
		if err := s.currentOwnerManager().AuditResource(r.Context(), identity, "operator.web.request", "web", r.URL.Path); err != nil {
			s.handleInternalError(w, r, "operator owner-token access audit", err)
			return owner.Identity{}, false, false
		}
	}
	if !isHEADOnlyRequest(r) {
		s.setOwnerCookie(w, r, cookie.Value)
	}
	return identity, true, false
}

func (s *Server) ownerWebRequired(w http.ResponseWriter, r *http.Request) (owner.Identity, bool) {
	identity, ok, limited := s.ownerWebIdentity(w, r, true)
	if !ok && !limited {
		http.Error(w, i18n.RequestString(r, "errors.forbidden"), http.StatusForbidden)
	}
	return identity, ok
}

func (s *Server) setOwnerCookie(w http.ResponseWriter, r *http.Request, token string) {
	maxAge := 365 * 24 * time.Hour
	configured := strings.TrimSpace(s.config.Server.Tokens.CookieMaxAge)
	if configured == "1y" {
		configured = "8760h"
	}
	if parsed, err := time.ParseDuration(configured); err == nil && parsed > 0 {
		maxAge = parsed
	}
	http.SetCookie(w, &http.Cookie{Name: ownerTokenCookie, Value: token, Path: "/", MaxAge: int(maxAge.Seconds()), Expires: time.Now().Add(maxAge), HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
}

func (s *Server) clearOwnerCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: ownerTokenCookie, Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
}

func (s *Server) setOwnerTokenViewCookie(w http.ResponseWriter, r *http.Request, card, pagePath string) bool {
	if !strings.HasPrefix(pagePath, "/") || strings.ContainsAny(pagePath, "?#\r\n") {
		s.handleInternalError(w, r, "owner token view path", errors.New("invalid token-view page path"))
		return false
	}
	value, err := s.signOwnerTokenView(r, card, pagePath)
	if err != nil {
		s.handleInternalError(w, r, "owner token view signing", err)
		return false
	}
	http.SetCookie(w, &http.Cookie{Name: ownerTokenViewCookie, Value: value, Path: pagePath, MaxAge: 60, HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
	return true
}

func (s *Server) clearOwnerTokenViewCookie(w http.ResponseWriter, r *http.Request, pagePath string) {
	if !strings.HasPrefix(pagePath, "/") || strings.ContainsAny(pagePath, "?#\r\n") {
		pagePath = "/server/preferences/tokens"
	}
	http.SetCookie(w, &http.Cookie{Name: ownerTokenViewCookie, Value: "", Path: pagePath, MaxAge: -1, Expires: time.Unix(1, 0), HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
}

func (s *Server) takeOwnerTokenViewCookie(w http.ResponseWriter, r *http.Request) string {
	return s.takeOwnerTokenViewCookieForPath(w, r, r.URL.Path)
}

func (s *Server) takeOwnerTokenViewCookieForPath(w http.ResponseWriter, r *http.Request, pagePath string) string {
	cookie, err := r.Cookie(ownerTokenViewCookie)
	if err != nil {
		return ""
	}
	if !isHEADOnlyRequest(r) {
		s.clearOwnerTokenViewCookie(w, r, pagePath)
	}
	return s.verifyOwnerTokenView(r, strings.TrimSpace(cookie.Value), pagePath)
}

func (s *Server) signOwnerTokenView(r *http.Request, card, pagePath string) (string, error) {
	if card == "" || strings.ContainsAny(card, ".\r\n") || !strings.HasPrefix(pagePath, "/") || strings.ContainsAny(pagePath, "?#\r\n") {
		return "", errors.New("invalid token-view card")
	}
	if s.dbManager == nil || s.dbManager.ServerDB() == nil {
		return "", errors.New("server database unavailable for token-view signing")
	}
	secret, err := database.EnsureSecret(r.Context(), s.dbManager.ServerDB(), database.SecretCookieSigning)
	if err != nil {
		return "", err
	}
	key, err := base64.StdEncoding.DecodeString(secret.Value)
	if err != nil {
		return "", err
	}
	expires := time.Now().UTC().Add(60 * time.Second).Unix()
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	nonceText := base64.RawURLEncoding.EncodeToString(nonce)
	payload := fmt.Sprintf("%s:%s:%d:%s", card, pagePath, expires, nonceText)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return fmt.Sprintf("%s.%s.%d.%s", card, nonceText, expires, base64.RawURLEncoding.EncodeToString(mac.Sum(nil))), nil
}

func (s *Server) verifyOwnerTokenView(r *http.Request, value, pagePath string) string {
	parts := strings.Split(value, ".")
	if len(parts) != 4 || parts[0] == "" || strings.ContainsAny(parts[0], "\r\n") {
		return ""
	}
	if !strings.HasPrefix(pagePath, "/") || strings.ContainsAny(pagePath, "?#\r\n") {
		return ""
	}
	expires, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return ""
	}
	now := time.Now().UTC().Unix()
	if expires <= now || expires > now+60 {
		return ""
	}
	nonce, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(nonce) != 16 {
		return ""
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || len(signature) != sha256.Size || s.dbManager == nil || s.dbManager.ServerDB() == nil {
		return ""
	}
	secret, err := database.GetSecret(r.Context(), s.dbManager.ServerDB(), database.SecretCookieSigning)
	if err != nil {
		return ""
	}
	payload := fmt.Sprintf("%s:%s:%d:%s", parts[0], pagePath, expires, parts[1])
	for _, encodedKey := range []string{secret.Value, secret.PreviousValue} {
		if encodedKey == "" {
			continue
		}
		key, decodeErr := base64.StdEncoding.DecodeString(encodedKey)
		if decodeErr != nil {
			continue
		}
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(payload))
		if hmac.Equal(signature, mac.Sum(nil)) {
			// A HEAD request may verify this view but must leave its one-use nonce for GET.
			if isHEADOnlyRequest(r) {
				var consumed bool
				query := `SELECT EXISTS(SELECT 1 FROM ` + database.ServerTableName(s.dbManager.ServerDB(), "token_view_nonces") + ` WHERE nonce = ? AND expires_at > ?)`
				if err := s.dbManager.ServerDB().QueryRow(r.Context(), query, parts[1], now).Scan(&consumed); err != nil || consumed {
					return ""
				}
				return parts[0]
			}
			consumed, consumeErr := s.dbManager.ServerDB().ConsumeTokenViewNonce(r.Context(), parts[1], expires)
			if consumeErr == nil && consumed {
				return parts[0]
			}
			return ""
		}
	}
	return ""
}

func (s *Server) setOwnerTokenNoticeCookie(w http.ResponseWriter, r *http.Request, message string) {
	if _, ok := ownerTokenNotices[message]; !ok {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: ownerTokenNoticeCookie, Value: message, Path: "/server/preferences/tokens", MaxAge: 60, HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
}

func (s *Server) takeOwnerTokenNoticeCookie(w http.ResponseWriter, r *http.Request) string {
	cookie, err := r.Cookie(ownerTokenNoticeCookie)
	if err != nil {
		return ""
	}
	if !isHEADOnlyRequest(r) {
		s.clearOwnerTokenNoticeCookie(w, r)
	}
	if _, ok := ownerTokenNotices[cookie.Value]; !ok {
		return ""
	}
	return cookie.Value
}

func (s *Server) clearOwnerTokenNoticeCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: ownerTokenNoticeCookie, Value: "", Path: "/server/preferences/tokens", MaxAge: -1, Expires: time.Unix(1, 0), HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
}

func (s *Server) redirectOwnerTokenAction(w http.ResponseWriter, r *http.Request, card, message, tokenCard string) {
	s.redirectOwnerTokenActionToPage(w, r, "/server/preferences/tokens", card, message, tokenCard)
}

func (s *Server) redirectOwnerTokenActionToPage(w http.ResponseWriter, r *http.Request, pagePath, card, message, tokenCard string) {
	if message != "" {
		s.setOwnerTokenNoticeCookie(w, r, message)
	} else {
		s.clearOwnerTokenNoticeCookie(w, r)
	}
	if tokenCard != "" {
		if !s.setOwnerTokenViewCookie(w, r, tokenCard, pagePath) {
			return
		}
	} else {
		s.clearOwnerTokenViewCookie(w, r, pagePath)
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, pagePath+"#"+card, http.StatusSeeOther)
}

func (s *Server) handleOwnerTokensPage(w http.ResponseWriter, r *http.Request) {
	s.renderOwnerTokensPage(w, r)
}

func (s *Server) renderOwnerTokensPage(w http.ResponseWriter, r *http.Request) {
	page := s.newPageData(w, r, "", "owner_tokens")
	page.Title = i18n.RequestString(r, "preferences.owner_tokens.heading")
	data := map[string]interface{}{}
	page.Data = data
	viewCard := s.takeOwnerTokenViewCookie(w, r)
	if isHEADOnlyRequest(r) && viewCard != "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	if message := s.takeOwnerTokenNoticeCookie(w, r); message != "" {
		page.Flash = &FlashMessage{Type: "success", Message: i18n.RequestString(r, message)}
	}
	identity, ok, limited := s.ownerWebIdentity(w, r, true)
	if limited {
		return
	}
	if ok {
		tokens, err := s.currentOwnerManager().ListForIdentity(r.Context(), identity)
		if err != nil {
			s.handleInternalError(w, r, "owner token list", err)
			return
		}
		data["HasOwner"] = true
		data["OperatorOwner"] = identity.Kind == "operator"
		data["ResourceLabelPlural"] = "alerts"
		data["ownerPrimaryMasked"], _ = s.currentOwnerManager().Mask(r.Context(), identity, identity.TokenID)
		data["PrimaryRevealed"] = false
		data["PrimaryRevealedValue"] = ""
		if identity.Kind != "operator" && viewCard == "primary" && !isHEADOnlyRequest(r) {
			if token, revealErr := s.currentOwnerManager().Reveal(r.Context(), identity, identity.TokenID); revealErr == nil {
				data["PrimaryRevealed"] = true
				data["PrimaryRevealedValue"] = token
				w.Header().Set("Cache-Control", "no-store")
			}
		}
		linked := make([]map[string]interface{}, 0, len(tokens))
		var primaryLast4 string
		for _, token := range tokens {
			if token.Kind != "linked" {
				if token.Kind == "primary" {
					primaryLast4 = token.Last4
				}
				continue
			}
			masked, _ := s.currentOwnerManager().Mask(r.Context(), identity, token.ID)
			status := "active"
			statusKey := "preferences.owner_tokens.active"
			if token.RevokedAt != nil {
				status = "revoked"
				statusKey = "preferences.owner_tokens.revoked"
			} else if token.ExpiresAt != nil && !token.ExpiresAt.After(time.Now()) {
				status = "expired"
				statusKey = "preferences.owner_tokens.expired"
			}
			revealed := false
			revealedValue := ""
			if viewCard == token.ID && !isHEADOnlyRequest(r) {
				if tokenValue, revealErr := s.currentOwnerManager().Reveal(r.Context(), identity, token.ID); revealErr == nil {
					revealed = true
					revealedValue = tokenValue
					w.Header().Set("Cache-Control", "no-store")
				}
			}
			expiresOn := ""
			if token.ExpiresAt != nil {
				expiresOn = token.ExpiresAt.Format("2006-01-02")
			}
			expiryValue := "never"
			if token.ExpiresAt != nil {
				remaining := time.Until(*token.ExpiresAt)
				switch {
				case durationCloseTo(remaining, 7*24*time.Hour):
					expiryValue = "7d"
				case durationCloseTo(remaining, 30*24*time.Hour):
					expiryValue = "30d"
				case durationCloseTo(remaining, 90*24*time.Hour):
					expiryValue = "90d"
				case durationCloseTo(remaining, 365*24*time.Hour):
					expiryValue = "1y"
				default:
					expiryValue = "custom"
				}
			}
			linked = append(linked, map[string]interface{}{
				"ID": token.ID, "Name": token.Name, "Masked": masked, "Scope": token.Scope,
				"ScopeLabel": i18n.RequestString(r, ownerScopeLabelKey(token.Scope)),
				"CreatedAt":  localizedformat.FormatTime(r, token.CreatedAt, page.Lang),
				"LastUsedAt": formatOwnerTime(r, token.LastUsedAt, page.Lang), "ExpiresAt": formatOwnerTime(r, token.ExpiresAt, page.Lang),
				"ExpiresOn": expiresOn, "ExpiryValue": expiryValue, "Status": status,
				"StatusLabel": i18n.RequestString(r, statusKey),
				"Revealed":    revealed, "RevealedValue": revealedValue,
			})
		}
		data["LinkedTokens"] = linked
		data["LinkedCount"] = len(linked)
		data["PrimaryLast4"] = primaryLast4
		resourceCount := int64(0)
		if s.currentAlertManager() != nil {
			resourceCount, err = s.currentAlertManager().CountOwnerResources(r.Context(), identity.OwnerID)
			if err != nil {
				s.handleInternalError(w, r, "owner resource count", err)
				return
			}
		}
		data["ResourceCount"] = resourceCount
	}
	if err := s.renderer.RenderContext(r.Context(), w, "owner_tokens", page); err != nil {
		s.handleInternalError(w, r, "owner token render", err)
	}
}

func durationCloseTo(actual, expected time.Duration) bool {
	delta := actual - expected
	if delta < 0 {
		delta = -delta
	}
	return delta <= 2*24*time.Hour
}

func (s *Server) handleOwnerPrimaryReveal(w http.ResponseWriter, r *http.Request) {
	_, ok := s.ownerWebRequired(w, r)
	if !ok {
		return
	}
	s.redirectOwnerTokenAction(w, r, "primary", "preferences.owner_tokens.primary_revealed", "primary")
}

func (s *Server) handleOwnerPrimaryRotate(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.ownerWebRequired(w, r)
	if !ok {
		return
	}
	if r.FormValue("confirm") != "rotate" {
		http.Error(w, i18n.RequestString(r, "errors.bad_request"), http.StatusBadRequest)
		return
	}
	token, err := s.currentOwnerManager().Rotate(r.Context(), identity, identity.TokenID)
	if err != nil {
		if errors.Is(err, owner.ErrForbidden) {
			s.handleError(w, r, http.StatusForbidden, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.forbidden"))
			return
		}
		http.Error(w, i18n.RequestString(r, "errors.server_error"), http.StatusInternalServerError)
		return
	}
	s.setOwnerCookie(w, r, token)
	s.redirectOwnerTokenAction(w, r, "primary", "preferences.owner_tokens.primary_rotated", "primary")
}

func (s *Server) handleOwnerPrimaryRevoke(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.ownerWebRequired(w, r)
	if !ok {
		return
	}
	if _, err := s.currentOwnerManager().RevokeOwner(r.Context(), identity, r.FormValue("confirm"), "web"); err != nil {
		if errors.Is(err, owner.ErrForbidden) {
			s.handleError(w, r, http.StatusForbidden, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.forbidden"))
			return
		}
		if errors.Is(err, owner.ErrConfirmation) {
			s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
			return
		}
		s.handleInternalError(w, r, "owner primary token revoke", err)
		return
	}
	s.clearOwnerCookie(w, r)
	w.Header().Set("Clear-Site-Data", `"storage"`)
	s.redirectOwnerTokenAction(w, r, "new-token", "preferences.owner_tokens.primary_revoked", "")
}

func (s *Server) handleOwnerPrimaryCreate(w http.ResponseWriter, r *http.Request) {
	if s.currentOwnerManager() == nil {
		http.Error(w, i18n.RequestString(r, "errors.server_error"), http.StatusServiceUnavailable)
		return
	}
	if cookie, err := r.Cookie(ownerTokenCookie); err == nil {
		if s.config != nil {
			if _, operator := owner.OperatorIdentity(cookie.Value, s.config.GetServerSettingsSnapshot().Token); operator {
				s.handleError(w, r, http.StatusConflict, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
				return
			}
		}
		if _, resolveErr := s.currentOwnerManager().Resolve(r.Context(), cookie.Value); resolveErr == nil {
			s.handleError(w, r, http.StatusConflict, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
			return
		} else if !errors.Is(resolveErr, owner.ErrInvalidToken) {
			s.handleInternalError(w, r, "owner primary token issue identity check", resolveErr)
			return
		}
		s.clearOwnerCookie(w, r)
	}
	_, token, err := s.currentOwnerManager().IssueWithSource(r.Context(), "issue")
	if err != nil {
		s.handleInternalError(w, r, "owner primary token issue", err)
		return
	}
	s.setOwnerCookie(w, r, token)
	s.redirectOwnerTokenAction(w, r, "primary", "preferences.owner_tokens.primary_created", "primary")
}

func (s *Server) handleOwnerRestore(w http.ResponseWriter, r *http.Request) {
	if s.currentOwnerManager() == nil {
		http.Error(w, i18n.RequestString(r, "errors.server_error"), http.StatusServiceUnavailable)
		return
	}
	token := strings.TrimSpace(r.FormValue("owner_token"))
	operatorToken := ""
	if s.config != nil {
		operatorToken = s.config.GetServerSettingsSnapshot().Token
	}
	if _, err := s.currentOwnerManager().Restore(r.Context(), token, operatorToken); err != nil {
		s.clearOwnerCookie(w, r)
		http.Error(w, i18n.RequestString(r, "errors.invalid_token"), http.StatusUnauthorized)
		return
	}
	s.setOwnerCookie(w, r, token)
	s.redirectOwnerTokenAction(w, r, "primary", "preferences.owner_tokens.restore_success", "")
}

func (s *Server) handleOwnerTokenForget(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ownerWebRequired(w, r); !ok {
		return
	}
	s.clearOwnerCookie(w, r)
	w.Header().Set("Clear-Site-Data", `"storage"`)
	s.redirectOwnerTokenAction(w, r, "restore", "preferences.owner_tokens.forgot_saved_token", "")
}

func (s *Server) handleOwnerLinkedCreate(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.ownerWebRequired(w, r)
	if !ok {
		return
	}
	expiry, err := parseWebOwnerExpiry(r.FormValue("expires_at"), r.FormValue("expires_on"))
	if err != nil {
		http.Error(w, i18n.RequestString(r, "errors.bad_request"), http.StatusBadRequest)
		return
	}
	scope := strings.TrimSpace(r.FormValue("scope"))
	if scope == "" {
		scope = owner.ScopeReadWrite
	}
	if scope != owner.ScopeRead && scope != owner.ScopeReadWrite {
		http.Error(w, i18n.RequestString(r, "errors.bad_request"), http.StatusBadRequest)
		return
	}
	id, _, err := s.currentOwnerManager().CreateLinkedWithScope(r.Context(), identity, r.FormValue("name"), scope, expiry)
	if err != nil {
		http.Error(w, i18n.RequestString(r, "errors.bad_request"), http.StatusBadRequest)
		return
	}
	s.redirectOwnerTokenAction(w, r, "token-"+id, "preferences.owner_tokens.linked_created", id)
}

func ownerScopeLabelKey(scope string) string {
	switch scope {
	case owner.ScopeRead:
		return "preferences.owner_tokens.scope_read"
	case owner.ScopeReadWrite:
		return "preferences.owner_tokens.scope_read_write"
	case owner.ScopeGlobal:
		return "preferences.owner_tokens.scope_global"
	default:
		return "preferences.owner_tokens.scope_unknown"
	}
}

func (s *Server) handleOwnerLinkedReveal(w http.ResponseWriter, r *http.Request) {
	s.ownerLinkedAction(w, r, "reveal")
}

func (s *Server) handleOwnerLinkedRotate(w http.ResponseWriter, r *http.Request) {
	s.ownerLinkedAction(w, r, "rotate")
}

func (s *Server) handleOwnerLinkedRevoke(w http.ResponseWriter, r *http.Request) {
	s.ownerLinkedAction(w, r, "revoke")
}

func (s *Server) ownerLinkedAction(w http.ResponseWriter, r *http.Request, action string) {
	identity, ok := s.ownerWebRequired(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "token_id"))
	if id == "" {
		http.NotFound(w, r)
		return
	}
	card := "token-" + id
	tokenCard := id
	switch action {
	case "reveal":
		listed, err := s.currentOwnerManager().ListForIdentity(r.Context(), identity)
		if err != nil {
			s.handleInternalError(w, r, "owner linked token list", err)
			return
		}
		owned := false
		for _, token := range listed {
			if token.ID == id && token.Kind == "linked" {
				owned = true
				break
			}
		}
		if !owned {
			http.NotFound(w, r)
			return
		}
		s.redirectOwnerTokenAction(w, r, card, "preferences.owner_tokens.linked_revealed", tokenCard)
	case "rotate":
		_, err := s.currentOwnerManager().Rotate(r.Context(), identity, id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		s.redirectOwnerTokenAction(w, r, card, "preferences.owner_tokens.linked_rotated", tokenCard)
	case "revoke":
		if err := s.currentOwnerManager().RevokeLinked(r.Context(), identity, id); err != nil {
			http.NotFound(w, r)
			return
		}
		s.redirectOwnerTokenAction(w, r, card, "preferences.owner_tokens.linked_revoked", "")
	}
}

func (s *Server) handleOwnerLinkedUpdate(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.ownerWebRequired(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "token_id"))
	if id == "" {
		http.NotFound(w, r)
		return
	}
	expiry, err := parseWebOwnerExpiry(r.FormValue("expires_at"), r.FormValue("expires_on"))
	if err == nil {
		err = s.currentOwnerManager().UpdateLinked(r.Context(), identity, id, r.FormValue("name"), expiry)
	}
	if err != nil {
		http.Error(w, i18n.RequestString(r, "errors.bad_request"), http.StatusBadRequest)
		return
	}
	s.redirectOwnerTokenAction(w, r, "token-"+id, "preferences.owner_tokens.linked_updated", "")
}

func parseWebOwnerExpiry(value, expiresOn string) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "never" {
		return nil, nil
	}
	if value == "custom" {
		value = strings.TrimSpace(expiresOn)
		if value == "" {
			return nil, errors.New("custom expiry requires a date")
		}
	}
	var duration time.Duration
	switch value {
	case "7d":
		duration = 7 * 24 * time.Hour
	case "30d":
		duration = 30 * 24 * time.Hour
	case "90d":
		duration = 90 * 24 * time.Hour
	case "1y":
		duration = 365 * 24 * time.Hour
	default:
		parsed, err := time.Parse("2006-01-02", value)
		if err != nil {
			return nil, errors.New("expiry must be never, 7d, 30d, 90d, 1y, or a custom date")
		}
		expiry := parsed.UTC().Add(24*time.Hour - time.Second)
		if !expiry.After(time.Now()) {
			return nil, errors.New("expiry must be in the future")
		}
		return &expiry, nil
	}
	expiry := time.Now().UTC().Add(duration)
	return &expiry, nil
}
