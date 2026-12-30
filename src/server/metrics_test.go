package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
	"github.com/apimgr/scourli/src/service"
	"github.com/go-chi/chi/v5"
)

func newTestMetrics(t *testing.T, cfg *config.ServerConfig) *Metrics {
	t.Helper()
	metrics := NewMetrics(cfg)
	t.Cleanup(metrics.StopMetricsCollection)
	return metrics
}

// TestMetricsHandlerServesOwnRegistry is the regression guard for the private
// registry in NewMetrics. Registering on the process-wide default made a
// second Server in one process panic on duplicate collector registration;
// scoping each Metrics to its own registry fixes that, but it would silently
// serve an empty /server/metrics if Handler() still gathered from the default
// gatherer. This asserts the served output actually contains this instance's
// collectors.
func TestMetricsHandlerServesOwnRegistry(t *testing.T) {
	m := newTestMetrics(t, config.DefaultServerConfig())
	m.RecordRequest(http.MethodGet, "/", http.StatusOK, 10*time.Millisecond, 100, 200)
	m.RecordSearch("web", 20*time.Millisecond)

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("metrics handler status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"scourli_http_requests_total",
		"scourli_searches_total",
		`scourli_owner_tokens_active{kind="primary"} 0`,
		`scourli_owner_tokens_active{kind="linked"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output is missing %q — the handler is not gathering from the instance registry", want)
		}
	}
}

func TestMetricsRequestMethodsHaveBoundedLabels(t *testing.T) {
	m := newTestMetrics(t, config.DefaultServerConfig())
	for _, method := range []string{http.MethodGet, http.MethodPost, "TRACE", "CONNECT", "CUSTOM-METHOD", ""} {
		m.RecordRequest(method, "/bounded-methods", http.StatusOK, time.Millisecond, 0, 0)
	}

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `scourli_http_requests_total{method="OTHER",path="/bounded-methods",status="200"} 4`) {
		t.Fatalf("nonstandard HTTP methods were not grouped under OTHER: %s", body)
	}
	if !strings.Contains(body, `scourli_http_request_size_bytes_count{method="GET",path="/bounded-methods"} 1`) {
		t.Errorf("zero-byte request body was omitted from the request-size histogram: %s", body)
	}
	for _, method := range []string{"TRACE", "CONNECT", "CUSTOM-METHOD"} {
		if strings.Contains(body, `method="`+method+`"`) {
			t.Errorf("metrics exposed nonstandard method label %q", method)
		}
	}
}

func TestSearchCacheAndEngineMetricsAreExposed(t *testing.T) {
	m := newTestMetrics(t, config.DefaultServerConfig())
	backend := cache.NewMemoryCache(1, time.Minute)
	t.Cleanup(func() {
		if err := backend.Close(); err != nil {
			t.Errorf("close test cache: %v", err)
		}
	})
	results := search.NewResultCache(backend, time.Minute)
	results.SetMetrics(m)
	results.GetCachedSearchResults("first-query-hash")
	results.StoreSearchResults("first-query-hash", &model.SearchResults{Query: "first"})
	results.StoreSearchResults("second-query-hash", &model.SearchResults{Query: "second"})
	m.SetCacheStatsProvider(func() (*cache.Stats, error) {
		return results.BackendStats(context.Background())
	})
	m.RecordEngineRequest("example_engine")
	m.RecordEngineError("example_engine")
	m.RecordSearch("web", 25*time.Millisecond)
	m.RecordEngineRequest("unbounded/value")

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`scourli_cache_misses_total{cache="search"} 1`,
		`scourli_cache_size{cache="search"} 1`,
		`scourli_cache_bytes{cache="search"}`,
		`scourli_cache_evictions_total{cache="search"}`,
		`scourli_engine_requests_total{engine="example_engine"} 1`,
		`scourli_engine_errors_total{engine="example_engine"} 1`,
		`scourli_search_duration_seconds_count{category="web"} 1`,
		`scourli_engine_requests_total{engine="other"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q", want)
		}
	}
}

func TestOptionalMetricsGroupsAreAbsentWhenDisabled(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Metrics.IncludeRuntime = false
	cfg.Server.Metrics.IncludeSystem = false
	m := newTestMetrics(t, cfg)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	for _, forbidden := range []string{
		"scourli_go_goroutines",
		"scourli_go_gc_runs_total",
		"scourli_system_cpu_usage_percent",
		"scourli_system_memory_used_bytes",
	} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Errorf("disabled optional metric group still exposed %q", forbidden)
		}
	}
}

