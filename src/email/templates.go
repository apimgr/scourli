package email

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/config"
	emailtemplates "github.com/apimgr/scourli/src/server/template/email"
)

// loadDefaultTemplate returns the embedded default template text for the given
// type, or false if no embedded default exists.
func loadDefaultTemplate(templateType TemplateType) (string, bool) {
	data, err := emailtemplates.Defaults.ReadFile(string(templateType) + ".txt")
	if err != nil {
		return "", false
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", false
	}
	return text, true
}

// TemplateType represents an email template type
type TemplateType string

const (
	TemplateSecurityAlert        TemplateType = "security_alert"
	TemplateSecurityReportAck    TemplateType = "security_report_ack"
	TemplateSecurityReportStatus TemplateType = "security_report_status"
	TemplateBackupCompleted      TemplateType = "backup_complete"
	TemplateBackupFailed         TemplateType = "backup_failed"
	TemplateSSLExpiring          TemplateType = "ssl_expiring"
	TemplateSSLRenewed           TemplateType = "ssl_renewed"
	TemplateSSLRenewalFailed     TemplateType = "ssl_renewal_failed"
	TemplateSchedulerError       TemplateType = "scheduler_error"
	TemplateStartup              TemplateType = "startup"
	TemplateShutdown             TemplateType = "shutdown"
	TemplateDiskLow              TemplateType = "disk_low"
	TemplateDatabaseError        TemplateType = "database_error"
	TemplateDatabaseRecovered    TemplateType = "database_recovered"
	TemplateMaintenanceEntered   TemplateType = "maintenance_entered"
	TemplateSelfHealingExhausted TemplateType = "self_healing_exhausted"
	TemplateMaintenanceRecovered TemplateType = "maintenance_recovered"
	TemplateUpdateAvailable      TemplateType = "update_available"
	TemplateUpdateInstalled      TemplateType = "update_installed"
	TemplateUpdateFailed         TemplateType = "update_failed"
	TemplateUpdateStaged         TemplateType = "update_staged"
	TemplateTest                 TemplateType = "test"
)

// AllTemplateTypes follows the AI.md PART 17 "Default Templates" table.
var AllTemplateTypes = []TemplateType{
	TemplateSecurityAlert,
	TemplateSecurityReportAck,
	TemplateSecurityReportStatus,
	TemplateBackupCompleted,
	TemplateBackupFailed,
	TemplateSSLExpiring,
	TemplateSSLRenewed,
	TemplateSSLRenewalFailed,
	TemplateSchedulerError,
	TemplateStartup,
	TemplateShutdown,
	TemplateDiskLow,
	TemplateDatabaseError,
	TemplateDatabaseRecovered,
	TemplateMaintenanceEntered,
	TemplateSelfHealingExhausted,
	TemplateMaintenanceRecovered,
	TemplateUpdateAvailable,
	TemplateUpdateInstalled,
	TemplateUpdateFailed,
	TemplateUpdateStaged,
	TemplateTest,
}

// IsValidTemplateType reports whether t is one of the PART 17 templates.
func IsValidTemplateType(t TemplateType) bool {
	for _, known := range AllTemplateTypes {
		if known == t {
			return true
		}
	}
	return false
}

// TemplateData holds common template variables for constructing vars maps.
// Kept for backward compatibility in helpers that build vars maps.
type TemplateData struct {
	SiteName     string
	SiteURL      string
	Year         int
	SupportEmail string
}

// NewTemplateData creates template data with defaults
func NewTemplateData(siteName, siteURL, supportEmail string) *TemplateData {
	return &TemplateData{
		SiteName:     siteName,
		SiteURL:      siteURL,
		Year:         time.Now().Year(),
		SupportEmail: supportEmail,
	}
}

// VarsMap returns the common variables as a map for template substitution
func (td *TemplateData) VarsMap() map[string]string {
	return map[string]string{
		"app_name":              td.SiteName,
		"app_url":               td.SiteURL,
		"fqdn":                  templateURLHostname(td.SiteURL),
		"notification_reply_to": td.SupportEmail,
		"year":                  fmt.Sprintf("%d", td.Year),
		"timestamp":             localizedformat.FormatTimeInZone(time.Now(), "en", localizedformat.ServerLocation()),
	}
}

