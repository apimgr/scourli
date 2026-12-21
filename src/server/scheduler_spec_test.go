package server

import (
	"testing"

	"github.com/apimgr/scourli/src/scheduler"
)

func TestHealthProbeUsesRequiredSchedulerIdentity(t *testing.T) {
	task, err := newTestServer(t).MaintenanceScheduler().GetTask(scheduler.TaskHealthProbe)
	if err != nil {
		t.Fatalf("health probe task is not registered: %v", err)
	}
	if task.Schedule != "@every 30s" || task.Skippable {
		t.Fatalf("health probe task = (schedule %q, skippable %t), want (@every 30s, false)", task.Schedule, task.Skippable)
	}
}