func TestMetricsCollectorStopIsIdempotent(t *testing.T) {
	metrics := newTestMetrics(t, config.DefaultServerConfig())
	metrics.StopMetricsCollection()
	metrics.StopMetricsCollection()
}

func TestManagedDatabaseObserverExportsCRUDAndErrorMetrics(t *testing.T) {
	dbManager, err := database.NewDatabaseManager(&database.DatabaseConfig{Driver: "sqlite", DataDir: t.TempDir(), MaxOpen: 1, MaxIdle: 1, Lifetime: 60})
	if err != nil {
		t.Fatalf("open metric database: %v", err)
	}
	t.Cleanup(func() {
		if err := dbManager.Close(); err != nil {
			t.Errorf("close metric database manager: %v", err)
		}
	})
	metrics := newTestMetrics(t, config.DefaultServerConfig())
	db := dbManager.ServerDB()
	metrics.SetDatabaseStatsProvider(db.Stats)
	dbManager.SetQueryObserver(func(operation, table string, duration time.Duration, err error) {
		metrics.RecordDBQuery(operation, table, duration)
		if err != nil {
			metrics.RecordDBError(operation, databaseMetricErrorType(err))
		}
	})
	if _, err := db.Exec(context.Background(), `CREATE TABLE metric_probe (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create metric table: %v", err)
	}
	if _, err := db.Exec(context.Background(), `INSERT INTO metric_probe (id) VALUES (1)`); err != nil {
		t.Fatalf("insert metric row: %v", err)
	}
	var count int
	if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM metric_probe`).Scan(&count); err != nil {
		t.Fatalf("select metric row: %v", err)
	}
	if _, err := db.Query(context.Background(), `SELECT * FROM metric_missing_probe`); err == nil {
		t.Fatal("missing table query succeeded")
	}
	response := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	for _, sample := range []string{
		`scourli_db_queries_total{operation="insert",table="metric_probe"} 1`,
		`scourli_db_queries_total{operation="select",table="metric_probe"} 1`,
		`scourli_db_errors_total{error_type="other",operation="select"} 1`,
		"scourli_db_connections_open",
		"scourli_db_connections_in_use",
	} {
		if !strings.Contains(response.Body.String(), sample) {
			t.Errorf("database metrics output is missing %q:\n%s", sample, response.Body.String())
		}
	}
}

func TestServerOperatorAuthExportsBoundedAttemptMetrics(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Token = "operator-metric-test-token"
	metrics := newTestMetrics(t, cfg)
	s := &Server{config: cfg, metrics: metrics}
	handler := s.RequireOperator(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	for _, token := range []string{"wrong-secret-value", cfg.Server.Token} {
		request := httptest.NewRequest(http.MethodGet, "/operator", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		handler(httptest.NewRecorder(), request)
	}
	response := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	body := response.Body.String()
	for _, sample := range []string{
		`scourli_auth_attempts_total{method="operator_token",status="failure"} 1`,
		`scourli_auth_attempts_total{method="operator_token",status="success"} 1`,
	} {
		if !strings.Contains(body, sample) {
			t.Errorf("auth metrics output is missing %q", sample)
		}
	}
	if strings.Contains(body, "wrong-secret-value") {
		t.Fatal("auth metrics exposed bearer token material")
	}
}

func TestAuthenticatedPrometheusScrapeRefreshesTorGauges(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Tor.Enabled = true
	cfg.Server.Metrics.Auth.Tokens.Prometheus = "metrics-test-token"
	s := &Server{config: cfg, metrics: newTestMetrics(t, cfg)}
	router := chi.NewRouter()
	s.registerMetricsRoutes(router)

	// A denied request must not enter the scrape handler (and therefore must
	// not query Tor control or refresh any Tor gauges).
	s.metrics.SetTorState(true, true, true)
	unauthorized := httptest.NewRecorder()
	router.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized metrics response status = %d, want 401", unauthorized.Code)
	}
	unchanged := httptest.NewRecorder()
	s.metrics.Handler().ServeHTTP(unchanged, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	for _, want := range []string{
		"scourli_tor_enabled 1",
		"scourli_tor_running 1",
		"scourli_tor_circuit_established 1",
	} {
		if !strings.Contains(unchanged.Body.String(), want) {
			t.Errorf("unauthorized request changed Tor metrics; missing %q", want)
		}
	}

	request := httptest.NewRequest(http.MethodGet, "/server/metrics", nil)
	request.Header.Set("Authorization", "Bearer metrics-test-token")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("metrics response status = %d, want 200", response.Code)
	}
	for _, want := range []string{
		"# HELP scourli_tor_enabled 1 if a Tor binary was found",
		"scourli_tor_enabled 0",
		"scourli_tor_running 0",
		"scourli_tor_circuit_established 0",
	} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("metrics response is missing %q", want)
		}
	}

	torBinary := filepath.Join(t.TempDir(), "tor")
	if err := os.WriteFile(torBinary, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatalf("write fake Tor binary: %v", err)
	}
	cfg.Server.Tor.Binary = torBinary
	s.torService = service.NewTorService(cfg)
	s.setTorMetrics(map[string]any{"running": true, "circuit_established": true})
	response = httptest.NewRecorder()
	s.metrics.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	for _, want := range []string{
		"scourli_tor_enabled 1",
		"scourli_tor_running 1",
		"scourli_tor_circuit_established 1",
	} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("updated metrics response is missing %q", want)
		}
	}
}

