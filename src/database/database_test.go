package database

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

// --- helpers ---

// newInMemoryDB opens a raw in-memory SQLite connection and marks it ready.
// The returned *DB can be passed to any function that needs a *DB without
// going through NewDatabaseManager's file-creation path.
func newInMemoryDB(t *testing.T) *DB {
	t.Helper()
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open :memory: %v", err)
	}
	raw.SetMaxOpenConns(1)
	raw.SetMaxIdleConns(1)
	ctx := context.Background()
	if err := raw.PingContext(ctx); err != nil {
		t.Fatalf("ping :memory: %v", err)
	}
	t.Cleanup(func() { raw.Close() })
	return &DB{db: raw, driver: "sqlite", dsn: ":memory:", ready: true}
}

// newManagerTempDir returns a DatabaseManager backed by two on-disk SQLite
// files in a fresh t.TempDir(). Cleanup is registered automatically.
func newManagerTempDir(t *testing.T) *DatabaseManager {
	t.Helper()
	dir := t.TempDir()
	cfg := &DatabaseConfig{
		Driver:   "sqlite",
		DataDir:  dir,
		MaxOpen:  5,
		MaxIdle:  2,
		Lifetime: 60,
	}
	dm, err := NewDatabaseManager(cfg)
	if err != nil {
		t.Fatalf("NewDatabaseManager: %v", err)
	}
	t.Cleanup(func() { dm.Close() })
	return dm
}

func TestDatabaseWriteCallerSkipsDatabaseAndRuntimeFrames(t *testing.T) {
	caller := databaseWriteCaller()
	if caller != "unknown" && (strings.Contains(caller, "/src/database.") || strings.HasPrefix(caller, "runtime.") || strings.HasPrefix(caller, "testing.")) {
		t.Fatalf("database write caller = %q, want an application callsite or unknown", caller)
	}
}

