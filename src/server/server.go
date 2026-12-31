package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/scourli/src/alert"
	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/common/display"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/netutil"
	"github.com/apimgr/scourli/src/common/proxychain"
	"github.com/apimgr/scourli/src/common/qr"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/direct"
	"github.com/apimgr/scourli/src/email"
	"github.com/apimgr/scourli/src/geoip"
	graphqlpkg "github.com/apimgr/scourli/src/graphql"
	"github.com/apimgr/scourli/src/health"
	"github.com/apimgr/scourli/src/i2p"
	"github.com/apimgr/scourli/src/instant"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/mode"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/notify"
	"github.com/apimgr/scourli/src/owner"
	"github.com/apimgr/scourli/src/scheduler"
	"github.com/apimgr/scourli/src/search"
	"github.com/apimgr/scourli/src/search/bang"
	"github.com/apimgr/scourli/src/search/engine"
	"github.com/apimgr/scourli/src/security"
	"github.com/apimgr/scourli/src/service"
	"github.com/apimgr/scourli/src/ssl"
	"github.com/apimgr/scourli/src/swagger"
	"github.com/apimgr/scourli/src/widget"
	"github.com/go-chi/chi/v5"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/proxy"
)

// Server represents the HTTP server
type Server struct {
	config                        *config.ServerConfig
	securityReportsRecoveryFailed atomic.Bool
	schemaMigrationFailed         atomic.Bool
	databaseInitializationFailed  atomic.Bool
	maintenanceTransitionMu       sync.Mutex
	schemaMigrationSince          atomic.Int64
	reportedMaintenanceSince      atomic.Int64
	schemaRetry                   *database.SchemaRetry
	schemaRetryStartOnce          sync.Once
	schemaRecoveryMu              sync.Mutex
	schemaRecoveryReloadOnce      sync.Once
	publicIPProviders             []string
	httpServer                    *http.Server
	httpServerReload              *reloadableHTTPServer
	// For dual port mode
	httpsServer                *http.Server
	httpsServerReload          *reloadableHTTPServer
	preboundListeners          map[int]net.Listener
	preboundRedirect           net.Listener
	redirectServer             *http.Server
	pidFile                    string
	registry                   *engine.Registry
	healthRegistry             *health.Registry
	healthRegistryMu           sync.RWMutex
	healthResponseSnapshot     *HealthResponse
	healthResponseSnapshotJSON []byte
	healthResponseSnapshotMu   sync.RWMutex
	healthRefreshMu            sync.Mutex
	aggregator                 *search.Aggregator
	cacheBackend               cache.Cache
	rateLimitBackend           cache.Cache
	cacheProbeBackend          *search.ResultCache
	cacheProbeStore            cache.Cache
	cacheProbeBackendOwned     bool
	startTime                  time.Time
	middleware                 *Middleware
	rateLimiter                *RateLimiter
	csrf                       *CSRFMiddleware
	renderer                   *TemplateRenderer
	brandingAssets             *brandingAssetStore
	apiHandler                 *api.Handler
	torService                 *service.TorService
	bangManager                *bang.Manager
	widgetManager              *widget.Manager
	trackingFetcher            *widget.TrackingFetcher
	relatedSearches            *search.RelatedSearches
	logManager                 *logging.Manager
	tlsManager                 *ssl.Manager
	instantManager             *instant.Manager
	directManager              *direct.Manager
	geoipLookup                *geoip.Lookup
	mailerMu                   sync.RWMutex
	mailer                     *email.Mailer
	notifyManager              *notify.Manager
	notifyCancel               context.CancelFunc
	scheduler                  *scheduler.Scheduler
	scheduledFailureDetailsMu  sync.Mutex
	scheduledFailureDetails    map[string]scheduledTaskFailureDetails
	metrics                    *Metrics
	dbManager                  *database.DatabaseManager
	alertManager               *alert.Manager
	alertManagerMu             sync.RWMutex
	ownerManager               *owner.Manager
	ownerManagerMu             sync.RWMutex
	diskLowMu                  sync.Mutex
	diskLowState               map[string]diskLowState
	databaseFailureMu          sync.Mutex
	databaseFailureSince       time.Time
	databaseFailureCount       int
	databaseFailureNotified    time.Time
	databaseMirrorSince        time.Time
	contactSpamMu              sync.Mutex
	contactSpamState           *contactSpamState
	submitOnceMu               sync.Mutex
	submitOnceEntries          map[string]*submitOnceEntry
	feedQueriesMu              sync.RWMutex
	feedQueries                []feedQuery
	blocklistManager           *security.BlocklistManager
	cveManager                 *security.CVEManager

	// Internationalization per AI.md PART 32
	i18nManager *i18n.Manager

	// Debug accessors per AI.md PART 6
	router chi.Router
	cache  *search.ResultCache
	db     *database.DB

	// Handler is shared by the embedded and standalone server entry points.
	handlerOnce sync.Once
	handlerMu   sync.RWMutex
	handler     http.Handler

	// Loopback port of the Tor PROXY-protocol backend listener; 0 when Tor is
	// not running. Mirrors Metrics.torBackendPort so middleware can identify
	// hidden-service requests per AI.md PART 12/31. Set after StartTorService.
	torBackendPort atomic.Int64

	// I2P eepsite manager; config resolves the application-container default.
	i2pManager *i2p.I2PManager

	// Set at the top of Shutdown per AI.md PART 13: the server reports
	// status "shutting_down" (503) once it begins draining.
	shuttingDown   atomic.Bool
	shutdownReason atomic.Value
}

func equalTorConfigSettings(first, second config.TorConfig) bool {
	first.Enabled = false
	first.OnionAddress = ""
	second.Enabled = false
	second.OnionAddress = ""
	return first == second
}

func sameDNSCredentials(oldValues map[string]string, oldKey string, newValues map[string]string, newKey string) bool {
	if len(oldValues) != len(newValues) {
		return false
	}
	for name, oldValue := range oldValues {
		newValue, exists := newValues[name]
		if !exists {
			return false
		}
		if strings.HasPrefix(oldValue, "enc:v1:") && strings.HasPrefix(newValue, "enc:v1:") {
			oldPlain, oldErr := security.DecryptAESGCM(oldKey, strings.TrimPrefix(oldValue, "enc:v1:"))
			newPlain, newErr := security.DecryptAESGCM(newKey, strings.TrimPrefix(newValue, "enc:v1:"))
			if oldErr == nil && newErr == nil && bytes.Equal(oldPlain, newPlain) {
				continue
			}
		}
		if oldValue != newValue {
			return false
		}
	}
	return true
}

func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	copy := make(map[string]string, len(values))
	for key, value := range values {
		copy[key] = value
	}
	return copy
}

func (s *Server) currentMailer() *email.Mailer {
	s.mailerMu.RLock()
	defer s.mailerMu.RUnlock()
	return s.mailer
}

func (s *Server) currentAlertManager() *alert.Manager {
	s.alertManagerMu.RLock()
	defer s.alertManagerMu.RUnlock()
	return s.alertManager
}

func (s *Server) setAlertManager(manager *alert.Manager) {
	s.alertManagerMu.Lock()
	s.alertManager = manager
	s.alertManagerMu.Unlock()
}

func (s *Server) currentOwnerManager() *owner.Manager {
	s.ownerManagerMu.RLock()
	defer s.ownerManagerMu.RUnlock()
	return s.ownerManager
}

func (s *Server) setOwnerManager(manager *owner.Manager) {
	s.ownerManagerMu.Lock()
	s.ownerManager = manager
	s.ownerManagerMu.Unlock()
}

func (s *Server) replaceMailer(mailer *email.Mailer) *email.Mailer {
	s.mailerMu.Lock()
	previous := s.mailer
	s.mailer = mailer
	s.mailerMu.Unlock()
	return previous
}

// NewServer creates a new server instance with the production public-IP providers.
func NewServer(cfg *config.ServerConfig) *Server {
	return newServer(cfg, append([]string(nil), publicIPProviders...), true, true)
}

// NewMaintenanceServer creates the runtime dependencies and persistent
// scheduler state needed by a local maintenance command without starting the
// scheduler dispatch loop or accepting HTTP requests.
func NewMaintenanceServer(cfg *config.ServerConfig) *Server {
	return newServer(cfg, append([]string(nil), publicIPProviders...), false, true)
}

// NewServerWithPublicIPProviders creates a server with an explicit public-IP
// provider list. An empty list disables outbound public-IP discovery, which is
// useful for deterministic tests and deployments that supply this value by
// another mechanism.
func NewServerWithPublicIPProviders(cfg *config.ServerConfig, providers []string) *Server {
	return newServer(cfg, append([]string{}, providers...), true, true)
}

func apiVersionForConfig(cfg *config.ServerConfig) string {
	return strings.TrimPrefix(api.APIBasePath(cfg), "/api/")
}

func requiresTLSListener(cfg *config.ServerConfig) bool {
	return cfg != nil && (cfg.Server.SSL.Enabled || cfg.Server.IsDualPortMode() || cfg.Server.Port == 443)
}

func hasHTTPListener(cfg *config.ServerConfig) bool {
	if cfg == nil {
		return false
	}
	if cfg.Server.HTTPSPort > 0 {
		return cfg.Server.Port > 0
	}
	if cfg.Server.Port == 443 {
		return false
	}
	if cfg.Server.SSL.Enabled {
		return cfg.Server.SSL.AutoTLS
	}
	return cfg.Server.Port > 0
}

func configureAccessLogger(logger *logging.AccessLogger, cfg *config.ServerConfig) {
	if logger == nil || cfg == nil {
		return
	}
	format := strings.ToLower(strings.TrimSpace(cfg.Server.Logs.Access.Format))
	switch format {
	case "", "apache":
		logger.SetFormat("apache")
	case "apache_common":
		logger.SetFormat("apache_common")
	case "nginx":
		logger.SetFormat("nginx")
	case "json":
		logger.SetFormat("json")
	case "custom":
		custom := strings.TrimSpace(cfg.Server.Logs.Access.Custom)
		if custom == "" {
			custom = strings.TrimSpace(cfg.Server.Logs.Defaults.Custom)
		}
		if custom == "" {
			logger.SetFormat("apache")
			slog.Warn("custom access log format is empty; using apache", "key", "log.access.custom")
			return
		}
		logger.SetCustomFormat(custom)
	default:
		logger.SetFormat("apache")
		slog.Warn("invalid access log format; using apache", "key", "log.access.type", "value", format)
	}
}

func validateTLSListenerCertificate(manager *ssl.Manager, required bool) error {
	if !required || manager != nil && manager.IsEnabled() {
		return nil
	}
	checkedPaths := []string(nil)
	if manager != nil {
		checkedPaths = manager.CertificateSearchPaths()
	}
	return fmt.Errorf("configured HTTPS listener requires a valid TLS certificate; checked paths: %s", strings.Join(checkedPaths, ", "))
}

