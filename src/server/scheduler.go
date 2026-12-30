package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/apimgr/scourli/src/api"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/alert"
	"github.com/apimgr/scourli/src/backup"
	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/notify"
	"github.com/apimgr/scourli/src/scheduler"
	"github.com/apimgr/scourli/src/security"
	sigsvc "github.com/apimgr/scourli/src/signal"
	"github.com/apimgr/scourli/src/svcmgr"
	"github.com/apimgr/scourli/src/update"
)

const scheduledFailureEmailRepeat = 24 * time.Hour
const cookieSigningKeyRotationAge = 90 * 24 * time.Hour

type scheduledFailureEmailTracker struct {
	mu   sync.Mutex
	last map[string]time.Time
}

var scheduledFailureEmails scheduledFailureEmailTracker

type scheduledDatasetFailureTracker struct {
	mu          sync.Mutex
	consecutive map[string]int
}

var scheduledDatasetFailures scheduledDatasetFailureTracker

func (t *scheduledDatasetFailureTracker) recordFailure(taskID string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.consecutive == nil {
		t.consecutive = make(map[string]int)
	}
	t.consecutive[taskID]++
	return t.consecutive[taskID]
}

func (t *scheduledDatasetFailureTracker) shouldEmail(taskID string) (int, bool) {
	consecutive := t.recordFailure(taskID)
	return consecutive, consecutive >= 3
}

func (t *scheduledDatasetFailureTracker) reset(taskID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.consecutive, taskID)
}

type scheduledTaskFailureDetails struct {
	BackupType     string
	BackupFilename string
	BackupError    string
	SSLDomain      string
	SSLError       string
	SSLDaysLeft    int
}

func (s *Server) setScheduledFailureDetails(taskID string, details scheduledTaskFailureDetails) {
	s.scheduledFailureDetailsMu.Lock()
	defer s.scheduledFailureDetailsMu.Unlock()
	if s.scheduledFailureDetails == nil {
		s.scheduledFailureDetails = make(map[string]scheduledTaskFailureDetails)
	}
	s.scheduledFailureDetails[taskID] = details
}

func (s *Server) takeScheduledFailureDetails(taskID string) (scheduledTaskFailureDetails, bool) {
	s.scheduledFailureDetailsMu.Lock()
	defer s.scheduledFailureDetailsMu.Unlock()
	details, ok := s.scheduledFailureDetails[taskID]
	delete(s.scheduledFailureDetails, taskID)
	return details, ok
}

func (s *Server) clearScheduledFailureDetails(taskID string) {
	s.scheduledFailureDetailsMu.Lock()
	defer s.scheduledFailureDetailsMu.Unlock()
	delete(s.scheduledFailureDetails, taskID)
}

func (t *scheduledFailureEmailTracker) allow(taskID string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if previous, ok := t.last[taskID]; ok && now.Sub(previous) < scheduledFailureEmailRepeat {
		return false
	}
	if t.last == nil {
		t.last = make(map[string]time.Time)
	}
	t.last[taskID] = now
	return true
}

func (t *scheduledFailureEmailTracker) reset(taskID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.last, taskID)
}

func (s *Server) scheduledFailureEmailEnabled(taskID string) bool {
	if s == nil || s.config == nil {
		return true
	}
	events := s.config.Server.Notifications.Email.Events
	switch scheduler.TaskID(taskID) {
	case scheduler.TaskBackupDaily, scheduler.TaskBackupHourly:
		return events.BackupFailed
	case scheduler.TaskSSLRenewal:
		return events.SSLRenewalFailed
	default:
		return events.SchedulerError
	}
}

// updateNotifyTracker remembers every release the update_check task has
// surfaced during this process lifetime.
type updateNotifyTracker struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

// markSeen records version as surfaced and reports whether this is the first
// time it has been seen. Per AI.md PART 22 the WARN log line and the
// update_available email fire once per version, when a new eligible version is
// first seen, and are not re-sent on every task run.
func (t *updateNotifyTracker) markSeen(version string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.seen[version]; exists {
		return false
	}
	if t.seen == nil {
		t.seen = make(map[string]struct{})
	}
	t.seen[version] = struct{}{}
	return true
}

// updateNotifyState is the process-wide per-version guard for update
// notifications.
var updateNotifyState updateNotifyTracker

func updateManualCommand(goos string, startedElevated bool) string {
	command := config.ProjectName + " --update yes"
	if goos == "windows" {
		return command + " (run from an elevated prompt)"
	}
	if !startedElevated {
		return "sudo " + command
	}
	return command
}

func updateVersionHasFailed(entries []logging.AuditEntry, version string) bool {
	for _, entry := range entries {
		if entry.Event != logging.AuditAction("update.failed") || entry.Result != "failure" {
			continue
		}
		if failedVersion, ok := entry.Details["version"].(string); ok && failedVersion == version {
			return true
		}
	}
	return false
}

// installScheduledUpdate runs the full `--update yes` flow for a release the
// update_check task found eligible, as AI.md PART 22 requires when
// server.update.auto_install is true
func (s *Server) installScheduledUpdate(mgr *update.Manager, info *update.UpdateInfo) error {
	if s.logManager != nil && s.logManager.Audit() != nil {
		result, err := s.logManager.Audit().QueryAuditLogs(logging.AuditQueryOptions{
			Event: logging.AuditAction("update.failed"),
		})
		if err != nil {
			return fmt.Errorf("check failed update versions: %w", err)
		}
		if result != nil && updateVersionHasFailed(result.Entries, info.LatestVersion) {
			slog.Warn("scheduled update version previously failed; waiting for a new release", "latest_version", info.LatestVersion)
			return nil
		}
	}
	if runtime.GOOS == "windows" || !config.StartedElevated() {
		manualCommand := updateManualCommand(runtime.GOOS, config.StartedElevated())
		slog.Warn("scheduled update not installed because the process did not start elevated", "latest_version", info.LatestVersion, "manual_command", manualCommand)
		if s.logManager != nil && s.logManager.Audit() != nil {
			s.logManager.Audit().LogEvent(logging.AuditAction("update.install_skipped"), logging.AuditCategorySystem, logging.AuditSeverityInfo, logging.AuditActor{Type: "system", Username: "system"}, nil, "skipped", map[string]interface{}{"reason": "not_elevated", "version": info.LatestVersion}, "")
		}
		return nil
	}
	if info.DownloadURL == "" {
		err := fmt.Errorf("release %s has no binary for this platform", info.LatestVersion)
		slog.Error("auto-install skipped", "latest_version", info.LatestVersion, "err", err)
		s.recordUpdateFailure(info.LatestVersion, "replace", err)
		return err
	}

	slog.Info("auto-installing update", "latest_version", info.LatestVersion)

	downloadPath, err := mgr.DownloadUpdate(info.DownloadURL, nil)
	if err != nil {
		slog.Error("auto-install download failed", "latest_version", info.LatestVersion, "err", err)
		s.recordUpdateFailure(info.LatestVersion, "replace", err)
		return err
	}

	if err := mgr.StageUpdate(downloadPath, info.AssetName, info.ChecksumURL, info.LatestVersion, info.PublishedAt); err != nil {
		slog.Error("auto-install staging failed", "latest_version", info.LatestVersion, "err", err)
		s.recordUpdateFailure(info.LatestVersion, "checksum", err)
		return err
	}
	if s.logManager != nil && s.logManager.Audit() != nil {
		s.logManager.Audit().LogEvent(logging.AuditAction("update.staged"), logging.AuditCategorySystem, logging.AuditSeverityInfo, logging.AuditActor{Type: "system", Username: "system"}, nil, "success", map[string]interface{}{"version": info.LatestVersion}, "")
	}
	if mailer := s.currentMailer(); svcmgr.NewServiceManager(s.config).UpdateNeedsManualRestart() && mailer != nil {
		if err := mailer.SendUpdateStaged(info.LatestVersion); err != nil {
			slog.Error("failed to send update-staged notification", "latest_version", info.LatestVersion, "err", err)
		}
	}
	sigsvc.SetShutdownExitCode(75)
	s.SetShutdownReason("update restart")
	process, err := os.FindProcess(os.Getpid())
	if err != nil {
		sigsvc.SetShutdownExitCode(0)
		discardErr := mgr.DiscardStagedUpdate()
		failure := errors.Join(err, discardErr)
		s.recordUpdateFailure(info.LatestVersion, "replace", failure)
		return fmt.Errorf("find process for staged update restart: %w", failure)
	}
	if err := process.Signal(os.Interrupt); err != nil {
		sigsvc.SetShutdownExitCode(0)
		s.SetShutdownReason("signal")
		discardErr := mgr.DiscardStagedUpdate()
		failure := errors.Join(err, discardErr)
		s.recordUpdateFailure(info.LatestVersion, "replace", failure)
		return fmt.Errorf("request graceful shutdown for staged update: %w", failure)
	}
	return nil
}

