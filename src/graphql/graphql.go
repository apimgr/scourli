package graphql

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/direct"
	"github.com/apimgr/scourli/src/instant"
	"github.com/apimgr/scourli/src/mode"
	"github.com/apimgr/scourli/src/model"
	"github.com/apimgr/scourli/src/search"
	"github.com/apimgr/scourli/src/widget"
	"github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/language/ast"
	"github.com/graphql-go/graphql/language/parser"
)

const (
	maxGraphQLRequestBytes = 64 << 10
	maxGraphQLQueryDepth   = 12
	maxGraphQLQueryFields  = 100
)

// localizedHTTPError writes a transport-level error (bad method, bad body,
// schema init failure) that occurs before a GraphQL query is executed.
// These are not GraphQL responses (no query ran), so they use the standard
// REST error envelope per AI.md PART 14: {"ok":false,"error":"CODE","message":"..."}.
// Once a query executes, graphql-go's own {data,errors} shape (GraphQL spec)
// is returned unmodified — that shape is mandated by the GraphQL spec itself.
func localizedHTTPError(w http.ResponseWriter, r *http.Request, status int, key string) {
	errorCode := model.ErrorCodeFromHTTP(status)
	body := map[string]interface{}{
		"ok":      false,
		"error":   errorCode,
		"message": i18n.RequestString(r, key),
	}
	body = output.SanitizeJSON(body, mode.IsAppModeProd()).(map[string]interface{})
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(body); err != nil {
		slog.Debug("failed to write GraphQL error response", "error", err)
	}
}

// Handler serves the GraphQL endpoint and GraphiQL UI
func Handler(cfg *config.ServerConfig, dependencies ...Dependencies) http.HandlerFunc {
	// Initialize schema on first call
	if Schema.QueryType() == nil {
		if err := InitSchema(); err != nil {
			return func(w http.ResponseWriter, r *http.Request) {
				localizedHTTPError(w, r, http.StatusInternalServerError, "errors.server_error")
			}
		}
	}

	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		// Handle POST requests (GraphQL queries)
		if r.Method == http.MethodPost {
			if len(dependencies) > 0 {
				ctx := context.WithValue(r.Context(), dependenciesContextKey{}, dependencies[0])
				handleGraphQLQueryWithContext(w, r.WithContext(ctx), cfg)
			} else {
				handleGraphQLQuery(w, r)
			}
			return
		}

		// Handle GET requests (GraphiQL UI)
		if r.Method == http.MethodGet {
			serveGraphiQL(w, r, "Run a query to see results.", cfg)
			return
		}

		localizedHTTPError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
	}
}

// handleGraphQLQuery executes a GraphQL query
func handleGraphQLQuery(w http.ResponseWriter, r *http.Request) {
	handleGraphQLQueryWithContext(w, r)
}

func handleGraphQLQueryWithContext(w http.ResponseWriter, r *http.Request, cfg ...*config.ServerConfig) {
	var params GraphQLRequest
	if r.Method == http.MethodGet {
		query := QueryRequest{
			Query:         r.URL.Query().Get("query"),
			OperationName: r.URL.Query().Get("operationName"),
			Variables:     r.URL.Query().Get("variables"),
		}
		params.Query = query.Query
		if len(r.URL.RawQuery) > maxGraphQLRequestBytes {
			localizedHTTPError(w, r, http.StatusRequestURITooLong, "errors.bad_request")
			return
		}
		if params.Query == "" {
			writeGraphQLUsage(w, cfg...)
			return
		}
		params.OperationName = query.OperationName
		if query.Variables != "" {
			if err := json.Unmarshal([]byte(query.Variables), &params.Variables); err != nil || params.Variables == nil {
				localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
				return
			}
		}
		if !graphQLQueryReadOnly(params.Query) {
			localizedHTTPError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
			return
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxGraphQLRequestBytes)
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				localizedHTTPError(w, r, http.StatusRequestEntityTooLarge, "errors.request_too_large")
				return
			}
			localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
			return
		}
	}
	if cost, depth, ok := graphQLQueryCost(params.Query); ok && (cost > maxGraphQLQueryFields || depth > maxGraphQLQueryDepth) {
		localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
		return
	}

	result := executeGraphQLQuery(w, r, params)
	setGraphQLQueryCacheControl(w, r, params.Query, result)
	w.Header().Set("Content-Type", "application/json")
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(output.SanitizeJSON(result, mode.IsAppModeProd())); err != nil {
		slog.Debug("failed to write GraphQL response", "error", err)
	}
}

