package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	mssql "github.com/microsoft/go-mssqldb"
)

// Query timeouts per AI.md PART 10 "Query Timeouts". Every query must run
// under one of these budgets; callers pick the class that matches the work.
const (
	// TimeoutSimpleQuery bounds a simple SELECT.
	TimeoutSimpleQuery = 5 * time.Second
	// TimeoutComplexQuery bounds a SELECT with JOINs.
	TimeoutComplexQuery = 15 * time.Second
	// TimeoutWrite bounds INSERT/UPDATE/DELETE.
	TimeoutWrite = 10 * time.Second
	// TimeoutBulk bounds bulk operations over large data sets.
	TimeoutBulk = 60 * time.Second
	// TimeoutDatabaseOperation bounds long database operations such as schema setup.
	TimeoutDatabaseOperation = 5 * time.Minute
	// TimeoutReport bounds aggregation/report queries.
	TimeoutReport = 2 * time.Minute
	// TimeoutTransaction bounds a whole remote transaction; SQLite writes use TimeoutWrite.
	TimeoutTransaction = 30 * time.Second
)

// TimedRows keeps a query deadline alive until the result stream is closed.
type TimedRows struct {
	*sql.Rows
	cancel   context.CancelFunc
	rowCount int64
	onDone   func(int64, error)
	once     sync.Once
}

// Next releases the context as soon as the stream reaches EOF.
func (rows *TimedRows) Next() bool {
	if rows.Rows.Next() {
		rows.rowCount++
		return true
	}
	rows.finish(rows.Err())
	return false
}

// Close closes the result stream and releases its timeout context.
func (rows *TimedRows) Close() error {
	err := rows.Rows.Close()
	rows.finish(err)
	return err
}

func (rows *TimedRows) finish(err error) {
	rows.once.Do(func() {
		if rows.cancel != nil {
			rows.cancel()
		}
		if rows.onDone != nil {
			rows.onDone(rows.rowCount, err)
		}
	})
}

// TimedRow keeps a query deadline alive until the single row is scanned.
type TimedRow struct {
	row      *sql.Row
	cancel   context.CancelFunc
	started  time.Time
	observe  func(time.Duration, error)
	diagnose func(int64, error)
	fallback func(error, ...any) error
}

type queryContextRunner interface {
	QueryContext(context.Context, string, ...any) (*TimedRows, error)
}

type queryRowContextRunner interface {
	QueryRowContext(context.Context, string, ...any) *TimedRow
}

type execContextRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// Scan reads the row and releases its timeout context.
func (row *TimedRow) Scan(dest ...any) error {
	if row.cancel != nil {
		defer row.cancel()
	}
	err := row.row.Scan(dest...)
	if err != nil && row.fallback != nil && isRemoteConnectionError(err) {
		err = row.fallback(err, dest...)
	}
	if row.observe != nil {
		row.observe(time.Since(row.started), err)
	}
	if row.diagnose != nil {
		count := int64(1)
		if errors.Is(err, sql.ErrNoRows) {
			count = 0
		}
		row.diagnose(count, err)
	}
	return err
}

// QueryContext executes a row query with a bounded context that remains active
// until the caller closes the returned result stream.
func QueryContext(ctx context.Context, db queryContextRunner, timeout time.Duration, query string, args ...any) (*TimedRows, error) {
	queryCtx, cancel := context.WithTimeout(ctx, timeout)
	rows, err := db.QueryContext(queryCtx, query, args...)
	if err != nil {
		cancel()
		return nil, err
	}
	rows.cancel = cancel
	return rows, nil
}

// QueryRowContext executes a single-row query with a bounded context. The
// context is released when Scan finishes, including when Scan returns an error.
func QueryRowContext(ctx context.Context, db queryRowContextRunner, timeout time.Duration, query string, args ...any) *TimedRow {
	queryCtx, cancel := context.WithTimeout(ctx, timeout)
	row := db.QueryRowContext(queryCtx, query, args...)
	row.cancel = cancel
	return row
}

// ExecContext executes a write with a bounded context.
func ExecContext(ctx context.Context, db execContextRunner, query string, args ...any) (sql.Result, error) {
	writeCtx, cancel := context.WithTimeout(ctx, TimeoutWrite)
	defer cancel()
	return db.ExecContext(writeCtx, query, args...)
}

// WithTransaction uses DB.Write's transaction budget: 10 seconds for SQLite
// and 30 seconds for remote drivers, rolling back on errors and panics.
func WithTransaction(ctx context.Context, db *DB, fn func(Tx) error) error {
	return db.Write(ctx, fn)
}

// HandleQueryError maps a database error onto the stable error codes from
// AI.md PART 10 "Handling Timeouts". The underlying error is wrapped only
// in the default branch so no driver detail leaks into client-facing text
// for the known cases.
func HandleQueryError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("TIMEOUT: Request timed out")
	case errors.Is(err, sql.ErrNoRows):
		return errors.New("NOT_FOUND: Resource not found")
	case errors.Is(err, context.Canceled):
		return errors.New("CANCELED: Request was canceled")
	default:
		return fmt.Errorf("SERVER_ERROR: Database error: %w", err)
	}
}

// WithSerializableRetry runs fn in a SERIALIZABLE transaction, retrying on
// serialization failures with a linear backoff.
// AI.md PART 10 "Retry on Serialization Failure".
func WithSerializableRetry(ctx context.Context, db *DB, maxRetries int, fn func(Tx) error) error {
	if db.Driver() == "sqlite" {
		return db.Write(ctx, fn)
	}
	ctx, cancel := context.WithTimeout(ctx, TimeoutTransaction)
	defer cancel()
	if maxRetries < 1 {
		maxRetries = 1
	}

	for attempt := 0; attempt < maxRetries; attempt++ {
		tx, err := db.beginTx(ctx, &sql.TxOptions{
			Isolation: sql.LevelSerializable,
		})
		if err != nil {
			return err
		}

		if err := fn(observedTx{tx: tx, ctx: ctx, observe: db.observeQueryDuration}); err != nil {
			rollbackErr := tx.Rollback()
			err = errors.Join(err, rollbackErr)
			if isSerializationError(err) && attempt < maxRetries-1 {
				time.Sleep(time.Duration(attempt*10) * time.Millisecond)
				continue
			}
			return err
		}

		if err := tx.Commit(); err != nil {
			if isSerializationError(err) && attempt < maxRetries-1 {
				time.Sleep(time.Duration(attempt*10) * time.Millisecond)
				continue
			}
			return err
		}
		return nil
	}
	return errors.New("max retries exceeded")
}

// isSerializationError reports whether err is a transient write conflict that
// is safe to retry across the supported database drivers.
func isSerializationError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "40001") ||
		strings.Contains(msg, "1213") ||
		strings.Contains(msg, "1205")
}

// isColumnExistsError reports whether an additive schema update raced with an
// already-applied column addition.
func isColumnExistsError(err error) bool {
	if err == nil {
		return false
	}
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) && postgresError.Code == "42701" {
		return true
	}
	var mysqlError *mysqlDriver.MySQLError
	if errors.As(err, &mysqlError) && mysqlError.Number == 1060 {
		return true
	}
	var sqlServerError mssql.Error
	if errors.As(err, &sqlServerError) && sqlServerError.Number == 2705 {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "duplicate column name")
}

func isIndexExistsError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "index already exists") || strings.Contains(message, "duplicate key name") || strings.Contains(message, "1061") || strings.Contains(message, "42p07") || strings.Contains(message, "1913") || strings.Contains(message, "2714")
}
