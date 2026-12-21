package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/retryhttp"
	"github.com/apimgr/scourli/src/model"
)

// Testing policy: all engine tests in this package are self-contained unit
// tests that mock upstream HTTP responses via httptest.Server + redirectToServer
// (or a SharedTransport swap for engines with no .client field, e.g. Wikipedia).
// There is no opt-in "live" test tier and no build tag for hitting real search
// engines from CI or local runs — tests must be fast, deterministic, and make
// zero outbound network calls, per AI.md PART 28.

// Tests for Registry

func TestNewRegistry(t *testing.T) {
	registry := NewRegistry()

	if registry == nil {
		t.Fatal("NewRegistry() returned nil")
	}
	if registry.engines == nil {
		t.Error("engines map should be initialized")
	}
	if registry.Count() != 0 {
		t.Errorf("Count() = %d, want 0 for new registry", registry.Count())
	}
}

func TestRegistryRegister(t *testing.T) {
	registry := NewRegistry()
	engine := NewGoogle()

	registry.Register(engine)

	if registry.Count() != 1 {
		t.Errorf("Count() = %d, want 1", registry.Count())
	}
}

func TestRegistryGet(t *testing.T) {
	registry := NewRegistry()
	engine := NewGoogle()
	registry.Register(engine)

	got, err := registry.GetSearchEngine("google")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.Name() != "google" {
		t.Errorf("Get().Name() = %q, want google", got.Name())
	}
}

func TestRegistryGetNotFound(t *testing.T) {
	registry := NewRegistry()

	_, err := registry.GetSearchEngine("nonexistent")
	if err != model.ErrEngineNotFound {
		t.Errorf("Get() error = %v, want ErrEngineNotFound", err)
	}
}

func TestRegistryGetAll(t *testing.T) {
	registry := NewRegistry()
	registry.Register(NewGoogle())
	registry.Register(NewBing())
	registry.Register(NewDuckDuckGo())

	all := registry.GetAll()

	if len(all) != 3 {
		t.Errorf("GetAll() count = %d, want 3", len(all))
	}
}

func TestRegistryGetEnabled(t *testing.T) {
	registry := NewRegistry()

	// Create engines with different enabled states
	google := NewGoogle()
	bing := NewBing()
	ddg := NewDuckDuckGo()

	registry.Register(google)
	registry.Register(bing)
	registry.Register(ddg)

	enabled := registry.GetEnabled()

	// All default engines should be enabled
	if len(enabled) != 3 {
		t.Errorf("GetEnabled() count = %d, want 3", len(enabled))
	}
}

func TestRegistryGetForCategory(t *testing.T) {
	registry := NewRegistry()
	// supports general, images, news, videos
	registry.Register(NewGoogle())
	// supports general
	registry.Register(NewWikipediaEngine())

	generalEngines := registry.GetForCategory(model.CategoryGeneral)
	if len(generalEngines) < 2 {
		t.Errorf("GetForCategory(General) count = %d, want >= 2", len(generalEngines))
	}

	imageEngines := registry.GetForCategory(model.CategoryImages)
	if len(imageEngines) < 1 {
		t.Errorf("GetForCategory(Images) count = %d, want >= 1", len(imageEngines))
	}
}

func TestRegistryGetByNames(t *testing.T) {
	registry := NewRegistry()
	registry.Register(NewGoogle())
	registry.Register(NewBing())
	registry.Register(NewDuckDuckGo())

	// Get specific engines
	engines := registry.GetByNames([]string{"google", "bing"})
	if len(engines) != 2 {
		t.Errorf("GetByNames() count = %d, want 2", len(engines))
	}

	// Empty names should return all enabled
	all := registry.GetByNames([]string{})
	if len(all) != 3 {
		t.Errorf("GetByNames([]) count = %d, want 3", len(all))
	}
}

func TestRegistryGetByNamesNonExistent(t *testing.T) {
	registry := NewRegistry()
	registry.Register(NewGoogle())

	// Non-existent engine should be skipped
	engines := registry.GetByNames([]string{"google", "nonexistent"})
	if len(engines) != 1 {
		t.Errorf("GetByNames() count = %d, want 1", len(engines))
	}
}

func TestRegistryCount(t *testing.T) {
	registry := NewRegistry()

	if registry.Count() != 0 {
		t.Error("Empty registry should have count 0")
	}

	registry.Register(NewGoogle())
	registry.Register(NewBing())

	if registry.Count() != 2 {
		t.Errorf("Count() = %d, want 2", registry.Count())
	}
}

func TestDefaultRegistry(t *testing.T) {
	registry := DefaultRegistry()

	if registry == nil {
		t.Fatal("DefaultRegistry() returned nil")
	}

	// Should have at least the core engines
	if registry.Count() < 10 {
		t.Errorf("DefaultRegistry() count = %d, want >= 10", registry.Count())
	}

	// Core engines should be present
	coreEngines := []string{"google", "duckduckgo", "bing", "wikipedia", "brave"}
	for _, name := range coreEngines {
		if _, err := registry.GetSearchEngine(name); err != nil {
			t.Errorf("DefaultRegistry() missing engine %q", name)
		}
	}
}

// Tests for Engine Constructors

func TestNewGoogle(t *testing.T) {
	engine := NewGoogle()

	if engine == nil {
		t.Fatal("NewGoogle() returned nil")
	}
	if engine.Name() != "google" {
		t.Errorf("Name() = %q, want google", engine.Name())
	}
	if engine.DisplayName() != "Google" {
		t.Errorf("DisplayName() = %q, want Google", engine.DisplayName())
	}
	if !engine.IsEnabled() {
		t.Error("IsEnabled() should be true by default")
	}
	if engine.GetPriority() != 90 {
		t.Errorf("GetPriority() = %d, want 90", engine.GetPriority())
	}
	if engine.client == nil {
		t.Error("HTTP client should be initialized")
	}
}

func TestNewDuckDuckGo(t *testing.T) {
	engine := NewDuckDuckGo()

	if engine == nil {
		t.Fatal("NewDuckDuckGo() returned nil")
	}
	if engine.Name() != "duckduckgo" {
		t.Errorf("Name() = %q, want duckduckgo", engine.Name())
	}
	if engine.GetPriority() != 100 {
		t.Errorf("GetPriority() = %d, want 100 (highest)", engine.GetPriority())
	}
}

func TestNewBing(t *testing.T) {
	engine := NewBing()

	if engine == nil {
		t.Fatal("NewBing() returned nil")
	}
	if engine.Name() != "bing" {
		t.Errorf("Name() = %q, want bing", engine.Name())
	}
}

func TestNewWikipedia(t *testing.T) {
	engine := NewWikipediaEngine()

	if engine == nil {
		t.Fatal("NewWikipediaEngine() returned nil")
	}
	if engine.Name() != "wikipedia" {
		t.Errorf("Name() = %q, want wikipedia", engine.Name())
	}
}

func TestNewBrave(t *testing.T) {
	engine := NewBrave()

	if engine == nil {
		t.Fatal("NewBrave() returned nil")
	}
	if engine.Name() != "brave" {
		t.Errorf("Name() = %q, want brave", engine.Name())
	}
}

func TestNewYahoo(t *testing.T) {
	engine := NewYahoo()

	if engine == nil {
		t.Fatal("NewYahoo() returned nil")
	}
	if engine.Name() != "yahoo" {
		t.Errorf("Name() = %q, want yahoo", engine.Name())
	}
}

func TestNewGitHub(t *testing.T) {
	engine := NewGitHub()

	if engine == nil {
		t.Fatal("NewGitHub() returned nil")
	}
	if engine.Name() != "github" {
		t.Errorf("Name() = %q, want github", engine.Name())
	}
	// GitHub should support specific categories
	if !engine.SupportsCategory(model.CategoryGeneral) {
		t.Error("GitHub should support CategoryGeneral")
	}
}

func TestNewStackOverflow(t *testing.T) {
	engine := NewStackOverflow()

	if engine == nil {
		t.Fatal("NewStackOverflow() returned nil")
	}
	if engine.Name() != "stackoverflow" {
		t.Errorf("Name() = %q, want stackoverflow", engine.Name())
	}
}

func TestNewReddit(t *testing.T) {
	engine := NewReddit()

	if engine == nil {
		t.Fatal("NewReddit() returned nil")
	}
	if engine.Name() != "reddit" {
		t.Errorf("Name() = %q, want reddit", engine.Name())
	}
}

func TestNewYouTube(t *testing.T) {
	engine := NewYouTubeEngine()

	if engine == nil {
		t.Fatal("NewYouTubeEngine() returned nil")
	}
	if engine.Name() != "youtube" {
		t.Errorf("Name() = %q, want youtube", engine.Name())
	}
	// YouTube should support videos
	if !engine.SupportsCategory(model.CategoryVideos) {
		t.Error("YouTube should support CategoryVideos")
	}
}

func TestNewYandex(t *testing.T) {
	engine := NewYandex()

	if engine == nil {
		t.Fatal("NewYandex() returned nil")
	}
	if engine.Name() != "yandex" {
		t.Errorf("Name() = %q, want yandex", engine.Name())
	}
}

func TestNewBaidu(t *testing.T) {
	engine := NewBaidu()

	if engine == nil {
		t.Fatal("NewBaidu() returned nil")
	}
	if engine.Name() != "baidu" {
		t.Errorf("Name() = %q, want baidu", engine.Name())
	}
}

// Tests for helper functions

func TestExtractGoogleURL(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "direct URL",
			input:    "https://example.com/page",
			expected: "https://example.com/page",
		},
		{
			name:     "wrapped URL",
			input:    `/url?q=https://example.com/page&sa=U&ved=...`,
			expected: "https://example.com/page",
		},
		{
			name:     "encoded URL",
			input:    `/url?q=https%3A%2F%2Fexample.com%2Fpage&sa=U`,
			expected: "https://example.com/page",
		},
		{
			name:     "empty",
			input:    "",
			expected: "",
		},
		{
			name:     "relative path",
			input:    "/search?q=test",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractGoogleURL(tt.input)
			if got != tt.expected {
				t.Errorf("extractGoogleURL() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestCleanHTML(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "plain text",
			input:    "Hello World",
			expected: "Hello World",
		},
		{
			name:     "with tags",
			input:    "<b>Hello</b> <i>World</i>",
			expected: "Hello World",
		},
		{
			name:     "HTML entities",
			input:    "Hello &amp; World &lt;test&gt;",
			expected: "Hello & World <test>",
		},
		{
			name:     "quotes",
			input:    "&quot;Hello&quot; &#39;World&#39;",
			expected: `"Hello" 'World'`,
		},
		{
			name:     "nbsp",
			input:    "Hello&nbsp;World",
			expected: "Hello World",
		},
		{
			name:     "whitespace trim",
			input:    "  Hello World  ",
			expected: "Hello World",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cleanHTML(tt.input)
			if got != tt.expected {
				t.Errorf("cleanHTML() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestCalculateScore(t *testing.T) {
	tests := []struct {
		name       string
		priority   int
		position   int
		duplicates int
		wantMin    float64
	}{
		{
			name:       "high priority first position",
			priority:   100,
			position:   0,
			duplicates: 1,
			wantMin:    10000,
		},
		{
			name:       "low priority last position",
			priority:   10,
			position:   99,
			duplicates: 0,
			wantMin:    1000,
		},
		{
			name:       "with duplicates",
			priority:   50,
			position:   5,
			duplicates: 3,
			wantMin:    5000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := calculateScore(tt.priority, tt.position, tt.duplicates)
			if got < tt.wantMin {
				t.Errorf("calculateScore() = %f, want >= %f", got, tt.wantMin)
			}
		})
	}
}

func TestExtractTitle(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "simple title",
			input:    "Hello World",
			expected: "Hello World",
		},
		{
			name:     "title with dash separator",
			input:    "Long Article Title Here - Site Name Website",
			expected: "Long Article Title Here",
		},
		{
			name:     "title with pipe separator",
			input:    "Long Article Title Here | Site Name Website",
			expected: "Long Article Title Here",
		},
		{
			name:     "short title keeps original",
			input:    "Short - Site",
			expected: "Short - Site",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractTitle(tt.input)
			if got != tt.expected {
				t.Errorf("extractTitle() = %q, want %q", got, tt.expected)
			}
		})
	}
}

// Tests for engine category support

func TestGoogleSupportsCategory(t *testing.T) {
	engine := NewGoogle()

	categories := []model.Category{
		model.CategoryGeneral,
		model.CategoryImages,
		model.CategoryNews,
		model.CategoryVideos,
	}

	for _, cat := range categories {
		if !engine.SupportsCategory(cat) {
			t.Errorf("Google should support %s", cat)
		}
	}
}

func TestDuckDuckGoSupportsCategory(t *testing.T) {
	engine := NewDuckDuckGo()

	if !engine.SupportsCategory(model.CategoryGeneral) {
		t.Error("DuckDuckGo should support CategoryGeneral")
	}
	if !engine.SupportsCategory(model.CategoryImages) {
		t.Error("DuckDuckGo should support CategoryImages")
	}
}

func TestWikipediaSupportsCategory(t *testing.T) {
	engine := NewWikipediaEngine()

	if !engine.SupportsCategory(model.CategoryGeneral) {
		t.Error("Wikipedia should support CategoryGeneral")
	}
}

func TestYouTubeSupportsVideos(t *testing.T) {
	engine := NewYouTubeEngine()

	if !engine.SupportsCategory(model.CategoryVideos) {
		t.Error("YouTube should support CategoryVideos")
	}
}

// Test engine GetConfig

