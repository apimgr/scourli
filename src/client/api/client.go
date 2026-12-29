package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	searchapi "github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/common/closeutil"
	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/urlutil"
	"github.com/apimgr/scourli/src/common/version"
)

// Sentinel errors used by callers (see cmd.ExitCodeForError) to select the
// CLI process exit code. Per AI.md PART 32 Exit Codes table.
var (
	// ErrConnection indicates the client could not reach the server (exit 69).
	ErrConnection error = catalogError{key: "client.api.connection_failed", fallback: "Cannot connect to the server."}
	// ErrAuthentication indicates the server rejected the credentials (exit 77).
	ErrAuthentication error = catalogError{key: "client.api.authentication_failed", fallback: "Authentication failed."}
	// ErrNotFound indicates the requested resource does not exist (exit 66).
	ErrNotFound error = catalogError{key: "client.api.resource_not_found", fallback: "The requested resource was not found."}
	// ErrInvalidInput indicates that the server rejected a value as invalid (exit 65).
	ErrInvalidInput error = catalogError{key: "client.api.invalid_input", fallback: "The server rejected the input."}
	// ErrInvalidServerURL indicates a malformed server address.
	ErrInvalidServerURL error = catalogError{key: "client.api.invalid_server_url", fallback: "The server URL is invalid."}
	// ErrWrongServer indicates the autodiscovery identity does not match this project.
	ErrWrongServer error = catalogError{key: "client.api.server_mismatch", fallback: "The server did not identify as this project."}
)

type catalogError struct {
	key      string
	fallback string
}

func (err catalogError) Error() string {
	message := i18n.T(apiLanguage(), err.key)
	if message == err.key || message == "" {
		return err.fallback
	}
	return message
}

type responseDiagnostic struct {
	message string
	cause   error
}

func (err responseDiagnostic) Error() string { return err.message }
func (err responseDiagnostic) Unwrap() error { return err.cause }

func apiDiagnostic(key string, cause error) error {
	message := i18n.T(apiLanguage(), key)
	if message == key || message == "" {
		message = "The server returned an invalid response."
	}
	return responseDiagnostic{message: message, cause: cause}
}

type httpResponseError struct {
	formatted string
	message   string
}

func (err httpResponseError) Error() string { return err.formatted }

func (err httpResponseError) ServerMessage() string { return err.message }

// ErrorMessage returns the server-provided API message when one is available.
// Other errors retain their existing localized error text.
func ErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	var response interface{ ServerMessage() string }
	if errors.As(err, &response) {
		if message := strings.TrimSpace(response.ServerMessage()); message != "" {
			return message
		}
	}
	return err.Error()
}

func apiHTTPError(status int, body []byte) error {
	var response struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		response.Message = ""
	}
	response.Message = strings.TrimSpace(response.Message)
	var formatted string
	if response.Message == "" {
		formatted = i18n.Tf(apiLanguage(), "client.api.http_status", "status", status)
	} else {
		formatted = i18n.Tf(apiLanguage(), "client.api.http_error", "status", status, "message", response.Message)
	}
	return httpResponseError{formatted: formatted, message: response.Message}
}

func apiLanguage() string {
	manager, err := i18n.CachedDefaultManager()
	if err != nil || manager == nil {
		return "en"
	}
	return manager.ResolveSupportedLanguage(acceptLanguage())
}

// ProjectName is set at build time - used for User-Agent
var ProjectName = "scourli"

// Version is set at build time
var Version = "dev"

// Client is the API client for the Scourli server.
// The single-server client follows AI.md's single-instance deployment model; it has no cluster failover.
type Client struct {
	BaseURL    string
	Token      string
	APIVersion string
	// Per AI.md PART 32: --user flag for user/org context
	UserContext   string
	HTTPClient    *http.Client
	responseCache ResponseCache
	// Debug enables verbose request/response tracing to stderr.
	// Per AI.md PART 32 debug-mode example: log.Printf-style diagnostics.
	Debug bool
}

// ResponseCache stores only public, successful GET responses for reuse by CLI requests.
type ResponseCache interface {
	GetCLIResponseCache(key string) ([]byte, bool)
	StoreCLIResponseCache(key string, data []byte)
	StoreCLIResponseCacheWithTTL(key string, data []byte, ttl time.Duration)
	Clear()
}

// SetResponseCache attaches the user-scoped CLI cache to this client.
func (c *Client) SetResponseCache(cache ResponseCache) {
	c.responseCache = cache
}

// NewClient creates a new API client
func NewClient(baseURL, token string, timeout int) *Client {
	return NewClientWithRetry(baseURL, token, timeout, 3, time.Second)
}

