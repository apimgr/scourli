package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/config"
)

func TestBackupTestAPIRequiresOperatorAndVerifiesNamedArchive(t *testing.T) {
	root := t.TempDir()
	config.SetConfigDirOverride(filepath.Join(root, "config"))
	config.SetDataDirOverride(filepath.Join(root, "data"))
	config.SetBackupDirOverride(filepath.Join(root, "backups"))
	t.Cleanup(func() {
		config.SetConfigDirOverride("")
		config.SetDataDirOverride("")
		config.SetBackupDirOverride("")
	})
	if err := os.MkdirAll(config.GetConfigDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.GetConfigDir(), "server.yml"), []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	filename := config.ProjectName + "_backup_2026-12-30.tar.gz"
	manager := backup.NewManager()
	if _, err := manager.CreateAt(filename, time.Date(2026, 12, 30, 2, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("create backup fixture: %v", err)
	}
	cfg := config.DefaultServerConfig()
	cfg.Server.Token = "operator-test-token"
	handler := NewHandler(cfg, nil, nil)

	unauthorized := httptest.NewRecorder()
	handler.handleBackupTest(unauthorized, httptest.NewRequest(http.MethodPost, "/api/v1/server/backup/test", strings.NewReader(`{"backup_file":"`+filename+`"}`)))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want %d", unauthorized.Code, http.StatusUnauthorized)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/backup/test", strings.NewReader(`{"backup_file":"`+filename+`"}`))
	request.Header.Set("Authorization", "Bearer operator-test-token")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.handleBackupTest(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("named backup status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want private, no-store", response.Header().Get("Cache-Control"))
	}
	var result struct {
		Data backupTestResponse `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatalf("decode backup test response: %v", err)
	}
	if !result.Data.Passed || len(result.Data.Archives) != 1 || result.Data.Archives[0].Filename != filename {
		t.Fatalf("backup test data = %#v, want one passing named archive", result.Data)
	}
}

func TestBackupTestAPIRejectsUnsafeAndUnknownRequests(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Token = "operator-test-token"
	handler := NewHandler(cfg, nil, nil)
	for _, test := range []struct {
		body string
		want int
	}{
		{body: `{"backup_file":"../secret.tar.gz"}`, want: http.StatusUnprocessableEntity},
		{body: `{"backup_file":"safe.tar.gz","password":"secret"}`, want: http.StatusBadRequest},
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/server/backup/test", strings.NewReader(test.body))
		request.Header.Set("Authorization", "Bearer operator-test-token")
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.handleBackupTest(response, request)
		if response.Code != test.want {
			t.Errorf("body %s status = %d, want %d: %s", test.body, response.Code, test.want, response.Body.String())
		}
	}
}