func setGraphQLQueryCacheControl(w http.ResponseWriter, r *http.Request, query string, result *graphql.Result) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r == nil || r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || len(r.Cookies()) != 0 || result == nil || len(result.Errors) != 0 || queryContainsHealthField(query) || len(w.Header().Values("Set-Cookie")) != 0 {
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=30")
	w.Header().Add("Vary", "Accept-Language")
}

func queryContainsHealthField(query string) bool {
	document, err := parser.Parse(parser.ParseParams{Source: query})
	if err != nil {
		return true
	}
	fragments := make(map[string]*ast.FragmentDefinition)
	for _, definition := range document.Definitions {
		if fragment, ok := definition.(*ast.FragmentDefinition); ok && fragment.Name != nil {
			fragments[fragment.Name.Value] = fragment
		}
	}
	var containsHealth func(*ast.SelectionSet, map[string]bool) bool
	containsHealth = func(selectionSet *ast.SelectionSet, active map[string]bool) bool {
		if selectionSet == nil {
			return false
		}
		for _, selection := range selectionSet.Selections {
			switch item := selection.(type) {
			case *ast.Field:
				if (item.Name != nil && item.Name.Value == "health") || containsHealth(item.SelectionSet, active) {
					return true
				}
			case *ast.InlineFragment:
				if containsHealth(item.SelectionSet, active) {
					return true
				}
			case *ast.FragmentSpread:
				if item.Name == nil || active[item.Name.Value] {
					continue
				}
				fragment := fragments[item.Name.Value]
				if fragment != nil {
					active[item.Name.Value] = true
					found := containsHealth(fragment.SelectionSet, active)
					delete(active, item.Name.Value)
					if found {
						return true
					}
				}
			}
		}
		return false
	}
	for _, definition := range document.Definitions {
		if operation, ok := definition.(*ast.OperationDefinition); ok && containsHealth(operation.SelectionSet, make(map[string]bool)) {
			return true
		}
	}
	return false
}

func writeGraphQLUsage(w http.ResponseWriter, cfg ...*config.ServerConfig) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	message := "Usage: GET " + api.APIBasePath(cfg...) + "/server/graphql?query=%7Bhealth%7Bstatus%7D%7D\n"
	if _, err := io.WriteString(w, message); err != nil {
		slog.Debug("failed to write GraphQL usage response", "error", err)
	}
}

// GraphQLRequest is the JSON request body accepted by the GraphQL endpoint.
type GraphQLRequest struct {
	Query         string                 `json:"query"`
	Variables     map[string]interface{} `json:"variables"`
	OperationName string                 `json:"operationName"`
}

// GraphQLResult is the response model returned by GraphQL execution.
type GraphQLResult = graphql.Result

// QueryRequest describes the read-only GET parameters accepted by GraphQL.
type QueryRequest struct {
	Query         string `query:"query" required:"true" description:"Read-only GraphQL query"`
	OperationName string `query:"operationName" description:"GraphQL operation name"`
	Variables     string `query:"variables" description:"JSON-encoded GraphQL variables"`
}

func executeGraphQLQuery(w http.ResponseWriter, r *http.Request, params GraphQLRequest) *graphql.Result {
	ctx := context.WithValue(r.Context(), graphqlRequestContextKey{}, r)
	result := graphql.Do(graphql.Params{
		Schema:         schemaForLanguage(i18n.RequestLanguage(r)),
		RequestString:  params.Query,
		VariableValues: params.Variables,
		OperationName:  params.OperationName,
		Context:        ctx,
	})
	for index := range result.Errors {
		if result.Errors[index].Extensions == nil {
			result.Errors[index].Extensions = make(map[string]interface{})
		}
		if _, exists := result.Errors[index].Extensions["code"]; !exists {
			result.Errors[index].Extensions["code"] = "GRAPHQL_ERROR"
		}
	}
	return result
}

