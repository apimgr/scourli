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

func TestSourceDetailsCommandDisplaysOperatorFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.Path, "/api/v1/server/source-details"; got != want {
			t.Errorf("request path = %q, want %q", got, want)
		}
		if got, want := r.Header.Get("Authorization"), "Bearer operator-token"; got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":[{"source_id":"nvd","kind":"gone","status":404,"url":"https://example.test/feed","reason":"HTTP 404","detected_at":"2026-12-27T12:00:00Z"}]}`))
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
	commandErr := newSourceDetailsCommand().run(nil)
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
		t.Fatalf("source-details command error = %v", commandErr)
	}
	for _, want := range []string{"nvd", "gone", "404", "https://example.test/feed", "HTTP 404"} {
		if !strings.Contains(string(output), want) {
			t.Errorf("source-details output %q does not contain %q", output, want)
		}
	}
}