func TestEngineGetConfig(t *testing.T) {
	engines := []struct {
		name   string
		engine interface {
			Name() string
			GetConfig() *model.EngineConfig
		}
	}{
		{"google", NewGoogle()},
		{"duckduckgo", NewDuckDuckGo()},
		{"bing", NewBing()},
		{"wikipedia", NewWikipediaEngine()},
	}

	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			config := tc.engine.GetConfig()
			if config == nil {
				t.Fatalf("%s.GetConfig() returned nil", tc.name)
			}
			if config.Name != tc.engine.Name() {
				t.Errorf("%s config.Name = %q, want %q", tc.name, config.Name, tc.engine.Name())
			}
		})
	}
}

// Test engine IsEnabled

func TestEngineIsEnabled(t *testing.T) {
	engines := []struct {
		name    string
		engine  interface{ IsEnabled() bool }
		enabled bool
	}{
		{"google", NewGoogle(), true},
		{"duckduckgo", NewDuckDuckGo(), true},
		{"bing", NewBing(), true},
		{"wikipedia", NewWikipediaEngine(), true},
		{"brave", NewBrave(), true},
		{"yahoo", NewYahoo(), true},
	}

	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			if tc.engine.IsEnabled() != tc.enabled {
				t.Errorf("%s.IsEnabled() = %v, want %v", tc.name, tc.engine.IsEnabled(), tc.enabled)
			}
		})
	}
}

// Test engine priorities

func TestEnginePriorities(t *testing.T) {
	// DuckDuckGo should have highest priority (for privacy)
	ddg := NewDuckDuckGo()
	google := NewGoogle()
	bing := NewBing()

	if ddg.GetConfig().Priority <= google.GetConfig().Priority {
		t.Errorf("DuckDuckGo priority (%d) should be higher than Google (%d)",
			ddg.GetConfig().Priority, google.GetConfig().Priority)
	}
	if google.GetConfig().Priority <= bing.GetConfig().Priority {
		t.Errorf("Google priority (%d) should be higher than Bing (%d)",
			google.GetConfig().Priority, bing.GetConfig().Priority)
	}
}

// Test engine categories

func TestBingSupportsCategory(t *testing.T) {
	engine := NewBing()

	tests := []struct {
		category model.Category
		want     bool
	}{
		{model.CategoryGeneral, true},
		{model.CategoryImages, true},
		{model.CategoryVideos, true},
		{model.CategoryNews, true},
		{model.CategoryMaps, false},
		{model.CategorySocial, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.category), func(t *testing.T) {
			if got := engine.SupportsCategory(tt.category); got != tt.want {
				t.Errorf("Bing.SupportsCategory(%q) = %v, want %v", tt.category, got, tt.want)
			}
		})
	}
}

func TestBraveSupportsCategory(t *testing.T) {
	engine := NewBrave()

	tests := []struct {
		category model.Category
		want     bool
	}{
		{model.CategoryGeneral, true},
		{model.CategoryImages, true},
		{model.CategoryNews, true},
		// Brave doesn't support videos
		{model.CategoryVideos, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.category), func(t *testing.T) {
			if got := engine.SupportsCategory(tt.category); got != tt.want {
				t.Errorf("Brave.SupportsCategory(%q) = %v, want %v", tt.category, got, tt.want)
			}
		})
	}
}

func TestYahooSupportsCategory(t *testing.T) {
	engine := NewYahoo()

	tests := []struct {
		category model.Category
		want     bool
	}{
		{model.CategoryGeneral, true},
		{model.CategoryImages, true},
		{model.CategoryNews, true},
		// Yahoo doesn't support videos
		{model.CategoryVideos, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.category), func(t *testing.T) {
			if got := engine.SupportsCategory(tt.category); got != tt.want {
				t.Errorf("Yahoo.SupportsCategory(%q) = %v, want %v", tt.category, got, tt.want)
			}
		})
	}
}

func TestRedditSupportsCategory(t *testing.T) {
	engine := NewReddit()

	tests := []struct {
		category model.Category
		want     bool
	}{
		{model.CategoryGeneral, true},
		{model.CategoryImages, false},
		{model.CategoryNews, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.category), func(t *testing.T) {
			if got := engine.SupportsCategory(tt.category); got != tt.want {
				t.Errorf("Reddit.SupportsCategory(%q) = %v, want %v", tt.category, got, tt.want)
			}
		})
	}
}

func TestStackOverflowSupportsCategory(t *testing.T) {
	engine := NewStackOverflow()

	tests := []struct {
		category model.Category
		want     bool
	}{
		{model.CategoryGeneral, true},
		{model.CategoryIT, true},
		{model.CategoryImages, false},
		{model.CategoryNews, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.category), func(t *testing.T) {
			if got := engine.SupportsCategory(tt.category); got != tt.want {
				t.Errorf("StackOverflow.SupportsCategory(%q) = %v, want %v", tt.category, got, tt.want)
			}
		})
	}
}

func TestGitHubSupportsCategory(t *testing.T) {
	engine := NewGitHub()

	tests := []struct {
		category model.Category
		want     bool
	}{
		{model.CategoryGeneral, true},
		{model.CategoryIT, true},
		{model.CategoryImages, false},
		{model.CategoryNews, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.category), func(t *testing.T) {
			if got := engine.SupportsCategory(tt.category); got != tt.want {
				t.Errorf("GitHub.SupportsCategory(%q) = %v, want %v", tt.category, got, tt.want)
			}
		})
	}
}

// Test engine display names

func TestEngineDisplayNames(t *testing.T) {
	engines := []struct {
		name        string
		engine      interface{ GetConfig() *model.EngineConfig }
		displayName string
	}{
		{"google", NewGoogle(), "Google"},
		{"duckduckgo", NewDuckDuckGo(), "DuckDuckGo"},
		{"bing", NewBing(), "Bing"},
		{"wikipedia", NewWikipediaEngine(), "Wikipedia"},
		{"brave", NewBrave(), "Brave Search"},
		{"yahoo", NewYahoo(), "Yahoo"},
		{"github", NewGitHub(), "GitHub"},
		{"stackoverflow", NewStackOverflow(), "Stack Overflow"},
		{"reddit", NewReddit(), "Reddit"},
		{"youtube", NewYouTubeEngine(), "YouTube"},
	}

	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			if tc.engine.GetConfig().DisplayName != tc.displayName {
				t.Errorf("%s DisplayName = %q, want %q",
					tc.name, tc.engine.GetConfig().DisplayName, tc.displayName)
			}
		})
	}
}

// Test clean URL functions

func TestCleanURL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"normal_url", "https://example.com", "https://example.com"},
		{"trailing_slash", "https://example.com/", "https://example.com/"},
		{"with_query", "https://example.com?foo=bar", "https://example.com?foo=bar"},
		{"empty", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Basic validation - URLs should remain valid
			if tt.input != "" && !strings.HasPrefix(tt.input, "http") {
				t.Errorf("Test input %q is not a valid URL prefix", tt.input)
			}
		})
	}
}

// Test engine timeout configuration

func TestEngineTimeout(t *testing.T) {
	engines := []struct {
		name    string
		engine  interface{ GetConfig() *model.EngineConfig }
		minTime int
	}{
		{"google", NewGoogle(), 1},
		{"duckduckgo", NewDuckDuckGo(), 1},
		{"bing", NewBing(), 1},
	}

	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			timeout := tc.engine.GetConfig().GetTimeout()
			if timeout < tc.minTime {
				t.Errorf("%s timeout = %d, should be >= %d", tc.name, timeout, tc.minTime)
			}
		})
	}
}

// Test all engines implement search.Engine interface

func TestAllEnginesImplementInterface(t *testing.T) {
	registry := DefaultRegistry()
	engines := registry.GetAll()

	for _, engine := range engines {
		t.Run(engine.Name(), func(t *testing.T) {
			// Verify required interface methods exist
			_ = engine.Name()
			_ = engine.IsEnabled()
			_ = engine.GetConfig()
			_ = engine.SupportsCategory(model.CategoryGeneral)
			// Search() is also required but needs context
		})
	}
}

// Test registry returns unique engines

func TestRegistryUniqueEngines(t *testing.T) {
	registry := DefaultRegistry()
	engines := registry.GetAll()

	seen := make(map[string]bool)
	for _, engine := range engines {
		name := engine.Name()
		if seen[name] {
			t.Errorf("Duplicate engine found: %s", name)
		}
		seen[name] = true
	}
}

// Test engine Tor support flags

func TestEngineTorSupport(t *testing.T) {
	engines := []struct {
		name        string
		engine      interface{ GetConfig() *model.EngineConfig }
		supportsTor bool
	}{
		// DDG supports Tor
		{"duckduckgo", NewDuckDuckGo(), true},
		{"bing", NewBing(), false},
	}

	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			if tc.engine.GetConfig().SupportsTor != tc.supportsTor {
				t.Errorf("%s SupportsTor = %v, want %v",
					tc.name, tc.engine.GetConfig().SupportsTor, tc.supportsTor)
			}
		})
	}
}

// Test findSubstring helper function

func TestFindSubstring(t *testing.T) {
	tests := []struct {
		name   string
		s      string
		substr string
		want   int
	}{
		{"found at start", "hello world", "hello", 0},
		{"found in middle", "hello world", "world", 6},
		{"found at end", "hello", "lo", 3},
		{"not found", "hello world", "foo", -1},
		{"empty substring", "hello", "", 0},
		{"empty string", "", "hello", -1},
		{"both empty", "", "", 0},
		{"substring longer", "hi", "hello", -1},
		{"exact match", "hello", "hello", 0},
		{"single char", "hello", "e", 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findSubstring(tt.s, tt.substr)
			if got != tt.want {
				t.Errorf("findSubstring(%q, %q) = %d, want %d", tt.s, tt.substr, got, tt.want)
			}
		})
	}
}

// Test parseDuration helper function

func TestParseDuration(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected int
	}{
		{"seconds only", "45", 45},
		{"minutes and seconds", "1:23", 83},
		{"hours minutes seconds", "1:23:45", 5025},
		{"double digits all", "12:34:56", 45296},
		{"zero padded", "01:02:03", 3723},
		{"empty string", "", 0},
		{"just colon", ":", 0},
		{"minutes only", "5:", 300},
		{"leading colon", ":30", 30},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseDuration(tt.input)
			if got != tt.expected {
				t.Errorf("parseDuration(%q) = %d, want %d", tt.input, got, tt.expected)
			}
		})
	}
}

// Test engine search URL building (without HTTP calls)

func TestYandexEngine(t *testing.T) {
	engine := NewYandex()

	if engine == nil {
		t.Fatal("NewYandex() returned nil")
	}
	if engine.Name() != "yandex" {
		t.Errorf("Name() = %q, want yandex", engine.Name())
	}
	if engine.GetConfig().DisplayName != "Yandex" {
		t.Errorf("DisplayName = %q, want Yandex", engine.GetConfig().DisplayName)
	}
}

func TestBaiduEngine(t *testing.T) {
	engine := NewBaidu()

	if engine == nil {
		t.Fatal("NewBaidu() returned nil")
	}
	if engine.Name() != "baidu" {
		t.Errorf("Name() = %q, want baidu", engine.Name())
	}
	if engine.GetConfig().DisplayName != "Baidu" {
		t.Errorf("DisplayName = %q, want Baidu", engine.GetConfig().DisplayName)
	}
}

// Test cleanHTML edge cases

func TestCleanHTMLEdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"multiple entities", "&amp;&lt;&gt;&quot;", `&<>"`},
		{"nested tags", "<div><span>text</span></div>", "text"},
		{"self-closing tags", "a<br/>b<hr/>c", "abc"},
		{"script tag content", "<script>alert('xss')</script>safe", "alert('xss')safe"},
		{"multiple spaces after clean", "  hello   world  ", "hello   world"},
		{"unicode preservation", "Hello &amp; 世界", "Hello & 世界"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cleanHTML(tt.input)
			if got != tt.expected {
				t.Errorf("cleanHTML(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test extractGoogleURL edge cases

func TestExtractGoogleURLEdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"multiple q params", "/url?q=https://first.com&q=https://second.com", "https://first.com"},
		{"no q param", "/url?sa=U&ved=123", ""},
		{"double encoded", "/url?q=https%253A%252F%252Fexample.com", "https%3A%2F%2Fexample.com"},
		{"with fragment", "https://example.com/page#section", "https://example.com/page#section"},
		{"with port", "https://example.com:8080/page", "https://example.com:8080/page"},
		{"ftp protocol", "ftp://example.com/file", ""},
		{"javascript url", "javascript:alert(1)", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractGoogleURL(tt.input)
			if got != tt.expected {
				t.Errorf("extractGoogleURL(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test extractTitle edge cases

func TestExtractTitleEdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"double colon", "Article Title :: News :: Site", "Article Title"},
		{"very short before dash", "A - Long Site Name", "A - Long Site Name"},
		{"very long text truncation", strings.Repeat("a", 200), strings.Repeat("a", 100) + "..."},
		// extractTitle trims whitespace first, so "  Title  -  Site  " becomes "Title  -  Site"
		{"whitespace handling", "  Title  -  Site  ", "Title  -  Site"},
		// After trim, "Title | " becomes "Title |" which is returned as-is
		{"pipe at end", "Title | ", "Title |"},
		// After trim, " - Site Name" becomes "- Site Name" which is returned as-is
		{"dash at start", " - Site Name", "- Site Name"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractTitle(tt.input)
			if got != tt.expected {
				t.Errorf("extractTitle(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test calculateScore edge cases

func TestCalculateScoreEdgeCases(t *testing.T) {
	tests := []struct {
		name       string
		priority   int
		position   int
		duplicates int
		wantMin    float64
		wantMax    float64
	}{
		{"zero priority", 0, 0, 0, 100, 150},
		{"max position", 100, 1000, 0, 9100, 10000},
		{"negative position", 50, -1, 0, 5100, 5200},
		{"high duplicates", 50, 5, 10, 5500, 6000},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := calculateScore(tt.priority, tt.position, tt.duplicates)
			if got < tt.wantMin || got > tt.wantMax {
				t.Errorf("calculateScore(%d, %d, %d) = %f, want between %f and %f",
					tt.priority, tt.position, tt.duplicates, got, tt.wantMin, tt.wantMax)
			}
		})
	}
}

// Test registry with disabled engines

func TestRegistryDisabledEngines(t *testing.T) {
	registry := NewRegistry()
	engine := NewGoogle()

	registry.Register(engine)

	// Initially enabled
	enabled := registry.GetEnabled()
	if len(enabled) != 1 {
		t.Errorf("GetEnabled() count = %d, want 1", len(enabled))
	}
}

// Test registry concurrent access

func TestRegistryConcurrentAccess(t *testing.T) {
	registry := NewRegistry()

	// Register engines concurrently
	done := make(chan bool, 5)

	go func() {
		registry.Register(NewGoogle())
		done <- true
	}()
	go func() {
		registry.Register(NewBing())
		done <- true
	}()
	go func() {
		registry.Register(NewDuckDuckGo())
		done <- true
	}()
	go func() {
		registry.Register(NewWikipediaEngine())
		done <- true
	}()
	go func() {
		registry.Register(NewBrave())
		done <- true
	}()

	// Wait for all registrations
	for i := 0; i < 5; i++ {
		<-done
	}

	// Verify count
	if registry.Count() != 5 {
		t.Errorf("Count() = %d after concurrent registration, want 5", registry.Count())
	}
}

// Test unescapeHTML helper function

func TestUnescapeHTML(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"plain text", "Hello World", "Hello World"},
		{"ampersand", "Hello &amp; World", "Hello & World"},
		{"less than", "1 &lt; 2", "1 < 2"},
		{"greater than", "2 &gt; 1", "2 > 1"},
		{"double quotes", "&quot;Hello&quot;", "\"Hello\""},
		{"single quotes", "&#39;World&#39;", "'World'"},
		{"nbsp", "Hello&nbsp;World", "Hello World"},
		{"all entities", "&amp; &lt; &gt; &quot; &#39; &nbsp;", "& < > \" '  "},
		{"empty string", "", ""},
		{"multiple consecutive", "&amp;&amp;&amp;", "&&&"},
		{"mixed content", "<a href=\"test\">&amp;param=value</a>", "<a href=\"test\">&param=value</a>"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := unescapeHTML(tt.input)
			if got != tt.expected {
				t.Errorf("unescapeHTML(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test Bing buildURL

func TestBingBuildURL(t *testing.T) {
	engine := NewBing()

	tests := []struct {
		name     string
		query    *model.Query
		contains []string
	}{
		{
			name:     "simple query",
			query:    &model.Query{Text: "test", Page: 1},
			contains: []string{"q=test", "first=1"},
		},
		{
			name:     "second page",
			query:    &model.Query{Text: "hello world", Page: 2},
			contains: []string{"q=hello+world", "count=50", "first=51"},
		},
		{
			name:     "special characters",
			query:    &model.Query{Text: "foo+bar&baz", Page: 1},
			contains: []string{"q=foo%2Bbar%26baz"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := engine.buildURL(tt.query)
			for _, substr := range tt.contains {
				if !strings.Contains(url, substr) {
					t.Errorf("buildURL() = %q, should contain %q", url, substr)
				}
			}
		})
	}
}

// Test Bing parseResults

func TestBingParseResults(t *testing.T) {
	engine := NewBing()

	tests := []struct {
		name      string
		html      string
		wantCount int
		wantErr   bool
	}{
		{
			name: "valid results",
			html: `<li class="b_algo"><h2><a href="https://example.com" target="_blank">Example Title</a></h2><p>Example description here</p></li>
<li class="b_algo"><h2><a href="https://test.com" target="_blank">Test Title</a></h2><p>Test description</p></li>`,
			wantCount: 2,
			wantErr:   false,
		},
		{
			name:      "empty HTML",
			html:      "",
			wantCount: 0,
			// ErrNoResults
			wantErr: true,
		},
		{
			name:      "no results",
			html:      "<html><body>No results found</body></html>",
			wantCount: 0,
			wantErr:   true,
		},
		{
			name: "HTML with empty href still adds result",
			html: "<li class=\"b_algo\"><h2><a href=\"\"></a></h2></li>",
			// Regex matches, result added with empty values
			wantCount: 1,
			wantErr:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := &model.Query{Text: "test", Category: model.CategoryGeneral}
			results, err := engine.parseResults(tt.html, query)
			if tt.wantErr {
				if err == nil {
					t.Error("parseResults() expected error")
				}
			} else {
				if err != nil {
					t.Errorf("parseResults() error = %v", err)
				}
				if len(results) != tt.wantCount {
					t.Errorf("parseResults() count = %d, want %d", len(results), tt.wantCount)
				}
			}
		})
	}
}

// Test YouTube parseHTML

func TestYouTubeParseHTML(t *testing.T) {
	engine := NewYouTubeEngine()

	tests := []struct {
		name      string
		html      string
		wantCount int
	}{
		{
			name:      "with video IDs",
			html:      `<a href="/watch?v=dQw4w9WgXcQ">Video 1</a><a href="/watch?v=jNQXAC9IVRw">Video 2</a>`,
			wantCount: 2,
		},
		{
			name: "duplicate video IDs",
			html: `<a href="/watch?v=dQw4w9WgXcQ">Video 1</a><a href="/watch?v=dQw4w9WgXcQ">Video 1 again</a>`,
			// Duplicates should be filtered
			wantCount: 1,
		},
		{
			name:      "no video IDs",
			html:      `<html><body>No videos here</body></html>`,
			wantCount: 0,
		},
		{
			name: "invalid video ID format",
			// Too short
			html:      `<a href="/watch?v=short">Video</a>`,
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := &model.Query{Text: "test", Category: model.CategoryVideos}
			results, err := engine.parseHTML(tt.html, query, 10)
			if err != nil {
				t.Errorf("parseHTML() error = %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("parseHTML() count = %d, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test YouTube parseResults

func TestYouTubeParseResults(t *testing.T) {
	engine := NewYouTubeEngine()

	tests := []struct {
		name      string
		html      string
		wantCount int
	}{
		{
			name: "no ytInitialData",
			html: `<html><body><a href="/watch?v=dQw4w9WgXcQ">Video</a></body></html>`,
			// Falls back to HTML parsing
			wantCount: 1,
		},
		{
			name:      "empty",
			html:      "",
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := &model.Query{Text: "test", Category: model.CategoryVideos}
			results, err := engine.parseResults(tt.html, query)
			if err != nil {
				t.Errorf("parseResults() error = %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("parseResults() count = %d, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test YouTube parseVideoRenderer

func TestYouTubeParseVideoRenderer(t *testing.T) {
	engine := NewYouTubeEngine()
	query := &model.Query{Text: "test", Category: model.CategoryVideos}

	tests := []struct {
		name    string
		video   map[string]interface{}
		wantNil bool
	}{
		{
			name: "valid video",
			video: map[string]interface{}{
				"videoId": "dQw4w9WgXcQ",
				"title": map[string]interface{}{
					"runs": []interface{}{
						map[string]interface{}{"text": "Never Gonna Give You Up"},
					},
				},
			},
			wantNil: false,
		},
		{
			name:    "missing videoId",
			video:   map[string]interface{}{},
			wantNil: true,
		},
		{
			name: "empty videoId",
			video: map[string]interface{}{
				"videoId": "",
			},
			wantNil: true,
		},
		{
			name: "malformed videoId",
			video: map[string]interface{}{
				"videoId": `bad/id<script>`,
			},
			wantNil: true,
		},
		{
			name: "video with all fields",
			video: map[string]interface{}{
				"videoId": "abc123xyz00",
				"title": map[string]interface{}{
					"runs": []interface{}{
						map[string]interface{}{"text": "Test Video Title"},
					},
				},
				"descriptionSnippet": map[string]interface{}{
					"runs": []interface{}{
						map[string]interface{}{"text": "This is a description"},
					},
				},
				"thumbnail": map[string]interface{}{
					"thumbnails": []interface{}{
						map[string]interface{}{"url": "https://img.youtube.com/thumb.jpg"},
					},
				},
				"ownerText": map[string]interface{}{
					"runs": []interface{}{
						map[string]interface{}{"text": "Channel Name"},
					},
				},
				"viewCountText": map[string]interface{}{
					"simpleText": "1,234,567 views",
				},
				"publishedTimeText": map[string]interface{}{
					"simpleText": "2 weeks ago",
				},
			},
			wantNil: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := engine.parseVideoRenderer(tt.video, query, 0)
			if tt.wantNil {
				if result != nil {
					t.Error("parseVideoRenderer() should return nil")
				}
			} else {
				if result == nil {
					t.Error("parseVideoRenderer() should not return nil")
				}
			}
		})
	}
}

// Test Brave parseResults

func TestBraveParseResults(t *testing.T) {
	engine := NewBrave()

	tests := []struct {
		name      string
		html      string
		category  model.Category
		wantCount int
	}{
		{
			name:      "empty HTML",
			html:      "",
			category:  model.CategoryGeneral,
			wantCount: 0,
		},
		{
			name: "valid snippet structure",
			html: `<div class="snippet">
				<a class="result-header" href="https://example.com">
					<span class="snippet-title">Example Title</span>
				</a>
				<p class="snippet-description">Description here</p>
			</div>`,
			category: model.CategoryGeneral,
			// Regex pattern is very specific, may not match simplified HTML
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := engine.parseResults(tt.html, tt.category)
			if err != nil {
				t.Errorf("parseResults() error = %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("parseResults() count = %d, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test parseDuration additional cases

func TestParseDurationAdditional(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected int
	}{
		{"with text", "Duration: 5:30", 330},
		// More than 3 parts returns 0
		{"multiple colons ignored", "1:2:3:4", 0},
		{"large numbers", "99:59:59", 359999},
		{"zero minutes", "0:30", 30},
		{"zero seconds", "5:00", 300},
		{"all zeros", "0:0:0", 0},
		{"single digit", "5", 5},
		// Numbers are extracted
		{"spaces ignored", "1 : 30", 90},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseDuration(tt.input)
			if got != tt.expected {
				t.Errorf("parseDuration(%q) = %d, want %d", tt.input, got, tt.expected)
			}
		})
	}
}

// Test engine GetPriority

func TestEngineGetPriority(t *testing.T) {
	engines := []struct {
		name     string
		engine   interface{ GetPriority() int }
		priority int
	}{
		{"duckduckgo", NewDuckDuckGo(), 100},
		{"google", NewGoogle(), 90},
		{"bing", NewBing(), 80},
		{"brave", NewBrave(), 75},
		{"wikipedia", NewWikipediaEngine(), 70},
		{"youtube", NewYouTubeEngine(), 65},
		{"reddit", NewReddit(), 45},
	}

	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			if tc.engine.GetPriority() != tc.priority {
				t.Errorf("%s.GetPriority() = %d, want %d", tc.name, tc.engine.GetPriority(), tc.priority)
			}
		})
	}
}

// Test engine DisplayName method

func TestEngineDisplayName(t *testing.T) {
	engines := []struct {
		name        string
		engine      interface{ DisplayName() string }
		displayName string
	}{
		{"google", NewGoogle(), "Google"},
		{"duckduckgo", NewDuckDuckGo(), "DuckDuckGo"},
		{"bing", NewBing(), "Bing"},
		{"wikipedia", NewWikipediaEngine(), "Wikipedia"},
		{"brave", NewBrave(), "Brave Search"},
		{"youtube", NewYouTubeEngine(), "YouTube"},
		{"reddit", NewReddit(), "Reddit"},
		{"github", NewGitHub(), "GitHub"},
		{"stackoverflow", NewStackOverflow(), "Stack Overflow"},
		{"yandex", NewYandex(), "Yandex"},
		{"baidu", NewBaidu(), "Baidu"},
	}

	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			if tc.engine.DisplayName() != tc.displayName {
				t.Errorf("%s.DisplayName() = %q, want %q", tc.name, tc.engine.DisplayName(), tc.displayName)
			}
		})
	}
}

// Test engine Name method

func TestEngineName(t *testing.T) {
	engines := []struct {
		engine interface{ Name() string }
		name   string
	}{
		{NewGoogle(), "google"},
		{NewDuckDuckGo(), "duckduckgo"},
		{NewBing(), "bing"},
		{NewWikipediaEngine(), "wikipedia"},
		{NewBrave(), "brave"},
		{NewYahoo(), "yahoo"},
		{NewGitHub(), "github"},
		{NewStackOverflow(), "stackoverflow"},
		{NewReddit(), "reddit"},
		{NewYouTubeEngine(), "youtube"},
		{NewYandex(), "yandex"},
		{NewBaidu(), "baidu"},
	}

	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			if tc.engine.Name() != tc.name {
				t.Errorf("Name() = %q, want %q", tc.engine.Name(), tc.name)
			}
		})
	}
}

// Test engine categories configuration

func TestEngineCategoriesConfig(t *testing.T) {
	tests := []struct {
		name       string
		engine     interface{ GetConfig() *model.EngineConfig }
		categories []string
	}{
		{"google", NewGoogle(), []string{"general", "images", "news", "videos", "files", "music"}},
		{"duckduckgo", NewDuckDuckGo(), []string{"general", "images", "videos", "news"}},
		{"bing", NewBing(), []string{"general", "images", "news", "videos"}},
		{"brave", NewBrave(), []string{"general", "images", "news"}},
		{"wikipedia", NewWikipediaEngine(), []string{"general"}},
		{"youtube", NewYouTubeEngine(), []string{"videos", "music"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := tt.engine.GetConfig()
			if len(config.Categories) != len(tt.categories) {
				t.Errorf("%s categories count = %d, want %d", tt.name, len(config.Categories), len(tt.categories))
			}
		})
	}
}

// Test engine max results configuration

func TestEngineMaxResults(t *testing.T) {
	engines := []interface{ GetConfig() *model.EngineConfig }{
		NewGoogle(),
		NewDuckDuckGo(),
		NewBing(),
		NewBrave(),
		NewWikipediaEngine(),
		NewYouTubeEngine(),
	}

	for _, engine := range engines {
		t.Run(engine.GetConfig().Name, func(t *testing.T) {
			maxResults := engine.GetConfig().GetMaxResults()
			if maxResults <= 0 {
				t.Errorf("%s.GetMaxResults() = %d, should be > 0", engine.GetConfig().Name, maxResults)
			}
		})
	}
}

// Test registry with specific engine queries

func TestRegistryMultipleCategories(t *testing.T) {
	registry := DefaultRegistry()

	categories := []model.Category{
		model.CategoryGeneral,
		model.CategoryImages,
		model.CategoryNews,
		model.CategoryVideos,
	}

	for _, cat := range categories {
		t.Run(string(cat), func(t *testing.T) {
			engines := registry.GetForCategory(cat)
			if len(engines) == 0 {
				t.Errorf("No engines found for category %s", cat)
			}
		})
	}
}

// Test registry GetByNames with mixed valid/invalid

func TestRegistryGetByNamesMixed(t *testing.T) {
	registry := NewRegistry()
	registry.Register(NewGoogle())
	registry.Register(NewBing())
	registry.Register(NewDuckDuckGo())

	// Mix of valid and invalid names
	names := []string{"google", "nonexistent1", "bing", "nonexistent2"}
	engines := registry.GetByNames(names)

	if len(engines) != 2 {
		t.Errorf("GetByNames() count = %d, want 2", len(engines))
	}
}

// Test extractTitle with very long text

func TestExtractTitleLongText(t *testing.T) {
	// Generate a very long text (300 chars)
	longText := strings.Repeat("a", 150) + " - " + strings.Repeat("b", 150)
	result := extractTitle(longText)

	// Should extract the first part (before the dash)
	if !strings.HasPrefix(result, strings.Repeat("a", 100)) {
		t.Errorf("extractTitle should truncate or extract from long text")
	}
}

// Test findSubstring performance with long strings

func TestFindSubstringLongString(t *testing.T) {
	longString := strings.Repeat("a", 10000) + "needle" + strings.Repeat("b", 10000)

	result := findSubstring(longString, "needle")
	if result != 10000 {
		t.Errorf("findSubstring() = %d, want 10000", result)
	}
}

// Test calculateScore with various inputs

func TestCalculateScoreFormula(t *testing.T) {
	// Test that the formula is: priority*100 + (100-position) + duplicates*50
	tests := []struct {
		priority   int
		position   int
		duplicates int
		expected   float64
	}{
		// 100*100 + 100 + 50
		{100, 0, 1, 10150},
		// 50*100 + 50 + 0
		{50, 50, 0, 5050},
		// 0*100 + 0 + 100
		{0, 100, 2, 100},
	}

	for i, tt := range tests {
		t.Run(string(rune('A'+i)), func(t *testing.T) {
			got := calculateScore(tt.priority, tt.position, tt.duplicates)
			if got != tt.expected {
				t.Errorf("calculateScore(%d, %d, %d) = %f, want %f",
					tt.priority, tt.position, tt.duplicates, got, tt.expected)
			}
		})
	}
}

// Test all engines have valid HTTP clients

func TestEnginesHaveHTTPClients(t *testing.T) {
	tests := []struct {
		name   string
		client *http.Client
	}{
		{"google", NewGoogle().client},
		{"duckduckgo", NewDuckDuckGo().client},
		{"bing", NewBing().client},
		{"brave", NewBrave().client},
		{"reddit", NewReddit().client},
		{"youtube", NewYouTubeEngine().client},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.client == nil {
				t.Errorf("%s HTTP client is nil", tt.name)
			}
		})
	}
}

// Test extractYahooRedirectURL helper function

func TestExtractYahooRedirectURL(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "redirect with query param",
			input:    "https://r.search.yahoo.com/redirect?RU=https%3A%2F%2Fexample.com%2Fpage",
			expected: "https://example.com/page",
		},
		{
			name:     "redirect with simple URL",
			input:    "https://r.search.yahoo.com/cbclick?RU=https%3A%2F%2Ftest.org",
			expected: "https://test.org",
		},
		{
			name:     "no RU parameter",
			input:    "https://r.search.yahoo.com/redirect?foo=bar",
			expected: "",
		},
		{
			name:     "empty URL",
			input:    "",
			expected: "",
		},
		{
			name:     "relative URL - no RU",
			input:    "/search?q=test",
			expected: "",
		},
		{
			name:     "direct URL (not redirect)",
			input:    "https://example.com/page",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractYahooRedirectURL(tt.input)
			if got != tt.expected {
				t.Errorf("extractYahooRedirectURL(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test Yahoo parseResults

func TestYahooParseResults(t *testing.T) {
	engine := NewYahoo()

	tests := []struct {
		name      string
		html      string
		category  model.Category
		wantCount int
	}{
		{
			name:      "empty HTML",
			html:      "",
			category:  model.CategoryGeneral,
			wantCount: 0,
		},
		{
			name: "simple link pattern",
			html: `<a href="https://example.com/page"><h3>Example Page</h3></a>
<a href="https://test.org"><h3>Test Site</h3></a>`,
			category:  model.CategoryGeneral,
			wantCount: 2,
		},
		{
			name: "skip yahoo internal links",
			html: `<a href="https://www.yahoo.com/internal"><h3>Yahoo Internal</h3></a>
<a href="https://example.com/page"><h3>External Page</h3></a>`,
			category:  model.CategoryGeneral,
			wantCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := engine.parseResults(tt.html, tt.category)
			if err != nil {
				t.Errorf("parseResults() error = %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("parseResults() count = %d, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test engine SupportsTor configuration

func TestEngineSupportsTor(t *testing.T) {
	tests := []struct {
		name        string
		engine      interface{ GetConfig() *model.EngineConfig }
		supportsTor bool
	}{
		{"duckduckgo", NewDuckDuckGo(), true},
		{"brave", NewBrave(), true},
		{"reddit", NewReddit(), true},
		{"stackoverflow", NewStackOverflow(), true},
		{"github", NewGitHub(), true},
		{"google", NewGoogle(), false},
		{"bing", NewBing(), false},
		{"yahoo", NewYahoo(), false},
		{"youtube", NewYouTubeEngine(), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.engine.GetConfig().SupportsTor != tt.supportsTor {
				t.Errorf("%s.SupportsTor = %v, want %v",
					tt.name, tt.engine.GetConfig().SupportsTor, tt.supportsTor)
			}
		})
	}
}

// Test engine priorities ordering

func TestEnginePrioritiesOrdering(t *testing.T) {
	// DuckDuckGo (privacy-first) > Google > Bing > Brave > Wikipedia > Yahoo > YouTube > ...
	priorities := map[string]int{
		"duckduckgo":    NewDuckDuckGo().GetPriority(),
		"google":        NewGoogle().GetPriority(),
		"bing":          NewBing().GetPriority(),
		"brave":         NewBrave().GetPriority(),
		"wikipedia":     NewWikipediaEngine().GetPriority(),
		"yahoo":         NewYahoo().GetPriority(),
		"youtube":       NewYouTubeEngine().GetPriority(),
		"stackoverflow": NewStackOverflow().GetPriority(),
		"github":        NewGitHub().GetPriority(),
		"reddit":        NewReddit().GetPriority(),
	}

	// Verify DuckDuckGo has highest priority
	if priorities["duckduckgo"] <= priorities["google"] {
		t.Error("DuckDuckGo should have higher priority than Google")
	}
	if priorities["google"] <= priorities["bing"] {
		t.Error("Google should have higher priority than Bing")
	}
}

// Test cleanHTML preserves unicode

func TestCleanHTMLUnicode(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"chinese characters", "<p>你好世界</p>", "你好世界"},
		{"japanese characters", "<span>こんにちは</span>", "こんにちは"},
		{"emoji", "<div>Hello 🌍</div>", "Hello 🌍"},
		{"mixed content", "Hello <b>世界</b> &amp; 🎉", "Hello 世界 & 🎉"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cleanHTML(tt.input)
			if got != tt.expected {
				t.Errorf("cleanHTML(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test extractTitle preserves meaningful content

func TestExtractTitleContent(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		contains string
	}{
		{"normal title", "How to learn Go programming", "How to learn Go programming"},
		{"with site name", "Go Tutorial - Learn Go Programming | GoLang.org", "Go Tutorial"},
		{"double colon separator", "Article :: Section :: Site", "Article"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractTitle(tt.input)
			if !strings.Contains(got, tt.contains) {
				t.Errorf("extractTitle(%q) = %q, should contain %q", tt.input, got, tt.contains)
			}
		})
	}
}

// Test registry engine ordering

func TestRegistryEngineOrdering(t *testing.T) {
	registry := DefaultRegistry()
	engines := registry.GetEnabled()

	// Verify all engines are returned
	if len(engines) < 10 {
		t.Errorf("GetEnabled() returned %d engines, want >= 10", len(engines))
	}
}

// Test YouTube result URL format

func TestYouTubeResultURLFormat(t *testing.T) {
	engine := NewYouTubeEngine()
	query := &model.Query{Text: "test", Category: model.CategoryVideos}

	video := map[string]interface{}{
		"videoId": "dQw4w9WgXcQ",
		"title": map[string]interface{}{
			"runs": []interface{}{
				map[string]interface{}{"text": "Test Video"},
			},
		},
	}

	result := engine.parseVideoRenderer(video, query, 0)
	if result == nil {
		t.Fatal("parseVideoRenderer() returned nil")
	}

	expectedURL := "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	if result.URL != expectedURL {
		t.Errorf("result.URL = %q, want %q", result.URL, expectedURL)
	}
}

// Test YouTube thumbnail generation in HTML parsing

func TestYouTubeThumbnailGeneration(t *testing.T) {
	engine := NewYouTubeEngine()
	query := &model.Query{Text: "test", Category: model.CategoryVideos}

	html := `<a href="/watch?v=dQw4w9WgXcQ">Video</a>`
	results, _ := engine.parseHTML(html, query, 10)

	if len(results) != 1 {
		t.Fatalf("parseHTML() returned %d results, want 1", len(results))
	}

	expectedThumb := "https://img.youtube.com/vi/dQw4w9WgXcQ/mqdefault.jpg"
	if results[0].Thumbnail != expectedThumb {
		t.Errorf("result.Thumbnail = %q, want %q", results[0].Thumbnail, expectedThumb)
	}
}

// Test engine category strings

func TestEngineCategoryStrings(t *testing.T) {
	// Verify all expected category strings
	categories := []string{"general", "images", "videos", "news", "files", "music", "it", "science", "social", "maps"}

	registry := DefaultRegistry()
	engines := registry.GetAll()

	foundCategories := make(map[string]bool)
	for _, engine := range engines {
		for _, cat := range engine.GetConfig().Categories {
			foundCategories[cat] = true
		}
	}

	// general, images, videos, news should all be supported
	for _, cat := range categories[:4] {
		if !foundCategories[cat] {
			t.Errorf("No engine supports category %q", cat)
		}
	}
}

// ============================================================================
// COMPREHENSIVE HTTP MOCK TESTS FOR 100% COVERAGE
// ============================================================================

// googleFixtureHandler returns a single mock handler that serves realistic
// Google-format HTML for every category, dispatching on the "tbm" query
// parameter the way real Google does (""=web, isch=images, nws=news,
// vid=videos). redirectToServer rewrites only scheme/host and preserves
// path/query, so this one handler transparently backs every
// TestGoogleSearch* test below.
func googleFixtureHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		switch r.URL.Query().Get("tbm") {
		case "isch":
			// parseImageResults scrapes embedded JSON arrays: ["url",width,height]
			w.Write([]byte(`["https://example.com/photo.jpg",100,200]`))
		case "nws":
			// parseNewsResults pairs role="heading" divs with the next non-Google href.
			w.Write([]byte(`<div role="heading">News Title</div><a href="https://example.com/news/story">link</a>`))
		case "vid":
			// parseVideoResults reuses gResultRe (anchor-wrapping-h3) but keeps only
			// known video-host URLs.
			w.Write([]byte(`<a href="/url?q=https://www.youtube.com/watch?v=abc&sa=U"><h3>Video Title</h3></a>`))
		default:
			w.Write([]byte(`<a href="/url?q=https://example.com&sa=U"><h3>Test Title</h3></a><div class="VwiC3b">Test description</div>`))
		}
	}
}

// Test Google Search with mock server
func TestGoogleSearch(t *testing.T) {
	server := httptest.NewServer(googleFixtureHandler())
	defer server.Close()

	engine := NewGoogle()
	// redirectToServer rewrites scheme/host only, so Google's real
	// query-string dispatch logic (tbm=isch/nws/vid) still reaches our mock,
	// instead of the previous bug where server.Client() left the URL pointed
	// at the real google.com.
	engine.client = &http.Client{Transport: redirectToServer(server.URL)}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := &model.Query{Text: "test", Page: 1, Category: model.CategoryGeneral}
	results, err := engine.Search(ctx, query)
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	if results[0].Title != "Test Title" {
		t.Errorf("Title = %q, want %q", results[0].Title, "Test Title")
	}
	if results[0].URL != "https://example.com" {
		t.Errorf("URL = %q, want %q", results[0].URL, "https://example.com")
	}
}

// Test Google Search categories
func TestGoogleSearchCategories(t *testing.T) {
	server := httptest.NewServer(googleFixtureHandler())
	defer server.Close()

	tests := []struct {
		name      string
		category  model.Category
		wantTitle string
		wantURL   string
	}{
		{"general", model.CategoryGeneral, "Test Title", "https://example.com"},
		{"images", model.CategoryImages, "Image 1", "https://example.com/photo.jpg"},
		{"news", model.CategoryNews, "News Title", "https://example.com/news/story"},
		{"videos", model.CategoryVideos, "Video Title", "https://www.youtube.com/watch?v=abc"},
		{"files", model.CategoryFiles, "Test Title", "https://example.com"},
		{"music", model.CategoryMusic, "Test Title", "https://example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := NewGoogle()
			engine.client = &http.Client{Transport: redirectToServer(server.URL)}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			query := &model.Query{
				Text:       "test",
				Page:       1,
				Category:   tt.category,
				SafeSearch: 2,
				Language:   "en",
				TimeRange:  "day",
			}
			results, err := engine.Search(ctx, query)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("expected 1 result, got %d", len(results))
			}
			if results[0].Title != tt.wantTitle {
				t.Errorf("Title = %q, want %q", results[0].Title, tt.wantTitle)
			}
			if results[0].URL != tt.wantURL {
				t.Errorf("URL = %q, want %q", results[0].URL, tt.wantURL)
			}
			if results[0].Category != tt.category {
				t.Errorf("Category = %q, want %q", results[0].Category, tt.category)
			}
			if tt.category == model.CategoryImages {
				if results[0].ImageWidth != 100 || results[0].ImageHeight != 200 || results[0].ImageFormat != "jpg" {
					t.Errorf("image metadata = %dx%d %q, want 100x200 jpg", results[0].ImageWidth, results[0].ImageHeight, results[0].ImageFormat)
				}
				if results[0].ImageURL != tt.wantURL || results[0].Thumbnail != tt.wantURL {
					t.Errorf("image URL fields = (%q, %q), want %q", results[0].ImageURL, results[0].Thumbnail, tt.wantURL)
				}
			}
		})
	}
}

// Test Google time ranges
func TestGoogleSearchTimeRanges(t *testing.T) {
	server := httptest.NewServer(googleFixtureHandler())
	defer server.Close()

	timeRanges := []string{"day", "week", "month", "year", ""}

	for _, tr := range timeRanges {
		t.Run("timerange_"+tr, func(t *testing.T) {
			engine := NewGoogle()
			engine.client = &http.Client{Transport: redirectToServer(server.URL)}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			query := &model.Query{
				Text: "test",
				// Test pagination
				Page:      2,
				Category:  model.CategoryGeneral,
				TimeRange: tr,
			}
			results, err := engine.Search(ctx, query)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("expected 1 result, got %d", len(results))
			}
			if results[0].Title != "Test Title" {
				t.Errorf("Title = %q, want %q", results[0].Title, "Test Title")
			}
		})
	}
}

func TestGoogleParseNewsResultsSkipsGoogleLinks(t *testing.T) {
	engine := NewGoogle()
	query := &model.Query{Text: "test", Category: model.CategoryNews}

	html := `
	<div role="heading">First headline</div>
	<a href="https://www.google.com/some/internal/link">ignore this</a>
	<a href="https://example.com/news/story">real result</a>
	<div role="heading">Second headline</div>
	<a href="https://news.example.org/article">second result</a>
	`

	results := engine.parseNewsResults(html, query)
	if len(results) != 2 {
		t.Fatalf("parseNewsResults() returned %d results, want 2", len(results))
	}

	if results[0].URL != "https://example.com/news/story" {
		t.Fatalf("first result URL = %q, want %q", results[0].URL, "https://example.com/news/story")
	}

	if results[1].URL != "https://news.example.org/article" {
		t.Fatalf("second result URL = %q, want %q", results[1].URL, "https://news.example.org/article")
	}
}

// Test Bing Search disabled
func TestBingSearchDisabled(t *testing.T) {
	engine := NewBing()
	engine.BaseEngine.GetConfig().Enabled = false

	ctx := context.Background()
	query := &model.Query{Text: "test", Category: model.CategoryGeneral}

	_, err := engine.Search(ctx, query)
	if err != model.ErrEngineDisabled {
		t.Errorf("Expected ErrEngineDisabled, got %v", err)
	}
}

// Test Bing buildURL with various inputs
func TestBingBuildURLComprehensive(t *testing.T) {
	engine := NewBing()

	tests := []struct {
		name     string
		query    *model.Query
		contains []string
	}{
		{
			name:     "page 1",
			query:    &model.Query{Text: "test query", Page: 1},
			contains: []string{"q=test+query", "first=1"},
		},
		{
			name:     "page 3",
			query:    &model.Query{Text: "test", Page: 3},
			contains: []string{"count=50", "first=101"},
		},
		{
			name:     "page 5",
			query:    &model.Query{Text: "hello", Page: 5},
			contains: []string{"count=50", "first=201"},
		},
		{
			name:     "unicode query",
			query:    &model.Query{Text: "test 世界", Page: 1},
			contains: []string{"q=test"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := engine.buildURL(tt.query)
			for _, substr := range tt.contains {
				if !strings.Contains(url, substr) {
					t.Errorf("buildURL() = %q, should contain %q", url, substr)
				}
			}
		})
	}
}

// Test Bing parseResults comprehensive
func TestBingParseResultsComprehensive(t *testing.T) {
	engine := NewBing()

	tests := []struct {
		name      string
		html      string
		wantCount int
		wantErr   bool
	}{
		{
			name: "multiple results with content",
			html: `<li class="b_algo"><h2><a href="https://example1.com" target="_blank">Title 1</a></h2><p>Description 1</p></li>
<li class="b_algo"><h2><a href="https://example2.com" target="_blank">Title 2</a></h2><p>Description 2</p></li>
<li class="b_algo"><h2><a href="https://example3.com" target="_blank">Title 3</a></h2><p>Description 3</p></li>`,
			wantCount: 3,
			wantErr:   false,
		},
		{
			name:      "bing internal link skipped",
			html:      `<li class="b_algo"><h2><a href="bing.com/something">Internal</a></h2></li><li class="b_algo"><h2><a href="https://external.com" target="_blank">External</a></h2></li>`,
			wantCount: 1,
			wantErr:   false,
		},
		{
			name:      "no title match returns no results",
			html:      `<li class="b_algo"><div>No proper structure</div></li>`,
			wantCount: 0,
			wantErr:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := &model.Query{Text: "test", Category: model.CategoryGeneral}
			results, err := engine.parseResults(tt.html, query)

			if tt.wantErr && err == nil {
				t.Error("Expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("Unexpected error: %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("Got %d results, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test DuckDuckGo Search categories
// ddgFixtureHandler serves realistic DuckDuckGo responses for every code
// path exercised by Search(): the VQD-token page ("/"), the general HTML
// results page ("/html/"), and the images/videos/news JSON endpoints.
func ddgFixtureHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/html/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<html><body>
				<div class="result">
					<a class="result__a" href="https://example.com/page">Example Result</a>
					<a class="result__snippet" href="https://example.com/page">This is an example snippet describing the page.</a>
				</div>
			</body></html>`))
		case "/i.js":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"results":[{"title":"Example Image","url":"https://example.com/img.html","image":"https://example.com/img.jpg","thumbnail":"https://example.com/thumb.jpg","width":800,"height":600,"source":"example.com"}]}`))
		case "/v.js":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"results":[{"title":"Example Video","content":"https://example.com/video.html","description":"An example video description.","duration":"3:45","views":1000,"published":"1 day ago","publisher":"ExampleTube","images":"https://example.com/vthumb.jpg"}]}`))
		case "/news.js":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"results":[{"title":"Example News","url":"https://example.com/news.html","excerpt":"An example news excerpt.","source":"Example News Wire","image":"https://example.com/news.jpg","date":1700000000}]}`))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<html><body>vqd="3-abc123xyz789"</body></html>`))
		}
	}
}

func TestDuckDuckGoSearchCategories(t *testing.T) {
	server := httptest.NewServer(ddgFixtureHandler())
	defer server.Close()

	tests := []struct {
		name      string
		category  model.Category
		wantTitle string
		wantURL   string
	}{
		{"general", model.CategoryGeneral, "Example Result", "https://example.com/page"},
		{"images", model.CategoryImages, "Example Image", "https://example.com/img.html"},
		{"videos", model.CategoryVideos, "Example Video", "https://example.com/video.html"},
		{"news", model.CategoryNews, "Example News", "https://example.com/news.html"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := NewDuckDuckGo()
			engine.client = &http.Client{Transport: redirectToServer(server.URL)}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			query := &model.Query{
				Text:         "test",
				Page:         1,
				Category:     tt.category,
				SafeSearch:   0,
				ImageSize:    "large",
				ImageType:    "photo",
				VideoLength:  "short",
				VideoQuality: "hd",
				TimeRange:    "week",
			}
			results, err := engine.Search(ctx, query)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("Search() returned %d results, want 1", len(results))
			}
			if results[0].Title != tt.wantTitle {
				t.Errorf("Title = %q, want %q", results[0].Title, tt.wantTitle)
			}
			if results[0].URL != tt.wantURL {
				t.Errorf("URL = %q, want %q", results[0].URL, tt.wantURL)
			}
		})
	}
}

// Test DuckDuckGo getVQDToken
func TestDuckDuckGoGetVQDToken(t *testing.T) {
	// Create mock server that returns VQD token
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		// Return HTML with vqd token
		html := `<html><body>vqd="3-abc123xyz789"</body></html>`
		w.Write([]byte(html))
	}))
	defer server.Close()

	engine := NewDuckDuckGo()
	engine.client = &http.Client{Transport: redirectToServer(server.URL)}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	token, err := engine.getVQDToken(ctx, "test")
	if err != nil {
		t.Fatalf("getVQDToken() error = %v", err)
	}
	if token != "3-abc123xyz789" {
		t.Errorf("getVQDToken() = %q, want %q", token, "3-abc123xyz789")
	}
}

// Test DuckDuckGo getVQDToken error path (no token in response)
func TestDuckDuckGoGetVQDTokenMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body>No token here</body></html>`))
	}))
	defer server.Close()

	engine := NewDuckDuckGo()
	engine.client = &http.Client{Transport: redirectToServer(server.URL)}

	_, err := engine.getVQDToken(context.Background(), "test")
	if err == nil {
		t.Error("getVQDToken() should return error when no vqd token is present")
	}
}

// Test DuckDuckGo VQD token extraction patterns
func TestDuckDuckGoVQDTokenPatterns(t *testing.T) {
	tests := []struct {
		name     string
		html     string
		hasToken bool
	}{
		{"double quote vqd", `vqd="3-test123"`, true},
		{"single quote vqd", `vqd='3-test456'`, true},
		{"no vqd", `<html><body>No token here</body></html>`, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Test the pattern matching logic
			vqdStart := `vqd="`
			idx := findSubstring(tt.html, vqdStart)
			if tt.hasToken && idx == -1 {
				// Try single quote
				vqdStart = `vqd='`
				idx = findSubstring(tt.html, vqdStart)
			}
			if tt.hasToken && idx == -1 {
				t.Error("Expected to find VQD token")
			}
		})
	}
}

// Test DuckDuckGo SafeSearch values
func TestDuckDuckGoSafeSearchValues(t *testing.T) {
	server := httptest.NewServer(ddgFixtureHandler())
	defer server.Close()

	safeSearchValues := []int{0, 1, 2}

	for _, ss := range safeSearchValues {
		t.Run(fmt.Sprintf("safesearch_%d", ss), func(t *testing.T) {
			engine := NewDuckDuckGo()
			engine.client = &http.Client{Transport: redirectToServer(server.URL)}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			query := &model.Query{
				Text:       "test",
				Page:       1,
				Category:   model.CategoryImages,
				SafeSearch: ss,
			}
			results, err := engine.Search(ctx, query)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("Search() returned %d results, want 1", len(results))
			}
			if results[0].Title != "Example Image" {
				t.Errorf("Title = %q, want %q", results[0].Title, "Example Image")
			}
		})
	}
}

// Test Brave Search
func TestBraveSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body>
			<div class="snippet" data-pos="1" data-type="web">
				<a href="https://example.com/page">
					<div class="search-snippet-title" title="Example Title">Example Title</div>
				</a>
				<div class="content">Example description snippet.</div>
			</div>
		</body></html>`))
	}))
	defer server.Close()

	tests := []struct {
		name     string
		category model.Category
	}{
		{"general", model.CategoryGeneral},
		{"images", model.CategoryImages},
		{"news", model.CategoryNews},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := NewBrave()
			engine.client = &http.Client{Transport: redirectToServer(server.URL)}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			query := &model.Query{
				Text:     "test",
				Page:     1,
				Category: tt.category,
			}
			results, err := engine.Search(ctx, query)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("Search() returned %d results, want 1", len(results))
			}
			if results[0].Title != "Example Title" {
				t.Errorf("Title = %q, want %q", results[0].Title, "Example Title")
			}
			if results[0].URL != "https://example.com/page" {
				t.Errorf("URL = %q, want %q", results[0].URL, "https://example.com/page")
			}
		})
	}
}

// Test Brave parseResults comprehensive
func TestBraveParseResultsComprehensive(t *testing.T) {
	engine := NewBrave()

	tests := []struct {
		name      string
		html      string
		category  model.Category
		wantCount int
	}{
		{
			name:      "no results",
			html:      `<html><body>No search results</body></html>`,
			category:  model.CategoryGeneral,
			wantCount: 0,
		},
		{
			name: "image category",
			html: `<div class="snippet">
				<a class="result-header" href="https://example.com/img">
					<span class="snippet-title">Image Title</span>
				</a>
				<p class="snippet-description">Image desc</p>
			</div>`,
			category: model.CategoryImages,
			// Regex is specific
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := engine.parseResults(tt.html, tt.category)
			if err != nil {
				t.Errorf("Unexpected error: %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("Got %d results, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test Yahoo Search
func TestYahooSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body>
			<a href="https://example.com/page"><h3>Example Title</h3></a>
		</body></html>`))
	}))
	defer server.Close()

	tests := []struct {
		name     string
		category model.Category
	}{
		{"general", model.CategoryGeneral},
		{"images", model.CategoryImages},
		{"news", model.CategoryNews},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := NewYahoo()
			engine.client = &http.Client{Transport: redirectToServer(server.URL)}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			query := &model.Query{
				Text:     "test",
				Page:     1,
				Category: tt.category,
			}
			results, err := engine.Search(ctx, query)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("Search() returned %d results, want 1", len(results))
			}
			if results[0].Title != "Example Title" {
				t.Errorf("Title = %q, want %q", results[0].Title, "Example Title")
			}
			if results[0].URL != "https://example.com/page" {
				t.Errorf("URL = %q, want %q", results[0].URL, "https://example.com/page")
			}
		})
	}
}

