package sourcehealth

import (
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Failure contains operator detail that must never be added to a health response.
type Failure struct {
	SourceID   string    `json:"source_id"`
	Kind       string    `json:"kind"`
	Status     int       `json:"status,omitempty"`
	URL        string    `json:"url,omitempty"`
	Reason     string    `json:"reason"`
	DetectedAt time.Time `json:"detected_at"`
}

// FailureRegistry stores the latest non-transient source failure by stable id.
type FailureRegistry struct {
	mu       sync.RWMutex
	failures map[string]Failure
}

// NewFailureRegistry creates an empty source failure registry.
func NewFailureRegistry() *FailureRegistry {
	return &FailureRegistry{failures: make(map[string]Failure)}
}

// Record stores a permanent or configuration failure without logging it.
func (r *FailureRegistry) Record(id, kind string, status int, sourceURL string, now time.Time) {
	if r == nil || strings.TrimSpace(id) == "" || (kind != "gone" && kind != "configuration") {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	statusText := "source failure"
	if status > 0 {
		statusText = "HTTP " + strconv.Itoa(status)
	}
	r.mu.Lock()
	if r.failures == nil {
		r.failures = make(map[string]Failure)
	}
	r.failures[id] = Failure{
		SourceID: id, Kind: kind, Status: status, URL: sanitizeSourceURL(sourceURL),
		Reason: statusText, DetectedAt: now.UTC(),
	}
	r.mu.Unlock()
}

// Clear removes a source failure after a successful update.
func (r *FailureRegistry) Clear(id string) {
	if r == nil || id == "" {
		return
	}
	r.mu.Lock()
	delete(r.failures, id)
	r.mu.Unlock()
}

// Get returns the latest recorded failure for one source.
func (r *FailureRegistry) Get(id string) (Failure, bool) {
	if r == nil {
		return Failure{}, false
	}
	r.mu.RLock()
	failure, ok := r.failures[id]
	r.mu.RUnlock()
	return failure, ok
}

// All returns a stable snapshot of current source failures.
func (r *FailureRegistry) All() []Failure {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	failures := make([]Failure, 0, len(r.failures))
	for _, failure := range r.failures {
		failures = append(failures, failure)
	}
	r.mu.RUnlock()
	sort.Slice(failures, func(i, j int) bool { return failures[i].SourceID < failures[j].SourceID })
	return failures
}

var defaultFailureRegistry = NewFailureRegistry()

// RecordFailure stores a source failure for the component detail endpoint.
func RecordFailure(id, kind string, status int, sourceURL string) {
	defaultFailureRegistry.Record(id, kind, status, sourceURL, time.Now())
}

// ClearFailure removes a source failure after a successful update.
func ClearFailure(id string) {
	defaultFailureRegistry.Clear(id)
}

// FailureDetails returns a stable snapshot for an operator detail endpoint.
func FailureDetails() []Failure {
	return defaultFailureRegistry.All()
}

// Status returns the public-safe state for a registered source check.
func Status(id string) string {
	if _, failed := defaultFailureRegistry.Get(id); failed {
		return "error"
	}
	return "ok"
}

func sanitizeSourceURL(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	if parsed.User != nil {
		parsed.User = url.User("xxxxx")
	}
	query := parsed.Query()
	for key := range query {
		lower := strings.ToLower(key)
		if strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "password") || strings.Contains(lower, "key") || strings.Contains(lower, "credential") || strings.Contains(lower, "auth") {
			query.Set(key, "xxxxx")
		}
	}
	parsed.RawQuery = query.Encode()
	parsed.Fragment = ""
	return parsed.String()
}
