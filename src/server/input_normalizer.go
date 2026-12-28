package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/config"

	"github.com/apimgr/scourli/src/common/i18n"
)

type normalizedFormBodyDigestKey struct{}

type formBodyDigestReader struct {
	io.ReadCloser
	digest hash.Hash
}

func (reader *formBodyDigestReader) Read(buffer []byte) (int, error) {
	n, err := reader.ReadCloser.Read(buffer)
	if n > 0 {
		_, _ = reader.digest.Write(buffer[:n])
	}
	return n, err
}

func (s *Server) normalizeRequestInputs(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := normalizeQueryInputs(r); err != nil {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
			} else {
				message := i18n.RequestString(r, "errors.bad_request")
				s.handleError(w, r, http.StatusBadRequest, message, message)
			}
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/server/contact" && r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxContactBodyBytes)
		}
		removeMultipartFiles, err := normalizeFormInputs(r)
		if removeMultipartFiles != nil {
			defer removeMultipartFiles()
		}
		if err != nil {
			status := http.StatusBadRequest
			messageKey := "errors.bad_request"
			var maxBytesError *http.MaxBytesError
			if errors.As(err, &maxBytesError) {
				status = http.StatusRequestEntityTooLarge
				messageKey = "errors.request_too_large"
			}
			if strings.HasPrefix(r.URL.Path, "/api/") {
				localizedHTTPError(w, r, status, messageKey)
			} else {
				message := i18n.RequestString(r, messageKey)
				s.handleError(w, r, status, message, message)
			}
			return
		}
		maxBodySize := int64(10 << 20)
		if s != nil && s.middleware != nil {
			maxBodySize = s.middleware.MaxBodySizeBytes()
		}
		normalizeJSONInputs(r, maxBodySize)
		next.ServeHTTP(w, r)
	})
}

func normalizeQueryInputs(r *http.Request) error {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return err
	}
	for key, entries := range values {
		for index := range entries {
			entries[index] = strings.TrimSpace(entries[index])
		}
		values[key] = entries
	}
	r.URL.RawQuery = values.Encode()
	return nil
}

func normalizeFormInputs(r *http.Request) (func(), error) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Body == nil {
		return nil, nil
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, nil
	}
	switch mediaType {
	case "application/x-www-form-urlencoded":
		digest := sha256.New()
		r.Body = &formBodyDigestReader{ReadCloser: r.Body, digest: digest}
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		*r = *r.WithContext(context.WithValue(r.Context(), normalizedFormBodyDigestKey{}, digest.Sum(nil)))
	case "multipart/form-data":
		digest := sha256.New()
		r.Body = &formBodyDigestReader{ReadCloser: r.Body, digest: digest}
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			if r.MultipartForm == nil {
				return nil, err
			}
			return removeMultipartForm(r.MultipartForm), err
		}
		*r = *r.WithContext(context.WithValue(r.Context(), normalizedFormBodyDigestKey{}, digest.Sum(nil)))
	default:
		return nil, nil
	}
	if err := normalizeFormValues(r.URL.Path, r.PostForm); err != nil {
		if r.MultipartForm != nil {
			return removeMultipartForm(r.MultipartForm), err
		}
		return nil, err
	}
	if err := normalizeFormValues(r.URL.Path, r.Form); err != nil {
		if r.MultipartForm != nil {
			return removeMultipartForm(r.MultipartForm), err
		}
		return nil, err
	}
	if r.MultipartForm == nil {
		return nil, nil
	}
	return removeMultipartForm(r.MultipartForm), nil
}

type formInputKind uint8

const (
	formInputText formInputKind = iota
	formInputSecret
	formInputPastedToken
)

var formInputKinds = map[string]map[string]formInputKind{
	// The template renders this as type=password, but it is a pasted API token,
	// which PART 1 explicitly classifies as ordinary trimmed text.
	"/server/preferences/token/restore": {
		"owner_token": formInputPastedToken,
	},
}

func normalizeFormValues(path string, values url.Values) error {
	for field, entries := range values {
		for index := range entries {
			if formInputKindFor(path, field) == formInputSecret {
				if strings.TrimSpace(entries[index]) != entries[index] {
					return errors.New("password input has surrounding whitespace")
				}
				continue
			}
			entries[index] = strings.TrimSpace(entries[index])
		}
		values[field] = entries
	}
	return nil
}