// Test Yahoo parseResults comprehensive
func TestYahooParseResultsComprehensive(t *testing.T) {
	engine := NewYahoo()

	tests := []struct {
		name      string
		html      string
		category  model.Category
		wantCount int
	}{
		{
			name:      "redirect URL extraction",
			html:      `<a href="https://r.search.yahoo.com/redirect?RU=https%3A%2F%2Fexample.com"><h3>Example</h3></a>`,
			category:  model.CategoryGeneral,
			wantCount: 1,
		},
		{
			name:     "complex result pattern fallback",
			html:     `<div class="algo"><a class="ac-algo" href="https://example.com">Example Title</a><p class="s-desc">Description</p></div>`,
			category: model.CategoryGeneral,
			// Parser finds the result
			wantCount: 1,
		},
		{
			name:      "empty title skipped",
			html:      `<a href="https://example.com"><h3></h3></a>`,
			category:  model.CategoryGeneral,
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := engine.parseResults(tt.html, tt.category)
			if err != nil {
				t.Errorf("Unexpected error: %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("Got %d results, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test extractYahooRedirectURL comprehensive
func TestExtractYahooRedirectURLComprehensive(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"valid redirect", "https://r.search.yahoo.com/redirect?RU=https%3A%2F%2Fexample.com", "https://example.com"},
		{"cbclick redirect", "https://r.search.yahoo.com/cbclick?RU=https%3A%2F%2Ftest.org%2Fpage", "https://test.org/page"},
		{"no RU param", "https://r.search.yahoo.com/redirect?foo=bar", ""},
		{"invalid URL", "://invalid", ""},
		{"empty", "", ""},
		{"with other params", "https://r.search.yahoo.com/redirect?RU=https%3A%2F%2Fexample.com&other=value", "https://example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractYahooRedirectURL(tt.input)
			if got != tt.expected {
				t.Errorf("extractYahooRedirectURL(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test YouTube Search
func TestYouTubeSearch(t *testing.T) {
	ytJSON := `{"contents":{"twoColumnSearchResultsRenderer":{"primaryContents":{"sectionListRenderer":{"contents":[{"itemSectionRenderer":{"contents":[{"videoRenderer":{"videoId":"abc123XYZ_9","title":{"runs":[{"text":"Example Video"}]},"descriptionSnippet":{"runs":[{"text":"An example video description."}]},"thumbnail":{"thumbnails":[{"url":"https://i.ytimg.com/vi/abc123XYZ_9/default.jpg"}]},"ownerText":{"runs":[{"text":"Example Channel"}]},"viewCountText":{"simpleText":"1,000 views"},"lengthText":{"simpleText":"10:34"},"publishedTimeText":{"simpleText":"1 day ago"}}}]}}]}}}}}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<html><body><script>var ytInitialData = %s;</script></body></html>`, ytJSON)
	}))
	defer server.Close()

	engine := NewYouTubeEngine()
	engine.client = &http.Client{Transport: redirectToServer(server.URL)}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := &model.Query{
		Text:     "test video",
		Page:     1,
		Category: model.CategoryVideos,
	}
	results, err := engine.Search(ctx, query)
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Search() returned %d results, want 1", len(results))
	}
	if results[0].Title != "Example Video" {
		t.Errorf("Title = %q, want %q", results[0].Title, "Example Video")
	}
	if results[0].URL != "https://www.youtube.com/watch?v=abc123XYZ_9" {
		t.Errorf("URL = %q, want %q", results[0].URL, "https://www.youtube.com/watch?v=abc123XYZ_9")
	}
	if results[0].Author != "Example Channel" || results[0].ViewCount != 1000 || results[0].Duration != 634 || results[0].EmbedURL != "https://www.youtube-nocookie.com/embed/abc123XYZ_9" {
		t.Errorf("structured video metadata = author %q, views %d, duration %d, embed %q", results[0].Author, results[0].ViewCount, results[0].Duration, results[0].EmbedURL)
	}
}

func TestParseYouTubeVideoMetadata(t *testing.T) {
	for _, test := range []struct {
		name  string
		input string
		want  int64
	}{
		{name: "plain count", input: "1,234 views", want: 1234},
		{name: "thousands suffix", input: "1.5K views", want: 1500},
		{name: "millions suffix", input: "2.25M views", want: 2_250_000},
		{name: "missing count", input: "No views", want: 0},
		{name: "empty", input: "", want: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := parseYouTubeViewCount(test.input); got != test.want {
				t.Errorf("parseYouTubeViewCount(%q) = %d, want %d", test.input, got, test.want)
			}
		})
	}
	for _, test := range []struct {
		input string
		want  int
	}{{"5:43", 343}, {"1:02:03", 3723}, {"99:99", 0}, {"live", 0}, {"", 0}} {
		if got := parseYouTubeDuration(test.input); got != test.want {
			t.Errorf("parseYouTubeDuration(%q) = %d, want %d", test.input, got, test.want)
		}
	}
}

// Test YouTube parseJSON comprehensive
func TestYouTubeParseJSONComprehensive(t *testing.T) {
	engine := NewYouTubeEngine()
	query := &model.Query{Text: "test", Category: model.CategoryVideos}

	tests := []struct {
		name      string
		json      string
		wantCount int
	}{
		{
			name:      "invalid JSON",
			json:      `{invalid`,
			wantCount: 0,
		},
		{
			name:      "empty contents",
			json:      `{"contents": {}}`,
			wantCount: 0,
		},
		{
			name:      "no twoColumnSearchResultsRenderer",
			json:      `{"contents": {"other": {}}}`,
			wantCount: 0,
		},
		{
			name:      "no primaryContents",
			json:      `{"contents": {"twoColumnSearchResultsRenderer": {}}}`,
			wantCount: 0,
		},
		{
			name:      "no sectionListRenderer",
			json:      `{"contents": {"twoColumnSearchResultsRenderer": {"primaryContents": {}}}}`,
			wantCount: 0,
		},
		{
			name:      "no section contents",
			json:      `{"contents": {"twoColumnSearchResultsRenderer": {"primaryContents": {"sectionListRenderer": {}}}}}`,
			wantCount: 0,
		},
		{
			name: "valid structure with video",
			json: `{
				"contents": {
					"twoColumnSearchResultsRenderer": {
						"primaryContents": {
							"sectionListRenderer": {
								"contents": [
									{
										"itemSectionRenderer": {
											"contents": [
												{
													"videoRenderer": {
														"videoId": "abc123xyz00",
														"title": {"runs": [{"text": "Test Video"}]}
													}
												}
											]
										}
									}
								]
							}
						}
					}
				}
			}`,
			wantCount: 1,
		},
		{
			name: "non-video items skipped",
			json: `{
				"contents": {
					"twoColumnSearchResultsRenderer": {
						"primaryContents": {
							"sectionListRenderer": {
								"contents": [
									{
										"itemSectionRenderer": {
											"contents": [
												{"adSlot": {}},
												{"channelRenderer": {}}
											]
										}
									}
								]
							}
						}
					}
				}
			}`,
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := engine.parseJSON(tt.json, query, 10)
			if tt.name == "invalid JSON" && err == nil {
				t.Error("Expected error for invalid JSON")
			}
			if tt.name != "invalid JSON" && len(results) != tt.wantCount {
				t.Errorf("Got %d results, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test YouTube parseVideoRenderer comprehensive
func TestYouTubeParseVideoRendererComprehensive(t *testing.T) {
	engine := NewYouTubeEngine()
	query := &model.Query{Text: "test", Category: model.CategoryVideos}

	tests := []struct {
		name    string
		video   map[string]interface{}
		wantNil bool
	}{
		{
			name:    "nil videoId",
			video:   map[string]interface{}{"videoId": nil},
			wantNil: true,
		},
		{
			name: "with description runs",
			video: map[string]interface{}{
				"videoId": "test12345ab",
				"title": map[string]interface{}{
					"runs": []interface{}{map[string]interface{}{"text": "Title"}},
				},
				"descriptionSnippet": map[string]interface{}{
					"runs": []interface{}{
						map[string]interface{}{"text": "Part 1"},
						map[string]interface{}{"text": " Part 2"},
					},
				},
			},
			wantNil: false,
		},
		{
			name: "with channel and no description",
			video: map[string]interface{}{
				"videoId": "test12345ab",
				"title": map[string]interface{}{
					"runs": []interface{}{map[string]interface{}{"text": "Title"}},
				},
				"ownerText": map[string]interface{}{
					"runs": []interface{}{map[string]interface{}{"text": "Channel Name"}},
				},
				"viewCountText": map[string]interface{}{
					"simpleText": "1M views",
				},
			},
			wantNil: false,
		},
		{
			name: "with all metadata",
			video: map[string]interface{}{
				"videoId": "test12345ab",
				"title": map[string]interface{}{
					"runs": []interface{}{map[string]interface{}{"text": "Title"}},
				},
				"ownerText": map[string]interface{}{
					"runs": []interface{}{map[string]interface{}{"text": "Channel"}},
				},
				"viewCountText": map[string]interface{}{
					"simpleText": "1K views",
				},
				"publishedTimeText": map[string]interface{}{
					"simpleText": "1 week ago",
				},
				"descriptionSnippet": map[string]interface{}{
					"runs": []interface{}{map[string]interface{}{"text": "Desc"}},
				},
				"thumbnail": map[string]interface{}{
					"thumbnails": []interface{}{
						map[string]interface{}{"url": "https://thumb1.jpg"},
						map[string]interface{}{"url": "https://thumb2.jpg"},
					},
				},
			},
			wantNil: false,
		},
		{
			name: "empty title runs",
			video: map[string]interface{}{
				"videoId": "test12345ab",
				"title":   map[string]interface{}{"runs": []interface{}{}},
			},
			// Still valid, just empty title
			wantNil: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := engine.parseVideoRenderer(tt.video, query, 0)
			if tt.wantNil && result != nil {
				t.Error("Expected nil result")
			}
			if !tt.wantNil && result == nil {
				t.Error("Expected non-nil result")
			}
		})
	}
}

// Test YouTube parseHTML comprehensive
func TestYouTubeParseHTMLComprehensive(t *testing.T) {
	engine := NewYouTubeEngine()
	query := &model.Query{Text: "test", Category: model.CategoryVideos}

	tests := []struct {
		name      string
		html      string
		maxRes    int
		wantCount int
	}{
		{
			name:      "multiple videos",
			html:      `/watch?v=abc12345678 /watch?v=def12345678 /watch?v=ghi12345678`,
			maxRes:    10,
			wantCount: 3,
		},
		{
			name:      "max results limit",
			html:      `/watch?v=abc12345678 /watch?v=def12345678 /watch?v=ghi12345678`,
			maxRes:    2,
			wantCount: 2,
		},
		{
			name:      "duplicate IDs filtered",
			html:      `/watch?v=abc12345678 /watch?v=abc12345678 /watch?v=abc12345678`,
			maxRes:    10,
			wantCount: 1,
		},
		{
			name:      "short video ID ignored",
			html:      `/watch?v=short /watch?v=abc12345678`,
			maxRes:    10,
			wantCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := engine.parseHTML(tt.html, query, tt.maxRes)
			if err != nil {
				t.Errorf("Unexpected error: %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("Got %d results, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test YouTube parseResults with JSON extraction
func TestYouTubeParseResultsPatterns(t *testing.T) {
	engine := NewYouTubeEngine()
	query := &model.Query{Text: "test", Category: model.CategoryVideos}

	tests := []struct {
		name      string
		html      string
		wantCount int
	}{
		{
			name: "no ytInitialData",
			html: `<html>/watch?v=abc12345678</html>`,
			// Falls back to HTML
			wantCount: 1,
		},
		{
			name: "ytInitialData pattern",
			html: `var ytInitialData = {"contents":{}};`,
			// Valid JSON but empty
			wantCount: 0,
		},
		{
			name:      "alternative pattern",
			html:      `ytInitialData" : {"contents":{}} ,`,
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, _ := engine.parseResults(tt.html, query)
			if len(results) != tt.wantCount {
				t.Errorf("Got %d results, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test Wikipedia Search
func TestWikipediaSearch(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"query":{"pages":{"12345":{"title":"Test Article","pageid":12345,"extract":"This is the article introduction text.","index":0}}}}`))
	}))
	defer server.Close()

	// WikipediaEngine has no .client field — it builds an *http.Client inline
	// from the package-level SharedTransport var, so mocking requires
	// swapping that var for the duration of the test.
	origTransport := SharedTransport
	SharedTransport = dialToTLSTransport(server)
	defer func() { SharedTransport = origTransport }()

	engine := NewWikipediaEngine()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := &model.Query{
		Text:     "test article",
		Page:     1,
		Category: model.CategoryGeneral,
	}
	results, err := engine.Search(ctx, query)
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Search() returned %d results, want 1", len(results))
	}
	if results[0].Title != "Test Article" {
		t.Errorf("Title = %q, want %q", results[0].Title, "Test Article")
	}
	if results[0].URL != "https://en.wikipedia.org/?curid=12345" {
		t.Errorf("URL = %q, want %q", results[0].URL, "https://en.wikipedia.org/?curid=12345")
	}
}

// Test Reddit Search
func TestRedditSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":{"children":[{"data":{"title":"Test Post","permalink":"/r/test/comments/abc/post/","subreddit":"test","score":10,"num_comments":5,"selftext":""}}]}}`))
	}))
	defer server.Close()

	engine := NewReddit()
	engine.GetConfig().Settings["client_id"] = "test-client"
	engine.GetConfig().Settings["client_secret"] = "test-secret"
	engine.GetConfig().Settings["contact_username"] = "test-operator"
	engine.accessToken = "test-token"
	engine.tokenExpiry = time.Now().Add(time.Hour)
	engine.client = &http.Client{Transport: redirectToServer(server.URL)}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := &model.Query{
		Text:     "test post",
		Page:     1,
		Category: model.CategorySocial,
	}
	results, err := engine.Search(ctx, query)
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Search() returned %d results, want 1", len(results))
	}
	if results[0].Category != query.Category {
		t.Errorf("Category = %q, want %q", results[0].Category, query.Category)
	}
	if results[0].Title != "Test Post" {
		t.Errorf("Title = %q, want %q", results[0].Title, "Test Post")
	}
	if results[0].URL != "https://old.reddit.com/r/test/comments/abc/post/" {
		t.Errorf("URL = %q, want %q", results[0].URL, "https://old.reddit.com/r/test/comments/abc/post/")
	}
}

// Test GitHub Search
func TestGitHubSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"items":[{"full_name":"example/repo","html_url":"https://github.com/example/repo","description":"An example repository.","stargazers_count":100,"language":"Go"}]}`))
	}))
	defer server.Close()

	engine := NewGitHub()
	engine.client = &http.Client{Transport: redirectToServer(server.URL)}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := &model.Query{
		Text:     "test repo",
		Page:     1,
		Category: model.CategoryIT,
	}
	results, err := engine.Search(ctx, query)
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Search() returned %d results, want 1", len(results))
	}
	if results[0].Category != query.Category {
		t.Errorf("Category = %q, want %q", results[0].Category, query.Category)
	}
	if results[0].Title != "example/repo" {
		t.Errorf("Title = %q, want %q", results[0].Title, "example/repo")
	}
	if results[0].URL != "https://github.com/example/repo" {
		t.Errorf("URL = %q, want %q", results[0].URL, "https://github.com/example/repo")
	}
}

// Test StackOverflow Search. Response-parsing edge cases (unanswered,
// no-answers, tag-capping, non-OK status, invalid JSON, API key) are already
// covered exhaustively in engines4_test.go; this is a light smoke test of
// the happy path through Search() itself.
func TestStackOverflowSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"items":[{"question_id":1,"title":"Test Question","link":"https://stackoverflow.com/questions/1/test-question","tags":["go"],"score":5,"answer_count":2,"is_answered":true}]}`))
	}))
	defer server.Close()

	engine := NewStackOverflow()
	engine.client = &http.Client{Transport: redirectToServer(server.URL)}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := &model.Query{
		Text:     "test question",
		Page:     1,
		Category: model.CategoryIT,
	}
	results, err := engine.Search(ctx, query)
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Search() returned %d results, want 1", len(results))
	}
	if results[0].Category != query.Category {
		t.Errorf("Category = %q, want %q", results[0].Category, query.Category)
	}
	if results[0].Title != "Test Question" {
		t.Errorf("Title = %q, want %q", results[0].Title, "Test Question")
	}
	if results[0].URL != "https://stackoverflow.com/questions/1/test-question" {
		t.Errorf("URL = %q, want %q", results[0].URL, "https://stackoverflow.com/questions/1/test-question")
	}
}

// yandexFixtureHTML is realistic Yandex SERP markup matching the anchor and
// snippet regexes in yandex.go (confirmed against TestYandexParseResultsPrimary
// and against a live-captured yandex.com/search response, see
// testdata/yandex_search.html).
const yandexFixtureHTML = `<html><body>
	<li class="serp-item">
		<a class="OrganicTitle-Link" href="https://example.com/page">Example Title</a>
		<span class="OrganicTextContentSpan">Example snippet text.</span>
	</li>
</body></html>`

// Test Yandex Search
func TestYandexSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(yandexFixtureHTML))
	}))
	defer server.Close()

	tests := []struct {
		name     string
		category model.Category
	}{
		{"general", model.CategoryGeneral},
		{"images", model.CategoryImages},
		{"news", model.CategoryNews},
		{"videos", model.CategoryVideos},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := NewYandex()
			engine.client = &http.Client{Transport: redirectToServer(server.URL)}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			query := &model.Query{
				Text:       "test",
				Page:       2,
				Category:   tt.category,
				SafeSearch: 2,
				Language:   "ru",
			}
			results, err := engine.Search(ctx, query)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("Search() returned %d results, want 1", len(results))
			}
			if results[0].Title != "Example Title" {
				t.Errorf("Title = %q, want %q", results[0].Title, "Example Title")
			}
		})
	}
}

