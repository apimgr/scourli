// Package sourcehealth tracks permanent failures from configured remote sources.
package sourcehealth

import (
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// WarningTracker limits permanent-source warnings to one per source per UTC day.
type WarningTracker struct {
	mu     sync.Mutex
	warned map[string]string
}

// NewWarningTracker creates an empty permanent-source warning tracker.
func NewWarningTracker() *WarningTracker {
	return &WarningTracker{warned: make(map[string]string)}
}

// Warn reports a permanent source failure once per UTC day and returns true
// when it wrote the warning.
func (t *WarningTracker) Warn(logger *slog.Logger, id string, status int, sourceURL string, now time.Time) bool {
	if status != 404 && status != 410 {
		return false
	}
	return t.warn(logger, id, status, sourceURL, now, "gone")
}

// WarnConfiguration reports an authentication or method configuration failure
// once per source per UTC day and returns true when it wrote the warning.
func (t *WarningTracker) WarnConfiguration(logger *slog.Logger, id string, status int, sourceURL string, now time.Time) bool {
	if status != 401 && status != 403 && status != 405 {
		return false
	}
	return t.warn(logger, id, status, sourceURL, now, "configuration")
}

func (t *WarningTracker) warn(logger *slog.Logger, id string, status int, sourceURL string, now time.Time, kind string) bool {
	if t == nil || id == "" {
		return false
	}
	if logger == nil {
		logger = slog.Default()
	}
	sourceURL = sanitizeSourceURL(sourceURL)
	day := now.UTC().Format("2006-01-02")
	t.mu.Lock()
	if t.warned == nil {
		t.warned = make(map[string]string)
	}
	if t.warned[id] == day {
		t.mu.Unlock()
		return false
	}
	t.warned[id] = day
	t.mu.Unlock()
	if kind == "gone" {
		logger.Warn(fmt.Sprintf("Data source %s is gone: HTTP %d for %s", id, status, sourceURL))
	} else {
		logger.Warn(fmt.Sprintf("Data source %s has a configuration failure: HTTP %d for %s", id, status, sourceURL))
	}
	return true
}

var defaultWarningTracker = NewWarningTracker()

// WarnGone logs a permanent data-source failure at most once per source per UTC day.
func WarnGone(id string, status int, sourceURL string) {
	if status != 404 && status != 410 {
		return
	}
	defaultFailureRegistry.Record(id, "gone", status, sourceURL, time.Now())
	defaultWarningTracker.Warn(slog.Default(), id, status, sourceURL, time.Now())
}

// WarnConfiguration records and logs an invalid credential or method response.
func WarnConfiguration(id string, status int, sourceURL string) {
	if status != 401 && status != 403 && status != 405 {
		return
	}
	defaultFailureRegistry.Record(id, "configuration", status, sourceURL, time.Now())
	defaultWarningTracker.WarnConfiguration(slog.Default(), id, status, sourceURL, time.Now())
}
