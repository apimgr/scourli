package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/sourcehealth"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/health"
	"github.com/apimgr/scourli/src/search"
	"github.com/apimgr/scourli/src/ssl"
)

var healthKeySeparators = regexp.MustCompile(`[^a-z0-9]+`)

func newHealthRegistry(server *Server) *health.Registry {
	checks := health.NewRegistry()
	if server == nil {
		return checks
	}
	registerCheck := func(key string, critical bool, fn health.CheckFunc) {
		if err := checks.Register(key, critical, fn); err != nil {
			slog.Error("health check registration failed", "key", key, "err", err)
		}
	}
	registerStat := func(key string, fn health.StatFunc) {
		if err := checks.RegisterStat(key, fn); err != nil {
			slog.Error("health stat registration failed", "key", key, "err", err)
		}
	}
	registerCore := func(key string, fn health.CheckFunc) {
		if err := checks.RegisterCore(key, true, fn); err != nil {
			slog.Error("core health check registration failed", "key", key, "err", err)
		}
	}
	registerCore("database", func() string {
		if server.schemaInitializationFailed.Load() {
			slog.Warn("health probe failed", "check", "database", "reason", "schema initialization failed")
			return "error"
		}
		if server.dbManager == nil {
			slog.Warn("health probe failed", "check", "database", "reason", "database manager unavailable")
			return "error"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := server.dbManager.Probe(ctx); err != nil {
			slog.Warn("health probe failed", "check", "database", "err", err)
			return "error"
		}
		return "ok"
	})
	registerCore("cache", func() string {
		if server.cacheProbeBackend == nil {
			slog.Warn("health probe failed", "check", "cache", "reason", "probe backend unavailable")
			return "error"
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := server.cacheProbeBackend.Probe(ctx); err != nil {
			slog.Warn("health probe failed", "check", "cache", "err", err)
			return "error"
		}
		return "ok"
	})
	registerCore("disk", func() string {
		dataDir := config.GetDataDir()
		if dataDir == "" {
			slog.Warn("health probe failed", "check", "disk", "reason", "data directory unavailable")
			return "error"
		}
		if err := probeHealthDisk(dataDir); err != nil {
			slog.Warn("health probe failed", "check", "disk", "err", err)
			return "error"
		}
		return "ok"
	})
	registerCore("scheduler", func() string {
		if server.scheduler == nil {
			slog.Warn("health probe failed", "check", "scheduler", "reason", "scheduler unavailable")
			return "error"
		}
		if !server.scheduler.Healthy(time.Now()) {
			slog.Warn("health probe failed", "check", "scheduler", "reason", "heartbeat is stale")
			return "error"
		}
		return "ok"
	})
	registerStat("requests_total", func() int64 { return server.getRequestsTotal() })
	registerStat("requests_24h", func() int64 { return server.getRequests24h() })
	registerStat("cache_fallback", func() int64 {
		if server.rateLimiter != nil && server.rateLimiter.CacheFallback() {
			return 1
		}
		return 0
	})
	registry := server.registry
	var engines []search.Engine
	if registry != nil {
		engines = registry.GetAll()
		sort.Slice(engines, func(i, j int) bool { return engines[i].Name() < engines[j].Name() })
		for _, configured := range engines {
			current := configured
			sourceID := current.Name()
			key := "engine_" + healthKeySeparators.ReplaceAllString(strings.ToLower(sourceID), "_")
			key = strings.Trim(key, "_")
			registerCheck(key, false, func() string {
				if !current.IsEnabled() {
					return "disabled"
				}
				if sourcehealth.Status(sourceID) == "error" {
					return "error"
				}
				return engineHealthStatus(current)
			})
		}
		if len(engines) > 0 {
			registerCheck("engines", false, func() string {
				okCount := 0
				failed := false
				enabledCount := 0
				for _, configured := range engines {
					if !configured.IsEnabled() {
						continue
					}
					enabledCount++
					switch engineHealthStatus(configured) {
					case "ok":
						okCount++
					case "degraded":
						okCount++
						failed = true
					default:
						failed = true
					}
				}
				if enabledCount == 0 || okCount == 0 {
					return "error"
				}
				if failed {
					return "degraded"
				}
				return "ok"
			})
		}
		registerStat("engines_total", func() int64 {
			var count int64
			for _, configured := range engines {
				if configured.IsEnabled() {
					count++
				}
			}
			return count
		})
		registerStat("engines_healthy", func() int64 {
			var count int64
			for _, configured := range engines {
				if configured.IsEnabled() && engineHealthStatus(configured) == "ok" {
					count++
				}
			}
			return count
		})
	}
	for _, database := range []string{"asn", "city_ipv4", "city_ipv6", "country"} {
		name := database
		registerCheck("geoip_"+name, false, func() string {
			if !geoIPDatabaseEnabled(name) {
				return "disabled"
			}
			if server.geoipLookup == nil {
				return "error"
			}
			return server.geoipLookup.DatabaseHealth()[name]
		})
	}
	if server.blocklistManager != nil {
		names := server.blocklistManager.HealthSourceNames()
		sort.Strings(names)
		for _, sourceName := range names {
			name := sourceName
			key := "blocklist_" + strings.Trim(healthKeySeparators.ReplaceAllString(strings.ToLower(name), "_"), "_")
			registerCheck(key, false, func() string {
				status, ok := server.blocklistManager.HealthStates()[name]
				if !ok {
					return "disabled"
				}
				return status
			})
		}
	}
	if server.widgetManager != nil {
		for _, sourceID := range server.widgetManager.HealthSourceNames() {
			id := sourceID
			registerCheck(id, false, func() string { return sourcehealth.Status(id) })
		}
	}
	registerCheck("dependency_countries", false, func() string {
		return sourcehealth.Status("direct.countries")
	})
	registerCheck("data_countries", false, func() string {
		if server.directManager == nil {
			return "error"
		}
		return server.directManager.CountryDatasetHealthStatus()
	})
	if server.cveManager != nil {
		registerCheck("cve_nvd", false, func() string {
			if server.cveManager == nil {
				return "error"
			}
			state := server.cveManager.SourceHealthState("nvd")
			if state == "error" {
				return "error"
			}
			if state == "degraded" && server.cveManager.Count() > 0 {
				return "degraded"
			}
			return nvdHealthStatus(server.cveManager.Count(), server.cveManager.LastSync(), time.Now())
		})
		for _, sourceName := range server.cveManager.HealthSourceNames() {
			if sourceName == "nvd" {
				continue
			}
			name := sourceName
			key := "data_cve_" + strings.Trim(healthKeySeparators.ReplaceAllString(strings.ToLower(name), "_"), "_")
			registerCheck(key, false, func() string {
				return server.cveManager.SourceHealthState(name)
			})
		}
	}
	if server.config != nil && server.config.Data.Trivy.Enabled {
		registerCheck("trivy_db", false, func() string {
			if server.cveManager == nil {
				return "error"
			}
			return server.cveManager.TrivyHealthStatus()
		})
	}
	registerCheck("data_ssl_dns_providers", false, func() string {
		if server.config == nil || !server.config.Server.SSL.Enabled || !server.config.Server.SSL.LetsEncrypt.Enabled {
			return "disabled"
		}
		return ssl.DNSProviderCatalogHealth()
	})
	if server.i18nManager != nil {
		for _, language := range server.i18nManager.SupportedLanguageCodes() {
			code := language
			registerCheck("data_locale_"+code, false, func() string {
				if _, ok := i18n.GetLanguage(code); !ok {
					return "error"
				}
				data, err := fs.ReadFile(i18n.LocalesFS(), "locales/"+code+".json")
				if err != nil {
					return "error"
				}
				var translations map[string]any
				if err := json.Unmarshal(data, &translations); err != nil || len(translations) == 0 {
					return "error"
				}
				return "ok"
			})
		}
	}
	registerCheck("dependency_tls_certificate", false, func() string {
		if server.config == nil || !server.config.Server.SSL.Enabled {
			return "disabled"
		}
		if server.tlsManager == nil {
			return "error"
		}
		return server.tlsManager.HealthStatus()
	})
	return checks
}

func probeHealthDisk(dataDir string) error {
	file, err := os.CreateTemp(dataDir, ".healthz-probe-*")
	if err != nil {
		return err
	}
	name := file.Name()
	probeValue := []byte("health")
	written, writeErr := file.Write(probeValue)
	if writeErr != nil || written != len(probeValue) {
		if writeErr == nil {
			writeErr = io.ErrShortWrite
		}
		return errors.Join(writeErr, file.Close(), os.Remove(name))
	}
	if err := file.Close(); err != nil {
		return errors.Join(err, os.Remove(name))
	}
	if err := os.Remove(name); err != nil {
		return err
	}
	used, total, err := backup.DiskUsage(dataDir)
	if err != nil {
		return err
	}
	if used > total || total-used < 64*1024*1024 {
		return errors.New("insufficient disk space")
	}
	return nil
}

func nvdHealthStatus(count int, lastSync, now time.Time) string {
	if count <= 0 {
		return "error"
	}
	if lastSync.IsZero() || now.Sub(lastSync) > 72*time.Hour {
		return "degraded"
	}
	return "ok"
}

func geoIPDatabaseEnabled(name string) bool {
	switch name {
	case "asn", "country", "city_ipv4", "city_ipv6":
		return true
	default:
		return false
	}
}

func engineHealthStatus(configured search.Engine) string {
	provider, ok := configured.(interface{ GetHealth() search.EngineHealth })
	if !ok {
		return "error"
	}
	switch provider.GetHealth().Status {
	case "healthy", "unknown":
		return "ok"
	case "degraded":
		return "degraded"
	default:
		return "error"
	}
}
