package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/mode"
	"github.com/apimgr/scourli/src/model"
)

func writeResponseText(w io.Writer, value string) {
	if _, err := io.WriteString(w, value); err != nil {
		slog.Debug("failed to write HTTP response", "error", err)
	}
}

func writeResponseBytes(w io.Writer, value []byte) {
	if _, err := w.Write(value); err != nil {
		slog.Debug("failed to write HTTP response", "error", err)
	}
}

func writeResponseFormatted(w io.Writer, format string, args ...any) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		slog.Debug("failed to write formatted HTTP response", "error", err)
	}
}

// respondJSON writes a JSON response with the given status code.
// Per AI.md PART 6: used by debug endpoint handlers.
func respondJSON(w http.ResponseWriter, status int, v any) {
	v = output.SanitizeJSON(v, mode.IsAppModeProd())
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(v); err != nil {
		slog.Error("failed to encode HTTP JSON response", "error", err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		if _, writeErr := io.WriteString(w, `{"ok":false,"error":"SERVER_ERROR","message":"failed to encode response"}`+"\n"); writeErr != nil {
			slog.Debug("failed to write HTTP JSON error response", "error", writeErr)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(body.Bytes()); err != nil {
		slog.Debug("failed to write HTTP JSON response", "error", err)
	}
}

// mapHTTPStatusToCode returns the canonical machine-readable error code for an HTTP status.
// Per AI.md PART 9: error field must be a machine-readable code, not http.StatusText.
func mapHTTPStatusToCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "BAD_REQUEST"
	case http.StatusUnauthorized:
		return "UNAUTHORIZED"
	case http.StatusForbidden:
		return "FORBIDDEN"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusMethodNotAllowed:
		return model.ErrCodeMethodNotAllowed
	case http.StatusNotAcceptable:
		return model.ErrCodeNotAcceptable
	case http.StatusRequestTimeout:
		return model.ErrCodeRequestTimeout
	case http.StatusRequestEntityTooLarge:
		return model.ErrCodeContentTooLarge
	case http.StatusUnsupportedMediaType:
		return model.ErrCodeUnsupportedMediaType
	case http.StatusUnprocessableEntity:
		return "VALIDATION_FAILED"
	case http.StatusConflict:
		return "CONFLICT"
	case http.StatusBadGateway:
		return "UPSTREAM_ERROR"
	case http.StatusTooManyRequests:
		return "RATE_LIMITED"
	case http.StatusServiceUnavailable:
		return "MAINTENANCE"
	case http.StatusInternalServerError:
		return "SERVER_ERROR"
	default:
		return "SERVER_ERROR"
	}
}

// respondError writes a JSON error response using the spec-required format.
// Per AI.md PART 14, details is omitted when the error has no structured context.
func respondError(w http.ResponseWriter, status int, message string) {
	body := output.AllowFields(map[string]interface{}{
		"ok":      false,
		"error":   mapHTTPStatusToCode(status),
		"message": message,
	}, "ok", "error", "message", "_debug")
	if mode.IsDebugEnabled() {
		body = output.AllowFields(map[string]interface{}{
			"ok": false, "error": mapHTTPStatusToCode(status), "message": message,
			"_debug": output.AllowFields(map[string]any{"error_code": mapHTTPStatusToCode(status), "http_status": status}, "error_code", "http_status"),
		}, "ok", "error", "message", "_debug")
	}
	respondJSON(w, status, body)
}

// respondOK writes a JSON success response using the spec-required envelope.
// Per AI.md PART 14: every success response, including single-item results,
// must be {"ok":true,"data":...} — never a bare object.
func respondOK(w http.ResponseWriter, status int, data any) {
	respondJSON(w, status, output.AllowFields(map[string]interface{}{
		"ok":   true,
		"data": data,
	}, "ok", "data"))
}