func (s *Server) recordUpdateFailure(version, stage string, cause error) {
	if s.logManager != nil && s.logManager.Audit() != nil {
		s.logManager.Audit().LogEvent(logging.AuditAction("update.failed"), logging.AuditCategorySystem, logging.AuditSeverityError, logging.AuditActor{Type: "system", Username: "system"}, nil, "failure", map[string]interface{}{"version": version}, cause.Error())
	}
	if mailer := s.currentMailer(); mailer != nil {
		if err := mailer.SendUpdateFailed(version, stage, cause.Error()); err != nil {
			slog.Error("failed to send update-failed notification", "latest_version", version, "err", err)
		}
	}
}

// initScheduler initializes and starts the scheduler per AI.md PART 18
// The scheduler is ALWAYS RUNNING - there is no enable/disable option
func (s *Server) initScheduler(db *database.DB, start bool) {
	// Standalone node ID (single-node mode)
	nodeID := "standalone"
	sched := scheduler.NewSchedulerWithDB(db, nodeID)

	// Configure timezone
	if tz := s.config.Scheduler.Timezone; tz != "" {
		if err := sched.SetTimezone(tz); err != nil {
			slog.Warn("invalid scheduler timezone, using default", "config_key", "scheduler.timezone", "timezone", tz, "default", scheduler.DefaultTimezoneName(), "err", err)
		}
	}

	// Configure catch-up window
	if cw := s.config.Scheduler.CatchUpWindow; cw != "" {
		if d, err := time.ParseDuration(cw); err == nil {
			sched.SetCatchUpWindow(d)
		}
	}

	// Register all built-in tasks with handlers
	handlers := s.createTaskHandlers()
	sched.RegisterBuiltinTasks(handlers)
	if s.currentHealthRegistry() != nil {
		if err := sched.Register(&scheduler.Task{
			ID:          scheduler.TaskHealthProbe,
			Name:        "Refresh Core Health Checks",
			Description: "Refresh cached database, cache, disk, and scheduler checks",
			Schedule:    "@every 30s",
			TaskType:    scheduler.TaskTypeLocal,
			Run: func(ctx context.Context) error {
				s.refreshCoreHealth()
				return nil
			},
			Skippable:  false,
			RunOnStart: true,
			Enabled:    true,
		}); err != nil {
			slog.Error("core health refresh task registration failed", "err", err)
		}
		if err := sched.Register(&scheduler.Task{
			ID:          scheduler.TaskID("health_registry_refresh"),
			Name:        "Refresh Health Registry",
			Description: "Refresh cached dependency checks and aggregate statistics",
			Schedule:    "@every 60s",
			TaskType:    scheduler.TaskTypeLocal,
			Run: func(ctx context.Context) error {
				s.refreshHealthRegistry()
				if s.metrics != nil {
					return s.metrics.PersistRequestStats(ctx)
				}
				return nil
			},
			Skippable:  false,
			RunOnStart: true,
			Enabled:    true,
		}); err != nil {
			slog.Error("health registry refresh task registration failed", "err", err)
		}
	}

	// Apply task-specific config (for skippable tasks)
	s.applyTaskConfig(sched)

	// Set up task failure notifications per AI.md PART 18
	// Failed tasks trigger notifications (if configured)
	sched.SetNotifyFunc(s.handleTaskFailureNotification)
	sched.SetAuditFunc(func(execution *scheduler.TaskExecution) {
		if execution == nil {
			return
		}
		if execution.Status == scheduler.StatusSuccess {
			scheduledFailureEmails.reset(execution.TaskID)
			s.clearScheduledFailureDetails(execution.TaskID)
			if execution.Scheduled {
				scheduledDatasetFailures.reset(execution.TaskID)
			}
			return
		}
		if execution.Status != scheduler.StatusFailed {
			return
		}
		// Backup failure details are dispatched by the terminal failure callback.
		if execution.TaskID == string(scheduler.TaskBackupDaily) || execution.TaskID == string(scheduler.TaskBackupHourly) {
			return
		}
		if s.logManager != nil && s.logManager.Audit() != nil {
			s.logManager.Audit().LogSchedulerTaskFailed(execution.TaskName, execution.Error)
		}
	})
	if s.metrics != nil {
		sched.SetTaskMetricsFuncs(
			func(task string) { s.metrics.RecordSchedulerTaskStart(task) },
			func(task string, duration time.Duration, err error) {
				status := "success"
				if err != nil {
					status = "error"
				}
				s.metrics.RecordSchedulerTask(task, status, duration)
			},
		)
	}

	s.scheduler = sched
	if start {
		// Start scheduler - it runs continuously until shutdown.
		sched.StartTaskScheduler()
	}
}

// MaintenanceScheduler returns the initialized scheduler for an explicitly
// local maintenance process. The maintenance constructor does not start its
// dispatch loop.
func (s *Server) MaintenanceScheduler() *scheduler.Scheduler {
	if s == nil {
		return nil
	}
	return s.scheduler
}

// RunMaintenanceTask executes a task synchronously in the maintenance process,
// using the same scheduler lock, state, history, and audit path as server runs.
func (s *Server) RunMaintenanceTask(taskID, actor, ip string) error {
	if s == nil || s.scheduler == nil {
		return &TaskNotFoundError{Name: taskID}
	}
	task, err := s.scheduler.GetTask(scheduler.TaskID(taskID))
	if err != nil {
		return err
	}
	err = s.scheduler.RunNowAndWait(scheduler.TaskID(taskID))
	if s.logManager != nil && s.logManager.Audit() != nil {
		s.logManager.Audit().LogSchedulerTaskManualRun(actor, ip, task.Name, err == nil)
	}
	return err
}

// CloseMaintenance releases runtime resources opened by NewMaintenanceServer
// without sending server shutdown notifications.
func (s *Server) CloseMaintenance() error {
	if s == nil {
		return nil
	}
	if s.notifyCancel != nil {
		s.notifyCancel()
	}
	if s.metrics != nil {
		s.metrics.StopMetricsCollection()
	}
	if s.scheduler != nil {
		s.scheduler.Close()
	}
	var closeErr error
	if s.i2pManager != nil {
		closeErr = errors.Join(closeErr, s.i2pManager.Close())
	}
	if s.cacheBackend != nil {
		closeErr = errors.Join(closeErr, s.cacheBackend.Close())
	}
	if s.dbManager != nil {
		closeErr = errors.Join(closeErr, s.dbManager.Close())
	}
	if s.logManager != nil {
		closeErr = errors.Join(closeErr, s.logManager.Close())
	}
	return closeErr
}

