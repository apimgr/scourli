package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCanonicalRootConfigurationAdaptsToRuntimeFields(t *testing.T) {
	var source yaml.Node
	if err := yaml.Unmarshal([]byte("server:\n  port: 8080\n  operator_token: adm_0123456789ABCDEFGHIJKLMNOPQRSTUV\n  base_path: /search\ndb:\n  driver: postgres\n  host: db.example.test\n  port: \"5432\"\n  name: searchdb\n  user: searchuser\n  password: secret-value\n  tls:\n    mode: verify-full\n    ca: ca.pem\n    cert: client.pem\n    key: client-key.pem\n  cache:\n    type: redis\n    key_prefix: \"test:\"\ncache:\n  dir: /tmp/cache\nssl:\n  enabled: true\nlimit:\n  read:\n    requests: 9\n  max_body_size: 2MB\nproxy:\n  trusted: [127.0.0.1]\n  chains:\n    research:\n      hops:\n        - address: proxy.example:1080\n          username: operator\n          password: secret\ntor:\n  contact_email: tor@example.test\nlogging:\n  access_log:\n    format: nginx\n  syslog:\n    debug: true\nmetric:\n  loki:\n    debug: true\n  prometheus:\n    token: metrics-token\n"), &source); err != nil {
		t.Fatal(err)
	}
	runtimeNode, err := canonicalToRuntimeConfig(&source)
	if err != nil {
		t.Fatalf("canonicalToRuntimeConfig() error = %v", err)
	}
	var cfg ServerConfig
	if err := runtimeNode.Decode(&cfg); err != nil {
		t.Fatalf("decode adapted configuration: %v", err)
	}
	if cfg.Server.Port != 8080 || cfg.Server.Cache.Type != "redis" || cfg.Server.Cache.Prefix != "test:" || cfg.Server.Cache.Dir != "/tmp/cache" || !cfg.Server.SSL.Enabled {
		t.Fatalf("identity/cache/TLS values were not adapted: server=%#v", cfg.Server)
	}
	if cfg.Database.Driver != "postgres" || cfg.Database.Host != "db.example.test" || cfg.Database.Port != "5432" || cfg.Database.Name != "searchdb" || cfg.Database.Username != "searchuser" || cfg.Database.Password != "secret-value" || cfg.Database.SSLMode != "verify-full" || cfg.Database.SSLCA != "ca.pem" || cfg.Database.SSLCert != "client.pem" || cfg.Database.SSLKey != "client-key.pem" {
		t.Fatalf("canonical db fields were not preserved: %#v", cfg.Database)
	}
	if cfg.Server.RateLimit.Read.Requests != 9 || cfg.Server.Limits.MaxBodySize != "2MB" {
		t.Fatalf("limit section did not split into runtime fields: rate=%#v limits=%#v", cfg.Server.RateLimit, cfg.Server.Limits)
	}
	if cfg.Server.Tor.ContactEmail != "tor@example.test" {
		t.Fatalf("root tor section was not adapted: %#v", cfg.Server.Tor)
	}
	chain := cfg.Server.ProxyChains["research"]
	if len(chain.Hops) != 1 || chain.Hops[0].Address != "proxy.example:1080" || chain.Hops[0].Username != "operator" || chain.Hops[0].Password != "secret" {
		t.Fatalf("canonical proxy.chains did not adapt: %#v", chain)
	}
	if cfg.Server.Logs.Access.Format != "nginx" {
		t.Fatalf("canonical logging.access_log.format = %q, want nginx", cfg.Server.Logs.Access.Format)
	}
	if cfg.Server.Token != "adm_0123456789ABCDEFGHIJKLMNOPQRSTUV" || cfg.Server.BaseURL != "/search" {
		t.Fatalf("canonical server keys were not adapted: token=%q base_path=%q", cfg.Server.Token, cfg.Server.BaseURL)
	}
	if cfg.Server.Metrics.Auth.Tokens.Prometheus != "metrics-token" {
		t.Fatalf("canonical metric.prometheus.token was not adapted: %#v", cfg.Server.Metrics.Auth.Tokens)
	}
	if !cfg.Server.Logs.Remote.Loki.Debug {
		t.Fatal("canonical metric.loki.debug was not adapted")
	}
	if !cfg.Server.Logs.Remote.Syslog.ForwardDebug {
		t.Fatal("canonical logging.syslog.debug was not adapted")
	}
	canonical, err := runtimeToCanonicalConfig(runtimeNode)
	if err != nil {
		t.Fatalf("runtimeToCanonicalConfig() error = %v", err)
	}
	if configPathValue(canonical, "proxy.chains.research.hops") == nil || configPathValue(canonical, "server.proxy_chains") != nil {
		t.Fatal("proxy chains did not round-trip to the canonical root path")
	}
}

