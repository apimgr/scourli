package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestWidgetOrderAPIReadsCookieOrder(t *testing.T) {
	handler := newTestHandler()
	request := httptest.NewRequest(http.MethodGet, APIPrefix+"/server/preferences/widgets", nil)
	request.AddCookie(&http.Cookie{Name: "search_widgets", Value: "news,clock"})
	response := httptest.NewRecorder()
	handler.handleWidgetOrder(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET status = %d: %s", response.Code, response.Body.String())
	}
	var body struct {
		OK   bool `json:"ok"`
		Data struct {
			Widgets []string `json:"widgets"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !body.OK || !reflect.DeepEqual(body.Data.Widgets, []string{"news", "clock"}) {
		t.Fatalf("widget order response = %#v", body)
	}
}

func TestWidgetOrderAPIRouteRegistered(t *testing.T) {
	handler := newTestHandler()
	router := chi.NewRouter()
	handler.RegisterRoutes(router)
	request := httptest.NewRequest(http.MethodGet, APIPrefix+"/server/preferences/widgets", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("registered GET status = %d: %s", response.Code, response.Body.String())
	}
}

func TestWidgetOrderAPIMovesWidgetWithPreferenceConsent(t *testing.T) {
	t.Setenv("DOMAIN", "search.example")
	handler := newTestHandler()
	request := httptest.NewRequest(http.MethodPost, "https://search.example"+APIPrefix+"/server/preferences/widgets", strings.NewReader(`{"widget":"weather","direction":"up"}`))
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
	request.AddCookie(&http.Cookie{Name: "search_widgets", Value: "clock,weather,news"})
	response := httptest.NewRecorder()
	handler.handleWidgetOrder(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("POST status = %d: %s", response.Code, response.Body.String())
	}
	var body struct {
		OK   bool `json:"ok"`
		Data struct {
			Widgets []string `json:"widgets"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !body.OK || !reflect.DeepEqual(body.Data.Widgets, []string{"weather", "clock", "news"}) {
		t.Fatalf("widget order response = %#v", body)
	}
	var saved bool
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "search_widgets" {
			saved = cookie.Value == "weather,clock,news" && cookie.HttpOnly && cookie.Secure
		}
	}
	if !saved {
		t.Fatalf("response did not set the secure widget-order cookie: %v", response.Header().Values("Set-Cookie"))
	}
}

func TestWidgetOrderAPIRequiresConsentAndValidMoves(t *testing.T) {
	handler := newTestHandler()
	request := httptest.NewRequest(http.MethodPost, APIPrefix+"/server/preferences/widgets", strings.NewReader(`{"widget":"weather","direction":"up"}`))
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: "search_widgets", Value: "clock,weather"})
	response := httptest.NewRecorder()
	handler.handleWidgetOrder(response, request)
	var consentBody struct {
		Data struct {
			ConsentRequired bool `json:"consent_required"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &consentBody); err != nil {
		t.Fatalf("decode consent response: %v", err)
	}
	if response.Code != http.StatusOK || len(response.Result().Cookies()) != 0 || !consentBody.Data.ConsentRequired {
		t.Fatalf("consent-gated response = status %d, cookies %v, body %s", response.Code, response.Result().Cookies(), response.Body.String())
	}

	invalid := httptest.NewRequest(http.MethodPost, APIPrefix+"/server/preferences/widgets", strings.NewReader(`{"widget":"weather","direction":"sideways"}`))
	invalid.Header.Set("Content-Type", "application/json")
	invalid.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
	invalidResponse := httptest.NewRecorder()
	handler.handleWidgetOrder(invalidResponse, invalid)
	if invalidResponse.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid move status = %d, want 422: %s", invalidResponse.Code, invalidResponse.Body.String())
	}
}

func TestWidgetOrderAPIRejectsUnknownFieldsAndTrailingJSON(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "unknown field", body: `{"widget":"weather","direction":"up","extra":true}`},
		{name: "trailing JSON value", body: `{"widget":"weather","direction":"up"} {}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler := newTestHandler()
			request := httptest.NewRequest(http.MethodPost, APIPrefix+"/server/preferences/widgets", strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.handleWidgetOrder(response, request)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("POST status = %d, want 400: %s", response.Code, response.Body.String())
			}
		})
	}
}