// NewClientWithRetry creates an API client using the configured retry policy.
func NewClientWithRetry(baseURL, token string, timeout, retries int, retryDelay time.Duration) *Client {
	return &Client{
		BaseURL:    baseURL,
		Token:      token,
		APIVersion: searchapi.APIVersion,
		HTTPClient: commonhttputil.RetryingClientWithPolicy(&http.Client{
			Timeout: time.Duration(timeout) * time.Second,
		}, retries, retryDelay, 0),
	}
}

func (c *Client) apiPrefix() string {
	if c != nil && strings.TrimSpace(c.APIVersion) != "" {
		return "/api/" + version.NormalizeAPIVersion(c.APIVersion)
	}
	return searchapi.APIPrefix
}

// NormalizeServerURL validates and normalizes a CLI server address.
func NormalizeServerURL(value string) (string, error) {
	address := strings.TrimSpace(value)
	if address == "" {
		return "", ErrInvalidServerURL
	}
	urlText := address
	if !strings.Contains(urlText, "://") {
		urlText = "https://" + urlText
	}
	parsed, err := url.Parse(urlText)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidServerURL, err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", ErrInvalidServerURL
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

// SearchResult represents a search result
type SearchResult struct {
	Title       string  `json:"title"`
	URL         string  `json:"url"`
	Description string  `json:"description"`
	Engine      string  `json:"engine"`
	Score       float64 `json:"score"`
	Category    string  `json:"category"`
	Thumbnail   string  `json:"thumbnail,omitempty"`
	Domain      string  `json:"domain,omitempty"`
}

// SearchPagination represents pagination info per AI.md PART 14
type SearchPagination struct {
	Page  int `json:"page"`
	Limit int `json:"limit"`
	Total int `json:"total"`
	Pages int `json:"pages"`
}

// SearchResponse represents the API search response per AI.md PART 14
type SearchResponse struct {
	Query      string           `json:"query"`
	Category   string           `json:"category"`
	Results    []SearchResult   `json:"results"`
	Pagination SearchPagination `json:"pagination"`
	SearchTime float64          `json:"search_time_ms"`
	Engines    []string         `json:"engines_used"`
}

// SearchOptions contains the query and filters accepted by the search API.
type SearchOptions struct {
	Query      string
	Category   string
	Page       int
	Limit      int
	SafeSearch *int
	TimeRange  string
	TimeFrom   string
	TimeTo     string
	Region     string
	Engines    []string
	Language   string
}

// apiResponse wraps API responses with ok and data fields
type apiResponse struct {
	OK      bool            `json:"ok"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
	Message string          `json:"message"`
}

// HealthResponse represents health check response
type HealthResponse struct {
	Project        HealthProject          `json:"project,omitempty"`
	Status         string                 `json:"status"`
	Version        string                 `json:"version,omitempty"`
	GoVersion      string                 `json:"go_version,omitempty"`
	Mode           string                 `json:"mode,omitempty"`
	Uptime         string                 `json:"uptime,omitempty"`
	Timestamp      string                 `json:"timestamp,omitempty"`
	Build          *BuildInfo             `json:"build,omitempty"`
	Features       map[string]interface{} `json:"features,omitempty"`
	Checks         map[string]interface{} `json:"checks,omitempty"`
	Stats          *HealthStats           `json:"stats,omitempty"`
	PendingRestart bool                   `json:"pending_restart,omitempty"`
	RestartReason  []string               `json:"restart_reason,omitempty"`
}

// SourceFailure is an operator-visible remote data source failure.
type SourceFailure struct {
	SourceID   string    `json:"source_id"`
	Kind       string    `json:"kind"`
	Status     int       `json:"status,omitempty"`
	URL        string    `json:"url,omitempty"`
	Reason     string    `json:"reason"`
	DetectedAt time.Time `json:"detected_at"`
}

type HealthProject struct {
	Name        string `json:"name"`
	Tagline     string `json:"tagline"`
	Description string `json:"description"`
}

// BuildInfo represents build information
type BuildInfo struct {
	Commit string `json:"commit"`
	Date   string `json:"date"`
}

// HealthStats represents health statistics
type HealthStats struct {
	RequestsTotal     int64 `json:"requests_total"`
	Requests24h       int64 `json:"requests_24h"`
	ActiveConnections int   `json:"active_connections"`
}

// EngineStatus represents engine status information from /api/{api_version}/engines
type EngineStatus struct {
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	Enabled     bool                   `json:"enabled"`
	Priority    int                    `json:"priority"`
	Categories  []string               `json:"categories"`
	Description string                 `json:"description,omitempty"`
	Homepage    string                 `json:"homepage,omitempty"`
	Health      map[string]interface{} `json:"health,omitempty"`
}

// Category represents a search category from /api/{api_version}/categories
type Category struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
}

// Bang represents a bang search shortcut from /api/{api_version}/bangs
type Bang struct {
	Shortcut    string   `json:"shortcut"`
	Name        string   `json:"name"`
	URL         string   `json:"url"`
	Category    string   `json:"category"`
	Description string   `json:"description,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
}

// Widget represents a widget definition from /api/{api_version}/widgets
type Widget struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon"`
	Category    string `json:"category"`
	Order       int    `json:"order"`
}

