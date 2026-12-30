package server

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/owner"
)

type requestStatsStore interface {
	Read(context.Context) database.Reader
	Write(context.Context, func(database.Tx) error) error
	RequestStatsTable() string
}

// Metrics collects server metrics using Prometheus client library.
// Per AI.md PART 20: MUST use github.com/prometheus/client_golang.
type Metrics struct {
	config    *config.ServerConfig
	startTime time.Time

	// registry is this instance's private collector registry. Handler gathers
	// from it, so the served output covers exactly the collectors below.
	registry       *prometheus.Registry
	ownerManager   *owner.Manager
	ownerManagerMu sync.RWMutex
	dbStatsMu      sync.RWMutex
	dbStats        func() sql.DBStats

	// Request health statistics are cached in memory and persisted in hourly
	// batches; health reads never query the database.
	requestStatsMu    sync.RWMutex
	requestStatsDB    requestStatsStore
	persistedRequests int64
	pendingRequests   int64
	persistedHours    map[int64]int64
	pendingHours      map[int64]int64
	requestStatsFlush sync.Mutex
	activeConnections atomic.Int64
	collectorStop     chan struct{}
	collectorStopOnce sync.Once
	collectorWG       sync.WaitGroup

	// HTTP metrics
	httpRequestsTotal   *prometheus.CounterVec
	httpRequestDuration *prometheus.HistogramVec
	httpRequestSize     *prometheus.HistogramVec
	httpResponseSize    *prometheus.HistogramVec
	httpActiveRequests  prometheus.Gauge

	// Database metrics
	dbQueriesTotal     *prometheus.CounterVec
	dbQueryDuration    *prometheus.HistogramVec
	dbConnectionsOpen  prometheus.Gauge
	dbConnectionsInUse prometheus.Gauge
	dbErrors           *prometheus.CounterVec
	dbBusyTotal        prometheus.Counter
	dbWriteWait        prometheus.Histogram

	// Cache metrics
	cacheHits          *prometheus.CounterVec
	cacheMisses        *prometheus.CounterVec
	cacheEvictions     *prometheus.CounterVec
	cacheSize          *prometheus.GaugeVec
	cacheBytes         *prometheus.GaugeVec
	cacheStatsMu       sync.RWMutex
	cacheStats         func() (*cache.Stats, error)
	cacheEvictMu       sync.Mutex
	lastCacheEvictions int64

	// Scheduler metrics
	schedulerTasksTotal   *prometheus.CounterVec
	schedulerTaskDuration *prometheus.HistogramVec
	schedulerTasksRunning *prometheus.GaugeVec
	schedulerLastRun      *prometheus.GaugeVec

	// Authentication metrics
	authAttempts *prometheus.CounterVec

	// Rate limiting metrics
	ratelimitRequestsTotal *prometheus.CounterVec
	ratelimitBlockedTotal  *prometheus.CounterVec
	contactBlocked         *prometheus.CounterVec

	// Business metrics (search domain)
	searchesTotal  prometheus.Counter
	searchDuration *prometheus.HistogramVec
	engineRequests *prometheus.CounterVec
	engineErrors   *prometheus.CounterVec

	// Application info metrics
	appInfo           *prometheus.GaugeVec
	appUptimeSeconds  prometheus.Gauge
	appStartTimestamp prometheus.Gauge

	// Go runtime metrics
	goGoroutines   prometheus.Gauge
	goMemAlloc     prometheus.Gauge
	goMemSys       prometheus.Gauge
	goGCRuns       prometheus.Counter
	goGCPauseTotal prometheus.Counter

	// System metrics
	systemCPUUsage  prometheus.Gauge
	systemMemUsage  prometheus.Gauge
	systemMemUsed   prometheus.Gauge
	systemMemTotal  prometheus.Gauge
	systemDiskUsage *prometheus.GaugeVec
	systemDiskUsed  *prometheus.GaugeVec
	systemDiskTotal *prometheus.GaugeVec

	// dataDir is the path reported by the system_disk_* metrics' "path" label
	dataDir string

	// Tor metrics
	torEnabled            prometheus.Gauge
	torRunning            prometheus.Gauge
	torCircuitEstablished prometheus.Gauge
	torRequestsTotal      prometheus.Counter
	ownerTokensActive     *prometheus.GaugeVec

	// Runtime GC deltas, only touched by the collector goroutine
	lastGC    uint32
	lastPause uint64

	// torBackendPort is the loopback port the Tor hidden service forwards to;
	// 0 when Tor is not running. Set via SetTorBackendPort.
	torBackendPort atomic.Int64
}

