package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/owner"
	"github.com/google/uuid"
)

func (h *Handler) ownerIdentity(w http.ResponseWriter, r *http.Request) (owner.Identity, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if h.currentOwnerManager() == nil {
		h.errorResponse(w, http.StatusServiceUnavailable, "OWNER_TOKENS_UNAVAILABLE", "owner token management is unavailable", r)
		return owner.Identity{}, false
	}
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(value, "Bearer ") {
		if allowed, retry := h.recordAuthAttempt("owner_token", "failure", r); !allowed {
			h.writeAuthRateLimited(w, r, retry)
			return owner.Identity{}, false
		}
		h.errorResponseWithDebug(w, http.StatusUnauthorized, "UNAUTHORIZED", "primary owner token required", r, map[string]any{"check": "authentication", "reason": "bearer_token_missing_or_malformed"})
		return owner.Identity{}, false
	}
	presented := strings.TrimSpace(strings.TrimPrefix(value, "Bearer "))
	if h.config != nil {
		if identity, ok := owner.OperatorIdentity(presented, h.config.GetServerSettingsSnapshot().Token); ok {
			h.recordAuthAttempt("operator_token", "success")
			if err := h.currentOwnerManager().AuditResource(r.Context(), identity, "operator.api.owner_tokens", "api_token_collection", r.URL.Path); err != nil {
				h.writeError(w, r, "INTERNAL_ERROR", "Failed to audit operator token access", http.StatusInternalServerError)
				return owner.Identity{}, false
			}
			return identity, true
		}
	}
	resolve := h.currentOwnerManager().Resolve
	if isHEADOnlyRequest(r) {
		resolve = h.currentOwnerManager().ResolveReadOnly
	}
	identity, err := resolve(r.Context(), presented)
	if err != nil {
		if errors.Is(err, owner.ErrInvalidToken) {
			if allowed, retry := h.recordAuthAttempt("owner_token", "failure", r); !allowed {
				h.writeAuthRateLimited(w, r, retry)
				return owner.Identity{}, false
			}
		}
		reason := "invalid_owner_token"
		if !errors.Is(err, owner.ErrInvalidToken) {
			reason = "owner_token_validation_unavailable"
		}
		h.errorResponseWithDebug(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid owner token", r, map[string]any{"check": "authentication", "reason": reason})
		return owner.Identity{}, false
	}
	if !owner.ScopeAllows(identity.Scope, owner.ScopeGlobal) {
		h.recordAuthAttempt("owner_token", "success")
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
		h.errorResponseWithDebug(w, http.StatusForbidden, "FORBIDDEN", "owner token scope is insufficient", r, map[string]any{"check": "authentication", "reason": "insufficient_scope"})
		return owner.Identity{}, false
	}
	h.recordAuthAttempt("owner_token", "success")
	return identity, true
}

func (h *Handler) ownerPrimaryIssue(w http.ResponseWriter, r *http.Request) {
	if h.currentOwnerManager() == nil {
		h.errorResponse(w, http.StatusServiceUnavailable, "OWNER_TOKENS_UNAVAILABLE", "owner token management is unavailable", r)
		return
	}
	if bearer := bearerToken(r); bearer != "" {
		if h.config != nil {
			if _, ok := owner.OperatorIdentity(bearer, h.config.GetServerSettingsSnapshot().Token); ok {
				h.errorResponse(w, http.StatusConflict, "CONFLICT", "a valid owner token already exists for this caller", r)
				return
			}
		}
		if _, err := h.currentOwnerManager().Resolve(r.Context(), bearer); err == nil {
			h.errorResponse(w, http.StatusConflict, "CONFLICT", "a valid owner token already exists for this caller", r)
			return
		} else if !errors.Is(err, owner.ErrInvalidToken) {
			h.ownerTokenError(w, r, err)
			return
		}
	}
	_, token, err := h.currentOwnerManager().IssueWithSource(r.Context(), "issue")
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	h.jsonResponse(w, http.StatusCreated, &routeAPIResponse[ownerTokenSecretResponse]{OK: true, Data: ownerTokenSecretResponse{OwnerToken: token}})
}

func (h *Handler) ownerPrimaryRevoke(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.ownerIdentity(w, r)
	if !ok {
		return
	}
	var input ownerTokenRevokeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		if ownerTokenBodyTooLarge(err) {
			h.errorResponse(w, http.StatusRequestEntityTooLarge, "CONTENT_TOO_LARGE", "", r)
			return
		}
		h.errorResponse(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body", r)
		return
	}
	_, err := h.currentOwnerManager().RevokeOwner(r.Context(), identity, input.Confirm, "api")
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ownerTokensList(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.ownerIdentity(w, r)
	if !ok {
		return
	}
	tokens, err := h.currentOwnerManager().ListForIdentity(r.Context(), identity)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	var primary *ownerTokenResponse
	linked := make([]ownerTokenResponse, 0, len(tokens))
	for _, token := range tokens {
		object, err := h.ownerTokenObject(identity, token)
		if err != nil {
			h.ownerTokenError(w, r, err)
			return
		}
		if token.Kind == "primary" {
			primary = &object
		} else {
			linked = append(linked, object)
		}
	}
	h.jsonResponse(w, http.StatusOK, &routeAPIResponse[ownerTokensResponse]{OK: true, Data: ownerTokensResponse{Primary: primary, Linked: linked, MaxLinked: h.currentOwnerManager().MaxLinked()}})
}

func (h *Handler) ownerPrimaryReveal(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.ownerIdentity(w, r)
	if !ok {
		return
	}
	token, err := h.currentOwnerManager().Reveal(r.Context(), identity, identity.TokenID)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	h.jsonResponse(w, http.StatusOK, &routeAPIResponse[ownerTokenSecretResponse]{OK: true, Data: ownerTokenSecretResponse{OwnerToken: token}})
}

func (h *Handler) ownerPrimaryRotate(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.ownerIdentity(w, r)
	if !ok {
		return
	}
	token, err := h.currentOwnerManager().Rotate(r.Context(), identity, identity.TokenID)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	h.jsonResponse(w, http.StatusOK, &routeAPIResponse[ownerTokenSecretResponse]{OK: true, Data: ownerTokenSecretResponse{OwnerToken: token}})
}

func (h *Handler) ownerLinkedCreate(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.ownerIdentity(w, r)
	if !ok {
		return
	}
	var input ownerTokenCreateRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		if ownerTokenBodyTooLarge(err) {
			h.errorResponse(w, http.StatusRequestEntityTooLarge, "CONTENT_TOO_LARGE", "", r)
			return
		}
		h.errorResponse(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body", r)
		return
	}
	expiry, err := parseOwnerExpiryFields(input.Expires, input.ExpiresOn)
	if err != nil {
		h.errorResponse(w, http.StatusBadRequest, "VALIDATION_FAILED", err.Error(), r)
		return
	}
	if input.Scope == "" {
		input.Scope = owner.ScopeReadWrite
	}
	if input.Scope != owner.ScopeRead && input.Scope != owner.ScopeReadWrite {
		h.errorResponse(w, http.StatusBadRequest, "VALIDATION_FAILED", "scope must be read or read-write", r)
		return
	}
	id, token, err := h.currentOwnerManager().CreateLinkedWithScope(r.Context(), identity, input.Name, input.Scope, expiry)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	created, err := h.ownerTokenByID(r, identity, id)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	object, err := h.ownerTokenObject(identity, created)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	object.LinkedToken = token
	h.jsonResponse(w, http.StatusCreated, &routeAPIResponse[ownerTokenResponse]{OK: true, Data: object})
}

func (h *Handler) ownerLinkedReveal(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.ownerIdentity(w, r)
	if !ok {
		return
	}
	id, valid := h.ownerTokenID(w, r)
	if !valid {
		return
	}
	token, err := h.currentOwnerManager().Reveal(r.Context(), identity, id)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	item, err := h.ownerTokenByID(r, identity, id)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	data, err := h.ownerTokenObject(identity, item)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	data.LinkedToken = token
	h.jsonResponse(w, http.StatusOK, &routeAPIResponse[ownerTokenResponse]{OK: true, Data: data})
}

func (h *Handler) ownerLinkedRotate(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.ownerIdentity(w, r)
	if !ok {
		return
	}
	id, valid := h.ownerTokenID(w, r)
	if !valid {
		return
	}
	token, err := h.currentOwnerManager().Rotate(r.Context(), identity, id)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	item, err := h.ownerTokenByID(r, identity, id)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	data, err := h.ownerTokenObject(identity, item)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	data.LinkedToken = token
	h.jsonResponse(w, http.StatusOK, &routeAPIResponse[ownerTokenResponse]{OK: true, Data: data})
}

func (h *Handler) ownerLinkedUpdate(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.ownerIdentity(w, r)
	if !ok {
		return
	}
	id, valid := h.ownerTokenID(w, r)
	if !valid {
		return
	}
	var input ownerTokenUpdateRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		if ownerTokenBodyTooLarge(err) {
			h.errorResponse(w, http.StatusRequestEntityTooLarge, "CONTENT_TOO_LARGE", "", r)
			return
		}
		h.errorResponse(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body", r)
		return
	}
	tokens, err := h.currentOwnerManager().ListForIdentity(r.Context(), identity)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	var current *owner.Token
	for i := range tokens {
		if tokens[i].ID == id {
			current = &tokens[i]
			break
		}
	}
	if current == nil || current.Kind != "linked" || current.RevokedAt != nil {
		h.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "token not found", r)
		return
	}
	name := current.Name
	if input.Name != nil {
		name = *input.Name
	}
	expiry := current.ExpiresAt
	if input.Expires != nil || input.ExpiresOn != nil {
		expiry, err = parseOwnerExpiryFields(input.Expires, input.ExpiresOn)
	}
	if err != nil {
		h.errorResponse(w, http.StatusBadRequest, "VALIDATION_FAILED", err.Error(), r)
		return
	}
	if err := h.currentOwnerManager().UpdateLinked(r.Context(), identity, id, name, expiry); err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	updated, err := h.ownerTokenByID(r, identity, id)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	data, err := h.ownerTokenObject(identity, updated)
	if err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	h.jsonResponse(w, http.StatusOK, &routeAPIResponse[ownerTokenResponse]{OK: true, Data: data})
}

func ownerTokenBodyTooLarge(err error) bool {
	var maxBytesError *http.MaxBytesError
	return errors.As(err, &maxBytesError)
}

func (h *Handler) ownerLinkedRevoke(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.ownerIdentity(w, r)
	if !ok {
		return
	}
	id, valid := h.ownerTokenID(w, r)
	if !valid {
		return
	}
	if err := h.currentOwnerManager().RevokeLinked(r.Context(), identity, id); err != nil {
		h.ownerTokenError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ownerTokenByID(r *http.Request, identity owner.Identity, id string) (owner.Token, error) {
	tokens, err := h.currentOwnerManager().List(r.Context(), identity)
	if err != nil {
		return owner.Token{}, err
	}
	for _, token := range tokens {
		if token.ID == id {
			return token, nil
		}
	}
	return owner.Token{}, owner.ErrNotFound
}

func (h *Handler) ownerTokenObject(identity owner.Identity, token owner.Token) (ownerTokenResponse, error) {
	if len(token.Last4) != 4 {
		return ownerTokenResponse{}, errors.New("owner token display metadata is unavailable")
	}
	masked := ""
	if identity.Kind == "operator" && token.ID == owner.SystemOwnerID && strings.HasPrefix(token.Prefix, "adm_") {
		masked = "adm_••••••••••••••••••••••••••••" + token.Last4
	} else if strings.HasPrefix(token.Prefix, "own_") {
		masked = "own_••••••••••••••••••••••••••••" + token.Last4
	} else {
		return ownerTokenResponse{}, errors.New("owner token display metadata is unavailable")
	}
	status := "active"
	if token.RevokedAt != nil {
		status = "revoked"
	} else if token.ExpiresAt != nil && !token.ExpiresAt.After(time.Now().UTC()) {
		status = "expired"
	}
	return ownerTokenResponse{
		ID: token.ID, Name: token.Name, Kind: token.Kind, Scope: token.Scope,
		TokenMasked: masked, CreatedAt: token.CreatedAt.UTC().Format(time.RFC3339),
		LastUsedAt: formatOwnerTime(token.LastUsedAt), ExpiresAt: formatOwnerTime(token.ExpiresAt), Status: status,
	}, nil
}

func formatOwnerTime(value *time.Time) *string {
	if value == nil {
		return nil
	}
	formatted := value.UTC().Format(time.RFC3339)
	return &formatted
}

func (h *Handler) ownerTokenID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := strings.TrimSpace(routePathParam(r, "token_id"))
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 7 {
		h.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "token not found", r)
		return "", false
	}
	return parsed.String(), true
}

func parseOwnerExpiryFields(expires, expiresOn *string) (*time.Time, error) {
	if expires != nil && expiresOn != nil {
		return nil, errors.New("send either expires or expires_on, not both")
	}
	if expiresOn != nil {
		value := strings.TrimSpace(*expiresOn)
		parsed, err := time.Parse("2006-01-02", value)
		if err != nil || parsed.Format("2006-01-02") != value {
			return nil, errors.New("expires_on must be a YYYY-MM-DD date")
		}
		today := time.Now().UTC().Format("2006-01-02")
		if value < today {
			return nil, errors.New("expires_on must be today or later in UTC")
		}
		expiry := parsed.UTC().AddDate(0, 0, 1)
		return &expiry, nil
	}
	if expires == nil {
		return nil, nil
	}
	value := strings.TrimSpace(*expires)
	var duration time.Duration
	switch value {
	case "never":
		return nil, nil
	case "7d":
		duration = 7 * 24 * time.Hour
	case "30d":
		duration = 30 * 24 * time.Hour
	case "90d":
		duration = 90 * 24 * time.Hour
	case "1y":
		duration = 365 * 24 * time.Hour
	default:
		return nil, errors.New("expires must be never, 7d, 30d, 90d, or 1y; use expires_on for a date")
	}
	expiry := time.Now().UTC().Add(duration)
	return &expiry, nil
}

func (h *Handler) ownerTokenError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, owner.ErrInsufficientScope):
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
		h.errorResponse(w, http.StatusForbidden, "FORBIDDEN", "owner token scope is insufficient", r)
	case errors.Is(err, owner.ErrForbidden):
		h.errorResponse(w, http.StatusForbidden, "FORBIDDEN", "primary owner token required", r)
	case errors.Is(err, owner.ErrNotFound), errors.Is(err, owner.ErrInvalidToken):
		h.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "token not found", r)
	case errors.Is(err, owner.ErrTokenLimit):
		h.errorResponse(w, http.StatusConflict, "TOKEN_LIMIT", err.Error(), r)
	case errors.Is(err, owner.ErrDuplicate):
		h.errorResponse(w, http.StatusConflict, "DUPLICATE", err.Error(), r)
	case errors.Is(err, owner.ErrConfirmation):
		h.errorResponse(w, http.StatusBadRequest, "VALIDATION_FAILED", "primary token confirmation did not match", r)
	default:
		h.errorResponse(w, http.StatusInternalServerError, "INTERNAL_ERROR", "owner token operation failed", r)
	}
}
