package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/apimgr/scourli/src/api"
	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/email"
	"github.com/apimgr/scourli/src/health"
	"github.com/apimgr/scourli/src/i2p"
	"github.com/apimgr/scourli/src/mode"
	"github.com/apimgr/scourli/src/notify"
	"github.com/apimgr/scourli/src/security"
	"github.com/apimgr/scourli/src/widget"
	"github.com/go-chi/chi/v5"
)

const homepageWidgetFetchTimeout = 10 * time.Second

// HomepageWidgetEntry is one escaped label/value pair rendered for a widget.
type HomepageWidgetEntry struct {
	Key   string
	Value string
}

// HomepageWidgetData contains one user-requested server-rendered widget result.
type HomepageWidgetData struct {
	Requested bool
	Available bool
	Entries   []HomepageWidgetEntry
}

func (s *Server) homepageWidgetOrder(r *http.Request) []string {
	if enabled := parseWidgetCookie(r); enabled != nil {
		return append([]string{}, enabled...)
	}
	if s.widgetManager != nil {
		if defaults := s.widgetManager.GetDefaultWidgets(); len(defaults) > 0 {
			return append([]string{}, defaults...)
		}
	}
	return []string{"clock", "calculator", "quicklinks", "notes"}
}

// handleHome renders the home page
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		s.handleNotFound(w, r)
		return
	}

	data := s.newPageData(w, r, "", "home")
	data.Homepage = api.LocalizedHomepage(s.getI18nManager(), data.Lang, config.ProjectName)
	if err := api.ValidateHomepage(data.Homepage); err != nil {
		s.handleInternalError(w, r, "homepage validation", err)
		return
	}
	format := httputil.GetPreferredFormat(r)
	if format == "application/json" {
		respondJSON(w, http.StatusOK, api.APIResponse{
			OK:   true,
			Data: data.Homepage,
			Meta: &api.APIMeta{Version: apiVersionForConfig(s.config)},
		})
		return
	}

	if httputil.IsTextBrowser(r) && format == "text/html" {
		s.renderNoJSHome(w, r, data)
		return
	}

	if format == "text/plain" {
		s.renderHTMLToText(r.Context(), w, "index", data)
		return
	}

	enabled := s.homepageWidgetOrder(r)
	data.WidgetsEnabled = len(enabled) > 0
	data.EnabledWidgets = enabled
	data.HomepageDataWidgets = make(map[string]bool)
	if s.widgetManager != nil {
		for _, widgetType := range s.widgetManager.GetWidgetsByCategory(widget.CategoryData) {
			if widgetType.Type == widget.WidgetWeather {
				continue
			}
			for _, enabledType := range enabled {
				if enabledType == string(widgetType.Type) {
					data.HomepageDataWidgets[enabledType] = true
					break
				}
			}
		}
	}
	data.HomepageWidgetData = s.loadHomepageWidgetData(r, enabled)

	if err := s.renderer.RenderContext(r.Context(), w, "index", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

func (s *Server) loadHomepageWidgetData(r *http.Request, enabled []string) map[string]HomepageWidgetData {
	result := make(map[string]HomepageWidgetData)
	if s.widgetManager == nil {
		return result
	}
	requested := strings.TrimSpace(r.URL.Query().Get("load_widget"))
	if requested == "" {
		return result
	}
	allowed := false
	for _, widgetType := range enabled {
		if widgetType == requested {
			allowed = true
			break
		}
	}
	if !allowed || !s.widgetManager.IsWidgetEnabled(widget.WidgetType(requested)) {
		return result
	}
	definition := s.widgetManager.GetWidget(widget.WidgetType(requested))
	if definition == nil || definition.Category != widget.CategoryData || definition.Type == widget.WidgetWeather {
		return result
	}

	params := make(map[string]string)
	if cookie, err := r.Cookie("units"); err == nil && (cookie.Value == "metric" || cookie.Value == "imperial") {
		params["units"] = cookie.Value
	}
	ctx, cancel := context.WithTimeout(r.Context(), homepageWidgetFetchTimeout)
	defer cancel()
	fetched, err := s.widgetManager.FetchWidgetData(ctx, widget.WidgetType(requested), params)
	view := HomepageWidgetData{Requested: true}
	if err == nil && fetched != nil && fetched.Error == "" {
		view.Available = true
		view.Entries = homepageWidgetEntries(fetched.Data)
	}
	result[requested] = view
	return result
}

func homepageWidgetEntries(value any) []HomepageWidgetEntry {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return nil
	}
	entries := make([]HomepageWidgetEntry, 0, 20)
	appendHomepageWidgetEntries(&entries, normalized, "", 0)
	return entries
}

func appendHomepageWidgetEntries(entries *[]HomepageWidgetEntry, value any, path string, depth int) {
	if value == nil || len(*entries) >= 20 {
		return
	}
	if depth >= 3 {
		appendHomepageWidgetEntry(entries, path, value)
		return
	}
	switch nested := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(nested))
		for key := range nested {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			nextPath := key
			if path != "" {
				nextPath = path + " · " + key
			}
			appendHomepageWidgetEntries(entries, nested[key], nextPath, depth+1)
		}
	case []any:
		for index, item := range nested {
			nextPath := strconv.Itoa(index + 1)
			if path != "" {
				nextPath = path + " · " + nextPath
			}
			appendHomepageWidgetEntries(entries, item, nextPath, depth+1)
		}
	default:
		appendHomepageWidgetEntry(entries, path, value)
	}
}

func appendHomepageWidgetEntry(entries *[]HomepageWidgetEntry, path string, value any) {
	if path == "" || value == nil || len(*entries) >= 20 {
		return
	}
	key := strings.NewReplacer("_", " ", "-", " ").Replace(path)
	encoded, err := json.Marshal(value)
	if err != nil {
		return
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return
	}
	if text, ok := normalized.(string); ok {
		*entries = append(*entries, HomepageWidgetEntry{Key: key, Value: text})
		return
	}
	text, err := json.Marshal(normalized)
	if err == nil {
		*entries = append(*entries, HomepageWidgetEntry{Key: key, Value: string(text)})
	}
}

