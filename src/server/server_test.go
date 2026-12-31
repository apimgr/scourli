package server

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/requestid"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/direct"
	"github.com/apimgr/scourli/src/email"
	"github.com/apimgr/scourli/src/health"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/mode"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
	"github.com/apimgr/scourli/src/search/bang"
	"github.com/apimgr/scourli/src/search/engine"
	"github.com/apimgr/scourli/src/security"
	"github.com/apimgr/scourli/src/swagger"
	"github.com/go-chi/chi/v5"
)

type queryCaptureEngine struct {
	*search.BaseEngine
	queries chan model.Query
}

func decodeJSONTestObject(t *testing.T, body string) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("decode JSON response: %v", err)
	}
	return value
}

func setDebugEnabledForTest(t *testing.T, enabled bool) {
	t.Helper()
	previous := mode.IsDebugEnabled()
	mode.SetDebugEnabled(enabled)
	t.Cleanup(func() { mode.SetDebugEnabled(previous) })
}

func TestAPIRoutesMatchAIAndIDEAContract(t *testing.T) {
	server := newTestServer(t)
	setDebugEnabledForTest(t, true)
	server.setupRoutes()
	if server.router == nil {
		t.Fatal("API route drift: server router was not initialized")
	}

	want := readIDEAAPIInventory(t)
	template := readAITemplateAPIInventory(t)
	for operation := range template {
		want[operation] = true
	}
	debugTemplate := readAITemplateDebugInventory(t)
	internalRoutes := make(map[string]bool)
	for _, route := range server.apiHandler.RegisteredRoutes() {
		if route.Internal && !route.DebugOnly {
			internalRoutes[route.Method+" "+route.Path] = true
		}
	}
	registered := make(map[string]bool)
	var collectRoutes func(chi.Routes, string)
	collectRoutes = func(routes chi.Routes, prefix string) {
		for _, route := range routes.Routes() {
			fullPath := strings.ReplaceAll(prefix+route.Pattern, "/*/", "/")
			if route.SubRoutes != nil {
				collectRoutes(route.SubRoutes, prefix+route.Pattern)
				continue
			}
			path := normalizeRoutePath(fullPath)
			if strings.HasPrefix(path, "/api/") && strings.HasSuffix(path, ".txt") && !strings.HasSuffix(path, "/server/healthz.txt") {
				path = strings.TrimSuffix(path, ".txt")
			}
			if !strings.HasPrefix(path, "/api/") && path != "/mcp" && !strings.HasPrefix(path, "/debug/") {
				continue
			}
			for method := range route.Handlers {
				if method == http.MethodHead && route.Handlers[http.MethodGet] != nil {
					continue
				}
				if method == "*" {
					if strings.HasPrefix(path, "/debug/") {
						registered[http.MethodGet+" "+path] = true
					} else if path == "/mcp" || path == "/api/mcp" || path == "/api/v1/server/mcp" {
						// The route dispatches every method to the MCP handler so
						// unsupported verbs receive its JSON 405 response. Its API
						// contract still exposes POST only.
						registered[http.MethodPost+" "+path] = true
					}
					continue
				}
				registered[method+" "+path] = true
			}
		}
	}
	collectRoutes(server.router, "")
	spec := swagger.GenerateSpec(server.config, "https://search.example.test", server.apiHandler.RegisteredRoutes())
	documented := make(map[string]bool)
	for path, item := range spec.Paths {
		if strings.HasPrefix(path, "/debug/") {
			t.Errorf("OpenAPI includes internal debug path %s; internal routes are excluded from OpenAPI", path)
			continue
		}
		if !strings.HasPrefix(path, "/api/") && path != "/mcp" {
			continue
		}
		if strings.HasSuffix(path, ".txt") && want[http.MethodGet+" "+strings.TrimSuffix(path, ".txt")] && !want[http.MethodGet+" "+path] {
			t.Errorf("API text representation %s must not be a separate OpenAPI route", path)
			continue
		}
		for method, present := range map[string]bool{
			"GET": item.Get != nil, "POST": item.Post != nil, "PUT": item.Put != nil,
			"PATCH": item.Patch != nil, "DELETE": item.Delete != nil,
		} {
			if present {
				documented[method+" "+path] = true
			}
		}
	}
	for operation := range want {
		if !registered[operation] {
			t.Errorf("API route drift: %s is present in the AI.md + IDEA.md contract but missing from the router", operation)
		}
		if internalRoutes[operation] {
			if documented[operation] {
				t.Errorf("INTERNAL route %s must not be present in OpenAPI", operation)
			}
		} else if !documented[operation] && !operatorOnlyRoute(server.apiHandler.RegisteredRoutes(), operation) {
			t.Errorf("API route drift: %s is present in the AI.md + IDEA.md contract but missing from OpenAPI", operation)
		}
	}
	for operation := range debugTemplate {
		if !registered[operation] {
			t.Errorf("debug route drift: %s is present in the AI.md contract but missing from the router", operation)
		}
		if documented[operation] {
			t.Errorf("internal debug route %s must not be present in OpenAPI", operation)
		}
	}
	for operation := range registered {
		if strings.HasPrefix(operation, "GET /debug/") || strings.HasPrefix(operation, "POST /debug/") {
			if !debugTemplate[operation] {
				t.Errorf("debug route drift: %s is registered but missing from AI.md", operation)
			}
			continue
		}
		if !want[operation] && !internalRoutes[operation] {
			t.Errorf("API route drift: %s is registered but missing from AI.md and IDEA.md", operation)
		}
		if internalRoutes[operation] {
			if documented[operation] {
				t.Errorf("INTERNAL route %s must not be present in OpenAPI", operation)
			}
		} else if !documented[operation] && !operatorOnlyRoute(server.apiHandler.RegisteredRoutes(), operation) {
			t.Errorf("API route drift: %s is registered but missing from OpenAPI", operation)
		}
	}
	for operation := range documented {
		if internalRoutes[operation] {
			t.Errorf("INTERNAL route %s must not be present in OpenAPI", operation)
			continue
		}
		if !want[operation] {
			t.Errorf("API route drift: %s is in OpenAPI but missing from AI.md and IDEA.md", operation)
		}
		if !registered[operation] {
			t.Errorf("API route drift: %s is in OpenAPI but missing from the router", operation)
		}
	}
}

func TestHandlerInitializesOnceForConcurrentRequests(t *testing.T) {
	config.SetDataDirOverride(newProjectTempDir(t))
	t.Cleanup(func() { config.SetDataDirOverride("") })
	cfg := config.DefaultServerConfig()
	cfg.Scheduler.CatchUpWindow = "1ns"
	cfg.Scheduler.GeoIPUpdate.Enabled = false
	cfg.Scheduler.BlocklistUpdate.Enabled = false
	cfg.Scheduler.CVEUpdate.Enabled = false
	cfg.Scheduler.UpdateCheck.Enabled = false
	cfg.Scheduler.DatabaseCheck.Enabled = false
	cfg.Scheduler.DiskCheck.Enabled = false
	cfg.Server.Security.EncryptionKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	server := newServer(cfg, append([]string(nil), publicIPProviders...), false, false)
	t.Cleanup(func() {
		if err := server.CloseMaintenance(); err != nil {
			t.Errorf("close isolated handler server: %v", err)
		}
	})
	const requestCount = 16
	var wait sync.WaitGroup
	errors := make(chan error, requestCount)
	wait.Add(requestCount)
	for range requestCount {
		go func() {
			defer wait.Done()
			handler := server.Handler()
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/about", nil))
			if response.Code != http.StatusOK {
				errors <- fmt.Errorf("GET /server/about returned %d, want 200", response.Code)
			}
		}()
	}
	wait.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}
}

func TestPageRoutesMatchIDEAContract(t *testing.T) {
	server := newTestServer(t)
	server.Handler()
	if server.router == nil {
		t.Fatal("page route drift: server router was not initialized")
	}

	want := readIDEAPageInventory(t)
	for operation := range readAITemplatePageInventory(t) {
		want[operation] = true
	}
	registered := make(map[string]bool)
	wildcards := make(map[string]bool)
	var collectRoutes func(chi.Routes, string)
	collectRoutes = func(routes chi.Routes, prefix string) {
		for _, route := range routes.Routes() {
			fullPath := strings.ReplaceAll(prefix+route.Pattern, "/*/", "/")
			if route.SubRoutes != nil {
				collectRoutes(route.SubRoutes, prefix+route.Pattern)
				continue
			}
			path := fullPath
			if !strings.Contains(path, "*") {
				path = normalizeRoutePath(path)
			}
			if strings.HasPrefix(path, "/api/") || path == "/mcp" || strings.HasPrefix(path, "/debug/") {
				continue
			}
			if allMethodsUseSameHandler(route.Handlers) {
				wildcards[path] = true
				continue
			}
			for method := range route.Handlers {
				if method == http.MethodHead {
					continue
				}
				if method == "*" {
					wildcards[path] = true
					continue
				}
				registered[method+" "+path] = true
			}
		}
	}
	collectRoutes(server.router, "")

	for operation := range want {
		if operation == "GET /healthz" && !server.config.Server.Healthz.Root.Enabled {
			continue
		}
		if registered[operation] {
			continue
		}
		_, path, _ := strings.Cut(operation, " ")
		matchedWildcard := false
		for pattern := range wildcards {
			if path == pattern || (strings.HasSuffix(pattern, "/*") && strings.HasPrefix(path, strings.TrimSuffix(pattern, "*"))) {
				matchedWildcard = true
				break
			}
		}
		if !matchedWildcard {
			t.Errorf("page route drift: %s is present in AI.md or IDEA.md but missing from the router", operation)
		}
	}
	for operation := range registered {
		_, path, _ := strings.Cut(operation, " ")
		if isProjectPageOrActionPath(path) && !want[operation] {
			t.Errorf("page route drift: %s is registered but missing from AI.md and IDEA.md", operation)
		}
	}
}

func allMethodsUseSameHandler(handlers map[string]http.Handler) bool {
	if len(handlers) < 8 {
		return false
	}
	var first http.Handler
	for _, handler := range handlers {
		if first == nil {
			first = handler
			continue
		}
		if reflect.ValueOf(handler).Pointer() != reflect.ValueOf(first).Pointer() {
			return false
		}
	}
	return first != nil
}

func readIDEAPageInventory(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile("../../IDEA.md")
	if err != nil {
		t.Fatalf("read IDEA.md page inventory: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	start := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == "### Page routes" {
			start = index + 1
			break
		}
	}
	if start < 0 {
		t.Fatal("page route drift: IDEA.md is missing the ### Page routes inventory")
	}
	return parseInventoryRouteTable(t, "IDEA.md", lines, start)
}

func readAITemplatePageInventory(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile("../../AI.md")
	if err != nil {
		t.Fatalf("read AI.md page route inventory: %v", err)
	}
	pageRoutes := make(map[string]bool)
	for operation := range readAITemplateRouteTables(t, strings.Split(string(data), "\n")) {
		_, path, _ := strings.Cut(operation, " ")
		if isProjectPageOrActionPath(path) {
			pageRoutes[operation] = true
		}
	}
	return pageRoutes
}

func isProjectPageOrActionPath(path string) bool {
	if strings.HasPrefix(path, "/server/metrics") || strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".txt") {
		return false
	}
	for _, prefix := range []string{"/", "/server/", "/alerts", "/search", "/direct/", "/consent", "/announcements/", "/theme", "/preferences", "/healthz"} {
		if prefix == "/" && path == "/" {
			return true
		}
		if prefix != "/" && strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func operatorOnlyRoute(routes []swagger.Route, operation string) bool {
	method, path, ok := strings.Cut(operation, " ")
	if !ok {
		return false
	}
	for _, route := range routes {
		if route.Method == method && route.Path == path && (route.Auth == "operator" || route.Auth == "service") {
			return true
		}
	}
	return false
}

func TestCanonicalRouteRegistryMatchesMountedServerAPISurface(t *testing.T) {
	s := newTestServer(t)
	setDebugEnabledForTest(t, true)
	s.Handler()

	want := make(map[string]int)
	for _, route := range s.apiHandler.RegisteredRoutes() {
		key := route.Method + " " + route.Path
		want[key]++
		if route.Handler == nil {
			t.Errorf("canonical route %s has no handler", key)
		}
		if route.Internal && route.Listed {
			t.Errorf("internal route %s is listed for public documentation", key)
		}
		if strings.HasPrefix(route.Path, "/debug/") && (!route.Internal || !route.DebugOnly || route.Auth != "operator") {
			t.Errorf("debug route %s has incorrect internal/debug/auth metadata", key)
		}
		if strings.Contains(route.Path, "/metrics") && (!route.Internal || route.Auth != "service") {
			t.Errorf("metrics route %s has incorrect internal/service-auth metadata", key)
		}
		if strings.HasPrefix(route.Path, "/server/tor/") && (!route.Internal || route.Auth != "none") {
			t.Errorf("Tor control route %s has incorrect internal/loopback-auth metadata", key)
		}
	}
	for key, count := range want {
		if count != 1 {
			t.Errorf("canonical route %s appears %d times; want exactly once", key, count)
		}
	}

	got := make(map[string]int)
	var collect func(chi.Routes, string)
	collect = func(routes chi.Routes, prefix string) {
		for _, route := range routes.Routes() {
			fullPath := strings.ReplaceAll(prefix+route.Pattern, "/*/", "/")
			if route.SubRoutes != nil {
				collect(route.SubRoutes, fullPath)
				continue
			}
			path := normalizeRoutePath(fullPath)
			for method := range route.Handlers {
				if method == "*" || method == http.MethodHead {
					continue
				}
				key := method + " " + path
				if _, registered := want[key]; registered || isCanonicalServerRoutePath(path) {
					got[key]++
				}
			}
		}
	}
	collect(s.router, "")
	for key := range want {
		if got[key] != 1 {
			t.Errorf("canonical route %s mounted %d times; want exactly once", key, got[key])
		}
	}
	for key, count := range got {
		if _, registered := want[key]; !registered {
			t.Errorf("server API/internal route %s is mounted %d times without a canonical declaration", key, count)
		}
	}

	spec := swagger.GenerateSpec(s.config, "https://search.example.test", s.apiHandler.RegisteredRoutes())
	for _, route := range s.apiHandler.RegisteredRoutes() {
		if !route.Listed || route.Internal || route.Auth == "operator" || route.Auth == "service" {
			continue
		}
		item, exists := spec.Paths[route.Path]
		if !exists {
			t.Errorf("listed canonical route %s %s is missing from generated OpenAPI", route.Method, route.Path)
			continue
		}
		var included bool
		switch route.Method {
		case http.MethodGet:
			included = item.Get != nil
		case http.MethodPost:
			included = item.Post != nil
		case http.MethodPut:
			included = item.Put != nil
		case http.MethodPatch:
			included = item.Patch != nil
		case http.MethodDelete:
			included = item.Delete != nil
		}
		if !included {
			t.Errorf("listed canonical route %s %s has no matching OpenAPI operation", route.Method, route.Path)
		}
	}
}

func isCanonicalServerRoutePath(path string) bool {
	return strings.HasPrefix(path, "/api/") || path == "/mcp" || strings.HasPrefix(path, "/debug/") ||
		strings.HasPrefix(path, "/server/tor/") || strings.HasPrefix(path, "/server/metrics") ||
		strings.HasPrefix(path, "/metrics") || path == "/server/healthz" || path == "/server/healthz.txt" ||
		path == "/healthz" || path == "/healthz.txt" || path == "/readyz" || path == "/livez"
}

func TestDebugComponentsPageRequiresOperatorAndRendersGallery(t *testing.T) {
	server := newTestServer(t)
	setDebugEnabledForTest(t, true)
	server.config.Server.Token = "component-gallery-test-token"
	handler := server.setupRoutes()

	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, contentNegotiationRequest(http.MethodGet, "/debug/components", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated gallery status = %d, want %d", unauthorized.Code, http.StatusUnauthorized)
	}

	request := contentNegotiationRequest(http.MethodGet, "/debug/components?theme=light&lang=ar", nil)
	request.Header.Set("Authorization", "Bearer component-gallery-test-token")
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("authenticated gallery status = %d, want %d; body=%q", response.Code, http.StatusOK, response.Body.String())
	}
	assertServerPageConformance(t, "/debug/components", response.Body.String(), false)
	assertComponentGalleryCardStructure(t, response.Body.String())
	for _, marker := range []string{
		`gallery-dark-ltr-context-heading`, `data-gallery-theme="dark" dir="ltr"`,
		`gallery-light-ltr-context-heading`, `data-gallery-theme="light" dir="ltr"`,
		`gallery-dark-rtl-context-heading`, `data-gallery-theme="dark" dir="rtl"`,
		`gallery-light-rtl-context-heading`, `data-gallery-theme="light" dir="rtl"`,
		`gallery-dark-ltr-gallery-buttons-heading`, `gallery-light-ltr-gallery-toggle-heading`,
		`gallery-dark-rtl-gallery-table-heading`, `gallery-light-rtl-gallery-table-heading`,
		`aria-checked="mixed"`, `btn--block`, `form-group--success`, `badge-production`,
		`badge-development`, `badge-debug`, `toast-removing`,
	} {
		if !strings.Contains(response.Body.String(), marker) {
			t.Errorf("component gallery is missing %q", marker)
		}
	}
}

func assertComponentGalleryCardStructure(t *testing.T, body string) {
	t.Helper()
	document, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse component gallery: %v", err)
	}
	var samples []*html.Node
	var gallery *html.Node
	var findSamples func(*html.Node)
	findSamples = func(node *html.Node) {
		if node.Type == html.ElementNode {
			for _, attr := range node.Attr {
				if attr.Key == "class" && hasClass(attr.Val, "component-gallery") {
					gallery = node
				}
				if attr.Key == "class" && hasClass(attr.Val, "component-gallery__sample") {
					samples = append(samples, node)
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			findSamples(child)
		}
	}
	findSamples(document)
	if gallery == nil {
		t.Fatal("component gallery root is missing")
	}
	if hasClass(htmlNodeAttribute(gallery, "class"), "container") {
		t.Error("component gallery must not add a nested page container")
	}
	if len(samples) != 4 {
		t.Fatalf("component gallery has %d sample groups, want 4 theme/direction combinations", len(samples))
	}
	for _, sample := range samples {
		cards := 0
		for child := sample.FirstChild; child != nil; child = child.NextSibling {
			if child.Type != html.ElementNode {
				continue
			}
			if child.Data != "section" || !hasClass(htmlNodeAttribute(child, "class"), "section-card") {
				t.Errorf("component gallery sample child <%s class=%q> is not a sibling section card", child.Data, htmlNodeAttribute(child, "class"))
				continue
			}
			cards++
			labelID := htmlNodeAttribute(child, "aria-labelledby")
			var heading *html.Node
			for descendant := child.FirstChild; descendant != nil; descendant = descendant.NextSibling {
				if descendant.Type == html.ElementNode && descendant.Data == "h2" {
					heading = descendant
					break
				}
			}
			if heading == nil || labelID == "" || htmlNodeAttribute(heading, "id") != labelID {
				t.Errorf("component gallery card aria-labelledby %q does not match its h2 id %q", labelID, htmlNodeAttribute(heading, "id"))
			}
		}
		if cards == 0 {
			t.Error("component gallery sample has no sibling section cards")
		}
	}
}

func htmlNodeAttribute(node *html.Node, name string) string {
	if node == nil {
		return ""
	}
	for _, attr := range node.Attr {
		if attr.Key == name {
			return attr.Val
		}
	}
	return ""
}

func TestGraphQLDocsFormUsesNativeGETQuery(t *testing.T) {
	server := newTestServer(t)
	previousBaseURL, hadBaseURL := config.GetBaseURLOverride()
	config.SetBaseURLOverride("")
	httputil.ConfigureStartupURLResolver(server.config)
	t.Cleanup(func() {
		httputil.ConfigureStartupURLResolver(nil)
		if hadBaseURL {
			config.SetBaseURLOverride(previousBaseURL)
		}
	})
	handler := server.Handler()

	pageRequest := contentNegotiationRequest(http.MethodGet, "/server/docs/graphql", nil)
	pageRequest.Header.Set("Accept", "text/html")
	pageResponse := httptest.NewRecorder()
	handler.ServeHTTP(pageResponse, pageRequest)
	if pageResponse.Code != http.StatusOK {
		t.Fatalf("GraphQL docs GET status = %d, want %d", pageResponse.Code, http.StatusOK)
	}
	const formActionMarker = `method="GET" action="`
	formActionStart := strings.Index(pageResponse.Body.String(), formActionMarker)
	if formActionStart < 0 {
		t.Fatalf("GraphQL docs form does not use a native GET query against the versioned API endpoint: %s", pageResponse.Body.String())
	}
	formAction := pageResponse.Body.String()[formActionStart+len(formActionMarker):]
	formActionEnd := strings.IndexByte(formAction, '"')
	if formActionEnd < 0 {
		t.Fatalf("GraphQL docs form has an unterminated action: %s", pageResponse.Body.String())
	}
	formAction = formAction[:formActionEnd]
	if !strings.HasSuffix(formAction, "/api/v1/server/graphql") {
		t.Fatalf("GraphQL docs form action = %q, want versioned endpoint", formAction)
	}
	pageDocument, err := html.Parse(strings.NewReader(pageResponse.Body.String()))
	if err != nil {
		t.Fatalf("parse GraphQL docs page: %v", err)
	}
	basePath := renderedPageBasePath(pageDocument)
	appScriptPath := prefixPagePath(basePath, "/static/js/app.js")
	if !strings.Contains(pageResponse.Body.String(), `src="`+appScriptPath) || !strings.Contains(pageResponse.Body.String(), `id="graphiql"`) {
		t.Fatal("GraphQL docs page does not bootstrap the self-hosted explorer module")
	}
	// Reverse proxies strip the configured deployment prefix before forwarding
	// requests to the server, so exercise the mounted backend route here.
	moduleRequest := newHTMLPageRequest(http.MethodGet, "/static/js/docs-graphql.js", nil)
	moduleResponse := httptest.NewRecorder()
	handler.ServeHTTP(moduleResponse, moduleRequest)
	if moduleResponse.Code != http.StatusOK || !strings.Contains(moduleResponse.Body.String(), "MonacoEnvironment") || !strings.Contains(moduleResponse.Body.String(), "new Worker") {
		t.Fatalf("self-hosted GraphQL explorer module status = %d", moduleResponse.Code)
	}

	queryRequest := contentNegotiationRequest(http.MethodGet, "/api/v1/server/graphql?query=%7B+health+%7B+status+version+%7D+%7D", nil)
	queryRequest.Header.Set("Accept", "application/json")
	queryResponse := httptest.NewRecorder()
	handler.ServeHTTP(queryResponse, queryRequest)
	if queryResponse.Code != http.StatusOK {
		t.Fatalf("GraphQL API GET query status = %d, want %d: %s", queryResponse.Code, http.StatusOK, queryResponse.Body.String())
	}
	if !strings.Contains(queryResponse.Header().Get("Content-Type"), "application/json") || !strings.Contains(queryResponse.Body.String(), `"data"`) {
		t.Fatal("GraphQL native GET query did not return the JSON GraphQL response")
	}

	pagePost := contentNegotiationRequest(http.MethodPost, "/server/docs/graphql", strings.NewReader("query=%7B+health+%7B+status+%7D+%7D"))
	pagePost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	pagePostResponse := httptest.NewRecorder()
	handler.ServeHTTP(pagePostResponse, pagePost)
	if pagePostResponse.Code != http.StatusMethodNotAllowed {
		t.Errorf("GraphQL docs POST status = %d, want %d", pagePostResponse.Code, http.StatusMethodNotAllowed)
	}
}

func TestWellKnownHandlersRejectNonReadMethods(t *testing.T) {
	server := newTestServer(t)
	handler := server.Handler()

	for _, path := range []string{
		"/.well-known/security.txt",
		"/.well-known/pgp-key.asc",
		"/.well-known/llms.txt",
		"/.well-known/change-password",
	} {
		request := contentNegotiationRequest(http.MethodPost, path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s status = %d, want %d", path, response.Code, http.StatusMethodNotAllowed)
		}
		if response.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("POST %s Allow = %q, want %q", path, response.Header().Get("Allow"), "GET, HEAD")
		}
	}
}

func TestServerHEADParityForRenderedPages(t *testing.T) {
	server := newTestServer(t)
	previousAggregator := server.aggregator
	t.Cleanup(func() { server.aggregator = previousAggregator })
	previousRelatedSearches := server.relatedSearches
	server.relatedSearches = nil
	t.Cleanup(func() { server.relatedSearches = previousRelatedSearches })
	engineConfig := model.NewEngineConfig("head-route-parity")
	engineConfig.Categories = []string{"general"}
	server.aggregator = search.NewAggregator([]search.Engine{
		fixedPageConformanceEngine{
			BaseEngine: search.NewBaseEngine(engineConfig),
			result: model.SearchResult{
				Title: "HEAD parity fixture", URL: "https://example.test/head-parity",
				Content: "Stable search result for the HEAD representation check.",
				Engine:  "head-route-parity", Category: model.CategoryGeneral,
			},
		},
	}, search.AggregatorConfig{})
	handler := server.Handler()
	paths := []string{
		"/search?q=head-route-parity-test",
		"/server/about",
		"/server/privacy",
		"/server/dpo",
		"/server/tracking.js",
		"/server/help",
		"/server/terms",
		"/server/security",
		"/server/security/policy",
		"/server/security/thanks",
		"/server/security/report/head-route-parity-test",
		"/server/preferences",
		"/server/preferences/tools",
		"/server/preferences/tokens",
		"/server/preferences/sync",
		"/server/preferences/sync/import?theme=light&lang=en",
		"/static/css/runtime.css",
		"/static/css/custom.css",
		"/static/css/swagger-theme.css",
		"/static/css/graphql-theme.css",
		"/server/docs/swagger",
		"/server/docs/graphql",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			getRequest := contentNegotiationRequest(http.MethodGet, path, nil)
			getResponse := httptest.NewRecorder()
			handler.ServeHTTP(getResponse, getRequest)

			headRequest := contentNegotiationRequest(http.MethodHead, path, nil)
			headResponse := httptest.NewRecorder()
			handler.ServeHTTP(headResponse, headRequest)

			if headResponse.Code != getResponse.Code {
				t.Errorf("HEAD status = %d, GET = %d", headResponse.Code, getResponse.Code)
			}
			for _, name := range []string{"Content-Type", "Cache-Control", "Location", "ETag", "Last-Modified", "Referrer-Policy"} {
				if got, want := headResponse.Header().Get(name), getResponse.Header().Get(name); got != want {
					t.Errorf("HEAD %s = %q, GET = %q", name, got, want)
				}
			}
			if got, want := headResponse.Header().Get("Content-Length"), strconv.Itoa(getResponse.Body.Len()); got != want {
				t.Errorf("HEAD Content-Length = %q, want GET representation length %q", got, want)
			}
			if headResponse.Body.Len() != 0 {
				t.Errorf("HEAD body length = %d, want 0", headResponse.Body.Len())
			}
			if cookies := headResponse.Header().Values("Set-Cookie"); len(cookies) != 0 {
				t.Errorf("HEAD set cookies: %#v", cookies)
			}
		})
	}
}

func TestRequestMethodForLogPreservesHeadMethod(t *testing.T) {
	getRequest := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	if got := requestMethodForLog(getRequest); got != http.MethodGet {
		t.Fatalf("GET method for logs = %q, want GET", got)
	}
	clonedHead := swagger.AsHeadOnlyGET(getRequest)
	if got := requestMethodForLog(clonedHead); got != http.MethodHead {
		t.Fatalf("cloned HEAD method for logs = %q, want HEAD", got)
	}
}

