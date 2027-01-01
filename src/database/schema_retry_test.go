package database

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchemaRetryRetriesUntilSuccess(t *testing.T) {
	var calls atomic.Int32
	succeeded := make(chan struct{})
	retry := startSchemaRetry(context.Background(), time.Millisecond, 3, func(context.Context) error {
		if calls.Add(1) == 1 {
			return errors.New("temporary database recovery failure")
		}
		return nil
	}, nil, func() error { close(succeeded); return nil })
	t.Cleanup(retry.StopSchemaRetries)

	select {
	case <-retry.done:
	case <-time.After(time.Second):
		t.Fatal("schema retry did not finish")
	}
	select {
	case <-succeeded:
	default:
		t.Fatal("schema retry completed without success callback")
	}
	if got := retry.Attempts(); got != 2 {
		t.Fatalf("Attempts() = %d, want 2", got)
	}
	if retry.Exhausted() {
		t.Fatal("successful schema retry reported exhausted")
	}
	if retry.Enabled() {
		t.Fatal("completed schema retry still reports enabled")
	}
	if _, ok := retry.LastAttempt(); !ok {
		t.Fatal("successful schema retry did not record its last attempt")
	}
	if _, ok := retry.NextAttempt(); ok {
		t.Fatal("successful schema retry retained a next attempt")
	}
}

func TestSchemaRetryStopsAtAttemptLimit(t *testing.T) {
	var failures atomic.Int32
	retry := startSchemaRetry(context.Background(), time.Millisecond, 2, func(context.Context) error {
		return errors.New("database recovery remains unavailable")
	}, func(attempt int, _ error) {
		if attempt != int(failures.Add(1)) {
			t.Errorf("failure callback attempt = %d", attempt)
		}
	}, nil)
	t.Cleanup(retry.StopSchemaRetries)

	select {
	case <-retry.done:
	case <-time.After(time.Second):
		t.Fatal("schema retry did not stop at its limit")
	}
	if got := retry.Attempts(); got != 2 {
		t.Fatalf("Attempts() = %d, want 2", got)
	}
	if !retry.Exhausted() {
		t.Fatal("schema retry limit was reached but Exhausted() is false")
	}
	if retry.Enabled() {
		t.Fatal("exhausted schema retry still reports enabled")
	}
	if _, ok := retry.LastAttempt(); !ok {
		t.Fatal("exhausted schema retry did not record its last attempt")
	}
	if _, ok := retry.NextAttempt(); ok {
		t.Fatal("exhausted schema retry reports a next attempt")
	}
	if got := failures.Load(); got != 2 {
		t.Fatalf("failure callbacks = %d, want 2", got)
	}
}

func TestSchemaRetryStopsWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	retry := startSchemaRetry(ctx, time.Hour, 0, func(context.Context) error {
		return errors.New("database recovery failed")
	}, nil, nil)
	cancel()
	t.Cleanup(retry.StopSchemaRetries)

	select {
	case <-retry.done:
	case <-time.After(time.Second):
		t.Fatal("schema retry did not stop after cancellation")
	}
	if got := retry.Attempts(); got != 0 {
		t.Fatalf("Attempts() = %d, want 0", got)
	}
	if retry.Exhausted() {
		t.Fatal("cancelled schema retry reported exhausted")
	}
	if retry.Enabled() {
		t.Fatal("cancelled schema retry still reports enabled")
	}
}
