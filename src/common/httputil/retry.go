package httputil

import (
	"net/http"
	"time"

	"github.com/apimgr/scourli/src/common/retryhttp"
)

// RetryTransport is kept here for callers that use the HTTP utility package.
type RetryTransport = retryhttp.RetryTransport

// RetryingClient returns a client that retries eligible GET requests.
func RetryingClient(client *http.Client) *http.Client {
	return retryhttp.RetryingClient(client)
}

// RetryingClientWithPolicy applies the supplied retry policy to a client.
func RetryingClientWithPolicy(client *http.Client, retries int, delay, maxRetryAfter time.Duration) *http.Client {
	return retryhttp.RetryingClientWithPolicy(client, retries, delay, maxRetryAfter)
}
