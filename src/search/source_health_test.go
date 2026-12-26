package search

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/common/sourcehealth"
	"github.com/apimgr/scourli/src/model"
)

type testSourceStatusError struct {
	status int
	url    string
}

func (e testSourceStatusError) Error() string            { return fmt.Sprintf("upstream returned %d", e.status) }
func (e testSourceStatusError) SourceFailureStatus() int { return e.status }
func (e testSourceStatusError) SourceFailureURL() string { return e.url }

func TestBaseEngineRecordsAndClearsPermanentSourceFailure(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		kind   string
	}{
		{name: "gone", status: 410, kind: "gone"},
		{name: "configuration", status: 403, kind: "configuration"},
	} {
		t.Run(test.name, func(t *testing.T) {
			engineConfig := model.NewEngineConfig("search-health-" + test.name)
			base := NewBaseEngine(engineConfig)
			sourcehealth.ClearFailure(engineConfig.Name)
			t.Cleanup(func() { sourcehealth.ClearFailure(engineConfig.Name) })

			base.RecordFailure(testSourceStatusError{
				status: test.status,
				url:    "https://provider.example.test/search",
			})

			if status := sourcehealth.Status(engineConfig.Name); status != "error" {
				t.Fatalf("source status = %q, want error", status)
			}
			health := base.GetHealth()
			if health.Status != "unhealthy" || health.Healthy {
				t.Fatalf("engine health = (%q, %t), want unhealthy", health.Status, health.Healthy)
			}
			encoded, err := json.Marshal(health)
			if err != nil {
				t.Fatalf("marshal engine health: %v", err)
			}
			if strings.Contains(string(encoded), "last_error") || strings.Contains(string(encoded), "upstream returned") {
				t.Fatalf("engine health leaked provider details: %s", encoded)
			}
			failures := sourcehealth.FailureDetails()
			if len(failures) != 1 || failures[0].SourceID != engineConfig.Name || failures[0].Kind != test.kind || failures[0].Status != test.status {
				t.Fatalf("source failures = %#v", failures)
			}

			base.RecordSuccess(1)
			if status := sourcehealth.Status(engineConfig.Name); status != "ok" {
				t.Fatalf("recovered source status = %q, want ok", status)
			}
			if failures := sourcehealth.FailureDetails(); len(failures) != 0 {
				t.Fatalf("source failure details remain after recovery: %#v", failures)
			}
		})
	}
}
