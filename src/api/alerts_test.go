package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/alert"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/owner"
	"github.com/apimgr/scourli/src/search"
	"github.com/apimgr/scourli/src/swagger"
	_ "modernc.org/sqlite"
)

type alertTestEngine struct {
	*search.BaseEngine
}

func newAlertTestEngine(name string, categories ...string) *alertTestEngine {
	return &alertTestEngine{
		BaseEngine: search.NewBaseEngine(&model.EngineConfig{
			Name:        name,
			DisplayName: name,
			Enabled:     true,
			Priority:    100,
			Categories:  categories,
		}),
	}
}

func (e *alertTestEngine) Search(ctx context.Context, query *model.Query) ([]model.SearchResult, error) {
	return []model.SearchResult{}, nil
}

func setupAlertAPITestDB(t *testing.T) *database.DatabaseManager {
	t.Helper()

	dm, err := database.NewDatabaseManager(&database.DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 2, MaxIdle: 2})
	if err != nil {
		t.Fatalf("open database manager: %v", err)
	}
	t.Cleanup(func() {
		if err := dm.Close(); err != nil {
			t.Errorf("close database manager: %v", err)
		}
	})
	db := dm.ServerDB()

	schema := `
		CREATE TABLE search_alerts (
			id TEXT PRIMARY KEY,
			owner_id TEXT,
			email TEXT NOT NULL,
			query TEXT NOT NULL,
			category TEXT NOT NULL,
			safe_search INTEGER NOT NULL DEFAULT 1,
			frequency TEXT NOT NULL,
			deliver_email INTEGER NOT NULL DEFAULT 0,
			deliver_rss INTEGER NOT NULL DEFAULT 1,
			deliver_webhook INTEGER NOT NULL DEFAULT 0,
			webhook_url TEXT,
			webhook_secret_encrypted TEXT,
			email_verified INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'pending',
			verify_token_hash TEXT,
			verify_token_expires DATETIME,
			manage_token_hash TEXT NOT NULL,
			rss_token_hash TEXT NOT NULL,
			manage_token_encrypted TEXT NOT NULL DEFAULT '',
			rss_token_encrypted TEXT NOT NULL DEFAULT '',
			base_url TEXT,
			last_checked_at DATETIME,
			last_sent_at DATETIME,
			last_error TEXT,
			created_from_ip TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			verified_at DATETIME,
			paused_at DATETIME,
			language TEXT NOT NULL DEFAULT 'en',
			region TEXT NOT NULL DEFAULT '',
			engines_json TEXT NOT NULL DEFAULT '[]'
		);
		CREATE UNIQUE INDEX idx_search_alerts_manage_token ON search_alerts(manage_token_hash);
		CREATE UNIQUE INDEX idx_search_alerts_rss_token ON search_alerts(rss_token_hash);
		CREATE INDEX idx_search_alerts_verify_token ON search_alerts(verify_token_hash);
		CREATE INDEX idx_search_alerts_status_frequency ON search_alerts(status, frequency);
		CREATE TABLE owners (id TEXT PRIMARY KEY, created_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL);
		CREATE TABLE api_tokens (id TEXT PRIMARY KEY, owner_id TEXT NOT NULL, kind TEXT NOT NULL, name TEXT, scope TEXT NOT NULL DEFAULT 'read-write', token_hash TEXT UNIQUE NOT NULL, token_prefix TEXT NOT NULL, token_last4 TEXT NOT NULL, token_enc TEXT NOT NULL, created_at INTEGER NOT NULL, rotated_at INTEGER, expires_at INTEGER, last_used_at INTEGER, revoked_at INTEGER, revoked_reason TEXT);
		CREATE TABLE audit_log (id TEXT PRIMARY KEY, timestamp DATETIME, actor_type TEXT, actor_id TEXT, action TEXT, resource_type TEXT, resource_id TEXT, details TEXT);

		CREATE TABLE search_alert_results (
			id TEXT PRIMARY KEY,
			alert_id TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			title TEXT NOT NULL,
			url TEXT NOT NULL,
			content TEXT,
			engine TEXT,
			published_at DATETIME,
			first_seen_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			notified_email_at DATETIME,
			notified_webhook_at DATETIME,
			FOREIGN KEY (alert_id) REFERENCES search_alerts(id) ON DELETE CASCADE,
			UNIQUE(alert_id, fingerprint)
		);
		CREATE INDEX idx_search_alert_results_alert ON search_alert_results(alert_id, first_seen_at);
	`
	if err := db.Write(context.Background(), func(tx database.Tx) error {
		_, err := tx.Exec(schema)
		return err
	}); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	return dm
}

