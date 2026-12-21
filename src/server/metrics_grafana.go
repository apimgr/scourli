package server

import (
	"net/http"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/output"
)

// grafanaTarget is one Prometheus query inside a dashboard panel.
type grafanaTarget struct {
	Datasource   map[string]string `json:"datasource"`
	Expr         string            `json:"expr"`
	LegendFormat string            `json:"legendFormat,omitempty"`
	RefID        string            `json:"refId"`
}

// grafanaGridPos is a panel's position on the dashboard grid.
type grafanaGridPos struct {
	H int `json:"h"`
	W int `json:"w"`
	X int `json:"x"`
	Y int `json:"y"`
}

// grafanaPanel is a single dashboard panel.
type grafanaPanel struct {
	Datasource  map[string]string `json:"datasource"`
	Description string            `json:"description"`
	FieldConfig map[string]any    `json:"fieldConfig"`
	GridPos     grafanaGridPos    `json:"gridPos"`
	ID          int               `json:"id"`
	Options     map[string]any    `json:"options"`
	Targets     []grafanaTarget   `json:"targets"`
	Title       string            `json:"title"`
	Type        string            `json:"type"`
}

// grafanaQuery pairs a PromQL expression with its legend label.
type grafanaQuery struct {
	expr      string
	legendKey string
}

// grafanaPanelSpec describes a panel before grid placement and ID assignment.
type grafanaPanelSpec struct {
	titleKey       string
	descriptionKey string
	panelType      string
	unit           string
	min            *float64
	max            *float64
	queries        []grafanaQuery
}

// datasourceRef is the template-variable reference every panel and target uses,
// so the dashboard imports against any Prometheus datasource per AI.md PART 20.
var datasourceRef = map[string]string{"type": "prometheus", "uid": "${datasource}"}

// metricsGrafanaHandler serves GET /server/metrics/grafana - a complete,
// importable Grafana dashboard definition covering every metric category this
// specification requires (HTTP, database, cache, scheduler, system, business),
// with the datasource left as a template variable.
func (s *Server) metricsGrafanaHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		manager := s.getI18nManager()
		lang := manager.DetectLanguage(r)

		respondJSON(w, http.StatusOK, output.AllowFields(buildGrafanaDashboard(manager, lang),
			"annotations", "editable", "fiscalYearStartMonth", "graphTooltip", "links", "panels", "refresh",
			"schemaVersion", "tags", "templating", "time", "timepicker", "timezone", "title", "uid", "version", "weekStart",
		))
	})
}

// buildGrafanaDashboard assembles the dashboard JSON document.
func buildGrafanaDashboard(manager *i18n.Manager, lang string) map[string]any {
	return map[string]any{
		"annotations":          map[string]any{"list": []any{}},
		"editable":             true,
		"fiscalYearStartMonth": 0,
		"graphTooltip":         1,
		"links":                []any{},
		"panels":               buildGrafanaPanels(manager, lang),
		"refresh":              "30s",
		"schemaVersion":        42,
		"tags":                 []string{"search", "prometheus"},
		"templating": map[string]any{
			"list": []any{
				map[string]any{
					"current":     map[string]any{},
					"hide":        0,
					"includeAll":  false,
					"label":       manager.T(lang, "grafana_dashboard.datasource"),
					"multi":       false,
					"name":        "datasource",
					"options":     []any{},
					"query":       "prometheus",
					"queryValue":  "",
					"refresh":     1,
					"regex":       "",
					"skipUrlSync": false,
					"type":        "datasource",
				},
			},
		},
		"time":       map[string]any{"from": "now-6h", "to": "now"},
		"timepicker": map[string]any{},
		"timezone":   "browser",
		"title":      manager.T(lang, "grafana_dashboard.title"),
		"uid":        "search-metrics",
		"version":    1,
		"weekStart":  "",
	}
}