// NewMetrics creates a new Prometheus metrics collector
// Per AI.md PART 20: Use github.com/prometheus/client_golang with promauto
func NewMetrics(cfg *config.ServerConfig) *Metrics {
	// Each Metrics owns a private registry rather than registering on the
	// process-wide default. Registering globally makes a second Server in the
	// same process panic on duplicate collector registration, which is only
	// ever correct because a deployed service runs exactly one. A private
	// registry keeps the /server/metrics output identical (Handler gathers
	// from this same registry) while letting tests and tools host more than
	// one instance at a time.
	reg := prometheus.NewRegistry()
	if err := reg.Register(remoteDroppedCollector{}); err != nil {
		panic(err)
	}

	// Duration and size buckets come from server.yml (server.metrics.
	// duration_buckets / size_buckets) per AI.md PART 20 "Configuration",
	// falling back to the spec defaults when unset or empty.
	durationBuckets := cfg.Server.Metrics.DurationBuckets
	if len(durationBuckets) == 0 {
		durationBuckets = []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
	}

	// Size buckets per AI.md PART 20
	sizeBuckets := cfg.Server.Metrics.SizeBuckets
	if len(sizeBuckets) == 0 {
		sizeBuckets = []float64{100, 1000, 10000, 100000, 1000000, 10000000}
	}

	// Query duration buckets
	queryBuckets := []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1}

	// Task duration buckets
	taskBuckets := []float64{0.1, 0.5, 1, 5, 10, 30, 60, 300, 600}

	m := &Metrics{
		config:            cfg,
		startTime:         time.Now(),
		registry:          reg,
		collectorStop:     make(chan struct{}),
		persistedHours:    make(map[int64]int64),
		pendingHours:      make(map[int64]int64),
		ownerTokensActive: promauto.With(reg).NewGaugeVec(prometheus.GaugeOpts{Name: "scourli_owner_tokens_active", Help: "Active owner tokens (not revoked or expired)"}, []string{"kind"}),

		// HTTP metrics per AI.md PART 20
		httpRequestsTotal: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_http_requests_total",
				Help: "Total number of HTTP requests",
			},
			[]string{"method", "path", "status"},
		),
		httpRequestDuration: promauto.With(reg).NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "scourli_http_request_duration_seconds",
				Help:    "HTTP request duration in seconds",
				Buckets: durationBuckets,
			},
			[]string{"method", "path"},
		),
		httpRequestSize: promauto.With(reg).NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "scourli_http_request_size_bytes",
				Help:    "HTTP request size in bytes",
				Buckets: sizeBuckets,
			},
			[]string{"method", "path"},
		),
		httpResponseSize: promauto.With(reg).NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "scourli_http_response_size_bytes",
				Help:    "HTTP response size in bytes",
				Buckets: sizeBuckets,
			},
			[]string{"method", "path"},
		),
		httpActiveRequests: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_http_active_requests",
				Help: "Number of active HTTP requests",
			},
		),

		// Database metrics per AI.md PART 20
		dbQueriesTotal: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_db_queries_total",
				Help: "Total number of database queries",
			},
			[]string{"operation", "table"},
		),
		dbQueryDuration: promauto.With(reg).NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "scourli_db_query_duration_seconds",
				Help:    "Database query duration in seconds",
				Buckets: queryBuckets,
			},
			[]string{"operation", "table"},
		),
		dbConnectionsOpen: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_db_connections_open",
				Help: "Number of open database connections",
			},
		),
		dbConnectionsInUse: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_db_connections_in_use",
				Help: "Number of database connections in use",
			},
		),
		dbErrors: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_db_errors_total",
				Help: "Total number of database errors",
			},
			[]string{"operation", "error_type"},
		),
		dbBusyTotal: promauto.With(reg).NewCounter(
			prometheus.CounterOpts{
				Name: "scourli_db_busy_total",
				Help: "Database writes delayed by SQLite contention",
			},
		),
		dbWriteWait: promauto.With(reg).NewHistogram(
			prometheus.HistogramOpts{
				Name:    "scourli_db_write_wait_seconds",
				Help:    "Time spent waiting to begin SQLite write transactions",
				Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
			},
		),

		// Cache metrics per AI.md PART 20
		cacheHits: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_cache_hits_total",
				Help: "Total number of cache hits",
			},
			[]string{"cache"},
		),
		cacheMisses: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_cache_misses_total",
				Help: "Total number of cache misses",
			},
			[]string{"cache"},
		),
		cacheEvictions: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_cache_evictions_total",
				Help: "Total number of cache evictions",
			},
			[]string{"cache"},
		),
		cacheSize: promauto.With(reg).NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "scourli_cache_size",
				Help: "Current cache size (items)",
			},
			[]string{"cache"},
		),
		cacheBytes: promauto.With(reg).NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "scourli_cache_bytes",
				Help: "Current cache size (bytes)",
			},
			[]string{"cache"},
		),

		// Scheduler metrics per AI.md PART 20
		schedulerTasksTotal: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_scheduler_tasks_total",
				Help: "Total number of scheduled tasks executed",
			},
			[]string{"task", "status"},
		),
		schedulerTaskDuration: promauto.With(reg).NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "scourli_scheduler_task_duration_seconds",
				Help:    "Scheduled task duration in seconds",
				Buckets: taskBuckets,
			},
			[]string{"task"},
		),
		schedulerTasksRunning: promauto.With(reg).NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "scourli_scheduler_tasks_running",
				Help: "Number of currently running scheduled tasks",
			},
			[]string{"task"},
		),
		schedulerLastRun: promauto.With(reg).NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "scourli_scheduler_last_run_timestamp",
				Help: "Timestamp of last task run",
			},
			[]string{"task"},
		),

		// Authentication metrics per AI.md PART 20
		authAttempts: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_auth_attempts_total",
				Help: "Total authentication attempts",
			},
			[]string{"method", "status"},
		),
		// Rate limiting metrics per AI.md PART 20
		ratelimitRequestsTotal: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_ratelimit_requests_total",
				Help: "Total rate-limited requests",
			},
			[]string{"limit", "status"},
		),
		ratelimitBlockedTotal: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_ratelimit_blocked_total",
				Help: "Requests blocked by rate limiter",
			},
			[]string{"limit"},
		),
		contactBlocked: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_contact_blocked_total",
				Help: "Contact submissions blocked by antispam reason",
			},
			[]string{"reason"},
		),

		// Search metrics
		searchesTotal: promauto.With(reg).NewCounter(
			prometheus.CounterOpts{
				Name: "scourli_searches_total",
				Help: "Total number of search queries",
			},
		),
		searchDuration: promauto.With(reg).NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "scourli_search_duration_seconds",
				Help:    "Search query duration in seconds",
				Buckets: durationBuckets,
			},
			[]string{"category"},
		),
		engineRequests: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_engine_requests_total",
				Help: "Total requests per search engine",
			},
			[]string{"engine"},
		),
		engineErrors: promauto.With(reg).NewCounterVec(
			prometheus.CounterOpts{
				Name: "scourli_engine_errors_total",
				Help: "Total errors per search engine",
			},
			[]string{"engine"},
		),

		// Application info metrics per AI.md PART 20
		appInfo: promauto.With(reg).NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "scourli_app_info",
				Help: "Application information",
			},
			[]string{"version", "commit", "build_date", "go_version"},
		),
		appUptimeSeconds: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_app_uptime_seconds",
				Help: "Application uptime in seconds",
			},
		),
		appStartTimestamp: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_app_start_timestamp",
				Help: "Application start timestamp",
			},
		),

		// Go runtime metrics per AI.md PART 20
		goGoroutines: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_go_goroutines",
				Help: "Number of goroutines",
			},
		),
		goMemAlloc: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_go_mem_alloc_bytes",
				Help: "Bytes allocated and in use",
			},
		),
		goMemSys: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_go_mem_sys_bytes",
				Help: "Bytes obtained from system",
			},
		),
		goGCRuns: promauto.With(reg).NewCounter(
			prometheus.CounterOpts{
				Name: "scourli_go_gc_runs_total",
				Help: "Total number of GC runs",
			},
		),
		goGCPauseTotal: promauto.With(reg).NewCounter(
			prometheus.CounterOpts{
				Name: "scourli_go_gc_pause_total_seconds",
				Help: "Total GC pause time in seconds",
			},
		),

		// System metrics per AI.md PART 20
		systemCPUUsage: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_system_cpu_usage_percent",
				Help: "Current CPU usage percentage",
			},
		),
		systemMemUsage: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_system_memory_usage_percent",
				Help: "Current memory usage percentage",
			},
		),
		systemMemUsed: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_system_memory_used_bytes",
				Help: "Memory used in bytes",
			},
		),
		systemMemTotal: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_system_memory_total_bytes",
				Help: "Total memory in bytes",
			},
		),
		systemDiskUsage: promauto.With(reg).NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "scourli_system_disk_usage_percent",
				Help: "Disk usage percentage",
			},
			[]string{"path"},
		),
		systemDiskUsed: promauto.With(reg).NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "scourli_system_disk_used_bytes",
				Help: "Disk used in bytes",
			},
			[]string{"path"},
		),
		systemDiskTotal: promauto.With(reg).NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "scourli_system_disk_total_bytes",
				Help: "Total disk in bytes",
			},
			[]string{"path"},
		),

		// Tor metrics per AI.md PART 20 / PART 31
		torEnabled: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_tor_enabled",
				Help: "1 if a Tor binary was found",
			},
		),
		torRunning: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_tor_running",
				Help: "1 if Tor process is running",
			},
		),
		torCircuitEstablished: promauto.With(reg).NewGauge(
			prometheus.GaugeOpts{
				Name: "scourli_tor_circuit_established",
				Help: "1 if a Tor circuit is established",
			},
		),
		torRequestsTotal: promauto.With(reg).NewCounter(
			prometheus.CounterOpts{
				Name: "scourli_tor_requests_total",
				Help: "Total requests received via the Tor hidden service",
			},
		),
	}
	if !cfg.Server.Metrics.IncludeRuntime {
		reg.Unregister(m.goGoroutines)
		reg.Unregister(m.goMemAlloc)
		reg.Unregister(m.goMemSys)
		reg.Unregister(m.goGCRuns)
		reg.Unregister(m.goGCPauseTotal)
		m.goGoroutines = nil
		m.goMemAlloc = nil
		m.goMemSys = nil
		m.goGCRuns = nil
		m.goGCPauseTotal = nil
	}
	if !cfg.Server.Metrics.IncludeSystem {
		reg.Unregister(m.systemCPUUsage)
		reg.Unregister(m.systemMemUsage)
		reg.Unregister(m.systemMemUsed)
		reg.Unregister(m.systemMemTotal)
		reg.Unregister(m.systemDiskUsage)
		reg.Unregister(m.systemDiskUsed)
		reg.Unregister(m.systemDiskTotal)
		m.systemCPUUsage = nil
		m.systemMemUsage = nil
		m.systemMemUsed = nil
		m.systemMemTotal = nil
		m.systemDiskUsage = nil
		m.systemDiskUsed = nil
		m.systemDiskTotal = nil
	}

	m.dataDir = config.GetDataDir()

	// Application info is constant for the process lifetime, so it is set once here.
	info := version.GetVersionInfo()
	m.appInfo.WithLabelValues(info.Version, info.Commit, info.BuildDate, info.GoVersion).Set(1)
	m.appStartTimestamp.Set(float64(m.startTime.Unix()))
	m.ownerTokensActive.WithLabelValues("primary").Set(0)
	m.ownerTokensActive.WithLabelValues("linked").Set(0)

	// Collect once immediately so the first scrape is never all-zero.
	m.collectSystemMetrics()

	// Start background goroutine to update system metrics
	m.collectorWG.Add(1)
	go m.updateSystemMetrics()

	return m
}