func TestServerTableNameMatchesDatabaseDriver(t *testing.T) {
	tests := []struct {
		name string
		db   *DB
		want string
	}{
		{name: "sqlite", db: &DB{driver: "sqlite"}, want: "scheduler_tasks"},
		{name: "libsql", db: &DB{driver: "libsql"}, want: "srv_scheduler_tasks"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ServerTableName(test.db, "scheduler_tasks"); got != test.want {
				t.Fatalf("ServerTableName() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSchemaStatementsQualifyTablesAndIndexesThroughCanonicalMapper(t *testing.T) {
	statement := `CREATE TABLE IF NOT EXISTS {prefix}api_tokens (owner_id TEXT REFERENCES {prefix}owners(id)); CREATE INDEX IF NOT EXISTS {prefix}idx_api_tokens_owner ON {prefix}api_tokens(owner_id)`
	tests := []struct {
		name string
		db   *DB
		want string
	}{
		{name: "sqlite", db: &DB{driver: "sqlite"}, want: `CREATE TABLE IF NOT EXISTS api_tokens (owner_id TEXT REFERENCES owners(id)); CREATE INDEX IF NOT EXISTS idx_api_tokens_owner ON api_tokens(owner_id)`},
		{name: "libsql", db: &DB{driver: "libsql"}, want: `CREATE TABLE IF NOT EXISTS srv_api_tokens (owner_id TEXT REFERENCES srv_owners(id)); CREATE INDEX IF NOT EXISTS srv_idx_api_tokens_owner ON srv_api_tokens(owner_id)`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := applyServerTableNames(statement, test.db); got != test.want {
				t.Fatalf("schema statement = %q, want %q", got, test.want)
			}
		})
	}
}

func TestQueryObserverUsesBoundedOperationAndTableLabels(t *testing.T) {
	db := newInMemoryDB(t)
	var observed []struct {
		operation string
		table     string
		err       error
	}
	db.SetQueryObserver(func(operation, table string, _ time.Duration, err error) {
		observed = append(observed, struct {
			operation string
			table     string
			err       error
		}{operation: operation, table: table, err: err})
	})
	if _, err := db.Exec(context.Background(), `CREATE TABLE metric_probe (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create metric probe: %v", err)
	}
	if _, err := db.Exec(context.Background(), `INSERT INTO metric_probe (id) VALUES (1)`); err != nil {
		t.Fatalf("insert metric probe: %v", err)
	}
	var count int
	if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM metric_probe`).Scan(&count); err != nil {
		t.Fatalf("query metric probe: %v", err)
	}
	if _, err := db.Query(context.Background(), `SELECT * FROM missing_probe`); err == nil {
		t.Fatal("query missing table succeeded, want error")
	}
	if len(observed) != 3 {
		t.Fatalf("observed query count = %d, want 3: %#v", len(observed), observed)
	}
	want := []struct {
		operation string
		table     string
		failed    bool
	}{{"insert", "metric_probe", false}, {"select", "metric_probe", false}, {"select", "missing_probe", true}}
	for i, expected := range want {
		got := observed[i]
		if got.operation != expected.operation || got.table != expected.table || (got.err != nil) != expected.failed {
			t.Errorf("observation %d = (%q, %q, %v), want (%q, %q, failed=%t)", i, got.operation, got.table, got.err, expected.operation, expected.table, expected.failed)
		}
	}
}

func TestWriteCallbackFailureLeavesConnectionUsable(t *testing.T) {
	db := newInMemoryDB(t)
	if _, err := db.Exec(context.Background(), `CREATE TABLE write_recovery (value INTEGER)`); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("callback failed")
	if err := db.Write(context.Background(), func(Tx) error { return wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("Write() error = %v, want %v", err, wantErr)
	}
	if err := db.Write(context.Background(), func(tx Tx) error {
		_, err := tx.Exec(`INSERT INTO write_recovery (value) VALUES (1)`)
		return err
	}); err != nil {
		t.Fatalf("Write() after callback failure: %v", err)
	}
}

func TestWriteCommitFailureLeavesConnectionUsable(t *testing.T) {
	db := newInMemoryDB(t)
	if _, err := db.Exec(context.Background(), `CREATE TABLE write_recovery (value INTEGER)`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	err := db.Write(ctx, func(tx Tx) error {
		if _, err := tx.Exec(`INSERT INTO write_recovery (value) VALUES (1)`); err != nil {
			return err
		}
		cancel()
		return nil
	})
	if err == nil {
		t.Fatal("Write() error = nil, want commit failure after context cancellation")
	}
	if err := db.Write(context.Background(), func(tx Tx) error {
		_, err := tx.Exec(`INSERT INTO write_recovery (value) VALUES (2)`)
		return err
	}); err != nil {
		t.Fatalf("Write() after commit failure: %v", err)
	}
}

func TestSQLiteFileURLAndAbsolutePathOpenSameDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.db")
	urlDB, err := NewDB(&DatabaseConfig{Driver: "sqlite", DSN: "file://" + path})
	if err != nil {
		t.Fatalf("NewDB(file URL): %v", err)
	}
	t.Cleanup(func() { _ = urlDB.Close() })
	if _, err := urlDB.Exec(context.Background(), `CREATE TABLE path_probe (value INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := urlDB.Exec(context.Background(), `INSERT INTO path_probe (value) VALUES (42)`); err != nil {
		t.Fatal(err)
	}
	pathDB, err := NewDB(&DatabaseConfig{Driver: "sqlite", DSN: path})
	if err != nil {
		t.Fatalf("NewDB(absolute path): %v", err)
	}
	t.Cleanup(func() { _ = pathDB.Close() })
	var got int
	if err := pathDB.QueryRow(context.Background(), `SELECT value FROM path_probe`).Scan(&got); err != nil {
		t.Fatalf("read through absolute path: %v", err)
	}
	if got != 42 {
		t.Fatalf("value through absolute path = %d, want 42", got)
	}
}

func TestQueryDiagnosticObserverRedactsLiteralsAndCountsRows(t *testing.T) {
	db := newInMemoryDB(t)
	var observations []struct {
		query string
		rows  int64
		err   error
	}
	db.SetQueryDiagnosticObserver(func(query, _, _ string, _ time.Duration, rows int64, err error) {
		observations = append(observations, struct {
			query string
			rows  int64
			err   error
		}{query: query, rows: rows, err: err})
	})
	if _, err := db.Exec(context.Background(), `CREATE TABLE diagnostic_probe (id INTEGER PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatalf("create diagnostic table: %v", err)
	}
	if _, err := db.Exec(context.Background(), `INSERT INTO diagnostic_probe (value) VALUES (?)`, "bound-secret"); err != nil {
		t.Fatalf("insert diagnostic row: %v", err)
	}
	rows, err := db.Query(context.Background(), `SELECT 'inline-secret', 123 FROM diagnostic_probe`)
	if err != nil {
		t.Fatalf("query diagnostic row: %v", err)
	}
	for rows.Next() {
		var textValue string
		var number int
		if err := rows.Scan(&textValue, &number); err != nil {
			t.Fatalf("scan diagnostic row: %v", err)
		}
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close diagnostic rows: %v", err)
	}
	if len(observations) != 3 {
		t.Fatalf("diagnostic observation count = %d, want 3", len(observations))
	}
	if strings.Contains(observations[2].query, "inline-secret") || strings.Contains(observations[2].query, "123") {
		t.Fatalf("diagnostic query leaked SQL literal: %q", observations[2].query)
	}
	if strings.Contains(observations[1].query, "bound-secret") {
		t.Fatalf("diagnostic query leaked bind value: %q", observations[1].query)
	}
	if observations[1].rows != 1 || observations[2].rows != 1 {
		t.Fatalf("reported row counts insert=%d select=%d, want 1 each", observations[1].rows, observations[2].rows)
	}
}

func TestQueryDiagnosticObserverWrapsTransactionAndReadRows(t *testing.T) {
	db := newInMemoryDB(t)
	if _, err := db.Exec(context.Background(), `CREATE TABLE diagnostic_rows (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), `INSERT INTO diagnostic_rows (id) VALUES (1), (2)`); err != nil {
		t.Fatal(err)
	}
	var rowCounts []int64
	db.SetQueryDiagnosticObserver(func(_ string, _ string, _ string, _ time.Duration, rows int64, _ error) {
		rowCounts = append(rowCounts, rows)
	})
	if err := db.Write(context.Background(), func(tx Tx) error {
		rows, err := tx.QueryContext(context.Background(), `SELECT id FROM diagnostic_rows ORDER BY id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var identifier int
			if err := rows.Scan(&identifier); err != nil {
				return err
			}
		}
		return rows.Close()
	}); err != nil {
		t.Fatal(err)
	}
	reader := db.Read(context.Background())
	rows, err := reader.QueryContext(context.Background(), `SELECT id FROM diagnostic_rows ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var identifier int
		if err := rows.Scan(&identifier); err != nil {
			t.Fatal(err)
		}
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	var identifier int
	if err := reader.QueryRowContext(context.Background(), `SELECT id FROM diagnostic_rows ORDER BY id LIMIT 1`).Scan(&identifier); err != nil {
		t.Fatal(err)
	}
	if len(rowCounts) != 3 || rowCounts[0] != 2 || rowCounts[1] != 2 || rowCounts[2] != 1 {
		t.Fatalf("diagnostic row counts = %v; want [2 2 1]", rowCounts)
	}
}

func TestRecoverableDatabaseManagerReconnectsAfterInitialFailure(t *testing.T) {
	dm, err := NewRecoverableDatabaseManager(&DatabaseConfig{Driver: "unsupported", DataDir: t.TempDir(), MaxOpen: 1, MaxIdle: 1})
	if err == nil {
		t.Fatal("NewRecoverableDatabaseManager() error = nil, want initial driver failure")
	}
	if dm == nil {
		t.Fatal("NewRecoverableDatabaseManager() returned a nil recovery handle")
	}
	dm.config.Driver = "sqlite"
	if err := dm.Reconnect(); err != nil {
		t.Fatalf("Reconnect() after initial failure: %v", err)
	}
	if !dm.IsReady() {
		t.Fatal("database manager did not become ready after reconnect")
	}
	t.Cleanup(func() { _ = dm.Close() })
}

func TestRecoverableDatabaseManagerKeepsRejectedURLHandle(t *testing.T) {
	dm, err := NewRecoverableDatabaseManager(&DatabaseConfig{
		Driver:          "sqlite",
		DSN:             "file:///srv/search/server.db?mode=ro",
		DataDir:         t.TempDir(),
		ConnectionError: "invalid db.url; use the URL form or the driver's native form",
	})
	if err == nil {
		t.Fatal("NewRecoverableDatabaseManager() error = nil, want rejected URL failure")
	}
	if dm == nil {
		t.Fatal("NewRecoverableDatabaseManager() returned a nil recovery handle for rejected URL")
	}
}

func TestQueryHelpersRunAndCloseBoundedResults(t *testing.T) {
	db := newInMemoryDB(t)
	if _, err := db.Exec(context.Background(), "CREATE TABLE timeout_probe (value INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), "INSERT INTO timeout_probe (value) VALUES (?)", 42); err != nil {
		t.Fatal(err)
	}

	rows, err := db.Query(context.Background(), "SELECT value FROM timeout_probe")
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatalf("timed query returned no row: %v", rows.Err())
	}
	var value int
	if err := rows.Scan(&value); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if value != 42 {
		t.Fatalf("timed query value = %d, want 42", value)
	}

	var rowValue int
	if err := db.QueryRow(context.Background(), "SELECT value FROM timeout_probe").Scan(&rowValue); err != nil {
		t.Fatal(err)
	}
	if rowValue != value {
		t.Fatalf("timed row value = %d, want %d", rowValue, value)
	}
}

// --- normalizeDriver ---

func TestNormalizeDriver(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"sqlite", "sqlite"},
		{"sqlite2", "sqlite"},
		{"sqlite3", "sqlite"},
		{"SQLITE", "sqlite"},
		{"  sqlite  ", "sqlite"},
		{"libsql", "libsql"},
		{"turso", "libsql"},
		{"LIBSQL", "libsql"},
		{"TURSO", "libsql"},
		{"postgres", "pgx"},
		{"mysql", "mysql"},
		{"unknown", "unknown"},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := normalizeDriver(tt.input)
			if got != tt.want {
				t.Errorf("normalizeDriver(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// --- DefaultDatabaseConfig ---

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultDatabaseConfig()
	if cfg == nil {
		t.Fatal("DefaultDatabaseConfig() returned nil")
	}
	if cfg.Driver != "sqlite" {
		t.Errorf("Driver = %q, want sqlite", cfg.Driver)
	}
	if cfg.DataDir == "" {
		t.Error("DataDir must not be empty")
	}
	if cfg.MaxOpen != 25 {
		t.Errorf("MaxOpen = %d, want 25", cfg.MaxOpen)
	}
	if cfg.MaxIdle <= 0 {
		t.Errorf("MaxIdle = %d, want > 0", cfg.MaxIdle)
	}
	if cfg.Lifetime <= 0 {
		t.Errorf("Lifetime = %d, want > 0", cfg.Lifetime)
	}
}

// --- NewDatabaseManager ---

func TestNewDatabaseManager_NilConfigUsesDefaults(t *testing.T) {
	// Pass nil — the function must substitute DefaultDatabaseConfig().
	// DefaultDatabaseConfig().DataDir is /data/db/sqlite which likely doesn't exist and
	// os.MkdirAll may fail in a sandboxed environment. We only assert that
	// the function does not panic and returns a consistent error or a valid
	// manager (depending on whether /data/db/sqlite is writable).
	dm, err := NewDatabaseManager(nil)
	if err == nil {
		defer dm.Close()
		if !dm.IsReady() {
			t.Error("manager should be ready when created without error")
		}
	}
	// Either outcome (success or failure) is acceptable; what matters is no panic.
}

func TestNewDatabaseManager_SQLite_Success(t *testing.T) {
	dm := newManagerTempDir(t)

	if !dm.IsReady() {
		t.Error("IsReady() = false, want true")
	}
	if dm.ServerDB() == nil {
		t.Error("ServerDB() returned nil")
	}
	if dm.UsersDB() == nil {
		t.Error("UsersDB() returned nil")
	}
}

func TestNewDBInMemorySQLiteUsesScourliDSN(t *testing.T) {
	db, err := NewDB(&DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatalf("NewDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if !strings.HasPrefix(db.dsn, "file:scourli-") {
		t.Fatalf("in-memory DSN = %q, want file:scourli-*", db.dsn)
	}
}

func TestNewDatabaseManager_UnwritableDir(t *testing.T) {
	// Point DataDir to a path inside a file (not a directory) to force MkdirAll failure.
	f, err := os.CreateTemp(t.TempDir(), "notadir")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	cfg := &DatabaseConfig{
		Driver:  "sqlite",
		DataDir: filepath.Join(f.Name(), "subdir"),
	}
	_, err = NewDatabaseManager(cfg)
	if err == nil {
		t.Error("expected error when DataDir cannot be created")
	}
}

func TestNewDatabaseManager_LibSQLMissingDSN(t *testing.T) {
	cfg := &DatabaseConfig{
		Driver:  "libsql",
		DataDir: t.TempDir(),
	}
	_, err := NewDatabaseManager(cfg)
	if err == nil {
		t.Error("expected error for libsql with no DSN")
	}
}

func TestNewDatabaseManager_UnsupportedDriver(t *testing.T) {
	cfg := &DatabaseConfig{
		Driver:  "baddriver",
		DataDir: t.TempDir(),
	}
	_, err := NewDatabaseManager(cfg)
	if err == nil {
		t.Error("expected error for unsupported driver")
	}
}

// --- DatabaseManager accessors & lifecycle ---

func TestDatabaseManager_Close(t *testing.T) {
	dm := newManagerTempDir(t)
	if err := dm.Close(); err != nil {
		t.Errorf("Close() error = %v", err)
	}
}

func TestDBSnapshotToIncludesCommittedSQLiteData(t *testing.T) {
	dm := newManagerTempDir(t)
	db := dm.ServerDB()
	ctx := context.Background()
	if _, err := db.Exec(ctx, "CREATE TABLE snapshot_test (value TEXT NOT NULL)"); err != nil {
		t.Fatalf("create snapshot test table: %v", err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO snapshot_test (value) VALUES (?)", "committed"); err != nil {
		t.Fatalf("insert snapshot test row: %v", err)
	}

	destination := filepath.Join(t.TempDir(), "server.db")
	if err := db.SnapshotTo(ctx, destination); err != nil {
		t.Fatalf("SnapshotTo: %v", err)
	}

	snapshot, err := sql.Open("sqlite", destination)
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer snapshot.Close()
	var value string
	if err := snapshot.QueryRowContext(ctx, "SELECT value FROM snapshot_test").Scan(&value); err != nil {
		t.Fatalf("read snapshot row: %v", err)
	}
	if value != "committed" {
		t.Fatalf("snapshot value = %q, want committed", value)
	}
}

func TestDatabaseManager_IsReady_AfterClose(t *testing.T) {
	dm := newManagerTempDir(t)
	dm.Close()
	// After Close the underlying connections are gone; IsReady must not panic
	// and the result is implementation-defined (we just confirm no panic).
	_ = dm.IsReady()
}

func TestDatabaseManager_Ping(t *testing.T) {
	dm := newManagerTempDir(t)
	ctx := context.Background()
	if err := dm.Ping(ctx); err != nil {
		t.Errorf("Ping() error = %v", err)
	}
}

func TestDatabaseManager_ProbeReadAndWriteHandles(t *testing.T) {
	dm := newManagerTempDir(t)
	if err := dm.Probe(context.Background()); err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
}

func TestDatabaseManager_Ping_CancelledContext(t *testing.T) {
	dm := newManagerTempDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A cancelled context may or may not error depending on driver timing.
	// What matters is: no panic.
	_ = dm.Ping(ctx)
}

// --- DB (single-connection) ---

func TestNewDB_SQLiteInMemory(t *testing.T) {
	cfg := &DatabaseConfig{
		Driver:   "sqlite",
		DSN:      ":memory:",
		Lifetime: 60,
	}
	db, err := NewDB(cfg)
	if err != nil {
		t.Fatalf("NewDB() error = %v", err)
	}
	defer db.Close()

	if !db.IsReady() {
		t.Error("IsReady() = false")
	}
	if db.Driver() != "sqlite" {
		t.Errorf("Driver() = %q, want sqlite", db.Driver())
	}
	if db.IsRemote() {
		t.Error("IsRemote() = true for sqlite, want false")
	}
	if db.Read(context.Background()) == nil {
		t.Error("Read() returned nil")
	}
}

func TestNewDB_NilConfigUsesDefault(t *testing.T) {
	// nil config → DefaultDatabaseConfig() which uses /data/db/sqlite — just confirm no panic.
	db, err := NewDB(nil)
	if err == nil {
		defer db.Close()
	}
}

func TestNewDB_UnsupportedDriver(t *testing.T) {
	cfg := &DatabaseConfig{Driver: "baddriver", DSN: "x", Lifetime: 60}
	_, err := NewDB(cfg)
	if err == nil {
		t.Error("expected error for unsupported driver")
	}
}

func TestDB_Close_Idempotent(t *testing.T) {
	db := newInMemoryDB(t)
	if err := db.Close(); err != nil {
		t.Errorf("first Close() = %v", err)
	}
	// Second close on a nil db.db must not panic and returns nil.
	if err := db.Close(); err != nil {
		t.Errorf("second Close() = %v", err)
	}
}

func TestDB_IsReady(t *testing.T) {
	db := newInMemoryDB(t)
	if !db.IsReady() {
		t.Error("IsReady() = false before close")
	}
	db.Close()
	if db.IsReady() {
		t.Error("IsReady() = true after close")
	}
}

func TestDB_IsRemote_SQLite(t *testing.T) {
	db := newInMemoryDB(t)
	if db.IsRemote() {
		t.Error("IsRemote() = true for sqlite driver")
	}
}

func TestDB_IsRemote_LibSQL(t *testing.T) {
	db := &DB{driver: "libsql", ready: true}
	if !db.IsRemote() {
		t.Error("IsRemote() = false for libsql driver")
	}
}

func TestDB_IsRemote_EmptyDriver(t *testing.T) {
	db := &DB{driver: "", ready: false}
	if db.IsRemote() {
		t.Error("IsRemote() = true for empty driver")
	}
}

func TestDB_Exec_WhenNotReady(t *testing.T) {
	db := &DB{driver: "sqlite", ready: false}
	_, err := db.Exec(context.Background(), "SELECT 1")
	if err == nil {
		t.Error("Exec() should fail when not ready")
	}
}

func TestDB_Query_WhenNotReady(t *testing.T) {
	db := &DB{driver: "sqlite", ready: false}
	_, err := db.Query(context.Background(), "SELECT 1")
	if err == nil {
		t.Error("Query() should fail when not ready")
	}
}

func TestDB_Write_WhenNotReady(t *testing.T) {
	db := &DB{driver: "sqlite", ready: false}
	err := db.Write(context.Background(), func(Tx) error { return nil })
	if err == nil {
		t.Error("Write() should fail when not ready")
	}
}

func TestDB_Ping_WhenNotReady(t *testing.T) {
	db := &DB{driver: "sqlite", ready: false}
	if err := db.Ping(context.Background()); err == nil {
		t.Error("Ping() should fail when not ready")
	}
}

func TestDB_Exec_Query_Begin_Ping_Ready(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()

	// Exec
	if _, err := db.Exec(ctx, "CREATE TABLE t (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatalf("Exec CREATE: %v", err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO t VALUES (1)"); err != nil {
		t.Fatalf("Exec INSERT: %v", err)
	}

	// Query
	rows, err := db.Query(ctx, "SELECT id FROM t")
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	var count int
	for rows.Next() {
		count++
	}
	rows.Close()
	if count != 1 {
		t.Errorf("Query returned %d rows, want 1", count)
	}

	// QueryRow
	var id int
	if err := db.QueryRow(ctx, "SELECT id FROM t WHERE id = ?", 1).Scan(&id); err != nil {
		t.Fatalf("QueryRow: %v", err)
	}
	if id != 1 {
		t.Errorf("QueryRow id = %d, want 1", id)
	}

	// Transactions are managed by Write.
	if err := db.Write(ctx, func(Tx) error { return nil }); err != nil {
		t.Fatalf("Write: %v", err)
	}

	// Ping
	if err := db.Ping(ctx); err != nil {
		t.Errorf("Ping: %v", err)
	}
}

// --- InitSchema (schema) ---

func TestInitSchema_CreatesAllTables(t *testing.T) {
	dm := newManagerTempDir(t)
	ctx := context.Background()

	if err := InitSchema(ctx, dm); err != nil {
		t.Fatalf("InitSchema() error = %v", err)
	}

	// Verify a representative set of tables exist
	expectedTables := []string{
		"scheduler_tasks",
		"scheduler_history",
		"update_check_state",
		"audit_log",
		"rate_limits",
		"backups",
		"api_tokens",
		"search_stats",
		"engine_stats",
		"ip_blocks",
		"custom_bangs",
		"search_alerts",
		"search_alert_results",
	}
	for _, table := range expectedTables {
		t.Run("table_"+table, func(t *testing.T) {
			var name string
			err := dm.ServerDB().QueryRow(ctx,
				"SELECT name FROM sqlite_master WHERE type='table' AND name=?", table,
			).Scan(&name)
			if err != nil {
				t.Errorf("table %q missing: %v", table, err)
			}
		})
	}

	columns, err := tableColumns(ctx, dm.ServerDB(), "scheduler_tasks")
	if err != nil {
		t.Fatalf("inspect scheduler_tasks columns: %v", err)
	}
	for _, column := range []string{"id", "name"} {
		if _, ok := columns[column]; !ok {
			t.Errorf("fresh scheduler_tasks schema is missing canonical column %q", column)
		}
	}
	for _, legacy := range []string{"task_id", "task_name"} {
		if _, ok := columns[legacy]; ok {
			t.Errorf("fresh scheduler_tasks schema contains legacy column %q", legacy)
		}
	}
	blockColumns, err := tableColumns(ctx, dm.ServerDB(), "ip_blocks")
	if err != nil {
		t.Fatalf("inspect ip_blocks columns: %v", err)
	}
	for _, column := range []string{"ip", "cidr", "type", "reason", "blocked_at", "expires_at", "offense_count", "auto_blocked"} {
		if _, ok := blockColumns[column]; !ok {
			t.Errorf("fresh ip_blocks schema is missing canonical column %q", column)
		}
	}
	historyColumns, err := tableColumns(ctx, dm.ServerDB(), "scheduler_history")
	if err != nil {
		t.Fatalf("inspect scheduler_history columns: %v", err)
	}
	if !strings.Contains(strings.ToUpper(historyColumns["id"]), "INT") {
		t.Errorf("fresh scheduler_history id type = %q, want integer primary key", historyColumns["id"])
	}
	for _, column := range []string{"task_id", "started_at", "finished_at", "status", "error", "duration_ms"} {
		if _, ok := historyColumns[column]; !ok {
			t.Errorf("fresh scheduler_history schema is missing canonical column %q", column)
		}
	}
	if _, ok := historyColumns["success"]; ok {
		t.Error("fresh scheduler_history schema contains legacy success column")
	}
	var legacyIPBlockCount int
	if err := dm.ServerDB().QueryRow(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='blocked_ips'",
	).Scan(&legacyIPBlockCount); err != nil {
		t.Fatalf("query legacy blocked_ips table: %v", err)
	}
	if legacyIPBlockCount != 0 {
		t.Error("fresh schema created legacy blocked_ips table")
	}
	for _, legacyTable := range []string{"config", "config_meta"} {
		t.Run("legacy_table_not_created_"+legacyTable, func(t *testing.T) {
			var count int
			if err := dm.ServerDB().QueryRow(ctx,
				"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", legacyTable,
			).Scan(&count); err != nil {
				t.Fatalf("query legacy table %q: %v", legacyTable, err)
			}
			if count != 0 {
				t.Errorf("legacy config table %q was created", legacyTable)
			}
		})
	}
}

func TestInitSchemaPreservesLegacyConfigTablesWithoutCreatingThem(t *testing.T) {
	dm := newManagerTempDir(t)
	ctx := context.Background()

	for _, statement := range []string{
		"CREATE TABLE config (key TEXT PRIMARY KEY, value TEXT)",
		"CREATE TABLE config_meta (key TEXT PRIMARY KEY, default_value TEXT)",
		"INSERT INTO config (key, value) VALUES ('legacy', 'preserved')",
		"INSERT INTO config_meta (key, default_value) VALUES ('legacy', 'preserved')",
	} {
		if _, err := dm.ServerDB().Exec(ctx, statement); err != nil {
			t.Fatalf("prepare legacy config tables: %v", err)
		}
	}
	if err := InitSchema(ctx, dm); err != nil {
		t.Fatalf("InitSchema() error = %v", err)
	}
	for _, legacyTable := range []struct {
		name   string
		column string
	}{
		{name: "config", column: "value"},
		{name: "config_meta", column: "default_value"},
	} {
		var value string
		if err := dm.ServerDB().QueryRow(ctx, "SELECT "+legacyTable.column+" FROM "+legacyTable.name+" WHERE key='legacy'").Scan(&value); err != nil {
			t.Fatalf("legacy table %q was not preserved: %v", legacyTable.name, err)
		}
		if value != "preserved" {
			t.Errorf("legacy table %q value = %q, want preserved", legacyTable.name, value)
		}
	}
}

func TestInitSchema_Idempotent(t *testing.T) {
	dm := newManagerTempDir(t)
	ctx := context.Background()

	if err := InitSchema(ctx, dm); err != nil {
		t.Fatalf("first InitSchema: %v", err)
	}
	// Running again must not error (IF NOT EXISTS guards)
	if err := InitSchema(ctx, dm); err != nil {
		t.Fatalf("second InitSchema: %v", err)
	}
}

func TestInitSchemaMigratesActiveLegacyIPBlocks(t *testing.T) {
	dm := newManagerTempDir(t)
	ctx := context.Background()
	if _, err := dm.ServerDB().ExecWithTimeout(ctx, TimeoutMigration, `CREATE TABLE blocked_ips (
		ip_address TEXT UNIQUE NOT NULL,
		reason TEXT,
		blocked_by TEXT,
		expires_at DATETIME,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		t.Fatalf("create legacy blocked_ips table: %v", err)
	}
	if _, err := dm.ServerDB().ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO blocked_ips (ip_address, reason, expires_at, created_at) VALUES
		('192.0.2.1', 'request flood', datetime('now', '+1 hour'), datetime('now', '-1 minute')),
		('192.0.2.2', 'expired', datetime('now', '-1 hour'), datetime('now', '-2 hours'))`); err != nil {
		t.Fatalf("insert legacy IP blocks: %v", err)
	}
	if err := InitSchema(ctx, dm); err != nil {
		t.Fatalf("InitSchema: %v", err)
	}
	var blockType, reason string
	if err := dm.ServerDB().QueryRow(ctx, `SELECT type, reason FROM ip_blocks WHERE ip = ?`, "192.0.2.1").Scan(&blockType, &reason); err != nil {
		t.Fatalf("read migrated active block: %v", err)
	}
	if blockType != "temporary" || reason != "request flood" {
		t.Errorf("migrated block = (%q, %q), want (temporary, request flood)", blockType, reason)
	}
	var expiredCount int
	if err := dm.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM ip_blocks WHERE ip = ?`, "192.0.2.2").Scan(&expiredCount); err != nil {
		t.Fatalf("count migrated expired blocks: %v", err)
	}
	if expiredCount != 0 {
		t.Errorf("migrated expired block count = %d, want 0", expiredCount)
	}
	var legacyCount int
	if err := dm.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM blocked_ips`).Scan(&legacyCount); err != nil {
		t.Fatalf("read legacy blocked_ips table: %v", err)
	}
	if legacyCount != 2 {
		t.Errorf("legacy blocked_ips row count = %d, want preserved 2", legacyCount)
	}
}

func TestInitSchemaRenamesLegacySchedulerTaskColumnsInPlace(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `CREATE TABLE scheduler_tasks (
		task_id TEXT PRIMARY KEY, task_name TEXT, schedule TEXT, last_run DATETIME,
		last_status TEXT, last_error TEXT, next_run DATETIME, run_count INTEGER DEFAULT 0,
		fail_count INTEGER DEFAULT 0, enabled INTEGER DEFAULT 1, retry_count INTEGER DEFAULT 0,
		next_retry DATETIME, locked_by TEXT, locked_at DATETIME)`); err != nil {
		t.Fatalf("create legacy scheduler_tasks schema: %v", err)
	}
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO scheduler_tasks(task_id, task_name, schedule) VALUES ('backup_daily', 'Daily Backup', '0 2 * * *')`); err != nil {
		t.Fatalf("insert legacy scheduler task: %v", err)
	}
	if err := initServerSchema(ctx, db); err != nil {
		t.Fatalf("migrate legacy scheduler schema: %v", err)
	}
	columns, err := tableColumns(ctx, db, "scheduler_tasks")
	if err != nil {
		t.Fatalf("inspect migrated scheduler_tasks columns: %v", err)
	}
	for _, column := range []string{"id", "name"} {
		if _, ok := columns[column]; !ok {
			t.Errorf("migrated scheduler_tasks schema is missing canonical column %q", column)
		}
	}
	for _, legacy := range []string{"task_id", "task_name"} {
		if _, ok := columns[legacy]; ok {
			t.Errorf("migrated scheduler_tasks schema retains legacy column %q", legacy)
		}
	}
	var id, name string
	if err := db.QueryRow(ctx, "SELECT id, name FROM scheduler_tasks").Scan(&id, &name); err != nil {
		t.Fatalf("read migrated task row: %v", err)
	}
	if id != "backup_daily" || name != "Daily Backup" {
		t.Errorf("migrated task = (%q, %q), want (backup_daily, Daily Backup)", id, name)
	}
	if err := initServerSchema(ctx, db); err != nil {
		t.Fatalf("repeat legacy scheduler migration: %v", err)
	}
}

func TestInitSchemaAddsOwnerTokenColumnsBeforeCreatingIndexes(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `CREATE TABLE api_tokens (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		token_hash TEXT NOT NULL,
		token_prefix TEXT NOT NULL)`); err != nil {
		t.Fatalf("create legacy api_tokens schema: %v", err)
	}
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO api_tokens (token_hash, token_prefix) VALUES ('legacy-hash', 'legacy')`); err != nil {
		t.Fatalf("insert legacy api token: %v", err)
	}
	if err := initServerSchema(ctx, db); err != nil {
		t.Fatalf("upgrade legacy api_tokens schema: %v", err)
	}
	columns, err := tableColumns(ctx, db, "api_tokens")
	if err != nil {
		t.Fatalf("inspect upgraded api_tokens schema: %v", err)
	}
	for _, column := range []string{"owner_id", "kind", "name", "scope", "revoked_at"} {
		if _, ok := columns[column]; !ok {
			t.Errorf("upgraded api_tokens is missing column %q", column)
		}
	}
	var indexCount int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN (
		'idx_api_tokens_primary_owner', 'idx_api_tokens_linked_name', 'api_tokens_public_id')`).Scan(&indexCount); err != nil {
		t.Fatalf("inspect api_tokens indexes: %v", err)
	}
	if indexCount != 3 {
		t.Errorf("api_tokens canonical indexes = %d, want 3", indexCount)
	}
}