// WidgetData represents data returned by a specific widget from /api/{api_version}/widgets/{name}
type WidgetData struct {
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data,omitempty"`
	UpdatedAt string          `json:"updated_at"`
	Error     string          `json:"error,omitempty"`
}

// InstantAnswer represents an instant answer response from /api/{api_version}/instant
type InstantAnswer struct {
	Query   string                 `json:"query"`
	Type    string                 `json:"type,omitempty"`
	Title   string                 `json:"title,omitempty"`
	Content string                 `json:"content,omitempty"`
	Data    map[string]interface{} `json:"data,omitempty"`
	Source  string                 `json:"source,omitempty"`
	Found   bool                   `json:"found"`
}

// DirectAnswer represents a direct answer response from /api/{api_version}/direct/{slug}
type DirectAnswer struct {
	Type        string                 `json:"type"`
	Term        string                 `json:"term"`
	Title       string                 `json:"title"`
	Description string                 `json:"description,omitempty"`
	Content     string                 `json:"content"`
	Data        map[string]interface{} `json:"data,omitempty"`
	Source      string                 `json:"source,omitempty"`
	SourceURL   string                 `json:"source_url,omitempty"`
	Found       bool                   `json:"found"`
}

// Preferences represents the current guest preference state from the API.
type Preferences struct {
	Theme string            `json:"theme"`
	Lang  string            `json:"lang"`
	Prefs map[string]string `json:"prefs"`
}

// PreferencesSyncExport is the stateless, portable guest preference export.
type PreferencesSyncExport struct {
	Theme string            `json:"theme"`
	Lang  string            `json:"lang"`
	Prefs map[string]string `json:"prefs"`
	URL   string            `json:"url"`
	Code  string            `json:"code"`
}

// PreferencesSyncImport reports which imported values the server accepted.
type PreferencesSyncImport struct {
	Theme           string            `json:"theme"`
	Lang            string            `json:"lang"`
	Prefs           map[string]string `json:"prefs"`
	Applied         []string          `json:"applied"`
	Ignored         []string          `json:"ignored"`
	ConsentRequired bool              `json:"consent_required,omitempty"`
}

// WidgetOrder represents this device's ordered homepage widget selection.
type WidgetOrder struct {
	Widgets         []string `json:"widgets"`
	ConsentRequired bool     `json:"consent_required,omitempty"`
}

// WidgetOrderUpdate describes a complete order or a directional move.
type WidgetOrderUpdate struct {
	Widgets   []string `json:"widgets,omitempty"`
	Widget    string   `json:"widget,omitempty"`
	Direction string   `json:"direction,omitempty"`
}

// Alert represents a search alert with management metadata from /api/{api_version}/alerts
type Alert struct {
	// Core alert data nested under "alert" key in the API response
	AlertData   map[string]interface{} `json:"alert,omitempty"`
	OwnerToken  string                 `json:"owner_token,omitempty"`
	ManageToken string                 `json:"manage_token,omitempty"`
	ManageURL   string                 `json:"manage_url,omitempty"`
	RSSToken    string                 `json:"rss_token,omitempty"`
	RSSURL      string                 `json:"rss_url,omitempty"`
}