func templateURLHostname(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// EmailTemplate manages email template rendering.
// Templates use the format:
//
//	Subject: {subject text}
//	---
//	Plain text body with {variable} substitutions.
type EmailTemplate struct{}

// NewEmailTemplate creates a new email template manager
func NewEmailTemplate() *EmailTemplate {
	return &EmailTemplate{}
}

// Render renders a template with {variable} substitutions from vars.
// Returns the subject line and body text.
func (et *EmailTemplate) Render(templateType TemplateType, vars map[string]string) (subject string, body string, err error) {
	return et.RenderLocalized(templateType, "en", vars)
}

// RenderLocalized renders a configured or embedded email template using the
// requested locale for the embedded subject and body strings.
func (et *EmailTemplate) RenderLocalized(templateType TemplateType, lang string, vars map[string]string) (subject string, body string, err error) {
	knownVars := previewVariableNamesForLocale(lang, vars["app_name"], vars["app_url"])
	renderVars := templateVarsWithNA(vars, knownVars)
	text, ok := loadCustomTemplate(templateType)
	if ok {
		customVars := templateVarsWithNA(vars, templateVariableNamesForLocale(templateType, lang, vars["app_name"], vars["app_url"]))
		rendered := replaceTemplateVars(text, customVars)
		if unresolvedTemplateVariable.MatchString(rendered) {
			ok = false
		} else if subject, body, err = parseTemplate(rendered); err == nil {
			return subject, body, nil
		} else {
			ok = false
		}
	}
	if !ok {
		text, ok = loadDefaultTemplate(templateType)
		if !ok {
			return "", "", fmt.Errorf("template %s not found", templateType)
		}
	}
	localizedVars := make(map[string]string, len(renderVars)+2)
	for key, value := range renderVars {
		localizedVars[key] = value
	}
	localizedVars["subject"] = localizedEmailString(lang, templateType, "subject", renderVars)
	localizedVars["body"] = localizedEmailString(lang, templateType, "body", renderVars)
	rendered := replaceTemplateVars(text, localizedVars)
	if unresolvedTemplateVariable.MatchString(rendered) {
		return "", "", fmt.Errorf("template %s has an unknown variable", templateType)
	}
	return parseTemplate(rendered)
}

func localizedEmailString(lang string, templateType TemplateType, field string, vars map[string]string) string {
	key := "email.templates." + string(templateType) + "." + field
	if templateType == TemplateSecurityReportAck {
		if field == "subject" {
			key = "email.security_report.ack_subject"
		} else {
			return fmt.Sprintf("%s\n\n%s %s\n%s %s\n",
				i18n.T(lang, "email.security_report.ack_heading"),
				i18n.T(lang, "email.security_report.label_tracking_id"), vars["tracking_id"],
				i18n.T(lang, "email.security_report.label_status"), vars["status_url"])
		}
	}
	if templateType == TemplateSecurityReportStatus {
		key = "email.security_report_status." + field
	}
	return ReplaceVars(i18n.T(lang, key), vars)
}

// loadCustomTemplate returns an operator-provided template override from
// {config_dir}/template/email/{type}.txt if it exists and is readable.
// Per AI.md PART 17, custom templates take precedence over embedded defaults.
func loadCustomTemplate(templateType TemplateType) (string, bool) {
	configDir := config.GetConfigDir()
	if configDir == "" {
		return "", false
	}
	path := filepath.Join(configDir, "template", "email", string(templateType)+".txt")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", false
	}
	return text, true
}

// ReplaceVars replaces all {variable} placeholders in text with values from vars
func ReplaceVars(text string, vars map[string]string) string {
	for key, val := range vars {
		text = strings.ReplaceAll(text, "{"+key+"}", val)
	}
	return text
}

func templateVarsWithNA(vars, knownVars map[string]string) map[string]string {
	completed := make(map[string]string, len(vars)+len(knownVars))
	for key, value := range vars {
		completed[key] = value
	}
	for key := range knownVars {
		if strings.TrimSpace(completed[key]) == "" {
			completed[key] = "n/a"
		}
	}
	return completed
}

