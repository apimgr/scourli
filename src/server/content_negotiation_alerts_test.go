package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAlertCreateFrontendJSONUsesConfiguredAPIPrefix(t *testing.T) {
	got, ok := frontendAPIPathForPrefix("/alerts", "/api/v2")
	if !ok || got != "/api/v2/alerts" {
		t.Fatalf("frontendAPIPathForPrefix(/alerts) = (%q, %t), want (/api/v2/alerts, true)", got, ok)
	}
}

func TestAlertCreateFrontendJSONUsesAPIHandler(t *testing.T) {
	server := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/alerts", strings.NewReader("{"))
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("POST /alerts with malformed JSON returned %d, want %d: %s", response.Code, http.StatusBadRequest, response.Body.String())
	}
	if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("POST /alerts Content-Type = %q, want JSON", contentType)
	}
}

func TestAlertManageFrontendJSONUsesConfiguredAPIPrefix(t *testing.T) {
	got, ok := frontendAPIPathForPrefix("/alerts/manage/manage-token", "/api/v2")
	if !ok || got != "/api/v2/alerts/manage-token" {
		t.Fatalf("frontendAPIPathForPrefix(alert manage) = (%q, %t), want (/api/v2/alerts/manage-token, true)", got, ok)
	}
}

func TestAlertManageFrontendJSONUsesAPIHandler(t *testing.T) {
	server := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/alerts/manage/missing-token", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("GET /alerts/manage/missing-token returned %d, want %d: %s", response.Code, http.StatusNotFound, response.Body.String())
	}
	if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("GET /alerts/manage/missing-token Content-Type = %q, want JSON", contentType)
	}
}
