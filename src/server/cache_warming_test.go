package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/security"
)

func TestWarmSecurityMetadataCacheStoresBlocklistSummary(t *testing.T) {
	securityDir := t.TempDir()
	blocklistDir := filepath.Join(securityDir, "blocklists")
	if err := os.MkdirAll(blocklistDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocklistDir, "test-source.txt"), []byte("8.8.8.8\n"), 0600); err != nil {
		t.Fatal(err)
	}
	blocklists := security.NewBlocklistManagerWithSecurityDir(t.TempDir(), securityDir, []security.BlocklistSource{{
		Name: "test-source", Type: "ip", Format: "plain", Enabled: true,
	}})
	cacheStore := cache.NewMemoryCache(16, time.Minute)
	defer cacheStore.Close()

	warmSecurityMetadataCache(context.Background(), cacheStore, blocklists, nil)
	var summary struct {
		Sources []struct {
			ID        string `json:"id"`
			RuleCount int    `json:"rule_count"`
			UpdatedAt string `json:"updated_at"`
		} `json:"sources"`
		TotalRules int `json:"total_rules"`
	}
	if err := cache.ReadCacheJSON(context.Background(), cacheStore, blocklistSummaryCacheKey, &summary); err != nil {
		t.Fatalf("ReadCacheJSON(): %v", err)
	}
	if summary.TotalRules != 1 || len(summary.Sources) != 1 || summary.Sources[0].ID != "test-source" {
		t.Fatalf("cached summary = %+v, want one source and one rule", summary)
	}
}
