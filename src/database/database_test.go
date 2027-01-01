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
		{"pgsql", "pgx"},
		{"postgresql", "pgx"},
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
		"server_state",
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
	stateColumns, err := tableColumns(ctx, dm.ServerDB(), "server_state")
	if err != nil {
		t.Fatalf("inspect server_state columns: %v", err)
	}
	for _, column := range []string{"key", "value", "updated_at"} {
		if _, ok := stateColumns[column]; !ok {
			t.Errorf("fresh server_state schema is missing column %q", column)
		}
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

func TestConnectDatabase_LibSQL_EmptyDSN(t *testing.T) {
	dir := t.TempDir()
	dm := &DatabaseManager{dataDir: dir}
	cfg := &DatabaseConfig{Driver: "libsql", DSN: ""}
	_, err := dm.connectDatabase(cfg, "test.db")
	if err == nil {
		t.Error("expected error for libsql with empty DSN")
	}
}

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