func TestLokiMetricsStatusUsesPerServiceTokenAndAliases(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Metrics.Auth.Tokens.Loki = "loki-status-secret"
	logManager := logging.NewManager(t.TempDir())
	if err := logManager.ConfigureRemote(logging.RemoteOptions{Loki: logging.LokiRemoteOptions{
		Enabled: true, PushURL: "http://127.0.0.1:3100/loki/api/v1/push", Service: "scourli",
		BatchSize: 1, FlushInterval: time.Hour, QueueCapacity: 4,
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logManager.Close() })
	s := &Server{config: cfg, logManager: logManager}
	router := chi.NewRouter()
	s.registerMetricsRoutes(router)

	unauthorized := httptest.NewRecorder()
	router.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/server/metrics/loki", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated Loki status = %d, want 401", unauthorized.Code)
	}

	for _, path := range []string{
		"/server/metrics/loki",
		"/api/v1/server/metrics/loki",
		"/api/metrics/loki",
		"/metrics/loki",
	} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer loki-status-secret")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200: %s", path, response.Code, response.Body.String())
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
			t.Fatalf("decode %s response: %v", path, err)
		}
		if len(fields) != 5 {
			t.Errorf("GET %s returned %d fields, want exact five-field status: %s", path, len(fields), response.Body.String())
		}
		var status logging.LokiDeliveryStatus
		if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
			t.Fatalf("decode %s status: %v", path, err)
		}
		if !status.Enabled || status.State != "idle" || status.QueueDepth != 0 || status.LastSuccessAt != nil || status.LastFailureCode != nil {
			t.Errorf("GET %s Loki status = %#v", path, status)
		}
		if strings.Contains(response.Body.String(), "loki-status-secret") || strings.Contains(response.Body.String(), "127.0.0.1") {
			t.Errorf("GET %s exposed Loki credentials or destination: %s", path, response.Body.String())
		}
	}
}

func TestGrafanaDashboardUsesRequiredSchemaVersion(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatalf("load locale catalog: %v", err)
	}
	dashboard := buildGrafanaDashboard(manager, "en")
	if got, ok := dashboard["schemaVersion"].(int); !ok || got != 42 {
		t.Fatalf("Grafana schemaVersion = %v, want 42", dashboard["schemaVersion"])
	}
}