// createTaskHandlers creates handler functions for all built-in tasks
func (s *Server) createTaskHandlers() *scheduler.TaskHandlers {
	handlers := &scheduler.TaskHandlers{
		CookieKeyRotation: func(ctx context.Context) error {
			if s.dbManager == nil || s.dbManager.ServerDB() == nil {
				return nil
			}
			db := s.dbManager.ServerDB()
			if db.IsRemote() && db.IsDegraded() {
				return nil
			}
			result, err := database.RotateSecretIfDue(ctx, db, database.SecretCookieSigning, time.Now().UTC(), cookieSigningKeyRotationAge)
			if result.TimestampWarning != "" {
				slog.Warn(result.TimestampWarning)
			}
			if err != nil {
				return fmt.Errorf("scheduled cookie signing key rotation failed: %w", err)
			}
			if !result.Rotated || s.logManager == nil || s.logManager.Audit() == nil {
				return nil
			}
			s.logManager.Audit().LogEventQuiet(
				logging.AuditActionCookieSigningKeyRotated,
				logging.AuditCategorySecurity,
				logging.AuditSeverityInfo,
				logging.AuditActor{Type: "system"},
				&logging.AuditTarget{Type: "secret", Name: database.SecretCookieSigning},
				"success",
				map[string]interface{}{"source": "scheduler", "recovered": false},
				"scheduled 90-day rotation",
			)
			return nil
		},
		// SSL Renewal - check daily and renew when 30 days or fewer remain
		// Per AI.md PART 18 Built-in Tasks (daily 03:00) and PART 15
		// (SSL/TLS & Let's Encrypt): renews via DNS-01 when the cert is
		// within the renewal threshold, and per PART 17 "Default
		// Templates" sends ssl_renewed on a successful renewal or
		// ssl_expiring at the 7/3/1 day thresholds when it is not.
		SSLRenewal: func(ctx context.Context) error {
			if s.tlsManager == nil || !s.tlsManager.IsEnabled() {
				slog.Info("SSL certificate renewal check complete")
				return nil
			}

			before, err := s.tlsManager.GetCertInfo()
			if err != nil {
				slog.Info("SSL certificate renewal check complete", "err", err)
				return nil
			}
			daysLeft := int(time.Until(before.NotAfter).Hours() / 24)

			if err := s.tlsManager.RenewCertificateDNS01(ctx); err != nil {
				slog.Error("SSL certificate renewal failed", "err", err)
				s.setScheduledFailureDetails(string(scheduler.TaskSSLRenewal), scheduledTaskFailureDetails{
					SSLDomain: before.Subject, SSLError: err.Error(), SSLDaysLeft: daysLeft,
				})
				return err
			}

			after, err := s.tlsManager.GetCertInfo()
			if err != nil {
				slog.Info("SSL certificate renewal check complete")
				return nil
			}

			if after.NotAfter.After(before.NotAfter) {
				slog.Info("SSL certificate renewed", "domain", after.Subject, "valid_until", after.NotAfter.UTC().Format(time.RFC3339))
				s.sendSSLRenewedNotification(after.Subject, after.NotAfter)
				return nil
			}

			if daysLeft == 7 || daysLeft == 3 || daysLeft == 1 {
				s.sendSSLExpiringNotification(after.Subject, daysLeft, after.NotAfter)
			}

			slog.Info("SSL certificate renewal check complete")
			return nil
		},
		SecurityCleanup: func(ctx context.Context) error {
			return s.cleanupSecurityData(ctx)
		},
		KeyserverRetry: func(ctx context.Context) error {
			if len(s.config.Web.Security.Keyservers) == 0 {
				return nil
			}
			pub, err := security.LoadPublicKey(config.GetConfigDir())
			if err != nil {
				return nil
			}
			results, err := security.PublishKeyserversOnce(ctx, nil, config.GetConfigDir(), pub, s.config.Web.Security.Keyservers, time.Now().UTC())
			for _, result := range results {
				if result.Err != nil {
					slog.Warn("PGP keyserver publication retry failed", "keyserver", result.Keyserver, "err", result.Err)
				}
			}
			return err
		},
		DiskCheckSchedule:     s.config.Scheduler.DiskCheck.Schedule,
		DatabaseCheckSchedule: s.config.Scheduler.DatabaseCheck.Schedule,
		DatabaseCheck: func(ctx context.Context) error {
			if !s.config.Server.Notifications.DatabaseError.Enabled || s.dbManager == nil {
				return nil
			}
			probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			err := s.dbManager.Probe(probeCtx)
			s.reportDatabaseStatus(err)
			return err
		},

		// GeoIP Update - download ip-location-db databases
		GeoIPUpdate: func(ctx context.Context) error {
			defer s.refreshHealthRegistry()
			if s.geoipLookup == nil {
				return nil
			}
			if err := s.geoipLookup.UpdateDatabases(ctx); err != nil {
				slog.Warn("GeoIP database update failed", "err", err)
				return err
			}
			warmSecurityMetadataCache(ctx, s.cacheBackend, nil, s.geoipLookup)
			slog.Info("GeoIP database update complete")
			return nil
		},

		// Blocklist Update - download IP/domain blocklists
		// Per AI.md PART 18: blocklist_update uses its persisted randomized schedule.
		BlocklistUpdate: func(ctx context.Context) error {
			defer s.refreshHealthRegistry()
			if s.blocklistManager == nil {
				return nil
			}
			if err := s.blocklistManager.RefreshBlocklists(ctx); err != nil {
				slog.Warn("blocklist update failed", "err", err)
				return err
			}
			warmSecurityMetadataCache(ctx, s.cacheBackend, s.blocklistManager, nil)
			ips, nets := s.blocklistManager.Count()
			slog.Info("blocklist update complete", "blocked_ips", ips, "blocked_nets", nets, "blocked_domains", s.blocklistManager.DomainCount())
			return nil
		},

		// CVE Update - download security databases (optional feature)
		CVEUpdate: func(ctx context.Context) error {
			defer s.refreshHealthRegistry()
			if s.cveManager == nil {
				return nil
			}
			var updateErrors []error
			if err := s.cveManager.UpdateCVEData(ctx); err != nil {
				slog.Warn("CVE update failed", "err", err)
				updateErrors = append(updateErrors, err)
			} else {
				slog.Info("CVE update complete", "entries", s.cveManager.Count())
			}
			trivy := s.config.Data.Trivy
			if trivy.Enabled {
				source := strings.TrimSpace(trivy.Source)
				if source == "" {
					source = "ghcr.io/aquasecurity/trivy-db:2"
				}
				if err := s.cveManager.UpdateTrivyDB(ctx, source); err != nil {
					slog.Warn("Trivy database update failed", "err", err)
					updateErrors = append(updateErrors, err)
				}
			}
			return errors.Join(updateErrors...)
		},

		// Update Check - check the configured release channel for a newer version
		// Per AI.md PART 18/22: runs the equivalent of `--update check` against
		// the configured channel, filtered by defer_days. With auto_install
		// false (the default) it only notifies; with auto_install true it runs
		// the full `--update yes` flow for eligible releases.
		UpdateCheck: func(ctx context.Context) error {
			updateCfg := s.config.Server.Update
			branch := update.NormalizeBranch(updateCfg.Branch)

			mgr := update.NewManager()

			// Per AI.md PART 22: defer_days gates the scheduled task only - the
			// newest ELIGIBLE release wins, so a brand-new release never resets
			// the clock for an older release that has already aged past the
			// window. Manual `--update check`/`yes` bypass this entirely.
			info, err := mgr.CheckForUpdatesDeferred(branch, updateCfg.DeferDays)
			if err != nil {
				slog.Error("update check failed", "err", err)
				return err
			}
			if info == nil {
				return errors.New("update check returned no result")
			}
			if s.dbManager == nil || s.dbManager.ServerDB() == nil {
				return errors.New("server database is unavailable for update check state")
			}
			if err := s.dbManager.ServerDB().SaveUpdateCheckState(ctx, database.UpdateCheckState{
				Branch:         branch,
				CurrentVersion: info.CurrentVersion,
				LatestVersion:  info.LatestVersion,
				Available:      info.Available,
				CheckedAt:      time.Now().UTC(),
			}); err != nil {
				return err
			}
			if !info.Available {
				slog.Info("update check complete", "channel", branch,
					"current_version", mgr.GetCurrentVersion(), "update_available", false)
				return nil
			}

			// Per AI.md PART 22 surfacing rules: the WARN log and the
			// update_available email fire once per version, not on every run
			if updateNotifyState.markSeen(info.LatestVersion) {
				slog.Warn("update available",
					"channel", branch,
					"current_version", info.CurrentVersion,
					"latest_version", info.LatestVersion)

				if mailer := s.currentMailer(); mailer != nil && mailer.IsEnabled() {
					updateURL, _ := httputil.BuildStartupURL("/update")
					manualCommand := updateManualCommand(runtime.GOOS, config.StartedElevated())
					if err := mailer.SendUpdateAvailable(
						info.CurrentVersion,
						info.LatestVersion,
						info.PublishedAt.Format("2006-01-02"),
						info.ReleaseNotes,
						updateURL,
						branch,
						manualCommand,
					); err != nil {
						slog.Error("failed to send update-available notification", "err", err)
					} else {
						slog.Info("update-available notification email sent", "latest_version", info.LatestVersion)
					}
				}
			}

			if !updateCfg.AutoInstall {
				return nil
			}
			return s.installScheduledUpdate(mgr, info)
		},

		// Token Cleanup - remove expired tokens
		TokenCleanup: func(ctx context.Context) error {
			if s.dbManager == nil || s.dbManager.ServerDB() == nil {
				return errors.New("server database is unavailable for token cleanup")
			}
			removed, err := s.dbManager.ServerDB().CleanupExpiredAPITokens(ctx)
			if err != nil {
				return err
			}
			slog.Info("expired API token cleanup complete", "removed", removed)
			removedChallenges, err := s.dbManager.ServerDB().CleanupExpiredCaptchaChallenges(ctx, time.Now().UTC())
			if err != nil {
				return err
			}
			slog.Info("expired CAPTCHA challenge cleanup complete", "removed", removedChallenges)
			removedViewNonces, err := s.dbManager.ServerDB().CleanupExpiredTokenViewNonces(ctx, time.Now().UTC())
			if err != nil {
				return err
			}
			slog.Info("expired token-view nonce cleanup complete", "removed", removedViewNonces)
			return nil
		},
		IPBlockCleanup: func(ctx context.Context) error {
			if s.dbManager == nil || s.dbManager.ServerDB() == nil {
				return errors.New("server database is unavailable")
			}
			result, err := s.dbManager.ServerDB().ExecWithTimeout(ctx, database.TimeoutSimpleQuery,
				`DELETE FROM `+database.ServerTableName(s.dbManager.ServerDB(), "ip_blocks")+` WHERE expires_at IS NOT NULL AND expires_at <= CURRENT_TIMESTAMP`)
			if err != nil {
				return fmt.Errorf("remove expired IP blocks: %w", err)
			}
			removed, err := result.RowsAffected()
			if err != nil {
				return fmt.Errorf("count expired IP blocks removed: %w", err)
			}
			if removed > 0 {
				slog.Info("Expired IP blocks removed", "count", removed)
			}
			return nil
		},

		// Log Rotation - rotate all active log files using the built-in logger.
		LogRotation: func(ctx context.Context) error {
			if s.logManager == nil {
				return errors.New("log manager is unavailable for log rotation")
			}
			if err := s.logManager.RotateAll(); err != nil {
				return err
			}
			slog.Info("log rotation complete")
			return nil
		},

		// Backup Daily - full backup with verification
		// Per AI.md PART 22: Backup verification is NON-NEGOTIABLE
		BackupDaily: func(ctx context.Context) error {
			return s.performScheduledBackup(ctx, "daily")
		},

		// Backup Hourly - hourly incremental backup
		// Per AI.md PART 22: Optional hourly backup (disabled by default)
		BackupHourly: func(ctx context.Context) error {
			return s.performScheduledBackup(ctx, "hourly")
		},

		// Healthcheck Self - verify own health
		HealthcheckSelf: func(ctx context.Context) error {
			return s.checkSelfHealth(ctx)
		},

		// Tor Health - check Tor connectivity
		TorHealth: func(ctx context.Context) error {
			if !s.config.Server.Tor.Enabled {
				// Tor is disabled; skip health check
				return nil
			}
			slog.Info("checking Tor health")
			if s.torService != nil && !s.torService.IsRunning() {
				if s.torService.RecoveryExhausted() {
					return nil
				}
				slog.Warn("Tor is down, attempting restart")
				return s.torService.RestartTorService()
			}
			return nil
		},

		AlertsImmediate: func(ctx context.Context) error {
			if s.currentAlertManager() == nil {
				return nil
			}
			return s.currentAlertManager().ProcessDue(ctx, alert.FrequencyImmediate)
		},

		AlertsDaily: func(ctx context.Context) error {
			if s.currentAlertManager() == nil {
				return nil
			}
			return s.currentAlertManager().ProcessDue(ctx, alert.FrequencyDaily)
		},

		AlertsWeekly: func(ctx context.Context) error {
			if s.currentAlertManager() == nil {
				return nil
			}
			return s.currentAlertManager().ProcessDue(ctx, alert.FrequencyWeekly)
		},

		// Public IP Refresh - startup + every 12h (hardcoded per AI.md PART 8 step 16)
		PublicIPRefresh: func(ctx context.Context) error {
			return s.refreshPublicIP(ctx)
		},
	}
	if s.config.Server.Notifications.DiskLow.Enabled {
		handlers.DiskCheck = s.checkDiskLow
	}
	if s.i2pManager != nil && s.i2pManager.Enabled() {
		handlers.I2PHealth = func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return s.i2pManager.CheckScheduledHealth()
		}
	}
	// Tor is auto-enabled when a binary is discovered. Gate its health task on
	// discovery here because asynchronous Tor startup may not have set config yet.
	if s.torService == nil || !s.torService.IsTorServiceAvailable() {
		handlers.TorHealth = nil
	}
	return handlers
}

