package retryhttp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	defaultRetries           = 3
	defaultRetryDelay        = time.Second
	maxRetryDelay            = 30 * time.Second
	retryResponseDrainLimit  = 64 << 10
	maximumRetryAfterSeconds = uint64(math.MaxInt64 / int64(time.Second))
)

// RetryTransport retries safe requests after transient network failures or
// retryable HTTP responses, using the bounded PART 9 backoff schedule.
type RetryTransport struct {
	Base          http.RoundTripper
	Sleep         func(context.Context, time.Duration) error
	Jitter        func(time.Duration) time.Duration
	MaxRetries    int
	BaseDelay     time.Duration
	MaxRetryAfter time.Duration
	PolicySet     bool
}

// HTTPStatusError carries response status and Retry-After metadata for retry
// decisions without inspecting formatted error text.
type HTTPStatusError struct {
	Status        int
	RetryAfter    time.Duration
	RetryAfterSet bool
}

func (e *HTTPStatusError) Error() string {
	return "http status " + strconv.Itoa(e.Status)
}

// RetryingClient returns a copy of client whose safe requests use RetryTransport.
func RetryingClient(client *http.Client) *http.Client {
	if client != nil {
		switch client.Transport.(type) {
		case RetryTransport, *RetryTransport:
			copy := *client
			return &copy
		}
	}
	return RetryingClientWithPolicy(client, defaultRetries, defaultRetryDelay, 0)
}

// RetryingClientWithPolicy returns a copy of client with the supplied retry
// count, base delay, and optional Retry-After cap.
func RetryingClientWithPolicy(client *http.Client, retries int, delay, maxRetryAfter time.Duration) *http.Client {
	if client == nil {
		client = &http.Client{}
	}
	copy := *client
	if transport, ok := copy.Transport.(RetryTransport); ok {
		transport.MaxRetries = retries
		transport.BaseDelay = delay
		transport.MaxRetryAfter = maxRetryAfter
		transport.PolicySet = true
		copy.Transport = transport
		return &copy
	}
	if transport, ok := copy.Transport.(*RetryTransport); ok && transport != nil {
		configured := *transport
		configured.MaxRetries = retries
		configured.BaseDelay = delay
		configured.MaxRetryAfter = maxRetryAfter
		configured.PolicySet = true
		copy.Transport = &configured
		return &copy
	}
	copy.Transport = RetryTransport{
		Base:          copy.Transport,
		MaxRetries:    retries,
		BaseDelay:     delay,
		MaxRetryAfter: maxRetryAfter,
		PolicySet:     true,
	}
	return &copy
}

// RoundTrip retries idempotent methods, requests with an Idempotency-Key, and
// POST requests only when a network error proves the request was not sent.
func (transport RetryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request == nil {
		return nil, errors.New("retry transport received a nil request")
	}
	retries, baseDelay := transport.policy()
	methodSafe := idempotentMethod(request.Method) || strings.TrimSpace(request.Header.Get("Idempotency-Key")) != ""
	postSafe := request.Method == http.MethodPost && !methodSafe
	if !methodSafe && !postSafe || request.Body != nil && request.GetBody == nil {
		return transport.base().RoundTrip(request)
	}
	sleeper := transport.Sleep
	if sleeper == nil {
		sleeper = sleepContext
	}
	var lastErr error
	for attempt := 0; ; attempt++ {
		if err := request.Context().Err(); err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, err
		}
		retryRequest := request.Clone(request.Context())
		if attempt > 0 && request.Body != nil {
			body, err := request.GetBody()
			if err != nil {
				return nil, err
			}
			retryRequest.Body = body
		}
		response, err := transport.base().RoundTrip(retryRequest)
		if err == nil {
			if response == nil || !methodSafe {
				return response, nil
			}
			statusError := responseStatusError(response, time.Now())
			if !retryableError(statusError) || attempt >= retries {
				return response, nil
			}
			wait := jitteredRetryBackoff(transport.Jitter, baseDelay, attempt)
			if statusError.RetryAfterSet {
				wait = transport.capRetryAfter(statusError.RetryAfter)
			}
			if deadlineWaitsPastContext(request.Context(), wait) {
				return response, nil
			}
			drainAndCloseRetryResponse(response)
			if err := sleeper(request.Context(), wait); err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return response, nil
				}
				return nil, err
			}
			continue
		}
		lastErr = err
		if attempt >= retries || !retryableForRequest(request, err, methodSafe, postSafe) {
			return response, err
		}
		wait := jitteredRetryBackoff(transport.Jitter, baseDelay, attempt)
		if deadlineWaitsPastContext(request.Context(), wait) {
			return response, err
		}
		if response != nil && response.Body != nil {
			drainAndCloseRetryResponse(response)
		}
		if err := sleeper(request.Context(), wait); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, lastErr
			}
			return nil, err
		}
	}
}

