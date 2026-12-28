package server

import (
	"reflect"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestHTTPSOnlyListenerHasNoHTTPOrigin(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Port = 0
	cfg.Server.HTTPSPort = 8443
	cfg.Server.SSL.Enabled = false

	if !requiresTLSListener(cfg) {
		t.Fatal("HTTPS-only listener does not require TLS")
	}
	if hasHTTPListener(cfg) {
		t.Fatal("HTTPS-only listener reports an HTTP listener")
	}
	want := map[string][]string{"https": {"8443"}}
	if got := configuredOriginPorts(cfg); !reflect.DeepEqual(got, want) {
		t.Fatalf("configuredOriginPorts() = %#v, want %#v", got, want)
	}
}
