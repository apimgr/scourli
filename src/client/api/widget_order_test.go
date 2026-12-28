package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	searchapi "github.com/apimgr/scourli/src/api"
)

func TestWidgetOrderClientReadsAndUpdates(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != searchapi.APIPrefix+"/server/preferences/widgets" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"ok":true,"data":{"widgets":["clock","weather"]}}`))
			return
		}
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s", r.Method)
		}
		var request WidgetOrderUpdate
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if request.Widget != "weather" || request.Direction != "up" {
			t.Fatalf("request = %#v", request)
		}
		_, _ = w.Write([]byte(`{"ok":true,"data":{"widgets":["clock","weather"],"consent_required":true}}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 5)
	current, err := client.GetWidgetOrder()
	if err != nil {
		t.Fatalf("GetWidgetOrder(): %v", err)
	}
	if !reflect.DeepEqual(current.Widgets, []string{"clock", "weather"}) {
		t.Fatalf("GetWidgetOrder() = %#v", current)
	}
	updated, err := client.UpdateWidgetOrder(WidgetOrderUpdate{Widget: "weather", Direction: "up"})
	if err != nil {
		t.Fatalf("UpdateWidgetOrder(): %v", err)
	}
	if !updated.ConsentRequired || !reflect.DeepEqual(updated.Widgets, []string{"clock", "weather"}) {
		t.Fatalf("UpdateWidgetOrder() = %#v", updated)
	}
}
