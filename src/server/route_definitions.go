package server

import (
	"context"
	"net/http"
	"net/http/pprof"
	"strings"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/apiroute"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	graphqlpkg "github.com/apimgr/scourli/src/graphql"
	"github.com/apimgr/scourli/src/logging"
)

func (s *Server) routeDefinitions() []apiroute.Route {
	add := serverRouteAdder
	var routes []apiroute.Route
	routes = append(routes,
		add(http.MethodGet, "/server/healthz", "getServerHealthz", "Server health", "none", false, false, false, s.handleHealthz),
		add(http.MethodGet, "/server/healthz.txt", "getServerHealthzTxt", "Server health", "none", false, false, false, s.handleHealthz),
		add(http.MethodGet, "/readyz", "getReadyz", "Readiness status", "none", false, true, false, s.handleReadyz),
		add(http.MethodGet, "/livez", "getLivez", "Liveness status", "none", false, true, false, s.handleLivez),
	)
	alertForm := add(http.MethodGet, api.APIBasePath(s.config)+"/alerts/new", "getApiV1AlertsNew", "Get alert creation form data", "none", true, false, false, s.handleAlertNewAPI)
	alertForm.Response = serverSuccessResponse[alertNewAPIData]{}
	alertCreated := add(http.MethodGet, api.APIBasePath(s.config)+"/alerts/created", "getApiV1AlertsCreated", "Get one-time alert creation result", "none", true, false, false, s.handleAlertCreatedAPI)
	alertCreated.Description = "Requires the encrypted one-use alert result cookie set by the browser form. Missing, invalid, or consumed cookies return a generic 404 response."
	alertCreated.Response = serverSuccessResponse[alertCreatedAPIData]{}
	routes = append(routes, alertForm, alertCreated)
	if s.config != nil && s.config.Server.Healthz.Root.Enabled {
		routes = append(routes,
			add(http.MethodGet, "/healthz", "getHealthz", "Server health", "none", false, false, false, s.handleHealthz),
			add(http.MethodGet, "/healthz.txt", "getHealthzTxt", "Server health", "none", false, false, false, s.handleHealthz),
		)
	}
	reportName := add(http.MethodPost, api.APIBasePath(s.config)+"/server/reports/{name}", "postServerReportsName", "Receive browser reports", "none", true, false, false, s.handleBrowserReport)
	reportName.PathParams = reportNamePath{}
	routes = append(routes, reportName)

	dependencies := s.graphqlDependencies()
	queryHandler := graphqlpkg.QueryHandlerWithRenderer(s.config, dependencies, s.renderGraphQLDocs)
	for _, path := range []string{"/api/graphql", api.APIBasePath(s.config) + "/server/graphql"} {
		id := "ApiGraphql"
		if path == api.APIBasePath(s.config)+"/server/graphql" {
			id = "ApiV1ServerGraphql"
		}
		getRoute := add(http.MethodGet, path, "get"+id, "Execute a GraphQL query", "none", true, false, false, queryHandler)
		getRoute.Request = graphqlpkg.QueryRequest{}
		getRoute.Response = graphqlpkg.GraphQLResult{}
		postRoute := add(http.MethodPost, path, "post"+id, "Execute a GraphQL operation", "none", true, false, false, queryHandler)
		postRoute.Request = graphqlpkg.GraphQLRequest{}
		postRoute.Response = graphqlpkg.GraphQLResult{}
		routes = append(routes, getRoute, postRoute)
	}

	if s.config != nil && s.config.Server.Metrics.Enabled {
		for _, prefix := range metricsRoutePrefixes(s.config.Server.Metrics.Root.Enabled, api.APIBasePath(s.config)) {
			baseRoute := add(http.MethodGet, prefix, routeOperationID(http.MethodGet, prefix), "Serve Prometheus metrics data", "service", false, true, false, s.metricsHandler(metricsServicePrometheus))
			servicePath := prefix + "/{service}"
			serviceRoute := add(http.MethodGet, servicePath, routeOperationID(http.MethodGet, servicePath), "Serve metrics service data", "service", false, true, false, s.metricsServicePathHandler)
			serviceRoute.PathParams = metricsServicePath{}
			routes = append(routes, baseRoute, serviceRoute)
		}
	}

	routes = append(routes, s.debugRouteDefinitions(add)...)
	routes = append(routes, s.torRouteDefinitions(add)...)
	for index := range routes {
		applyServerResponseContract(&routes[index])
	}
	return routes
}