// newServer's loadGeoIPDatabases option lets tests cover setup without outbound
// database downloads.
func newServer(cfg *config.ServerConfig, providers []string, startScheduler, loadGeoIPDatabases bool) *Server {
	httputil.ConfigureStartupURLResolver(cfg)
	if cfg != nil {
		mode.SetProfilingRates(cfg.Server.Debug.BlockProfileRate, cfg.Server.Debug.MutexProfileFraction)
	}
	// Per AI.md PART 21: resolve and cache the backup dir once at startup —
	// cleanup/retention logic must never re-resolve the path later
	backup.SetBackupDir(config.GetBackupDir())

	// Create logging manager
	logDir := config.GetLogDir()
	if !config.StartedElevated() {
		if strings.TrimSpace(cfg.Server.Logs.Audit.Group) != "" {
			slog.Warn("audit reader group is ignored in user mode")
		}
		if err := os.Chmod(filepath.Join(logDir, config.AuditLogFilename(cfg)), 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("could not restrict user-mode audit log permissions", "err", err)
		}
	}
	logMgr := logging.NewManagerWithAuditFilename(logDir, config.AuditLogFilename(cfg))
	logMgr.Audit().SetIncludeUserAgent(cfg.Server.Logs.Audit.IncludeUserAgent)
	logMgr.Audit().SetEnabled(cfg.Server.Logs.Audit.Enabled)
	if err := configureRemoteLogging(logMgr, cfg); err != nil {
		logMgr.Server().Warn("remote logging configuration invalid; remote delivery disabled", map[string]interface{}{"error": err.Error()})
	}
	installServerSlogRoute(logMgr)
	if err := configureAuditRetention(cfg, logMgr.Audit()); err != nil {
		slog.Error("configure audit log retention", "err", err)
	}
	if err := configureLogRotation(cfg, logMgr); err != nil {
		slog.Error("configure log rotation", "err", err)
	}

	// Configure log levels based on config
	switch effectiveServerLogLevel(cfg) {
	case "debug":
		logMgr.Server().SetLevel(logging.LevelDebug)
	case "warn":
		logMgr.Server().SetLevel(logging.LevelWarn)
	case "error":
		logMgr.Server().SetLevel(logging.LevelError)
	}

	configureAccessLogger(logMgr.Access(), cfg)

	// Create engine registry with default engines
	registry := engine.DefaultRegistry()

	// Apply any operator-configured engine credentials (API keys, OAuth
	// client_id/client_secret, contact email) from server.yml, server.d/, and secrets.yml onto the
	// matching registered engine's config so they take effect at runtime.
	applyEngineConfiguration(registry, cfg.Engines)
	applyOutboundProxyChains(cfg.Server.ProxyChains)
	cfg.Privacy.ThirdParty.Services = collectPrivacyThirdPartyServices(
		cfg.Privacy.ThirdParty.Services,
		registry.GetEnabled(),
		cfg.Server.Pages.Contact.Captcha,
		cfg.Search.Safe,
		cfg.Search.Widgets.Enabled && strings.TrimSpace(cfg.Search.Widgets.Tracking.APIKey) != "",
	)

	// Get all currently available engines (already filtered by IsEnabled()).
	enabledEngines := registry.GetEnabled()

	// Create cache backend based on config
	// Per AI.md PART 9: Redis/Valkey cache wire-up when configured
	var cacheBackend cache.Cache
	var rateLimitBackend cache.Cache
	var cacheProbeBackend *search.ResultCache
	var cacheProbeStore cache.Cache
	cacheProbeBackendOwned := false
	cacheType := strings.ToLower(cfg.Server.Cache.Type)
	switch cacheType {
	case "memory":
		cacheBackend = newMemoryCacheBackend(cfg.Server.Cache.TTL)
		rateLimitBackend = cacheBackend
		cacheProbeStore = cacheBackend
		cacheProbeBackend = search.NewResultCache(cacheProbeStore, time.Second)
	case "none":
		cacheProbeStore = newMemoryCacheBackend(cfg.Server.Cache.TTL)
		cacheProbeBackend = search.NewResultCache(cacheProbeStore, time.Second)
		cacheProbeBackendOwned = true
	case "redis", "valkey":
		timeout := 5 * time.Second
		if cfg.Server.Cache.Timeout != "" {
			if d, err := time.ParseDuration(cfg.Server.Cache.Timeout); err == nil {
				timeout = d
			}
		}
		redisCfg := &cache.RedisConfig{
			Type:          cacheType,
			URL:           cfg.Server.Cache.URL,
			Host:          cfg.Server.Cache.Host,
			Port:          cfg.Server.Cache.Port,
			Username:      cfg.Server.Cache.Username,
			Password:      cfg.Server.Cache.Password,
			DB:            cfg.Server.Cache.DB,
			TLS:           cfg.Server.Cache.TLS,
			TLSSkipVerify: cfg.Server.Cache.TLSSkipVerify,
			TLSCA:         cfg.Server.Cache.TLSCA,
			TLSCert:       cfg.Server.Cache.TLSCert,
			TLSKey:        cfg.Server.Cache.TLSKey,
			SSLDir:        filepath.Join(config.GetConfigDir(), "ssl"),
			PoolSize:      cfg.Server.Cache.PoolSize,
			MinIdle:       cfg.Server.Cache.MinIdle,
			Timeout:       timeout,
			Prefix:        cfg.Server.Cache.Prefix,
		}
		if redisCfg.Prefix == "" {
			redisCfg.Prefix = "scourli:"
		}
		redisCache, err := cache.NewRedisCache(redisCfg)
		if err != nil {
			slog.Warn("Redis cache init failed, using memory cache", "err", err)
			cacheBackend = newMemoryCacheBackend(cfg.Server.Cache.TTL)
			rateLimitBackend = nil
			cacheProbeStore = cacheBackend
			cacheProbeBackend = nil
		} else {
			rateLimitBackend = redisCache
			cacheProbeStore = redisCache
			cacheProbeBackend = search.NewResultCache(cacheProbeStore, time.Second)
			if err := redisCache.Ping(context.Background()); err != nil {
				slog.Warn("Redis ping failed, using memory cache", "err", err)
				cacheBackend = newMemoryCacheBackend(cfg.Server.Cache.TTL)
			} else {
				cacheBackend = redisCache
				slog.Info("Redis cache enabled", "type", cacheType)
			}
		}
	}
	if diagnosticCache, ok := cacheBackend.(cache.DiagnosticCache); ok && mode.IsDebugEnabled() && cfg.Server.Debug.LogCache {
		diagnosticCache.SetDiagnosticObserver(func(operation, outcome string, duration time.Duration, evictions int64) {
			if !mode.IsDebugEnabled() || !cfg.Server.Debug.LogCache {
				return
			}
			slog.Debug("cache operation", "operation", operation, "outcome", outcome,
				"duration_us", duration.Microseconds(), "evictions", evictions)
		})
	}

	// Create aggregator with 30 second timeout and caching
	aggregator := search.NewAggregator(enabledEngines, search.AggregatorConfig{
		Timeout:       time.Duration(cfg.Search.Timeout) * time.Second,
		CacheEnabled:  searchResultCachingEnabled(cacheType),
		CacheTTL:      5 * time.Minute,
		MaxConcurrent: cfg.Search.MaxConcurrent,
		Cache:         cacheBackend,
	})
	aggregator.SetEngineProxyChains(engineProxyChainMap(cfg.Engines))

	// Create middleware with logging
	mw := NewMiddleware(cfg, logMgr)
	cfg.OnReload(func(reloaded *config.ServerConfig) {
		configureAccessLogger(logMgr.Access(), reloaded)
		logMgr.Audit().SetIncludeUserAgent(reloaded.Server.Logs.Audit.IncludeUserAgent)
		logMgr.Audit().SetEnabled(reloaded.Server.Logs.Audit.Enabled)
		if err := configureAuditRetention(reloaded, logMgr.Audit()); err != nil {
			logMgr.Server().Error("configure audit log retention", map[string]interface{}{"error": err.Error()})
		}
		if err := configureLogRotation(reloaded, logMgr); err != nil {
			logMgr.Server().Error("configure log rotation", map[string]interface{}{"error": err.Error()})
		}
	})

	// Wire additional trusted proxies into the httputil trust gate.
	// Private ranges (loopback, RFC1918, link-local) are always trusted without config.
	httputil.SetTrustedProxySettings(cfg.Server.TrustedProxies.Additional, cfg.Server.TrustedProxies.ClientIPHeader, cfg.Server.Address)
	cfg.OnReload(func(reloaded *config.ServerConfig) {
		mw.SetMaxActiveRequests(reloaded.Server.Limits.GetMaxActiveRequests())
		mw.SetMaxBodySize(reloaded.Server.Limits.GetMaxBodySizeBytes())
		aggregator.SetEngineProxyChains(engineProxyChainMap(reloaded.Engines))
		applyOutboundProxyChains(reloaded.Server.ProxyChains)
	})
	// Re-sync on every hot-reload so a live server.yml change takes effect immediately.
	// Tracks the last-applied SMTP config so only real SMTP changes are audited.
	lastSMTP := cfg.Server.Notifications.Email.SMTP
	cfg.OnReload(func(c *config.ServerConfig) {
		resetOperatorContentPreviewLog()
		environmentColor := ""
		if os.Getenv("SCOURLI_OUTPUT_COLOR") != "" {
			environmentColor = config.NormalizeOutputColorOrAuto("SCOURLI_OUTPUT_COLOR", os.Getenv("SCOURLI_OUTPUT_COLOR"))
		}
		display.ApplyOutputConfig(environmentColor, c.Output.Color, config.OutputEmojiOverrideFromEnv(os.Getenv("SCOURLI_OUTPUT_EMOJI"), c.Output.EmojiOverride()))
		httputil.SetTrustedProxySettings(c.Server.TrustedProxies.Additional, c.Server.TrustedProxies.ClientIPHeader, c.Server.Address)
		httputil.ConfigureStartupURLResolver(c)

		// Per AI.md audit table: an SMTP settings change is audited as
		// config.smtp_updated with the source IP (never the credentials).
		prevSMTP := lastSMTP
		cur := c.Server.Notifications.Email.SMTP
		if cur.Host != prevSMTP.Host || cur.Port != prevSMTP.Port ||
			cur.Username != prevSMTP.Username || cur.Password != prevSMTP.Password ||
			cur.TLS != prevSMTP.TLS {
			if al := logMgr.Audit(); al != nil {
				al.LogSMTPUpdated("operator", "-")
			}
		}
		lastSMTP = cur
	})

	// Create rate limiter
	rl := NewRateLimiter(&cfg.Server.RateLimit)
	cfg.OnReload(func(c *config.ServerConfig) {
		rl.SetConfig(&c.Server.RateLimit)
	})

	// Create CSRF middleware
	csrf := NewCSRFMiddleware(cfg)
	csrf.SetLogManager(logMgr)

	// Create template renderer (i18n funcs set later after i18n manager init)
	var renderer *TemplateRenderer

	// Create API handler
	apiHandler := api.NewHandler(cfg, registry, aggregator)
	apiHandler.SetMCPOriginAllowlist(mw.mcpOriginAllowed)
	apiHandler.SetPublicOriginsProvider(mw.domainAndLearnedOrigins)

	// Create Tor service - auto-enabled if tor binary found per AI.md PART 32
	// "Auto-enabled if tor binary is installed - no enable flag needed"
	torSvc := service.NewTorService(cfg)
	var torConfigMu sync.Mutex
	var torRestartMu sync.Mutex
	lastTorConfig := cfg.Server.Tor
	cfg.OnReload(func(reloaded *config.ServerConfig) {
		torConfigMu.Lock()
		changed := !equalTorConfigSettings(lastTorConfig, reloaded.Server.Tor)
		lastTorConfig = reloaded.Server.Tor
		torConfigMu.Unlock()
		if !changed {
			return
		}
		go func() {
			torRestartMu.Lock()
			defer torRestartMu.Unlock()
			if err := torSvc.RestartTorService(); err != nil {
				slog.Warn("Tor restart after configuration reload failed", "err", err)
			}
		}()
	})
	mw.SetTorAddressResolver(func() string {
		if torSvc == nil || !torSvc.IsRunning() {
			return ""
		}
		return torSvc.GetOnionAddress()
	})

	// Set Tor service on API handler for health checks per AI.md PART 32
	apiHandler.SetTorService(torSvc)

	// Create the I2P manager when explicitly enabled or enabled by the container default.
	var i2pMgr *i2p.I2PManager
	if cfg.I2PEnabled() {
		i2pMgr = i2p.NewI2PManager(context.Background(),
			&i2p.I2PConfig{
				Enabled:          true,
				Binary:           cfg.Server.I2P.Binary,
				SAMAddress:       cfg.Server.I2P.SAMAddress,
				VirtualPort:      cfg.Server.I2P.VirtualPort,
				InboundLength:    cfg.Server.I2P.InboundLength,
				OutboundLength:   cfg.Server.I2P.OutboundLength,
				InboundQuantity:  cfg.Server.I2P.InboundQuantity,
				OutboundQuantity: cfg.Server.I2P.OutboundQuantity,
				SignatureType:    cfg.Server.I2P.SignatureType,
				BootstrapTimeout: cfg.Server.I2P.BootstrapTimeout,
			},
			netutil.JoinHostPort(cfg.Server.Address, strconv.Itoa(cfg.Server.Port)))
	}

	// Set I2P manager on API handler for health checks per AI.md PART 31.2
	apiHandler.SetI2PManager(i2pMgr)

	// Create bang manager
	bangMgr := bang.NewManager()
	bangMgr.SetEngineAvailability(func(engineID string) bool {
		configured, err := registry.GetSearchEngine(engineID)
		if err != nil || !configured.IsEnabled() {
			return false
		}
		if health, ok := configured.(interface{ CanSearch(time.Time) bool }); ok && !health.CanSearch(time.Now()) {
			return false
		}
		return true
	})

	// Set custom bangs from config
	if len(cfg.Search.Bangs.Custom) > 0 {
		customBangs := make([]*bang.Bang, 0, len(cfg.Search.Bangs.Custom))
		for _, bc := range cfg.Search.Bangs.Custom {
			customBangs = append(customBangs, &bang.Bang{
				Shortcut:    bc.Shortcut,
				Name:        bc.Name,
				URL:         bc.URL,
				Category:    bc.Category,
				Description: bc.Description,
				Aliases:     bc.Aliases,
			})
		}
		bangMgr.SetCustomBangs(customBangs)
	}

	// Create a TLS manager whenever configuration selects an HTTPS listener.
	var tlsMgr *ssl.Manager
	if requiresTLSListener(cfg) {
		dataDir := config.GetDataDir()
		tlsMgr = ssl.NewManagerForListenersWithKeysAndHost(&cfg.Server.SSL, dataDir, cfg.Server.Security.InstallationSecret, cfg.Server.Security.EncryptionKey, cfg.Server.FQDN, true, hasHTTPListener(cfg))
	}

	var geoLookup *geoip.Lookup
	if loadGeoIPDatabases {
		// Create the always-active GeoIP lookup using MMDBs from ip-location-db.
		// Per AI.md PART 19, the directory defaults to {data_dir}/security/geoip.
		geoDir := cfg.Server.GeoIP.Dir
		if geoDir == "" {
			geoDir = config.GetGeoIPDir()
		}
		geoLookup = geoip.NewLookup(&geoip.GeoIPConfig{
			Dir:              geoDir,
			DenyCountries:    cfg.Server.GeoIP.DenyCountries,
			AllowedCountries: cfg.Server.GeoIP.AllowedCountries,
			ASN:              true,
			Country:          true,
			City:             true,
		})
		if err := geoLookup.LoadDatabases(); err != nil {
			slog.Warn("GeoIP database load failed", "err", err)
			geoLookup = nil
		} else {
			slog.Info("GeoIP databases loaded", "dir", geoDir)
		}
	}

	// Create widget manager and register fetchers
	widgetMgr := widget.NewManager(&cfg.Search.Widgets)
	var trackingFetcher *widget.TrackingFetcher

	// Register data widget fetchers
	if cfg.Search.Widgets.Weather.Enabled {
		widgetMgr.RegisterFetcher(widget.NewWeatherFetcher(&cfg.Search.Widgets.Weather))
	}
	if cfg.Search.Widgets.News.Enabled {
		widgetMgr.RegisterFetcher(widget.NewNewsFetcher(&cfg.Search.Widgets.News))
	}
	if cfg.Search.Widgets.Stocks.Enabled {
		widgetMgr.RegisterFetcher(widget.NewStocksFetcher(&cfg.Search.Widgets.Stocks))
	}
	if cfg.Search.Widgets.Crypto.Enabled {
		widgetMgr.RegisterFetcher(widget.NewCryptoFetcher(&cfg.Search.Widgets.Crypto))
	}
	if cfg.Search.Widgets.Sports.Enabled {
		widgetMgr.RegisterFetcher(widget.NewSportsFetcher(&cfg.Search.Widgets.Sports))
	}
	if cfg.Search.Widgets.RSS.Enabled {
		widgetMgr.RegisterFetcher(widget.NewRSSFetcher(&cfg.Search.Widgets.RSS))
	}

	// Register additional widget fetchers (use free APIs, no API keys needed)
	// These widgets are always available when widgets are enabled
	if cfg.Search.Widgets.Enabled {
		widgetMgr.RegisterFetcher(widget.NewCurrencyFetcher())
		widgetMgr.RegisterFetcher(widget.NewDictionaryFetcher())
		widgetMgr.RegisterFetcher(widget.NewNutritionFetcher(""))
		trackingFetcher = widget.NewTrackingFetcherWithConfig(&widget.TrackingConfig{APIKey: cfg.Search.Widgets.Tracking.APIKey})
		widgetMgr.RegisterFetcher(trackingFetcher)
		widgetMgr.RegisterFetcher(widget.NewTranslateFetcher())
		widgetMgr.RegisterFetcher(widget.NewWikipediaFetcher())
	}

	// Create instant answer manager
	instantMgr := instant.NewManager(widgetMgr)

	// Create direct answer manager (full-page results per IDEA.md)
	directMgr := direct.NewManager()
	if handler, exists := directMgr.GetHandler(direct.AnswerTypeSafe); exists {
		if safeHandler, ok := handler.(*direct.SafeHandler); ok {
			safeHandler.SetReputationAPIKeys(cfg.Search.Safe.GoogleSafeBrowsingAPIKey, cfg.Search.Safe.PhishTankAPIKey)
			cfg.OnReload(func(reloaded *config.ServerConfig) {
				safeHandler.SetReputationAPIKeys(reloaded.Search.Safe.GoogleSafeBrowsingAPIKey, reloaded.Search.Safe.PhishTankAPIKey)
			})
		}
	}
	directMgr.SetDirectorySearcher(func(ctx context.Context, searchText string) ([]direct.DirectoryResult, error) {
		query := model.NewQuery(searchText)
		query.Category = model.CategoryGeneral
		query.Page = 1
		query.PerPage = 20
		results, err := aggregator.Search(ctx, query)
		if err != nil {
			return nil, err
		}
		directResults := make([]direct.DirectoryResult, 0, len(results.Results))
		for _, result := range results.Results {
			directResults = append(directResults, direct.DirectoryResult{Title: result.Title, URL: result.URL, Description: result.Content})
		}
		return directResults, nil
	})

	// Create email mailer after detecting and checking SMTP. Unavailable SMTP
	// disables notifications without failing startup.
	var mailer *email.Mailer
	if strings.TrimSpace(cfg.Server.FQDN) == "" {
		slog.Warn("Email disabled because server FQDN is empty", "email.configured", false)
	} else {
		m, configured, bootstrapErr := email.BootstrapMailer(cfg, cachedPublicIPv4())
		if !configured {
			if bootstrapErr != nil {
				slog.Warn("SMTP unavailable; email notifications disabled", "email.configured", false, "err", bootstrapErr)
			} else {
				slog.Warn("SMTP not configured; email notifications disabled", "email.configured", false)
			}
		} else {
			if bootstrapErr != nil {
				slog.Warn("detected SMTP settings could not be persisted", "err", bootstrapErr)
			}
			// Per AI.md PART 12 "Contact Configuration": server.contact.admin.email
			// is the required admin notification recipient.
			if cfg.Server.Contact.Admin.Email == "" {
				slog.Warn("server.contact.admin.email is not configured — admin email notifications will not be delivered")
			}
			email.SetDefaultMailer(m)
			mailer = m
			slog.Info("Email mailer configured", "email.configured", true, "smtp_host", cfg.Server.Notifications.Email.SMTP.Host, "smtp_port", cfg.Server.Notifications.Email.SMTP.Port)
		}
	}
	if mailer == nil {
		email.SetDefaultMailer(nil)
	}

	// Scheduler is initialized after Server struct creation per AI.md PART 18
	// The scheduler is ALWAYS RUNNING - no enable/disable option

	// Create database manager for server persistence
	var dbMgr *database.DatabaseManager
	var ownerMgr *owner.Manager
	var encryptionRotationPending bool
	var encryptionRotationReason string
	var err error
	securityReportsRecoveryFailed := false
	var schemaMigrationErr error
	var databaseInitializationErr error

	dbConfig := config.DatabaseRuntimeConfig(cfg.Database, config.GetDatabaseDir())
	dbMgr, err = database.NewRecoverableDatabaseManager(dbConfig)
	if err != nil {
		databaseInitializationErr = err
		securityReportsRecoveryFailed = true
		// Driver errors can include the full connection URL, which may contain
		// credentials. The notification path applies its own redaction.
		if dbConfig.Driver == "invalid-url" {
			slog.Error("invalid DATABASE_URL; use the URL form")
		} else {
			slog.Error("Database initialization failed", "driver", dbConfig.Driver)
		}
		if mailer != nil {
			if notifyErr := mailer.SendDatabaseError(err, time.Now().UTC()); notifyErr != nil {
				slog.Error("database error notification failed", "err", notifyErr)
			}
		}
	} else {
		if err := database.InitSchema(context.Background(), dbMgr); err != nil {
			schemaMigrationErr = err
			securityReportsRecoveryFailed = true
			slog.Error("Database schema initialization failed", "err", err)
			if mailer != nil {
				if notifyErr := mailer.SendDatabaseError(err, time.Now().UTC()); notifyErr != nil {
					slog.Error("database error notification failed", "err", notifyErr)
				}
			}
		} else {
			configureAuditMirror(logMgr.Audit(), dbMgr.ServerDB())
			slog.Info("Database schema initialized")
			if err := security.RecoverPGPRotation(config.GetConfigDir(), dbMgr.ServerDB()); err != nil {
				securityReportsRecoveryFailed = true
				slog.Error("PGP rotation recovery failed; security report submissions are disabled", "err", err)
			}
			if !securityReportsRecoveryFailed {
				serverDB := dbMgr.ServerDB()
				if err := cfg.ImportLegacyAppSecrets(context.Background(), serverDB); err != nil {
					securityReportsRecoveryFailed = true
					slog.Error("Legacy application secret migration failed; encrypted data access is disabled", "err", err)
				}
			}
			if !securityReportsRecoveryFailed {
				serverDB := dbMgr.ServerDB()
				currentKey, previousKey, _, rotationReason, pending, rotationErr := security.ResumeEncryptionKeyRotation(context.Background(), serverDB, cfg.Server.Security.EncryptionKey)
				if rotationErr != nil {
					securityReportsRecoveryFailed = true
					slog.Error("Encryption key recovery failed; encrypted data access is disabled", "err", rotationErr)
				} else {
					encryptionRotationPending = pending
					encryptionRotationReason = rotationReason
					if currentKey != cfg.Server.Security.EncryptionKey {
						cfg.Server.Security.EncryptionKey = currentKey
					}
					if pending {
						if err := cfg.SaveServerConfigToFile(config.GetConfigPath()); err != nil {
							securityReportsRecoveryFailed = true
							slog.Error("Encryption key recovery could not be persisted; encrypted data access is disabled", "err", err)
						}
					}
					if !securityReportsRecoveryFailed {
						var publicKey, encryptedPrivateKey string
						if key, keyErr := security.LoadPublicKey(config.GetConfigDir()); keyErr == nil {
							publicKey = key
						}
						if key, keyErr := security.LoadEncryptedPrivateKey(config.GetConfigDir()); keyErr == nil {
							encryptedPrivateKey = key
						}
						if _, err := security.MigrateLegacyReportPlaintext(context.Background(), serverDB, currentKey, previousKey, publicKey, encryptedPrivateKey, cfg.Server.Security.InstallationSecret); err != nil {
							securityReportsRecoveryFailed = true
							slog.Error("Legacy security report migration failed; encrypted data access is disabled", "err", err)
						}
					}
					if !securityReportsRecoveryFailed {
						if _, err := owner.ReencryptTokenCopies(context.Background(), serverDB, previousKey, currentKey); err != nil {
							securityReportsRecoveryFailed = true
							slog.Error("Owner token encryption recovery failed", "err", err)
						}
						if !securityReportsRecoveryFailed {
							if _, err := security.ReencryptAESReportData(context.Background(), serverDB, currentKey, previousKey); err != nil {
								securityReportsRecoveryFailed = true
								slog.Error("Security report encryption recovery failed", "err", err)
							}
						}
						if !securityReportsRecoveryFailed {
							if _, err := security.ReencryptQRShortlinks(context.Background(), serverDB, currentKey, previousKey); err != nil {
								securityReportsRecoveryFailed = true
								slog.Error("QR short-link encryption recovery failed", "err", err)
							}
						}
						if !securityReportsRecoveryFailed {
							changed, err := cfg.ReencryptDNSCredentials(currentKey, previousKey)
							if err != nil {
								securityReportsRecoveryFailed = true
								slog.Error("DNS credential encryption recovery failed", "err", err)
							} else if changed {
								if err := cfg.SaveServerConfigToFile(config.GetConfigPath()); err != nil {
									securityReportsRecoveryFailed = true
									slog.Error("DNS credential encryption recovery could not be persisted", "err", err)
								}
							}
						}
					}
				}
			}
			if !securityReportsRecoveryFailed {
				var publicKey string
				if key, keyErr := security.LoadPublicKey(config.GetConfigDir()); keyErr == nil {
					publicKey = key
				}
				var encryptedPrivateKey string
				if key, keyErr := security.LoadEncryptedPrivateKey(config.GetConfigDir()); keyErr == nil {
					encryptedPrivateKey = key
				}
				previousKey, _, previousErr := security.EnsurePreviousEncryptionKey(context.Background(), dbMgr.ServerDB(), cfg.Server.Security.EncryptionKey, cfg.Server.Security.EncryptionKeyPrevious, cfg.Server.Security.EncryptionKeyPreviousExpires)
				if previousErr != nil {
					securityReportsRecoveryFailed = true
					slog.Error("Previous encryption key could not be loaded", "err", previousErr)
				}
				migrated, migrationErr := security.MigrateLegacyReportPlaintext(context.Background(), dbMgr.ServerDB(), cfg.Server.Security.EncryptionKey, previousKey, publicKey, encryptedPrivateKey, cfg.Server.Security.InstallationSecret)
				if migrationErr != nil {
					securityReportsRecoveryFailed = true
					slog.Error("Legacy security report migration failed; report submissions are disabled", "err", migrationErr)
				} else if migrated > 0 {
					slog.Info("legacy security report plaintext encrypted", "reports", migrated)
				}
				if !securityReportsRecoveryFailed {
					if created, thanksErr := security.MigrateSecurityThanks(context.Background(), dbMgr.ServerDB()); thanksErr != nil {
						securityReportsRecoveryFailed = true
						slog.Error("Security acknowledgment migration failed; report submissions are disabled", "err", thanksErr)
					} else if created > 0 {
						slog.Info("legacy disclosed security reports added to acknowledgments", "reports", created)
					}
				}
				if !securityReportsRecoveryFailed && encryptionRotationPending {
					auditManager := logging.NewManagerWithAuditFilename(config.GetLogDir(), config.AuditLogFilename(cfg))
					if audit := auditManager.Audit(); audit != nil {
						audit.LogEvent(logging.AuditActionEncryptionKeyRotated, logging.AuditCategorySecurity, logging.AuditSeverityCritical, logging.AuditActor{Type: "system", Username: "system"}, &logging.AuditTarget{Type: "secret", Name: "encryption_key"}, "success", map[string]interface{}{"recovered": true}, encryptionRotationReason)
					}
					if err := auditManager.Close(); err != nil {
						slog.Warn("close encryption rotation audit logger", "err", err)
					}
					if err := security.CompleteEncryptionKeyRotation(context.Background(), dbMgr.ServerDB()); err != nil {
						securityReportsRecoveryFailed = true
						slog.Error("Encryption key recovery marker could not be cleared; encrypted data access is disabled", "err", err)
					}
				}
			}
			if serverDB := dbMgr.ServerDB(); serverDB != nil {
				cfg.OnReload(func(reloaded *config.ServerConfig) {
					if err := reloaded.ImportLegacyAppSecrets(context.Background(), serverDB); err != nil {
						slog.Error("Failed to reload application secrets", "err", err)
					}
					if reloaded.ServerTokenRegenerated() {
						if _, err := database.EnsureCSRFSecret(context.Background(), serverDB, time.Now().UTC(), true); err != nil {
							slog.Error("CSRF secret rotation after server token regeneration failed", "err", err)
						}
					}
				})
			}
			if !securityReportsRecoveryFailed {
				var ownerErr error
				ownerMgr, ownerErr = owner.NewManagerWithDB(dbMgr.ServerDB(), cfg.Server.Security.EncryptionKey, cfg.Server.Tokens.MaxLinked)
				if ownerErr != nil {
					slog.Error("Owner token manager initialization failed", "err", ownerErr)
				} else if ownerErr = ownerMgr.EnsureSystemOwner(context.Background()); ownerErr != nil {
					slog.Error("System owner initialization failed", "err", ownerErr)
				} else if _, ownerErr = ownerMgr.BackfillTokenLast4(context.Background()); ownerErr != nil {
					slog.Error("Owner token display metadata migration failed", "err", ownerErr)
				} else {
					apiHandler.SetOwnerManager(ownerMgr)
				}
			}
		}
	}
	if schemaMigrationErr != nil && dbMgr != nil && dbMgr.ServerDB() != nil {
		ownerMgr, err = owner.NewManagerWithDB(dbMgr.ServerDB(), cfg.Server.Security.EncryptionKey, cfg.Server.Tokens.MaxLinked)
		if err != nil {
			slog.Error("Owner token manager initialization failed during schema migration outage", "err", err)
		} else if err = ownerMgr.EnsureSystemOwner(context.Background()); err != nil {
			slog.Error("System owner initialization failed during schema migration outage", "err", err)
		} else {
			apiHandler.SetOwnerManager(ownerMgr)
		}
	}
	if dbMgr != nil && dbMgr.ServerDB() != nil {
		if schemaMigrationErr == nil {
			if _, secretErr := database.EnsureCSRFSecret(context.Background(), dbMgr.ServerDB(), time.Now().UTC(), cfg.ServerTokenRegenerated()); secretErr != nil {
				slog.Error("CSRF secret initialization or rotation failed", "error", secretErr)
			}
		}
		secret, secretErr := database.EnsureSecret(context.Background(), dbMgr.ServerDB(), database.SecretInstallation)
		if secretErr != nil {
			rl.storageUnavailable.Store(true)
			slog.Error("rate-limit identity secret unavailable", "error", secretErr)
		} else {
			key, decodeErr := base64.StdEncoding.DecodeString(secret.Value)
			if decodeErr != nil {
				rl.storageUnavailable.Store(true)
				slog.Error("rate-limit identity secret is invalid", "error", decodeErr)
			} else if configureErr := rl.ConfigurePersistence(dbMgr.ServerDB(), key, rateLimitBackend, slog.Default()); configureErr != nil {
				slog.Error("rate-limit persistence initialization failed", "error", configureErr)
			}
		}
	} else {
		rl.storageUnavailable.Store(true)
		slog.Error("rate-limit persistence database unavailable")
	}
	if cacheType == "redis" || cacheType == "valkey" {
		if _, configured := cacheBackend.(cache.AtomicRateLimitCache); !configured {
			rl.SetCacheFallback()
		}
	}
	if tlsMgr != nil && dbMgr != nil && dbMgr.ServerDB() != nil {
		serverDB := dbMgr.ServerDB()
		if err := tlsMgr.SetDNSValidatedAtWriter(func(value string) error {
			return database.SetAppSecretValue(context.Background(), serverDB, database.SecretDNSValidatedAt, value)
		}); err != nil {
			slog.Error("Failed to persist DNS validation timestamp", "err", err)
		}
		lastProvider := cfg.Server.SSL.LetsEncrypt.DNSProvider
		lastCredentials := cloneStringMap(cfg.Server.SSL.LetsEncrypt.DNSCredentials)
		lastEncryptionKey := cfg.Server.Security.EncryptionKey
		cfg.OnReload(func(c *config.ServerConfig) {
			tlsMgr.SetEncryptionKey(c.Server.Security.EncryptionKey)
			letsencrypt := c.Server.SSL.LetsEncrypt
			if letsencrypt.DNSProvider != lastProvider || !sameDNSCredentials(lastCredentials, lastEncryptionKey, letsencrypt.DNSCredentials, c.Server.Security.EncryptionKey) {
				if err := database.DeleteAppSecretValue(context.Background(), serverDB, database.SecretDNSValidatedAt); err != nil {
					slog.Error("Failed to clear DNS validation timestamp", "err", err)
				}
				lastProvider = letsencrypt.DNSProvider
				lastCredentials = cloneStringMap(letsencrypt.DNSCredentials)
			}
			lastEncryptionKey = c.Server.Security.EncryptionKey
		})
	}

	// Per IDEA.md: privacy is the product — no admin web UI, no sessions,
	// no user accounts. Operator privilege is held by anyone with server.token.

	// Create metrics collector
	metrics := NewMetrics(cfg)
	aggregator.SetMetrics(metrics)
	if resultCache := aggregator.Cache(); resultCache != nil {
		resultCache.SetMetrics(metrics)
		metrics.SetCacheStatsProvider(func() (*cache.Stats, error) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			return resultCache.BackendStats(ctx)
		})
	}
	if dbMgr != nil {
		dbMgr.SetBusyObserver(metrics.RecordDBBusy)
		dbMgr.SetQueryObserver(func(operation, table string, duration time.Duration, err error) {
			metrics.RecordDBQuery(operation, table, duration)
			if err != nil {
				metrics.RecordDBError(operation, databaseMetricErrorType(err))
			}
		})
		if mode.IsDebugEnabled() && cfg.Server.Debug.LogQueries {
			dbMgr.SetQueryDiagnosticObserver(func(query, operation, table string, duration time.Duration, rows int64, err error) {
				if !mode.IsDebugEnabled() || !cfg.Server.Debug.LogQueries {
					return
				}
				fields := []any{"query", query, "operation", operation, "table", table,
					"duration_ms", duration.Milliseconds(), "rows", rows}
				if err != nil {
					fields = append(fields, "error_type", databaseMetricErrorType(err))
				}
				slog.Debug("database query", fields...)
			})
		}
		if db := dbMgr.ServerDB(); db != nil {
			metrics.SetDatabaseStatsProvider(db.Stats)
			if err := metrics.SetRequestStatsDB(context.Background(), db); err != nil {
				slog.Error("failed to load persisted request statistics", "err", err)
			}
		}
	}
	apiHandler.SetHealthMetrics(metrics)
	apiHandler.SetAuthMetrics(metrics)
	rl.SetMetrics(metrics)

	// Initialize i18n manager per AI.md PART 32
	i18nMgr, err := i18n.NewConfiguredManager(cfg.Server.I18n.DefaultLanguage, cfg.Server.I18n.SupportedLanguages)
	if err != nil {
		slog.Warn("i18n manager initialization failed, falling back to key passthrough", "err", err)
	} else {
		slog.Info("i18n translations loaded", "language_count", len(i18nMgr.SupportedLanguageCodes()))
		apiHandler.SetI18nManager(i18nMgr)
	}

	renderer = NewTemplateRenderer(cfg, i18nMgr)
	mw.SetTemplateRenderer(renderer)

	var alertMgr *alert.Manager
	if dbMgr != nil && dbMgr.ServerDB() != nil {
		alertMgr = alert.NewManagerWithDB(dbMgr.ServerDB(), cfg, aggregator, mailer)
	}

	// Create blocklist manager per AI.md PART 18
	blocklistMgr := security.NewBlocklistManagerWithSecurityDir(config.GetDataDir(), cfg.Data.SecurityDir, blocklistSources(cfg.Server.Security.ExtraSources))
	mw.SetBlocklistManager(blocklistMgr)
	if handler, exists := directMgr.GetHandler(direct.AnswerTypeSafe); exists {
		if safeHandler, ok := handler.(*direct.SafeHandler); ok {
			safeHandler.SetDomainBlacklistLookup(func(domain string) (bool, bool) {
				return blocklistMgr.IsBlockedDomain(domain), blocklistMgr.DomainCount() > 0
			})
		}
	}
	cfg.OnReload(func(c *config.ServerConfig) {
		blocklistMgr.SetSecurityDir(c.Data.SecurityDir)
		blocklistMgr.SetSources(blocklistSources(c.Server.Security.ExtraSources))
	})
	// Load any previously downloaded blocklists
	if err := blocklistMgr.LoadFromDisk(); err != nil {
		slog.Warn("blocklist load from disk failed", "err", err)
	}
	warmSecurityMetadataCache(context.Background(), cacheBackend, blocklistMgr, geoLookup)
	aggregator.SetBlockedDomainLookup(blocklistMgr.IsBlockedDomain)

	// Create CVE manager per AI.md PART 19.
	dataConfig := cfg.Data
	cveSource := strings.TrimSpace(dataConfig.CVE.Source)
	if cveSource == "" {
		cveSource = "https://nvd.nist.gov/feeds/json/cve/2.0"
	}
	cveMgr := security.NewCVEManagerWithSecurityDir(config.GetDataDir(), dataConfig.SecurityDir, []security.CVESource{{Name: "nvd", URL: cveSource}})
	cfg.OnReload(func(c *config.ServerConfig) {
		source := strings.TrimSpace(c.Data.CVE.Source)
		if source == "" {
			source = "https://nvd.nist.gov/feeds/json/cve/2.0"
		}
		cveMgr.SetSources([]security.CVESource{{Name: "nvd", URL: source}})
		if err := cveMgr.SetSecurityDir(c.Data.SecurityDir); err != nil {
			slog.Warn("CVE data reload after security directory change failed", "err", err)
		}
	})
	// Load any previously downloaded CVE data
	if err := cveMgr.LoadFromDisk(); err != nil {
		slog.Warn("CVE data load from disk failed", "err", err)
	}

	// Set debug accessor for cache per AI.md PART 6
	var resultCache *search.ResultCache
	if aggregator != nil {
		resultCache = aggregator.Cache()
	}

	// Set debug accessor for db per AI.md PART 6
	var serverDB *database.DB
	if dbMgr != nil && dbMgr.ServerDB() != nil {
		serverDB = dbMgr.ServerDB()
	}

	s := &Server{
		config:                 cfg,
		publicIPProviders:      providers,
		registry:               registry,
		aggregator:             aggregator,
		cacheBackend:           cacheBackend,
		rateLimitBackend:       rateLimitBackend,
		cacheProbeBackend:      cacheProbeBackend,
		cacheProbeStore:        cacheProbeStore,
		cacheProbeBackendOwned: cacheProbeBackendOwned,
		middleware:             mw,
		rateLimiter:            rl,
		csrf:                   csrf,
		renderer:               renderer,
		brandingAssets:         newBrandingAssetStore(config.GetDataDir(), config.GetConfigDir(), config.GetCacheDir()),
		apiHandler:             apiHandler,
		torService:             torSvc,
		bangManager:            bangMgr,
		widgetManager:          widgetMgr,
		trackingFetcher:        trackingFetcher,
		logManager:             logMgr,
		tlsManager:             tlsMgr,
		instantManager:         instantMgr,
		directManager:          directMgr,
		geoipLookup:            geoLookup,
		mailer:                 mailer,
		// scheduler is initialized below after Server creation
		metrics:          metrics,
		dbManager:        dbMgr,
		alertManager:     alertMgr,
		ownerManager:     ownerMgr,
		blocklistManager: blocklistMgr,
		cveManager:       cveMgr,
		i18nManager:      i18nMgr,
		i2pManager:       i2pMgr,
		// Debug accessors per AI.md PART 6
		cache: resultCache,
		db:    serverDB,
	}
	if dbMgr != nil {
		dbMgr.SetMirrorEventHandler(func(event string, cause error, replayedWrites, conflicts int) {
			details := map[string]interface{}{"replayed_writes": replayedWrites, "conflicts": conflicts}
			severity := logging.AuditSeverityInfo
			outcome := "success"
			var outageDuration time.Duration
			var outageSince time.Time
			switch event {
			case "database.degraded":
				severity = logging.AuditSeverityError
				outcome = "failure"
				s.databaseFailureMu.Lock()
				s.databaseMirrorSince = time.Now().UTC()
				s.databaseFailureMu.Unlock()
				details["reason"] = "remote database unavailable"
			case "database.recovered":
				s.databaseFailureMu.Lock()
				if !s.databaseMirrorSince.IsZero() {
					outageSince = s.databaseMirrorSince
					outageDuration = time.Since(s.databaseMirrorSince)
				}
				s.databaseMirrorSince = time.Time{}
				s.databaseFailureMu.Unlock()
				details["outage_duration"] = outageDuration.Round(time.Second).String()
			}
			if s.logManager != nil {
				if audit := s.logManager.Audit(); audit != nil {
					audit.LogEvent(logging.AuditAction(event), logging.AuditCategorySystem, severity, logging.AuditActor{Type: "system", Username: "system"}, &logging.AuditTarget{Type: "database", Name: "primary"}, outcome, details, "")
				}
			}
			if mailer := s.currentMailer(); mailer != nil {
				switch event {
				case "database.degraded":
					if sendErr := mailer.SendDatabaseError(cause, time.Now().UTC()); sendErr != nil {
						slog.Error("database outage notification failed", "err", sendErr)
					}
				case "database.recovered":
					if sendErr := mailer.SendDatabaseRecovered(outageSince, outageDuration, replayedWrites, conflicts); sendErr != nil {
						slog.Error("database recovery notification failed", "err", sendErr)
					}
				}
			}
			s.refreshHealthResponseSnapshot()
		})
		dbMgr.StartMirrorSync(context.Background())
	}
	mw.SetI2PRelayResolver(func(r *http.Request) bool {
		return s.i2pManager != nil && s.i2pManager.IsEepsiteConn(r.RemoteAddr)
	})
	mw.SetRateIdentityResolver(func(r *http.Request) string {
		token, ok := extractBearerToken(r)
		if !ok {
			return ""
		}
		if ValidateOperatorToken(r, cfg) {
			return "bearer:" + token
		}
		if manager := s.currentOwnerManager(); manager != nil {
			resolve := manager.Resolve
			if r.Method == http.MethodHead || isHEADOnlyRequest(r) {
				resolve = manager.ResolveReadOnly
			}
			if _, err := resolve(r.Context(), token); err == nil {
				return "bearer:" + token
			}
		}
		return ""
	})
	apiHandler.SetStrictRateLimit(func(r *http.Request) (bool, time.Duration, map[string]any) {
		identity := "ip:" + mw.clientIdentity(r)
		if token, ok := extractBearerToken(r); ok {
			if manager := s.currentOwnerManager(); manager != nil {
				resolve := manager.Resolve
				if r.Method == http.MethodHead || swagger.IsHeadOnlyRequest(r) {
					resolve = manager.ResolveReadOnly
				}
				if ownerIdentity, resolveErr := resolve(r.Context(), token); resolveErr == nil {
					identity = "owner:" + ownerIdentity.OwnerID
				}
			}
		}
		allowed, retry := rl.AllowStrict(identity)
		limits := rl.currentConfig()
		if limits == nil {
			return allowed, retry, nil
		}
		return allowed, retry, rl.debugContext(identity, "strict", limits.Strict.Requests, limits.Strict.Window, retry)
	})
	apiHandler.SetAuthFailureRecorder(func(r *http.Request) (bool, time.Duration) {
		allowed, retry := s.recordAuthFailure(r)
		if tokenHash, ok := rejectedCLITokenHash(r); ok && s.logManager != nil {
			s.logManager.Audit().LogEventQuiet(logging.AuditAction("cli.token_rejected"), logging.AuditCategorySecurity, logging.AuditSeverityWarning,
				logging.AuditActor{Type: "anonymous", IP: httputil.GetClientIP(r)}, nil, "failure",
				map[string]interface{}{"token_prefix_sha256": tokenHash}, "")
		}
		return allowed, retry
	})
	if schemaMigrationErr != nil || databaseInitializationErr != nil {
		s.schemaMigrationFailed.Store(true)
		s.schemaMigrationSince.Store(time.Now().UTC().UnixNano())
	}
	if databaseInitializationErr != nil {
		s.databaseInitializationFailed.Store(true)
	}
	s.securityReportsRecoveryFailed.Store(securityReportsRecoveryFailed)
	if cfg.Server.MaintenanceMode {
		s.reportedMaintenanceSince.Store(time.Now().UTC().UnixNano())
	}
	if s.maintenanceActive() {
		reason := s.maintenanceReason()
		if cfg.Server.MaintenanceMode && !s.schemaMigrationFailed.Load() {
			reason = "operator"
		}
		s.recordMaintenanceEntry(reason)
	}
	var priorMaintenanceMode atomic.Bool
	priorMaintenanceMode.Store(cfg.Server.MaintenanceMode)
	cfg.OnReload(func(reloaded *config.ServerConfig) {
		current := reloaded.Server.MaintenanceMode
		previous := priorMaintenanceMode.Swap(current)
		if current && !previous {
			s.reportedMaintenanceSince.Store(time.Now().UTC().UnixNano())
			s.recordMaintenanceEntry("operator")
		} else if !current && previous {
			s.reportedMaintenanceSince.Store(0)
			status := s.buildHealthInfoSnapshot().Status
			if status != "healthy" {
				status = "degraded"
			}
			s.completeMaintenanceRecovery("operator_restart", status, true)
		}
	})
	cfg.OnReload(func(reloaded *config.ServerConfig) {
		var next *email.Mailer
		if strings.TrimSpace(reloaded.Server.FQDN) == "" {
			slog.Warn("Email disabled because server FQDN is empty", "email.configured", false)
		} else {
			globalIPv4, _ := s.GetPublicIP()
			candidate, configured, bootstrapErr := email.BootstrapMailer(reloaded, globalIPv4)
			if !configured {
				if bootstrapErr != nil {
					slog.Warn("SMTP unavailable after configuration reload; email notifications disabled", "email.configured", false, "err", bootstrapErr)
				} else {
					slog.Warn("SMTP not configured after configuration reload; email notifications disabled", "email.configured", false)
				}
			} else {
				if bootstrapErr != nil {
					slog.Warn("detected SMTP settings could not be persisted", "err", bootstrapErr)
				}
				candidate.SetI2PAddress(s.I2PAddress())
				next = candidate
				slog.Info("Email mailer configured after configuration reload", "email.configured", true, "smtp_host", reloaded.Server.Notifications.Email.SMTP.Host, "smtp_port", reloaded.Server.Notifications.Email.SMTP.Port)
			}
		}
		s.replaceMailer(next)
		email.SetDefaultMailer(next)
	})
	s.rebuildHealthRegistry()
	cfg.OnReload(func(*config.ServerConfig) {
		s.rebuildHealthRegistry()
	})
	s.notifyManager = notify.NewManager(func() *config.ServerConfig { return s.config }, nil, nil)
	s.middleware.SetNotificationManager(s.notifyManager)

	// Share contact delivery and captcha validation with the REST API.
	s.apiHandler.SetContactSubmitter(s)
	s.apiHandler.SetContactCaptchaProvider(s)
	s.apiHandler.SetSecurityContactSubmitter(s)
	s.apiHandler.SetSecurityPagesProvider(s)
	s.apiHandler.SetPrivacyExtensionProvider(func(r *http.Request) string {
		return string(s.operatorHTML(r, "privacy"))
	})
	s.metrics.SetOwnerManager(ownerMgr)
	if s.config.Server.ImageProxy.Enabled {
		s.apiHandler.SetThumbnailRewriter(s.proxyImageURL)
	}

	// Set widget manager on API handler
	s.apiHandler.SetWidgetManager(widgetMgr)

	// Set instant answer manager on API handler
	s.apiHandler.SetInstantManager(instantMgr)

	// Set direct answer manager on API handler
	s.apiHandler.SetDirectManager(directMgr)

	// Set related searches provider on API handler
	s.relatedSearches = search.NewRelatedSearches()
	s.apiHandler.SetRelatedSearches(s.relatedSearches)
	s.apiHandler.SetAlertManager(alertMgr)
	s.apiHandler.SetGeoIPLookup(s.geoipLookup)
	s.apiHandler.SetBangManager(s.bangManager)

	// Initialize scheduler - ALWAYS RUNNING per AI.md PART 18
	// Use server.db for persistent task state if available
	var schedulerDB *database.DB
	if dbMgr != nil {
		schedulerDB = dbMgr.ServerDB()
	}
	if startScheduler {
		startSchedulerAfterBackupPreparation(backup.NewManager().PrepareScheduledBackup, func() {
			s.initScheduler(schedulerDB, true)
		})
	} else {
		s.initScheduler(schedulerDB, false)
	}
	s.apiHandler.SetHealthProvider(s)

	// Attach the scheduler health provider; task management is CLI-only.
	s.apiHandler.SetScheduler(s.scheduler)
	if s.logManager != nil {
		s.apiHandler.SetAuditLogger(s.logManager.Audit())
	}

	return s
}