func replaceTemplateVars(text string, vars map[string]string) string {
	return unresolvedTemplateVariable.ReplaceAllStringFunc(text, func(variable string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(variable, "{"), "}")
		if value, ok := vars[name]; ok {
			return value
		}
		return variable
	})
}

// parseTemplate splits the rendered template text into subject and body.
// Expects: first line "Subject: {subject}", then "---", then body.
func parseTemplate(text string) (subject, body string, err error) {
	lines := splitLines(text)
	if len(lines) == 0 {
		return "", "", fmt.Errorf("template is empty")
	}
	firstLine := strings.TrimSpace(lines[0])
	if strings.HasPrefix(firstLine, "Subject:") {
		subject = strings.TrimSpace(strings.TrimPrefix(firstLine, "Subject:"))
	} else {
		subject = firstLine
	}
	if subject == "" {
		return "", "", fmt.Errorf("subject cannot be empty")
	}
	bodyStart := 1
	separatorFound := false
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			bodyStart = i + 1
			separatorFound = true
			break
		}
	}
	if !separatorFound {
		return "", "", fmt.Errorf("invalid template syntax at line 1")
	}
	body = joinLines(lines[bodyStart:])
	if strings.TrimSpace(body) == "" {
		return "", "", fmt.Errorf("body cannot be empty")
	}
	return subject, body, nil
}

func splitLines(s string) []string {
	var lines []string
	var current bytes.Buffer
	for _, r := range s {
		if r == '\n' {
			lines = append(lines, current.String())
			current.Reset()
		} else {
			current.WriteRune(r)
		}
	}
	if current.Len() > 0 {
		lines = append(lines, current.String())
	}
	return lines
}

func joinLines(lines []string) string {
	var buf bytes.Buffer
	for i, line := range lines {
		if i > 0 {
			buf.WriteRune('\n')
		}
		buf.WriteString(line)
	}
	return buf.String()
}

// PreviewTemplate renders a template with sample data for UI preview
func (et *EmailTemplate) PreviewTemplate(templateType TemplateType, siteName, siteURL string, replyTo ...string) (subject string, body string, err error) {
	return et.PreviewTemplateLocalized(templateType, "en", siteName, siteURL, replyTo...)
}

