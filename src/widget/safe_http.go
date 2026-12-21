package widget

import (
	"net/http"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/urlutil"
)

func newWidgetPublicHTTPClient(timeout time.Duration) *http.Client {
	return httputil.RetryingClient(urlutil.NewPublicHTTPSClient(timeout))
}