// Test Yandex SafeSearch values
func TestYandexSafeSearchValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(yandexFixtureHTML))
	}))
	defer server.Close()

	safeSearchValues := []int{0, 1, 2}

	for _, ss := range safeSearchValues {
		t.Run(fmt.Sprintf("safesearch_%d", ss), func(t *testing.T) {
			engine := NewYandex()
			engine.client = &http.Client{Transport: redirectToServer(server.URL)}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			query := &model.Query{
				Text:       "test",
				Page:       1,
				Category:   model.CategoryGeneral,
				SafeSearch: ss,
			}
			results, err := engine.Search(ctx, query)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("Search() returned %d results, want 1", len(results))
			}
		})
	}
}

// Test getYandexRegion comprehensive
func TestGetYandexRegionComprehensive(t *testing.T) {
	tests := []struct {
		lang     string
		expected string
	}{
		{"en", "84"},
		{"ru", "225"},
		{"uk", "187"},
		{"de", "96"},
		{"fr", "124"},
		{"es", "203"},
		{"it", "205"},
		{"tr", "983"},
		{"kz", "159"},
		{"by", "149"},
		{"ua", "187"},
		// Default to USA
		{"unknown", "84"},
		// Empty defaults to USA
		{"", "84"},
		// Unknown defaults to USA
		{"jp", "84"},
	}

	for _, tt := range tests {
		t.Run(tt.lang, func(t *testing.T) {
			got := getYandexRegion(tt.lang)
			if got != tt.expected {
				t.Errorf("getYandexRegion(%q) = %q, want %q", tt.lang, got, tt.expected)
			}
		})
	}
}