// PreviewTemplateLocalized renders a preview using the selected email locale.
func (et *EmailTemplate) PreviewTemplateLocalized(templateType TemplateType, lang, siteName, siteURL string, replyTo ...string) (subject string, body string, err error) {
	previewText := func(name string) string {
		return i18n.T(lang, "email.preview_samples."+name)
	}
	vars := map[string]string{
		"app_name":              siteName,
		"app_url":               siteURL,
		"fqdn":                  templateURLHostname(siteURL),
		"timestamp":             localizedformat.FormatTimeInZone(time.Now(), lang, localizedformat.ServerLocation()),
		"year":                  fmt.Sprintf("%d", time.Now().Year()),
		"event":                 previewText("event"),
		"ip":                    "192.168.1.100",
		"details":               previewText("details"),
		"severity":              "warning",
		"action_required":       previewText("action_required"),
		"filename":              siteName + "_backup_2006-01-02_150405.tar.gz",
		"size":                  "12.5 MB",
		"error":                 previewText("error"),
		"since":                 "2026-06-14 02:00:00 UTC",
		"expires_in":            "14 days",
		"expiry_date":           "2026-07-01",
		"valid_until":           "2027-07-01",
		"days_left":             "3",
		"next_retry":            "2026-06-14 03:00:00 UTC",
		"previous_version":      "1.0.0",
		"domain":                templateURLHostname(siteURL),
		"task_name":             "geoip_update",
		"hostname":              "scourli.example.com",
		"mode":                  "production",
		"path":                  "/var/lib/" + config.InternalOrg + "/" + config.InternalName,
		"used_percent":          "91.4",
		"free":                  "4.2 GB",
		"threshold_percent":     "85",
		"next_run":              "2026-06-14 03:00:00 UTC",
		"alert_type":            previewText("alert_type"),
		"alert_level":           "warning",
		"message":               previewText("message"),
		"period_start":          "2026-06-06",
		"period_end":            "2026-06-13",
		"total_searches":        "15000",
		"error_count":           "12",
		"current_version":       "1.0.0",
		"new_version":           "1.1.0",
		"release_date":          "2026-06-13",
		"channel":               "stable",
		"release_notes":         previewText("release_notes"),
		"update_url":            siteURL + "/update",
		"scheduled_at":          "2026-06-14 02:00:00 UTC",
		"duration":              "30 minutes",
		"stage":                 "replace",
		"cause":                 previewText("cause"),
		"reason":                previewText("reason"),
		"affected_services":     "scourli, alerts",
		"breach_description":    previewText("breach_description"),
		"affected_users":        "0",
		"ip_addresses":          "10.0.0.1, 10.0.0.2",
		"sent_at":               localizedformat.FormatTimeInZone(time.Now(), lang, localizedformat.ServerLocation()),
		"notification_reply_to": "",
		"onion_url":             "",
		"onion_address":         "",
		"i2p_url":               "",
		"i2p_address":           "",
		"tracking_id":           "sec_0123456789abcdef",
		"status":                i18n.T(lang, "security.report_status_state_triaged"),
		"recovered_at":          localizedformat.FormatTimeInZone(time.Now(), lang, localizedformat.ServerLocation()),
		"status_url":            siteURL + "/server/security/report/sec_0123456789abcdef?token=sample-one-shot-token",
	}
	if templateType == TemplateSecurityAlert {
		vars["subject_prefix"] = i18n.T(lang, "email.security_alert.subject_prefix")
		vars["heading"] = i18n.T(lang, "email.security_alert.heading")
		vars["label_source_ip"] = i18n.T(lang, "email.security_alert.label_source_ip")
		vars["label_details"] = i18n.T(lang, "email.security_alert.label_details")
		vars["label_from"] = i18n.T(lang, "email.common.label_from")
		vars["label_time"] = i18n.T(lang, "email.common.label_time")
	}
	if templateType == TemplateUpdateAvailable {
		vars["subject_prefix"] = i18n.T(lang, "email.update_available.subject_prefix")
		vars["heading"] = i18n.T(lang, "email.update_available.heading")
		vars["intro"] = i18n.Tf(lang, "email.update_available.intro", "app_name", siteName)
		vars["label_current_version"] = i18n.T(lang, "email.update_available.label_current_version")
		vars["label_new_version"] = i18n.T(lang, "email.update_available.label_new_version")
		vars["label_release_date"] = i18n.T(lang, "email.update_available.label_release_date")
		vars["label_channel"] = i18n.T(lang, "email.update_available.label_channel")
		vars["label_release_notes"] = i18n.T(lang, "email.update_available.label_release_notes")
		vars["label_view_update"] = i18n.T(lang, "email.update_available.label_view_update")
	}
	if templateType == TemplateUpdateFailed {
		vars["stage"] = "replace"
		vars["reason"] = previewText("reason")
	}
	if templateType == TemplateMaintenanceRecovered {
		vars["cause"] = i18n.T(lang, "email.maintenance.cause_self_healing")
		vars["recovered_at"] = localizedformat.FormatTimeInZone(time.Now(), lang, localizedformat.ServerLocation())
		vars["status"] = i18n.T(lang, "health.healthy")
	}
	for key, value := range previewVariableNamesForLocale(lang, siteName, siteURL) {
		if _, exists := vars[key]; !exists {
			vars[key] = value
		}
	}
	if len(replyTo) > 0 && replyTo[0] != "" {
		vars["notification_reply_to"] = replyTo[0]
	}
	return et.RenderLocalized(templateType, lang, vars)
}

var unresolvedTemplateVariable = regexp.MustCompile(`\{[^{}]+\}`)

// ValidateTemplates renders every built-in and configured template with the
// PART 17 preview sample and returns blocking validation errors.
func (et *EmailTemplate) ValidateTemplates(siteName, siteURL string, replyTo ...string) (map[TemplateType][2]string, []error, []string) {
	return et.ValidateTemplatesLocalized("en", siteName, siteURL, replyTo...)
}

