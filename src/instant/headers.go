package instant

import (
	"context"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/version"
)

// AnswerTypeHeaders is the answer type for HTTP headers analysis
const AnswerTypeHeaders AnswerType = "headers"

// HeadersHandler handles HTTP response header queries
type HeadersHandler struct {
	client   *http.Client
	patterns []*regexp.Regexp
}

// NewHeadersHandler creates a new headers handler
func NewHeadersHandler() *HeadersHandler {
	return &HeadersHandler{
		client: commonhttputil.RetryingClient(&http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				// Don't follow redirects - we want to see the headers of the requested URL
				return http.ErrUseLastResponse
			},
		}),
		patterns: []*regexp.Regexp{
			regexp.MustCompile(`(?i)^headers[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^http\s+headers[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^response\s+headers[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^check\s+headers[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^head[:\s]+(.+)$`),
		},
	}
}

func (h *HeadersHandler) Name() string {
	return "headers"
}

func (h *HeadersHandler) Patterns() []*regexp.Regexp {
	return h.patterns
}

func (h *HeadersHandler) CanHandle(query string) bool {
	for _, p := range h.patterns {
		if p.MatchString(query) {
			return true
		}
	}
	return false
}

func (h *HeadersHandler) HandleInstantQuery(ctx context.Context, query string) (*Answer, error) {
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

	// Make HEAD request
	req, err := requestid.NewRequestWithContext(ctx, "HEAD", urlStr, nil)
	if err != nil {
		return &Answer{
			Type:    AnswerTypeHeaders,
			Query:   query,
			Title:   fmt.Sprintf("HTTP Headers: %s", urlStr),
			Content: fmt.Sprintf("<strong class=\"instant-answer-emphasis\">Error:</strong> Invalid URL<br><br>%s", escapeHTML(err.Error())),
		}, nil
	}

	req.Header.Set("User-Agent", version.ServerUserAgent())

	resp, err := h.client.Do(req)
	if err != nil {
		return &Answer{
			Type:    AnswerTypeHeaders,
			Query:   query,
			Title:   fmt.Sprintf("HTTP Headers: %s", urlStr),
			Content: fmt.Sprintf("<strong class=\"instant-answer-emphasis\">Error:</strong> Could not fetch headers<br><br>%s", escapeHTML(err.Error())),
			Data: map[string]interface{}{
				"url":   urlStr,
				"error": err.Error(),
			},
		}, nil
	}
	defer closeutil.Close(resp.Body)

	// Build content
	var content strings.Builder
	content.WriteString("<div class=\"headers-result\">")

	// Status line
	fmt.Fprintf(&content, "<strong class=\"instant-answer-emphasis\">Status:</strong> %s<br><br>", escapeHTML(resp.Status))

	// Analyze security headers
	securityAnalysis := analyzeSecurityHeaders(resp.Header)
	if len(securityAnalysis) > 0 {
		content.WriteString("<strong class=\"instant-answer-emphasis\">Security Analysis:</strong><br>")
		for _, analysis := range securityAnalysis {
			fmt.Fprintf(&content, "&nbsp;&nbsp;%s<br>", analysis)
		}
		content.WriteString("<br>")
	}

	// Response headers sorted alphabetically
	content.WriteString("<strong class=\"instant-answer-emphasis\">Response Headers:</strong><br>")
	content.WriteString("<table class=\"response-headers-table\">")

	// Sort header names
	var headerNames []string
	for name := range resp.Header {
		headerNames = append(headerNames, name)
	}
	sort.Strings(headerNames)

	for _, name := range headerNames {
		values := resp.Header[name]
		for _, value := range values {
			fmt.Fprintf(&content, "<tr><td class=\"response-header-name\"><strong class=\"instant-answer-emphasis\">%s:</strong></td><td>%s</td></tr>",
				escapeHTML(name), escapeHTML(value))
		}
	}
	content.WriteString("</table>")

	content.WriteString("</div>")

	// Build data map
	headerMap := make(map[string][]string)
	for name, values := range resp.Header {
		headerMap[name] = values
	}

	data := map[string]interface{}{
		"url":               urlStr,
		"status_code":       resp.StatusCode,
		"status":            resp.Status,
		"protocol":          resp.Proto,
		"headers":           headerMap,
		"security_analysis": securityAnalysis,
	}

	return &Answer{
		Type:    AnswerTypeHeaders,
		Query:   query,
		Title:   fmt.Sprintf("HTTP Headers: %s", urlStr),
		Content: content.String(),
		Data:    data,
	}, nil
}

// analyzeSecurityHeaders checks for important security headers
func analyzeSecurityHeaders(headers http.Header) []string {
	var analysis []string

	// Check for security headers
	securityHeaders := map[string]struct {
		present  string
		missing  string
		critical bool
	}{
		"Strict-Transport-Security": {
			present:  "<span class=\"status-text status-text--success\">HSTS enabled</span>",
			missing:  "<span class=\"status-text status-text--warning\">HSTS not set (recommended)</span>",
			critical: true,
		},
		"Content-Security-Policy": {
			present:  "<span class=\"status-text status-text--success\">CSP configured</span>",
			missing:  "<span class=\"status-text status-text--warning\">CSP not set (recommended)</span>",
			critical: true,
		},
		"X-Frame-Options": {
			present:  "<span class=\"status-text status-text--success\">Clickjacking protection enabled</span>",
			missing:  "<span class=\"status-text status-text--warning\">X-Frame-Options not set</span>",
			critical: false,
		},
		"X-Content-Type-Options": {
			present:  "<span class=\"status-text status-text--success\">MIME type sniffing protection enabled</span>",
			missing:  "<span class=\"status-text status-text--warning\">X-Content-Type-Options not set</span>",
			critical: false,
		},
		"X-XSS-Protection": {
			present:  "<span class=\"status-text status-text--success\">XSS protection header present</span>",
			missing:  "<span class=\"status-text status-text--muted\">X-XSS-Protection not set (deprecated)</span>",
			critical: false,
		},
		"Referrer-Policy": {
			present:  "<span class=\"status-text status-text--success\">Referrer policy configured</span>",
			missing:  "<span class=\"status-text status-text--warning\">Referrer-Policy not set</span>",
			critical: false,
		},
		"Permissions-Policy": {
			present:  "<span class=\"status-text status-text--success\">Permissions policy configured</span>",
			missing:  "<span class=\"status-text status-text--muted\">Permissions-Policy not set</span>",
			critical: false,
		},
	}

	for header, info := range securityHeaders {
		if headers.Get(header) != "" {
			analysis = append(analysis, info.present)
		} else if info.critical {
			analysis = append(analysis, info.missing)
		}
	}

	// Check for server header (information disclosure)
	if server := headers.Get("Server"); server != "" {
		analysis = append(analysis, fmt.Sprintf("<span class=\"status-text status-text--warning\">Server header exposed: %s</span>", escapeHTML(server)))
	}

	// Check for X-Powered-By (information disclosure)
	if powered := headers.Get("X-Powered-By"); powered != "" {
		analysis = append(analysis, fmt.Sprintf("<span class=\"status-text status-text--warning\">X-Powered-By exposed: %s</span>", escapeHTML(powered)))
	}

	sort.Strings(analysis)
	return analysis
}
