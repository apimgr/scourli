package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// SeedServerDatabaseFromSQLite copies a verified SQLite server.db snapshot
// into an empty destination database. Existing destination rows are never
// modified. It returns false when the destination already contains data.
func SeedServerDatabaseFromSQLite(ctx context.Context, sqlitePath string, destination *DB) (seeded bool, err error) {
	return restoreServerDatabaseFromSQLite(ctx, sqlitePath, destination, nil, false)
}

// RestoreServerDatabaseFromSQLite seeds an empty destination and restores its
// app secrets in the same transaction. If the destination already contains
// application data, only an empty app_secrets table is populated.
func RestoreServerDatabaseFromSQLite(ctx context.Context, sqlitePath string, destination *DB, secrets []AppSecret) (seeded bool, err error) {
	return restoreServerDatabaseFromSQLite(ctx, sqlitePath, destination, secrets, true)
}

func restoreServerDatabaseFromSQLite(ctx context.Context, sqlitePath string, destination *DB, secrets []AppSecret, restoreSecrets bool) (seeded bool, err error) {
	if destination == nil {
		return false, fmt.Errorf("seed server database: destination is nil")
	}
	source, err := sql.Open("sqlite", sqlitePath)
	if err != nil {
		return false, fmt.Errorf("open SQLite backup database: %w", err)
	}
	defer func() { err = errors.Join(err, source.Close()) }()
	source.SetMaxOpenConns(1)
	pingCtx, cancelPing := context.WithTimeout(ctx, TimeoutSimpleQuery)
	err = source.PingContext(pingCtx)
	cancelPing()
	if err != nil {
		return false, fmt.Errorf("read SQLite backup database: %w", err)
	}
	tables, err := sqliteTableNames(ctx, source)
	if err != nil {
		return false, err
	}
	ordered, err := sqliteTableDependencyOrder(ctx, source, tables)
	if err != nil {
		return false, err
	}
	err = WithTransaction(ctx, destination, func(tx Tx) error {
		empty := true
		for _, table := range tables {
			if _, generated := restoreGeneratedTables[strings.TrimPrefix(table, "srv_")]; generated {
				continue
			}
			var count int64
			query := "SELECT COUNT(*) FROM " + quoteIdentifier(ServerTableName(destination, table))
			if err := tx.QueryRowContext(ctx, query).Scan(&count); err != nil {
				return fmt.Errorf("check destination table %s: %w", table, err)
			}
			if count > 0 {
				empty = false
				break
			}
		}
		if empty {
			for index := len(ordered) - 1; index >= 0; index-- {
				table := ordered[index]
				if _, err := tx.ExecContext(ctx, "DELETE FROM "+quoteIdentifier(ServerTableName(destination, table))); err != nil {
					return fmt.Errorf("clear generated destination table %s: %w", table, err)
				}
			}
			for _, table := range ordered {
				if err := copySQLiteTable(ctx, source, tx, table, ServerTableName(destination, table)); err != nil {
					return err
				}
			}
			seeded = true
		}
		if restoreSecrets {
			if err := importAppSecretsTx(ctx, tx, destination, secrets, true); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("seed empty destination from SQLite backup: %w", err)
	}
	return seeded, nil
}

func sqliteTableNames(ctx context.Context, source *sql.DB) ([]string, error) {
	rows, cancel, err := querySQLiteBackup(ctx, source, TimeoutSimpleQuery, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list SQLite backup tables: %w", err)
	}
	defer cancel()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, errorsJoinClose(fmt.Errorf("scan SQLite backup table name: %w", err), rows)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, errorsJoinClose(fmt.Errorf("read SQLite backup table names: %w", err), rows)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close SQLite backup table list: %w", err)
	}
	return names, nil
}

func sqliteTableDependencyOrder(ctx context.Context, source *sql.DB, tables []string) ([]string, error) {
	tableSet := make(map[string]bool, len(tables))
	for _, table := range tables {
		tableSet[table] = true
	}
	dependencies := make(map[string][]string, len(tables))
	for _, table := range tables {
		rows, cancel, err := querySQLiteBackup(ctx, source, TimeoutSimpleQuery, "PRAGMA foreign_key_list("+quoteIdentifier(table)+")")
		if err != nil {
			return nil, fmt.Errorf("read SQLite foreign keys for %s: %w", table, err)
		}
		readErr := func() error {
			for rows.Next() {
				var id, seq int
				var parent, from, to, onUpdate, onDelete, match string
				if err := rows.Scan(&id, &seq, &parent, &from, &to, &onUpdate, &onDelete, &match); err != nil {
					return errorsJoinClose(fmt.Errorf("scan SQLite foreign key for %s: %w", table, err), rows)
				}
				if tableSet[parent] {
					dependencies[table] = append(dependencies[table], parent)
				}
			}
			if err := rows.Err(); err != nil {
				return errorsJoinClose(fmt.Errorf("read SQLite foreign keys for %s: %w", table, err), rows)
			}
			if err := rows.Close(); err != nil {
				return fmt.Errorf("close SQLite foreign keys for %s: %w", table, err)
			}
			return nil
		}()
		cancel()
		if readErr != nil {
			return nil, readErr
		}
	}

	state := make(map[string]uint8, len(tables))
	ordered := make([]string, 0, len(tables))
	var visit func(string) error
	visit = func(table string) error {
		switch state[table] {
		case 1:
			return fmt.Errorf("SQLite backup schema has cyclic foreign keys at %s", table)
		case 2:
			return nil
		}
		state[table] = 1
		parents := dependencies[table]
		sort.Strings(parents)
		for _, parent := range parents {
			if err := visit(parent); err != nil {
				return err
			}
		}
		state[table] = 2
		ordered = append(ordered, table)
		return nil
	}
	for _, table := range tables {
		if err := visit(table); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}

func copySQLiteTable(ctx context.Context, source *sql.DB, destination Tx, sourceTable, destinationTable string) error {
	columns, err := sqliteTableColumnNames(ctx, source, sourceTable)
	if err != nil {
		return err
	}
	if len(columns) == 0 {
		return fmt.Errorf("SQLite backup table %s has no columns", sourceTable)
	}
	quotedColumns := make([]string, len(columns))
	placeholders := make([]string, len(columns))
	for index, column := range columns {
		quotedColumns[index] = quoteIdentifier(column)
		placeholders[index] = "?"
	}
	selectSQL := "SELECT " + strings.Join(quotedColumns, ",") + " FROM " + quoteIdentifier(sourceTable)
	rows, cancel, err := querySQLiteBackup(ctx, source, TimeoutBulk, selectSQL)
	if err != nil {
		return fmt.Errorf("read SQLite backup table %s: %w", sourceTable, err)
	}
	readErr := func() error {
		insertSQL := "INSERT INTO " + quoteIdentifier(destinationTable) + " (" + strings.Join(quotedColumns, ",") + ") VALUES (" + strings.Join(placeholders, ",") + ")"
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for index := range values {
				pointers[index] = &values[index]
			}
			if err := rows.Scan(pointers...); err != nil {
				return errorsJoinClose(fmt.Errorf("scan SQLite backup row from %s: %w", sourceTable, err), rows)
			}
			if _, err := destination.ExecContext(ctx, insertSQL, values...); err != nil {
				return errorsJoinClose(fmt.Errorf("copy SQLite backup row into %s: %w", destinationTable, err), rows)
			}
		}
		if err := rows.Err(); err != nil {
			return errorsJoinClose(fmt.Errorf("read SQLite backup rows from %s: %w", sourceTable, err), rows)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close SQLite backup table %s: %w", sourceTable, err)
		}
		return nil
	}()
	cancel()
	return readErr
}

func sqliteTableColumnNames(ctx context.Context, source *sql.DB, table string) ([]string, error) {
	rows, cancel, err := querySQLiteBackup(ctx, source, TimeoutSimpleQuery, "PRAGMA table_info("+quoteIdentifier(table)+")")
	if err != nil {
		return nil, fmt.Errorf("read SQLite backup columns for %s: %w", table, err)
	}
	defer cancel()
	var columns []string
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, errorsJoinClose(fmt.Errorf("scan SQLite backup column for %s: %w", table, err), rows)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		return nil, errorsJoinClose(fmt.Errorf("read SQLite backup columns for %s: %w", table, err), rows)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close SQLite backup column list for %s: %w", table, err)
	}
	return columns, nil
}

func querySQLiteBackup(ctx context.Context, source *sql.DB, timeout time.Duration, query string) (*sql.Rows, context.CancelFunc, error) {
	queryCtx, cancel := sqliteBackupQueryContext(ctx, timeout)
	rows, err := source.QueryContext(queryCtx, query)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return rows, cancel, nil
}

func sqliteBackupQueryContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, timeout)
}

func quoteIdentifier(identifier string) string {
	parts := strings.Split(identifier, ".")
	for index, part := range parts {
		parts[index] = `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
	}
	return strings.Join(parts, ".")
}

func errorsJoinClose(err error, rows *sql.Rows) error {
	return errors.Join(err, rows.Close())
}
