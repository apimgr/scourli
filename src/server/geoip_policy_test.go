package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestGeoIPCountryPolicy(t *testing.T) {
	tests := []struct {
		name             string
		country          string
		found            bool
		failed           bool
		countryAvailable bool
		config           config.GeoIPConfig
		want             bool
	}{
		{name: "unknown defaults allow", countryAvailable: true, config: config.GeoIPConfig{UnknownBehavior: "allow"}},
		{name: "unknown explicit block", countryAvailable: true, config: config.GeoIPConfig{UnknownBehavior: "block"}, want: true},
		{name: "missing country database skips blocking", config: config.GeoIPConfig{UnknownBehavior: "block"}},
		{name: "lookup failure always fails open", countryAvailable: true, failed: true, config: config.GeoIPConfig{UnknownBehavior: "block"}},
		{name: "known denied country", country: "RU", found: true, countryAvailable: true, config: config.GeoIPConfig{DenyCountries: []string{"RU"}}, want: true},
		{name: "known allowed country", country: "US", found: true, countryAvailable: true, config: config.GeoIPConfig{AllowedCountries: []string{"US"}}},
		{name: "outside allowlist", country: "CA", found: true, countryAvailable: true, config: config.GeoIPConfig{AllowedCountries: []string{"US"}}, want: true},
		{name: "unknown behavior is independent of country allowlist", countryAvailable: true, config: config.GeoIPConfig{AllowedCountries: []string{"US"}, UnknownBehavior: "block"}, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := geoIPCountryDenied(test.country, test.found, test.failed, test.countryAvailable, test.config); got != test.want {
				t.Fatalf("geoIPCountryDenied() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestGeoBlockUsesActiveTorHostBehaviorWithoutGeoIPDatabase(t *testing.T) {
	for _, test := range []struct {
		name        string
		behavior    string
		requestHost string
		wantStatus  int
	}{
		{name: "explicitly blocked active onion host", behavior: "block", requestHost: "active-example.onion", wantStatus: http.StatusForbidden},
		{name: "allowed active onion host", behavior: "allow", requestHost: "active-example.onion", wantStatus: http.StatusNoContent},
		{name: "other host is not classified as tor", behavior: "block", requestHost: "clearnet.example", wantStatus: http.StatusNoContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.DefaultServerConfig()
			cfg.Server.GeoIP.TorBehavior = test.behavior
			middleware := NewMiddleware(cfg, nil)
			middleware.SetTorAddressResolver(func() string { return "active-example.onion" })
			handler := middleware.GeoBlock(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			request := httptest.NewRequest(http.MethodGet, "http://"+test.requestHost+"/", nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}
		})
	}
}

func TestMiddlewareIsTorHostRequiresExactRuntimeAddress(t *testing.T) {
	middleware := NewMiddleware(config.DefaultServerConfig(), nil)
	middleware.SetTorAddressResolver(func() string { return "active-example.onion" })
	for _, test := range []struct {
		host string
		want bool
	}{
		{host: "active-example.onion", want: true},
		{host: "ACTIVE-EXAMPLE.ONION:80", want: true},
		{host: "other-example.onion", want: false},
		{host: "active-example.onion.evil", want: false},
	} {
		request := httptest.NewRequest(http.MethodGet, "http://"+test.host+"/", nil)
		if got := middleware.isTorHost(request); got != test.want {
			t.Errorf("isTorHost(%q) = %t, want %t", test.host, got, test.want)
		}
	}
}