func newAlertAPIHandler(t *testing.T) (*Handler, *alert.Manager, *database.DatabaseManager) {
	t.Helper()

	dm := setupAlertAPITestDB(t)
	db := dm.ServerDB()
	cfg := config.DefaultServerConfig()
	engines := []search.Engine{newAlertTestEngine("google", "general")}
	aggregator := search.NewAggregator(engines, search.AggregatorConfig{
		Timeout:       5 * time.Second,
		CacheEnabled:  false,
		MaxConcurrent: len(engines),
	})

	handler := NewHandler(cfg, nil, aggregator)
	cfg.Server.Security.EncryptionKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	ownerManager, err := owner.NewManagerWithDB(db, cfg.Server.Security.EncryptionKey, 25)
	if err != nil {
		t.Fatalf("create owner manager: %v", err)
	}
	handler.SetOwnerManager(ownerManager)
	manager := alert.NewManagerWithDB(db, cfg, aggregator, nil)
	handler.SetAlertManager(manager)

	return handler, manager, dm
}

func TestHandleAlertPauseCanResume(t *testing.T) {
	handler, manager, db := newAlertAPIHandler(t)
	defer db.Close()

	created, err := manager.CreateAlert(context.Background(), alert.CreateRequest{
		Query:      "privacy search",
		Category:   "general",
		Language:   "en",
		Frequency:  alert.FrequencyDaily,
		Email:      "alerts@example.com",
		DeliverRSS: true,
		BaseURL:    "https://search.test",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := manager.SetPaused(context.Background(), created.ManageToken, true); err != nil {
		t.Fatalf("SetPaused(true) error = %v", err)
	}

	req := httptest.NewRequest(http.MethodPatch, APIPrefix+"/alerts/"+created.ManageToken, bytes.NewBufferString(`{"paused":"false"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	handler.handleAlertByToken(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var response APIResponse
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !response.OK {
		t.Fatal("response OK = false, want true")
	}

	alertInfo, err := manager.GetByManageToken(context.Background(), created.ManageToken)
	if err != nil {
		t.Fatalf("GetByManageToken() error = %v", err)
	}
	if alertInfo.Status != alert.StatusActive {
		t.Fatalf("Status = %q, want %q", alertInfo.Status, alert.StatusActive)
	}
}

func TestHandleAlertSettingsCanPauseInOnePatch(t *testing.T) {
	handler, manager, db := newAlertAPIHandler(t)
	defer db.Close()

	created, err := manager.CreateAlert(context.Background(), alert.CreateRequest{
		Query:      "privacy search",
		Category:   "general",
		Language:   "en",
		Frequency:  alert.FrequencyDaily,
		Email:      "alerts@example.com",
		DeliverRSS: true,
		BaseURL:    "https://search.test",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	req := httptest.NewRequest(http.MethodPatch, APIPrefix+"/alerts/"+created.ManageToken, bytes.NewBufferString(`{"query":"updated privacy search","category":"general","language":"en","region":"us","frequency":"daily","deliver_rss":"yes","paused":"true"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.handleAlertByToken(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
	}

	updated, err := manager.GetByManageToken(context.Background(), created.ManageToken)
	if err != nil {
		t.Fatalf("GetByManageToken() error = %v", err)
	}
	if updated.Query != "updated privacy search" || updated.Status != alert.StatusPaused || updated.PausedAt == nil {
		t.Fatalf("updated alert = %#v, want updated query and paused state", updated)
	}
}

func TestHandleCreateAlertReturnsWebhookSecretWithoutCaching(t *testing.T) {
	handler, _, db := newAlertAPIHandler(t)
	defer db.Close()

	request := httptest.NewRequest(http.MethodPost, APIPrefix+"/alerts", bytes.NewBufferString(`{"query":"privacy search","category":"general","language":"en","frequency":"daily","email":"alerts@example.com","deliver_rss":"true","deliver_webhook":"true","webhook_url":"https://93.184.216.34/alerts"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.handleCreateAlert(response, request)

	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusCreated, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
	}
	var body struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	secret, ok := body.Data["webhook_secret"].(string)
	if !ok || secret == "" {
		t.Fatalf("webhook_secret missing from create response: %#v", body.Data)
	}
	manageToken, ok := body.Data["manage_token"].(string)
	if !ok || manageToken == "" {
		t.Fatalf("manage_token missing from create response: %#v", body.Data)
	}

	manageRequest := httptest.NewRequest(http.MethodGet, APIPrefix+"/alerts/"+manageToken, nil)
	manageResponse := httptest.NewRecorder()
	handler.handleAlertByToken(manageResponse, manageRequest)
	if manageResponse.Code != http.StatusOK {
		t.Fatalf("manage status = %d, want %d: %s", manageResponse.Code, http.StatusOK, manageResponse.Body.String())
	}
	if manageResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("manage Cache-Control = %q, want no-store", manageResponse.Header().Get("Cache-Control"))
	}
	var manageBody struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.NewDecoder(manageResponse.Body).Decode(&manageBody); err != nil {
		t.Fatalf("decode manage response: %v", err)
	}
	if manageBody.Data["webhook_secret"] != secret {
		t.Fatalf("manage webhook_secret = %#v, want same secret", manageBody.Data["webhook_secret"])
	}
}

func TestHandleCreateAlertRejectsInvalidBooleanValue(t *testing.T) {
	handler, _, db := newAlertAPIHandler(t)
	defer db.Close()

	request := httptest.NewRequest(http.MethodPost, APIPrefix+"/alerts", bytes.NewBufferString(`{"deliver_email":"maybe"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.handleCreateAlert(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid boolean status = %d, want %d: %s", response.Code, http.StatusUnprocessableEntity, response.Body.String())
	}
}

func TestHandleAlertPatchRejectsInvalidBooleanValue(t *testing.T) {
	handler, _, db := newAlertAPIHandler(t)
	defer db.Close()

	request := httptest.NewRequest(http.MethodPatch, APIPrefix+"/alerts/unknown", bytes.NewBufferString(`{"paused":"perhaps"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.handleAlertByToken(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid pause boolean status = %d, want %d: %s", response.Code, http.StatusUnprocessableEntity, response.Body.String())
	}
}

func TestHandleCreateAlertRequiresWriteScopeForOwnerToken(t *testing.T) {
	handler, _, db := newAlertAPIHandler(t)
	defer db.Close()
	identity, _, err := handler.ownerManager.Issue(t.Context())
	if err != nil {
		t.Fatalf("issue primary owner token: %v", err)
	}
	_, readToken, err := handler.ownerManager.CreateLinkedWithScope(t.Context(), identity, "read-only", owner.ScopeRead, nil)
	if err != nil {
		t.Fatalf("create read-only token: %v", err)
	}
	resolved, err := handler.ownerManager.Resolve(t.Context(), readToken)
	if err != nil || resolved.Scope != owner.ScopeRead {
		t.Fatalf("resolve read-only token = (%+v, %v), want read scope", resolved, err)
	}
	request := httptest.NewRequest(http.MethodPost, APIPrefix+"/alerts", bytes.NewBufferString(`{"query":"privacy search","category":"general","language":"en","frequency":"daily","email":"alerts@example.com","deliver_rss":"true"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+readToken)
	response := httptest.NewRecorder()
	handler.handleCreateAlert(response, request)
	if response.Code != http.StatusForbidden || response.Header().Get("WWW-Authenticate") != `Bearer error="insufficient_scope"` {
		t.Fatalf("create alert status/header = %d/%q, want 403/insufficient_scope: %s", response.Code, response.Header().Get("WWW-Authenticate"), response.Body.String())
	}
}

func TestSystemOwnerLinkedWriteTokenCreatesSystemOwnedAlert(t *testing.T) {
	handler, _, db := newAlertAPIHandler(t)
	defer db.Close()
	operatorToken := "adm_" + "Abcdefgh23456789Abcdefgh23456789"
	handler.config.Server.Token = operatorToken
	if err := handler.ownerManager.EnsureSystemOwner(t.Context()); err != nil {
		t.Fatalf("initialize system owner: %v", err)
	}
	identity, ok := owner.OperatorIdentity(operatorToken, operatorToken)
	if !ok {
		t.Fatal("configured operator token did not resolve")
	}
	_, linkedToken, err := handler.ownerManager.CreateLinkedWithScope(t.Context(), identity, "alert automation", owner.ScopeReadWrite, nil)
	if err != nil {
		t.Fatalf("create system-owner linked token: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, APIPrefix+"/alerts", bytes.NewBufferString(`{"query":"privacy search","category":"general","language":"en","frequency":"daily","email":"alerts@example.com","deliver_rss":"true"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+linkedToken)
	response := httptest.NewRecorder()
	handler.handleCreateAlert(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("system-owner linked alert create status = %d, want %d: %s", response.Code, http.StatusCreated, response.Body.String())
	}
	var alertCount int
	if err := db.ServerDB().QueryRow(t.Context(), `SELECT COUNT(*) FROM search_alerts WHERE owner_id = ?`, owner.SystemOwnerID).Scan(&alertCount); err != nil {
		t.Fatalf("count system-owned alerts: %v", err)
	}
	var actorID string
	if err := db.ServerDB().QueryRow(t.Context(), `SELECT actor_id FROM audit_log WHERE action = 'resource.alert.created' ORDER BY timestamp DESC LIMIT 1`).Scan(&actorID); err != nil {
		t.Fatalf("read alert creation audit event: %v", err)
	}
	resolved, err := handler.ownerManager.ResolveReadOnly(t.Context(), linkedToken)
	if err != nil {
		t.Fatalf("resolve system-owner linked token: %v", err)
	}
	if alertCount != 1 || actorID != "operator:"+resolved.Prefix {
		t.Fatalf("system-owned alert count/audit actor = %d/%q, want 1/%q", alertCount, actorID, "operator:"+resolved.Prefix)
	}
}

func TestHandleCreateAlertRateLimitsInvalidOptionalOwnerToken(t *testing.T) {
	handler, _, db := newAlertAPIHandler(t)
	defer db.Close()
	handler.SetAuthFailureRecorder(func(*http.Request) (bool, time.Duration) {
		return false, 30 * time.Second
	})
	request := httptest.NewRequest(http.MethodPost, APIPrefix+"/alerts", bytes.NewBufferString(`{"query":"privacy search","category":"general","language":"en","frequency":"daily","email":"alerts@example.com","deliver_rss":"true"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer invalid-owner-token")
	response := httptest.NewRecorder()
	handler.handleCreateAlert(response, request)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "30" {
		t.Fatalf("invalid optional owner-token response = %d, Retry-After %q; want 429 and 30: %s", response.Code, response.Header().Get("Retry-After"), response.Body.String())
	}
}

func TestHandleListAlertsUsesBoundedPagination(t *testing.T) {
	handler, manager, db := newAlertAPIHandler(t)
	defer db.Close()
	for _, query := range []string{"privacy one", "privacy two", "privacy three"} {
		if _, err := manager.CreateAlert(t.Context(), alert.CreateRequest{
			Query: query, Category: "general", Language: "en", Frequency: alert.FrequencyDaily,
			Email: "alerts@example.com", DeliverRSS: true,
		}); err != nil {
			t.Fatalf("create alert %q: %v", query, err)
		}
	}
	operatorToken := "adm_" + "Abcdefgh23456789Abcdefgh23456789"
	handler.config.Server.Token = operatorToken
	request := httptest.NewRequest(http.MethodGet, APIPrefix+"/alerts?page=2&limit=1", nil)
	request.Header.Set("Authorization", "Bearer "+operatorToken)
	response := httptest.NewRecorder()
	handler.handleAlerts(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("list alerts status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	var body struct {
		OK         bool              `json:"ok"`
		Data       alertListResponse `json:"data"`
		Pagination *Pagination       `json:"pagination"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("decode paginated alert list: %v", err)
	}
	if !body.OK || body.Pagination == nil || body.Pagination.Page != 2 || body.Pagination.Limit != 1 || body.Pagination.Total != 3 || body.Pagination.Pages != 3 || len(body.Data.Alerts) != 1 {
		t.Fatalf("paginated alert list = ok:%t pagination:%+v items:%d; want page 2/3, one item", body.OK, body.Pagination, len(body.Data.Alerts))
	}
	invalid := httptest.NewRequest(http.MethodGet, APIPrefix+"/alerts?limit=251", nil)
	invalid.Header.Set("Authorization", "Bearer "+operatorToken)
	invalidResponse := httptest.NewRecorder()
	handler.handleAlerts(invalidResponse, invalid)
	if invalidResponse.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid alert page limit status = %d, want %d", invalidResponse.Code, http.StatusUnprocessableEntity)
	}
}

func TestHeadAlertListDoesNotTouchOwnerToken(t *testing.T) {
	handler, _, db := newAlertAPIHandler(t)
	defer db.Close()
	operatorToken := "adm_" + "Abcdefgh23456789Abcdefgh23456789"
	handler.config.Server.Token = operatorToken
	if err := handler.ownerManager.EnsureSystemOwner(t.Context()); err != nil {
		t.Fatalf("initialize system owner: %v", err)
	}
	identity, ok := owner.OperatorIdentity(operatorToken, operatorToken)
	if !ok {
		t.Fatal("configured operator token did not resolve")
	}
	_, linkedToken, err := handler.ownerManager.CreateLinkedWithScope(t.Context(), identity, "read only", owner.ScopeRead, nil)
	if err != nil {
		t.Fatalf("create system-owner read token: %v", err)
	}
	var before int
	if err := db.ServerDB().QueryRow(t.Context(), `SELECT COUNT(*) FROM api_tokens WHERE token_prefix = ? AND last_used_at IS NOT NULL`, linkedToken[:12]).Scan(&before); err != nil {
		t.Fatalf("check token last-used state before HEAD: %v", err)
	}
	request := httptest.NewRequest(http.MethodHead, APIPrefix+"/alerts", nil)
	request.Header.Set("Authorization", "Bearer "+linkedToken)
	response := httptest.NewRecorder()
	handler.handleAlerts(response, swagger.AsHeadOnlyGET(request))
	var after int
	if err := db.ServerDB().QueryRow(t.Context(), `SELECT COUNT(*) FROM api_tokens WHERE token_prefix = ? AND last_used_at IS NOT NULL`, linkedToken[:12]).Scan(&after); err != nil {
		t.Fatalf("check token last-used state after HEAD: %v", err)
	}
	if before != after {
		t.Fatalf("HEAD changed linked-token last-used state from %d rows to %d", before, after)
	}
}
