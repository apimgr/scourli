package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCanonicalRootConfigurationAdaptsToRuntimeFields(t *testing.T) {
	var source yaml.Node
	if err := yaml.Unmarshal([]byte("server:\n  port: 8080\ndb:\n  driver: postgres\n  host: db.example.test\n  port: \"5432\"\n  name: searchdb\n  username: searchuser\n  password: secret-value\n  sslmode: verify-full\n  ssl_ca: ca.pem\n  ssl_cert: client.pem\n  ssl_key: client-key.pem\ncache:\n  type: redis\nssl:\n  enabled: true\nlimit:\n  read:\n    requests: 9\n  max_body_size: 2MB\nproxy:\n  trusted: [127.0.0.1]\n  chains:\n    research:\n      hops:\n        - address: proxy.example:1080\n          username: operator\n          password: secret\ntor:\n  contact_email: tor@example.test\nlog:\n  access:\n    type: nginx\n  syslog:\n    forward_debug: true\nmetrics:\n  loki:\n    debug: true\n  prometheus:\n    token: metrics-token\n"), &source); err != nil {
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
	if cfg.Server.Port != 8080 || cfg.Server.Cache.Type != "redis" || !cfg.Server.SSL.Enabled {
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
		t.Fatalf("canonical log.access.type = %q, want nginx", cfg.Server.Logs.Access.Format)
	}
	if cfg.Server.Metrics.Auth.Tokens.Prometheus != "metrics-token" {
		t.Fatalf("canonical metrics.prometheus.token was not adapted: %#v", cfg.Server.Metrics.Auth.Tokens)
	}
	if !cfg.Server.Logs.Remote.Loki.Debug {
		t.Fatal("canonical metrics.loki.debug was not adapted")
	}
	if !cfg.Server.Logs.Remote.Syslog.ForwardDebug {
		t.Fatal("canonical log.syslog.forward_debug was not adapted")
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
	if err := yaml.Unmarshal([]byte("log:\n  audit:\n    include_user_agent: false\n"), &source); err != nil {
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
		t.Fatal("canonical log.audit.include_user_agent false was not adapted")
	}
	canonical, err := runtimeToCanonicalConfig(runtimeNode)
	if err != nil {
		t.Fatalf("runtimeToCanonicalConfig() error = %v", err)
	}
	if value := configPathValue(canonical, "log.audit.include_user_agent"); value == nil || value.Value != "false" {
		t.Fatalf("canonical include_user_agent = %#v, want false", value)
	}
}

func TestCanonicalAccessCustomFormats(t *testing.T) {
	var source yaml.Node
	input := "log:\n  custom: '{method}'\n  access:\n    type: custom\n    custom: '{path}'\n"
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
	if cfg.Server.Logs.Access.Format != "custom" || cfg.Server.Logs.Access.Custom != "{path}" || cfg.Server.Logs.Defaults.Custom != "{method}" {
		t.Fatalf("custom access formats were not adapted: %#v", cfg.Server.Logs)
	}
}

func TestCanonicalDatabaseConnectionFieldsAreSecretsWhereRequired(t *testing.T) {
	for _, path := range []string{"db.password", "db.token"} {
		if !configSecretPath(path) {
			t.Errorf("configSecretPath(%q) = false, want true", path)
		}
	}
	for _, path := range []string{"db.driver", "db.host", "db.port", "db.name", "db.username", "db.sslmode"} {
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
		"cache.type":                   "redis",
		"ssl.enabled":                  "true",
		"tor.contact_email":            "tor@example.test",
		"log.access.type":              "nginx",
		"metrics.prometheus.token":     "mtr_0123456789ABCDEFGHIJKLMNOPQRSTUV",
		"db.driver":                    "postgres",
		"db.host":                      "db.example.test",
		"db.port":                      "5432",
		"db.name":                      "searchdb",
		"db.username":                  "searchuser",
		"db.password":                  "db-password",
		"db.sslmode":                   "verify-full",
		"db.ssl_ca":                    "ca.pem",
		"db.ssl_cert":                  "client.pem",
		"db.ssl_key":                   "client-key.pem",
		"metrics.loki.debug":           "true",
		"log.syslog.forward_debug":     "true",
		"log.audit.include_user_agent": "true",
	} {
		value := configPathValue(node, path)
		if value == nil || value.Value != expected {
			t.Errorf("canonical path %s = %#v, want %q", path, value, expected)
		}
	}
	for _, legacy := range []string{"server.cache", "server.ssl", "server.tor", "server.logs", "server.metrics"} {
		if configPathValue(node, legacy) != nil {
			t.Errorf("serialized config retains legacy nested path %q", legacy)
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

func TestLegacyServerSectionMigratesToCanonicalRootWithCanonicalValueWins(t *testing.T) {
	var document yaml.Node
	input := "server:\n  cache:\n    type: memory\n  notifications:\n    email:\n      smtp:\n        host: legacy.example.test\ncache:\n  type: redis\n"
	if err := yaml.Unmarshal([]byte(input), &document); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyKeysWithHigherPaths(&document, "", &legacyDNSMigrationContext{names: map[string]struct{}{}}, map[string]struct{}{})
	if err != nil {
		t.Fatalf("migrateLegacyKeysWithHigherPaths() error = %v", err)
	}
	if !changed {
		t.Fatal("migration did not report changes")
	}
	if got := configScalarValue(&document, "cache.type"); got != "redis" {
		t.Fatalf("canonical cache.type = %q, want redis", got)
	}
	if got := configScalarValue(&document, "notify.email.smtp_host"); got != "legacy.example.test" {
		t.Fatalf("migrated SMTP host = %q", got)
	}
	if configPathValue(&document, "server.cache") != nil || configPathValue(&document, "server.notifications") != nil {
		t.Fatal("legacy server sections remain after migration")
	}
}

func TestLegacyServerSectionsCoverCanonicalRootSections(t *testing.T) {
	var document yaml.Node
	input := "server:\n  data:\n    security_dir: legacy-security\n  search:\n    safe:\n      enabled: false\n  engines:\n    brave:\n      enabled: false\n  scheduler:\n    timezone: UTC\n  cli:\n    binary_download:\n      require_auth: true\n  output:\n    color: never\n  import:\n    max_files: 7\n  third_party:\n    maps:\n      enabled: true\n  users:\n    enabled: true\n  orgs:\n    enabled: true\n  proxy_chains:\n    research:\n      hops:\n        - address: proxy.example:1080\n"
	if err := yaml.Unmarshal([]byte(input), &document); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyKeysWithHigherPaths(&document, "", &legacyDNSMigrationContext{names: map[string]struct{}{}}, map[string]struct{}{})
	if err != nil {
		t.Fatalf("migrateLegacyKeysWithHigherPaths() error = %v", err)
	}
	if !changed {
		t.Fatal("migration did not report changes")
	}
	for _, path := range []string{
		"data.security_dir", "search.safe.enabled", "engines.brave.enabled",
		"scheduler.timezone", "cli.binary_download.require_auth", "output.color",
		"import.max_files", "third_party.maps.enabled", "user.enabled", "org.enabled", "proxy.chains.research.hops",
	} {
		if configPathValue(&document, path) == nil {
			t.Errorf("legacy key did not migrate to %s", path)
		}
	}
	if configPathValue(&document, "server") != nil {
		t.Fatalf("legacy server section remains: %#v", configPathValue(&document, "server"))
	}
}

func TestLegacyLokiSettingsMigrateFromLogsToMetrics(t *testing.T) {
	var document yaml.Node
	input := "server:\n  logs:\n    remote:\n      loki:\n        push_url: https://loki.example.test/api/v1/push\n        enabled: true\n        tenant_id: tenant-a\n        auth:\n          bearer_token: push-secret\n"
	if err := yaml.Unmarshal([]byte(input), &document); err != nil {
		t.Fatal(err)
	}
	changed, err := migrateLegacyKeysWithHigherPaths(&document, "", &legacyDNSMigrationContext{names: map[string]struct{}{}}, map[string]struct{}{})
	if err != nil {
		t.Fatalf("migrateLegacyKeysWithHigherPaths() error = %v", err)
	}
	if !changed {
		t.Fatal("migration did not report changes")
	}
	for path, expected := range map[string]string{
		"metrics.loki.url":        "https://loki.example.test/api/v1/push",
		"metrics.loki.tenant":     "tenant-a",
		"metrics.loki.token.push": "push-secret",
	} {
		if got := configScalarValue(&document, path); got != expected {
			t.Errorf("%s = %q, want %q", path, got, expected)
		}
	}
	enabled := configPathValue(&document, "metrics.loki.enabled")
	var enabledValue bool
	if enabled == nil || enabled.Decode(&enabledValue) != nil || !enabledValue {
		t.Fatalf("metrics.loki.enabled = %#v, want true", enabled)
	}
	if configPathValue(&document, "server.logs") != nil || configPathValue(&document, "log.remote.loki") != nil {
		t.Fatal("legacy Loki section remains under logs")
	}
}

func TestCanonicalLegacyLokiTokenIsPushToken(t *testing.T) {
	if got := canonicalConfigPath("metrics.loki.token"); got != "metrics.loki.token.push" {
		t.Fatalf("canonicalConfigPath(metrics.loki.token) = %q, want metrics.loki.token.push", got)
	}
	if got := canonicalConfigPath("metrics.loki.token.pull"); got != "metrics.loki.token.pull" {
		t.Fatalf("canonicalConfigPath(metrics.loki.token.pull) = %q, want unchanged pull token", got)
	}
	var source yaml.Node
	if err := yaml.Unmarshal([]byte("metrics:\n  loki:\n    token: legacy-push\n"), &source); err != nil {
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
	if got := cfg.Server.Logs.Remote.Loki.Auth.BearerToken; got != "legacy-push" {
		t.Fatalf("runtime Loki push token = %q, want legacy token", got)
	}
}

func TestCanonicalLogAliasesAreRejectedBeforeRuntimeAdaptation(t *testing.T) {
	var document yaml.Node
	if err := yaml.Unmarshal([]byte("log:\n  access:\n    format: apache\n    filename: access.log\n  remote:\n    loki:\n      push_url: https://loki.example.test/api/v1/push\n"), &document); err != nil {
		t.Fatal(err)
	}
	discardLegacyCanonicalLogAliases(&document, map[string]string{})
	for _, path := range []string{"log.access.format", "log.access.filename", "log.remote"} {
		if configPathValue(&document, path) != nil {
			t.Errorf("noncanonical log key %q was retained", path)
		}
	}
}
