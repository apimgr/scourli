package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/geoip"
	"github.com/apimgr/scourli/src/security"
)

const (
	blocklistSummaryCacheKey = "v1:security:blocklist"
	geoIPInfoCacheKey        = "v1:geoip:info"
)

func warmSecurityMetadataCache(ctx context.Context, cacheStore cache.Cache, blocklists *security.BlocklistManager, geoIPLookup *geoip.Lookup) {
	if cacheStore == nil {
		return
	}
	if blocklists != nil {
		if err := cache.WriteCacheJSON(ctx, cacheStore, blocklistSummaryCacheKey, blocklists.CacheSummary(), time.Hour); err != nil {
			slog.Warn("failed to warm blocklist summary cache", "error", err)
		}
	}
	if geoIPLookup != nil {
		if err := cache.WriteCacheJSON(ctx, cacheStore, geoIPInfoCacheKey, geoIPLookup.DatabaseInfo(), 7*24*time.Hour); err != nil {
			slog.Warn("failed to warm GeoIP metadata cache", "error", err)
		}
	}
}
