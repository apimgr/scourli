package widget

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sort"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/cache"
	"github.com/apimgr/scourli/src/config"
)

const maxWidgetProviderResponseBytes = 8 << 20

func decodeWidgetJSON(reader io.Reader, destination any) error {
	body, err := readWidgetProviderResponse(reader)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, destination); err != nil {
		return fmt.Errorf("decode provider response: %w", err)
	}
	return nil
}

func readWidgetProviderResponse(reader io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, maxWidgetProviderResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read provider response: %w", err)
	}
	if len(body) > maxWidgetProviderResponseBytes {
		return nil, fmt.Errorf("provider response exceeds %d bytes", maxWidgetProviderResponseBytes)
	}
	return body, nil
}

// WidgetType represents the type of widget
type WidgetType string

const (
	WidgetWeather    WidgetType = "weather"
	WidgetClock      WidgetType = "clock"
	WidgetQuickLinks WidgetType = "quicklinks"
	WidgetNotes      WidgetType = "notes"
	WidgetNews       WidgetType = "news"
	WidgetCalculator WidgetType = "calculator"
	WidgetCalendar   WidgetType = "calendar"
	WidgetConverter  WidgetType = "converter"
	WidgetStocks     WidgetType = "stocks"
	WidgetCrypto     WidgetType = "crypto"
	WidgetSports     WidgetType = "sports"
	WidgetRSS        WidgetType = "rss"
	// Additional instant answers per IDEA.md
	WidgetCurrency    WidgetType = "currency"
	WidgetTimezone    WidgetType = "timezone"
	WidgetTranslate   WidgetType = "translate"
	WidgetWikipedia   WidgetType = "wikipedia"
	WidgetTracking    WidgetType = "tracking"
	WidgetNutrition   WidgetType = "nutrition"
	WidgetQRCode      WidgetType = "qrcode"
	WidgetTimer       WidgetType = "timer"
	WidgetLoremIpsum  WidgetType = "lorem"
	WidgetDictionary  WidgetType = "dictionary"
	WidgetIPAddress   WidgetType = "ipaddress"
	WidgetColorPicker WidgetType = "colorpicker"
)

// WidgetCategory represents the category of a widget
type WidgetCategory string

const (
	// Requires API calls
	CategoryData WidgetCategory = "data"
	// Client-side only
	CategoryTool WidgetCategory = "tool"
	// User-customizable, localStorage
	CategoryUser WidgetCategory = "user"
)

