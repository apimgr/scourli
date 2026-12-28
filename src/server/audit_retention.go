package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/logging"
)

func configureAuditMirror(audit *logging.AuditLogger, db *database.DB) {
	if audit == nil || db == nil {
		return
	}
	audit.SetMirrorSink(func(entry logging.AuditEntry) error {
		details := make(map[string]interface{}, len(entry.Details)+1)
		for key, value := range entry.Details {
			details[key] = value
		}
		details["audit_id"] = entry.ID
		encodedDetails, err := json.Marshal(details)
		if err != nil {
			return err
		}
		resourceType, resourceID := "", ""
		if entry.Target != nil {
			resourceType = entry.Target.Type
			resourceID = entry.Target.ID
			if resourceID == "" {
				resourceID = entry.Target.Name
			}
		}
		query := "INSERT INTO " + database.ServerTableName(db, "audit_log") +
			" (id, timestamp, actor_type, actor_id, action, resource_type, resource_id, details, ip_address, user_agent, severity, category)" +
			" VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err = db.ExecWithTimeout(ctx, database.TimeoutWrite, query,
			entry.ID, entry.Time.UTC().Format("2006-01-02 15:04:05.000"), entry.Actor.Type,
			entry.Actor.ID, string(entry.Event), resourceType, resourceID, string(encodedDetails),
			entry.Actor.IP, entry.Actor.UserAgent, string(entry.Severity), string(entry.Category))
		return err
	})
}

func configureAuditRetention(cfg *config.ServerConfig, audit *logging.AuditLogger) error {
	if cfg == nil || audit == nil {
		return nil
	}
	keep := cfg.Server.Logs.Audit.Keep
	if keep == "" {
		keep = cfg.Server.Logs.Defaults.Keep
	}
	policy, err := logging.AuditRetentionPolicyFromKeep(keep)
	if err != nil {
		return err
	}
	minimum := MinimumComplianceAuditRetention(cfg.Server.Compliance)
	if policy.MaxFiles > 0 && minimum > 0 {
		policy.MaxFiles = 0
		policy.MaxAge = minimum
	} else if policy.MaxAge >= 0 && policy.MaxAge < minimum {
		policy.MaxAge = minimum
	}
	return audit.SetRetention(policy)
}

func configureLogRotation(cfg *config.ServerConfig, manager *logging.Manager) error {
	if cfg == nil || manager == nil {
		return nil
	}
	logs := cfg.Server.Logs
	defaultKeep := logs.Defaults.Keep
	defaultRotate := logs.Defaults.Rotate
	resolve := func(value string) string {
		if strings.TrimSpace(value) == "" {
			return defaultKeep
		}
		return value
	}
	resolveRotate := func(value string) string {
		if strings.TrimSpace(value) == "" {
			return defaultRotate
		}
		return value
	}
	compressAudit := logs.Compress
	if logs.Audit.Compress.Set {
		compressAudit = logs.Audit.Compress.Value
	}
	policies := []logging.RotationPolicy{
		{Kind: "access", Path: filepath.Join(manager.LogDir(), logFilename(logs.Access.Filename, "access.log")), Rotate: resolveRotate(logs.Access.Rotate), Keep: defaultKeep, Compress: logs.Compress},
		{Kind: "server", Path: filepath.Join(manager.LogDir(), logFilename(logs.Server.Filename, "server.log")), Rotate: defaultRotate, Keep: defaultKeep, Compress: logs.Compress},
		{Kind: "error", Path: filepath.Join(manager.LogDir(), logFilename(logs.Error.Filename, "error.log")), Rotate: defaultRotate, Keep: defaultKeep, Compress: logs.Compress},
		{Kind: "app", Path: filepath.Join(manager.LogDir(), "app.log"), Rotate: defaultRotate, Keep: defaultKeep, Compress: logs.Compress},
		{Kind: "auth", Path: filepath.Join(manager.LogDir(), "auth.log"), Rotate: defaultRotate, Keep: defaultKeep, Compress: logs.Compress},
		{Kind: "security", Path: filepath.Join(manager.LogDir(), logFilename(logs.Security.Filename, "security.log")), Rotate: defaultRotate, Keep: defaultKeep, Compress: logs.Compress},
		{Kind: "audit", Path: filepath.Join(manager.LogDir(), config.AuditLogFilename(cfg)), Rotate: resolveRotate(logs.Audit.Rotate), Keep: resolve(logs.Audit.Keep), Compress: compressAudit, Audit: true},
		{Kind: "debug", Path: filepath.Join(manager.LogDir(), logFilename(logs.Debug.Filename, "debug.log")), Rotate: defaultRotate, Keep: defaultKeep, Compress: logs.Compress},
	}
	return manager.ConfigureRotation(policies)
}

