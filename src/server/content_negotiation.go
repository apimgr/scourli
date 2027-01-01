package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/common/httputil"
	"golang.org/x/net/html"
)

func (s *Server) contentNegotiationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rootHealthAlias := s != nil && s.config != nil && s.config.Server.Healthz.Root.Enabled && (r.URL.Path == "/healthz" || r.URL.Path == "/healthz.txt")
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" || r.URL.Path == "/server/healthz" || rootHealthAlias || strings.HasPrefix(r.URL.Path, "/server/metrics") || r.URL.Path == "/metrics" || strings.HasPrefix(r.URL.Path, "/metrics/") || strings.HasPrefix(r.URL.Path, "/.well-known/") || strings.HasPrefix(r.URL.Path, "/static/") || strings.HasSuffix(r.URL.Path, ".xml") || r.URL.Path == "/robots.txt" || r.URL.Path == "/llms.txt" {
			next.ServeHTTP(w, r)
			return
		}
		addFrontendVary(w.Header())
		if strings.HasSuffix(r.URL.Path, ".txt") {
			clone := r.Clone(r.Context())
			urlCopy := *r.URL
			urlCopy.Path = strings.TrimSuffix(urlCopy.Path, ".txt")
			urlCopy.RawPath = ""
			clone.URL = &urlCopy
			clone.Header = r.Header.Clone()
			clone.Header.Set("Accept", "text/plain")
			next.ServeHTTP(w, clone)
			return
		}

		format := httputil.GetPreferredFormat(r)
		if format == "application/json" {
			apiPath, ok := s.frontendAPIPath(r.URL.Path)
			if !ok {
				localizedHTTPError(w, r, http.StatusNotAcceptable, "errors.not_acceptable")
				return
			}
			clone := r.Clone(r.Context())
			urlCopy := *r.URL
			urlCopy.Path = apiPath
			urlCopy.RawPath = ""
			clone.Header = r.Header.Clone()
			clone.Header.Set("Accept", "application/json")
			if r.Method == http.MethodPost && r.URL.Path == "/server/preferences/sync" {
				query, err := preferenceSyncImportQuery(r)
				if err != nil {
					localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
					return
				}
				urlCopy.Path = api.APIBasePath(s.config) + "/server/preferences/sync/import"
				urlCopy.RawQuery = query.Encode()
				clone.Method = http.MethodGet
				clone.Body = http.NoBody
				clone.ContentLength = 0
			}
			clone.URL = &urlCopy
			s.router.ServeHTTP(w, clone)
			return
		}

		if format != "text/plain" && httputil.IsTextBrowser(r) {
			capture := &frontendResponseCapture{header: make(http.Header)}
			next.ServeHTTP(capture, r)
			body := capture.body.Bytes()
			contentType := strings.ToLower(capture.header.Get("Content-Type"))
			if contentType == "" && len(body) > 0 {
				probe := body
				if len(probe) > 512 {
					probe = probe[:512]
				}
				contentType = strings.ToLower(http.DetectContentType(probe))
				capture.header.Set("Content-Type", contentType)
			}
			if strings.HasPrefix(contentType, "text/html") {
				body = stripHTMLScripts(body)
				body = []byte(indentHTMLResponse(string(body)))
			}
			copyFrontendResponse(w, capture, body)
			return
		}

		if format != "text/plain" {
			addFrontendVary(w.Header())
			next.ServeHTTP(w, r)
			return
		}
		capture := &frontendResponseCapture{header: make(http.Header)}
		next.ServeHTTP(capture, r)
		body := capture.body.Bytes()
		contentType := strings.ToLower(capture.header.Get("Content-Type"))
		if contentType == "" && len(body) > 0 {
			probe := body
			if len(probe) > 512 {
				probe = probe[:512]
			}
			contentType = strings.ToLower(http.DetectContentType(probe))
		}
		if !strings.HasPrefix(contentType, "text/html") {
			addFrontendVary(capture.header)
			copyFrontendResponse(w, capture, body)
			return
		}
		copyFrontendHeaders(w.Header(), capture.header)
		addFrontendVary(w.Header())
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(capture.statusCode())
		_, _ = w.Write([]byte(httputil.HTML2TextConverter(string(body), 80)))
	})
}

