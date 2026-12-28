package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBuildStampCookieSecureDependsOnI2PRequest(t *testing.T) {
	for _, tc := range []struct {
		name       string
		host       string
		address    string
		enabled    bool
		wantSecure bool
	}{
		{name: "public host", host: "search.example.test", wantSecure: true},
		{name: "disabled I2P host", host: "search.b32.i2p", address: "search.b32.i2p", wantSecure: true},
		{name: "unset I2P address", host: "search.b32.i2p", enabled: true, wantSecure: true},
		{name: "unmatched I2P host", host: "other.b32.i2p", address: "search.b32.i2p", enabled: true, wantSecure: true},
		{name: "matched I2P host", host: "search.b32.i2p", address: "search.b32.i2p", enabled: true, wantSecure: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/server/about", nil)
			w := httptest.NewRecorder()
			applyBuildStampCookie(w.Header(), r, http.StatusOK, func(r *http.Request) bool {
				return matchesI2PAddress(tc.enabled, tc.address, r)
			})

			cookies := w.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("build stamp cookies = %d, want 1", len(cookies))
			}
			if cookies[0].Name != "scourli_build" {
				t.Errorf("cookie name = %q, want scourli_build", cookies[0].Name)
			}
			if cookies[0].Secure != tc.wantSecure {
				t.Errorf("cookie Secure = %v, want %v", cookies[0].Secure, tc.wantSecure)
			}
		})
	}
}

func TestMatchesI2PAddressRequiresEnabledExactHost(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://search.b32.i2p/server/about", nil)
	for _, tc := range []struct {
		name    string
		enabled bool
		address string
		want    bool
	}{
		{name: "disabled", address: "search.b32.i2p", want: false},
		{name: "address unset", enabled: true, want: false},
		{name: "different address", enabled: true, address: "other.b32.i2p", want: false},
		{name: "exact address", enabled: true, address: "search.b32.i2p", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesI2PAddress(tc.enabled, tc.address, r); got != tc.want {
				t.Errorf("matchesI2PAddress() = %v, want %v", got, tc.want)
			}
		})
	}
}