func graphQLQueryCost(query string) (int, int, bool) {
	document, err := parser.Parse(parser.ParseParams{Source: query})
	if err != nil {
		return 0, 0, false
	}
	fragments := make(map[string]*ast.FragmentDefinition)
	for _, definition := range document.Definitions {
		if fragment, ok := definition.(*ast.FragmentDefinition); ok && fragment.Name != nil {
			fragments[fragment.Name.Value] = fragment
		}
	}
	maxCost, maxDepth := 0, 0
	for _, definition := range document.Definitions {
		operation, ok := definition.(*ast.OperationDefinition)
		if !ok {
			continue
		}
		cost, depth, valid := graphQLSelectionCost(operation.SelectionSet, fragments, make(map[string]bool), 0)
		if !valid {
			return 0, 0, true
		}
		if cost > maxCost {
			maxCost = cost
		}
		if depth > maxDepth {
			maxDepth = depth
		}
	}
	return maxCost, maxDepth, true
}

func graphQLSelectionCost(set *ast.SelectionSet, fragments map[string]*ast.FragmentDefinition, active map[string]bool, depth int) (int, int, bool) {
	if set == nil {
		return 0, depth, true
	}
	cost, maxDepth := 0, depth
	for _, selection := range set.Selections {
		switch item := selection.(type) {
		case *ast.Field:
			cost++
			childDepth := depth + 1
			if childDepth > maxDepth {
				maxDepth = childDepth
			}
			childCost, childMax, valid := graphQLSelectionCost(item.SelectionSet, fragments, active, childDepth)
			if !valid {
				return 0, 0, false
			}
			cost += childCost
			if childMax > maxDepth {
				maxDepth = childMax
			}
		case *ast.InlineFragment:
			childCost, childMax, valid := graphQLSelectionCost(item.SelectionSet, fragments, active, depth)
			if !valid {
				return 0, 0, false
			}
			cost += childCost
			if childMax > maxDepth {
				maxDepth = childMax
			}
		case *ast.FragmentSpread:
			if item.Name == nil || active[item.Name.Value] {
				return 0, 0, false
			}
			fragment := fragments[item.Name.Value]
			if fragment == nil {
				return 0, 0, false
			}
			active[item.Name.Value] = true
			childCost, childMax, valid := graphQLSelectionCost(fragment.SelectionSet, fragments, active, depth)
			delete(active, item.Name.Value)
			if !valid {
				return 0, 0, false
			}
			cost += childCost
			if childMax > maxDepth {
				maxDepth = childMax
			}
		}
		if cost > maxGraphQLQueryFields || maxDepth > maxGraphQLQueryDepth {
			return cost, maxDepth, true
		}
	}
	return cost, maxDepth, true
}