// AlertSummary is one alert returned by the operator-only collection endpoint.
type AlertSummary struct {
	ID             string     `json:"id"`
	Email          string     `json:"email,omitempty"`
	Query          string     `json:"query"`
	Category       string     `json:"category"`
	Language       string     `json:"language"`
	Region         string     `json:"region"`
	Engines        []string   `json:"engines"`
	SafeSearch     int        `json:"safe_search"`
	Frequency      string     `json:"frequency"`
	DeliverEmail   bool       `json:"deliver_email"`
	DeliverRSS     bool       `json:"deliver_rss"`
	DeliverWebhook bool       `json:"deliver_webhook"`
	WebhookURL     string     `json:"webhook_url,omitempty"`
	Status         string     `json:"status"`
	LastCheckedAt  *time.Time `json:"last_checked_at,omitempty"`
	LastSentAt     *time.Time `json:"last_sent_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	PausedAt       *time.Time `json:"paused_at,omitempty"`
}

// CreateAlertRequest represents a request to create a search alert via POST /api/{api_version}/alerts
type CreateAlertRequest struct {
	Query          string   `json:"query"`
	Category       string   `json:"category"`
	Language       string   `json:"language"`
	Region         string   `json:"region"`
	Engines        []string `json:"engines"`
	SafeSearch     int      `json:"safe_search"`
	Frequency      string   `json:"frequency"`
	Email          string   `json:"email"`
	DeliverEmail   string   `json:"deliver_email"`
	DeliverRSS     string   `json:"deliver_rss"`
	DeliverWebhook string   `json:"deliver_webhook"`
	WebhookURL     string   `json:"webhook_url,omitempty"`
}

// UpdateAlertRequest represents a request to update a search alert via PATCH /api/{api_version}/alerts/{token}
type UpdateAlertRequest struct {
	Query          string   `json:"query"`
	Category       string   `json:"category"`
	Language       string   `json:"language"`
	Region         string   `json:"region"`
	Engines        []string `json:"engines"`
	Frequency      string   `json:"frequency"`
	SafeSearch     int      `json:"safe_search"`
	DeliverEmail   string   `json:"deliver_email"`
	DeliverRSS     string   `json:"deliver_rss"`
	DeliverWebhook string   `json:"deliver_webhook"`
	WebhookURL     string   `json:"webhook_url,omitempty"`
}

// Search performs a search query
func (c *Client) Search(query string, page, perPage int) (*SearchResponse, error) {
	return c.SearchWithOptions(SearchOptions{Query: query, Page: page, Limit: perPage})
}

// SearchWithOptions performs a search with all supported filters.
func (c *Client) SearchWithOptions(options SearchOptions) (*SearchResponse, error) {
	params := map[string]string{"q": options.Query}
	if options.Category != "" {
		params["category"] = options.Category
	}
	if options.Page > 0 {
		params["page"] = strconv.Itoa(options.Page)
	}
	if options.Limit > 0 {
		params["limit"] = strconv.Itoa(options.Limit)
	}
	if options.SafeSearch != nil {
		params["safe_search"] = strconv.Itoa(*options.SafeSearch)
	}
	if options.TimeRange != "" {
		params["time_range"] = options.TimeRange
	}
	if options.TimeFrom != "" {
		params["time_from"] = options.TimeFrom
	}
	if options.TimeTo != "" {
		params["time_to"] = options.TimeTo
	}
	if options.Region != "" {
		params["region"] = options.Region
	}
	if len(options.Engines) > 0 {
		params["engines"] = strings.Join(options.Engines, ",")
	}
	if options.Language != "" {
		params["lang"] = options.Language
	}
	searchURL := urlutil.BuildAPIURL("", c.apiPrefix()+"/search", nil, params)
	resp, err := c.get(searchURL)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	// API returns {"ok": true, "data": {...}} - unwrap the data field
	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	if !apiResp.OK {
		return nil, apiDiagnostic("client.api.server_error", nil)
	}

	var result SearchResponse
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// Health checks server health using the canonical /server/healthz endpoint per AI.md PART 13
func (c *Client) Health() (*HealthResponse, error) {
	resp, err := c.get(c.apiPrefix() + "/server/healthz")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var raw json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var envelope apiResponse
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	if len(envelope.Data) > 0 {
		var result HealthResponse
		if err := json.Unmarshal(envelope.Data, &result); err != nil {
			return nil, apiDiagnostic("client.api.invalid_response", err)
		}
		return &result, nil
	}

	var result HealthResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// SourceFailures returns the sanitized source failure details for operators.
func (c *Client) SourceFailures() ([]SourceFailure, error) {
	resp, err := c.get(c.apiPrefix() + "/server/source-details")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var envelope apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	if !envelope.OK {
		return nil, apiDiagnostic("client.api.server_error", nil)
	}
	var failures []SourceFailure
	if err := json.Unmarshal(envelope.Data, &failures); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return failures, nil
}

// GetVersion returns server version info
func (c *Client) GetVersion() (string, error) {
	health, err := c.Health()
	if err != nil {
		return "", err
	}
	return health.Version, nil
}

func (c *Client) CheckAuth() (string, error) {
	resp, err := c.get(c.apiPrefix() + "/server/auth/check")
	if err != nil {
		return "", err
	}
	defer closeutil.Close(resp.Body)
	if resp.StatusCode == http.StatusUnauthorized {
		return "", ErrAuthentication
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", apiDiagnostic("client.api.invalid_response", nil)
	}
	var result struct {
		Data struct {
			Kind string `json:"kind"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", apiDiagnostic("client.api.invalid_response", err)
	}
	if result.Data.Kind == "" {
		return "", apiDiagnostic("client.api.invalid_response", nil)
	}
	return result.Data.Kind, nil
}

