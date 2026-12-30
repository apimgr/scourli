package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
)

func TestRequireOperatorRecordsSuccessInAuthLog(t *testing.T) {
	logDir := t.TempDir()
	logManager := logging.NewManager(logDir)
	t.Cleanup(func() { _ = logManager.Close() })
	cfg := config.DefaultServerConfig()
	cfg.Server.Token = "operator-token-test-value"
	server := &Server{config: cfg, logManager: logManager}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
	request.Header.Set("Authorization", "Bearer operator-token-test-value")
	response := httptest.NewRecorder()
	nextCalled := false
	server.RequireOperator(func(http.ResponseWriter, *http.Request) {
		nextCalled = true
	}).ServeHTTP(response, request)
	if !nextCalled || response.Code != http.StatusOK {
		t.Fatalf("operator request next=%t status=%d, want next and 200", nextCalled, response.Code)
	}
	authLog, err := os.ReadFile(filepath.Join(logDir, "auth.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(authLog), "event=auth_attempt") || !strings.Contains(string(authLog), "result=success") {
		t.Fatalf("successful operator auth missing from auth.log: %q", authLog)
	}
	auditLog, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(auditLog), "config.updated") {
		t.Fatalf("successful operator auth was mislabeled as a config change: %q", auditLog)
	}
}

func TestStoredBearerPrefixMatchingRequiresValidStoredAndPresentedFormats(t *testing.T) {
	for _, tokenKind := range []string{"adm_", "own_", "mtr_"} {
		stored := tokenKind + "AAAA" + strings.Repeat("A", 28)
		matchingPrefixDifferentToken := tokenKind + "AAAA" + strings.Repeat("B", 28)
		if !hasMatchingStoredBearerPrefix(matchingPrefixDifferentToken, stored, tokenKind) {
			t.Errorf("%s prefix match was not recognized", tokenKind)
		}
		if hasMatchingStoredBearerPrefix(matchingPrefixDifferentToken, "", tokenKind) {
			t.Errorf("%s prefix matched with no stored token", tokenKind)
		}
		if hasMatchingStoredBearerPrefix(matchingPrefixDifferentToken, tokenKind+"AAAA"+strings.Repeat("!", 28), tokenKind) {
			t.Errorf("%s prefix matched malformed stored token", tokenKind)
		}
		if hasMatchingStoredBearerPrefix(tokenKind+"AAAA"+strings.Repeat("!", 28), stored, tokenKind) {
			t.Errorf("%s prefix matched malformed presented token", tokenKind)
		}
	}
}