func searchResultCachingEnabled(cacheType string) bool {
	return cacheType != "none"
}

// applyEngineConfiguration applies ranking and category settings before the
// enabled-engine snapshot is passed to the aggregator. Provider availability
// is automatic: built-ins remain active when omitted from config, while Reddit
// becomes active only when its required OAuth credentials are present.
func applyEngineConfiguration(registry *engine.Registry, engines map[string]config.EngineConfig) {
	for _, registered := range registry.GetAll() {
		configured, ok := engines[registered.Name()]
		engineConfig := registered.GetConfig()
		engineConfig.Enabled = registered.Name() != "reddit" || redditCredentialsConfigured(configured, ok)
		engineConfig.ProxyChain = ""
		if !ok {
			continue
		}
		engineConfig.ProxyChain = strings.TrimSpace(configured.ProxyChain)
		engineConfig.Priority = configured.Priority
		if configured.Categories != nil {
			engineConfig.Categories = append([]string(nil), configured.Categories...)
		}
	}

	applyEngineCredentials(registry, engines)
}

func applyOutboundProxyChains(configured map[string]config.SOCKS5ProxyChainConfig) {
	dialers := make(map[string]proxy.ContextDialer, len(configured))
	for name, chain := range configured {
		hops := make([]proxychain.Hop, 0, len(chain.Hops))
		for _, hop := range chain.Hops {
			hops = append(hops, proxychain.Hop{
				Address: hop.Address, Username: hop.Username, Password: hop.Password,
			})
		}
		dialer, err := proxychain.NewSOCKS5Chain(hops)
		if err != nil {
			slog.Error("outbound SOCKS5 proxy chain is unavailable", "chain", name, "error", err)
			continue
		}
		dialers[name] = dialer
	}
	engine.SetOutboundProxyChains(dialers)
}

func engineProxyChainMap(engines map[string]config.EngineConfig) map[string]string {
	chains := make(map[string]string, len(engines))
	for name, engineConfig := range engines {
		chains[name] = strings.TrimSpace(engineConfig.ProxyChain)
	}
	return chains
}

func redditCredentialsConfigured(configured config.EngineConfig, present bool) bool {
	return present && strings.TrimSpace(configured.ClientID) != "" &&
		strings.TrimSpace(configured.ClientSecret) != "" &&
		strings.TrimSpace(configured.ContactUsername) != ""
}

// applyEngineCredentials copies operator-configured credentials (API keys, OAuth
// client_id/client_secret, contact email) from the merged `engines:` config onto
// the matching registered engine's model.EngineConfig.Settings map, so engines that
// support authenticated/higher-rate-limit access can read them at search time.
func applyEngineCredentials(registry *engine.Registry, engines map[string]config.EngineConfig) {
	for name, ov := range engines {
		eng, err := registry.GetSearchEngine(name)
		if err != nil {
			continue
		}

		mc := eng.GetConfig()
		if mc.Settings == nil {
			mc.Settings = make(map[string]interface{})
		}
		if ov.APIKey != "" {
			mc.Settings["api_key"] = ov.APIKey
		}
		if ov.ClientID != "" {
			mc.Settings["client_id"] = ov.ClientID
		}
		if ov.ClientSecret != "" {
			mc.Settings["client_secret"] = ov.ClientSecret
		}
		if ov.ContactEmail != "" {
			mc.Settings["contact_email"] = ov.ContactEmail
		}
		if ov.ContactUsername != "" {
			mc.Settings["contact_username"] = ov.ContactUsername
		}
	}
}

// TorAddress returns the active .onion address, or empty string if Tor is not running.
// Per AI.md PART 31: available after StartHTTPServer signals readyCh.
func (s *Server) TorAddress() string {
	if s.torService == nil {
		return ""
	}
	var address string
	if s.torService.IsStarting() {
		address = s.torService.GetOnionAddress()
	} else if s.torService.IsRunning() {
		address = s.torService.GetOnionAddress()
	}
	if address != "" {
		s.torService.MarkAddressDisplayed()
	}
	return address
}