func parseFormBoolean(values url.Values, field string) (bool, error) {
	return config.ParseBool(values.Get(field), false)
}

func parseFormBooleans(values url.Values, fields ...string) (map[string]bool, error) {
	parsed := make(map[string]bool, len(fields))
	for _, field := range fields {
		value, err := parseFormBoolean(values, field)
		if err != nil {
			return nil, fmt.Errorf("invalid boolean field %q", field)
		}
		parsed[field] = value
	}
	return parsed, nil
}

func formInputKindFor(path, field string) formInputKind {
	fields, ok := formInputKinds[path]
	if !ok {
		return formInputText
	}
	kind, ok := fields[field]
	if !ok {
		return formInputText
	}
	return kind
}

func removeMultipartForm(form *multipart.Form) func() {
	return func() {
		if err := form.RemoveAll(); err != nil {
			slog.Warn("failed to remove multipart request files", "error", err)
		}
	}
}

func normalizeJSONInputs(r *http.Request, maxBodySize int64) {
	if r.Body == nil || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
		return
	}
	if isBrowserReportRoute(r.URL.Path) && mediaType == "application/reports+json" {
		return
	}
	if maxBodySize < 1 {
		maxBodySize = 10 << 20
	}
	original, err := io.ReadAll(io.LimitReader(r.Body, maxBodySize+1))
	if err != nil {
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(original), r.Body))
		return
	}
	if int64(len(original)) > maxBodySize {
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(original), r.Body))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(original))
	decoder := json.NewDecoder(bytes.NewReader(original))
	decoder.UseNumber()
	var payload any
	if err := decoder.Decode(&payload); err != nil {
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return
	}
	if isMCPRoute(r.URL.Path) {
		payload = trimMCPJSON(payload)
	} else if isGraphQLRoute(r.URL.Path) {
		payload = trimGraphQLJSON(payload)
	} else {
		payload = trimJSONStrings(payload)
	}
	normalized, err := json.Marshal(payload)
	if err != nil {
		slog.Error("failed to encode normalized JSON request", "error", err)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(normalized))
	r.ContentLength = int64(len(normalized))
	r.Header.Set("Content-Length", strconv.Itoa(len(normalized)))
}

func isBrowserReportRoute(path string) bool {
	return strings.HasPrefix(path, "/api/") && strings.Contains(path, "/server/reports/")
}

func isGraphQLRoute(path string) bool {
	return path == "/api/graphql" || strings.HasPrefix(path, "/api/") && strings.HasSuffix(path, "/server/graphql")
}

func trimGraphQLJSON(value any) any {
	root, ok := value.(map[string]any)
	if !ok {
		return trimJSONStrings(value)
	}
	for key, entry := range root {
		switch key {
		case "operationName", "extensions":
			continue
		case "query":
			if query, isString := entry.(string); isString {
				root[key] = strings.TrimSpace(query)
			}
		case "variables":
			root[key] = trimJSONStrings(entry)
		default:
			root[key] = trimJSONStrings(entry)
		}
	}
	return root
}

func isMCPRoute(path string) bool {
	switch path {
	case "/mcp", "/api/mcp":
		return true
	default:
		return strings.HasPrefix(path, "/api/") && strings.HasSuffix(path, "/server/mcp")
	}
}

func trimMCPJSON(value any) any {
	root, ok := value.(map[string]any)
	if !ok {
		return trimJSONStrings(value)
	}
	for key, entry := range root {
		if key == "jsonrpc" || key == "id" || key == "method" || key == "_meta" {
			continue
		}
		if key == "params" {
			root[key] = trimMCPParams(entry)
			continue
		}
		root[key] = trimJSONStrings(entry)
	}
	return root
}

func trimMCPParams(value any) any {
	params, ok := value.(map[string]any)
	if !ok {
		return trimJSONStrings(value)
	}
	for key, entry := range params {
		if key == "name" || key == "uri" || key == "_meta" {
			continue
		}
		params[key] = trimJSONStrings(entry)
	}
	return params
}

func trimJSONStrings(value any) any {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case []any:
		for index, entry := range typed {
			typed[index] = trimJSONStrings(entry)
		}
		return typed
	case map[string]any:
		for key, entry := range typed {
			typed[key] = trimJSONStrings(entry)
		}
		return typed
	}
	return value
}
