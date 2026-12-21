package server

import (
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestCORSResolutionTierDistinguishesRemoteKeyword(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultServerConfig()
	cfg.Server.CORS.AllowedOrigins = nil
	cfg.Web.CORS = "remote"
	middleware := NewMiddleware(cfg, nil)
	middleware.learnedCORS["https://learned.example"] = struct{}{}

	if got := middleware.corsResolutionTier("https://learned.example"); got != "remote_keyword" {
		t.Fatalf("corsResolutionTier() = %q, want remote_keyword", got)
	}

	cfg.Web.CORS = "https://configured.example"
	if got := middleware.corsResolutionTier("https://learned.example"); got != "reverse_proxy_learned" {
		t.Fatalf("corsResolutionTier() = %q, want reverse_proxy_learned", got)
	}
}
