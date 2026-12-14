package database

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

type localMirror struct {
	db       *sql.DB
	path     string
	maxAge   time.Duration
	interval time.Duration
	auditKey [32]byte
}

var ErrMirrorSyncing = errors.New("database mirror is synchronizing")

type mirroredTable struct {
	name      string
	createSQL string
	columns   []string
	primary   []string
}

type mirrorRow struct {
	key        string
	data       map[string]any
	updatedAt  string
	serialized string
}

func (mirror *localMirror) snapshotTable(ctx context.Context, tx *sql.Tx, tableName string) (map[string]mirrorRow, error) {
	columns, primary, err := inspectTableColumns(ctx, txDB{tx}, tableName)
	if err != nil {
		return nil, err
	}
	if len(columns) == 0 {
		return nil, fmt.Errorf("table %s has no columns", tableName)
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+quotedColumnList(columns)+` FROM `+quoteIdentifier(tableName))
	if err != nil {
		return nil, fmt.Errorf("read table %s snapshot: %w", tableName, err)
	}
	defer func() { _ = rows.Close() }()
	result := make(map[string]mirrorRow)
	for rows.Next() {
		values := make([]any, len(columns))
		destinations := make([]any, len(columns))
		for index := range values {
			destinations[index] = &values[index]
		}
		if err := rows.Scan(destinations...); err != nil {
			return nil, fmt.Errorf("scan table %s snapshot: %w", tableName, err)
		}
		data := make(map[string]any, len(columns))
		keyValues := make([]any, 0, len(primary))
		updatedAt := ""
		for index, column := range columns {
			data[column] = values[index]
			if column == "updated_at" && values[index] != nil {
				updatedAt = fmt.Sprint(values[index])
			}
		}
		if len(primary) == 0 {
			for _, column := range columns {
				keyValues = append(keyValues, data[column])
			}
		} else {
			for _, column := range primary {
				keyValues = append(keyValues, data[column])
			}
		}
		keyJSON, err := json.Marshal(keyValues)
		if err != nil {
			return nil, fmt.Errorf("encode table %s row key: %w", tableName, err)
		}
		serialized, err := marshalMirrorRow(data)
		if err != nil {
			return nil, fmt.Errorf("encode table %s row: %w", tableName, err)
		}
		key := string(keyJSON)
		result[key] = mirrorRow{key: key, data: data, updatedAt: updatedAt, serialized: serialized}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate table %s snapshot: %w", tableName, err)
	}
	return result, nil
}

