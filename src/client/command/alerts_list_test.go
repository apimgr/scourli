package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/client/api"
)

func TestAlertsListCommandDisplaysOperatorAlerts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/alerts" || r.Method != http.MethodGet {
			t.Errorf("request = %s %q, want GET /api/v1/alerts", r.Method, r.URL.Path)
		}
		if got, want := r.Header.Get("Authorization"), "Bearer operator-token"; got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"alerts":[{"id":"alert-1","query":"golang release","category":"general","frequency":"daily","email":"ops@example.test","status":"active","created_at":"2026-12-27T12:00:00Z"}]}}`))
	}))
	defer server.Close()

	previousClient := apiClient
	apiClient = api.NewClient(server.URL, "operator-token", 30)
	defer func() { apiClient = previousClient }()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	previousStdout := os.Stdout
	os.Stdout = writer
	commandErr := newAlertsCommand().run([]string{"list"})
	closeErr := writer.Close()
	os.Stdout = previousStdout
	defer reader.Close()
	if closeErr != nil {
		t.Fatalf("close captured stdout: %v", closeErr)
	}
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read captured stdout: %v", err)
	}
	if commandErr != nil {
		t.Fatalf("alerts list command error = %v", commandErr)
	}
	for _, want := range []string{"alert-1", "active", "golang release", "ops@example.test", "daily"} {
		if !strings.Contains(string(output), want) {
			t.Errorf("alerts list output %q does not contain %q", output, want)
		}
	}
}
