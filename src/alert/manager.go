package alert

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/requestid"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/email"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
	"github.com/apimgr/scourli/src/ssl"
)

type Frequency string

const (
	FrequencyImmediate Frequency = "immediate"
	FrequencyDaily     Frequency = "daily"
	FrequencyWeekly    Frequency = "weekly"
)

const (
	StatusPending = "pending"
	StatusActive  = "active"
	StatusPaused  = "paused"
)

var (
	ErrNotFound      = errors.New("alert not found")
	ErrInvalidToken  = errors.New("invalid alert token")
	ErrInvalidInput  = errors.New("invalid alert input")
	ErrEmailRequired = errors.New("email delivery requires SMTP configuration")
)

type Manager struct {
	db           database.Reader
	writer       *database.DB
	serverConfig *config.ServerConfig
	aggregator   *search.Aggregator
	mailer       *email.Mailer
	templates    *email.EmailTemplate
	client       *http.Client
}

type Alert struct {
	ID             string     `json:"id"`
	OwnerID        string     `json:"-"`
	Email          string     `json:"email,omitempty"`
	Query          string     `json:"query"`
	Category       string     `json:"category"`
	Language       string     `json:"language"`
	Region         string     `json:"region"`
	Engines        []string   `json:"engines"`
	SafeSearch     int        `json:"safe_search"`
	Frequency      Frequency  `json:"frequency"`
	DeliverEmail   bool       `json:"deliver_email"`
	DeliverRSS     bool       `json:"deliver_rss"`
	DeliverWebhook bool       `json:"deliver_webhook"`
	WebhookURL     string     `json:"webhook_url,omitempty"`
	Status         string     `json:"status"`
	BaseURL        string     `json:"-"`
	LastCheckedAt  *time.Time `json:"last_checked_at,omitempty"`
	LastSentAt     *time.Time `json:"last_sent_at,omitempty"`
	LastError      string     `json:"last_error,omitempty" sensitive:"true"`
	CreatedFromIP  string     `json:"created_from_ip,omitempty" sensitive:"true"`
	CreatedAt      time.Time  `json:"created_at"`
	PausedAt       *time.Time `json:"paused_at,omitempty"`
}

type AlertResult struct {
	ID                string     `json:"id"`
	Title             string     `json:"title"`
	URL               string     `json:"url"`
	Content           string     `json:"content"`
	Engine            string     `json:"engine"`
	PublishedAt       *time.Time `json:"published_at,omitempty"`
	FirstSeenAt       time.Time  `json:"first_seen_at"`
	NotifiedEmailAt   *time.Time `json:"-" private:"true"`
	NotifiedWebhookAt *time.Time `json:"-" private:"true"`
}

type CreateRequest struct {
	OwnerID        string
	Query          string
	Category       string
	Language       string
	Region         string
	Engines        []string
	SafeSearch     int
	Frequency      Frequency
	Email          string
	DeliverEmail   bool
	DeliverRSS     bool
	DeliverWebhook bool
	WebhookURL     string
	BaseURL        string
	CreatedFromIP  string
}

type CreateResponse struct {
	Alert         *Alert
	ManageToken   string
	RSSToken      string
	WebhookSecret string
}

type UpdateRequest struct {
	Query          string
	Category       string
	Language       string
	Region         string
	Engines        []string
	Frequency      Frequency
	DeliverEmail   bool
	DeliverRSS     bool
	DeliverWebhook bool
	WebhookURL     string
	SafeSearch     int
	Paused         *bool
}

type Feed struct {
	Alert   *Alert
	Items   []AlertResult
	FeedURL string
}

func NewManager(db database.Reader, serverConfig *config.ServerConfig, aggregator *search.Aggregator, mailer *email.Mailer) *Manager {
	return &Manager{
		db:           db,
		serverConfig: serverConfig,
		aggregator:   aggregator,
		mailer:       mailer,
		templates:    email.NewEmailTemplate(),
		client: commonhttputil.RetryingClient(&http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(request *http.Request, via []*http.Request) error {
				if len(via) == 0 || !sameWebhookOrigin(via[0].URL, request.URL) {
					return http.ErrUseLastResponse
				}
				return validateWebhookURL(request.URL.String())
			},
			// SSRF guard: reject connections to internal addresses at dial time,
			// closing the DNS-rebinding gap left by up-front URL validation.
			Transport: &http.Transport{
				DialContext: newWebhookDialContext(),
			},
		}),
	}
}

func NewManagerWithDB(db *database.DB, serverConfig *config.ServerConfig, aggregator *search.Aggregator, mailer *email.Mailer) *Manager {
	manager := NewManager(db.Read(context.Background()), serverConfig, aggregator, mailer)
	manager.writer = db
	return manager
}

func (m *Manager) execWrite(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	if m.writer == nil {
		return nil, errors.New("alert write store unavailable")
	}
	var result sql.Result
	err := m.writer.Write(ctx, func(tx database.Tx) error {
		var err error
		result, err = database.ExecContext(ctx, tx, query, args...)
		return err
	})
	return result, err
}

func (m *Manager) tableName(name string) string {
	if m.writer != nil {
		return database.ServerTableName(m.writer, name)
	}
	return name
}

