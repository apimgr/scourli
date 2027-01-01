package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	mssql "github.com/microsoft/go-mssqldb"
)

func TestPART10QueryTimeoutDefaults(t *testing.T) {
	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{name: "simple select", got: TimeoutSimpleQuery, want: 5 * time.Second},
		{name: "complex select", got: TimeoutComplexQuery, want: 15 * time.Second},
		{name: "write", got: TimeoutWrite, want: 10 * time.Second},
		{name: "transaction", got: TimeoutTransaction, want: 30 * time.Second},
		{name: "bulk", got: TimeoutBulk, want: 60 * time.Second},
		{name: "database operation", got: TimeoutDatabaseOperation, want: 5 * time.Minute},
		{name: "report", got: TimeoutReport, want: 2 * time.Minute},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.got != test.want {
				t.Fatalf("timeout = %s, want %s", test.got, test.want)
			}
		})
	}
}

func TestPART10ReadTimeoutIncludesMirrorRouting(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	driverName := fmt.Sprintf("scourli-query-timeout-%d", time.Now().UnixNano())
	sql.Register(driverName, queryDeadlineDriver{release: release})
	handle, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	defer handle.Close()
	database := &DB{
		db:     handle,
		mirror: &localMirror{db: handle, maxAge: time.Hour},
		driver: "postgres",
		ready:  true,
	}

	assertDeadline := func(name string, run func() error) {
		t.Helper()
		finished := make(chan error, 1)
		go func() { finished <- run() }()
		select {
		case err := <-finished:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s error = %v, want context deadline exceeded", name, err)
			}
		case <-time.After(500 * time.Millisecond):
			releaseOnce.Do(func() { close(release) })
			<-finished
			t.Errorf("%s exceeded its timeout while checking mirror freshness", name)
		}
	}

	assertDeadline("QueryWithTimeout", func() error {
		rows, err := database.QueryWithTimeout(context.Background(), 30*time.Millisecond, "SELECT value FROM cache_meta")
		if rows != nil {
			_ = rows.Close()
		}
		return err
	})
	assertDeadline("QueryRowWithTimeout", func() error {
		return database.QueryRowWithTimeout(context.Background(), 30*time.Millisecond, "SELECT value FROM cache_meta").Scan(new(string))
	})
}

type queryDeadlineDriver struct {
	release <-chan struct{}
}

func (database queryDeadlineDriver) Open(string) (driver.Conn, error) {
	return queryDeadlineConn(database), nil
}

type queryDeadlineConn struct {
	release <-chan struct{}
}

func (connection queryDeadlineConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepared statements are not supported")
}

func (queryDeadlineConn) Close() error { return nil }

func (queryDeadlineConn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not supported")
}

func (connection queryDeadlineConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		<-connection.release
		return nil, errors.New("query was released without a deadline")
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPART10HandleQueryErrorContract(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "nil", err: nil, want: ""},
		{name: "timeout", err: context.DeadlineExceeded, want: "TIMEOUT: Request timed out"},
		{name: "not found", err: sql.ErrNoRows, want: "NOT_FOUND: Resource not found"},
		{name: "canceled", err: context.Canceled, want: "CANCELED: Request was canceled"},
		{name: "server error", err: errors.New("driver failure"), want: "SERVER_ERROR: Database error: driver failure"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := HandleQueryError(test.err)
			if test.want == "" {
				if got != nil {
					t.Fatalf("HandleQueryError(nil) = %v, want nil", got)
				}
				return
			}
			if got == nil || got.Error() != test.want {
				t.Fatalf("HandleQueryError() = %v, want %q", got, test.want)
			}
		})
	}
}

func TestPART10SQLiteBusyClassification(t *testing.T) {
	tests := []struct {
		message string
		want    bool
	}{
		{message: "SQLITE_BUSY", want: true},
		{message: "SQLITE_BUSY_SNAPSHOT", want: true},
		{message: "SQLITE_LOCKED_SHAREDCACHE", want: true},
		{message: "database is locked", want: true},
		{message: "constraint failed", want: false},
	}
	for _, test := range tests {
		t.Run(test.message, func(t *testing.T) {
			got := isSQLiteBusy(errors.New(test.message))
			if got != test.want {
				t.Fatalf("isSQLiteBusy(%q) = %t, want %t", test.message, got, test.want)
			}
		})
	}
}

func TestPART10DuplicateColumnClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "SQLite text", err: errors.New("duplicate column name: owner_id"), want: true},
		{name: "wrapped PostgreSQL code", err: fmt.Errorf("add column: %w", &pgconn.PgError{Code: "42701"}), want: true},
		{name: "wrapped MySQL number", err: fmt.Errorf("add column: %w", &mysqlDriver.MySQLError{Number: 1060}), want: true},
		{name: "wrapped SQL Server number", err: fmt.Errorf("add column: %w", mssql.Error{Number: 2705}), want: true},
		{name: "untyped remote code text", err: errors.New("SQLSTATE 42701"), want: false},
		{name: "unrelated already exists", err: errors.New("table already exists"), want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isColumnExistsError(test.err); got != test.want {
				t.Fatalf("isColumnExistsError(%T) = %t, want %t", test.err, got, test.want)
			}
		})
	}
}

func TestPART10SerializationFailureClassification(t *testing.T) {
	tests := []struct {
		message string
		want    bool
	}{
		{message: "SQLITE_BUSY", want: true},
		{message: "database is locked", want: true},
		{message: "40001 serialization_failure", want: true},
		{message: "1213 Deadlock found when trying to get lock", want: true},
		{message: "1205 deadlock victim", want: true},
		{message: "constraint failed", want: false},
	}
	for _, test := range tests {
		t.Run(test.message, func(t *testing.T) {
			if got := isSerializationError(errors.New(test.message)); got != test.want {
				t.Fatalf("isSerializationError(%q) = %t, want %t", test.message, got, test.want)
			}
		})
	}
}