// buildGrafanaPanels lays the panel specs out on a two-column grid.
func buildGrafanaPanels(manager *i18n.Manager, lang string) []grafanaPanel {
	specs := grafanaPanelSpecs()
	panels := make([]grafanaPanel, 0, len(specs))

	for i, spec := range specs {
		targets := make([]grafanaTarget, 0, len(spec.queries))
		for j, q := range spec.queries {
			targets = append(targets, grafanaTarget{
				Datasource:   datasourceRef,
				Expr:         q.expr,
				LegendFormat: manager.T(lang, q.legendKey),
				RefID:        string(rune('A' + j)),
			})
		}

		custom := map[string]any{}
		if spec.panelType == "timeseries" {
			custom["fillOpacity"] = 10
			custom["lineWidth"] = 1
			custom["showPoints"] = "never"
		}

		defaults := map[string]any{
			"color":  map[string]any{"mode": "palette-classic"},
			"custom": custom,
			"unit":   spec.unit,
		}
		if spec.min != nil {
			defaults["min"] = *spec.min
		}
		if spec.max != nil {
			defaults["max"] = *spec.max
		}

		options := map[string]any{}
		switch spec.panelType {
		case "timeseries":
			options["legend"] = map[string]any{"displayMode": "list", "placement": "bottom", "showLegend": true}
			options["tooltip"] = map[string]any{"mode": "multi", "sort": "desc"}
		case "stat", "gauge":
			options["colorMode"] = "value"
			options["graphMode"] = "area"
			options["reduceOptions"] = map[string]any{"calcs": []string{"lastNotNull"}, "fields": "", "values": false}
		case "table":
			options["showHeader"] = true
		}

		panels = append(panels, grafanaPanel{
			Datasource:  datasourceRef,
			Description: manager.T(lang, spec.descriptionKey),
			FieldConfig: map[string]any{"defaults": defaults, "overrides": []any{}},
			GridPos:     grafanaGridPos{H: 8, W: 12, X: (i % 2) * 12, Y: (i / 2) * 8},
			ID:          i + 1,
			Options:     options,
			Targets:     targets,
			Title:       manager.T(lang, spec.titleKey),
			Type:        spec.panelType,
		})
	}

	return panels
}

// percentMin and percentMax bound the 0-100 percentage gauges.
var (
	percentMin = 0.0
	percentMax = 100.0
)

