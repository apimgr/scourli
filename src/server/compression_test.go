package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestCompressionHonorsEnabledFlag(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Compression.Enabled = false
	middleware := NewMiddleware(cfg, nil)
	handler := middleware.Compress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, strings.Repeat("x", 2048))
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/search", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if got := response.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q when compression is disabled", got)
	}
}

func TestCompressionUsesConfiguredLevelAndMimeAllowlist(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Compression.Enabled = true
	cfg.Server.Compression.Gzip = true
	cfg.Server.Compression.Level = gzip.BestSpeed
	cfg.Server.Compression.MinSize = 0
	cfg.Server.Compression.MimeTypes = []string{"application/json"}
	middleware := NewMiddleware(cfg, nil)
	body := strings.Repeat("repeatable response value ", 80)
	handler := middleware.Compress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, body)
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/search", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if got := response.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := response.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", got)
	}
	if len(response.Body.Bytes()) < 10 || response.Body.Bytes()[8] != 4 {
		t.Fatalf("gzip XFL byte = %v, want configured BestSpeed marker 4", response.Body.Bytes())
	}
	reader, err := gzip.NewReader(bytes.NewReader(response.Body.Bytes()))
	if err != nil {
		t.Fatalf("open gzip response: %v", err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read gzip response: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close gzip response: %v", err)
	}
	if string(decoded) != body {
		t.Fatalf("decompressed body differs from original")
	}
}

func TestCompressionHonorsMimeAllowlistAndMinimumSize(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		contentType string
		body        string
		wantGzip    bool
	}{
		{name: "mime excluded", contentType: "text/plain", body: strings.Repeat("x", 2048)},
		{name: "below minimum", contentType: "application/json", body: strings.Repeat("x", 1024)},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := config.DefaultServerConfig()
			cfg.Server.Compression.Enabled = true
			cfg.Server.Compression.Gzip = true
			cfg.Server.Compression.MinSize = 1024
			cfg.Server.Compression.MimeTypes = []string{"application/json"}
			middleware := NewMiddleware(cfg, nil)
			handler := middleware.Compress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", testCase.contentType)
				_, _ = io.WriteString(w, testCase.body)
			}))
			request := httptest.NewRequest(http.MethodGet, "/response", nil)
			request.Header.Set("Accept-Encoding", "gzip")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if got := response.Header().Get("Content-Encoding") == "gzip"; got != testCase.wantGzip {
				t.Fatalf("compressed = %t, want %t", got, testCase.wantGzip)
			}
		})
	}
}

func TestAcceptsGzipHonorsQualityAndWildcard(t *testing.T) {
	for _, testCase := range []struct {
		value string
		want  bool
	}{
		{value: "gzip", want: true},
		{value: "gzip;q=0", want: false},
		{value: "br, *;q=0.5", want: true},
		{value: "br, *;q=0", want: false},
		{value: "gzip;q=invalid", want: false},
	} {
		if got := acceptsGzip(testCase.value); got != testCase.want {
			t.Errorf("acceptsGzip(%q) = %t, want %t", testCase.value, got, testCase.want)
		}
	}
}