func (m *Manager) CreateAlert(ctx context.Context, req CreateRequest) (*CreateResponse, error) {
	if m.db == nil {
		return nil, fmt.Errorf("alert storage unavailable")
	}
	var category model.Category
	var err error
	req, category, err = m.prepareCreate(req)
	if err != nil {
		return nil, err
	}
	if err := m.enforceCreateRateLimit(ctx, req.CreatedFromIP); err != nil {
		return nil, err
	}

	alertID, err := randomToken(16)
	if err != nil {
		return nil, err
	}
	manageToken, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	rssToken, err := randomToken(32)
	if err != nil {
		return nil, err
	}

	manageTokenEncrypted, err := encryptAlertToken(manageToken, m.serverConfig.Server.SecretKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt manage token: %w", err)
	}
	rssTokenEncrypted, err := encryptAlertToken(rssToken, m.serverConfig.Server.SecretKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt rss token: %w", err)
	}

	webhookSecretEncrypted := ""
	webhookSecret := ""
	if req.DeliverWebhook {
		webhookSecret, err = randomToken(32)
		if err != nil {
			return nil, err
		}
		webhookSecretEncrypted, err = ssl.EncryptCredentials(map[string]string{"secret": webhookSecret}, m.serverConfig.Server.SecretKey)
		if err != nil {
			return nil, fmt.Errorf("encrypt webhook secret: %w", err)
		}
	}

	now := time.Now().UTC()

	_, err = m.execWrite(ctx, fmt.Sprintf(`
		INSERT INTO %s (
			id, owner_id, email, query, category, language, region, engines_json, safe_search, frequency,
			deliver_email, deliver_rss, deliver_webhook,
			webhook_url, webhook_secret_encrypted,
			status,
			manage_token_hash, rss_token_hash, manage_token_encrypted, rss_token_encrypted, base_url, created_from_ip,
			created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, m.tableName("search_alerts")),
		alertID, req.OwnerID, req.Email, req.Query, category.String(), req.Language, req.Region, marshalAlertEngines(req.Engines), req.SafeSearch, string(req.Frequency),
		boolToInt(req.DeliverEmail), boolToInt(req.DeliverRSS), boolToInt(req.DeliverWebhook),
		req.WebhookURL, webhookSecretEncrypted,
		StatusActive,
		hashTokenHex(manageToken), hashTokenHex(rssToken), manageTokenEncrypted, rssTokenEncrypted, req.BaseURL, req.CreatedFromIP,
		now,
	)
	if err != nil {
		return nil, fmt.Errorf("create alert: %w", err)
	}

	alert := &Alert{
		ID:             alertID,
		OwnerID:        req.OwnerID,
		Email:          req.Email,
		Query:          req.Query,
		Category:       category.String(),
		Language:       req.Language,
		Region:         req.Region,
		Engines:        append([]string(nil), req.Engines...),
		SafeSearch:     req.SafeSearch,
		Frequency:      req.Frequency,
		DeliverEmail:   req.DeliverEmail,
		DeliverRSS:     req.DeliverRSS,
		DeliverWebhook: req.DeliverWebhook,
		WebhookURL:     req.WebhookURL,
		Status:         StatusActive,
		BaseURL:        req.BaseURL,
		CreatedFromIP:  req.CreatedFromIP,
		CreatedAt:      now,
	}

	return &CreateResponse{
		Alert:         alert,
		ManageToken:   manageToken,
		RSSToken:      rssToken,
		WebhookSecret: webhookSecret,
	}, nil
}

// ValidateCreate checks an alert request before allocating an anonymous owner.
func (m *Manager) ValidateCreate(req CreateRequest) error {
	_, _, err := m.prepareCreate(req)
	return err
}

func (m *Manager) prepareCreate(req CreateRequest) (CreateRequest, model.Category, error) {
	var err error
	req.Query = strings.TrimSpace(req.Query)
	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	req.WebhookURL = strings.TrimSpace(req.WebhookURL)
	req.BaseURL = strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")
	if req.BaseURL == "" {
		req.BaseURL = strings.TrimRight(strings.TrimSpace(m.serverConfig.Server.BaseURL), "/")
	}
	// Per AI.md PART 11: privacy — raw IPs must never be persisted.
	// Hash the IP so rate-limit buckets remain functional without storing the address.
	if req.CreatedFromIP != "" {
		h := sha256.Sum256([]byte(req.CreatedFromIP))
		req.CreatedFromIP = fmt.Sprintf("%x", h)
	}

	if req.Query == "" {
		return req, "", fmt.Errorf("%w: query is required", ErrInvalidInput)
	}
	category := model.ParseCategory(req.Category)
	if !category.IsCategoryValid() {
		return req, "", fmt.Errorf("%w: category is invalid", ErrInvalidInput)
	}
	if !isValidFrequency(req.Frequency) {
		req.Frequency = FrequencyDaily
	}
	req.Language = normalizeAlertLanguage(req.Language)
	req.Region = normalizeAlertRegion(req.Region)
	req.Engines, err = m.normalizeAlertEngines(req.Engines)
	if err != nil {
		return req, "", err
	}
	req.SafeSearch = normalizeSafeSearch(req.SafeSearch)
	if !req.DeliverEmail && !req.DeliverRSS && !req.DeliverWebhook {
		return req, "", fmt.Errorf("%w: choose at least one delivery channel", ErrInvalidInput)
	}
	if req.DeliverEmail && (m.mailer == nil || !m.mailer.IsEnabled()) {
		return req, "", ErrEmailRequired
	}
	if req.Email == "" {
		return req, "", fmt.Errorf("%w: email is required", ErrInvalidInput)
	}
	if req.DeliverWebhook {
		if req.WebhookURL == "" {
			return req, "", fmt.Errorf("%w: webhook URL is required", ErrInvalidInput)
		}
		if err := validateWebhookURL(req.WebhookURL); err != nil {
			return req, "", err
		}
	}
	return req, category, nil
}

func (m *Manager) GetByManageToken(ctx context.Context, token string) (*Alert, error) {
	return m.getAlertByTokenHash(ctx, "manage_token_hash", hashTokenHex(token))
}

func (m *Manager) GetByRSSToken(ctx context.Context, token string) (*Alert, error) {
	return m.getAlertByTokenHash(ctx, "rss_token_hash", hashTokenHex(token))
}

func (m *Manager) RSSTokenForManageToken(ctx context.Context, manageToken string) (string, error) {
	alertInfo, err := m.GetByManageToken(ctx, manageToken)
	if err != nil {
		return "", err
	}
	token, err := m.alertToken(ctx, alertInfo.ID, "rss_token_encrypted")
	if err != nil {
		return "", err
	}
	if token == "" {
		return manageToken, nil
	}
	return token, nil
}

func (m *Manager) UpdateAlert(ctx context.Context, manageToken string, req UpdateRequest) (*Alert, error) {
	alert, err := m.GetByManageToken(ctx, manageToken)
	if err != nil {
		return nil, err
	}
	if !isValidFrequency(req.Frequency) {
		req.Frequency = alert.Frequency
	}
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		req.Query = alert.Query
	}
	category := model.ParseCategory(req.Category)
	if strings.TrimSpace(req.Category) == "" {
		category = model.ParseCategory(alert.Category)
	}
	if !category.IsCategoryValid() {
		return nil, fmt.Errorf("%w: category is invalid", ErrInvalidInput)
	}
	req.Language = normalizeAlertLanguage(req.Language)
	req.Region = normalizeAlertRegion(req.Region)
	req.Engines, err = m.normalizeAlertEngines(req.Engines)
	if err != nil {
		return nil, err
	}
	req.SafeSearch = normalizeSafeSearch(req.SafeSearch)
	if req.DeliverEmail && (m.mailer == nil || !m.mailer.IsEnabled()) {
		return nil, ErrEmailRequired
	}
	if !req.DeliverEmail && !req.DeliverRSS && !req.DeliverWebhook {
		return nil, fmt.Errorf("%w: choose at least one delivery channel", ErrInvalidInput)
	}
	if req.DeliverWebhook {
		if req.WebhookURL == "" {
			req.WebhookURL = alert.WebhookURL
		}
		if err := validateWebhookURL(req.WebhookURL); err != nil {
			return nil, err
		}
		if err := m.ensureWebhookSecret(ctx, alert.ID); err != nil {
			return nil, fmt.Errorf("ensure webhook secret: %w", err)
		}
	}
	status := alert.Status
	var pausedAt any
	if alert.PausedAt != nil {
		pausedAt = *alert.PausedAt
	}
	if req.Paused != nil {
		if *req.Paused {
			status = StatusPaused
			pausedAt = time.Now().UTC()
		} else {
			status = StatusActive
			pausedAt = nil
		}
	}

	_, err = m.execWrite(ctx, fmt.Sprintf(`
		UPDATE %s
		SET query = ?, category = ?, language = ?, region = ?, engines_json = ?, frequency = ?, safe_search = ?, deliver_email = ?, deliver_rss = ?, deliver_webhook = ?, webhook_url = ?, status = ?, paused_at = ?
		WHERE manage_token_hash = ?
	`, m.tableName("search_alerts")),
		req.Query, category.String(), req.Language, req.Region, marshalAlertEngines(req.Engines), string(req.Frequency), req.SafeSearch, boolToInt(req.DeliverEmail), boolToInt(req.DeliverRSS), boolToInt(req.DeliverWebhook), req.WebhookURL, status, pausedAt, hashTokenHex(manageToken),
	)
	if err != nil {
		return nil, fmt.Errorf("update alert: %w", err)
	}
	return m.GetByManageToken(ctx, manageToken)
}

func (m *Manager) SetPaused(ctx context.Context, manageToken string, paused bool) error {
	status := StatusActive
	var pausedAt interface{}
	if paused {
		status = StatusPaused
		pausedAt = time.Now().UTC()
	}
	result, err := m.execWrite(ctx, `UPDATE `+m.tableName("search_alerts")+` SET status = ?, paused_at = ? WHERE manage_token_hash = ?`, status, pausedAt, hashTokenHex(manageToken))
	if err != nil {
		return fmt.Errorf("update alert status: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read alert status update result: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (m *Manager) DeleteAlert(ctx context.Context, manageToken string) error {
	result, err := m.execWrite(ctx, `DELETE FROM `+m.tableName("search_alerts")+` WHERE manage_token_hash = ?`, hashTokenHex(manageToken))
	if err != nil {
		return fmt.Errorf("delete alert: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read alert delete result: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (m *Manager) Feed(ctx context.Context, rssToken string, limit int) (*Feed, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	alert, err := m.GetByRSSToken(ctx, rssToken)
	if err != nil {
		return nil, err
	}
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutSimpleQuery, `
		SELECT id, title, url, content, engine, published_at, first_seen_at, notified_email_at, notified_webhook_at
		FROM `+m.tableName("search_alert_results")+`
		WHERE alert_id = ?
		ORDER BY first_seen_at DESC
		LIMIT ?
	`, alert.ID, limit)
	if err != nil {
		return nil, fmt.Errorf("load alert feed: %w", err)
	}
	defer closeutil.Close(rows)

	items := make([]AlertResult, 0, limit)
	for rows.Next() {
		item, err := scanAlertResult(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}

	feedURL := alert.BaseURL + "/alerts/" + rssToken + ".rss"
	return &Feed{Alert: alert, Items: items, FeedURL: feedURL}, nil
}

func (m *Manager) FeedXML(ctx context.Context, rssToken string, limit int) ([]byte, error) {
	feed, err := m.Feed(ctx, rssToken, limit)
	if err != nil {
		return nil, err
	}
	type item struct {
		Title       string `xml:"title"`
		Link        string `xml:"link"`
		Description string `xml:"description"`
		GUID        string `xml:"guid"`
		PubDate     string `xml:"pubDate,omitempty"`
	}
	type channel struct {
		Title       string `xml:"title"`
		Link        string `xml:"link"`
		Description string `xml:"description"`
		Item        []item `xml:"item"`
	}
	type rss struct {
		XMLName xml.Name `xml:"rss"`
		Version string   `xml:"version,attr"`
		Channel channel  `xml:"channel"`
	}

	items := make([]item, 0, len(feed.Items))
	for _, result := range feed.Items {
		pubDate := result.FirstSeenAt.Format(time.RFC1123Z)
		if result.PublishedAt != nil && !result.PublishedAt.IsZero() {
			pubDate = result.PublishedAt.Format(time.RFC1123Z)
		}
		items = append(items, item{
			Title:       result.Title,
			Link:        result.URL,
			Description: result.Content,
			GUID:        result.ID,
			PubDate:     pubDate,
		})
	}

	doc := rss{
		Version: "2.0",
		Channel: channel{
			Title:       fmt.Sprintf("Search Alert: %s", feed.Alert.Query),
			Link:        feed.FeedURL,
			Description: fmt.Sprintf("Private RSS feed for %q", feed.Alert.Query),
			Item:        items,
		},
	}
	payload, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal rss: %w", err)
	}
	return append([]byte(xml.Header), payload...), nil
}

func (m *Manager) ProcessDue(ctx context.Context, frequency Frequency) error {
	if m.db == nil || m.aggregator == nil {
		return nil
	}
	if !isValidFrequency(frequency) {
		return nil
	}

	alerts, err := m.loadAlertsByFrequency(ctx, frequency)
	if err != nil {
		return err
	}
	if len(alerts) == 0 {
		return nil
	}

	var failures []string
	for _, alert := range alerts {
		if err := m.processAlert(ctx, alert); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", alert.ID, err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("alert processing failed: %s", strings.Join(failures, "; "))
	}
	return nil
}

func (m *Manager) CleanupResults(ctx context.Context) error {
	if m.db == nil {
		return nil
	}
	retention := m.serverConfig.Search.Alerts.RetentionDays
	if retention < 1 {
		retention = 30
	}
	threshold := time.Now().UTC().AddDate(0, 0, -retention)
	_, err := m.execWrite(ctx, `DELETE FROM `+m.tableName("search_alert_results")+` WHERE first_seen_at < ?`, threshold)
	return err
}

func (m *Manager) processAlert(ctx context.Context, alert *Alert) error {
	query := model.NewQuery(alert.Query)
	query.Category = model.ParseCategory(alert.Category)
	query.Language = alert.Language
	query.Region = alert.Region
	query.Engines = append([]string(nil), alert.Engines...)
	query.SafeSearch = alert.SafeSearch
	query.PerPage = normalizePerPage(m.serverConfig.Search.ResultsPerPage)

	results, err := m.aggregator.Search(ctx, query)
	if err != nil && !errors.Is(err, model.ErrNoResults) {
		return m.recordAlertFailure(ctx, alert.ID, err)
	}

	if results != nil {
		for _, result := range results.Results {
			if err := m.insertResult(ctx, alert.ID, result); err != nil {
				return err
			}
		}
	}
	now := time.Now().UTC()
	if _, err := m.execWrite(ctx, `UPDATE `+m.tableName("search_alerts")+` SET last_checked_at = ?, last_error = '' WHERE id = ?`, now, alert.ID); err != nil {
		return err
	}

	if alert.DeliverEmail && m.mailer != nil && m.mailer.IsEnabled() {
		pendingEmail, err := m.pendingResults(ctx, alert.ID, "notified_email_at")
		if err != nil {
			return err
		}
		if len(pendingEmail) > 0 {
			if err := m.sendDigestEmail(ctx, alert, pendingEmail); err != nil {
				return m.recordAlertFailure(ctx, alert.ID, err)
			}
			if err := m.markResultsDelivered(ctx, pendingEmail, "notified_email_at"); err != nil {
				return err
			}
			if err := m.recordAlertSent(ctx, alert.ID, now); err != nil {
				return err
			}
		}
	}

	if alert.DeliverWebhook {
		pendingWebhook, err := m.pendingResults(ctx, alert.ID, "notified_webhook_at")
		if err != nil {
			return err
		}
		if len(pendingWebhook) > 0 {
			if err := m.sendWebhook(ctx, alert, pendingWebhook); err != nil {
				return m.recordAlertFailure(ctx, alert.ID, err)
			}
			if err := m.markResultsDelivered(ctx, pendingWebhook, "notified_webhook_at"); err != nil {
				return err
			}
			if err := m.recordAlertSent(ctx, alert.ID, now); err != nil {
				return err
			}
		}
	}

	return m.CleanupResults(ctx)
}

func (m *Manager) recordAlertFailure(ctx context.Context, alertID string, cause error) error {
	if _, err := m.execWrite(ctx, `UPDATE `+m.tableName("search_alerts")+` SET last_error = ? WHERE id = ?`, cause.Error(), alertID); err != nil {
		return errors.Join(cause, fmt.Errorf("record alert failure: %w", err))
	}
	return cause
}

func (m *Manager) recordAlertSent(ctx context.Context, alertID string, sentAt time.Time) error {
	if _, err := m.execWrite(ctx, `UPDATE `+m.tableName("search_alerts")+` SET last_sent_at = ? WHERE id = ?`, sentAt, alertID); err != nil {
		return fmt.Errorf("record alert delivery time: %w", err)
	}
	return nil
}

func (m *Manager) sendDigestEmail(ctx context.Context, alert *Alert, results []AlertResult) error {
	manageURL, _ := m.manageURL(ctx, alert)
	bodyHTML := renderAlertDigestHTML(alert, results, manageURL)
	msg := email.NewMessage([]string{alert.Email}, fmt.Sprintf("Search alert: %s", alert.Query), "New search results are available.")
	msg.SetHTML(bodyHTML)
	return m.mailer.Send(msg)
}

func renderAlertDigestHTML(alert *Alert, results []AlertResult, manageURL string) string {
	var body strings.Builder
	body.WriteString("<!DOCTYPE html><html><body style=\"font-family: sans-serif; max-width: 700px; margin: 0 auto; padding: 20px;\">")
	fmt.Fprintf(&body, "<h1>New results for %q</h1>", html.EscapeString(alert.Query))
	body.WriteString("<ul>")
	for _, result := range results {
		title := html.EscapeString(result.Title)
		if safeAlertResultURL(result.URL) {
			fmt.Fprintf(&body, "<li><a href=\"%s\">%s</a><br><small>%s</small></li>", html.EscapeString(result.URL), title, html.EscapeString(result.Engine))
		} else {
			fmt.Fprintf(&body, "<li>%s<br><small>%s</small></li>", title, html.EscapeString(result.Engine))
		}
	}
	body.WriteString("</ul>")
	if manageURL != "" && safeAlertResultURL(manageURL) {
		escapedURL := html.EscapeString(manageURL)
		fmt.Fprintf(&body, "<p>Manage this alert: <a href=\"%s\">%s</a></p>", escapedURL, escapedURL)
	} else {
		body.WriteString("<p>Manage this alert from the link you saved when it was created.</p>")
	}
	body.WriteString("</body></html>")
	return body.String()
}

func safeAlertResultURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && parsed.Host != "" && parsed.User == nil &&
		(strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https"))
}

func (m *Manager) sendWebhook(ctx context.Context, alert *Alert, results []AlertResult) error {
	retries := m.serverConfig.Search.Alerts.WebhookMaxRetries
	if retries < 1 {
		retries = 3
	}
	delay := time.Duration(m.serverConfig.Search.Alerts.WebhookRetryDelayMinutes)
	if delay < 1 {
		delay = 5
	}
	return m.sendWebhookWithRetryPolicy(ctx, alert, results, retries, delay*time.Minute)
}

func (m *Manager) sendWebhookWithRetryPolicy(ctx context.Context, alert *Alert, results []AlertResult, retries int, delay time.Duration) error {
	secret, err := m.webhookSecret(ctx, alert)
	if err != nil {
		return err
	}
	alertPayload := map[string]interface{}{
		"id":        alert.ID,
		"query":     alert.Query,
		"category":  alert.Category,
		"frequency": alert.Frequency,
	}
	if manageURL, err := m.manageURL(ctx, alert); err == nil && manageURL != "" {
		alertPayload["manage_url"] = manageURL
	}
	payload := map[string]interface{}{
		"alert": map[string]interface{}{
			"id":        alertPayload["id"],
			"query":     alertPayload["query"],
			"category":  alertPayload["category"],
			"frequency": alertPayload["frequency"],
		},
		"results": results,
		"sent_at": time.Now().UTC().Format(time.RFC3339),
	}
	if manageURL, ok := alertPayload["manage_url"]; ok {
		payload["alert"].(map[string]interface{})["manage_url"] = manageURL
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(data)
	signature := hex.EncodeToString(mac.Sum(nil))

	for attempt := 0; attempt < retries; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validateWebhookURL(alert.WebhookURL); err != nil {
			return fmt.Errorf("webhook destination is no longer permitted")
		}
		var wroteRequest atomic.Bool
		requestContext := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			WroteRequest: func(httptrace.WroteRequestInfo) {
				wroteRequest.Store(true)
			},
		})
		req, err := requestid.NewRequestWithContext(requestContext, http.MethodPost, alert.WebhookURL, strings.NewReader(string(data)))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Search-Alert-Signature", "sha256="+signature)
		req.Header.Set("User-Agent", version.ServerUserAgent())
		resp, err := m.client.Do(req)
		if err == nil && resp != nil && resp.Body != nil {
			closeutil.Close(resp.Body)
		}
		if err == nil && resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		if err != nil && !wroteRequest.Load() && attempt < retries-1 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					<-timer.C
				}
				return ctx.Err()
			case <-timer.C:
			}
			continue
		}
		return fmt.Errorf("webhook delivery failed")
	}
	return fmt.Errorf("webhook delivery failed")
}

func (m *Manager) enforceCreateRateLimit(ctx context.Context, ip string) error {
	limit := m.serverConfig.Search.Alerts.CreateRateLimitPerHour
	if limit < 1 || ip == "" {
		return nil
	}
	var count int
	err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT COUNT(*) FROM `+m.tableName("search_alerts")+` WHERE created_from_ip = ? AND created_at >= ?`, ip, time.Now().UTC().Add(-1*time.Hour)).Scan(&count)
	if err != nil {
		return fmt.Errorf("check alert rate limit: %w", err)
	}
	if count >= limit {
		return fmt.Errorf("%w: rate limit exceeded", ErrInvalidInput)
	}
	return nil
}

func (m *Manager) loadAlertsByFrequency(ctx context.Context, frequency Frequency) ([]*Alert, error) {
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutSimpleQuery, `
		SELECT id, email, query, category, language, region, engines_json, safe_search, frequency,
		       deliver_email, deliver_rss, deliver_webhook, webhook_url,
		       status, base_url, last_checked_at, last_sent_at,
		       last_error, created_from_ip, created_at, paused_at
		FROM `+m.tableName("search_alerts")+`
		WHERE status = ? AND frequency = ?
	`, StatusActive, string(frequency))
	if err != nil {
		return nil, fmt.Errorf("load alerts: %w", err)
	}
	defer closeutil.Close(rows)

	var alerts []*Alert
	for rows.Next() {
		alert, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		alerts = append(alerts, alert)
	}
	return alerts, nil
}