func (transport RetryTransport) policy() (int, time.Duration) {
	if !transport.PolicySet {
		return defaultRetries, defaultRetryDelay
	}
	retries := transport.MaxRetries
	if retries < 0 {
		retries = 0
	}
	delay := transport.BaseDelay
	if delay <= 0 {
		delay = defaultRetryDelay
	}
	return retries, delay
}

func idempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete:
		return true
	default:
		return false
	}
}

func responseStatusError(response *http.Response, now time.Time) *HTTPStatusError {
	if response == nil {
		return nil
	}
	retryAfter, retryAfterSet := parseRetryAfter(response.Header.Get("Retry-After"), now)
	return &HTTPStatusError{Status: response.StatusCode, RetryAfter: retryAfter, RetryAfterSet: retryAfterSet}
}

func retryableError(err error) bool {
	var statusError *HTTPStatusError
	if errors.As(err, &statusError) {
		switch statusError.Status {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		default:
			return false
		}
	}
	return retryableRequestError(err)
}

func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if strings.Trim(value, "0123456789") == "" {
		secondsText := strings.TrimLeft(value, "0")
		if secondsText == "" {
			return 0, true
		}
		seconds, err := strconv.ParseUint(secondsText, 10, 64)
		if err != nil || seconds > maximumRetryAfterSeconds {
			return time.Duration(math.MaxInt64), true
		}
		return time.Duration(seconds) * time.Second, true
	}
	retryTime, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	delay := retryTime.Sub(now)
	if delay < 0 {
		return 0, true
	}
	return delay, true
}

func retryableForRequest(request *http.Request, err error, methodSafe, postSafe bool) bool {
	if request.Context().Err() != nil {
		return false
	}
	if postSafe {
		return provablyNotSent(err)
	}
	if methodSafe {
		return retryableRequestError(err)
	}
	return false
}

func retryableRequestError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	var networkError net.Error
	return errors.As(err, &networkError)
}

func provablyNotSent(err error) bool {
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var dnsError *net.DNSError
	if errors.As(err, &dnsError) {
		return true
	}
	var operationError *net.OpError
	if errors.As(err, &operationError) && operationError.Op == "dial" {
		return true
	}
	var alertError tls.AlertError
	if errors.As(err, &alertError) {
		return true
	}
	var headerError tls.RecordHeaderError
	if errors.As(err, &headerError) {
		return true
	}
	var certificateError *tls.CertificateVerificationError
	return errors.As(err, &certificateError)
}

func (transport RetryTransport) capRetryAfter(delay time.Duration) time.Duration {
	if transport.MaxRetryAfter > 0 && delay > transport.MaxRetryAfter {
		return transport.MaxRetryAfter
	}
	return delay
}

func retryBackoff(base time.Duration, retry int) time.Duration {
	delay := base
	for range retry {
		if delay >= maxRetryDelay/2 {
			return maxRetryDelay
		}
		delay *= 2
	}
	if delay > maxRetryDelay {
		return maxRetryDelay
	}
	return delay
}

func jitteredRetryBackoff(jitter func(time.Duration) time.Duration, base time.Duration, retry int) time.Duration {
	delay := retryBackoff(base, retry)
	if jitter != nil {
		return jitter(delay)
	}
	half := delay / 2
	return half + time.Duration(rand.Int63n(int64(delay-half)+1))
}

func deadlineWaitsPastContext(ctx context.Context, delay time.Duration) bool {
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) < delay
}

func (transport RetryTransport) base() http.RoundTripper {
	if transport.Base != nil {
		return transport.Base
	}
	return http.DefaultTransport
}

func drainAndCloseRetryResponse(response *http.Response) {
	if response == nil || response.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, retryResponseDrainLimit))
	_ = response.Body.Close()
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
