package requestid

import (
	"context"
	"io"
	"net/http"

	"github.com/apimgr/scourli/src/common/version"
)

const Header = "X-Request-ID"

type contextKey struct{}

// WithID attaches the canonical request identifier to a request context.
func WithID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, id)
}

// FromContext returns the canonical request identifier when one is present.
func FromContext(ctx context.Context) string {
	id, _ := ctx.Value(contextKey{}).(string)
	return id
}

// NewRequestWithContext creates an outbound request and propagates the
// canonical request identifier when the context belongs to an HTTP request.
func NewRequestWithContext(ctx context.Context, method, target string, body io.Reader) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	if id := FromContext(ctx); id != "" {
		request.Header.Set(Header, id)
	}
	return request, nil
}
