package server

import (
	"context"
	"testing"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/scheduler"
)

func TestApplyTaskConfigReconcilesPublicIPRefresh(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Scheduler.PublicIPRefresh.Schedule = "@every 1h"
	cfg.Scheduler.PublicIPRefresh.Enabled = false

	sched := scheduler.NewScheduler(nil, "test")
	t.Cleanup(sched.Close)
	if err := sched.Register(&scheduler.Task{
		ID:        scheduler.TaskPublicIPRefresh,
		Name:      "Public IP Refresh",
		Schedule:  "@every 12h",
		Run:       func(context.Context) error { return nil },
		Skippable: true,
		Enabled:   true,
	}); err != nil {
		t.Fatalf("register task: %v", err)
	}

	server := &Server{config: cfg}
	server.applyTaskConfig(sched)
	info, err := sched.GetTask(scheduler.TaskPublicIPRefresh)
	if err != nil {
		t.Fatalf("get task after disabling: %v", err)
	}
	if info.Enabled || info.Schedule != "@every 1h" {
		t.Fatalf("disabled task = enabled %t, schedule %q; want false and @every 1h", info.Enabled, info.Schedule)
	}

	cfg.Scheduler.PublicIPRefresh.Enabled = true
	server.applyTaskConfig(sched)
	info, err = sched.GetTask(scheduler.TaskPublicIPRefresh)
	if err != nil {
		t.Fatalf("get task after re-enabling: %v", err)
	}
	if !info.Enabled {
		t.Fatal("public IP refresh task remained disabled after configuration was re-enabled")
	}
}

func TestApplyTaskConfigKeepsCookieRotationRequiredAndAppliesSchedule(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Scheduler.CookieKeyRotation.Schedule = "@every 12h"
	cfg.Scheduler.CookieKeyRotation.Enabled = false

	sched := scheduler.NewScheduler(nil, "test")
	t.Cleanup(sched.Close)
	if err := sched.Register(&scheduler.Task{
		ID:        scheduler.TaskCookieKeyRotation,
		Name:      "Cookie Signing Key Rotation",
		Schedule:  "20 3 * * *",
		Run:       func(context.Context) error { return nil },
		Skippable: false,
		Enabled:   true,
	}); err != nil {
		t.Fatalf("register task: %v", err)
	}

	server := &Server{config: cfg}
	server.applyTaskConfig(sched)
	info, err := sched.GetTask(scheduler.TaskCookieKeyRotation)
	if err != nil {
		t.Fatalf("get cookie rotation task: %v", err)
	}
	if !info.Enabled || info.Skippable || info.Schedule != "@every 12h" {
		t.Fatalf("cookie rotation task = enabled %t, skippable %t, schedule %q; want enabled required task at @every 12h", info.Enabled, info.Skippable, info.Schedule)
	}
}