// I2PAddress returns the persisted eepsite address without waiting for startup.
func (s *Server) I2PAddress() string {
	if s.i2pManager == nil {
		return ""
	}
	address := s.i2pManager.EepsiteAddress()
	if address != "" {
		s.i2pManager.MarkAddressDisplayed()
		if mailer := s.currentMailer(); mailer != nil {
			mailer.SetI2PAddress(address)
		}
	}
	return address
}

// WaitForOverlayAddresses waits briefly for identities to reach the startup banner.
func (s *Server) WaitForOverlayAddresses(timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		pending := false
		if s.torService != nil && s.torService.IsStarting() && s.torService.GetOnionAddress() == "" {
			pending = true
		}
		if s.i2pManager != nil {
			state := s.i2pManager.LifecycleState()
			if (state == "starting" || state == "building") && s.i2pManager.EepsiteAddress() == "" {
				pending = true
			}
		}
		if !pending {
			return
		}
		select {
		case <-deadline.C:
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) logI2PAddressWhenAvailable() {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if address := s.i2pManager.EepsiteAddressFromDisk(); address != "" {
			if mailer := s.currentMailer(); mailer != nil {
				mailer.SetI2PAddress(address)
			}
			timer := time.NewTimer(5 * time.Second)
			select {
			case <-timer.C:
				s.i2pManager.LogAddressOnce(address)
			case <-s.i2pManager.Done():
				timer.Stop()
			}
			return
		}
		state := s.i2pManager.LifecycleState()
		if state != "starting" && state != "building" {
			return
		}
		select {
		case <-s.i2pManager.Done():
			return
		case <-ticker.C:
		}
	}
}

// SetPreboundListeners supplies sockets bound during privileged startup. The
// server consumes them by configured port after the process drops privileges.
func (s *Server) SetPreboundListeners(listeners map[int]net.Listener, redirect net.Listener) {
	s.preboundListeners = listeners
	s.preboundRedirect = redirect
}

func (s *Server) listen(port int, addr string) (net.Listener, error) {
	if listener, ok := s.preboundListeners[port]; ok {
		delete(s.preboundListeners, port)
		return listener, nil
	}
	return netutil.ListenTCP(s.config.Server.Address, port)
}

// StartHTTPServer starts the server and signals readyCh once the TCP socket is bound.
// Per AI.md PART 8 step 17-18: Tor starts first (inside here), then HTTP binds, then readyCh is closed.
// readyCh must be a buffered channel (capacity ≥ 1) or nil to skip the signal.
// The call blocks until shutdown — run it in a goroutine.
func (s *Server) StartHTTPServer(readyCh chan<- struct{}) error {
	s.startSchemaMigrationRetry()
	// PID file is already written by main.go per AI.md PART 8 step 12
	// Do not create a duplicate PID file here

	// Step 17: Start Tor (before HTTP binds — per AI.md PART 8 startup sequence)
	torBackendPort := 0
	if s.torService != nil {
		backendReady, done := s.torService.StartTorServiceAsync()
		select {
		case torBackendPort = <-backendReady:
			go func() {
				if err := <-done; err != nil {
					slog.Warn("Tor service start failed", "err", err)
				}
			}()
		case err := <-done:
			if err != nil {
				slog.Warn("Tor service start failed", "err", err)
			}
		}
	}
	// Record the PROXY-protocol backend port so middleware and metrics can
	// identify hidden-service requests and key them on the Tor circuit ID
	// (AI.md PART 12 lines 16098/16109, PART 31 backend-listener rules).
	if s.metrics != nil {
		s.metrics.SetTorBackendPort(torBackendPort)
	}
	s.torBackendPort.Store(int64(torBackendPort))
	// Share the live backend port and the circuit-ID resolver with the
	// middleware so hidden-service requests are keyed on tor:{circuit_id}
	// instead of the loopback peer (AI.md PART 12 lines 16097-16109).
	setMiddlewareTorBackendPort(&s.torBackendPort)
	setMiddlewareCircuitResolver(func(r *http.Request) string {
		return s.torIdentity(r)
	})
	// I2P provider startup and tunnel construction run in the background so
	// network bootstrap never delays the HTTP listener.
	if s.i2pManager != nil {
		go func() {
			if err := s.i2pManager.StartI2PService(); err != nil {
				slog.Warn("I2P eepsite start failed", "err", err)
				return
			}
			go s.i2pManager.Monitor()
		}()
		go s.logI2PAddressWhenAvailable()
	}

	// Scheduler is already started by initScheduler() per AI.md PART 18
	// The scheduler is ALWAYS RUNNING - no enable/disable check needed

	// Setup routes
	mux := s.databaseSyncMiddleware(s.Handler())

	// Resolve HTTP port (0 means random port in 64xxx range)
	httpPort := s.config.Server.GetHTTPPort()
	if httpPort != s.config.Server.Port {
		s.config.Server.Port = httpPort
	}

	s.startTime = time.Now()

	// HTTPS configurations must never silently fall back to plaintext HTTP
	// when their certificate is unavailable.
	tlsEnabled := s.tlsManager != nil && s.tlsManager.IsEnabled()
	if err := validateTLSListenerCertificate(s.tlsManager, requiresTLSListener(s.config)); err != nil {
		return err
	}
	// Check for dual port mode
	if s.config.Server.IsDualPortMode() && tlsEnabled {
		if httpPort == 0 {
			return s.startSinglePortMode(mux, s.config.Server.GetHTTPSPort(), readyCh, false)
		}
		return s.startDualPortMode(mux, httpPort, readyCh)
	}

	// Single port mode
	return s.startSinglePortMode(mux, httpPort, readyCh, httpPort != 443)
}

func (s *Server) databaseSyncMiddleware(next http.Handler) http.Handler {
	return databaseSyncMiddlewareFor(s, next, func() bool {
		return s != nil && s.dbManager != nil && s.dbManager.ServerDB() != nil && s.dbManager.ServerDB().IsMirrorSyncing()
	})
}

func databaseSyncMiddlewareFor(server *Server, next http.Handler, mirrorSyncing func() bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mirrorSyncing == nil || !mirrorSyncing() || !shouldBlockDuringDatabaseSync(r) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "5")
		if acceptsJSONError(r) {
			respondJSON(w, http.StatusServiceUnavailable, map[string]any{
				"ok": false, "error": "MAINTENANCE",
				"message": "The database is synchronizing. Please retry in a few seconds.",
				"details": map[string]string{"reason": "database_sync"},
			})
			return
		}
		server.handleError(w, r, http.StatusServiceUnavailable, "Maintenance", "The database is synchronizing. Please retry in a few seconds.")
	})
}

func shouldBlockDuringDatabaseSync(r *http.Request) bool {
	if r == nil {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	if r.Method != http.MethodPost {
		return true
	}
	path := r.URL.Path
	if path == "/server/preferences" || path == "/server/preferences/widgets" || path == "/server/preferences/sync" ||
		path == "/server/consent" || path == "/server/ccpa" || strings.HasSuffix(path, "/server/preferences") || strings.HasSuffix(path, "/server/preferences/widgets") {
		return false
	}
	return true
}

func (s *Server) overlayURLContext(next http.Handler) http.Handler {
	return overlayURLContextMiddleware(next, func() (string, string, bool, int, int, string) {
		torAddress := ""
		if s.torService != nil {
			torAddress = s.torService.GetOnionAddress()
		}
		i2pEnabled := s.config != nil && s.config.I2PEnabled()
		i2pAddress := ""
		if i2pEnabled && s.i2pManager != nil {
			i2pAddress = s.i2pManager.EepsiteAddressFromDisk()
		}
		httpPort, httpsPort := 0, 0
		baseURL := ""
		if s.config != nil {
			httpPort = s.config.Server.Port
			httpsPort = s.config.Server.HTTPSPort
			baseURL = effectiveBaseURL(s.config.Server.BaseURL)
		}
		return torAddress, i2pAddress, i2pEnabled, httpPort, httpsPort, baseURL
	})
}

func (s *Server) startNotifyWorkers() {
	if s.notifyManager == nil || s.notifyCancel != nil {
		return
	}
	workerCtx, cancel := context.WithCancel(context.Background())
	s.notifyCancel = cancel
	s.notifyManager.StartWebhookDelivery(workerCtx)
}

// startDualPortMode starts both HTTP and HTTPS servers on separate ports.
// Binds both sockets before signaling readyCh so the banner is shown only once both are live.
func (s *Server) startDualPortMode(mux http.Handler, httpPort int, readyCh chan<- struct{}) error {
	httpsPort := s.config.Server.GetHTTPSPort()

	httpAddr := netutil.JoinHostPort(s.config.Server.Address, strconv.Itoa(httpPort))
	httpsAddr := netutil.JoinHostPort(s.config.Server.Address, strconv.Itoa(httpsPort))

	// Bind HTTP socket
	httpLn, err := s.listen(httpPort, httpAddr)
	if err != nil {
		return fmt.Errorf("HTTP listen error: %w", err)
	}

	// Bind HTTPS socket
	httpsLn, err := s.listen(httpsPort, httpsAddr)
	if err != nil {
		return fmt.Errorf("HTTPS listen error: %w", errors.Join(err, httpLn.Close()))
	}

	// HTTP-01 ACME challenges arrive on the cleartext listener, so install the
	// challenge handler there and leave HTTPS to serve the issued certificate.
	httpHandler := s.dualPortHTTPHandler(mux, httpsPort)
	if s.tlsManager != nil && s.config.Server.SSL.LetsEncrypt.Enabled {
		httpHandler = s.tlsManager.GetHTTPChallengeHandler(httpHandler)
	}
	// Create HTTP server
	// Timeouts come from server.yml server.limits (AI.md "Request Limits"),
	// defaulting to 30s/30s/120s. WriteTimeout must stay >= the search
	// aggregator timeout or net/http resets the connection mid-request
	// instead of the aggregator returning a proper error response.
	s.httpServer = &http.Server{
		Addr:         httpAddr,
		Handler:      httpHandler,
		ReadTimeout:  s.config.Server.Limits.GetReadTimeout(),
		WriteTimeout: s.config.Server.Limits.GetWriteTimeout(),
		IdleTimeout:  s.config.Server.Limits.GetIdleTimeout(),
	}

	// Create HTTPS server
	httpsHandler := mux
	s.httpsServer = &http.Server{
		Addr:         httpsAddr,
		Handler:      httpsHandler,
		ReadTimeout:  s.config.Server.Limits.GetReadTimeout(),
		WriteTimeout: s.config.Server.Limits.GetWriteTimeout(),
		IdleTimeout:  s.config.Server.Limits.GetIdleTimeout(),
	}
	if s.tlsManager != nil {
		s.httpsServer.TLSConfig = s.tlsManager.GetTLSConfig()
	}

	// Both sockets bound — signal readiness before blocking
	s.startNotifyWorkers()
	if readyCh != nil {
		close(readyCh)
	}

	httpServe := func(server *http.Server, listener net.Listener) error {
		return server.Serve(listener)
	}
	httpsServe := func(server *http.Server, listener net.Listener) error {
		return server.ServeTLS(listener, "", "")
	}
	s.httpServerReload = startReloadableHTTPServer(httpLn, s.httpServer, httpServe)
	s.httpsServerReload = startReloadableHTTPServer(httpsLn, s.httpsServer, httpsServe)
	s.config.OnReload(func(reloaded *config.ServerConfig) {
		s.UpdateConfig(reloaded)
		mux = s.rebuildHTTPHandler()
		httpsHandler = mux
		httpHandler = s.dualPortHTTPHandler(mux, httpsPort)
		if s.tlsManager != nil && reloaded.Server.SSL.LetsEncrypt.Enabled {
			httpHandler = s.tlsManager.GetHTTPChallengeHandler(httpHandler)
		}
		s.httpServerReload.Replace(newHTTPServer(httpAddr, httpHandler, nil, reloaded), httpServe)
		s.httpsServerReload.Replace(newHTTPServer(httpsAddr, httpsHandler, s.tlsManager.GetTLSConfig(), reloaded), httpsServe)
	})
	result := make(chan error, 2)
	go func() { result <- waitReloadableHTTPServer(s.httpServerReload) }()
	go func() { result <- waitReloadableHTTPServer(s.httpsServerReload) }()
	if err := <-result; err != nil {
		s.removePIDFile()
		return fmt.Errorf("dual port server error: %w", err)
	}
	return nil
}

// startSinglePortMode starts server on a single port (HTTP or HTTPS).
// Binds the socket via net.Listen first, then signals readyCh so the banner
// is shown only after the port is actually accepting connections.
func (s *Server) startSinglePortMode(mux http.Handler, port int, readyCh chan<- struct{}, startAutoTLSRedirect bool) error {
	addr := netutil.JoinHostPort(s.config.Server.Address, strconv.Itoa(port))

	s.httpServer = &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  s.config.Server.Limits.GetReadTimeout(),
		WriteTimeout: s.config.Server.Limits.GetWriteTimeout(),
		IdleTimeout:  s.config.Server.Limits.GetIdleTimeout(),
	}

	if s.tlsManager != nil && s.tlsManager.IsEnabled() {
		s.httpServer.TLSConfig = s.tlsManager.GetTLSConfig()

		// Bind the TLS socket before signaling readiness
		ln, err := s.listen(port, addr)
		if err != nil {
			return fmt.Errorf("server listen error: %w", err)
		}

		// Start HTTP->HTTPS redirect server on port 80 if configured
		if startAutoTLSRedirect && s.config.Server.SSL.AutoTLS {
			redirectAddr := netutil.JoinHostPort(s.config.Server.Address, "80")
			redirectHandler := ssl.HTTPSRedirectHandler(port)
			if s.config.Server.SSL.LetsEncrypt.Enabled {
				redirectHandler = s.tlsManager.GetHTTPChallengeHandler(redirectHandler)
			}
			if s.preboundRedirect != nil {
				s.redirectServer = ssl.StartHTTPSRedirectListenerWithHandler(s.preboundRedirect, port, redirectHandler)
				s.preboundRedirect = nil
			} else {
				s.redirectServer = ssl.StartHTTPSRedirectWithHandler(redirectAddr, port, redirectHandler)
			}
		}

		// Socket is bound — signal readiness
		s.startNotifyWorkers()
		if readyCh != nil {
			close(readyCh)
		}

		serve := func(server *http.Server, listener net.Listener) error {
			return server.ServeTLS(listener, "", "")
		}
		s.httpServerReload = startReloadableHTTPServer(ln, s.httpServer, serve)
		s.config.OnReload(func(reloaded *config.ServerConfig) {
			s.UpdateConfig(reloaded)
			mux = s.rebuildHTTPHandler()
			next := newHTTPServer(addr, mux, nil, reloaded)
			next.TLSConfig = s.tlsManager.GetTLSConfig()
			s.httpServerReload.Replace(next, serve)
		})
		if err := waitReloadableHTTPServer(s.httpServerReload); err != nil {
			s.removePIDFile()
			return fmt.Errorf("server error: %w", err)
		}
	} else {
		ln, err := s.listen(port, addr)
		if err != nil {
			return fmt.Errorf("server listen error: %w", err)
		}

		// Socket is bound — signal readiness
		s.startNotifyWorkers()
		if readyCh != nil {
			close(readyCh)
		}

		serve := func(server *http.Server, listener net.Listener) error {
			return server.Serve(listener)
		}
		s.httpServerReload = startReloadableHTTPServer(ln, s.httpServer, serve)
		s.config.OnReload(func(reloaded *config.ServerConfig) {
			s.UpdateConfig(reloaded)
			mux = s.rebuildHTTPHandler()
			s.httpServerReload.Replace(newHTTPServer(addr, mux, nil, reloaded), serve)
		})
		if err := waitReloadableHTTPServer(s.httpServerReload); err != nil {
			s.removePIDFile()
			return fmt.Errorf("server error: %w", err)
		}
	}

	return nil
}

func newHTTPServer(addr string, handler http.Handler, tlsConfig *tls.Config, configuration *config.ServerConfig) *http.Server {
	server := &http.Server{
		Addr:         addr,
		Handler:      handler,
		ReadTimeout:  configuration.Server.Limits.GetReadTimeout(),
		WriteTimeout: configuration.Server.Limits.GetWriteTimeout(),
		IdleTimeout:  configuration.Server.Limits.GetIdleTimeout(),
	}
	if tlsConfig != nil {
		server.TLSConfig = tlsConfig
	}
	return server
}

func (s *Server) startSchemaMigrationRetry() {
	if s == nil || s.dbManager == nil || !s.schemaMigrationFailed.Load() {
		return
	}
	s.schemaRetryStartOnce.Do(func() {
		interval, err := time.ParseDuration(s.config.Server.Maintenance.SelfHealing.RetryInterval)
		if err != nil || interval <= 0 {
			interval = 30 * time.Second
		}
		s.schemaRetry = database.StartRecoveryRetry(context.Background(), interval, s.config.Server.Maintenance.SelfHealing.MaxAttempts,
			func(ctx context.Context) error {
				if err := s.dbManager.Reconnect(); err != nil {
					return err
				}
				if err := database.InitSchema(ctx, s.dbManager); err != nil {
					return err
				}
				return s.dbManager.Probe(ctx)
			},
			func(attempt int, err error) {
				slog.Error("Database recovery retry failed", "attempt", attempt, "err", s.safeDatabaseRecoveryError(err))
			},
			func() error {
				reason := s.maintenanceReason()
				maintenanceSince := s.maintenanceStartedAt()
				manualMaintenance := s.config.Server.MaintenanceMode
				if err := s.recoverAfterSchemaMigration(); err != nil {
					return err
				}
				s.schemaMigrationFailed.Store(false)
				s.databaseInitializationFailed.Store(false)
				s.schemaMigrationSince.Store(0)
				if !manualMaintenance {
					s.reportedMaintenanceSince.Store(0)
					status := s.buildHealthInfoSnapshot().Status
					if status != "healthy" {
						status = "degraded"
					}
					s.completeMaintenanceRecovery("self_healing", status, true)
					slog.Info("Issue resolved, exiting maintenance mode", "reason", reason, "duration", time.Since(maintenanceSince).Round(time.Second))
				} else {
					slog.Info("Database recovery succeeded; operator maintenance mode remains enabled")
				}
				return nil
			},
		)
		go s.reportSchemaRecoveryExhaustion(s.schemaRetry)
	})
}

func (s *Server) safeDatabaseRecoveryError(err error) string {
	if err == nil {
		return "unknown database recovery error"
	}
	message := err.Error()
	if s.config == nil {
		return message
	}
	for _, secret := range []string{s.config.Database.Token} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "xxxxx")
			message = strings.ReplaceAll(message, url.QueryEscape(secret), "xxxxx")
		}
	}
	for _, value := range []string{s.config.Database.URL} {
		if parsed, parseErr := url.Parse(value); parseErr == nil && parsed != nil {
			if password, ok := parsed.User.Password(); ok && password != "" {
				message = strings.ReplaceAll(message, password, "xxxxx")
			}
			if token := parsed.Query().Get("authToken"); token != "" {
				message = strings.ReplaceAll(message, token, "xxxxx")
				message = strings.ReplaceAll(message, url.QueryEscape(token), "xxxxx")
			}
		}
	}
	return message
}

func (s *Server) reportSchemaRecoveryExhaustion(retry *database.SchemaRetry) {
	if retry == nil {
		return
	}
	<-retry.Done()
	if !retry.Exhausted() {
		return
	}
	attempts := retry.Attempts()
	reason := s.maintenanceReason()
	adminEmailConfigured := s.config != nil && strings.TrimSpace(s.config.Server.Contact.Admin.Email) != ""
	details := map[string]interface{}{"reason": reason, "attempts": attempts}
	if !adminEmailConfigured {
		details["notification"] = "not_sent"
		details["notification_reason"] = "contact.admin.email is not configured"
		slog.Error("self-healing exhaustion email not sent: contact.admin.email is not configured")
	}
	if audit := s.logManager.Audit(); audit != nil {
		audit.LogEvent(logging.AuditActionSelfHealingExhausted, logging.AuditCategorySystem, logging.AuditSeverityError, logging.AuditActor{Type: "system", Username: "system"}, nil, "failed", details, reason)
	}
	if !adminEmailConfigured {
		return
	}
	if mailer := s.currentMailer(); mailer != nil {
		if err := mailer.SendSelfHealingExhausted(reason, attempts, s.maintenanceStartedAt()); err != nil {
			if errors.Is(err, email.ErrAdminEmailNotConfigured) {
				slog.Error("self-healing exhaustion email not sent: contact.admin.email is not configured")
				return
			}
			slog.Error("self-healing exhaustion notification failed", "err", err)
		}
	}
}

func (s *Server) maintenanceReason() string {
	if s.databaseInitializationFailed.Load() {
		return "database_connection"
	}
	return "database_schema_migration"
}

func (s *Server) maintenanceStartedAt() time.Time {
	if value := s.schemaMigrationSince.Load(); value != 0 {
		return time.Unix(0, value).UTC()
	}
	if value := s.reportedMaintenanceSince.Load(); value != 0 {
		return time.Unix(0, value).UTC()
	}
	if !s.startTime.IsZero() {
		return s.startTime
	}
	return time.Now().UTC()
}

