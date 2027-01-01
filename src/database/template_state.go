package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

const SpecVersion = "202701010946"

var templateStateTableCandidates = []string{
	"server_state",
	"owners",
	"scheduler_tasks",
	"scheduler_history",
	"api_tokens",
	"ip_blocks",
	"custom_bangs",
	"search_alerts",
	"search_alert_results",
	"qr_shortlinks",
	"security_thanks",
	"security_reports",
	"pgp_keypair",
	"app_secrets",
	"token_view_nonces",
	"server_request_stats_hourly",
	"audit_log",
	"backups",
	"rate_limits",
	"captcha_challenges",
	"search_stats",
	"engine_stats",
	"update_check_state",
}

var resetTableNames = []string{
	"server_request_stats_hourly",
	"token_view_nonces",
	"app_secrets",
	"pgp_keypair",
	"security_thanks",
	"security_reports",
	"qr_shortlinks",
	"search_alert_results",
	"search_alerts",
	"custom_bangs",
	"ip_blocks",
	"engine_stats",
	"search_stats",
	"api_tokens",
	"backups",
	"captcha_challenges",
	"rate_limits",
	"audit_log",
	"update_check_state",
	"scheduler_history",
	"scheduler_tasks",
	"owners",
	"server_state",
}

func SpecVersionState(ctx context.Context, dm *DatabaseManager) (string, bool, error) {
	if dm == nil || dm.ServerDB() == nil {
		return "", false, errors.New("server database is unavailable")
	}
	db := dm.ServerDB()
	stateTable := ServerTableName(db, "server_state")
	var version string
	err := db.QueryRowWithTimeout(ctx, TimeoutSimpleQuery,
		"SELECT value FROM "+stateTable+" WHERE key = ?", "server.spec_version").Scan(&version)
	if err == nil {
		return version, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		for _, table := range templateStateTableCandidates {
			for _, candidate := range []string{ServerTableName(db, table), table} {
				rows, queryErr := db.QueryWithTimeout(ctx, TimeoutSimpleQuery, "SELECT 1 FROM "+candidate+" WHERE 1 = 0")
				if queryErr == nil {
					_ = rows.Close()
					return "", true, nil
				}
			}
		}
		return "", false, nil
	}
	return "", true, nil
}

func ReadSQLiteSpecVersion(ctx context.Context, path string) (version string, exists bool, err error) {
	path = strings.TrimSpace(path)
	if path == "" || path == ":memory:" {
		return "", false, nil
	}
	var dsn string
	parsed, err := url.Parse(path)
	if err != nil {
		return "", false, fmt.Errorf("parse SQLite path: %w", err)
	}
	if strings.EqualFold(parsed.Scheme, "file") {
		query := parsed.Query()
		query.Set("mode", "ro")
		parsed.RawQuery = query.Encode()
		dsn = parsed.String()
	} else {
		dsn = (&url.URL{Scheme: "file", Path: filepath.Clean(path)}).String() + "?mode=ro"
	}
	reader, err := sql.Open("sqlite", dsn)
	if err != nil {
		return "", false, fmt.Errorf("open SQLite template state read-only: %w", err)
	}
	defer func() {
		if closeErr := reader.Close(); closeErr != nil && err == nil {
			version, exists, err = "", false, fmt.Errorf("close SQLite template state reader: %w", closeErr)
		}
	}()
	if err := reader.PingContext(ctx); err != nil {
		return "", false, fmt.Errorf("read SQLite template state: %w", err)
	}
	var storedVersion string
	err = reader.QueryRowContext(ctx,
		"SELECT value FROM server_state WHERE key = ?", "server.spec_version").Scan(&storedVersion)
	if err == nil {
		return storedVersion, true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", true, nil
	}
	for _, table := range templateStateTableCandidates {
		var exists int
		if queryErr := reader.QueryRowContext(ctx,
			"SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&exists); queryErr == nil {
			return "", true, nil
		}
	}
	return "", false, nil
}

func InitializeTemplateDatabase(ctx context.Context, dm *DatabaseManager) error {
	return InitSchema(ctx, dm)
}

func ResetApplicationData(ctx context.Context, dm *DatabaseManager) error {
	if dm == nil || dm.ServerDB() == nil {
		return errors.New("server database is unavailable")
	}
	db := dm.ServerDB()
	ctx, cancel := context.WithTimeout(ctx, TimeoutDatabaseOperation)
	defer cancel()
	seen := make(map[string]struct{}, len(resetTableNames)*2)
	for _, table := range resetTableNames {
		for _, name := range []string{ServerTableName(db, table), table} {
			if _, exists := seen[name]; exists {
				continue
			}
			seen[name] = struct{}{}
			statement := "DROP TABLE IF EXISTS " + name
			if _, err := db.ExecWithTimeout(ctx, TimeoutDatabaseOperation, statement); err != nil {
				return fmt.Errorf("reset database table %s: %w", name, err)
			}
		}
	}
	return nil
}

func RecordSpecVersion(ctx context.Context, dm *DatabaseManager) error {
	return recordSpecVersion(ctx, dm, SpecVersion)
}

func recordSpecVersion(ctx context.Context, dm *DatabaseManager, version string) error {
	if dm == nil || dm.ServerDB() == nil {
		return errors.New("server database is unavailable")
	}
	if !validMigrationVersion(version) {
		return fmt.Errorf("invalid specification version %q", version)
	}
	db := dm.ServerDB()
	table := ServerTableName(db, "server_state")
	stamp := time.Now().UTC()
	if db.driver == "mysql" {
		_, err := db.ExecWithTimeout(ctx, TimeoutSimpleQuery, "INSERT INTO "+table+" (key, value, updated_at) VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE value = VALUES(value), updated_at = VALUES(updated_at)", "server.spec_version", version, stamp)
		return err
	}
	if db.driver == "sqlserver" {
		result, err := db.ExecWithTimeout(ctx, TimeoutSimpleQuery, "UPDATE "+table+" SET value = ?, updated_at = ? WHERE [key] = ?", version, stamp, "server.spec_version")
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed > 0 {
			return err
		}
		_, err = db.ExecWithTimeout(ctx, TimeoutSimpleQuery, "INSERT INTO "+table+" ([key], value, updated_at) VALUES (?, ?, ?)", "server.spec_version", version, stamp)
		return err
	}
	_, err := db.ExecWithTimeout(ctx, TimeoutSimpleQuery, "INSERT INTO "+table+" (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", "server.spec_version", version, stamp)
	return err
}