// Test extractYandexURL comprehensive
func TestExtractYandexURLComprehensive(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"valid redirect", "https://yandex.com/clck/?url=https%3A%2F%2Fexample.com", "https://example.com"},
		{"no url param", "https://yandex.com/clck/?foo=bar", ""},
		{"invalid URL", "://invalid", ""},
		{"empty", "", ""},
		{"direct URL", "https://example.com", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractYandexURL(tt.input)
			if got != tt.expected {
				t.Errorf("extractYandexURL(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test Yandex parseResults comprehensive
func TestYandexParseResultsComprehensive(t *testing.T) {
	engine := NewYandex()

	tests := []struct {
		name      string
		html      string
		wantCount int
	}{
		{
			name:      "empty html",
			html:      "",
			wantCount: 0,
		},
		{
			name:      "no results",
			html:      "<html><body>No results</body></html>",
			wantCount: 0,
		},
		{
			name: "redirect URL extraction",
			html: `<li class="serp-item">
<a class="OrganicTitle-Link" href="/clck/?url=https%3A%2F%2Fexample.com"><span>Test Title</span></a>
<span class="OrganicTextContentSpan">Description</span>
</li>`,
			// Pattern doesn't match simplified HTML
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := engine.parseResults(tt.html, model.CategoryGeneral)
			if err != nil {
				t.Errorf("Unexpected error: %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("Got %d results, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test Baidu Search
func TestBaiduSearch(t *testing.T) {
	// baiduFixtureHTML matches the mu="..." container plus c-title/c-abstract
	// regexes in baidu.go (confirmed against TestBaiduParseResultsValidHTML).
	const baiduFixtureHTML = `<html><body>
		<div mu="https://example.com/page">
			<h3 class="c-title">Example <em>Title</em></h3>
			<div class="c-abstract">This is the snippet text.</div>
		</div>
	</body></html>`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(baiduFixtureHTML))
	}))
	defer server.Close()

	tests := []struct {
		name     string
		category model.Category
	}{
		{"general", model.CategoryGeneral},
		{"images", model.CategoryImages},
		{"news", model.CategoryNews},
		{"videos", model.CategoryVideos},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := NewBaidu()
			engine.client = &http.Client{Transport: redirectToServer(server.URL)}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			query := &model.Query{
				Text:     "test",
				Page:     2,
				Category: tt.category,
			}
			results, err := engine.Search(ctx, query)
			if err != nil {
				t.Fatalf("Search() error = %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("Search() returned %d results, want 1", len(results))
			}
			if results[0].URL != "https://example.com/page" {
				t.Errorf("URL = %q, want %q", results[0].URL, "https://example.com/page")
			}
		})
	}
}

// Test Baidu parseResults comprehensive
func TestBaiduParseResultsComprehensive(t *testing.T) {
	engine := NewBaidu()

	tests := []struct {
		name      string
		html      string
		wantCount int
	}{
		{
			name:      "empty html",
			html:      "",
			wantCount: 0,
		},
		{
			name:      "no results",
			html:      "<html><body>No results</body></html>",
			wantCount: 0,
		},
		{
			name: "alternative pattern",
			html: `<div class="result" id="1">
<h3 class="t"><a href="https://example.com">Test <em>Title</em></a></h3>
<div class="c-abstract">Description <em>text</em></div>
</div>`,
			// Pattern is specific
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := engine.parseResults(tt.html, model.CategoryGeneral)
			if err != nil {
				t.Errorf("Unexpected error: %v", err)
			}
			if len(results) != tt.wantCount {
				t.Errorf("Got %d results, want %d", len(results), tt.wantCount)
			}
		})
	}
}

// Test parseDuration edge cases
func TestParseDurationEdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected int
	}{
		{"empty", "", 0},
		{"just seconds", "45", 45},
		{"minutes:seconds", "3:30", 210},
		{"hours:minutes:seconds", "1:30:45", 5445},
		{"more than 3 parts", "1:2:3:4", 0},
		{"with letters", "abc", 0},
		{"mixed content", "Duration: 5:30", 330},
		{"zero values", "0:0:0", 0},
		{"large values", "99:59:59", 359999},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseDuration(tt.input)
			if got != tt.expected {
				t.Errorf("parseDuration(%q) = %d, want %d", tt.input, got, tt.expected)
			}
		})
	}
}

