package config

import (
	"fmt"
	"testing"
)

func TestIsValidHost(t *testing.T) {
	tests := []struct {
		name        string
		host        string
		devMode     bool
		projectName string
		want        bool
	}{
		// Valid production hosts
		{"valid FQDN", "example.com", false, "search", true},
		{"valid subdomain", "search.example.com", false, "search", true},
		{"valid multi-subdomain", "api.search.example.com", false, "search", true},

		// Invalid hosts - IP addresses
		{"IPv4 address", "192.168.1.1", false, "search", false},
		{"IPv6 address", "::1", false, "search", false},
		{"IPv4 loopback", "127.0.0.1", false, "search", false},

		// Invalid hosts - localhost in production
		{"localhost production", "localhost", false, "search", false},
		{"localhost with port production", "localhost:8080", false, "search", false},

		// Development mode allows localhost
		{"localhost dev mode", "localhost", true, "search", true},
		{"localhost with port dev mode", "localhost:8080", true, "search", false},
		{"exact project name in development", "search", true, "search", true},
		{"exact project name in production", "search", false, "search", false},

		// Invalid hosts - empty and whitespace
		{"empty string", "", false, "search", false},
		{"whitespace only", "   ", false, "search", false},

		// Invalid hosts - reserved TLDs in production
		{"example TLD production", "test.example", false, "search", false},
		{"localhost TLD production", "myapp.localhost", false, "search", false},
		{"test TLD production", "myapp.test", false, "search", false},
		{"invalid TLD production", "myapp.invalid", false, "search", false},

		// Development mode allows reserved TLDs
		{"example TLD dev mode", "test.example", true, "search", true},
		{"localhost TLD dev mode", "myapp.localhost", true, "search", true},

		// Valid onion addresses
		{"onion address", "abcdefghijklmnop.onion", false, "search", true},

		// Non-host presentation is rejected; callers normalize before validation.
		{"FQDN with port", "example.com:443", false, "search", false},
		{"URL scheme", "https://example.com", false, "search", false},
		{"path", "example.com/path", false, "search", false},
		{"query", "example.com?q=x", false, "search", false},
		{"userinfo", "user@example.com", false, "search", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsValidHost(tt.host, tt.devMode, tt.projectName)
			if got != tt.want {
				t.Errorf("IsValidHost(%q, %v, %q) = %v, want %v",
					tt.host, tt.devMode, tt.projectName, got, tt.want)
			}
		})
	}
}

func TestIsValidPort(t *testing.T) {
	tests := []struct {
		name string
		port int
		want bool
	}{
		{"valid port 80", 80, true},
		{"valid port 443", 443, true},
		{"valid port 8080", 8080, true},
		{"valid port 1", 1, true},
		{"valid port 65535", 65535, true},
		{"invalid port 0", 0, false},
		{"invalid port negative", -1, false},
		{"invalid port too high", 65536, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsValidPort(tt.port)
			if got != tt.want {
				t.Errorf("IsValidPort(%d) = %v, want %v", tt.port, got, tt.want)
			}
		})
	}
}

func TestDefaultSchedulerTaskTimeout(t *testing.T) {
	tests := []struct {
		schedule string
		want     string
	}{
		{"@every 10m", "5m0s"},
		{"@every 30s", "15s"},
		{"@every 15m", "7m30s"},
		{"@every 1m", "30s"},
		{"@every 10s", "10s"},
		{"@every 12h", "1h0m0s"},
		{"", "1h0m0s"},
		{"*/5 * * * *", "2m30s"},
		{"0 2 * * *", "1h0m0s"},
	}
	for _, test := range tests {
		if got := defaultSchedulerTaskTimeout(test.schedule); got != test.want {
			t.Errorf("defaultSchedulerTaskTimeout(%q) = %q, want %q", test.schedule, got, test.want)
		}
	}
}

func TestInitializeRandomizedSchedulerDefaults(t *testing.T) {
	cfg := DefaultServerConfig()
	if err := cfg.initializeRandomizedSchedulerDefaults(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		schedule string
		weekly   bool
	}{
		{"geoip_update", cfg.Scheduler.GeoIPUpdate.Schedule, true},
		{"blocklist_update", cfg.Scheduler.BlocklistUpdate.Schedule, false},
		{"cve_update", cfg.Scheduler.CVEUpdate.Schedule, false},
		{"update_check", cfg.Scheduler.UpdateCheck.Schedule, false},
	} {
		var minute, hour int
		var day string
		if test.weekly {
			if _, err := fmt.Sscanf(test.schedule, "%d %d * * %s", &minute, &hour, &day); err != nil || day != "0" {
				t.Errorf("%s schedule %q is not weekly on Sunday", test.name, test.schedule)
				continue
			}
		} else if _, err := fmt.Sscanf(test.schedule, "%d %d * * *", &minute, &hour); err != nil {
			t.Errorf("%s schedule %q is not daily cron", test.name, test.schedule)
			continue
		}
		if hour < 3 || hour > 5 || minute < 0 || minute > 59 {
			t.Errorf("%s schedule %q is outside 03:00–05:59", test.name, test.schedule)
		}
	}
	if !cfg.needsSave {
		t.Error("randomized scheduler defaults were not marked for persistence")
	}
}

