package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestBrowserReportIPRetainsFullClientAddress(t *testing.T) {
	configuration := config.DefaultServerConfig()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/nel", nil)
	request.RemoteAddr = "74.50.113.149:4567"
	server := &Server{config: configuration}

	if got := server.browserReportIP(request); got != "74.50.113.149" {
		t.Fatalf("browser-report client IP = %q, want full address", got)
	}
}

func TestReportGroupFromPath(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{"csp", "/api/v1/server/reports/csp", "csp"},
		{"nel", "/api/v1/server/reports/nel", "nel"},
		{"default", "/api/v1/server/reports/default", "default"},
		{"trailing slash", "/api/v1/server/reports/csp/", "csp"},
		{"empty name falls back to default", "/api/v1/server/reports/", "default"},
		{"no reports segment", "/api/v1/server/other", "default"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := reportGroupFromPath(tt.path); got != tt.want {
				t.Errorf("reportGroupFromPath(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

func TestExtractReportDirective(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
		want        string
	}{
		{
			name:        "empty body",
			contentType: "application/csp-report",
			body:        "",
			want:        "-",
		},
		{
			name:        "legacy csp effective-directive",
			contentType: "application/csp-report",
			body:        `{"csp-report":{"effective-directive":"script-src","violated-directive":"script-src 'self'"}}`,
			want:        "script-src",
		},
		{
			name:        "legacy csp falls back to violated-directive",
			contentType: "application/csp-report",
			body:        `{"csp-report":{"violated-directive":"img-src 'self'"}}`,
			want:        "img-src",
		},
		{
			name:        "reporting api csp-violation",
			contentType: "application/reports+json",
			body:        `[{"type":"csp-violation","body":{"effectiveDirective":"style-src"}}]`,
			want:        "style-src",
		},
		{
			name:        "reporting api nel uses type",
			contentType: "application/reports+json",
			body:        `[{"type":"network-error","body":{}}]`,
			want:        "network-error",
		},
		{
			name:        "garbage body",
			contentType: "application/reports+json",
			body:        `not json`,
			want:        "-",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractReportDirective(tt.contentType, []byte(tt.body))
			if got != tt.want {
				t.Errorf("extractReportDirective() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTruncateDirective(t *testing.T) {
	long := make([]byte, maxReportDirectiveLen+50)
	for i := range long {
		long[i] = 'a'
	}
	if got := truncateDirective(string(long)); len(got) != maxReportDirectiveLen {
		t.Errorf("truncateDirective length = %d, want %d", len(got), maxReportDirectiveLen)
	}
	if got := truncateDirective("script-src\n'none'"); got != "script-src" {
		t.Errorf("truncateDirective directive token = %q, want %q", got, "script-src")
	}
}

func TestSafeReportTypeRejectsLogInjection(t *testing.T) {
	for _, value := range []string{"csp", "network-error", "default_1"} {
		if got := safeReportType(value); got != value {
			t.Errorf("safeReportType(%q) = %q, want unchanged", value, got)
		}
	}
	for _, value := range []string{"../secret", "csp\nforged", strings.Repeat("x", 65)} {
		if got := safeReportType(value); got != "other" {
			t.Errorf("safeReportType(%q) = %q, want other", value, got)
		}
	}
}

func TestBrowserReportRouteMediaTypeAndBodyContracts(t *testing.T) {
	server := &Server{}
	for _, testCase := range []struct {
		name        string
		path        string
		contentType string
		status      int
		errorCode   string
	}{
		{name: "unsupported media type", path: "/api/v1/server/reports/csp", contentType: "application/json", status: http.StatusUnsupportedMediaType, errorCode: "UNSUPPORTED_MEDIA_TYPE"},
		{name: "unknown report type", path: "/api/v1/server/reports/unknown", contentType: "application/reports+json", status: http.StatusNotFound, errorCode: "NOT_FOUND"},
		{name: "malformed supported report stays bodyless", path: "/api/v1/server/reports/csp", contentType: "application/csp-report", status: http.StatusNoContent},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, testCase.path, strings.NewReader("malformed"))
			request.Header.Set("Content-Type", testCase.contentType)
			response := httptest.NewRecorder()
			server.handleBrowserReport(response, request)
			if response.Code != testCase.status {
				t.Fatalf("response status = %d, want %d; body=%q", response.Code, testCase.status, response.Body.String())
			}
			if testCase.errorCode == "" {
				if response.Body.Len() != 0 {
					t.Fatalf("bodyless report response returned %q", response.Body.String())
				}
				return
			}
			var payload struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode canonical error envelope: %v", err)
			}
			if payload.OK || payload.Error != testCase.errorCode {
				t.Fatalf("error response = %#v, want ok=false and error=%q", payload, testCase.errorCode)
			}
		})
	}
}

func TestSupportedBrowserReportMediaTypes(t *testing.T) {
	for _, testCase := range []struct {
		reportType string
		mediaType  string
		want       bool
	}{
		{reportType: "csp", mediaType: "application/csp-report", want: true},
		{reportType: "nel", mediaType: "application/reports+json", want: true},
		{reportType: "default", mediaType: "application/reports+json", want: true},
		{reportType: "csp", mediaType: "application/reports+json"},
		{reportType: "nel", mediaType: "application/csp-report"},
		{reportType: "unknown", mediaType: "application/reports+json"},
	} {
		if got := supportedReportMediaType(testCase.reportType, testCase.mediaType); got != testCase.want {
			t.Errorf("supportedReportMediaType(%q, %q) = %t, want %t", testCase.reportType, testCase.mediaType, got, testCase.want)
		}
	}
}

func TestParseBrowserReportSeparatesCSPAndOtherReports(t *testing.T) {
	parsed := parseBrowserReport("application/reports+json", []byte(`[
		{"type":"network-error","body":{"status_code":503}},
		{"type":"csp-violation","body":{"effectiveDirective":"script-src","blockedURL":"https://example.test/path?token=secret"}}
	]`))
	if !parsed.valid || parsed.cspCount != 1 || parsed.otherCount != 1 || parsed.directive != "script-src" || parsed.blockedURI != "https://example.test" {
		t.Fatalf("parsed browser report = %#v", parsed)
	}
	if malformed := parseBrowserReport("application/reports+json", []byte(`[{"type":"network-error"}]`)); malformed.valid {
		t.Fatalf("report with missing body was accepted: %#v", malformed)
	}
	if malformed := parseBrowserReport("application/csp-report", []byte(`{"unexpected":{}}`)); malformed.valid {
		t.Fatalf("legacy report with missing csp-report was accepted: %#v", malformed)
	}
}

func TestBrowserReportOversizedBodyIsDiscarded(t *testing.T) {
	server := &Server{}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/csp", strings.NewReader(strings.Repeat("x", maxReportBodyBytes+1)))
	request.Header.Set("Content-Type", "application/csp-report")
	response := httptest.NewRecorder()
	server.handleBrowserReport(response, request)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("oversized report response = %d %q, want empty 204", response.Code, response.Body.String())
	}
}

func TestExtractReportBlockedURISanitizesPathsAndCategories(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
		want        string
	}{
		{name: "legacy strips path and query", contentType: "application/csp-report", body: `{"csp-report":{"blocked-uri":"https://Example.test:8443/private/path?token=secret#fragment"}}`, want: "https://example.test:8443"},
		{name: "legacy drops default port", contentType: "application/csp-report", body: `{"csp-report":{"blocked-uri":"https://Example.test:443/path"}}`, want: "https://example.test"},
		{name: "reporting api data category", contentType: "application/reports+json", body: `[{"type":"csp-violation","body":{"blockedURL":"data:text/html,secret"}}]`, want: "data:"},
		{name: "reporting api blob category", contentType: "application/reports+json", body: `[{"type":"csp-violation","body":{"blockedURL":"blob:https://example.test/secret"}}]`, want: "blob:"},
		{name: "inline category", contentType: "application/reports+json", body: `[{"type":"csp-violation","body":{"blockedURL":"inline"}}]`, want: "inline"},
		{name: "eval category", contentType: "application/reports+json", body: `[{"type":"csp-violation","body":{"blockedURL":"eval"}}]`, want: "eval"},
		{name: "unknown scheme category", contentType: "application/csp-report", body: `{"csp-report":{"blocked-uri":"chrome-extension://secret/path"}}`, want: "other"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if got := extractReportBlockedURI(testCase.contentType, []byte(testCase.body)); got != testCase.want {
				t.Fatalf("extractReportBlockedURI() = %q, want %q", got, testCase.want)
			}
		})
	}
}
