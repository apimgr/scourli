package direct

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/geoip"
)

// AnswerType represents the type of direct answer
type AnswerType string

type requestUserAgentContextKey struct{}

// WithRequestUserAgent adds the incoming HTTP request's user agent to ctx.
func WithRequestUserAgent(ctx context.Context, userAgent string) context.Context {
	return context.WithValue(ctx, requestUserAgentContextKey{}, userAgent)
}

func requestUserAgentFromContext(ctx context.Context) string {
	userAgent, _ := ctx.Value(requestUserAgentContextKey{}).(string)
	return userAgent
}

// Direct answer types - these are full-page results, not widgets
const (
	// Command reference
	AnswerTypeTLDR  AnswerType = "tldr"
	AnswerTypeMan   AnswerType = "man"
	AnswerTypeCheat AnswerType = "cheat"

	// Network
	AnswerTypeDNS     AnswerType = "dns"
	AnswerTypeWhois   AnswerType = "whois"
	AnswerTypeResolve AnswerType = "resolve"
	AnswerTypeCert    AnswerType = "cert"
	AnswerTypeHeaders AnswerType = "headers"
	AnswerTypeASN     AnswerType = "asn"
	AnswerTypeSubnet  AnswerType = "subnet"

	// Content lookup
	AnswerTypeWiki      AnswerType = "wiki"
	AnswerTypeDict      AnswerType = "dict"
	AnswerTypeThesaurus AnswerType = "thesaurus"
	AnswerTypePkg       AnswerType = "pkg"
	AnswerTypeCVE       AnswerType = "cve"
	AnswerTypeRFC       AnswerType = "rfc"

	// Directory search
	AnswerTypeDirectory AnswerType = "directory"

	// Encoding/formatting
	AnswerTypeHTML    AnswerType = "html"
	AnswerTypeUnicode AnswerType = "unicode"
	AnswerTypeEmoji   AnswerType = "emoji"
	AnswerTypeEscape  AnswerType = "escape"
	AnswerTypeJSON    AnswerType = "json"
	AnswerTypeYAML    AnswerType = "yaml"

	// Utilities
	AnswerTypeHTTP      AnswerType = "http"
	AnswerTypePort      AnswerType = "port"
	AnswerTypeCron      AnswerType = "cron"
	AnswerTypeChmod     AnswerType = "chmod"
	AnswerTypeRegex     AnswerType = "regex"
	AnswerTypeJWT       AnswerType = "jwt"
	AnswerTypeTimestamp AnswerType = "timestamp"

	// URL tools
	AnswerTypeRobots  AnswerType = "robots"
	AnswerTypeSitemap AnswerType = "sitemap"
	AnswerTypeTech    AnswerType = "tech"
	AnswerTypeFeed    AnswerType = "feed"
	AnswerTypeExpand  AnswerType = "expand"
	AnswerTypeSafe    AnswerType = "safe"
	AnswerTypeCache   AnswerType = "cache"

	// Text tools
	AnswerTypeCase     AnswerType = "case"
	AnswerTypeSlug     AnswerType = "slug"
	AnswerTypeLorem    AnswerType = "lorem"
	AnswerTypeWord     AnswerType = "word"
	AnswerTypeBeautify AnswerType = "beautify"
	AnswerTypeDiff     AnswerType = "diff"

	// Reference
	AnswerTypeUserAgent AnswerType = "useragent"
	AnswerTypeMIME      AnswerType = "mime"
	AnswerTypeLicense   AnswerType = "license"
	AnswerTypeCountry   AnswerType = "country"
	AnswerTypeSlang     AnswerType = "slang"
	AnswerTypeRules     AnswerType = "rules"

	// Generators
	AnswerTypeASCII AnswerType = "ascii"
	AnswerTypeQR    AnswerType = "qr"
)

