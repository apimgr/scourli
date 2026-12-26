package retryhttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"
)

type retryTestTransport func(*http.Request) (*http.Response, error)

func (transport retryTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

type retryTestBody struct {
	io.Reader
	closed bool
}

func (body *retryTestBody) Close() error {
	body.closed = true
	return nil
}

func noJitter(delay time.Duration) time.Duration { return delay }

func TestRetryTransportRetriesTransientGETAndClosesIntermediateResponse(t *testing.T) {
	requests := 0
	intermediateBody := &retryTestBody{Reader: strings.NewReader("temporary")}
	var waits []time.Duration
	transport := RetryTransport{
		Base: retryTestTransport(func(request *http.Request) (*http.Response, error) {
			requests++
			if request.Method != http.MethodGet {
				t.Fatalf("method = %s, want GET", request.Method)
			}
			if requests == 1 {
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: intermediateBody}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
		}),
		Sleep: func(_ context.Context, delay time.Duration) error {
			waits = append(waits, delay)
			return nil
		},
		Jitter: noJitter,
	}
	request, err := http.NewRequest(http.MethodGet, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("RoundTrip() error = %v", err)
	}
	if response.StatusCode != http.StatusOK || requests != 2 || !intermediateBody.closed {
		t.Fatalf("response=%v requests=%d intermediate_closed=%v", response.StatusCode, requests, intermediateBody.closed)
	}
	if len(waits) != 1 || waits[0] != time.Second {
		t.Fatalf("waits = %v, want [1s]", waits)
	}
}

func TestRetryTransportRetriesExactlyConfiguredStatuses(t *testing.T) {
	for _, status := range []int{
		http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			requests := 0
			var waits []time.Duration
			transport := RetryTransport{
				Base: retryTestTransport(func(*http.Request) (*http.Response, error) {
					requests++
					if requests == 1 {
						return &http.Response{
							StatusCode: status,
							Header:     http.Header{"Retry-After": []string{"7"}},
							Body:       io.NopCloser(strings.NewReader("retry")),
						}, nil
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
				}),
				Sleep: func(_ context.Context, delay time.Duration) error {
					waits = append(waits, delay)
					return nil
				},
			}
			request, err := http.NewRequest(http.MethodGet, "https://example.test", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := transport.RoundTrip(request)
			if err != nil {
				t.Fatalf("RoundTrip() error = %v", err)
			}
			if response.StatusCode != http.StatusOK || requests != 2 {
				t.Fatalf("status=%d requests=%d, want 200 and 2 attempts", response.StatusCode, requests)
			}
			if len(waits) != 1 || waits[0] != 7*time.Second {
				t.Fatalf("waits = %v, want [7s]", waits)
			}
		})
	}
}

func TestParseRetryAfterSupportsHTTPDateAndLargeDelays(t *testing.T) {
	now := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		value string
		want  time.Duration
		ok    bool
	}{
		{name: "delta seconds", value: "5", want: 5 * time.Second, ok: true},
		{name: "large delay", value: "999999999999999999999999", want: time.Duration(int64(^uint64(0) >> 1)), ok: true},
		{name: "HTTP date", value: "Mon, 07 Dec 2026 12:00:10 GMT", want: 10 * time.Second, ok: true},
		{name: "past HTTP date", value: "Mon, 07 Dec 2026 11:59:00 GMT", want: 0, ok: true},
		{name: "invalid", value: "later", ok: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := parseRetryAfter(test.value, now)
			if got != test.want || ok != test.ok {
				t.Fatalf("parseRetryAfter(%q) = (%s, %v), want (%s, %v)", test.value, got, ok, test.want, test.ok)
			}
		})
	}
}

func TestRetryableHTTPStatusErrorCarriesStatusAndRetryAfter(t *testing.T) {
	now := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
	statusError := responseStatusError(&http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     http.Header{"Retry-After": []string{"5"}},
	}, now)
	var extracted *HTTPStatusError
	if !errors.As(statusError, &extracted) || extracted.Status != http.StatusBadGateway || extracted.RetryAfter != 5*time.Second || !extracted.RetryAfterSet || !retryableError(statusError) {
		t.Fatalf("status error = %#v; want retryable 502 with 5s Retry-After", statusError)
	}
	pastRetryAfter := responseStatusError(&http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     http.Header{"Retry-After": []string{"Mon, 07 Dec 2026 11:59:00 GMT"}},
	}, now)
	if !pastRetryAfter.RetryAfterSet || pastRetryAfter.RetryAfter != 0 {
		t.Fatalf("past Retry-After = %#v; want a present zero delay", pastRetryAfter)
	}
	if retryableError(responseStatusError(&http.Response{StatusCode: http.StatusInternalServerError}, now)) {
		t.Fatal("500 status error should not be retryable")
	}
}