// grafanaPanelSpecs enumerates one panel per exported metric group, covering
// every category AI.md PART 20 requires.
func grafanaPanelSpecs() []grafanaPanelSpec {
	return []grafanaPanelSpec{
		// Application
		{
			titleKey:       "grafana_dashboard.panel_title.build_info",
			descriptionKey: "grafana_dashboard.panel_description.scourli_app_info_version_commit_build_date_and_go_version",
			panelType:      "table",
			queries:        []grafanaQuery{{expr: "scourli_app_info", legendKey: "grafana_dashboard.legend.version_commit"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.uptime",
			descriptionKey: "grafana_dashboard.panel_description.scourli_app_uptime_seconds_scourli_app_start_timestamp",
			panelType:      "stat",
			unit:           "s",
			queries: []grafanaQuery{
				{expr: "scourli_app_uptime_seconds", legendKey: "grafana_dashboard.legend.uptime"},
				{expr: "scourli_app_start_timestamp", legendKey: "grafana_dashboard.legend.started"},
			},
		},

		// HTTP
		{
			titleKey:       "grafana_dashboard.panel_title.request_rate",
			descriptionKey: "grafana_dashboard.panel_description.scourli_http_requests_total",
			panelType:      "timeseries",
			unit:           "reqps",
			queries:        []grafanaQuery{{expr: "sum(rate(scourli_http_requests_total[5m]))", legendKey: "grafana_dashboard.legend.requests"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.error_rate",
			descriptionKey: "grafana_dashboard.panel_description.5xx_share_of_scourli_http_requests_total",
			panelType:      "timeseries",
			unit:           "percentunit",
			queries: []grafanaQuery{
				{expr: `sum(rate(scourli_http_requests_total{status=~"5.."}[5m])) / sum(rate(scourli_http_requests_total[5m]))`, legendKey: "grafana_dashboard.legend.5xx"},
				{expr: `sum(rate(scourli_http_requests_total{status=~"4.."}[5m])) / sum(rate(scourli_http_requests_total[5m]))`, legendKey: "grafana_dashboard.legend.4xx"},
			},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.latency_p50_p95_p99",
			descriptionKey: "grafana_dashboard.panel_description.scourli_http_request_duration_seconds",
			panelType:      "timeseries",
			unit:           "s",
			queries: []grafanaQuery{
				{expr: "histogram_quantile(0.50, sum(rate(scourli_http_request_duration_seconds_bucket[5m])) by (le))", legendKey: "grafana_dashboard.legend.p50"},
				{expr: "histogram_quantile(0.95, sum(rate(scourli_http_request_duration_seconds_bucket[5m])) by (le))", legendKey: "grafana_dashboard.legend.p95"},
				{expr: "histogram_quantile(0.99, sum(rate(scourli_http_request_duration_seconds_bucket[5m])) by (le))", legendKey: "grafana_dashboard.legend.p99"},
			},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.active_requests",
			descriptionKey: "grafana_dashboard.panel_description.scourli_http_active_requests",
			panelType:      "stat",
			unit:           "short",
			queries:        []grafanaQuery{{expr: "scourli_http_active_requests", legendKey: "grafana_dashboard.legend.in_flight"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.request_response_size_p95",
			descriptionKey: "grafana_dashboard.panel_description.scourli_http_request_size_bytes_and_scourli_http_response_size_bytes",
			panelType:      "timeseries",
			unit:           "bytes",
			queries: []grafanaQuery{
				{expr: "histogram_quantile(0.95, sum(rate(scourli_http_request_size_bytes_bucket[5m])) by (le))", legendKey: "grafana_dashboard.legend.request_p95"},
				{expr: "histogram_quantile(0.95, sum(rate(scourli_http_response_size_bytes_bucket[5m])) by (le))", legendKey: "grafana_dashboard.legend.response_p95"},
			},
		},

		// Database
		{
			titleKey:       "grafana_dashboard.panel_title.database_connections",
			descriptionKey: "grafana_dashboard.panel_description.scourli_db_connections_open_and_scourli_db_connections_in_use",
			panelType:      "timeseries",
			unit:           "short",
			queries: []grafanaQuery{
				{expr: "scourli_db_connections_open", legendKey: "grafana_dashboard.legend.open"},
				{expr: "scourli_db_connections_in_use", legendKey: "grafana_dashboard.legend.in_use"},
			},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.database_query_rate",
			descriptionKey: "grafana_dashboard.panel_description.scourli_db_queries_total",
			panelType:      "timeseries",
			unit:           "ops",
			queries:        []grafanaQuery{{expr: "sum(rate(scourli_db_queries_total[5m])) by (operation)", legendKey: "grafana_dashboard.legend.operation"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.database_query_latency_p95",
			descriptionKey: "grafana_dashboard.panel_description.scourli_db_query_duration_seconds",
			panelType:      "timeseries",
			unit:           "s",
			queries:        []grafanaQuery{{expr: "histogram_quantile(0.95, sum(rate(scourli_db_query_duration_seconds_bucket[5m])) by (le, operation))", legendKey: "grafana_dashboard.legend.operation"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.database_errors",
			descriptionKey: "grafana_dashboard.panel_description.scourli_db_errors_total",
			panelType:      "timeseries",
			unit:           "ops",
			queries:        []grafanaQuery{{expr: "sum(rate(scourli_db_errors_total[5m])) by (error_type)", legendKey: "grafana_dashboard.legend.error_type"}},
		},

		// Cache
		{
			titleKey:       "grafana_dashboard.panel_title.cache_hit_rate",
			descriptionKey: "grafana_dashboard.panel_description.scourli_cache_hits_total_vs_scourli_cache_misses_total",
			panelType:      "timeseries",
			unit:           "percentunit",
			queries:        []grafanaQuery{{expr: "sum(rate(scourli_cache_hits_total[5m])) / (sum(rate(scourli_cache_hits_total[5m])) + sum(rate(scourli_cache_misses_total[5m])))", legendKey: "grafana_dashboard.legend.hit_rate"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.cache_size",
			descriptionKey: "grafana_dashboard.panel_description.scourli_cache_size_and_scourli_cache_bytes",
			panelType:      "timeseries",
			unit:           "short",
			queries: []grafanaQuery{
				{expr: "scourli_cache_size", legendKey: "grafana_dashboard.legend.cache_items"},
				{expr: "scourli_cache_bytes", legendKey: "grafana_dashboard.legend.cache_bytes"},
			},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.cache_evictions",
			descriptionKey: "grafana_dashboard.panel_description.scourli_cache_evictions_total",
			panelType:      "timeseries",
			unit:           "ops",
			queries:        []grafanaQuery{{expr: "sum(rate(scourli_cache_evictions_total[5m])) by (cache)", legendKey: "grafana_dashboard.legend.cache"}},
		},

		// Scheduler
		{
			titleKey:       "grafana_dashboard.panel_title.scheduler_task_executions",
			descriptionKey: "grafana_dashboard.panel_description.scourli_scheduler_tasks_total",
			panelType:      "timeseries",
			unit:           "ops",
			queries:        []grafanaQuery{{expr: "sum(rate(scourli_scheduler_tasks_total[1h])) by (task, status)", legendKey: "grafana_dashboard.legend.task_status"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.scheduler_task_duration_p95",
			descriptionKey: "grafana_dashboard.panel_description.scourli_scheduler_task_duration_seconds",
			panelType:      "timeseries",
			unit:           "s",
			queries:        []grafanaQuery{{expr: "histogram_quantile(0.95, sum(rate(scourli_scheduler_task_duration_seconds_bucket[1h])) by (le, task))", legendKey: "grafana_dashboard.legend.task"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.scheduler_tasks_running",
			descriptionKey: "grafana_dashboard.panel_description.scourli_scheduler_tasks_running",
			panelType:      "timeseries",
			unit:           "short",
			queries:        []grafanaQuery{{expr: "scourli_scheduler_tasks_running", legendKey: "grafana_dashboard.legend.task"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.scheduler_last_run",
			descriptionKey: "grafana_dashboard.panel_description.scourli_scheduler_last_run_timestamp",
			panelType:      "table",
			unit:           "dateTimeAsIso",
			queries:        []grafanaQuery{{expr: "scourli_scheduler_last_run_timestamp * 1000", legendKey: "grafana_dashboard.legend.task"}},
		},

		// Rate limiting
		{
			titleKey:       "grafana_dashboard.panel_title.rate_limiter",
			descriptionKey: "grafana_dashboard.panel_description.scourli_ratelimit_requests_total_and_scourli_ratelimit_blocked_total",
			panelType:      "timeseries",
			unit:           "reqps",
			queries: []grafanaQuery{
				{expr: "sum(rate(scourli_ratelimit_requests_total[5m])) by (limit, status)", legendKey: "grafana_dashboard.legend.limit_status"},
				{expr: "sum(rate(scourli_ratelimit_blocked_total[5m])) by (limit)", legendKey: "grafana_dashboard.legend.limit_blocked"},
			},
		},

		// Authentication
		{
			titleKey:       "grafana_dashboard.panel_title.authentication",
			descriptionKey: "grafana_dashboard.panel_description.scourli_auth_attempts_total_and_scourli_owner_tokens_active",
			panelType:      "timeseries",
			unit:           "short",
			queries: []grafanaQuery{
				{expr: "sum(rate(scourli_auth_attempts_total[5m])) by (method, status)", legendKey: "grafana_dashboard.legend.method_status"},
				{expr: "scourli_owner_tokens_active", legendKey: "grafana_dashboard.legend.active_owner_tokens_kind"},
			},
		},

		// System
		{
			titleKey:       "grafana_dashboard.panel_title.cpu_usage",
			descriptionKey: "grafana_dashboard.panel_description.scourli_system_cpu_usage_percent",
			panelType:      "gauge",
			unit:           "percent",
			min:            &percentMin,
			max:            &percentMax,
			queries:        []grafanaQuery{{expr: "scourli_system_cpu_usage_percent", legendKey: "grafana_dashboard.legend.cpu"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.memory_usage",
			descriptionKey: "grafana_dashboard.panel_description.scourli_system_memory_usage_percent",
			panelType:      "gauge",
			unit:           "percent",
			min:            &percentMin,
			max:            &percentMax,
			queries:        []grafanaQuery{{expr: "scourli_system_memory_usage_percent", legendKey: "grafana_dashboard.legend.memory"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.memory_used_total",
			descriptionKey: "grafana_dashboard.panel_description.scourli_system_memory_used_bytes_and_scourli_system_memory_total_bytes",
			panelType:      "timeseries",
			unit:           "bytes",
			queries: []grafanaQuery{
				{expr: "scourli_system_memory_used_bytes", legendKey: "grafana_dashboard.legend.used"},
				{expr: "scourli_system_memory_total_bytes", legendKey: "grafana_dashboard.legend.total"},
			},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.disk_usage",
			descriptionKey: "grafana_dashboard.panel_description.scourli_system_disk_usage_percent_scourli_system_disk_used_bytes_scourli_system_disk_total_bytes",
			panelType:      "timeseries",
			unit:           "bytes",
			queries: []grafanaQuery{
				{expr: "scourli_system_disk_used_bytes", legendKey: "grafana_dashboard.legend.path_used"},
				{expr: "scourli_system_disk_total_bytes", legendKey: "grafana_dashboard.legend.path_total"},
				{expr: "scourli_system_disk_usage_percent", legendKey: "grafana_dashboard.legend.path_percent"},
			},
		},

		// Go runtime
		{
			titleKey:       "grafana_dashboard.panel_title.goroutines",
			descriptionKey: "grafana_dashboard.panel_description.scourli_go_goroutines",
			panelType:      "timeseries",
			unit:           "short",
			queries:        []grafanaQuery{{expr: "scourli_go_goroutines", legendKey: "grafana_dashboard.legend.goroutines"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.go_memory",
			descriptionKey: "grafana_dashboard.panel_description.scourli_go_mem_alloc_bytes_and_scourli_go_mem_sys_bytes",
			panelType:      "timeseries",
			unit:           "bytes",
			queries: []grafanaQuery{
				{expr: "scourli_go_mem_alloc_bytes", legendKey: "grafana_dashboard.legend.alloc"},
				{expr: "scourli_go_mem_sys_bytes", legendKey: "grafana_dashboard.legend.sys"},
			},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.garbage_collection",
			descriptionKey: "grafana_dashboard.panel_description.scourli_go_gc_runs_total_and_scourli_go_gc_pause_total_seconds",
			panelType:      "timeseries",
			unit:           "short",
			queries: []grafanaQuery{
				{expr: "rate(scourli_go_gc_runs_total[5m])", legendKey: "grafana_dashboard.legend.gc_runs_s"},
				{expr: "rate(scourli_go_gc_pause_total_seconds[5m])", legendKey: "grafana_dashboard.legend.pause_s_s"},
			},
		},

		// Business (search domain)
		{
			titleKey:       "grafana_dashboard.panel_title.search_rate",
			descriptionKey: "grafana_dashboard.panel_description.scourli_searches_total",
			panelType:      "timeseries",
			unit:           "reqps",
			queries:        []grafanaQuery{{expr: "rate(scourli_searches_total[5m])", legendKey: "grafana_dashboard.legend.searches"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.search_duration_p95",
			descriptionKey: "grafana_dashboard.panel_description.scourli_search_duration_seconds",
			panelType:      "timeseries",
			unit:           "s",
			queries:        []grafanaQuery{{expr: "histogram_quantile(0.95, sum(rate(scourli_search_duration_seconds_bucket[5m])) by (le, category))", legendKey: "grafana_dashboard.legend.category"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.engine_requests",
			descriptionKey: "grafana_dashboard.panel_description.scourli_engine_requests_total",
			panelType:      "timeseries",
			unit:           "reqps",
			queries:        []grafanaQuery{{expr: "sum(rate(scourli_engine_requests_total[5m])) by (engine)", legendKey: "grafana_dashboard.legend.engine"}},
		},
		{
			titleKey:       "grafana_dashboard.panel_title.engine_errors",
			descriptionKey: "grafana_dashboard.panel_description.scourli_engine_errors_total",
			panelType:      "timeseries",
			unit:           "reqps",
			queries:        []grafanaQuery{{expr: "sum(rate(scourli_engine_errors_total[5m])) by (engine)", legendKey: "grafana_dashboard.legend.engine"}},
		},

		// Tor
		{
			titleKey:       "grafana_dashboard.panel_title.tor_hidden_service",
			descriptionKey: "grafana_dashboard.panel_description.scourli_tor_enabled_scourli_tor_running_scourli_tor_circuit_established_scourli_tor_requests_total",
			panelType:      "timeseries",
			unit:           "short",
			queries: []grafanaQuery{
				{expr: "scourli_tor_enabled", legendKey: "grafana_dashboard.legend.enabled"},
				{expr: "scourli_tor_running", legendKey: "grafana_dashboard.legend.running"},
				{expr: "scourli_tor_circuit_established", legendKey: "grafana_dashboard.legend.circuit"},
				{expr: "rate(scourli_tor_requests_total[5m])", legendKey: "grafana_dashboard.legend.requests_s"},
			},
		},
	}
}