func (mirror *localMirror) journalChanges(ctx context.Context, tx *sql.Tx, before map[string]map[string]mirrorRow) error {
	for tableName, previous := range before {
		current, err := mirror.snapshotTable(ctx, tx, tableName)
		if err != nil {
			return err
		}
		keys := make(map[string]struct{}, len(previous)+len(current))
		for key := range previous {
			keys[key] = struct{}{}
		}
		for key := range current {
			keys[key] = struct{}{}
		}
		for key := range keys {
			oldRow, existed := previous[key]
			newRow, existsNow := current[key]
			if existed && existsNow && oldRow.serialized == newRow.serialized {
				continue
			}
			op := "update"
			rowData := newRow.serialized
			baseUpdatedAt := oldRow.updatedAt
			baseRow := "null"
			if existed {
				baseRow = oldRow.serialized
			}
			if !existed {
				op = "insert"
			} else if !existsNow {
				op = "delete"
				rowData = oldRow.serialized
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO mirror_journal (table_name, row_key, op, row_data, base_updated_at, base_row, written_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, tableName, key, op, rowData, baseUpdatedAt, baseRow, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
				return fmt.Errorf("append mirror journal for %s: %w", tableName, err)
			}
		}
	}
	return nil
}

func (mirror *localMirror) applyStatements(ctx context.Context, statements []capturedStatement) error {
	if len(statements) == 0 {
		return nil
	}
	tx, err := mirror.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	changedTables := make(map[string]struct{})
	for _, statement := range statements {
		query := normalizeMirrorSQL(statement.query)
		operation, table := QueryMetricLabels(query)
		if isMirrorExcludedTable(table) {
			continue
		}
		if operation != "" {
			changedTables[table] = struct{}{}
		}
		if _, err := tx.ExecContext(ctx, query, statement.args...); err != nil {
			return fmt.Errorf("apply mirrored %s statement: %w", operation, err)
		}
	}
	for table := range changedTables {
		var watermark sql.NullString
		if _, err := tx.ExecContext(ctx, `INSERT INTO cache_meta (table_name, synced_at, watermark) VALUES (?, ?, ?) ON CONFLICT(table_name) DO UPDATE SET synced_at=excluded.synced_at`, table, time.Now().UTC().Format(time.RFC3339Nano), watermark.String); err != nil {
			return fmt.Errorf("update mirror freshness for %s: %w", table, err)
		}
	}
	return tx.Commit()
}

func normalizeMirrorSQL(query string) string {
	return regexp.MustCompile(`(?i)\bdbo\.`).ReplaceAllString(query, "")
}

func openLocalMirror(path string, maxOpen int, interval, maxAge time.Duration) (*localMirror, error) {
	if path == "" {
		return nil, errors.New("remote database mirror path is required")
	}
	var auditKey [32]byte
	if _, err := rand.Read(auditKey[:]); err != nil {
		return nil, fmt.Errorf("initialize mirror audit key: %w", err)
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, fmt.Errorf("create mirror directory: %w", err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return nil, fmt.Errorf("secure mirror directory: %w", err)
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("SQLite mirror path is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect SQLite mirror path: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create protected SQLite mirror file: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("secure SQLite mirror file: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close SQLite mirror file: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteDSNWithPragmas(path)+"&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("open SQLite mirror: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("ping SQLite mirror: %w", err), db.Close())
	}
	if err := verifySQLiteSetup(ctx, db, db, path); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(fmt.Errorf("secure mirror file: %w", err), db.Close())
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS cache_meta (
		table_name TEXT PRIMARY KEY,
		synced_at TEXT NOT NULL,
		watermark TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		return nil, errors.Join(fmt.Errorf("create mirror metadata: %w", err), db.Close())
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS mirror_journal (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		table_name TEXT NOT NULL,
		row_key TEXT NOT NULL,
		op TEXT NOT NULL CHECK (op IN ('insert', 'update', 'delete')),
		row_data TEXT NOT NULL,
		base_updated_at TEXT NOT NULL DEFAULT '',
		base_row TEXT,
		written_at TEXT NOT NULL
	)`); err != nil {
		return nil, errors.Join(fmt.Errorf("create mirror journal: %w", err), db.Close())
	}
	if err := ensureMirrorJournalBaseRow(ctx, db); err != nil {
		return nil, errors.Join(fmt.Errorf("migrate mirror journal base row: %w", err), db.Close())
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS mirror_dirty (
		table_name TEXT PRIMARY KEY,
		marked_at TEXT NOT NULL
	)`); err != nil {
		return nil, errors.Join(fmt.Errorf("create mirror dirty state: %w", err), db.Close())
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS mirror_state (
		id TEXT PRIMARY KEY CHECK (id = 'mirror'),
		completed_at TEXT NOT NULL
	)`); err != nil {
		return nil, errors.Join(fmt.Errorf("create mirror state: %w", err), db.Close())
	}
	if maxOpen < 1 {
		maxOpen = 1
	}
	return &localMirror{db: db, path: path, maxAge: maxAge, interval: interval, auditKey: auditKey}, nil
}

func (mirror *localMirror) auditRowKey(rowKey string) string {
	mac := hmac.New(sha256.New, mirror.auditKey[:])
	_, _ = mac.Write([]byte(rowKey))
	return "hmac-sha256:" + hex.EncodeToString(mac.Sum(nil))
}

func ensureMirrorJournalBaseRow(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(mirror_journal)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var index, notNull, primary int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&index, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "base_row" {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE mirror_journal ADD COLUMN base_row TEXT`)
	return err
}

func (mirror *localMirror) close() error {
	if mirror == nil || mirror.db == nil {
		return nil
	}
	return mirror.db.Close()
}

func (mirror *localMirror) hasCompletedSync(ctx context.Context) bool {
	if mirror == nil || mirror.db == nil {
		return false
	}
	var completedAt string
	return mirror.db.QueryRowContext(ctx, `SELECT completed_at FROM mirror_state WHERE id = 'mirror'`).Scan(&completedAt) == nil
}

func (mirror *localMirror) isFresh(ctx context.Context, table string) bool {
	if mirror == nil || mirror.db == nil || mirror.maxAge <= 0 {
		return false
	}
	var syncedAt string
	var dirty int
	if err := mirror.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_dirty WHERE table_name IN (?, '*')`, table).Scan(&dirty); err != nil || dirty > 0 {
		return false
	}
	if err := mirror.db.QueryRowContext(ctx, `SELECT synced_at FROM cache_meta WHERE table_name = ?`, table).Scan(&syncedAt); err != nil {
		return false
	}
	parsed, err := time.Parse(time.RFC3339Nano, syncedAt)
	return err == nil && time.Since(parsed) <= mirror.maxAge
}

func isMirrorExcludedTable(table string) bool {
	return table == "rate_limits" || strings.HasSuffix(table, "_rate_limits") || table == "cache_meta" || table == "mirror_journal" || table == "mirror_dirty"
}

func (mirror *localMirror) markDirty(ctx context.Context, tables map[string]struct{}) {
	if mirror == nil || mirror.db == nil {
		return
	}
	if len(tables) == 0 {
		tables = map[string]struct{}{"*": {}}
	}
	for table := range tables {
		if _, err := mirror.db.ExecContext(ctx, `INSERT INTO mirror_dirty (table_name, marked_at) VALUES (?, ?) ON CONFLICT(table_name) DO UPDATE SET marked_at=excluded.marked_at`, table, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			slog.Warn("could not mark SQLite mirror dirty", "table", table, "err", err)
		}
	}
}

func (mirror *localMirror) invalidateTables(ctx context.Context, tables map[string]struct{}) {
	if mirror == nil || mirror.db == nil {
		return
	}
	if len(tables) == 0 {
		tables = map[string]struct{}{"*": {}}
	}
	for table := range tables {
		if table != "*" && !isSafeMirrorTable(table) {
			continue
		}
		if table != "*" {
			if _, err := mirror.db.ExecContext(ctx, `DELETE FROM `+quoteIdentifier(table)); err != nil {
				slog.Warn("could not invalidate stale SQLite mirror rows", "table", table, "err", err)
			}
		}
	}
	mirror.markDirty(ctx, tables)
}

func isSafeMirrorTable(table string) bool {
	if table == "" || isMirrorExcludedTable(table) || strings.HasPrefix(table, "sqlite_") {
		return false
	}
	for _, character := range table {
		if character == '_' || character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' {
			continue
		}
		return false
	}
	return true
}

func quotedColumnList(columns []string) string {
	quoted := make([]string, len(columns))
	for index, column := range columns {
		quoted[index] = quoteIdentifier(column)
	}
	return strings.Join(quoted, ", ")
}

func (mirror *localMirror) fullSync(ctx context.Context, remote *sql.DB) error {
	if mirror == nil || mirror.db == nil || remote == nil {
		return errors.New("remote database mirror is unavailable")
	}
	tables, err := inspectMirroredTables(ctx, remote)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if err := mirror.replaceTable(ctx, remote, table); err != nil {
			return fmt.Errorf("sync mirror table %s: %w", table.name, err)
		}
	}
	if _, err := mirror.db.ExecContext(ctx, `DELETE FROM mirror_dirty WHERE table_name = '*'`); err != nil {
		return fmt.Errorf("clear mirror-wide dirty state: %w", err)
	}
	if _, err := mirror.db.ExecContext(ctx, `INSERT INTO mirror_state (id, completed_at) VALUES ('mirror', ?) ON CONFLICT(id) DO UPDATE SET completed_at=excluded.completed_at`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("record completed mirror sync: %w", err)
	}
	return nil
}

func (mirror *localMirror) reconcile(ctx context.Context, remote *sql.DB) error {
	if mirror == nil || mirror.db == nil || remote == nil {
		return errors.New("remote database mirror is unavailable")
	}
	tables, err := inspectMirroredTables(ctx, remote)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if !containsString(table.columns, "updated_at") || len(table.primary) == 0 {
			if err := mirror.replaceTable(ctx, remote, table); err != nil {
				return fmt.Errorf("refresh mirror table %s: %w", table.name, err)
			}
			continue
		}
		if err := mirror.reconcileTable(ctx, remote, table); err != nil {
			return fmt.Errorf("reconcile mirror table %s: %w", table.name, err)
		}
	}
	if _, err := mirror.db.ExecContext(ctx, `DELETE FROM mirror_dirty WHERE table_name = '*'`); err != nil {
		return fmt.Errorf("clear mirror-wide dirty state: %w", err)
	}
	if _, err := mirror.db.ExecContext(ctx, `INSERT INTO mirror_state (id, completed_at) VALUES ('mirror', ?) ON CONFLICT(id) DO UPDATE SET completed_at=excluded.completed_at`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("record completed mirror reconciliation: %w", err)
	}
	return nil
}

func (mirror *localMirror) reconcileTable(ctx context.Context, remote *sql.DB, table mirroredTable) error {
	remoteRows, err := snapshotTableQuery(ctx, remote, table.name)
	if err != nil {
		return err
	}
	tx, err := mirror.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureMirrorTable(ctx, tx, table); err != nil {
		return err
	}
	localRows, err := snapshotTableQuery(ctx, txDB{tx}, table.name)
	if err != nil {
		return err
	}
	for key, localRow := range localRows {
		if _, exists := remoteRows[key]; exists {
			continue
		}
		keyValues, err := decodeMirrorKey(key)
		if err != nil {
			return err
		}
		where, args := mirrorWhere(table.primary, keyValues)
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+quoteIdentifier(table.name)+` WHERE `+where, args...); err != nil {
			return fmt.Errorf("remove stale mirror row %s: %w", localRow.key, err)
		}
	}
	for key, remoteRow := range remoteRows {
		localRow, exists := localRows[key]
		if exists && localRow.serialized == remoteRow.serialized {
			continue
		}
		if err := upsertMirrorRow(ctx, tx, table, remoteRow); err != nil {
			return err
		}
	}
	watermark, err := mirrorTableWatermark(ctx, remote, table)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cache_meta (table_name, synced_at, watermark) VALUES (?, ?, ?) ON CONFLICT(table_name) DO UPDATE SET synced_at=excluded.synced_at, watermark=excluded.watermark`, table.name, time.Now().UTC().Format(time.RFC3339Nano), watermark); err != nil {
		return fmt.Errorf("update reconciliation metadata: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit mirror reconciliation: %w", err)
	}
	if _, err := mirror.db.ExecContext(ctx, `DELETE FROM mirror_dirty WHERE table_name = ?`, table.name); err != nil {
		return fmt.Errorf("clear mirror dirty state: %w", err)
	}
	return nil
}

func snapshotTableQuery(ctx context.Context, source queryOnly, tableName string) (map[string]mirrorRow, error) {
	columns, primary, err := inspectTableColumns(ctx, source, tableName)
	if err != nil {
		return nil, err
	}
	rows, err := source.QueryContext(ctx, `SELECT `+quotedColumnList(columns)+` FROM `+quoteIdentifier(tableName))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := make(map[string]mirrorRow)
	for rows.Next() {
		values := make([]any, len(columns))
		destinations := make([]any, len(values))
		for index := range values {
			destinations[index] = &values[index]
		}
		if err := rows.Scan(destinations...); err != nil {
			return nil, err
		}
		data := make(map[string]any, len(columns))
		for index, column := range columns {
			data[column] = values[index]
		}
		keyValues := make([]any, 0, len(primary))
		if len(primary) == 0 {
			for _, column := range columns {
				keyValues = append(keyValues, data[column])
			}
		} else {
			for _, column := range primary {
				keyValues = append(keyValues, data[column])
			}
		}
		keyJSON, err := json.Marshal(keyValues)
		if err != nil {
			return nil, err
		}
		serialized, err := marshalMirrorRow(data)
		if err != nil {
			return nil, err
		}
		updatedAt := ""
		if value := data["updated_at"]; value != nil {
			updatedAt = fmt.Sprint(value)
		}
		key := string(keyJSON)
		result[key] = mirrorRow{key: key, data: data, updatedAt: updatedAt, serialized: serialized}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func ensureMirrorTable(ctx context.Context, tx *sql.Tx, table mirroredTable) error {
	var name string
	err := tx.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table.name).Scan(&name)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.ExecContext(ctx, table.createSQL); err != nil {
		return fmt.Errorf("create local table %s: %w", table.name, err)
	}
	return nil
}

func upsertMirrorRow(ctx context.Context, tx *sql.Tx, table mirroredTable, row mirrorRow) error {
	if len(table.primary) == 0 {
		return fmt.Errorf("table %s has no stable primary key", table.name)
	}
	columns := make([]string, len(table.columns))
	args := make([]any, len(table.columns))
	primary := make(map[string]struct{}, len(table.primary))
	for _, column := range table.primary {
		primary[column] = struct{}{}
	}
	updates := make([]string, 0, len(table.columns)-len(table.primary))
	for index, column := range table.columns {
		columns[index] = quoteIdentifier(column)
		args[index] = row.data[column]
		if _, isPrimary := primary[column]; !isPrimary {
			quoted := quoteIdentifier(column)
			updates = append(updates, quoted+`=excluded.`+quoted)
		}
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",")
	primaryColumns := make([]string, len(table.primary))
	for index, column := range table.primary {
		primaryColumns[index] = quoteIdentifier(column)
	}
	statement := `INSERT INTO ` + quoteIdentifier(table.name) + ` (` + strings.Join(columns, ",") + `) VALUES (` + placeholders + `) ON CONFLICT (` + strings.Join(primaryColumns, ",") + `) DO UPDATE SET ` + strings.Join(updates, ",")
	if len(updates) == 0 {
		statement = `INSERT OR IGNORE INTO ` + quoteIdentifier(table.name) + ` (` + strings.Join(columns, ",") + `) VALUES (` + placeholders + `)`
	}
	if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
		return fmt.Errorf("apply changed mirror row: %w", err)
	}
	return nil
}

func decodeMirrorKey(key string) ([]any, error) {
	var values []any
	decoder := json.NewDecoder(strings.NewReader(key))
	decoder.UseNumber()
	if err := decoder.Decode(&values); err != nil {
		return nil, err
	}
	return normalizeMirrorValues(values)
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

type mirrorJournalEntry struct {
	seq           int64
	table         string
	rowKey        string
	operation     string
	rowData       string
	baseUpdatedAt string
	baseRow       sql.NullString
}

func (mirror *localMirror) replayJournal(ctx context.Context, remote *sql.DB) (int, int, error) {
	replayed := 0
	conflicts := 0
	for {
		entries, err := mirror.readJournalBatch(ctx, 100)
		if err != nil {
			return replayed, conflicts, err
		}
		if len(entries) == 0 {
			return replayed, conflicts, nil
		}
		for _, entry := range entries {
			conflict, err := mirror.replayEntry(ctx, remote, entry)
			if err != nil {
				return replayed, conflicts, err
			}
			if conflict {
				conflicts++
			}
			if _, err := mirror.db.ExecContext(ctx, `DELETE FROM mirror_journal WHERE seq = ?`, entry.seq); err != nil {
				return replayed, conflicts, fmt.Errorf("remove committed mirror journal entry: %w", err)
			}
			replayed++
		}
	}
}

func (mirror *localMirror) readJournalBatch(ctx context.Context, limit int) ([]mirrorJournalEntry, error) {
	rows, err := mirror.db.QueryContext(ctx, `SELECT seq, table_name, row_key, op, row_data, base_updated_at, base_row FROM mirror_journal ORDER BY seq LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("read mirror journal: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var entries []mirrorJournalEntry
	for rows.Next() {
		var entry mirrorJournalEntry
		if err := rows.Scan(&entry.seq, &entry.table, &entry.rowKey, &entry.operation, &entry.rowData, &entry.baseUpdatedAt, &entry.baseRow); err != nil {
			return nil, fmt.Errorf("scan mirror journal: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mirror journal: %w", err)
	}
	return entries, nil
}

func (mirror *localMirror) replayEntry(ctx context.Context, remote *sql.DB, entry mirrorJournalEntry) (bool, error) {
	if !isSafeMirrorTable(entry.table) {
		return false, fmt.Errorf("unsafe table name in mirror journal")
	}
	columns, primary, err := inspectTableColumns(ctx, remote, entry.table)
	if err != nil {
		return false, err
	}
	if len(primary) == 0 {
		primary = columns
	}
	var keys []any
	decoder := json.NewDecoder(strings.NewReader(entry.rowKey))
	decoder.UseNumber()
	if err := decoder.Decode(&keys); err != nil || len(keys) != len(primary) {
		return false, errors.New("invalid key in mirror journal")
	}
	keyValues, err := normalizeMirrorValues(keys)
	if err != nil {
		return false, err
	}
	where, whereArgs := mirrorWhere(primary, keyValues)
	tx, err := remote.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	remoteUpdatedAt, remoteRow, exists, hasUpdatedAt, err := remoteRowState(ctx, tx, entry.table, where, whereArgs)
	if err != nil {
		return false, err
	}
	conflict := false
	if entry.operation == "insert" {
		conflict = exists
	} else if hasUpdatedAt {
		conflict = !exists || remoteUpdatedAt != entry.baseUpdatedAt
	} else {
		conflict = !exists || !entry.baseRow.Valid || remoteRow != entry.baseRow.String
	}
	if conflict {
		if err := insertMirrorConflictAudit(ctx, tx, entry, remoteUpdatedAt, mirror.auditRowKey(entry.rowKey)); err != nil {
			return false, err
		}
	} else if err := applyJournalRow(ctx, tx, entry, columns, primary, where, whereArgs); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit replayed journal entry: %w", err)
	}
	if conflict {
		slog.Warn("database.sync_conflict", "table", entry.table, "row_key", mirror.auditRowKey(entry.rowKey), "local_updated_at", rowDataUpdatedAt(entry.rowData), "remote_updated_at", remoteUpdatedAt)
	}
	return conflict, nil
}

func remoteRowState(ctx context.Context, tx *sql.Tx, table, where string, args []any) (string, string, bool, bool, error) {
	columns, _, err := inspectTableColumns(ctx, txDB{tx}, table)
	if err != nil {
		return "", "", false, false, err
	}
	hasUpdatedAt := false
	for _, column := range columns {
		if column == "updated_at" {
			hasUpdatedAt = true
			break
		}
	}
	values := make([]any, len(columns))
	destinations := make([]any, len(columns))
	for index := range values {
		destinations[index] = &values[index]
	}
	if err := tx.QueryRowContext(ctx, `SELECT `+quotedColumnList(columns)+` FROM `+quoteIdentifier(table)+` WHERE `+where, args...).Scan(destinations...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", false, hasUpdatedAt, nil
		}
		return "", "", false, hasUpdatedAt, err
	}
	row := make(map[string]any, len(columns))
	updatedAt := ""
	for index, column := range columns {
		row[column] = values[index]
		if column == "updated_at" && values[index] != nil {
			updatedAt = fmt.Sprint(values[index])
		}
	}
	serialized, err := marshalMirrorRow(row)
	return updatedAt, serialized, true, hasUpdatedAt, err
}

type txDB struct{ tx *sql.Tx }

func (database txDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return database.tx.QueryContext(ctx, query, args...)
}

func applyJournalRow(ctx context.Context, tx *sql.Tx, entry mirrorJournalEntry, columns, primary []string, where string, whereArgs []any) error {
	if entry.operation == "delete" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+quoteIdentifier(entry.table)+` WHERE `+where, whereArgs...); err != nil {
			return fmt.Errorf("replay mirror deletion: %w", err)
		}
		return nil
	}
	declaredTypes, err := mirrorColumnTypes(ctx, txDB{tx}, entry.table)
	if err != nil {
		return err
	}
	var data map[string]any
	decoder := json.NewDecoder(strings.NewReader(entry.rowData))
	decoder.UseNumber()
	if err := decoder.Decode(&data); err != nil {
		return fmt.Errorf("decode mirror row data: %w", err)
	}
	values, err := normalizeMirrorMap(data, declaredTypes)
	if err != nil {
		return err
	}
	quotedColumns := make([]string, len(columns))
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",")
	args := make([]any, len(columns))
	for index, column := range columns {
		quotedColumns[index] = quoteIdentifier(column)
		args[index] = values[column]
	}
	conflict := make([]string, len(primary))
	for index, column := range primary {
		conflict[index] = quoteIdentifier(column)
	}
	updates := make([]string, 0, len(columns)-len(primary))
	primarySet := make(map[string]struct{}, len(primary))
	for _, column := range primary {
		primarySet[column] = struct{}{}
	}
	for _, column := range columns {
		if _, isPrimary := primarySet[column]; !isPrimary {
			quoted := quoteIdentifier(column)
			updates = append(updates, quoted+`=excluded.`+quoted)
		}
	}
	statement := `INSERT INTO ` + quoteIdentifier(entry.table) + ` (` + strings.Join(quotedColumns, ",") + `) VALUES (` + placeholders + `)`
	if entry.operation == "update" && len(updates) > 0 {
		statement += ` ON CONFLICT (` + strings.Join(conflict, ",") + `) DO UPDATE SET ` + strings.Join(updates, ",")
	}
	if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
		return fmt.Errorf("replay mirror row: %w", err)
	}
	return nil
}

func mirrorColumnTypes(ctx context.Context, source queryOnly, table string) (map[string]string, error) {
	rows, err := source.QueryContext(ctx, `PRAGMA table_info(`+quoteIdentifier(table)+`)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	types := make(map[string]string)
	for rows.Next() {
		var index, notNull, primary int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&index, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
			return nil, err
		}
		types[name] = strings.ToUpper(kind)
	}
	return types, rows.Err()
}

type queryOnly interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func normalizeMirrorValues(values []any) ([]any, error) {
	for index, value := range values {
		if number, ok := value.(json.Number); ok {
			if integer, err := number.Int64(); err == nil {
				values[index] = integer
			} else if decimal, err := number.Float64(); err == nil {
				values[index] = decimal
			} else {
				return nil, err
			}
		}
	}
	return values, nil
}

func normalizeMirrorMap(data map[string]any, declaredTypes map[string]string) (map[string]any, error) {
	for column, value := range data {
		switch typed := value.(type) {
		case json.Number:
			if integer, err := typed.Int64(); err == nil {
				data[column] = integer
			} else if decimal, err := typed.Float64(); err == nil {
				data[column] = decimal
			} else {
				return nil, err
			}
		case string:
			if strings.Contains(declaredTypes[column], "BLOB") {
				decoded, err := base64.StdEncoding.DecodeString(typed)
				if err != nil {
					return nil, fmt.Errorf("decode mirrored blob column %s: %w", column, err)
				}
				data[column] = decoded
			}
		}
	}
	return data, nil
}

func mirrorWhere(columns []string, values []any) (string, []any) {
	parts := make([]string, len(columns))
	for index, column := range columns {
		parts[index] = quoteIdentifier(column) + ` = ?`
	}
	return strings.Join(parts, ` AND `), values
}

func insertMirrorConflictAudit(ctx context.Context, tx *sql.Tx, entry mirrorJournalEntry, remoteUpdatedAt, auditRowKey string) error {
	var table string
	for _, candidate := range []string{"srv_audit_log", "audit_log"} {
		var found string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, candidate).Scan(&found); err == nil {
			table = candidate
			break
		}
	}
	if table == "" {
		return errors.New("audit log table is unavailable for mirror conflict")
	}
	details, err := json.Marshal(map[string]string{"table": entry.table, "row_key": auditRowKey, "local_updated_at": rowDataUpdatedAt(entry.rowData), "remote_updated_at": remoteUpdatedAt})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+quoteIdentifier(table)+` (id, actor_type, action, resource_type, resource_id, details, severity, category) VALUES (?, 'system', 'database.sync_conflict', ?, ?, ?, 'warning', 'database')`, uuid.NewString(), entry.table, auditRowKey, string(details))
	return err
}

