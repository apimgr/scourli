package server

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/timing"
	"github.com/apimgr/scourli/src/mode"
)

type timingCaptureWriter struct {
	header        http.Header
	status        int
	headerAtWrite string
}

func (writer *timingCaptureWriter) Header() http.Header {
	if writer.header == nil {
		writer.header = make(http.Header)
	}
	return writer.header
}

func (writer *timingCaptureWriter) WriteHeader(status int) {
	writer.status = status
	writer.headerAtWrite = writer.Header().Get("Server-Timing")
}

func (writer *timingCaptureWriter) Write(body []byte) (int, error) {
	if writer.status == 0 {
		writer.WriteHeader(http.StatusOK)
	}
	return len(body), nil
}

func TestServerTimingDebugResponseIncludesRequestSpansBeforeBody(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebugEnabled(true)
	defer mode.SetDebugEnabled(previousDebug)

	handler := ServerTiming(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		timing.AddDatabase(request.Context(), 12*time.Millisecond)
		timing.AddRender(request.Context(), 3*time.Millisecond)
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = writer.Write([]byte("failed"))
	}))
	response := &timingCaptureWriter{}
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))

	value := response.Header().Get("Server-Timing")
	if value == "" || value != response.headerAtWrite {
		t.Fatalf("Server-Timing was not available before response bytes: at-write=%q after=%q", response.headerAtWrite, value)
	}
	for _, span := range []string{"db;dur=12.0", "render;dur=3.0", "total;dur="} {
		if !strings.Contains(value, span) {
			t.Errorf("Server-Timing %q does not contain %q", value, span)
		}
	}
	if response.status != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", response.status, http.StatusInternalServerError)
	}
}

func TestServerTimingIsAbsentOutsideDebugIncludingErrorResponses(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebugEnabled(false)
	defer mode.SetDebugEnabled(previousDebug)

	handler := ServerTiming(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Server-Timing", "secret;dur=99")
		http.Error(writer, "failed", http.StatusInternalServerError)
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if value := response.Header().Get("Server-Timing"); value != "" {
		t.Fatalf("production Server-Timing = %q, want absent", value)
	}
}

func TestServerTimingPolicyFalseSuppressesDebugHeader(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebugEnabled(true)
	defer mode.SetDebugEnabled(previousDebug)

	handler := ServerTimingWithPolicy(false)(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Server-Timing", "secret;dur=99")
		writer.WriteHeader(http.StatusOK)
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if value := response.Header().Get("Server-Timing"); value != "" {
		t.Fatalf("debug Server-Timing with policy disabled = %q, want absent", value)
	}
}

func TestServerTimingEmitsForEmptyResponsesAndDoesNotShareRequestSpans(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebugEnabled(true)
	defer mode.SetDebugEnabled(previousDebug)

	handler := ServerTiming(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/first" {
			timing.AddDatabase(request.Context(), 7*time.Millisecond)
		}
	}))
	first := httptest.NewRecorder()
	second := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/first", nil))
	handler.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/second", nil))
	if value := first.Header().Get("Server-Timing"); !strings.Contains(value, "db;dur=7.0") {
		t.Fatalf("first response Server-Timing = %q, missing first request span", value)
	}
	if value := second.Header().Get("Server-Timing"); !strings.Contains(value, "db;dur=0.0") {
		t.Fatalf("second response Server-Timing = %q, inherited another request span", value)
	}
}

func TestServerTimingPadsOnlyExistenceSensitiveResponses(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebugEnabled(false)
	defer mode.SetDebugEnabled(previousDebug)

	for _, test := range []struct {
		path string
		want time.Duration
	}{
		{path: "/api/v1/server/auth/check", want: 100 * time.Millisecond},
		{path: "/api/v1/server/preferences/tokens", want: 100 * time.Millisecond},
		{path: "/api/v1/server/security/report/opaque", want: 100 * time.Millisecond},
		{path: "/api/v1/alerts/manage/opaque/update", want: 100 * time.Millisecond},
		{path: "/alerts/opaque.rss", want: 100 * time.Millisecond},
		{path: "/api/v1/server/contact?security_id=opaque", want: 100 * time.Millisecond},
		{path: "/server/security/report/abc123", want: 100 * time.Millisecond},
		{path: "/api/v1/contact", want: 0},
		{path: "/api/v1/search", want: 0},
	} {
		request := httptest.NewRequest(http.MethodPost, test.path, nil)
		started := time.Now()
		ServerTiming(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.WriteHeader(http.StatusBadRequest)
		})).ServeHTTP(httptest.NewRecorder(), request)
		elapsed := time.Since(started)
		if elapsed < test.want || test.want == 0 && elapsed >= 100*time.Millisecond {
			t.Errorf("%s took %s, want minimum %s", test.path, elapsed, test.want)
		}
	}
}

func TestSecurityResponseTimeFloorAlternatesTokenAndResourceOutcomes(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebugEnabled(false)
	defer mode.SetDebugEnabled(previousDebug)

	for _, endpoint := range []struct {
		name string
		path string
	}{
		{name: "operator token check", path: "/api/v1/server/auth/check"},
		{name: "owner token list", path: "/api/v1/server/preferences/tokens"},
		{name: "security report status", path: "/server/security/report/opaque"},
		{name: "alert management", path: "/alerts/manage/opaque"},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			latencies := [2][]time.Duration{make([]time.Duration, 0, 40), make([]time.Duration, 0, 40)}
			for requestIndex := 0; requestIndex < 80; requestIndex++ {
				outcome := requestIndex % 2
				request := httptest.NewRequest(http.MethodGet, endpoint.path, nil)
				started := time.Now()
				ServerTiming(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
					if outcome == 0 {
						time.Sleep(time.Millisecond)
						writer.WriteHeader(http.StatusOK)
						return
					}
					time.Sleep(10 * time.Millisecond)
					writer.WriteHeader(http.StatusNotFound)
				})).ServeHTTP(httptest.NewRecorder(), request)
				latencies[outcome] = append(latencies[outcome], time.Since(started))
			}
			medians := [2]time.Duration{}
			for outcome := range latencies {
				sort.Slice(latencies[outcome], func(left, right int) bool {
					return latencies[outcome][left] < latencies[outcome][right]
				})
				medians[outcome] = latencies[outcome][len(latencies[outcome])/2]
				if medians[outcome] < 100*time.Millisecond {
					t.Errorf("outcome %d median = %s, want at least 100ms", outcome, medians[outcome])
				}
			}
			if difference := medians[0] - medians[1]; difference > 25*time.Millisecond || difference < -25*time.Millisecond {
				t.Errorf("outcome medians differ by %s, want at most 25ms (medians %s and %s)", difference, medians[0], medians[1])
			}
		})
	}
}

func TestServerTimingDoesNotPadRateLimitedResponse(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebugEnabled(false)
	defer mode.SetDebugEnabled(previousDebug)

	started := time.Now()
	ServerTiming(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusTooManyRequests)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/server/auth/check", nil))
	if elapsed := time.Since(started); elapsed >= 100*time.Millisecond {
		t.Fatalf("rate-limited response took %s, want no timing floor", elapsed)
	}
}
