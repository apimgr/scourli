//go:build dbcompat

package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDatabaseCompatibility(t *testing.T) {
	driver := strings.ToLower(strings.TrimSpace(os.Getenv("SCOURLI_DATABASE_COMPAT_DRIVER")))
	dsn := strings.TrimSpace(os.Getenv("SCOURLI_DATABASE_COMPAT_DSN"))
	if driver == "" {
		t.Fatal("SCOURLI_DATABASE_COMPAT_DRIVER is required")
	}
	if driver != "sqlite" && dsn == "" {
		t.Fatal("SCOURLI_DATABASE_COMPAT_DSN is required for remote databases")
	}

	dataDir := filepath.Join(os.TempDir(), "database-compat", driver)
	manager, err := NewDatabaseManager(&DatabaseConfig{
		Driver:     driver,
		DSN:        dsn,
		DataDir:    dataDir,
		MirrorPath: filepath.Join(dataDir, "mirror.db"),
		MaxOpen:    5,
		MaxIdle:    2,
		Lifetime:   60,
	})
	if err != nil {
		t.Fatalf("open %s database: %v", driver, err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close %s database: %v", driver, err)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := InitSchema(ctx, manager); err != nil {
		t.Fatalf("initialize %s schema: %v", driver, err)
	}
	db := manager.ServerDB()
	raw := db.db
	if db.remoteDB != nil {
		raw = db.remoteDB
	}

	secretTable := ServerTableName(db, "app_secrets")
	secretColumns := compatibilityColumnTypes(t, ctx, raw, driver, secretTable)
	if !compatibilityTextType(driver, secretColumns["updated_at"]) {
		t.Fatalf("%s app_secrets.updated_at type = %q, want a text type", driver, secretColumns["updated_at"])
	}

	probeTable := ServerTableName(db, "compatibility_probe")
	createProbe := adaptDatabaseSQL(driver, "CREATE TABLE IF NOT EXISTS "+probeTable+" (id TEXT PRIMARY KEY, epoch_seconds INTEGER NOT NULL, timestamp_value DATETIME NOT NULL)")
	if _, err := raw.ExecContext(ctx, createProbe); err != nil {
		t.Fatalf("create %s compatibility probe: %v", driver, err)
	}
	probeColumns := compatibilityColumnTypes(t, ctx, raw, driver, probeTable)
	if !compatibilityIntegerType(driver, probeColumns["epoch_seconds"]) {
		t.Fatalf("%s epoch_seconds type = %q, want its mapped signed 64-bit type", driver, probeColumns["epoch_seconds"])
	}
	if !compatibilityDateTimeType(driver, probeColumns["timestamp_value"]) {
		t.Fatalf("%s timestamp_value type = %q, want its mapped date/time type", driver, probeColumns["timestamp_value"])
	}
	if driver == "mysql" && strings.Contains(strings.ToUpper(probeColumns["timestamp_value"]), "TIMESTAMP") {
		t.Fatalf("MySQL/MariaDB timestamp_value must use DATETIME, got %q", probeColumns["timestamp_value"])
	}

	seconds := []int64{2147483647, 2147483648, 2208988800, 253402300799}
	insertProbe := adaptDatabaseSQL(driver, "INSERT INTO "+probeTable+" (id, epoch_seconds, timestamp_value) VALUES (?, ?, ?)")
	selectProbe := adaptDatabaseSQL(driver, "SELECT epoch_seconds, timestamp_value FROM "+probeTable+" WHERE id = ?")
	for index, unixSeconds := range seconds {
		id := fmt.Sprintf("compat-%d", unixSeconds)
		wantTime := time.Unix(unixSeconds, 0).UTC()
		if _, err := raw.ExecContext(ctx, insertProbe, id, unixSeconds, wantTime); err != nil {
			t.Fatalf("%s bind epoch %d and date/time: %v", driver, unixSeconds, err)
		}
		var gotSeconds int64
		var rawTime any
		if err := raw.QueryRowContext(ctx, selectProbe, id).Scan(&gotSeconds, &rawTime); err != nil {
			t.Fatalf("%s read epoch %d and date/time: %v", driver, unixSeconds, err)
		}
		if gotSeconds != unixSeconds {
			t.Fatalf("%s epoch round trip = %d, want %d", driver, gotSeconds, unixSeconds)
		}
		gotTime, err := parseCompatibilityDateTime(rawTime)
		if err != nil {
			t.Fatalf("%s parse date/time for epoch %d: %v", driver, unixSeconds, err)
		}
		if !gotTime.Equal(wantTime) {
			t.Fatalf("%s date/time round trip = %s, want %s", driver, gotTime.Format(time.RFC3339Nano), wantTime.Format(time.RFC3339Nano))
		}
		if index == len(seconds)-1 && wantTime.Format(time.RFC3339) != "9999-12-31T23:59:59Z" {
			t.Fatalf("maximum compatibility date = %s", wantTime.Format(time.RFC3339))
		}
	}

	insertSecret := adaptDatabaseSQL(driver, "INSERT INTO "+secretTable+" (name, value, updated_at) VALUES (?, ?, ?)")
	selectSecret := adaptDatabaseSQL(driver, "SELECT updated_at FROM "+secretTable+" WHERE name = ?")
	for _, unixSeconds := range seconds {
		wantTime := time.Unix(unixSeconds, 0).UTC()
		wantText := wantTime.Format(time.RFC3339)
		name := fmt.Sprintf("compatibility-timestamp-%d", unixSeconds)
		if _, err := raw.ExecContext(ctx, insertSecret, name, "compatibility-test-value", wantText); err != nil {
			t.Fatalf("%s bind schema text timestamp %s: %v", driver, wantText, err)
		}
		var stored sql.NullString
		if err := raw.QueryRowContext(ctx, selectSecret, name).Scan(&stored); err != nil {
			t.Fatalf("%s read schema text timestamp %s: %v", driver, wantText, err)
		}
		if !stored.Valid || stored.String != wantText {
			t.Fatalf("%s schema text timestamp = %q, want %q", driver, stored.String, wantText)
		}
		parsed, err := parseSecretTimestamp(stored)
		if err != nil {
			t.Fatalf("%s application timestamp parser rejected %q: %v", driver, stored.String, err)
		}
		if !parsed.Equal(wantTime) {
			t.Fatalf("%s application timestamp parser returned %s, want %s", driver, parsed.Format(time.RFC3339Nano), wantTime.Format(time.RFC3339Nano))
		}
	}
}

func compatibilityColumnTypes(t *testing.T, ctx context.Context, db *sql.DB, driver, table string) map[string]string {
	t.Helper()
	query := adaptDatabaseSQL(driver, "PRAGMA table_info("+table+")")
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		t.Fatalf("inspect %s.%s column types: %v", driver, table, err)
	}
	defer rows.Close()
	columns := make(map[string]string)
	for rows.Next() {
		var ordinal, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&ordinal, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			t.Fatalf("scan %s.%s column type: %v", driver, table, err)
		}
		columns[name] = strings.ToLower(strings.TrimSpace(dataType))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s.%s column types: %v", driver, table, err)
	}
	return columns
}