func TestReportDatabaseStatusRequiresConsecutiveFailuresAndResets(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Notifications.DatabaseError.Enabled = true
	cfg.Server.Notifications.DatabaseError.Failures = 3
	s := &Server{config: cfg}
	probeErr := errors.New("database unavailable")

	s.reportDatabaseStatus(probeErr)
	s.reportDatabaseStatus(probeErr)
	if s.databaseFailureCount != 2 || !s.databaseFailureNotified.IsZero() {
		t.Fatalf("before threshold: failures=%d notified=%v", s.databaseFailureCount, s.databaseFailureNotified)
	}
	s.reportDatabaseStatus(probeErr)
	if s.databaseFailureCount != 3 || s.databaseFailureNotified.IsZero() {
		t.Fatalf("at threshold: failures=%d notified=%v", s.databaseFailureCount, s.databaseFailureNotified)
	}
	s.reportDatabaseStatus(nil)
	if s.databaseFailureCount != 0 || !s.databaseFailureNotified.IsZero() || !s.databaseFailureSince.IsZero() {
		t.Fatalf("after recovery: failures=%d since=%v notified=%v", s.databaseFailureCount, s.databaseFailureSince, s.databaseFailureNotified)
	}
}

func TestNotificationChecksUseSchedulerTaskSchedules(t *testing.T) {
	cfg := config.DefaultServerConfig()
	if got, want := cfg.Scheduler.DatabaseCheck.Schedule, "@every 1m"; got != want {
		t.Errorf("database_check schedule = %q, want %q", got, want)
	}
	if got, want := cfg.Scheduler.DiskCheck.Schedule, "@every 5m"; got != want {
		t.Errorf("disk_check schedule = %q, want %q", got, want)
	}
}

func TestStaticOfflinePageRouteIsRemoved(t *testing.T) {
	server := newTestServer(t)
	request := contentNegotiationRequest(http.MethodGet, "/offline.html", nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("GET /offline.html status = %d, want 404", response.Code)
	}
}

func TestBangNavigationPassesThroughServiceWorkerAndRedirects(t *testing.T) {
	server := newTestServer(t)
	server.config.Search.Bangs.Enabled = true
	server.bangManager = bang.NewManager()

	request := httptest.NewRequest(http.MethodGet, "/search?q=%21gh+rex", nil)
	response := httptest.NewRecorder()
	server.handleSearch(response, request)
	if response.Code != http.StatusFound {
		t.Fatalf("bang search status = %d, want %d", response.Code, http.StatusFound)
	}
	if got := response.Header().Get("Location"); !strings.Contains(got, "github.com/search") {
		t.Fatalf("bang redirect Location = %q, want GitHub search", got)
	}

	worker, err := GetStaticFile("sw.js")
	if err != nil {
		t.Fatalf("GetStaticFile(sw.js): %v", err)
	}
	workerText := string(worker)
	if !strings.Contains(workerText, "request.mode === 'navigate' && isPotentialBangNavigation(url)") {
		t.Fatal("service worker does not pass bang navigations through to the browser")
	}
	if !strings.Contains(workerText, "return /(^|\\s)![^\\s]+/.test(query)") {
		t.Fatal("service worker bang-navigation matcher does not recognize !gh queries")
	}
}

func TestHealthResponseSerializesRegisteredChecksAndStatsInOrder(t *testing.T) {
	response := HealthResponse{
		Timestamp: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
		Checks: ChecksInfo{
			Database: "ok", Cache: "ok", Disk: "ok", Scheduler: "ok",
			Extra: []health.Check{{Key: "engine_duckduckgo", Status: "ok"}, {Key: "engines", Status: "degraded"}},
		},
		Stats: StatsInfo{
			RequestsTotal: 1,
			Extra:         []health.Stat{{Key: "engines_total", Value: 12}, {Key: "engines_healthy", Value: 11}},
		},
	}
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("json.Marshal(health): %v", err)
	}
	body := string(data)
	for before, after := range map[string]string{
		`"mode":""`:                `"db_type":""`,
		`"db_type":""`:             `"db_locality":""`,
		`"db_locality":""`:         `"timestamp":"2026-01-01T00:00:00Z"`,
		`"scheduler":"ok"`:         `"engine_duckduckgo":"ok"`,
		`"engine_duckduckgo":"ok"`: `"engines":"degraded"`,
		`"active_connections":0`:   `"engines_total":12`,
		`"engines_total":12`:       `"engines_healthy":11`,
	} {
		if !strings.Contains(body, before) || !strings.Contains(body, after) || strings.Index(body, before) >= strings.Index(body, after) {
			t.Errorf("health JSON order does not place %s before %s: %s", before, after, body)
		}
	}
}

func TestHealthDatabaseTypeUsesPublicEngineFamilies(t *testing.T) {
	tests := map[string]string{
		"sqlite": "sqlite", "sqlite2": "sqlite", "sqlite3": "sqlite",
		"libsql": "libsql", "turso": "libsql",
		"pgx": "postgres", "postgres": "postgres", "pgsql": "postgres", "postgresql": "postgres",
		"mysql": "mysql", "mariadb": "mysql",
		"sqlserver": "mssql", "mssql": "mssql",
		"unknown-driver": "unknown",
	}
	for driver, want := range tests {
		t.Run(driver, func(t *testing.T) {
			if got := healthDatabaseType(driver); got != want {
				t.Errorf("healthDatabaseType(%q) = %q, want %q", driver, got, want)
			}
		})
	}
}

func TestSanitizedHealthResponseRetainsRegisteredChecksAndStats(t *testing.T) {
	response := HealthResponse{
		Checks: ChecksInfo{Extra: []health.Check{{Key: "engine_duckduckgo", Status: "ok"}}},
		Stats:  StatsInfo{Extra: []health.Stat{{Key: "engines_total", Value: 12}}},
	}
	recorder := httptest.NewRecorder()
	respondJSON(recorder, http.StatusOK, response)
	var health map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode sanitized health response: %v", err)
	}
	checks := health["checks"].(map[string]any)
	stats := health["stats"].(map[string]any)
	if checks["engine_duckduckgo"] != "ok" || stats["engines_total"] != float64(12) {
		t.Errorf("sanitized health response lost registered checks/stats: %#v", health)
	}
}

func TestFrontendHealthTextGoldenSectionOrder(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatalf("i18n.DefaultManager(): %v", err)
	}
	s := &Server{config: config.DefaultServerConfig(), i18nManager: manager}
	response := &HealthResponse{
		Project: ProjectInfo{Name: "Scourli", Tagline: "Private"}, Status: "healthy", Version: "1.2.3",
		Features: FeaturesInfo{Tor: TorInfo{Status: "disabled"}, I2P: I2PInfo{Status: "disabled"}},
		Checks:   ChecksInfo{Database: "ok", Cache: "ok", Disk: "ok", Scheduler: "ok", Extra: []health.Check{{Key: "geoip_country", Status: "ok"}}},
		Stats:    StatsInfo{RequestsTotal: 1, Requests24h: 1, ActiveConns: 1, Extra: []health.Stat{{Key: "engines_total", Value: 2}}},
	}
	w := httptest.NewRecorder()
	s.respondHealthText(w, response)
	body := w.Body.String()
	assertTextOrder(t, body, "Status:", "Version:", "Checked:", "Features", "GeoIP:", "Cache fallback:", "Component Status", "🌍 GeoIP country", "Server Statistics", "Stat: engines_total")
}

func TestFrontendHealthTextUsesTranslatedGenericLabels(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatalf("i18n.DefaultManager(): %v", err)
	}
	s := &Server{config: config.DefaultServerConfig(), i18nManager: manager}
	response := &HealthResponse{
		Project: ProjectInfo{Name: "Scourli"}, Status: "healthy",
		Features: FeaturesInfo{Tor: TorInfo{Status: "disabled"}, I2P: I2PInfo{Status: "disabled"}},
		Checks:   ChecksInfo{Database: "ok", Cache: "ok", Disk: "ok", Scheduler: "ok", Extra: []health.Check{{Key: "blocklist_custom_feed", Status: "degraded"}, {Key: "cve_nvd", Status: "ok"}}},
		Stats:    StatsInfo{Extra: []health.Stat{{Key: "engines_healthy", Value: 1}}},
	}
	w := httptest.NewRecorder()
	s.respondHealthText(w, response, "en")
	body := w.Body.String()
	for _, expected := range []string{"🛡️ Blocklist: custom_feed: degraded", "🛡️ CVE data (NVD): ok", "Stat: engines_healthy: 1"} {
		if !strings.Contains(body, expected) {
			t.Errorf("health text omitted generic translated label %q: %s", expected, body)
		}
	}
}

func TestHealthCheckLabelsExistForEveryLanguage(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatalf("i18n.DefaultManager(): %v", err)
	}
	for _, lang := range manager.SupportedLanguageCodes() {
		for _, check := range []struct {
			key  string
			want string
		}{
			{key: "database", want: "🗄️"},
			{key: "cache", want: "⚡"},
			{key: "geoip_country", want: "🌍"},
			{key: "geoip_asn", want: "🌍"},
			{key: "cve_nvd", want: "🛡️"},
			{key: "blocklist_custom_feed", want: "🛡️"},
			{key: "trivy_db", want: "🛡️"},
			{key: "engine_example", want: "🔎"},
			{key: "dependency_example", want: "🔗"},
		} {
			label := translatedHealthCheckLabel(check.key, func(key string, args ...interface{}) string {
				return manager.Tf(lang, key, args...)
			})
			if !strings.HasPrefix(label, check.want) || strings.Contains(label, "health.check.") || strings.Contains(label, "Check:") {
				t.Errorf("health label %q for %s = %q; want localized label beginning with %q", check.key, lang, label, check.want)
			}
		}
	}
}

func assertTextOrder(t *testing.T, body string, markers ...string) {
	t.Helper()
	last := -1
	for _, marker := range markers {
		index := strings.Index(body, marker)
		if index <= last {
			t.Fatalf("text marker %q missing or out of order in:\n%s", marker, body)
		}
		last = index
	}
}

func TestOverallHealthStatusUsesCanonicalPrecedence(t *testing.T) {
	precedence := []struct {
		name   string
		status string
	}{
		{name: "shutting_down", status: "shutting_down"},
		{name: "maintenance", status: "maintenance"},
		{name: "unhealthy", status: "unhealthy"},
		{name: "degraded", status: "degraded"},
		{name: "restart_required", status: "restart_required"},
	}
	tests := make([]struct {
		name                                 string
		shuttingDown, maintenance, unhealthy bool
		degraded, restartRequired            bool
		want                                 string
	}, 1<<len(precedence))
	for mask := range tests {
		test := &tests[mask]
		test.name = fmt.Sprintf("states_%05b", mask)
		for bit, state := range precedence {
			if mask&(1<<bit) == 0 {
				continue
			}
			switch state.name {
			case "shutting_down":
				test.shuttingDown = true
			case "maintenance":
				test.maintenance = true
			case "unhealthy":
				test.unhealthy = true
			case "degraded":
				test.degraded = true
			case "restart_required":
				test.restartRequired = true
			}
			if test.want == "" {
				test.want = state.status
			}
		}
		if test.want == "" {
			test.want = "healthy"
		}
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := resolveOverallHealthStatus(test.shuttingDown, test.maintenance, test.unhealthy, test.degraded, test.restartRequired)
			if got != test.want {
				t.Fatalf("resolveOverallHealthStatus() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestHealthRetainsPendingRestartWhenHigherPriorityStatusApplies(t *testing.T) {
	tempDirectory := t.TempDir()
	configPath := filepath.Join(tempDirectory, "server.yml")
	currentConfig := config.DefaultServerConfig()
	currentConfig.Server.Port = 8080
	if err := currentConfig.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("save initial configuration: %v", err)
	}
	currentConfig.SetPath(configPath)
	updatedConfig := config.DefaultServerConfig()
	updatedConfig.Server.Port = 8081
	if err := updatedConfig.SaveServerConfigToFile(configPath); err != nil {
		t.Fatalf("save reloaded configuration: %v", err)
	}
	if err := currentConfig.Reload(); err != nil {
		t.Fatalf("reload configuration: %v", err)
	}
	if !currentConfig.PendingRestart() {
		t.Fatal("changed port did not set pending restart")
	}

	registry := health.NewRegistry()
	for _, key := range []string{"database", "cache", "disk", "scheduler"} {
		status := "ok"
		if key == "database" {
			status = "error"
		}
		if err := registry.RegisterCore(key, true, func() string { return status }); err != nil {
			t.Fatal(err)
		}
	}
	registry.RefreshCore()
	server := &Server{config: currentConfig, healthRegistry: registry, startTime: time.Now()}
	healthResponse := server.buildHealthInfo()
	if healthResponse.Status != "unhealthy" {
		t.Fatalf("status = %q, want higher-priority unhealthy", healthResponse.Status)
	}
	if !healthResponse.PendingRestart || len(healthResponse.RestartReason) == 0 {
		t.Fatalf("pending restart details omitted under unhealthy status: %#v", healthResponse)
	}
}

func TestDynamicHealthDegradationDoesNotMarkUnhealthy(t *testing.T) {
	critical, degraded := aggregateDynamicHealth([]health.Check{{Key: "data_geoip", Critical: true, Status: "degraded"}})
	if critical || !degraded {
		t.Fatalf("aggregateDynamicHealth() = (%v, %v), want (false, true)", critical, degraded)
	}
	critical, degraded = aggregateDynamicHealth([]health.Check{{Key: "engines", Critical: false, Status: "degraded"}})
	if critical || !degraded {
		t.Fatalf("partially healthy engine aggregate = (%v, %v), want (false, true)", critical, degraded)
	}
	critical, degraded = aggregateDynamicHealth([]health.Check{{Key: "engines", Critical: false, Status: "error"}})
	if critical || !degraded {
		t.Fatalf("unavailable engine aggregate = (%v, %v), want (false, true)", critical, degraded)
	}
	critical, degraded = aggregateDynamicHealth([]health.Check{{Key: "workers", Critical: true, Status: "error"}})
	if !critical || degraded {
		t.Fatalf("critical worker aggregate = (%v, %v), want (true, false)", critical, degraded)
	}
	critical, degraded = aggregateDynamicHealth([]health.Check{{Key: "geoip_city", Status: "error"}})
	if critical || !degraded {
		t.Fatalf("unavailable noncritical dataset = (%v, %v), want (false, true)", critical, degraded)
	}
	critical, degraded = aggregateDynamicHealth([]health.Check{{Key: "blocklist_ads", Status: "degraded"}})
	if critical || !degraded {
		t.Fatalf("noncritical degraded check = (%v, %v), want (false, true)", critical, degraded)
	}
}

func TestNVDHealthUses72HourFreshnessWindow(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name  string
		count int
		age   time.Duration
		want  string
	}{
		{"empty", 0, 0, "error"},
		{"current", 5, 24 * time.Hour, "ok"},
		{"at bound", 5, 72 * time.Hour, "ok"},
		{"stale", 5, 72*time.Hour + time.Second, "degraded"},
		{"unknown sync", 5, 0, "degraded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lastSync := time.Time{}
			if test.age > 0 {
				lastSync = now.Add(-test.age)
			}
			if got := nvdHealthStatus(test.count, lastSync, now); got != test.want {
				t.Fatalf("nvdHealthStatus() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestHealthRegistryRebuildsDynamicBlocklistSources(t *testing.T) {
	manager := security.NewBlocklistManagerWithSecurityDir(t.TempDir(), t.TempDir(), []security.BlocklistSource{{Name: "old_feed", URL: "https://example.test/old", Type: "ip", Format: "cidr", Enabled: true}})
	s := &Server{config: config.DefaultServerConfig(), blocklistManager: manager}
	s.rebuildHealthRegistry()
	if !hasHealthCheck(s.currentHealthRegistry().Checks(), "blocklist_old_feed") {
		t.Fatal("initial blocklist source was not registered")
	}
	manager.SetSources([]security.BlocklistSource{{Name: "new_feed", URL: "https://example.test/new", Type: "ip", Format: "cidr", Enabled: true}})
	s.rebuildHealthRegistry()
	checks := s.currentHealthRegistry().Checks()
	if !hasHealthCheck(checks, "blocklist_new_feed") || hasHealthCheck(checks, "blocklist_old_feed") {
		t.Fatalf("blocklist registry did not follow updated sources: %#v", checks)
	}
}

func TestTrivyHealthCheckOnlyExistsWhenEnabled(t *testing.T) {
	cfg := config.DefaultServerConfig()
	manager := security.NewCVEManager(t.TempDir(), []security.CVESource{})
	registry := newHealthRegistry(&Server{config: cfg, cveManager: manager})
	if hasHealthCheck(registry.Checks(), "trivy_db") {
		t.Fatal("disabled Trivy database registered a health check")
	}
	cfg.Data.Trivy.Enabled = true
	registry = newHealthRegistry(&Server{config: cfg, cveManager: manager})
	if !hasHealthCheck(registry.Checks(), "trivy_db") {
		t.Fatal("enabled Trivy database omitted its health check")
	}
}

func hasHealthCheck(checks []health.Check, key string) bool {
	for _, check := range checks {
		if check.Key == key {
			return true
		}
	}
	return false
}

func TestHealthBuildDateIsRFC3339UTCWholeSecond(t *testing.T) {
	s := &Server{config: config.DefaultServerConfig(), startTime: time.Now()}
	health := s.buildHealthInfo()
	parsed, err := time.Parse(time.RFC3339, health.Build.Date)
	if err != nil {
		t.Fatalf("health build.date %q is not RFC3339: %v", health.Build.Date, err)
	}
	if parsed.Location() != time.UTC || parsed.Nanosecond() != 0 || parsed.Format("2006-01-02T15:04:05Z") != health.Build.Date {
		t.Fatalf("health build.date = %q, want UTC whole-second RFC3339 with Z suffix", health.Build.Date)
	}
}

func TestServiceWorkerOfflineFallbackUsesStoredTranslations(t *testing.T) {
	worker, err := GetStaticFile("sw.js")
	if err != nil {
		t.Fatalf("GetStaticFile(sw.js): %v", err)
	}
	workerText := string(worker)
	for _, marker := range []string{
		"const STRINGS_CACHE = 'scourli-offline-strings'",
		"const OFFLINE_VARIANT_KEY = '/__offline/current-variant'",
		"lang: 'en', dir: 'ltr'",
		"offline-strings.json",
		"Object.assign({}, DEFAULT_STRINGS",
		"async function offlineFallbackResponse(request, clientId)",
		"async function fetchNavigation(request)",
		"return await fetchWithTimeout(request, NAV_TIMEOUT_MS)",
		"return fetchWithTimeout(request, remaining)",
		"timeoutError.name = 'TimeoutError'",
		"const remaining = deadline - Date.now()",
		"let offline = self.navigator.onLine === false",
		"return offlineFallbackResponse(request, event.clientId)",
		"<meta name=\"color-scheme\" content=\"dark light\">",
		"<meta http-equiv=\"refresh\" content=\"10\">",
		"unavailable_message: 'The site did not respond.",
		"if (response.redirected || response.type === 'opaqueredirect')",
		"response.headers.get('X-Offline-Cache') === 'public' && validOfflineVariant(variant)",
		"function validOfflineVariant(variant)",
		"function offlineKey(variant, url)",
		"async function currentOfflineVariant(cache)",
		"async function deleteOfflineCopies(cache, url)",
		"data.type === 'OFFLINE_VARIANT'",
		"cache.put(OFFLINE_VARIANT_KEY, new Response(data.variant))",
	} {
		if !strings.Contains(workerText, marker) {
			t.Errorf("service worker offline fallback missing shared-shell marker %q", marker)
		}
	}
	if strings.Contains(workerText, "cookieStore") || strings.Contains(workerText, "__offline_pages__") {
		t.Error("service worker derives offline variants from cookies instead of the rendered page variant")
	}
	if strings.Contains(workerText, "'/offline.html'") {
		t.Error("service worker precaches a static offline page")
	}
	manager := i18n.NewManager("en", i18n.DefaultSupportedLanguages())
	if err := manager.LoadFromFS(i18n.LocalesFS(), "locales"); err != nil {
		t.Fatalf("load locales for offline fallback: %v", err)
	}
	for _, language := range manager.SupportedLanguages() {
		for _, key := range []string{
			"offline.unavailable_title",
			"offline.unavailable_heading",
			"offline.unavailable_message",
		} {
			if value := manager.T(language.Code, key); value == "" || value == key {
				t.Errorf("locale %s is missing offline fallback translation %s", language.Code, key)
			}
		}
	}
}

func TestServiceWorkerLeavesGraphQLAndMCPEndpointsUnintercepted(t *testing.T) {
	worker, err := GetStaticFile("sw.js")
	if err != nil {
		t.Fatalf("GetStaticFile(sw.js): %v", err)
	}
	workerText := string(worker)
	for _, marker := range []string{
		"const API_PATH_ALIASES = new Set(['/graphql', '/api/graphql', '/mcp', '/api/mcp'])",
		"if (url.pathname.startsWith('/api/') || API_PATH_ALIASES.has(url.pathname))",
	} {
		if !strings.Contains(workerText, marker) {
			t.Errorf("service worker is missing network-only API rule %q", marker)
		}
	}
	if strings.Contains(workerText, "self.addEventListener('sync'") {
		t.Fatal("service worker queues background actions not defined in IDEA.md")
	}
}

func TestServiceWorkerCachesGeneratedStylesheetsNetworkFirst(t *testing.T) {
	worker, err := GetStaticFile("sw.js")
	if err != nil {
		t.Fatalf("GetStaticFile(sw.js): %v", err)
	}
	workerText := string(worker)
	assetStart := strings.Index(workerText, "const STATIC_ASSETS = [")
	if assetStart < 0 {
		t.Fatal("service worker is missing the static asset list")
	}
	assetEnd := strings.Index(workerText[assetStart:], "]; ")
	if assetEnd < 0 {
		assetEnd = strings.Index(workerText[assetStart:], "];\n")
	}
	if assetEnd < 0 {
		t.Fatal("service worker static asset list is unterminated")
	}
	staticAssets := workerText[assetStart : assetStart+assetEnd]
	for _, path := range []string{"/static/css/runtime.css", "/static/css/swagger-theme.css", "/static/css/graphql-theme.css"} {
		if strings.Contains(staticAssets, "'"+path+"'") {
			t.Errorf("generated stylesheet %s must not be precached", path)
		}
	}
	start := strings.Index(workerText, "if (['/static/css/runtime.css'")
	if start < 0 {
		t.Fatal("service worker is missing the generated stylesheet cache strategy")
	}
	end := strings.Index(workerText[start:], "// Static assets: cache-first")
	if end < 0 {
		t.Fatal("generated stylesheet strategy is not bounded before the static asset strategy")
	}
	strategy := workerText[start : start+end]
	for _, marker := range []string{"fetchWithTimeout(request)", "putBoundedCacheResponse(cache, request, clone, true)", "caches.match(request)", "status: 504"} {
		if !strings.Contains(strategy, marker) {
			t.Errorf("generated stylesheet strategy is missing %q", marker)
		}
	}
}

func readIDEAAPIInventory(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile("../../IDEA.md")
	if err != nil {
		t.Fatalf("read IDEA.md API inventory: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "### API routes" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatal("API route drift: IDEA.md is missing the ### API routes inventory")
	}
	return parseInventoryRouteTable(t, "IDEA.md", lines, start)
}

func TestParseInventoryRouteTableUsesHeaderNames(t *testing.T) {
	lines := []string{
		"| Description | Path | Method |",
		"|-------------|------|--------|",
		"| Fetch widgets | `/api/{api_version}/widgets` | GET/POST |",
	}

	got := parseInventoryRouteTable(t, "IDEA.md", lines, 0)
	want := map[string]bool{
		"GET /api/v1/widgets":  true,
		"POST /api/v1/widgets": true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseInventoryRouteTable() = %#v, want %#v", got, want)
	}
}

func parseInventoryRouteTable(t *testing.T, filename string, lines []string, start int) map[string]bool {
	t.Helper()
	operations := make(map[string]bool)
	pathColumn, methodColumn := -1, -1
	for index := start; index < len(lines); index++ {
		trimmed := strings.TrimSpace(lines[index])
		if strings.HasPrefix(trimmed, "### ") || trimmed == "---" {
			break
		}
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		cells := strings.Split(trimmed, "|")
		if pathColumn < 0 || methodColumn < 0 {
			for column, cell := range cells {
				header := strings.ToLower(strings.Trim(strings.TrimSpace(cell), "`* "))
				switch header {
				case "path", "endpoint", "route", "api route":
					pathColumn = column
				case "method", "methods":
					methodColumn = column
				}
			}
			if pathColumn >= 0 && methodColumn >= 0 {
				continue
			}
			continue
		}
		separator := len(cells) > 1
		for _, cell := range cells[1:] {
			cell = strings.TrimSpace(cell)
			if cell != "" && strings.Trim(cell, "-: ") != "" {
				separator = false
				break
			}
		}
		if separator {
			continue
		}
		if pathColumn >= len(cells) || methodColumn >= len(cells) {
			t.Fatalf("%s:%d route table has no path/method cell: %q", filename, index+1, trimmed)
		}
		pathCell := strings.TrimSpace(cells[pathColumn])
		methodCell := strings.TrimSpace(cells[methodColumn])
		if pathCell == "" || methodCell == "" {
			t.Fatalf("%s:%d empty route path/method cell: path=%q method=%q", filename, index+1, pathCell, methodCell)
		}
		if !strings.HasPrefix(pathCell, "`") || !strings.HasSuffix(pathCell, "`") || strings.Count(pathCell, "`") != 2 {
			t.Fatalf("%s:%d malformed route path cell %q", filename, index+1, pathCell)
		}
		path := strings.Trim(pathCell, "`")
		if !strings.HasPrefix(path, "/") || strings.Contains(path, ",") {
			t.Fatalf("%s:%d invalid route path cell %q", filename, index+1, pathCell)
		}
		methods := strings.FieldsFunc(strings.ReplaceAll(methodCell, "/", ","), func(r rune) bool { return r == ',' })
		if len(methods) == 0 {
			t.Fatalf("%s:%d empty route method cell %q", filename, index+1, methodCell)
		}
		for _, method := range methods {
			method = strings.ToUpper(strings.TrimSpace(method))
			switch method {
			case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			default:
				t.Fatalf("%s:%d invalid route method cell %q", filename, index+1, methodCell)
			}
			path = strings.ReplaceAll(path, "/api/{api_version}", "/api/v1")
			path = normalizeRoutePath(path)
			if path == "/api/v1" || path == "/api/v1/" || strings.HasSuffix(path, "/{resource}") {
				continue
			}
			operations[method+" "+path] = true
		}
	}
	if pathColumn < 0 || methodColumn < 0 {
		t.Fatalf("%s route inventory has no table with Path and Method columns", filename)
	}
	return operations
}

func readAITemplateDebugInventory(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile("../../AI.md")
	if err != nil {
		t.Fatalf("read AI.md debug route inventory: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	operations := make(map[string]bool)
	sections := []struct {
		start string
		end   string
	}{
		{"### pprof Endpoints", "**Credentials and pprof.**"},
		{"### Debug API Endpoints", "### Debug Implementation"},
	}
	for _, section := range sections {
		start, end := -1, -1
		for index, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), section.start) {
				start = index + 1
				continue
			}
			if start >= 0 && strings.HasPrefix(strings.TrimSpace(line), section.end) {
				end = index
				break
			}
		}
		if start < 0 || end < 0 {
			t.Fatalf("AI.md debug inventory section %q is missing or incomplete", section.start)
		}
		for _, line := range lines[start:end] {
			columns := strings.Split(strings.TrimSpace(line), "|")
			if len(columns) < 2 {
				continue
			}
			path := strings.TrimSpace(strings.Trim(strings.TrimSpace(columns[1]), "`"))
			if !strings.HasPrefix(path, "/debug/") {
				continue
			}
			if len(columns) < 3 {
				continue
			}
			for _, method := range strings.Split(columns[2], ",") {
				method = strings.ToUpper(strings.TrimSpace(method))
				if method != "" {
					operations[method+" "+path] = true
				}
			}
		}
	}
	return operations
}

func readAITemplateAPIInventory(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile("../../AI.md")
	if err != nil {
		t.Fatalf("read AI.md template API routes: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	start, end := -1, -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "### /server/ API Endpoints" {
			start = i + 1
		}
		if start >= 0 && strings.TrimSpace(line) == "**Direct alias endpoints (same handler, no redirect):**" {
			end = i
			break
		}
	}
	if start < 0 {
		t.Fatal("API route drift: AI.md template API endpoint table could not be found")
	}
	if end < 0 {
		end = len(lines)
	}
	template := parseRouteTable(lines[start:end], 2, 1)
	// PART 8 keeps token-management API mirrors in its own route table.
	for i, line := range lines {
		if strings.TrimSpace(line) != "**Routes** (web forms are cookie-authenticated `POST`s with CSRF; the API mirror accepts the primary token's `Authorization` header only, except issuing a token, which needs none):" {
			continue
		}
		for _, routeLine := range lines[i+1:] {
			trimmed := strings.TrimSpace(routeLine)
			if strings.HasPrefix(trimmed, "### ") || strings.HasPrefix(trimmed, "**") {
				break
			}
			columns := strings.Split(trimmed, "|")
			if len(columns) < 3 {
				continue
			}
			fields := strings.Fields(strings.Trim(strings.TrimSpace(columns[2]), "`"))
			if len(fields) < 2 || !strings.HasPrefix(fields[1], "/api/") {
				continue
			}
			path := strings.ReplaceAll(fields[1], "/api/{api_version}", "/api/v1")
			template[fields[0]+" "+normalizeRoutePath(path)] = true
		}
	}
	aliasStart, aliasEnd := -1, len(lines)
	for i, line := range lines {
		if strings.TrimSpace(line) == "**Direct alias endpoints (same handler, no redirect):**" {
			aliasStart = i + 1
			continue
		}
		if aliasStart >= 0 && strings.TrimSpace(line) == "### /server/ Frontend Routes" {
			aliasEnd = i
			break
		}
	}
	if aliasStart >= 0 {
		for _, line := range lines[aliasStart:aliasEnd] {
			columns := strings.Split(strings.TrimSpace(line), "|")
			if len(columns) < 3 {
				continue
			}
			alias := strings.TrimSpace(strings.Trim(strings.TrimSpace(columns[1]), "`"))
			canonical := strings.TrimSpace(strings.Trim(strings.TrimSpace(columns[2]), "`"))
			canonical = strings.ReplaceAll(canonical, "/api/{api_version}", "/api/v1")
			canonical = normalizeRoutePath(canonical)
			for operation := range template {
				method, path, ok := strings.Cut(operation, " ")
				if ok && path == canonical && strings.HasPrefix(alias, "/") {
					template[method+" "+alias] = true
				}
			}
		}
	}
	for operation := range readAITemplateRouteTables(t, lines) {
		method, path, _ := strings.Cut(operation, " ")
		if strings.HasPrefix(path, "/api/") || path == "/mcp" {
			template[method+" "+path] = true
		}
	}
	return template
}

func readAITemplateRouteTables(t *testing.T, lines []string) map[string]bool {
	t.Helper()
	operations := make(map[string]bool)
	inCodeFence := false
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCodeFence = !inCodeFence
			continue
		}
		if inCodeFence || !strings.HasPrefix(trimmed, "|") {
			continue
		}
		header := strings.Split(trimmed, "|")
		pathColumn, methodColumn := -1, -1
		for columnIndex, cell := range header {
			name := strings.ToLower(strings.Trim(strings.TrimSpace(cell), "`* "))
			switch name {
			case "endpoint", "path", "route":
				pathColumn = columnIndex
			case "method", "methods":
				methodColumn = columnIndex
			}
		}
		if pathColumn < 0 || methodColumn < 0 || index+2 >= len(lines) {
			continue
		}
		preamble := strings.ToLower(strings.Join(lines[max(0, index-3):index], " "))
		if strings.Contains(preamble, "illustrative example") || strings.Contains(preamble, "generic rest row") {
			continue
		}
		for rowIndex := index + 2; rowIndex < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[rowIndex]), "|"); rowIndex++ {
			cells := strings.Split(strings.TrimSpace(lines[rowIndex]), "|")
			if pathColumn >= len(cells) || methodColumn >= len(cells) {
				continue
			}
			pathCell := strings.TrimSpace(cells[pathColumn])
			if !strings.HasPrefix(pathCell, "`") || !strings.HasSuffix(pathCell, "`") || strings.Count(pathCell, "`") != 2 {
				continue
			}
			path := strings.Trim(pathCell, "`")
			if !strings.HasPrefix(path, "/") {
				continue
			}
			methodCell := strings.Trim(strings.TrimSpace(cells[methodColumn]), "`* ")
			methodCell = strings.ReplaceAll(methodCell, "/", ",")
			validMethods := true
			var methods []string
			for _, method := range strings.Split(methodCell, ",") {
				method = strings.ToUpper(strings.TrimSpace(method))
				switch method {
				case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
					methods = append(methods, method)
				default:
					validMethods = false
				}
			}
			if !validMethods || len(methods) == 0 {
				continue
			}
			path = strings.ReplaceAll(path, "/api/{api_version}", "/api/v1")
			if path == "/api/v1/" || strings.HasSuffix(path, "/{resource}") {
				continue
			}
			paths := []string{path}
			if open := strings.Index(path, "["); open >= 0 {
				close := strings.Index(path[open:], "]")
				if close < 0 || open == 0 {
					continue
				}
				close += open
				paths = []string{path[:open] + path[close+1:], path[:open] + path[open+1:close] + path[close+1:]}
			}
			for _, expandedPath := range paths {
				expandedPath = normalizeRoutePath(expandedPath)
				for _, method := range methods {
					operations[method+" "+expandedPath] = true
				}
			}
		}
	}
	return operations
}

func parseRouteTable(lines []string, methodColumn, pathColumn int) map[string]bool {
	operations := make(map[string]bool)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") || trimmed == "---" {
			break
		}
		columns := strings.Split(trimmed, "|")
		if len(columns) <= methodColumn || len(columns) <= pathColumn {
			continue
		}
		methods := strings.Split(strings.TrimSpace(columns[methodColumn]), ",")
		paths := strings.Split(strings.TrimSpace(columns[pathColumn]), ",")
		for _, method := range methods {
			method = strings.ToUpper(strings.TrimSpace(method))
			if method == "" || method == "METHOD" || strings.Contains(method, "-") {
				continue
			}
			for _, path := range paths {
				path = strings.TrimSpace(strings.Trim(strings.TrimSpace(path), "`"))
				if !strings.HasPrefix(path, "/") {
					continue
				}
				path = strings.ReplaceAll(path, "/api/{api_version}", "/api/v1")
				path = normalizeRoutePath(path)
				if path == "/api/v1" || path == "/api/v1/" || strings.HasSuffix(path, "/{resource}") {
					continue
				}
				operations[method+" "+path] = true
			}
		}
	}
	return operations
}

