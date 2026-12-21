package app

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/scheduler"
	"github.com/apimgr/scourli/src/server"
)

func runMaintenanceScheduler(action, taskID string) {
	if action == "" || action == "help" || action == "--help" {
		printMaintenanceSchedulerHelp()
		return
	}
	needsID := action == "show" || action == "run" || action == "enable" || action == "disable" || action == "history"
	if action != "list" && !needsID {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.scheduler_unknown_action", "action", action))
		printMaintenanceSchedulerHelp()
		exitFunc(2)
		return
	}
	if needsID != (taskID != "") {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.scheduler_task_id_required", "action", action))
		printMaintenanceSchedulerHelp()
		exitFunc(2)
		return
	}
	cfg := pgpRequireAuthorized()
	if cfg == nil {
		return
	}
	runtime := server.NewMaintenanceServer(cfg)
	if runtime == nil || runtime.MaintenanceScheduler() == nil {
		fmt.Fprintln(os.Stderr, serverCLIText("server_cli.maintenance.scheduler_unavailable"))
		exitFunc(1)
		return
	}
	sched := runtime.MaintenanceScheduler()
	var err error
	switch action {
	case "list":
		tasks := sched.GetTasks()
		fmt.Println(serverCLITf("server_cli.maintenance.scheduler_list_header", "task", serverCLIText("server_cli.maintenance.scheduler_task"), "state", serverCLIText("server_cli.maintenance.scheduler_state"), "enabled", serverCLIText("server_cli.maintenance.scheduler_enabled"), "last_run", serverCLIText("server_cli.maintenance.scheduler_last_run"), "schedule", serverCLIText("server_cli.maintenance.scheduler_schedule")))
		for _, task := range tasks {
			enabled, lastRun := serverCLIText("common.no"), serverCLIText("server_cli.maintenance.never")
			if task.Enabled {
				enabled = serverCLIText("common.yes")
			}
			if !task.LastRun.IsZero() {
				lastRun = localizedformat.FormatTimeInZone(task.LastRun, serverCLILanguage(), localizedformat.ClientLocation())
			}
			fmt.Println(serverCLITf("server_cli.maintenance.scheduler_list_row", "task", task.ID, "state", maintenanceSchedulerStatus(task.LastStatus), "enabled", enabled, "last_run", lastRun, "schedule", task.Schedule))
		}
	case "show":
		var task *scheduler.TaskInfo
		task, err = sched.GetTask(scheduler.TaskID(taskID))
		if err == nil {
			fmt.Print(serverCLITf("server_cli.maintenance.scheduler_show", "task", task.ID, "type", task.TaskType, "name", task.Name, "description", task.Description, "schedule", task.Schedule, "enabled", yesNoCLI(task.Enabled), "skippable", yesNoCLI(task.Skippable), "state", maintenanceSchedulerStatus(task.LastStatus), "last_run", formatSchedulerTimeCLI(task.LastRun), "next_run", formatSchedulerTimeCLI(task.NextRun), "successful", task.RunCount, "failed", task.FailCount))
			if task.LastError != "" {
				fmt.Println(serverCLITf("server_cli.maintenance.scheduler_last_error", "error", task.LastError))
			}
		}
	case "history":
		var history []*scheduler.TaskHistoryEntry
		history, err = sched.GetHistory(scheduler.TaskID(taskID), 20)
		if err == nil {
			if len(history) == 0 {
				fmt.Println(serverCLIText("server_cli.maintenance.scheduler_no_history"))
			}
			for _, entry := range history {
				fmt.Print(serverCLITf("server_cli.maintenance.scheduler_history_row", "date", localizedformat.FormatTimeInZone(entry.StartedAt, serverCLILanguage(), localizedformat.ClientLocation()), "state", maintenanceSchedulerStatus(entry.Status), "duration", entry.Duration))
				if entry.Error != "" {
					fmt.Print(serverCLITf("server_cli.maintenance.scheduler_history_error", "error", entry.Error))
				}
				fmt.Println()
			}
		}
	case "run":
		err = runtime.RunMaintenanceTask(taskID, pgpActor(), pgpAuditIP)
		if err == nil {
			fmt.Println(serverCLITf("server_cli.maintenance.scheduler_ran", "task", taskID))
		}
	case "enable", "disable":
		info, getErr := sched.GetTask(scheduler.TaskID(taskID))
		err = getErr
		if err == nil && !info.Skippable {
			err = errors.New(serverCLITf("server_cli.maintenance.scheduler_required_task", "task", taskID))
		}
		if err == nil {
			var taskConfig *config.TaskConfig
			taskConfig, err = schedulerTaskConfig(&cfg.Scheduler, taskID)
			if err == nil {
				oldEnabled := taskConfig.Enabled
				newEnabled := action == "enable"
				taskConfig.Enabled = newEnabled
				err = cfg.SaveServerConfigToFile(config.GetConfigPath())
				if err == nil {
					event, details := schedulerTaskStateAudit(action, oldEnabled, newEnabled)
					configuredLogManager().Audit().LogEvent(
						event, logging.AuditCategorySystem, logging.AuditSeverityInfo,
						logging.AuditActor{Type: "operator", Username: pgpActor(), IP: pgpAuditIP},
						&logging.AuditTarget{Type: "scheduler_task", Name: taskID}, "success", details, "")
				}
			}
		}
		if err == nil {
			fmt.Println(serverCLITf("server_cli.maintenance.scheduler_task_changed", "task", taskID, "action", action))
		}
	}
	if closeErr := runtime.CloseMaintenance(); closeErr != nil {
		err = errors.Join(err, closeErr)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.scheduler_action_failed", "action", action, "error", err))
		exitCode := 1
		exitFunc(exitCode)
	}
}