func TestInitSchemaRenamesLegacySchedulerHistoryColumnsInPlace(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `CREATE TABLE scheduler_history (
		id TEXT PRIMARY KEY, task_id TEXT NOT NULL, ran_at DATETIME NOT NULL,
		finished_at DATETIME, success INTEGER NOT NULL DEFAULT 0, error TEXT)`); err != nil {
		t.Fatalf("create legacy scheduler_history schema: %v", err)
	}
	if _, err := db.ExecWithTimeout(ctx, TimeoutMigration, `INSERT INTO scheduler_history(id, task_id, ran_at, finished_at, success, error)
		VALUES ('legacy-row-id', 'backup_daily', '2026-01-02 03:04:05', '2026-01-02 03:04:06', 1, '')`); err != nil {
		t.Fatalf("insert legacy scheduler history: %v", err)
	}
	if err := initServerSchema(ctx, db); err != nil {
		t.Fatalf("migrate legacy scheduler history: %v", err)
	}
	columns, err := tableColumns(ctx, db, "scheduler_history")
	if err != nil {
		t.Fatalf("inspect migrated scheduler_history columns: %v", err)
	}
	for _, column := range []string{"id", "task_id", "started_at", "finished_at", "status", "error", "duration_ms"} {
		if _, ok := columns[column]; !ok {
			t.Errorf("migrated scheduler_history schema is missing canonical column %q", column)
		}
	}
	if _, ok := columns["ran_at"]; ok {
		t.Error("migrated scheduler_history schema retains ran_at")
	}
	var id, status, started string
	var duration int64
	if err := db.QueryRow(ctx, "SELECT id, status, started_at, duration_ms FROM scheduler_history").Scan(&id, &status, &started, &duration); err != nil {
		t.Fatalf("read migrated scheduler history: %v", err)
	}
	if id != "legacy-row-id" || status != "success" || started != "2026-01-02T03:04:05Z" || duration < 900 || duration > 1100 {
		t.Errorf("migrated history = (%q, %q, %q, %d ms), want preserved id/start, success, and about 1000 ms", id, status, started, duration)
	}
	if err := initServerSchema(ctx, db); err != nil {
		t.Fatalf("repeat legacy scheduler history migration: %v", err)
	}
}