type remoteDroppedCollector struct{}

func (remoteDroppedCollector) Describe(channel chan<- *prometheus.Desc) {
	channel <- prometheus.NewDesc("scourli_remote_log_dropped_events_total", "Remote log events dropped before delivery", []string{"sink"}, nil)
}

func (remoteDroppedCollector) Collect(channel chan<- prometheus.Metric) {
	description := prometheus.NewDesc("scourli_remote_log_dropped_events_total", "Remote log events dropped before delivery", []string{"sink"}, nil)
	channel <- prometheus.MustNewConstMetric(description, prometheus.CounterValue, float64(logging.RemoteDroppedEvents("loki")), "loki")
	channel <- prometheus.MustNewConstMetric(description, prometheus.CounterValue, float64(logging.RemoteDroppedEvents("syslog")), "syslog")
}

// SetTorBackendPort records the loopback port the Tor hidden service forwards
// to, so the metrics middleware can attribute requests to the onion service.
// Pass 0 when Tor is not running.
func (m *Metrics) SetTorBackendPort(port int) {
	m.torBackendPort.Store(int64(port))
}

// SetDatabaseStatsProvider supplies pool statistics for the required database gauges.
func (m *Metrics) SetDatabaseStatsProvider(provider func() sql.DBStats) {
	m.dbStatsMu.Lock()
	m.dbStats = provider
	m.dbStatsMu.Unlock()
	m.refreshDatabaseStats()
}

