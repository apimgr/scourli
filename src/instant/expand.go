package instant

import (
	"context"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/urlutil"
	"github.com/apimgr/scourli/src/common/version"
)

// AnswerTypeExpand is the answer type for URL expansion
const AnswerTypeExpand AnswerType = "expand"

// RedirectHop represents a single redirect in the chain
type RedirectHop struct {
	URL        string `json:"url"`
	StatusCode int    `json:"status_code"`
	Status     string `json:"status"`
}

// ExpandHandler handles URL expansion by following redirects
type ExpandHandler struct {
	patterns []*regexp.Regexp
}

// NewExpandHandler creates a new URL expansion handler
func NewExpandHandler() *ExpandHandler {
	return &ExpandHandler{
		patterns: []*regexp.Regexp{
			regexp.MustCompile(`(?i)^expand[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^unshorten[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^follow[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^expand\s+url[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^url\s+expand[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^unshort[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^redirect[:\s]+(.+)$`),
		},
	}
}

func (h *ExpandHandler) Name() string {
	return "expand"
}

func (h *ExpandHandler) Patterns() []*regexp.Regexp {
	return h.patterns
}

func (h *ExpandHandler) CanHandle(query string) bool {
	for _, p := range h.patterns {
		if p.MatchString(query) {
			return true
		}
	}
	return false
}

func (h *ExpandHandler) HandleInstantQuery(ctx context.Context, query string) (*Answer, error) {
	// Extract URL from query
	urlStr := ""
	for _, p := range h.patterns {
		if matches := p.FindStringSubmatch(query); len(matches) > 1 {
			urlStr = strings.TrimSpace(matches[1])
			break
		}
	}

	if urlStr == "" {
		return nil, nil
	}

	// Add https:// if no protocol specified
	if !strings.HasPrefix(urlStr, "http://") && !strings.HasPrefix(urlStr, "https://") {
		urlStr = "https://" + urlStr
	}

	// Validate URL
	parsedURL, err := url.Parse(urlStr)
	if err != nil || parsedURL.Host == "" {
		errMsg := "no host in URL"
		if err != nil {
			errMsg = err.Error()
		}
		return &Answer{
			Type:    AnswerTypeExpand,
			Query:   query,
			Title:   "URL Expander",
			Content: fmt.Sprintf("<strong class=\"instant-answer-emphasis\">Error:</strong> Invalid URL<br><br>%s", escapeHTML(errMsg)),
		}, nil
	}

	// Follow redirects manually to track the chain
	hops, finalURL, err := h.followRedirects(ctx, urlStr)
	if err != nil {
		return &Answer{
			Type:    AnswerTypeExpand,
			Query:   query,
			Title:   "URL Expander",
			Content: fmt.Sprintf("<strong class=\"instant-answer-emphasis\">Error:</strong> Could not expand URL<br><br>%s", escapeHTML(err.Error())),
			Data: map[string]interface{}{
				"original_url": urlStr,
				"error":        err.Error(),
			},
		}, nil
	}

	// Build content
	var content strings.Builder
	content.WriteString("<div class=\"expand-result\">")

	// Original URL
	content.WriteString("<strong class=\"instant-answer-emphasis\">Original URL:</strong><br>")
	fmt.Fprintf(&content, "&nbsp;&nbsp;<code>%s</code><br><br>", escapeHTML(urlStr))

	// Final URL
	content.WriteString("<strong class=\"instant-answer-emphasis\">Final URL:</strong><br>")
	fmt.Fprintf(&content, "&nbsp;&nbsp;<a href=\"%s\" target=\"_blank\">%s</a><br><br>", escapeHTML(finalURL), escapeHTML(finalURL))

	// Redirect chain
	if len(hops) > 1 {
		fmt.Fprintf(&content, "<strong class=\"instant-answer-emphasis\">Redirect Chain (%d hops):</strong><br>", len(hops)-1)
		for i, hop := range hops {
			statusClass := "status-text--success"
			if hop.StatusCode >= 400 {
				statusClass = "status-text--error"
			} else if hop.StatusCode >= 300 {
				statusClass = "status-text--warning"
			}

			prefix := "&nbsp;&nbsp;"
			if i > 0 {
				prefix = "&nbsp;&nbsp;&#x2192;&nbsp;"
			}

			fmt.Fprintf(&content, "%s<span class=\"status-text %s\">[%d]</span> %s<br>",
				prefix, statusClass, hop.StatusCode, escapeHTML(truncateURL(hop.URL, 80)))
		}
	} else {
		content.WriteString("<strong class=\"instant-answer-emphasis\">No redirects</strong> - URL points directly to final destination<br>")
	}

	// URL analysis
	finalParsed, _ := url.Parse(finalURL)
	if finalParsed != nil {
		content.WriteString("<br><strong class=\"instant-answer-emphasis\">Final URL Analysis:</strong><br>")
		fmt.Fprintf(&content, "&nbsp;&nbsp;Host: %s<br>", escapeHTML(finalParsed.Host))
		if finalParsed.Path != "" && finalParsed.Path != "/" {
			fmt.Fprintf(&content, "&nbsp;&nbsp;Path: %s<br>", escapeHTML(finalParsed.Path))
		}
		if finalParsed.RawQuery != "" {
			fmt.Fprintf(&content, "&nbsp;&nbsp;Query: %s<br>", escapeHTML(finalParsed.RawQuery))
		}
	}

	// Compare domains
	originalParsed, _ := url.Parse(urlStr)
	if originalParsed != nil && finalParsed != nil && originalParsed.Host != finalParsed.Host {
		fmt.Fprintf(&content, "<br><span class=\"status-text status-text--warning\">Note: Domain changed from <strong class=\"instant-answer-emphasis\">%s</strong> to <strong class=\"instant-answer-emphasis\">%s</strong></span>",
			escapeHTML(originalParsed.Host), escapeHTML(finalParsed.Host))
	}

	content.WriteString("</div>")

	data := map[string]interface{}{
		"original_url":   urlStr,
		"final_url":      finalURL,
		"hops":           hops,
		"redirect_count": len(hops) - 1,
	}

	return &Answer{
		Type:    AnswerTypeExpand,
		Query:   query,
		Title:   "URL Expander",
		Content: content.String(),
		Data:    data,
	}, nil
}