func TestRetryTransportUsesConfiguredRetryCountAndJitteredBackoff(t *testing.T) {
	requests := 0
	var waits []time.Duration
	transport := RetryTransport{
		Base: retryTestTransport(func(*http.Request) (*http.Response, error) {
			requests++
			if requests <= 3 {
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
		}),
		Sleep: func(_ context.Context, delay time.Duration) error {
			waits = append(waits, delay)
			return nil
		},
		Jitter: noJitter,
	}
	request, err := http.NewRequest(http.MethodGet, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("RoundTrip() error = %v", err)
	}
	if response.StatusCode != http.StatusOK || requests != 4 {
		t.Fatalf("status=%d requests=%d, want 200 and 4 attempts", response.StatusCode, requests)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	if len(waits) != len(want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	for index := range want {
		if waits[index] != want[index] {
			t.Fatalf("waits = %v, want %v", waits, want)
		}
	}
}

func TestRetryTransportRetriesOnlyIdempotentHTTPStatuses(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			requests := 0
			transport := RetryTransport{Base: retryTestTransport(func(*http.Request) (*http.Response, error) {
				requests++
				status := http.StatusServiceUnavailable
				if requests == 2 {
					status = http.StatusOK
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("body"))}, nil
			}), Sleep: func(context.Context, time.Duration) error { return nil }}
			request, err := http.NewRequest(method, "https://example.test", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := transport.RoundTrip(request)
			if err != nil || response.StatusCode != http.StatusOK || requests != 2 {
				t.Fatalf("status=%v requests=%d err=%v; want 200 after 2 attempts", response, requests, err)
			}
		})
	}
	requests := 0
	transport := RetryTransport{Base: retryTestTransport(func(*http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("body"))}, nil
	}), Sleep: func(context.Context, time.Duration) error { return nil }}
	request, err := http.NewRequest(http.MethodPost, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil || response.StatusCode != http.StatusServiceUnavailable || requests != 1 {
		t.Fatalf("non-idempotent POST status=%v requests=%d err=%v; want one 503 response", response, requests, err)
	}
}

func TestRetryTransportRetriesIdempotencyKeyPOST(t *testing.T) {
	requests := 0
	transport := RetryTransport{Base: retryTestTransport(func(*http.Request) (*http.Response, error) {
		requests++
		status := http.StatusServiceUnavailable
		if requests == 2 {
			status = http.StatusOK
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("body"))}, nil
	}), Sleep: func(context.Context, time.Duration) error { return nil }}
	request, err := http.NewRequest(http.MethodPost, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Idempotency-Key", "delivery-1")
	response, err := transport.RoundTrip(request)
	if err != nil || response.StatusCode != http.StatusOK || requests != 2 {
		t.Fatalf("idempotent POST status=%v requests=%d err=%v; want 200 after 2 attempts", response, requests, err)
	}
}

func TestRetryTransportRetriesPOSTOnlyWhenPeerWasNotReached(t *testing.T) {
	for name, transportErr := range map[string]error{
		"connection refused": &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
		"DNS failure":        &net.DNSError{Err: "no such host", Name: "example.test"},
		"request timeout":    &net.OpError{Op: "read", Net: "tcp", Err: context.DeadlineExceeded},
		"connection reset":   &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET},
	} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			transport := RetryTransport{Base: retryTestTransport(func(*http.Request) (*http.Response, error) {
				requests++
				if requests == 1 {
					return nil, transportErr
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
			}), Sleep: func(context.Context, time.Duration) error { return nil }}
			request, err := http.NewRequest(http.MethodPost, "https://example.test", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, roundTripErr := transport.RoundTrip(request)
			shouldRetry := name == "connection refused" || name == "DNS failure"
			if shouldRetry && (roundTripErr != nil || response.StatusCode != http.StatusOK || requests != 2) {
				t.Fatalf("POST response=%v requests=%d err=%v; expected retry", response, requests, roundTripErr)
			}
			if !shouldRetry && (roundTripErr != transportErr || requests != 1) {
				t.Fatalf("POST requests=%d err=%v; expected no retry after possible send", requests, roundTripErr)
			}
		})
	}
}

func TestRetryTransportHonorsRetryAfterCapAndContextDeadline(t *testing.T) {
	requests := 0
	transport := RetryTransport{
		Base: retryTestTransport(func(*http.Request) (*http.Response, error) {
			requests++
			return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": []string{"300"}}, Body: io.NopCloser(strings.NewReader("retry"))}, nil
		}),
		Sleep: func(context.Context, time.Duration) error {
			t.Fatal("deadline should end the call before sleep")
			return nil
		},
		MaxRetries:    3,
		BaseDelay:     time.Second,
		MaxRetryAfter: 5 * time.Minute,
		PolicySet:     true,
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Minute))
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil || response.StatusCode != http.StatusTooManyRequests || requests != 1 {
		t.Fatalf("status=%v requests=%d err=%v; want last 429 response without retry", response, requests, err)
	}
}

func TestRetryTransportStopsWhenContextIsCanceledDuringBackoff(t *testing.T) {
	requests := 0
	ctx, cancel := context.WithCancel(context.Background())
	transport := RetryTransport{
		Base: retryTestTransport(func(*http.Request) (*http.Response, error) {
			requests++
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}),
		Sleep: func(ctx context.Context, _ time.Duration) error {
			cancel()
			<-ctx.Done()
			return ctx.Err()
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.RoundTrip(request); !errors.Is(err, context.Canceled) {
		t.Fatalf("RoundTrip() error = %v, want context.Canceled", err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
}