func (s *Server) recoverAfterSchemaMigration() error {
	s.schemaRecoveryMu.Lock()
	defer s.schemaRecoveryMu.Unlock()

	if s.dbManager == nil || s.dbManager.ServerDB() == nil {
		return errors.New("schema recovery has no server database")
	}
	ctx := context.Background()
	serverDB := s.dbManager.ServerDB()
	s.schemaRecoveryReloadOnce.Do(func() {
		s.config.OnReload(func(reloaded *config.ServerConfig) {
			if err := reloaded.ImportLegacyAppSecrets(context.Background(), serverDB); err != nil {
				slog.Error("Failed to reload application secrets", "err", err)
			}
		})
	})
	if err := security.RecoverPGPRotation(config.GetConfigDir(), serverDB); err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("PGP rotation recovery failed: %w", err)
	}
	if err := s.config.ImportLegacyAppSecrets(ctx, serverDB); err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("legacy application secret migration failed: %w", err)
	}
	if s.scheduler != nil {
		if err := s.scheduler.AttachDatabase(serverDB); err != nil {
			return fmt.Errorf("scheduler database recovery failed: %w", err)
		}
	}
	if s.metrics != nil {
		if err := s.metrics.SetRequestStatsDB(ctx, serverDB); err != nil {
			return fmt.Errorf("request statistics database recovery failed: %w", err)
		}
	}
	if s.currentAlertManager() == nil {
		manager := alert.NewManagerWithDB(serverDB, s.config, s.aggregator, s.currentMailer())
		s.setAlertManager(manager)
		s.apiHandler.SetAlertManager(manager)
	}

	currentKey, previousKey, _, rotationReason, rotationPending, err := security.ResumeEncryptionKeyRotation(ctx, serverDB, s.config.Server.Security.EncryptionKey)
	if err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("encryption key recovery failed: %w", err)
	}
	if currentKey != s.config.Server.Security.EncryptionKey {
		s.config.Server.Security.EncryptionKey = currentKey
	}
	if rotationPending {
		if err := s.config.SaveServerConfigToFile(config.GetConfigPath()); err != nil {
			s.securityReportsRecoveryFailed.Store(true)
			return fmt.Errorf("encryption key recovery could not be persisted: %w", err)
		}
	}

	var publicKey, encryptedPrivateKey string
	if key, err := security.LoadPublicKey(config.GetConfigDir()); err == nil {
		publicKey = key
	}
	if key, err := security.LoadEncryptedPrivateKey(config.GetConfigDir()); err == nil {
		encryptedPrivateKey = key
	}
	if _, err := security.MigrateLegacyReportPlaintext(ctx, serverDB, currentKey, previousKey, publicKey, encryptedPrivateKey, s.config.Server.Security.InstallationSecret); err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("legacy security report migration failed: %w", err)
	}
	if _, err := owner.ReencryptTokenCopies(ctx, serverDB, previousKey, currentKey); err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("owner token encryption recovery failed: %w", err)
	}
	if _, err := security.ReencryptAESReportData(ctx, serverDB, currentKey, previousKey); err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("security report encryption recovery failed: %w", err)
	}
	if _, err := security.ReencryptQRShortlinks(ctx, serverDB, currentKey, previousKey); err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("QR short-link encryption recovery failed: %w", err)
	}
	changed, err := s.config.ReencryptDNSCredentials(currentKey, previousKey)
	if err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("DNS credential encryption recovery failed: %w", err)
	}
	if changed {
		if err := s.config.SaveServerConfigToFile(config.GetConfigPath()); err != nil {
			s.securityReportsRecoveryFailed.Store(true)
			return fmt.Errorf("DNS credential encryption recovery could not be persisted: %w", err)
		}
	}

	previousKey, _, err = security.EnsurePreviousEncryptionKey(ctx, serverDB, s.config.Server.Security.EncryptionKey, s.config.Server.Security.EncryptionKeyPrevious, s.config.Server.Security.EncryptionKeyPreviousExpires)
	if err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("previous encryption key could not be loaded: %w", err)
	}
	if migrated, err := security.MigrateLegacyReportPlaintext(ctx, serverDB, s.config.Server.Security.EncryptionKey, previousKey, publicKey, encryptedPrivateKey, s.config.Server.Security.InstallationSecret); err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("legacy security report migration failed: %w", err)
	} else if migrated > 0 {
		slog.Info("legacy security report plaintext encrypted", "reports", migrated)
	}
	if created, err := security.MigrateSecurityThanks(ctx, serverDB); err != nil {
		s.securityReportsRecoveryFailed.Store(true)
		return fmt.Errorf("security acknowledgment migration failed: %w", err)
	} else if created > 0 {
		slog.Info("legacy disclosed security reports added to acknowledgments", "reports", created)
	}
	if rotationPending {
		auditManager := logging.NewManagerWithAuditFilename(config.GetLogDir(), config.AuditLogFilename(s.config))
		if audit := auditManager.Audit(); audit != nil {
			audit.LogEvent(logging.AuditActionEncryptionKeyRotated, logging.AuditCategorySecurity, logging.AuditSeverityCritical, logging.AuditActor{Type: "system", Username: "system"}, &logging.AuditTarget{Type: "secret", Name: "encryption_key"}, "success", map[string]interface{}{"recovered": true}, rotationReason)
		}
		if err := auditManager.Close(); err != nil {
			slog.Warn("close encryption rotation audit logger", "err", err)
		}
		if err := security.CompleteEncryptionKeyRotation(ctx, serverDB); err != nil {
			s.securityReportsRecoveryFailed.Store(true)
			return fmt.Errorf("encryption key recovery marker could not be cleared: %w", err)
		}
	}

	if s.currentOwnerManager() == nil {
		manager, err := owner.NewManagerWithDB(serverDB, s.config.Server.Security.EncryptionKey, s.config.Server.Tokens.MaxLinked)
		if err != nil {
			return fmt.Errorf("owner token manager initialization failed after database recovery: %w", err)
		}
		s.setOwnerManager(manager)
		s.apiHandler.SetOwnerManager(manager)
		s.metrics.SetOwnerManager(manager)
	}
	if err := s.currentOwnerManager().EnsureSystemOwner(ctx); err != nil {
		return fmt.Errorf("system owner initialization failed after database recovery: %w", err)
	}
	if _, err := s.currentOwnerManager().BackfillTokenLast4(ctx); err != nil {
		return fmt.Errorf("owner token display metadata migration failed: %w", err)
	}
	s.securityReportsRecoveryFailed.Store(false)
	return nil
}

