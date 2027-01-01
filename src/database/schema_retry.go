package database

import (
	"context"
	"sync/atomic"
	"time"
)

const defaultSchemaRetryInterval = 30 * time.Second

// SchemaRetry runs the idempotent schema initialization again after a failed
// schema initialization failure, without preventing the HTTP listener from starting.
type SchemaRetry struct {
	cancel      context.CancelFunc
	done        chan struct{}
	attempts    atomic.Int64
	exhausted   atomic.Bool
	lastAttempt atomic.Int64
	nextAttempt atomic.Int64
}

// StartSchemaRetry retries InitSchema after interval until it succeeds, the
// context is cancelled, or maxAttempts failures occur. A zero maxAttempts
// retries without a limit. onFailure receives one callback for each failed
// retry attempt; onSuccess runs after schema success and may return an error to
// keep the recovery worker active until dependent initialization also succeeds.
func StartSchemaRetry(
	ctx context.Context,
	dm *DatabaseManager,
	interval time.Duration,
	maxAttempts int,
	onFailure func(attempt int, err error),
	onSuccess func() error,
) *SchemaRetry {
	return StartRecoveryRetry(ctx, interval, maxAttempts, func(ctx context.Context) error {
		return InitSchema(ctx, dm)
	}, onFailure, onSuccess)
}

// StartRecoveryRetry repeats a caller-provided idempotent database recovery
// sequence until it succeeds or the configured number of attempts is reached.
func StartRecoveryRetry(
	ctx context.Context,
	interval time.Duration,
	maxAttempts int,
	recover func(context.Context) error,
	onFailure func(attempt int, err error),
	onSuccess func() error,
) *SchemaRetry {
	return startSchemaRetry(ctx, interval, maxAttempts, recover, onFailure, onSuccess)
}

func startSchemaRetry(
	parent context.Context,
	interval time.Duration,
	maxAttempts int,
	recover func(context.Context) error,
	onFailure func(attempt int, err error),
	onSuccess func() error,
) *SchemaRetry {
	if parent == nil {
		parent = context.Background()
	}
	if interval <= 0 {
		interval = defaultSchemaRetryInterval
	}
	if maxAttempts < 0 {
		maxAttempts = 0
	}
	ctx, cancel := context.WithCancel(parent)
	retry := &SchemaRetry{cancel: cancel, done: make(chan struct{})}
	go retry.run(ctx, interval, maxAttempts, recover, onFailure, onSuccess)
	return retry
}

func (r *SchemaRetry) run(
	ctx context.Context,
	interval time.Duration,
	maxAttempts int,
	recover func(context.Context) error,
	onFailure func(attempt int, err error),
	onSuccess func() error,
) {
	defer close(r.done)
	if recover == nil {
		return
	}
	for {
		r.nextAttempt.Store(time.Now().Add(interval).UnixNano())
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		attempt := int(r.attempts.Add(1))
		r.lastAttempt.Store(time.Now().UnixNano())
		r.nextAttempt.Store(0)
		if err := recover(ctx); err != nil {
			if onFailure != nil {
				onFailure(attempt, err)
			}
			if maxAttempts > 0 && attempt >= maxAttempts {
				r.exhausted.Store(true)
				return
			}
			continue
		}
		if onSuccess != nil {
			if err := onSuccess(); err != nil {
				if onFailure != nil {
					onFailure(int(r.attempts.Load()), err)
				}
				if maxAttempts > 0 && int(r.attempts.Load()) >= maxAttempts {
					r.exhausted.Store(true)
					return
				}
				r.nextAttempt.Store(time.Now().Add(interval).UnixNano())
				continue
			}
		}
		return
	}
}

// Stop cancels the retry worker and waits for its current recovery attempt to
// finish before returning.
func (r *SchemaRetry) StopSchemaRetries() {
	if r == nil {
		return
	}
	r.cancel()
	<-r.done
}

// Attempts reports the number of retry attempts made after the startup try.
func (r *SchemaRetry) Attempts() int {
	if r == nil {
		return 0
	}
	return int(r.attempts.Load())
}

// Exhausted reports whether the configured retry limit was reached.
func (r *SchemaRetry) Exhausted() bool {
	return r != nil && r.exhausted.Load()
}

// Enabled reports whether the retry worker is still scheduled to make attempts.
func (r *SchemaRetry) Enabled() bool {
	if r == nil || r.Exhausted() {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// LastAttempt returns the UTC time of the most recent retry, if one occurred.
func (r *SchemaRetry) LastAttempt() (time.Time, bool) {
	if r == nil {
		return time.Time{}, false
	}
	value := r.lastAttempt.Load()
	if value == 0 {
		return time.Time{}, false
	}
	return time.Unix(0, value).UTC(), true
}

// NextAttempt returns the scheduled UTC retry time, if another attempt is planned.
func (r *SchemaRetry) NextAttempt() (time.Time, bool) {
	if r == nil || r.Exhausted() || !r.Enabled() {
		return time.Time{}, false
	}
	value := r.nextAttempt.Load()
	if value == 0 {
		return time.Time{}, false
	}
	return time.Unix(0, value).UTC(), true
}

// Done closes when the retry loop succeeds, is cancelled, or exhausts attempts.
func (r *SchemaRetry) Done() <-chan struct{} {
	if r == nil {
		return nil
	}
	return r.done
}
