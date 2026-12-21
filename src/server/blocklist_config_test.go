package server

import (
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func boolPointer(value bool) *bool {
	return &value
}

func TestBlocklistSourcesKeepsBuiltInAndAddsOnlyExtraSources(t *testing.T) {
	sources := blocklistSources([]config.BlocklistSourceConfig{
		{ID: "firehol_level1", URL: "https://feeds.example.net/firehol", Type: "ip", Format: "cidr", Enabled: boolPointer(false)},
		{ID: "FIREHOL_LEVEL1", URL: "https://feeds.example.net/firehol", Type: "ip", Format: "cidr", Enabled: boolPointer(false)},
		{ID: "phishing_domains", URL: "https://feeds.example.net/domains", Type: "domain", Enabled: boolPointer(true)},
		{ID: "UpperCase", URL: "https://feeds.example.net/domains", Type: "domain", Enabled: boolPointer(true)},
		{ID: "hyphen-name", URL: "https://feeds.example.net/domains", Type: "domain", Enabled: boolPointer(true)},
		{ID: "invalid", URL: "http://feeds.example.net/domains", Type: "domain", Enabled: boolPointer(true)},
	})
	if len(sources) != 2 {
		t.Fatalf("got %d sources, want built-in and one valid extra", len(sources))
	}
	if sources[0].URL != "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset" || !sources[0].Enabled {
		t.Errorf("built-in source changed = %#v", sources[0])
	}
	if sources[1].Name != "phishing_domains" || sources[1].Type != "domain" || !sources[1].Enabled {
		t.Errorf("custom domain source = %#v", sources[1])
	}
}

func TestBlocklistSourcesDefaultEnabledAndFormat(t *testing.T) {
	sources := blocklistSources([]config.BlocklistSourceConfig{{
		ID:   "custom_feed",
		URL:  "https://feeds.example.net/list",
		Type: "ip",
	}})
	if len(sources) != 2 {
		t.Fatalf("got %d sources, want built-in and custom feed", len(sources))
	}
	if source := sources[1]; source.Format != "auto" || !source.Enabled {
		t.Fatalf("custom source defaults = %#v, want format auto and enabled", source)
	}
}
