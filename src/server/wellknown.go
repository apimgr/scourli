package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/security"
	"github.com/apimgr/scourli/src/swagger"
)

var llmsMarkdownLinkPattern = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)

// handleWellKnownChangePassword handles /.well-known/change-password per RFC 8615.
// Per IDEA.md, this project has no user accounts and no admin web UI — there is
// nothing for an end user to change. Respond with 404 so clients fall back.
func (s *Server) handleWellKnownChangePassword(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}

// handleWellKnownCatchAll handles unknown /.well-known/* paths per AI.md PART 11.
// Per spec: unsupported entries MUST return 404 Not Found.
// Per spec: GET and HEAD are the only valid methods; other methods return 405.
// Per spec: /.well-known/ itself MUST NOT list a directory index.
func (s *Server) handleWellKnownCatchAll(w http.ResponseWriter, r *http.Request) {
	// Only GET and HEAD are valid for /.well-known/**
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, i18n.RequestString(r, "errors.method_not_allowed"), http.StatusMethodNotAllowed)
		return
	}
	// Unknown well-known path — return 404
	http.NotFound(w, r)
}

// wellKnownMethods restricts every /.well-known route, including explicit
// handlers, to the GET and HEAD methods required by AI.md PART 11.
func wellKnownMethods(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.URL.Path == "/.well-known" || strings.HasPrefix(r.URL.Path, "/.well-known/")) &&
			r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, i18n.RequestString(r, "errors.method_not_allowed"), http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleRobotsTxt serves robots.txt per AI.md spec
// This is the enhanced handler that replaces the basic one
func (s *Server) handleRobotsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// Cache for 1 day per AI.md spec
	w.Header().Set("Cache-Control", "public, max-age=86400")

	web := s.config.Web

	// Header comment per AI.md spec
	writeResponseFormatted(w, "# %s\n", i18n.RequestString(r, "wellknown.robots_comment"))
	writeResponseFormatted(w, "# %s\n", s.config.Server.Title)
	writeResponseText(w, "\n")

	writeResponseText(w, "User-agent: *\n")

	// Allow paths (default: /, /api)
	allowPaths := web.Robots.Allow
	if len(allowPaths) == 0 {
		allowPaths = []string{"/", "/api"}
	}
	for _, path := range allowPaths {
		writeResponseFormatted(w, "Allow: %s\n", path)
	}

	// Deny paths (no defaults — there is no admin panel in this project).
	for _, path := range web.Robots.Deny {
		writeResponseFormatted(w, "Disallow: %s\n", path)
	}

	// Add sitemap URL per AI.md spec
	writeResponseText(w, "\n")
	writeResponseFormatted(w, "Sitemap: %s\n", httputil.BuildURL(r, "/sitemap.xml"))
}

