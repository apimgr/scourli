package api

import (
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/alert"
	searchbang "github.com/apimgr/scourli/src/search/bang"
	"github.com/apimgr/scourli/src/swagger"
	"github.com/apimgr/scourli/src/widget"
	"github.com/go-chi/chi/v5"
)

type privacyResponse struct {
	Summary    privacySummaryResponse    `json:"summary"`
	Cookies    privacyCookiesResponse    `json:"cookies"`
	Data       privacyDataResponse       `json:"data"`
	Tracking   privacyTrackingResponse   `json:"tracking"`
	Retention  privacyRetentionResponse  `json:"retention"`
	ThirdParty privacyThirdPartyResponse `json:"third_party"`
	CCPA       privacyCCPAResponse       `json:"ccpa"`
	Content    privacyContentResponse    `json:"content"`
	Extension  string                    `json:"extension"`
}

type privacySummaryResponse struct {
	DataStoredOnServer bool `json:"data_stored_on_server"`
	DataSold           bool `json:"data_sold"`
	UserControl        bool `json:"user_control"`
}
type privacyCookieResponse struct {
	Enabled     bool   `json:"enabled"`
	Description string `json:"description"`
}
type privacyCookiesResponse struct {
	Essential   privacyCookieResponse `json:"essential"`
	Preferences privacyCookieResponse `json:"preferences"`
	Analytics   privacyCookieResponse `json:"analytics"`
}
type privacySharingResponse struct {
	Condition string `json:"condition"`
	When      string `json:"when"`
	Data      string `json:"data"`
}
type privacyDataResponse struct {
	Sold           bool                     `json:"sold"`
	StoredOnServer bool                     `json:"stored_on_server"`
	Sharing        []privacySharingResponse `json:"sharing"`
}
type privacyTrackingResponse struct {
	Enabled  bool   `json:"enabled"`
	Type     string `json:"type"`
	TypeName string `json:"type_name"`
}
type privacyRetentionResponse struct {
	Period            string `json:"period"`
	ExportAvailable   bool   `json:"export_available"`
	DeletionAvailable bool   `json:"deletion_available"`
}
type privacyServiceResponse struct {
	Name      string `json:"name"`
	Purpose   string `json:"purpose"`
	DataSent  string `json:"data_sent"`
	PolicyURL string `json:"policy_url"`
}
type privacyThirdPartyResponse struct {
	Services []privacyServiceResponse `json:"services"`
}
type privacyCCPAResponse struct {
	Applicable   bool   `json:"applicable"`
	OptOutURL    string `json:"opt_out_url"`
	UserOptedOut bool   `json:"user_opted_out"`
}
type privacyContentResponse struct {
	ConsentMessage string `json:"consent_message"`
	DataUsage      string `json:"data_usage"`
}

type contactFieldResponse struct {
	Name          string           `json:"name"`
	Type          string           `json:"type"`
	Required      bool             `json:"required"`
	MaxLength     *int             `json:"max_length,omitempty"`
	Values        []string         `json:"values,omitempty"`
	MaxLengthWhen []map[string]any `json:"max_length_when,omitempty"`
	RequiredWhen  any              `json:"required_when,omitempty"`
	MustBeEmpty   bool             `json:"must_be_empty,omitempty"`
}

type contactResponse struct {
	Enabled             *bool                  `json:"enabled,omitempty"`
	Title               string                 `json:"title,omitempty"`
	Fields              []contactFieldResponse `json:"fields,omitempty"`
	Captcha             contactCaptchaResponse `json:"captcha,omitempty"`
	SecurityURL         string                 `json:"security_url,omitempty"`
	AbuseEmail          string                 `json:"abuse_email,omitempty"`
	SecurityMode        *bool                  `json:"security_mode,omitempty"`
	FormToken           string                 `json:"form_token,omitempty"`
	Types               []string               `json:"types,omitempty"`
	Review              map[string]string      `json:"review,omitempty"`
	ReviewToken         string                 `json:"review_token,omitempty"`
	ConfirmAfterSeconds int                    `json:"confirm_after_seconds,omitempty"`
	Status              string                 `json:"status,omitempty"`
	TrackingID          string                 `json:"tracking_id,omitempty"`
}
type contactCaptchaResponse struct {
	Provider    string                  `json:"provider"`
	SiteKey     string                  `json:"site_key,omitempty"`
	Fallback    *contactCaptchaResponse `json:"fallback,omitempty"`
	ChallengeID string                  `json:"challenge_id,omitempty"`
	Question    string                  `json:"question,omitempty"`
}