// ListAll returns every alert in the database, ordered by creation time descending.
// Intended for operator use only — callers must enforce auth before invoking.
func (m *Manager) ListAll(ctx context.Context) ([]*Alert, error) {
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutSimpleQuery, `
		SELECT id, email, query, category, language, region, engines_json, safe_search, frequency,
		       deliver_email, deliver_rss, deliver_webhook, webhook_url,
		       status, base_url, last_checked_at, last_sent_at,
		       last_error, created_from_ip, created_at, paused_at
		FROM `+m.tableName("search_alerts")+`
		ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("list all alerts: %w", err)
	}
	defer closeutil.Close(rows)

	var alerts []*Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		alerts = append(alerts, a)
	}
	return alerts, rows.Err()
}

// ListAllPage returns one bounded page of alerts and the total number of rows.
func (m *Manager) ListAllPage(ctx context.Context, page, limit int) ([]*Alert, int, error) {
	if page < 1 || limit < 1 || limit > 250 || page-1 > int(^uint(0)>>1)/limit {
		return nil, 0, ErrInvalidInput
	}
	table := m.tableName("search_alerts")
	var total int
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery,
		fmt.Sprintf(`SELECT COUNT(*) FROM %s`, table)).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count alerts: %w", err)
	}
	offset := (page - 1) * limit
	query := fmt.Sprintf(`
		SELECT id, email, query, category, language, region, engines_json, safe_search, frequency,
		       deliver_email, deliver_rss, deliver_webhook, webhook_url,
		       status, base_url, last_checked_at, last_sent_at,
		       last_error, created_from_ip, created_at, paused_at
		FROM %s
		ORDER BY created_at DESC, id DESC
	`, table)
	args := []any{limit, offset}
	if m.writer != nil && m.writer.Driver() == "sqlserver" {
		query += " OFFSET ? ROWS FETCH NEXT ? ROWS ONLY"
		args = []any{offset, limit}
	} else {
		query += " LIMIT ? OFFSET ?"
	}
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutSimpleQuery, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("load alert page: %w", err)
	}
	defer closeutil.Close(rows)
	items := make([]*Alert, 0, limit)
	for rows.Next() {
		item, err := scanAlert(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// ListByOwner returns the API-shaped alerts belonging to one anonymous owner.
func (m *Manager) ListByOwner(ctx context.Context, ownerID string) ([]*Alert, error) {
	if strings.TrimSpace(ownerID) == "" {
		return nil, errors.New("owner id is required")
	}
	table := m.tableName("search_alerts")
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutSimpleQuery, fmt.Sprintf(`
		SELECT id, email, query, category, language, region, engines_json, safe_search, frequency,
		       deliver_email, deliver_rss, deliver_webhook, webhook_url,
		       status, base_url, last_checked_at, last_sent_at,
		       last_error, created_from_ip, created_at, paused_at
		FROM %s
		WHERE owner_id = ?
		ORDER BY created_at DESC
	`, table), ownerID)
	if err != nil {
		return nil, fmt.Errorf("list owner alerts: %w", err)
	}
	defer closeutil.Close(rows)

	alerts := make([]*Alert, 0)
	for rows.Next() {
		item, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		item.OwnerID = ownerID
		alerts = append(alerts, item)
	}
	return alerts, rows.Err()
}

// CountOwnerResources returns the alerts and retained result rows owned by one
// identity, matching the resources deleted by primary-token revocation.
func (m *Manager) CountOwnerResources(ctx context.Context, ownerID string) (int64, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return 0, errors.New("owner id is required")
	}
	alertsTable := m.tableName("search_alerts")
	resultsTable := m.tableName("search_alert_results")
	var alerts, results int64
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery,
		fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE owner_id = ?`, alertsTable), ownerID).Scan(&alerts); err != nil {
		return 0, fmt.Errorf("count owner alerts: %w", err)
	}
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutComplexQuery,
		fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE alert_id IN (SELECT id FROM %s WHERE owner_id = ?)`, resultsTable, alertsTable), ownerID).Scan(&results); err != nil {
		return 0, fmt.Errorf("count owner alert results: %w", err)
	}
	return alerts + results, nil
}

func (m *Manager) getAlertByTokenHash(ctx context.Context, column, tokenHash string) (*Alert, error) {
	query := fmt.Sprintf(`
		SELECT id, email, query, category, language, region, engines_json, safe_search, frequency,
		       deliver_email, deliver_rss, deliver_webhook, webhook_url,
		       status, base_url, last_checked_at, last_sent_at,
		       last_error, created_from_ip, created_at, paused_at
		FROM %s WHERE %s = ?
	`, m.tableName("search_alerts"), column)
	row := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, query, tokenHash)
	alert, err := scanAlert(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return alert, nil
}

func (m *Manager) insertResult(ctx context.Context, alertID string, result model.SearchResult) error {
	fingerprint := fingerprintResult(result)
	resultID, err := randomToken(16)
	if err != nil {
		return err
	}
	_, err = m.execWrite(ctx, fmt.Sprintf(`
		INSERT OR IGNORE INTO %s (
			id, alert_id, fingerprint, title, url, content, engine, published_at, first_seen_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, m.tableName("search_alert_results")), resultID, alertID, fingerprint, result.Title, result.URL, result.Content, result.Engine, nullableTime(result.PublishedAt), time.Now().UTC())
	return err
}

