package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/mode"
)

type debugErrorContextKey struct{}

func withErrorDebugContext(r *http.Request, values map[string]any) *http.Request {
	if r == nil || len(values) == 0 {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), debugErrorContextKey{}, values))
}

// localizedHTTPError writes a canonical JSON error response with the given HTTP status code.
// Per AI.md PART 9: error field is a machine-readable code; message is the localized string.
// The optional details field is omitted when the response has no structured context.
func localizedHTTPError(w http.ResponseWriter, r *http.Request, status int, key string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := struct {
		OK      bool              `json:"ok"`
		Error   string            `json:"error"`
		Message string            `json:"message"`
		Details map[string]string `json:"details,omitempty"`
		Debug   map[string]any    `json:"_debug,omitempty" dev_only:"true"`
	}{
		OK:      false,
		Error:   mapHTTPStatusToCode(status),
		Message: i18n.RequestString(r, key),
		Details: map[string]string{},
	}
	if mode.IsDebugEnabled() {
		body.Debug = map[string]any{"error_code": body.Error, "http_status": status}
		if r != nil {
			if values, ok := r.Context().Value(debugErrorContextKey{}).(map[string]any); ok {
				for key, value := range values {
					body.Debug[key] = value
				}
			}
		}
	}
	bodyValue := output.SanitizeJSON(body, mode.IsAppModeProd())
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(bodyValue); err != nil {
		slog.Debug("failed to encode HTTP error response", "error", err)
	}
}

func localizedTextHTTPError(w http.ResponseWriter, r *http.Request, status int, key string) {
	http.Error(w, i18n.RequestString(r, key), status)
}

func recoveryErrorLanguage(r *http.Request) (string, string) {
	lang := i18n.RequestLanguage(r)
	dir := "ltr"
	if manager, err := i18n.CachedDefaultManager(); err == nil && manager != nil {
		dir = manager.NewTranslator(lang).Dir()
	}
	return lang, dir
}
