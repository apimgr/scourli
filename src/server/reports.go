package server

import (
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/scourli/src/swagger"
)

// maxReportBodyBytes caps the size of a browser-emitted report body. Reports are
// public and unauthenticated, so the body is bounded to prevent memory abuse per
// AI.md PART 11 "Reporting API → same rate limits, same Output Sanitization Pipeline".
const maxReportBodyBytes = 64 * 1024

// maxReportDirectiveLen bounds the sanitized directive string that gets written to
// security.log, per the Output Sanitization Pipeline truncation rule (PART 11).
const maxReportDirectiveLen = 200

// handleBrowserReport ingests a CSP violation / NEL / Reporting-API report.
// Per AI.md PART 11 "Reports Endpoint":
//   - accepts application/csp-report (legacy) and application/reports+json (Reporting API)
//   - logs to security.log as security.csp_violation
//   - responds 204 No Content to keep the browser happy
//   - NEVER returns user-controlled fields back in the response body
func (s *Server) handleBrowserReport(w http.ResponseWriter, r *http.Request) {
	reportType := reportGroupFromPath(r.URL.Path)
	if name := swagger.BoundPathParam(r, "name"); name != "" {
		reportType = name
	}
	if reportType != "csp" && reportType != "nel" && reportType != "default" {
		localizedHTTPError(w, r, http.StatusNotFound, "errors.not_found")
		return
	}
	mediaType, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaErr != nil || !supportedReportMediaType(reportType, mediaType) {
		localizedHTTPError(w, r, http.StatusUnsupportedMediaType, "errors.bad_request")
		return
	}

	// Bound the body: public, unauthenticated endpoint.
	body, readErr := io.ReadAll(io.LimitReader(r.Body, maxReportBodyBytes+1))
	if readErr != nil || len(body) > maxReportBodyBytes {
		body = nil
	}

	parsedReport := parseBrowserReport(mediaType, body)
	if s.logManager != nil && parsedReport.valid {
		if parsedReport.cspCount > 0 {
			s.logManager.Security().LogCSPViolation(s.browserReportIP(r), safeReportType(reportType), parsedReport.directive, parsedReport.blockedURI)
		}
		if parsedReport.otherCount > 0 {
			s.logManager.Security().LogBrowserReport(s.browserReportIP(r), safeReportType(reportType), mediaType, parsedReport.otherCount)
		}
	}

	// 204 with no body — user-controlled report fields are never echoed back.
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) browserReportIP(r *http.Request) string {
	if s == nil || s.config == nil || r == nil {
		return "-"
	}
	settings := s.config.GetServerSettingsSnapshot()
	ip := getClientIP(r, settings.TrustedProxies.Additional)
	if ip == "" {
		return "-"
	}
	return ip
}

type parsedBrowserReport struct {
	valid      bool
	cspCount   int
	otherCount int
	directive  string
	blockedURI string
}