func schedulerTaskStateAudit(action string, oldEnabled, newEnabled bool) (logging.AuditAction, map[string]interface{}) {
	event := logging.AuditActionSchedulerTaskEnabled
	if action == "disable" {
		event = logging.AuditActionSchedulerTaskDisabled
	}
	return event, map[string]interface{}{
		"source":      "cli",
		"old_enabled": oldEnabled,
		"new_enabled": newEnabled,
	}
}

func formatSchedulerTimeCLI(value time.Time) string {
	if value.IsZero() {
		return serverCLIText("server_cli.maintenance.never")
	}
	return localizedformat.FormatTimeInZone(value, serverCLILanguage(), localizedformat.ClientLocation())
}

func maintenanceSchedulerStatus(status string) string {
	switch strings.ToLower(status) {
	case "success", "failed", "skipped", "running", "interrupted":
		return serverCLIText("server_cli.maintenance.scheduler_status_" + strings.ToLower(status))
	default:
		return serverCLIText("server_cli.maintenance.scheduler_status_unknown")
	}
}

func yesNoCLI(value bool) string {
	if value {
		return serverCLIText("common.yes")
	}
	return serverCLIText("common.no")
}

func schedulerTaskConfig(tasks *config.SchedulerConfig, id string) (*config.TaskConfig, error) {
	if tasks == nil {
		return nil, fmt.Errorf("scheduler task configuration is unavailable")
	}
	switch id {
	case "backup_daily":
		return &tasks.BackupDaily, nil
	case "backup_hourly":
		return &tasks.BackupHourly, nil
	case "public_ip_refresh":
		return &tasks.PublicIPRefresh, nil
	case "geoip_update":
		return &tasks.GeoIPUpdate, nil
	case "blocklist_update":
		return &tasks.BlocklistUpdate, nil
	case "cve_update":
		return &tasks.CVEUpdate, nil
	case "update_check":
		return &tasks.UpdateCheck, nil
	case "disk_check":
		return &tasks.DiskCheck, nil
	case "database_check":
		return &tasks.DatabaseCheck, nil
	default:
		return nil, fmt.Errorf("task %q is not configurable as skippable", id)
	}
}

func printMaintenanceSchedulerHelp() {
	fmt.Println(serverCLIText("server_cli.maintenance.scheduler_help_list"))
	fmt.Println(serverCLIText("server_cli.maintenance.scheduler_help_show"))
	fmt.Println(serverCLIText("server_cli.maintenance.scheduler_help_run"))
	fmt.Println(serverCLIText("server_cli.maintenance.scheduler_help_enable"))
	fmt.Println(serverCLIText("server_cli.maintenance.scheduler_help_disable"))
	fmt.Println(serverCLIText("server_cli.maintenance.scheduler_help_history"))
}