// ValidateTemplatesLocalized renders previews and diagnostics in the selected
// locale while validating embedded and operator-authored templates.
func (et *EmailTemplate) ValidateTemplatesLocalized(lang, siteName, siteURL string, replyTo ...string) (map[TemplateType][2]string, []error, []string) {
	previews := make(map[TemplateType][2]string, len(AllTemplateTypes))
	var validationErrors []error
	var warnings []string
	for _, templateType := range AllTemplateTypes {
		if raw, ok := loadCustomTemplate(templateType); ok {
			known := templateVariableNamesForLocale(templateType, lang, siteName, siteURL)
			for _, variable := range unresolvedTemplateVariable.FindAllString(raw, -1) {
				name := strings.TrimSuffix(strings.TrimPrefix(variable, "{"), "}")
				if _, exists := known[name]; !exists {
					message := "Unknown variable: " + variable
					if suggestion := closestTemplateVariable(name, known); suggestion != "" {
						message += ". Did you mean {" + suggestion + "}?"
					}
					validationErrors = append(validationErrors, fmt.Errorf("%s: %s", templateType, message))
					break
				}
			}
			if _, _, err := parseTemplate(raw); err != nil {
				validationErrors = append(validationErrors, fmt.Errorf("%s: %w", templateType, err))
			}
		}
		subject, body, err := et.PreviewTemplateLocalized(templateType, lang, siteName, siteURL, replyTo...)
		if err != nil {
			validationErrors = append(validationErrors, fmt.Errorf("%s: %w", templateType, err))
			continue
		}
		previews[templateType] = [2]string{subject, body}
		if len([]rune(subject)) > 78 {
			warnings = append(warnings, fmt.Sprintf("%s: subject is longer than 78 characters", templateType))
		}
		if templateType == TemplateSecurityAlert && !strings.Contains(strings.ToLower(body), "contact") {
			warnings = append(warnings, fmt.Sprintf("%s: recommended contact information is missing", templateType))
		}
		for _, rendered := range []string{subject, body} {
			if unknown := unresolvedTemplateVariable.FindString(rendered); unknown != "" {
				validationErrors = append(validationErrors, fmt.Errorf("%s: Unknown variable: %s", templateType, unknown))
				break
			}
		}
		if strings.TrimSpace(subject) == "" {
			validationErrors = append(validationErrors, fmt.Errorf("%s: Subject cannot be empty", templateType))
		}
		if strings.TrimSpace(body) == "" {
			validationErrors = append(validationErrors, fmt.Errorf("%s: Body cannot be empty", templateType))
		}
	}
	return previews, validationErrors, warnings
}

func closestTemplateVariable(name string, known map[string]string) string {
	best, bestDistance := "", 3
	for candidate := range known {
		distance := templateEditDistance(name, candidate)
		if distance < bestDistance {
			best, bestDistance = candidate, distance
		}
	}
	return best
}

func templateEditDistance(left, right string) int {
	previous := make([]int, len(right)+1)
	for index := range previous {
		previous[index] = index
	}
	for leftIndex, leftRune := range left {
		current := make([]int, len(right)+1)
		current[0] = leftIndex + 1
		for rightIndex, rightRune := range right {
			cost := 0
			if leftRune != rightRune {
				cost = 1
			}
			current[rightIndex+1] = min(current[rightIndex]+1, previous[rightIndex+1]+1, previous[rightIndex]+cost)
		}
		previous = current
	}
	return previous[len(right)]
}

func previewVariableNames(siteName, siteURL string) map[string]string {
	return previewVariableNamesForLocale("en", siteName, siteURL)
}

func templateVariableNamesForLocale(templateType TemplateType, lang, siteName, siteURL string) map[string]string {
	all := previewVariableNamesForLocale(lang, siteName, siteURL)
	allowed := make(map[string]string)
	for _, name := range []string{
		"app_name", "app_url", "fqdn", "onion_url", "onion_address", "i2p_url", "i2p_address",
		"notification_reply_to", "timestamp", "year",
	} {
		allowed[name] = all[name]
	}
	for _, name := range templateVariableNames[templateType] {
		if value, exists := all[name]; exists {
			allowed[name] = value
		}
	}
	return allowed
}