// Shutdown gracefully shuts down the server with a context
func (s *Server) Shutdown(ctx context.Context) error {
	var shutdownErrors []error
	// Flag first per AI.md PART 13: healthz reports "shutting_down" (503)
	// from the moment draining begins.
	s.shuttingDown.Store(true)
	s.refreshHealthResponseSnapshot()
	if s.schemaRetry != nil {
		s.schemaRetry.StopSchemaRetries()
	}
	if s.logManager != nil {
		s.logManager.Server().Info("Server shutting down...")
	}
	if s.notifyCancel != nil {
		s.notifyCancel()
	}

	// Stop HTTP->HTTPS redirect server if running
	if s.redirectServer != nil {
		if err := s.redirectServer.Shutdown(ctx); err != nil {
			slog.Warn("failed to stop redirect server", "error", err)
			shutdownErrors = append(shutdownErrors, err)
			if closeErr := s.redirectServer.Close(); closeErr != nil {
				shutdownErrors = append(shutdownErrors, closeErr)
			}
		}
	}

	// Shutdown HTTPS server if running (dual port mode)
	if s.httpsServerReload != nil {
		if err := s.httpsServerReload.Shutdown(ctx); err != nil {
			slog.Error("HTTPS server shutdown error", "err", err)
			shutdownErrors = append(shutdownErrors, err)
		}
	} else if s.httpsServer != nil {
		if err := s.httpsServer.Shutdown(ctx); err != nil {
			slog.Error("HTTPS server shutdown error", "err", err)
			shutdownErrors = append(shutdownErrors, err)
			if closeErr := s.httpsServer.Close(); closeErr != nil {
				shutdownErrors = append(shutdownErrors, closeErr)
			}
		}
	}

	// Shutdown HTTP server
	if s.httpServerReload != nil {
		if err := s.httpServerReload.Shutdown(ctx); err != nil {
			slog.Error("HTTP server shutdown error", "err", err)
			shutdownErrors = append(shutdownErrors, fmt.Errorf("HTTP server shutdown: %w", err))
		}
	} else if s.httpServer != nil {
		if err := s.httpServer.Shutdown(ctx); err != nil {
			slog.Error("HTTP server shutdown error", "err", err)
			shutdownErrors = append(shutdownErrors, fmt.Errorf("HTTP server shutdown: %w", err))
			if closeErr := s.httpServer.Close(); closeErr != nil {
				shutdownErrors = append(shutdownErrors, closeErr)
			}
		}
	}

	// Finish draining requests before waiting for scheduler tasks or stopping
	// child services, so their grace periods cannot consume the HTTP deadline.
	if s.scheduler != nil {
		s.scheduler.StopTaskScheduler()
		slog.Info("Scheduler stopped")
	}
	if s.metrics != nil {
		s.metrics.StopMetricsCollection()
	}

	// Stop Tor service
	if s.torService != nil {
		s.torService.Shutdown()
	}

	// Stop the I2P eepsite manager per AI.md PART 31.2
	if s.i2pManager != nil {
		if err := s.i2pManager.Close(); err != nil {
			slog.Warn("failed to stop I2P service during shutdown", "error", err)
		}
	}

	if s.rateLimiter != nil {
		if err := s.rateLimiter.Close(); err != nil {
			slog.Error("rate-limit counter flush failed during shutdown", "err", err)
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.cacheProbeBackendOwned && s.cacheProbeStore != nil {
		if err := s.cacheProbeStore.Close(); err != nil {
			slog.Warn("failed to close cache probe backend", "err", err)
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.rateLimitBackend != nil && s.rateLimitBackend != s.cacheBackend {
		if err := s.rateLimitBackend.Close(); err != nil {
			slog.Warn("failed to close rate-limit cache backend", "err", err)
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.cacheBackend != nil {
		if err := s.cacheBackend.Close(); err != nil {
			slog.Warn("failed to close application cache backend", "err", err)
			shutdownErrors = append(shutdownErrors, err)
		}
	}

	// Close database connections
	if s.dbManager != nil {
		if s.metrics != nil {
			flushCtx, cancelFlush := context.WithTimeout(context.Background(), 5*time.Second)
			err := s.metrics.PersistRequestStats(flushCtx)
			cancelFlush()
			if err != nil {
				slog.Error("failed to persist request statistics during shutdown", "err", err)
				shutdownErrors = append(shutdownErrors, err)
			}
		}
		if err := s.dbManager.Close(); err != nil {
			slog.Error("Database close error", "err", err)
			shutdownErrors = append(shutdownErrors, err)
		}
	}

	if mailer := s.currentMailer(); mailer != nil {
		reason := "signal"
		if value := s.shutdownReason.Load(); value != nil {
			if configured, ok := value.(string); ok && configured != "" {
				reason = configured
			}
		}
		hostname, _ := os.Hostname()
		done := make(chan error, 1)
		go func() {
			done <- mailer.SendShutdown(hostname, config.Version, s.config.Server.Mode, reason)
		}()
		select {
		case err := <-done:
			if err != nil {
				slog.Warn("shutdown notification email failed", "err", err)
			}
		case <-time.After(5 * time.Second):
			slog.Warn("shutdown notification email timed out")
		}
	}

	// Close log files
	if s.logManager != nil {
		s.logManager.Server().Info("Server stopped gracefully")
		if err := s.logManager.Close(); err != nil {
			slog.Warn("failed to close log manager", "error", err)
			shutdownErrors = append(shutdownErrors, err)
		}
	}

	// Remove the PID file only after the listener, dependencies and child
	// processes have completed their shutdown path.
	s.removePIDFile()
	return errors.Join(shutdownErrors...)
}

// UpdateConfig updates the server configuration
func (s *Server) UpdateConfig(cfg *config.ServerConfig) {
	previousTrackingAPIKey := ""
	if s.config != nil {
		previousTrackingAPIKey = strings.TrimSpace(s.config.Search.Widgets.Tracking.APIKey)
	}
	s.config = cfg
	if s.trackingFetcher != nil {
		s.trackingFetcher.SetAPIKey(cfg.Search.Widgets.Tracking.APIKey)
	}
	if s.widgetManager != nil && previousTrackingAPIKey != strings.TrimSpace(cfg.Search.Widgets.Tracking.APIKey) {
		s.widgetManager.ClearCache()
	}
	var enabledEngines []search.Engine
	if s.registry != nil {
		enabledEngines = s.registry.GetEnabled()
	}
	cfg.Privacy.ThirdParty.Services = collectPrivacyThirdPartyServices(
		cfg.Privacy.ThirdParty.Services,
		enabledEngines,
		cfg.Server.Pages.Contact.Captcha,
		cfg.Search.Safe,
		cfg.Search.Widgets.Enabled && strings.TrimSpace(cfg.Search.Widgets.Tracking.APIKey) != "",
	)
	if s.apiHandler != nil {
		s.apiHandler.UpdateConfig(cfg)
	}
	slog.Info("Server configuration updated")
}

// SetShutdownReason records the reason used by the graceful shutdown email.
func (s *Server) SetShutdownReason(reason string) {
	s.shutdownReason.Store(reason)
}

// NotifyStartup sends the optional lifecycle email after startup output is
// complete.
func (s *Server) NotifyStartup(hostname string) {
	if s.logManager != nil && s.logManager.Audit() != nil {
		s.logManager.Audit().LogServerStarted(config.Version, hostname, s.config.Server.Mode)
	}
	s.completeOperatorRestartRecovery()
	if mailer := s.currentMailer(); mailer != nil {
		if err := mailer.SendStartup(hostname, config.Version, s.config.Server.Mode); err != nil {
			slog.Error("startup notification email failed", "err", err)
		}
	}
}

func (s *Server) reportDatabaseStatus(err error) {
	if s.config == nil || !s.config.Server.Notifications.DatabaseError.Enabled {
		return
	}
	cfg := s.config.Server.Notifications.DatabaseError
	threshold := cfg.Failures
	if threshold < 1 {
		threshold = 3
	}
	repeat := 24 * time.Hour
	if value := strings.TrimSpace(cfg.Repeat); value != "" {
		parsed, parseErr := time.ParseDuration(value)
		if parseErr == nil && parsed > 0 {
			repeat = parsed
		} else {
			slog.Warn("invalid database notification repeat interval, using default", "config_key", "server.notifications.database_error.repeat", "default", repeat.String())
		}
	}
	now := time.Now().UTC()
	s.databaseFailureMu.Lock()
	if err == nil {
		recovered := s.databaseFailureCount > 0
		s.databaseFailureSince = time.Time{}
		s.databaseFailureCount = 0
		s.databaseFailureNotified = time.Time{}
		s.databaseFailureMu.Unlock()
		if recovered {
			slog.Info("Database connection recovered")
		}
		return
	}
	if s.databaseFailureSince.IsZero() {
		s.databaseFailureSince = now
	}
	s.databaseFailureCount++
	since := s.databaseFailureSince
	shouldNotify := s.databaseFailureCount >= threshold && (s.databaseFailureNotified.IsZero() || now.Sub(s.databaseFailureNotified) >= repeat)
	if shouldNotify {
		s.databaseFailureNotified = now
	}
	failures := s.databaseFailureCount
	s.databaseFailureMu.Unlock()
	if failures < threshold {
		return
	}
	if shouldNotify {
		slog.Warn("database connection probe failed", "consecutive_failures", failures)
		if mailer := s.currentMailer(); mailer != nil {
			if sendErr := mailer.SendDatabaseError(err, since); sendErr != nil {
				slog.Error("database error notification failed")
			}
		}
	}
}

// NotifyUpdateInstalled sends the operator record after a staged update has
// successfully replaced the binary and the new process is ready.
func (s *Server) NotifyUpdateInstalled(previousVersion, newVersion string) {
	slog.Info("update installed", "previous_version", previousVersion, "new_version", newVersion)
	if s.logManager != nil && s.logManager.Audit() != nil {
		s.logManager.Audit().LogEvent(logging.AuditActionServerUpdated, logging.AuditCategorySystem, logging.AuditSeverityInfo, logging.AuditActor{Type: "system", Username: "system"}, nil, "success", map[string]interface{}{"previous_version": previousVersion, "new_version": newVersion}, "")
	}
	if mailer := s.currentMailer(); mailer != nil {
		if err := mailer.SendUpdateInstalled(previousVersion, newVersion); err != nil {
			slog.Error("failed to send update-installed notification", "err", err)
		}
	}
}

// NotifyUpdateFailed records a failed staged update after startup has created
// the audit logger and configured the notification mailer.
func (s *Server) NotifyUpdateFailed(version, reason string) {
	slog.Error("staged update failed", "version", version, "reason", reason)
	if s.logManager != nil && s.logManager.Audit() != nil {
		details := map[string]interface{}{}
		if version != "" {
			details["version"] = version
		}
		s.logManager.Audit().LogEvent(logging.AuditAction("update.failed"), logging.AuditCategorySystem, logging.AuditSeverityError, logging.AuditActor{Type: "system", Username: "system"}, nil, "failure", details, reason)
	}
	if mailer := s.currentMailer(); mailer != nil {
		stage := "replace"
		if strings.Contains(strings.ToLower(reason), "checksum") {
			stage = "checksum"
		}
		if err := mailer.SendUpdateFailed(version, stage, reason); err != nil {
			slog.Error("failed to send update-failed notification", "err", err)
		}
	}
}

// NotifyUpdateRollback records the ordered rollback audit events and sends the
// existing update_failed notification with version-only details.
func (s *Server) NotifyUpdateRollback(previousVersion, attemptedVersion, stage, reason string, rollbackFailed bool) {
	slog.Error("updated server rolled back", "previous_version", previousVersion, "attempted_version", attemptedVersion, "failure_stage", stage, "reason", reason)
	_ = rollbackFailed
	if mailer := s.currentMailer(); mailer != nil {
		detail := fmt.Sprintf("previous_version=%s; attempted_version=%s; failure_stage=%s; reason=%s", previousVersion, attemptedVersion, stage, reason)
		if err := mailer.SendUpdateFailed(attemptedVersion, stage, detail); err != nil {
			slog.Error("failed to send update-failed rollback notification", "err", err)
		}
	}
}

// newPageData creates PageData with Tor status and theme automatically set
// Per AI.md PART 32: Tor section shown if enabled (always, not just when connected)
// Per AI.md PART 16: Theme read from cookie set by client-side JS
func (s *Server) newPageData(w http.ResponseWriter, r *http.Request, title, page string) *PageData {
	cfg := s.config
	if cfg == nil {
		cfg = config.DefaultServerConfig()
	}
	data := NewPageData(cfg, title, page)
	if overlay, ok := httputil.OverlayURLFromRequest(r); ok {
		data.OverlayURL = overlay
	}
	if s.instantManager != nil {
		data.InstantAnswerCompletions = s.instantManager.CompletionSuggestions("#")
	}
	data.BasePath = httputil.GetBaseURLFromRequest(r)
	data.APIBasePath = prefixPagePath(data.BasePath, api.APIBasePath(s.config))
	data.BrandingLogo = prefixPagePath(data.BasePath, data.BrandingLogo)
	data.BrandingLogoMobile = prefixPagePath(data.BasePath, data.BrandingLogoMobile)
	if s.brandingAssets != nil {
		var logoVariants map[string]string
		data.BrandingLogo, logoVariants = s.brandingAssets.resolveVariants(r.Context(), "branding.logo", cfg.Branding.Logo, assetURL("/static/images/logo.svg"), "logo")
		data.BrandingLogo = prefixPagePath(data.BasePath, data.BrandingLogo)
		data.BrandingLogoMobile = logoVariants["50"]
		if data.BrandingLogoMobile == "" {
			data.BrandingLogoMobile = data.BrandingLogo
		} else {
			data.BrandingLogoMobile = prefixPagePath(data.BasePath, data.BrandingLogoMobile)
		}
		var faviconVariants map[string]string
		data.BrandingFavicon, faviconVariants = s.brandingAssets.resolveVariants(r.Context(), "branding.favicon", cfg.Branding.Favicon, "", "favicon")
		faviconSizes := []string{"16", "32", "48", "180", "192", "512"}
		for _, size := range faviconSizes {
			if iconURL := faviconVariants[size]; iconURL != "" {
				contentType, _ := brandingContentType(filepath.Ext(strings.SplitN(iconURL, "?", 2)[0]))
				data.BrandingFaviconVariants = append(data.BrandingFaviconVariants, BrandingFaviconVariant{URL: prefixPagePath(data.BasePath, iconURL), Size: size, Type: contentType})
			}
		}
		var ogVariants map[string]string
		ogImage, ogVariants := s.brandingAssets.resolveVariants(r.Context(), "seo.og_image", cfg.SEO.OGImage, assetURL("/static/icons/icon-512.svg"), "og")
		data.SEO.OpenGraphImage = prefixPagePath(data.BasePath, ogVariants["1200x630"])
		if data.SEO.OpenGraphImage == "" {
			data.SEO.OpenGraphImage = prefixPagePath(data.BasePath, ogImage)
		}
	}
	data.MCPEnabled = true
	i18nManager := s.getI18nManager()
	data.Lang = i18nManager.ResolveLanguageWithSecure(w, r, CanSetPreferenceCookie(r), s.cookieSecure(r))
	if langCookie, err := r.Cookie("lang"); err == nil && !isPrivacyOptOut(r) {
		data.LangPinned = i18nManager.IsSupported(strings.TrimSpace(langCookie.Value))
	}
	if i18nManager.IsSupported(strings.TrimSpace(r.URL.Query().Get("lang"))) {
		data.LangPinned = true
	}
	if language, ok := i18n.GetLanguage(data.Lang); ok {
		data.LangName = language.NativeName
	}
	if i18nManager.IsRTL(data.Lang) {
		data.Dir = "rtl"
	} else {
		data.Dir = "ltr"
	}
	data.AvailableLanguages = i18nManager.SupportedLanguages()
	data.PrivacySignal = privacySignalFromRequest(r)
	prefsQuery := strings.TrimSpace(r.URL.Query().Get("prefs"))
	prefs := parseSearchPreferences(prefsQuery)
	// Per AI.md PART 16: Theme read from cookie. "auto" renders the theme-auto class so
	// the no-JS CSS fallback (@media (prefers-color-scheme: light)) can resolve it; JS
	// additionally applies the live system preference on page load when mode is "auto".
	themeMode := cfg.Web.UI.Theme
	if themeMode == "" {
		themeMode = DefaultTheme
	}
	if !isPrivacyOptOut(r) {
		themeMode = GetTheme(r)
		if _, cookieErr := r.Cookie("theme"); cookieErr != nil && r.URL.Query().Get("theme") == "" && cfg.Web.UI.Theme != "" {
			themeMode = cfg.Web.UI.Theme
		}
	}
	if prefs.Theme != "" {
		themeMode = prefs.Theme
	}
	data.ThemeMode = themeMode
	data.Theme = themeMode
	switch themeMode {
	case ThemeDark:
		data.NextTheme = ThemeLight
	case ThemeLight:
		data.NextTheme = ThemeAuto
	default:
		data.NextTheme = ThemeDark
	}
	data.Prefs = resolveGeneralPrefs(r)
	data.PrefsQuery = prefsQuery
	// CSRF token needed by the no-JS theme-switch form in the header partial, which
	// renders on every page that uses newPageData. Issues the csrf_token cookie
	// (stateless double-submit per AI.md PART 16) once per page render.
	data.CSRFToken = s.getCSRFToken(w, r)
	data.RequestPath = r.URL.RequestURI()
	// Per AI.md URL & FQDN Detection: embedded template URLs must use {proto}://{fqdn}/path,
	// never a bare /path — set once here so every page template can build full URLs.
	data.ServerURL = httputil.BuildURL(r, "")
	data.SEO = buildSEOPageData(cfg, r, data)
	if cfg.SEO.NoIndex {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	if prefs.DefaultCategory != "" {
		data.Category = prefs.DefaultCategory.String()
	}
	// Set Tor status per AI.md PART 32
	if s.torService != nil {
		data.TorEnabled = true
		if s.torService.IsStarting() {
			data.TorStatus = "starting..."
		} else if s.torService.IsRunning() {
			data.TorRunning = true
			onionAddress := s.torService.GetOnionAddress()
			data.OnionAddress = health.PublishedHostname(cfg.Server.Tor.Expose, onionAddress)
			if onionAddress != "" {
				data.TorStatus = "connected"
			} else {
				data.TorStatus = "connecting..."
			}
		} else {
			data.TorStatus = "starting..."
		}
	}
	if s.i2pManager != nil {
		data.I2PEnabled = true
		data.I2PRunning = s.i2pManager.IsRunning()
		if data.I2PRunning {
			data.I2PAddress = health.PublishedHostname(cfg.Server.I2P.Expose, s.i2pManager.EepsiteAddress())
		}
	}
	// Set HasConsentCookie: skip banner when a valid cookie_consent cookie exists.
	// A cookie that is present but unparseable is NOT a valid consent, so the
	// banner is re-shown and the visitor can choose again (AI.md PART 16).
	consent := consentFromRequest(r)
	if consent != nil {
		data.HasConsentCookie = true
		data.ConsentPreferences = consent.Preferences && !isPrivacyOptOut(r)
		data.ConsentAnalytics = consent.Analytics && !isPrivacyOptOut(r)
	}
	data.OfflineVariant = offlineVariant(data.Theme, data.Lang, data.HasConsentCookie, data.ConsentPreferences, data.ConsentAnalytics)
	w.Header().Set("X-Offline-Variant", data.OfflineVariant)
	// Analytics injection is gated on the same consent, per AI.md PART 16:
	// no valid analytics consent means no third-party script in the page.
	data.TrackingHTML = s.trackingScript(r)
	data.TrackingNoscriptHTML = s.trackingNoscript(r)
	// Reflect the CCPA "Do Not Sell" opt-out cookie so the privacy page can render
	// the correct toggle state (opt-out vs opt-in) without JavaScript.
	if c, err := r.Cookie("ccpa_opt_out"); err == nil {
		data.CCPAOptedOut, _ = config.ParseBool(c.Value, false)
	}
	// Filter out already-dismissed announcements from the dismissed_announcements cookie
	if dc, err := r.Cookie("dismissed_announcements"); err == nil && dc.Value != "" && !isPrivacyOptOut(r) {
		dismissed := strings.Split(dc.Value, ",")
		dmSet := make(map[string]bool, len(dismissed))
		for _, id := range dismissed {
			dmSet[strings.TrimSpace(id)] = true
		}
		filtered := data.Announcements[:0]
		for _, a := range data.Announcements {
			if !dmSet[a.ID] {
				filtered = append(filtered, a)
			}
		}
		data.Announcements = filtered
	}
	return data
}

func buildSEOPageData(cfg *config.ServerConfig, r *http.Request, page *PageData) SEOPageData {
	seo := cfg.SEO
	title := strings.TrimSpace(page.Title)
	if title == "" {
		title = strings.TrimSpace(cfg.Branding.Title)
	}
	if title == "" {
		title = strings.TrimSpace(cfg.Server.Title)
	}
	description := strings.TrimSpace(page.Description)
	if page.Page == "about" && strings.TrimSpace(cfg.Branding.Description) != "" {
		description = strings.TrimSpace(cfg.Branding.Description)
	}
	if description == "" {
		description = strings.TrimSpace(cfg.Branding.Description)
	}
	if description == "" {
		description = strings.TrimSpace(cfg.Server.Description)
	}
	separator := seo.TitleSeparator
	if separator == "" {
		separator = " - "
	}
	fullTitle := title
	if tagline := strings.TrimSpace(cfg.Branding.Tagline); tagline != "" {
		fullTitle += separator + tagline
	}
	robots := "index,follow"
	if seo.NoIndex || !isPublicSEORoute(r.URL.Path) {
		robots = "noindex,nofollow"
	}
	siteName := strings.TrimSpace(seo.OpenGraph.SiteName)
	if siteName == "" {
		siteName = strings.TrimSpace(cfg.Branding.Title)
	}
	if siteName == "" {
		siteName = strings.TrimSpace(cfg.Server.Title)
	}
	tagNames := make([]string, 0, len(seo.MetaTags))
	for name := range seo.MetaTags {
		tagNames = append(tagNames, name)
	}
	sort.Strings(tagNames)
	tags := make([]SEOMetaTag, 0, len(tagNames))
	for _, name := range tagNames {
		tags = append(tags, SEOMetaTag{Name: name, Content: seo.MetaTags[name]})
	}
	canonicalURL := ""
	if isPublicSEORoute(r.URL.Path) && !seo.NoIndex {
		canonicalURL = canonicalSEOURL(seo.Canonical, r)
	}
	structuredDataURL := canonicalURL
	if structuredDataURL == "" {
		structuredDataURL = httputil.BuildURL(r, "/")
	}
	runtimeCSS, runtimeCSSVersion := runtimeCSSValues(
		cfg.Web.UI.Accent,
		page.Prefs.AccentColor,
		cfg.Server.Notifications.WebUI.Duration,
		cfg.Server.Notifications.WebUI.WarningDuration,
	)
	customCSSVersion := ""
	if page.Prefs.CustomCSS != "" {
		digest := sha256.Sum256([]byte(page.Prefs.CustomCSS))
		customCSSVersion = fmt.Sprintf("%x", digest[:8])
	}
	return SEOPageData{
		Title:             fullTitle,
		Description:       description,
		Keywords:          strings.Join(seo.Keywords, ", "),
		Author:            seo.Author,
		Robots:            robots,
		CanonicalURL:      canonicalURL,
		TitleSeparator:    separator,
		OpenGraphEnabled:  seo.OpenGraph.Enabled,
		RuntimeCSSEnabled: runtimeCSS != "",
		RuntimeCSSVersion: runtimeCSSVersion,
		ThemeCSSVersion:   generatedThemeCSSVersion(page.Page, GetTheme(r)),
		CustomCSSEnabled:  page.Prefs.CustomCSS != "",
		CustomCSSVersion:  customCSSVersion,
		OpenGraphType:     seo.OpenGraph.Type,
		OpenGraphSiteName: siteName,
		OpenGraphImage:    seo.OGImage,
		TwitterEnabled:    seo.Twitter.Enabled,
		TwitterCard:       seo.Twitter.Card,
		TwitterSite:       seo.TwitterHandle,
		TwitterCreator:    seo.Twitter.Creator,
		MetaTags:          tags,
		VerificationTags:  seoVerificationTags(seo.Verification),
		StructuredData:    seoStructuredData(fullTitle, description, structuredDataURL),
	}
}

func isPublicSEORoute(path string) bool {
	switch path {
	case "/", "/search", "/server/about", "/server/privacy", "/server/dpo", "/server/help", "/server/help/mcp", "/server/terms", "/server/docs/swagger", "/server/docs/graphql", "/server/security", "/server/security/policy":
		return true
	default:
		return false
	}
}

func canonicalSEOURL(canonicalBase string, r *http.Request) string {
	base := strings.TrimSpace(canonicalBase)
	if base == "" {
		return httputil.BuildURL(r, r.URL.Path)
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return httputil.BuildURL(r, r.URL.Path)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/" + strings.TrimLeft(r.URL.Path, "/")
	parsed.RawPath = ""
	return parsed.String()
}

func (s *Server) getI18nManager() *i18n.Manager {
	if s.i18nManager != nil {
		return s.i18nManager
	}
	if s.config == nil {
		return i18n.NewManager("en", i18n.DefaultSupportedLanguages())
	}
	manager, err := i18n.NewConfiguredManager(s.config.Server.I18n.DefaultLanguage, s.config.Server.I18n.SupportedLanguages)
	if err != nil {
		return i18n.NewManager("en", i18n.DefaultSupportedLanguages())
	}
	return manager
}

// createPIDFile creates a PID file with stale PID detection
// Per AI.md PART 8: Stale PID detection is REQUIRED
func (s *Server) createPIDFile() error {
	s.pidFile = config.GetPIDFile()
	if s.pidFile == "" {
		return nil
	}

	// Check for existing PID file and detect stale PIDs
	running, existingPID, err := CheckPIDFile(s.pidFile)
	if err != nil {
		return fmt.Errorf("checking PID file: %w", err)
	}

	if running {
		return fmt.Errorf("server already running (PID: %d)", existingPID)
	}

	// Write PID file
	pid := fmt.Sprintf("%d", os.Getpid())
	permissions := os.FileMode(0o600)
	if config.StartedElevated() {
		permissions = 0o644
	}
	return os.WriteFile(s.pidFile, []byte(pid), permissions)
}

// removePIDFile removes the PID file
func (s *Server) removePIDFile() {
	if s.pidFile != "" {
		if err := os.Remove(s.pidFile); err != nil && !os.IsNotExist(err) {
			slog.Warn("failed to remove server PID file", "error", err)
		}
	}
}

// csrfProtect wraps a browser-facing handler with stateless double-submit CSRF
// validation per AI.md PART 16. Safe methods and bypassed requests (bearer auth,
// websockets, exempt paths) pass through and get a token cookie issued;
// mutating browser requests that fail validation receive the canonical 403
// CSRF_FAILED body.
func (s *Server) csrfProtect(h http.HandlerFunc) http.HandlerFunc {
	return s.submitOnce(s.csrfProtectHandler(h)).ServeHTTP
}

func (s *Server) csrfProtectHandler(h http.Handler) http.Handler {
	if s.csrf != nil && s.dbManager != nil && s.dbManager.ServerDB() != nil {
		s.csrf.SetDatabase(s.dbManager.ServerDB())
	}
	return s.csrf.Protect(h)
}

// setupRoutes sets up HTTP routes with middleware
func (s *Server) setupRoutes() http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, raw := range r.URL.Query()["prefs"] {
				if err := validateSearchPreferenceBooleans(raw); err != nil {
					localizedHTTPError(w, r, http.StatusUnprocessableEntity, "errors.invalid_format")
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	if s.metrics != nil {
		r.Use(s.metrics.MetricsMiddleware)
	}
	if s.apiHandler != nil {
		r.Use(s.apiHandler.ContentNegotiationMiddleware)
	}
	// Store router reference for debug route introspection per AI.md PART 6
	s.router = r
	// chi NotFound handler: stdlib mux's "/" matched everything; with chi we
	// route "/" exactly and dispatch other unmatched paths to handleNotFound.
	r.NotFound(s.handleNotFound)
	routeRegistry := swagger.NewRouteRegistry()

	r.Get("/s/{code}", s.handleQRShortlinkRedirect)
	if s.config.Server.ImageProxy.Enabled {
		r.Get("/image-proxy", newImageProxyHandler(s.config.Server.ImageProxy, s.config.Server.Security.EncryptionKey).ServeHTTP)
	}

	// Home page (root catch-all)
	r.HandleFunc("/", s.handleHome)

	// Search
	r.Get("/search", s.handleSearch)
	// Alert routes mutate on POST; CSRF-protect them (GET renders pass through).
	r.HandleFunc("/alerts/new", s.csrfProtect(s.handleAlertNew))
	r.HandleFunc("/alerts", s.csrfProtect(s.handleAlerts))
	r.HandleFunc("/alerts/created", s.csrfProtect(s.handleAlertCreated))
	r.HandleFunc("/alerts/*", s.csrfProtect(s.handleAlertAction))

	// Direct answers (full-page results for type:term queries per IDEA.md)
	r.HandleFunc("/direct/cache-download", s.handleCacheDownload)
	r.HandleFunc("/direct/cache-download-archive-today", s.handleArchiveTodayDownload)
	r.HandleFunc("/direct/audio", handleDictionaryAudio)
	r.HandleFunc("/media/preview/peertube/*", s.handlePeerTubePreview)
	r.HandleFunc("/direct/*", s.csrfProtect(s.handleDirect))

	// Autocomplete (per AI.md PART 32 line 28280)
	r.HandleFunc("/autocomplete", s.handleAutocomplete)

	// Standard server pages (per AI.md spec)
	// /server → /server/about redirect per AI.md line 17696
	r.HandleFunc("/server", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/server/about", http.StatusMovedPermanently)
	})
	r.HandleFunc("/server/about", s.handleAbout)
	r.HandleFunc("/server/about/*", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/server/about", http.StatusMovedPermanently)
	})
	r.HandleFunc("/server/privacy", s.handlePrivacy)
	r.Get("/server/dpo", s.handleDPO)
	r.Get("/server/tracking.js", s.handleTrackingScript)
	r.HandleFunc("/server/contact", s.csrfProtect(s.handleContact))
	r.HandleFunc("/server/help", s.handleHelp)
	r.HandleFunc("/server/help/mcp", s.handleMCPHelp)
	r.HandleFunc("/server/terms", s.handleTerms)

	// Coordinated-disclosure security pages per AI.md PART 11 "Public Pages"
	r.HandleFunc("/server/security", s.handleSecurityOverview)
	r.HandleFunc("/server/security/policy", s.handleSecurityPolicy)
	r.HandleFunc("/server/security/thanks", s.handleSecurityThanks)
	r.Get("/server/security/report/{tracking_id}", s.handleSecurityReportStatus)

	// Browser-report endpoints are mounted from the shared Route declarations below.
	// robots.txt, sitemap.xml, and security.txt (/.well-known/ only per RFC 9116)
	r.HandleFunc("/robots.txt", s.handleRobotsTxt)
	r.MethodFunc(http.MethodGet, "/sitemap.xml", s.handleSitemap)
	r.MethodFunc(http.MethodHead, "/sitemap.xml", s.handleSitemap)
	r.MethodFunc(http.MethodGet, "/feed.xml", s.handleAtomFeed)
	r.MethodFunc(http.MethodHead, "/feed.xml", s.handleAtomFeed)
	r.MethodFunc(http.MethodGet, "/rss.xml", s.handleRSSFeed)
	r.MethodFunc(http.MethodHead, "/rss.xml", s.handleRSSFeed)
	r.HandleFunc("/.well-known/security.txt", s.handleSecurityTxtEnhanced)
	// Project's PGP public key per AI.md PART 11 "Public Pages" table
	r.HandleFunc("/.well-known/pgp-key.asc", s.handlePGPKeyAsc)

	// llms.txt - AI agent discovery file per AI.md PART 14
	// Served at both /.well-known/llms.txt and /llms.txt (alias)
	r.HandleFunc("/.well-known/llms.txt", s.handleLlmsTxt)
	r.HandleFunc("/llms.txt", s.handleLlmsTxt)

	// Well-known URIs per RFC 8615
	// Password change redirect per AI.md PART 11
	r.HandleFunc("/.well-known/change-password", s.handleWellKnownChangePassword)

	// Catch-all for unknown /.well-known/* paths — returns 404 per AI.md PART 11
	// Must be registered after specific handlers
	r.HandleFunc("/.well-known/*", s.handleWellKnownCatchAll)
	r.HandleFunc("/.well-known/", s.handleWellKnownCatchAll)

	// OpenSearch
	if s.config.Search.OpenSearch.Enabled {
		r.HandleFunc("/opensearch.xml", s.handleOpenSearch)
	}

	// Bang proxy (for privacy-preserving redirects)
	if s.config.Search.Bangs.Enabled {
		r.HandleFunc("/bang", s.handleBangProxy)
	}

	// Preferences. Per AI.md: canonical path is /server/preferences - a bare
	// /preferences (or /prefs/*) alias must never be kept for "backward
	// compatibility".
	r.HandleFunc("/server/preferences", s.csrfProtect(s.handlePreferences))
	r.Get("/server/preferences/tools", s.handlePreferencesTools)
	r.Get("/server/preferences/tokens", s.handleOwnerTokensPage)
	r.Get("/server/backup/test", s.strictRateLimit(s.handleBackupTestPage))
	r.Post("/server/backup/test", s.strictRateLimit(s.csrfProtect(s.handleBackupTestSubmit)))
	// Preferences-page widget selection and homepage widget ordering both use
	// native forms protected by the same CSRF middleware.
	r.Post("/server/preferences/widgets", s.csrfProtect(s.handleWidgetOrderSave))
	r.Post("/server/preferences/token/reveal", s.strictRateLimit(s.csrfProtect(s.handleOwnerPrimaryReveal)))
	r.Post("/server/preferences/token/create", s.strictRateLimit(s.csrfProtect(s.handleOwnerPrimaryCreate)))
	r.Post("/server/preferences/token/rotate", s.strictRateLimit(s.csrfProtect(s.handleOwnerPrimaryRotate)))
	r.Post("/server/preferences/token/revoke", s.strictRateLimit(s.csrfProtect(s.handleOwnerPrimaryRevoke)))
	r.Post("/server/preferences/token/restore", s.strictRateLimit(s.csrfProtect(s.handleOwnerRestore)))
	r.Post("/server/preferences/token/forget", s.csrfProtect(s.handleOwnerTokenForget))
	r.Post("/server/preferences/tokens", s.strictRateLimit(s.csrfProtect(s.handleOwnerLinkedCreate)))
	r.Post("/server/preferences/tokens/{token_id}/reveal", s.strictRateLimit(s.csrfProtect(s.handleOwnerLinkedReveal)))
	r.Post("/server/preferences/tokens/{token_id}/rotate", s.strictRateLimit(s.csrfProtect(s.handleOwnerLinkedRotate)))
	r.Post("/server/preferences/tokens/{token_id}/update", s.strictRateLimit(s.csrfProtect(s.handleOwnerLinkedUpdate)))
	r.Post("/server/preferences/tokens/{token_id}/revoke", s.strictRateLimit(s.csrfProtect(s.handleOwnerLinkedRevoke)))
	// Cross-device preference sync (stateless export/import, no CSRF needed - GET only)
	r.Get("/server/preferences/sync", s.handlePreferencesSync)
	r.Post("/server/preferences/sync", s.csrfProtect(s.handlePreferencesSync))
	r.Get("/server/preferences/sync/import", s.handlePreferencesImport)

	// Cookie consent and CCPA per AI.md PART 16/PART 12
	// POST /server/consent: sets cookie_consent JSON cookie (accept/decline/save), redirects back
	r.Post("/server/consent", s.csrfProtect(s.handleConsent))
	// POST /server/ccpa: sets/clears ccpa_opt_out cookie, redirects back
	r.Post("/server/ccpa", s.csrfProtect(s.handleConsentCCPA))
	// POST /server/announcements/dismiss: appends id to dismissed_announcements cookie, redirects back
	r.Post("/server/announcements/dismiss", s.csrfProtect(s.handleAnnouncementDismiss))

	// PWA root routes per AI.md PART 16: the service worker must be served from
	// the root so its scope covers the whole origin; the manifest lives alongside it.
	r.HandleFunc("/sw.js", s.handleServiceWorker)
	r.HandleFunc("/manifest.json", s.handleManifest)
	r.MethodFunc(http.MethodGet, "/favicon.ico", s.handleFavicon)
	r.MethodFunc(http.MethodHead, "/favicon.ico", s.handleFavicon)

	// Static files (served from embedded filesystem)
	r.MethodFunc(http.MethodGet, "/static/branding/{name}", s.handleBrandingAsset)
	r.MethodFunc(http.MethodHead, "/static/branding/{name}", s.handleBrandingAsset)
	r.Get("/static/css/runtime.css", s.handleRuntimeCSS)
	r.Get("/static/css/custom.css", s.handleCustomCSS)
	r.Get("/static/css/swagger-theme.css", s.handleSwaggerThemeCSS)
	r.Get("/static/css/graphql-theme.css", s.handleGraphQLThemeCSS)
	r.Handle("/static/*", http.StripPrefix("/static/", StaticFileServer()))

	// No admin web UI, no login routes — per AI.md, configuration is via
	// server.yml only and the only API privilege check is the operator
	// bearer token (see src/server/auth.go).

	// API routes
	s.apiHandler.RegisterRoutesWithRegistry(r, routeRegistry)
	r.Get("/server/docs/swagger", s.handleSwaggerDocs)

	// GraphQL documentation uses the same dependencies as the canonical API routes.
	graphqlDependencies := s.graphqlDependencies()
	// GET /server/docs/graphql → GraphiQL explorer with native read-only query submission.
	explorerHandler := graphqlpkg.UIHandlerWithRenderer(s.config, graphqlDependencies, s.renderGraphQLDocs)
	r.MethodFunc(http.MethodGet, "/server/docs/graphql", explorerHandler)
	for _, route := range s.routeDefinitions() {
		if route.DebugOnly && !mode.IsDebugEnabled() {
			continue
		}
		if err := s.apiHandler.MountRoute(r, route); err != nil {
			panic(err)
		}
	}

	// Apply middleware chain per AI.md PART 5 execution order (1→10).
	// Chain() iterates from last to first, so index 0 = outermost = first to execute.
	// Middleware order per AI.md PART 5 (NON-NEGOTIABLE):
	// Recovery → URLNormalize(1) → RequestID(2) → PathSecurity(3) →
	// SecurityHeaders(4) → SecGPC → CORS → Allowlist(5) → Blocklist(6) →
	// RateLimit(7) → GeoIP(8) → Logging(10). Auth(9) is per-route.
	handler := Chain(
		r,
		// Response compression wraps the completed representation and honors
		// the configured gzip level, MIME allow-list, and size threshold.
		s.middleware.Compress,
		// Timing wraps recovery so every response, including recovered errors, is covered.
		ServerTimingWithPolicy(s.config.Web.Headers.ServerTimingInDebugOnly),
		// outermost: catches all panics
		s.middleware.Recovery,
		// 1. Normalize URLs before any request processing.
		URLNormalizeMiddleware,
		// 2. attach request ID (before logging)
		s.middleware.RequestID,
		// 3. validate paths, block traversal
		PathSecurityMiddleware,
		// 4. add security headers
		s.middleware.SecurityHeaders,
		// Reject work immediately at the configured concurrency cap.
		s.middleware.MaxActiveRequests,
		// 4b. honor Sec-GPC privacy signal
		s.middleware.SecGPC,
		// 4c. validate Sec-Fetch-* headers (defense-in-depth CSRF/clickjacking)
		s.middleware.SecFetch,
		// 4d. CORS (near security headers; handles preflight)
		s.middleware.CORSWithRouter(r),
		// Apply the configured request-body limit before any route parses a body.
		s.middleware.MaxBodySize,
		// Add build-scoped validators to rendered HTML without changing private cache policy.
		HTMLCacheHeadersWithCSRF(s.config.Server.Security.CSRF.CookieName, s.isI2PRequest),
		// 5. set allowlisted flag (bypasses 6/7/8, not auth)
		s.middleware.Allowlist,
		// 6. IP/domain blocklist check
		s.middleware.Blocklist,
		// 7. rate limiting
		s.middleware.RateLimit(s.rateLimiter),
		// Parse and normalize text inputs only after the request has passed its rate limit.
		s.normalizeRequestInputs,
		// 8. country blocking
		s.middleware.GeoBlock(s.geoipLookup),
		// 10. log requests (innermost of spec chain)
		s.middleware.Logger,
		// Keep every explicit and catch-all /.well-known route read-only.
		wellKnownMethods,
		// Content negotiation runs after canonicalization and shared request
		// middleware so frontend JSON aliases cannot bypass them.
		s.contentNegotiationMiddleware,
	)

	return pageHEADMiddleware(handler)
}

type headPageCapture struct {
	header       http.Header
	status       int
	bytesWritten int
}

func (capture *headPageCapture) Header() http.Header { return capture.header }

func (capture *headPageCapture) WriteHeader(status int) {
	if capture.status == 0 {
		capture.status = status
	}
}

func (capture *headPageCapture) Write(body []byte) (int, error) {
	if capture.status == 0 {
		capture.status = http.StatusOK
	}
	capture.bytesWritten += len(body)
	return len(body), nil
}

func pageHEADMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || isAPIClassPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		request := swagger.AsHeadOnlyGET(r)
		capture := &headPageCapture{header: make(http.Header)}
		next.ServeHTTP(capture, request)
		for key, values := range capture.header {
			if strings.EqualFold(key, "Set-Cookie") {
				continue
			}
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		status := capture.status
		if status == 0 {
			status = http.StatusOK
		}
		if w.Header().Get("Content-Length") == "" && status != http.StatusNoContent && status != http.StatusNotModified {
			w.Header().Set("Content-Length", strconv.Itoa(capture.bytesWritten))
		}
		w.WriteHeader(status)
	})
}

func isAPIClassPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/") || path == "/mcp"
}

func isHEADOnlyRequest(r *http.Request) bool {
	return swagger.IsHeadOnlyRequest(r)
}

// handleSitemap serves sitemap.xml per AI.md spec
func (s *Server) handleSitemap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, i18n.RequestString(r, "errors.method_not_allowed"), http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")

	// XML header
	var output strings.Builder
	output.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	output.WriteString("<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\">\n")

	// Define sitemap entries with priority and change frequency
	type sitemapEntry struct {
		loc        string
		priority   string
		changefreq string
	}

	entries := []sitemapEntry{
		{"/", "1.0", "daily"},
		{"/search", "0.8", "weekly"},
		{"/server/about", "0.8", "weekly"},
		{"/server/privacy", "0.8", "weekly"},
		{"/server/dpo", "0.8", "weekly"},
		{"/server/help", "0.8", "weekly"},
		{"/server/docs/swagger", "0.7", "weekly"},
		{"/server/docs/graphql", "0.7", "weekly"},
		{"/server/terms", "0.8", "weekly"},
		{"/server/security", "0.8", "weekly"},
		{"/server/security/policy", "0.8", "weekly"},
	}
	entryPaths := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		entryPaths[entry.loc] = struct{}{}
	}
	for _, page := range s.helpPages(r) {
		if _, exists := entryPaths[page.Path]; exists || !isPublicSEORoute(page.Path) {
			continue
		}
		entryPaths[page.Path] = struct{}{}
		entries = append(entries, sitemapEntry{page.Path, "0.8", "weekly"})
	}
	preferencePages := make(map[string]struct{})
	for _, page := range s.preferencesPages() {
		preferencePages[page.Path] = struct{}{}
	}

	// The sitemap only includes anonymous HTML pages allowed by robots.txt.
	for _, entry := range entries {
		if _, excluded := preferencePages[entry.loc]; excluded {
			continue
		}
		if !sitemapRobotsAllows(entry.loc, s.config.Web.Robots.Allow, s.config.Web.Robots.Deny) {
			continue
		}
		fmt.Fprint(&output, "  <url>\n")
		fmt.Fprintf(&output, "    <loc>%s</loc>\n", xmlText(httputil.BuildURL(r, entry.loc)))
		fmt.Fprintf(&output, "    <changefreq>%s</changefreq>\n", entry.changefreq)
		fmt.Fprintf(&output, "    <priority>%s</priority>\n", entry.priority)
		fmt.Fprint(&output, "  </url>\n")
	}

	output.WriteString("</urlset>\n")
	w.Header().Set("Content-Length", strconv.Itoa(output.Len()))
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(output.String()))
	}
}

