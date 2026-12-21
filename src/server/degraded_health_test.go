package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/config"
)

func TestFrontendHealthTextShowsTranslatedDegradedReasons(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatalf("i18n.DefaultManager(): %v", err)
	}
	s := &Server{config: config.DefaultServerConfig(), i18nManager: manager}
	response := &HealthResponse{
		Status:          "degraded",
		DegradedReasons: []string{"server_token_invalid", "secrets_unreadable", "config_conflict"},
		Checks:          ChecksInfo{Database: "ok", Cache: "ok", Disk: "ok", Scheduler: "ok"},
	}
	w := httptest.NewRecorder()
	s.respondHealthText(w, response, "en")
	body := w.Body.String()
	for _, expected := range []string{"Reason: The server operator token is invalid.", "Reason: The secrets file could not be read.", "Reason: Conflicting legacy configuration keys were preserved."} {
		if !strings.Contains(body, expected) {
			t.Errorf("health text omitted degraded reason %q: %s", expected, body)
		}
	}
}

func TestHealthHTMLShowsDegradedReasons(t *testing.T) {
	server := newTestServer(t)
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 64580\n  ssl:\n    dns01:\n      provider: cloudflare\n    letsencrypt:\n      provider: route53\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: invalid-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loadedConfig, err := config.LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("config.LoadServerConfigFromFile(): %v", err)
	}
	server.config = loadedConfig
	server.refreshHealthResponseSnapshot()
	request := httptest.NewRequest("GET", "/server/healthz", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.handleHealthz(response, request)
	if !strings.Contains(response.Body.String(), "The server operator token is invalid.") || !strings.Contains(response.Body.String(), "Conflicting legacy configuration keys were preserved.") {
		t.Fatalf("health HTML omitted degraded reason: %s", response.Body.String())
	}
}