func parseBrowserReport(mediaType string, body []byte) parsedBrowserReport {
	if len(body) == 0 {
		return parsedBrowserReport{}
	}
	if mediaType == "application/csp-report" {
		var report struct {
			CSPReport map[string]json.RawMessage `json:"csp-report"`
		}
		if err := json.Unmarshal(body, &report); err != nil || report.CSPReport == nil {
			return parsedBrowserReport{}
		}
		return parsedBrowserReport{
			valid: true, cspCount: 1,
			directive:  firstReportString(report.CSPReport, "effective-directive", "violated-directive"),
			blockedURI: sanitizeReportBlockedURI(firstReportString(report.CSPReport, "blocked-uri")),
		}
	}
	var reports []struct {
		Type string                     `json:"type"`
		Body map[string]json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(body, &reports); err != nil || reports == nil {
		return parsedBrowserReport{}
	}
	parsed := parsedBrowserReport{valid: true}
	for _, report := range reports {
		if strings.TrimSpace(report.Type) == "" || report.Body == nil {
			return parsedBrowserReport{}
		}
		if report.Type == "csp-violation" || report.Type == "csp" {
			parsed.cspCount++
			if parsed.directive == "" {
				parsed.directive = firstReportString(report.Body, "effectiveDirective", "violatedDirective")
				parsed.blockedURI = sanitizeReportBlockedURI(firstReportString(report.Body, "blockedURL", "blockedURI"))
			}
			continue
		}
		parsed.otherCount++
	}
	if parsed.cspCount > 0 && parsed.directive == "" {
		parsed.directive = "-"
	}
	return parsed
}

func firstReportString(values map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		var value string
		if err := json.Unmarshal(values[key], &value); err == nil && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return "-"
}

func supportedReportMediaType(reportType, mediaType string) bool {
	if reportType == "csp" {
		return mediaType == "application/csp-report"
	}
	return (reportType == "nel" || reportType == "default") && mediaType == "application/reports+json"
}

func safeReportType(value string) string {
	if value == "" || len(value) > 64 {
		return "other"
	}
	for _, character := range value {
		if (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') && character != '_' && character != '-' {
			return "other"
		}
	}
	return value
}

func extractReportBlockedURI(contentType string, body []byte) string {
	if len(body) == 0 {
		return "other"
	}
	if strings.Contains(contentType, "application/csp-report") {
		var report struct {
			CSPReport struct {
				BlockedURI string `json:"blocked-uri"`
			} `json:"csp-report"`
		}
		if err := json.Unmarshal(body, &report); err == nil {
			return sanitizeReportBlockedURI(report.CSPReport.BlockedURI)
		}
		return "other"
	}
	var reports []struct {
		Type string `json:"type"`
		Body struct {
			BlockedURL string `json:"blockedURL"`
			BlockedURI string `json:"blockedURI"`
		} `json:"body"`
	}
	if err := json.Unmarshal(body, &reports); err == nil {
		for _, report := range reports {
			if report.Type == "csp-violation" || report.Type == "csp" {
				return sanitizeReportBlockedURI(firstNonEmpty(report.Body.BlockedURL, report.Body.BlockedURI))
			}
		}
	}
	return "other"
}

func sanitizeReportBlockedURI(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "other"
	}
	lowerValue := strings.ToLower(value)
	for _, category := range []string{"data:", "blob:"} {
		if strings.HasPrefix(lowerValue, category) {
			return category
		}
	}
	if lowerValue == "inline" || lowerValue == "eval" {
		return lowerValue
	}
	parsed, err := url.Parse(value)
	if err != nil || (strings.ToLower(parsed.Scheme) != "http" && strings.ToLower(parsed.Scheme) != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return "other"
	}
	scheme := strings.ToLower(parsed.Scheme)
	hostname := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if port == "80" && scheme == "http" || port == "443" && scheme == "https" {
		port = ""
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	}
	return scheme + "://" + host
}

// reportGroupFromPath returns the trailing report-group name from a
// /api/{api_version}/server/reports/{name} path, defaulting to "default".
func reportGroupFromPath(path string) string {
	idx := strings.LastIndex(path, "/reports/")
	if idx == -1 {
		return "default"
	}
	name := path[idx+len("/reports/"):]
	name = strings.Trim(name, "/")
	if name == "" {
		return "default"
	}
	return name
}

// extractReportDirective pulls a single sanitized directive/disposition string out
// of a report body for logging only. It never returns raw user-controlled content
// verbatim beyond the truncated directive field, per the Output Sanitization
// Pipeline (PART 11). Returns "-" when nothing useful can be parsed.
func extractReportDirective(contentType string, body []byte) string {
	if len(body) == 0 {
		return "-"
	}

	// Legacy CSP report: {"csp-report": {"violated-directive": "...", ...}}
	if strings.Contains(contentType, "application/csp-report") {
		var legacy struct {
			CSPReport struct {
				ViolatedDirective  string `json:"violated-directive"`
				EffectiveDirective string `json:"effective-directive"`
			} `json:"csp-report"`
		}
		if err := json.Unmarshal(body, &legacy); err == nil {
			if d := firstNonEmpty(legacy.CSPReport.EffectiveDirective, legacy.CSPReport.ViolatedDirective); d != "" {
				return truncateDirective(d)
			}
		}
		return "-"
	}

	// Reporting API (application/reports+json): array of {"type","body":{...}}.
	// NEL, deprecation, intervention, crash, and csp-violation all share this shape.
	var reports []struct {
		Type string `json:"type"`
		Body struct {
			EffectiveDirective string `json:"effectiveDirective"`
			ViolatedDirective  string `json:"violatedDirective"`
			Disposition        string `json:"disposition"`
		} `json:"body"`
	}
	if err := json.Unmarshal(body, &reports); err == nil && len(reports) > 0 {
		first := reports[0]
		d := firstNonEmpty(first.Body.EffectiveDirective, first.Body.ViolatedDirective, first.Type)
		if d != "" {
			return truncateDirective(d)
		}
	}
	return "-"
}

// firstNonEmpty returns the first non-empty string in the arguments.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// truncateDirective bounds a directive string to maxReportDirectiveLen and strips
// characters that would break the single-line security.log format.
func truncateDirective(d string) string {
	d = strings.Map(func(rn rune) rune {
		if rn == '\n' || rn == '\r' {
			return ' '
		}
		return rn
	}, d)
	if fields := strings.Fields(d); len(fields) > 0 {
		d = fields[0]
	}
	if len(d) > maxReportDirectiveLen {
		return d[:maxReportDirectiveLen]
	}
	return d
}