// Widget represents a widget definition
type Widget struct {
	Type        WidgetType     `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Icon        string         `json:"icon"`
	Category    WidgetCategory `json:"category"`
	Order       int            `json:"order"`
}

// WidgetData represents the data returned by a widget fetcher
type WidgetData struct {
	Type      WidgetType  `json:"type"`
	Data      interface{} `json:"data"`
	UpdatedAt time.Time   `json:"updated_at"`
	Error     string      `json:"error,omitempty"`
}

// Fetcher is the interface for widgets that fetch external data
type Fetcher interface {
	Fetch(ctx context.Context, params map[string]string) (*WidgetData, error)
	CacheDuration() time.Duration
	WidgetType() WidgetType
}

// Manager manages widgets and their data fetching
type Manager struct {
	mu       sync.RWMutex
	config   *config.WidgetsConfig
	cache    *Cache
	fetchers map[WidgetType]Fetcher
	widgets  map[WidgetType]*Widget
}

// NewManager creates a new widget manager
func NewManager(cfg *config.WidgetsConfig) *Manager {
	return newManager(cfg, NewCache())
}

// newManager is the internal constructor
func newManager(cfg *config.WidgetsConfig, cache *Cache) *Manager {
	m := &Manager{
		config:   cfg,
		cache:    cache,
		fetchers: make(map[WidgetType]Fetcher),
		widgets:  make(map[WidgetType]*Widget),
	}

	// Register built-in widget definitions
	m.registerWidgets()

	return m
}

// registerWidgets registers all available widget definitions
func (m *Manager) registerWidgets() {
	widgets := []*Widget{
		{Type: WidgetClock, Name: "Clock", Description: "Display current time and date", Icon: "clock", Category: CategoryTool, Order: 1},
		{Type: WidgetWeather, Name: "Weather", Description: "Current weather and forecast", Icon: "cloud-sun", Category: CategoryData, Order: 2},
		{Type: WidgetQuickLinks, Name: "Quick Links", Description: "Your favorite bookmarks", Icon: "link", Category: CategoryUser, Order: 3},
		{Type: WidgetCalculator, Name: "Calculator", Description: "Basic calculator", Icon: "calculator", Category: CategoryTool, Order: 4},
		{Type: WidgetNotes, Name: "Notes", Description: "Quick notes and reminders", Icon: "sticky-note", Category: CategoryUser, Order: 5},
		{Type: WidgetCalendar, Name: "Calendar", Description: "Monthly calendar view", Icon: "calendar", Category: CategoryTool, Order: 6},
		{Type: WidgetConverter, Name: "Unit Converter", Description: "Convert between units", Icon: "exchange-alt", Category: CategoryTool, Order: 7},
		{Type: WidgetNews, Name: "News", Description: "Latest news headlines", Icon: "newspaper", Category: CategoryData, Order: 8},
		{Type: WidgetStocks, Name: "Stocks", Description: "Stock market quotes", Icon: "chart-line", Category: CategoryData, Order: 9},
		{Type: WidgetCrypto, Name: "Crypto", Description: "Cryptocurrency prices", Icon: "bitcoin", Category: CategoryData, Order: 10},
		{Type: WidgetSports, Name: "Sports", Description: "Sports scores and updates", Icon: "futbol", Category: CategoryData, Order: 11},
		{Type: WidgetRSS, Name: "RSS Feeds", Description: "Custom RSS feeds", Icon: "rss", Category: CategoryUser, Order: 12},
		// Additional instant answers per IDEA.md
		{Type: WidgetCurrency, Name: "Currency", Description: "Currency conversion", Icon: "dollar-sign", Category: CategoryData, Order: 13},
		{Type: WidgetTimezone, Name: "Timezone", Description: "World time zones", Icon: "globe", Category: CategoryTool, Order: 14},
		{Type: WidgetTranslate, Name: "Translate", Description: "Quick translation", Icon: "language", Category: CategoryData, Order: 15},
		{Type: WidgetWikipedia, Name: "Wikipedia", Description: "Quick Wikipedia summaries", Icon: "book", Category: CategoryData, Order: 16},
		{Type: WidgetTracking, Name: "Package Tracking", Description: "Track packages", Icon: "truck", Category: CategoryData, Order: 17},
		{Type: WidgetNutrition, Name: "Nutrition", Description: "Food nutrition facts", Icon: "apple-alt", Category: CategoryData, Order: 18},
		{Type: WidgetQRCode, Name: "QR Code", Description: "Generate QR codes", Icon: "qrcode", Category: CategoryTool, Order: 19},
		{Type: WidgetTimer, Name: "Timer", Description: "Stopwatch and timer", Icon: "stopwatch", Category: CategoryTool, Order: 20},
		{Type: WidgetLoremIpsum, Name: "Lorem Ipsum", Description: "Generate placeholder text", Icon: "align-left", Category: CategoryTool, Order: 21},
		{Type: WidgetDictionary, Name: "Dictionary", Description: "Word definitions", Icon: "spell-check", Category: CategoryData, Order: 22},
		{Type: WidgetIPAddress, Name: "IP Address", Description: "Your IP address info", Icon: "network-wired", Category: CategoryTool, Order: 23},
		{Type: WidgetColorPicker, Name: "Color Picker", Description: "Color selection tool", Icon: "palette", Category: CategoryTool, Order: 24},
	}

	for _, w := range widgets {
		m.widgets[w.Type] = w
	}
}

// RegisterFetcher registers a data fetcher for a widget type
func (m *Manager) RegisterFetcher(fetcher Fetcher) {
	if fetcher == nil {
		return
	}
	value := reflect.ValueOf(fetcher)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		if value.IsNil() {
			return
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fetchers[fetcher.WidgetType()] = fetcher
}

func (m *Manager) HealthSourceNames() []string {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	fetchers := make([]Fetcher, 0, len(m.fetchers))
	for _, fetcher := range m.fetchers {
		fetchers = append(fetchers, fetcher)
	}
	m.mu.RUnlock()
	seen := make(map[string]struct{})
	var ids []string
	for _, fetcher := range fetchers {
		provider, ok := fetcher.(interface{ HealthSourceNames() []string })
		if !ok {
			continue
		}
		for _, id := range provider.HealthSourceNames() {
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// GetWidget returns a widget definition by type
func (m *Manager) GetWidget(widgetType WidgetType) *Widget {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.widgets[widgetType]
}

// GetAllWidgets returns all available widgets
func (m *Manager) GetAllWidgets() []*Widget {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]*Widget, 0, len(m.widgets))
	for _, w := range m.widgets {
		result = append(result, w)
	}
	return result
}

// GetWidgetsByCategory returns widgets filtered by category
func (m *Manager) GetWidgetsByCategory(category WidgetCategory) []*Widget {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var result []*Widget
	for _, w := range m.widgets {
		if w.Category == category {
			result = append(result, w)
		}
	}
	return result
}

// GetDefaultWidgets returns the default enabled widgets
func (m *Manager) GetDefaultWidgets() []string {
	if m.config != nil && len(m.config.DefaultWidgets) > 0 {
		return m.config.DefaultWidgets
	}
	// Default set
	return []string{"clock", "weather", "quicklinks", "calculator"}
}

// FetchWidgetData fetches data for a data widget
func (m *Manager) FetchWidgetData(ctx context.Context, widgetType WidgetType, params map[string]string) (*WidgetData, error) {
	m.mu.RLock()
	fetcher, ok := m.fetchers[widgetType]
	m.mu.RUnlock()

	if !ok {
		return &WidgetData{
			Type:      widgetType,
			Error:     "widget not available",
			UpdatedAt: time.Now(),
		}, nil
	}

	// Geolocation coordinates identify a precise location and must not remain
	// in cache keys or cached widget data after this one request.
	usesPreciseLocation := params["lat"] != "" || params["lon"] != ""
	cacheKey := ""
	if !usesPreciseLocation {
		cacheKey = m.buildCacheKey(widgetType, params)
	}
	if !usesPreciseLocation && m.cache != nil {
		if cached, ok := m.cache.GetCachedWidgetData(cacheKey); ok {
			return cached, nil
		}
	}

	// Fetch fresh data
	data, err := fetcher.Fetch(ctx, params)
	if err != nil {
		if !usesPreciseLocation && m.cache != nil {
			if lastGood, ok := m.cache.GetLastGoodWidgetData(cacheKey); ok {
				return lastGood, nil
			}
		}
		return &WidgetData{
			Type:      widgetType,
			Error:     err.Error(),
			UpdatedAt: time.Now(),
		}, nil
	}
	if data == nil {
		if !usesPreciseLocation && m.cache != nil {
			if lastGood, ok := m.cache.GetLastGoodWidgetData(cacheKey); ok {
				return lastGood, nil
			}
		}
		return &WidgetData{Type: widgetType, Error: "widget returned no data", UpdatedAt: time.Now()}, nil
	}
	if data.Error != "" && !usesPreciseLocation && m.cache != nil {
		if lastGood, ok := m.cache.GetLastGoodWidgetData(cacheKey); ok {
			return lastGood, nil
		}
	}
	if data.Error != "" {
		return data, nil
	}
	data.Type = widgetType

	// Cache the result
	if !usesPreciseLocation && m.cache != nil {
		m.cache.StoreWidgetData(cacheKey, data, fetcher.CacheDuration())
	}

	return data, nil
}

// buildCacheKey builds a cache key from widget type and params.
// Params are sorted by key first because Go map iteration order is
// randomized; without sorting, identical params could produce different
// key strings across calls, defeating the cache.
func (m *Manager) buildCacheKey(widgetType WidgetType, params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	values := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		values = append(values, k, params[k])
	}
	return cache.Key("widget:"+string(widgetType), values...)
}

// GetConfig returns the widgets configuration
func (m *Manager) GetConfig() *config.WidgetsConfig {
	return m.config
}

// ClearCache removes cached widget results after a provider configuration change.
func (m *Manager) ClearCache() {
	if m != nil && m.cache != nil {
		m.cache.Clear()
	}
}

// IsEnabled returns whether widgets are enabled
// Widgets are always enabled - users control via localStorage
func (m *Manager) IsEnabled() bool {
	return true
}

// IsWidgetEnabled checks if a specific widget type is enabled
// All widgets are always enabled - users control via localStorage
// Data widgets that require API keys will return appropriate errors from their fetchers
func (m *Manager) IsWidgetEnabled(widgetType WidgetType) bool {
	return true
}

// Close closes the manager and its internal cache
func (m *Manager) Close() {
	if m.cache != nil {
		m.cache.Close()
	}
}