func TestRemoteDebugForwardingDefaultsOff(t *testing.T) {
	remote := DefaultServerConfig().Server.Logs.Remote
	if remote.Loki.Debug {
		t.Fatal("Loki debug forwarding defaulted on")
	}
	if remote.Syslog.ForwardDebug {
		t.Fatal("syslog debug forwarding defaulted on")
	}
	if !DefaultServerConfig().Server.Logs.Audit.IncludeUserAgent {
		t.Fatal("audit User-Agent inclusion did not default on")
	}
}

func TestAuditCompressOptionalOverrideRoundTrips(t *testing.T) {
	for _, test := range []struct {
		name string
		text string
		set  bool
		want bool
	}{
		{name: "inherit", text: "compress: \"\"\n"},
		{name: "explicit false", text: "compress: false\n", set: true},
		{name: "explicit true", text: "compress: true\n", set: true, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var cfg struct {
				Audit AuditLogConfig `yaml:"audit"`
			}
			if err := yaml.Unmarshal([]byte("audit:\n  "+strings.ReplaceAll(test.text, "\n", "\n  ")), &cfg); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if cfg.Audit.Compress.Set != test.set || cfg.Audit.Compress.Value != test.want {
				t.Fatalf("compress = %#v, want set=%v value=%v", cfg.Audit.Compress, test.set, test.want)
			}
			encoded, err := yaml.Marshal(cfg)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var roundTrip struct {
				Audit AuditLogConfig `yaml:"audit"`
			}
			if err := yaml.Unmarshal(encoded, &roundTrip); err != nil {
				t.Fatalf("round-trip unmarshal: %v", err)
			}
			if roundTrip.Audit.Compress != cfg.Audit.Compress {
				t.Fatalf("round-trip compress = %#v, want %#v", roundTrip.Audit.Compress, cfg.Audit.Compress)
			}
		})
	}
}

func TestCanonicalAuditUserAgentSettingRoundTrips(t *testing.T) {
	var source yaml.Node
	if err := yaml.Unmarshal([]byte("logging:\n  audit_log:\n    include_user_agent: false\n"), &source); err != nil {
		t.Fatal(err)
	}
	runtimeNode, err := canonicalToRuntimeConfig(&source)
	if err != nil {
		t.Fatalf("canonicalToRuntimeConfig() error = %v", err)
	}
	var cfg ServerConfig
	if err := runtimeNode.Decode(&cfg); err != nil {
		t.Fatalf("decode adapted configuration: %v", err)
	}
	if cfg.Server.Logs.Audit.IncludeUserAgent {
		t.Fatal("canonical logging.audit_log.include_user_agent false was not adapted")
	}
	canonical, err := runtimeToCanonicalConfig(runtimeNode)
	if err != nil {
		t.Fatalf("runtimeToCanonicalConfig() error = %v", err)
	}
	if value := configPathValue(canonical, "logging.audit_log.include_user_agent"); value == nil || value.Value != "false" {
		t.Fatalf("canonical include_user_agent = %#v, want false", value)
	}
}

func TestCanonicalAccessCustomFormats(t *testing.T) {
	var source yaml.Node
	input := "logging:\n  access_log:\n    format: custom\n    pattern: '{path}'\n"
	if err := yaml.Unmarshal([]byte(input), &source); err != nil {
		t.Fatal(err)
	}
	runtimeNode, err := canonicalToRuntimeConfig(&source)
	if err != nil {
		t.Fatalf("canonicalToRuntimeConfig() error = %v", err)
	}
	var cfg ServerConfig
	if err := runtimeNode.Decode(&cfg); err != nil {
		t.Fatalf("decode adapted configuration: %v", err)
	}
	if cfg.Server.Logs.Access.Format != "custom" || cfg.Server.Logs.Access.Custom != "{path}" {
		t.Fatalf("custom access formats were not adapted: %#v", cfg.Server.Logs)
	}
}

func TestCanonicalDatabaseConnectionFieldsAreSecretsWhereRequired(t *testing.T) {
	for _, path := range []string{"db.password", "db.token"} {
		if !configSecretPath(path) {
			t.Errorf("configSecretPath(%q) = false, want true", path)
		}
	}
	for _, path := range []string{"db.driver", "db.host", "db.port", "db.name", "db.user", "db.tls.mode"} {
		if configSecretPath(path) {
			t.Errorf("configSecretPath(%q) = true, want false", path)
		}
	}
}

func TestProxyChainCredentialsUseCanonicalSecretPaths(t *testing.T) {
	for _, path := range []string{
		"proxy.chains.research.hops.0.username",
		"proxy.chains.research.hops.2.password",
	} {
		if !configSecretPath(path) {
			t.Errorf("configSecretPath(%q) = false, want true", path)
		}
	}
	for _, path := range []string{
		"proxy.chains.research.hops.0.address",
		"proxy.chains.research.hops.username",
		"proxy.chains.research.hops.invalid.password",
	} {
		if configSecretPath(path) {
			t.Errorf("configSecretPath(%q) = true, want false", path)
		}
	}
}