// SetCacheStatsProvider supplies cache size and eviction statistics for the
// configured cache backend. It is sampled by the existing metrics collector.
func (m *Metrics) SetCacheStatsProvider(provider func() (*cache.Stats, error)) {
	m.cacheStatsMu.Lock()
	m.cacheStats = provider
	m.cacheStatsMu.Unlock()
	m.refreshCacheStats()
}

func (m *Metrics) refreshCacheStats() {
	m.cacheStatsMu.RLock()
	provider := m.cacheStats
	m.cacheStatsMu.RUnlock()
	if provider == nil {
		return
	}
	stats, err := provider()
	if err != nil || stats == nil {
		return
	}
	m.SetCacheStats("search", int(stats.Keys), stats.MemoryUsed)
	m.cacheEvictMu.Lock()
	if stats.Evictions > m.lastCacheEvictions {
		m.cacheEvictions.WithLabelValues("search").Add(float64(stats.Evictions - m.lastCacheEvictions))
	}
	m.lastCacheEvictions = stats.Evictions
	m.cacheEvictMu.Unlock()
}

func (m *Metrics) refreshDatabaseStats() {
	m.dbStatsMu.RLock()
	provider := m.dbStats
	m.dbStatsMu.RUnlock()
	if provider == nil {
		return
	}
	stats := provider()
	m.SetDBConnections(stats.OpenConnections, stats.InUse)
}

