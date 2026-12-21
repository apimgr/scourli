package httputil

import (
	"net/http"

	"github.com/apimgr/scourli/src/common/retryhttp"
)

// RetryTransport is kept here for callers that use the HTTP utility package.
type RetryTransport = retryhttp.RetryTransport

// RetryingClient returns a client that retries eligible GET requests.
func RetryingClient(client *http.Client) *http.Client {
	return retryhttp.RetryingClient(client)
}
