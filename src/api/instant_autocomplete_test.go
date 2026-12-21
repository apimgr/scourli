package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/instant"
)

func TestAutocompleteHashPrefixReturnsAllInstantAnswerCompletions(t *testing.T) {
	handler := newTestHandler()
	handler.SetInstantManager(instant.NewManager(nil))
	providerCalls := 0
	handler.SetSuggestionProviders(func(_ context.Context, _ string) []string {
		providerCalls++
		return []string{"provider suggestion"}
	}, nil)

	request := httptest.NewRequest(http.MethodGet, APIPrefix+"/autocomplete?q=%23", nil)
	response := httptest.NewRecorder()
	handler.handleAutocomplete(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("autocomplete status = %d, want %d; body: %s", response.Code, http.StatusOK, response.Body.String())
	}

	var envelope struct {
		OK   bool     `json:"ok"`
		Data []string `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil {
		t.Fatalf("decode autocomplete response: %v", err)
	}
	if !envelope.OK {
		t.Fatal("autocomplete response did not report success")
	}
	if len(envelope.Data) < 25 {
		t.Fatalf("hash completion count = %d, want at least 25 instant-answer widgets", len(envelope.Data))
	}
	for _, suggestion := range envelope.Data {
		if !strings.HasPrefix(suggestion, "#") {
			t.Errorf("suggestion %q is missing the # prefix", suggestion)
		}
	}
	if providerCalls != 0 {
		t.Errorf("provider autocomplete called %d times for the local # completion list", providerCalls)
	}
}

func TestAutocompleteHashPrefixFiltersCompletions(t *testing.T) {
	handler := newTestHandler()
	handler.SetInstantManager(instant.NewManager(nil))
	request := httptest.NewRequest(http.MethodGet, APIPrefix+"/autocomplete?q=%23we", nil)
	response := httptest.NewRecorder()
	handler.handleAutocomplete(response, request)

	var envelope struct {
		OK   bool     `json:"ok"`
		Data []string `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil {
		t.Fatalf("decode autocomplete response: %v", err)
	}
	if !envelope.OK || len(envelope.Data) == 0 {
		t.Fatalf("autocomplete response = %#v, want matching weather completions", envelope)
	}
	for _, suggestion := range envelope.Data {
		if !strings.HasPrefix(strings.ToLower(suggestion), "#we") {
			t.Errorf("suggestion %q does not match #we", suggestion)
		}
	}
}
