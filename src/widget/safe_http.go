package widget

import (
	"net/http"
	"net/url"
	"sort"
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
	sourceURL = safeWidgetSourceURL(sourceURL)
	switch status {
	case http.StatusNotFound, http.StatusGone:
		sourcehealth.WarnGone(id, status, sourceURL)
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed:
		sourcehealth.WarnConfiguration(id, status, sourceURL)
	}
}

func safeWidgetSourceURL(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func clearWidgetHTTPFailure(id string) {
	sourcehealth.ClearFailure(id)
}

func widgetSourceNames(component string, sourceURLs ...string) []string {
	seen := make(map[string]struct{}, len(sourceURLs))
	ids := make([]string, 0, len(sourceURLs))
	for _, sourceURL := range sourceURLs {
		id := widgetSourceID(component, sourceURL)
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
