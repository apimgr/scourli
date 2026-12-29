package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// InitSchema creates all database tables idempotently on startup.
// All statements use CREATE TABLE IF NOT EXISTS / CREATE INDEX IF NOT EXISTS so
// the schema is self-creating and safe to run on every startup. Per AI.md
// PART 10, schema changes are additive and idempotent only: any future column
// additions use ALTER TABLE ADD COLUMN with the "duplicate column" error
// ignored — never DROP TABLE, DROP COLUMN, or DELETE.
// Safe to call on every startup — never drops data.
func InitSchema(ctx context.Context, dm *DatabaseManager) error {
	ctx, cancel := context.WithTimeout(ctx, TimeoutMigration)
	defer cancel()
	if err := initServerSchema(ctx, dm.ServerDB()); err != nil {
		return fmt.Errorf("server database schema init failed: %w", err)
	}
	if err := initUsersSchema(ctx, dm.UsersDB()); err != nil {
		return fmt.Errorf("users database schema init failed: %w", err)
	}
	serverDB := dm.ServerDB()
	if serverDB != nil && serverDB.mirror != nil && !serverDB.IsDegraded() {
		if err := serverDB.mirror.fullSync(ctx, serverDB.remoteDB); err != nil {
			return fmt.Errorf("initial SQLite mirror sync failed: %w", err)
		}
	}
	return nil
}

func migrateRateLimitSchema(ctx context.Context, db *DB) error {
	table := ServerTableName(db, "rate_limits")
	reader := db.Read(ctx)
	if reader == nil {
		return fmt.Errorf("rate-limit schema reader is unavailable")
	}
	rows, err := reader.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return fmt.Errorf("inspect %s columns: %w", table, err)
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var index, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&index, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read %s columns: %w", table, err)
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("read %s columns: %w", table, err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close %s column rows: %w", table, err)
	}
	for _, column := range []struct {
		name       string
		definition string
	}{
		{"key", "TEXT"},
		{"prev_count", "INTEGER NOT NULL DEFAULT 0"},
		{"updated_at", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if columns[column.name] {
			continue
		}
		statement := "ALTER TABLE " + table + " ADD COLUMN " + column.name + " " + column.definition
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, statement); err != nil {
			if isColumnExistsError(err) {
				continue
			}
			return fmt.Errorf("add %s.%s: %w", table, column.name, err)
		}
	}
	return nil
}

func applyServerTableNames(statement string, db *DB) string {
	const marker = "{prefix}"
	var result strings.Builder
	for {
		markerIndex := strings.Index(statement, marker)
		if markerIndex < 0 {
			result.WriteString(statement)
			return result.String()
		}
		result.WriteString(statement[:markerIndex])
		remainder := statement[markerIndex+len(marker):]
		nameEnd := 0
		for nameEnd < len(remainder) {
			character := remainder[nameEnd]
			if character != '_' && (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') {
				break
			}
			nameEnd++
		}
		if nameEnd == 0 {
			result.WriteString(marker)
			statement = remainder
			continue
		}
		result.WriteString(ServerTableName(db, remainder[:nameEnd]))
		statement = remainder[nameEnd:]
	}
}