func TestGrafanaDashboardUsesRequestLanguage(t *testing.T) {
	manager := i18n.NewManager("en", []string{"en", "es"})
	manager.LoadFromMap("en", map[string]string{
		"grafana_dashboard.title":                  "Search Metrics",
		"grafana_dashboard.panel_title.build_info": "Build Info",
		"grafana_dashboard.panel_description.scourli_app_info_version_commit_build_date_and_go_version": "Build version, commit, date and Go version",
		"grafana_dashboard.legend.version_commit":                                                       "{{version}} {{commit}}",
	})
	manager.LoadFromMap("es", map[string]string{
		"grafana_dashboard.title":                  "Métricas de Search",
		"grafana_dashboard.panel_title.build_info": "Información de compilación",
		"grafana_dashboard.panel_description.scourli_app_info_version_commit_build_date_and_go_version": "Versión, commit, fecha y versión de Go",
		"grafana_dashboard.legend.version_commit":                                                       "{{version}} {{commit}}",
	})
	s := &Server{i18nManager: manager}
	request := httptest.NewRequest(http.MethodGet, "/server/metrics/grafana?lang=es", nil)
	response := httptest.NewRecorder()
	s.metricsGrafanaHandler().ServeHTTP(response, request)

	var dashboard struct {
		Title  string `json:"title"`
		Panels []struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			Targets     []struct {
				Legend string `json:"legendFormat"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &dashboard); err != nil {
		t.Fatalf("decode Grafana response: %v", err)
	}
	if dashboard.Title != "Métricas de Search" {
		t.Errorf("dashboard title = %q, want Spanish translation", dashboard.Title)
	}
	if len(dashboard.Panels) == 0 {
		t.Fatal("Grafana dashboard has no panels")
	}
	first := dashboard.Panels[0]
	if first.Title != "Información de compilación" {
		t.Errorf("first panel title = %q, want Spanish translation", first.Title)
	}
	if first.Description != "Versión, commit, fecha y versión de Go" {
		t.Errorf("first panel description = %q, want Spanish translation", first.Description)
	}
	if len(first.Targets) != 1 || first.Targets[0].Legend != "{{version}} {{commit}}" {
		t.Errorf("first panel legend = %#v, want preserved Grafana label variables", first.Targets)
	}
}

func TestGrafanaDashboardKeysExistInEveryLocale(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatalf("load locale catalog: %v", err)
	}
	keys := []string{"grafana_dashboard.title", "grafana_dashboard.datasource"}
	for _, panel := range grafanaPanelSpecs() {
		keys = append(keys, panel.titleKey, panel.descriptionKey)
		for _, query := range panel.queries {
			keys = append(keys, query.legendKey)
		}
	}
	for _, lang := range i18n.DefaultSupportedLanguages() {
		if lang != "en" {
			translatedHumanKeys := []string{
				"grafana_dashboard.title",
				"grafana_dashboard.datasource",
				"grafana_dashboard.legend.category",
				"grafana_dashboard.legend.circuit",
				"grafana_dashboard.legend.enabled",
				"grafana_dashboard.legend.engine",
				"grafana_dashboard.legend.requests_s",
				"grafana_dashboard.legend.running",
			}
			for _, key := range translatedHumanKeys {
				if manager.T(lang, key) == manager.T("en", key) {
					t.Errorf("locale %s is using the English fallback for Grafana text %q", lang, key)
				}
			}
		}
		for _, key := range keys {
			if value := manager.T(lang, key); value == key {
				t.Errorf("locale %s is missing Grafana translation %q", lang, key)
			}
		}
		if lang != "en" {
			for _, panel := range grafanaPanelSpecs() {
				if manager.T(lang, panel.titleKey) == manager.T("en", panel.titleKey) {
					t.Errorf("locale %s is using the English fallback for Grafana panel title %q", lang, panel.titleKey)
				}
			}
		}
	}
}

func TestDatabaseWriteWaitHistogramUsesConfiguredBuckets(t *testing.T) {
	m := newTestMetrics(t, config.DefaultServerConfig())
	recorder := httptest.NewRecorder()
	m.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))

	for _, bound := range []string{"0.001", "0.005", "0.01", "0.025", "0.05", "0.1", "0.25", "0.5", "1", "2.5", "5", "10"} {
		want := `scourli_db_write_wait_seconds_bucket{le="` + bound + `"}`
		if !strings.Contains(recorder.Body.String(), want) {
			t.Errorf("metrics output is missing required database write wait bucket %s", bound)
		}
	}
}

func TestMetricsRequestStatsPersistAndRefreshFromSharedDatabase(t *testing.T) {
	db, err := database.NewDB(&database.DatabaseConfig{Driver: "sqlite", DSN: ":memory:", MaxOpen: 1, MaxIdle: 1, Lifetime: 60})
	if err != nil {
		t.Fatalf("database.NewDB(): %v", err)
	}
	defer db.Close()
	table := db.RequestStatsTable()
	if _, err := db.Exec(context.Background(), `CREATE TABLE `+table+` (hour INTEGER PRIMARY KEY, request_count INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create request stats table: %v", err)
	}
	m := newTestMetrics(t, config.DefaultServerConfig())
	if err := m.SetRequestStatsDB(context.Background(), db); err != nil {
		t.Fatalf("SetRequestStatsDB(): %v", err)
	}
	now := time.Now().UTC().Truncate(time.Hour)
	m.recordRequestAt(http.MethodGet, "/search", http.StatusOK, time.Millisecond, 0, 0, now, true)
	if err := m.PersistRequestStats(context.Background()); err != nil {
		t.Fatalf("PersistRequestStats(): %v", err)
	}
	if got := m.GetTotalRequests(); got != 1 {
		t.Fatalf("persisted total = %d, want 1", got)
	}
	if got := m.GetRequestsLast24Hours(); got != 1 {
		t.Fatalf("persisted trailing count = %d, want 1", got)
	}

	// Simulate another process writing the shared hourly row. A scheduled
	// refresh with no local requests must still observe it.
	hour := now.Unix()
	if err := db.Write(context.Background(), func(tx database.Tx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO `+table+` (hour, request_count) VALUES (?, 2) ON CONFLICT(hour) DO UPDATE SET request_count = request_count + excluded.request_count`, hour)
		return err
	}); err != nil {
		t.Fatalf("simulate external writer update: %v", err)
	}
	if err := m.PersistRequestStats(context.Background()); err != nil {
		t.Fatalf("refresh shared request stats: %v", err)
	}
	if got := m.GetTotalRequests(); got != 3 {
		t.Fatalf("shared total = %d, want 3", got)
	}
	if got := m.GetRequestsLast24Hours(); got != 3 {
		t.Fatalf("shared trailing count = %d, want 3", got)
	}
}

func TestMetricsRequestStatsPersistReturnsCanceledContextWhenReaderUnavailable(t *testing.T) {
	db, err := database.NewDB(&database.DatabaseConfig{Driver: "sqlite", DSN: ":memory:", MaxOpen: 1, MaxIdle: 1, Lifetime: 60})
	if err != nil {
		t.Fatalf("database.NewDB(): %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(context.Background(), `CREATE TABLE `+db.RequestStatsTable()+` (hour INTEGER PRIMARY KEY, request_count INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create request stats table: %v", err)
	}
	m := newTestMetrics(t, config.DefaultServerConfig())
	if err := m.SetRequestStatsDB(context.Background(), db); err != nil {
		t.Fatalf("SetRequestStatsDB(): %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.PersistRequestStats(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("PersistRequestStats() error = %v, want context.Canceled", err)
	}
}

func TestHealthAndMetricsScrapesAreExcludedFromRequestTotals(t *testing.T) {
	for _, path := range []string{
		"/server/healthz",
		"/api/v1/server/healthz.txt",
		"/server/metrics",
		"/server/metrics/prometheus",
		"/server/metrics/grafana",
		version.APIPrefix + "/server/metrics/prometheus",
		"/api/metrics/grafana",
	} {
		if !isHealthOrMetricsPath(path) {
			t.Errorf("isHealthOrMetricsPath(%q) = false, want true", path)
		}
	}
	for _, path := range []string{"/search", "/server/metrics-extra", "/metrics-old"} {
		if isHealthOrMetricsPath(path) {
			t.Errorf("isHealthOrMetricsPath(%q) = true, want false", path)
		}
	}
}

func TestCPUUsageFromCounterDelta(t *testing.T) {
	tests := []struct {
		name                        string
		previousTotal, previousIdle uint64
		total, idle                 uint64
		want                        float64
		valid                       bool
	}{
		{name: "half busy", previousTotal: 100, previousIdle: 50, total: 200, idle: 100, want: 50, valid: true},
		{name: "all idle", previousTotal: 100, previousIdle: 50, total: 200, idle: 150, want: 0, valid: true},
		{name: "counter reset", previousTotal: 200, previousIdle: 50, total: 100, idle: 60, valid: false},
		{name: "invalid idle delta", previousTotal: 100, previousIdle: 10, total: 200, idle: 150, valid: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, valid := cpuUsageFromCounterDelta(test.previousTotal, test.previousIdle, test.total, test.idle)
			if valid != test.valid || got != test.want {
				t.Fatalf("cpuUsageFromCounterDelta() = (%v, %v), want (%v, %v)", got, valid, test.want, test.valid)
			}
		})
	}
}

// TestMetricsRegistryIsPerInstance pins the isolation the private registry
// exists for: two Metrics in one process must both register cleanly and must
// not see each other's series.
func TestMetricsRegistryIsPerInstance(t *testing.T) {
	a := newTestMetrics(t, config.DefaultServerConfig())
	b := newTestMetrics(t, config.DefaultServerConfig())

	a.RecordRequest(http.MethodGet, "/a", http.StatusOK, time.Millisecond, 1, 1)

	rec := httptest.NewRecorder()
	b.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))

	if strings.Contains(rec.Body.String(), `path="/a"`) {
		t.Error("instance b served instance a's series; the registries are shared")
	}
}

func TestMetricsRequestsLast24Hours(t *testing.T) {
	m := newTestMetrics(t, config.DefaultServerConfig())
	now := time.Now()
	m.recordRequestAt(http.MethodGet, "/old", http.StatusOK, time.Millisecond, 0, 0, now.Add(-25*time.Hour), true)
	m.recordRequestAt(http.MethodGet, "/recent", http.StatusOK, time.Millisecond, 0, 0, now.Add(-23*time.Hour), true)
	m.RecordRequest(http.MethodGet, "/current", http.StatusOK, time.Millisecond, 0, 0)

	if got := m.GetTotalRequests(); got != 3 {
		t.Fatalf("GetTotalRequests() = %d, want 3", got)
	}
	if got := m.GetRequestsLast24Hours(); got != 2 {
		t.Fatalf("GetRequestsLast24Hours() = %d, want 2", got)
	}
}

func TestMetricsMiddlewareCountsRequestsWithoutRecordingPathTokens(t *testing.T) {
	m := newTestMetrics(t, config.DefaultServerConfig())
	router := chi.NewRouter()
	router.Use(m.MetricsMiddleware)
	router.Get("/alerts/{token}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/alerts/secret-token-value", nil))

	if got := m.GetTotalRequests(); got != 1 {
		t.Fatalf("GetTotalRequests() = %d, want 1", got)
	}
	if got := m.GetRequestsLast24Hours(); got != 1 {
		t.Fatalf("GetRequestsLast24Hours() = %d, want 1", got)
	}
	if got := m.GetActiveConnections(); got != 0 {
		t.Fatalf("GetActiveConnections() = %d after request, want 0", got)
	}

	metrics := httptest.NewRecorder()
	m.Handler().ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	if strings.Contains(metrics.Body.String(), "secret-token-value") {
		t.Fatal("metrics exposed a path token as a label")
	}
	if !strings.Contains(metrics.Body.String(), `path="/alerts/{token}"`) {
		t.Fatal("metrics did not use the router's low-cardinality route pattern")
	}
}

func TestMetricsRequestSizeSkipsUnknownAndRecordsEmptyBodies(t *testing.T) {
	metrics := newTestMetrics(t, config.DefaultServerConfig())
	metrics.RecordRequest(http.MethodPost, "/api/v1/items", http.StatusOK, time.Millisecond, -1, 0)
	metrics.RecordRequest(http.MethodPost, "/api/v1/items", http.StatusOK, time.Millisecond, 0, 0)

	response := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/metrics", nil))
	if !strings.Contains(response.Body.String(), `scourli_http_request_size_bytes_count{method="POST",path="/api/v1/items"} 1`) {
		t.Fatalf("request size histogram did not record exactly the known empty body:\n%s", response.Body.String())
	}
}

func TestMetricsMiddlewareExcludesHealthAndScrapeFromPersistedCounts(t *testing.T) {
	m := newTestMetrics(t, config.DefaultServerConfig())
	router := chi.NewRouter()
	router.Use(m.MetricsMiddleware)
	router.Get("/server/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	router.Get("/server/metrics", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	router.Get("/static/app.css", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, path := range []string{"/server/healthz", "/server/metrics", "/static/app.css"} {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	if got := m.GetTotalRequests(); got != 1 {
		t.Fatalf("GetTotalRequests() = %d, want only the static request counted", got)
	}
}