type diskLowState struct {
	lastNotification time.Time
}

func (s *Server) checkDiskLow(ctx context.Context) error {
	if err := cleanupApplicationTempFiles(ctx, config.GetTempDir(), time.Now()); err != nil {
		slog.Warn("application temporary file cleanup failed", "err", err)
	}
	if s.config == nil || !s.config.Server.Notifications.DiskLow.Enabled {
		return nil
	}
	cfg := s.config.Server.Notifications.DiskLow
	threshold := cfg.ThresholdPercent
	if threshold < 1 || threshold > 100 {
		threshold = 85
	}
	repeat := 24 * time.Hour
	if value := strings.TrimSpace(cfg.Repeat); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil || parsed <= 0 {
			slog.Warn("invalid disk-low repeat interval, using default", "config_key", "server.notifications.disk_low.repeat", "value", value, "default", repeat.String())
		} else {
			repeat = parsed
		}
	}
	paths := []string{config.GetDataDir(), config.GetLogDir(), config.GetBackupDir()}
	seen := make(map[string]struct{}, len(paths))
	now := time.Now()
	var errs []error
	for _, path := range paths {
		select {
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		default:
		}
		if strings.TrimSpace(path) == "" {
			continue
		}
		volumePath, err := existingDiskPath(path)
		if err != nil {
			slog.Warn("disk space volume could not be resolved", "path", path, "err", err)
			continue
		}
		volume, err := diskVolumeKey(volumePath)
		if err != nil {
			slog.Warn("disk space volume could not be identified", "path", path, "err", err)
			continue
		}
		if _, exists := seen[volume]; exists {
			continue
		}
		seen[volume] = struct{}{}
		used, total, err := backup.DiskUsage(volumePath)
		if err != nil {
			slog.Warn("disk space check failed", "path", path, "err", err)
			continue
		}
		if total == 0 {
			continue
		}
		usedPercent := float64(used) * 100 / float64(total)
		freeBytes := total - used
		if usedPercent < float64(threshold-5) {
			s.diskLowMu.Lock()
			if s.diskLowState != nil {
				if _, exists := s.diskLowState[volume]; exists {
					delete(s.diskLowState, volume)
					s.diskLowMu.Unlock()
					slog.Info("Disk space recovered", "path", path, "used_percent", usedPercent)
					continue
				}
			}
			s.diskLowMu.Unlock()
			continue
		}
		if usedPercent < float64(threshold) {
			continue
		}

		s.diskLowMu.Lock()
		if s.diskLowState == nil {
			s.diskLowState = make(map[string]diskLowState)
		}
		state, notified := s.diskLowState[volume]
		if notified && now.Sub(state.lastNotification) < repeat {
			s.diskLowMu.Unlock()
			continue
		}
		s.diskLowState[volume] = diskLowState{lastNotification: now}
		s.diskLowMu.Unlock()

		slog.Warn("Disk space low", "path", path, "used_percent", usedPercent, "free_bytes", freeBytes)
		if mailer := s.currentMailer(); mailer != nil && mailer.CanSend() {
			if err := mailer.SendDiskLow(path, usedPercent, formatDiskBytes(freeBytes), threshold); err != nil {
				slog.Error("disk space low notification email failed", "path", path, "err", err)
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func cleanupApplicationTempFiles(ctx context.Context, root string, now time.Time) error {
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect temporary directory: %w", err)
	}
	if !info.IsDir() {
		return nil
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve temporary directory: %w", err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return fmt.Errorf("resolve temporary directory symlinks: %w", err)
	}
	if filepath.Clean(resolvedRoot) != filepath.Clean(absRoot) {
		return errors.New("temporary directory path contains a symbolic link")
	}
	cutoff := now.Add(-24 * time.Hour)
	var errs []error
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			errs = append(errs, walkErr)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if path == root || entry.Type()&os.ModeSymlink != 0 || entry.IsDir() {
			return nil
		}
		if !strings.HasPrefix(entry.Name(), config.InternalName+"-") {
			return nil
		}
		fileInfo, err := os.Lstat(path)
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if !fileInfo.Mode().IsRegular() || !fileInfo.ModTime().Before(cutoff) {
			return nil
		}
		if err := os.Remove(path); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", path, err))
		}
		return nil
	})
	if err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func formatDiskBytes(bytes uint64) string {
	return formatLocalizedUnsignedSize(bytes, "en", nil)
}