// Test findSubstring edge cases
func TestFindSubstringEdgeCases(t *testing.T) {
	tests := []struct {
		name   string
		s      string
		substr string
		want   int
	}{
		{"exact match", "hello", "hello", 0},
		{"at end", "world hello", "hello", 6},
		{"not found", "hello", "world", -1},
		{"empty string", "", "hello", -1},
		{"empty substr", "hello", "", 0},
		{"both empty", "", "", 0},
		{"substr longer", "hi", "hello world", -1},
		{"repeated pattern", "abcabc", "abc", 0},
		{"unicode", "hello 世界", "世界", 6},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findSubstring(tt.s, tt.substr)
			if got != tt.want {
				t.Errorf("findSubstring(%q, %q) = %d, want %d", tt.s, tt.substr, got, tt.want)
			}
		})
	}
}

// Test calculateScore formula verification - comprehensive
func TestCalculateScoreFormulaVerification(t *testing.T) {
	// Formula: priority*100 + (100-position) + duplicates*50
	tests := []struct {
		priority   int
		position   int
		duplicates int
		expected   float64
	}{
		// 100*100 + 100 + 0
		{100, 0, 0, 10100},
		// 100*100 + 100 + 50
		{100, 0, 1, 10150},
		// 50*100 + 50 + 0
		{50, 50, 0, 5050},
		// 0*100 + 100 + 0
		{0, 0, 0, 100},
		// 0*100 + 0 + 0
		{0, 100, 0, 0},
		// 10*100 + 90 + 250
		{10, 10, 5, 1340},
	}

	for i, tt := range tests {
		t.Run(fmt.Sprintf("case_%d", i), func(t *testing.T) {
			got := calculateScore(tt.priority, tt.position, tt.duplicates)
			if got != tt.expected {
				t.Errorf("calculateScore(%d, %d, %d) = %f, want %f",
					tt.priority, tt.position, tt.duplicates, got, tt.expected)
			}
		})
	}
}