func TestInitializeRandomizedSchedulerDefaultsPreservesCustomSchedules(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Scheduler.GeoIPUpdate.Schedule = "0 3 * * 0"
	cfg.Scheduler.BlocklistUpdate.Schedule = "15 2 * * *"
	cfg.Scheduler.CVEUpdate.Schedule = "0 5 * * *"
	cfg.Scheduler.UpdateCheck.Schedule = ""
	if err := cfg.initializeRandomizedSchedulerDefaults(); err != nil {
		t.Fatal(err)
	}
	if cfg.Scheduler.GeoIPUpdate.Schedule == "0 3 * * 0" {
		t.Error("legacy GeoIP default schedule was not randomized")
	}
	if got := cfg.Scheduler.BlocklistUpdate.Schedule; got != "15 2 * * *" {
		t.Errorf("operator schedule = %q, want unchanged", got)
	}
	if cfg.Scheduler.CVEUpdate.Schedule == "0 5 * * *" {
		t.Error("legacy CVE default schedule was not randomized")
	}
	if cfg.Scheduler.UpdateCheck.Schedule == "" || cfg.Scheduler.UpdateCheck.Schedule == "0 6 * * *" {
		t.Errorf("missing update check schedule = %q, want randomized", cfg.Scheduler.UpdateCheck.Schedule)
	}
}

func TestIsValidEmail(t *testing.T) {
	tests := []struct {
		name  string
		email string
		want  bool
	}{
		{"valid email", "user@example.com", true},
		{"valid email with subdomain", "user@mail.example.com", true},
		{"valid email with plus", "user+tag@example.com", true},
		{"valid email with dots", "first.last@example.com", true},
		{"invalid email no at", "userexample.com", false},
		{"invalid email no domain", "user@", false},
		{"invalid email no local", "@example.com", false},
		{"invalid email empty", "", false},
		{"invalid email local too long", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa@example.com", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsValidEmail(tt.email)
			if got != tt.want {
				t.Errorf("IsValidEmail(%q) = %v, want %v", tt.email, got, tt.want)
			}
		})
	}
}

func TestIsValidSSLHost(t *testing.T) {
	tests := []struct {
		name string
		host string
		want bool
	}{
		// Valid SSL hosts
		{"valid FQDN", "example.com", true},
		{"valid subdomain", "www.example.com", true},
		{"valid multi-subdomain", "api.www.example.com", true},
		{"valid co.uk", "example.co.uk", true},

		// Invalid SSL hosts
		// .onion cannot use Let's Encrypt
		{"onion address", "abcdefghijklmnop.onion", false},
		{"i2p address", "service.i2p", false},
		{"exit address", "service.exit", false},
		// dev TLD
		{"localhost", "localhost", false},
		// reserved TLD
		{"test TLD", "myapp.test", false},
		// dev TLD
		{"local TLD", "myapp.local", false},
		// IPs always rejected
		{"IP address", "192.168.1.1", false},
		{"empty", "", false},
		{"port", "example.com:443", false},
		{"whitespace", " example.com", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsValidSSLHost(tt.host)
			if got != tt.want {
				t.Errorf("IsValidSSLHost(%q) = %v, want %v", tt.host, got, tt.want)
			}
		})
	}
}

func TestIsValidHostEdgeCases(t *testing.T) {
	tests := []struct {
		name        string
		host        string
		devMode     bool
		projectName string
		want        bool
	}{
		// I2P addresses
		{"i2p address", "example.i2p", false, "", true},

		// Exit addresses
		{"exit address", "example.exit", false, "", true},

		// Project-specific TLD
		{"project TLD in dev mode", "app.search", true, "search", true},
		{"project TLD in prod mode", "app.search", false, "search", false},

		// More dev TLDs
		{"lan TLD in dev", "myapp.lan", true, "", true},
		{"lan TLD in prod", "myapp.lan", false, "", false},
		{"internal TLD in dev", "myapp.internal", true, "", true},
		{"home TLD in dev", "myapp.home", true, "", true},
		{"localdomain TLD in dev", "myapp.localdomain", true, "", true},
		{"home.arpa TLD in dev", "myapp.home.arpa", true, "", true},
		{"intranet TLD in dev", "myapp.intranet", true, "", true},
		{"corp TLD in dev", "myapp.corp", true, "", true},
		{"private TLD in dev", "myapp.private", true, "", true},

		// Case insensitivity
		{"uppercase host", "EXAMPLE.COM", false, "", true},
		{"mixed case host", "ExAmPlE.CoM", false, "", true},

		// Bare host validation rejects whitespace; callers normalize separately.
		{"leading whitespace", "  example.com", false, "", false},
		{"trailing whitespace", "example.com  ", false, "", false},

		// No dot (except localhost)
		{"single word no dot", "myhost", false, "", false},
		{"single word no dot dev", "myhost", true, "", false},

		// Just TLD (should fail)
		{"just TLD", "com", false, "", false},

		// eTLD only (should fail)
		{"eTLD only co.uk", "co.uk", false, "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsValidHost(tt.host, tt.devMode, tt.projectName)
			if got != tt.want {
				t.Errorf("IsValidHost(%q, %v, %q) = %v, want %v",
					tt.host, tt.devMode, tt.projectName, got, tt.want)
			}
		})
	}
}

func TestIsValidHostICAN(t *testing.T) {
	// Test non-ICANN TLDs in production mode (should fail)
	tests := []struct {
		name    string
		host    string
		devMode bool
		want    bool
	}{
		// Note: publicsuffix returns icann=false for unrecognized TLDs
		// In production mode, we require ICANN-managed TLDs
		{"valid ICANN TLD", "example.com", false, true},
		{"valid ICANN eTLD", "example.co.uk", false, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsValidHost(tt.host, tt.devMode, "")
			if got != tt.want {
				t.Errorf("IsValidHost(%q, %v, \"\") = %v, want %v",
					tt.host, tt.devMode, got, tt.want)
			}
		})
	}
}
