package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/apimgr/scourli/src/common/prefsync"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/widget"
)

func (h *Handler) handleWidgetOrder(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	manager := h.widgetManager
	if manager == nil {
		cfg := &config.WidgetsConfig{}
		if h.config != nil {
			cfg = &h.config.Search.Widgets
		}
		manager = widget.NewManager(cfg)
	}
	known := make(map[string]bool)
	for _, item := range manager.GetAllWidgets() {
		known[string(item.Type)] = true
	}
	defaults := prefsync.NormalizeWidgetOrder(manager.GetDefaultWidgets(), known)
	current := prefsync.WidgetOrderFromCookie(r, defaults, known)
	if r.Method == http.MethodGet {
		h.writeWidgetOrder(w, http.StatusOK, widgetOrderResponse{Widgets: current})
		return
	}
	if r.Method != http.MethodPost {
		h.errorResponse(w, http.StatusMethodNotAllowed, "Method not allowed", r.Method, r)
		return
	}
	var input widgetOrderRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&input)
	if err == nil {
		var trailing json.RawMessage
		switch err = decoder.Decode(&trailing); err {
		case io.EOF:
			err = nil
		case nil:
			err = errors.New("multiple JSON values")
		}
	}
	if err != nil {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			h.errorResponse(w, http.StatusRequestEntityTooLarge, "CONTENT_TOO_LARGE", "", r)
			return
		}
		h.errorResponse(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body", r)
		return
	}
	var ordered []string
	if input.Widgets != nil {
		ordered = prefsync.NormalizeWidgetOrder(input.Widgets, known)
	} else {
		if input.Widget == "" || input.Direction == "" {
			h.errorResponse(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "widgets or widget and direction are required", r)
			return
		}
		var moved bool
		ordered, moved = prefsync.MoveWidgetOrder(current, input.Widget, input.Direction)
		if !moved || !known[input.Widget] {
			h.errorResponse(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "widget order change is invalid", r)
			return
		}
	}
	if !preferenceCookiesAllowed(r, h.config) {
		h.writeWidgetOrder(w, http.StatusOK, widgetOrderResponse{Widgets: current, ConsentRequired: true})
		return
	}
	ordered = prefsync.SetWidgetOrderCookie(w, r, ordered, known)
	h.writeWidgetOrder(w, http.StatusOK, widgetOrderResponse{Widgets: ordered})
}

func (h *Handler) writeWidgetOrder(w http.ResponseWriter, status int, data widgetOrderResponse) {
	h.jsonResponse(w, status, &routeAPIResponse[widgetOrderResponse]{OK: true, Data: data, Meta: &APIMeta{Version: h.apiVersion()}})
}