// GetRelatedSearches returns related search suggestions from GET /api/{api_version}/search/related
func (c *Client) GetRelatedSearches(query string) ([]string, error) {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/search/related", nil, map[string]string{"q": query})
	resp, err := c.get(path)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var relatedData struct {
		Suggestions []string `json:"suggestions"`
	}
	if err := json.Unmarshal(apiResp.Data, &relatedData); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return relatedData.Suggestions, nil
}

// GetAutocomplete returns autocomplete suggestions from GET /api/{api_version}/autocomplete
func (c *Client) GetAutocomplete(query string) ([]string, error) {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/autocomplete", nil, map[string]string{"q": query})
	resp, err := c.get(path)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var suggestions []string
	if err := json.Unmarshal(apiResp.Data, &suggestions); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return suggestions, nil
}

// GetEngines returns all search engine statuses from GET /api/{api_version}/engines
func (c *Client) GetEngines() ([]EngineStatus, error) {
	resp, err := c.get(c.apiPrefix() + "/engines")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var engines []EngineStatus
	if err := json.Unmarshal(apiResp.Data, &engines); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return engines, nil
}

// GetEngineByID returns status information for a specific engine from GET /api/{api_version}/engines/{id}
func (c *Client) GetEngineByID(id string) (*EngineStatus, error) {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/engines/{id}", map[string]string{"id": id}, nil)
	resp, err := c.get(path)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var engine EngineStatus
	if err := json.Unmarshal(apiResp.Data, &engine); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &engine, nil
}

// GetCategories returns all search categories from GET /api/{api_version}/categories
func (c *Client) GetCategories() ([]Category, error) {
	resp, err := c.get(c.apiPrefix() + "/categories")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var categories []Category
	if err := json.Unmarshal(apiResp.Data, &categories); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return categories, nil
}

// GetBangs returns available bang shortcuts from GET /api/{api_version}/bangs
func (c *Client) GetBangs() ([]Bang, error) {
	resp, err := c.get(c.apiPrefix() + "/bangs")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var bangsData struct {
		Bangs []Bang `json:"bangs"`
	}
	if err := json.Unmarshal(apiResp.Data, &bangsData); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return bangsData.Bangs, nil
}

// GetWidgets returns available widget definitions from GET /api/{api_version}/widgets
func (c *Client) GetWidgets() ([]Widget, error) {
	resp, err := c.get(c.apiPrefix() + "/widgets")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var widgetsData struct {
		Widgets []Widget `json:"widgets"`
	}
	if err := json.Unmarshal(apiResp.Data, &widgetsData); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return widgetsData.Widgets, nil
}