func serverRouteAdder(method, path, id, summary, auth string, listed, internal, debug bool, handler http.HandlerFunc) apiroute.Route {
	tags := []string{"Server"}
	if strings.Contains(path, "healthz") {
		tags = []string{"System"}
	} else if strings.HasSuffix(path, "/graphql") {
		tags = []string{"Docs"}
	}
	return apiroute.Route{
		Method: method, Path: path, PathParams: emptyServerPath{}, OperationID: id,
		Summary: summary, Auth: auth, Listed: listed, Internal: internal, DebugOnly: debug,
		Tags:     tags,
		Response: nil,
		Message:  "", Handler: handler,
	}
}

func applyServerResponseContract(route *apiroute.Route) {
	switch {
	case strings.Contains(route.Path, "/server/reports/"):
		route.Response = nil
	case strings.Contains(route.Path, "healthz"):
		route.Response = HealthResponse{}
	case route.Path == "/readyz" || route.Path == "/livez":
		route.Response = ""
	case strings.Contains(route.Path, "/metrics"):
		switch {
		case strings.HasSuffix(route.Path, "/grafana"):
			route.Response = grafanaDashboardResponse{}
		case strings.HasSuffix(route.Path, "/loki"):
			route.Response = logging.LokiDeliveryStatus{}
		default:
			route.Response = ""
		}
	case strings.HasPrefix(route.Path, "/debug/"):
		applyDebugResponseContract(route)
	case strings.HasPrefix(route.Path, "/server/tor/"):
		applyTorResponseContract(route)
	}
}

func applyDebugResponseContract(route *apiroute.Route) {
	switch route.OperationID {
	case "pprofIndex", "pprofCmdline", "pprofSymbolGet", "pprofSymbolPost", "debugGoroutines":
		route.Response = ""
	case "pprofProfile", "pprofTrace", "pprofHeap", "pprofGoroutine", "pprofAllocs", "pprofBlock", "pprofMutex", "pprofThreadcreate":
		route.Response = nil
		route.Binary = "application/octet-stream"
	case "debugVars":
		route.Response = map[string]any{}
	case "debugConfig":
		route.Response = serverSuccessResponse[debugConfigResponse]{}
	case "debugRoutes":
		route.Response = serverSuccessResponse[debugRoutesData]{}
	case "debugCache":
		route.Response = serverSuccessResponse[debugCacheData]{}
	case "debugDb":
		route.Response = serverSuccessResponse[debugDatabaseData]{}
	case "debugScheduler":
		// This endpoint emits either a task array or {"enabled":false}; the
		// payload is intentionally dynamic until those response forms converge.
		route.Response = serverSuccessResponse[map[string]any]{}
	case "debugMemory":
		route.Response = serverSuccessResponse[debugMemoryData]{}
	case "debugError500":
		route.Response = serverErrorResponse{}
	}
}

func applyTorResponseContract(route *apiroute.Route) {
	switch route.OperationID {
	case "torStatus":
		route.Response = serverSuccessResponse[torStatusData]{}
	case "torValidate":
		route.Response = serverSuccessResponse[torValidationData]{}
	case "torRestart":
		route.Response = serverSuccessResponse[torRestartData]{}
	case "torRegenerate":
		route.Response = serverSuccessResponse[torRegenerateData]{}
	case "torVanityStart":
		route.Response = serverSuccessResponse[torVanityStartData]{}
	case "torVanityStop":
		route.Response = serverSuccessResponse[torVanityStopData]{}
	case "torVanityApply", "torImportKeys":
		route.Response = serverSuccessResponse[torAddressData]{}
	}
}