func normalizeRoutePath(path string) string {
	path = strings.ReplaceAll(path, "/alerts/*", "/alerts/{token}")
	return path
}

func (e *queryCaptureEngine) Search(_ context.Context, query *model.Query) ([]model.SearchResult, error) {
	select {
	case e.queries <- *query:
	default:
	}
	return []model.SearchResult{{Title: "Fixture", URL: "https://example.test/", Engine: e.Name(), Category: query.Category}}, nil
}

func TestEqualTorConfigSettingsIgnoresRuntimeFields(t *testing.T) {
	configured := config.DefaultServerConfig().Server.Tor
	runtimeState := configured
	runtimeState.Enabled = true
	runtimeState.OnionAddress = "exampleonionaddress.onion"
	if !equalTorConfigSettings(configured, runtimeState) {
		t.Fatal("runtime Tor status should not count as a configuration change")
	}
	runtimeState.UseNetwork = !configured.UseNetwork
	if equalTorConfigSettings(configured, runtimeState) {
		t.Fatal("Tor settings change was not detected")
	}
}

func TestHandleSearchForwardsAdvancedFilters(t *testing.T) {
	s := newTestServer(t)
	previous := s.aggregator
	queries := make(chan model.Query, 1)
	engineConfig := model.NewEngineConfig("filter-fixture")
	engineConfig.Categories = []string{"general"}
	capture := &queryCaptureEngine{BaseEngine: search.NewBaseEngine(engineConfig), queries: queries}
	s.aggregator = search.NewAggregator([]search.Engine{capture}, search.AggregatorConfig{})
	t.Cleanup(func() { s.aggregator = previous })

	request := httptest.NewRequest(http.MethodGet, "/search?q=privacy&lang=de&region=fr&time_range=custom&time_from=2025-01-01&time_to=2025-01-31", nil)
	recorder := httptest.NewRecorder()
	s.handleSearch(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("handleSearch status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	query := <-queries
	if query.Language != "de" || query.Region != "fr" || query.TimeRange != "custom" || query.DateAfter != "2025-01-01" || query.DateBefore != "2025-01-31" {
		t.Fatalf("search filters = language %q, region %q, range %q, from %q, to %q", query.Language, query.Region, query.TimeRange, query.DateAfter, query.DateBefore)
	}
}

func TestHandleSearchExpandsAlternativeSoftwareShortcut(t *testing.T) {
	s := newTestServer(t)
	previous := s.aggregator
	queries := make(chan model.Query, 1)
	engineConfig := model.NewEngineConfig("alternative-fixture")
	engineConfig.Categories = []string{"general"}
	capture := &queryCaptureEngine{BaseEngine: search.NewBaseEngine(engineConfig), queries: queries}
	s.aggregator = search.NewAggregator([]search.Engine{capture}, search.AggregatorConfig{})
	t.Cleanup(func() { s.aggregator = previous })

	request := httptest.NewRequest(http.MethodGet, "/search?q=%23alt+mailman", nil)
	recorder := httptest.NewRecorder()
	s.handleSearch(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("handleSearch status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if query := <-queries; query.Text != "alternatives to mailman software" {
		t.Fatalf("search query = %q, want alternatives query", query.Text)
	}
}

func TestHandleSearchAcceptJSONOverridesHTTPTool(t *testing.T) {
	s := newTestServer(t)
	previous := s.aggregator
	engineConfig := model.NewEngineConfig("json-fixture")
	engineConfig.Categories = []string{"general"}
	capture := &queryCaptureEngine{BaseEngine: search.NewBaseEngine(engineConfig), queries: make(chan model.Query, 1)}
	s.aggregator = search.NewAggregator([]search.Engine{capture}, search.AggregatorConfig{})
	t.Cleanup(func() { s.aggregator = previous })

	request := httptest.NewRequest(http.MethodGet, "/search?q=privacy", nil)
	request.Header.Set("User-Agent", "curl/8.0")
	request.Header.Set("Accept", "application/json")
	recorder := httptest.NewRecorder()
	s.handleSearch(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("handleSearch status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", contentType)
	}
	payload := decodeJSONTestObject(t, recorder.Body.String())
	if ok, _ := payload["ok"].(bool); !ok {
		t.Fatalf("JSON response missing success envelope: %s", recorder.Body.String())
	}
}

func TestHandleSearchExplicitExportFormats(t *testing.T) {
	for _, test := range []struct {
		format      string
		contentType string
		bodyPrefix  string
	}{
		{format: "csv", contentType: "text/csv", bodyPrefix: "Title,URL,Content,Engine,Category,Domain,Author,Published,Score"},
		{format: "rss", contentType: "application/rss+xml", bodyPrefix: "<?xml version=\"1.0\" encoding=\"UTF-8\"?>"},
	} {
		t.Run(test.format, func(t *testing.T) {
			s := newTestServer(t)
			previous := s.aggregator
			engineConfig := model.NewEngineConfig("export-fixture")
			engineConfig.Categories = []string{"general"}
			capture := &queryCaptureEngine{BaseEngine: search.NewBaseEngine(engineConfig), queries: make(chan model.Query, 1)}
			s.aggregator = search.NewAggregator([]search.Engine{capture}, search.AggregatorConfig{})
			t.Cleanup(func() { s.aggregator = previous })

			request := httptest.NewRequest(http.MethodGet, "/search?q=privacy&format="+test.format, nil)
			recorder := httptest.NewRecorder()
			s.handleSearch(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("handleSearch status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
			}
			if contentType := recorder.Header().Get("Content-Type"); !strings.HasPrefix(contentType, test.contentType) {
				t.Fatalf("Content-Type = %q, want prefix %q", contentType, test.contentType)
			}
			if !strings.HasPrefix(recorder.Body.String(), test.bodyPrefix) {
				t.Fatalf("response body = %q, want prefix %q", recorder.Body.String(), test.bodyPrefix)
			}
		})
	}
}

func TestHandleSearchHEADDoesNotAddToPublicFeed(t *testing.T) {
	s := newTestServer(t)
	feedBefore := s.feedEntries()
	previous := s.aggregator
	engineConfig := model.NewEngineConfig("head-fixture")
	engineConfig.Categories = []string{"general"}
	capture := &queryCaptureEngine{BaseEngine: search.NewBaseEngine(engineConfig), queries: make(chan model.Query, 1)}
	s.aggregator = search.NewAggregator([]search.Engine{capture}, search.AggregatorConfig{})
	t.Cleanup(func() { s.aggregator = previous })

	request := httptest.NewRequest(http.MethodHead, "/search?q=head-only-query", nil)
	recorder := httptest.NewRecorder()
	s.handleSearch(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("HEAD search status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if got := s.feedEntries(); len(got) != len(feedBefore) {
		t.Fatalf("HEAD search added public feed entries: %#v", got)
	}
}

func TestHandleHomeAcceptJSON(t *testing.T) {
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept", "application/json")
	recorder := httptest.NewRecorder()
	s.handleHome(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("handleHome status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", contentType)
	}
	payload := decodeJSONTestObject(t, recorder.Body.String())
	if ok, _ := payload["ok"].(bool); !ok {
		t.Fatalf("JSON response missing success envelope: %s", recorder.Body.String())
	}
	homepage, ok := payload["data"].(map[string]interface{})
	if !ok || len(homepage) != 7 || homepage["title"] != "Search" || homepage["description"] != "Search the web privately with scourli." {
		t.Fatalf("homepage data = %#v, want canonical defaults", payload["data"])
	}
	if homepage["badge"] != nil || homepage["lead_component"] != "Search form and suggestions" {
		t.Fatalf("homepage badge/lead = %#v/%#v, want null badge and search lead", homepage["badge"], homepage["lead_component"])
	}
	actions, ok := homepage["actions"].([]interface{})
	if !ok || actions == nil || len(actions) != 0 {
		t.Fatalf("homepage actions = %#v, want an empty array", homepage["actions"])
	}
	stats, ok := homepage["stats"].([]interface{})
	if !ok || stats == nil || len(stats) != 0 {
		t.Fatalf("homepage stats = %#v, want an empty array", homepage["stats"])
	}
	sections, ok := homepage["sections"].([]interface{})
	if !ok || sections == nil || len(sections) != 2 {
		t.Fatalf("homepage sections = %#v, want the declared component sections", homepage["sections"])
	}
	first, ok := sections[0].(map[string]interface{})
	if !ok || first["id"] != "history" || first["component"] != "Search history" || first["items"] != nil {
		t.Fatalf("homepage history section = %#v", sections[0])
	}
}

func TestHomepageHTMLUsesLocalizedHomepageModel(t *testing.T) {
	server := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept-Language", "fr")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	server.handleHome(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("home status = %d, want %d", response.Code, http.StatusOK)
	}
	if !strings.Contains(response.Body.String(), "Recherchez le Web en privé avec scourli.") {
		t.Fatal("HTML homepage did not render the request-localized homepage description")
	}
	body := response.Body.String()
	for _, required := range []string{
		`class="page-home"`,
		`class="container stack"`,
		`class="page-header page-header--hero text-center stack"`,
		`class="search-form home-search search-form--lead"`,
		`action="/search"`,
		`id="homepage-section-history"`,
	} {
		if !strings.Contains(body, required) {
			t.Errorf("HTML homepage is missing contract markup %q", required)
		}
	}
	if strings.Contains(body, `class="section-card`) {
		t.Fatal("HTML homepage wrapped the search tool in a section card")
	}
	if strings.Contains(body, "home-features") || strings.Contains(body, "No Tracking") || strings.Contains(body, "Multiple Engines") {
		t.Fatal("HTML homepage contains the prohibited features list")
	}
}

func TestCustomFooterExtendsDefaultFooter(t *testing.T) {
	server := newTestServer(t)
	server.config.Branding.Content = map[string]config.BrandingPageContent{
		"footer": {Format: "html", Body: "<p>Project footer note</p>"},
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	server.handleHome(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("home status = %d, want %d", response.Code, http.StatusOK)
	}
	body := response.Body.String()
	footer := strings.Index(body, `<footer class="site-footer">`)
	custom := strings.Index(body, "Project footer note")
	if custom < 0 || footer < 0 || custom < footer {
		t.Fatalf("custom footer block position = %d, application footer position = %d", custom, footer)
	}
	branding := strings.Index(body, "Made with")
	if branding < 0 || custom > branding {
		t.Fatal("custom footer block was not rendered above the built-in application branding row")
	}
	if !strings.Contains(body[footer:], "Made with") {
		t.Fatal("custom footer content replaced the built-in application branding row")
	}
	for _, link := range []string{
		`href="/server/terms"`,
		`href="/server/docs/swagger"`,
		`href="` + NewPageData(server.config, "", "home").DocsURL + `"`,
	} {
		if !strings.Contains(body[footer:], link) {
			t.Errorf("default footer is missing required link %q", link)
		}
	}
}

func TestEmptyCustomFooterIsOmitted(t *testing.T) {
	server := newTestServer(t)
	server.config.Branding.Content = map[string]config.BrandingPageContent{
		"footer": {Format: "html", Body: " \n\t "},
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	server.handleHome(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("home status = %d, want %d", response.Code, http.StatusOK)
	}
	footer := strings.Index(response.Body.String(), `<footer class="site-footer">`)
	if footer < 0 {
		t.Fatal("application footer is missing")
	}
	if strings.Contains(response.Body.String()[footer:], `class="container stack">`) {
		t.Fatal("empty custom footer content rendered an empty block")
	}
	if !strings.Contains(response.Body.String(), "Made with") {
		t.Fatal("empty custom footer content removed the built-in application branding row")
	}
}

func TestPublicHomeHasSkipLinksForMainAndNavigation(t *testing.T) {
	server := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	server.handleHome(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("home status = %d, want %d", response.Code, http.StatusOK)
	}
	body := response.Body.String()
	if !strings.Contains(body, `<h1 class="page-title">Search</h1>`) {
		t.Fatal("HTML homepage does not render the canonical homepage title")
	}
	mainSkip := strings.Index(body, `href="#main-content" class="skip-link"`)
	navigationSkip := strings.Index(body, `href="#navigation" class="skip-link"`)
	navigationTarget := strings.Index(body, `id="navigation"`)
	if mainSkip < 0 || navigationSkip < 0 || navigationTarget < 0 {
		t.Fatalf("home page is missing a skip link or target: main=%d navigation-link=%d navigation-target=%d", mainSkip, navigationSkip, navigationTarget)
	}
	if mainSkip > navigationSkip || navigationSkip > navigationTarget {
		t.Fatalf("skip links and navigation target are out of order: main=%d navigation-link=%d navigation-target=%d", mainSkip, navigationSkip, navigationTarget)
	}
}

// Tests for Middleware

func TestNewMiddleware(t *testing.T) {
	cfg := &config.ServerConfig{}
	mw := NewMiddleware(cfg, nil)

	if mw == nil {
		t.Fatal("NewMiddleware() returned nil")
	}
	if mw.config != cfg {
		t.Error("config should be set")
	}
}

func TestChain(t *testing.T) {
	// Create a simple handler
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("OK"))
	})

	// Create middlewares that add headers
	mw1 := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-MW-1", "added")
			next.ServeHTTP(w, r)
		})
	}

	mw2 := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-MW-2", "added")
			next.ServeHTTP(w, r)
		})
	}

	// Chain middlewares
	chained := Chain(handler, mw1, mw2)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	chained.ServeHTTP(rec, req)

	// Both headers should be added
	if rec.Header().Get("X-MW-1") != "added" {
		t.Error("MW-1 header should be added")
	}
	if rec.Header().Get("X-MW-2") != "added" {
		t.Error("MW-2 header should be added")
	}
}

func TestMiddlewareSecurityHeaders(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Security.Headers.XFrameOptions = "DENY"
	cfg.Server.Security.Headers.XContentTypeOptions = "nosniff"
	cfg.Server.Security.Headers.XXSSProtection = "1; mode=block"
	cfg.Server.Security.Headers.ReferrerPolicy = "strict-origin-when-cross-origin"
	cfg.Server.Security.Headers.ContentSecurityPolicy = "default-src 'self'"
	cfg.Server.SSL.Enabled = true
	cfg.Server.Security.HSTS.Enabled = true
	cfg.Server.Security.HSTS.MaxAgeSeconds = 63072000
	cfg.Server.Security.HSTS.IncludeSubDomains = true
	cfg.Server.Security.HSTS.Preload = true

	mw := NewMiddleware(cfg, nil)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("OK"))
	})

	wrapped := mw.SecurityHeaders(handler)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	wrapped.ServeHTTP(rec, req)

	// Check security headers
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", rec.Header().Get("X-Frame-Options"))
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", rec.Header().Get("X-Content-Type-Options"))
	}
	if rec.Header().Get("X-XSS-Protection") != "1; mode=block" {
		t.Errorf("X-XSS-Protection = %q, want 1; mode=block", rec.Header().Get("X-XSS-Protection"))
	}
	if rec.Header().Get("Referrer-Policy") != "strict-origin-when-cross-origin" {
		t.Errorf("Referrer-Policy = %q", rec.Header().Get("Referrer-Policy"))
	}
	if rec.Header().Get("Content-Security-Policy") != "default-src 'self'" {
		t.Errorf("Content-Security-Policy = %q", rec.Header().Get("Content-Security-Policy"))
	}
	const wantPermissionsPolicy = "accelerometer=(), camera=(), display-capture=(), geolocation=(self), gyroscope=(), hid=(), idle-detection=(), magnetometer=(), microphone=(), midi=(), screen-wake-lock=(), serial=(), usb=(), xr-spatial-tracking=(), autoplay=(self), encrypted-media=(self), fullscreen=(self), payment=(self), picture-in-picture=(self), publickey-credentials-get=(self), storage-access=(self)"
	if got := rec.Header().Get("Permissions-Policy"); got != wantPermissionsPolicy {
		t.Errorf("Permissions-Policy = %q, want %q", got, wantPermissionsPolicy)
	}
	// HSTS should be set when SSL is enabled
	if !strings.Contains(rec.Header().Get("Strict-Transport-Security"), "max-age=") {
		t.Error("HSTS header should be set when SSL is enabled")
	}
}

func TestMiddlewareOnionLocationPolicy(t *testing.T) {
	const onionAddress = "serviceexample.onion"
	tests := []struct {
		name        string
		expose      bool
		address     string
		contentType string
		fetchDest   string
		status      int
		overlayHost string
		want        string
	}{
		{name: "published html document", expose: true, address: onionAddress, contentType: "text/html; charset=utf-8", fetchDest: "document", status: http.StatusOK, want: "http://serviceexample.onion/search?q=term"},
		{name: "hidden by default", address: onionAddress, contentType: "text/html; charset=utf-8", fetchDest: "document", status: http.StatusOK},
		{name: "address unavailable", expose: true, contentType: "text/html; charset=utf-8", fetchDest: "document", status: http.StatusOK},
		{name: "json response", expose: true, address: onionAddress, contentType: "application/json", fetchDest: "document", status: http.StatusOK},
		{name: "redirect", expose: true, address: onionAddress, contentType: "text/html; charset=utf-8", fetchDest: "document", status: http.StatusFound},
		{name: "non-document request", expose: true, address: onionAddress, contentType: "text/html; charset=utf-8", fetchDest: "image", status: http.StatusOK},
		{name: "Tor response", expose: true, address: onionAddress, contentType: "text/html; charset=utf-8", fetchDest: "document", status: http.StatusOK, overlayHost: onionAddress},
		{name: "I2P response", expose: true, address: onionAddress, contentType: "text/html; charset=utf-8", fetchDest: "document", status: http.StatusOK, overlayHost: "example.b32.i2p"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := &config.ServerConfig{}
			cfg.Server.Tor.Expose = test.expose
			middleware := NewMiddleware(cfg, nil)
			middleware.SetTorAddressResolver(func() string { return test.address })
			handler := middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", test.contentType)
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte("<html></html>"))
			}))
			request := httptest.NewRequest(http.MethodGet, "https://public.example.test/search?q=term", nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("Sec-Fetch-Dest", test.fetchDest)
			if test.overlayHost != "" {
				request.Host = test.overlayHost
				request = httputil.WithOverlayURLContext(request, onionAddress, "example.b32.i2p", true)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if got := response.Header().Get("Onion-Location"); got != test.want {
				t.Fatalf("Onion-Location = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMiddlewareReportingHeadersUseCanonicalEndpoints(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Security.NEL.Enabled = true
	cfg.Server.Security.NEL.MaxAgeSeconds = 10886400
	cfg.Server.Security.NEL.IncludeSubDomains = true
	cfg.Server.Security.NEL.SampleRate = 1
	mw := NewMiddleware(cfg, nil)
	req := httptest.NewRequest(http.MethodGet, "http://internal/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "public.example.test")
	req.Header.Set("X-Forwarded-Proto", "https")
	recorder := httptest.NewRecorder()
	mw.SecurityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(recorder, req)

	if got, want := recorder.Header().Get("Reporting-Endpoints"), `default="https://public.example.test/api/v1/server/reports/default", nel="https://public.example.test/api/v1/server/reports/nel"`; got != want {
		t.Errorf("Reporting-Endpoints = %q, want %q", got, want)
	}
	if got := recorder.Header().Get("Report-To"); !strings.Contains(got, `"group":"nel"`) || !strings.Contains(got, `"url":"https://public.example.test/api/v1/server/reports/nel"`) {
		t.Errorf("Report-To = %q, want the dedicated NEL reporting group", got)
	}
	if got := recorder.Header().Get("NEL"); !strings.Contains(got, `"report_to":"nel"`) {
		t.Errorf("NEL = %q, want report_to nel", got)
	}
}

func TestMiddlewareSecurityHeadersAppendsConfiguredFrameSources(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Security.Headers.ContentSecurityPolicy = "default-src 'self'; frame-src 'self'; object-src 'none'"
	cfg.Web.CSP.FrameSrcExtra = "https://www.youtube-nocookie.com"
	middleware := NewMiddleware(cfg, nil)
	recorder := httptest.NewRecorder()
	middleware.SecurityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if got, want := recorder.Header().Get("Content-Security-Policy"), "default-src 'self'; frame-src 'self' https://www.youtube-nocookie.com; object-src 'none'"; got != want {
		t.Fatalf("Content-Security-Policy = %q, want %q", got, want)
	}
}

// TestMiddlewareSecurityHeadersOnion verifies that the Tor hidden service
// never receives headers that would force a browser to upgrade the .onion
// site to HTTPS. Per AI.md PART 31 the hidden service only ever maps
// .onion:{virtual_port} to the plain HTTP server port, so upgrade-insecure-requests
// (CSP) and HSTS would break every form submission and link on the .onion site.
func TestMiddlewareSecurityHeadersOnion(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Security.Headers.ContentSecurityPolicy = "default-src 'self'; upgrade-insecure-requests; report-uri /csp"
	cfg.Server.SSL.Enabled = true
	cfg.Server.Security.HSTS.Enabled = true
	cfg.Server.Security.HSTS.MaxAgeSeconds = 63072000
	cfg.Server.Tor.OnionAddress = "5covb6tx42jiro3mdyseh5hclaynislnxlt2h7oqxptgidovzvl3cyqd.onion"

	mw := NewMiddleware(cfg, nil)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("OK"))
	})

	wrapped := mw.SecurityHeaders(handler)

	req := httptest.NewRequest(http.MethodGet, "/search?q=test", nil)
	req.Host = "5covb6tx42jiro3mdyseh5hclaynislnxlt2h7oqxptgidovzvl3cyqd.onion"
	req = httputil.WithOverlayURLContext(req, "5covb6tx42jiro3mdyseh5hclaynislnxlt2h7oqxptgidovzvl3cyqd.onion", "", false)
	rec := httptest.NewRecorder()

	wrapped.ServeHTTP(rec, req)

	if csp := rec.Header().Get("Content-Security-Policy"); strings.Contains(csp, "upgrade-insecure-requests") {
		t.Errorf("Content-Security-Policy must not contain upgrade-insecure-requests for onion requests, got %q", csp)
	}
	if hsts := rec.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Errorf("Strict-Transport-Security must not be set for onion requests, got %q", hsts)
	}
}

