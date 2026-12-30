package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/apimgr/scourli/src/alert"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/mode"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/owner"
)

type alertCreateRequest struct {
	Query          string   `json:"query"`
	Category       string   `json:"category"`
	Language       string   `json:"language"`
	Region         string   `json:"region"`
	Engines        []string `json:"engines"`
	SafeSearch     int      `json:"safe_search"`
	Frequency      string   `json:"frequency"`
	Email          string   `json:"email"`
	DeliverEmail   string   `json:"deliver_email"`
	DeliverRSS     string   `json:"deliver_rss"`
	DeliverWebhook string   `json:"deliver_webhook"`
	WebhookURL     string   `json:"webhook_url"`
}

type alertUpdateRequest struct {
	Query          string   `json:"query"`
	Category       string   `json:"category"`
	Language       string   `json:"language"`
	Region         string   `json:"region"`
	Engines        []string `json:"engines"`
	Frequency      string   `json:"frequency"`
	SafeSearch     int      `json:"safe_search"`
	DeliverEmail   string   `json:"deliver_email"`
	DeliverRSS     string   `json:"deliver_rss"`
	DeliverWebhook string   `json:"deliver_webhook"`
	WebhookURL     string   `json:"webhook_url"`
	Paused         *string  `json:"paused"`
}

func parseAlertRequestBoolean(h *Handler, w http.ResponseWriter, r *http.Request, field, value string) (bool, bool) {
	parsed, err := config.ParseBool(value, false)
	if err != nil {
		h.writeError(w, r, "VALIDATION_FAILED", "Invalid boolean field: "+field, http.StatusUnprocessableEntity)
		return false, false
	}
	return parsed, true
}

var errAlertStorageUnavailable = errors.New("alert storage is unavailable")

func (h *Handler) writeAlertJSONDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	var maxBytesError *http.MaxBytesError
	if errors.As(err, &maxBytesError) {
		h.writeError(w, r, model.ErrCodeContentTooLarge, "Request body exceeds the maximum allowed size", http.StatusRequestEntityTooLarge)
		return
	}
	h.writeError(w, r, "BAD_REQUEST", "Invalid JSON body", http.StatusBadRequest)
}

// AlertCreateForGraphQL creates an alert with the same request metadata and response fields as REST.
func (h *Handler) AlertCreateForGraphQL(ctx context.Context, r *http.Request, req alert.CreateRequest) (output.FieldMap, error) {
	if h.currentAlertManager() == nil {
		return output.FieldMap{}, errAlertStorageUnavailable
	}
	if h.currentOwnerManager() == nil {
		return output.FieldMap{}, errors.New("owner token service is unavailable")
	}
	req.BaseURL = baseURLFromRequest(h, r)
	req.CreatedFromIP = clientIPForAPI(r)
	if err := h.currentAlertManager().ValidateCreate(req); err != nil {
		return output.FieldMap{}, err
	}
	ownerToken := ""
	if header := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(header, "Bearer ") {
		ownerToken = strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	}
	identity, issuedToken, err := h.resolveOrIssueAlertOwner(ctx, r, ownerToken)
	if err != nil {
		return output.FieldMap{}, err
	}
	if ownerToken != "" && !owner.ScopeAllows(identity.Scope, owner.ScopeReadWrite) {
		h.recordAuthAttempt(alertOwnerAuthMethod(identity), "success")
		return output.FieldMap{}, owner.ErrInsufficientScope
	}
	if ownerToken != "" {
		h.recordAuthAttempt(alertOwnerAuthMethod(identity), "success")
	}
	req.OwnerID = identity.OwnerID
	created, err := h.currentAlertManager().CreateAlert(ctx, req)
	if err != nil {
		return output.FieldMap{}, err
	}
	if identity.OwnerID == owner.SystemOwnerID {
		if err := h.currentOwnerManager().AuditResource(ctx, identity, "resource.alert.created", "alert", created.Alert.ID); err != nil {
			return output.FieldMap{}, err
		}
	}
	baseURL := baseURLFromRequest(h, r)
	data := map[string]interface{}{"alert": created.Alert, "manage_url": baseURL + "/alerts/manage/" + created.ManageToken, "rss_url": baseURL + "/alerts/" + created.RSSToken + ".rss", "manage_token": created.ManageToken, "rss_token": created.RSSToken}
	if created.WebhookSecret != "" {
		data["webhook_secret"] = created.WebhookSecret
	}
	if issuedToken != "" {
		data["owner_token"] = issuedToken
	}
	return output.AllowFields(data, "alert", "manage_url", "rss_url", "manage_token", "rss_token", "webhook_secret", "owner_token"), nil
}