// handleSearch handles search requests
// resolveUnits resolves the global unit system ("metric" or "imperial") for
// a request: a client-side "units" cookie (mirroring the visitor's
// localStorage preference, consistent with other client-side widget
// preferences) overrides the operator-configured server default.
func (s *Server) resolveUnits(r *http.Request) string {
	if c, err := r.Cookie("search_pref_units"); err == nil {
		if c.Value == "metric" || c.Value == "imperial" {
			return c.Value
		}
	}
	if s.config != nil && (s.config.Search.Widgets.Weather.Units == "metric" || s.config.Search.Widgets.Weather.Units == "imperial") {
		return s.config.Search.Widgets.Weather.Units
	}
	return "imperial"
}

func (s *Server) resolveWeatherUnits(r *http.Request) string {
	if c, err := r.Cookie("search_pref_weather_units"); err == nil {
		if c.Value == "auto" || c.Value == "metric" || c.Value == "imperial" {
			return c.Value
		}
	}
	return "auto"
}

type relatedSearchSuggestionsContextKey struct{}

func (s *Server) prefetchRelatedSearches(ctx context.Context, query, responseFormat string) context.Context {
	if s.relatedSearches == nil || strings.TrimSpace(query) == "" || (responseFormat != "text/html" && responseFormat != "text/plain") {
		return ctx
	}

	relatedContext, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	suggestions := make(chan []string, 1)
	go func() {
		defer cancel()
		values, _ := s.relatedSearches.GetRelated(relatedContext, query, 8)
		suggestions <- values
	}()

	return context.WithValue(ctx, relatedSearchSuggestionsContextKey{}, (<-chan []string)(suggestions))
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	responseFormat := httputil.GetPreferredFormat(r)
	requestedFormat := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	switch requestedFormat {
	case "html":
		responseFormat = "text/html"
	case "json":
		responseFormat = "application/json"
	case "rss":
		responseFormat = "application/rss+xml"
	case "csv":
		responseFormat = "text/csv"
	}
	prefs := parseSearchPreferences(r.URL.Query().Get("prefs"))

	// Sanitize and validate input
	queryStr := instant.NormalizeCompletionPrefix(sanitizeInput(strings.TrimSpace(r.URL.Query().Get("q"))))
	if queryStr == "" {
		queryStr = buildAdvancedSearchQuery(r.URL.Query())
	}
	queryStr = appendDirectoryFilterParams(queryStr, r.URL.Query())
	categoryParam := sanitizeInput(strings.TrimSpace(r.URL.Query().Get("category")))
	category := prefs.DefaultCategory.String()
	if category == "" {
		category = "general"
	}
	if categoryParam != "" {
		category = model.ParseCategory(categoryParam).String()
	}
	page, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
	perPage, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("per_page")))
	if perPage == 0 {
		perPage, _ = strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	}
	safeSearch, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("safe_search")))

	// Default to general if no category specified
	if category == "" {
		category = "general"
	}
	if page < 1 {
		page = 1
	}
	if perPage < 1 || perPage > 100 {
		perPage = prefs.ResultsPerPage
	}
	if perPage < 1 || perPage > 100 {
		perPage = 100
	}
	if strings.TrimSpace(r.URL.Query().Get("safe_search")) == "" {
		safeSearch = prefs.SafeSearch
	}

	if queryStr == "" {
		s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "search.error_title"), i18n.RequestString(r, "search.empty_query"))
		return
	}
	if r.Method != http.MethodHead && !isHEADOnlyRequest(r) {
		s.recordFeedQuery(queryStr, time.Now().UTC())
	}

	// Check for bang commands
	if s.config.Search.Bangs.Enabled {
		if bangResult := s.bangManager.Parse(queryStr); bangResult != nil {
			// Handle bang search
			if s.config.Search.Bangs.ProxyRequests {
				// Proxy mode: redirect to our bang proxy handler. TargetURL must be
				// query-escaped as a whole value — bang URLs with multiple params
				// (e.g. Google Images' tbm=isch&q=...) contain a literal "&" that
				// would otherwise split into extra top-level query params and get
				// silently dropped by handleBangProxy's r.URL.Query().Get("url").
				http.Redirect(w, r, "/bang?url="+url.QueryEscape(bangResult.TargetURL), http.StatusFound)
			} else {
				// Direct redirect mode
				http.Redirect(w, r, bangResult.TargetURL, http.StatusFound)
			}
			return
		}
	}

	// Check for direct answer queries (type:term syntax per IDEA.md)
	// These are full-page results, not search results
	if s.directManager != nil {
		answerType, term := s.directManager.Parse(queryStr)
		if answerType != "" {
			// Redirect to direct answer page
			target := "/direct/" + string(answerType) + "/" + url.PathEscape(term)
			if language := firstNonEmptyQueryValue(r.URL.Query(), "lang", "as_lang"); language != "" {
				target += "?lang=" + url.QueryEscape(language)
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
	}

	// Create context with timeout
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	// Inject client IP so instant handlers (e.g. "what is my ip") can return
	// the requester's address rather than the server's own addresses.
	ctx = instant.WithClientIP(ctx, getClientIPSimple(r))

	// Inject GeoIP lookup so instant handlers can enrich IP answers with
	// country, city, ASN, and timezone data when the MMDB is loaded.
	ctx = instant.WithGeoIPLookup(ctx, s.geoipLookup)

	// Inject the resolved request language so instant handlers can return
	// translated Title/Content text.
	ctx = instant.WithLang(ctx, s.getI18nManager().DetectLanguage(r))

	// Inject the global unit system ("metric" or "imperial") so instant
	// handlers such as the unit converter can pick a conversion direction
	// when a query doesn't specify a target unit. A client-side "units"
	// cookie (set from the visitor's localStorage preference) overrides the
	// operator-configured server default.
	ctx = instant.WithUnits(ctx, s.resolveUnits(r))
	ctx = instant.WithWeatherUnits(ctx, s.resolveWeatherUnits(r))
	if r.URL.Query().Has("password_length") || r.URL.Query().Has("password_charset") {
		length, _ := strconv.Atoi(r.URL.Query().Get("password_length"))
		ctx = instant.WithPasswordOptions(ctx, length, r.URL.Query()["password_charset"])
	}
	ctx = s.prefetchRelatedSearches(ctx, queryStr, responseFormat)
	r = r.WithContext(ctx)

	// Check for instant answers before searching in every requested category.
	var instantAnswer *instant.Answer
	if s.instantManager != nil {
		answer, err := s.instantManager.GenerateInstantAnswer(ctx, queryStr)
		if err == nil && answer != nil {
			instantAnswer = answer
		}
	}

	// Perform search
	query := model.NewQuery(queryStr)
	query.Category = model.ParseCategory(category)
	query.Engines = s.selectedEngineNames(r, query.Category)
	query.Page = page
	query.PerPage = perPage
	query.SafeSearch = safeSearch
	query.Language = firstNonEmptyQueryValue(r.URL.Query(), "lang", "as_lang")
	if query.Language == "" {
		query.Language = s.getI18nManager().DetectLanguage(r)
	}
	query.Region = firstNonEmptyQueryValue(r.URL.Query(), "region", "as_region")
	query.TimeRange = firstNonEmptyQueryValue(r.URL.Query(), "time_range", "as_time")
	query.DateAfter = strings.TrimSpace(r.URL.Query().Get("time_from"))
	query.DateBefore = strings.TrimSpace(r.URL.Query().Get("time_to"))

	results, err := s.aggregator.Search(ctx, query)

	if err != nil && !errors.Is(err, model.ErrNoResults) {
		if responseFormat == "text/plain" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			writeResponseText(w, i18n.RequestString(r, "errors.server_error_message")+"\n")
			return
		}
		if responseFormat == "application/json" {
			respondError(w, http.StatusBadGateway, i18n.RequestString(r, "errors.server_error_message"))
			return
		}
		if responseFormat == "application/rss+xml" || responseFormat == "text/csv" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			writeResponseText(w, i18n.RequestString(r, "errors.server_error_message")+"\n")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		s.renderSearchError(w, r, queryStr, err)
		return
	}

	if responseFormat == "application/json" {
		s.renderJSONSearchResults(w, results)
		return
	}
	if responseFormat == "application/rss+xml" {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		if err := results.ToRSS(w, httputil.BuildURL(r, r.URL.RequestURI())); err != nil {
			slog.Error("search: failed to encode RSS results", "err", err)
		}
		return
	}
	if responseFormat == "text/csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		if err := results.ToCSV(w); err != nil {
			slog.Error("search: failed to encode CSV results", "err", err)
		}
		return
	}

	// 2. Text browsers (lynx, w3m, links, elinks) — INTERACTIVE, NO JavaScript
	//    Serve completely different HTML: server-rendered, forms via GET, nav via <a href>
	if httputil.IsTextBrowser(r) && responseFormat == "text/html" {
		data := s.buildSearchPageData(w, r, queryStr, results, category, instantAnswer)
		s.renderNoJSSearch(w, r, data)
		return
	}

	// 3. HTTP tools (curl, wget, httpie) — NON-INTERACTIVE, just dump output
	//    Render full HTML first, then convert to terminal-friendly plain text
	if responseFormat == "text/plain" {
		data := s.buildSearchPageData(w, r, queryStr, results, category, instantAnswer)
		s.renderHTMLToText(r.Context(), w, "search", data)
		return
	}

	// 4. Regular browsers — full HTML with JavaScript
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	s.renderSearchResultsWithInstant(w, r, queryStr, results, category, instantAnswer)
}

var advancedSearchFileTypePattern = regexp.MustCompile(`^[a-z0-9]{1,10}$`)

func firstNonEmptyQueryValue(parameters url.Values, names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(parameters.Get(name)); value != "" {
			return value
		}
	}
	return ""
}

func buildAdvancedSearchQuery(parameters url.Values) string {
	parts := make([]string, 0, 6)
	if value := strings.TrimSpace(sanitizeInput(parameters.Get("as_allwords"))); value != "" {
		parts = append(parts, value)
	}
	if value := strings.TrimSpace(sanitizeInput(parameters.Get("as_exactphrase"))); value != "" {
		parts = append(parts, `"`+value+`"`)
	}
	if value := strings.TrimSpace(sanitizeInput(parameters.Get("as_anywords"))); value != "" {
		words := strings.Fields(value)
		if len(words) > 0 {
			parts = append(parts, "("+strings.Join(words, " OR ")+")")
		}
	}
	if value := strings.TrimSpace(sanitizeInput(parameters.Get("as_nonewords"))); value != "" {
		words := strings.Fields(value)
		for index := range words {
			words[index] = "-" + strings.TrimLeft(words[index], "-")
		}
		parts = append(parts, strings.Join(words, " "))
	}
	if value := strings.TrimSpace(sanitizeInput(parameters.Get("as_site"))); value != "" && !strings.ContainsAny(value, " \t\r\n") {
		parts = append(parts, "site:"+strings.TrimPrefix(value, "site:"))
	}
	if value := strings.ToLower(strings.TrimSpace(parameters.Get("as_filetype"))); advancedSearchFileTypePattern.MatchString(value) {
		parts = append(parts, "filetype:"+value)
	}
	return strings.Join(parts, " ")
}

func appendDirectoryFilterParams(query string, parameters url.Values) string {
	if !strings.HasPrefix(strings.ToLower(query), "directory:") {
		return query
	}
	for _, filter := range []struct{ parameter, operator string }{
		{"directory_type", "type"},
		{"directory_min_size", "min-size"},
		{"directory_after", "after"},
		{"directory_before", "before"},
		{"directory_site", "site"},
		{"directory_scan", "scan"},
	} {
		value := sanitizeInput(strings.TrimSpace(parameters.Get(filter.parameter)))
		if value != "" && !strings.ContainsAny(value, " \t\r\n") {
			query += " " + filter.operator + ":" + value
		}
	}
	return query
}

// handleDirect handles direct answer requests
// URL format: /direct/{type}/{term}
func chmodModeFromQuery(query url.Values) (string, error) {
	var mode strings.Builder
	for _, principal := range []string{"owner", "group", "other"} {
		digit := 0
		for _, permission := range []struct {
			name string
			bit  int
		}{{"read", 4}, {"write", 2}, {"execute", 1}} {
			enabled, err := config.ParseBool(query.Get(principal+"_"+permission.name), false)
			if err != nil {
				return "", fmt.Errorf("invalid %s_%s boolean", principal, permission.name)
			}
			if enabled {
				digit += permission.bit
			}
		}
		mode.WriteByte(byte('0' + digit))
	}
	return mode.String(), nil
}