func logFilename(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func cleanupAuditMirror(ctx context.Context, db *database.DB, cfg *config.ServerConfig, now time.Time) (int64, error) {
	if db == nil || cfg == nil {
		return 0, fmt.Errorf("audit mirror cleanup database or configuration is unavailable")
	}
	keep := cfg.Server.Logs.Audit.Keep
	if strings.TrimSpace(keep) == "" {
		keep = cfg.Server.Logs.Defaults.Keep
	}
	policy, err := logging.AuditRetentionPolicyFromKeep(keep)
	if err != nil {
		return 0, err
	}
	if policy.MaxAge < 0 {
		return 0, nil
	}
	horizon := policy.MaxAge
	if policy.MaxFiles > 0 || horizon == 0 {
		horizon = 90 * 24 * time.Hour
	}
	if minimum := MinimumComplianceAuditRetention(cfg.Server.Compliance); horizon < minimum {
		horizon = minimum
	}
	cutoff := now.UTC().Add(-horizon)
	table := database.ServerTableName(db, "audit_log")
	rows, err := db.QueryWithTimeout(ctx, database.TimeoutSimpleQuery, "SELECT id, timestamp FROM "+table)
	if err != nil {
		return 0, err
	}
	var expired []string
	for rows.Next() {
		var id string
		var value interface{}
		if err := rows.Scan(&id, &value); err != nil {
			_ = rows.Close()
			return 0, err
		}
		stamp, err := auditMirrorTimestamp(value)
		if err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("parse audit mirror timestamp for %s: %w", id, err)
		}
		if stamp.Before(cutoff) {
			expired = append(expired, id)
		}
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if err := errors.Join(rowsErr, closeErr); err != nil {
		return 0, err
	}
	if len(expired) == 0 {
		return 0, nil
	}
	err = db.WriteWithTimeout(ctx, database.TimeoutWrite, func(tx database.Tx) error {
		query := "DELETE FROM " + table + " WHERE id = ?"
		for _, id := range expired {
			if _, err := database.ExecContext(ctx, tx, query, id); err != nil {
				return err
			}
		}
		return nil
	})
	return int64(len(expired)), err
}

func auditMirrorTimestamp(value interface{}) (time.Time, error) {
	switch timestamp := value.(type) {
	case time.Time:
		return timestamp.UTC(), nil
	case int64:
		return time.Unix(timestamp, 0).UTC(), nil
	case float64:
		return time.Unix(int64(timestamp), 0).UTC(), nil
	case []byte:
		return parseAuditMirrorTimestamp(string(timestamp))
	case string:
		return parseAuditMirrorTimestamp(timestamp)
	default:
		return time.Time{}, fmt.Errorf("unsupported timestamp type %T", value)
	}
}

func parseAuditMirrorTimestamp(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if unix, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Unix(unix, 0).UTC(), nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp format")
}

func MinimumComplianceAuditRetention(compliance config.ComplianceConfig) time.Duration {
	var minimum time.Duration
	if compliance.GDPR || compliance.CCPA || compliance.SOC2 || compliance.PCIDSS {
		minimum = 365 * 24 * time.Hour
	}
	if compliance.HIPAA && minimum < 6*365*24*time.Hour {
		minimum = 6 * 365 * 24 * time.Hour
	}
	if compliance.ISO27001 && minimum < 3*365*24*time.Hour {
		minimum = 3 * 365 * 24 * time.Hour
	}
	return minimum
}