func (m *Manager) pendingResults(ctx context.Context, alertID, column string) ([]AlertResult, error) {
	query := fmt.Sprintf(`
		SELECT id, title, url, content, engine, published_at, first_seen_at, notified_email_at, notified_webhook_at
		FROM %s
		WHERE alert_id = ? AND %s IS NULL
		ORDER BY first_seen_at ASC
	`, m.tableName("search_alert_results"), column)
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutSimpleQuery, query, alertID)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(rows)
	var results []AlertResult
	for rows.Next() {
		result, err := scanAlertResult(rows)
		if err != nil {
			return nil, err
		}
		results = append(results, *result)
	}
	return results, nil
}

func (m *Manager) markResultsDelivered(ctx context.Context, results []AlertResult, column string) error {
	if len(results) == 0 {
		return nil
	}
	var query string
	switch column {
	case "notified_email_at":
		query = `UPDATE ` + m.tableName("search_alert_results") + ` SET notified_email_at = ? WHERE id = ?`
	case "notified_webhook_at":
		query = `UPDATE ` + m.tableName("search_alert_results") + ` SET notified_webhook_at = ? WHERE id = ?`
	default:
		return fmt.Errorf("invalid delivery column: %s", column)
	}
	now := time.Now().UTC()
	for _, result := range results {
		if _, err := m.execWrite(ctx, query, now, result.ID); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) WebhookSecretForManageToken(ctx context.Context, manageToken string) (string, error) {
	alert, err := m.GetByManageToken(ctx, manageToken)
	if err != nil {
		return "", err
	}
	if !alert.DeliverWebhook {
		return "", nil
	}
	return m.webhookSecret(ctx, alert)
}

func (m *Manager) ensureWebhookSecret(ctx context.Context, alertID string) error {
	var encrypted string
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT webhook_secret_encrypted FROM `+m.tableName("search_alerts")+` WHERE id = ?`, alertID).Scan(&encrypted); err != nil {
		return err
	}
	if encrypted != "" {
		return nil
	}
	secret, err := randomToken(32)
	if err != nil {
		return err
	}
	encrypted, err = ssl.EncryptCredentials(map[string]string{"secret": secret}, m.serverConfig.Server.SecretKey)
	if err != nil {
		return fmt.Errorf("encrypt webhook secret: %w", err)
	}
	if _, err := m.execWrite(ctx, `UPDATE `+m.tableName("search_alerts")+` SET webhook_secret_encrypted = ? WHERE id = ? AND COALESCE(webhook_secret_encrypted, '') = ''`, encrypted, alertID); err != nil {
		return fmt.Errorf("store webhook secret: %w", err)
	}
	return nil
}

func (m *Manager) webhookSecret(ctx context.Context, alert *Alert) (string, error) {
	var encrypted string
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT webhook_secret_encrypted FROM `+m.tableName("search_alerts")+` WHERE id = ?`, alert.ID).Scan(&encrypted); err != nil {
		return "", err
	}
	creds, err := ssl.DecryptCredentials(encrypted, m.serverConfig.Server.SecretKey)
	if err != nil {
		return "", err
	}
	return creds["secret"], nil
}