func (s *Server) cleanupSecurityData(ctx context.Context) error {
	if s.dbManager == nil || s.dbManager.ServerDB() == nil {
		return fmt.Errorf("security cleanup database is unavailable")
	}
	retentionDays := s.config.Server.Security.Reports.RetentionDays
	if retentionDays <= 0 {
		retentionDays = 365
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	deleted, err := security.DeleteClosedReportsBefore(ctx, s.dbManager.ServerDB(), cutoff)
	if err != nil {
		return err
	}
	if deleted > 0 {
		slog.Info("expired closed security reports removed", "count", deleted)
	}
	if removed, err := cleanupAuditMirror(ctx, s.dbManager.ServerDB(), s.config, time.Now().UTC()); err != nil {
		return fmt.Errorf("clean up audit mirror retention: %w", err)
	} else if removed > 0 {
		slog.Info("expired audit mirror rows removed", "count", removed)
	}
	if retired, err := security.CleanupExpiredPreviousEncryptionKey(ctx, s.dbManager.ServerDB(), s.config.Server.Security.EncryptionKey, time.Now().UTC()); err != nil {
		return fmt.Errorf("retire previous encryption key: %w", err)
	} else if retired {
		slog.Info("expired previous encryption key retired")
	}

	pgpDir := filepath.Join(config.GetConfigDir(), security.PGPDirName)
	expiryPath := filepath.Join(pgpDir, "pgp.old.expires")
	expiryBytes, err := os.ReadFile(expiryPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read retired PGP key expiry: %w", err)
	}
	expiresAt, err := time.Parse(time.RFC3339, strings.TrimSpace(string(expiryBytes)))
	if err != nil {
		return fmt.Errorf("parse retired PGP key expiry: %w", err)
	}
	if time.Now().Before(expiresAt) {
		return nil
	}
	privateKeyPath := filepath.Join(pgpDir, "pgp.priv.old.asc.enc")
	if err := os.Remove(privateKeyPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove retired PGP private key: %w", err)
	}
	if err := os.Remove(expiryPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove retired PGP key expiry: %w", err)
	}
	slog.Info("retired PGP private key removed after grace period")
	return nil
}

// applyTaskConfig applies user configuration to skippable tasks
func (s *Server) applyTaskConfig(sched *scheduler.Scheduler) {
	if sched == nil {
		return
	}
	tasks := s.config.Scheduler
	applySettings := func(id scheduler.TaskID, taskConfig config.TaskConfig) {
		task, err := sched.GetTask(id)
		if err != nil {
			return
		}
		if taskConfig.Schedule != "" {
			if err := sched.SetTaskSchedule(id, taskConfig.Schedule); err != nil {
				slog.Warn("failed to set scheduler task schedule", "task", id, "error", err)
			} else {
				task.Schedule = taskConfig.Schedule
			}
		}
		if taskConfig.Timeout != "" {
			timeout, err := time.ParseDuration(taskConfig.Timeout)
			if err != nil || timeout <= 0 {
				defaultTimeout := scheduler.DefaultTaskTimeoutForSchedule(task.Schedule, nil)
				slog.Warn("invalid scheduler task timeout; using default", "config_key", "scheduler."+string(id)+".timeout", "value", taskConfig.Timeout, "default", defaultTimeout)
				if err := sched.SetTaskTimeout(id, defaultTimeout); err != nil {
					slog.Warn("failed to apply default scheduler task timeout", "task", id, "error", err)
				}
			} else if err := sched.SetTaskTimeout(id, timeout); err != nil {
				slog.Warn("failed to set scheduler task timeout", "task", id, "error", err)
			}
		}
		if err := sched.SetTaskRetryEnabled(id, taskConfig.RetryOnFail); err != nil {
			slog.Warn("failed to set scheduler task retry policy", "task", id, "error", err)
		}
		if taskConfig.RetryDelay != "" {
			delay, err := time.ParseDuration(taskConfig.RetryDelay)
			if err != nil {
				slog.Warn("invalid scheduler task retry delay", "task", id, "delay", taskConfig.RetryDelay, "error", err)
			} else if err := sched.SetTaskRetry(id, 0, delay); err != nil {
				slog.Warn("failed to set scheduler task retry delay", "task", id, "error", err)
			}
		}
	}

	// Apply configuration for every task; only skippable tasks use Enabled.
	applySettings(scheduler.TaskBackupDaily, tasks.BackupDaily)
	applySettings(scheduler.TaskBackupHourly, tasks.BackupHourly)
	applySettings(scheduler.TaskSSLRenewal, tasks.SSLRenewal)
	applySettings(scheduler.TaskCookieKeyRotation, tasks.CookieKeyRotation)
	applySettings(scheduler.TaskGeoIPUpdate, tasks.GeoIPUpdate)
	applySettings(scheduler.TaskBlocklistUpdate, tasks.BlocklistUpdate)
	applySettings(scheduler.TaskCVEUpdate, tasks.CVEUpdate)
	applySettings(scheduler.TaskUpdateCheck, tasks.UpdateCheck)
	applySettings(scheduler.TaskDiskCheck, tasks.DiskCheck)
	applySettings(scheduler.TaskDatabaseCheck, tasks.DatabaseCheck)
	applySettings(scheduler.TaskTokenCleanup, tasks.TokenCleanup)
	applySettings(scheduler.TaskLogRotation, tasks.LogRotation)
	applySettings(scheduler.TaskHealthcheckSelf, tasks.HealthcheckSelf)
	applySettings(scheduler.TaskTorHealth, tasks.TorHealth)
	if _, err := sched.GetTask(scheduler.TaskI2PHealth); err == nil {
		applySettings(scheduler.TaskI2PHealth, tasks.I2PHealth)
	}
	applySettings(scheduler.TaskAlertsImmediate, tasks.AlertsImmediate)
	applySettings(scheduler.TaskAlertsDaily, tasks.AlertsDaily)
	applySettings(scheduler.TaskAlertsWeekly, tasks.AlertsWeekly)
	applySettings(scheduler.TaskSecurityCleanup, tasks.SecurityCleanup)
	applySettings(scheduler.TaskKeyserverRetry, tasks.KeyserverRetry)
	applySettings(scheduler.TaskIPBlockCleanup, tasks.IPBlockCleanup)
	applySettings(scheduler.TaskPublicIPRefresh, tasks.PublicIPRefresh)
	if _, err := sched.GetTask(scheduler.TaskHealthProbe); err == nil {
		applySettings(scheduler.TaskHealthProbe, tasks.HealthProbe)
	}
	setEnabled := func(id scheduler.TaskID, enabled bool) {
		info, err := sched.GetTask(id)
		if err != nil || !info.Skippable {
			return
		}
		if enabled {
			err = sched.Enable(id)
		} else {
			err = sched.Disable(id)
		}
		if err != nil {
			slog.Warn("failed to apply scheduler task enabled setting", "task", id, "enabled", enabled, "error", err)
		}
	}
	setEnabled(scheduler.TaskBackupDaily, tasks.BackupDaily.Enabled)
	setEnabled(scheduler.TaskBackupHourly, tasks.BackupHourly.Enabled)
	setEnabled(scheduler.TaskGeoIPUpdate, tasks.GeoIPUpdate.Enabled)
	setEnabled(scheduler.TaskBlocklistUpdate, tasks.BlocklistUpdate.Enabled)
	setEnabled(scheduler.TaskCVEUpdate, tasks.CVEUpdate.Enabled)
	setEnabled(scheduler.TaskPublicIPRefresh, tasks.PublicIPRefresh.Enabled)
	setEnabled(scheduler.TaskUpdateCheck, tasks.UpdateCheck.Enabled)
	setEnabled(scheduler.TaskDiskCheck, tasks.DiskCheck.Enabled && s.config.Server.Notifications.DiskLow.Enabled)
	setEnabled(scheduler.TaskDatabaseCheck, tasks.DatabaseCheck.Enabled && s.config.Server.Notifications.DatabaseError.Enabled)
}

// GetSchedulerTasks returns all registered tasks for internal status views.
func (s *Server) GetSchedulerTasks() []*scheduler.TaskInfo {
	if s.scheduler == nil {
		return nil
	}
	return s.scheduler.GetTasks()
}

// RunSchedulerTask queues a server-side task execution for internal startup work.
func (s *Server) RunSchedulerTask(taskID string) error {
	if s.scheduler == nil {
		return &TaskNotFoundError{Name: taskID}
	}
	return s.scheduler.RunNow(scheduler.TaskID(taskID))
}

func (s *Server) checkSelfHealth(ctx context.Context) error {
	var listener net.Listener
	var server *http.Server
	if s.httpsServerReload != nil {
		listener = s.httpsServerReload.listener
		server = s.httpsServer
	} else if s.httpServerReload != nil {
		listener = s.httpServerReload.listener
		server = s.httpServer
	}
	if listener == nil || listener.Addr() == nil {
		return errors.New("self health check listener is unavailable")
	}

	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return fmt.Errorf("read self health check listener address: %w", err)
	}
	loopback := "127.0.0.1"
	if address := net.ParseIP(host); address != nil && address.To4() == nil {
		loopback = "::1"
	}
	address := net.JoinHostPort(loopback, port)
	scheme := "http"
	if s.httpsServerReload != nil || server != nil && server.TLSConfig != nil {
		scheme = "https"
	}
	baseURL := ""
	if s.config != nil {
		baseURL = effectiveBaseURL(s.config.Server.BaseURL)
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return fmt.Errorf("parse self health check base URL: %w", err)
	}
	path := strings.TrimRight(base.Path, "/") + api.APIBasePath(s.config) + "/server/healthz"
	endpoint := (&url.URL{Scheme: scheme, Host: address, Path: path}).String()
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	transport := &http.Transport{Proxy: nil}
	if scheme == "https" {
		// Verification is skipped because the request is loopback-only.
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(checkCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("create self health check request: %w", err)
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("self health check request failed: %w", err)
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			slog.Debug("self health response body close failed", "error", closeErr)
		}
	}()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusServiceUnavailable {
		return fmt.Errorf("self health check returned HTTP %d", response.StatusCode)
	}
	slog.Info("self health check passed", "status", response.StatusCode)
	return nil
}