// Stop ends the periodic metrics collector and waits for it to exit.
func (m *Metrics) StopMetricsCollection() {
	if m == nil || m.collectorStop == nil {
		return
	}
	m.collectorStopOnce.Do(func() { close(m.collectorStop) })
	m.collectorWG.Wait()
}

// SetTorState updates the Tor state gauges per AI.md PART 20 "Tor Metrics".
func (m *Metrics) SetTorState(enabled, running, circuitEstablished bool) {
	m.torEnabled.Set(boolGauge(enabled))
	m.torRunning.Set(boolGauge(running))
	m.torCircuitEstablished.Set(boolGauge(circuitEstablished))
}

// boolGauge maps a boolean to the Prometheus 1/0 gauge convention.
func boolGauge(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// updateSystemMetrics periodically updates system metrics
func (m *Metrics) updateSystemMetrics() {
	defer m.collectorWG.Done()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			m.collectSystemMetrics()
		case <-m.collectorStop:
			return
		}
	}
}

// collectSystemMetrics collects current system, runtime and uptime metrics.
// Runtime and system groups are gated on server.metrics.include_runtime and
// server.metrics.include_system per AI.md PART 20.
func (m *Metrics) collectSystemMetrics() {
	m.refreshDatabaseStats()
	m.refreshCacheStats()
	// Uptime is part of the always-required application metric group
	m.appUptimeSeconds.Set(time.Since(m.startTime).Seconds())

	// Go runtime metrics (if enabled)
	if m.config.Server.Metrics.IncludeRuntime {
		var memStats runtime.MemStats
		runtime.ReadMemStats(&memStats)

		m.goGoroutines.Set(float64(runtime.NumGoroutine()))
		m.goMemAlloc.Set(float64(memStats.Alloc))
		m.goMemSys.Set(float64(memStats.Sys))

		// Counters only ever move forward, so feed them the delta since last collection
		if memStats.NumGC > m.lastGC {
			m.goGCRuns.Add(float64(memStats.NumGC - m.lastGC))
			m.lastGC = memStats.NumGC
		}
		if memStats.PauseTotalNs > m.lastPause {
			m.goGCPauseTotal.Add(float64(memStats.PauseTotalNs-m.lastPause) / 1e9)
			m.lastPause = memStats.PauseTotalNs
		}
	}

	// System metrics (if enabled)
	if m.config.Server.Metrics.IncludeSystem {
		m.systemCPUUsage.Set(getCPUUsage())

		memUsed, memTotal := getMemoryUsage()
		m.systemMemUsed.Set(float64(memUsed))
		m.systemMemTotal.Set(float64(memTotal))
		if memTotal > 0 {
			m.systemMemUsage.Set(float64(memUsed) / float64(memTotal) * 100)
		}

		diskUsed, diskTotal := getDiskUsage(m.dataDir)
		m.systemDiskUsed.WithLabelValues(m.dataDir).Set(float64(diskUsed))
		m.systemDiskTotal.WithLabelValues(m.dataDir).Set(float64(diskTotal))
		if diskTotal > 0 {
			m.systemDiskUsage.WithLabelValues(m.dataDir).Set(float64(diskUsed) / float64(diskTotal) * 100)
		}
	}
}

// RecordRequest records an HTTP request
// Per AI.md PART 13: Also increments atomic counter for health endpoint stats
func (m *Metrics) RecordRequest(method, path string, statusCode int, duration time.Duration, reqSize, respSize int64) {
	m.recordRequestAt(method, path, statusCode, duration, reqSize, respSize, time.Now(), true)
}

func (m *Metrics) recordRequestAt(method, path string, statusCode int, duration time.Duration, reqSize, respSize int64, at time.Time, countHealthStat bool) {
	if countHealthStat {
		hour := at.UTC().Truncate(time.Hour).Unix()
		m.requestStatsMu.Lock()
		m.pendingRequests++
		m.pendingHours[hour]++
		m.requestStatsMu.Unlock()
	}

	method = metricMethodLabel(method)
	status := strconv.Itoa(statusCode)
	m.httpRequestsTotal.WithLabelValues(method, path, status).Inc()
	m.httpRequestDuration.WithLabelValues(method, path).Observe(duration.Seconds())
	if reqSize >= 0 {
		m.httpRequestSize.WithLabelValues(method, path).Observe(float64(reqSize))
	}
	m.httpResponseSize.WithLabelValues(method, path).Observe(float64(respSize))
}

func metricMethodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete,
		http.MethodPatch, http.MethodOptions, http.MethodHead:
		return method
	default:
		return "OTHER"
	}
}

// RecordSearch records a search operation
func (m *Metrics) RecordSearch(category string, duration time.Duration) {
	m.searchesTotal.Inc()
	m.searchDuration.WithLabelValues(category).Observe(duration.Seconds())
}

// RecordEngineRequest records a request to a search engine
func (m *Metrics) RecordEngineRequest(engine string) {
	m.engineRequests.WithLabelValues(boundedEngineLabel(engine)).Inc()
}

// RecordEngineError records an error from a search engine
func (m *Metrics) RecordEngineError(engine string) {
	m.engineErrors.WithLabelValues(boundedEngineLabel(engine)).Inc()
}

func boundedEngineLabel(engine string) string {
	engine = strings.ToLower(strings.TrimSpace(engine))
	if len(engine) == 0 || len(engine) > 64 {
		return "other"
	}
	var label strings.Builder
	label.Grow(len(engine))
	for _, r := range engine {
		if r == '-' {
			label.WriteByte('_')
			continue
		}
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return "other"
		}
		label.WriteRune(r)
	}
	return label.String()
}

// RecordDBQuery records a database query
func (m *Metrics) RecordDBQuery(operation, table string, duration time.Duration) {
	m.dbQueriesTotal.WithLabelValues(operation, table).Inc()
	m.dbQueryDuration.WithLabelValues(operation, table).Observe(duration.Seconds())
}

// RecordDBError records a database error
func (m *Metrics) RecordDBError(operation, errorType string) {
	m.dbErrors.WithLabelValues(operation, errorType).Inc()
}

func databaseMetricErrorType(err error) string {
	if err == nil {
		return "other"
	}
	message := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(message, "timeout"):
		return "timeout"
	case strings.Contains(message, "constraint"):
		return "constraint"
	case strings.Contains(message, "duplicate") || strings.Contains(message, "unique"):
		return "duplicate"
	case strings.Contains(message, "connection"), errors.Is(err, sql.ErrConnDone):
		return "connection"
	default:
		return "other"
	}
}

// RecordDBBusy observes writes delayed more than one second by SQLite.
func (m *Metrics) RecordDBBusy(wait time.Duration, _ string) {
	m.dbBusyTotal.Inc()
	m.dbWriteWait.Observe(wait.Seconds())
}

// RecordCacheHit records a cache hit
func (m *Metrics) RecordCacheHit(cache string) {
	m.cacheHits.WithLabelValues(cache).Inc()
}

// RecordCacheMiss records a cache miss
func (m *Metrics) RecordCacheMiss(cache string) {
	m.cacheMisses.WithLabelValues(cache).Inc()
}

// RecordSchedulerTaskStart records an active scheduler task execution.
func (m *Metrics) RecordSchedulerTaskStart(task string) {
	m.schedulerTasksRunning.WithLabelValues(task).Inc()
}

// RecordSchedulerTask records the end of a scheduler task execution.
func (m *Metrics) RecordSchedulerTask(task, status string, duration time.Duration) {
	m.schedulerTasksRunning.WithLabelValues(task).Dec()
	m.schedulerTasksTotal.WithLabelValues(task, status).Inc()
	m.schedulerTaskDuration.WithLabelValues(task).Observe(duration.Seconds())
	m.schedulerLastRun.WithLabelValues(task).SetToCurrentTime()
}

// RecordAuthAttempt records an authentication attempt
func (m *Metrics) RecordAuthAttempt(method, status string) {
	m.authAttempts.WithLabelValues(method, status).Inc()
}

// RecordRateLimit records a rate limiter decision. limit must be one of
// "global", "per_ip", "per_user", "per_endpoint" (never a raw client IP -
// see AI.md PART 20 "Rate Limiting Metrics" cardinality note). status is
// "allowed" or "limited".
func (m *Metrics) RecordRateLimit(limit, status string) {
	m.ratelimitRequestsTotal.WithLabelValues(limit, status).Inc()
	if status == "limited" {
		m.ratelimitBlockedTotal.WithLabelValues(limit).Inc()
	}
}

// SetActiveRequests sets the current number of active requests
func (m *Metrics) SetActiveRequests(n int) {
	m.httpActiveRequests.Set(float64(n))
}

// SetDBConnections sets the current database connection counts
func (m *Metrics) SetDBConnections(open, inUse int) {
	m.dbConnectionsOpen.Set(float64(open))
	m.dbConnectionsInUse.Set(float64(inUse))
}