// CacheDurations defines how long to cache each answer type
// Per IDEA.md Direct Answer Caching rules
var CacheDurations = map[AnswerType]time.Duration{
	// 7 days (updated weekly)
	AnswerTypeTLDR: 7 * 24 * time.Hour,
	// 30 days
	AnswerTypeMan: 30 * 24 * time.Hour,
	// 7 days
	AnswerTypeCheat: 7 * 24 * time.Hour,
	// 1 hour
	AnswerTypeDNS: 1 * time.Hour,
	// 1 hour
	AnswerTypeWhois: 1 * time.Hour,
	// 1 hour
	AnswerTypeResolve: 1 * time.Hour,
	// 6 hours
	AnswerTypeCert: 6 * time.Hour,
	// 1 hour
	AnswerTypeHeaders: 1 * time.Hour,
	// 24 hours
	AnswerTypeASN: 24 * time.Hour,
	// No cache (static calculation)
	AnswerTypeSubnet: 0,
	// 24 hours
	AnswerTypeWiki: 24 * time.Hour,
	// 24 hours
	AnswerTypeDict: 24 * time.Hour,
	// 24 hours
	AnswerTypeThesaurus: 24 * time.Hour,
	// 6 hours
	AnswerTypePkg: 6 * time.Hour,
	// 24 hours
	AnswerTypeCVE: 24 * time.Hour,
	// 30 days (static)
	AnswerTypeRFC: 30 * 24 * time.Hour,
	// 1 hour
	AnswerTypeDirectory: 1 * time.Hour,
	// No cache (always fetch fresh)
	AnswerTypeCache: 0,
	// Encoding/formatting - no cache needed (static transformations)
	AnswerTypeHTML:    0,
	AnswerTypeUnicode: 0,
	// 24 hours (emoji database)
	AnswerTypeEmoji:  24 * time.Hour,
	AnswerTypeEscape: 0,
	AnswerTypeJSON:   0,
	AnswerTypeYAML:   0,
	// Utilities - mostly no cache (static)
	AnswerTypeHTTP:      0,
	AnswerTypePort:      0,
	AnswerTypeCron:      0,
	AnswerTypeChmod:     0,
	AnswerTypeRegex:     0,
	AnswerTypeJWT:       0,
	AnswerTypeTimestamp: 0,
	// URL tools
	AnswerTypeRobots:  1 * time.Hour,
	AnswerTypeSitemap: 1 * time.Hour,
	AnswerTypeTech:    6 * time.Hour,
	AnswerTypeFeed:    1 * time.Hour,
	AnswerTypeExpand:  24 * time.Hour,
	AnswerTypeSafe:    1 * time.Hour,
	// Text tools - no cache (static)
	AnswerTypeCase:     0,
	AnswerTypeSlug:     0,
	AnswerTypeLorem:    0,
	AnswerTypeWord:     0,
	AnswerTypeBeautify: 0,
	AnswerTypeDiff:     0,
	// Reference
	AnswerTypeUserAgent: 0,
	AnswerTypeMIME:      0,
	// 30 days
	AnswerTypeLicense: 30 * 24 * time.Hour,
	// 30 days, shared with the country dataset refresh interval.
	AnswerTypeCountry: countryDatasetMaxAge,
	// 1 hour (votes/definitions change)
	AnswerTypeSlang: 1 * time.Hour,
	// No cache (static built-in)
	AnswerTypeRules: 0,
	// Generators - no cache
	AnswerTypeASCII: 0,
	AnswerTypeQR:    0,
}

// Answer represents a direct answer result (full page)
type Answer struct {
	Type        AnswerType             `json:"type"`
	Term        string                 `json:"term"`
	Title       string                 `json:"title"`
	Description string                 `json:"description,omitempty"`
	Content     string                 `json:"content"`
	Data        map[string]interface{} `json:"data,omitempty"`
	Source      string                 `json:"source,omitempty"`
	SourceURL   string                 `json:"source_url,omitempty"`
	CacheTTL    time.Duration          `json:"cache_ttl,omitempty"`
	Error       string                 `json:"error,omitempty"`
	Timestamp   time.Time              `json:"timestamp"`
}

// QROptions contains validated presentation settings for a full-page QR answer.
type QROptions struct {
	Size       int
	Level      string
	Foreground string
	Background string
	Logo       []byte
	CSRFToken  string
	FormAction string
	ShortURL   string
}

type qrOptionsKeyType struct{}

var qrOptionsKey = qrOptionsKeyType{}

// WithQROptions adds QR presentation settings to a direct-answer context.
func WithQROptions(ctx context.Context, options QROptions) context.Context {
	return context.WithValue(ctx, qrOptionsKey, options)
}

func qrOptionsFromContext(ctx context.Context) QROptions {
	options, _ := ctx.Value(qrOptionsKey).(QROptions)
	return options
}

// langKeyType is an unexported type for the language context key.
type langKeyType struct{}

// langKey is the context key used to pass the resolved request language to direct handlers.
var langKey = langKeyType{}

// WithLang returns a new context carrying the resolved i18n language code so
// direct handlers can return translated Title/Content text.
func WithLang(ctx context.Context, lang string) context.Context {
	return context.WithValue(ctx, langKey, lang)
}

// LangFromContext retrieves the language stored by WithLang.
// Returns "en" (the i18n default language) when not set.
func LangFromContext(ctx context.Context) string {
	if lang, ok := ctx.Value(langKey).(string); ok && lang != "" {
		return lang
	}
	return "en"
}