type securityOverviewResponse struct {
	Contacts  []securityContactResponse `json:"contacts"`
	Expires   string                    `json:"expires"`
	PGP       securityPGPResponse       `json:"pgp"`
	PolicyURL string                    `json:"policy_url"`
	ThanksURL string                    `json:"thanks_url"`
	ReportURL string                    `json:"report_url,omitempty"`
}
type securityContactResponse struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}
type securityPGPResponse struct {
	Available   bool    `json:"available"`
	URL         *string `json:"url"`
	Fingerprint *string `json:"fingerprint"`
}

type securityPolicyResponse struct {
	Policy string `json:"policy"`
}
type securityThanksItemResponse struct {
	Credit   string `json:"credit"`
	Date     string `json:"date"`
	Severity string `json:"severity"`
}

type alertListResponse struct {
	Alerts []*alert.Alert `json:"alerts"`
}

type alertListQuery struct {
	Page  int `query:"page" description:"Page number (default: 1)"`
	Limit int `query:"limit" description:"Items per page (default: 250, maximum: 250)"`
}

type alertDataResponse struct {
	Alert         *alert.Alert `json:"alert"`
	ManageURL     string       `json:"manage_url,omitempty"`
	RSSURL        string       `json:"rss_url,omitempty"`
	ManageToken   string       `json:"manage_token,omitempty"`
	RSSToken      string       `json:"rss_token,omitempty"`
	WebhookSecret string       `json:"webhook_secret,omitempty"`
	OwnerToken    string       `json:"owner_token,omitempty"`
	Paused        *bool        `json:"paused,omitempty"`
}

type searchQueryModel struct {
	Query      string   `query:"q" required:"true" description:"Search query"`
	Category   string   `query:"category" description:"Search category (general, images, videos, news, files)"`
	Page       int      `query:"page" description:"Page number (default: 1)"`
	Limit      int      `query:"limit" description:"Results per page (default: 250, maximum: 250)"`
	SafeSearch *int     `query:"safe_search" description:"Safe search level: 0 off, 1 moderate, 2 strict"`
	TimeRange  string   `query:"time_range" description:"Time range: any, hour, day, week, month, year, or custom"`
	TimeFrom   string   `query:"time_from" description:"Start date for custom range (YYYY-MM-DD)"`
	TimeTo     string   `query:"time_to" description:"End date for custom range (YYYY-MM-DD)"`
	Region     string   `query:"region" description:"ISO country or region code"`
	Engines    []string `query:"engines" description:"Comma-separated or repeated engine names"`
	Language   string   `query:"lang" description:"Language code (e.g., en, es, fr)"`
}

type queryTextModel struct {
	Query string `query:"q" required:"true" description:"Search query" example:"golang"`
	Limit int    `query:"limit" description:"Maximum suggestions (default: 8, maximum: 20)"`
}

type autocompleteQueryModel struct {
	Query string `query:"q" required:"true" description:"Partial query"`
}

type widgetListQueryModel struct {
	Category string `query:"category" description:"Filter widgets by category"`
}

type listQueryModel struct {
	Limit  int    `query:"limit" description:"Maximum items to return (default 250)" example:"250"`
	Offset int    `query:"offset" description:"Number of items to skip" example:"0"`
	Sort   string `query:"sort" description:"Field to sort by"`
	Order  string `query:"order" description:"Sort direction: asc or desc" example:"asc"`
}

type bangQueryModel struct {
	Category string `query:"category" description:"Filter by category"`
	Search   string `query:"search" description:"Filter by shortcut or name"`
	Limit    int    `query:"limit" description:"Maximum items to return (default 250)"`
	Offset   int    `query:"offset" description:"Number of items to skip"`
	Sort     string `query:"sort" description:"Field to sort by"`
	Order    string `query:"order" description:"Sort direction: asc or desc"`
}

type preferenceImportQueryModel struct {
	Theme string `query:"theme" example:"dark"`
	Lang  string `query:"lang" example:"en"`
	Code  string `query:"code" description:"Base64url portable preference code"`
}