func TestServerCanonicalSectionOnlyKeepsIdentityKeys(t *testing.T) {
	var document yaml.Node
	if err := yaml.Unmarshal([]byte("server:\n  port: 8080\n  user: search\n  group: search\n  cors: '*'\n  cache:\n    type: memory\n"), &document); err != nil {
		t.Fatal(err)
	}
	discarded := discardNonIdentityServerKeys(&document)
	if len(discarded) != 3 {
		t.Fatalf("discardNonIdentityServerKeys() returned %v, want only unsupported user, group, and cors keys", discarded)
	}
	if got := configPathValue(&document, "server.port"); got == nil || got.Value != "8080" {
		t.Fatalf("server.port = %v, want 8080", got)
	}
	for _, path := range []string{"server.user", "server.group", "server.cors"} {
		if configPathValue(&document, path) != nil {
			t.Errorf("non-identity server key %q was retained", path)
		}
	}
	if configPathValue(&document, "server.cache") == nil {
		t.Fatal("runtime cache section was discarded")
	}
}

func TestConfigNodeFromServerEmitsCanonicalRootSections(t *testing.T) {
	cfg := DefaultServerConfig()
	cfg.Server.Cache.Type = "redis"
	cfg.Server.Cache.Prefix = "test:"
	cfg.Server.Cache.Dir = "/tmp/cache"
	cfg.Server.SSL.Enabled = true
	cfg.Server.Tor.ContactEmail = "tor@example.test"
	cfg.Server.Logs.Access.Format = "nginx"
	cfg.Server.Metrics.Auth.Tokens.Prometheus = "mtr_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	cfg.Database.Driver = "postgres"
	cfg.Database.Host = "db.example.test"
	cfg.Database.Port = "5432"
	cfg.Database.Name = "searchdb"
	cfg.Database.Username = "searchuser"
	cfg.Database.Password = "db-password"
	cfg.Database.SSLMode = "verify-full"
	cfg.Database.SSLCA = "ca.pem"
	cfg.Database.SSLCert = "client.pem"
	cfg.Database.SSLKey = "client-key.pem"
	cfg.Server.Logs.Remote.Loki.Debug = true
	cfg.Server.Logs.Remote.Syslog.ForwardDebug = true
	cfg.Server.Logs.Audit.IncludeUserAgent = true
	node, err := configNodeFromServer(cfg)
	if err != nil {
		t.Fatalf("configNodeFromServer() error = %v", err)
	}
	for path, expected := range map[string]string{
		"db.cache.type":                "redis",
		"db.cache.key_prefix":          "test:",
		"cache.dir":                    "/tmp/cache",
		"ssl.enabled":                  "true",
		"tor.contact_email":            "tor@example.test",
		"logging.access_log.format":    "nginx",
		"metric.prometheus.token":      "mtr_0123456789ABCDEFGHIJKLMNOPQRSTUV",
		"db.driver":                    "postgres",
		"db.host":                      "db.example.test",
		"db.port":                      "5432",
		"db.name":                      "searchdb",
		"db.user":                      "searchuser",
		"db.password":                  "db-password",
		"db.tls.mode":                  "verify-full",
		"db.tls.ca":                    "ca.pem",
		"db.tls.cert":                  "client.pem",
		"db.tls.key":                   "client-key.pem",
		"metric.loki.debug":            "true",
		"logging.syslog.debug":         "true",
		"logging.audit_log.include_user_agent": "true",
	} {
		value := configPathValue(node, path)
		if value == nil || value.Value != expected {
			t.Errorf("canonical path %s = %#v, want %q", path, value, expected)
		}
	}
	for _, unsupportedNested := range []string{"server.cache", "server.ssl", "server.tor", "server.logs", "server.metrics"} {
		if configPathValue(node, unsupportedNested) != nil {
			t.Errorf("serialized config retains unsupported nested path %q", unsupportedNested)
		}
	}
	for _, unsupported := range []string{"server.user", "server.group", "server.cors", "server.auth", "server.proxy_chains", "server.image_proxy", "server.https_port"} {
		if configPathValue(node, unsupported) != nil {
			t.Errorf("serialized config retains non-identity server key %q", unsupported)
		}
	}
	if !configSecretPath("db.password") {
		t.Fatal("db.password is not classified as a secret")
	}
	encoded, err := yaml.Marshal(node)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "server:\n  cache:") {
		t.Fatalf("serialized YAML contains nested runtime sections: %s", encoded)
	}
}