// GetWidgetData fetches data for a specific widget from GET /api/{api_version}/widgets/{name}
func (c *Client) GetWidgetData(name string, params url.Values) (*WidgetData, error) {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/widgets/{name}", map[string]string{"name": name}, nil)
	if len(params) > 0 {
		path += "?" + params.Encode()
	}

	resp, err := c.get(path)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var result WidgetData
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// GetInstantAnswer fetches an instant answer for a query from GET /api/{api_version}/instant
func (c *Client) GetInstantAnswer(query string) (*InstantAnswer, error) {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/instant", nil, map[string]string{"q": query})
	resp, err := c.get(path)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var result InstantAnswer
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// GetDirectAnswer fetches a direct answer for a slug from GET /api/{api_version}/direct/{slug}
func (c *Client) GetDirectAnswer(slug string) (*DirectAnswer, error) {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/direct/{slug}", map[string]string{"slug": slug}, nil)
	resp, err := c.get(path)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var result DirectAnswer
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// GetPreferences returns the current guest preference state.
func (c *Client) GetPreferences() (*Preferences, error) {
	resp, err := c.get(c.apiPrefix() + "/server/preferences")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var result Preferences
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// ExportPreferences creates a portable preference code and URL.
func (c *Client) ExportPreferences() (*PreferencesSyncExport, error) {
	resp, err := c.get(c.apiPrefix() + "/server/preferences/sync")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)
	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	var result PreferencesSyncExport
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// ImportPreferences submits portable preference data. The API sets cookies
// only when this request carries the browser's accepted Preferences consent.
func (c *Client) ImportPreferences(code string) (*PreferencesSyncImport, error) {
	query := url.Values{"code": []string{code}}
	resp, err := c.get(c.apiPrefix() + "/server/preferences/sync/import?" + query.Encode())
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)
	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	var result PreferencesSyncImport
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// GetWidgetOrder returns this device's effective homepage widget order.
func (c *Client) GetWidgetOrder() (*WidgetOrder, error) {
	resp, err := c.get(c.apiPrefix() + "/server/preferences/widgets")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	var result WidgetOrder
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// UpdateWidgetOrder submits an order change. Cookie consent is still enforced
// by the server, which reports consent_required when it blocks the write.
func (c *Client) UpdateWidgetOrder(update WidgetOrderUpdate) (*WidgetOrder, error) {
	resp, err := c.doRequest(http.MethodPost, c.apiPrefix()+"/server/preferences/widgets", update)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	var result WidgetOrder
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// CreateAlert creates a new search alert via POST /api/{api_version}/alerts
func (c *Client) CreateAlert(req *CreateAlertRequest) (*Alert, error) {
	resp, err := c.doRequest("POST", c.apiPrefix()+"/alerts", req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var result Alert
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// ListAlerts returns all search alerts using operator authentication.
func (c *Client) ListAlerts() ([]AlertSummary, error) {
	resp, err := c.get(c.apiPrefix() + "/alerts")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var envelope apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	if !envelope.OK {
		return nil, apiDiagnostic("client.api.server_error", nil)
	}
	var response struct {
		Alerts []AlertSummary `json:"alerts"`
	}
	if err := json.Unmarshal(envelope.Data, &response); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return response.Alerts, nil
}

// GetAlert retrieves a search alert by manage token via GET /api/{api_version}/alerts/{manageToken}
func (c *Client) GetAlert(manageToken string) (*Alert, error) {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/alerts/{token}", map[string]string{"token": manageToken}, nil)
	resp, err := c.get(path)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var result Alert
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// GetAlertRSS retrieves a private alert feed by its RSS token.
func (c *Client) GetAlertRSS(rssToken string) ([]byte, error) {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/alerts/{token}/rss", map[string]string{"token": rssToken}, nil)
	resp, err := c.doRequestWithAccept("GET", path, nil, "application/rss+xml")
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	feed, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return feed, nil
}

// UpdateAlert updates a search alert by manage token via PATCH /api/{api_version}/alerts/{manageToken}
func (c *Client) UpdateAlert(manageToken string, req *UpdateAlertRequest) (*Alert, error) {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/alerts/{token}", map[string]string{"token": manageToken}, nil)
	resp, err := c.doRequest("PATCH", path, req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var apiResp apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	var result Alert
	if err := json.Unmarshal(apiResp.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	return &result, nil
}

// DeleteAlert deletes a search alert by manage token via DELETE /api/{api_version}/alerts/{manageToken}
func (c *Client) DeleteAlert(manageToken string) error {
	path := urlutil.BuildAPIURL("", c.apiPrefix()+"/alerts/{token}", map[string]string{"token": manageToken}, nil)
	resp, err := c.doRequest("DELETE", path, nil)
	if err != nil {
		return err
	}
	defer closeutil.Close(resp.Body)
	return nil
}

// GetMetrics returns Prometheus-format metrics text from the versioned API (requires operator token).
func (c *Client) GetMetrics() (string, error) {
	resp, err := c.get(c.apiPrefix() + "/server/metrics")
	if err != nil {
		return "", err
	}
	defer closeutil.Close(resp.Body)

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", apiDiagnostic("client.api.invalid_response", err)
	}
	return string(body), nil
}

// SetUserContext sets the user or org context for API requests
// Per AI.md PART 32 Client Flag Reference: --user supplies user or organization context.
// @name = force user context
// +name = force org context
// name = auto-detect
func (c *Client) SetUserContext(ctx string) {
	c.UserContext = ctx
}

// SetDebug enables or disables verbose request/response tracing to stderr.
// Per AI.md PART 32: debug mode mirrors the TUI's log.Printf diagnostic pattern.
func (c *Client) SetDebug(debug bool) {
	c.Debug = debug
}

// CLIBinaryInfo holds the version and SHA-256 checksum for a CLI binary platform.
// Per AI.md PART 32: cli_versions in autodiscover response, keyed by "{os}-{arch}".
type CLIBinaryInfo struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// AutodiscoverResponse represents /api/autodiscover response.
// Per AI.md PART 32: includes cli_versions and cli_min_version for auto-update checks.
type AutodiscoverResponse struct {
	Name          string                   `json:"name"`
	Version       string                   `json:"version"`
	API           AutodiscoverAPIInfo      `json:"api"`
	URLs          []string                 `json:"urls"`
	Onion         string                   `json:"onion,omitempty"`
	I2P           string                   `json:"i2p,omitempty"`
	CLIVersions   map[string]CLIBinaryInfo `json:"cli_versions"`
	CLIMinVersion string                   `json:"cli_min_version"`
}

// AutodiscoverAPIInfo describes the API version prefix served by the server.
type AutodiscoverAPIInfo struct {
	CurrentVersion string `json:"current_version"`
}

// Autodiscover fetches server settings from /api/autodiscover.
// Per AI.md PART 32: Non-versioned autodiscover endpoint.
func (c *Client) Autodiscover() (*AutodiscoverResponse, error) {
	resp, err := c.doRequest("GET", "/api/autodiscover", nil)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)

	var envelope apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}
	if !envelope.OK {
		return nil, fmt.Errorf("%s: %s: %s", i18n.T(apiLanguage(), "client.api.server_error"), envelope.Error, envelope.Message)
	}
	var result AutodiscoverResponse
	if err := json.Unmarshal(envelope.Data, &result); err != nil {
		return nil, apiDiagnostic("client.api.invalid_response", err)
	}

	return &result, nil
}

// VerifyProjectServer confirms this URL serves the expected project.
func (c *Client) VerifyProjectServer() (*AutodiscoverResponse, error) {
	verificationClient := *c
	verificationClient.Token = ""
	result, err := verificationClient.Autodiscover()
	if err != nil {
		return nil, err
	}
	if result.Name != ProjectName {
		return nil, ErrWrongServer
	}
	return result, nil
}

// CurrentPlatform returns the "{os}-{arch}" key used in autodiscover cli_versions.
// Per AI.md PART 32: keys are "{os}-{arch}" e.g. "linux-amd64".
func CurrentPlatform() string {
	return runtime.GOOS + "-" + runtime.GOARCH
}

// get performs a GET request to the primary server.
// This single-instance deployment has no cluster failover.
func (c *Client) get(path string) (*http.Response, error) {
	return c.doRequest("GET", path, nil)
}

// acceptLanguage resolves the Accept-Language header from the --lang flag as
// the POSIX locale environment.
// It normalizes locale strings such as "en_US.UTF-8" to the BCP 47 form "en-US"
// and returns "" when no usable language is set.
func acceptLanguage() string {
	for _, key := range []string{"LC_ALL", "LANG"} {
		v := strings.TrimSpace(os.Getenv(key))
		if v == "" || v == "C" || v == "POSIX" {
			continue
		}
		if i := strings.IndexByte(v, '.'); i >= 0 {
			v = v[:i]
		}
		if i := strings.IndexByte(v, '@'); i >= 0 {
			v = v[:i]
		}
		if v == "" {
			continue
		}
		return strings.ReplaceAll(v, "_", "-")
	}
	return ""
}

// doRequest performs an HTTP request to the primary server (BaseURL).
func (c *Client) doRequest(method, path string, body interface{}) (*http.Response, error) {
	return c.doRequestWithAccept(method, path, body, "application/json")
}

func (c *Client) doRequestWithAccept(method, path string, body interface{}, accept string) (*http.Response, error) {
	var bodyReader io.Reader
	if body != nil {
		bodyBytes, err := json.Marshal(body)
		if err != nil {
			return nil, apiDiagnostic("client.api.request_failed", err)
		}
		bodyReader = strings.NewReader(string(bodyBytes))
	}

	requestURL := urlutil.BuildAPIURL(c.BaseURL, path, nil, nil)
	if requestURL == "" {
		return nil, apiDiagnostic("client.api.request_failed", ErrInvalidServerURL)
	}
	req, err := http.NewRequest(method, requestURL, bodyReader)
	if err != nil {
		return nil, apiDiagnostic("client.api.request_failed", err)
	}

	// Fixed User-Agent per AI.md PART 32
	req.Header.Set("User-Agent", fmt.Sprintf("%s-cli/%s", ProjectName, Version))
	req.Header.Set("Accept", accept)
	// Per AI.md PART 32 / PART 30: forward the caller's language preference so
	// the server localizes responses to the same language the CLI renders in.
	if lang := acceptLanguage(); lang != "" {
		req.Header.Set("Accept-Language", lang)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	cacheKey := responseCacheKey(req)
	cacheAllowed := c.responseCache != nil && responseCacheRequestAllowed(req) && !c.clientWillSendCookies(req)
	if method == http.MethodGet && cacheAllowed {
		if cachedBody, found := c.responseCache.GetCLIResponseCache(cacheKey); found {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     http.StatusText(http.StatusOK),
				Header:     http.Header{"Cache-Control": []string{"public"}},
				Body:       io.NopCloser(bytes.NewReader(cachedBody)),
				Request:    req,
			}, nil
		}
	}

	if c.Debug {
		log.Printf("debug: request %s %s", method, debugRequestURL(req.URL))
	}

	start := time.Now()
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		if c.Debug {
			log.Printf("debug: request %s %s failed after %s: %v", method, debugRequestURL(req.URL), time.Since(start), err)
		}
		return nil, fmt.Errorf("%w", ErrConnection)
	}

	if c.Debug {
		log.Printf("debug: response %s %s -> %d in %s", method, debugRequestURL(req.URL), resp.StatusCode, time.Since(start))
	}

	if resp.StatusCode >= 400 {
		bodyData, _ := io.ReadAll(resp.Body)
		closeutil.Close(resp.Body)

		// Map specific HTTP statuses to sentinel errors so callers can
		// derive the correct process exit code per AI.md PART 32.
		var apiErr apiResponse
		if decodeErr := json.Unmarshal(bodyData, &apiErr); decodeErr == nil && apiErr.Error == "VALIDATION_FAILED" {
			return nil, fmt.Errorf("%w: %w", ErrInvalidInput, apiHTTPError(resp.StatusCode, bodyData))
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("%w: %w", ErrAuthentication, apiHTTPError(resp.StatusCode, bodyData))
		case http.StatusNotFound:
			return nil, fmt.Errorf("%w: %w", ErrNotFound, apiHTTPError(resp.StatusCode, bodyData))
		default:
			return nil, apiHTTPError(resp.StatusCode, bodyData)
		}
	}

	if c.responseCache != nil {
		if method != http.MethodGet && resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
			c.responseCache.Clear()
		} else if method == http.MethodGet && cacheAllowed && cacheablePublicResponse(req, resp) {
			responseBody, readErr := io.ReadAll(resp.Body)
			if readErr != nil {
				closeutil.Close(resp.Body)
				return nil, apiDiagnostic("client.api.invalid_response", readErr)
			}
			closeutil.Close(resp.Body)
			resp.Body = io.NopCloser(bytes.NewReader(responseBody))
			if maxAge, found := responseMaxAge(resp.Header); found {
				c.responseCache.StoreCLIResponseCacheWithTTL(cacheKey, responseBody, time.Duration(maxAge)*time.Second)
			} else {
				c.responseCache.StoreCLIResponseCache(cacheKey, responseBody)
			}
		}
	}
	return resp, nil
}

func debugRequestURL(requestURL *url.URL) string {
	if requestURL == nil {
		return ""
	}
	debugURL := *requestURL
	segments := strings.Split(debugURL.EscapedPath(), "/")
	for index := 0; index+1 < len(segments); index++ {
		if strings.EqualFold(segments[index], "alerts") && segments[index+1] != "" {
			segments[index+1] = "redacted"
		}
	}
	debugURL.RawPath = strings.Join(segments, "/")
	if decodedPath, err := url.PathUnescape(debugURL.RawPath); err == nil {
		debugURL.Path = decodedPath
	} else {
		debugURL.RawPath = ""
	}
	return debugURL.String()
}

func responseMaxAge(headers http.Header) (int64, bool) {
	for _, directive := range strings.Split(strings.ToLower(headers.Get("Cache-Control")), ",") {
		name, value, hasValue := strings.Cut(strings.TrimSpace(directive), "=")
		if name != "max-age" || !hasValue {
			continue
		}
		seconds, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(value), `"`), 10, 64)
		maximumSeconds := int64(^uint64(0)>>1) / int64(time.Second)
		if err == nil && seconds >= 0 && seconds <= maximumSeconds {
			return seconds, true
		}
	}
	return 0, false
}

func (c *Client) clientWillSendCookies(request *http.Request) bool {
	if request.Header.Get("Cookie") != "" {
		return true
	}
	return c.HTTPClient != nil && c.HTTPClient.Jar != nil
}

func responseCacheKey(request *http.Request) string {
	canonicalURL := *request.URL
	canonicalURL.RawQuery = canonicalURL.Query().Encode()
	return request.Method + "\n" + canonicalURL.String() + "\n" + request.Header.Get("Accept") + "\n" + request.Header.Get("Accept-Language")
}

func responseCachePathAllowed(path string) bool {
	for _, segment := range strings.Split(strings.ToLower(path), "/") {
		switch segment {
		case "server", "admin", "setup", "preferences", "alerts", "token", "captcha", "owner", "autodiscover":
			return false
		}
	}
	return true
}

func cacheablePublicResponse(request *http.Request, response *http.Response) bool {
	if request.Method != http.MethodGet || !responseCacheRequestAllowed(request) || response.StatusCode != http.StatusOK {
		return false
	}
	if len(response.Header.Values("Set-Cookie")) > 0 {
		return false
	}
	sharedCacheAllowed := false
	for _, directive := range strings.Split(strings.ToLower(response.Header.Get("Cache-Control")), ",") {
		switch strings.TrimSpace(directive) {
		case "public":
			sharedCacheAllowed = true
		case "private", "no-store", "no-cache":
			return false
		}
	}
	return sharedCacheAllowed
}

func responseCacheRequestAllowed(request *http.Request) bool {
	return request.Method == http.MethodGet && request.Header.Get("Authorization") == "" && request.Header.Get("Cookie") == "" && responseCachePathAllowed(request.URL.Path)
}