func preferenceSyncImportQuery(r *http.Request) (url.Values, error) {
	query := r.URL.Query()
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var body struct {
			Code string `json:"code"`
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 8193))
		if err != nil {
			return nil, err
		}
		if len(data) > 8192 {
			return nil, errors.New("request body exceeds 8192 bytes")
		}
		if err := json.Unmarshal(data, &body); err != nil {
			return nil, err
		}
		if len(body.Code) > 2048 {
			body.Code = ""
		}
		if _, exists := query["code"]; !exists {
			query.Set("code", body.Code)
		}
		return query, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	if _, exists := query["code"]; !exists {
		query.Set("code", r.PostForm.Get("code"))
	}
	return query, nil
}

// stripHTMLScripts creates the text-browser HTML variant from the fully
// server-rendered page. Forms, links, and content remain in the response;
// scripts are omitted because these clients cannot execute JavaScript.
func stripHTMLScripts(source []byte) []byte {
	tokenizer := html.NewTokenizer(bytes.NewReader(source))
	tokenizer.SetMaxBuf(len(source) + 1)
	var result bytes.Buffer
	inScript := false
	for {
		tokenType := tokenizer.Next()
		raw := tokenizer.Raw()
		token := tokenizer.Token()
		switch tokenType {
		case html.ErrorToken:
			if tokenizer.Err() == io.EOF {
				return result.Bytes()
			}
			return source
		case html.StartTagToken, html.SelfClosingTagToken:
			if strings.EqualFold(token.Data, "script") {
				if tokenType == html.StartTagToken {
					inScript = true
				}
				continue
			}
		case html.EndTagToken:
			if strings.EqualFold(token.Data, "script") {
				inScript = false
				continue
			}
		}
		if !inScript {
			_, _ = result.Write(raw)
		}
	}
}

func (s *Server) frontendAPIPath(path string) (string, bool) {
	if apiPath, ok := frontendAPIPathForPrefix(path, api.APIBasePath(s.config)); ok {
		return apiPath, true
	}
	if s == nil || s.config == nil {
		return "", false
	}
	switch {
	case path == "/healthz" && s.config.Server.Healthz.Root.Enabled:
		return api.APIBasePath(s.config) + "/server/healthz", true
	default:
		return "", false
	}
}

func addFrontendVary(header http.Header) {
	for _, wanted := range []string{"Accept", "User-Agent"} {
		present := false
		for _, value := range header.Values("Vary") {
			for _, field := range strings.Split(value, ",") {
				if strings.EqualFold(strings.TrimSpace(field), wanted) || strings.TrimSpace(field) == "*" {
					present = true
				}
			}
		}
		if !present {
			header.Add("Vary", wanted)
		}
	}
}

func frontendAPIPath(path string) (string, bool) {
	return frontendAPIPathForPrefix(path, api.APIBasePath())
}

func frontendAPIPathForPrefix(path, prefix string) (string, bool) {
	switch path {
	case "/":
		return prefix + "/homepage", true
	case "/alerts", "/alerts/new", "/alerts/created":
		return prefix + path, true
	case "/search":
		return prefix + "/search", true
	case "/server/preferences/sync/import":
		return prefix + "/server/preferences/sync/import", true
	case "/server/about", "/server/privacy", "/server/dpo", "/server/help", "/server/help/mcp", "/server/terms", "/server/contact", "/server/preferences", "/server/security", "/server/security/policy", "/server/security/thanks", "/server/healthz", "/server/preferences/tools", "/server/preferences/sync":
		return prefix + path, true
	default:
		if strings.HasPrefix(path, "/alerts/manage/") {
			token := strings.TrimPrefix(path, "/alerts/manage/")
			if token != "" && !strings.Contains(token, "/") {
				return prefix + "/alerts/" + token, true
			}
		}
		if strings.HasPrefix(path, "/direct/") {
			return prefix + path, true
		}
		return "", false
	}
}

type frontendResponseCapture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *frontendResponseCapture) Header() http.Header { return c.header }

func (c *frontendResponseCapture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

func (c *frontendResponseCapture) Write(body []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(body)
}

func (c *frontendResponseCapture) statusCode() int {
	if c.status == 0 {
		return http.StatusOK
	}
	return c.status
}

func copyFrontendHeaders(dst, src http.Header) {
	for key, values := range src {
		if strings.EqualFold(key, "Content-Length") || strings.EqualFold(key, "Content-Encoding") {
			continue
		}
		dst[key] = append([]string(nil), values...)
	}
}

func copyFrontendResponse(w http.ResponseWriter, capture *frontendResponseCapture, body []byte) {
	copyFrontendHeaders(w.Header(), capture.header)
	w.WriteHeader(capture.statusCode())
	_, _ = w.Write(body)
}