func (m *Manager) manageURL(ctx context.Context, alert *Alert) (string, error) {
	token, err := m.alertToken(ctx, alert.ID, "manage_token_encrypted")
	if err != nil || token == "" {
		return "", err
	}
	return strings.TrimRight(alert.BaseURL, "/") + "/alerts/manage/" + token, nil
}

func (m *Manager) alertToken(ctx context.Context, alertID, column string) (string, error) {
	var query string
	switch column {
	case "rss_token_encrypted":
		query = "SELECT rss_token_encrypted FROM " + m.tableName("search_alerts") + " WHERE id = ?"
	case "manage_token_encrypted":
		query = "SELECT manage_token_encrypted FROM " + m.tableName("search_alerts") + " WHERE id = ?"
	default:
		return "", fmt.Errorf("invalid token column: %s", column)
	}
	var encrypted string
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, query, alertID).Scan(&encrypted); err != nil {
		return "", err
	}
	return decryptAlertToken(encrypted, m.serverConfig.Server.SecretKey)
}

func scanAlert(scanner interface {
	Scan(dest ...interface{}) error
},
) (*Alert, error) {
	var (
		alert                                    Alert
		frequency, enginesJSON                   string
		deliverEmail, deliverRSS, deliverWebhook int
		lastError                                sql.NullString
		lastChecked, lastSent, pausedAt          sql.NullTime
	)
	if err := scanner.Scan(
		&alert.ID, &alert.Email, &alert.Query, &alert.Category, &alert.Language, &alert.Region, &enginesJSON, &alert.SafeSearch, &frequency,
		&deliverEmail, &deliverRSS, &deliverWebhook, &alert.WebhookURL,
		&alert.Status, &alert.BaseURL, &lastChecked, &lastSent,
		&lastError, &alert.CreatedFromIP, &alert.CreatedAt, &pausedAt,
	); err != nil {
		return nil, err
	}
	alert.Language = normalizeAlertLanguage(alert.Language)
	alert.Region = normalizeAlertRegion(alert.Region)
	alert.Engines = unmarshalAlertEngines(enginesJSON)
	alert.Frequency = Frequency(frequency)
	alert.DeliverEmail = deliverEmail == 1
	alert.DeliverRSS = deliverRSS == 1
	alert.DeliverWebhook = deliverWebhook == 1
	if lastError.Valid {
		alert.LastError = lastError.String
	}
	if lastChecked.Valid {
		alert.LastCheckedAt = &lastChecked.Time
	}
	if lastSent.Valid {
		alert.LastSentAt = &lastSent.Time
	}
	if pausedAt.Valid {
		alert.PausedAt = &pausedAt.Time
	}
	return &alert, nil
}