// unitsKeyType is an unexported type for the unit system context key.
type unitsKeyType struct{}

// unitsKey is the context key used to pass the resolved unit system to direct handlers.
var unitsKey = unitsKeyType{}

// WithUnits returns a new context carrying the resolved unit system
// ("metric" or "imperial") so direct handlers can render unit-bearing
// fields (area, distance, temperature, etc.) using the visitor's preference.
func WithUnits(ctx context.Context, units string) context.Context {
	return context.WithValue(ctx, unitsKey, units)
}

// UnitsFromContext retrieves the unit system stored by WithUnits.
// Returns "imperial" (the project default) when not set or invalid.
func UnitsFromContext(ctx context.Context) string {
	if units, ok := ctx.Value(unitsKey).(string); ok && (units == "metric" || units == "imperial") {
		return units
	}
	return "imperial"
}

// Handler interface for direct answer handlers
type Handler interface {
	// Type returns the answer type this handler provides
	Type() AnswerType
	// Handle processes the term and returns a direct answer
	HandleDirectQuery(ctx context.Context, term string) (*Answer, error)
}

// Manager manages all direct answer handlers
type Manager struct {
	handlers map[AnswerType]Handler
	pattern  *regexp.Regexp
}

type geoIPLookupKeyType struct{}

var geoIPLookupKey = geoIPLookupKeyType{}

// WithGeoIPLookup adds the server's local GeoIP database to a direct-answer request.
func WithGeoIPLookup(ctx context.Context, lookup *geoip.Lookup) context.Context {
	return context.WithValue(ctx, geoIPLookupKey, lookup)
}

func geoIPLookupFromContext(ctx context.Context) *geoip.Lookup {
	lookup, _ := ctx.Value(geoIPLookupKey).(*geoip.Lookup)
	if lookup == nil || !lookup.IsLoaded() {
		return nil
	}
	return lookup
}

// NewManager creates a new direct answer manager
func NewManager() *Manager {
	m := &Manager{
		handlers: make(map[AnswerType]Handler),
		// Pattern to match type:term or type: term (space after colon allowed)
		pattern: regexp.MustCompile(`(?i)^([a-z]+):\s*(.+)$`),
	}

	// Register all handlers
	m.Register(NewTLDRHandler())
	m.Register(NewManHandler())
	m.Register(NewCheatHandler())
	m.Register(NewDNSHandler())
	m.Register(NewWhoisHandler())
	m.Register(NewResolveHandler())
	m.Register(NewCertHandler())
	m.Register(NewHeadersHandler())
	m.Register(NewASNHandler())
	m.Register(NewSubnetHandler())
	m.Register(NewWikiHandler())
	m.Register(NewDictHandler())
	m.Register(NewThesaurusHandler())
	m.Register(NewPkgHandler())
	m.Register(NewCVEHandler())
	m.Register(NewRFCHandler())
	m.Register(NewDirectoryHandler())
	m.Register(NewHTMLHandler())
	m.Register(NewUnicodeHandler())
	m.Register(NewEmojiHandler())
	m.Register(NewEscapeHandler())
	m.Register(NewJSONHandler())
	m.Register(NewYAMLHandler())
	m.Register(NewHTTPHandler())
	m.Register(NewPortHandler())
	m.Register(NewCronHandler())
	m.Register(NewChmodHandler())
	m.Register(NewRegexHandler())
	m.Register(NewJWTHandler())
	m.Register(NewTimestampHandler())
	m.Register(NewRobotsHandler())
	m.Register(NewSitemapHandler())
	m.Register(NewTechHandler())
	m.Register(NewFeedHandler())
	m.Register(NewExpandHandler())
	m.Register(NewSafeHandler())
	m.Register(NewCacheHandler())
	m.Register(NewCaseHandler())
	m.Register(NewSlugHandler())
	m.Register(NewLoremHandler())
	m.Register(NewWordHandler())
	m.Register(NewBeautifyHandler())
	m.Register(NewDiffHandler())
	m.Register(NewUserAgentHandler())
	m.Register(NewMIMEHandler())
	m.Register(NewLicenseHandler())
	m.Register(NewCountryHandler())
	m.Register(NewSlangHandler())
	m.Register(NewRulesHandler())
	m.Register(NewASCIIHandler())
	m.Register(NewQRHandler())

	return m
}

// Register adds a handler to the manager
func (m *Manager) Register(h Handler) {
	if h == nil {
		return
	}
	value := reflect.ValueOf(h)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		if value.IsNil() {
			return
		}
	}
	m.handlers[h.Type()] = h
}