func TestInitSchemaPreservesLegacyOwnerTokenKeysAndAddsPublicIDs(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()
	for _, statement := range []string{
		`CREATE TABLE owners (id TEXT PRIMARY KEY, created_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL)`,
		`CREATE TABLE api_tokens (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, token_hash TEXT UNIQUE NOT NULL, token_prefix TEXT NOT NULL, active INTEGER DEFAULT 1, expires_at INTEGER, created_at INTEGER, owner_id TEXT, kind TEXT NOT NULL, token_enc TEXT NOT NULL, rotated_at INTEGER, last_used_at INTEGER, revoked_at INTEGER, revoked_reason TEXT)`,
		`CREATE TABLE token_references (id INTEGER PRIMARY KEY, token_id INTEGER NOT NULL REFERENCES api_tokens(id))`,
		`INSERT INTO owners(id,created_at,last_seen_at) VALUES ('owner-1',1,1)`,
		`INSERT INTO api_tokens(id,name,token_hash,token_prefix,active,expires_at,created_at,owner_id,kind,token_enc) VALUES (7,'legacy','hash-1','own_12345678',1,NULL,10,'owner-1','linked','ciphertext-1')`,
		`INSERT INTO api_tokens(id,name,token_hash,token_prefix,active,expires_at,created_at,owner_id,kind,token_enc) VALUES (8,'primary','hash-2','own_87654321',1,NULL,10,'owner-1','primary','primary-ciphertext')`,
		`INSERT INTO token_references(id,token_id) VALUES (1,7)`,
	} {
		if _, err := db.Exec(ctx, statement); err != nil {
			t.Fatalf("prepare legacy token schema: %v; statement=%s", err, statement)
		}
	}
	if err := initServerSchema(ctx, db); err != nil {
		t.Fatalf("migrate legacy token schema: %v", err)
	}
	var databaseID int64
	var publicID, tokenHash, tokenPrefix, tokenLast4, encrypted, scope string
	if err := db.QueryRow(ctx, `SELECT id,public_id,token_hash,token_prefix,token_last4,token_enc,scope FROM api_tokens WHERE id=7`).Scan(&databaseID, &publicID, &tokenHash, &tokenPrefix, &tokenLast4, &encrypted, &scope); err != nil {
		t.Fatalf("read migrated token: %v", err)
	}
	parsed, err := uuid.Parse(publicID)
	if err != nil || parsed.Version() != 7 {
		t.Fatalf("public token id = %q, want UUIDv7 (parse error %v)", publicID, err)
	}
	if databaseID != 7 || tokenHash != "hash-1" || tokenPrefix != "own_12345678" || tokenLast4 != "" || encrypted != "ciphertext-1" || scope != "read-write" {
		t.Fatalf("migrated token lost legacy data: id=%d hash=%q prefix=%q last4=%q ciphertext=%q scope=%q", databaseID, tokenHash, tokenPrefix, tokenLast4, encrypted, scope)
	}
	if err := db.QueryRow(ctx, `SELECT scope FROM api_tokens WHERE id=8`).Scan(&scope); err != nil || scope != "global" {
		t.Fatalf("migrated primary scope = %q, error=%v; want global", scope, err)
	}
	var referencedID int64
	if err := db.QueryRow(ctx, `SELECT t.id FROM token_references r JOIN api_tokens t ON t.id=r.token_id WHERE r.id=1`).Scan(&referencedID); err != nil || referencedID != 7 {
		t.Fatalf("legacy foreign-key reference = %d, error=%v", referencedID, err)
	}
	columns, err := tableColumns(ctx, db, "api_tokens")
	if err != nil {
		t.Fatalf("inspect migrated token columns: %v", err)
	}
	if !strings.Contains(strings.ToUpper(columns["id"]), "INT") || columns["public_id"] == "" {
		t.Fatalf("legacy key migration changed id type or omitted public_id: id=%q public_id=%q", columns["id"], columns["public_id"])
	}
	if _, exists := columns["legacy_id"]; exists {
		t.Fatal("legacy key migration renamed id to legacy_id")
	}
	publicIDColumn, err := OwnerTokenPublicIDColumn(ctx, db)
	if err != nil || publicIDColumn != "public_id" {
		t.Fatalf("OwnerTokenPublicIDColumn() = %q, %v; want public_id", publicIDColumn, err)
	}
	if err := initServerSchema(ctx, db); err != nil {
		t.Fatalf("repeat owner-token schema migration: %v", err)
	}
}

