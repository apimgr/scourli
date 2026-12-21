package server

import (
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestRequiresTLSListener(t *testing.T) {
	tests := []struct {
		name string
		cfg  *config.ServerConfig
		want bool
	}{
		{name: "plain HTTP", cfg: &config.ServerConfig{}, want: false},
		{name: "explicit TLS", cfg: &config.ServerConfig{Server: config.ServerSettings{SSL: config.SSLConfig{Enabled: true}}}, want: true},
		{name: "port 443", cfg: &config.ServerConfig{Server: config.ServerSettings{Port: 443}}, want: true},
		{name: "dual port without ssl.enabled", cfg: &config.ServerConfig{Server: config.ServerSettings{Port: 80, HTTPSPort: 443}}, want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := requiresTLSListener(test.cfg); got != test.want {
				t.Errorf("requiresTLSListener() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestRequiredTLSListenerFailsWithoutCertificate(t *testing.T) {
	if err := validateTLSListenerCertificate(nil, false); err != nil {
		t.Fatalf("non-TLS listener validation returned error: %v", err)
	}
	if err := validateTLSListenerCertificate(nil, true); err == nil {
		t.Fatal("TLS listener without a certificate did not fail closed")
	}
}