func (m *Manager) SetDirectorySearcher(searcher DirectorySearcher) {
	if directorySearcherOverride != nil {
		searcher = directorySearcherOverride
	}
	if handler, ok := m.handlers[AnswerTypeDirectory].(*DirectoryHandler); ok {
		handler.SetSearcher(searcher)
	}
}

// CountryDatasetHealthStatus reports the health of the shared country dataset.
func (m *Manager) CountryDatasetHealthStatus() string {
	if m == nil {
		return "error"
	}
	handler, ok := m.handlers[AnswerTypeCountry].(*CountryHandler)
	if !ok {
		return "error"
	}
	return handler.HealthStatus()
}

// Parse checks if query matches direct answer syntax and returns type and term
// Returns empty strings if not a direct answer query
func (m *Manager) Parse(query string) (AnswerType, string) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", ""
	}

	lowerQuery := strings.ToLower(query)
	// Support rule: and roti: as aliases for rules (NOT rotl:)
	if strings.HasPrefix(lowerQuery, "rule:") {
		return AnswerTypeRules, strings.TrimSpace(query[len("rule:"):])
	}
	if strings.HasPrefix(lowerQuery, "roti:") {
		return AnswerTypeRules, strings.TrimSpace(query[len("roti:"):])
	}
	if strings.HasPrefix(lowerQuery, "rules:") && strings.TrimSpace(query[len("rules:"):]) == "" {
		return AnswerTypeRules, ""
	}
	if strings.HasPrefix(lowerQuery, "slang:") && strings.TrimSpace(query[len("slang:"):]) == "" {
		return AnswerTypeSlang, ""
	}

	matches := m.pattern.FindStringSubmatch(query)
	if len(matches) != 3 {
		return "", ""
	}

	answerType := AnswerType(strings.ToLower(matches[1]))
	// Map aliases to canonical types
	if answerType == "rule" || answerType == "roti" {
		answerType = AnswerTypeRules
	}
	term := strings.TrimSpace(matches[2])

	// Check if we have a handler for this type
	if _, ok := m.handlers[answerType]; !ok {
		return "", ""
	}

	return answerType, term
}

// IsDirectAnswer checks if query is a direct answer query
func (m *Manager) IsDirectAnswer(query string) bool {
	answerType, _ := m.Parse(query)
	return answerType != ""
}

// Process handles a direct answer query
func (m *Manager) GenerateDirectAnswer(ctx context.Context, query string) (*Answer, error) {
	answerType, term := m.Parse(query)
	if answerType == "" {
		return nil, nil
	}

	return m.ProcessType(ctx, answerType, term)
}

// ProcessType handles a specific direct answer type
func (m *Manager) ProcessType(ctx context.Context, answerType AnswerType, term string) (*Answer, error) {
	lang := LangFromContext(ctx)

	handler, ok := m.handlers[answerType]
	if !ok {
		return &Answer{
			Type:      answerType,
			Term:      term,
			Title:     i18n.T(lang, "direct.unknown_type_title"),
			Content:   i18n.T(lang, "direct.unknown_type_message"),
			Error:     "unknown_type",
			Timestamp: time.Now(),
		}, nil
	}

	answer, err := handler.HandleDirectQuery(ctx, term)
	if err != nil {
		return &Answer{
			Type:      answerType,
			Term:      term,
			Title:     i18n.T(lang, "direct.error_title"),
			Content:   err.Error(),
			Error:     "handler_error",
			Timestamp: time.Now(),
		}, err
	}
	if answer == nil {
		err := errors.New("direct answer handler returned no answer")
		return &Answer{
			Type:      answerType,
			Term:      term,
			Title:     i18n.T(lang, "direct.error_title"),
			Content:   err.Error(),
			Error:     "handler_error",
			Timestamp: time.Now(),
		}, err
	}

	// Set cache TTL if not already set
	if answer.CacheTTL == 0 {
		if ttl, ok := CacheDurations[answerType]; ok {
			answer.CacheTTL = ttl
		}
	}

	answer.Timestamp = time.Now()
	return answer, nil
}

// GetHandlerTypes returns all registered handler types
func (m *Manager) GetHandlerTypes() []AnswerType {
	types := make([]AnswerType, 0, len(m.handlers))
	for t := range m.handlers {
		types = append(types, t)
	}
	return types
}

// GetHandler returns the handler for a specific type
func (m *Manager) GetHandler(answerType AnswerType) (Handler, bool) {
	h, ok := m.handlers[answerType]
	return h, ok
}