// initServerSchema creates all tables for server.db.
// Server tables use the canonical remote prefix for every remote driver.
func initServerSchema(ctx context.Context, db *DB) error {
	var indexes []string

	applyPrefix := func(statement string) string { return applyServerTableNames(statement, db) }

	statements := []string{
		`CREATE TABLE IF NOT EXISTS {prefix}owners (
			id TEXT PRIMARY KEY,
			created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
			last_seen_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now'))
		)`,
		// Scheduler task definitions — must match scheduler.go schema exactly
		`CREATE TABLE IF NOT EXISTS {prefix}scheduler_tasks (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			schedule TEXT,
			last_run DATETIME,
			last_status TEXT,
			last_error TEXT,
			next_run DATETIME,
			run_count INTEGER DEFAULT 0,
			fail_count INTEGER DEFAULT 0,
			enabled INTEGER DEFAULT 1,
			retry_count INTEGER DEFAULT 0,
			next_retry DATETIME,
			locked_by TEXT,
			locked_at DATETIME
		)`,
		// Scheduler execution history
		`CREATE TABLE IF NOT EXISTS {prefix}scheduler_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id TEXT NOT NULL,
			started_at INTEGER NOT NULL,
			finished_at INTEGER,
			status TEXT NOT NULL,
			error TEXT,
			duration_ms INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS {prefix}update_check_state (
			id TEXT PRIMARY KEY CHECK (id = 'server'),
			branch TEXT NOT NULL,
			current_version TEXT NOT NULL,
			latest_version TEXT NOT NULL,
			available INTEGER NOT NULL CHECK (available IN (0, 1)),
			checked_at INTEGER NOT NULL
		)`,
		// Audit log
		`CREATE TABLE IF NOT EXISTS {prefix}audit_log (
			id TEXT PRIMARY KEY,
			timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
			actor_type TEXT NOT NULL,
			actor_id TEXT,
			action TEXT NOT NULL,
			resource_type TEXT,
			resource_id TEXT,
			details TEXT,
			ip_address TEXT,
			user_agent TEXT,
			severity TEXT DEFAULT 'info',
			category TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_audit_log_timestamp ON {prefix}audit_log(timestamp)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_audit_log_actor ON {prefix}audit_log(actor_type, actor_id)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_audit_log_action ON {prefix}audit_log(action)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_audit_log_resource ON {prefix}audit_log(resource_type, resource_id)`,
		// Weighted sliding-window rate-limit counters; legacy columns are retained additively.
		`CREATE TABLE IF NOT EXISTS {prefix}rate_limits (
			key TEXT PRIMARY KEY,
			count INTEGER NOT NULL DEFAULT 1,
			prev_count INTEGER NOT NULL DEFAULT 0,
			window_start INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
			updated_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now'))
		)`,
		`CREATE TABLE IF NOT EXISTS {prefix}captcha_challenges (
			id VARCHAR(32) PRIMARY KEY,
			answer_hash VARCHAR(64) NOT NULL,
			expires_at TIMESTAMP NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_captcha_challenges_expires ON {prefix}captcha_challenges(expires_at)`,
		// Backup metadata
		`CREATE TABLE IF NOT EXISTS {prefix}backups (
			id TEXT PRIMARY KEY,
			path TEXT NOT NULL,
			size INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			type TEXT NOT NULL,
			verified INTEGER NOT NULL DEFAULT 0
		)`,
		// Owner and linked tokens. Existing installations are upgraded below
		// without deleting legacy token IDs or credential data.
		`CREATE TABLE IF NOT EXISTS {prefix}api_tokens (
			id TEXT PRIMARY KEY,
			owner_id TEXT NOT NULL REFERENCES {prefix}owners(id) ON DELETE CASCADE,
			kind TEXT NOT NULL CHECK (kind IN ('primary', 'linked')),
			name TEXT,
			scope TEXT NOT NULL DEFAULT 'read-write' CHECK (scope IN ('read', 'read-write', 'global')),
			token_hash TEXT NOT NULL UNIQUE,
			token_prefix TEXT NOT NULL,
			token_last4 TEXT NOT NULL,
			token_enc TEXT NOT NULL,
			created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
			rotated_at INTEGER,
			expires_at INTEGER,
			last_used_at INTEGER,
			revoked_at INTEGER,
			revoked_reason TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_api_tokens_hash ON {prefix}api_tokens(token_hash)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_api_tokens_prefix ON {prefix}api_tokens(token_prefix)`,
		// Search statistics
		`CREATE TABLE IF NOT EXISTS {prefix}search_stats (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			date DATE NOT NULL,
			hour INTEGER NOT NULL,
			query_count INTEGER DEFAULT 0,
			result_count INTEGER DEFAULT 0,
			avg_response_time REAL DEFAULT 0,
			engines_used TEXT,
			categories TEXT,
			UNIQUE(date, hour)
		)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_search_stats_date ON {prefix}search_stats(date)`,
		// Engine statistics
		`CREATE TABLE IF NOT EXISTS {prefix}engine_stats (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			date DATE NOT NULL,
			engine TEXT NOT NULL,
			query_count INTEGER DEFAULT 0,
			result_count INTEGER DEFAULT 0,
			error_count INTEGER DEFAULT 0,
			avg_response_time REAL DEFAULT 0,
			UNIQUE(date, engine)
		)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_engine_stats_date ON {prefix}engine_stats(date)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_engine_stats_engine ON {prefix}engine_stats(engine)`,
		// Temporary IP blocks persist across restarts; permanent blocks remain config-only.
		`CREATE TABLE IF NOT EXISTS {prefix}ip_blocks (
			ip TEXT PRIMARY KEY,
			cidr TEXT,
			type TEXT NOT NULL,
			reason TEXT NOT NULL,
			blocked_at DATETIME NOT NULL,
			expires_at DATETIME,
			offense_count INTEGER NOT NULL DEFAULT 0,
			auto_blocked INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_ip_blocks_expires ON {prefix}ip_blocks(expires_at)`,
		// Custom bangs
		`CREATE TABLE IF NOT EXISTS {prefix}custom_bangs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			shortcut TEXT UNIQUE NOT NULL,
			name TEXT NOT NULL,
			url TEXT NOT NULL,
			category TEXT DEFAULT 'custom',
			description TEXT,
			active INTEGER DEFAULT 1,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_custom_bangs_shortcut ON {prefix}custom_bangs(shortcut)`,
		// Search alerts
		`CREATE TABLE IF NOT EXISTS {prefix}search_alerts (
			id TEXT PRIMARY KEY,
			owner_id TEXT REFERENCES {prefix}owners(id),
			email TEXT NOT NULL,
			query TEXT NOT NULL,
			category TEXT NOT NULL,
			safe_search INTEGER NOT NULL DEFAULT 1,
			frequency TEXT NOT NULL,
			deliver_email INTEGER NOT NULL DEFAULT 0,
			deliver_rss INTEGER NOT NULL DEFAULT 1,
			deliver_webhook INTEGER NOT NULL DEFAULT 0,
			webhook_url TEXT,
			webhook_secret_encrypted TEXT,
			email_verified INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'pending',
			verify_token_hash TEXT,
			verify_token_expires DATETIME,
			manage_token_hash TEXT NOT NULL,
			rss_token_hash TEXT NOT NULL,
			base_url TEXT,
			last_checked_at DATETIME,
			last_sent_at DATETIME,
			last_error TEXT,
			created_from_ip TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			verified_at DATETIME,
			paused_at DATETIME,
			language TEXT NOT NULL DEFAULT 'en',
			region TEXT NOT NULL DEFAULT '',
			engines_json TEXT NOT NULL DEFAULT '[]',
			manage_token_encrypted TEXT NOT NULL DEFAULT '',
			rss_token_encrypted TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS {prefix}idx_search_alerts_manage_token ON {prefix}search_alerts(manage_token_hash)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS {prefix}idx_search_alerts_rss_token ON {prefix}search_alerts(rss_token_hash)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_search_alerts_verify_token ON {prefix}search_alerts(verify_token_hash)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_search_alerts_status_frequency ON {prefix}search_alerts(status, frequency)`,
		// Search alert results
		`CREATE TABLE IF NOT EXISTS {prefix}search_alert_results (
			id TEXT PRIMARY KEY,
			alert_id TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			title TEXT NOT NULL,
			url TEXT NOT NULL,
			content TEXT,
			engine TEXT,
			published_at DATETIME,
			first_seen_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			notified_email_at DATETIME,
			notified_webhook_at DATETIME,
			FOREIGN KEY (alert_id) REFERENCES {prefix}search_alerts(id) ON DELETE CASCADE,
			UNIQUE(alert_id, fingerprint)
		)`,
		`CREATE INDEX IF NOT EXISTS {prefix}idx_search_alert_results_alert ON {prefix}search_alert_results(alert_id, first_seen_at)`,
		// Local QR short links store only AES-GCM encrypted destinations.
		`CREATE TABLE IF NOT EXISTS {prefix}qr_shortlinks (
			code TEXT PRIMARY KEY,
			target_encrypted TEXT NOT NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		// Security reports — coordinated disclosure pipeline per AI.md PART 11.
		// Report bodies and researcher contact details are encrypted separately.
		`CREATE TABLE IF NOT EXISTS {prefix}security_reports (
			tracking_id TEXT PRIMARY KEY,
			id_window BIGINT NOT NULL,
			severity VARCHAR(16) NOT NULL,
			component VARCHAR(255) NOT NULL,
			status VARCHAR(16) NOT NULL DEFAULT 'received',
			body_enc BLOB NOT NULL,
			body_alg VARCHAR(16) NOT NULL,
			contact_enc BLOB,
			researcher_language VARCHAR(255) NOT NULL DEFAULT 'en',
			credit_pref VARCHAR(8) NOT NULL DEFAULT 'no',
			credit_name TEXT,
			researcher_comment TEXT NOT NULL DEFAULT '',
			disclosure_date DATE,
			cve_requested BOOLEAN NOT NULL DEFAULT FALSE,
			token_hash VARCHAR(64) NOT NULL,
			token_last_used DATE,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			closed_at DATETIME
		)`,
		`CREATE TABLE IF NOT EXISTS {prefix}security_thanks (
			tracking_id VARCHAR(32) PRIMARY KEY,
			credit VARCHAR(120) NOT NULL,
			severity VARCHAR(16) NOT NULL,
			disclosed_on DATE NOT NULL
		)`,
		// PGP keypair metadata — the keys themselves live on disk, never in the DB.
		`CREATE TABLE IF NOT EXISTS {prefix}pgp_keypair (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			fingerprint TEXT NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			expires_at DATETIME,
			last_rotated_at DATETIME,
			keyservers_published TEXT,
			revoked INTEGER NOT NULL DEFAULT 0
		)`,
		// Project-level secrets and rotation rows per AI.md PART 10 and PART 11.
		`CREATE TABLE IF NOT EXISTS {prefix}app_secrets (
			name TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS {prefix}token_view_nonces (
			nonce TEXT PRIMARY KEY,
			expires_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS {prefix}server_request_stats_hourly (
			hour INTEGER PRIMARY KEY,
			request_count INTEGER NOT NULL DEFAULT 0
		)`,
	}
	for _, stmt := range statements {
		sql := applyPrefix(stmt)
		upperSQL := strings.ToUpper(strings.TrimSpace(sql))
		if strings.HasPrefix(upperSQL, "CREATE INDEX") || strings.HasPrefix(upperSQL, "CREATE UNIQUE INDEX") {
			indexes = append(indexes, sql)
			continue
		}
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, sql); err != nil {
			return fmt.Errorf("schema statement failed: %w\nSQL: %s", err, sql)
		}
	}
	if err := ensureServerSchemaColumns(ctx, db); err != nil {
		return fmt.Errorf("prepare server schema columns: %w", err)
	}
	if err := migrateLegacyBlockedIPs(ctx, db); err != nil {
		return fmt.Errorf("migrate legacy IP blocks: %w", err)
	}
	if err := migrateRateLimitSchema(ctx, db); err != nil {
		return fmt.Errorf("migrate rate-limit schema: %w", err)
	}
	indexes = append(indexes, "CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_rate_limits_window")+" ON "+ServerTableName(db, "rate_limits")+"(window_start)")
	if err := migrateAppSecrets(ctx, db, ServerTableName(db, "app_secrets")); err != nil {
		return fmt.Errorf("migrate app secrets: %w", err)
	}
	if err := renameColumnIfNeeded(ctx, db, ServerTableName(db, "scheduler_tasks"), "task_id", "id"); err != nil {
		return fmt.Errorf("rename scheduler task identifier: %w", err)
	}
	if err := renameColumnIfNeeded(ctx, db, ServerTableName(db, "scheduler_tasks"), "task_name", "name"); err != nil {
		return fmt.Errorf("rename scheduler task name: %w", err)
	}
	historyTable := ServerTableName(db, "scheduler_history")
	if err := renameColumnIfNeeded(ctx, db, historyTable, "ran_at", "started_at"); err != nil {
		return fmt.Errorf("rename scheduler history start time: %w", err)
	}
	for _, column := range []struct{ name, definition string }{
		{"finished_at", "INTEGER"},
		{"status", "TEXT"},
		{"error", "TEXT"},
		{"duration_ms", "INTEGER"},
	} {
		if err := ensureColumn(ctx, db, historyTable, column.name, column.definition); err != nil {
			return fmt.Errorf("add scheduler history column %s: %w", column.name, err)
		}
	}
	historyColumns, err := tableColumns(ctx, db, historyTable)
	if err != nil {
		return fmt.Errorf("inspect scheduler history columns: %w", err)
	}
	if historyColumns["success"] != "" {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+historyTable+` SET status = CASE WHEN success = 1 THEN 'success' ELSE 'failed' END WHERE status IS NULL OR status = ''`); err != nil {
			return fmt.Errorf("backfill scheduler history statuses: %w", err)
		}
	} else if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+historyTable+` SET status = CASE WHEN finished_at IS NULL THEN 'running' ELSE 'failed' END WHERE status IS NULL OR status = ''`); err != nil {
		return fmt.Errorf("initialize scheduler history statuses: %w", err)
	}
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+historyTable+` SET duration_ms = CAST(ROUND((julianday(finished_at) - julianday(started_at)) * 86400000) AS INTEGER) WHERE duration_ms IS NULL AND finished_at IS NOT NULL AND started_at IS NOT NULL`); err != nil {
		return fmt.Errorf("backfill scheduler history durations: %w", err)
	}
	indexes = append(indexes,
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_scheduler_history_task")+" ON "+historyTable+"(task_id)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_scheduler_history_started")+" ON "+historyTable+"(started_at)",
	)
	if err := ensureColumn(ctx, db, ServerTableName(db, "search_alerts"), "owner_id", "TEXT REFERENCES "+ServerTableName(db, "owners")+"(id)"); err != nil {
		return fmt.Errorf("add search alert owner column: %w", err)
	}
	if err := ensureSecurityReportColumns(ctx, db); err != nil {
		return err
	}
	indexes = append(indexes,
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_security_reports_status")+" ON "+ServerTableName(db, "security_reports")+"(status, created_at)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_security_reports_token")+" ON "+ServerTableName(db, "security_reports")+"(token_hash)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_search_alerts_owner")+" ON "+ServerTableName(db, "search_alerts")+"(owner_id)",
	)
	apiTokens := ServerTableName(db, "api_tokens")
	if err := migrateOwnerTokenPublicIDs(ctx, db, apiTokens); err != nil {
		return fmt.Errorf("migrate owner token public identifiers: %w", err)
	}
	ownerTokenColumns := []struct {
		name string
		ddl  string
	}{
		{"owner_id", "TEXT REFERENCES " + ServerTableName(db, "owners") + "(id)"},
		{"kind", "TEXT NOT NULL DEFAULT 'primary' CHECK (kind IN ('primary', 'linked'))"},
		{"name", "TEXT NOT NULL DEFAULT ''"},
		{"scope", "TEXT NOT NULL DEFAULT 'read-write' CHECK (scope IN ('read', 'read-write', 'global'))"},
		{"token_last4", "TEXT NOT NULL DEFAULT ''"},
		{"token_enc", "TEXT NOT NULL DEFAULT ''"},
		{"rotated_at", "INTEGER"},
		{"last_used_at", "INTEGER"},
		{"revoked_at", "INTEGER"},
		{"revoked_reason", "TEXT"},
	}
	for _, column := range ownerTokenColumns {
		if err := ensureColumn(ctx, db, apiTokens, column.name, column.ddl); err != nil {
			return fmt.Errorf("add owner token column %s: %w", column.name, err)
		}
	}
	if db.driver == "mysql" {
		mysqlTokenColumns := []struct {
			name string
			ddl  string
		}{
			{"active_primary_owner_id", "VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'primary' AND revoked_at IS NULL AND owner_id IS NOT NULL THEN owner_id ELSE NULL END) STORED"},
			{"active_linked_owner_id", "VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'linked' AND revoked_at IS NULL THEN owner_id ELSE NULL END) STORED"},
			{"active_linked_name", "VARCHAR(400) GENERATED ALWAYS AS (CASE WHEN kind = 'linked' AND revoked_at IS NULL THEN name ELSE NULL END) STORED"},
		}
		for _, column := range mysqlTokenColumns {
			if err := ensureColumn(ctx, db, apiTokens, column.name, column.ddl); err != nil {
				return fmt.Errorf("add MySQL owner token index column %s: %w", column.name, err)
			}
		}
	}
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+apiTokens+` SET scope = 'global' WHERE kind = 'primary' AND scope <> 'global'`); err != nil {
		return fmt.Errorf("promote primary owner token scopes: %w", err)
	}
	if active, err := hasColumn(ctx, db, apiTokens, "active"); err != nil {
		return fmt.Errorf("inspect legacy owner token activity: %w", err)
	} else if active {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+apiTokens+` SET revoked_at = COALESCE(revoked_at, strftime('%s', 'now')), revoked_reason = COALESCE(revoked_reason, 'legacy_inactive') WHERE active = 0`); err != nil {
			return fmt.Errorf("preserve legacy inactive owner token state: %w", err)
		}
	}
	indexes = append(indexes,
		`CREATE INDEX IF NOT EXISTS `+ServerTableName(db, "idx_api_tokens_owner")+` ON `+apiTokens+`(owner_id)`,
		`CREATE INDEX IF NOT EXISTS `+ServerTableName(db, "idx_api_tokens_active")+` ON `+apiTokens+`(revoked_at) WHERE revoked_at IS NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS `+ServerTableName(db, "idx_api_tokens_primary_owner")+` ON `+apiTokens+`(owner_id) WHERE kind = 'primary' AND revoked_at IS NULL AND owner_id IS NOT NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS `+ServerTableName(db, "idx_api_tokens_linked_name")+` ON `+apiTokens+`(owner_id, name) WHERE kind = 'linked' AND revoked_at IS NULL`,
	)
	tokenIDColumn, err := OwnerTokenPublicIDColumn(ctx, db)
	if err != nil {
		return fmt.Errorf("inspect owner token public identifier: %w", err)
	}
	indexes = append(indexes, `CREATE UNIQUE INDEX IF NOT EXISTS `+ServerTableName(db, "api_tokens_public_id")+` ON `+apiTokens+`(`+tokenIDColumn+`)`)
	for _, stmt := range indexes {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, stmt); err != nil {
			if isIndexExistsError(err) {
				continue
			}
			return fmt.Errorf("schema index failed: %w\nSQL: %s", err, stmt)
		}
	}
	return nil
}

func ensureServerSchemaColumns(ctx context.Context, db *DB) error {
	rateLimits := ServerTableName(db, "rate_limits")
	for _, column := range []struct{ name, definition string }{
		{"key", "TEXT"},
		{"prev_count", "INTEGER NOT NULL DEFAULT 0"},
		{"updated_at", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := ensureColumn(ctx, db, rateLimits, column.name, column.definition); err != nil {
			return fmt.Errorf("add %s.%s: %w", rateLimits, column.name, err)
		}
	}

	appSecrets := ServerTableName(db, "app_secrets")
	if err := ensureColumn(ctx, db, appSecrets, "updated_at", "TEXT"); err != nil {
		return fmt.Errorf("add %s.updated_at: %w", appSecrets, err)
	}

	tasks := ServerTableName(db, "scheduler_tasks")
	for _, rename := range [][2]string{{"task_id", "id"}, {"task_name", "name"}} {
		if err := renameColumnIfNeeded(ctx, db, tasks, rename[0], rename[1]); err != nil {
			return fmt.Errorf("rename scheduler task column %s: %w", rename[0], err)
		}
	}
	history := ServerTableName(db, "scheduler_history")
	if err := renameColumnIfNeeded(ctx, db, history, "ran_at", "started_at"); err != nil {
		return fmt.Errorf("rename scheduler history start time: %w", err)
	}
	for _, column := range []struct{ name, definition string }{
		{"finished_at", "INTEGER"},
		{"status", "TEXT"},
		{"error", "TEXT"},
		{"duration_ms", "INTEGER"},
	} {
		if err := ensureColumn(ctx, db, history, column.name, column.definition); err != nil {
			return fmt.Errorf("add %s.%s: %w", history, column.name, err)
		}
	}

	alerts := ServerTableName(db, "search_alerts")
	if err := ensureColumn(ctx, db, alerts, "owner_id", "TEXT REFERENCES "+ServerTableName(db, "owners")+"(id)"); err != nil {
		return fmt.Errorf("add %s.owner_id: %w", alerts, err)
	}

	reports := ServerTableName(db, "security_reports")
	reportColumns, err := tableColumns(ctx, db, reports)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", reports, err)
	}
	if reportColumns["created_at"] == "" {
		var rowCount int64
		if err := db.QueryRowWithTimeout(ctx, TimeoutMigration, "SELECT COUNT(*) FROM "+reports).Scan(&rowCount); err != nil {
			return fmt.Errorf("count legacy rows without %s.created_at: %w", reports, err)
		}
		if rowCount != 0 {
			return fmt.Errorf("cannot add %s.created_at while %d legacy rows lack a timestamp", reports, rowCount)
		}
		if err := ensureColumn(ctx, db, reports, "created_at", "TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP"); err != nil {
			return fmt.Errorf("add %s.created_at: %w", reports, err)
		}
	}
	if err := ensureColumn(ctx, db, reports, "id_window", "BIGINT"); err != nil {
		return fmt.Errorf("add %s.id_window: %w", reports, err)
	}
	for _, column := range []struct{ name, definition string }{
		{"severity", "VARCHAR(16) NOT NULL DEFAULT 'informational'"},
		{"component", "VARCHAR(255) NOT NULL DEFAULT ''"},
		{"status", "VARCHAR(16) NOT NULL DEFAULT 'received'"},
		{"body_enc", "BLOB"},
		{"body_alg", "VARCHAR(16) NOT NULL DEFAULT 'aes-256-gcm'"},
		{"contact_enc", "BLOB"},
		{"researcher_language", "VARCHAR(255) NOT NULL DEFAULT 'en'"},
		{"credit_pref", "VARCHAR(8) NOT NULL DEFAULT 'no'"},
		{"credit_name", "VARCHAR(120)"},
		{"researcher_comment", "TEXT NOT NULL DEFAULT ''"},
		{"disclosure_date", "DATE"},
		{"cve_requested", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"token_hash", "VARCHAR(64) NOT NULL DEFAULT ''"},
		{"token_last_used", "DATE"},
		{"updated_at", "TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP"},
		{"closed_at", "TIMESTAMP"},
	} {
		definition := column.definition
		if normalizeDriver(db.driver) == "sqlite" && strings.Contains(definition, "DEFAULT CURRENT_TIMESTAMP") {
			definition = strings.TrimSuffix(strings.TrimSuffix(definition, " NOT NULL DEFAULT CURRENT_TIMESTAMP"), " DEFAULT CURRENT_TIMESTAMP")
		}
		if err := ensureColumn(ctx, db, reports, column.name, definition); err != nil {
			return fmt.Errorf("add %s.%s: %w", reports, column.name, err)
		}
	}

	tokens := ServerTableName(db, "api_tokens")
	for _, column := range []struct{ name, definition string }{
		{"owner_id", "TEXT REFERENCES " + ServerTableName(db, "owners") + "(id)"},
		{"kind", "TEXT NOT NULL DEFAULT 'primary' CHECK (kind IN ('primary', 'linked'))"},
		{"name", "TEXT NOT NULL DEFAULT ''"},
		{"scope", "TEXT NOT NULL DEFAULT 'read-write' CHECK (scope IN ('read', 'read-write', 'global'))"},
		{"token_last4", "TEXT NOT NULL DEFAULT ''"},
		{"token_enc", "TEXT NOT NULL DEFAULT ''"},
		{"rotated_at", "INTEGER"},
		{"last_used_at", "INTEGER"},
		{"revoked_at", "INTEGER"},
		{"revoked_reason", "TEXT"},
	} {
		if err := ensureColumn(ctx, db, tokens, column.name, column.definition); err != nil {
			return fmt.Errorf("add %s.%s: %w", tokens, column.name, err)
		}
	}
	return nil
}

func migrateLegacyBlockedIPs(ctx context.Context, db *DB) error {
	legacyTable := ServerTableName(db, "blocked_ips")
	columns, err := tableColumns(ctx, db, legacyTable)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", legacyTable, err)
	}
	if columns["ip_address"] == "" || columns["expires_at"] == "" {
		return nil
	}
	reason := "''"
	if columns["reason"] != "" {
		reason = "COALESCE(reason, '')"
	}
	blockedAt := "CURRENT_TIMESTAMP"
	if columns["created_at"] != "" {
		blockedAt = "COALESCE(created_at, CURRENT_TIMESTAMP)"
	}
	query := `INSERT INTO ` + ServerTableName(db, "ip_blocks") + `
		(ip, type, reason, blocked_at, expires_at, offense_count, auto_blocked)
		SELECT ip_address, 'temporary', ` + reason + `, ` + blockedAt + `, expires_at, 0, 1
		FROM ` + legacyTable + ` WHERE expires_at IS NOT NULL AND expires_at > CURRENT_TIMESTAMP
		ON CONFLICT(ip) DO NOTHING`
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, query); err != nil {
		return fmt.Errorf("copy active temporary rows from %s: %w", legacyTable, err)
	}
	return nil
}

// migrateAppSecrets upgrades the legacy inline rotation columns additively.
// Legacy columns remain in place, while their values move to canonical rows.
func migrateAppSecrets(ctx context.Context, db *DB, table string) error {
	if err := ensureColumn(ctx, db, table, "updated_at", "TEXT"); err != nil {
		return err
	}
	columns, err := tableColumns(ctx, db, table)
	if err != nil {
		return err
	}
	updatedFrom := []string{"NULLIF(updated_at, '')"}
	if columns["rotated_at"] != "" {
		updatedFrom = append(updatedFrom, "strftime('%Y-%m-%dT%H:%M:%fZ', rotated_at)")
	}
	if columns["created_at"] != "" {
		updatedFrom = append(updatedFrom, "strftime('%Y-%m-%dT%H:%M:%fZ', created_at)")
	}
	updatedFrom = append(updatedFrom, "strftime('%Y-%m-%dT%H:%M:%fZ', 'now')")
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` SET updated_at = COALESCE(`+strings.Join(updatedFrom, ", ")+`) WHERE updated_at IS NULL OR updated_at = ''`); err != nil {
		return fmt.Errorf("backfill updated_at: %w", err)
	}
	if columns["previous_value"] != "" {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO `+table+` (name, value, updated_at) SELECT name || '_previous', previous_value, updated_at FROM `+table+` WHERE previous_value IS NOT NULL AND previous_value <> '' ON CONFLICT(name) DO NOTHING`); err != nil {
			return fmt.Errorf("migrate previous secret values: %w", err)
		}
	}
	if columns["previous_expires_at"] != "" {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO `+table+` (name, value, updated_at) SELECT name || '_previous_until', COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', previous_expires_at), CAST(previous_expires_at AS TEXT)), updated_at FROM `+table+` WHERE previous_expires_at IS NOT NULL AND CAST(previous_expires_at AS TEXT) <> '' ON CONFLICT(name) DO NOTHING`); err != nil {
			return fmt.Errorf("migrate previous secret expiries: %w", err)
		}
	}
	if columns["previous_value"] != "" {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` AS legacy SET previous_value = NULL WHERE previous_value IS NOT NULL AND EXISTS (SELECT 1 FROM `+table+` AS migrated WHERE migrated.name = legacy.name || '_previous')`); err != nil {
			return fmt.Errorf("clear migrated previous secret values: %w", err)
		}
	}
	if columns["previous_expires_at"] != "" {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` AS legacy SET previous_expires_at = NULL WHERE previous_expires_at IS NOT NULL AND EXISTS (SELECT 1 FROM `+table+` AS migrated WHERE migrated.name = legacy.name || '_previous_until')`); err != nil {
			return fmt.Errorf("clear migrated previous secret expiries: %w", err)
		}
	}
	return nil
}