type contactAPIRequest struct {
	Name               string `json:"name"`
	Email              string `json:"email"`
	Subject            string `json:"subject"`
	Message            string `json:"message"`
	Type               string `json:"type"`
	ReportedURL        string `json:"reported_url"`
	Reason             string `json:"reason"`
	CopyrightedWork    string `json:"copyrighted_work"`
	GoodFaithStatement string `json:"good_faith_statement"`
	AccuracyStatement  string `json:"accuracy_statement"`
	Signature          string `json:"signature"`
	RequestKind        string `json:"request_kind"`
	Step               string `json:"step"`
	ReviewToken        string `json:"review_token"`
	Confirmed          string `json:"confirmed"`
	FormToken          string `json:"form_token"`
	CaptchaID          string `json:"captcha_id"`
	CaptchaAnswer      string `json:"captcha_answer"`
	CaptchaResponse    string `json:"captcha_response"`
	SecurityID         string `json:"security_id"`
	ResearcherGPG      string `json:"researcher_gpg"`
	AffectedComponent  string `json:"affected_component"`
	AffectedEndpoint   string `json:"affected_endpoint"`
	Severity           string `json:"severity"`
	Summary            string `json:"summary"`
	StepsToReproduce   string `json:"steps_to_reproduce"`
	Impact             string `json:"impact"`
	SuggestedFix       string `json:"suggested_fix"`
	CVERequested       string `json:"cve_requested"`
	DisclosureDays     int    `json:"disclosure_days"`
	CreditPreference   string `json:"credit_preference"`
	CreditHandle       string `json:"credit_handle"`
	AgreedToDisclosure string `json:"agreed_to_disclosure"`
}

type ownerTokenCreateRequest struct {
	Name      string  `json:"name"`
	Scope     string  `json:"scope"`
	Expires   *string `json:"expires"`
	ExpiresOn *string `json:"expires_on"`
}

type ownerTokenUpdateRequest struct {
	Name      *string `json:"name"`
	Expires   *string `json:"expires"`
	ExpiresOn *string `json:"expires_on"`
}

type ownerTokenRevokeRequest struct {
	Confirm string `json:"confirm" required:"true" minLength:"4"`
}

type ownerTokenResponse struct {
	ID          string  `json:"id" format:"uuid"`
	Name        string  `json:"name"`
	Kind        string  `json:"kind"`
	Scope       string  `json:"scope"`
	TokenMasked string  `json:"token_masked"`
	CreatedAt   string  `json:"created_at"`
	LastUsedAt  *string `json:"last_used_at"`
	ExpiresAt   *string `json:"expires_at"`
	Status      string  `json:"status"`
	LinkedToken string  `json:"linked_token,omitempty"`
}

type ownerTokensResponse struct {
	Primary   *ownerTokenResponse  `json:"primary"`
	Linked    []ownerTokenResponse `json:"linked"`
	MaxLinked int                  `json:"max_linked"`
}

type ownerTokenSecretResponse struct {
	OwnerToken string `json:"owner_token"`
}

type bangListResponse struct {
	Bangs      []BangInfo `json:"bangs"`
	Total      int        `json:"total"`
	Categories []string   `json:"categories"`
}

type widgetsResponse struct {
	Enabled  bool             `json:"enabled"`
	Widgets  []*widget.Widget `json:"widgets"`
	Defaults []string         `json:"defaults"`
}

type preferencesToolsResponse struct {
	Bangs      []*searchbang.Bang `json:"bangs"`
	Categories []string           `json:"categories"`
	LocalTools map[string]string  `json:"local_tools"`
}

type mcpHelpResponse struct {
	Enabled bool          `json:"enabled"`
	URL     string        `json:"url"`
	Aliases []string      `json:"aliases"`
	Auth    mcpAuthInfo   `json:"auth"`
	Tools   []MCPHelpTool `json:"tools"`
	Project string        `json:"project"`
}

type mcpAuthInfo struct {
	Scheme string `json:"scheme"`
}

type authCheckResponse struct {
	Kind string `json:"kind"`
}

type preferenceSyncExportResponse struct {
	Theme string            `json:"theme"`
	Lang  string            `json:"lang"`
	Prefs map[string]string `json:"prefs"`
	URL   string            `json:"url"`
	Code  string            `json:"code"`
}

type preferenceSyncImportResponse struct {
	Theme           string            `json:"theme"`
	Lang            string            `json:"lang"`
	Prefs           map[string]string `json:"prefs"`
	Applied         []string          `json:"applied"`
	Ignored         []string          `json:"ignored"`
	ConsentRequired bool              `json:"consent_required,omitempty"`
}