func (s *Server) handleDirect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, i18n.RequestString(r, "errors.method_not_allowed_title"), i18n.RequestString(r, "errors.method_not_allowed_message"))
		return
	}

	// Parse path: /direct/{type}/{term}
	requestPath := strings.SplitN(r.RequestURI, "?", 2)[0]
	if requestPath == "" {
		requestPath = r.URL.EscapedPath()
	}
	path := strings.TrimPrefix(requestPath, "/direct/")
	parts := strings.SplitN(path, "/", 2)
	if len(parts) < 1 || parts[0] == "" {
		s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.invalid_request_direct"))
		return
	}

	answerType := direct.AnswerType(parts[0])
	if r.Method == http.MethodPost && answerType != direct.AnswerTypeQR {
		s.handleError(w, r, http.StatusMethodNotAllowed, i18n.RequestString(r, "errors.method_not_allowed_title"), i18n.RequestString(r, "errors.method_not_allowed_message"))
		return
	}
	var term string
	var err error
	if len(parts) < 2 || parts[1] == "" {
		grid, gridErr := config.ParseBool(r.URL.Query().Get("grid"), false)
		if gridErr != nil {
			s.handleError(w, r, http.StatusUnprocessableEntity, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.invalid_request_direct"))
			return
		}
		if answerType == direct.AnswerTypeChmod && grid {
			term, err = chmodModeFromQuery(r.URL.Query())
			if err != nil {
				s.handleError(w, r, http.StatusUnprocessableEntity, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.invalid_request_direct"))
				return
			}
		} else if answerType != direct.AnswerTypeQR {
			s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.invalid_request_direct"))
			return
		} else {
			term = r.URL.Query().Get("url")
		}
	} else {
		term, err = url.PathUnescape(parts[1])
		if err != nil {
			term = parts[1]
		}
	}
	term = strings.TrimSpace(term)

	if term == "" {
		s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.invalid_request_term"))
		return
	}

	// Create context with timeout
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	// Inject the resolved request language so direct handlers can return
	// translated Title/Content text.
	ctx = direct.WithLang(ctx, s.getI18nManager().DetectLanguage(r))

	// Inject the resolved unit system ("metric" or "imperial") so direct
	// handlers can render unit-bearing fields (area, distance, etc.) using
	// the visitor's preference instead of a hardcoded unit.
	ctx = direct.WithUnits(ctx, s.resolveUnits(r))
	ctx = direct.WithGeoIPLookup(ctx, s.geoipLookup)
	ctx = direct.WithRequestUserAgent(ctx, r.UserAgent())
	if answerType == direct.AnswerTypeQR {
		var logo []byte
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
			if err := r.ParseMultipartForm(2 << 20); err != nil {
				var maxBytesError *http.MaxBytesError
				if errors.As(err, &maxBytesError) {
					localizedHTTPError(w, r, http.StatusRequestEntityTooLarge, "errors.request_too_large")
					return
				}
				s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
				return
			}
			if r.MultipartForm != nil {
				defer func() {
					if err := r.MultipartForm.RemoveAll(); err != nil {
						slog.Warn("failed to remove multipart form temp files", "error", err)
					}
				}()
			}
			file, _, fileErr := r.FormFile("logo")
			if fileErr == nil {
				logo, err = io.ReadAll(io.LimitReader(file, (1<<20)+1))
				_ = file.Close()
				if err != nil || len(logo) > 1<<20 || qr.ValidateLogo(logo) != nil {
					s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
					return
				}
			} else if !errors.Is(fileErr, http.ErrMissingFile) {
				s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
				return
			}
		}
		query := r.URL.Query()
		getOption := func(key string) string {
			if r.Method == http.MethodPost {
				if r.MultipartForm != nil {
					if values := r.MultipartForm.Value[key]; len(values) > 0 {
						return values[0]
					}
				}
				return r.PostFormValue(key)
			}
			return query.Get(key)
		}
		options := direct.QROptions{Size: 256, Level: "M", Foreground: "#000000", Background: "#FFFFFF", Logo: logo, CSRFToken: s.getCSRFToken(w, r)}
		if r.Method == http.MethodGet {
			options.FormAction = "/direct/qr?url=" + url.QueryEscape(term)
		}
		switch getOption("size") {
		case "S":
			options.Size = 128
		case "L":
			options.Size = 512
		case "XL":
			options.Size = 1024
		case "M", "":
		}
		if level := strings.ToUpper(getOption("level")); level == "L" || level == "M" || level == "Q" || level == "H" {
			options.Level = level
		}
		if foreground := getOption("foreground"); qr.ValidColor(foreground) {
			options.Foreground = foreground
		}
		if background := getOption("background"); qr.ValidColor(background) {
			options.Background = background
		}
		shortenURL, parseErr := config.ParseBool(getOption("shorten_url"), false)
		if parseErr != nil {
			s.handleError(w, r, http.StatusUnprocessableEntity, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
			return
		}
		if shortenURL {
			code, shortErr := s.createQRShortlink(ctx, term)
			if shortErr != nil {
				s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
				return
			}
			term = httputil.BuildURL(r, "/s/"+url.PathEscape(code))
			if term == "" {
				s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
				return
			}
			options.ShortURL = term
		}
		ctx = direct.WithQROptions(ctx, options)
	}
	if answerType == direct.AnswerTypeCache {
		ctx = direct.WithArchiveSnapshot(ctx, r.URL.Query().Get("snapshot"))
		ctx = direct.WithArchiveSnapshotIndex(ctx, r.URL.Query().Get("snapshot_index"))
		ctx = direct.WithArchiveSnapshotID(ctx, r.URL.Query().Get("snapshot_id"))
	}

	// Process the direct answer
	answer, err := s.directManager.ProcessType(ctx, answerType, term)
	if err != nil {
		if answerType == direct.AnswerTypeQR {
			s.handleError(w, r, http.StatusBadRequest, i18n.RequestString(r, "errors.invalid_request_title"), i18n.RequestString(r, "errors.bad_request"))
			return
		}
		s.handleInternalError(w, r, "direct answer processing", err)
		return
	}

	// Render the direct answer page
	if answer != nil && answer.Type == direct.AnswerTypeWiki {
		answer.Content = s.proxyWikipediaImageSources(answer.Content)
	}
	s.renderDirectAnswer(w, r, answer, term)
}

func (s *Server) handleCacheDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		localizedTextHTTPError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
		return
	}
	query := r.URL.Query()
	original := query.Get("url")
	parsed, err := url.Parse(original)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		localizedTextHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
		return
	}
	filename := query.Get("filename")
	if !strings.HasPrefix(filename, "crawl-data/") || strings.Contains(filename, "..") || strings.ContainsAny(filename, "\\?#") {
		localizedTextHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
		return
	}
	offset, offsetErr := strconv.ParseInt(query.Get("offset"), 10, 64)
	length, lengthErr := strconv.ParseInt(query.Get("length"), 10, 64)
	if offsetErr != nil || lengthErr != nil || offset < 0 || length <= 0 || length > 20<<20 || offset > int64(^uint64(0)>>1)-length+1 {
		localizedTextHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	body, contentType, err := direct.NewCacheHandler().DownloadCommonCrawlRecord(ctx, parsed.String(), filename, offset, length)
	if err != nil {
		slog.Warn("Common Crawl archive download failed", "err", err)
		localizedTextHTTPError(w, r, http.StatusBadGateway, "errors.server_error")
		return
	}
	if strings.HasPrefix(strings.ToLower(contentType), "text/html") {
		w.Header().Set("Content-Disposition", `attachment; filename="archive-capture.html"`)
	} else {
		w.Header().Set("Content-Disposition", `attachment; filename="archive-capture.txt"`)
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Server) handleArchiveTodayDownload(w http.ResponseWriter, r *http.Request) {
	handleArchiveTodayDownload(w, r, direct.NewCacheHandler().DownloadArchiveTodaySnapshot)
}

func handleArchiveTodayDownload(w http.ResponseWriter, r *http.Request, download func(context.Context, string, string, string) ([]byte, string, error)) {
	if r.Method != http.MethodGet {
		localizedTextHTTPError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
		return
	}
	query := r.URL.Query()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	body, contentType, err := download(ctx, query.Get("url"), query.Get("timestamp"), query.Get("snapshot_url"))
	if err != nil {
		if errors.Is(err, direct.ErrInvalidArchiveTodaySnapshot) {
			localizedTextHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
			return
		}
		slog.Warn("archive.today download failed", "err", err)
		localizedTextHTTPError(w, r, http.StatusBadGateway, "errors.server_error")
		return
	}
	filename := "archive-capture.txt"
	if strings.HasPrefix(strings.ToLower(contentType), "text/html") {
		filename = "archive-capture.html"
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// renderDirectAnswer renders a direct answer page
func (s *Server) renderDirectAnswer(w http.ResponseWriter, r *http.Request, answer *direct.Answer, inputText string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	// HTML documents are never stored by the browser or an intermediary.
	w.Header().Set("Cache-Control", "no-store")

	// Use newPageData for TorAddress support per AI.md PART 32
	baseData := s.newPageData(w, r, answer.Title, "direct")
	baseData.Description = answer.Description
	baseData.Query = fmt.Sprintf("%s:%s", answer.Type, answer.Term)
	answer.Content = sanitizeAnswerHTML(answer.Content)
	content, err := demoteDirectContentHeadings(answer.Content, answer.Title)
	if err != nil {
		slog.Error("failed to normalize direct answer headings", "err", err)
		s.renderTemplateFailure(w, r, http.StatusInternalServerError)
		return
	}
	answer.Content = content

	data := &DirectAnswerPageData{
		PageData:  *baseData,
		Answer:    answer,
		InputText: inputText,
	}

	s.renderPageTemplate(w, r, "direct", data)
}

func demoteDirectContentHeadings(content, pageTitle string) (string, error) {
	contextNode := &xhtml.Node{Type: xhtml.ElementNode, DataAtom: atom.Div, Data: "div"}
	nodes, err := xhtml.ParseFragment(strings.NewReader(content), contextNode)
	if err != nil {
		return "", err
	}
	for _, node := range nodes {
		contextNode.AppendChild(node)
	}
	var textContent func(*xhtml.Node) string
	textContent = func(node *xhtml.Node) string {
		if node.Type == xhtml.TextNode {
			return node.Data
		}
		var text strings.Builder
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			text.WriteString(textContent(child))
		}
		return text.String()
	}
	normalizedPageTitle := strings.Join(strings.Fields(strings.ToLower(pageTitle)), " ")
	previousSourceLevel := 0
	previousOutputLevel := 0
	var demoteChildren func(*xhtml.Node)
	demoteChildren = func(parent *xhtml.Node) {
		for node := parent.FirstChild; node != nil; {
			next := node.NextSibling
			if node.Type == xhtml.ElementNode && node.Data == "h1" && strings.Join(strings.Fields(strings.ToLower(textContent(node))), " ") == normalizedPageTitle {
				parent.RemoveChild(node)
			} else {
				if node.Type == xhtml.ElementNode && len(node.Data) == 2 && node.Data[0] == 'h' && node.Data[1] >= '1' && node.Data[1] <= '6' {
					isPageTitle := node.Data == "h1" && strings.Join(strings.Fields(strings.ToLower(textContent(node))), " ") == normalizedPageTitle
					if isPageTitle {
						parent.RemoveChild(node)
						node = next
						continue
					}
					sourceLevel := int(node.Data[1] - '0')
					level := 3
					if previousSourceLevel != 0 {
						switch {
						case sourceLevel > previousSourceLevel:
							level = previousOutputLevel + 1
						case sourceLevel == previousSourceLevel:
							level = previousOutputLevel
						default:
							level = previousOutputLevel - (previousSourceLevel - sourceLevel)
							if level < 3 {
								level = 3
							}
						}
					}
					if level > 6 {
						level = 6
					}
					node.Data = "h" + strconv.Itoa(level)
					node.DataAtom = atom.Lookup([]byte(node.Data))
					previousSourceLevel = sourceLevel
					previousOutputLevel = level
				}
				demoteChildren(node)
			}
			node = next
		}
	}
	demoteChildren(contextNode)
	var output bytes.Buffer
	for node := contextNode.FirstChild; node != nil; node = node.NextSibling {
		if err := xhtml.Render(&output, node); err != nil {
			return "", err
		}
	}
	return output.String(), nil
}

// DirectAnswerPageData contains data for rendering a direct answer page
type DirectAnswerPageData struct {
	PageData
	Answer    *direct.Answer
	InputText string
}

// renderDirectAnswerFallback retains the fallback entry point without emitting
// markup that bypasses the shared page shell. Failed pages receive the standard
// localized recovery response instead of partially rendered answer content.
func (s *Server) renderDirectAnswerFallback(w http.ResponseWriter, r *http.Request, _ *direct.Answer) {
	s.renderTemplateFailure(w, r, http.StatusInternalServerError)
}

// renderPageTemplate buffers template output so a failed template cannot leave
// partial markup in the response before the last-resort error page is written.
func (s *Server) renderPageTemplate(w http.ResponseWriter, r *http.Request, name string, data any) {
	s.renderPageTemplateStatus(w, r, name, data, http.StatusOK)
}

func (s *Server) renderPageTemplateStatus(w http.ResponseWriter, r *http.Request, name string, data any, status int) {
	var body bytes.Buffer
	var err error
	if s.renderer == nil {
		err = errors.New("template renderer is unavailable")
	} else {
		err = s.renderer.RenderContext(r.Context(), &body, name, data)
	}
	if err != nil {
		slog.Error("failed to render server page", "template", name, "error", err)
		s.renderTemplateFailure(w, r, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := w.Write(body.Bytes()); err != nil {
		slog.Warn("failed to write rendered server page", "template", name, "error", err)
	}
}

// renderTemplateFailure emits the specified minimal recovery response when a
// server page cannot be rendered. API clients receive the canonical JSON error.
func (s *Server) renderTemplateFailure(w http.ResponseWriter, r *http.Request, status int) {
	if s != nil && s.renderer != nil && s.config != nil {
		manager := s.getI18nManager()
		lang := manager.ResolveLanguage(nil, r, false)
		message := manager.T(lang, "errors.recovery_message")
		if message == "errors.recovery_message" || message == "" {
			message = "The server could not complete this request. Please try again."
		}
		page := s.newPageData(w, r, manager.T(lang, "errors.recovery_title"), "error")
		page.RequestPath = ""
		data := &ErrorPageData{
			PageData:   *page,
			StatusCode: status,
			StatusText: manager.T(lang, "errors.recovery_title"),
			Message:    message,
		}
		var body bytes.Buffer
		if err := s.renderer.RenderContext(r.Context(), &body, "error", data); err == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(status)
			if _, err := w.Write(body.Bytes()); err != nil {
				slog.Warn("failed to write themed recovery response", "error", err)
			}
			return
		}
	}
	renderFallbackError(w, r, status)
}

func renderFallbackError(w http.ResponseWriter, r *http.Request, status int) {
	if acceptsJSONError(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if _, err := fmt.Fprintf(w, "{\"ok\":false,\"error\":\"SERVER_ERROR\",\"message\":%q}\n", http.StatusText(status)); err != nil {
			slog.Debug("failed to write fallback JSON error response", "error", err)
		}
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := fmt.Fprintf(w, "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>%d %s</title></head><body><main><h1>%d %s</h1><p><a href=\"/\">Home</a></p></main></body></html>", status, http.StatusText(status), status, http.StatusText(status)); err != nil {
		slog.Debug("failed to write fallback HTML error response", "error", err)
	}
}

// renderSearchError renders an error page
// Per AI.md PART 9: Never expose internal error details to users
func (s *Server) renderSearchError(w http.ResponseWriter, r *http.Request, query string, err error) {
	// Log actual error for debugging (no query logged — privacy is the product)
	slog.Error("Search error", "err", err)

	// Per AI.md canonical status table: validation errors are 400, no
	// configured/available engines is 503 (maintenance/overloaded), and
	// any other search failure is 502 (upstream search-engine failure)
	// rather than a generic 500 - mirrors src/api/api.go's discrimination.
	statusCode := http.StatusBadGateway
	switch {
	case errors.Is(err, model.ErrEmptyQuery), errors.Is(err, model.ErrInvalidCategory):
		statusCode = http.StatusBadRequest
	case errors.Is(err, model.ErrNoEngines):
		statusCode = http.StatusServiceUnavailable
	}

	// Use newPageData for TorAddress support per AI.md PART 32
	baseData := s.newPageData(w, r, i18n.RequestString(r, "search.error_title"), "error")
	baseData.Description = i18n.RequestString(r, "search.error_description")
	baseData.Query = query

	data := &ErrorPageData{
		PageData:   *baseData,
		StatusCode: statusCode,
		StatusText: i18n.RequestString(r, "search.error_title"),
		Message:    i18n.RequestString(r, "search.error_message"),
	}

	s.renderPageTemplateStatus(w, r, "error", data, statusCode)
}

// buildSearchPageData constructs a SearchPageData struct without writing any response.
// Used by renderSearchResultsWithInstant, renderNoJSSearch, and renderHTMLToText.
func (s *Server) buildSearchPageData(w http.ResponseWriter, r *http.Request, query string, results *model.SearchResults, category string, instantAnswer *instant.Answer) *SearchPageData {
	safeSearch, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("safe_search")))
	if instantAnswer != nil {
		answerCopy := *instantAnswer
		answerCopy.Content = sanitizeAnswerHTML(answerCopy.Content)
		instantAnswer = &answerCopy
	}
	s.prepareInstantWikipediaAnswer(instantAnswer)
	filters := make(url.Values)
	for name, value := range map[string]string{
		"lang":       firstNonEmptyQueryValue(r.URL.Query(), "lang", "as_lang"),
		"region":     firstNonEmptyQueryValue(r.URL.Query(), "region", "as_region"),
		"time_range": firstNonEmptyQueryValue(r.URL.Query(), "time_range", "as_time"),
		"time_from":  strings.TrimSpace(r.URL.Query().Get("time_from")),
		"time_to":    strings.TrimSpace(r.URL.Query().Get("time_to")),
	} {
		if value != "" {
			filters.Set(name, value)
		}
	}
	for _, name := range []string{"engines", "exclude_engines"} {
		for _, value := range r.URL.Query()[name] {
			if value = strings.TrimSpace(value); value != "" {
				filters.Add(name, value)
			}
		}
	}
	filterFields := make([]SearchFilterField, 0, len(filters))
	for _, name := range []string{"lang", "region", "time_range", "time_from", "time_to", "engines", "exclude_engines"} {
		for _, value := range filters[name] {
			filterFields = append(filterFields, SearchFilterField{Name: name, Value: value})
		}
	}

	baseData := s.newPageData(w, r, query, "search")
	baseData.Description = fmt.Sprintf("Search results for: %s", query)
	baseData.Query = query
	baseData.Category = category

	pageResults := append([]model.SearchResult(nil), results.GetPage(results.Page)...)
	if s.config.Server.ImageProxy.Enabled {
		for i := range pageResults {
			if pageResults[i].Thumbnail != "" {
				pageResults[i].Thumbnail = s.proxyImageURL(pageResults[i].Thumbnail)
			}
			if pageResults[i].ImageURL == "" && pageResults[i].Metadata != nil {
				pageResults[i].ImageURL, _ = pageResults[i].Metadata["full_image"].(string)
			}
			if pageResults[i].ImageURL != "" {
				pageResults[i].ImageURL = s.proxyImageURL(pageResults[i].ImageURL)
			}
		}
	}
	data := &SearchPageData{
		PageData:      *baseData,
		Query:         query,
		Category:      category,
		Results:       pageResults,
		TotalResults:  results.TotalResults,
		SearchTime:    results.SearchTime,
		Engines:       results.Engines,
		PerPage:       results.PerPage,
		SafeSearch:    safeSearch,
		Language:      firstNonEmptyQueryValue(r.URL.Query(), "lang", "as_lang"),
		Region:        firstNonEmptyQueryValue(r.URL.Query(), "region", "as_region"),
		TimeRange:     firstNonEmptyQueryValue(r.URL.Query(), "time_range", "as_time"),
		TimeFrom:      strings.TrimSpace(r.URL.Query().Get("time_from")),
		TimeTo:        strings.TrimSpace(r.URL.Query().Get("time_to")),
		FilterQuery:   filters.Encode(),
		FilterFields:  filterFields,
		InstantAnswer: instantAnswer,
	}
	if suggestions, ok := r.Context().Value(relatedSearchSuggestionsContextKey{}).(<-chan []string); ok {
		select {
		case data.RelatedSearches = <-suggestions:
		default:
			timeout := time.NewTimer(500 * time.Millisecond)
			defer timeout.Stop()
			select {
			case data.RelatedSearches = <-suggestions:
			case <-r.Context().Done():
			case <-timeout.C:
			}
		}
	}

	pageLinks := make([]int, 0, results.TotalPages)
	for page := 1; page <= results.TotalPages; page++ {
		pageLinks = append(pageLinks, page)
	}

	data.Pagination = &Pagination{
		CurrentPage: results.Page,
		TotalPages:  results.TotalPages,
		HasPrev:     results.Page > 1,
		HasNext:     results.Page < results.TotalPages,
		PrevPage:    results.Page - 1,
		NextPage:    results.Page + 1,
		Pages:       pageLinks,
	}

	return data
}

// renderSearchResultsWithInstant renders search results with optional instant answer
func (s *Server) renderSearchResultsWithInstant(w http.ResponseWriter, r *http.Request, query string, results *model.SearchResults, category string, instantAnswer *instant.Answer) {
	data := s.buildSearchPageData(w, r, query, results, category, instantAnswer)

	s.renderPageTemplate(w, r, "search", data)
}

// renderSearchResultsInline retains the fallback entry point without emitting
// markup that bypasses the shared server-rendered page shell.
func (s *Server) renderSearchResultsInline(w http.ResponseWriter, r *http.Request, _ string, _ *model.SearchResults, _ string) {
	s.renderTemplateFailure(w, r, http.StatusInternalServerError)
}

// sanitizeInput removes potentially dangerous characters from user input
func sanitizeInput(input string) string {
	// Remove any null bytes
	input = strings.ReplaceAll(input, "\x00", "")

	// Remove control characters except newlines and tabs
	var result strings.Builder
	for _, r := range input {
		if r >= 32 || r == '\n' || r == '\t' {
			result.WriteRune(r)
		}
	}

	return result.String()
}
