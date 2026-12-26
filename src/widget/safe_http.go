package widget

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/sourcehealth"
	"github.com/apimgr/scourli/src/common/urlutil"
)

func newWidgetPublicHTTPClient(timeout time.Duration) *http.Client {
	return httputil.RetryingClient(urlutil.NewPublicHTTPSClient(timeout))
}

func widgetSourceID(component, sourceURL string) string {
	parsed, err := url.Parse(sourceURL)
	if err != nil || parsed.Hostname() == "" {
		return "widget_" + component + "_unknown"
	}
	var slug strings.Builder
	separator := false
	for _, character := range strings.ToLower(parsed.Hostname()) {
		if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' {
			slug.WriteRune(character)
			separator = false
			continue
		}
		if !separator && slug.Len() > 0 {
			slug.WriteByte('_')
			separator = true
		}
	}
	return "widget_" + component + "_" + strings.Trim(slug.String(), "_")
}

func recordWidgetHTTPFailure(id string, status int, sourceURL string) {
	switch status {
	case http.StatusNotFound, http.StatusGone:
		sourcehealth.WarnGone(id, status, sourceURL)
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed:
		sourcehealth.WarnConfiguration(id, status, sourceURL)
	}
}