type emptyServerPath struct{}

type reportNamePath struct {
	Name string `path:"name" required:"true" description:"Browser report group"`
}

type metricsServicePath struct {
	Service string `path:"service" required:"true" description:"Metrics service: prometheus, grafana, or loki"`
}

func (s *Server) graphqlDependencies() graphqlpkg.Dependencies {
	return graphqlpkg.Dependencies{
		Aggregator: s.aggregator, Direct: s.directManager, Instant: s.instantManager,
		StartedAt: s.startTime, Autocomplete: s.apiHandler.AutocompleteSuggestions,
		RelatedSearches: func(ctx context.Context, query string, limit int) ([]string, error) {
			return s.relatedSearches.GetRelated(ctx, query, limit)
		},
		Widgets: s.widgetManager, API: s.apiHandler,
		Preferences:     func() interface{} { return s.apiHandler.PreferenceSchema() },
		EngineInventory: s.apiHandler.EngineInventory, ThumbnailRewriter: s.apiHandler.RewriteThumbnail,
	}
}

func metricsRoutePrefixes(rootEnabled bool, configuredPrefix ...string) []string {
	apiPrefix := version.APIPrefix
	if len(configuredPrefix) > 0 && configuredPrefix[0] != "" {
		apiPrefix = configuredPrefix[0]
	}
	prefixes := []string{"/server/metrics", apiPrefix + "/server/metrics", "/api/metrics"}
	if rootEnabled {
		prefixes = append(prefixes, "/metrics")
	}
	return prefixes
}

func routeOperationID(method, path string) string {
	parts := strings.FieldsFunc(path, func(value rune) bool {
		return (value < 'a' || value > 'z') && (value < 'A' || value > 'Z') && (value < '0' || value > '9')
	})
	var id strings.Builder
	if method == http.MethodGet {
		id.WriteString("get")
	} else {
		id.WriteString(strings.ToLower(method))
	}
	for _, part := range parts {
		if part == "" {
			continue
		}
		id.WriteString(strings.ToUpper(part[:1]))
		id.WriteString(part[1:])
	}
	return id.String()
}

// CanonicalServerRouteDefinitions returns server-owned API declarations for
// the OpenAPI generator. The inert handlers are never called by generation.
func CanonicalServerRouteDefinitions() []apiroute.Route {
	cfg := config.DefaultServerConfig()
	cfg.Server.Metrics.Enabled = true
	cfg.Server.Metrics.Root.Enabled = true
	cfg.Server.Healthz.Root.Enabled = true
	s := &Server{config: cfg, apiHandler: &api.Handler{}}
	routes := s.routeDefinitions()
	for index := range routes {
		routes[index].Handler = func(http.ResponseWriter, *http.Request) {}
	}
	return routes
}