// StartBlocklistUpdateIfMissing queues the first external-data refresh after
// the listener starts, without delaying server startup when feeds are down.
func (s *Server) StartBlocklistUpdateIfMissing() {
	if s.blocklistManager == nil || !s.blocklistManager.NeedsInitialUpdate() {
		return
	}
	if err := s.RunSchedulerTask(string(scheduler.TaskBlocklistUpdate)); err != nil {
		slog.Warn("initial blocklist update could not be scheduled", "error", err)
	}
}

// StartCVEUpdateIfMissing queues the first CVE data refresh without delaying
// server startup when a configured source is unavailable.
func (s *Server) StartCVEUpdateIfMissing() {
	if s.cveManager == nil {
		return
	}
	trivyNeedsUpdate := s.config.Data.Trivy.Enabled && s.cveManager.TrivyHealthStatus() != "ok"
	if !s.cveManager.NeedsInitialUpdate() && !trivyNeedsUpdate {
		return
	}
	if err := s.RunSchedulerTask(string(scheduler.TaskCVEUpdate)); err != nil {
		slog.Warn("initial CVE update could not be scheduled", "error", err)
	}
}

// TaskNotFoundError is returned when a task is not found
type TaskNotFoundError struct {
	Name string
}

func (e *TaskNotFoundError) Error() string {
	return "task not found: " + e.Name
}

// handleTaskFailureNotification handles task failure notifications
// Per AI.md PART 18: Failed tasks trigger notifications (if configured)
func (s *Server) handleTaskFailureNotification(notification *scheduler.TaskFailureNotification) {
	if notification.Scheduled && isDatasetUpdateTask(notification.TaskID) {
		consecutive, shouldEmail := scheduledDatasetFailures.shouldEmail(notification.TaskID)
		if !shouldEmail {
			slog.Warn("scheduled dataset update failed; failure email suppressed",
				"task_id", notification.TaskID,
				"consecutive_failures", consecutive,
				"error", notification.Error)
			return
		}
	}

	slog.Error("task failure notification",
		"task_name", notification.TaskName,
		"task_id", notification.TaskID,
		"attempts", notification.Attempts,
		"error", notification.Error)

	// Dedicated backup and SSL failure events suppress the generic scheduler
	// error and are dispatched only after the scheduler exhausts retries.
	switch scheduler.TaskID(notification.TaskID) {
	case scheduler.TaskBackupDaily, scheduler.TaskBackupHourly:
		if details, ok := s.takeScheduledFailureDetails(notification.TaskID); ok {
			s.sendBackupFailedNotification(details.BackupType, details.BackupFilename, errors.New(details.BackupError))
		}
		return
	case scheduler.TaskSSLRenewal:
		if details, ok := s.takeScheduledFailureDetails(notification.TaskID); ok {
			nextRetry := time.Now().Add(24 * time.Hour)
			if s.scheduler != nil {
				if info, err := s.scheduler.GetTask(scheduler.TaskSSLRenewal); err == nil {
					nextRetry = info.NextRun
				}
			}
			s.sendSSLRenewalFailedNotification(details.SSLDomain, details.SSLError, details.SSLDaysLeft, nextRetry)
		}
		return
	}
	s.dispatchNotification(notify.Event{Role: "admin", Name: "scheduler.task_failed", Subject: "Scheduled task failed", Body: "Task " + notification.TaskName + " failed after " + fmt.Sprint(notification.Attempts) + " attempt(s).", Severity: "error"})

	// Send email notification if mailer is configured
	// Per AI.md PART 17 "Default Templates" -> scheduler_error.
	if mailer := s.currentMailer(); mailer != nil && mailer.IsEnabled() && s.scheduledFailureEmailEnabled(notification.TaskID) && scheduledFailureEmails.allow(notification.TaskID, time.Now()) {
		nextRun := ""
		if s.scheduler != nil {
			if info, err := s.scheduler.GetTask(scheduler.TaskID(notification.TaskID)); err == nil {
				nextRun = info.NextRun.Format(time.RFC3339)
			}
		}

		if err := mailer.SendSchedulerError(notification.TaskName, notification.Error, nextRun); err != nil {
			slog.Error("failed to send task failure notification email", "err", err)
		} else {
			slog.Info("task failure notification email sent", "task_id", notification.TaskID)
		}
	}

	// Persistent notification storage for a WebUI admin panel was removed
	// when the panel itself was removed. Operators consume failure events
	// via the audit log and email notification above.
}