var templateVariableNames = map[TemplateType][]string{
	TemplateSecurityAlert:        {"event", "ip", "details"},
	TemplateSecurityReportAck:    {"tracking_id", "status_url"},
	TemplateSecurityReportStatus: {"tracking_id", "status"},
	TemplateBackupCompleted:      {"filename", "size"},
	TemplateBackupFailed:         {"filename", "size", "error"},
	TemplateSSLExpiring:          {"certificate_domain", "expires_in", "expiry_date"},
	TemplateSSLRenewed:           {"certificate_domain", "valid_until"},
	TemplateSSLRenewalFailed:     {"certificate_domain", "error", "expires_in", "expiry_date", "next_retry"},
	TemplateSchedulerError:       {"task_name", "error", "next_run"},
	TemplateStartup:              {"hostname", "version", "mode"},
	TemplateShutdown:             {"hostname", "version", "mode", "reason"},
	TemplateDiskLow:              {"path", "used_percent", "free", "threshold_percent"},
	TemplateDatabaseError:        {"error", "since"},
	TemplateDatabaseRecovered:    {"since", "duration", "replayed", "conflicts"},
	TemplateMaintenanceEntered:   {"reason", "since"},
	TemplateSelfHealingExhausted: {"reason", "attempts", "since"},
	TemplateMaintenanceRecovered: {"cause", "recovered_at", "status"},
	TemplateUpdateAvailable:      {"current_version", "new_version", "channel"},
	TemplateUpdateInstalled:      {"previous_version", "new_version"},
	TemplateUpdateFailed:         {"version", "stage", "reason"},
}

func previewVariableNamesForLocale(lang, siteName, siteURL string) map[string]string {
	previewText := func(name string) string {
		return i18n.T(lang, "email.preview_samples."+name)
	}
	return map[string]string{
		"app_name": siteName, "app_url": siteURL, "fqdn": templateURLHostname(siteURL), "version": "1.0.0",
		"timestamp": localizedformat.FormatTimeInZone(time.Now(), lang, localizedformat.ServerLocation()), "year": fmt.Sprint(time.Now().Year()),
		"event": previewText("event"), "ip": "192.168.1.100", "details": previewText("details"),
		"severity": "warning", "action_required": previewText("action_required"), "filename": "sample.tar.gz",
		"heading": previewText("heading"), "intro": previewText("intro"),
		"label_details":         i18n.T(lang, "email.security_alert.label_details"),
		"label_from":            i18n.T(lang, "email.common.label_from"),
		"label_source_ip":       i18n.T(lang, "email.security_alert.label_source_ip"),
		"label_time":            i18n.T(lang, "email.common.label_time"),
		"label_current_version": i18n.T(lang, "email.update_available.label_current_version"),
		"label_new_version":     i18n.T(lang, "email.update_available.label_new_version"),
		"label_release_date":    i18n.T(lang, "email.update_available.label_release_date"),
		"label_channel":         i18n.T(lang, "email.update_available.label_channel"),
		"label_release_notes":   i18n.T(lang, "email.update_available.label_release_notes"),
		"label_view_update":     i18n.T(lang, "email.update_available.label_view_update"),
		"manual_update_command": config.ProjectName + " --update yes", "subject_prefix": "[Scourli]",
		"size": "12.5 MB", "error": previewText("error"), "since": localizeEmailTimestamp("2026-06-14 02:00:00 UTC", lang),
		"replayed": "12", "conflicts": "1",
		"expires_in": "14 days", "expiry_date": localizeEmailDate("2026-07-01", lang), "valid_until": localizeEmailDate("2027-07-01", lang),
		"days_left": "3", "next_retry": localizeEmailTimestamp("2026-06-14 03:00:00 UTC", lang), "previous_version": "1.0.0",
		"domain": templateURLHostname(siteURL), "certificate_domain": templateURLHostname(siteURL), "task_name": "geoip_update", "hostname": "scourli.example.com",
		"mode": "production", "path": "/var/lib/" + config.InternalOrg + "/" + config.InternalName, "used_percent": "91.4",
		"free": "4.2 GB", "threshold_percent": "85", "next_run": localizeEmailTimestamp("2026-06-14 03:00:00 UTC", lang),
		"alert_type": previewText("alert_type"), "alert_level": "warning", "message": previewText("message"),
		"period_start": "2026-06-06", "period_end": "2026-06-13", "total_searches": "15000",
		"error_count": "12", "current_version": "1.0.0", "new_version": "1.1.0", "channel": "stable",
		"release_date": localizeEmailDate("2026-06-13", lang), "release_notes": previewText("release_notes"),
		"update_url": siteURL + "/update", "scheduled_at": localizeEmailTimestamp("2026-06-14 02:00:00 UTC", lang),
		"duration": "30 minutes", "stage": "replace", "reason": previewText("reason"), "cause": previewText("cause"), "affected_services": "scourli",
		"attempts":           "3",
		"breach_description": previewText("breach_description"), "affected_users": "0", "ip_addresses": "192.168.1.100",
		"sent_at": localizedformat.FormatTimeInZone(time.Now(), lang, localizedformat.ServerLocation()), "notification_reply_to": "",
		"onion_url": "", "onion_address": "", "i2p_url": "", "i2p_address": "",
		"tracking_id": "sec_0123456789abcdef", "status": "Triaged", "status_url": siteURL + "/status",
		"recovered_at": localizedformat.FormatTimeInZone(time.Now(), lang, localizedformat.ServerLocation()),
	}
}