// SetCacheStats sets cache statistics
func (m *Metrics) SetCacheStats(cache string, size int, bytes int64) {
	m.cacheSize.WithLabelValues(cache).Set(float64(size))
	m.cacheBytes.WithLabelValues(cache).Set(float64(bytes))
}

// GetTotalRequests returns total requests for health endpoint
// Per AI.md PART 13: stats.requests_total must return actual count
func (m *Metrics) GetTotalRequests() int64 {
	m.requestStatsMu.RLock()
	defer m.requestStatsMu.RUnlock()
	return m.persistedRequests + m.pendingRequests
}

// GetRequestsLast24Hours returns the request count from the trailing 24 hours.
func (m *Metrics) GetRequestsLast24Hours() int64 {
	now := time.Now().UTC().Truncate(time.Hour).Unix()
	cutoff := now - int64(23*time.Hour/time.Second)
	var total int64
	m.requestStatsMu.RLock()
	for hour, count := range m.persistedHours {
		if hour >= cutoff && hour <= now {
			total += count
		}
	}
	for hour, count := range m.pendingHours {
		if hour >= cutoff && hour <= now {
			total += count
		}
	}
	m.requestStatsMu.RUnlock()
	return total
}

// SetRequestStatsDB loads persisted counters once at startup. Subsequent health
// reads use only the in-memory cache.
func (m *Metrics) SetRequestStatsDB(ctx context.Context, db requestStatsStore) error {
	if m == nil || db == nil {
		return nil
	}
	reader := db.Read(ctx)
	if reader == nil {
		return nil
	}
	var total int64
	table := db.RequestStatsTable()
	if err := database.QueryRowContext(ctx, reader, database.TimeoutSimpleQuery, `SELECT COALESCE(SUM(request_count), 0) FROM `+table).Scan(&total); err != nil {
		return err
	}
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour).Unix()
	rows, err := database.QueryContext(ctx, reader, database.TimeoutSimpleQuery, `SELECT hour, request_count FROM `+table+` WHERE hour >= ? ORDER BY hour`, cutoff)
	if err != nil {
		return err
	}
	hours := make(map[int64]int64)
	for rows.Next() {
		var hour, count int64
		if err := rows.Scan(&hour, &count); err != nil {
			return errors.Join(err, rows.Close())
		}
		hours[hour] = count
	}
	if err := rows.Err(); err != nil {
		return errors.Join(err, rows.Close())
	}
	if err := rows.Close(); err != nil {
		return err
	}
	m.requestStatsMu.Lock()
	m.requestStatsDB = db
	m.persistedRequests = total
	m.persistedHours = hours
	m.requestStatsMu.Unlock()
	return nil
}

// PersistRequestStats batches request counts and refreshes the cached values
// from shared storage so another process using the same database observes the
// aggregate within a minute.
func (m *Metrics) PersistRequestStats(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.requestStatsFlush.Lock()
	defer m.requestStatsFlush.Unlock()
	m.requestStatsMu.RLock()
	db := m.requestStatsDB
	batch := make(map[int64]int64, len(m.pendingHours))
	var batchTotal int64
	for hour, count := range m.pendingHours {
		batch[hour] = count
		batchTotal += count
	}
	m.requestStatsMu.RUnlock()
	if db == nil {
		return nil
	}
	if batchTotal > 0 {
		err := db.Write(ctx, func(tx database.Tx) error {
			for hour, count := range batch {
				if _, err := database.ExecContext(ctx, tx, `INSERT INTO `+db.RequestStatsTable()+` (hour, request_count) VALUES (?, ?) ON CONFLICT(hour) DO UPDATE SET request_count = request_count + excluded.request_count`, hour, count); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		m.requestStatsMu.Lock()
		m.persistedRequests += batchTotal
		for hour, count := range batch {
			m.persistedHours[hour] += count
			m.pendingHours[hour] -= count
			if m.pendingHours[hour] <= 0 {
				delete(m.pendingHours, hour)
			}
		}
		m.pendingRequests -= batchTotal
		m.requestStatsMu.Unlock()
	}
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour).Unix()
	var persistedTotal int64
	reader := db.Read(ctx)
	if reader == nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("request statistics database is unavailable")
	}
	if err := database.QueryRowContext(ctx, reader, database.TimeoutSimpleQuery, `SELECT COALESCE(SUM(request_count), 0) FROM `+db.RequestStatsTable()).Scan(&persistedTotal); err != nil {
		return err
	}
	rows, err := database.QueryContext(ctx, reader, database.TimeoutSimpleQuery, `SELECT hour, request_count FROM `+db.RequestStatsTable()+` WHERE hour >= ? ORDER BY hour`, cutoff)
	if err != nil {
		return err
	}
	hours := make(map[int64]int64)
	for rows.Next() {
		var hour, count int64
		if err := rows.Scan(&hour, &count); err != nil {
			return errors.Join(err, rows.Close())
		}
		hours[hour] = count
	}
	if err := rows.Err(); err != nil {
		return errors.Join(err, rows.Close())
	}
	if err := rows.Close(); err != nil {
		return err
	}
	m.requestStatsMu.Lock()
	m.persistedRequests = persistedTotal
	m.persistedHours = hours
	m.requestStatsMu.Unlock()
	return nil
}

// GetActiveConnections returns current active connections for health endpoint
// Per AI.md PART 13: stats.active_connections must return actual count
func (m *Metrics) GetActiveConnections() int64 {
	return m.activeConnections.Load()
}

// Handler returns an HTTP handler for Prometheus metrics
// Per AI.md PART 20: Uses promhttp.Handler()
func (m *Metrics) Handler() http.Handler {
	handler := promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.refreshCacheStats()
		m.refreshOwnerTokenMetrics(r)
		handler.ServeHTTP(w, r)
	})
}