func (m *Manager) normalizeAlertEngines(inputs []string) ([]string, error) {
	if len(inputs) == 0 {
		return []string{}, nil
	}

	allowed := map[string]struct{}{}
	if m.aggregator != nil {
		for _, name := range m.aggregator.EngineNames() {
			allowed[name] = struct{}{}
		}
	}

	seen := map[string]struct{}{}
	engines := make([]string, 0, len(inputs))
	for _, input := range inputs {
		for _, part := range strings.Split(input, ",") {
			name := strings.ToLower(strings.TrimSpace(part))
			if name == "" {
				continue
			}
			if len(allowed) > 0 {
				if _, ok := allowed[name]; !ok {
					return nil, fmt.Errorf("%w: unknown engine %q", ErrInvalidInput, name)
				}
			}
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			engines = append(engines, name)
		}
	}

	return engines, nil
}

func normalizeAlertLanguage(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "en"
	}
	return value
}

func normalizeAlertRegion(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func marshalAlertEngines(engines []string) string {
	if len(engines) == 0 {
		return "[]"
	}
	data, err := json.Marshal(engines)
	if err != nil {
		return "[]"
	}
	return string(data)
}

func unmarshalAlertEngines(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}
	}

	var engines []string
	if err := json.Unmarshal([]byte(raw), &engines); err == nil {
		return engines
	}

	parts := strings.Split(raw, ",")
	engines = make([]string, 0, len(parts))
	for _, part := range parts {
		name := strings.ToLower(strings.TrimSpace(part))
		if name != "" {
			engines = append(engines, name)
		}
	}
	return engines
}

