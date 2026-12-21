package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/scourli/src/common/httputil"
)

func TestOnionRequestRequiresMatchedRuntimeAddress(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://unconfigured.onion/", nil)
	if isOnionRequest(nil, r) {
		t.Fatal("unconfigured .onion host was classified as Tor")
	}
	r = httputil.WithOverlayURLContext(r, "configured.onion", "", false)
	if isOnionRequest(nil, r) {
		t.Fatal("mismatched runtime onion address was classified as Tor")
	}
	r = httputil.WithOverlayURLContext(r, "unconfigured.onion", "", false)
	if !isOnionRequest(nil, r) {
		t.Fatal("matched runtime onion address was not classified as Tor")
	}
}
