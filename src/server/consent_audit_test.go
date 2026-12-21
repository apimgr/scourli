package server

import (
	"bufio"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
)

func TestLogConsentUpdatedRecordsPolicyVersionAndFullAddress(t *testing.T) {
	logDir := filepath.Join(newProjectTempDir(t), "logs")
	logManager := logging.NewManager(logDir)
	t.Cleanup(func() {
		if err := logManager.Close(); err != nil {
			t.Errorf("close log manager: %v", err)
		}
	})

	cfg := config.DefaultServerConfig()
	cfg.Privacy.Consent.PolicyVersion = "2026-01"
	s := &Server{config: cfg, logManager: logManager}
	r := httptest.NewRequest("POST", "/server/consent", nil)
	r.RemoteAddr = "203.0.113.44:12345"
	s.logConsentUpdated(r, map[string]bool{
		"essential":   true,
		"preferences": false,
		"analytics":   false,
	})

	file, err := os.Open(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatalf("open audit log: %v", err)
	}
	defer file.Close()

	var entry logging.AuditEntry
	if err := json.NewDecoder(bufio.NewReader(file)).Decode(&entry); err != nil {
		t.Fatalf("decode audit entry: %v", err)
	}
	if entry.Event != logging.AuditActionConsentUpdated {
		t.Errorf("event = %q, want %q", entry.Event, logging.AuditActionConsentUpdated)
	}
	if entry.Actor.Type != "anonymous" || entry.Actor.ID != "" {
		t.Errorf("anonymous actor = %+v, want anonymous with no ID", entry.Actor)
	}
	if entry.Actor.IP != "203.0.113.44" {
		t.Errorf("actor IP = %q, want full address 203.0.113.44", entry.Actor.IP)
	}
	if entry.Details["policy_version"] != "2026-01" {
		t.Errorf("policy_version = %v, want 2026-01", entry.Details["policy_version"])
	}
	if entry.Details["consent_type"] != "cookie_categories" {
		t.Errorf("consent_type = %v, want cookie_categories", entry.Details["consent_type"])
	}
}