func (s *Server) debugRouteDefinitions(add func(string, string, string, string, string, bool, bool, bool, http.HandlerFunc) apiroute.Route) []apiroute.Route {
	type definition struct {
		path    string
		id      string
		method  string
		handler http.Handler
	}
	var definitions []definition
	if s.config != nil && s.config.Server.Debug.Pprof {
		definitions = append(definitions,
			definition{"/debug/pprof", "pprofIndex", http.MethodGet, http.HandlerFunc(pprof.Index)},
			definition{"/debug/pprof/cmdline", "pprofCmdline", http.MethodGet, http.HandlerFunc(s.handleDebugCommandLine)},
			definition{"/debug/pprof/profile", "pprofProfile", http.MethodGet, http.HandlerFunc(pprof.Profile)},
			definition{"/debug/pprof/symbol", "pprofSymbolGet", http.MethodGet, http.HandlerFunc(pprof.Symbol)},
			definition{"/debug/pprof/symbol", "pprofSymbolPost", http.MethodPost, http.HandlerFunc(pprof.Symbol)},
			definition{"/debug/pprof/trace", "pprofTrace", http.MethodGet, http.HandlerFunc(pprof.Trace)},
			definition{"/debug/pprof/heap", "pprofHeap", http.MethodGet, pprof.Handler("heap")},
			definition{"/debug/pprof/goroutine", "pprofGoroutine", http.MethodGet, pprof.Handler("goroutine")},
			definition{"/debug/pprof/allocs", "pprofAllocs", http.MethodGet, pprof.Handler("allocs")},
			definition{"/debug/pprof/block", "pprofBlock", http.MethodGet, pprof.Handler("block")},
			definition{"/debug/pprof/mutex", "pprofMutex", http.MethodGet, pprof.Handler("mutex")},
			definition{"/debug/pprof/threadcreate", "pprofThreadcreate", http.MethodGet, pprof.Handler("threadcreate")},
		)
	}
	if s.config != nil && s.config.Server.Debug.RuntimeEndpoints {
		definitions = append(definitions,
			definition{"/debug/vars", "debugVars", http.MethodGet, http.HandlerFunc(s.handleDebugVars)},
			definition{"/debug/memory", "debugMemory", http.MethodGet, http.HandlerFunc(s.handleDebugMemory)},
			definition{"/debug/goroutines", "debugGoroutines", http.MethodGet, http.HandlerFunc(s.handleDebugGoroutines)},
		)
	}
	definitions = append(definitions,
		definition{"/debug/config", "debugConfig", http.MethodGet, http.HandlerFunc(s.handleDebugConfig)},
		definition{"/debug/routes", "debugRoutes", http.MethodGet, http.HandlerFunc(s.handleDebugRoutes)},
		definition{"/debug/cache", "debugCache", http.MethodGet, http.HandlerFunc(s.handleDebugCache)},
		definition{"/debug/db", "debugDb", http.MethodGet, http.HandlerFunc(s.handleDebugDB)},
		definition{"/debug/scheduler", "debugScheduler", http.MethodGet, http.HandlerFunc(s.handleDebugScheduler)},
		definition{"/debug/components", "debugComponents", http.MethodGet, http.HandlerFunc(s.handleDebugComponents)},
		definition{"/debug/error500", "debugError500", http.MethodGet, http.HandlerFunc(s.handleDebugError)},
	)
	result := make([]apiroute.Route, 0, len(definitions))
	for _, definition := range definitions {
		handler := s.RequireOperator(definition.handler.ServeHTTP)
		result = append(result, add(definition.method, definition.path, definition.id, "Debug diagnostics", "operator", false, true, true, handler))
	}
	return result
}

func (s *Server) torRouteDefinitions(add func(string, string, string, string, string, bool, bool, bool, http.HandlerFunc) apiroute.Route) []apiroute.Route {
	definitions := []struct {
		path    string
		id      string
		method  string
		handler http.HandlerFunc
	}{
		{"/server/tor/status", "torStatus", http.MethodGet, s.handleTorInternalStatus},
		{"/server/tor/validate", "torValidate", http.MethodPost, s.handleTorInternalValidate},
		{"/server/tor/restart", "torRestart", http.MethodPost, s.handleTorInternalRestart},
		{"/server/tor/regenerate", "torRegenerate", http.MethodPost, s.handleTorInternalRegenerate},
		{"/server/tor/vanity/start", "torVanityStart", http.MethodPost, s.handleTorInternalVanityStart},
		{"/server/tor/vanity/stop", "torVanityStop", http.MethodPost, s.handleTorInternalVanityStop},
		{"/server/tor/vanity/apply", "torVanityApply", http.MethodPost, s.handleTorInternalVanityApply},
		{"/server/tor/import-keys", "torImportKeys", http.MethodPost, s.handleTorInternalImportKeys},
	}
	result := make([]apiroute.Route, 0, len(definitions))
	for _, definition := range definitions {
		result = append(result, add(definition.method, definition.path, definition.id, "Local Tor maintenance control", "none", false, true, false, s.loopbackOnly(torMethodOnly(definition.method, definition.handler))))
	}
	return result
}