// followRedirects follows redirect chain and returns all hops
func (h *ExpandHandler) followRedirects(ctx context.Context, startURL string) ([]RedirectHop, string, error) {
	var hops []RedirectHop
	currentURL := startURL
	maxRedirects := 20

	client := commonhttputil.RetryingClient(urlutil.NewPublicWebClient(15 * time.Second))
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 20 {
			return fmt.Errorf("too many redirects")
		}
		return http.ErrUseLastResponse
	}

	for i := 0; i < maxRedirects; i++ {
		req, err := requestid.NewRequestWithContext(ctx, "HEAD", currentURL, nil)
		if err != nil {
			return hops, currentURL, err
		}

		req.Header.Set("User-Agent", version.ServerUserAgent())

		resp, err := client.Do(req)
		if err != nil {
			// Try GET if HEAD fails
			req, _ = requestid.NewRequestWithContext(ctx, "GET", currentURL, nil)
			req.Header.Set("User-Agent", version.ServerUserAgent())
			resp, err = client.Do(req)
			if err != nil {
				return hops, currentURL, err
			}
		}
		closeutil.Close(resp.Body)

		hops = append(hops, RedirectHop{
			URL:        currentURL,
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
		})

		// Check if this is a redirect
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			location := resp.Header.Get("Location")
			if location == "" {
				// No location header, stop here
				break
			}

			// Handle relative redirects
			nextURL, err := url.Parse(location)
			if err != nil {
				return hops, currentURL, err
			}

			if !nextURL.IsAbs() {
				base, _ := url.Parse(currentURL)
				nextURL = base.ResolveReference(nextURL)
			}

			currentURL = nextURL.String()
		} else {
			// Not a redirect, we're done
			break
		}
	}

	return hops, currentURL, nil
}

// truncateURL truncates a URL for display
func truncateURL(urlStr string, maxLen int) string {
	if len(urlStr) <= maxLen {
		return urlStr
	}
	return urlStr[:maxLen-3] + "..."
}