// handleSecurityTxtEnhanced serves security.txt per RFC 9116 and AI.md PART 11.
// Required fields: Contact, Expires
// Optional fields: Encryption, Preferred-Languages, Canonical
// Per AI.md PART 11 "Security Reports — Coordinated Disclosure Pipeline", three
// Clearnet Contact lines use RFC 9116 preference order: report_url, the
// rotating contact-form URL, then the mailto fallback. Tor requests use the
// dedicated overlay-safe variant below.
func (s *Server) handleSecurityTxtEnhanced(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if overlay, ok := httputil.OverlayURLFromRequest(r); ok && overlay.Kind == "tor" {
		s.handleTorSecurityTxt(w, r)
		return
	}
	// Cache for 1 day per AI.md spec
	w.Header().Set("Cache-Control", "public, max-age=86400")

	webSecurity := s.config.Web.Security
	// Contact 1 (REQUIRED per RFC 9116): primary vulnerability-reporting channel
	if webSecurity.ReportURL != "" {
		if _, ok := httputil.BuildAbsoluteURL(r, "/"); ok {
			writeResponseFormatted(w, "Contact: %s\n", webSecurity.ReportURL)
		}
	}

	// Contact 2: rotating report-form URL per AI.md PART 11.
	if s.config.Server.Pages.Contact.Enabled {
		securityID := security.GenerateSecurityID(s.config.Server.Security.InstallationSecret, time.Now().Unix())
		if contactURL, ok := httputil.BuildAbsoluteURL(r, "/server/contact?security_id="+url.QueryEscape(securityID)); ok {
			writeResponseFormatted(w, "Contact: %s\n", contactURL)
		}
	}

	// Contact 3: mailto: fallback
	// Uses security.contact then general.contact per AI.md PART 12 fallback chain
	contact := webSecurity.Contact
	if contact == "" && s.config.Server.Contact.Security.Email != "" {
		contact = s.config.Server.Contact.Security.Email
	}
	if contact == "" && s.config.Server.Contact.General.Email != "" {
		contact = s.config.Server.Contact.General.Email
	}
	if contact == "" {
		// Fallback to fqdn-based security email
		if _, fqdn, _ := httputil.GetURLVars(r); fqdn != "" {
			contact = "security@" + fqdn
		}
	}
	// Ensure mailto: prefix for email addresses
	if strings.Contains(contact, "@") && !strings.HasPrefix(contact, "mailto:") && !strings.HasPrefix(contact, "https://") && !strings.HasPrefix(contact, "tel:") {
		contact = "mailto:" + contact
	}
	if contact != "" {
		writeResponseFormatted(w, "Contact: %s\n", contact)
	}

	// Expires (REQUIRED per RFC 9116)
	// Must be in ISO 8601 format (YYYY-MM-DDTHH:MM:SSZ)
	expires := webSecurity.Expires
	if expires == "" {
		// Default: 1 year from now (auto-renewed yearly per AI.md)
		expiryTime := time.Now().AddDate(1, 0, 0)
		expires = expiryTime.UTC().Format(time.RFC3339)
	}
	writeResponseFormatted(w, "Expires: %s\n", expires)

	// Encryption (OPTIONAL per RFC 9116): only when a keypair exists and
	// publishing is enabled, per AI.md PART 11 GPG Keypair Management.
	if webSecurity.PublishPGPKey {
		if _, err := security.LoadPublicKey(config.GetConfigDir()); err == nil {
			if encryptionURL := httputil.BuildURL(r, "/.well-known/pgp-key.asc"); encryptionURL != "" {
				writeResponseFormatted(w, "Encryption: %s\n", encryptionURL)
			}
		}
	}

	// Preferred-Languages (OPTIONAL per RFC 9116)
	// Auto-generated from i18n config per AI.md
	languages := s.getPreferredLanguages()
	if len(languages) > 0 {
		writeResponseFormatted(w, "Preferred-Languages: %s\n", strings.Join(languages, ", "))
	}

	// Canonical (OPTIONAL per RFC 9116)
	// Canonical URL of the security.txt file
	if canonicalURL, ok := httputil.BuildAbsoluteURL(r, "/.well-known/security.txt"); ok {
		writeResponseFormatted(w, "Canonical: %s\n", canonicalURL)
	}
}

func (s *Server) handleTorSecurityTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	contacts := make([]string, 0, 2)
	if s.config.Server.Pages.Contact.Enabled {
		securityID := security.GenerateSecurityID(s.config.Server.Security.InstallationSecret, time.Now().Unix())
		if contactURL := httputil.BuildURL(r, "/server/contact?security_id="+url.QueryEscape(securityID)); contactURL != "" {
			contacts = append(contacts, contactURL)
		}
	}
	if contactEmail := strings.TrimSpace(s.config.Server.Tor.ContactEmail); contactEmail != "" {
		if !strings.HasPrefix(strings.ToLower(contactEmail), "mailto:") {
			contactEmail = "mailto:" + contactEmail
		}
		contacts = append(contacts, contactEmail)
	}
	if len(contacts) == 0 {
		http.NotFound(w, r)
		return
	}
	for _, contact := range contacts {
		writeResponseFormatted(w, "Contact: %s\n", contact)
	}
	if policyURL := httputil.BuildURL(r, "/server/security/policy"); policyURL != "" {
		writeResponseFormatted(w, "Policy: %s\n", policyURL)
	}
	expires := s.config.Web.Security.Expires
	if expires == "" {
		expires = time.Now().AddDate(1, 0, 0).UTC().Format(time.RFC3339)
	}
	writeResponseFormatted(w, "Expires: %s\n", expires)
}

