package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// InitSchema creates the final database tables idempotently on startup.
// Schema statements use CREATE TABLE IF NOT EXISTS and CREATE INDEX IF NOT
// EXISTS, so the schema is safe to initialize repeatedly.
func InitSchema(ctx context.Context, dm *DatabaseManager) error {
	installedVersion, existing, err := SpecVersionState(ctx, dm)
	if err != nil {
		return fmt.Errorf("inspect database specification state: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, TimeoutDatabaseOperation)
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
	if !existing {
		installedVersion = SpecVersion
	}
	if err := runMigrations(ctx, dm, installedVersion, migrationSteps); err != nil {
		return fmt.Errorf("run specification migration steps: %w", err)
	}
	if !existing {
		if err := RecordSpecVersion(ctx, dm); err != nil {
			return fmt.Errorf("record specification version: %w", err)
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
		`CREATE TABLE IF NOT EXISTS {prefix}server_state (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS {prefix}owners (
			id TEXT PRIMARY KEY,
			created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
			last_seen_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now'))
		)`,
		// Scheduler task definitions — must match scheduler.go schema exactly
		`CREATE TABLE IF NOT EXISTS {prefix}scheduler_tasks (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			schedule TEXT NOT NULL,
			last_run INTEGER,
			next_run INTEGER,
			last_status TEXT,
			last_error TEXT,
			run_count INTEGER NOT NULL DEFAULT 0,
			fail_count INTEGER NOT NULL DEFAULT 0,
			locked_by TEXT,
			locked_at INTEGER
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
		// Weighted sliding-window rate-limit counters.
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
		// Owner and linked tokens use UUIDv7 public identifiers as primary keys.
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
	if db.driver == "mysql" {
		for index, statement := range statements {
			if strings.Contains(statement, "CREATE TABLE IF NOT EXISTS {prefix}api_tokens (") {
				statements[index] = strings.Replace(statement,
					"revoked_reason TEXT\n\t\t)",
					"revoked_reason TEXT,\n\t\t\tactive_primary_owner_id VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'primary' AND revoked_at IS NULL AND owner_id IS NOT NULL THEN owner_id ELSE NULL END) STORED,\n\t\t\tactive_linked_owner_id VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'linked' AND revoked_at IS NULL THEN owner_id ELSE NULL END) STORED,\n\t\t\tactive_linked_name VARCHAR(400) GENERATED ALWAYS AS (CASE WHEN kind = 'linked' AND revoked_at IS NULL THEN name ELSE NULL END) STORED\n\t\t)",
					1)
				break
			}
		}
	}
	indexes = append(indexes,
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_rate_limits_window")+" ON "+ServerTableName(db, "rate_limits")+"(window_start)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_scheduler_history_task")+" ON "+ServerTableName(db, "scheduler_history")+"(task_id)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_scheduler_history_started")+" ON "+ServerTableName(db, "scheduler_history")+"(started_at)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_security_reports_status")+" ON "+ServerTableName(db, "security_reports")+"(status, created_at)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_security_reports_token")+" ON "+ServerTableName(db, "security_reports")+"(token_hash)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_search_alerts_owner")+" ON "+ServerTableName(db, "search_alerts")+"(owner_id)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_api_tokens_owner")+" ON "+ServerTableName(db, "api_tokens")+"(owner_id)",
		"CREATE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_api_tokens_active")+" ON "+ServerTableName(db, "api_tokens")+"(revoked_at) WHERE revoked_at IS NULL",
		"CREATE UNIQUE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_api_tokens_primary_owner")+" ON "+ServerTableName(db, "api_tokens")+"(owner_id) WHERE kind = 'primary' AND revoked_at IS NULL AND owner_id IS NOT NULL",
		"CREATE UNIQUE INDEX IF NOT EXISTS "+ServerTableName(db, "idx_api_tokens_linked_name")+" ON "+ServerTableName(db, "api_tokens")+"(owner_id, name) WHERE kind = 'linked' AND revoked_at IS NULL",
	)
	for _, stmt := range statements {
		sql := applyPrefix(stmt)
		upperSQL := strings.ToUpper(strings.TrimSpace(sql))
		if strings.HasPrefix(upperSQL, "CREATE INDEX") || strings.HasPrefix(upperSQL, "CREATE UNIQUE INDEX") {
			indexes = append(indexes, sql)
			continue
		}
		if _, err := db.ExecWithTimeout(ctx, TimeoutDatabaseOperation, sql); err != nil {
			return fmt.Errorf("schema statement failed: %w\nSQL: %s", err, sql)
		}
	}
	for _, stmt := range indexes {
		if _, err := db.ExecWithTimeout(ctx, TimeoutDatabaseOperation, stmt); err != nil {
			if isIndexExistsError(err) {
				continue
			}
			return fmt.Errorf("schema index failed: %w\nSQL: %s", err, stmt)
		}
	}
	return nil
}

func tableColumns(ctx context.Context, db *DB, table string) (map[string]string, error) {
	rows, err := db.QueryWithTimeout(ctx, TimeoutDatabaseOperation, `PRAGMA table_info(`+table+`)`)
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