// handleAbout renders the about page
func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) {
	data := s.newPageData(w, r, "", "about")
	data.Title = s.getI18nManager().T(data.Lang, "nav.about")
	if description := strings.TrimSpace(data.Config.Branding.Description); description != "" {
		data.Description = description
	}

	if err := s.renderer.RenderContext(r.Context(), w, "about", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

// handlePrivacy renders the privacy page
func (s *Server) handlePrivacy(w http.ResponseWriter, r *http.Request) {
	data := privacyPageData{
		PageData:      s.newPageData(w, r, "", "privacy"),
		RequestSecure: httputil.GetProtoFromRequest(r) == "https",
	}
	data.Title = s.getI18nManager().T(data.Lang, "footer.privacy_policy")

	if err := s.renderer.RenderContext(r.Context(), w, "privacy", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

type privacyPageData struct {
	*PageData
	RequestSecure bool
}

type dpoPageData struct {
	PageData
	DPOName  string
	DPOEmail string
}

type dpoResponse struct {
	Name       string `json:"name"`
	Email      string `json:"email"`
	PrivacyURL string `json:"privacy_url"`
}

func (s *Server) dpoContact(r *http.Request) dpoResponse {
	name := strings.TrimSpace(s.config.Server.Contact.DPO.Name)
	email := strings.TrimSpace(s.config.Server.Contact.DPO.Email)
	if email == "" {
		email = strings.TrimSpace(s.config.Server.Contact.General.Email)
	}
	return dpoResponse{Name: name, Email: email, PrivacyURL: httputil.BuildURL(r, "/server/privacy")}
}

func (s *Server) handleDPO(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/server/dpo" {
		s.handleNotFound(w, r)
		return
	}
	contact := s.dpoContact(r)
	data := s.newPageData(w, r, "", "dpo")
	data.Title = s.getI18nManager().T(data.Lang, "dpo.title")
	pageData := dpoPageData{PageData: *data, DPOName: contact.Name, DPOEmail: contact.Email}
	if err := s.renderer.RenderContext(r.Context(), w, "dpo", &pageData); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

// handleContact renders the contact form and handles its submission.
// Per AI.md PART 11 "Security Reports — Coordinated Disclosure Pipeline": the
// same /server/contact route doubles as the vulnerability-report submission
// path when a valid ?security_id={id} switches the form into security mode.
func (s *Server) handleContact(w http.ResponseWriter, r *http.Request) {
	if !s.config.Server.Pages.Contact.Enabled {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost {
		s.handleContactSubmit(w, r)
		return
	}

	securityID := strings.TrimSpace(r.URL.Query().Get("security_id"))
	securityMode := false
	if isHEADOnlyRequest(r) {
		securityMode = security.ValidateSecurityID(s.config.Server.Security.InstallationSecret, securityID, time.Now().Unix())
		if !securityMode {
			if previous := s.previousInstallationSecret(); previous != "" {
				securityMode = security.ValidateSecurityID(previous, securityID, time.Now().Unix())
			}
		}
	} else {
		securityMode = s.validateSecurityIDOrLog(r, securityID)
	}

	s.renderContactForm(w, r, securityID, securityMode, "")
}

func (s *Server) ValidContactSecurityID(r *http.Request, securityID string) bool {
	return s.validateSecurityIDOrLog(r, securityID)
}

func (s *Server) SubmitSecurityContact(original *http.Request, message api.SecurityContactMessage) (string, error) {
	form := url.Values{
		"security_id": {message.SecurityID}, "name": {message.Name}, "email": {message.Email},
		"researcher_gpg": {message.ResearcherGPG}, "affected_component": {message.AffectedComponent},
		"affected_endpoint": {message.AffectedEndpoint}, "severity": {message.Severity}, "summary": {message.Summary},
		"steps_to_reproduce": {message.StepsToReproduce}, "impact": {message.Impact}, "suggested_fix": {message.SuggestedFix},
		"cve_requested": {strconv.FormatBool(message.CVERequested)}, "disclosure_days": {strconv.Itoa(message.DisclosureDays)},
		"credit_preference": {message.CreditPreference}, "credit_handle": {message.CreditHandle},
		"agreed_to_disclosure": {strconv.FormatBool(message.AgreedToDisclosure)},
	}
	req := httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form.Encode())).WithContext(original.Context())
	req.Header = original.Header.Clone()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.PostForm = form
	req.Form = form
	req.RemoteAddr = original.RemoteAddr
	recorder := httptest.NewRecorder()
	s.handleSecurityReportSubmit(recorder, req, message.SecurityID)
	if recorder.Code != http.StatusOK {
		return "", fmt.Errorf("security report handler returned HTTP %d", recorder.Code)
	}
	var response struct {
		Data struct {
			TrackingID string `json:"tracking_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		return "", fmt.Errorf("decode security report response: %w", err)
	}
	if response.Data.TrackingID == "" {
		return "", fmt.Errorf("security report handler returned no tracking id")
	}
	return response.Data.TrackingID, nil
}

// validateSecurityIDOrLog validates a supplied {security_id} per AI.md PART 11.
// An invalid/expired id falls back to normal contact mode silently, but is
// logged to security.log as security.security_id_invalid.
func (s *Server) validateSecurityIDOrLog(r *http.Request, securityID string) bool {
	if securityID == "" {
		return false
	}
	if security.ValidateSecurityID(s.config.Server.Security.InstallationSecret, securityID, time.Now().Unix()) {
		return true
	}
	// Per AI.md PART 11 "Secret Rotation": the previous installation_secret
	// stays valid for 7 days after rotation so in-flight {security_id} URLs
	// still validate.
	if prev := s.previousInstallationSecret(); prev != "" &&
		security.ValidateSecurityID(prev, securityID, time.Now().Unix()) {
		return true
	}
	if s.logManager != nil {
		s.logManager.Security().LogSecurityIDInvalid(getClientIPSimple(r), r.UserAgent(), securityID)
	}
	return false
}

// previousInstallationSecret returns the pre-rotation installation_secret when
// it is still inside its 7-day grace window (AI.md PART 11 "Secret Rotation"),
// or "" when the secret has never been rotated or the window has closed.
func (s *Server) previousInstallationSecret() string {
	sec := s.config.Server.Security
	if sec.InstallationSecretPrevious == "" || sec.InstallationSecretPreviousExpires == "" {
		return ""
	}
	expires, err := time.Parse(time.RFC3339, sec.InstallationSecretPreviousExpires)
	if err != nil || time.Now().UTC().After(expires) {
		return ""
	}
	return sec.InstallationSecretPrevious
}

// renderContactForm renders the contact page in standard or security mode.
func (s *Server) renderContactForm(w http.ResponseWriter, r *http.Request, securityID string, securityMode bool, contactError string) {
	s.renderContactFormValues(w, r, securityID, securityMode, contactError, nil)
}

func (s *Server) renderContactFormValues(w http.ResponseWriter, r *http.Request, securityID string, securityMode bool, contactError string, values url.Values) {
	if values == nil && !securityMode {
		values = make(url.Values)
		requestedType := strings.TrimSpace(r.URL.Query().Get("type"))
		if requestedType == "abuse" || requestedType == "dmca" || requestedType == "privacy" {
			values.Set("type", requestedType)
		}
	}
	captchaRequired := true
	captchaID, captchaQuestion := "", ""
	if isHEADOnlyRequest(r) {
		captchaID, captchaQuestion = s.PreviewContactChallenge(r)
	} else {
		captchaID, captchaQuestion = s.NewContactChallenge(r)
	}
	if captchaID == "" || captchaQuestion == "" {
		s.handleError(w, r, http.StatusServiceUnavailable,
			i18n.RequestString(r, "errors.server_error_title"),
			i18n.RequestString(r, "errors.server_error_message"))
		return
	}
	mode, siteKey, secretKey := s.configuredContactCaptcha()
	onionRequest := isOnionRequest(s.config, r)
	externalCaptcha := captchaRequired && !onionRequest && (mode == "recaptcha" || mode == "hcaptcha") && siteKey != "" && secretKey != ""
	// Use newPageData for TorAddress support per AI.md PART 32
	baseData := s.newPageData(w, r, "", "contact")
	baseData.Title = s.getI18nManager().T(baseData.Lang, "contact.page_title")
	if captchaRequired && !externalCaptcha && mode != "simple" && !onionRequest && contactError == "" {
		contactError = s.getI18nManager().T(baseData.Lang, "errors.server_error_message")
	}

	data := &ContactPageData{
		PageData:        *baseData,
		ContactFQDN:     extractHostFromURL(httputil.BuildURL(r, "")),
		ContactError:    contactError,
		CaptchaID:       captchaID,
		CaptchaQuestion: captchaQuestion,
		CaptchaRequired: captchaRequired,
		CaptchaExternal: externalCaptcha,
		CaptchaLocal:    captchaRequired && (mode == "simple" || onionRequest),
		CaptchaProvider: mode,
		CaptchaSiteKey:  siteKey,
		FormToken:       "",
		SecurityMode:    securityMode,
		SecurityID:      securityID,
		ReviewFields:    make(map[string]string),
	}
	if !isHEADOnlyRequest(r) {
		data.FormToken = s.ContactFormToken()
	}
	data.ContactType = values.Get("type")
	if data.ContactType != "abuse" && data.ContactType != "dmca" && data.ContactType != "privacy" {
		data.ContactType = ""
	}
	data.ContactChooser = !securityMode && data.ContactType == "" && !config.IsTruthy(r.URL.Query().Get("success"))
	for key, entries := range values {
		if len(entries) > 0 {
			data.ReviewFields[key] = entries[0]
		}
	}

	if securityMode {
		data.AppVersion = version.Version
		data.CommitHash = version.CommitID
		data.Timestamp = time.Now().UTC().Format(time.RFC3339)
		data.RequestUserAgent = r.UserAgent()
		data.DisclosureDays = 90
		data.ResearcherGPG = values.Get("researcher_gpg")
		data.AffectedComponent = values.Get("affected_component")
		data.AffectedEndpoint = values.Get("affected_endpoint")
		data.Severity = values.Get("severity")
		data.Summary = values.Get("summary")
		data.StepsToReproduce = values.Get("steps_to_reproduce")
		data.Impact = values.Get("impact")
		data.SuggestedFix = values.Get("suggested_fix")
		data.CVERequested = config.IsTruthy(values.Get("cve_requested"))
		data.CreditPreference = values.Get("credit_preference")
		data.CreditHandle = values.Get("credit_handle")
		data.AgreedToDisclosure = config.IsTruthy(values.Get("agreed_to_disclosure"))
	}

	// Check for success message
	if config.IsTruthy(r.URL.Query().Get("success")) {
		data.ContactSent = true
	}

	if err := s.renderer.RenderContext(r.Context(), w, "contact", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

func (s *Server) renderContactReview(w http.ResponseWriter, r *http.Request, securityID string, securityMode bool, values url.Values, flags, contactError string) {
	baseData := s.newPageData(w, r, "", "contact")
	baseData.Title = s.getI18nManager().T(baseData.Lang, "contact.page_title")
	fields := make(map[string]string, len(values))
	for key, entries := range values {
		if len(entries) > 0 && key != "csrf_token" && key != "form_token" && key != "captcha" && key != "captcha_id" && key != "captcha_answer" && key != "captcha_response" && key != "g-recaptcha-response" && key != "h-captcha-response" && key != "website" && key != "step" && key != "review_token" && key != "confirmed" {
			fields[key] = entries[0]
		}
	}
	settings := s.contactSpamSettings()
	minSeconds := settings.ReviewMinSeconds
	if minSeconds <= 0 {
		minSeconds = 2
	}
	reviewSubject := fields["subject"]
	if securityMode {
		reviewSubject = fields["summary"]
	}
	data := &ContactPageData{
		PageData: *baseData, ContactError: contactError, FormToken: s.ContactFormToken(),
		ReviewMode: true, ReviewType: fields["type"], ReviewEmail: fields["email"],
		ReviewSubject: reviewSubject, ReviewToken: s.ContactReviewToken(values, flags),
		ConfirmAfter: minSeconds, ReviewFields: fields, SecurityMode: securityMode, SecurityID: securityID,
	}
	if err := s.renderer.RenderContext(r.Context(), w, "contact", data); err != nil {
		s.handleInternalError(w, r, "contact review render", err)
	}
}

// handleContactSubmit processes a POST to /server/contact. When a valid
// security_id was submitted, the report is routed to the coordinated-
// disclosure pipeline per AI.md PART 11 "Submission Flow"; otherwise the
// standard contact-form path is preserved (out of scope for this pipeline).
func (s *Server) handleContactSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.config.Server.Pages.Contact.Enabled {
		http.NotFound(w, r)
		return
	}
	if s.ContactBanned(r) {
		s.RecordContactBlock("banned", r)
		w.Header().Set("Retry-After", "86400")
		localizedHTTPError(w, r, http.StatusTooManyRequests, "errors.rate_limited")
		return
	}
	if !s.ValidateContactOrigin(r) {
		s.RecordContactBlock("origin", r)
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			respondJSON(w, http.StatusBadRequest, api.APIResponse{OK: false, Error: "VALIDATION_FAILED", Message: i18n.RequestString(r, "errors.contact_origin_rejected")})
		} else {
			http.Error(w, i18n.RequestString(r, "errors.contact_origin_rejected"), http.StatusBadRequest)
		}
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxContactBodyBytes)
	if err := r.ParseForm(); err != nil {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			localizedHTTPError(w, r, http.StatusRequestEntityTooLarge, "errors.request_too_large")
			return
		}
		localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
		return
	}
	formBooleans, err := parseFormBooleans(r.PostForm,
		"confirmed", "good_faith_statement", "accuracy_statement", "cve_requested", "agreed_to_disclosure")
	if err != nil {
		localizedHTTPError(w, r, http.StatusUnprocessableEntity, "errors.invalid_format")
		return
	}

	securityID := strings.TrimSpace(r.PostFormValue("security_id"))
	securityMode := securityID != "" && s.validateSecurityIDOrLog(r, securityID)
	lang := s.newPageData(w, r, "", "contact").Lang
	if reason := s.ValidateContactShape(r, r.PostForm, securityMode, false); reason != "" {
		s.RecordContactBlock(reason, r)
		localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
		return
	}
	step := r.PostFormValue("step")
	if step == "edit" {
		s.renderContactFormValues(w, r, securityID, securityMode, "", r.PostForm)
		return
	}
	honeypot := s.ContactHoneypotFilled(r.PostForm)
	if step != "confirm" {
		if !s.ValidateContactFormToken(r.PostFormValue("form_token")) {
			s.RecordContactBlock(s.ContactTokenFailureReason(r.PostFormValue("form_token")), r)
			w.WriteHeader(http.StatusBadRequest)
			s.renderContactFormValues(w, r, securityID, securityMode, s.getI18nManager().T(lang, "errors.bad_request"), r.PostForm)
			return
		}
		if !s.verifyConfiguredContactCaptcha(r) {
			s.RecordContactBlock("captcha", r)
			s.markContactCaptchaRequired(w, r)
			s.renderContactFormValues(w, r, securityID, securityMode, s.getI18nManager().T(lang, "errors.bad_request"), r.PostForm)
			return
		}
	} else if !s.ValidateContactReviewToken(r.PostForm, r.PostFormValue("review_token"), formBooleans["confirmed"]) {
		s.RecordContactBlock("review", r)
		flags := ""
		if ContactReviewHoneypot(r.PostFormValue("review_token")) {
			flags = "d"
		}
		s.renderContactReview(w, r, securityID, securityMode, r.PostForm, flags, "Please read the details and confirm")
		return
	}
	if securityMode {
		r.PostForm.Set("type", "security")
		r.Form.Set("type", "security")
	}
	if !securityMode && !s.validContactReportFields(r, r.PostForm) {
		s.RecordContactBlock("content", r)
		s.renderContactFormValues(w, r, "", false, "Your message could not be sent", r.PostForm)
		return
	}
	if step != "confirm" {
		address, err := mail.ParseAddress(strings.TrimSpace(r.PostFormValue("email")))
		if err != nil {
			localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
			return
		}
		if reason, retryAfter := s.CheckContactSubmissionLimit(r, getClientIPSimple(r), address.Address); reason != "" {
			s.RecordContactBlock(reason, r)
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(retryAfter.Seconds()))))
			localizedHTTPError(w, r, http.StatusTooManyRequests, "errors.rate_limited")
			return
		}
		flags := ""
		if honeypot {
			flags = "d"
			s.RecordContactBlock("honeypot", r)
		}
		if honeypot {
			r.PostForm.Set("website", "")
		}
		s.renderContactReview(w, r, securityID, securityMode, r.PostForm, flags, "")
		return
	}
	if ContactReviewHoneypot(r.PostFormValue("review_token")) {
		s.clearContactCaptchaRequirement(w, r)
		s.respondContactSpamSuccess(w, r)
		return
	}
	if securityMode {
		address, err := mail.ParseAddress(strings.TrimSpace(r.PostFormValue("email")))
		if err != nil {
			localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
			return
		}
		if reason, retryAfter := s.AcceptContactSubmission(r, getClientIPSimple(r), address.Address, r.PostFormValue("name"), r.PostFormValue("summary"), r.PostFormValue("steps_to_reproduce"), true); reason != "" {
			s.RecordContactBlock(reason, r)
			if retryAfter > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(max(1, int(retryAfter.Seconds()))))
				localizedHTTPError(w, r, http.StatusTooManyRequests, "errors.rate_limited")
				return
			}
			if reason == "content" {
				s.renderContactFormValues(w, r, securityID, securityMode, "Your message could not be sent", r.PostForm)
				return
			}
			localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
			return
		}
		s.handleSecurityReportSubmit(w, r, securityID)
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	address, addressErr := mail.ParseAddress(strings.TrimSpace(r.PostFormValue("email")))
	subject := strings.TrimSpace(r.PostFormValue("subject"))
	message := strings.TrimSpace(r.PostFormValue("message"))
	for _, field := range []struct {
		name, value string
		max         int
	}{{"name", name, 100}, {"email", strings.TrimSpace(r.PostFormValue("email")), 254}, {"subject", subject, 200}, {"message", message, 5000}} {
		if utf8.RuneCountInString(field.value) <= field.max {
			continue
		}
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			respondJSON(w, http.StatusBadRequest, api.APIResponse{OK: false, Error: "VALIDATION_FAILED", Message: i18n.RequestString(r, "errors.contact_field_too_long"), Details: map[string]interface{}{"field": field.name, "rule": "max_length", "max_length": field.max}})
		} else {
			s.markContactCaptchaRequired(w, r)
			s.renderContactFormValues(w, r, "", false, s.getI18nManager().T(lang, "errors.bad_request"), r.PostForm)
		}
		return
	}
	if name == "" || addressErr != nil || address.Address != strings.TrimSpace(r.PostFormValue("email")) || subject == "" || message == "" || utf8.RuneCountInString(name) > 100 || utf8.RuneCountInString(address.Address) > 254 || utf8.RuneCountInString(subject) > 200 || utf8.RuneCountInString(message) > 5000 {
		s.markContactCaptchaRequired(w, r)
		s.renderContactFormValues(w, r, "", false, s.getI18nManager().T(lang, "errors.bad_request"), r.PostForm)
		return
	}
	if reason, retryAfter := s.AcceptContactSubmission(r, getClientIPSimple(r), address.Address, name, subject, message, false); reason != "" {
		s.RecordContactBlock(reason, r)
		if reason == "duplicate" {
			s.clearContactCaptchaRequirement(w, r)
			s.respondContactSpamSuccess(w, r)
			return
		}
		if retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(retryAfter.Seconds()))))
			localizedHTTPError(w, r, http.StatusTooManyRequests, "errors.rate_limited")
			return
		}
		if reason == "content" {
			if strings.Contains(r.Header.Get("Accept"), "application/json") {
				respondJSON(w, http.StatusBadRequest, api.APIResponse{OK: false, Error: "VALIDATION_FAILED", Message: i18n.RequestString(r, "errors.contact_send_failed"), Details: map[string]interface{}{"field": "contact", "rule": "invalid"}})
			} else {
				s.markContactCaptchaRequired(w, r)
				s.renderContactFormValues(w, r, "", false, "Your message could not be sent", r.PostForm)
			}
			return
		}
		localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
		return
	}
	if err := s.SubmitContact(r.Context(), api.ContactMessage{
		Name: name, Email: address.Address, Subject: subject, Message: message, Type: r.PostFormValue("type"),
		ReportedURL: r.PostFormValue("reported_url"), Reason: r.PostFormValue("reason"),
		CopyrightedWork:    r.PostFormValue("copyrighted_work"),
		GoodFaithStatement: formBooleans["good_faith_statement"],
		AccuracyStatement:  formBooleans["accuracy_statement"],
		Signature:          r.PostFormValue("signature"), RequestKind: r.PostFormValue("request_kind"),
		SourceIP: getClientIPSimple(r),
	}); err != nil {
		s.ForgetContactSubmission(r, getClientIPSimple(r), address.Address, name, subject, message, false)
		slog.Error("contact message delivery failed")
		s.markContactCaptchaRequired(w, r)
		s.renderContactFormValues(w, r, "", false, s.getI18nManager().T(lang, "errors.server_error_message"), r.PostForm)
		return
	}
	s.clearContactCaptchaRequirement(w, r)
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		respondJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "data": map[string]string{"status": "received"}})
		return
	}
	http.Redirect(w, r, "/server/contact?success=1", http.StatusSeeOther)
}

func (s *Server) validContactReportFields(r *http.Request, values url.Values) bool {
	typeName := values.Get("type")
	if typeName == "abuse" {
		switch values.Get("reason") {
		case "illegal_content", "terms_violation", "harassment", "malware_phishing", "other":
		default:
			return false
		}
	}
	if typeName == "dmca" {
		goodFaith, goodFaithErr := parseFormBoolean(values, "good_faith_statement")
		accuracy, accuracyErr := parseFormBoolean(values, "accuracy_statement")
		if goodFaithErr != nil || accuracyErr != nil || !goodFaith || !accuracy {
			return false
		}
	}
	if typeName == "abuse" || typeName == "dmca" {
		if !s.validReportedURL(r, values.Get("reported_url")) {
			return false
		}
	}
	settings := s.contactSpamSettings()
	fields := []string{values.Get("message")}
	if typeName != "security" {
		for _, field := range fields {
			if !s.contactLinksAllowed(r, field, settings.MaxLinks, settings.BlockedLinkDomains) {
				return false
			}
		}
	}
	return true
}

func (s *Server) ValidateContactReport(r *http.Request, values url.Values) bool {
	return s.validContactReportFields(r, values)
}

func (s *Server) validReportedURL(r *http.Request, raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	if u.Path == "" || u.Path == "/" || u.Path == "/server/contact" || strings.HasPrefix(u.Path, "/api/") || strings.HasPrefix(u.Path, "/server/admin") {
		return false
	}
	if !s.contactHostAllowed(r, u.Hostname(), nil) {
		return false
	}
	if s.router == nil {
		return false
	}
	ctx := chi.NewRouteContext()
	return s.router.Match(ctx, http.MethodGet, u.Path)
}

func (s *Server) contactLinksAllowed(r *http.Request, content string, maxLinks int, blockedDomains []string) bool {
	matches := contactLinkPattern.FindAllStringIndex(content, -1)
	count := 0
	for _, match := range matches {
		if match[0] > 0 && content[match[0]-1] == '@' {
			continue
		}
		candidate := strings.TrimRight(content[match[0]:match[1]], ".,;:!?)\"'")
		if candidate == "" {
			continue
		}
		count++
		raw := candidate
		if !strings.Contains(raw, "://") {
			raw = "https://" + strings.TrimPrefix(strings.TrimPrefix(raw, "www."), "www.")
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || !s.contactHostAllowed(r, u.Hostname(), blockedDomains) {
			return false
		}
	}
	return maxLinks <= 0 || count <= maxLinks
}

func (s *Server) contactHostAllowed(r *http.Request, host string, blockedDomains []string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	allowed := make(map[string]bool)
	if base, err := url.Parse(s.getBaseURL(r)); err == nil && base.Hostname() != "" {
		allowed[strings.ToLower(base.Hostname())] = true
	}
	for _, domain := range config.GetAllDomains() {
		allowed[domain] = true
	}
	requestHost := httputil.GetHostFromRequest(r)
	if parsedRequestHost, err := url.Parse("//" + requestHost); err == nil && parsedRequestHost.Hostname() != "" {
		requestHost = parsedRequestHost.Hostname()
	}
	requestHost = strings.ToLower(requestHost)
	allowed[strings.TrimSuffix(requestHost, ".")] = true
	if !allowed[host] {
		return false
	}
	for _, blocked := range blockedDomains {
		blocked = strings.Trim(strings.ToLower(strings.TrimSpace(blocked)), ".")
		if blocked != "" && (host == blocked || strings.HasSuffix(host, "."+blocked)) {
			return false
		}
	}
	return true
}

func (s *Server) respondContactSpamSuccess(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		respondJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "data": map[string]string{"status": "received"}})
		return
	}
	http.Redirect(w, r, "/server/contact?success=1", http.StatusSeeOther)
}

func (s *Server) contactCaptchaRequired(r *http.Request) bool {
	cookie, err := r.Cookie("contact_captcha_required")
	if err != nil {
		return false
	}
	parts := strings.SplitN(cookie.Value, ".", 2)
	if len(parts) != 2 {
		return false
	}
	timestamp, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || timestamp > time.Now().Unix() || time.Since(time.Unix(timestamp, 0)) > time.Hour {
		return false
	}
	mac := hmac.New(sha256.New, s.contactCaptchaSigningKey())
	_, _ = mac.Write([]byte(parts[0]))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(parts[1]), []byte(expected))
}

func (s *Server) markContactCaptchaRequired(w http.ResponseWriter, r *http.Request) {
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, s.contactCaptchaSigningKey())
	_, _ = mac.Write([]byte(timestamp))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	cookie := &http.Cookie{Name: "contact_captcha_required", Value: timestamp + "." + sig, Path: "/server/contact", MaxAge: 3600, HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode}
	http.SetCookie(w, cookie)
	r.AddCookie(cookie)
}

func (s *Server) clearContactCaptchaRequirement(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: "contact_captcha_required", Value: "", Path: "/server/contact", MaxAge: -1, HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
}

// SubmitContact sends the contact message through the configured queued mailer.
func (s *Server) SubmitContact(ctx context.Context, message api.ContactMessage) error {
	role := strings.ToLower(strings.TrimSpace(message.Type))
	if role == "" {
		role = "general"
	}
	if role == "dmca" {
		role = "abuse"
	}
	if role != "abuse" && role != "privacy" {
		role = "general"
	}
	recipient := ""
	switch role {
	case "abuse":
		recipient = s.config.Server.Contact.Abuse.Email
	case "privacy":
		recipient = s.config.Server.Contact.DPO.Email
	}
	if recipient == "" {
		recipient = s.config.Server.Contact.General.Email
	}
	if recipient == "" {
		recipient = s.config.Server.Contact.Admin.Email
	}
	mailer := s.currentMailer()
	mailEnabled := recipient != "" && mailer != nil && mailer.CanSend()
	webhookRole := role
	if role == "privacy" && s.notifyManager != nil && !s.notifyManager.HasWebhook(webhookRole) {
		webhookRole = "general"
	}
	webhookEnabled := s.notifyManager != nil && s.notifyManager.HasWebhook(webhookRole)
	if !mailEnabled && !webhookEnabled {
		return fmt.Errorf("contact delivery is not configured")
	}
	if mailEnabled {
		appName := strings.TrimSpace(s.config.Branding.Title)
		if appName == "" {
			appName = "Scourli"
		}
		mailMessage := email.NewMessage([]string{recipient}, "["+appName+" contact] "+message.Subject,
			contactMessageBody(message))
		mailMessage.Headers["Reply-To"] = message.Email
		if err := mailer.Send(mailMessage); err != nil {
			return err
		}
	}
	if webhookEnabled {
		if err := s.notifyManager.Dispatch(ctx, notify.Event{Role: webhookRole, Name: "contact.received", Subject: message.Subject, Body: contactMessageBody(message), Severity: "info", SourceIP: message.SourceIP}); err != nil {
			return err
		}
	}
	return nil
}

func contactMessageBody(message api.ContactMessage) string {
	var body strings.Builder
	fmt.Fprintf(&body, "Type: %s\n", message.Type)
	fmt.Fprintf(&body, "Name: %s\nEmail: %s\n", message.Name, message.Email)
	if message.ReportedURL != "" {
		fmt.Fprintf(&body, "Reported URL: %s\n", message.ReportedURL)
	}
	if message.Reason != "" {
		fmt.Fprintf(&body, "Reason: %s\n", message.Reason)
	}
	if message.CopyrightedWork != "" {
		fmt.Fprintf(&body, "Copyrighted work: %s\n", message.CopyrightedWork)
	}
	if message.GoodFaithStatement {
		fmt.Fprintf(&body, "Good faith statement: %t\n", message.GoodFaithStatement)
	}
	if message.AccuracyStatement {
		fmt.Fprintf(&body, "Accuracy statement: %t\n", message.AccuracyStatement)
	}
	if message.Signature != "" {
		fmt.Fprintf(&body, "Signature: %s\n", message.Signature)
	}
	if message.RequestKind != "" {
		fmt.Fprintf(&body, "Privacy request: %s\n", message.RequestKind)
	}
	body.WriteString("\n")
	body.WriteString(message.Message)
	return body.String()
}

func (s *Server) dispatchNotification(event notify.Event) {
	if s.notifyManager == nil || !s.notifyManager.HasWebhook(event.Role) {
		return
	}
	if err := s.notifyManager.Dispatch(context.Background(), event); err != nil {
		slog.Error("notification dispatch failed", "event", "notify.webhook_failed", "role", event.Role)
	}
}

func (s *Server) dispatchExactNotification(event notify.Event) {
	if s.notifyManager == nil || !notify.HasExactWebhook(s.config.Server.Contact, event.Role) {
		return
	}
	if err := s.notifyManager.DispatchExact(context.Background(), event); err != nil {
		slog.Error("notification dispatch failed", "event", "notify.webhook_failed", "role", event.Role)
	}
}

// handleSecurityReportSubmit implements AI.md PART 11's 7-step coordinated-
// disclosure Submission Flow.
func (s *Server) handleSecurityReportSubmit(w http.ResponseWriter, r *http.Request, securityID string) {
	if s.securityReportsRecoveryFailed.Load() {
		http.Error(w, i18n.RequestString(r, "errors.server_error"), http.StatusServiceUnavailable)
		return
	}
	accepted := false
	defer func() {
		if !accepted {
			s.ForgetContactSubmission(r, getClientIPSimple(r), r.PostFormValue("email"), r.PostFormValue("name"), r.PostFormValue("summary"), r.PostFormValue("steps_to_reproduce"), true)
		}
	}()
	lang := s.newPageData(w, r, "", "contact").Lang
	if strings.TrimSpace(r.PostFormValue("website")) != "" {
		s.clearContactCaptchaRequirement(w, r)
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			respondJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "data": map[string]string{"status": "received"}})
		} else {
			http.Redirect(w, r, "/server/contact?success=1", http.StatusSeeOther)
		}
		return
	}
	formBooleans, err := parseFormBooleans(r.PostForm,
		"cve_requested", "agreed_to_disclosure")
	if err != nil {
		localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
		return
	}

	affectedComponent := strings.TrimSpace(r.PostFormValue("affected_component"))
	affectedEndpoint := strings.TrimSpace(r.PostFormValue("affected_endpoint"))
	severity := strings.TrimSpace(r.PostFormValue("severity"))
	summary := strings.TrimSpace(r.PostFormValue("summary"))
	stepsToReproduce := strings.TrimSpace(r.PostFormValue("steps_to_reproduce"))
	impact := strings.TrimSpace(r.PostFormValue("impact"))
	suggestedFix := strings.TrimSpace(r.PostFormValue("suggested_fix"))
	researcherGPG := strings.TrimSpace(r.PostFormValue("researcher_gpg"))
	researcherEmail := strings.TrimSpace(r.PostFormValue("email"))
	researcherName := strings.TrimSpace(r.PostFormValue("name"))
	creditPreference := strings.TrimSpace(r.PostFormValue("credit_preference"))
	creditName := ""
	creditHandle := strings.TrimSpace(r.PostFormValue("credit_handle"))
	switch creditPreference {
	case "handle":
		if creditHandle == "" || utf8.RuneCountInString(creditHandle) > 100 {
			s.markContactCaptchaRequired(w, r)
			s.renderContactFormValues(w, r, securityID, true, s.getI18nManager().T(lang, "contact.security_required_fields"), r.PostForm)
			return
		}
	case "real_name":
		creditName = researcherName
	}
	cveRequested := formBooleans["cve_requested"]
	agreedToDisclosure := formBooleans["agreed_to_disclosure"]

	disclosureDays := 90
	if v := strings.TrimSpace(r.PostFormValue("disclosure_days")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			disclosureDays = n
		}
	}

	gpgLimit := 16384
	if strings.HasPrefix(strings.ToLower(researcherGPG), "https://") {
		gpgLimit = 2048
	}
	for _, field := range []struct {
		name, value string
		max         int
	}{{"researcher_gpg", researcherGPG, gpgLimit}, {"affected_component", affectedComponent, 255}, {"affected_endpoint", affectedEndpoint, 2048}, {"summary", summary, 200}, {"steps_to_reproduce", stepsToReproduce, 10000}, {"impact", impact, 5000}, {"suggested_fix", suggestedFix, 5000}} {
		if utf8.RuneCountInString(field.value) <= field.max {
			continue
		}
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			respondJSON(w, http.StatusBadRequest, api.APIResponse{OK: false, Error: "VALIDATION_FAILED", Message: i18n.RequestString(r, "errors.contact_field_too_long"), Details: map[string]interface{}{"field": field.name, "rule": "max_length", "max_length": field.max}})
		} else {
			s.markContactCaptchaRequired(w, r)
			s.renderContactFormValues(w, r, securityID, true, s.getI18nManager().T(lang, "errors.bad_request"), r.PostForm)
		}
		return
	}
	parsedEmail, emailErr := mail.ParseAddress(researcherEmail)
	if researcherName == "" || utf8.RuneCountInString(researcherName) > 100 || emailErr != nil || parsedEmail.Address != researcherEmail || utf8.RuneCountInString(researcherEmail) > 254 || summary == "" || severity == "" || affectedComponent == "" || stepsToReproduce == "" || impact == "" || !agreedToDisclosure {
		s.markContactCaptchaRequired(w, r)
		s.renderContactFormValues(w, r, securityID, true, s.getI18nManager().T(lang, "contact.security_required_fields"), r.PostForm)
		return
	}
	reportLock, err := security.LockReportMutation(config.GetConfigDir())
	if err != nil {
		s.handleInternalError(w, r, "lock security report mutation", err)
		return
	}
	defer func() {
		if err := reportLock.Unlock(); err != nil {
			slog.Error("unlock security report mutation", "error", err)
		}
	}()

	// Step 2: allocate the tracking id.
	trackingID, err := security.GenerateTrackingID()
	if err != nil {
		s.handleInternalError(w, r, "generate tracking id", err)
		return
	}

	rawToken, tokenHash, err := security.GenerateReportToken()
	if err != nil {
		s.handleInternalError(w, r, "generate report token", err)
		return
	}

	plaintextBody := composeSecurityReportBody(s.notificationLang(), trackingID, affectedComponent,
		affectedEndpoint, severity, summary, stepsToReproduce, impact, suggestedFix,
		"", "", creditPreference, creditName, disclosureDays, cveRequested,
		researcherName, config.Version, config.CommitID, time.Now().UTC().Format(time.RFC3339), r.UserAgent())

	// Step 3: encrypt the report body at rest — PGP if a project keypair
	// exists, otherwise AES-256-GCM with server.security.encryption_key.
	// Plaintext is never persisted to disk.
	encryptedBody, encryptionMethod, err := s.encryptSecurityReportBody(plaintextBody)
	if err != nil {
		s.handleInternalError(w, r, "encrypt security report", err)
		return
	}
	contactPayload, err := json.Marshal(struct {
		Email         string `json:"email"`
		ResearcherGPG string `json:"researcher_gpg,omitempty"`
	}{Email: researcherEmail, ResearcherGPG: researcherGPG})
	if err != nil {
		s.handleInternalError(w, r, "encode security report contact", err)
		return
	}
	contactEncrypted, err := security.EncryptAESGCM(s.config.Server.Security.EncryptionKey, contactPayload)
	if err != nil {
		s.handleInternalError(w, r, "encrypt security report contact", err)
		return
	}
	idWindow, valid := security.SecurityIDWindow(s.config.Server.Security.InstallationSecret, securityID, time.Now().Unix())
	if !valid {
		s.handleInternalError(w, r, "validate security report id window", errors.New("security id is no longer valid"))
		return
	}
	creditPref := map[string]string{"real_name": "name", "handle": "handle", "anonymous": "anon", "no": "no"}[creditPreference]
	if creditPref == "" {
		s.handleInternalError(w, r, "map security report credit preference", errors.New("invalid credit preference"))
		return
	}
	if creditPreference == "handle" {
		creditName = creditHandle
	}
	researcherLanguage := s.securityResearcherLanguage(r)
	disclosureDate := time.Now().UTC().AddDate(0, 0, disclosureDays)

	report := security.Report{
		TrackingID:         trackingID,
		IDWindow:           idWindow,
		Severity:           severity,
		Component:          affectedComponent,
		BodyEnc:            encryptedBody,
		BodyAlg:            encryptionMethod,
		ContactEnc:         []byte(contactEncrypted),
		ResearcherLanguage: researcherLanguage,
		CreditPref:         creditPref,
		CreditName:         creditName,
		DisclosureDate:     &disclosureDate,
		CVERequested:       cveRequested,
		TokenHash:          tokenHash,
		Summary:            summary,
	}

	if s.dbManager != nil {
		if err := security.InsertReport(r.Context(), s.dbManager.ServerDB(), report); err != nil {
			s.handleInternalError(w, r, "insert security report", err)
			return
		}
	}
	accepted = true

	// Step 4: maintainer notification (security role, falls back to admin).
	s.sendSecurityMaintainerNotification(report, plaintextBody, researcherGPG, getClientIPSimple(r))

	// Step 5: researcher acknowledgment, only if the researcher gave contact info.
	if researcherEmail != "" {
		s.sendSecurityResearcherAck(r, researcherEmail, researcherGPG, trackingID, rawToken, report.ResearcherLanguage)
	}

	// Step 7: log acceptance — tracking id + safe metadata only, never PII/content.
	if s.logManager != nil {
		s.logManager.Security().LogReportReceived(getClientIPSimple(r), trackingID, severity, affectedComponent)
	}

	// Step 6: respond to the form POST.
	s.clearContactCaptchaRequirement(w, r)
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		respondJSON(w, http.StatusOK, map[string]interface{}{
			"ok":   true,
			"data": map[string]string{"tracking_id": trackingID},
		})
		return
	}

	baseData := s.newPageData(w, r, "", "contact")
	baseData.Title = s.getI18nManager().T(baseData.Lang, "contact.page_title")
	data := &ContactPageData{
		PageData:     *baseData,
		ContactSent:  true,
		SecurityMode: true,
		TrackingID:   trackingID,
	}
	if err := s.renderer.RenderContext(r.Context(), w, "contact", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

// composeSecurityReportBody assembles the plaintext security report content
// that gets encrypted at rest per AI.md PART 11 step 3. Never persisted or
// logged in plaintext form. Per AI.md PART 30 "Email Template Translation",
// every label resolves from an email.security_report.* i18n key via i18n.T
// before rendering — no hardcoded English strings.
func composeSecurityReportBody(lang, trackingID, affectedComponent, affectedEndpoint, severity, summary,
	stepsToReproduce, impact, suggestedFix, researcherEmail, researcherGPG,
	creditPreference, creditName string, disclosureDays int, cveRequested bool, researcherNames ...string,
) string {
	t := func(key string) string { return i18n.T(lang, key) }
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", t("email.security_report.label_tracking_id"), trackingID)
	if len(researcherNames) > 0 && researcherNames[0] != "" {
		fmt.Fprintf(&b, "Name: %s\n", researcherNames[0])
	}
	if len(researcherNames) > 4 {
		fmt.Fprintf(&b, "app_version: %s\ncommit_hash: %s\ntimestamp: %s\nrequest_user_agent: %s\n",
			researcherNames[1], researcherNames[2], researcherNames[3], researcherNames[4])
	}
	fmt.Fprintf(&b, "%s %s\n", t("email.security_report.label_component"), affectedComponent)
	fmt.Fprintf(&b, "%s %s\n", t("email.security_report.label_endpoint"), affectedEndpoint)
	fmt.Fprintf(&b, "%s %s\n", t("email.security_report.label_severity"), severity)
	fmt.Fprintf(&b, "%s %s\n\n", t("email.security_report.label_summary"), summary)
	fmt.Fprintf(&b, "%s\n%s\n\n", t("email.security_report.label_steps"), stepsToReproduce)
	fmt.Fprintf(&b, "%s\n%s\n\n", t("email.security_report.label_impact"), impact)
	if suggestedFix != "" {
		fmt.Fprintf(&b, "%s\n%s\n\n", t("email.security_report.label_fix"), suggestedFix)
	}
	fmt.Fprintf(&b, "%s %t\n", t("email.security_report.label_cve"), cveRequested)
	fmt.Fprintf(&b, "%s %s\n", t("email.security_report.label_disclosure"),
		i18n.Tf(lang, "email.security_report.days", "count", disclosureDays))
	fmt.Fprintf(&b, "%s %s\n", t("email.security_report.label_credit"), creditPreference)
	if creditName != "" {
		fmt.Fprintf(&b, "%s %s\n", t("email.security_report.label_credit_name"), creditName)
	}
	if researcherEmail != "" {
		fmt.Fprintf(&b, "%s %s\n", t("email.security_report.label_email"), researcherEmail)
	}
	if researcherGPG != "" {
		fmt.Fprintf(&b, "%s %s\n", t("email.security_report.label_gpg"), researcherGPG)
	}
	return b.String()
}

// encryptSecurityReportBody selects the encryption method per AI.md PART 11
// step 3: PGP to the project's own public key if a keypair exists, otherwise
// AES-256-GCM with server.security.encryption_key.
func (s *Server) encryptSecurityReportBody(plaintext string) ([]byte, string, error) {
	if pubKey, err := security.LoadPublicKey(config.GetConfigDir()); err == nil && pubKey != "" {
		armored, err := security.EncryptMessageToArmoredKey(pubKey, []byte(plaintext))
		if err == nil {
			return []byte(armored), security.EncryptionMethodPGP, nil
		}
	}
	encoded, err := security.EncryptAESGCM(s.config.Server.Security.EncryptionKey, []byte(plaintext))
	if err != nil {
		return nil, "", err
	}
	return []byte(encoded), security.EncryptionMethodAESGCM, nil
}

// notificationLang returns the language for server notification emails:
// the server i18n default when a manager is configured, else "en".
// Per AI.md PART 30 "Email Template Translation".
func (s *Server) notificationLang() string {
	if s.i18nManager != nil {
		if dl := s.i18nManager.DefaultLanguage(); dl != "" {
			return dl
		}
	}
	return "en"
}

// sendSecurityMaintainerNotification sends the maintainer CC notification
// per AI.md PART 11 step 4, to the security contact role (falls back to
// admin per AI.md PART 12 fallback chain). Best-effort: a delivery failure
// does not fail the submission since the report is already persisted.
func (s *Server) sendSecurityMaintainerNotification(report security.Report, plaintextBody, researcherGPG, sourceIP string) {
	recipient := s.config.Server.Contact.Security.Email
	if recipient == "" {
		recipient = s.config.Server.Contact.Admin.Email
	}
	var pgpBody string
	if researcherGPG != "" {
		if encrypted, err := security.EncryptMessageToArmoredKey(researcherGPG, []byte(plaintextBody)); err == nil {
			pgpBody = encrypted
		}
	}
	if pgpBody == "" {
		if pubKey, err := security.LoadPublicKey(config.GetConfigDir()); err == nil && pubKey != "" {
			if encrypted, err := security.EncryptMessageToArmoredKey(pubKey, []byte(plaintextBody)); err == nil {
				pgpBody = encrypted
			}
		}
	}
	if mailer := s.currentMailer(); recipient != "" && mailer != nil && mailer.IsEnabled() {
		subject := fmt.Sprintf("[security] %s (%s)", report.Summary, report.TrackingID)
		body := pgpBody
		if body == "" {
			body = string(report.BodyEnc)
			body = "WARNING: This report is encrypted with the server's AES-256-GCM key because no PGP key is configured. Configure and securely share the key before attempting to decrypt it.\n\n" + body
		}
		msg := email.NewMessage([]string{recipient}, subject, body)
		if err := mailer.Send(msg); err != nil {
			slog.Warn("failed to send security maintainer notification", "tracking_id", report.TrackingID)
		}
	}
	if pgpBody != "" {
		s.dispatchExactNotification(notify.Event{Role: "security", Name: "security.report_received", Subject: "Security report received", Body: pgpBody, Severity: report.Severity, TrackingID: report.TrackingID, SourceIP: sourceIP})
	}
	s.dispatchNotification(notify.Event{Role: "admin", Name: "security.report_received", Subject: "Security report received", Body: "A security report was received. Tracking ID: " + report.TrackingID + ". Severity: " + report.Severity + ".", Severity: report.Severity, TrackingID: report.TrackingID, SourceIP: sourceIP})
}

// sendSecurityResearcherAck sends the researcher acknowledgment email per
// AI.md PART 11 step 5, containing the tracking id and one-shot status link.
// Best-effort: a delivery failure does not fail the submission.
func (s *Server) securityResearcherLanguage(r *http.Request) string {
	manager := s.getI18nManager()
	if cookie, err := r.Cookie("lang"); err == nil {
		language := strings.ToLower(strings.TrimSpace(cookie.Value))
		if separator := strings.IndexAny(language, "-_"); separator >= 0 {
			language = language[:separator]
		}
		if manager.IsSupported(language) {
			return language
		}
	}
	request := r.Clone(r.Context())
	requestURL := *r.URL
	query := requestURL.Query()
	query.Del("lang")
	requestURL.RawQuery = query.Encode()
	request.URL = &requestURL
	language := manager.DetectLanguage(request)
	if manager.IsSupported(language) {
		return language
	}
	if s.config != nil {
		configured := strings.ToLower(strings.TrimSpace(s.config.Server.I18n.DefaultLanguage))
		if manager.IsSupported(configured) {
			return configured
		}
	}
	return "en"
}

func (s *Server) sendSecurityResearcherAck(r *http.Request, researcherEmail, researcherGPGArmor, trackingID, rawToken, language string) {
	mailer := s.currentMailer()
	if mailer == nil || !mailer.IsEnabled() {
		return
	}

	statusURL := httputil.BuildURL(r, "/server/security/report/"+url.PathEscape(trackingID))
	if statusURL == "" {
		slog.Debug("security report acknowledgment skipped because the request origin did not resolve")
		return
	}
	statusURL += "?" + url.Values{"token": []string{rawToken}}.Encode()
	lang := s.getI18nManager().ResolveSupportedLanguage(language)
	appName := strings.TrimSpace(s.config.Branding.Title)
	if appName == "" {
		appName = strings.TrimSpace(s.config.Server.Title)
	}
	if appName == "" {
		appName = "Scourli"
	}
	vars := map[string]string{
		"app_name":    appName,
		"tracking_id": trackingID,
		"status_url":  statusURL,
	}
	subject, body, err := email.NewEmailTemplate().RenderLocalized(email.TemplateSecurityReportAck, lang, vars)
	if err != nil {
		return
	}

	if researcherGPGArmor != "" {
		if armored, err := security.EncryptMessageToArmoredKey(researcherGPGArmor, []byte(body)); err == nil {
			body = armored
		}
	}

	msg := email.NewMessage([]string{researcherEmail}, subject, body)
	if err := mailer.SendNow(msg); err != nil {
		slog.Warn("failed to send security report acknowledgment", "tracking_id", trackingID)
	}
}

// handleHelp renders the help page
func (s *Server) handleHelp(w http.ResponseWriter, r *http.Request) {
	data := s.newPageData(w, r, "", "help")
	data.Title = s.getI18nManager().T(data.Lang, "help.page_title")
	helpContent, customHelpContent := config.ResolveHelpContent(s.config.Server.Pages.Help.Content, data.Lang)
	data.Data = map[string]interface{}{
		"helpPages":         s.helpPages(r),
		"bangs":             s.bangManager.GetAll(),
		"helpContent":       helpContent,
		"customHelpContent": customHelpContent,
	}

	if err := s.renderer.RenderContext(r.Context(), w, "help", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

type MCPHelpPageData struct {
	PageData
	MCPURL                         string
	MCPAliases                     []string
	MCPProtocolVersion             string
	MCPProtocolVersions            []string
	MCPTools                       []api.MCPHelpTool
	MCPAuthenticatedToolsAvailable bool
	MCPProjectMarkdown             string
}

func (s *Server) handleMCPHelp(w http.ResponseWriter, r *http.Request) {
	if s.apiHandler == nil {
		http.NotFound(w, r)
		return
	}
	info := s.apiHandler.MCPHelpInfo(r)
	if !info.Enabled {
		http.NotFound(w, r)
		return
	}
	baseData := s.newPageData(w, r, "", "help_mcp")
	baseData.Title = s.getI18nManager().T(baseData.Lang, "mcp_help.title")
	data := &MCPHelpPageData{
		PageData:                       *baseData,
		MCPURL:                         info.URL,
		MCPAliases:                     info.Aliases,
		MCPProtocolVersion:             info.ProtocolVersion,
		MCPProtocolVersions:            info.ProtocolVersions,
		MCPTools:                       info.Tools,
		MCPAuthenticatedToolsAvailable: info.AuthenticatedToolsAvailable,
		MCPProjectMarkdown:             info.ProjectMarkdown,
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := s.renderer.RenderContext(r.Context(), w, "help_mcp", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

// handleTerms renders the terms of service page
func (s *Server) handleTerms(w http.ResponseWriter, r *http.Request) {
	data := s.newPageData(w, r, "", "terms")
	data.Title = s.getI18nManager().T(data.Lang, "footer.terms")

	if err := s.renderer.RenderContext(r.Context(), w, "terms", data); err != nil {
		s.handleInternalError(w, r, "template render", err)
	}
}

// handleHealthz handles the health check endpoint with content negotiation
// Per AI.md spec: supports HTML, JSON, and plain text responses
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	health := s.buildHealthInfo()

	// Determine response format based on content negotiation
	format := s.detectResponseFormat(r)

	switch format {
	case "application/json":
		s.respondHealthJSON(w, health)
	case "text/plain":
		s.respondHealthTextRequest(w, r, health, s.getI18nManager().DetectLanguage(r))
	default:
		s.respondHealthHTML(w, r, health)
	}
}

// handleReadyz handles Kubernetes readiness probe
// Per AI.md PART 11/13: /readyz endpoint for readiness
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	health := s.buildHealthInfo()

	// Return 503 if not ready (unhealthy or maintenance)
	if health.Status == "unhealthy" || health.Status == "maintenance" || health.Status == "shutting_down" {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusServiceUnavailable)
		writeResponseText(w, fmt.Sprintf("NOT READY: %s\n", health.Status))
		return
	}

	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	writeResponseText(w, "READY\n")
}

// handleLivez handles Kubernetes liveness probe
// Per AI.md PART 11/13: /livez endpoint for liveness
func (s *Server) handleLivez(w http.ResponseWriter, r *http.Request) {
	// Liveness probe is simpler - just check if server can respond
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	writeResponseText(w, "ALIVE\n")
}

// buildHealthInfo constructs the HealthResponse per AI.md PART 13.
// Field order matches canonical spec: project, status, version, build, runtime,
// features, checks, stats.
func (s *Server) buildHealthInfo() *HealthResponse {
	s.healthResponseSnapshotMu.RLock()
	snapshot := s.healthResponseSnapshot
	s.healthResponseSnapshotMu.RUnlock()
	if snapshot == nil {
		return s.buildHealthInfoSnapshot()
	}
	return s.cloneHealthResponse(snapshot)
}

func (s *Server) buildHealthInfoSnapshot() *HealthResponse {
	// Per AI.md PART 13: Build Tor feature status
	torStarting := s.torService != nil && s.torService.IsStarting()
	torRunning, torHostname := false, ""
	if s.torService != nil && !torStarting {
		torRunning = s.torService.IsRunning()
		if torRunning {
			torHostname = s.torService.GetOnionAddress()
		}
	}
	torState := health.TorState(s.config.Server.Tor.Enabled, torStarting, torRunning,
		health.PublishedHostname(s.config.Server.Tor.Expose, torHostname))
	torInfo := TorInfo{Enabled: torState.Enabled, Running: torState.Running, State: torState.State, Status: torState.Status, Hostname: torState.Hostname}
	i2pInfo := buildI2PInfo(s.i2pManager, s.config.Server.I2P.Expose)

	status := "healthy"
	if s.shuttingDown.Load() {
		status = "shutting_down"
	}

	// Check maintenance mode
	if s.config.Server.MaintenanceMode && status != "shutting_down" {
		status = "maintenance"
	}

	// Per AI.md PART 13: checks use "ok" or "error" only (no "disabled")
	checks := ChecksInfo{Database: "error", Cache: "error", Disk: "error", Scheduler: "error"}
	healthRegistry := s.currentHealthRegistry()
	if healthRegistry != nil {
		for _, check := range healthRegistry.CoreChecks() {
			switch check.Key {
			case "database":
				checks.Database = check.Status
			case "cache":
				checks.Cache = check.Status
			case "disk":
				checks.Disk = check.Status
			case "scheduler":
				checks.Scheduler = check.Status
			}
		}
	}
	databaseFallback := s.dbManager != nil && s.dbManager.ServerDB() != nil && s.dbManager.ServerDB().IsDegraded()
	if databaseFallback {
		checks.Database = "degraded"
	}

	// Tor check (only when Tor is configured)
	if torInfo.Enabled {
		if torInfo.Status == "healthy" || torInfo.Status == "starting" {
			checks.Tor = "ok"
		} else {
			checks.Tor = "degraded"
			if status == "healthy" {
				status = "degraded"
			}
		}
	}

	// I2P check (only when I2P is enabled — opt-in per AI.md PART 31.2)
	if i2pInfo.Enabled {
		if i2pInfo.Status == "healthy" || i2pInfo.Status == "starting" {
			checks.I2P = "ok"
		} else {
			checks.I2P = "degraded"
			if status == "healthy" {
				status = "degraded"
			}
		}
	}
	var dynamicCriticalFailure, dynamicDegraded bool
	if healthRegistry != nil {
		checks.Extra = healthRegistry.Checks()
		dynamicCriticalFailure, dynamicDegraded = aggregateDynamicHealth(checks.Extra)
	}

	// Resolve status once, following the canonical precedence from PART 13.
	maintenance := s.config.Server.MaintenanceMode || s.schemaMigrationFailed.Load()
	unhealthy := checks.Database == "error" || checks.Disk == "error" || checks.Scheduler == "error" || dynamicCriticalFailure
	degraded := databaseFallback || s.config.ConfigurationMigrationDegraded() || len(s.config.DegradedReasons()) > 0 || checks.Cache == "error" || checks.Tor == "degraded" || checks.I2P == "degraded" || dynamicDegraded
	status = resolveOverallHealthStatus(s.shuttingDown.Load(), maintenance, unhealthy, degraded, s.config.PendingRestart())
	databaseType, databaseLocality := serverDatabaseIdentity(s.dbManager)

	health := &HealthResponse{
		// 1. Project identification from cfg.Branding per AI.md PART 13
		Project: ProjectInfo{
			Name:        s.config.Branding.Title,
			Tagline:     s.config.Branding.Tagline,
			Description: s.config.Branding.Description,
		},
		// 2. Overall status
		Status:          status,
		DegradedReasons: s.config.DegradedReasons(),
		// 3. Version & build info
		Version:   getVersion(),
		GoVersion: runtime.Version(),
		Build: BuildInfo{
			Commit: config.CommitID,
			Date:   version.HealthBuildDate(),
		},
		// 4. Runtime info
		Uptime:     formatDuration(healthSnapshotUptime(s.startTime, healthRegistry)),
		Mode:       mode.GetAppModeString(),
		DBType:     databaseType,
		DBLocality: databaseLocality,
		Timestamp:  healthSnapshotTimestamp(healthRegistry),
		// 5. Features - PUBLIC only (PARTS 19, 31)
		Features: FeaturesInfo{
			Tor: torInfo,
			// I2P status from the eepsite manager per AI.md PART 13 /
			// PART 31.2 — opt-in, so disabled is the default state.
			I2P:      i2pInfo,
			GeoIP:    "active",
			Cache:    CacheFeatureInfo{Fallback: healthRegistryCounter(healthRegistry, "cache_fallback") > 0},
			Database: DatabaseFeatureInfo{Fallback: databaseFallback},
		},
		// 7. Checks
		Checks: checks,
		// 8. Stats per AI.md PART 13: requests_total, requests_24h, active_connections
		Stats: StatsInfo{
			RequestsTotal: healthRegistryCounter(healthRegistry, "requests_total"),
			Requests24h:   healthRegistryCounter(healthRegistry, "requests_24h"),
			ActiveConns:   s.getActiveConnections(),
			Extra:         healthRegistryStats(healthRegistry),
		},
	}

	if s.config.PendingRestart() {
		health.PendingRestart = true
		health.RestartReason = s.config.RestartSettings()
	}
	if health.Status == "maintenance" {
		if s.reportedMaintenanceSince.Load() == 0 {
			s.reportedMaintenanceSince.CompareAndSwap(0, time.Now().UTC().UnixNano())
		}
		health.Maintenance = s.maintenanceHealthInfo()
	} else {
		s.reportedMaintenanceSince.Store(0)
	}

	return health
}

func resolveOverallHealthStatus(shuttingDown, maintenance, unhealthy, degraded, restartRequired bool) string {
	switch {
	case shuttingDown:
		return "shutting_down"
	case maintenance:
		return "maintenance"
	case unhealthy:
		return "unhealthy"
	case degraded:
		return "degraded"
	case restartRequired:
		return "restart_required"
	default:
		return "healthy"
	}
}

func serverDatabaseIdentity(manager *database.DatabaseManager) (string, string) {
	if manager == nil || manager.ServerDB() == nil {
		return "unknown", "unknown"
	}
	databaseHandle := manager.ServerDB()
	databaseType := healthDatabaseType(databaseHandle.Driver())
	if databaseHandle.IsRemote() {
		return databaseType, "remote"
	}
	return databaseType, "local"
}

func healthDatabaseType(driver string) string {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "sqlite", "sqlite2", "sqlite3":
		return "sqlite"
	case "libsql", "turso":
		return "libsql"
	case "pgx", "postgres", "pgsql", "postgresql":
		return "postgres"
	case "mysql", "mariadb":
		return "mysql"
	case "sqlserver", "mssql":
		return "mssql"
	default:
		return "unknown"
	}
}

func (s *Server) refreshHealthResponseSnapshot() {
	s.healthRefreshMu.Lock()
	defer s.healthRefreshMu.Unlock()
	s.storeHealthResponseSnapshot()
}

func (s *Server) storeHealthResponseSnapshot() {
	snapshot := s.buildHealthInfoSnapshot()
	encodedSnapshot := *snapshot
	encodedSnapshot.Stats.ActiveConns = 0
	snapshotJSON, _ := jsonMarshal(&encodedSnapshot)
	s.healthResponseSnapshotMu.Lock()
	s.healthResponseSnapshot = snapshot
	s.healthResponseSnapshotJSON = snapshotJSON
	s.healthResponseSnapshotMu.Unlock()
}

func (s *Server) cloneHealthResponse(source *HealthResponse) *HealthResponse {
	if source == nil {
		return nil
	}
	clone := *source
	clone.RestartReason = append([]string(nil), source.RestartReason...)
	clone.DegradedReasons = append([]string(nil), source.DegradedReasons...)
	clone.Checks.Extra = append([]health.Check(nil), source.Checks.Extra...)
	clone.Stats.Extra = append([]health.Stat(nil), source.Stats.Extra...)
	clone.Stats.ActiveConns = s.getActiveConnections()
	if source.Maintenance != nil {
		maintenance := *source.Maintenance
		if source.Maintenance.SelfHealing.LastAttempt != nil {
			last := *source.Maintenance.SelfHealing.LastAttempt
			maintenance.SelfHealing.LastAttempt = &last
		}
		if source.Maintenance.SelfHealing.NextAttempt != nil {
			next := *source.Maintenance.SelfHealing.NextAttempt
			maintenance.SelfHealing.NextAttempt = &next
		}
		clone.Maintenance = &maintenance
	}
	return &clone
}

func (s *Server) maintenanceHealthInfo() *MaintenanceInfo {
	sinceValue := s.reportedMaintenanceSince.Load()
	since := time.Now().UTC()
	if sinceValue != 0 {
		since = time.Unix(0, sinceValue).UTC()
	}
	reason := "operator"
	message := "Server is in maintenance mode"
	selfHealing := SelfHealingInfo{}
	if migrationSince := s.schemaMigrationSince.Load(); migrationSince != 0 {
		since = time.Unix(0, migrationSince).UTC()
	}
	if s.schemaMigrationFailed.Load() {
		reason = s.maintenanceReason()
		if s.databaseInitializationFailed.Load() {
			message = "Database connection failed"
		} else {
			message = "Database schema migration failed"
		}
		selfHealing.Attempts = 0
		if s.schemaRetry != nil {
			selfHealing.Enabled = s.schemaRetry.Enabled()
			selfHealing.Exhausted = s.schemaRetry.Exhausted()
			selfHealing.Attempts = s.schemaRetry.Attempts()
			if lastAttempt, ok := s.schemaRetry.LastAttempt(); ok {
				formatted := lastAttempt.Format(time.RFC3339)
				selfHealing.LastAttempt = &formatted
			}
			if nextAttempt, ok := s.schemaRetry.NextAttempt(); ok {
				formatted := nextAttempt.Format(time.RFC3339)
				selfHealing.NextAttempt = &formatted
			}
		}
	}
	return &MaintenanceInfo{
		Reason:      reason,
		Message:     message,
		Since:       since.UTC().Format(time.RFC3339),
		SelfHealing: selfHealing,
	}
}

func aggregateDynamicHealth(checks []health.Check) (criticalFailure, degraded bool) {
	for _, check := range checks {
		switch check.Status {
		case "ok":
			continue
		case "error":
			if check.Critical {
				criticalFailure = true
			} else {
				degraded = true
			}
		case "degraded":
			degraded = true
		}
	}
	return criticalFailure, degraded
}

// HealthSnapshot exposes the same checks and status to the versioned and
// unversioned API health routes as the browser-facing endpoint.
func (s *Server) HealthSnapshot() api.HealthSnapshot {
	healthInfo := s.buildHealthInfo()
	var maintenance *api.MaintenanceInfo
	if healthInfo.Maintenance != nil {
		maintenance = &api.MaintenanceInfo{
			Reason: healthInfo.Maintenance.Reason, Message: healthInfo.Maintenance.Message,
			Since: healthInfo.Maintenance.Since,
			SelfHealing: api.SelfHealingInfo{
				Enabled: healthInfo.Maintenance.SelfHealing.Enabled, Exhausted: healthInfo.Maintenance.SelfHealing.Exhausted,
				Attempts:    healthInfo.Maintenance.SelfHealing.Attempts,
				LastAttempt: healthInfo.Maintenance.SelfHealing.LastAttempt, NextAttempt: healthInfo.Maintenance.SelfHealing.NextAttempt,
			},
		}
	}
	cacheStatus := healthInfo.Checks.Cache
	cacheFallback := healthRegistryCounter(s.currentHealthRegistry(), "cache_fallback") > 0
	return api.HealthSnapshot{
		Status:          healthInfo.Status,
		DegradedReasons: append([]string(nil), healthInfo.DegradedReasons...),
		Project:         api.ProjectInfo{Name: healthInfo.Project.Name, Tagline: healthInfo.Project.Tagline, Description: healthInfo.Project.Description},
		Version:         healthInfo.Version,
		GoVersion:       healthInfo.GoVersion,
		Build:           api.BuildInfo{Commit: healthInfo.Build.Commit, Date: healthInfo.Build.Date},
		Uptime:          healthInfo.Uptime,
		Mode:            healthInfo.Mode,
		DBType:          healthInfo.DBType,
		DBLocality:      healthInfo.DBLocality,
		Timestamp:       healthInfo.Timestamp,
		Features: api.FeaturesInfo{
			Tor:      api.TorInfo{Enabled: healthInfo.Features.Tor.Enabled, Running: healthInfo.Features.Tor.Running, State: healthInfo.Features.Tor.State, Status: healthInfo.Features.Tor.Status, Hostname: healthInfo.Features.Tor.Hostname},
			I2P:      api.I2PInfo{Enabled: healthInfo.Features.I2P.Enabled, Running: healthInfo.Features.I2P.Running, Status: healthInfo.Features.I2P.Status, State: healthInfo.Features.I2P.State, Hostname: healthInfo.Features.I2P.Hostname, Provider: healthInfo.Features.I2P.Provider},
			GeoIP:    healthInfo.Features.GeoIP,
			Cache:    api.CacheFeatureInfo{Fallback: healthInfo.Features.Cache.Fallback},
			Database: api.DatabaseFeatureInfo{Fallback: healthInfo.Features.Database.Fallback},
		},
		CacheFallback:  cacheFallback,
		PendingRestart: healthInfo.PendingRestart,
		RestartReason:  append([]string(nil), healthInfo.RestartReason...),
		Maintenance:    maintenance,
		Checks: api.ChecksInfo{
			Database:  healthInfo.Checks.Database,
			Cache:     cacheStatus,
			Disk:      healthInfo.Checks.Disk,
			Scheduler: healthInfo.Checks.Scheduler,
			Tor:       healthInfo.Checks.Tor,
			I2P:       healthInfo.Checks.I2P,
			Extra:     append([]health.Check(nil), healthInfo.Checks.Extra...),
		},
		RequestsTotal: healthInfo.Stats.RequestsTotal,
		Requests24h:   healthInfo.Stats.Requests24h,
		StatsExtra:    append([]health.Stat(nil), healthInfo.Stats.Extra...),
	}
}

func healthRegistryStats(registry *health.Registry) []health.Stat {
	if registry == nil {
		return nil
	}
	all := registry.Stats()
	result := make([]health.Stat, 0, len(all))
	for _, stat := range all {
		if stat.Key != "requests_total" && stat.Key != "requests_24h" && stat.Key != "cache_fallback" {
			result = append(result, stat)
		}
	}
	return result
}

func healthRegistryCounter(registry *health.Registry, key string) int64 {
	if registry == nil {
		return 0
	}
	for _, stat := range registry.Stats() {
		if stat.Key == key {
			return stat.Value
		}
	}
	return 0
}

func healthSnapshotTimestamp(registry *health.Registry) time.Time {
	if registry != nil {
		if refreshed := registry.SnapshotTime(); !refreshed.IsZero() {
			return refreshed
		}
	}
	return time.Now().UTC()
}

func healthSnapshotUptime(start time.Time, registry *health.Registry) time.Duration {
	refreshed := healthSnapshotTimestamp(registry)
	if start.IsZero() || refreshed.Before(start) {
		return 0
	}
	return refreshed.Sub(start)
}

func (s *Server) refreshHealthRegistry() {
	s.healthRefreshMu.Lock()
	defer s.healthRefreshMu.Unlock()
	if registry := s.currentHealthRegistry(); registry != nil {
		registry.RefreshDependencies()
		s.storeHealthResponseSnapshot()
	}
}

func (s *Server) refreshCoreHealth() {
	s.healthRefreshMu.Lock()
	defer s.healthRefreshMu.Unlock()
	if registry := s.currentHealthRegistry(); registry != nil {
		registry.RefreshCore()
		s.storeHealthResponseSnapshot()
	}
}

func (s *Server) currentHealthRegistry() *health.Registry {
	if s == nil {
		return nil
	}
	s.healthRegistryMu.RLock()
	defer s.healthRegistryMu.RUnlock()
	return s.healthRegistry
}

func (s *Server) rebuildHealthRegistry() {
	if s == nil {
		return
	}
	s.healthRefreshMu.Lock()
	defer s.healthRefreshMu.Unlock()
	registry := newHealthRegistry(s)
	registry.RefreshDependencies()
	s.healthRegistryMu.Lock()
	s.healthRegistry = registry
	s.healthRegistryMu.Unlock()
	s.storeHealthResponseSnapshot()
}

// buildI2PInfo derives the features.i2p payload from the eepsite manager,
// mirroring the src/api healthz mapping. Status uses the AI.md PART 13
// enum: disabled, starting, healthy, or unavailable. The separate state field
// preserves I2P's full disabled/no_provider/starting/building/running/error
// lifecycle. The provider is always present and uses "none" when no provider
// is available.
func buildI2PInfo(mgr *i2p.I2PManager, expose bool) I2PInfo {
	if mgr == nil {
		return I2PInfo{Status: "disabled", State: "disabled", Provider: "none"}
	}
	lifecycle := mgr.LifecycleState()
	provider := mgr.ProviderName()
	hostname := health.PublishedHostname(expose, mgr.EepsiteAddress())
	state := health.I2PState(lifecycle, provider, hostname)
	return I2PInfo{Enabled: state.Enabled, Running: state.Running, Status: state.Status, State: state.State, Hostname: state.Hostname, Provider: state.Provider}
}

// getRequestsTotal returns total requests served
// Per AI.md PART 13: stats.requests_total must return actual count
func (s *Server) getRequestsTotal() int64 {
	if s.metrics != nil {
		return s.metrics.GetTotalRequests()
	}
	return 0
}

// getRequests24h returns requests in last 24 hours
// getRequests24h returns the request count from the trailing 24-hour window.
func (s *Server) getRequests24h() int64 {
	if s.metrics != nil {
		return s.metrics.GetRequestsLast24Hours()
	}
	return 0
}

// getActiveConnections returns current active connections
// Per AI.md PART 13: stats.active_connections must return actual count
func (s *Server) getActiveConnections() int {
	if s.metrics != nil {
		if active := int(s.metrics.GetActiveConnections()); active > 0 {
			return active
		}
	}
	return 1
}

// detectResponseFormat determines the response format from the request
// Per AI.md PART 14: Content Negotiation Priority
// Uses smart client detection for automatic format selection
func (s *Server) detectResponseFormat(r *http.Request) string {
	return httputil.GetPreferredFormat(r)
}

// respondHealthJSON responds with JSON health info per AI.md PART 14
func (s *Server) respondHealthJSON(w http.ResponseWriter, health *HealthResponse) {
	w.Header().Set("Content-Type", "application/json")
	var data []byte
	if s != nil {
		s.healthResponseSnapshotMu.RLock()
		snapshot := s.healthResponseSnapshot
		snapshotJSON := s.healthResponseSnapshotJSON
		s.healthResponseSnapshotMu.RUnlock()
		if snapshot != nil {
			health = s.cloneHealthResponse(snapshot)
			data, _ = replaceJSONInteger(snapshotJSON, "active_connections", health.Stats.ActiveConns)
		}
	}

	statusCode := http.StatusOK
	if health.Status == "unhealthy" || health.Status == "maintenance" || health.Status == "shutting_down" {
		statusCode = http.StatusServiceUnavailable
	}
	w.WriteHeader(statusCode)

	if data == nil {
		data, _ = jsonMarshal(health)
	}
	writeResponseBytes(w, data)
	// Per AI.md PART 14: Single trailing newline
	writeResponseText(w, "\n")
}

func replaceJSONInteger(data []byte, field string, value int) ([]byte, bool) {
	marker := []byte(`"` + field + `":`)
	index := bytes.Index(data, marker)
	if index < 0 {
		return nil, false
	}
	start := index + len(marker)
	for start < len(data) && (data[start] == ' ' || data[start] == '\t') {
		start++
	}
	end := start
	if end < len(data) && data[end] == '-' {
		end++
	}
	for end < len(data) && data[end] >= '0' && data[end] <= '9' {
		end++
	}
	if end == start || (data[start] == '-' && end == start+1) {
		return nil, false
	}
	result := make([]byte, 0, len(data)+12)
	result = append(result, data[:start]...)
	result = strconv.AppendInt(result, int64(value), 10)
	result = append(result, data[end:]...)
	return result, true
}

// respondHealthText responds with plain text health info per AI.md PART 13.
// Format: key: value pairs, one per line.
func (s *Server) respondHealthText(w http.ResponseWriter, health *HealthResponse, languages ...string) {
	s.respondHealthTextRequest(w, nil, health, languages...)
}

func (s *Server) respondHealthTextRequest(w http.ResponseWriter, request *http.Request, health *HealthResponse, languages ...string) {
	w.Header().Set("Content-Type", "text/plain")

	statusCode := http.StatusOK
	if health.Status == "unhealthy" || health.Status == "maintenance" || health.Status == "shutting_down" {
		statusCode = http.StatusServiceUnavailable
	}
	w.WriteHeader(statusCode)

	var b strings.Builder
	lang := "en"
	if len(languages) > 0 && languages[0] != "" {
		lang = languages[0]
	}
	translate := func(key string) string { return s.getI18nManager().T(lang, key) }

	// Frontend text is intended for people using curl, so keep labels and values
	// human-readable instead of exposing the API's dotted machine format.
	projectName := health.Project.Name
	if projectName == "" {
		projectName = s.config.Server.Title
	}
	fmt.Fprintf(&b, "%s - %s\n\n", projectName, health.Project.Tagline)
	statusLabel := translate("health." + health.Status)
	if statusLabel == "health."+health.Status {
		statusLabel = humanizeHealthStatus(health.Status)
	}
	fmt.Fprintf(&b, "%s:    %s\n", translate("health.status"), statusLabel)
	if health.PendingRestart {
		fmt.Fprintf(&b, "%s: true\n", translate("health.pending_restart"))
		for _, reason := range health.RestartReason {
			fmt.Fprintf(&b, "%s: %s\n", translate("health.restart_reason"), reason)
		}
	}
	for _, reason := range health.DegradedReasons {
		fmt.Fprintf(&b, "%s: %s\n", translate("health.degraded_reason_label"), translate("health.degraded_reasons."+reason))
	}
	if health.Maintenance != nil {
		fmt.Fprintf(&b, "\n%s\n  %s: %s\n  %s: %s\n  %s: %s\n  %s: %t\n  %s: %t\n  %s: %d\n  %s: %s\n  %s: %s\n",
			translate("health.maintenance_details"), translate("health.maintenance_reason"), health.Maintenance.Reason,
			translate("health.maintenance_message"), health.Maintenance.Message, translate("health.maintenance_since"), formatHealthTimestamp(request, health.Maintenance.Since, lang),
			translate("health.self_healing_enabled"), health.Maintenance.SelfHealing.Enabled,
			translate("health.self_healing_exhausted"), health.Maintenance.SelfHealing.Exhausted,
			translate("health.self_healing_attempts"), health.Maintenance.SelfHealing.Attempts,
			translate("health.last_attempt"), nullableHealthTime(request, health.Maintenance.SelfHealing.LastAttempt, lang),
			translate("health.next_attempt"), nullableHealthTime(request, health.Maintenance.SelfHealing.NextAttempt, lang))
	}
	fmt.Fprintf(&b, "%s:   %s\nBuild:     %s (%s)\nGo:        %s\n%s:    %s\n%s:      %s\n%s: %s\nChecked:   %s\n",
		translate("health.version"), health.Version, health.Build.Commit, formatHealthTimestamp(request, health.Build.Date, lang), health.GoVersion,
		translate("health.uptime"), formatLocalizedHealthDuration(health.Uptime, lang, s.getI18nManager()), translate("health.mode"), health.Mode,
		translate("health.components.database"), healthDatabaseDisplay(health.DBType, health.DBLocality),
		formatHealthTimestamp(request, health.Timestamp.Format(time.RFC3339), lang))
	fmt.Fprintf(&b, "\n%s\n", translate("health.features_heading"))
	fmt.Fprintf(&b, "  %s:     %s\n", translate("health.components.tor"), healthFeatureText(health.Features.Tor.Status, health.Features.Tor.Hostname, func(key string) string { return translate(key) }))
	fmt.Fprintf(&b, "  %s:     %s\n", translate("health.components.i2p"), healthFeatureText(health.Features.I2P.Status, health.Features.I2P.Hostname, func(key string) string { return translate(key) }))
	fmt.Fprintf(&b, "  %s:   %s\n", translate("health.geoip"), translate("health.active"))
	cacheFallback := translate("common.disabled")
	if health.Features.Cache.Fallback {
		cacheFallback = translate("health.active")
	}
	fmt.Fprintf(&b, "  %s: %s\n", translate("health.cache_fallback"), cacheFallback)
	fmt.Fprintf(&b, "\n%s\n", translate("health.component_status_heading"))
	fmt.Fprintf(&b, "  %s:   %s\n  %s:      %s\n  %s:       %s\n  %s:  %s\n", translate("health.components.database"), health.Checks.Database, translate("health.components.cache"), health.Checks.Cache, translate("health.components.disk_space"), health.Checks.Disk, translate("health.components.scheduler"), health.Checks.Scheduler)
	if health.Checks.Tor != "" {
		fmt.Fprintf(&b, "  %s:        %s\n", translate("health.components.tor"), health.Checks.Tor)
	}
	if health.Checks.I2P != "" {
		fmt.Fprintf(&b, "  %s:        %s\n", translate("health.components.i2p"), health.Checks.I2P)
	}
	for _, check := range health.Checks.Extra {
		label := translatedHealthCheckLabel(check.Key, func(key string, args ...interface{}) string {
			return s.getI18nManager().Tf(lang, key, args...)
		})
		fmt.Fprintf(&b, "  %s: %s\n", label, check.Status)
	}
	fmt.Fprintf(&b, "\n%s\n  %s:      %s\n  %s: %s\n  %s:  %s\n", translate("health.statistics_heading"), translate("health.total_requests"),
		formatLocalizedCount(health.Stats.RequestsTotal, lang), translate("health.requests_24h"),
		formatLocalizedCount(health.Stats.Requests24h, lang), translate("health.active_connections"), formatLocalizedCount(int64(health.Stats.ActiveConns), lang))
	for _, stat := range health.Stats.Extra {
		labelKey := "health.stat." + stat.Key
		label := translate(labelKey)
		if label == labelKey {
			label = s.getI18nManager().Tf(lang, "health.stat.unknown", "key", stat.Key)
		}
		fmt.Fprintf(&b, "  %s: %s\n", label, formatLocalizedCount(stat.Value, lang))
	}

	writeResponseText(w, b.String())
}

func translatedHealthCheckLabel(key string, translate func(string, ...interface{}) string) string {
	labelKey := "health.check." + key
	if label := translate(labelKey); label != labelKey {
		return label
	}
	if kind, id, ok := strings.Cut(key, "_"); ok {
		kindKey := "health.check_kind." + kind
		if label := translate(kindKey, "id", id); label != kindKey {
			return label
		}
	}
	return translate("health.check.unknown", "key", key)
}

func humanizeHealthStatus(status string) string {
	if status == "" {
		return "Unknown"
	}
	return strings.ToUpper(status[:1]) + strings.ReplaceAll(status[1:], "_", " ")
}

func humanizeHealthKey(key string) string {
	parts := strings.Split(strings.Trim(key, "_"), "_")
	if len(parts) == 0 || parts[0] == "" {
		return key
	}
	if parts[0] == "blocklist" && len(parts) > 1 {
		return "Blocklist: " + strings.Join(parts[1:], " ")
	}
	labels := map[string]string{"geoip": "GeoIP", "i2p": "I2P", "tor": "Tor", "api": "API", "cve": "CVE"}
	for index, part := range parts {
		if label, exists := labels[part]; exists {
			parts[index] = label
		} else if part != "" {
			parts[index] = strings.ToUpper(part[:1]) + part[1:]
		}
	}
	return strings.Join(parts, " ")
}

func formatDurationForHuman(value string) string {
	return formatLocalizedHealthDuration(value, "en", nil)
}

func healthFeatureText(status, hostname string, translate func(string) string) string {
	if status == "" {
		status = "disabled"
	}
	statusLabel := translate("health." + status)
	if statusLabel == "health."+status && status == "disabled" {
		statusLabel = translate("common.disabled")
	}
	if statusLabel == "health."+status {
		statusLabel = humanizeHealthStatus(status)
	}
	if hostname != "" {
		return statusLabel + " - " + hostname
	}
	return statusLabel
}

func healthDatabaseDisplay(databaseType, locality string) string {
	databaseName := "Unknown"
	switch databaseType {
	case "sqlite":
		databaseName = "SQLite"
	case "libsql":
		databaseName = "libSQL"
	}
	if locality != "local" && locality != "remote" {
		locality = "unknown"
	}
	return databaseName + " (" + locality + ")"
}

func formatHealthTimestamp(request *http.Request, value, lang string) string {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return value
	}
	if request != nil {
		return localizedformat.FormatTime(request, parsed, lang)
	}
	return localizedformat.FormatTimeInZone(parsed, lang, localizedformat.ServerLocation())
}

func formatHealthTimestampContext(ctx context.Context, value, lang string) string {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return value
	}
	return localizedformat.FormatTimeInContext(ctx, parsed, lang)
}

func healthTimeISO(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func nullableHealthTime(request *http.Request, value *string, lang string) string {
	if value == nil {
		return "null"
	}
	return formatHealthTimestamp(request, *value, lang)
}

// respondHealthHTML responds with HTML health page
func (s *Server) respondHealthHTML(w http.ResponseWriter, r *http.Request, health *HealthResponse) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Use newPageData for TorAddress support per AI.md PART 32
	pageTitle := config.ProjectName + " - Health Status"
	baseData := s.newPageData(w, r, pageTitle, "healthz")
	baseData.Title = pageTitle
	baseData.SEO.Title = pageTitle

	data := &HealthPageData{
		PageData:         *baseData,
		Health:           health,
		BuildDateDisplay: formatHealthTimestamp(r, health.Build.Date, baseData.Lang),
		TimestampDisplay: formatHealthTimestamp(r, health.Timestamp.Format(time.RFC3339), baseData.Lang),
	}
	if health.Maintenance != nil {
		data.MaintenanceSinceDisplay = formatHealthTimestamp(r, health.Maintenance.Since, baseData.Lang)
		data.SelfHealingLastAttemptDisplay = nullableHealthTime(r, health.Maintenance.SelfHealing.LastAttempt, baseData.Lang)
		data.SelfHealingNextAttemptDisplay = nullableHealthTime(r, health.Maintenance.SelfHealing.NextAttempt, baseData.Lang)
	}

	if s.renderer == nil {
		writeRecoveryHTMLStatus(w, r, http.StatusInternalServerError)
		return
	}
	var rendered strings.Builder
	if err := s.renderer.RenderContext(r.Context(), &rendered, "healthz", data); err != nil {
		slog.Error("health page template render failed", "path", requestLogPath(r), "err", err)
		writeRecoveryHTMLStatus(w, r, http.StatusInternalServerError)
		return
	}
	if health.Status == "unhealthy" || health.Status == "maintenance" || health.Status == "shutting_down" {
		w.WriteHeader(http.StatusServiceUnavailable)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	writeResponseText(w, rendered.String())
}

// handleNotFound renders a 404 error page or JSON response for API routes
// Per AI.md PART 13/14: API errors return JSON with NOT_FOUND code
func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	lang := s.getI18nManager().DetectLanguage(r)
	// Return JSON for API routes per AI.md PART 14
	if strings.HasPrefix(r.URL.Path, "/api/") {
		localizedHTTPError(w, r, http.StatusNotFound, "errors.not_found")
		return
	}
	title := s.getI18nManager().T(lang, "errors.not_found_title")
	msg := s.getI18nManager().T(lang, "errors.not_found_message")
	s.handleError(w, r, http.StatusNotFound, title, msg)
}

// handleError renders an error page
func (s *Server) handleError(w http.ResponseWriter, r *http.Request, code int, title, message string) {
	// Use newPageData for TorAddress support per AI.md PART 32
	baseData := s.newPageData(w, r, title, "error")
	// Never echo the original request path/query back into an error page body -
	// it may carry sensitive path segments or one-shot tokens (e.g. security
	// report tracking IDs).
	baseData.RequestPath = ""

	data := &ErrorPageData{
		PageData:   *baseData,
		StatusCode: code,
		StatusText: title,
		Message:    message,
	}

	if s.config != nil && s.config.IsAppModeDevelopment() {
		data.ErrorDetails = fmt.Sprintf("Request: %s %s", r.Method, requestLogPath(r))
	}

	// Guard against nil renderer (e.g. during tests or early startup)
	if s.renderer == nil {
		writeRecoveryHTMLStatus(w, r, code)
		return
	}
	var rendered strings.Builder
	if err := s.renderer.RenderContext(r.Context(), &rendered, "error", data); err != nil {
		slog.Error("error page template render failed", "path", requestLogPath(r), "err", err)
		writeRecoveryHTMLStatus(w, r, code)
		return
	}
	w.WriteHeader(code)
	writeResponseText(w, rendered.String())
}

// handleInternalError logs the actual error internally and shows a generic message to the user.
// Per AI.md PART 9: User sees "Minimal, helpful" messages; internal details go to logs only.
func (s *Server) handleInternalError(w http.ResponseWriter, r *http.Request, context string, err error) {
	// Log the actual error with context for debugging
	slog.Error("internal error", "context", context, "method", r.Method, "path", requestLogPath(r), "err", err)
	lang := s.getI18nManager().DetectLanguage(r)
	title := s.getI18nManager().T(lang, "errors.server_error_title")
	// Show generic message to user - never expose internal error details
	msg := s.getI18nManager().T(lang, "errors.server_error_message")
	s.handleError(w, r, http.StatusInternalServerError, title, msg)
}

func (s *Server) contactCaptchaSigningKey() []byte {
	secret := ""
	if s.config != nil {
		serverConfig := s.config.GetServerSettingsSnapshot()
		secret = serverConfig.Security.InstallationSecret
		if secret == "" {
			secret = serverConfig.SecretKey
		}
	}
	if secret == "" {
		secret = s.startTime.Format(time.RFC3339Nano)
	}
	return []byte("contact-captcha:" + secret)
}

// getCSRFToken returns the CSRF token for the request and ensures the matching
// csrf_token cookie is set, using the stateless double-submit pattern per AI.md
// PART 16. The returned value is echoed into the hidden csrf_token form field so
// mutating POSTs can be validated against the cookie.
func (s *Server) getCSRFToken(w http.ResponseWriter, r *http.Request) string {
	if s.csrf == nil {
		cfg := s.config
		if cfg == nil {
			cfg = config.DefaultServerConfig()
		}
		s.csrf = NewCSRFMiddleware(cfg)
	}
	return s.csrf.IssueToken(w, r)
}

// formatDuration formats a duration in a human-readable format
func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	minutes := int(d.Minutes()) % 60
	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%dm", minutes))
	}
	return strings.Join(parts, " ")
}

// getVersion returns the application version
func getVersion() string {
	return config.Version
}

// jsonMarshal marshals data to JSON with 2-space indentation per AI.md PART 14
func jsonMarshal(v interface{}) ([]byte, error) {
	return json.MarshalIndent(output.SanitizeJSON(v, mode.IsAppModeProd()), "", "  ")
}

// handleAutocomplete handles autocomplete requests
// Per AI.md PART 32 line 28280: /autocomplete GET endpoint for autocomplete suggestions
func (s *Server) handleAutocomplete(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	// If no query, return empty suggestions
	if query == "" {
		respondJSON(w, http.StatusOK, map[string]interface{}{
			"ok":   true,
			"data": []string{},
		})
		return
	}

	// Delegate to API handler for actual autocomplete logic
	// This ensures consistent behavior between frontend and API endpoints
	if s.apiHandler != nil {
		// Forward to API autocomplete handler
		s.apiHandler.HandleAutocomplete(w, r)
		return
	}

	// Fallback: return empty suggestions if API handler not available
	respondJSON(w, http.StatusOK, map[string]interface{}{
		"ok":   true,
		"data": []string{},
	})
}

// setClearSiteData emits the Clear-Site-Data response header per AI.md PART 11
// Privacy Signal Headers. Default directive set is "cache", "cookies", "storage";
// "executionContexts" is added only when web.headers.clear_site_data_execution_contexts
// is true. Callers that set an essential cookie in the SAME response pass
// includeCookies=false so the header does not clobber the cookie just written.
func (s *Server) setClearSiteData(w http.ResponseWriter, includeCookies bool) {
	parts := []string{`"cache"`}
	if includeCookies {
		parts = append(parts, `"cookies"`)
	}
	parts = append(parts, `"storage"`)
	if s.config.Web.Headers.ClearSiteDataExecutionContexts {
		parts = append(parts, `"executionContexts"`)
	}
	w.Header().Set("Clear-Site-Data", strings.Join(parts, ", "))
}

// safeRedirectPath returns a same-site redirect target, or "/" when the input
// is anything else.
//
// The consent, announcement-dismiss, and CCPA handlers all finish by
// redirecting the browser back to the page it came from. Taking that target
// straight from the Referer header is an open redirect: Referer is
// attacker-controlled, so a victim arriving from an evil site gets a 303 to an
// arbitrary URL immediately after posting consent on our own domain — a
// credible phishing primitive that launders the hop through our origin.
//
// AI.md PART 16 requires "same-site relative paths only" for `return_to`. Only
// a root-relative path qualifies; a protocol-relative "//host" reference, a
// value with a scheme, and a backslash (which some user agents normalize to
// "/") are all rejected, as is anything carrying a control character that
// could split the Location header. Callers pass the request's own
// RequestURI() rather than the form field, so a tampered `return_to` cannot
// widen the target either — the form value is only a hint.
func safeRedirectPath(candidate string) string {
	c := strings.TrimSpace(candidate)
	if c == "" {
		return "/"
	}
	if strings.ContainsAny(c, "\r\n\x00") {
		return "/"
	}
	if strings.Contains(c, "\\") {
		return "/"
	}
	if !strings.HasPrefix(c, "/") {
		// A bare relative path, an absolute URL with a scheme, or a bare host.
		return "/"
	}
	if strings.HasPrefix(c, "//") {
		// Cross-origin reference, not a same-site path.
		return "/"
	}
	if u, err := url.Parse(c); err == nil && u.IsAbs() {
		return "/"
	}
	return c
}

// cookieSecure reports whether consent-related cookies should carry the Secure
// attribute. It mirrors CSRFMiddleware.cookieSecure so a single
// server.security.csrf.secure setting ("auto" by default) governs every cookie
// the app sets, rather than each handler hardcoding a value.
//
// The consent, dismissed-announcement, and CCPA cookies previously set no
// Secure flag at all, which meant the client-side JS path (which sets
// SameSite=Lax; Secure) and the no-JS server path disagreed. The server path is
// authoritative, so the omission is what had to change.
func (s *Server) cookieSecure(r *http.Request) bool {
	if s == nil || s.config == nil {
		return false
	}
	if s.isI2PRequest(r) {
		return false
	}
	secure, err := config.ParseBool(s.config.Server.Security.CSRF.Secure, false)
	if err == nil {
		return secure
	}
	// Invalid configuration falls back to the documented automatic behavior.
	if r != nil && r.TLS != nil {
		return true
	}
	return s.config.Server.SSL.Enabled
}

// handleConsent handles POST /server/consent — sets the cookie_consent JSON cookie and redirects back.
// Accepts choice=accept (all categories) or choice=decline (essential only).
// Cookie format: {"essential":true,"preferences":true,"analytics":false,"timestamp":unix}
// Works with zero JS; the cookie banner form POSTs here directly.
func (s *Server) handleConsent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, i18n.RequestString(r, "errors.method_not_allowed"), http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.RequestString(r, "errors.bad_request"), http.StatusBadRequest)
		return
	}
	choice := r.FormValue("choice")
	// Preferences carries the optional granular field from the preferences form.
	prefs := r.FormValue("preferences")
	analytics := r.FormValue("analytics")

	essential := true
	prefEnabled := true
	analyticsEnabled := true

	switch choice {
	case "decline":
		prefEnabled = false
		analyticsEnabled = false
	case "accept":
		// accept all — defaults above
	case "save":
		// granular save from preferences form
		var err error
		prefEnabled, err = config.ParseBool(prefs, false)
		if err != nil {
			localizedHTTPError(w, r, http.StatusUnprocessableEntity, "errors.invalid_format")
			return
		}
		analyticsEnabled, err = config.ParseBool(analytics, false)
		if err != nil {
			localizedHTTPError(w, r, http.StatusUnprocessableEntity, "errors.invalid_format")
			return
		}
	default:
		// unknown choice — treat as decline
		prefEnabled = false
		analyticsEnabled = false
	}
	if isPrivacyOptOut(r) {
		prefEnabled = false
		analyticsEnabled = false
	}

	// Build JSON cookie value per spec. The value is percent-encoded on the
	// wire: net/http sanitizes cookie values and silently drops the double
	// quotes out of raw JSON, which would leave the client unable to
	// JSON.parse what it receives. Encoding matches the JS contract in
	// AI.md PART 16 (encodeURIComponent on write, decodeURIComponent on
	// read) and PathEscape/decodeURIComponent agree on every byte JSON uses.
	cookieVal := url.PathEscape(fmt.Sprintf(
		`{"essential":%t,"preferences":%t,"analytics":%t,"timestamp":%d}`,
		essential, prefEnabled, analyticsEnabled, time.Now().Unix(),
	))
	http.SetCookie(w, &http.Cookie{
		Name:     "cookie_consent",
		Value:    cookieVal,
		Path:     "/",
		MaxAge:   365 * 24 * 60 * 60,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cookieSecure(r),
	})
	s.logConsentUpdated(r, map[string]bool{
		"essential":   essential,
		"preferences": prefEnabled,
		"analytics":   analyticsEnabled,
	})

	// Consent withdrawal (decline / unknown-treated-as-decline): clear cached and
	// stored non-essential data per AI.md PART 11. "cookies" is excluded so the
	// essential cookie_consent cookie set above is not clobbered in the same response.
	withdrawal := !prefEnabled && !analyticsEnabled
	if !prefEnabled {
		s.clearPreferenceCookies(w, r)
	}
	if withdrawal && s.config.Web.Headers.ClearSiteDataOnConsentWithdrawal {
		s.setClearSiteData(w, false)
	}

	// return_to is the same-site relative path the form submits (AI.md PART 16);
	// the Referer is only a fallback for a hand-rolled POST. Both are
	// attacker-controlled, so both go through safeRedirectPath.
	redirectTo := r.FormValue("return_to")
	if strings.TrimSpace(redirectTo) == "" {
		redirectTo = r.Referer()
	}
	http.Redirect(w, r, safeRedirectPath(redirectTo), http.StatusSeeOther)
}

func (s *Server) clearPreferenceCookies(w http.ResponseWriter, r *http.Request) {
	for _, name := range []string{
		"theme", "lang", widgetCookieName, "search_pref_weather_units", "search_widget_weather_units",
		"search_pref_category", "search_pref_safe_search", "search_pref_results_per_page",
		"search_pref_units", "search_pref_new_tab",
		"search_pref_keyboard_shortcuts", "search_pref_save_history", "search_pref_video_previews",
		"search_pref_font_size", "search_pref_results_density", "search_pref_accent_color",
		"search_pref_custom_css",
		enginePreferenceCookie, "search_pref_engine_order",
	} {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: "", Path: "/", MaxAge: -1,
			Expires: time.Unix(1, 0), SameSite: http.SameSiteLaxMode,
			Secure: s.cookieSecure(r), HttpOnly: true,
		})
	}
}

// handleAnnouncementDismiss handles POST /server/announcements/dismiss.
// Appends the announcement id to the dismissed_announcements cookie and redirects back.
// Works with zero JS; the dismiss form POSTs here directly.
func (s *Server) handleAnnouncementDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, i18n.RequestString(r, "errors.method_not_allowed"), http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.RequestString(r, "errors.bad_request"), http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		// Nothing to record, so just go back where the visitor came from.
		redirectTo := r.FormValue("return_to")
		if strings.TrimSpace(redirectTo) == "" {
			redirectTo = r.Referer()
		}
		http.Redirect(w, r, safeRedirectPath(redirectTo), http.StatusSeeOther)
		return
	}

	// Read existing dismissed ids from cookie
	var ids []string
	if dc, err := r.Cookie("dismissed_announcements"); err == nil && dc.Value != "" {
		ids = strings.Split(dc.Value, ",")
	}

	// Append id if not already present
	found := false
	for _, existing := range ids {
		if strings.TrimSpace(existing) == id {
			found = true
			break
		}
	}
	if !found {
		ids = append(ids, id)
	}

	http.SetCookie(w, &http.Cookie{
		Name:     "dismissed_announcements",
		Value:    strings.Join(ids, ","),
		Path:     "/",
		MaxAge:   365 * 24 * 60 * 60,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cookieSecure(r),
	})

	// return_to is the same-site relative path the form submits (AI.md PART 16);
	// the Referer is only a fallback for a hand-rolled POST. Both are
	// attacker-controlled, so both go through safeRedirectPath.
	redirectTo := r.FormValue("return_to")
	if strings.TrimSpace(redirectTo) == "" {
		redirectTo = r.Referer()
	}
	http.Redirect(w, r, safeRedirectPath(redirectTo), http.StatusSeeOther)
}

// handleConsentCCPA handles POST /server/ccpa.
// Sets or clears the ccpa_opt_out cookie and redirects back.
// form field "action": "opt-out" sets cookie; "opt-in" clears it.
// Works with zero JS; the CCPA form POSTs here directly.
func (s *Server) handleConsentCCPA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, i18n.RequestString(r, "errors.method_not_allowed"), http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.RequestString(r, "errors.bad_request"), http.StatusBadRequest)
		return
	}
	action := r.FormValue("action")
	if action == "opt-out" {
		http.SetCookie(w, &http.Cookie{
			Name:     "ccpa_opt_out",
			Value:    "true",
			Path:     "/",
			MaxAge:   365 * 24 * 60 * 60,
			SameSite: http.SameSiteLaxMode,
			Secure:   s.cookieSecure(r),
		})
		// CCPA opt-out is a consent withdrawal (opt-out of sale/sharing) per AI.md
		// PART 11. Clear cached and stored non-essential data; exclude "cookies" so
		// the ccpa_opt_out cookie set above survives.
		if s.config.Web.Headers.ClearSiteDataOnConsentWithdrawal {
			s.setClearSiteData(w, false)
		}
	} else {
		// opt-in: clear the cookie
		http.SetCookie(w, &http.Cookie{
			Name:     "ccpa_opt_out",
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			SameSite: http.SameSiteLaxMode,
			Secure:   s.cookieSecure(r),
		})
	}

	// return_to is the same-site relative path the form submits (AI.md PART 16);
	// the Referer is only a fallback for a hand-rolled POST. Both are
	// attacker-controlled, so both go through safeRedirectPath.
	redirectTo := r.FormValue("return_to")
	if strings.TrimSpace(redirectTo) == "" {
		redirectTo = r.Referer()
	}
	http.Redirect(w, r, safeRedirectPath(redirectTo), http.StatusSeeOther)
}