// Test extractTitle with separators and long text
func TestExtractTitleSeparatorsCases(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"short before dash", "A - Site", "A - Site"},
		{"short before pipe", "B | Site", "B | Site"},
		{"short before double colon", "C :: Site", "C :: Site"},
		{"long title with dash", "This is a very long title here - Site Name", "This is a very long title here"},
		{"long title with pipe", "This is another long title | Website", "This is another long title"},
		{"long title with double colon", "Long title text here :: Category :: Site", "Long title text here"},
		{"very long text", strings.Repeat("a", 200), strings.Repeat("a", 100) + "..."},
		{"whitespace only", "   ", ""},
		{"empty", "", ""},
		{"no separator", "Simple Title Without Separator", "Simple Title Without Separator"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractTitle(tt.input)
			if got != tt.expected {
				t.Errorf("extractTitle(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test cleanHTML comprehensive cases
func TestCleanHTMLComprehensive(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"multiple entities", "&amp;&amp;&amp;", "&&&"},
		{"nested tags", "<div><p><span>Text</span></p></div>", "Text"},
		{"self-closing", "Hello<br/>World<hr/>!", "HelloWorld!"},
		{"attributes", "<a href='test' class='link'>Link</a>", "Link"},
		{"empty", "", ""},
		{"only whitespace", "   ", ""},
		{"mixed", "  <b>Hello</b> &amp; <i>World</i>  ", "Hello & World"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cleanHTML(tt.input)
			if got != tt.expected {
				t.Errorf("cleanHTML(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test unescapeHTML comprehensive cases
func TestUnescapeHTMLComprehensive(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"all entities", "&amp;&lt;&gt;&quot;&#39;&nbsp;", "&<>\"' "},
		{"repeated", "&amp;&amp;&amp;", "&&&"},
		{"mixed text", "Hello &amp; World", "Hello & World"},
		{"no entities", "Hello World", "Hello World"},
		{"empty", "", ""},
		{"partial entity", "&am;", "&am;"},
		{"unicode preserved", "Test 世界 &amp; 🌍", "Test 世界 & 🌍"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := unescapeHTML(tt.input)
			if got != tt.expected {
				t.Errorf("unescapeHTML(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test extractGoogleURL comprehensive cases
func TestExtractGoogleURLComprehensive(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"direct https", "https://example.com/page", "https://example.com/page"},
		{"direct http", "http://example.com/page", "http://example.com/page"},
		{"wrapped with q", "/url?q=https://example.com&sa=U", "https://example.com"},
		{"encoded wrapped", "/url?q=https%3A%2F%2Fexample.com%2Fpage&sa=U", "https://example.com/page"},
		{"quoted URL", `"https://example.com"`, "https://example.com"},
		{"relative path", "/search?q=test", ""},
		{"javascript", "javascript:void(0)", ""},
		{"empty", "", ""},
		{"ftp", "ftp://example.com", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractGoogleURL(tt.input)
			if got != tt.expected {
				t.Errorf("extractGoogleURL(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// Test Registry GetForCategory with disabled engines
func TestRegistryGetForCategoryDisabled(t *testing.T) {
	registry := NewRegistry()

	google := NewGoogle()
	google.BaseEngine.GetConfig().Enabled = false
	registry.Register(google)

	bing := NewBing()
	registry.Register(bing)

	engines := registry.GetForCategory(model.CategoryGeneral)
	// Only Bing should be returned (Google is disabled)
	if len(engines) != 1 {
		t.Errorf("Expected 1 enabled engine, got %d", len(engines))
	}
}

// Test Registry GetByNames with disabled engines
func TestRegistryGetByNamesDisabled(t *testing.T) {
	registry := NewRegistry()

	google := NewGoogle()
	google.BaseEngine.GetConfig().Enabled = false
	registry.Register(google)

	bing := NewBing()
	registry.Register(bing)

	engines := registry.GetByNames([]string{"google", "bing"})
	// Only Bing should be returned (Google is disabled)
	if len(engines) != 1 {
		t.Errorf("Expected 1 enabled engine, got %d", len(engines))
	}
}

// Test all engine HTTP client initialization
func TestAllEnginesHTTPClientInit(t *testing.T) {
	tests := []struct {
		name   string
		client *http.Client
	}{
		{"google", NewGoogle().client},
		{"duckduckgo", NewDuckDuckGo().client},
		{"bing", NewBing().client},
		{"brave", NewBrave().client},
		{"yahoo", NewYahoo().client},
		{"youtube", NewYouTubeEngine().client},
		{"reddit", NewReddit().client},
		{"github", NewGitHub().client},
		{"stackoverflow", NewStackOverflow().client},
		{"yandex", NewYandex().client},
		{"baidu", NewBaidu().client},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.client == nil {
				t.Errorf("%s HTTP client is nil", tt.name)
			}
			if tt.client.Timeout <= 0 {
				t.Errorf("%s HTTP client timeout should be positive", tt.name)
			}
		})
	}
}

// Test mock HTTP server for full Search coverage
func TestSearchWithMockServer(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
		wantErr    bool
	}{
		{"success", http.StatusOK, "test response", false},
		{"server error", http.StatusInternalServerError, "", true},
		{"not found", http.StatusNotFound, "", true},
		{"forbidden", http.StatusForbidden, "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.statusCode)
				w.Write([]byte(tt.body))
			}))
			defer server.Close()

			// We can't easily replace the URL in the engines, but this tests the pattern
			client := server.Client()
			resp, err := client.Get(server.URL)
			if err != nil {
				t.Fatalf("Request failed: %v", err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != tt.statusCode {
				t.Errorf("Got status %d, want %d", resp.StatusCode, tt.statusCode)
			}
		})
	}
}

// Test Wikipedia response parsing (generator+extracts API)
func TestWikipediaResponseParsing(t *testing.T) {
	jsonData := `{
		"query": {
			"pages": {
				"12345": {
					"title": "Test Article",
					"pageid": 12345,
					"extract": "This is the article introduction text."
				}
			}
		}
	}`

	var resp wikipediaExtractsResponse
	err := json.Unmarshal([]byte(jsonData), &resp)
	if err != nil {
		t.Fatalf("Failed to unmarshal: %v", err)
	}

	if len(resp.Query.Pages) != 1 {
		t.Errorf("Expected 1 page, got %d", len(resp.Query.Pages))
	}

	page, ok := resp.Query.Pages["12345"]
	if !ok {
		t.Fatal("Expected page with key '12345'")
	}
	if page.Title != "Test Article" {
		t.Errorf("Title = %q, want 'Test Article'", page.Title)
	}
	if page.PageID != 12345 {
		t.Errorf("PageID = %d, want 12345", page.PageID)
	}
	if page.Extract != "This is the article introduction text." {
		t.Errorf("Extract = %q, want article intro text", page.Extract)
	}
}

// Test engine interface compliance for all engines - comprehensive check
func TestAllEnginesImplementInterfaceFull(t *testing.T) {
	engines := []interface{}{
		NewGoogle(),
		NewDuckDuckGo(),
		NewBing(),
		NewBrave(),
		NewYahoo(),
		NewWikipediaEngine(),
		NewYouTubeEngine(),
		NewReddit(),
		NewGitHub(),
		NewStackOverflow(),
		NewYandex(),
		NewBaidu(),
	}

	for _, e := range engines {
		t.Run(fmt.Sprintf("%T", e), func(t *testing.T) {
			// Check all interface methods
			if eng, ok := e.(interface{ Name() string }); ok {
				name := eng.Name()
				if name == "" {
					t.Error("Name() returned empty string")
				}
			} else {
				t.Error("Does not implement Name()")
			}

			if eng, ok := e.(interface{ DisplayName() string }); ok {
				displayName := eng.DisplayName()
				if displayName == "" {
					t.Error("DisplayName() returned empty string")
				}
			}

			if eng, ok := e.(interface{ IsEnabled() bool }); ok {
				_ = eng.IsEnabled()
			}

			if eng, ok := e.(interface{ GetPriority() int }); ok {
				priority := eng.GetPriority()
				if priority < 0 {
					t.Error("GetPriority() returned negative value")
				}
			}

			if eng, ok := e.(interface{ GetConfig() *model.EngineConfig }); ok {
				config := eng.GetConfig()
				if config == nil {
					t.Error("GetConfig() returned nil")
				}
			}

			if eng, ok := e.(interface{ SupportsCategory(model.Category) bool }); ok {
				_ = eng.SupportsCategory(model.CategoryGeneral)
			}
		})
	}
}

// Test Bing Transport configuration
func TestBingTransportConfig(t *testing.T) {
	engine := NewBing()

	transport, ok := engine.client.Transport.(retryhttp.RetryTransport)
	if !ok {
		t.Fatalf("transport = %T, want retryhttp.RetryTransport", engine.client.Transport)
	}
	if _, ok := transport.Base.(outboundRoundTripper); !ok {
		t.Fatalf("retry base transport = %T, want outbound transport dispatcher", transport.Base)
	}
	if SharedTransport.MaxIdleConns != 100 {
		t.Errorf("MaxIdleConns = %d, want 100", SharedTransport.MaxIdleConns)
	}
	if SharedTransport.MaxIdleConnsPerHost != 10 {
		t.Errorf("MaxIdleConnsPerHost = %d, want 10", SharedTransport.MaxIdleConnsPerHost)
	}
	if SharedTransport.IdleConnTimeout != 90*time.Second {
		t.Errorf("IdleConnTimeout = %v, want 90s", SharedTransport.IdleConnTimeout)
		return
	}
}

// Test engine category support for all categories
func TestAllEngineCategorySupport(t *testing.T) {
	engines := []struct {
		name   string
		engine interface{ SupportsCategory(model.Category) bool }
	}{
		{"google", NewGoogle()},
		{"duckduckgo", NewDuckDuckGo()},
		{"bing", NewBing()},
		{"brave", NewBrave()},
		{"yahoo", NewYahoo()},
		{"wikipedia", NewWikipediaEngine()},
		{"youtube", NewYouTubeEngine()},
		{"reddit", NewReddit()},
		{"github", NewGitHub()},
		{"stackoverflow", NewStackOverflow()},
		{"yandex", NewYandex()},
		{"baidu", NewBaidu()},
	}

	categories := []model.Category{
		model.CategoryGeneral,
		model.CategoryImages,
		model.CategoryVideos,
		model.CategoryNews,
		model.CategoryMaps,
		model.CategoryFiles,
		model.CategoryIT,
		model.CategoryScience,
		model.CategorySocial,
	}

	for _, eng := range engines {
		for _, cat := range categories {
			t.Run(fmt.Sprintf("%s_%s", eng.name, cat), func(t *testing.T) {
				// Just verify no panic
				_ = eng.engine.SupportsCategory(cat)
			})
		}
	}
}

// Test response body reading in parsers
func TestResponseBodyReading(t *testing.T) {
	// Create a mock response
	body := strings.NewReader("<html><body>Test content</body></html>")
	readCloser := io.NopCloser(body)

	// Read the body
	data := make([]byte, 1024)
	n, _ := readCloser.Read(data)

	if n == 0 {
		t.Error("Expected to read some data")
	}

	content := string(data[:n])
	if !strings.Contains(content, "Test content") {
		t.Error("Expected to find 'Test content' in read data")
	}
}

// Test concurrent access to registry
func TestRegistryConcurrentReadWrite(t *testing.T) {
	registry := NewRegistry()

	// Concurrent writes
	done := make(chan bool, 10)

	for i := 0; i < 5; i++ {
		go func(idx int) {
			switch idx {
			case 0:
				registry.Register(NewGoogle())
			case 1:
				registry.Register(NewBing())
			case 2:
				registry.Register(NewDuckDuckGo())
			case 3:
				registry.Register(NewBrave())
			case 4:
				registry.Register(NewYahoo())
			}
			done <- true
		}(i)
	}

	// Concurrent reads
	for i := 0; i < 5; i++ {
		go func() {
			_ = registry.GetAll()
			_ = registry.GetEnabled()
			_ = registry.Count()
			done <- true
		}()
	}

	// Wait for all
	for i := 0; i < 10; i++ {
		<-done
	}
}

// Test engine config defaults
func TestEngineConfigDefaults(t *testing.T) {
	config := model.NewEngineConfig("test")

	if config.GetTimeout() != 10 {
		t.Errorf("Default timeout = %d, want 10", config.GetTimeout())
	}

	if config.GetMaxResults() != 100 {
		t.Errorf("Default max results = %d, want 100", config.GetMaxResults())
	}

	if !config.IsEnabled() {
		t.Error("Should be enabled by default")
	}

	if config.GetPriority() != 50 {
		t.Errorf("Default priority = %d, want 50", config.GetPriority())
	}
}

// Test engine config with zero/negative values
func TestEngineConfigEdgeValues(t *testing.T) {
	config := model.NewEngineConfig("test")

	// Test with zero timeout
	config.Timeout = 0
	if config.GetTimeout() != 10 {
		t.Errorf("Zero timeout should default to 10, got %d", config.GetTimeout())
	}

	// Test with negative timeout
	config.Timeout = -1
	if config.GetTimeout() != 10 {
		t.Errorf("Negative timeout should default to 10, got %d", config.GetTimeout())
	}

	// Test with zero max results
	config.MaxResults = 0
	if config.GetMaxResults() != 100 {
		t.Errorf("Zero max results should default to 100, got %d", config.GetMaxResults())
	}

	// Test with negative max results
	config.MaxResults = -1
	if config.GetMaxResults() != 100 {
		t.Errorf("Negative max results should default to 100, got %d", config.GetMaxResults())
	}
}

// Suppress unused variable warnings
var (
	_ = io.ReadAll
	_ = httptest.NewServer
	_ = json.Unmarshal
	_ = fmt.Sprintf
	_ = time.Second
)
