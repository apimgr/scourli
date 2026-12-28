package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/apimgr/scourli/src/common/closeutil"
)

var errGraphQLRouteUnavailable = errors.New("API route is unavailable")

// APIRequestForGraphQL routes an API REST request through the registered API mux.
func (h *Handler) APIRequestForGraphQL(ctx context.Context, request *http.Request, method, path string, input interface{}) (map[string]interface{}, error) {
	if request == nil || h.apiRoutes == nil {
		return nil, errGraphQLRouteUnavailable
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return nil, errGraphQLRouteUnavailable
	}
	parsed, err := url.ParseRequestURI(path)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/api/") || strings.HasSuffix(parsed.Path, "/graphql") || strings.HasSuffix(parsed.Path, "/mcp") {
		return nil, errGraphQLRouteUnavailable
	}
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil || len(encoded) > 64<<10 {
			return nil, errGraphQLRouteUnavailable
		}
		body = bytes.NewReader(encoded)
	}
	routed := httptest.NewRequest(method, parsed.String(), body)
	routed = routed.WithContext(ctx)
	routed.Header = request.Header.Clone()
	routed.Host = request.Host
	routed.RemoteAddr = request.RemoteAddr
	routed.TLS = request.TLS
	if body != nil {
		routed.Header.Set("Content-Type", "application/json")
	}
	recorder := httptest.NewRecorder()
	h.apiRoutes.ServeHTTP(recorder, routed)
	response := recorder.Result()
	defer closeutil.Close(response.Body)
	data, err := io.ReadAll(io.LimitReader(response.Body, (4<<20)+1))
	if err != nil || len(data) > 4<<20 {
		return nil, errGraphQLRouteUnavailable
	}
	var payload interface{}
	if json.Unmarshal(data, &payload) != nil {
		payload = string(data)
	}
	return map[string]interface{}{"status": response.StatusCode, "body": payload}, nil
}

func (h *Handler) runGraphQLRoute(ctx context.Context, request *http.Request, path, method string, body []byte, handler http.HandlerFunc) (*httptest.ResponseRecorder, error) {
	if request == nil || handler == nil {
		return nil, errGraphQLRouteUnavailable
	}
	clone := request.Clone(ctx)
	clone.Method = method
	clone.URL = new(url.URL)
	*clone.URL = *request.URL
	clone.URL.Path = path
	clone.Body = http.NoBody
	if len(body) != 0 {
		clone.Body = io.NopCloser(bytes.NewReader(body))
	}
	response := httptest.NewRecorder()
	handler(response, clone)
	if response.Code < http.StatusOK || response.Code >= http.StatusMultipleChoices {
		return nil, errGraphQLRouteUnavailable
	}
	return response, nil
}

// ServerPageForGraphQL calls the same handler used by the public REST page route.
func (h *Handler) ServerPageForGraphQL(ctx context.Context, request *http.Request, name string) (interface{}, error) {
	path := h.apiPrefix() + "/server/" + name
	var handler http.HandlerFunc
	switch name {
	case "about":
		handler = h.handleServerAbout
	case "privacy":
		handler = h.handleServerPrivacy
	case "help":
		handler = h.handleServerHelp
	case "terms":
		handler = h.handleServerTerms
	case "dpo":
		handler = h.handleServerDPO
	case "security":
		handler = h.handleServerSecurity
	case "security/policy":
		handler = h.handleServerSecurityPolicy
	case "security/thanks":
		handler = h.handleServerSecurityThanks
	default:
		return nil, errGraphQLRouteUnavailable
	}
	response, err := h.runGraphQLRoute(ctx, request, path, http.MethodGet, nil, handler)
	if err != nil {
		return nil, err
	}
	var envelope APIResponse
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		return nil, errGraphQLRouteUnavailable
	}
	return envelope.Data, nil
}

// PreferencesToolsForGraphQL returns the same read-only descriptor as the REST tools endpoint.
func (h *Handler) PreferencesToolsForGraphQL(ctx context.Context, request *http.Request) (interface{}, error) {
	response, err := h.runGraphQLRoute(ctx, request, h.apiPrefix()+"/server/preferences/tools", http.MethodGet, nil, h.handlePreferencesTools)
	if err != nil {
		return nil, err
	}
	var envelope APIResponse
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || !envelope.OK {
		return nil, errGraphQLRouteUnavailable
	}
	return envelope.Data, nil
}

// ContactForGraphQL routes contact reads and submissions through the REST handler.
func (h *Handler) ContactForGraphQL(ctx context.Context, request *http.Request, method string, input map[string]interface{}) (interface{}, error) {
	var body []byte
	if method == http.MethodPost {
		encoded, err := json.Marshal(input)
		if err != nil {
			return nil, errGraphQLRouteUnavailable
		}
		body = encoded
	} else if method != http.MethodGet {
		return nil, errGraphQLRouteUnavailable
	}
	response, err := h.runGraphQLRoute(ctx, request, h.apiPrefix()+"/server/contact", method, body, h.handleServerContact)
	if err != nil {
		return nil, err
	}
	var envelope APIResponse
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || !envelope.OK {
		return nil, errGraphQLRouteUnavailable
	}
	return envelope.Data, nil
}

// PreferencesExportForGraphQL uses the REST export handler so cookie fallback and URL encoding stay identical.
func (h *Handler) PreferencesExportForGraphQL(ctx context.Context, request *http.Request) (interface{}, error) {
	response, err := h.runGraphQLRoute(ctx, request, h.apiPrefix()+"/server/preferences/sync", http.MethodGet, nil, h.handleServerPreferencesExport)
	if err != nil {
		return nil, err
	}
	var envelope APIResponse
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || !envelope.OK {
		return nil, errGraphQLRouteUnavailable
	}
	return envelope.Data, nil
}

// PreferencesImportForGraphQL uses the REST import handler and returns its cookies for the GraphQL HTTP response.
func (h *Handler) PreferencesImportForGraphQL(ctx context.Context, request *http.Request, values url.Values) (interface{}, []string, error) {
	if request == nil {
		return nil, nil, errGraphQLRouteUnavailable
	}
	clone := request.Clone(ctx)
	clone.Method = http.MethodGet
	clone.URL = new(url.URL)
	*clone.URL = *request.URL
	clone.URL.Path = h.apiPrefix() + "/server/preferences/sync/import"
	clone.URL.RawQuery = values.Encode()
	response := httptest.NewRecorder()
	h.handleServerPreferencesImport(response, clone)
	var envelope APIResponse
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || !envelope.OK {
		return nil, nil, errGraphQLRouteUnavailable
	}
	return envelope.Data, response.Header().Values("Set-Cookie"), nil
}

// AutodiscoverForGraphQL uses the versionless discovery endpoint implementation.
func (h *Handler) AutodiscoverForGraphQL(ctx context.Context, request *http.Request) (interface{}, error) {
	response, err := h.runGraphQLRoute(ctx, request, "/api/autodiscover", http.MethodGet, nil, h.handleAutodiscover)
	if err != nil {
		return nil, err
	}
	var envelope APIResponse
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || !envelope.OK {
		return nil, errGraphQLRouteUnavailable
	}
	return envelope.Data, nil
}
