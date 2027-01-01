package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHealthDegradedReasonsAppearInJSONAndAPIText(t *testing.T) {
	health := HealthResponse{
		Status:          "degraded",
		DegradedReasons: []string{"server_token_invalid", "secrets_unreadable"},
	}
	body, err := json.Marshal(health)
	if err != nil {
		t.Fatalf("json.Marshal(): %v", err)
	}
	if !strings.Contains(string(body), `"degraded_reasons":["server_token_invalid","secrets_unreadable"]`) {
		t.Fatalf("health JSON omitted degraded reasons: %s", body)
	}
	text := formatHealthText(health)
	if !strings.Contains(text, "degraded_reasons: server_token_invalid, secrets_unreadable\n") {
		t.Fatalf("API health text omitted degraded reasons: %s", text)
	}
}