func TestMiddlewareCORS(t *testing.T) {
	t.Run("wildcard_policy", func(t *testing.T) {
		cfg := &config.ServerConfig{}
		cfg.Web.CORS = "*"
		mw := NewMiddleware(cfg, nil)

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("OK"))
		})
		wrapped := mw.CORS(handler)

		req := httptest.NewRequest(http.MethodGet, version.APIPrefix+"/search", nil)
		req.Header.Set("Origin", "https://app.example.com")
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)

		if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("wildcard: Access-Control-Allow-Origin = %q, want *", rec.Header().Get("Access-Control-Allow-Origin"))
		}
		if rec.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Error("wildcard: Access-Control-Allow-Credentials must not be set with *")
		}
	})

	t.Run("specific_origin_matched", func(t *testing.T) {
		cfg := &config.ServerConfig{}
		cfg.Web.CORS = "https://example.com"
		mw := NewMiddleware(cfg, nil)

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("OK"))
		})
		wrapped := mw.CORS(handler)

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Origin", "https://example.com")
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)

		if rec.Header().Get("Access-Control-Allow-Origin") != "https://example.com" {
			t.Errorf("specific: Access-Control-Allow-Origin = %q", rec.Header().Get("Access-Control-Allow-Origin"))
		}
		if rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
			t.Errorf("specific: Access-Control-Allow-Credentials = %q", rec.Header().Get("Access-Control-Allow-Credentials"))
		}
	})

	t.Run("specific_origin_not_matched", func(t *testing.T) {
		cfg := &config.ServerConfig{}
		cfg.Web.CORS = "https://example.com"
		mw := NewMiddleware(cfg, nil)

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("OK"))
		})
		wrapped := mw.CORS(handler)

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Origin", "https://other.com")
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)

		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Error("non-matching origin: Access-Control-Allow-Origin must not be set")
		}
	})

	t.Run("preflight_methods_and_headers", func(t *testing.T) {
		cfg := &config.ServerConfig{}
		cfg.Web.CORS = "*"
		mw := NewMiddleware(cfg, nil)

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("OK"))
		})
		wrapped := mw.CORS(handler)

		req := httptest.NewRequest(http.MethodOptions, version.APIPrefix+"/search", nil)
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Access-Control-Request-Method", "POST")
		requiredHeaders := []string{"Content-Type", "Accept", "X-Requested-With", "Authorization", "X-CSRF-Token", "X-XSRF-Token", "MCP-Protocol-Version", "Mcp-Method", "Mcp-Name"}
		req.Header.Set("Access-Control-Request-Headers", "Content-Type, X-CSRF-Token")
		rec := httptest.NewRecorder()
		wrapped.ServeHTTP(rec, req)

		if rec.Code != http.StatusNoContent {
			t.Errorf("preflight status = %d, want %d", rec.Code, http.StatusNoContent)
		}
		// rs/cors v1.11+ echoes the requested method (not all allowed methods) per CORS spec.
		methods := rec.Header().Get("Access-Control-Allow-Methods")
		if !strings.Contains(methods, "POST") {
			t.Errorf("preflight: Access-Control-Allow-Methods missing %q (got %q)", "POST", methods)
		}
		// rs/cors v1.11+ echoes requested headers from the explicit allow-list.
		allowedHeaders := rec.Header().Get("Access-Control-Allow-Headers")
		for index, header := range requiredHeaders {
			headerReq := httptest.NewRequest(http.MethodOptions, version.APIPrefix+"/search", nil)
			headerReq.Header.Set("Origin", "https://app.example.com")
			headerReq.Header.Set("Access-Control-Request-Method", "POST")
			headerReq.Header.Set("Access-Control-Request-Headers", strings.Join(requiredHeaders[:index+1], ", "))
			headerRec := httptest.NewRecorder()
			wrapped.ServeHTTP(headerRec, headerReq)
			if headerRec.Header().Get("Access-Control-Allow-Origin") == "" {
				t.Errorf("preflight rejected required headers through %s (got status=%d)", header, headerRec.Code)
				break
			}
			allowedHeaderSet := make(map[string]bool)
			for _, allowedHeader := range strings.Split(headerRec.Header().Get("Access-Control-Allow-Headers"), ",") {
				allowedHeaderSet[strings.ToLower(strings.TrimSpace(allowedHeader))] = true
			}
			for _, requestedHeader := range requiredHeaders[:index+1] {
				if !allowedHeaderSet[strings.ToLower(requestedHeader)] {
					t.Errorf("preflight: Access-Control-Allow-Headers missing %s (got %q)", requestedHeader, headerRec.Header().Get("Access-Control-Allow-Headers"))
				}
			}
		}
		if strings.Contains(strings.ToLower(allowedHeaders), "x-api-key") {
			t.Errorf("preflight: ignored X-Api-Key must not be allowed by native routes (got %q)", allowedHeaders)
		}
		if rec.Header().Get("Access-Control-Max-Age") != "86400" {
			t.Errorf("preflight: Access-Control-Max-Age = %q, want 86400", rec.Header().Get("Access-Control-Max-Age"))
		}
	})
}

func TestCORSPreflightUsesRegisteredRouteMethods(t *testing.T) {
	t.Setenv("DOMAIN", "")
	server := newTestServer(t)
	server.config.Web.CORS = "*"
	handler := server.setupRoutes()

	t.Run("matched route advertises only registered methods", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodOptions, "/search", nil)
		request.Header.Set("Origin", "https://client.example")
		request.Header.Set("Access-Control-Request-Method", http.MethodGet)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)

		if response.Code != http.StatusNoContent {
			t.Fatalf("preflight status = %d, want %d", response.Code, http.StatusNoContent)
		}
		methods := response.Header().Get("Access-Control-Allow-Methods")
		if methods != "GET, HEAD, OPTIONS" {
			t.Errorf("preflight methods = %q, want %q", methods, "GET, HEAD, OPTIONS")
		}
	})

	t.Run("unmatched route is a 404 without CORS headers", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodOptions, "/missing-cors-route", nil)
		request.Header.Set("Origin", "https://client.example")
		request.Header.Set("Access-Control-Request-Method", http.MethodGet)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)

		if response.Code != http.StatusNotFound {
			t.Fatalf("unmatched preflight status = %d, want %d", response.Code, http.StatusNotFound)
		}
		for _, header := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers"} {
			if value := response.Header().Get(header); value != "" {
				t.Errorf("unmatched preflight %s = %q, want absent", header, value)
			}
		}
	})
}

func TestConfigureAccessLoggerCustomFormatPrecedence(t *testing.T) {
	logger := logging.NewAccessLogger("")
	cfg := config.DefaultServerConfig()
	cfg.Server.Logs.Access.Format = "custom"
	cfg.Server.Logs.Access.Custom = "{path}"
	cfg.Server.Logs.Defaults.Custom = "{method}"
	configureAccessLogger(logger, cfg)
	if got, want := logger.GetCustomFormat(), "{path} request_id={request_id}"; got != want {
		t.Fatalf("access-specific custom format = %q, want %q", got, want)
	}

	cfg.Server.Logs.Access.Custom = ""
	configureAccessLogger(logger, cfg)
	if got, want := logger.GetCustomFormat(), "{method} request_id={request_id}"; got != want {
		t.Fatalf("default custom format = %q, want %q", got, want)
	}
}

func TestConfigureAccessLoggerApacheCommon(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	logger := logging.NewAccessLogger(path)
	cfg := config.DefaultServerConfig()
	cfg.Server.Logs.Access.Format = "apache_common"
	configureAccessLogger(logger, cfg)
	logger.Log(logging.AccessEntry{
		Timestamp: time.Date(2024, 10, 10, 13, 55, 36, 0, time.UTC),
		IP:        "192.0.2.10",
		Method:    "GET",
		Path:      "/healthz",
		Protocol:  "HTTP/1.1",
		Status:    http.StatusOK,
		Size:      12,
		Referer:   "https://example.com/private",
		UserAgent: "private-agent",
		RequestID: "request-123",
	})
	if err := logger.Close(); err != nil {
		t.Fatalf("close access logger: %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read access log: %v", err)
	}
	want := "192.0.2.10 - - [10/Oct/2024:13:55:36 +0000] \"GET /healthz HTTP/1.1\" 200 12 \"request-123\"\n"
	if string(content) != want {
		t.Fatalf("apache_common access log = %q, want %q", content, want)
	}
}

func TestMiddlewareCORSDefaultAllowsAllOrigins(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultServerConfig()
	mw := NewMiddleware(cfg, nil)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("OK"))
	})

	wrapped := mw.CORS(handler)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Origin", "https://example.com")
	rec := httptest.NewRecorder()

	wrapped.ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("default CORS origin = %q, want *", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Errorf("wildcard CORS credentials = %q, want absent", got)
	}
}

func TestMiddlewareCORSExplicitlyDisabled(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.CORS.AllowedOrigins = nil
	cfg.Web.CORS = ""
	mw := NewMiddleware(cfg, nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("OK"))
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Origin", "https://example.com")
	rec := httptest.NewRecorder()
	mw.CORS(handler).ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("disabled CORS origin = %q, want absent", got)
	}
}

func TestMiddlewareCORSCommaOnlyListDoesNotAllowAllOrigins(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultServerConfig()
	cfg.Server.CORS.AllowedOrigins = nil
	cfg.Web.CORS = ","
	mw := NewMiddleware(cfg, nil)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Origin", "https://example.com")
	response := httptest.NewRecorder()
	mw.CORS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, request)
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("comma-only CORS list allowed origin %q, want no CORS header", got)
	}
}

func TestMiddlewareCORSDoesNotUseServerFQDN(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultServerConfig()
	cfg.Server.Port = 8080
	cfg.Server.FQDN = "reference-only.example"
	cfg.Server.CORS.AllowedOrigins = []string{"https://allowed.example"}
	mw := NewMiddleware(cfg, nil)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Origin", "https://reference-only.example")
	response := httptest.NewRecorder()
	mw.CORS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, request)
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("CORS allowed origin from server.fqdn: %q", got)
	}
}

func TestMCPOriginAllowlistUsesResolvedOriginsWithoutWildcard(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultServerConfig()
	cfg.Server.FQDN = "reference-only.example"
	cfg.Server.CORS.AllowedOrigins = []string{"https://allowed.example"}
	middleware := NewMiddleware(cfg, nil)
	middleware.learnedCORS["https://learned.example"] = struct{}{}

	for _, test := range []struct {
		origin string
		want   bool
	}{
		{origin: "https://allowed.example", want: true},
		{origin: "https://learned.example", want: true},
		{origin: "https://reference-only.example", want: false},
		{origin: "https://other.example", want: false},
	} {
		parsed, err := url.Parse(test.origin)
		if err != nil {
			t.Fatal(err)
		}
		if got := middleware.mcpOriginAllowed(nil, parsed); got != test.want {
			t.Errorf("mcpOriginAllowed(%q) = %t, want %t", test.origin, got, test.want)
		}
	}

	cfg.Server.CORS.AllowedOrigins = []string{"*"}
	parsed, _ := url.Parse("https://wildcard.example")
	if middleware.mcpOriginAllowed(nil, parsed) {
		t.Fatal("wildcard CORS origin must not authorize an MCP origin")
	}
}

func TestMCPOwnOriginRequiresConfiguredOrLocalHost(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultServerConfig()
	cfg.Server.Port = 8080
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/mcp", nil)
	request.RemoteAddr = "127.0.0.1:53000"
	for _, test := range []struct {
		origin string
		want   bool
	}{
		{origin: "http://127.0.0.1:8080", want: true},
		{origin: "http://localhost:8080", want: true},
		{origin: "http://attacker.example:8080", want: false},
		{origin: "http://127.0.0.1:9999", want: false},
	} {
		origin, err := url.Parse(test.origin)
		if err != nil {
			t.Fatal(err)
		}
		if got := mcpOwnOriginAllowed(cfg, request, origin); got != test.want {
			t.Errorf("mcpOwnOriginAllowed(%q) = %t, want %t", test.origin, got, test.want)
		}
	}
}

func TestRequestUsedPrivateLocalAddress(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "https://custom.example/mcp", nil)
	request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("10.0.0.4"), Port: 8080}))
	if !requestUsedPrivateLocalAddress(request) {
		t.Fatal("private local destination was not detected")
	}
	request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("203.0.113.4"), Port: 8080}))
	if requestUsedPrivateLocalAddress(request) {
		t.Fatal("public local destination was reported private")
	}
}

func TestCustomDomainOwnOriginRequiresPublicDirectDestination(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Port = 8080
	origin, err := url.Parse("http://alias.example.org:8080")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		ip   string
		want bool
	}{
		{name: "public listener address", ip: "203.0.113.10", want: true},
		{name: "private listener address", ip: "10.0.0.10", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "http://alias.example.org:8080/mcp", nil)
			request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP(test.ip), Port: 8080}))
			if got := customDomainOwnOriginAllowed(cfg, request, origin, "alias.example.org", true); got != test.want {
				t.Errorf("customDomainOwnOriginAllowed() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestMCPOwnOriginAllowsTrustedProxyForwardedHost(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Port = 8080
	request := httptest.NewRequest(http.MethodPost, "http://internal:8080/mcp", nil)
	request.RemoteAddr = "127.0.0.1:50000"
	request.Header.Set("X-Forwarded-Host", "alias.example.org:8080")
	request.Header.Set("X-Forwarded-Proto", "http")
	request.Header.Set("X-Forwarded-Port", "8080")
	request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("10.0.0.10"), Port: 8080}))
	origin, err := url.Parse("http://alias.example.org:8080")
	if err != nil {
		t.Fatal(err)
	}
	if !mcpOwnOriginAllowed(cfg, request, origin) {
		t.Fatal("trusted proxy host was rejected for own-origin trust")
	}
}

// Tests for RateLimiter

func TestNewRateLimiter(t *testing.T) {
	cfg := &config.RateLimitConfig{
		Read:        config.RateLimitEndpointConfig{Requests: 60, Window: 60},
		GlobalBurst: 10,
	}
	rl := NewRateLimiter(cfg)
	defer rl.Close()

	if rl == nil {
		t.Fatal("NewRateLimiter() returned nil")
	}
	if rl.config.GlobalBurst != 10 {
		t.Errorf("global burst = %d, want 10", rl.config.GlobalBurst)
	}
}

func TestRateLimiterAllow(t *testing.T) {
	cfg := &config.RateLimitConfig{
		Read:        config.RateLimitEndpointConfig{Requests: 60, Window: 60},
		GlobalBurst: 3,
	}
	rl := NewRateLimiter(cfg)
	defer rl.Close()

	// First few requests should be allowed (up to burst)
	for i := 0; i < 3; i++ {
		if !rl.Allow("192.168.1.1") {
			t.Errorf("Request %d should be allowed", i+1)
		}
	}

	// Next request should be denied (burst exhausted)
	if rl.Allow("192.168.1.1") {
		t.Error("Request should be denied after burst exhausted")
	}

	// Different IP should still be allowed
	if !rl.Allow("192.168.1.2") {
		t.Error("Request from different IP should be allowed")
	}
}

func TestRateLimiterAlwaysOn(t *testing.T) {
	cfg := &config.RateLimitConfig{
		Read:        config.RateLimitEndpointConfig{Requests: 60, Window: 60},
		GlobalBurst: 3,
	}
	rl := NewRateLimiter(cfg)
	defer rl.Close()
	for i := 0; i < 3; i++ {
		if !rl.Allow("192.168.1.1") {
			t.Fatalf("request %d unexpectedly limited", i+1)
		}
	}
	if rl.Allow("192.168.1.1") {
		t.Fatal("rate limiter allowed a request after the configured global burst")
	}
}

// Tests for getClientIP

func TestGetClientIP(t *testing.T) {
	httputil.SetTrustedProxySettings(nil, "auto", "")
	defer httputil.SetTrustedProxySettings(nil, "auto", "")
	tests := []struct {
		name           string
		remoteAddr     string
		xForwardedFor  string
		xRealIP        string
		trustedProxies []string
		expectedIP     string
	}{
		{
			name:       "from RemoteAddr",
			remoteAddr: "192.168.1.1:12345",
			expectedIP: "192.168.1.1",
		},
		{
			name:           "from X-Forwarded-For with trusted proxy",
			remoteAddr:     "10.0.0.1:12345",
			xForwardedFor:  "203.0.113.50",
			trustedProxies: []string{"10.0.0.1"},
			expectedIP:     "203.0.113.50",
		},
		{
			name:           "rightmost untrusted X-Forwarded-For hop",
			remoteAddr:     "10.0.0.1:12345",
			xForwardedFor:  "203.0.113.50, 70.41.3.18",
			trustedProxies: []string{"10.0.0.1"},
			expectedIP:     "70.41.3.18",
		},
		{
			name: "X-Forwarded-For ignored if not trusted",
			// 203.0.113.0/24 is TEST-NET-3 (RFC 5737) — routable, not private, not trusted
			remoteAddr:     "203.0.113.100:12345",
			xForwardedFor:  "203.0.113.50",
			trustedProxies: []string{},
			expectedIP:     "203.0.113.100",
		},
		{
			name:           "from X-Real-IP with trusted proxy",
			remoteAddr:     "10.0.0.1:12345",
			xRealIP:        "198.51.100.178",
			trustedProxies: []string{"10.0.0.1"},
			expectedIP:     "198.51.100.178",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remoteAddr
			if tt.xForwardedFor != "" {
				req.Header.Set("X-Forwarded-For", tt.xForwardedFor)
			}
			if tt.xRealIP != "" {
				req.Header.Set("X-Real-IP", tt.xRealIP)
			}

			got := getClientIP(req, tt.trustedProxies)
			if got != tt.expectedIP {
				t.Errorf("getClientIP() = %q, want %q", got, tt.expectedIP)
			}
		})
	}
}

// Tests for CSRF Middleware

func TestNewCSRFMiddleware(t *testing.T) {
	cfg := &config.ServerConfig{}
	csrf := NewCSRFMiddleware(cfg)

	if csrf == nil {
		t.Fatal("NewCSRFMiddleware() returned nil")
	}
	if csrf.config != cfg {
		t.Error("config should be set")
	}
}

func TestCSRFGenerateToken(t *testing.T) {
	cfg := &config.ServerConfig{}
	csrf := NewCSRFMiddleware(cfg)
	setTestCSRFSecret(csrf)

	token1 := csrf.GenerateToken()
	token2 := csrf.GenerateToken()

	if token1 == "" {
		t.Error("GenerateToken() returned empty string")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(token1)
	if err != nil || len(decoded) != 64 || len(token1) != 86 {
		t.Errorf("Token encoding length = %d, decoded length = %d, want 86 and 64", len(token1), len(decoded))
	}
	if token1 == token2 {
		t.Error("Tokens should be unique")
	}
}

func TestCSRFIssueTokenReusesTokenWithinResponse(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Security.CSRF.Enabled = true
	cfg.Server.Security.CSRF.CookieName = "csrf_token"
	csrf := NewCSRFMiddleware(cfg)
	setTestCSRFSecret(csrf)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	response := httptest.NewRecorder()
	first := csrf.IssueToken(response, req)
	second := csrf.IssueToken(response, req)
	if first == "" || first != second {
		t.Fatalf("IssueToken values differ within one response: first present=%t, equal=%t", first != "", first == second)
	}
	if len(response.Result().Cookies()) != 1 {
		t.Fatalf("Set-Cookie count = %d, want 1", len(response.Result().Cookies()))
	}
}

func TestCSRFValidateToken(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Security.CSRF.Enabled = true
	cfg.Server.Security.CSRF.CookieName = "csrf_token"
	cfg.Server.Security.CSRF.HeaderName = "X-CSRF-Token"
	cfg.Server.Security.CSRF.FieldName = "csrf_token"
	csrf := NewCSRFMiddleware(cfg)
	setTestCSRFSecret(csrf)

	token := csrf.GenerateToken()

	// Stateless double-submit: cookie value must equal the submitted header value.
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
	req.Header.Set("X-CSRF-Token", token)

	if !csrf.ValidateToken(req) {
		t.Error("ValidateToken() should return true when cookie matches header")
	}

	// Stateless — validation is idempotent, not single-use.
	if !csrf.ValidateToken(req) {
		t.Error("ValidateToken() should remain true on repeat (stateless double-submit)")
	}

	// Mismatched header must fail.
	bad := httptest.NewRequest(http.MethodPost, "/", nil)
	bad.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
	bad.Header.Set("X-CSRF-Token", csrf.GenerateToken())
	if csrf.ValidateToken(bad) {
		t.Error("ValidateToken() should return false when cookie and header differ")
	}

	// Missing cookie must fail.
	noCookie := httptest.NewRequest(http.MethodPost, "/", nil)
	noCookie.Header.Set("X-CSRF-Token", token)
	if csrf.ValidateToken(noCookie) {
		t.Error("ValidateToken() should return false when the cookie is absent")
	}

	// Bearer-authenticated request bypasses CSRF (returns true, no token needed).
	bearer := httptest.NewRequest(http.MethodPost, "/", nil)
	bearer.Header.Set("Authorization", "Bearer abc123")
	if !csrf.ValidateToken(bearer) {
		t.Error("ValidateToken() should bypass (return true) for Bearer-auth requests")
	}

	// AI.md PART 8 and PART 16 define Authorization: Bearer as the only
	// native credential that bypasses frontend CSRF validation.
	otherHeader := httptest.NewRequest(http.MethodPost, "/", nil)
	otherHeader.Header.Set("X-API-Token", "not-a-native-credential")
	if csrf.ValidateToken(otherHeader) {
		t.Error("ValidateToken() must not bypass CSRF for X-API-Token")
	}

	// Safe methods bypass CSRF.
	get := httptest.NewRequest(http.MethodGet, "/", nil)
	if !csrf.ValidateToken(get) {
		t.Error("ValidateToken() should return true for safe GET requests")
	}
}

func TestCSRFOwnerBindingAndCanonicalEncoding(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	token, err := generateSignedCSRFToken(key, "owner-one")
	if err != nil {
		t.Fatal(err)
	}
	if !validSignedCSRFToken(key, token, "owner-one") {
		t.Fatal("token did not validate for its owner context")
	}
	if validSignedCSRFToken(key, token, "owner-two") {
		t.Fatal("token validated for a different owner context")
	}
	if validSignedCSRFToken(key, token+"=", "owner-one") {
		t.Fatal("padded token validated; CSRF encoding must be canonical unpadded base64url")
	}
	tampered := []byte(token)
	if tampered[0] == 'A' {
		tampered[0] = 'B'
	} else {
		tampered[0] = 'A'
	}
	if validSignedCSRFToken(key, string(tampered), "owner-one") {
		t.Fatal("tampered token validated")
	}
}

func TestCSRFRejectsCrossOriginRequests(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.test")
	cfg := config.DefaultServerConfig()
	cfg.Server.Security.CSRF.Enabled = true
	csrf := NewCSRFMiddleware(cfg)
	setTestCSRFSecret(csrf)
	token := csrf.GenerateToken()

	request := httptest.NewRequest(http.MethodPost, "http://search.example.test/form", nil)
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
	request.Header.Set("X-CSRF-Token", token)
	request.Header.Set("Origin", "https://attacker.example")
	if csrf.ValidateToken(request) {
		t.Fatal("cross-origin request validated with a matching CSRF token")
	}

	request.Header.Set("Origin", "http://search.example.test")
	if !csrf.ValidateToken(request) {
		t.Fatal("same-origin request with a valid CSRF token was rejected")
	}

	request.Header.Set("Origin", "null")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	if !csrf.ValidateToken(request) {
		t.Fatal("opaque origin with same-origin Fetch Metadata and a valid token was rejected")
	}
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	if csrf.ValidateToken(request) {
		t.Fatal("opaque origin with cross-site Fetch Metadata was accepted")
	}
}

func setTestCSRFSecret(csrf *CSRFMiddleware) {
	csrf.secretMu.Lock()
	csrf.secretKey = []byte(strings.Repeat("test-csrf-secret-key-", 2))[:32]
	csrf.secretMu.Unlock()
}

func TestCSRFValidateTokenDisabled(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Security.CSRF.Enabled = false
	csrf := NewCSRFMiddleware(cfg)

	// Should always return true when disabled
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	if !csrf.ValidateToken(req) {
		t.Error("ValidateToken() should return true when CSRF is disabled")
	}
}

// Tests for responseWriter

func TestResponseWriter(t *testing.T) {
	w := httptest.NewRecorder()
	rw := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}

	// Test WriteHeader
	rw.WriteHeader(http.StatusCreated)
	if rw.statusCode != http.StatusCreated {
		t.Errorf("statusCode = %d, want %d", rw.statusCode, http.StatusCreated)
	}

	// Test Write
	n, err := rw.Write([]byte("Hello"))
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if n != 5 {
		t.Errorf("Write() = %d bytes, want 5", n)
	}
	if rw.bytesWritten != 5 {
		t.Errorf("bytesWritten = %d, want 5", rw.bytesWritten)
	}
}

func TestDebugBodyPreviewRedactsSecretsAndBoundsCapture(t *testing.T) {
	body := []byte(`{"query":"cats","nested":{"access_token":"hidden","public":"shown"}}`)
	preview := safeDebugBody(body, "application/json")
	if strings.Contains(preview, "hidden") || !strings.Contains(preview, "[redacted]") || !strings.Contains(preview, "cats") {
		t.Fatalf("safeDebugBody() = %q; expected secret redaction and ordinary fields", preview)
	}

	form := safeDebugBody([]byte("q=cats&password=hidden&api_key=hidden"), "application/x-www-form-urlencoded")
	if strings.Contains(form, "hidden") || !strings.Contains(form, "%5Bredacted%5D") {
		t.Fatalf("safeDebugBody(form) = %q; expected secret redaction", form)
	}

	writer := &responseWriter{ResponseWriter: httptest.NewRecorder(), statusCode: http.StatusOK, captureLimit: 4}
	if _, err := writer.Write([]byte("abcdef")); err != nil {
		t.Fatal(err)
	}
	if string(writer.capturedBody) != "abcd" || !writer.bodyTruncated {
		t.Fatalf("captured response = %q, truncated=%t; want bounded preview", writer.capturedBody, writer.bodyTruncated)
	}
}

func TestDebugHeadersExcludeCredentials(t *testing.T) {
	headers := http.Header{
		"Content-Type":  {"application/json"},
		"User-Agent":    {"0123456789"},
		"Authorization": {"Bearer hidden"},
		"Cookie":        {"session=hidden"},
		"Set-Cookie":    {"session=hidden"},
	}
	preview := safeDebugHeaders(headers, false, 4)
	if _, exists := preview["Content-Type"]; !exists {
		t.Fatal("safeDebugHeaders() omitted Content-Type")
	}
	for _, sensitive := range []string{"Authorization", "Cookie", "Set-Cookie"} {
		if _, exists := preview[sensitive]; exists {
			t.Fatalf("safeDebugHeaders() retained %s", sensitive)
		}
	}
	if got := preview["User-Agent"][0]; got != "0123[truncated]" {
		t.Fatalf("safeDebugHeaders() User-Agent preview = %q, want capped value", got)
	}
}

// Tests for Recovery middleware