// serveGraphiQL serves a native GraphQL query form without inline styles or scripts.
func serveGraphiQL(w http.ResponseWriter, r *http.Request, response string, cfg ...*config.ServerConfig) {
	lang, dir := i18n.DetectRequestLocale(r)
	theme := getTheme(r)
	pageTitle := html.EscapeString(i18n.RequestString(r, "graphql.ui.title"))
	heading := html.EscapeString(i18n.RequestString(r, "graphql.ui.heading"))
	endpointLabel := html.EscapeString(i18n.RequestString(r, "graphql.ui.endpoint_label"))
	queryLabel := html.EscapeString(i18n.RequestString(r, "graphql.ui.query_label"))
	runLabel := html.EscapeString(i18n.RequestString(r, "graphql.ui.run_button"))
	responseHeading := html.EscapeString(i18n.RequestString(r, "graphql.ui.response_heading"))
	schemaLabel := html.EscapeString(i18n.RequestString(r, "graphql.ui.schema_summary"))
	endpoint := html.EscapeString(api.APIBasePath(cfg...) + "/server/graphql")
	query := r.FormValue("query")
	if query == "" {
		query = "{ health { status version mode uptime } }"
	}
	page := `<!DOCTYPE html>
<html lang="` + lang + `" dir="` + dir + `" class="theme-` + theme + `" data-theme="` + theme + `" data-api-base="` + html.EscapeString(api.APIBasePath(cfg...)) + `">
<head>
	<meta charset="UTF-8">
	<meta name="viewport" content="width=device-width, initial-scale=1">
	<title>` + pageTitle + `</title>
	<link rel="stylesheet" href="/static/css/common.css">
	<link rel="stylesheet" href="/static/css/components.css">
	<link rel="stylesheet" href="/static/vendor/graphiql/graphiql-style.css">
	<link rel="stylesheet" href="/static/vendor/graphiql/graphiql.css">
	<link rel="stylesheet" href="/static/css/graphql-theme.css?v=` + ThemeCSSVersion(theme) + `">
</head>
<body>
	<main>
		<h1>` + heading + `</h1>
		<p>` + endpointLabel + `: <code>` + endpoint + `</code></p>
		<div id="graphiql" class="graphql-explorer" data-endpoint="` + endpoint + `" data-theme="` + theme + `">
		<form id="query-form" method="post" action="` + endpoint + `">
			<label for="query">` + queryLabel + `</label>
			<textarea id="query" name="query" spellcheck="false">` + html.EscapeString(query) + `</textarea>
			<button id="run-btn" type="submit">` + runLabel + `</button>
		</form>
		<section aria-labelledby="response-heading">
			<h2 id="response-heading">` + responseHeading + `</h2>
			<pre id="response">` + html.EscapeString(response) + `</pre>
		</section>
		<details class="schema-panel">
			<summary>` + schemaLabel + `</summary>
			<pre>` + html.EscapeString(GeneratedSchemaSDL) + `</pre>
		</details>
		</div>
	</main>
	<script src="/static/vendor/graphiql/graphiql.js"></script>
	<script type="module" src="/static/js/app.js"></script>
</body>
</html>`
	page += "\n"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := w.Write([]byte(page)); err != nil {
		slog.Debug("failed to write GraphQL UI", "error", err)
	}
}

// buildBaseURL constructs the base URL from the request.
// Per AI.md PART 12: reverse-proxy headers honored only from trusted proxies.
func buildBaseURL(r *http.Request) string {
	proto := httputil.GetProtoFromRequest(r)
	host := httputil.GetHostFromRequest(r)
	return proto + "://" + host
}

// UIHandler returns an http.HandlerFunc that serves the GraphiQL UI and its
// native read-only query form. Registered at /server/docs/graphql per AI.md
// PART 14.
func UIHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return UIHandlerWithDependencies(cfg, Dependencies{})
}

func UIHandlerWithDependencies(cfg *config.ServerConfig, dependencies Dependencies) http.HandlerFunc {
	return UIHandlerWithRenderer(cfg, dependencies, func(w http.ResponseWriter, r *http.Request, query, response string) {
		serveGraphiQL(w, r, response, cfg)
	})
}

func UIHandlerWithRenderer(cfg *config.ServerConfig, dependencies Dependencies, render func(http.ResponseWriter, *http.Request, string, string)) http.HandlerFunc {
	if dependencies.StartedAt.IsZero() {
		dependencies.StartedAt = time.Now()
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			localizedHTTPError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
			return
		}
		render(w, r, "{ health { status version mode uptime } }", "Run a query to see results.")
	}
}

func graphQLQueryReadOnly(query string) bool {
	document, err := parser.Parse(parser.ParseParams{Source: query})
	if err != nil {
		return false
	}
	found := false
	for _, definition := range document.Definitions {
		operation, ok := definition.(*ast.OperationDefinition)
		if !ok {
			continue
		}
		found = true
		if operation.Operation != ast.OperationTypeQuery {
			return false
		}
	}
	return found
}