// handlePGPKeyAsc serves the project's PGP public key per AI.md PART 11
// Public Pages table: "/.well-known/pgp-key.asc" — 404 if no keypair has been
// generated yet, or if publishing is disabled via web.security.publish_pgp_key.
func (s *Server) handlePGPKeyAsc(w http.ResponseWriter, r *http.Request) {
	if !s.config.Web.Security.PublishPGPKey {
		http.NotFound(w, r)
		return
	}

	pubArmor, err := security.LoadPublicKey(config.GetConfigDir())
	if err != nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "application/pgp-keys")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	writeResponseText(w, pubArmor)
}

// getPreferredLanguages returns the list of supported languages for security.txt
// Per AI.md: auto-generated from i18n config
func (s *Server) getPreferredLanguages() []string {
	// Get supported languages from i18n manager
	if s.i18nManager != nil {
		return s.i18nManager.SupportedLanguageCodes()
	}

	// Fallback to default supported languages
	return i18n.DefaultSupportedLanguages()
}

// extractHostFromURL extracts the hostname from a URL
func extractHostFromURL(urlStr string) string {
	host := urlStr
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")

	// Remove port if present
	if colonIdx := strings.Index(host, ":"); colonIdx != -1 {
		host = host[:colonIdx]
	}

	// Remove path if present
	if slashIdx := strings.Index(host, "/"); slashIdx != -1 {
		host = host[:slashIdx]
	}

	return host
}