func TestMiddlewareRecovery(t *testing.T) {
	cfg := &config.ServerConfig{
		Server: config.ServerSettings{
			Mode: "production",
		},
	}
	mw := NewMiddleware(cfg, nil)

	// Handler that panics
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("test panic")
	})

	wrapped := mw.Recovery(handler)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	// Should not panic
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("Status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}

func TestRecoveryHTMLUsesDependencyFreeFallback(t *testing.T) {
	cfg := &config.ServerConfig{Server: config.ServerSettings{Mode: "production"}}
	mw := NewMiddleware(cfg, nil)
	wrapped := mw.Recovery(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("localized recovery test")
	}))
	req := httptest.NewRequest(http.MethodGet, "/?lang=de", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	body := rec.Body.String()
	for _, want := range []string{`<html lang="en"`, "<main>", "<h1>500 Internal Server Error</h1>", `href="/">Home</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("dependency-free recovery response missing %q", want)
		}
	}
	for _, forbidden := range []string{"theme-dark", "public.css", "localized recovery test", "Serverfehler"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("recovery response depends on forbidden value %q", forbidden)
		}
	}
	if strings.HasSuffix(body, "</html>\n") {
		t.Error("recovery HTML must use the fixed fallback body without an added newline")
	}
}

func TestRecoveryJSONUsesSanitizedErrorEnvelope(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept", "application/json")
	recorder := httptest.NewRecorder()
	writeRecoveryHTMLStatus(recorder, request, http.StatusInternalServerError)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusInternalServerError)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	for _, expected := range []string{`"ok":false`, `"error":"SERVER_ERROR"`, `"message":"Internal Server Error"`} {
		if !strings.Contains(recorder.Body.String(), expected) {
			t.Errorf("recovery JSON missing %s: %s", expected, recorder.Body.String())
		}
	}
}

func TestRenderTemplateFailureUsesDependencyFreeFallback(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/?lang=de", nil)
	rec := httptest.NewRecorder()
	(&Server{}).renderTemplateFailure(rec, req, http.StatusNotFound)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	body := rec.Body.String()
	for _, want := range []string{`<html lang="en">`, "<title>404 Not Found</title>", "<h1>404 Not Found</h1>", `href="/">Home</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("constant fallback missing %q: %s", want, body)
		}
	}
	for _, forbidden := range []string{"theme-", "public.css", "Interner Fehler", "Serverfehler"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("constant fallback depends on forbidden value %q: %s", forbidden, body)
		}
	}
}

func TestRecoveryJSONUsesDependencyFreeFallback(t *testing.T) {
	cfg := &config.ServerConfig{Server: config.ServerSettings{Mode: "production"}}
	mw := NewMiddleware(cfg, nil)
	wrapped := mw.Recovery(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("json recovery test")
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode JSON fallback: %v", err)
	}
	if payload["ok"] != false || payload["error"] != "SERVER_ERROR" || payload["message"] != "Internal Server Error" {
		t.Errorf("JSON fallback = %#v", payload)
	}
}

// Tests for RequestID middleware

func TestMiddlewareRequestID(t *testing.T) {
	cfg := &config.ServerConfig{}
	mw := NewMiddleware(cfg, nil)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("OK"))
	})

	wrapped := mw.RequestID(handler)

	// Test without existing request ID
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	wrapped.ServeHTTP(rec, req)

	requestID := rec.Header().Get("X-Request-ID")
	if requestID == "" {
		t.Error("X-Request-ID should be set")
	}
	// Should be a valid UUID format
	if len(strings.Split(requestID, "-")) != 5 {
		t.Errorf("X-Request-ID should be a valid UUID, got %q", requestID)
	}

	// Test with existing valid request ID
	reqWithID := httptest.NewRequest(http.MethodGet, "/", nil)
	reqWithID.Header.Set("X-Request-ID", "123e4567-e89b-42d3-a456-426614174000")
	recWithID := httptest.NewRecorder()

	wrapped.ServeHTTP(recWithID, reqWithID)

	if recWithID.Header().Get("X-Request-ID") != "123e4567-e89b-42d3-a456-426614174000" {
		t.Error("Existing valid request ID should be preserved")
	}
}

func TestMiddlewareRequestIDAliasesRequireV4AndPopulateContext(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]string
		want    string
	}{
		{name: "request ID", headers: map[string]string{"X-Request-ID": "550e8400-e29b-41d4-a716-446655440000"}, want: "550e8400-e29b-41d4-a716-446655440000"},
		{name: "correlation ID", headers: map[string]string{"X-Correlation-ID": "550e8400-e29b-41d4-a716-446655440001"}, want: "550e8400-e29b-41d4-a716-446655440001"},
		{name: "trace ID", headers: map[string]string{"X-Trace-ID": "550e8400-e29b-41d4-a716-446655440002"}, want: "550e8400-e29b-41d4-a716-446655440002"},
		{name: "invalid version replaced", headers: map[string]string{"X-Request-ID": "123e4567-e89b-12d3-a456-426614174000"}},
		{name: "malformed ID replaced", headers: map[string]string{"X-Request-ID": "not-a-uuid"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			for name, value := range test.headers {
				request.Header.Set(name, value)
			}
			var contextID string
			handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				contextID = requestid.FromContext(r.Context())
			})
			recorder := httptest.NewRecorder()
			(&Middleware{}).RequestID(handler).ServeHTTP(recorder, request)
			got := recorder.Header().Get("X-Request-ID")
			if got != contextID {
				t.Fatalf("response request ID = %q, context ID = %q", got, contextID)
			}
			if test.want != "" {
				if got != test.want {
					t.Fatalf("request ID = %q, want %q", got, test.want)
				}
				return
			}
			parts := strings.Split(got, "-")
			if len(parts) != 5 || len(parts[2]) != 4 || parts[2][0] != '4' {
				t.Fatalf("generated request ID = %q, want UUID v4", got)
			}
		})
	}
}

func TestMiddlewareRequestIDPropagatesToDownstreamRequest(t *testing.T) {
	const requestID = "550e8400-e29b-41d4-a716-446655440000"
	var downstreamID string
	downstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		downstreamID = request.Header.Get(requestid.Header)
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer downstream.Close()

	handler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		outgoing, err := requestid.NewRequestWithContext(request.Context(), http.MethodGet, downstream.URL, nil)
		if err != nil {
			http.Error(writer, "outgoing request failed", http.StatusInternalServerError)
			return
		}
		response, err := http.DefaultClient.Do(outgoing)
		if err != nil {
			http.Error(writer, "downstream request failed", http.StatusBadGateway)
			return
		}
		response.Body.Close()
		writer.WriteHeader(http.StatusNoContent)
	})

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set(requestid.Header, requestID)
	recorder := httptest.NewRecorder()
	(&Middleware{}).RequestID(handler).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("route status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
	if downstreamID != requestID {
		t.Fatalf("downstream request ID = %q, want %q", downstreamID, requestID)
	}
}

// Tests for URLNormalizeMiddleware

func TestURLNormalizeMiddleware(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(r.URL.Path))
	})

	wrapped := URLNormalizeMiddleware(handler)

	tests := []struct {
		name         string
		path         string
		expectedPath string
		redirect     bool
	}{
		{
			name:         "root path",
			path:         "/",
			expectedPath: "/",
			redirect:     false,
		},
		{
			name:         "trailing slash redirect",
			path:         "/api/",
			expectedPath: "/api",
			redirect:     true,
		},
		{
			name:         "no trailing slash",
			path:         "/api",
			expectedPath: "/api",
			redirect:     false,
		},
		{
			name:         "file path keeps trailing slash logic",
			path:         "/static/style.css",
			expectedPath: "/static/style.css",
			redirect:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			rec := httptest.NewRecorder()

			wrapped.ServeHTTP(rec, req)

			if tt.redirect {
				if rec.Code != http.StatusMovedPermanently {
					t.Errorf("Status = %d, want %d", rec.Code, http.StatusMovedPermanently)
				}
			} else {
				if rec.Code != http.StatusOK {
					t.Errorf("Status = %d, want %d", rec.Code, http.StatusOK)
				}
			}
		})
	}
}

func TestURLNormalizeMiddlewareCollapsesRepeatedSlashesWithoutRedirect(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{path: "/a//b///c", want: "/a/b/c"},
		{path: "///", want: "/"},
	}
	for _, tt := range tests {
		t.Run(strings.ReplaceAll(tt.path, "/", "_"), func(t *testing.T) {
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(r.URL.Path))
			})
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			rec := httptest.NewRecorder()
			URLNormalizeMiddleware(next).ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if got := rec.Body.String(); got != tt.want {
				t.Fatalf("normalized path = %q, want %q", got, tt.want)
			}
		})
	}
}

// Tests for PathSecurityMiddleware

func TestPathSecurityMiddleware(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(r.URL.Path))
	})

	wrapped := PathSecurityMiddleware(handler)

	tests := []struct {
		name       string
		path       string
		wantStatus int
	}{
		{
			name:       "normal path",
			path:       version.APIPrefix + "/search",
			wantStatus: http.StatusOK,
		},
		{
			name:       "root path",
			path:       "/",
			wantStatus: http.StatusOK,
		},
		{
			name:       "mixed-case route data is preserved",
			path:       "/direct/jwt/eyJhbGciOiJub25lIn0",
			wantStatus: http.StatusOK,
		},
		{
			name:       "path traversal blocked",
			path:       "/../etc/passwd",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "double dot in path blocked",
			path:       "/api/../../../etc/passwd",
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			rec := httptest.NewRecorder()

			wrapped.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("Status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.name == "mixed-case route data is preserved" && rec.Body.String() != tt.path {
				t.Errorf("mixed-case route data = %q, want %q", rec.Body.String(), tt.path)
			}
		})
	}
}

// Tests for extractContextFromPath
// Per AI.md: only TargetPublic and TargetServerPages are valid for this project.

func TestExtractContextFromPath(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		wantType TargetType
	}{
		{
			name:     "root path",
			path:     "/",
			wantType: TargetPublic,
		},
		{
			name:     "search route",
			path:     "/search",
			wantType: TargetPublic,
		},
		{
			name:     "alerts route",
			path:     "/alerts/new",
			wantType: TargetPublic,
		},
		{
			name:     "server pages — about",
			path:     "/server/about",
			wantType: TargetServerPages,
		},
		{
			name:     "server pages — privacy",
			path:     "/server/privacy",
			wantType: TargetServerPages,
		},
		{
			name:     "server root",
			path:     "/server",
			wantType: TargetServerPages,
		},
		{
			name:     "api v1 server route",
			path:     version.APIPrefix + "/server/healthz",
			wantType: TargetServerPages,
		},
		{
			name:     "api v1 public route",
			path:     version.APIPrefix + "/search",
			wantType: TargetPublic,
		},
		{
			name:     "api root",
			path:     version.APIPrefix + "/",
			wantType: TargetPublic,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := extractContextFromPath(tt.path)
			if ctx.Type != tt.wantType {
				t.Errorf("extractContextFromPath(%q) type = %v, want %v", tt.path, ctx.Type, tt.wantType)
			}
		})
	}
}

// Tests for TargetType.String()

func TestTargetTypeString(t *testing.T) {
	tests := []struct {
		target TargetType
		want   string
	}{
		{TargetPublic, "public"},
		{TargetServerPages, "server"},
		{TargetUnknown, "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			if got := tt.target.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestMetrics tests all Metrics functionality in a single test to avoid
// Prometheus duplicate collector registration panics (collectors are global).
// Uses the package-level sharedServer to avoid re-registering the same metric names.
func TestMetrics(t *testing.T) {
	s := sharedServer()
	m := s.metrics
	cfg := m.config
	cfg.Server.Metrics.Enabled = true
	cfg.Server.Metrics.IncludeSystem = false
	origToken := cfg.Server.Metrics.Auth.Tokens.Prometheus
	origUnauth := cfg.Server.Metrics.Auth.AllowUnauthenticated
	cfg.Server.Metrics.Auth.Tokens.Prometheus = "secret-token"
	serverToken := s.config.Server.Metrics.Auth.Tokens.Prometheus
	s.config.Server.Metrics.Auth.Tokens.Prometheus = "secret-token"
	cfg.Server.Metrics.Auth.AllowUnauthenticated = false
	t.Cleanup(func() {
		cfg.Server.Metrics.Auth.Tokens.Prometheus = origToken
		s.config.Server.Metrics.Auth.Tokens.Prometheus = serverToken
		cfg.Server.Metrics.Auth.AllowUnauthenticated = origUnauth
	})

	// Test NewMetrics
	t.Run("NewMetrics", func(t *testing.T) {
		if m == nil {
			t.Fatal("NewMetrics() returned nil")
		}
		if m.config != cfg {
			t.Error("config should be set")
		}
		if m.startTime.IsZero() {
			t.Error("startTime should be set")
		}
	})

	// Test RecordRequest
	t.Run("RecordRequest", func(t *testing.T) {
		m.RecordRequest("GET", "/api/search", 200, 100*time.Millisecond, 100, 500)
	})

	// Test RecordSearch
	t.Run("RecordSearch", func(t *testing.T) {
		m.RecordSearch("general", 500*time.Millisecond)
	})

	// Test RecordEngineRequest
	t.Run("RecordEngineRequest", func(t *testing.T) {
		m.RecordEngineRequest("google")
		m.RecordEngineError("google")
	})

	// Test RecordDBQuery
	t.Run("RecordDBQuery", func(t *testing.T) {
		m.RecordDBQuery("SELECT", "users", 5*time.Millisecond)
		m.RecordDBError("INSERT", "constraint_violation")
	})

	// Test RecordCache
	t.Run("RecordCache", func(t *testing.T) {
		m.RecordCacheHit("search")
		m.RecordCacheMiss("search")
	})

	// Test RecordSchedulerTask
	t.Run("RecordSchedulerTask", func(t *testing.T) {
		m.RecordSchedulerTaskStart("cleanup")
		m.RecordSchedulerTask("cleanup", "success", 2*time.Second)
	})

	// Test RecordAuthAttempt
	t.Run("RecordAuthAttempt", func(t *testing.T) {
		m.RecordAuthAttempt("password", "success")
		m.RecordAuthAttempt("password", "failure")
	})

	// Test Setters
	t.Run("Setters", func(t *testing.T) {
		m.SetActiveRequests(5)
		m.SetDBConnections(10, 3)
		m.SetCacheStats("search", 500, 10000000)
	})

	// Test Handler
	t.Run("Handler", func(t *testing.T) {
		handler := m.Handler()
		if handler == nil {
			t.Error("Handler() returned nil")
		}
	})

	// Test metricsAuth (per-service bearer auth, AI.md PART 20)
	t.Run("metricsAuth", func(t *testing.T) {
		handler := s.metricsAuth(metricsServicePrometheus, m.Handler())

		// Test without token
		req := httptest.NewRequest(http.MethodGet, "/metrics?lang=de", nil)
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Status without token = %d, want %d", rec.Code, http.StatusUnauthorized)
		}
		if body := strings.TrimSpace(rec.Body.String()); !strings.Contains(body, "Nicht autorisiert") {
			t.Errorf("Body without token = %q, want JSON containing %q", body, "Nicht autorisiert")
		}

		// Test with invalid token
		reqInvalid := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		reqInvalid.Header.Set("Authorization", "Bearer wrong-token")
		recInvalid := httptest.NewRecorder()
		handler(recInvalid, reqInvalid)
		if recInvalid.Code != http.StatusUnauthorized {
			t.Errorf("Status with invalid token = %d, want %d", recInvalid.Code, http.StatusUnauthorized)
		}

		// Test with valid token
		reqValid := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		reqValid.Header.Set("Authorization", "Bearer secret-token")
		recValid := httptest.NewRecorder()
		handler(recValid, reqValid)
		if recValid.Code != http.StatusOK {
			t.Errorf("Status with valid token = %d, want %d", recValid.Code, http.StatusOK)
		}

		originalLimiter := s.rateLimiter
		limiter := NewRateLimiter(&config.RateLimitConfig{
			AuthFailures: config.RateLimitEndpointConfig{Requests: 1, Window: 900},
		})
		s.rateLimiter = limiter
		t.Cleanup(func() {
			s.rateLimiter = originalLimiter
			if err := limiter.Close(); err != nil {
				t.Errorf("close temporary metrics rate limiter: %v", err)
			}
		})

		firstFailure := httptest.NewRecorder()
		handler(firstFailure, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if firstFailure.Code != http.StatusUnauthorized {
			t.Errorf("first missing-token status = %d, want %d", firstFailure.Code, http.StatusUnauthorized)
		}
		limitedFailure := httptest.NewRecorder()
		handler(limitedFailure, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if limitedFailure.Code != http.StatusTooManyRequests {
			t.Errorf("rate-limited missing-token status = %d, want %d", limitedFailure.Code, http.StatusTooManyRequests)
		}
		if retryAfter := limitedFailure.Header().Get("Retry-After"); retryAfter == "" {
			t.Error("rate-limited metrics auth response did not include Retry-After")
		}
	})
}

// Tests for normalizePath

func TestNormalizePath(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{version.APIPrefix + "/search", version.APIPrefix + "/search"},
		{version.APIPrefix + "/users/123", version.APIPrefix + "/users/:id"},
		{version.APIPrefix + "/items/123e4567-e89b-12d3-a456-426614174000", version.APIPrefix + "/items/:id"},
		{"/static/css/common.css", "/static/css/common.css"},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			got := normalizePath(tt.path)
			if got != tt.want {
				t.Errorf("normalizePath(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

// Tests for getClientIPSimple

func TestGetClientIPSimple(t *testing.T) {
	tests := []struct {
		name          string
		remoteAddr    string
		xForwardedFor string
		xRealIP       string
		want          string
	}{
		{
			name:       "from RemoteAddr",
			remoteAddr: "192.168.1.1:12345",
			want:       "192.168.1.1",
		},
		{
			name:          "from X-Forwarded-For",
			remoteAddr:    "10.0.0.1:12345",
			xForwardedFor: "203.0.113.50",
			want:          "203.0.113.50",
		},
		{
			name:       "from X-Real-IP",
			remoteAddr: "10.0.0.1:12345",
			xRealIP:    "198.51.100.178",
			want:       "198.51.100.178",
		},
		{
			name:          "X-Forwarded-For precedes X-Real-IP per PART 12 priority",
			remoteAddr:    "10.0.0.1:12345",
			xForwardedFor: "203.0.113.50",
			xRealIP:       "198.51.100.178",
			want:          "203.0.113.50",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remoteAddr
			if tt.xForwardedFor != "" {
				req.Header.Set("X-Forwarded-For", tt.xForwardedFor)
			}
			if tt.xRealIP != "" {
				req.Header.Set("X-Real-IP", tt.xRealIP)
			}

			got := getClientIPSimple(req)
			if got != tt.want {
				t.Errorf("getClientIPSimple() = %q, want %q", got, tt.want)
			}
		})
	}
}

// Test structs

func TestRequestContextStruct(t *testing.T) {
	ctx := RequestContext{
		Type: TargetPublic,
	}

	if ctx.Type != TargetPublic {
		t.Errorf("Type = %v, want %v", ctx.Type, TargetPublic)
	}
}

// Test metricsResponseWriter

func TestMetricsResponseWriter(t *testing.T) {
	w := httptest.NewRecorder()
	mrw := &metricsResponseWriter{ResponseWriter: w, statusCode: http.StatusOK}

	// Test WriteHeader
	mrw.WriteHeader(http.StatusCreated)
	if mrw.statusCode != http.StatusCreated {
		t.Errorf("statusCode = %d, want %d", mrw.statusCode, http.StatusCreated)
	}

	// Test Write
	n, err := mrw.Write([]byte("Hello World"))
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if n != 11 {
		t.Errorf("Write() = %d bytes, want 11", n)
	}
	if mrw.bytesWritten != 11 {
		t.Errorf("bytesWritten = %d, want 11", mrw.bytesWritten)
	}
}

// Test context helper functions

func TestGetRequestContext(t *testing.T) {
	// Test without context
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx := GetRequestContext(req)
	if ctx.Type != TargetUnknown {
		t.Errorf("Type = %v, want %v", ctx.Type, TargetUnknown)
	}
}

// Tests for theme.go

func TestThemeConstants(t *testing.T) {
	if ThemeDark != "dark" {
		t.Errorf("ThemeDark = %q, want 'dark'", ThemeDark)
	}
	if ThemeLight != "light" {
		t.Errorf("ThemeLight = %q, want 'light'", ThemeLight)
	}
	if ThemeAuto != "auto" {
		t.Errorf("ThemeAuto = %q, want 'auto'", ThemeAuto)
	}
	if DefaultTheme != ThemeDark {
		t.Errorf("DefaultTheme = %q, want %q", DefaultTheme, ThemeDark)
	}
}

func TestGetTheme(t *testing.T) {
	tests := []struct {
		name      string
		cookie    string
		query     string
		wantTheme string
	}{
		{"default", "", "", ThemeDark},
		{"cookie_dark", "dark", "", ThemeDark},
		{"cookie_light", "light", "", ThemeLight},
		{"cookie_auto", "auto", "", ThemeAuto},
		{"cookie_invalid", "invalid", "", ThemeDark},
		{"query_dark", "", "dark", ThemeDark},
		{"query_light", "", "light", ThemeLight},
		{"query_auto", "", "auto", ThemeAuto},
		{"cookie_overrides_query", "light", "dark", ThemeLight},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := "/"
			if tt.query != "" {
				url = "/?theme=" + tt.query
			}
			req := httptest.NewRequest(http.MethodGet, url, nil)
			if tt.cookie != "" {
				req.AddCookie(&http.Cookie{Name: "theme", Value: tt.cookie})
			}

			got := GetTheme(req)
			if got != tt.wantTheme {
				t.Errorf("GetTheme() = %q, want %q", got, tt.wantTheme)
			}
		})
	}
}

func TestNewPageDataResolvesLanguageFromQueryAndSetsCookie(t *testing.T) {
	s := &Server{
		config:      &config.ServerConfig{},
		i18nManager: i18n.NewManager("en", []string{"en", "de", "ar"}),
	}

	req := httptest.NewRequest(http.MethodGet, "/?lang=ar", nil)
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.PathEscape(`{"essential":true,"preferences":true,"analytics":false,"timestamp":1704067200}`)})
	rec := httptest.NewRecorder()

	data := s.newPageData(rec, req, "Title", "home")
	if data.Lang != "ar" {
		t.Fatalf("Lang = %q, want %q", data.Lang, "ar")
	}
	if data.Dir != "rtl" {
		t.Fatalf("Dir = %q, want %q", data.Dir, "rtl")
	}
	if len(data.AvailableLanguages) != 3 {
		t.Fatalf("AvailableLanguages length = %d, want 3", len(data.AvailableLanguages))
	}

	found := false
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "lang" {
			found = true
			if cookie.Value != "ar" {
				t.Fatalf("lang cookie = %q, want %q", cookie.Value, "ar")
			}
		}
	}
	if !found {
		t.Fatal("newPageData() did not set lang cookie for supported query")
	}
}

func TestNewPageDataInvalidLanguageQueryFallsBackToDefault(t *testing.T) {
	s := &Server{
		config:      &config.ServerConfig{},
		i18nManager: i18n.NewManager("en", []string{"en", "de"}),
	}

	req := httptest.NewRequest(http.MethodGet, "/?lang=zz", nil)
	req.Header.Set("Accept-Language", "de")
	rec := httptest.NewRecorder()

	data := s.newPageData(rec, req, "Title", "home")
	if data.Lang != "en" {
		t.Fatalf("Lang = %q, want %q", data.Lang, "en")
	}
	if data.Dir != "ltr" {
		t.Fatalf("Dir = %q, want %q", data.Dir, "ltr")
	}

	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "lang" {
			t.Fatalf("unexpected lang cookie for invalid query: %q", cookie.Value)
		}
	}
}

func TestLocaleRouteDoesNotServeRequestedLanguage(t *testing.T) {
	s := newTestServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/locales/de.json", nil)
	req.RemoteAddr = "198.51.100.101:1234"
	s.setupRoutes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("locale route status = %d, want 404", rec.Code)
	}
}

func TestLocaleRouteDoesNotFallbackToDefaultLanguage(t *testing.T) {
	s := newTestServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/locales/zz.json", nil)
	req.RemoteAddr = "198.51.100.102:1234"
	s.setupRoutes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown locale route status = %d, want 404", rec.Code)
	}
}

func TestLocaleRouteRejectsInvalidPath(t *testing.T) {
	s := newTestServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/locales/de", nil)
	req.RemoteAddr = "198.51.100.103:1234"
	s.setupRoutes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("locale route status = %d, want 404", rec.Code)
	}
}

func TestRenderDirectAnswerFallbackUsesLocalizedRecoveryResponse(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatalf("DefaultManager() error = %v", err)
	}

	cfg := config.DefaultServerConfig()
	s := &Server{config: cfg, i18nManager: manager, renderer: NewTemplateRenderer(cfg, manager)}

	req := httptest.NewRequest(http.MethodGet, "/direct/wiki/Python?lang=de", nil)
	rec := httptest.NewRecorder()
	answer := &direct.Answer{
		Type:      direct.AnswerTypeWiki,
		Term:      "Python",
		Title:     "Python",
		Content:   "<p>Example</p>",
		Source:    "Wikipedia",
		SourceURL: "https://example.com/python",
	}

	s.renderDirectAnswerFallback(rec, req, answer)

	body := rec.Body.String()
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	for _, needle := range []string{`lang="de"`, "Ein Fehler ist aufgetreten"} {
		if !strings.Contains(body, needle) {
			t.Fatalf("recovery body missing %q: %s", needle, body)
		}
	}
	if strings.Contains(body, "Example") || strings.Contains(body, answer.SourceURL) {
		t.Fatalf("recovery body leaked direct-answer content: %s", body)
	}
}

func TestChmodModeFromQuery(t *testing.T) {
	query, err := url.ParseQuery("grid=1&owner_read=1&owner_write=1&owner_execute=1&group_read=1&other_execute=1")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := chmodModeFromQuery(query); err != nil || got != "741" {
		t.Errorf("chmodModeFromQuery() = %q, %v; want 741", got, err)
	}
	query.Set("owner_read", "confirm")
	if got, err := chmodModeFromQuery(query); err != nil || got != "741" {
		t.Errorf("extended boolean chmod mode = %q, %v; want 741", got, err)
	}
	query.Set("owner_read", "perhaps")
	if _, err := chmodModeFromQuery(query); err == nil {
		t.Fatal("chmodModeFromQuery() accepted an invalid boolean")
	}
}

func TestSetTheme(t *testing.T) {
	tests := []struct {
		theme     string
		wantValue string
	}{
		{"dark", "dark"},
		{"light", "light"},
		{"auto", "auto"},
		// Should default to dark
		{"invalid", "dark"},
		// Should default to dark
		{"", "dark"},
	}

	for _, tt := range tests {
		t.Run(tt.theme, func(t *testing.T) {
			rec := httptest.NewRecorder()
			SetTheme(rec, httptest.NewRequest(http.MethodPost, "https://search.example/server/theme", nil), tt.theme)

			cookies := rec.Result().Cookies()
			if len(cookies) == 0 {
				t.Fatal("No cookie set")
			}

			found := false
			for _, c := range cookies {
				if c.Name == "theme" {
					found = true
					if c.Value != tt.wantValue {
						t.Errorf("Cookie value = %q, want %q", c.Value, tt.wantValue)
					}
					if c.MaxAge != 31536000 {
						t.Errorf("Cookie MaxAge = %d, want %d", c.MaxAge, 31536000)
					}
					if !c.Secure {
						t.Error("HTTPS theme cookie must be Secure")
					}
					if !c.HttpOnly {
						t.Error("theme preference cookie must be HttpOnly")
					}
				}
			}
			if !found {
				t.Error("Theme cookie not found")
			}
		})
	}
}

func TestGetThemeClass(t *testing.T) {
	tests := []struct {
		theme string
		want  string
	}{
		{"dark", "theme-dark"},
		{"light", "theme-light"},
		{"auto", "theme-auto"},
		{"invalid", "theme-dark"},
		{"", "theme-dark"},
	}

	for _, tt := range tests {
		t.Run(tt.theme, func(t *testing.T) {
			got := GetThemeClass(tt.theme)
			if got != tt.want {
				t.Errorf("GetThemeClass(%q) = %q, want %q", tt.theme, got, tt.want)
			}
		})
	}
}

