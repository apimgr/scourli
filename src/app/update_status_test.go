package app

import (
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
)

func TestUpdateStatusReportsOnlyFreshResultsForCurrentBinary(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name   string
		state  database.UpdateCheckState
		status string
	}{
		{
			name: "recent result available",
			state: database.UpdateCheckState{
				CurrentVersion: config.Version,
				LatestVersion:  "next-version",
				Available:      true,
				CheckedAt:      now.Add(-24 * time.Hour),
			},
			status: "available",
		},
		{
			name: "recent result current",
			state: database.UpdateCheckState{
				CurrentVersion: config.Version,
				LatestVersion:  config.Version,
				CheckedAt:      now.Add(-24 * time.Hour),
			},
			status: "current",
		},
		{
			name: "stale result unknown",
			state: database.UpdateCheckState{
				CurrentVersion: config.Version,
				LatestVersion:  "next-version",
				Available:      true,
				CheckedAt:      now.Add(-49 * time.Hour),
			},
			status: "unknown",
		},
		{
			name: "different binary unknown",
			state: database.UpdateCheckState{
				CurrentVersion: "different-build",
				LatestVersion:  "next-version",
				Available:      true,
				CheckedAt:      now.Add(-time.Hour),
			},
			status: "unknown",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines := updateStatusLines(&test.state, now)
			if !strings.Contains(strings.Join(lines, "\n"), test.status) {
				t.Fatalf("update status lines %q do not contain %q", lines, test.status)
			}
		})
	}
}

func TestUpdateStatusIncludesLastSuccessTimeAndTaskFailureWithoutCheck(t *testing.T) {
	now := time.Now().UTC()
	state := &database.UpdateCheckState{
		TaskStatus:  "failed",
		TaskError:   "release source unavailable",
		TaskLastRun: now.Add(-time.Hour),
	}
	lines := updateStatusLines(state, now)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "unknown") {
		t.Fatalf("status lines %q omit unknown result", lines)
	}
	if !strings.Contains(joined, serverCLIText("server_cli.maintenance.scheduler_status_failed")) || !strings.Contains(joined, state.TaskError) {
		t.Fatalf("status lines %q omit latest task failure", lines)
	}
}