// handleLlmsTxt serves /.well-known/llms.txt and /llms.txt per AI.md spec.
// Tells AI agents what the application does and what API endpoints are available.
func (s *Server) handleLlmsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// Cache for 1 day per AI.md spec
	w.Header().Set("Cache-Control", "public, max-age=86400")

	apiVersion := version.APIVersion

	localized := func(key string) string { return i18n.RequestString(r, "wellknown."+key) }
	// Header
	writeResponseFormatted(w, "# %s\n", s.config.Server.Title)
	if description := strings.TrimSpace(s.config.Server.Description); description != "" {
		writeResponseFormatted(w, "> %s\n", description)
	}
	if s.config.Branding.Tagline != "" {
		writeResponseFormatted(w, "> %s\n", s.config.Branding.Tagline)
	}
	writeResponseText(w, "\n")

	// API section
	writeResponseFormatted(w, "## %s\n", localized("api_heading"))
	if apiURL, ok := httputil.BuildAbsoluteURL(r, "/api/"+apiVersion); ok {
		writeResponseFormatted(w, "%s: %s\n", localized("base_url"), apiURL)
	}
	writeResponseFormatted(w, "%s: %s %s %s\n", localized("authentication"), localized("rest_open"), localized("token_ownership"), localized("mcp_bearer"))
	writeRateLimit := func(label string, limit config.RateLimitEndpointConfig) {
		if limit.Requests <= 0 || limit.Window <= 0 {
			return
		}
		if limit.Window == 60 {
			writeResponseFormatted(w, "%s: %s\n", label, i18n.RequestFormat(r, "wellknown.rate_per_minute", "count", strconv.Itoa(limit.Requests)))
			return
		}
		writeResponseFormatted(w, "%s: %s\n", label, i18n.RequestFormat(r, "wellknown.rate_per_window", "count", strconv.Itoa(limit.Requests), "seconds", strconv.Itoa(limit.Window)))
	}
	writeRateLimit(localized("rate_limit_read"), s.config.Server.RateLimit.Read)
	writeRateLimit(localized("rate_limit_write"), s.config.Server.RateLimit.Write)
	if mcpURL, ok := httputil.BuildAbsoluteURL(r, "/mcp"); ok {
		writeResponseFormatted(w, "%s: %s (Streamable HTTP; %s)\n", localized("mcp"), mcpURL, localized("mcp_bearer"))
	}
	writeResponseText(w, "\n")

	// Endpoints section comes from the shared API route registry.
	if s.config.Web.LLMS.IncludeEndpoints {
		writeResponseFormatted(w, "## %s\n", localized("endpoints"))
		for _, route := range s.apiHandler.RegisteredRoutes() {
			if !route.Listed || route.Internal || route.Auth == "operator" || route.Auth == "service" ||
				(!strings.HasPrefix(route.Path, "/api/"+apiVersion+"/") && route.Path != "/api/autodiscover") {
				continue
			}
			summary := swagger.LocalizeOpenAPIText(i18n.RequestLanguage(r), route.Summary)
			switch route.Auth {
			case "owner":
				summary += " (" + localized("owner_token_required") + ")"
			case "token":
				summary += " (" + localized("mcp_bearer") + ")"
			}
			writeResponseFormatted(w, "- %s %s - %s\n", route.Method, strings.TrimPrefix(route.Path, "/api/"+apiVersion), summary)
		}
		writeResponseText(w, "\n")
	}

	// Capabilities
	writeResponseFormatted(w, "## %s\n", localized("capabilities"))
	writeResponseFormatted(w, "- %s\n", localized("capability_metasearch"))
	writeResponseFormatted(w, "- %s\n", localized("capability_instant"))
	writeResponseFormatted(w, "- %s\n", localized("capability_direct"))
	writeResponseFormatted(w, "- %s\n", localized("capability_privacy"))
	writeResponseText(w, "\n")

	// Contact
	apiContact := strings.TrimSpace(s.config.Server.Contact.General.Email)
	securityContact := strings.TrimSpace(s.config.Server.Contact.Security.Email)
	if apiContact != "" || securityContact != "" {
		writeResponseFormatted(w, "## %s\n", localized("contact"))
		if apiContact != "" {
			writeResponseFormatted(w, "%s: %s\n", localized("api_issues"), apiContact)
		}
		if securityContact != "" {
			writeResponseFormatted(w, "%s: %s\n", localized("security"), securityContact)
		}
	}
	if s.config.Web.LLMS.IncludeSchemas {
		if baseURL := httputil.BuildURL(r, "/"); baseURL != "" {
			specification := swagger.GenerateSpec(s.config, strings.TrimSuffix(baseURL, "/"), s.apiHandler.RegisteredRoutes())
			swagger.LocalizeSpec(specification, i18n.RequestLanguage(r))
			if data, err := json.MarshalIndent(specification, "", "  "); err == nil {
				writeResponseFormatted(w, "\n## %s\n```json\n%s\n```\n", localized("schemas"), data)
			}
		}
	}
	writeLLMSCustomSections(w, s.config.Web.LLMS.CustomSections)
}

func writeLLMSCustomSections(w http.ResponseWriter, sections []config.LLMSCustomSection) {
	invalidLogged := false
	if len(sections) > 10 {
		sections = sections[:10]
		invalidLogged = true
		slog.Warn("web.llms.custom_sections exceeds the maximum of 10 entries; ignoring remaining entries")
	}
	for _, section := range sections {
		title := strings.TrimSpace(section.Title)
		content := strings.TrimSpace(section.Content)
		if len([]rune(title)) < 1 || len([]rune(title)) > 80 || len([]rune(content)) > 4096 {
			if !invalidLogged {
				slog.Warn("skipping invalid web.llms.custom_sections entry")
				invalidLogged = true
			}
			continue
		}
		title, content = sanitizeLLMSMarkdown(title), sanitizeLLMSMarkdown(content)
		writeResponseFormatted(w, "\n## %s\n%s\n", title, content)
	}
}

func sanitizeLLMSMarkdown(content string) string {
	content = strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(content)
	return llmsMarkdownLinkPattern.ReplaceAllStringFunc(content, func(link string) string {
		parts := llmsMarkdownLinkPattern.FindStringSubmatch(link)
		target := strings.TrimSpace(parts[2])
		parsed, err := url.Parse(target)
		if err != nil || (parsed.IsAbs() && parsed.Scheme != "https") || strings.HasPrefix(target, "//") || strings.Contains(target, "\\") {
			return parts[1]
		}
		return "[" + parts[1] + "](" + target + ")"
	})
}
