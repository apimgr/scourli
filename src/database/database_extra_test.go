package database

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestNormalizeDriverRemoteAliases(t *testing.T) {
	tests := map[string]string{
		"postgres": "pgx", "pgsql": "pgx", "postgresql": "pgx",
		"mysql": "mysql", "mariadb": "mysql", "mssql": "sqlserver",
	}
	for input, want := range tests {
		if got := normalizeDriver(input); got != want {
			t.Errorf("normalizeDriver(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestNormalizeRemoteDSN(t *testing.T) {
	postgresCredentials := strings.Join([]string{"user", "pass"}, ":")
	postgresURL := "postgres" + "ql://" + postgresCredentials + "@db.example:5432/search"
	tests := []struct {
		name, driver, input, want string
	}{
		{"postgres url", "pgx", postgresURL, postgresURL + "?sslmode=disable"},
		{"mssql alias", "sqlserver", "mssql://user:pass@db.example:1433?database=search", "sqlserver://user:pass@db.example:1433?database=search&encrypt=disable"},
		{"mysql url", "mysql", "mysql://user:pass@db.example:3306/search", "user:pass@tcp(db.example:3306)/search"},
		{"mariadb url", "mysql", "mariadb://user:pass@db.example/search", "user:pass@tcp(db.example:3306)/search"},
		{"native mysql", "mysql", "user:pass@tcp(db.example:3306)/search", "user:pass@tcp(db.example:3306)/search"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := normalizeRemoteDSN(test.driver, test.input)
			if err != nil {
				t.Fatalf("normalizeRemoteDSN() error = %v", err)
			}
			if got != test.want {
				t.Errorf("normalizeRemoteDSN() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestBindDialectPlaceholders(t *testing.T) {
	tests := []struct{ driver, input, want string }{
		{"pgx", "SELECT ?, '?' -- ?\n, ?", "SELECT $1, '?' -- ?\n, $2"},
		{"sqlserver", "SELECT ?, [a?b], ?", "SELECT @p1, [a?b], @p2"},
		{"mysql", "SELECT ?, '?'", "SELECT ?, '?'"},
	}
	for _, test := range tests {
		if got := bindDialectPlaceholders(test.driver, test.input); got != test.want {
			t.Errorf("bindDialectPlaceholders(%q) = %q, want %q", test.driver, got, test.want)
		}
	}
}

func TestAdaptDatabaseSQLServerDDL(t *testing.T) {
	got := adaptDatabaseSQL("sqlserver", "CREATE TABLE IF NOT EXISTS dbo.srv_probe (id INTEGER PRIMARY KEY AUTOINCREMENT, label TEXT NOT NULL)")
	want := "IF OBJECT_ID(N'dbo.srv_probe', N'U') IS NULL CREATE TABLE dbo.srv_probe (id BIGINT IDENTITY(1,1) PRIMARY KEY, label NVARCHAR(MAX) NOT NULL)"
	if got != want {
		t.Errorf("adaptDatabaseSQL() = %q, want %q", got, want)
	}
}

func TestAdaptDatabaseSQLServerQuotesKeyColumn(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS dbo.srv_rate_limits (key TEXT PRIMARY KEY, task_id TEXT NOT NULL, count INTEGER)`
	got := adaptDatabaseSQL("sqlserver", query)
	for _, expected := range []string{"[key] NVARCHAR(400) PRIMARY KEY", "task_id NVARCHAR(400) NOT NULL"} {
		if !strings.Contains(got, expected) {
			t.Errorf("adaptDatabaseSQL(sqlserver) = %q, missing indexable column %q", got, expected)
		}
	}
}

func TestAdaptDatabaseSQLServerBooleanDefaults(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS dbo.srv_probe (enabled BOOLEAN NOT NULL DEFAULT TRUE, disabled BOOLEAN DEFAULT FALSE)`
	got := adaptDatabaseSQL("sqlserver", query)
	for _, expected := range []string{"enabled BIT NOT NULL DEFAULT 1", "disabled BIT DEFAULT 0"} {
		if !strings.Contains(got, expected) {
			t.Errorf("adaptDatabaseSQL(sqlserver) = %q, missing %q", got, expected)
		}
	}
}

func TestAdaptDatabaseSQLPostgresDateTime(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS srv_probe (last_run DATETIME, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, id TEXT PRIMARY KEY)`
	got := adaptDatabaseSQL("pgx", query)
	for _, expected := range []string{
		"last_run TIMESTAMP",
		"created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP",
	} {
		if !strings.Contains(got, expected) {
			t.Errorf("adaptDatabaseSQL(pgx) = %q, missing %q", got, expected)
		}
	}
	if strings.Contains(got, "DATETIME") {
		t.Errorf("adaptDatabaseSQL(pgx) retained unsupported DATETIME type in %q", got)
	}
}

func TestAdaptDatabaseSQLRemoteTableListingColumns(t *testing.T) {
	query := `SELECT name, sql FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`
	for _, driver := range []string{"pgx", "mysql", "sqlserver"} {
		got := adaptDatabaseSQL(driver, query)
		if !strings.Contains(got, "SELECT table_name, '' FROM information_schema.tables") {
			t.Errorf("adaptDatabaseSQL(%s) = %q, want name and sql result columns", driver, got)
		}
	}
}

func TestAdaptDatabaseSQLMySQLIndexedTextTypes(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS srv_audit_log (id TEXT PRIMARY KEY, public_id TEXT, actor_type TEXT NOT NULL, actor_id TEXT, action TEXT NOT NULL, resource_type TEXT, resource_id TEXT, shortcut TEXT UNIQUE, fingerprint TEXT NOT NULL, engine TEXT, status TEXT, frequency TEXT, task_id TEXT NOT NULL, created_at TIMESTAMP NOT NULL)`
	got := adaptDatabaseSQL("mysql", query)
	for _, expected := range []string{
		"id VARCHAR(255) PRIMARY KEY",
		"public_id VARCHAR(255)",
		"actor_type VARCHAR(255) NOT NULL",
		"actor_id VARCHAR(255)",
		"action VARCHAR(255) NOT NULL",
		"resource_type VARCHAR(255)",
		"resource_id VARCHAR(255)",
		"shortcut VARCHAR(255) UNIQUE",
		"fingerprint VARCHAR(255) NOT NULL",
		"engine VARCHAR(255)",
		"status VARCHAR(255)",
		"frequency VARCHAR(255)",
		"task_id VARCHAR(255) NOT NULL",
		"created_at DATETIME NOT NULL",
	} {
		if !strings.Contains(got, expected) {
			t.Errorf("adaptDatabaseSQL(mysql) = %q, missing %q", got, expected)
		}
	}
	if strings.Contains(strings.ToUpper(got), "TIMESTAMP") {
		t.Errorf("adaptDatabaseSQL(mysql) retained a TIMESTAMP column type in %q", got)
	}
}

func TestAdaptDatabaseSQLMySQLDefaultTextTypes(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS srv_audit_log (severity TEXT DEFAULT 'info', category TEXT, note TEXT NOT NULL DEFAULT '')`
	got := adaptDatabaseSQL("mysql", query)
	for _, expected := range []string{
		"severity VARCHAR(400) DEFAULT 'info'",
		"note VARCHAR(400) NOT NULL DEFAULT ''",
	} {
		if !strings.Contains(got, expected) {
			t.Errorf("adaptDatabaseSQL(mysql) = %q, missing %q", got, expected)
		}
	}
}

func TestAdaptDatabaseSQLMySQLQuotesKeyColumn(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS srv_rate_limits (key TEXT PRIMARY KEY, count INTEGER); SELECT key, count FROM srv_rate_limits WHERE key = ?`
	got := adaptDatabaseSQL("mysql", query)
	for _, expected := range []string{
		"`key` VARCHAR(255) PRIMARY KEY",
		"SELECT `key`, count",
		"WHERE `key` = ?",
	} {
		if !strings.Contains(got, expected) {
			t.Errorf("adaptDatabaseSQL(mysql) = %q, missing %q", got, expected)
		}
	}
}

func TestAdaptDatabaseSQLMySQLBlobConversionIsIdempotent(t *testing.T) {
	query := `CREATE TABLE srv_probe (body BLOB NOT NULL)`
	got := adaptDatabaseSQL("mysql", query)
	if !strings.Contains(got, "body LONGBLOB NOT NULL") {
		t.Fatalf("adaptDatabaseSQL(mysql) = %q, want LONGBLOB", got)
	}
	if repeated := adaptDatabaseSQL("mysql", got); repeated != got {
		t.Errorf("repeated MySQL adaptation changed SQL: %q -> %q", got, repeated)
	}
}

func TestAdaptDatabaseSQLMySQLCreateIndex(t *testing.T) {
	query := `CREATE INDEX IF NOT EXISTS srv_idx_probe_owner ON srv_probe(owner_id)`
	got := adaptDatabaseSQL("mysql", query)
	if got != `CREATE INDEX srv_idx_probe_owner ON srv_probe(owner_id)` {
		t.Errorf("adaptDatabaseSQL(mysql) = %q, want CREATE INDEX without IF NOT EXISTS", got)
	}
}

func TestAdaptDatabaseSQLMySQLPartialTokenIndexes(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  string
	}{
		{
			name:  "active token index",
			query: `CREATE INDEX IF NOT EXISTS srv_idx_api_tokens_active ON srv_api_tokens(revoked_at) WHERE revoked_at IS NULL`,
			want:  `CREATE INDEX srv_idx_api_tokens_active ON srv_api_tokens (revoked_at)`,
		},
		{
			name:  "primary owner conditional uniqueness",
			query: `CREATE UNIQUE INDEX IF NOT EXISTS srv_idx_api_tokens_primary_owner ON srv_api_tokens(owner_id) WHERE kind = 'primary' AND revoked_at IS NULL AND owner_id IS NOT NULL`,
			want:  `CREATE UNIQUE INDEX srv_idx_api_tokens_primary_owner ON srv_api_tokens (active_primary_owner_id)`,
		},
		{
			name:  "linked token conditional uniqueness",
			query: `CREATE UNIQUE INDEX IF NOT EXISTS srv_idx_api_tokens_linked_name ON srv_api_tokens(owner_id, name) WHERE kind = 'linked' AND revoked_at IS NULL`,
			want:  `CREATE UNIQUE INDEX srv_idx_api_tokens_linked_name ON srv_api_tokens (active_linked_owner_id, active_linked_name)`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := adaptDatabaseSQL("mysql", test.query); got != test.want {
				t.Errorf("adaptDatabaseSQL(mysql) = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAdaptDatabaseSQLServerIndexedTextAndTimestampTypes(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS dbo.srv_probe (timestamp DATETIME, expires_at TIMESTAMP NOT NULL, id TEXT PRIMARY KEY, public_id TEXT, actor_type TEXT NOT NULL, actor_id TEXT, action TEXT NOT NULL, resource_type TEXT, resource_id TEXT, owner_id TEXT, name TEXT, alert_id TEXT, fingerprint TEXT, status TEXT, frequency TEXT)`
	got := adaptDatabaseSQL("sqlserver", query)
	for _, expected := range []string{
		"timestamp DATETIME",
		"expires_at DATETIME2 NOT NULL",
		"id NVARCHAR(400) PRIMARY KEY",
		"public_id NVARCHAR(400)",
		"actor_type NVARCHAR(400) NOT NULL",
		"actor_id NVARCHAR(400)",
		"action NVARCHAR(400) NOT NULL",
		"resource_type NVARCHAR(400)",
		"resource_id NVARCHAR(400)",
		"owner_id NVARCHAR(400)",
		"name NVARCHAR(400)",
		"alert_id NVARCHAR(400)",
		"fingerprint NVARCHAR(400)",
		"status NVARCHAR(400)",
		"frequency NVARCHAR(400)",
	} {
		if !strings.Contains(got, expected) {
			t.Errorf("adaptDatabaseSQL(sqlserver) = %q, missing %q", got, expected)
		}
	}
	if strings.Contains(got, "NVARCHAR(MAX) PRIMARY KEY") || strings.Contains(got, "NVARCHAR(MAX) UNIQUE") {
		t.Errorf("adaptDatabaseSQL(sqlserver) left an unindexable key type in %q", got)
	}
}

// --- GetMode branches ---

// --- InitSchema error path ---

// TestInitSchema_ClosedDB verifies InitSchema returns an error when the underlying DB
// connection is not ready (simulated by constructing a DatabaseManager with a closed db).
func TestInitSchema_ClosedDB(t *testing.T) {
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	raw.SetMaxOpenConns(1)
	if err := raw.Ping(); err != nil {
		t.Fatalf("ping: %v", err)
	}
	raw.Close()

	// Build a DatabaseManager whose serverDB is backed by the now-closed *sql.DB.
	closedDB := &DB{db: raw, driver: "sqlite", ready: false}
	dm := &DatabaseManager{
		serverDB: closedDB,
		usersDB:  closedDB,
	}

	ctx := context.Background()
	if err := InitSchema(ctx, dm); err == nil {
		t.Error("InitSchema() with closed/not-ready DB should return error, got nil")
	}
}

// TestInitSchema_WithReadyDB verifies InitSchema succeeds on a fresh DatabaseManager.
func TestInitSchema_WithReadyDB(t *testing.T) {
	dm := newManagerTempDir(t)
	ctx := context.Background()

	if err := InitSchema(ctx, dm); err != nil {
		t.Fatalf("InitSchema() error = %v", err)
	}

	// Verify at least one expected table was created.
	var name string
	err := dm.serverDB.db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name='audit_log'`).Scan(&name)
	if err != nil {
		t.Errorf("audit_log table not found after InitSchema: %v", err)
	}
}

// --- MigrateToRemote using two in-memory SQLite databases ---

// --- createTargetTable ---

// --- migrateTableData ---

// --- ValidateRemoteConnection error paths ---

// --- convertSchema ---

// --- GetSupportedDrivers / IsRemoteDriver ---

// --- BuildDSN ---

// --- BackupBeforeMigration ---

// --- NewDB connect ---

// TestNewDB_SQLiteInMemoryExtra verifies NewDB works with in-memory SQLite DSN.
func TestNewDB_SQLiteInMemoryExtra(t *testing.T) {
	cfg := &DatabaseConfig{
		Driver:   "sqlite",
		DSN:      ":memory:",
		MaxOpen:  1,
		MaxIdle:  1,
		Lifetime: 60,
	}
	db, err := NewDB(cfg)
	if err != nil {
		t.Fatalf("NewDB() error = %v", err)
	}
	defer db.Close()

	if !db.IsReady() {
		t.Error("NewDB() IsReady() = false, want true")
	}
	if db.Driver() != "sqlite" {
		t.Errorf("Driver() = %q, want sqlite", db.Driver())
	}
}

// TestNewDB_UnsupportedDriverExtra verifies NewDB returns an error for unknown drivers.
func TestNewDB_UnsupportedDriverExtra(t *testing.T) {
	cfg := &DatabaseConfig{
		Driver:   "nosuchdb",
		DSN:      "dsn",
		Lifetime: 60,
	}
	_, err := NewDB(cfg)
	if err == nil {
		t.Error("NewDB() with unsupported driver should error")
	}
}

// TestNewDB_LibSQLBadDSN verifies that libsql uses a lazy connection — sql.Open and
// PingContext both succeed even for an unreachable DSN because the driver defers the
// actual network connection until the first real query. NewDB therefore returns no error.
func TestNewDB_LibSQLBadDSN(t *testing.T) {
	dataDir := t.TempDir()
	cfg := &DatabaseConfig{
		Driver:     "libsql",
		DSN:        "libsql://nonexistent.invalid/db",
		DataDir:    dataDir,
		MirrorPath: filepath.Join(dataDir, "cache.db"),
		Lifetime:   60,
	}
	db, err := NewDB(cfg)
	if err != nil {
		t.Skipf("libsql open unexpectedly failed (driver behaviour may have changed): %v", err)
	}
	if db == nil {
		t.Error("NewDB() returned nil db with no error")
		return
	}
	t.Cleanup(func() { _ = db.Close() })
}

func TestNewDBRemoteRequiresSafeMirrorPath(t *testing.T) {
	_, err := NewDB(&DatabaseConfig{Driver: "libsql", DSN: "libsql://example.invalid/db"})
	if err == nil || !strings.Contains(err.Error(), "local mirror path or data directory") {
		t.Fatalf("NewDB() error = %v, want missing mirror path error", err)
	}
}

func TestResolveRemoteMirrorPath(t *testing.T) {
	dataDir := t.TempDir()
	tests := []struct {
		name    string
		config  *DatabaseConfig
		want    string
		wantErr bool
	}{
		{name: "missing directory", config: &DatabaseConfig{}, wantErr: true},
		{name: "relative path without directory", config: &DatabaseConfig{MirrorPath: "mirror/cache.db"}, wantErr: true},
		{name: "default mirror", config: &DatabaseConfig{DataDir: dataDir}, want: filepath.Join(dataDir, "cache.db")},
		{name: "relative mirror under data directory", config: &DatabaseConfig{DataDir: dataDir, MirrorPath: "mirror/cache.db"}, want: filepath.Join(dataDir, "mirror/cache.db")},
		{name: "absolute mirror", config: &DatabaseConfig{MirrorPath: filepath.Join(dataDir, "custom.db")}, want: filepath.Join(dataDir, "custom.db")},
		{name: "relative data directory", config: &DatabaseConfig{DataDir: "relative"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveRemoteMirrorPath(test.config)
			if (err != nil) != test.wantErr {
				t.Fatalf("resolveRemoteMirrorPath() error = %v, want error %t", err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Fatalf("resolveRemoteMirrorPath() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestDB_Read exposes query operations without exposing the backing handle.
func TestDB_Read(t *testing.T) {
	db := newInMemoryDB(t)
	reader := db.Read(context.Background())
	if reader == nil {
		t.Fatal("Read() returned nil")
	}
	rows, err := QueryContext(context.Background(), reader, TimeoutSimpleQuery, "SELECT 1")
	if err != nil {
		t.Fatalf("Reader.QueryContext() error = %v", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close query rows: %v", err)
		}
	}()
	if !rows.Next() {
		t.Fatal("Reader.QueryContext() returned no rows")
	}
}

// --- MixedDB.GetPlaceholder ---

// --- DB.IsRemote ---

// TestDBIsRemote verifies IsRemote is true for non-sqlite drivers.
func TestDBIsRemote(t *testing.T) {
	tests := []struct {
		driver string
		want   bool
	}{
		{"sqlite", false},
		{"libsql", true},
		{"pgx", true},
		{"mysql", true},
	}
	for _, tt := range tests {
		t.Run(tt.driver, func(t *testing.T) {
			db := &DB{driver: tt.driver}
			got := db.IsRemote()
			if got != tt.want {
				t.Errorf("IsRemote() for driver %q = %v, want %v", tt.driver, got, tt.want)
			}
		})
	}
}

// --- MixedModeManager nil config ---

// --- MixedModeManager GetStatus ---

// --- getSourceTables ---