// renameColumnIfNeeded upgrades a known legacy column in place and keeps every
// stored value. Column and table names are internal schema constants.
func renameColumnIfNeeded(ctx context.Context, db *DB, table, oldName, newName string) error {
	columns, err := tableColumns(ctx, db, table)
	if err != nil {
		return err
	}
	_, hasOld := columns[oldName]
	_, hasNew := columns[newName]
	if hasOld && hasNew {
		return fmt.Errorf("%s contains both legacy %s and canonical %s columns", table, oldName, newName)
	}
	if !hasOld {
		return nil
	}
	statement := "ALTER TABLE " + table + " RENAME COLUMN " + oldName + " TO " + newName
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, statement); err != nil {
		return fmt.Errorf("table %s statement %q failed: %w", table, statement, err)
	}
	return nil
}

// migrateOwnerTokenPublicIDs keeps legacy integer primary keys in place and
// adds opaque public identifiers without changing their stored key type.
func migrateOwnerTokenPublicIDs(ctx context.Context, db *DB, table string) error {
	columns, err := tableColumns(ctx, db, table)
	if err != nil {
		return err
	}
	idType, hasID := columns["id"]
	if !hasID {
		return fmt.Errorf("%s has no id column", table)
	}
	legacyIntegerID := strings.Contains(strings.ToUpper(idType), "INT")
	_, hasPublicID := columns["public_id"]
	if legacyIntegerID && !hasPublicID {
		if err := ensureColumn(ctx, db, table, "public_id", "TEXT"); err != nil {
			return fmt.Errorf("add %s.public_id: %w", table, err)
		}
		columns["public_id"] = "TEXT"
		hasPublicID = true
	}
	if err := ensureColumn(ctx, db, table, "token_last4", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if !hasPublicID {
		return nil
	}
	rows, err := db.QueryWithTimeout(ctx, TimeoutMigration, `SELECT id FROM `+table+` WHERE public_id IS NULL OR public_id = '' ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read token rows needing UUID IDs: %w", err)
	}
	var legacyIDs []interface{}
	for rows.Next() {
		var legacyID interface{}
		if err := rows.Scan(&legacyID); err != nil {
			return errors.Join(err, rows.Close())
		}
		legacyIDs = append(legacyIDs, legacyID)
	}
	if err := rows.Err(); err != nil {
		return errors.Join(err, rows.Close())
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, legacyID := range legacyIDs {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generate UUIDv7 token identifier: %w", err)
		}
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` SET public_id = ? WHERE id = ? AND (public_id IS NULL OR public_id = '')`, id.String(), legacyID); err != nil {
			return fmt.Errorf("backfill UUIDv7 token identifier: %w", err)
		}
	}
	return nil
}

// OwnerTokenPublicIDColumn returns the field used in public owner-token
// identifiers. Legacy integer-key schemas use public_id; fresh schemas use id.
func OwnerTokenPublicIDColumn(ctx context.Context, db *DB) (string, error) {
	if db == nil {
		return "", errors.New("owner token database is unavailable")
	}
	columns, err := tableColumns(ctx, db, ServerTableName(db, "api_tokens"))
	if err != nil {
		return "", err
	}
	if _, ok := columns["public_id"]; ok {
		return "public_id", nil
	}
	if _, ok := columns["id"]; !ok {
		return "", errors.New("owner token table has no id column")
	}
	return "id", nil
}

func tableColumns(ctx context.Context, db *DB, table string) (map[string]string, error) {
	rows, err := db.QueryWithTimeout(ctx, TimeoutMigration, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return nil, err
	}
	columns := make(map[string]string)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue interface{}
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		columns[name] = columnType
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Join(err, rows.Close())
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return columns, nil
}

func ensureSecurityReportColumns(ctx context.Context, db *DB) error {
	table := ServerTableName(db, "security_reports")
	if err := migrateSecurityReportIDWindow(ctx, db, table); err != nil {
		return fmt.Errorf("migrate security report id_window: %w", err)
	}
	columns := []struct{ name, definition string }{
		{"severity", "VARCHAR(16) NOT NULL DEFAULT 'informational'"},
		{"component", "VARCHAR(255) NOT NULL DEFAULT ''"},
		{"status", "VARCHAR(16) NOT NULL DEFAULT 'received'"},
		{"body_enc", "BLOB"},
		{"body_alg", "VARCHAR(16) NOT NULL DEFAULT 'aes-256-gcm'"},
		{"contact_enc", "BLOB"},
		{"researcher_language", "VARCHAR(255) NOT NULL DEFAULT 'en'"},
		{"credit_pref", "VARCHAR(8) NOT NULL DEFAULT 'no'"},
		{"credit_name", "VARCHAR(120)"},
		{"researcher_comment", "TEXT NOT NULL DEFAULT ''"},
		{"disclosure_date", "DATE"},
		{"cve_requested", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"token_hash", "VARCHAR(64) NOT NULL DEFAULT ''"},
		{"token_last_used", "DATE"},
		{"created_at", "TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP"},
		{"updated_at", "TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP"},
		{"closed_at", "TIMESTAMP"},
	}
	for _, column := range columns {
		definition := column.definition
		needsTimestampBackfill := normalizeDriver(db.driver) == "sqlite" && strings.Contains(definition, "DEFAULT CURRENT_TIMESTAMP")
		if needsTimestampBackfill {
			definition = strings.TrimSuffix(strings.TrimSuffix(definition, " NOT NULL DEFAULT CURRENT_TIMESTAMP"), " DEFAULT CURRENT_TIMESTAMP")
		}
		if err := ensureColumn(ctx, db, table, column.name, definition); err != nil {
			return fmt.Errorf("add security report %s column: %w", column.name, err)
		}
		if needsTimestampBackfill {
			if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, "UPDATE "+table+" SET "+column.name+" = CURRENT_TIMESTAMP WHERE "+column.name+" IS NULL"); err != nil {
				return fmt.Errorf("backfill security report %s column: %w", column.name, err)
			}
		}
	}
	legacy := map[string]bool{}
	for _, column := range []string{"security_id_used", "affected_component", "affected_endpoint", "summary", "encrypted_body", "encryption_method", "credit_preference", "report_token_hash", "last_status_access_date", "disclosure_days"} {
		exists, err := hasColumn(ctx, db, table, column)
		if err != nil {
			return fmt.Errorf("inspect legacy security report %s column: %w", column, err)
		}
		legacy[column] = exists
	}
	if legacy["encrypted_body"] {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` SET body_enc = encrypted_body WHERE body_enc IS NULL AND encrypted_body IS NOT NULL`); err != nil {
			return fmt.Errorf("copy legacy security report body: %w", err)
		}
	}
	if legacy["encryption_method"] {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` SET body_alg = encryption_method WHERE encryption_method IS NOT NULL AND (body_enc = encrypted_body OR body_alg = 'aes-256-gcm')`); err != nil {
			return fmt.Errorf("copy legacy security report body algorithm: %w", err)
		}
	}
	if legacy["affected_component"] {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` SET component = affected_component WHERE component = '' AND affected_component IS NOT NULL`); err != nil {
			return fmt.Errorf("copy legacy security report component: %w", err)
		}
	}
	if legacy["report_token_hash"] {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` SET token_hash = report_token_hash WHERE token_hash = '' AND report_token_hash IS NOT NULL`); err != nil {
			return fmt.Errorf("copy legacy security report token hash: %w", err)
		}
	}
	if legacy["last_status_access_date"] {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` SET token_last_used = last_status_access_date WHERE token_last_used IS NULL`); err != nil {
			return fmt.Errorf("copy legacy security report access date: %w", err)
		}
	}
	if legacy["credit_preference"] {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` SET credit_pref = CASE credit_preference WHEN 'real_name' THEN 'name' WHEN 'anonymous' THEN 'anon' ELSE credit_preference END WHERE credit_preference IS NOT NULL`); err != nil {
			return fmt.Errorf("copy legacy security report credit preference: %w", err)
		}
	}
	if legacy["disclosure_days"] {
		if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `UPDATE `+table+` SET disclosure_date = date(created_at, '+' || disclosure_days || ' days') WHERE disclosure_date IS NULL AND disclosure_days > 0`); err != nil {
			return fmt.Errorf("copy legacy security report disclosure date: %w", err)
		}
	}
	return nil
}

func migrateSecurityReportIDWindow(ctx context.Context, db *DB, table string) error {
	columns, err := tableColumns(ctx, db, table)
	if err != nil {
		return err
	}
	if _, hasCreatedAt := columns["created_at"]; !hasCreatedAt {
		var rowCount int64
		if err := db.QueryRowWithTimeout(ctx, TimeoutMigration, "SELECT COUNT(*) FROM "+table).Scan(&rowCount); err != nil {
			return fmt.Errorf("count legacy rows without created_at: %w", err)
		}
		if rowCount != 0 {
			return fmt.Errorf("cannot derive id_window for %d legacy rows without created_at", rowCount)
		}
		if err := ensureColumn(ctx, db, table, "created_at", "TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP"); err != nil {
			return fmt.Errorf("add created_at to empty security report table: %w", err)
		}
		columns["created_at"] = "TIMESTAMP"
	}
	_, hasIDWindow := columns["id_window"]
	return db.WriteWithTimeout(ctx, TimeoutMigration, func(tx Tx) error {
		if !hasIDWindow {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN id_window BIGINT"); err != nil {
				if !isColumnExistsError(err) {
					return fmt.Errorf("add nullable id_window column: %w", err)
				}
			}
		}
		query := "SELECT tracking_id, created_at FROM " + table
		if hasIDWindow {
			query += " WHERE id_window IS NULL OR id_window = 0"
		}
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return fmt.Errorf("read rows to backfill id_window: %w", err)
		}
		type backfillRow struct {
			trackingID string
			createdAt  any
		}
		var pending []backfillRow
		for rows.Next() {
			var row backfillRow
			if err := rows.Scan(&row.trackingID, &row.createdAt); err != nil {
				return errors.Join(fmt.Errorf("read legacy security report timestamp: %w", err), rows.Close())
			}
			pending = append(pending, row)
		}
		if err := rows.Err(); err != nil {
			return errors.Join(fmt.Errorf("iterate security report timestamps: %w", err), rows.Close())
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close security report timestamp rows: %w", err)
		}
		for _, row := range pending {
			createdAt, err := parseSecurityReportCreatedAt(row.createdAt)
			if err != nil {
				return fmt.Errorf("security report %s has unparseable created_at: %w", row.trackingID, err)
			}
			window := createdAt.Unix() / 172800
			if createdAt.Unix() < 0 && createdAt.Unix()%172800 != 0 {
				window--
			}
			if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET id_window = ? WHERE tracking_id = ?", window, row.trackingID); err != nil {
				return fmt.Errorf("backfill security report %s id_window: %w", row.trackingID, err)
			}
		}
		return nil
	})
}

func parseSecurityReportCreatedAt(value any) (time.Time, error) {
	if parsed, ok := value.(time.Time); ok {
		return parsed.UTC(), nil
	}
	var text string
	switch parsed := value.(type) {
	case string:
		text = parsed
	case []byte:
		text = string(parsed)
	default:
		return time.Time{}, fmt.Errorf("unexpected timestamp type %T", value)
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		var parsed time.Time
		var err error
		if strings.Contains(layout, "Z07:00") {
			parsed, err = time.Parse(layout, text)
		} else {
			parsed, err = time.ParseInLocation(layout, text, time.UTC)
		}
		if err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp format")
}

func hasColumn(ctx context.Context, db *DB, table, column string) (bool, error) {
	rows, err := db.QueryWithTimeout(ctx, TimeoutMigration, "PRAGMA table_info("+table+")")
	if err != nil {
		return false, err
	}
	found := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue interface{}
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return false, errors.Join(err, rows.Close())
		}
		if name == column {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, errors.Join(err, rows.Close())
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	return found, nil
}

func ensureColumn(ctx context.Context, db *DB, table, column, definition string) error {
	found, err := hasColumn(ctx, db, table, column)
	if err != nil {
		return err
	}
	if found {
		return nil
	}
	statement := "ALTER TABLE " + table + " ADD COLUMN " + column + " " + definition
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, statement); err != nil {
		if isColumnExistsError(err) {
			return nil
		}
		return fmt.Errorf("table %s statement %q failed: %w", table, statement, err)
	}
	return nil
}

// initUsersSchema creates all tables for user.db.
// This project has no user account system; user.db is provisioned empty
// so the DatabaseManager API remains consistent across projects.
func initUsersSchema(ctx context.Context, db *DB) error {
	_ = db
	return nil
}

// ServerTableName returns the prefixed table name for server database queries.
// Use this helper when building queries to ensure correct prefix is applied.
func ServerTableName(db *DB, table string) string {
	if db != nil && db.driver != "" && db.driver != "sqlite" {
		if db.driver == "sqlserver" && isServerTable(table) {
			return "dbo.srv_" + table
		}
		return "srv_" + table
	}
	return table
}

func isServerTable(table string) bool {
	switch table {
	case "owners", "scheduler_tasks", "scheduler_history", "update_check_state", "audit_log", "rate_limits", "captcha_challenges", "backups", "api_tokens", "search_stats", "engine_stats", "ip_blocks", "custom_bangs", "search_alerts", "search_alert_results", "qr_shortlinks", "security_reports", "security_thanks", "pgp_keypair", "app_secrets", "token_view_nonces", "server_request_stats_hourly", "server_state":
		return true
	default:
		return false
	}
}

// RequestStatsTable returns the prefix-aware server request statistics table.
func (db *DB) RequestStatsTable() string {
	return ServerTableName(db, "server_request_stats_hourly")
}