func isDatasetUpdateTask(taskID string) bool {
	switch scheduler.TaskID(taskID) {
	case scheduler.TaskGeoIPUpdate, scheduler.TaskBlocklistUpdate, scheduler.TaskCVEUpdate:
		return true
	default:
		return false
	}
}

// performScheduledBackup performs a scheduled backup with verification
// Per AI.md PART 22: Backup verification is NON-NEGOTIABLE
// - File exists
// - Size > 0
// - Checksum valid
// - Manifest readable
// - Decrypt test (if encrypted)
// Only delete old backups if new backup passes ALL verification checks.
func (s *Server) performScheduledBackup(ctx context.Context, backupType string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	slog.Info("starting scheduled backup", "type", backupType)

	// Create backup manager
	mgr := backup.NewManager()
	mgr.SetContext(ctx)
	taskID := string(scheduler.TaskBackupDaily)
	if backupType == "hourly" {
		taskID = string(scheduler.TaskBackupHourly)
	}
	backupFailure := func(filename string, err error, event string) error {
		slog.Error("scheduled backup failed", "type", backupType, "err", err)
		s.logAuditEventContext(ctx, event, fmt.Sprintf("%s backup failed: %v", backupType, err))
		s.setScheduledFailureDetails(taskID, scheduledTaskFailureDetails{
			BackupType: backupType, BackupFilename: filename, BackupError: err.Error(),
		})
		return err
	}
	if err := mgr.PrepareScheduledBackup(); err != nil {
		return backupFailure("backup directory", err, "backup.failed")
	}
	if s.dbManager != nil && s.dbManager.ServerDB() != nil {
		mgr.SetSourceDriver(s.dbManager.ServerDB().Driver())
		if s.dbManager.ServerDB().Driver() == "sqlite" {
			mgr.SetServerDatabaseSnapshotter(s.dbManager.ServerDB())
		}
		secrets, err := database.ExportAppSecrets(ctx, s.dbManager.ServerDB())
		if err != nil {
			return backupFailure("", fmt.Errorf("export application secrets for backup: %w", err), "backup.failed")
		}
		secretsJSON, err := json.Marshal(secrets)
		if err != nil {
			return backupFailure("", fmt.Errorf("encode application secrets for backup: %w", err), "backup.failed")
		}
		if err := mgr.SetAppSecretsJSON(secretsJSON); err != nil {
			return backupFailure("", fmt.Errorf("set application secrets for backup: %w", err), "backup.failed")
		}
	}
	// Per AI.md PART 25: set attribution before storing backup metadata
	mgr.SetCreatedBy("scheduler")

	// Per AI.md PART 21: disk-space guard — abort before creating anything when
	// free space is under 2x the most recent backup's size, or usage exceeds
	// disk_threshold (default 90%)
	diskThreshold := s.config.Server.Backup.DiskThreshold
	if diskThreshold <= 0 {
		diskThreshold = 90
	}
	if ok, free, usedPct, err := mgr.CheckDiskSpace(diskThreshold); err != nil {
		return backupFailure("", fmt.Errorf("disk space check failed: %w", err), "backup.failed")
	} else if !ok {
		slog.Error("skipping scheduled backup, insufficient disk space", "type", backupType, "free_bytes", free, "used_percent", usedPct)
		s.logAuditEventContext(ctx, "backup.skipped_disk_full", fmt.Sprintf("%s backup skipped: free=%d bytes, used=%.1f%%", backupType, free, usedPct))
		err := fmt.Errorf("insufficient disk space for backup: free=%d bytes, used=%.1f%%", free, usedPct)
		s.setScheduledFailureDetails(taskID, scheduledTaskFailureDetails{
			BackupType: backupType, BackupFilename: "", BackupError: err.Error(),
		})
		return err
	}

	// Per AI.md PART 22: Check compliance mode
	// If compliance enabled and no password, skip backup with warning
	complianceEnabled := s.config.Server.Compliance.AnyEnabled()
	backupPassword := s.config.Server.Backup.EncryptionPassword
	encryptionEnabled := backupPassword != ""

	if complianceEnabled {
		if backupPassword == "" {
			// Per AI.md PART 22: Scheduled backups skip with audit log warning
			slog.Warn("compliance mode enabled but server.backup.encryption_password not set, backup skipped")
			s.logAuditEventContext(ctx, "backup.skipped", "Compliance mode requires backup encryption but password not set")
			err := fmt.Errorf("compliance mode requires backup encryption; set server.backup.encryption_password in secrets.yml")
			s.setScheduledFailureDetails(taskID, scheduledTaskFailureDetails{
				BackupType: backupType, BackupError: err.Error(),
			})
			return err
		}
		// Compliance mode forces encryption
		encryptionEnabled = true
	}

	// Set password if encryption is enabled
	if encryptionEnabled && backupPassword != "" {
		mgr.SetPassword(backupPassword)
	}

	// Get retention settings from config
	// Per AI.md PART 22: max_backups (default: 1)
	maxBackups := s.config.Server.Backup.Retention.MaxBackups
	if maxBackups < 1 {
		// Enforce minimum of 1 backup
		maxBackups = 1
	}

	ext := ".tar.gz"
	if encryptionEnabled && backupPassword != "" {
		ext = ".tar.gz.enc"
	}

	// Daily artifacts are derived from one in-memory snapshot. The incremental
	// is written against the previous full before the new full is written.
	snapshotAt := time.Now().UTC()
	if backupType == "daily" {
		incrementalFilename := fmt.Sprintf("%s-daily%s", config.ProjectName, ext)
		fullFilename := fmt.Sprintf("%s_backup_%s%s", config.ProjectName, snapshotAt.Format("2006-01-02"), ext)
		incrementalPath, fullPath, incrementalVerify, fullVerify, skippedIncremental, err := mgr.CreateDailyPairAndVerify(incrementalFilename, fullFilename, snapshotAt)
		if err != nil {
			event := "backup.failed"
			if incrementalVerify != nil && !incrementalVerify.AllPassed || fullVerify != nil && !fullVerify.AllPassed {
				event = "backup.verification_failed"
			}
			return backupFailure(fullFilename, err, event)
		}
		if skippedIncremental {
			slog.Info("skipping first daily incremental because no full backup exists")
		}
		if incrementalVerify != nil && incrementalVerify.AllPassed {
			slog.Info("incremental backup created and verified", "type", backupType, "path", incrementalPath)
			s.logAuditEventContext(ctx, "backup.daily_updated", fmt.Sprintf("%s incremental backup updated: %s", backupType, incrementalPath))
			s.sendBackupCompletedNotification(incrementalPath)
		}
		if fullVerify != nil && fullVerify.AllPassed {
			slog.Info("backup created and verified", "type", backupType, "path", fullPath)
			s.logAuditEventContext(ctx, "backup.created", fmt.Sprintf("%s backup created: %s (verified: file=%v, size=%v, checksum=%v, manifest=%v)", backupType, fullPath, fullVerify.FileExists, fullVerify.SizeValid, fullVerify.ChecksumValid, fullVerify.ManifestValid))
			s.sendBackupCompletedNotification(fullPath)
		}
	} else {
		incrementalFilename := fmt.Sprintf("%s-hourly%s", config.ProjectName, ext)
		var incrementalPath string
		var incrementalVerify *backup.VerificationResult
		var err error
		if encryptionEnabled && backupPassword != "" {
			incrementalPath, incrementalVerify, err = mgr.CreateEncryptedIncrementalAndVerify(incrementalFilename, snapshotAt)
		} else {
			incrementalPath, incrementalVerify, err = mgr.CreateIncrementalAndVerify(incrementalFilename, snapshotAt)
		}
		if err != nil {
			if errors.Is(err, backup.ErrNoFullBackup) {
				slog.Info("skipping hourly incremental because no full backup exists")
				return nil
			}
			event := "backup.failed"
			if incrementalVerify != nil && !incrementalVerify.AllPassed {
				event = "backup.verification_failed"
			}
			return backupFailure(incrementalFilename, fmt.Errorf("incremental backup failed: %w", err), event)
		}
		if incrementalVerify != nil && incrementalVerify.AllPassed {
			slog.Info("incremental backup created and verified", "type", backupType, "path", incrementalPath)
			s.logAuditEventContext(ctx, "backup.created", fmt.Sprintf("%s incremental backup created and verified: %s", backupType, incrementalPath))
			s.sendBackupCompletedNotification(incrementalPath)
		}
	}

	// Apply retention policy only after verification passes
	// Per AI.md PART 21: exclusive priority-ordered buckets plus a
	// max_total_size size-cap pass overriding count limits
	retention := s.config.Server.Backup.Retention
	policy := backup.RetentionPolicy{
		Count:        maxBackups,
		Week:         retention.KeepWeekly,
		Month:        retention.KeepMonthly,
		Year:         retention.KeepYearly,
		MaxTotalSize: retention.MaxTotalSize,
	}
	if err := mgr.ApplyRetention(policy); err != nil {
		slog.Warn("retention policy failed", "err", err)
	} else {
		s.logAuditEventContext(ctx, "backup.retention_cleanup", "Applied retention policy")
	}

	slog.Info("backup complete", "type", backupType)
	return nil
}