func (h *Handler) handleAlerts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if h.currentAlertManager() == nil {
		h.writeError(w, r, "NOT_AVAILABLE", "Alert storage is unavailable", http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.requireSystemOwnerResourceRead(h.handleListAlerts)(w, r)
	case http.MethodPost:
		h.handleCreateAlert(w, r)
	default:
		h.writeError(w, r, "METHOD_NOT_ALLOWED", "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleListAlerts handles GET /api/{api_version}/alerts after operator-scope authorization.
func (h *Handler) handleListAlerts(w http.ResponseWriter, r *http.Request) {
	alerts, err := h.currentAlertManager().ListAll(r.Context())
	if err != nil {
		h.writeError(w, r, "INTERNAL_ERROR", "Failed to list alerts", http.StatusInternalServerError)
		return
	}
	h.writeJSON(w, http.StatusOK, routeAPIResponse[any]{
		OK:   true,
		Data: output.AllowFields(map[string]interface{}{"alerts": alerts}, "alerts"),
	})
}

// handleCreateAlert handles POST /api/{api_version}/alerts (anonymous — rate limited by middleware).
func (h *Handler) handleCreateAlert(w http.ResponseWriter, r *http.Request) {
	var req alertCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeAlertJSONDecodeError(w, r, err)
		return
	}
	deliverEmail, valid := parseAlertRequestBoolean(h, w, r, "deliver_email", req.DeliverEmail)
	if !valid {
		return
	}
	deliverRSS, valid := parseAlertRequestBoolean(h, w, r, "deliver_rss", req.DeliverRSS)
	if !valid {
		return
	}
	deliverWebhook, valid := parseAlertRequestBoolean(h, w, r, "deliver_webhook", req.DeliverWebhook)
	if !valid {
		return
	}

	if h.currentOwnerManager() == nil {
		h.writeError(w, r, "OWNER_TOKENS_UNAVAILABLE", "Owner token service is unavailable", http.StatusServiceUnavailable)
		return
	}
	createRequest := alert.CreateRequest{
		Query:          req.Query,
		Category:       req.Category,
		Language:       req.Language,
		Region:         req.Region,
		Engines:        req.Engines,
		SafeSearch:     req.SafeSearch,
		Frequency:      alert.Frequency(req.Frequency),
		Email:          req.Email,
		DeliverEmail:   deliverEmail,
		DeliverRSS:     deliverRSS,
		DeliverWebhook: deliverWebhook,
		WebhookURL:     req.WebhookURL,
		BaseURL:        baseURLFromRequest(h, r),
		CreatedFromIP:  clientIPForAPI(r),
	}
	if err := h.currentAlertManager().ValidateCreate(createRequest); err != nil {
		h.writeAlertError(w, r, err)
		return
	}
	ownerToken := ""
	if header := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(header, "Bearer ") {
		ownerToken = strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	}
	identity, issuedToken, err := h.resolveOrIssueAlertOwner(r.Context(), r, ownerToken)
	if err != nil {
		var rateLimited *authRateLimitError
		if errors.As(err, &rateLimited) {
			h.writeAuthRateLimited(w, r, rateLimited.retry)
			return
		}
		h.writeError(w, r, "INTERNAL_ERROR", "Owner identity could not be created", http.StatusInternalServerError)
		return
	}
	if ownerToken != "" && !owner.ScopeAllows(identity.Scope, owner.ScopeReadWrite) {
		h.recordAuthAttempt(alertOwnerAuthMethod(identity), "success")
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
		h.writeError(w, r, "FORBIDDEN", "Owner token scope is insufficient", http.StatusForbidden)
		return
	}
	if ownerToken != "" {
		h.recordAuthAttempt(alertOwnerAuthMethod(identity), "success")
	}
	createRequest.OwnerID = identity.OwnerID
	created, err := h.currentAlertManager().CreateAlert(r.Context(), createRequest)
	if err != nil {
		h.writeAlertError(w, r, err)
		return
	}
	if identity.OwnerID == owner.SystemOwnerID {
		if err := h.currentOwnerManager().AuditResource(r.Context(), identity, "resource.alert.created", "alert", created.Alert.ID); err != nil {
			h.writeError(w, r, "INTERNAL_ERROR", "Failed to audit operator resource creation", http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")

	data := map[string]interface{}{
		"alert":        created.Alert,
		"manage_url":   baseURLFromRequest(h, r) + "/alerts/manage/" + created.ManageToken,
		"rss_url":      baseURLFromRequest(h, r) + "/alerts/" + created.RSSToken + ".rss",
		"manage_token": created.ManageToken,
		"rss_token":    created.RSSToken,
	}
	if created.WebhookSecret != "" {
		data["webhook_secret"] = created.WebhookSecret
	}
	if issuedToken != "" {
		data["owner_token"] = issuedToken
	}
	h.writeJSON(w, http.StatusCreated, routeAPIResponse[any]{
		OK:   true,
		Data: output.AllowFields(data, "alert", "manage_url", "rss_url", "manage_token", "rss_token", "webhook_secret", "owner_token"),
	})
}

func alertOwnerAuthMethod(identity owner.Identity) string {
	if identity.Kind == "operator" {
		return "operator_token"
	}
	return "owner_token"
}

func (h *Handler) resolveOrIssueAlertOwner(ctx context.Context, r *http.Request, token string) (owner.Identity, string, error) {
	manager := h.currentOwnerManager()
	if token == "" {
		return manager.IssueOrResolve(ctx, "")
	}
	if h.config != nil {
		if identity, ok := owner.OperatorIdentity(token, h.config.GetServerSettingsSnapshot().Token); ok {
			return identity, "", nil
		}
	}
	identity, err := manager.Resolve(ctx, token)
	if err == nil {
		return identity, "", nil
	}
	if !errors.Is(err, owner.ErrInvalidToken) {
		return owner.Identity{}, "", err
	}
	if allowed, retry := h.recordAuthAttempt("owner_token", "failure", r); !allowed {
		return owner.Identity{}, "", &authRateLimitError{retry: retry}
	}
	return manager.IssueOrResolve(ctx, "")
}

func (h *Handler) handleAlertByToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if h.currentAlertManager() == nil {
		h.writeError(w, r, "NOT_AVAILABLE", "Alert storage is unavailable", http.StatusServiceUnavailable)
		return
	}
	token := strings.TrimSpace(routePathParam(r, "token"))
	if token == "" {
		path := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, h.apiPrefix()+"/alerts/"))
		token = strings.TrimSuffix(path, "/rss")
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/rss") && r.Method == http.MethodGet:
		xmlData, err := h.currentAlertManager().FeedXML(r.Context(), token, 50)
		if err != nil {
			h.writeAlertError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		_, _ = w.Write(xmlData)
	default:
		switch r.Method {
		case http.MethodGet:
			alertInfo, err := h.currentAlertManager().GetByManageToken(r.Context(), token)
			if err != nil {
				h.writeAlertError(w, r, err)
				return
			}
			data, err := alertManageResponseData(h, r, token, alertInfo)
			if err != nil {
				h.writeAlertError(w, r, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			h.writeJSON(w, http.StatusOK, routeAPIResponse[any]{OK: true, Data: output.AllowFields(data, "alert", "manage_token", "manage_url", "rss_token", "rss_url", "webhook_secret")})
		case http.MethodPatch:
			var req alertUpdateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				h.writeAlertJSONDecodeError(w, r, err)
				return
			}
			deliverEmail, valid := parseAlertRequestBoolean(h, w, r, "deliver_email", req.DeliverEmail)
			if !valid {
				return
			}
			deliverRSS, valid := parseAlertRequestBoolean(h, w, r, "deliver_rss", req.DeliverRSS)
			if !valid {
				return
			}
			deliverWebhook, valid := parseAlertRequestBoolean(h, w, r, "deliver_webhook", req.DeliverWebhook)
			if !valid {
				return
			}
			var pausedValue *bool
			if req.Paused != nil {
				parsed, valid := parseAlertRequestBoolean(h, w, r, "paused", *req.Paused)
				if !valid {
					return
				}
				pausedValue = &parsed
			}
			if pausedValue != nil && !alertUpdateHasSettings(req) {
				if err := h.currentAlertManager().SetPaused(r.Context(), token, *pausedValue); err != nil {
					h.writeAlertError(w, r, err)
					return
				}
				h.writeJSON(w, http.StatusOK, routeAPIResponse[any]{OK: true, Data: output.AllowFields(map[string]any{"paused": *pausedValue}, "paused")})
				return
			}
			alertInfo, err := h.currentAlertManager().UpdateAlert(r.Context(), token, alert.UpdateRequest{
				Query:          req.Query,
				Category:       req.Category,
				Language:       req.Language,
				Region:         req.Region,
				Engines:        req.Engines,
				Frequency:      alert.Frequency(req.Frequency),
				SafeSearch:     req.SafeSearch,
				DeliverEmail:   deliverEmail,
				DeliverRSS:     deliverRSS,
				DeliverWebhook: deliverWebhook,
				WebhookURL:     req.WebhookURL,
				Paused:         pausedValue,
			})
			if err != nil {
				h.writeAlertError(w, r, err)
				return
			}
			data, err := alertManageResponseData(h, r, token, alertInfo)
			if err != nil {
				h.writeAlertError(w, r, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			h.writeJSON(w, http.StatusOK, routeAPIResponse[any]{OK: true, Data: output.AllowFields(data, "alert", "manage_token", "manage_url", "rss_token", "rss_url", "webhook_secret")})
		case http.MethodDelete:
			if err := h.currentAlertManager().DeleteAlert(r.Context(), token); err != nil {
				h.writeAlertError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			h.writeError(w, r, "METHOD_NOT_ALLOWED", "Method not allowed", http.StatusMethodNotAllowed)
		}
	}
}

func alertUpdateHasSettings(req alertUpdateRequest) bool {
	return req.Query != "" || req.Category != "" || req.Language != "" || req.Region != "" ||
		req.Engines != nil || req.Frequency != "" || req.SafeSearch != 0 || req.DeliverEmail != "" ||
		req.DeliverRSS != "" || req.DeliverWebhook != "" || req.WebhookURL != ""
}

func (h *Handler) writeJSON(w http.ResponseWriter, status int, payload any) {
	payload = output.SanitizeJSON(payload, mode.IsAppModeProd())
	setJSONCacheControl(w, status)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		slog.Debug("failed to encode alert API response", "error", err)
	}
}

func (h *Handler) writeError(w http.ResponseWriter, r *http.Request, code, message string, status int) {
	attributes := []any{
		"error_code", code,
		"request_id", w.Header().Get("X-Request-ID"),
		"http_status", status,
		"path", h.errorLogPath(r),
		"method", r.Method,
		"ip", httputil.GetClientIP(r),
	}
	if status >= http.StatusInternalServerError {
		slog.Error("alert API request failed", attributes...)
	} else if status >= http.StatusBadRequest {
		slog.Warn("alert API request failed", attributes...)
	}
	h.writeJSON(w, status, APIResponse{
		OK:      false,
		Error:   code,
		Message: i18n.RequestString(r, apiErrorTranslationKey(status, code)),
	})
}

// writeAlertError maps an error from the alert package to a safe API error
// response. Sentinel errors (ErrNotFound, ErrInvalidInput, ErrEmailRequired)
// carry curated, user-safe messages and are returned as-is. Any other error
// (DB failures, etc.) is never exposed to the client — it is logged and the
// client receives a generic SERVER_ERROR, per AI.md PART 11: error messages
// must never leak Go error strings, stack traces, or internal paths.
func (h *Handler) writeAlertError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, alert.ErrNotFound):
		h.writeError(w, r, "NOT_FOUND", "Alert not found", http.StatusNotFound)
	case errors.Is(err, alert.ErrInvalidInput), errors.Is(err, alert.ErrEmailRequired):
		h.writeError(w, r, "VALIDATION_FAILED", err.Error(), http.StatusBadRequest)
	default:
		slog.Error("alert API error", "error", err)
		h.writeError(w, r, "SERVER_ERROR", "Internal server error", http.StatusInternalServerError)
	}
}

func baseURLFromRequest(h *Handler, r *http.Request) string {
	if h.config.Server.BaseURL != "" {
		return strings.TrimRight(h.config.Server.BaseURL, "/")
	}
	scheme := httputil.GetProtoFromRequest(r)
	host := httputil.GetHostFromRequest(r)
	if host == "" {
		return ""
	}
	return scheme + "://" + host
}

func clientIPForAPI(r *http.Request) string {
	// Delegates to httputil which gates header trust on the package-level proxy state.
	return httputil.GetClientIP(r)
}

func alertManageResponseData(h *Handler, r *http.Request, manageToken string, alertInfo *alert.Alert) (map[string]interface{}, error) {
	rssToken, err := h.currentAlertManager().RSSTokenForManageToken(r.Context(), manageToken)
	if err != nil {
		return nil, err
	}
	baseURL := baseURLFromRequest(h, r)
	data := map[string]interface{}{
		"alert":        alertInfo,
		"manage_token": manageToken,
		"manage_url":   baseURL + "/alerts/manage/" + manageToken,
		"rss_token":    rssToken,
		"rss_url":      baseURL + "/alerts/" + rssToken + ".rss",
	}
	if alertInfo.DeliverWebhook {
		secret, err := h.currentAlertManager().WebhookSecretForManageToken(r.Context(), manageToken)
		if err != nil {
			return nil, err
		}
		data["webhook_secret"] = secret
	}
	return data, nil
}