// QueryHandler returns an HTTP handler for GraphQL POST requests and read-only GET queries.
// It is registered at both GraphQL API paths per AI.md PART 14.
func QueryHandler(cfg *config.ServerConfig, dependencies ...Dependencies) http.HandlerFunc {
	if len(dependencies) > 0 {
		return QueryHandlerWithDependencies(cfg, dependencies[0])
	}
	return QueryHandlerWithDependencies(cfg, Dependencies{})
}

// Dependencies are the live application services used by GraphQL resolvers.
type Dependencies struct {
	Aggregator        *search.Aggregator
	Direct            *direct.Manager
	Instant           *instant.Manager
	Autocomplete      func(context.Context, string) []string
	RelatedSearches   func(context.Context, string, int) ([]string, error)
	Widgets           *widget.Manager
	API               *api.Handler
	Preferences       func() interface{}
	EngineInventory   func() []api.EngineInfo
	ThumbnailRewriter func(string) string
	StartedAt         time.Time
}

type (
	dependenciesContextKey   struct{}
	graphqlRequestContextKey struct{}
)

func requestFromContext(ctx context.Context) *http.Request {
	request, _ := ctx.Value(graphqlRequestContextKey{}).(*http.Request)
	return request
}

// QueryHandlerWithDependencies serves GraphQL against the running application services.
func QueryHandlerWithDependencies(cfg *config.ServerConfig, dependencies Dependencies) http.HandlerFunc {
	return QueryHandlerWithRenderer(cfg, dependencies, nil)
}

// QueryHandlerWithRenderer serves GraphQL API requests and the native HTML form
// submission used by the server-rendered explorer.
func QueryHandlerWithRenderer(cfg *config.ServerConfig, dependencies Dependencies, render func(http.ResponseWriter, *http.Request, string, string)) http.HandlerFunc {
	if dependencies.StartedAt.IsZero() {
		dependencies.StartedAt = time.Now()
	}
	if Schema.QueryType() == nil {
		if err := InitSchema(); err != nil {
			return func(w http.ResponseWriter, r *http.Request) {
				localizedHTTPError(w, r, http.StatusInternalServerError, "errors.server_error")
			}
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if r.Method != http.MethodPost && r.Method != http.MethodGet {
			localizedHTTPError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/x-www-form-urlencoded") {
			if render == nil {
				localizedHTTPError(w, r, http.StatusUnsupportedMediaType, "errors.bad_request")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxGraphQLRequestBytes)
			if err := r.ParseForm(); err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					localizedHTTPError(w, r, http.StatusRequestEntityTooLarge, "errors.request_too_large")
					return
				}
				localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
				return
			}
			params := GraphQLRequest{Query: r.FormValue("query")}
			if !graphQLQueryReadOnly(params.Query) {
				localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
				return
			}
			if cost, depth, ok := graphQLQueryCost(params.Query); ok && (cost > maxGraphQLQueryFields || depth > maxGraphQLQueryDepth) {
				localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
				return
			}
			ctx := context.WithValue(r.Context(), dependenciesContextKey{}, dependencies)
			result := executeGraphQLQuery(w, r.WithContext(ctx), params)
			body, err := json.MarshalIndent(output.SanitizeJSON(result, mode.IsAppModeProd()), "", "  ")
			if err != nil {
				localizedHTTPError(w, r, http.StatusInternalServerError, "errors.server_error")
				return
			}
			render(w, r, params.Query, string(body))
			return
		}
		ctx := context.WithValue(r.Context(), dependenciesContextKey{}, dependencies)
		handleGraphQLQueryWithContext(w, r.WithContext(ctx), cfg)
	}
}

// getTheme gets the current theme from cookie or defaults to dark
// Per AI.md PART 16: Themes (NON-NEGOTIABLE - PROJECT-WIDE)
func getTheme(r *http.Request) string {
	if cookie, err := r.Cookie("theme"); err == nil {
		switch cookie.Value {
		case "light", "dark", "auto":
			return cookie.Value
		}
	}
	// Default to dark theme
	return "dark"
}