type widgetOrderRequest struct {
	Widgets   []string `json:"widgets,omitempty"`
	Widget    string   `json:"widget,omitempty"`
	Direction string   `json:"direction,omitempty"`
}

type widgetOrderResponse struct {
	Widgets         []string `json:"widgets"`
	ConsentRequired bool     `json:"consent_required,omitempty"`
}

type routeAPIResponse[T any] struct {
	OK                   bool                   `json:"ok"`
	Data                 T                      `json:"data,omitempty"`
	Error                string                 `json:"error,omitempty"`
	Message              string                 `json:"message,omitempty"`
	Details              map[string]interface{} `json:"details,omitempty"`
	Pagination           *Pagination            `json:"pagination,omitempty"`
	Meta                 *APIMeta               `json:"meta,omitempty"`
	Debug                map[string]any         `json:"_debug,omitempty" dev_only:"true"`
	debugContextProvided bool
}

func (response *APIResponse) setDebugErrorContext(status int, debugEnabled bool) {
	if !debugEnabled || status < http.StatusBadRequest {
		response.Debug = nil
		return
	}
	if response.debugContextProvided {
		return
	}
	response.Debug = map[string]any{
		"error_code":  response.Error,
		"http_status": status,
	}
	response.debugContextProvided = true
}

func (response *routeAPIResponse[T]) setDebugErrorContext(status int, debugEnabled bool) {
	if !debugEnabled || status < http.StatusBadRequest {
		response.Debug = nil
		return
	}
	if response.debugContextProvided {
		return
	}
	response.Debug = map[string]any{
		"error_code":  response.Error,
		"http_status": status,
	}
	response.debugContextProvided = true
}

func decodeQueryModel(r *http.Request, target any) {
	value := reflect.ValueOf(target)
	if value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return
	}
	value = value.Elem()
	typeOf := value.Type()
	query := r.URL.Query()
	for index := 0; index < value.NumField(); index++ {
		field := typeOf.Field(index)
		name := strings.Split(field.Tag.Get("query"), ",")[0]
		if name == "" {
			continue
		}
		values, exists := query[name]
		if !exists || len(values) == 0 {
			continue
		}
		destination := value.Field(index)
		if !destination.CanSet() {
			continue
		}
		if destination.Kind() == reflect.Pointer && destination.Type().Elem().Kind() == reflect.Int {
			parsed, err := strconv.Atoi(strings.TrimSpace(values[len(values)-1]))
			if err != nil {
				parsed = -1
			}
			pointer := reflect.New(destination.Type().Elem())
			pointer.Elem().SetInt(int64(parsed))
			destination.Set(pointer)
			continue
		}
		switch destination.Kind() {
		case reflect.String:
			destination.SetString(strings.TrimSpace(values[len(values)-1]))
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			parsed, err := strconv.ParseInt(strings.TrimSpace(values[len(values)-1]), 10, destination.Type().Bits())
			if err == nil {
				destination.SetInt(parsed)
			}
		case reflect.Slice:
			if destination.Type().Elem().Kind() != reflect.String {
				continue
			}
			items := make([]string, 0, len(values))
			for _, raw := range values {
				for _, item := range strings.Split(raw, ",") {
					item = strings.TrimSpace(item)
					if item != "" {
						items = append(items, item)
					}
				}
			}
			destination.Set(reflect.ValueOf(items))
		}
	}
}

func routePathParam(r *http.Request, name string) string {
	if value := swagger.BoundPathParam(r, name); value != "" {
		return value
	}
	return chi.URLParam(r, name)
}

type emptyRoutePath struct{}

type cliBinaryPath struct {
	Filename string `path:"filename" required:"true" description:"Published scourli-cli platform filename"`
}

type enginePath struct {
	EngineID string `path:"engine_id" required:"true" description:"Engine identifier" example:"duckduckgo"`
}

type tokenPath struct {
	Token string `path:"token" required:"true" description:"Alert manage or RSS token"`
}

type ownerTokenIDPath struct {
	ID string `path:"token_id" required:"true" format:"uuid" description:"UUIDv7 token identifier"`
}

type widgetPath struct {
	WidgetID string `path:"widget_id" required:"true" description:"Widget identifier" example:"weather"`
}

type directAnswerPath struct {
	Type string `path:"type" required:"true" description:"Answer type"`
	Term string `path:"term" required:"true" description:"Term to look up"`
}