// --- RemoteDBConfig ---

// --- GetSupportedDrivers / IsRemoteDriver ---

// --- MigrationManager (source = in-memory SQLite, no real remote) ---

// --- convertSchema ---

// --- MixedModeManager ---

// --- MixedDB methods ---

// --- RemoteDB direct construction (no network) ---

// --- connectDatabase error path for libsql (no network) ---

func TestConnectDatabase_LibSQL_EmptyDSN(t *testing.T) {
	dir := t.TempDir()
	dm := &DatabaseManager{dataDir: dir}
	cfg := &DatabaseConfig{Driver: "libsql", DSN: ""}
	_, err := dm.connectDatabase(cfg, "test.db")
	if err == nil {
		t.Error("expected error for libsql with empty DSN")
	}
}

// --- MigrationProgress struct fields ---

// --- MixedDB.Close idempotent ---

func TestCleanupExpiredAPITokensRetainsExpiredOwnerTokens(t *testing.T) {
	db := newInMemoryDB(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `CREATE TABLE api_tokens (id INTEGER PRIMARY KEY, expires_at DATETIME)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO api_tokens (expires_at) VALUES (datetime('now', '-1 day')), (datetime('now', '+1 day')), (NULL)`); err != nil {
		t.Fatal(err)
	}

	removed, err := db.CleanupExpiredAPITokens(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("removed = %d, want 0", removed)
	}
	var remaining int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM api_tokens`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 3 {
		t.Fatalf("remaining = %d, want 3", remaining)
	}
}