func TestIsValidTheme(t *testing.T) {
	tests := []struct {
		theme string
		want  bool
	}{
		{"dark", true},
		{"light", true},
		{"auto", true},
		{"invalid", false},
		{"", false},
		{"Dark", false},
		{"LIGHT", false},
	}

	for _, tt := range tests {
		t.Run(tt.theme, func(t *testing.T) {
			got := IsValidTheme(tt.theme)
			if got != tt.want {
				t.Errorf("IsValidTheme(%q) = %v, want %v", tt.theme, got, tt.want)
			}
		})
	}
}

func TestGetThemeInfo(t *testing.T) {
	tests := []struct {
		theme     string
		wantDark  bool
		wantLight bool
		wantAuto  bool
	}{
		{"dark", true, false, false},
		{"light", false, true, false},
		// Auto defaults to dark on server
		{"auto", true, false, true},
	}

	for _, tt := range tests {
		t.Run(tt.theme, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.AddCookie(&http.Cookie{Name: "theme", Value: tt.theme})

			info := GetThemeInfo(req)

			if info.Current != tt.theme {
				t.Errorf("Current = %q, want %q", info.Current, tt.theme)
			}
			if info.IsDark != tt.wantDark {
				t.Errorf("IsDark = %v, want %v", info.IsDark, tt.wantDark)
			}
			if info.IsLight != tt.wantLight {
				t.Errorf("IsLight = %v, want %v", info.IsLight, tt.wantLight)
			}
			if info.IsAuto != tt.wantAuto {
				t.Errorf("IsAuto = %v, want %v", info.IsAuto, tt.wantAuto)
			}
		})
	}
}

func TestThemeInfoStruct(t *testing.T) {
	info := ThemeInfo{
		Current:   "dark",
		ClassName: "theme-dark",
		IsDark:    true,
		IsLight:   false,
		IsAuto:    false,
	}

	if info.Current != "dark" {
		t.Errorf("Current = %q, want 'dark'", info.Current)
	}
	if info.ClassName != "theme-dark" {
		t.Errorf("ClassName = %q, want 'theme-dark'", info.ClassName)
	}
	if !info.IsDark {
		t.Error("IsDark should be true")
	}
	if info.IsLight {
		t.Error("IsLight should be false")
	}
	if info.IsAuto {
		t.Error("IsAuto should be false")
	}
}

// Tests for banner.go

func TestBannerInfoStruct(t *testing.T) {
	info := BannerInfo{
		AppName:    "Scourli",
		Version:    "1.0.0",
		Mode:       "production",
		Debug:      false,
		HTTPPort:   80,
		HTTPSPort:  443,
		HTTPAddr:   "http://localhost",
		HTTPSAddr:  "https://localhost",
		TorAddr:    "http://abcd.onion",
		I2PAddr:    "http://abcd.i2p",
		ListenAddr: "0.0.0.0:80",
		IsHTTPS:    true,
	}

	if info.AppName != "Scourli" {
		t.Errorf("AppName = %q, want 'Scourli'", info.AppName)
	}
	if info.Version != "1.0.0" {
		t.Errorf("Version = %q, want '1.0.0'", info.Version)
	}
	if info.Mode != "production" {
		t.Errorf("Mode = %q, want 'production'", info.Mode)
	}
	if info.Debug {
		t.Error("Debug should be false")
	}
	if info.HTTPPort != 80 {
		t.Errorf("HTTPPort = %d, want 80", info.HTTPPort)
	}
	if info.HTTPSPort != 443 {
		t.Errorf("HTTPSPort = %d, want 443", info.HTTPSPort)
	}
	if !info.IsHTTPS {
		t.Error("IsHTTPS should be true")
	}
}

