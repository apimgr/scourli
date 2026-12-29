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

func TestAlertFormFrontendJSONUsesConfiguredAPIPrefix(t *testing.T) {
	for _, path := range []string{"/alerts/new", "/alerts/created"} {
		got, ok := frontendAPIPathForPrefix(path, "/api/v2")
		if !ok || got != "/api/v2"+path {
			t.Errorf("frontendAPIPathForPrefix(%s) = (%q, %t), want (%q, true)", path, got, ok, "/api/v2"+path)
		}
	}
}

func TestAlertNewFrontendJSONReturnsFormDataWithoutCSRF(t *testing.T) {
	server := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/alerts/new?q=privacy&category=news&language=fr&region=ca&safe_search=2&engines=duckduckgo", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /alerts/new JSON returned %d: %s", response.Code, response.Body.String())
	}
	body := decodeJSONTestObject(t, response.Body.String())
	data, ok := body["data"].(map[string]any)
	if body["ok"] != true || !ok {
		t.Fatalf("alert form JSON envelope = %#v", body)
	}
	for key, want := range map[string]any{"query": "privacy", "category": "news", "language": "fr", "region": "ca", "safe_search": float64(2)} {
		if data[key] != want {
			t.Errorf("alert form %s = %#v, want %#v", key, data[key], want)
		}
	}
	for _, key := range []string{"frequency", "email_enabled", "default_rss", "default_webhook", "available_engines"} {
		if _, exists := data[key]; !exists {
			t.Errorf("alert form JSON is missing %q", key)
		}
	}
	if _, exists := data["csrf_token"]; exists {
		t.Fatal("alert form JSON leaked a presentation-only CSRF token")
	}
}

func TestAlertCreatedFrontendJSONConsumesOneTimeResult(t *testing.T) {
	server := newTestServer(t)
	const manageToken = "one-use-manage-token"
	const rssToken = "one-use-rss-token"
	cookieResponse := httptest.NewRecorder()
	cookieRequest := httptest.NewRequest(http.MethodGet, "https://search.example.test/alerts/created", nil)
	if err := server.setAlertCreateResultCookie(cookieResponse, cookieRequest, alertCreateResult{ManageToken: manageToken, RSSToken: rssToken, WebhookSecret: "one-use-webhook-secret"}); err != nil {
		t.Fatalf("set alert result cookie: %v", err)
	}
	resultCookie := cookieResponse.Result().Cookies()[0]
	request := httptest.NewRequest(http.MethodGet, "/alerts/created", nil)
	request.Header.Set("Accept", "application/json")
	request.AddCookie(resultCookie)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /alerts/created JSON returned %d: %s", response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("one-time alert result response is missing privacy headers")
	}
	data := decodeJSONTestObject(t, response.Body.String())["data"].(map[string]any)
	if !strings.Contains(data["manage_url"].(string), manageToken) || !strings.Contains(data["rss_url"].(string), rssToken) || data["webhook_secret"] != "one-use-webhook-secret" {
		t.Fatalf("one-time alert result payload = %#v", data)
	}
	if len(response.Result().Cookies()) == 0 || response.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("one-time alert result cookie was not cleared")
	}

	repeat := httptest.NewRecorder()
	repeatRequest := httptest.NewRequest(http.MethodGet, "/alerts/created", nil)
	repeatRequest.Header.Set("Accept", "application/json")
	server.Handler().ServeHTTP(repeat, repeatRequest)
	if repeat.Code != http.StatusNotFound || strings.Contains(repeat.Body.String(), manageToken) || strings.Contains(repeat.Body.String(), rssToken) || strings.Contains(repeat.Body.String(), "one-use-webhook-secret") {
		t.Fatalf("consumed result response = %d %s", repeat.Code, repeat.Body.String())
	}
}

func TestAlertCreatedFrontendJSONMissingOrInvalidCookieReturnsGenericNotFound(t *testing.T) {
	server := newTestServer(t)
	for _, cookie := range []*http.Cookie{nil, &http.Cookie{Name: alertCreateResultCookie, Value: "invalid"}} {
		request := httptest.NewRequest(http.MethodGet, "/alerts/created", nil)
		request.Header.Set("Accept", "application/json")
		if cookie != nil {
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, request)
		if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "manage_token") || strings.Contains(response.Body.String(), "rss_token") {
			t.Errorf("missing/invalid cookie response = %d %s", response.Code, response.Body.String())
		}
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
