package server

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/timing"
	"github.com/apimgr/scourli/src/mode"
)

type serverTimingWriter struct {
	http.ResponseWriter
	tracker *timing.Tracker
	started time.Time
	minimum time.Duration
	debug   bool
	wrote   bool
	status  int
}

func (writer *serverTimingWriter) emit(status int) {
	if writer.wrote {
		return
	}
	writer.status = status
	if status != http.StatusTooManyRequests {
		if remaining := writer.minimum - time.Since(writer.started); remaining > 0 {
			time.Sleep(remaining)
		}
	}
	writer.wrote = true
	if !writer.debug {
		writer.Header().Del("Server-Timing")
		return
	}
	databaseDuration, renderDuration := writer.tracker.Durations()
	writer.Header().Set("Server-Timing", fmt.Sprintf("db;dur=%.1f, render;dur=%.1f, total;dur=%.1f",
		float64(databaseDuration)/float64(time.Millisecond),
		float64(renderDuration)/float64(time.Millisecond),
		float64(time.Since(writer.started))/float64(time.Millisecond)))
}

func (writer *serverTimingWriter) WriteHeader(status int) {
	writer.emit(status)
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *serverTimingWriter) Write(body []byte) (int, error) {
	status := writer.status
	if status == 0 {
		status = http.StatusOK
	}
	writer.emit(status)
	return writer.ResponseWriter.Write(body)
}

func (writer *serverTimingWriter) Flush() {
	status := writer.status
	if status == 0 {
		status = http.StatusOK
	}
	writer.emit(status)
	if flusher, ok := writer.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (writer *serverTimingWriter) FlushError() error {
	status := writer.status
	if status == 0 {
		status = http.StatusOK
	}
	writer.emit(status)
	if flusher, ok := writer.ResponseWriter.(interface{ FlushError() error }); ok {
		return flusher.FlushError()
	}
	if flusher, ok := writer.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
	return nil
}

func (writer *serverTimingWriter) Unwrap() http.ResponseWriter { return writer.ResponseWriter }

// ServerTiming emits request-local subsystem timings only in explicit debug mode.
func ServerTiming(next http.Handler) http.Handler {
	return ServerTimingWithPolicy(true)(next)
}

// ServerTimingWithPolicy disables timing headers entirely when policy is false.
func ServerTimingWithPolicy(enabled bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			started := time.Now()
			tracker := timing.NewTracker()
			request = request.WithContext(timing.WithTracker(request.Context(), tracker))
			debug := enabled && mode.IsDebugEnabled()
			wrapped := &serverTimingWriter{
				ResponseWriter: response,
				tracker:        tracker,
				started:        started,
				minimum:        minimumResponseDuration(request),
				debug:          debug,
			}
			if !debug {
				wrapped.Header().Del("Server-Timing")
			}
			defer func() {
				if !wrapped.wrote {
					status := wrapped.status
					if status == 0 {
						status = http.StatusOK
					}
					wrapped.emit(status)
				}
			}()
			next.ServeHTTP(wrapped, request)
		})
	}
}

func minimumResponseDuration(request *http.Request) time.Duration {
	path := request.URL.Path
	if strings.HasSuffix(path, "/server/auth/check") ||
		strings.Contains(path, "/server/preferences/token") ||
		strings.Contains(path, "/server/security/report/") ||
		strings.Contains(path, "/alerts/manage/") ||
		strings.HasPrefix(path, "/alerts/") && strings.HasSuffix(path, ".rss") ||
		strings.HasSuffix(path, "/server/contact") && request.URL.Query().Get("security_id") != "" {
		return 100 * time.Millisecond
	}
	return 0
}
