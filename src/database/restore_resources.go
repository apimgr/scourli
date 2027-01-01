package database

import (
	"context"
	"fmt"
	"strings"
)

var restoreGeneratedTables = map[string]struct{}{
	"app_secrets":                 {},
	"audit_log":                   {},
	"captcha_challenges":          {},
	"engine_stats":                {},
	"rate_limits":                 {},
	"scheduler_history":           {},
	"scheduler_tasks":             {},
	"schema_version":              {},
	"search_stats":                {},
	"server_state":                {},
	"server_request_stats_hourly": {},
	"token_view_nonces":           {},
	"update_check_state":          {},
}

// HasRestoreResources reports whether the server database contains any stored
// project or account data that makes an unauthenticated restore unsafe.
func HasRestoreResources(ctx context.Context, db *DB) (bool, error) {
	if db == nil {
		return false, fmt.Errorf("server database is unavailable")
	}
	reader := db.Read(ctx)
	if reader == nil {
		return false, fmt.Errorf("server database reader is unavailable")
	}
	queryCtx, cancel := context.WithTimeout(ctx, TimeoutSimpleQuery)
	rows, err := reader.QueryContext(queryCtx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		cancel()
		return false, fmt.Errorf("list server database tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			cancel()
			return false, fmt.Errorf("read server database table name: %w", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		cancel()
		return false, fmt.Errorf("iterate server database tables: %w", err)
	}
	if err := rows.Close(); err != nil {
		cancel()
		return false, fmt.Errorf("close server database table list: %w", err)
	}
	cancel()
	for _, table := range tables {
		baseName := strings.TrimPrefix(table, "srv_")
		if _, generated := restoreGeneratedTables[baseName]; generated {
			continue
		}
		quoted := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
		var count int64
		queryCtx, cancel := context.WithTimeout(ctx, TimeoutSimpleQuery)
		err := reader.QueryRowContext(queryCtx, "SELECT COUNT(*) FROM "+quoted).Scan(&count)
		cancel()
		if err != nil {
			return false, fmt.Errorf("count rows in server database table %q: %w", baseName, err)
		}
		if count > 0 {
			return true, nil
		}
	}
	return false, nil
}
