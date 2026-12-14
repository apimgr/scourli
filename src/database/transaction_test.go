package database

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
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
		{name: "migration", got: TimeoutMigration, want: 5 * time.Minute},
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
	if !isColumnExistsError(errors.New("duplicate column name: owner_id")) {
		t.Fatal("duplicate column error was not recognized")
	}
	if isColumnExistsError(errors.New("table already exists")) {
		t.Fatal("unrelated already-exists error was treated as a duplicate column")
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