func rowDataUpdatedAt(rowData string) string {
	var data map[string]any
	if json.Unmarshal([]byte(rowData), &data) != nil {
		return ""
	}
	return fmt.Sprint(data["updated_at"])
}

func inspectMirroredTables(ctx context.Context, source *sql.DB) ([]mirroredTable, error) {
	rows, err := source.QueryContext(ctx, `SELECT name, sql FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list remote tables: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var tables []mirroredTable
	for rows.Next() {
		var table mirroredTable
		if err := rows.Scan(&table.name, &table.createSQL); err != nil {
			return nil, fmt.Errorf("read remote table: %w", err)
		}
		if isMirrorExcludedTable(table.name) || strings.HasPrefix(table.name, "sqlite_") {
			continue
		}
		columns, primary, err := inspectTableColumns(ctx, source, table.name)
		if err != nil {
			return nil, err
		}
		if len(columns) == 0 {
			continue
		}
		table.columns = columns
		table.primary = primary
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate remote tables: %w", err)
	}
	return tables, rows.Close()
}

func inspectTableColumns(ctx context.Context, source queryOnly, table string) ([]string, []string, error) {
	rows, err := source.QueryContext(ctx, `PRAGMA table_info(`+quoteIdentifier(table)+`)`)
	if err != nil {
		return nil, nil, fmt.Errorf("inspect table %s: %w", table, err)
	}
	type columnInfo struct {
		name  string
		order int
	}
	var columns []string
	var primary []columnInfo
	for rows.Next() {
		var index, notNull, primaryOrder int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&index, &name, &kind, &notNull, &defaultValue, &primaryOrder); err != nil {
			_ = rows.Close()
			return nil, nil, fmt.Errorf("read table %s columns: %w", table, err)
		}
		columns = append(columns, name)
		if primaryOrder > 0 {
			primary = append(primary, columnInfo{name: name, order: primaryOrder})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, nil, fmt.Errorf("iterate table %s columns: %w", table, err)
	}
	if err := rows.Close(); err != nil {
		return nil, nil, fmt.Errorf("close table %s columns: %w", table, err)
	}
	sort.Slice(primary, func(i, j int) bool { return primary[i].order < primary[j].order })
	primaryNames := make([]string, len(primary))
	for index, item := range primary {
		primaryNames[index] = item.name
	}
	return columns, primaryNames, nil
}

func (mirror *localMirror) replaceTable(ctx context.Context, source *sql.DB, table mirroredTable) error {
	rows, err := source.QueryContext(ctx, `SELECT `+quotedColumnList(table.columns)+` FROM `+quoteIdentifier(table.name))
	if err != nil {
		return fmt.Errorf("read source rows: %w", err)
	}
	columns, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return fmt.Errorf("read source columns: %w", err)
	}
	var values [][]any
	for rows.Next() {
		rowValues := make([]any, len(columns))
		destinations := make([]any, len(columns))
		for index := range rowValues {
			destinations[index] = &rowValues[index]
		}
		if err := rows.Scan(destinations...); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan source row: %w", err)
		}
		values = append(values, rowValues)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate source rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close source rows: %w", err)
	}
	tx, err := mirror.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin local replacement: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var localTable string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table.name).Scan(&localTable); errors.Is(err, sql.ErrNoRows) {
		if table.createSQL == "" {
			return fmt.Errorf("table %s has no creation statement", table.name)
		}
		if _, err := tx.ExecContext(ctx, table.createSQL); err != nil {
			return fmt.Errorf("create local table: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("check local table: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+quoteIdentifier(table.name)); err != nil {
		return fmt.Errorf("clear local table: %w", err)
	}
	if len(columns) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",")
		quotedColumns := make([]string, len(columns))
		for index, column := range columns {
			quotedColumns[index] = quoteIdentifier(column)
		}
		statement := "INSERT INTO " + quoteIdentifier(table.name) + " (" + strings.Join(quotedColumns, ",") + ") VALUES (" + placeholders + ")"
		for _, values := range values {
			if _, err := tx.ExecContext(ctx, statement, values...); err != nil {
				return fmt.Errorf("copy local row: %w", err)
			}
		}
	}
	watermark, err := mirrorTableWatermark(ctx, source, table)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cache_meta (table_name, synced_at, watermark) VALUES (?, ?, ?) ON CONFLICT(table_name) DO UPDATE SET synced_at=excluded.synced_at, watermark=excluded.watermark`, table.name, time.Now().UTC().Format(time.RFC3339Nano), watermark); err != nil {
		return fmt.Errorf("write sync metadata: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit local replacement: %w", err)
	}
	if _, err := mirror.db.ExecContext(ctx, `DELETE FROM mirror_dirty WHERE table_name = ?`, table.name); err != nil {
		return fmt.Errorf("clear mirror dirty state: %w", err)
	}
	return nil
}

func mirrorTableWatermark(ctx context.Context, source *sql.DB, table mirroredTable) (string, error) {
	for _, column := range table.columns {
		if column != "updated_at" {
			continue
		}
		var watermark sql.NullString
		if err := source.QueryRowContext(ctx, `SELECT CAST(MAX(updated_at) AS TEXT) FROM `+quoteIdentifier(table.name)).Scan(&watermark); err != nil {
			return "", fmt.Errorf("read table watermark: %w", err)
		}
		return watermark.String, nil
	}
	return "", nil
}

func marshalMirrorRow(row map[string]any) (string, error) {
	encoded, err := json.Marshal(row)
	return string(encoded), err
}