func (m *Metrics) SetOwnerManager(manager *owner.Manager) {
	m.ownerManagerMu.Lock()
	m.ownerManager = manager
	m.ownerManagerMu.Unlock()
}

func (m *Metrics) refreshOwnerTokenMetrics(r *http.Request) {
	m.ownerManagerMu.RLock()
	manager := m.ownerManager
	m.ownerManagerMu.RUnlock()
	if manager == nil || m.ownerTokensActive == nil {
		return
	}
	counts, err := manager.ActiveCounts(r.Context())
	if err != nil {
		return
	}
	m.ownerTokensActive.WithLabelValues("primary").Set(float64(counts["primary"]))
	m.ownerTokensActive.WithLabelValues("linked").Set(float64(counts["linked"]))
}

// MetricsMiddleware creates middleware for recording request metrics
// Per AI.md PART 13: Tracks active connections and request totals at the outer router.
func (m *Metrics) MetricsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// Increment active requests (both Prometheus gauge and atomic counter)
		m.httpActiveRequests.Inc()
		m.activeConnections.Add(1)
		defer func() {
			m.httpActiveRequests.Dec()
			m.activeConnections.Add(-1)
		}()

		// Attribute the request to the Tor hidden service when it arrived on the
		// loopback port the onion service forwards to (AI.md PART 20 tor_requests_total)
		if port := m.torBackendPort.Load(); port > 0 {
			if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
				if _, p, err := net.SplitHostPort(local.String()); err == nil && p == strconv.FormatInt(port, 10) {
					m.torRequestsTotal.Inc()
				}
			}
		}

		// Wrap response writer to capture status code and size
		wrapped := &metricsResponseWriter{ResponseWriter: w, statusCode: http.StatusOK}

		next.ServeHTTP(wrapped, r)

		// Record request metrics
		duration := time.Since(start)
		path := chi.RouteContext(r.Context()).RoutePattern()
		if path == "" {
			path = requestLogPath(r)
		}
		countHealthStat := !isHealthOrMetricsPath(path)
		m.recordRequestAt(r.Method, path, wrapped.statusCode, duration, r.ContentLength, int64(wrapped.bytesWritten), time.Now(), countHealthStat)
	})
}

func isHealthOrMetricsPath(path string) bool {
	switch path {
	case "/server/healthz", "/server/healthz.txt", "/healthz", "/healthz.txt", "/api/healthz":
		return true
	}
	if strings.HasSuffix(path, "/server/healthz") || strings.HasSuffix(path, "/server/healthz.txt") {
		return true
	}
	for _, base := range []string{"/server/metrics", "/api/metrics", "/metrics"} {
		if path == base || strings.HasSuffix(path, base) || strings.Contains(path, base+"/") {
			return true
		}
	}
	return false
}

// metricsResponseWriter wraps http.ResponseWriter to capture status code and bytes written
type metricsResponseWriter struct {
	http.ResponseWriter
	statusCode   int
	bytesWritten int
}

func (w *metricsResponseWriter) WriteHeader(code int) {
	w.statusCode = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *metricsResponseWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.bytesWritten += n
	return n, err
}

// normalizePath normalizes URL paths to reduce cardinality
func normalizePath(path string) string {
	// Normalize common patterns to reduce cardinality
	// Replace UUIDs with placeholder
	// This prevents high cardinality labels
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if len(p) == 36 && strings.Count(p, "-") == 4 {
			parts[i] = ":id"
		}
		// Replace numeric IDs
		if _, err := strconv.Atoi(p); err == nil && len(p) > 0 {
			parts[i] = ":id"
		}
	}
	return strings.Join(parts, "/")
}

// getDiskUsage returns the disk usage in bytes (used, total) for the given path
func getDiskUsage(path string) (used, total uint64) {
	return getDiskUsageUnix(path)
}