func scanAlertResult(scanner interface {
	Scan(dest ...interface{}) error
},
) (*AlertResult, error) {
	var (
		result                                      AlertResult
		publishedAt, notifiedEmail, notifiedWebhook sql.NullTime
	)
	if err := scanner.Scan(
		&result.ID, &result.Title, &result.URL, &result.Content, &result.Engine,
		&publishedAt, &result.FirstSeenAt, &notifiedEmail, &notifiedWebhook,
	); err != nil {
		return nil, err
	}
	if publishedAt.Valid {
		result.PublishedAt = &publishedAt.Time
	}
	if notifiedEmail.Valid {
		result.NotifiedEmailAt = &notifiedEmail.Time
	}
	if notifiedWebhook.Valid {
		result.NotifiedWebhookAt = &notifiedWebhook.Time
	}
	return &result, nil
}

func normalizeSafeSearch(value int) int {
	if value < 0 || value > 2 {
		return 1
	}
	return value
}

func normalizePerPage(value int) int {
	if value < 1 {
		return 20
	}
	if value > 100 {
		return 100
	}
	return value
}

func isValidFrequency(value Frequency) bool {
	switch value {
	case FrequencyImmediate, FrequencyDaily, FrequencyWeekly:
		return true
	default:
		return false
	}
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func hashTokenHex(token string) string {
	hash := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(hash[:])
}

func encryptAlertToken(token, secretKey string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", nil
	}
	return ssl.EncryptCredentials(map[string]string{"token": token}, secretKey)
}

func decryptAlertToken(encrypted, secretKey string) (string, error) {
	encrypted = strings.TrimSpace(encrypted)
	if encrypted == "" {
		return "", nil
	}
	creds, err := ssl.DecryptCredentials(encrypted, secretKey)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(creds["token"]), nil
}

func randomToken(bytesLen int) (string, error) {
	buf := make([]byte, bytesLen)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func fingerprintResult(result model.SearchResult) string {
	key := strings.Join([]string{
		strings.TrimSpace(result.URL),
		strings.TrimSpace(result.Title),
		strings.TrimSpace(result.Engine),
		result.PublishedAt.UTC().Format(time.RFC3339),
	}, "|")
	hash := sha256.Sum256([]byte(key))
	return hex.EncodeToString(hash[:])
}

func nullableTime(value time.Time) interface{} {
	if value.IsZero() {
		return nil
	}
	return value.UTC()
}

func ptrTime(value time.Time) *time.Time {
	return &value
}