func compatibilityTextType(driver, dataType string) bool {
	dataType = strings.ToLower(strings.TrimSpace(dataType))
	switch driver {
	case "sqlite", "libsql":
		return dataType == "text"
	case "pgx":
		return dataType == "text"
	case "mysql":
		return strings.HasPrefix(dataType, "varchar") || dataType == "text"
	case "sqlserver":
		return strings.HasPrefix(dataType, "nvarchar") || strings.HasPrefix(dataType, "varchar")
	default:
		return false
	}
}

func compatibilityIntegerType(driver, dataType string) bool {
	dataType = strings.ToLower(strings.TrimSpace(dataType))
	if driver == "sqlite" || driver == "libsql" {
		return dataType == "integer"
	}
	return strings.HasPrefix(dataType, "bigint")
}

func compatibilityDateTimeType(driver, dataType string) bool {
	dataType = strings.ToLower(strings.TrimSpace(dataType))
	switch driver {
	case "pgx":
		return strings.Contains(dataType, "timestamp without time zone")
	case "mysql":
		return dataType == "datetime"
	case "sqlite", "libsql", "sqlserver":
		return dataType == "datetime"
	default:
		return false
	}
}

func parseCompatibilityDateTime(value any) (time.Time, error) {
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
	return time.Time{}, fmt.Errorf("unsupported timestamp format %q", text)
}