// logAuditEvent logs an audit event (simplified version for scheduler)
// Per AI.md PART 22: Audit logging for backup events
func (s *Server) logAuditEvent(event, details string) {
	s.logAuditEventContext(context.Background(), event, details)
}

func (s *Server) logAuditEventContext(_ context.Context, event, details string) {
	if s.logManager == nil || s.logManager.Audit() == nil {
		return
	}
	severity := logging.AuditSeverityInfo
	outcome := "success"
	if strings.Contains(event, "failed") {
		severity = logging.AuditSeverityError
		outcome = "failure"
	}
	s.logManager.Audit().LogEvent(logging.AuditAction(event), logging.AuditCategoryData, severity,
		logging.AuditActor{Type: "system", Username: "system"}, nil, outcome,
		map[string]interface{}{"message": details}, "")
}

// sendBackupCompletedNotification notifies admins that a backup finished and
// was verified. Per AI.md PART 21 "Audit Events" (backup.created logs
// filename/size/verification status) and PART 17 "Default Templates" →
// backup_complete.
func (s *Server) sendBackupCompletedNotification(backupPath string) {
	size := "unknown"
	if stat, err := os.Stat(backupPath); err == nil {
		size = backup.BackupInfo{Size: stat.Size()}.FormatSize()
	}
	if mailer := s.currentMailer(); mailer != nil && mailer.IsEnabled() {
		if err := mailer.SendBackupCompleted(filepath.Base(backupPath), size); err != nil {
			slog.Error("failed to send backup completed notification email", "err", err)
		}
	}
	s.dispatchNotification(notify.Event{Role: "admin", Name: "backup.completed", Subject: "Backup completed", Body: fmt.Sprintf("Backup %s completed and verified (%s).", filepath.Base(backupPath), size), Severity: "info"})
}

// sendBackupFailedNotification alerts admins that a backup failed. Per AI.md
// PART 21 "Backup Creation Flow" step 8 ("Alert operator via
// server.contact.admin notification channel") and PART 17 "Default
// Templates" → backup_failed. Per PART 17 "Suppression", this suppresses the
// generic scheduler_error email for the same backup task execution (handled
// in handleTaskFailureNotification).
func (s *Server) sendBackupFailedNotification(backupType, filename string, backupErr error) {
	taskID := string(scheduler.TaskBackupDaily)
	if backupType == "hourly" {
		taskID = string(scheduler.TaskBackupHourly)
	}
	if mailer := s.currentMailer(); mailer != nil && mailer.IsEnabled() && s.scheduledFailureEmailEnabled(taskID) && scheduledFailureEmails.allow(taskID, time.Now()) {
		if err := mailer.SendBackupFailed(filename, backupErr.Error()); err != nil {
			slog.Error("failed to send backup failed notification email", "err", err)
		}
	}
	s.dispatchNotification(notify.Event{Role: "admin", Name: "backup.failed", Subject: "Backup failed", Body: "Backup " + filepath.Base(filename) + " failed.", Severity: "error"})
}

// sendSSLRenewedNotification notifies admins that a managed SSL certificate
// was successfully renewed. Per AI.md PART 17 "Default Templates" →
// ssl_renewed and PART 15 (SSL/TLS & Let's Encrypt).
func (s *Server) sendSSLRenewedNotification(domain string, validUntil time.Time) {
	if mailer := s.currentMailer(); mailer != nil && mailer.IsEnabled() {
		if err := mailer.SendSSLRenewed(domain, validUntil.Format("2006-01-02")); err != nil {
			slog.Error("failed to send SSL renewed notification email", "err", err)
		}
	}
	s.dispatchNotification(notify.Event{Role: "admin", Name: "ssl.renewed", Subject: "TLS certificate renewed", Body: fmt.Sprintf("The TLS certificate for %s was renewed and is valid until %s.", domain, s.formatServerDate(validUntil)), Severity: "info"})
}

// sendSSLExpiringNotification warns admins that a managed SSL certificate is
// approaching expiry. Per AI.md PART 17 "Default Templates" → ssl_expiring:
// sent at 7, 3, and 1 days before expiry (PART 15, renewalThreshold).
func (s *Server) sendSSLExpiringNotification(domain string, daysLeft int, expiryDate time.Time) {
	expiresIn := fmt.Sprintf("%d day", daysLeft)
	if daysLeft != 1 {
		expiresIn += "s"
	}
	if mailer := s.currentMailer(); mailer != nil && mailer.IsEnabled() {
		if err := mailer.SendSSLExpiring(domain, expiresIn, expiryDate.Format("2006-01-02")); err != nil {
			slog.Error("failed to send SSL expiring notification email", "err", err)
		}
	}
	s.dispatchNotification(notify.Event{Role: "admin", Name: "ssl.expiring", Subject: "TLS certificate expiring", Body: fmt.Sprintf("The TLS certificate for %s expires in %s (%s).", domain, expiresIn, s.formatServerDate(expiryDate)), Severity: "warning"})
}

func (s *Server) formatServerDate(value time.Time) string {
	language := "en"
	if s != nil && s.config != nil && strings.TrimSpace(s.config.Server.I18n.DefaultLanguage) != "" {
		language = s.config.Server.I18n.DefaultLanguage
	}
	return localizedformat.FormatDateInZone(value, language, localizedformat.ServerLocation())
}

// sendSSLRenewalFailedNotification alerts admins that an SSL certificate
// renewal attempt failed. Per AI.md PART 17 "Default Templates" →
// ssl_renewal_failed and its Suppression rule (this suppresses the generic
// scheduler_error notification for the SSLRenewal task execution — see
// handleTaskFailureNotification). nextRetry is the next scheduled run of the
// SSLRenewal task (daily 03:00 per PART 18 Built-in Tasks).
func (s *Server) sendSSLRenewalFailedNotification(domain, errMsg string, daysLeft int, nextRetry time.Time) {
	if mailer := s.currentMailer(); mailer != nil && mailer.IsEnabled() && s.scheduledFailureEmailEnabled(string(scheduler.TaskSSLRenewal)) && scheduledFailureEmails.allow(string(scheduler.TaskSSLRenewal), time.Now()) {
		if err := mailer.SendSSLRenewalFailed(domain, errMsg, daysLeft, nextRetry.Format(time.RFC3339)); err != nil {
			slog.Error("failed to send SSL renewal failed notification email", "err", err)
		}
	}
	s.dispatchNotification(notify.Event{Role: "admin", Name: "ssl.renewal_failed", Subject: "TLS certificate renewal failed", Body: fmt.Sprintf("The TLS certificate for %s could not be renewed. %d day(s) remain; retry scheduled for %s.", domain, daysLeft, nextRetry.Format(time.RFC3339)), Severity: "error"})
}