// TemplateInfo contains metadata about an email template
type TemplateInfo struct {
	Type           TemplateType `json:"type"`
	Name           string       `json:"name"`
	Description    string       `json:"description"`
	IsAccountEmail bool         `json:"is_account_email"`
}

// GetAllTemplateTypes returns a list of all available email template types
func GetAllTemplateTypes() []TemplateInfo {
	return []TemplateInfo{
		{TemplateSecurityAlert, "Security Alert", "Security-related notifications", false},
		{TemplateSecurityReportAck, "Security Report Acknowledgment", "Receipt acknowledgment with tracking ID and one-shot status URL only", false},
		{TemplateSecurityReportStatus, "Security Report Status", "Researcher status notice containing tracking ID and status only", false},
		{TemplateBackupCompleted, "Backup Completed", "Backup completion notification", false},
		{TemplateBackupFailed, "Backup Failed", "Backup failure notification", false},
		{TemplateSSLExpiring, "SSL Expiring", "SSL certificate expiration warning", false},
		{TemplateSSLRenewed, "SSL Renewed", "SSL certificate renewal confirmation", false},
		{TemplateSSLRenewalFailed, "SSL Renewal Failed", "SSL certificate renewal failure notification", false},
		{TemplateSchedulerError, "Scheduler Error", "Scheduled task failure notification", false},
		{TemplateStartup, "Server Started", "Server startup notification", false},
		{TemplateShutdown, "Server Stopped", "Server shutdown notification", false},
		{TemplateDiskLow, "Disk Space Low", "Low disk space notification", false},
		{TemplateDatabaseError, "Database Connection Problem", "Database connection failure notification", false},
		{TemplateDatabaseRecovered, "Database Recovered", "Remote database recovery and mirror replay summary", false},
		{TemplateMaintenanceEntered, "Maintenance Started", "Maintenance mode entry notification", false},
		{TemplateSelfHealingExhausted, "Self-Healing Limit", "Operator action notification when automatic recovery is exhausted", false},
		{TemplateMaintenanceRecovered, "Server Recovered", "Maintenance recovery notification", false},
		{TemplateUpdateAvailable, "Update Available", "New version available notification", false},
		{TemplateUpdateInstalled, "Update Installed", "Self-update completion notification", false},
		{TemplateUpdateFailed, "Update Failed", "Self-update failure notification", false},
		{TemplateUpdateStaged, "Update Staged", "Verified update staged; restart applies it", false},
		{TemplateTest, "Test Email", "Test email to verify SMTP configuration", false},
	}
}

// IsAccountEmail returns true if the template is for account/security emails.
// This project has no user accounts; all templates are operator/system notifications.
func IsAccountEmail(_ TemplateType) bool {
	return false
}
