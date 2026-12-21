package server

import (
	"time"

	"github.com/apimgr/scourli/src/cache"
)

func newMemoryCacheBackend(ttlSeconds int) cache.Cache {
	return cache.NewMemoryCache(0, time.Duration(ttlSeconds)*time.Second)
}
