package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/config"
)

func TestBackupTestWebPageRequiresOperatorAndVerifiesArchive(t *testing.T) {
	server := newTestServer(t)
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
	if err := server.ownerManager.EnsureSystemOwner(t.Context()); err != nil {
		t.Fatalf("ensure system owner: %v", err)
	}
	previousOperatorToken := server.config.GetServerSettingsSnapshot().Token
	operatorToken := "adm_" + "Abcdefgh23456789Abcdefgh23456789"
	server.config.Server.Token = operatorToken
	t.Cleanup(func() { server.config.Server.Token = previousOperatorToken })
	router := server.setupRoutes()

	pageRequest := newHTMLPageRequest(http.MethodGet, "/server/backup/test", nil)
	pageRequest.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: operatorToken})
	pageResponse := httptest.NewRecorder()
	router.ServeHTTP(pageResponse, pageRequest)
	if pageResponse.Code != http.StatusOK {
		t.Fatalf("operator GET status = %d, want %d: %s", pageResponse.Code, http.StatusOK, pageResponse.Body.String())
	}
	for _, required := range []string{`name="backup_file"`, `action="/server/backup/test"`, `name="csrf_token"`} {
		if !strings.Contains(pageResponse.Body.String(), required) {
			t.Errorf("backup test page is missing %q", required)
		}
	}
	csrfToken := conformanceInputValue(t, pageResponse.Body.String(), "csrf_token")
	csrfCookieName := server.config.Server.Security.CSRF.CookieName
	if csrfCookieName == "" {
		csrfCookieName = "csrf_token"
	}
	var csrfCookie *http.Cookie
	for _, cookie := range pageResponse.Result().Cookies() {
		if cookie.Name == csrfCookieName {
			csrfCookie = cookie
			break
		}
	}
	if csrfCookie == nil {
		t.Fatalf("backup test GET did not issue %q cookie", csrfCookieName)
	}
	fieldName := server.config.Server.Security.CSRF.FieldName
	if fieldName == "" {
		fieldName = "csrf_token"
	}
	form := url.Values{fieldName: {csrfToken}, "backup_file": {filename}}
	request := httptest.NewRequest(http.MethodPost, "/server/backup/test", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.RemoteAddr = pageRequest.RemoteAddr
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: operatorToken})
	request.AddCookie(csrfCookie)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("operator POST status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	for _, required := range []string{filename, "Backup test passed", "Checksum valid", "OK"} {
		if !strings.Contains(response.Body.String(), required) {
			t.Errorf("backup test result page is missing %q", required)
		}
	}
}