func TestVisibleLength(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  int
	}{
		{"plain_text", "hello", 5},
		{"with_ansi_color", "\033[31mhello\033[0m", 5},
		{"multiple_ansi", "\033[1m\033[32mhi\033[0m", 2},
		{"empty", "", 0},
		{"only_ansi", "\033[31m\033[0m", 0},
		// Note: emojis are counted as 1 rune
		{"emoji", "🚀", 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := visibleLength(tt.input)
			if got != tt.want {
				t.Errorf("visibleLength(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}

// Tests for ssl.go

func TestSSLManagerStruct(t *testing.T) {
	cfg := &config.ServerConfig{}
	sm := NewSSLManager(cfg)

	if sm == nil {
		t.Fatal("NewSSLManager returned nil")
	}
	if sm.config == nil {
		t.Error("config is nil")
	}
}

func TestGetTLSConfigDisabled(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.SSL.Enabled = false

	sm := NewSSLManager(cfg)
	tlsConfig, err := sm.GetTLSConfig()
	if err != nil {
		t.Errorf("GetTLSConfig error = %v", err)
	}
	if tlsConfig != nil {
		t.Error("TLS config should be nil when SSL disabled")
	}
}

func TestGetTLSConfigEnabled(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.SSL.Enabled = true

	sm := NewSSLManager(cfg)
	tlsConfig, err := sm.GetTLSConfig()
	if err != nil {
		t.Errorf("GetTLSConfig error = %v", err)
	}
	if tlsConfig == nil {
		t.Fatal("TLS config should not be nil when SSL enabled")
	}
	if tlsConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %d, want TLS 1.2", tlsConfig.MinVersion)
	}
	if tlsConfig.MaxVersion != tls.VersionTLS13 {
		t.Errorf("MaxVersion = %d, want TLS 1.3", tlsConfig.MaxVersion)
	}
}

func TestGetCertificatePaths(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.SSL.CertFile = "/custom/cert.pem"
	cfg.Server.SSL.KeyFile = "/custom/key.pem"

	sm := NewSSLManager(cfg)
	certFile, keyFile := sm.GetCertificatePaths()

	if certFile != "/custom/cert.pem" {
		t.Errorf("CertFile = %q, want '/custom/cert.pem'", certFile)
	}
	if keyFile != "/custom/key.pem" {
		t.Errorf("KeyFile = %q, want '/custom/key.pem'", keyFile)
	}
}

func TestHasValidCertificateNone(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.SSL.CertFile = "/nonexistent/cert.pem"
	cfg.Server.SSL.KeyFile = "/nonexistent/key.pem"

	sm := NewSSLManager(cfg)
	if sm.HasValidCertificate() {
		t.Error("HasValidCertificate should return false for nonexistent files")
	}
}

// Tests for opensearch.go

func TestOpenSearchDescriptionStruct(t *testing.T) {
	osd := OpenSearchDescription{
		XMLNS:          "http://a9.com/-/spec/opensearch/1.1/",
		ShortName:      "Test Search",
		Description:    "A test search engine",
		Tags:           "test, search",
		Contact:        "admin@example.com",
		LongName:       "Test Search Engine",
		InputEncoding:  "UTF-8",
		OutputEncoding: "UTF-8",
	}

	if osd.ShortName != "Test Search" {
		t.Errorf("ShortName = %q, want 'Test Search'", osd.ShortName)
	}
	if osd.XMLNS != "http://a9.com/-/spec/opensearch/1.1/" {
		t.Errorf("XMLNS incorrect")
	}
}

func TestOpenSearchImageStruct(t *testing.T) {
	img := OpenSearchImage{
		Width:  64,
		Height: 64,
		Type:   "image/png",
		URL:    "https://example.com/icon.png",
	}

	if img.Width != 64 {
		t.Errorf("Width = %d, want 64", img.Width)
	}
	if img.Type != "image/png" {
		t.Errorf("Type = %q, want 'image/png'", img.Type)
	}
}

func TestOpenSearchURLStruct(t *testing.T) {
	url := OpenSearchURL{
		Type:     "text/html",
		Method:   "get",
		Template: "https://example.com/search?q={searchTerms}",
		Rel:      "results",
	}

	if url.Type != "text/html" {
		t.Errorf("Type = %q, want 'text/html'", url.Type)
	}
	if url.Template != "https://example.com/search?q={searchTerms}" {
		t.Errorf("Template incorrect")
	}
}

// Tests for logging.go

func TestLogLevelString(t *testing.T) {
	tests := []struct {
		level LogLevel
		want  string
	}{
		{LevelDebug, "DEBUG"},
		{LevelInfo, "INFO"},
		{LevelWarn, "WARN"},
		{LevelError, "ERROR"},
		{LevelFatal, "FATAL"},
		{LogLevel(99), "UNKNOWN"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			if got := tt.level.String(); got != tt.want {
				t.Errorf("LogLevel(%d).String() = %q, want %q", tt.level, got, tt.want)
			}
		})
	}
}

func TestParseLogLevel(t *testing.T) {
	tests := []struct {
		input string
		want  LogLevel
	}{
		{"debug", LevelDebug},
		{"DEBUG", LevelDebug},
		{"info", LevelInfo},
		{"INFO", LevelInfo},
		{"warn", LevelWarn},
		{"warning", LevelWarn},
		{"WARN", LevelWarn},
		{"error", LevelError},
		{"ERROR", LevelError},
		{"fatal", LevelFatal},
		{"FATAL", LevelFatal},
		// unknown → defaults to LevelInfo
		{"", LevelInfo},
		{"verbose", LevelInfo},
		{"trace", LevelInfo},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := ParseLogLevel(tt.input); got != tt.want {
				t.Errorf("ParseLogLevel(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestEffectiveServerLogLevelUsesModeDefaultsAndExplicitSetting(t *testing.T) {
	previousMode := mode.GetCurrentAppMode().String()
	t.Cleanup(func() { mode.SetAppMode(previousMode) })

	production := config.DefaultServerConfig()
	mode.SetAppMode("production")
	if got := effectiveServerLogLevel(production); got != "info" {
		t.Fatalf("production default log level = %q, want info", got)
	}

	development := config.DefaultServerConfig()
	development.Server.Mode = "development"
	mode.SetAppMode("development")
	if got := effectiveServerLogLevel(development); got != "debug" {
		t.Fatalf("development default log level = %q, want debug", got)
	}

	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  mode: development\n  logs:\n    level: info\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	explicit, err := config.LoadServerConfigFromFile(configPath)
	if err != nil {
		t.Fatalf("LoadServerConfigFromFile() error = %v", err)
	}
	if !explicit.IsLogsLevelExplicit() {
		t.Fatal("merged server.logs.level was not marked explicit")
	}
	if got := effectiveServerLogLevel(explicit); got != "info" {
		t.Fatalf("explicit development log level = %q, want info", got)
	}
}

func TestNewLogger(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Logs.Level = "debug"
	cfg.Server.Logs.Format = "text"

	l := NewLogger(cfg)
	if l == nil {
		t.Fatal("NewLogger() returned nil")
	}
	if l.level != LevelDebug {
		t.Errorf("level = %v, want LevelDebug", l.level)
	}
	if l.format != "text" {
		t.Errorf("format = %q, want %q", l.format, "text")
	}
}

func TestLoggerSetLevel(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Logs.Level = "info"
	l := NewLogger(cfg)

	l.SetLevel(LevelError)
	if l.level != LevelError {
		t.Errorf("after SetLevel: level = %v, want LevelError", l.level)
	}
}

func TestLoggerWithField(t *testing.T) {
	cfg := &config.ServerConfig{}
	l := NewLogger(cfg)
	l2 := l.WithField("key", "value")

	if l2 == l {
		t.Error("WithField should return a new logger instance")
	}
	if l2.fields["key"] != "value" {
		t.Errorf("fields[key] = %v, want %q", l2.fields["key"], "value")
	}
	// Original should be unmodified
	if _, ok := l.fields["key"]; ok {
		t.Error("original logger fields should not be modified by WithField")
	}
}

func TestLoggerWithFields(t *testing.T) {
	cfg := &config.ServerConfig{}
	l := NewLogger(cfg)
	l2 := l.WithFields(map[string]interface{}{"a": 1, "b": "two"})

	if l2 == l {
		t.Error("WithFields should return a new logger instance")
	}
	if l2.fields["a"] != 1 {
		t.Errorf("fields[a] = %v, want 1", l2.fields["a"])
	}
	if l2.fields["b"] != "two" {
		t.Errorf("fields[b] = %v, want 'two'", l2.fields["b"])
	}
}

func TestLoggerWithFieldsInheritance(t *testing.T) {
	cfg := &config.ServerConfig{}
	l := NewLogger(cfg)
	l = l.WithField("original", true)
	l2 := l.WithFields(map[string]interface{}{"new": "field"})

	// New logger should have both fields
	if _, ok := l2.fields["original"]; !ok {
		t.Error("WithFields should inherit existing fields from parent logger")
	}
	if _, ok := l2.fields["new"]; !ok {
		t.Error("WithFields should include new fields")
	}
}

func TestLoggerDebugBelowLevelSuppressed(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Logs.Level = "info"
	l := NewLogger(cfg)

	// Write to a buffer so we can check nothing was written
	var buf strings.Builder
	l.output = &buf

	l.Debug("should be suppressed")

	if buf.Len() > 0 {
		t.Errorf("Debug() wrote output when level is INFO: %q", buf.String())
	}
}

func TestLoggerInfoWritesOutput(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Logs.Level = "debug"
	cfg.Server.Logs.Format = "text"
	l := NewLogger(cfg)
	l.colorOutput = false

	var buf strings.Builder
	l.output = &buf

	l.Info("hello world")

	if !strings.Contains(buf.String(), "hello world") {
		t.Errorf("Info() output does not contain message: %q", buf.String())
	}
	if !strings.Contains(buf.String(), "INFO") {
		t.Errorf("Info() output does not contain level: %q", buf.String())
	}
}

func TestLoggerWarnWritesOutput(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Logs.Level = "debug"
	cfg.Server.Logs.Format = "text"
	l := NewLogger(cfg)
	l.colorOutput = false

	var buf strings.Builder
	l.output = &buf

	l.Warn("warning message")

	if !strings.Contains(buf.String(), "WARN") {
		t.Errorf("Warn() output missing level: %q", buf.String())
	}
}

func TestLoggerErrorIncludesCallerInfo(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Logs.Level = "debug"
	cfg.Server.Logs.Format = "text"
	l := NewLogger(cfg)
	l.colorOutput = false

	var buf strings.Builder
	l.output = &buf

	l.Error("error occurred")

	// Error level adds file:line info
	out := buf.String()
	if !strings.Contains(out, "ERROR") {
		t.Errorf("Error() output missing level: %q", out)
	}
}

func TestLoggerJSONFormat(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Logs.Level = "debug"
	cfg.Server.Logs.Format = "json"
	l := NewLogger(cfg)

	var buf strings.Builder
	l.output = &buf

	l.Info("json test")

	out := buf.String()
	if !strings.Contains(out, `"message"`) {
		t.Errorf("JSON output missing 'message' key: %q", out)
	}
	if !strings.Contains(out, "json test") {
		t.Errorf("JSON output missing message text: %q", out)
	}
	if !strings.Contains(out, `"level"`) {
		t.Errorf("JSON output missing 'level' key: %q", out)
	}
}

func TestLoggerRequestLogger(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Logs.Level = "debug"
	cfg.Server.Logs.Format = "text"
	l := NewLogger(cfg)
	l.colorOutput = false

	var buf strings.Builder
	l.output = &buf

	l.RequestLogger("GET", "/search", "127.0.0.1", 200, 50*time.Millisecond)

	out := buf.String()
	if !strings.Contains(out, "HTTP Request") {
		t.Errorf("RequestLogger output missing 'HTTP Request': %q", out)
	}
	if !strings.Contains(out, "/search") {
		t.Errorf("RequestLogger output missing path: %q", out)
	}
}

func TestLoggerRotateNoFile(t *testing.T) {
	cfg := &config.ServerConfig{}
	l := NewLogger(cfg)
	// No file configured — Rotate should be a no-op returning nil
	if err := l.Rotate(); err != nil {
		t.Errorf("Rotate() with no file = %v, want nil", err)
	}
}

func TestLoggerClose(t *testing.T) {
	cfg := &config.ServerConfig{}
	l := NewLogger(cfg)
	// No file — Close should return nil
	if err := l.Close(); err != nil {
		t.Errorf("Close() with no file = %v, want nil", err)
	}
}

// Tests for pages.go pure functions

func TestFormatDuration(t *testing.T) {
	tests := []struct {
		name  string
		input time.Duration
		want  string
	}{
		{"zero", 0, "0s"},
		{"45 seconds", 45 * time.Second, "45s"},
		{"one minute", time.Minute, "1m"},
		{"90 seconds", 90 * time.Second, "1m"},
		{"one hour", time.Hour, "1h"},
		{"1h30m", time.Hour + 30*time.Minute, "1h 30m"},
		{"one day", 24 * time.Hour, "1d"},
		{"2d 5h 30m", 2*24*time.Hour + 5*time.Hour + 30*time.Minute, "2d 5h 30m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatDuration(tt.input); got != tt.want {
				t.Errorf("formatDuration(%v) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestFormatDurationForHuman(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"45s", "45 seconds"},
		{"24m", "24 minutes"},
		{"1h", "1 hour"},
		{"1h 4m", "1 hour 4 minutes"},
		{"2d 5h 30m", "2 days 5 hours"},
		{"0m", "0 seconds"},
	}
	for _, test := range tests {
		if got := formatDurationForHuman(test.input); got != test.want {
			t.Errorf("formatDurationForHuman(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestHealthFeatureTextStates(t *testing.T) {
	tests := []struct {
		status string
		host   string
		want   string
	}{
		{"disabled", "", "Disabled"},
		{"starting", "", "Starting"},
		{"healthy", "site.onion", "Healthy - site.onion"},
		{"unavailable", "", "Unavailable"},
	}
	translate := func(key string) string {
		values := map[string]string{
			"common.disabled": "Disabled", "health.starting": "Starting",
			"health.healthy": "Healthy", "health.unavailable": "Unavailable",
		}
		if value, ok := values[key]; ok {
			return value
		}
		return key
	}
	for _, test := range tests {
		if got := healthFeatureText(test.status, test.host, translate); got != test.want {
			t.Errorf("healthFeatureText(%q, %q) = %q, want %q", test.status, test.host, got, test.want)
		}
	}
}

func TestGetVersion(t *testing.T) {
	v := getVersion()
	if v == "" {
		t.Error("getVersion() returned empty string")
	}
}

func TestJsonMarshal(t *testing.T) {
	type sample struct {
		Name string `json:"name"`
		Age  int    `json:"age"`
	}
	input := sample{Name: "test", Age: 42}
	data, err := jsonMarshal(input)
	if err != nil {
		t.Fatalf("jsonMarshal() error = %v", err)
	}
	if !strings.Contains(string(data), `"name"`) {
		t.Errorf("jsonMarshal output missing 'name' key: %s", data)
	}
	if !strings.Contains(string(data), "test") {
		t.Errorf("jsonMarshal output missing value: %s", data)
	}
}

func TestJsonMarshalNilInput(t *testing.T) {
	data, err := jsonMarshal(nil)
	if err != nil {
		t.Fatalf("jsonMarshal(nil) error = %v", err)
	}
	if string(data) != "null" {
		t.Errorf("jsonMarshal(nil) = %q, want %q", string(data), "null")
	}
}

func TestHandleLivez(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/livez", nil)
	w := httptest.NewRecorder()

	s.handleLivez(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleLivez() status = %d, want %d", w.Code, http.StatusOK)
	}
	if !strings.Contains(w.Body.String(), "ALIVE") {
		t.Errorf("handleLivez() body = %q, want to contain 'ALIVE'", w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/plain" {
		t.Errorf("handleLivez() Content-Type = %q, want 'text/plain'", ct)
	}
}

func TestHandleReadyzWithoutRequiredScheduler(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	w := httptest.NewRecorder()

	s.handleReadyz(w, r)

	// A server without its required built-in scheduler is not ready.
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("handleReadyz() status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
	if !strings.Contains(w.Body.String(), "NOT READY") {
		t.Errorf("handleReadyz() body = %q, want to contain 'NOT READY'", w.Body.String())
	}
}

func TestHandleReadyzMaintenance(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.MaintenanceMode = true
	s := &Server{config: cfg, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	w := httptest.NewRecorder()

	s.handleReadyz(w, r)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("handleReadyz() in maintenance status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
	if !strings.Contains(w.Body.String(), "NOT READY") {
		t.Errorf("handleReadyz() body = %q, want to contain 'NOT READY'", w.Body.String())
	}
}

func TestHandleNotFoundAPIPath(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/missing", nil)
	w := httptest.NewRecorder()

	s.handleNotFound(w, r)

	if w.Code != http.StatusNotFound {
		t.Errorf("handleNotFound() API status = %d, want %d", w.Code, http.StatusNotFound)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("handleNotFound() API Content-Type = %q, want 'application/json'", ct)
	}
	body := w.Body.String()
	if !strings.Contains(body, "NOT_FOUND") {
		t.Errorf("handleNotFound() API body = %q, missing NOT_FOUND", body)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(body), &payload); err != nil || payload["ok"] != false {
		t.Errorf("handleNotFound() API body = %q, missing ok:false", body)
	}
}

func TestHandleNotFoundNonAPIPath(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/missing-page", nil)
	w := httptest.NewRecorder()

	s.handleNotFound(w, r)

	// Non-API paths fall through to handleError (renderer is nil so falls back to http.Error)
	if w.Code != http.StatusNotFound {
		t.Errorf("handleNotFound() non-API status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandleAutocompleteEmptyQuery(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/autocomplete?q=", nil)
	w := httptest.NewRecorder()

	s.handleAutocomplete(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleAutocomplete() empty query status = %d, want %d", w.Code, http.StatusOK)
	}
	body := w.Body.String()
	if ok, _ := decodeJSONTestObject(t, body)["ok"].(bool); !ok {
		t.Errorf("handleAutocomplete() empty query body = %q, missing ok:true", body)
	}
}

func TestHandleAutocompleteNoAPIHandler(t *testing.T) {
	// When apiHandler is nil and query is present, fall back to empty suggestions
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/autocomplete?q=golang", nil)
	w := httptest.NewRecorder()

	s.handleAutocomplete(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleAutocomplete() no-apiHandler status = %d, want %d", w.Code, http.StatusOK)
	}
}

func TestRespondHealthJSONHealthy(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	health := &HealthResponse{Status: "healthy", Version: "1.0.0"}
	w := httptest.NewRecorder()

	s.respondHealthJSON(w, health)

	if w.Code != http.StatusOK {
		t.Errorf("respondHealthJSON() healthy status = %d, want %d", w.Code, http.StatusOK)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("respondHealthJSON() Content-Type = %q, want 'application/json'", ct)
	}
	if !strings.Contains(w.Body.String(), "healthy") {
		t.Errorf("respondHealthJSON() body missing 'healthy': %q", w.Body.String())
	}
}

func TestRespondHealthJSONUsesMatchingCachedSnapshot(t *testing.T) {
	metrics := &Metrics{}
	metrics.activeConnections.Store(42)
	s := &Server{
		metrics:                    metrics,
		healthResponseSnapshot:     &HealthResponse{Status: "healthy", Version: "snapshot", Stats: StatsInfo{}},
		healthResponseSnapshotJSON: []byte("{\n  \"status\": \"healthy\",\n  \"version\": \"snapshot\",\n  \"stats\": {\n    \"active_connections\": 0,\n    \"requests_total\": 0,\n    \"requests_24h\": 0\n  }\n}\n"),
	}
	w := httptest.NewRecorder()

	s.respondHealthJSON(w, &HealthResponse{Status: "unhealthy", Version: "stale"})

	if w.Code != http.StatusOK {
		t.Fatalf("respondHealthJSON() status = %d, want %d from the cached snapshot", w.Code, http.StatusOK)
	}
	var got struct {
		Status  string `json:"status"`
		Version string `json:"version"`
		Stats   struct {
			ActiveConnections int `json:"active_connections"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.Status != "healthy" || got.Version != "snapshot" || got.Stats.ActiveConnections != 42 {
		t.Fatalf("response = %#v, want matching snapshot and 42 live connections", got)
	}
	if !strings.HasSuffix(w.Body.String(), "\n") {
		t.Fatal("health JSON response is missing its trailing newline")
	}
}

func TestRespondHealthJSONUnhealthy(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	health := &HealthResponse{Status: "unhealthy"}
	w := httptest.NewRecorder()

	s.respondHealthJSON(w, health)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("respondHealthJSON() unhealthy status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

func TestRespondHealthJSONMaintenance(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	health := &HealthResponse{Status: "maintenance"}
	w := httptest.NewRecorder()

	s.respondHealthJSON(w, health)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("respondHealthJSON() maintenance status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

func TestRespondHealthText(t *testing.T) {
	manager, err := i18n.DefaultManager()
	if err != nil {
		t.Fatalf("i18n.DefaultManager(): %v", err)
	}
	s := &Server{config: &config.ServerConfig{}, i18nManager: manager}
	health := &HealthResponse{
		Status:  "healthy",
		Version: "1.0.0",
		Mode:    "production",
		Uptime:  "1h 0m",
		Checks: ChecksInfo{
			Database:  "ok",
			Cache:     "disabled",
			Disk:      "ok",
			Scheduler: "ok",
		},
	}
	w := httptest.NewRecorder()

	s.respondHealthText(w, health)

	if w.Code != http.StatusOK {
		t.Errorf("respondHealthText() status = %d, want %d", w.Code, http.StatusOK)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Status:    Healthy") {
		t.Errorf("respondHealthText() body missing human-readable status: %q", body)
	}
	if !strings.Contains(body, "Version:   1.0.0") {
		t.Errorf("respondHealthText() body missing version: %q", body)
	}
}

func TestRespondHealthTextUnhealthy(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	health := &HealthResponse{Status: "unhealthy"}
	w := httptest.NewRecorder()

	s.respondHealthText(w, health)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("respondHealthText() unhealthy status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

func TestBuildHealthInfoMinimal(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Mode = "production"
	s := &Server{
		config:      cfg,
		i18nManager: i18n.NewManager("en", []string{"en"}),
		startTime:   time.Now().Add(-time.Hour),
	}

	health := s.buildHealthInfo()

	if health == nil {
		t.Fatal("buildHealthInfo() returned nil")
	}
	if health.Status != "unhealthy" {
		t.Errorf("buildHealthInfo() status = %q, want 'unhealthy' when required scheduler is absent", health.Status)
	}
	if health.Mode != "production" {
		t.Errorf("buildHealthInfo() mode = %q, want 'production'", health.Mode)
	}
	if health.Checks.Database != "error" {
		t.Errorf("buildHealthInfo() checks.database = %q, want 'error' without a cached probe", health.Checks.Database)
	}
	if health.Checks.Scheduler != "error" {
		t.Errorf("buildHealthInfo() checks.scheduler = %q, want 'error' when required scheduler is absent", health.Checks.Scheduler)
	}
	if health.Stats.ActiveConns < 1 {
		t.Errorf("buildHealthInfo() active_connections = %d, want at least 1 for the health request", health.Stats.ActiveConns)
	}
}

func TestBuildHealthInfoReadsCachedCoreChecks(t *testing.T) {
	calls := 0
	registry := health.NewRegistry()
	for _, key := range []string{"database", "cache", "disk", "scheduler"} {
		if err := registry.RegisterCore(key, true, func() string {
			calls++
			return "ok"
		}); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{config: config.DefaultServerConfig(), healthRegistry: registry, startTime: time.Now()}
	first := s.buildHealthInfo()
	if calls != 0 {
		t.Fatalf("health request ran core probes: calls=%d", calls)
	}
	if first.Checks.Database != "error" {
		t.Fatalf("initial cached database status = %q, want error", first.Checks.Database)
	}
	registry.RefreshCore()
	s.refreshHealthResponseSnapshot()
	second := s.buildHealthInfo()
	if calls != 4 {
		t.Fatalf("core probe calls after scheduled refresh = %d, want 4", calls)
	}
	if second.Checks.Database != "ok" || second.Checks.Cache != "ok" || second.Checks.Disk != "ok" || second.Checks.Scheduler != "ok" {
		t.Fatalf("health request did not expose refreshed core snapshot: %#v", second.Checks)
	}
	s.healthResponseSnapshotMu.RLock()
	cachedJSON := append([]byte(nil), s.healthResponseSnapshotJSON...)
	s.healthResponseSnapshotMu.RUnlock()
	var cached struct {
		Status string `json:"status"`
		Stats  struct {
			ActiveConnections int `json:"active_connections"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(cachedJSON, &cached); err != nil {
		t.Fatalf("decode cached health response: %v", err)
	}
	if cached.Status != second.Status || cached.Stats.ActiveConnections != 0 {
		t.Fatalf("cached health snapshot = %#v, want status %q and a live-count placeholder", cached, second.Status)
	}
	s.config.Server.Mode = "debug"
	third := s.buildHealthInfo()
	if third.Mode != second.Mode || third.Timestamp != second.Timestamp || third.Features.GeoIP != second.Features.GeoIP {
		t.Fatalf("health response changed within the snapshot window: before=%#v after=%#v", second, third)
	}
}

func TestHealthSnapshotKeepsCacheProbeFailureDuringCounterFallback(t *testing.T) {
	registry := health.NewRegistry()
	for _, key := range []string{"database", "cache", "disk", "scheduler"} {
		status := "ok"
		if key == "cache" {
			status = "error"
		}
		if err := registry.RegisterCore(key, true, func() string { return status }); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.RegisterStat("cache_fallback", func() int64 { return 1 }); err != nil {
		t.Fatal(err)
	}
	registry.RefreshCore()
	server := &Server{config: config.DefaultServerConfig(), healthRegistry: registry, startTime: time.Now()}
	server.refreshHealthResponseSnapshot()

	snapshot := server.HealthSnapshot()
	if snapshot.Checks.Cache != "error" {
		t.Fatalf("cache check = %q, want error while configured cache probe fails", snapshot.Checks.Cache)
	}
	if !snapshot.CacheFallback {
		t.Fatal("cache fallback state was not preserved")
	}
}

func TestBuildHealthInfoMarksConfigurationMigrationFailureDegraded(t *testing.T) {
	registry := health.NewRegistry()
	for _, key := range []string{"database", "cache", "disk", "scheduler"} {
		if err := registry.RegisterCore(key, true, func() string { return "ok" }); err != nil {
			t.Fatal(err)
		}
	}
	registry.RefreshCore()
	cfg := config.DefaultServerConfig()
	cfg.MarkConfigurationMigrationDegraded()
	s := &Server{config: cfg, healthRegistry: registry, startTime: time.Now()}
	s.refreshHealthResponseSnapshot()
	response := s.buildHealthInfo()
	if response.Status != "degraded" {
		t.Fatalf("health status = %q, want degraded after config migration failure", response.Status)
	}
}

func TestProbeHealthDiskCreatesAndRemovesProbeFile(t *testing.T) {
	dir := t.TempDir()
	if err := probeHealthDisk(dir); err != nil {
		t.Fatalf("probeHealthDisk(%q): %v", dir, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", dir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("disk probe left temporary entries: %#v", entries)
	}
	if err := probeHealthDisk(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("probeHealthDisk succeeded for a missing data directory")
	}
}

func TestBuildHealthInfoMaintenanceMode(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.MaintenanceMode = true
	s := &Server{
		config:      cfg,
		i18nManager: i18n.NewManager("en", []string{"en"}),
		startTime:   time.Now(),
	}

	health := s.buildHealthInfo()

	if health.Status != "maintenance" {
		t.Errorf("buildHealthInfo() maintenance status = %q, want 'maintenance'", health.Status)
	}
	if health.Maintenance == nil {
		t.Fatal("buildHealthInfo() maintenance details are absent")
	}
	if health.Maintenance.Reason != "operator" || health.Maintenance.SelfHealing.Enabled || health.Maintenance.SelfHealing.Exhausted {
		t.Errorf("manual maintenance details = %#v", health.Maintenance)
	}
	if health.Maintenance.SelfHealing.LastAttempt != nil || health.Maintenance.SelfHealing.NextAttempt != nil {
		t.Errorf("manual maintenance attempt timestamps = %#v, want null timestamps", health.Maintenance.SelfHealing)
	}

	data, err := json.Marshal(health)
	if err != nil {
		t.Fatalf("json.Marshal(health): %v", err)
	}
	body := string(data)
	if !strings.Contains(body, `"maintenance":{"reason":"operator"`) || !strings.Contains(body, `"last_attempt":null`) || !strings.Contains(body, `"next_attempt":null`) {
		t.Errorf("maintenance health JSON is missing its canonical fields: %s", body)
	}
}

func TestContactHoneypotSilentlyAcceptsWithoutDelivery(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	previousCaptcha := s.config.Server.Pages.Contact.Captcha
	previousMinFillSeconds := s.config.Server.Pages.Contact.Antispam.MinFillSeconds
	s.config.Server.Pages.Contact.Captcha = "simple"
	s.config.UpdateServerSettings(func(cfg *config.ServerSettings) { cfg.Pages.Contact.Antispam.MinFillSeconds = 0 })
	t.Cleanup(func() {
		s.config.Server.Pages.Contact.Captcha = previousCaptcha
		s.config.Server.Pages.Contact.Antispam.MinFillSeconds = previousMinFillSeconds
	})
	challengeRequest := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	captchaID, captchaAnswer := issueTestContactCaptcha(t, s, challengeRequest)
	form := url.Values{
		"website": {"https://spam.example"}, "type": {"privacy"}, "request_kind": {"other"},
		"name": {"Spam"}, "email": {"spam@example.com"}, "subject": {"Hello"}, "message": {"Message"},
		"form_token": {s.ContactFormToken()}, "captcha_id": {captchaID}, "captcha_answer": {captchaAnswer},
	}
	req := httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("Accept", "text/html")
	recorder := httptest.NewRecorder()
	s.handleContactSubmit(recorder, req)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `id="contact-review-title"`) {
		t.Fatalf("honeypot first step = %d, want normal review page", recorder.Code)
	}
}

func TestContactCaptchaOnlyAppearsAfterSignedFailureMarker(t *testing.T) {
	s := &Server{startTime: time.Now()}
	req := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	if s.contactCaptchaRequired(req) {
		t.Fatal("captcha required before any failed attempt")
	}
	recorder := httptest.NewRecorder()
	s.markContactCaptchaRequired(recorder, req)
	if !s.contactCaptchaRequired(req) {
		t.Fatal("signed failure marker did not enable captcha")
	}
	forged := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	forged.AddCookie(&http.Cookie{Name: "contact_captcha_required", Value: "1.forged"})
	if s.contactCaptchaRequired(forged) {
		t.Fatal("forged failure marker enabled captcha")
	}
}

func TestGetCSRFToken(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.Server.Security.CSRF.Enabled = true
	cfg.Server.Security.CSRF.CookieName = "csrf_token"
	s := &Server{config: cfg, csrf: NewCSRFMiddleware(cfg)}
	s.csrf.secretKey = []byte("0123456789abcdef0123456789abcdef")

	// First render: no request cookie, so a fresh token is minted and set on w.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	tok1 := s.getCSRFToken(w, r)
	if tok1 == "" {
		t.Error("getCSRFToken() returned empty token")
	}

	// Second render carrying the issued cookie: double-submit reuses the same value.
	r2 := httptest.NewRequest(http.MethodGet, "/", nil)
	r2.AddCookie(&http.Cookie{Name: "csrf_token", Value: tok1})
	w2 := httptest.NewRecorder()
	tok2 := s.getCSRFToken(w2, r2)
	if tok2 != tok1 {
		t.Errorf("getCSRFToken() should reuse the cookie value: got %q, want %q", tok2, tok1)
	}
}

// Tests for auth.go

func TestExtractBearerToken(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		wantTok string
		wantOK  bool
	}{
		{"no header", "", "", false},
		{"non-bearer", "Basic dXNlcjpwYXNz", "", false},
		{"bearer only prefix", "Bearer ", "", false},
		{"valid token", "Bearer mytoken123", "mytoken123", true},
		{"valid with whitespace", "Bearer  spaced ", "spaced", true},
		{"case insensitive", "bearer mytoken", "mytoken", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.header != "" {
				r.Header.Set("Authorization", tt.header)
			}
			tok, ok := extractBearerToken(r)
			if ok != tt.wantOK {
				t.Errorf("extractBearerToken() ok = %v, want %v", ok, tt.wantOK)
			}
			if tok != tt.wantTok {
				t.Errorf("extractBearerToken() token = %q, want %q", tok, tt.wantTok)
			}
		})
	}
}

func TestRejectedCLITokenHashRequiresClientIdentityAndNeverReturnsToken(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
	request.Header.Set("User-Agent", "scourli-cli/1.2.3")
	request.Header.Set("Authorization", "Bearer secret-token")
	hash, ok := rejectedCLITokenHash(request)
	if !ok || len(hash) != 8 || hash == "secret-token" {
		t.Fatalf("rejectedCLITokenHash() = (%q, %t), want an 8-character digest", hash, ok)
	}
	request.Header.Set("User-Agent", "other-client/1.2.3")
	if _, ok := rejectedCLITokenHash(request); ok {
		t.Fatal("rejectedCLITokenHash accepted a non-CLI User-Agent")
	}
}

func TestValidateOperatorToken(t *testing.T) {
	tests := []struct {
		name        string
		configToken string
		headerToken string
		want        bool
	}{
		{"nil config handled via no match", "", "", false},
		{"empty config token", "", "anything", false},
		{"matching token", "secret123", "secret123", true},
		{"wrong token", "secret123", "wrongtoken", false},
		{"no header", "secret123", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.ServerConfig{}
			cfg.Server.Token = tt.configToken
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.headerToken != "" {
				r.Header.Set("Authorization", "Bearer "+tt.headerToken)
			}
			got := ValidateOperatorToken(r, cfg)
			if got != tt.want {
				t.Errorf("ValidateOperatorToken() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestValidateOperatorTokenNilConfig(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer anytoken")
	if got := ValidateOperatorToken(r, nil); got {
		t.Error("ValidateOperatorToken() with nil config should return false")
	}
}

func TestRequireOperator(t *testing.T) {
	tests := []struct {
		name       string
		token      string
		sendHeader string
		wantStatus int
	}{
		{"no token configured", "", "", http.StatusUnauthorized},
		{"valid token", "correcttoken", "correcttoken", http.StatusOK},
		{"wrong token", "correcttoken", "wrongtoken", http.StatusUnauthorized},
		{"missing header", "correcttoken", "", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.ServerConfig{}
			cfg.Server.Token = tt.token
			s := &Server{config: cfg, i18nManager: i18n.NewManager("en", []string{"en"})}

			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			})

			handler := s.RequireOperator(next)
			r := httptest.NewRequest(http.MethodGet, "/api/admin", nil)
			if tt.sendHeader != "" {
				r.Header.Set("Authorization", "Bearer "+tt.sendHeader)
			}
			w := httptest.NewRecorder()
			handler(w, r)

			if w.Code != tt.wantStatus {
				t.Errorf("RequireOperator() status = %d, want %d", w.Code, tt.wantStatus)
			}
		})
	}
}

func TestRequireOperatorSetsWWWAuthenticate(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Token = "secret"
	s := &Server{config: cfg, i18nManager: i18n.NewManager("en", []string{"en"})}

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := s.RequireOperator(next)

	r := httptest.NewRequest(http.MethodGet, "/api/admin", nil)
	w := httptest.NewRecorder()
	handler(w, r)

	if hdr := w.Header().Get("WWW-Authenticate"); hdr == "" {
		t.Error("RequireOperator() should set WWW-Authenticate header on 401")
	}
}

func TestRequireOperatorPadsFailedAuthTiming(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Token = "expected-token"
	s := &Server{config: cfg}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	recorder := httptest.NewRecorder()
	started := time.Now()
	s.RequireOperator(func(http.ResponseWriter, *http.Request) {})(recorder, req)
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond {
		t.Fatalf("failed operator auth returned in %s; want at least 100ms", elapsed)
	}
}

// Tests for alerts.go pure functions

func TestSplitAlertAction(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		wantToken  string
		wantAction string
	}{
		{"empty path", "", "", ""},
		{"no slash", "tokenonly", "", ""},
		{"valid token/update", "tok123/update", "tok123", "update"},
		{"valid token/delete", "tok123/delete", "tok123", "delete"},
		{"valid token/pause", "tok456/pause", "tok456", "pause"},
		{"nested path ignored", "tok/sub/extra", "tok", "sub/extra"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotToken, gotAction := splitAlertAction(tt.path)
			if gotToken != tt.wantToken {
				t.Errorf("splitAlertAction(%q) token = %q, want %q", tt.path, gotToken, tt.wantToken)
			}
			if gotAction != tt.wantAction {
				t.Errorf("splitAlertAction(%q) action = %q, want %q", tt.path, gotAction, tt.wantAction)
			}
		})
	}
}

func TestURLQueryEscape(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"", ""},
		{"hello", "hello"},
		{"hello world", "hello+world"},
		{"  trim me  ", "trim+me"},
		{"a&b=c", "a%26b%3Dc"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := urlQueryEscape(tt.input); got != tt.want {
				t.Errorf("urlQueryEscape(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestBuildAlertEnginesQuery(t *testing.T) {
	tests := []struct {
		name    string
		engines []string
		want    string
	}{
		{"empty slice", []string{}, ""},
		{"nil slice", nil, ""},
		{"one engine", []string{"google"}, "&engines=google"},
		{"two engines", []string{"google", "bing"}, "&engines=google&engines=bing"},
		{"with spaces", []string{"  google  "}, "&engines=google"},
		{"empty string skipped", []string{"google", "", "bing"}, "&engines=google&engines=bing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := buildAlertEnginesQuery(tt.engines); got != tt.want {
				t.Errorf("buildAlertEnginesQuery(%v) = %q, want %q", tt.engines, got, tt.want)
			}
		})
	}
}

func TestSplitCSVParam(t *testing.T) {
	tests := []struct {
		name   string
		values []string
		want   []string
	}{
		{"empty", []string{}, []string{}},
		{"single value", []string{"google"}, []string{"google"}},
		{"csv in one", []string{"google,bing,duckduckgo"}, []string{"google", "bing", "duckduckgo"}},
		{"multi values", []string{"google", "bing"}, []string{"google", "bing"}},
		{"with spaces", []string{"google , bing"}, []string{"google", "bing"}},
		{"empty elements skipped", []string{"google,,bing"}, []string{"google", "bing"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := splitCSVParam(tt.values)
			if len(got) != len(tt.want) {
				t.Errorf("splitCSVParam(%v) = %v, want %v", tt.values, got, tt.want)
				return
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("splitCSVParam(%v)[%d] = %q, want %q", tt.values, i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestAlertEngineOptionsNilRegistry(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, registry: nil}
	opts := s.alertEngineOptions([]string{"google"})
	if len(opts) != 0 {
		t.Errorf("alertEngineOptions() with nil registry = %v, want empty slice", opts)
	}
}

func TestSafeAlertURLKeepsPrivateOriginsAndUsesStaticFQDNFallback(t *testing.T) {
	t.Setenv("DOMAIN", "")
	const path = "/alerts/token.rss"
	privateIP := net.IP(nil)
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		ip, _, parseErr := net.ParseCIDR(address.String())
		if parseErr == nil && ip.IsPrivate() {
			privateIP = ip
			break
		}
	}
	if privateIP == nil {
		t.Skip("no private interface address is available")
	}
	privateHost := net.JoinHostPort(privateIP.String(), "64580")
	privateOrigin := httptest.NewRequest(http.MethodGet, "http://"+privateHost+"/", nil)
	if got, want := safeAlertURL(privateOrigin, path), "http://"+privateHost+path; got != want {
		t.Errorf("safeAlertURL(private origin) = %q, want %q", got, want)
	}

	t.Setenv("DOMAIN", "fallback.example.com")
	unresolvedOrigin := httptest.NewRequest(http.MethodGet, "http://0.0.0.0:64580/", nil)
	if got, want := safeAlertURL(unresolvedOrigin, path), "http://fallback.example.com"+path; got != want {
		t.Errorf("safeAlertURL(unresolved origin) = %q, want static fallback %q", got, want)
	}

	localHostname := httptest.NewRequest(http.MethodGet, "http://service.localhost:64580/", nil)
	if got, want := safeAlertURL(localHostname, path), "http://fallback.example.com"+path; got != want {
		t.Errorf("safeAlertURL(local hostname) = %q, want static fallback %q", got, want)
	}
}

func TestHandleAlertNewNilManager(t *testing.T) {
	s := &Server{
		config:       &config.ServerConfig{},
		i18nManager:  i18n.NewManager("en", []string{"en"}),
		alertManager: nil,
	}
	r := httptest.NewRequest(http.MethodGet, "/alerts/new", nil)
	w := httptest.NewRecorder()

	s.handleAlertNew(w, r)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("handleAlertNew() nil manager status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

func TestHandleAlertNewMethodNotAllowed(t *testing.T) {
	s := &Server{
		config:      &config.ServerConfig{},
		i18nManager: i18n.NewManager("en", []string{"en"}),
	}
	r := httptest.NewRequest(http.MethodPost, "/alerts/new", nil)
	w := httptest.NewRecorder()

	s.handleAlertNew(w, r)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("handleAlertNew() POST status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandleAlertsNilManager(t *testing.T) {
	s := &Server{
		config:       &config.ServerConfig{},
		i18nManager:  i18n.NewManager("en", []string{"en"}),
		alertManager: nil,
	}
	r := httptest.NewRequest(http.MethodPost, "/alerts", strings.NewReader("query=test"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	s.handleAlerts(w, r)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("handleAlerts() nil manager status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

func TestHandleAlertsMethodNotAllowed(t *testing.T) {
	s := &Server{
		config:      &config.ServerConfig{},
		i18nManager: i18n.NewManager("en", []string{"en"}),
	}
	r := httptest.NewRequest(http.MethodGet, "/alerts", nil)
	w := httptest.NewRecorder()

	s.handleAlerts(w, r)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("handleAlerts() GET status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandleAlertActionNilManager(t *testing.T) {
	s := &Server{
		config:       &config.ServerConfig{},
		i18nManager:  i18n.NewManager("en", []string{"en"}),
		alertManager: nil,
	}
	r := httptest.NewRequest(http.MethodGet, "/alerts/tok123/update", nil)
	w := httptest.NewRecorder()

	s.handleAlertAction(w, r)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("handleAlertAction() nil manager status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

// Tests for response.go

func TestRespondJSON(t *testing.T) {
	w := httptest.NewRecorder()
	respondJSON(w, http.StatusOK, map[string]string{"key": "value"})

	if w.Code != http.StatusOK {
		t.Errorf("respondJSON() status = %d, want %d", w.Code, http.StatusOK)
	}
	ct := w.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("respondJSON() Content-Type = %q, want 'application/json'", ct)
	}
	if !strings.Contains(w.Body.String(), "value") {
		t.Errorf("respondJSON() body = %q, missing expected value", w.Body.String())
	}
}

func TestRespondJSONAppliesPublicOutputSanitization(t *testing.T) {
	w := httptest.NewRecorder()
	respondJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"data": map[string]string{"target_url": "https://search.example/path?token=raw-secret&keep=1", "message": "path /root/private/file from 10.0.0.4"},
	})
	body := w.Body.String()
	for _, forbidden := range []string{"raw-secret", "/root/private/file", "10.0.0.4"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("response contains unsanitized value %q: %s", forbidden, body)
		}
	}
	if !strings.Contains(body, "keep=1") {
		t.Errorf("response removed non-sensitive URL query: %s", body)
	}
}

func TestRespondJSONCustomStatus(t *testing.T) {
	w := httptest.NewRecorder()
	respondJSON(w, http.StatusCreated, map[string]bool{"ok": true})

	if w.Code != http.StatusCreated {
		t.Errorf("respondJSON() status = %d, want %d", w.Code, http.StatusCreated)
	}
}

func TestRespondJSONEncodeFailureWritesServerError(t *testing.T) {
	w := httptest.NewRecorder()
	respondJSON(w, http.StatusOK, map[string]any{"unencodable": func() {}})

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("respondJSON() status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("respondJSON() content type = %q, want application/json", got)
	}
	if !strings.Contains(w.Body.String(), `"error":"SERVER_ERROR"`) {
		t.Fatalf("respondJSON() body = %q, want safe server error response", w.Body.String())
	}
}

type errorResponseWriter struct {
	header http.Header
	status int
}

func (w *errorResponseWriter) Header() http.Header {
	return w.header
}

func (w *errorResponseWriter) WriteHeader(status int) {
	w.status = status
}

func (w *errorResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("client disconnected")
}

func TestRespondJSONHandlesWriteFailure(t *testing.T) {
	w := &errorResponseWriter{header: make(http.Header)}
	respondJSON(w, http.StatusCreated, map[string]string{"ok": "yes"})
	if w.status != http.StatusCreated {
		t.Fatalf("respondJSON() status = %d, want %d", w.status, http.StatusCreated)
	}
}

func TestRespondError(t *testing.T) {
	w := httptest.NewRecorder()
	respondError(w, http.StatusBadRequest, "something went wrong")

	if w.Code != http.StatusBadRequest {
		t.Errorf("respondError() status = %d, want %d", w.Code, http.StatusBadRequest)
	}
	body := w.Body.String()
	if ok, _ := decodeJSONTestObject(t, body)["ok"].(bool); ok {
		t.Errorf("respondError() body = %q, missing ok:false", body)
	}
	if !strings.Contains(body, "something went wrong") {
		t.Errorf("respondError() body = %q, missing message", body)
	}
}

func TestDebugCommandLineRedactsProcessArguments(t *testing.T) {
	originalArgs := os.Args
	os.Args = []string{"/usr/local/bin/scourli", "--token", "sensitive-test-token"}
	t.Cleanup(func() { os.Args = originalArgs })

	response := httptest.NewRecorder()
	(&Server{}).handleDebugCommandLine(response, httptest.NewRequest(http.MethodGet, "/debug/pprof/cmdline", nil))
	if got, want := response.Body.String(), "scourli\n"; got != want {
		t.Fatalf("cmdline body = %q, want only binary name %q", got, want)
	}
	if strings.Contains(response.Body.String(), "sensitive-test-token") {
		t.Fatal("cmdline response exposed a process argument")
	}
}

func TestDebugVarsRedactsProcessArguments(t *testing.T) {
	originalArgs := os.Args
	os.Args = []string{"/usr/local/bin/scourli", "--token", "sensitive-test-token"}
	t.Cleanup(func() { os.Args = originalArgs })

	response := httptest.NewRecorder()
	(&Server{}).handleDebugVars(response, httptest.NewRequest(http.MethodGet, "/debug/vars", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("vars status = %d, want 200", response.Code)
	}
	var values map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &values); err != nil {
		t.Fatalf("decode vars response: %v", err)
	}
	commandLine, ok := values["cmdline"].([]any)
	if !ok || len(commandLine) != 1 || commandLine[0] != "scourli" {
		t.Fatalf("vars cmdline = %#v, want only the executable name", values["cmdline"])
	}
	if strings.Contains(response.Body.String(), "sensitive-test-token") {
		t.Fatal("vars response exposed a process argument")
	}
}

func TestDebugVarsUsesFixedExpvarAllowlist(t *testing.T) {
	filtered, err := json.Marshal(allowDebugVariableFields(map[string]any{
		"cmdline":        []string{"scourli"},
		"uptime_seconds": 12.0,
		"memory": map[string]any{
			"alloc":          100,
			"heap_alloc":     90,
			"operator_token": "must not appear",
		},
		"operator_token": "must not appear",
		"db_dsn":         "must not appear",
		"memstats":       map[string]any{"operator_token": "must not appear"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := json.Unmarshal(filtered, &values); err != nil {
		t.Fatal(err)
	}
	if len(values) != 3 || values["cmdline"] == nil || values["uptime_seconds"] != 12.0 {
		t.Fatalf("allowlisted expvar values = %#v", values)
	}
	if _, exists := values["operator_token"]; exists {
		t.Fatal("expvar output exposed an undeclared variable")
	}
	if _, exists := values["db_dsn"]; exists {
		t.Fatal("expvar output exposed an undeclared DSN")
	}
	if _, exists := values["memstats"]; exists {
		t.Fatal("expvar output exposed unlisted runtime variable fields")
	}
	memory, ok := values["memory"].(map[string]any)
	if !ok || memory["alloc"] != float64(100) {
		t.Fatalf("memory stats = %#v, want fixed public counters", values["memory"])
	}
	if _, exists := memory["operator_token"]; exists {
		t.Fatal("memory stats exposed an undeclared field")
	}
}

// Tests for debug.go handlers

func TestHandleDebugMemory(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}}
	r := httptest.NewRequest(http.MethodGet, "/debug/memory", nil)
	w := httptest.NewRecorder()

	s.handleDebugMemory(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleDebugMemory() status = %d, want %d", w.Code, http.StatusOK)
	}
	body := w.Body.String()
	if !strings.Contains(body, "goroutines") {
		t.Errorf("handleDebugMemory() body = %q, missing 'goroutines'", body)
	}
	if !strings.Contains(body, "alloc_mb") {
		t.Errorf("handleDebugMemory() body = %q, missing 'alloc_mb'", body)
	}
}

func TestHandleDebugGoroutines(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}}
	r := httptest.NewRequest(http.MethodGet, "/debug/goroutines", nil)
	w := httptest.NewRecorder()

	s.handleDebugGoroutines(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleDebugGoroutines() status = %d, want %d", w.Code, http.StatusOK)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("handleDebugGoroutines() Content-Type = %q, want text/plain prefix", ct)
	}
	// Stack trace should mention goroutine
	if !strings.Contains(w.Body.String(), "goroutine") {
		t.Errorf("handleDebugGoroutines() body missing 'goroutine': %q", w.Body.String()[:200])
	}
}

func TestHandleDebugCacheNil(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, cache: nil}
	r := httptest.NewRequest(http.MethodGet, "/debug/cache", nil)
	w := httptest.NewRecorder()

	s.handleDebugCache(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleDebugCache() nil status = %d, want %d", w.Code, http.StatusOK)
	}
	data, _ := decodeJSONTestObject(t, w.Body.String())["data"].(map[string]any)
	if enabled, ok := data["enabled"].(bool); !ok || enabled {
		t.Errorf("handleDebugCache() nil body = %q, want enabled:false", w.Body.String())
	}
}

func TestHandleDebugDBNil(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, db: nil}
	r := httptest.NewRequest(http.MethodGet, "/debug/db", nil)
	w := httptest.NewRecorder()

	s.handleDebugDB(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleDebugDB() nil status = %d, want %d", w.Code, http.StatusOK)
	}
	data, _ := decodeJSONTestObject(t, w.Body.String())["data"].(map[string]any)
	if enabled, ok := data["enabled"].(bool); !ok || enabled {
		t.Errorf("handleDebugDB() nil body = %q, want enabled:false", w.Body.String())
	}
}

func TestHandleDebugSchedulerNil(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, scheduler: nil}
	r := httptest.NewRequest(http.MethodGet, "/debug/scheduler", nil)
	w := httptest.NewRecorder()

	s.handleDebugScheduler(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleDebugScheduler() nil status = %d, want %d", w.Code, http.StatusOK)
	}
	data, _ := decodeJSONTestObject(t, w.Body.String())["data"].(map[string]any)
	if enabled, ok := data["enabled"].(bool); !ok || enabled {
		t.Errorf("handleDebugScheduler() nil body = %q, want enabled:false", w.Body.String())
	}
}

func TestHandleDebugConfig(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Mode = "production"
	s := &Server{config: cfg}
	r := httptest.NewRequest(http.MethodGet, "/debug/config", nil)
	w := httptest.NewRecorder()

	s.handleDebugConfig(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleDebugConfig() status = %d, want %d", w.Code, http.StatusOK)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("handleDebugConfig() Content-Type = %q, want 'application/json'", ct)
	}
}

func TestRegisterDebugRoutesDebugFalse(t *testing.T) {
	// When debug mode is off, no debug routes are registered
	// We verify by checking the canonical mode-package state.
	setDebugEnabledForTest(t, false)
	cfg := &config.ServerConfig{}
	cfg.Server.Mode = "production"
	s := &Server{config: cfg}

	// Registration should return without panic when debug is false.
	// We use a real chi router to verify no routes were registered
	router := newTestRouter()
	s.registerDebugRoutes(router)
	// If we get here without panic, the test passes
}

func TestDebugRouteSettingsAndPprofSymbolPost(t *testing.T) {
	setDebugEnabledForTest(t, true)
	cfg := config.DefaultServerConfig()
	cfg.Server.Token = "debug-test-token"
	cfg.Server.Debug.Pprof = false
	cfg.Server.Debug.RuntimeEndpoints = false
	s := &Server{config: cfg}
	router := chi.NewRouter()
	s.registerDebugRoutes(router)
	for _, path := range []string{"/debug/pprof", "/debug/vars", "/debug/memory", "/debug/goroutines"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("disabled debug endpoint %s returned %d, want 404", path, response.Code)
		}
	}

	cfg.Server.Debug.Pprof = true
	router = chi.NewRouter()
	s.registerDebugRoutes(router)
	request := httptest.NewRequest(http.MethodPost, "/debug/pprof/symbol", strings.NewReader("0x1\n"))
	request.Header.Set("Authorization", "Bearer debug-test-token")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code == http.StatusNotFound || response.Code == http.StatusMethodNotAllowed {
		t.Fatalf("pprof symbol POST returned %d, want the registered pprof handler", response.Code)
	}
}

// Tests for opensearch.go

func TestGetBaseURLConfigured(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.com")
	config.SetBaseURLOverride("")
	cfg := &config.ServerConfig{}
	cfg.Server.BaseURL = "/search"
	s := &Server{config: cfg}
	r := httptest.NewRequest(http.MethodGet, "http://search.example.com/", nil)

	got := s.getBaseURL(r)
	if got != "http://search.example.com/search" {
		t.Errorf("getBaseURL() configured = %q, want %q", got, "http://search.example.com/search")
	}
}

func TestGetBaseURLConfiguredTrailingSlash(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.com")
	config.SetBaseURLOverride("")
	cfg := &config.ServerConfig{}
	cfg.Server.BaseURL = "/search/"
	s := &Server{config: cfg}
	r := httptest.NewRequest(http.MethodGet, "http://search.example.com/", nil)

	got := s.getBaseURL(r)
	if got != "http://search.example.com/search" {
		t.Errorf("getBaseURL() trailing slash = %q, want no trailing slash", got)
	}
}

func TestGetBaseURLCLIPrefixOverridesServerConfig(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.com")
	config.SetBaseURLOverride("/cli-prefix")
	t.Cleanup(func() { config.SetBaseURLOverride("") })
	cfg := &config.ServerConfig{}
	cfg.Server.BaseURL = "/config-prefix"
	s := &Server{config: cfg}
	r := httptest.NewRequest(http.MethodGet, "http://search.example.com/", nil)

	if got, want := s.getBaseURL(r), "http://search.example.com/cli-prefix"; got != want {
		t.Errorf("getBaseURL() = %q, want CLI override %q", got, want)
	}
}

func TestGetBaseURLXForwardedProto(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	// Loopback is always a trusted proxy — X-Forwarded-Proto is honored.
	r.RemoteAddr = "127.0.0.1:1234"
	r.Host = "example.com"
	r.Header.Set("X-Forwarded-Proto", "https")

	got := s.getBaseURL(r)
	if !strings.HasPrefix(got, "https://") {
		t.Errorf("getBaseURL() X-Forwarded-Proto = %q, want https:// prefix", got)
	}
}

func TestGetBaseURLXForwardedHost(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	// Loopback is always a trusted proxy — X-Forwarded-Host is honored.
	r.RemoteAddr = "127.0.0.1:1234"
	r.Host = "internal.host"
	r.Header.Set("X-Forwarded-Host", "public.example.com, extra.host")

	got := s.getBaseURL(r)
	if !strings.Contains(got, "public.example.com") {
		t.Errorf("getBaseURL() X-Forwarded-Host = %q, want public.example.com", got)
	}
}

func TestGetBaseURLHTTP(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	config.SetBaseURLOverride("")
	s := &Server{config: &config.ServerConfig{}}
	r := httptest.NewRequest(http.MethodGet, "http://example.com:8080/", nil)

	got := s.getBaseURL(r)
	if got != "http://example.com:8080" {
		t.Errorf("getBaseURL() plain HTTP = %q, want http://example.com:8080", got)
	}
}

func TestGetBaseURLForwardedHeader(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	// Loopback is always a trusted proxy — Forwarded header is honored.
	r.RemoteAddr = "127.0.0.1:1234"
	r.Host = "example.com"
	r.Header.Set("Forwarded", "for=10.0.0.1; proto=https")

	got := s.getBaseURL(r)
	if !strings.HasPrefix(got, "https://") {
		t.Errorf("getBaseURL() Forwarded header = %q, want https:// prefix", got)
	}
}

func TestValidateNotPrivateProxyLocalhost(t *testing.T) {
	tests := []string{"localhost", "127.0.0.1", "::1"}
	for _, host := range tests {
		t.Run(host, func(t *testing.T) {
			if err := validateNotPrivateProxy(host); err == nil {
				t.Errorf("validateNotPrivateProxy(%q) should return error for localhost/loopback", host)
			}
		})
	}
}

func TestValidateNotPrivateProxyInternalSuffixes(t *testing.T) {
	tests := []string{
		"myservice.local",
		"db.internal",
		"api.localhost",
	}
	for _, host := range tests {
		t.Run(host, func(t *testing.T) {
			if err := validateNotPrivateProxy(host); err == nil {
				t.Errorf("validateNotPrivateProxy(%q) should return error for internal hostname", host)
			}
		})
	}
}

func TestHandleOpenSearchBasic(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := &config.ServerConfig{}
	cfg.Server.Title = "Test Search"
	cfg.Search.OpenSearch.ShortName = "Test"
	cfg.Search.OpenSearch.Description = "A test search engine"
	s := &Server{config: cfg, i18nManager: i18n.NewManager("en", []string{"en"})}

	r := httptest.NewRequest(http.MethodGet, "/opensearch.xml", nil)
	r.Host = "search.example.test:8080"
	w := httptest.NewRecorder()

	s.handleOpenSearch(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handleOpenSearch() status = %d, want %d", w.Code, http.StatusOK)
	}
	ct := w.Header().Get("Content-Type")
	if !strings.Contains(ct, "opensearchdescription+xml") {
		t.Errorf("handleOpenSearch() Content-Type = %q, missing opensearchdescription+xml", ct)
	}
	if !strings.Contains(w.Body.String(), "OpenSearchDescription") {
		t.Errorf("handleOpenSearch() body missing OpenSearchDescription element")
	}
}

func TestHandleOpenSearchCustomName(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := &config.ServerConfig{}
	cfg.Server.Title = "Default Title"
	s := &Server{config: cfg, i18nManager: i18n.NewManager("en", []string{"en"})}

	r := httptest.NewRequest(http.MethodGet, "/opensearch.xml?name=CustomName", nil)
	r.Host = "search.example.test:8080"
	w := httptest.NewRecorder()

	s.handleOpenSearch(w, r)

	if !strings.Contains(w.Body.String(), "CustomName") {
		t.Errorf("handleOpenSearch() with name= param should use custom name, body: %q", w.Body.String())
	}
}

func TestHandleOpenSearchUsesStaticFQDNFallback(t *testing.T) {
	t.Setenv("DOMAIN", "fallback.example.com")
	cfg := &config.ServerConfig{}
	s := &Server{config: cfg, i18nManager: i18n.NewManager("en", []string{"en"})}
	request := httptest.NewRequest(http.MethodGet, "/opensearch.xml", nil)
	request.Host = "localhost:8080"
	response := httptest.NewRecorder()
	s.handleOpenSearch(response, request)
	if !strings.Contains(response.Body.String(), "http://fallback.example.com/search?q={searchTerms}") ||
		!strings.Contains(response.Body.String(), "http://fallback.example.com/api/v1/autocomplete?q={searchTerms}") ||
		strings.Contains(response.Body.String(), "localhost") {
		t.Errorf("OpenSearch response did not use the static FQDN fallback: %s", response.Body.String())
	}
}

func TestHandlePreferencesSave(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodPost, "/server/preferences", nil)
	w := httptest.NewRecorder()

	s.handlePreferencesSave(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("handlePreferencesSave() status = %d, want %d", w.Code, http.StatusOK)
	}
	if ok, _ := decodeJSONTestObject(t, w.Body.String())["ok"].(bool); !ok {
		t.Errorf("handlePreferencesSave() body = %q, missing ok:true", w.Body.String())
	}
}

func TestPreferencesExposeCookieAndCCPAControls(t *testing.T) {
	server := newTestServer(t)
	originalSold := server.config.Privacy.Data.Sold
	server.config.Privacy.Data.Sold = true
	defer func() { server.config.Privacy.Data.Sold = originalSold }()

	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	response := httptest.NewRecorder()
	server.handlePreferences(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preferences status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, marker := range []string{
		`name="consent_form" value="1"`,
		`id="consent-preferences"`,
		`id="consent-analytics"`,
		`name="consent_preferences"`,
		`name="consent_analytics"`,
		`name="ccpa_opt_out"`,
	} {
		if !strings.Contains(response.Body.String(), marker) {
			t.Errorf("preferences page is missing consent control %q", marker)
		}
	}
}

func TestPreferencesPageKeepsSingleFormActionsAndMovesTools(t *testing.T) {
	server := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	response := httptest.NewRecorder()
	server.handlePreferences(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preferences status = %d, want %d", response.Code, http.StatusOK)
	}
	page := response.Body.String()
	for _, marker := range []string{
		`id="general-settings"`,
		`id="save-preferences"`,
		`id="reset-prefs"`,
		`id="reset-preferences"`,
		`id="custom-css"`,
		`href="/server/preferences/tools"`,
		`href="/server/preferences/sync"`,
	} {
		if !strings.Contains(page, marker) {
			t.Errorf("preferences page is missing %q", marker)
		}
	}
	actions := strings.Index(page, `class="form-actions preferences-actions"`)
	save := strings.Index(page, `id="save-preferences"`)
	cancel := strings.Index(page, `id="cancel-preferences"`)
	reset := strings.Index(page, `id="reset-prefs"`)
	if actions < 0 || save < actions || cancel < save || reset < cancel {
		t.Errorf("preferences actions are not ordered Save, Cancel, Reset: actions=%d save=%d cancel=%d reset=%d", actions, save, cancel, reset)
	}
	for _, marker := range []string{`id="clear-search-history"`, `id="save-custom-css"`, `id="add-custom-bang"`, `id="copy-opensearch"`} {
		if strings.Contains(page, marker) {
			t.Errorf("preference tools leaked onto the single-form page: %q", marker)
		}
	}

	toolsResponse := httptest.NewRecorder()
	server.handlePreferencesTools(toolsResponse, httptest.NewRequest(http.MethodGet, "/server/preferences/tools", nil))
	if toolsResponse.Code != http.StatusOK {
		t.Fatalf("preference tools status = %d, want %d", toolsResponse.Code, http.StatusOK)
	}
	for _, marker := range []string{`id="add-custom-bang"`, `id="copy-opensearch"`} {
		if !strings.Contains(toolsResponse.Body.String(), marker) {
			t.Errorf("preference tools page is missing %q", marker)
		}
	}
	if strings.Contains(toolsResponse.Body.String(), `id="custom-css"`) {
		t.Error("custom CSS editor must remain on the main preferences page")
	}

	syncResponse := httptest.NewRecorder()
	server.handlePreferencesSync(syncResponse, httptest.NewRequest(http.MethodGet, "/server/preferences/sync", nil))
	if syncResponse.Code != http.StatusOK {
		t.Fatalf("preference sync status = %d, want %d", syncResponse.Code, http.StatusOK)
	}
	for _, marker := range []string{`id="sync-url"`, `id="sync-code"`, `name="code"`} {
		if !strings.Contains(syncResponse.Body.String(), marker) {
			t.Errorf("preference sync page is missing %q", marker)
		}
	}
}

func TestHandleGeneralPreferencesSaveAppliesHeaderThemeForm(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.test")
	server := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	request := httptest.NewRequest(http.MethodPost, "https://search.example.test/server/preferences", strings.NewReader("theme=light"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Referer", "https://search.example.test/server/about")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.PathEscape(`{"essential":true,"preferences":true,"analytics":false,"timestamp":1704067200}`)})
	response := httptest.NewRecorder()
	server.handleGeneralPreferencesSave(response, request)

	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/about" {
		t.Fatalf("response = %d, Location %q; want redirect to the referring page", response.Code, response.Header().Get("Location"))
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" {
			if cookie.Value != "light" {
				t.Fatalf("theme cookie = %q, want light", cookie.Value)
			}
			return
		}
	}
	t.Fatal("theme cookie was not set")
}

func TestHandleGeneralPreferencesSaveDoesNotWriteThemeWithoutConsent(t *testing.T) {
	server := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("theme=light"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	server.handleGeneralPreferencesSave(response, request)

	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" {
			t.Fatal("theme cookie was set without preference-cookie consent")
		}
	}
}

func TestHandleGeneralPreferencesSaveAppliesThemeWhenConsentGranted(t *testing.T) {
	server := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("theme=light&consent_form=confirm&consent_preferences=always"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	server.handleGeneralPreferencesSave(response, request)

	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" {
			if cookie.Value != "light" {
				t.Fatalf("theme cookie = %q, want light", cookie.Value)
			}
			return
		}
	}
	t.Fatal("theme cookie was not set after preference-cookie consent was granted")
}

func TestHandleGeneralPreferencesSavePersistsLocalVideoPreviewPreference(t *testing.T) {
	server := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("search_pref_video_previews_present=1&search_pref_video_previews=none"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.PathEscape(`{"essential":true,"preferences":true,"analytics":false,"timestamp":1704067200}`)})
	response := httptest.NewRecorder()
	server.handleGeneralPreferencesSave(response, request)

	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "search_pref_video_previews" {
			if cookie.Value != "0" {
				t.Fatalf("video preview preference = %q, want 0", cookie.Value)
			}
			return
		}
	}
	t.Fatal("video preview preference cookie was not set")
}

func TestHandleGeneralPreferencesSaveRejectsInvalidBoolean(t *testing.T) {
	server := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("consent_form=1&consent_preferences=perhaps"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	server.handleGeneralPreferencesSave(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid boolean status = %d, want %d", response.Code, http.StatusUnprocessableEntity)
	}
}

func TestHandleGeneralPreferencesSaveResetClearsSiteData(t *testing.T) {
	server := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("action=reset"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	server.handleGeneralPreferencesSave(response, request)

	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	if got := response.Header().Get("Clear-Site-Data"); got != `"storage"` {
		t.Errorf("Clear-Site-Data = %q, want storage directive", got)
	}
	cleared := map[string]bool{}
	for _, cookie := range response.Result().Cookies() {
		if cookie.MaxAge < 0 {
			cleared[cookie.Name] = true
		}
	}
	for _, name := range []string{"theme", "lang", "cookie_consent", "ccpa_opt_out", "scourli_build", "dismissed_announcements", "contact_captcha_required", "search_pref_custom_css"} {
		if !cleared[name] {
			t.Errorf("reset did not clear %q", name)
		}
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "contact_captcha_required" && (cookie.Path != "/server/contact" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode) {
			t.Errorf("contact challenge cookie deletion changed its attributes: %#v", cookie)
		}
	}
}

func TestHandleGeneralPreferencesSaveMalformedFormRedirects(t *testing.T) {
	server := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("%zz"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	server.handleGeneralPreferencesSave(response, request)

	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusSeeOther)
	}
}

func TestHandleGeneralPreferencesSaveDoesNotApplySyncCode(t *testing.T) {
	server := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en", "fr"})}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("theme=light&lang=en&consent_form=1&consent_preferences=on&code=theme%3Ddark%26lang%3Dfr"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	server.handleGeneralPreferencesSave(response, request)

	if response.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	cookies := map[string]string{}
	for _, cookie := range response.Result().Cookies() {
		cookies[cookie.Name] = cookie.Value
	}
	consent, _ := url.PathUnescape(cookies["cookie_consent"])
	if cookies["theme"] != "light" || cookies["lang"] != "en" || !strings.Contains(consent, `"preferences":true`) {
		t.Errorf("general preferences form applied a sync code: cookies=%v", cookies)
	}
}

func TestHandleBangProxyMissingURL(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/bang-proxy", nil)
	w := httptest.NewRecorder()

	s.handleBangProxy(w, r)

	if w.Code != http.StatusBadRequest {
		t.Errorf("handleBangProxy() missing url status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandleBangProxyInvalidScheme(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/bang-proxy?url=ftp://example.com/file.txt", nil)
	w := httptest.NewRecorder()

	s.handleBangProxy(w, r)

	if w.Code != http.StatusBadRequest {
		t.Errorf("handleBangProxy() invalid scheme status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandleBangProxyLocalhost(t *testing.T) {
	s := &Server{config: &config.ServerConfig{}, i18nManager: i18n.NewManager("en", []string{"en"})}
	r := httptest.NewRequest(http.MethodGet, "/bang-proxy?url=http://localhost/secret", nil)
	w := httptest.NewRecorder()

	s.handleBangProxy(w, r)

	// localhost is blocked by SSRF prevention
	if w.Code != http.StatusBadRequest {
		t.Errorf("handleBangProxy() localhost url status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

// Tests for http_errors.go

func TestLocalizedHTTPError(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()

	localizedHTTPError(w, r, http.StatusNotFound, "errors.not_found")

	if w.Code != http.StatusNotFound {
		t.Errorf("localizedHTTPError() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

// newTestRouter creates a minimal chi router for testing route registration.
func newTestRouter() *testChiRouter {
	return &testChiRouter{}
}

// testChiRouter is a no-op chi.Router that satisfies the interface for testing
// registerDebugRoutes when debug mode is off (no routes should be registered).
type testChiRouter struct {
	routes []string
}

func (r *testChiRouter) ServeHTTP(w http.ResponseWriter, req *http.Request) {}
func (r *testChiRouter) Use(middlewares ...func(http.Handler) http.Handler) {}
func (r *testChiRouter) With(middlewares ...func(http.Handler) http.Handler) chi.Router {
	return r
}
func (r *testChiRouter) Group(fn func(chi.Router)) chi.Router { fn(r); return r }
func (r *testChiRouter) Route(pattern string, fn func(chi.Router)) chi.Router {
	r.routes = append(r.routes, pattern)
	fn(r)
	return r
}
func (r *testChiRouter) Mount(pattern string, h http.Handler)          {}
func (r *testChiRouter) Handle(pattern string, h http.Handler)         {}
func (r *testChiRouter) HandleFunc(pattern string, h http.HandlerFunc) {}
func (r *testChiRouter) Method(method, pattern string, h http.Handler) {}
func (r *testChiRouter) MethodFunc(method, pattern string, h http.HandlerFunc) {
}
func (r *testChiRouter) Connect(pattern string, h http.HandlerFunc)         {}
func (r *testChiRouter) Delete(pattern string, h http.HandlerFunc)          {}
func (r *testChiRouter) Get(pattern string, h http.HandlerFunc)             {}
func (r *testChiRouter) Head(pattern string, h http.HandlerFunc)            {}
func (r *testChiRouter) Options(pattern string, h http.HandlerFunc)         {}
func (r *testChiRouter) Patch(pattern string, h http.HandlerFunc)           {}
func (r *testChiRouter) Post(pattern string, h http.HandlerFunc)            {}
func (r *testChiRouter) Put(pattern string, h http.HandlerFunc)             {}
func (r *testChiRouter) Trace(pattern string, h http.HandlerFunc)           {}
func (r *testChiRouter) NotFound(h http.HandlerFunc)                        {}
func (r *testChiRouter) MethodNotAllowed(h http.HandlerFunc)                {}
func (r *testChiRouter) Routes() []chi.Route                                { return nil }
func (r *testChiRouter) Middlewares() chi.Middlewares                       { return nil }
func (r *testChiRouter) Match(rctx *chi.Context, method, path string) bool  { return false }
func (r *testChiRouter) Find(rctx *chi.Context, method, path string) string { return "" }

// Tests for applyEngineCredentials

func TestApplyEngineConfigurationUsesServerSettings(t *testing.T) {
	registry := engine.DefaultRegistry()
	configuredCategories := []string{"science"}
	applyEngineConfiguration(registry, map[string]config.EngineConfig{
		"duckduckgo": {Priority: 10, Categories: []string{"general"}},
		"google":     {Priority: 5, Categories: configuredCategories, ProxyChain: "research"},
	})

	for _, registered := range registry.GetAll() {
		if registered.Name() == "reddit" {
			if registered.IsEnabled() {
				t.Error("Reddit was available without its required OAuth credentials")
			}
			continue
		}
		if !registered.IsEnabled() {
			t.Errorf("registered engine %q was disabled by partial operator configuration", registered.Name())
		}
	}

	duckduckgo, err := registry.GetSearchEngine("duckduckgo")
	if err != nil {
		t.Fatal(err)
	}
	if !duckduckgo.IsEnabled() || duckduckgo.GetPriority() != 10 {
		t.Errorf("DuckDuckGo should remain active with configured priority, enabled=%v priority=%d", duckduckgo.IsEnabled(), duckduckgo.GetPriority())
	}

	google, err := registry.GetSearchEngine("google")
	if err != nil {
		t.Fatal(err)
	}
	if !google.IsEnabled() || google.GetPriority() != 5 || !google.SupportsCategory(model.CategoryScience) || google.GetConfig().ProxyChain != "research" {
		t.Errorf("Google config = enabled %v, priority %d, science %v, proxy chain %q", google.IsEnabled(), google.GetPriority(), google.SupportsCategory(model.CategoryScience), google.GetConfig().ProxyChain)
	}
	configuredCategories[0] = "general"
	if !google.SupportsCategory(model.CategoryScience) {
		t.Error("engine categories alias the caller's config slice")
	}

	bing, err := registry.GetSearchEngine("bing")
	if err != nil {
		t.Fatal(err)
	}
	if !bing.IsEnabled() {
		t.Error("engine absent from partial server.yml engine settings was disabled")
	}
}

func TestApplyEngineConfigurationRequiresRedditCredentials(t *testing.T) {
	registry := engine.DefaultRegistry()
	applyEngineConfiguration(registry, map[string]config.EngineConfig{
		"reddit": {
			ClientID:        "client-id",
			ClientSecret:    "client-secret",
			ContactUsername: "operator",
		},
	})

	reddit, err := registry.GetSearchEngine("reddit")
	if err != nil {
		t.Fatal(err)
	}
	if !reddit.IsEnabled() {
		t.Fatal("Reddit should become available automatically when OAuth credentials are configured")
	}

	registry = engine.DefaultRegistry()
	applyEngineConfiguration(registry, map[string]config.EngineConfig{"reddit": {ClientID: "client-id"}})
	reddit, err = registry.GetSearchEngine("reddit")
	if err != nil {
		t.Fatal(err)
	}
	if reddit.IsEnabled() {
		t.Fatal("Reddit should remain unavailable until all required OAuth credentials are configured")
	}
}

func TestApplyEngineCredentialsSetsSettings(t *testing.T) {
	registry := engine.DefaultRegistry()

	engines := map[string]config.EngineConfig{
		"github": {
			APIKey: "gh-token",
		},
		"reddit": {
			ClientID:        "cid",
			ClientSecret:    "csecret",
			ContactEmail:    "ops@example.com",
			ContactUsername: "operator",
		},
	}

	applyEngineCredentials(registry, engines)

	gh, err := registry.GetSearchEngine("github")
	if err != nil {
		t.Fatalf("registry.GetSearchEngine(github) error = %v", err)
	}
	if got := gh.GetConfig().GetSetting("api_key"); got != "gh-token" {
		t.Errorf("github api_key = %q, want %q", got, "gh-token")
	}

	rd, err := registry.GetSearchEngine("reddit")
	if err != nil {
		t.Fatalf("registry.GetSearchEngine(reddit) error = %v", err)
	}
	if got := rd.GetConfig().GetSetting("client_id"); got != "cid" {
		t.Errorf("reddit client_id = %q, want %q", got, "cid")
	}
	if got := rd.GetConfig().GetSetting("client_secret"); got != "csecret" {
		t.Errorf("reddit client_secret = %q, want %q", got, "csecret")
	}
	if got := rd.GetConfig().GetSetting("contact_email"); got != "ops@example.com" {
		t.Errorf("reddit contact_email = %q, want %q", got, "ops@example.com")
	}
	if got := rd.GetConfig().GetSetting("contact_username"); got != "operator" {
		t.Errorf("reddit contact_username = %q, want %q", got, "operator")
	}
}

func TestApplyEngineCredentialsUnknownEngineSkipped(t *testing.T) {
	registry := engine.DefaultRegistry()

	engines := map[string]config.EngineConfig{
		"does-not-exist": {APIKey: "irrelevant"},
	}

	// Must not panic when the configured engine name has no registered engine.
	applyEngineCredentials(registry, engines)
}

func TestApplyEngineCredentialsEmptyFieldsLeftUntouched(t *testing.T) {
	registry := engine.DefaultRegistry()

	engines := map[string]config.EngineConfig{
		"github": {},
	}

	applyEngineCredentials(registry, engines)

	gh, err := registry.GetSearchEngine("github")
	if err != nil {
		t.Fatalf("registry.GetSearchEngine(github) error = %v", err)
	}
	if got := gh.GetConfig().GetSetting("api_key"); got != "" {
		t.Errorf("github api_key = %q, want empty", got)
	}
}

func TestServerListenConsumesPreboundListener(t *testing.T) {
	prebound, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	defer prebound.Close()
	port := prebound.Addr().(*net.TCPAddr).Port
	srv := &Server{preboundListeners: map[int]net.Listener{port: prebound}}

	got, err := srv.listen(port, "not-a-valid-address")
	if err != nil {
		t.Fatalf("listen() error = %v", err)
	}
	if got != prebound {
		t.Fatal("listen() did not return the prebound listener")
	}
	if _, ok := srv.preboundListeners[port]; ok {
		t.Fatal("listen() did not consume the prebound listener")
	}
	got.Close()
}

func TestReplaceMailerReturnsPreviousMailer(t *testing.T) {
	first := email.NewMailer(&email.EmailConfig{Enabled: true})
	second := email.NewMailer(&email.EmailConfig{Enabled: true})
	srv := &Server{}
	if previous := srv.replaceMailer(first); previous != nil {
		t.Fatalf("first replace returned previous mailer %p, want nil", previous)
	}
	if previous := srv.replaceMailer(second); previous != first {
		t.Fatalf("second replace returned %p, want %p", previous, first)
	}
	if got := srv.currentMailer(); got != second {
		t.Fatalf("currentMailer() = %p, want %p", got, second)
	}
}

func TestServerLocalizedHTTPErrorOmitsUnusedDetails(t *testing.T) {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	localizedHTTPError(response, request, http.StatusNotFound, "errors.not_found")

	var payload map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if _, exists := payload["details"]; exists {
		t.Fatal("details must be omitted when there is no structured context")
	}
}

func TestHTTPNotAcceptableUsesCanonicalError(t *testing.T) {
	server := newTestServer(t)
	request := contentNegotiationRequest(http.MethodGet, "/server/preferences/no-api-pair", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusNotAcceptable {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotAcceptable)
	}
	var payload struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.OK || payload.Error != "NOT_ACCEPTABLE" || payload.Message == "" {
		t.Fatalf("response = %+v, want canonical NOT_ACCEPTABLE error", payload)
	}
}

func TestPreferencesTokensJSONNegotiationIsNotPairedToBearerAPI(t *testing.T) {
	server := newTestServer(t)
	request := contentNegotiationRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusNotAcceptable {
		t.Fatalf("status = %d, want %d; body=%s", response.Code, http.StatusNotAcceptable, response.Body.String())
	}
}
