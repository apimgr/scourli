package config

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// canonicalRuntimeSections maps canonical root sections to runtime fields.
// The file tree stays canonical; this mapping applies only to private copies.
var canonicalRuntimeSections = map[string]string{
	"cache": "cache", "ssl": "ssl", "compression": "compression",
	"security": "security", "restore": "restore", "backup": "backup", "compliance": "compliance",
	"maintenance": "maintenance", "update": "update", "debug": "debug",
	"healthz": "healthz", "geoip": "geoip", "contact": "contact",
	"tracking": "tracking", "tor": "tor", "i2p": "i2p",
	"notify": "notifications", "page": "pages", "token": "tokens",
	"proxy": "trusted_proxies", "url_detection": "url_detection", "i18n": "i18n",
}

func canonicalConfigPath(path string) string {
	if path == "metrics.loki.token" {
		return "metrics.loki.token.push"
	}
	if path == "server.logs" || strings.HasPrefix(path, "server.logs.") {
		path = "log" + strings.TrimPrefix(path, "server.logs")
		for _, kind := range []string{"access", "server", "error", "audit", "security", "debug"} {
			path = strings.ReplaceAll(path, "log."+kind+".format", "log."+kind+".type")
			path = strings.ReplaceAll(path, "log."+kind+".filename", "log."+kind+".file")
		}
		path = strings.ReplaceAll(path, "log.defaults.", "log.")
	}
	for _, prefix := range []struct{ old, new string }{
		{"server.logs.remote.loki.push_url", "metrics.loki.url"},
		{"server.logs.remote.loki.tenant_id", "metrics.loki.tenant"},
		{"server.logs.remote.loki.auth.bearer_token", "metrics.loki.token.push"},
		{"server.logs.remote.loki.auth.username", "metrics.loki.username"},
		{"server.logs.remote.loki.auth.password", "metrics.loki.password"},
		{"server.logs.remote.loki.labels.environment", "metrics.loki.environment"},
		{"server.logs.remote.loki", "metrics.loki"},
		{"server.metrics.auth.tokens.prometheus", "metrics.prometheus.token"},
		{"server.metrics.auth.tokens.grafana", "metrics.grafana.token"},
		{"server.metrics.auth.tokens.loki", "metrics.loki.token.pull"},
		{"server.logs.remote.syslog", "log.syslog"},
		{"server.notifications.email.smtp.host", "notify.email.smtp_host"},
		{"server.notifications.email.smtp.port", "notify.email.smtp_port"},
		{"server.notifications.email.smtp.username", "notify.email.smtp_username"},
		{"server.notifications.email.smtp.password", "notify.email.smtp_password"},
		{"server.notifications.email.smtp.tls", "notify.email.smtp_tls"},
		{"server.csrf", "web.csrf"},
		{"server.cors", "web.cors"},
		{"server.backup.encryption_password", "backup.encryption.password"},
		{"server.trusted_proxies.additional", "proxy.trusted"},
		{"server.trusted_proxies.client_ip_header", "proxy.ip_header"},
		{"server.proxy_chains", "proxy.chains"},
	} {
		if path == prefix.old || strings.HasPrefix(path, prefix.old+".") {
			return prefix.new + strings.TrimPrefix(path, prefix.old)
		}
	}
	for legacy, canonical := range map[string]string{
		"server.output": "output", "server.search": "search", "server.engines": "engines",
		"server.logging": "log",
		"server.data":    "data", "server.database": "db", "server.db": "db",
		"server.scheduler": "scheduler", "server.web": "web", "server.cli": "cli",
		"server.branding": "branding", "server.seo": "seo", "server.privacy": "privacy",
		"server.config": "config", "server.import": "import", "server.third_party": "third_party",
		"server.user": "user", "server.users": "user", "server.org": "org", "server.orgs": "org",
		"server.cache": "cache", "server.ssl": "ssl", "server.compression": "compression",
		"server.security": "security", "server.compliance": "compliance", "server.restore": "restore", "server.backup": "backup",
		"server.maintenance": "maintenance", "server.update": "update", "server.debug": "debug",
		"server.healthz": "healthz", "server.geoip": "geoip", "server.contact": "contact",
		"server.tracking": "tracking", "server.tor": "tor", "server.i2p": "i2p",
		"server.notifications": "notify", "server.pages": "page", "server.tokens": "token",
		"server.trusted_proxies": "proxy", "server.url_detection": "url_detection", "server.i18n": "i18n",
		"server.rate_limit": "limit", "server.limits": "limit", "server.logs": "log",
		"server.metrics": "metrics",
		"server.pidfile": "server.pid",
	} {
		if path == legacy || strings.HasPrefix(path, legacy+".") {
			return canonical + strings.TrimPrefix(path, legacy)
		}
	}
	return path
}

// canonicalToRuntimeConfig prepares a canonical document for the existing
// runtime decoder without changing canonical source paths.
func canonicalToRuntimeConfig(source *yaml.Node) (*yaml.Node, error) {
	root, err := mappingRoot(source)
	if err != nil {
		return nil, err
	}
	out := cloneYAMLNode(source)
	runtimeRoot, _ := mappingRoot(out)
	server := mappingValue(runtimeRoot, "server")
	if server == nil {
		server = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		runtimeRoot.Content = append(runtimeRoot.Content, scalarKey("server"), server)
	}
	if server.Kind == yaml.ScalarNode && server.Tag == "!!null" {
		server.Kind = yaml.MappingNode
		server.Tag = "!!map"
		server.Value = ""
		server.Content = nil
	}
	if server.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("server configuration must be a mapping")
	}
	if proxy := mappingValue(runtimeRoot, "proxy"); proxy != nil && proxy.Kind == yaml.MappingNode {
		if chains := mappingValue(proxy, "chains"); chains != nil {
			setMappingValue(server, "proxy_chains", cloneYAMLNode(chains))
			removeMappingKey(proxy, "chains")
		}
	}
	if pid := mappingValue(server, "pid"); pid != nil {
		setMappingValue(server, "pidfile", cloneYAMLNode(pid))
		removeMappingKey(server, "pid")
	}
	if pid := configPathValue(server, "pidfile"); pid != nil && pid.Kind == yaml.ScalarNode && pid.Tag == "!!bool" {
		pid.Tag = "!!str"
	}
	for section, runtimeName := range canonicalRuntimeSections {
		value := mappingValue(root, section)
		if value == nil {
			continue
		}
		if existing := mappingValue(server, runtimeName); existing == nil {
			setMappingValue(server, runtimeName, cloneYAMLNode(value))
		} else if existing.Kind == yaml.MappingNode && value.Kind == yaml.MappingNode {
			mergeMapping(existing, value)
		}
		removeMappingKey(runtimeRoot, section)
	}
	if value := mappingValue(root, "limit"); value != nil {
		if value.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("limit configuration must be a mapping")
		}
		rateLimit, limits := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for i := 0; i+1 < len(value.Content); i += 2 {
			key, item := value.Content[i], value.Content[i+1]
			switch key.Value {
			case "max_body_size", "max_active_requests", "read_timeout", "write_timeout", "idle_timeout":
				limits.Content = append(limits.Content, cloneYAMLNode(key), cloneYAMLNode(item))
			case "global_burst":
				setMappingValue(rateLimit, key.Value, cloneYAMLNode(item))
			default:
				rateLimit.Content = append(rateLimit.Content, cloneYAMLNode(key), cloneYAMLNode(item))
			}
		}
		for _, pair := range []struct {
			name  string
			value *yaml.Node
		}{{"rate_limit", rateLimit}, {"limits", limits}} {
			if len(pair.value.Content) == 0 {
				continue
			}
			if existing := mappingValue(server, pair.name); existing == nil {
				setMappingValue(server, pair.name, pair.value)
			} else if existing.Kind == yaml.MappingNode {
				mergeMapping(existing, pair.value)
			}
		}
		removeMappingKey(runtimeRoot, "limit")
	}
	if proxy := mappingValue(server, "trusted_proxies"); proxy != nil {
		moveNodePath(proxy, "trusted", "additional")
		moveNodePath(proxy, "ip_header", "client_ip_header")
	}
	if contact := mappingValue(server, "contact"); contact != nil {
		canonicalContactToRuntime(contact)
	}
	if notifications := mappingValue(server, "notifications"); notifications != nil {
		canonicalNotifyToRuntime(notifications)
	}
	if backup := mappingValue(server, "backup"); backup != nil {
		moveNodePath(backup, "encryption.password", "encryption_password")
	}
	if value := mappingValue(root, "metrics"); value != nil {
		metrics, logs := canonicalMetricsToRuntime(value)
		setMappingValue(server, "metrics", metrics)
		if existing := mappingValue(server, "logs"); existing == nil {
			setMappingValue(server, "logs", logs)
		} else if existing.Kind == yaml.MappingNode {
			mergeMapping(existing, logs)
		}
		removeMappingKey(runtimeRoot, "metrics")
	}
	if value := mappingValue(root, "log"); value != nil {
		logs := canonicalLogToRuntime(value)
		if existing := mappingValue(server, "logs"); existing == nil {
			setMappingValue(server, "logs", logs)
		} else if existing.Kind == yaml.MappingNode {
			mergeMapping(existing, logs)
		}
		removeMappingKey(runtimeRoot, "log")
	}
	return out, nil
}

// runtimeToCanonicalConfig converts the private runtime encoding to root YAML.
func runtimeToCanonicalConfig(source *yaml.Node) (*yaml.Node, error) {
	out := cloneYAMLNode(source)
	root, err := mappingRoot(out)
	if err != nil {
		return nil, err
	}
	server := mappingValue(root, "server")
	if server == nil || server.Kind != yaml.MappingNode {
		return out, nil
	}
	for section, runtimeName := range canonicalRuntimeSections {
		if value := mappingValue(server, runtimeName); value != nil {
			setMappingValue(root, section, cloneYAMLNode(value))
			removeMappingKey(server, runtimeName)
		}
	}
	if chains := mappingValue(server, "proxy_chains"); chains != nil {
		proxy := mappingValue(root, "proxy")
		if proxy == nil {
			proxy = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setMappingValue(root, "proxy", proxy)
		}
		setMappingValue(proxy, "chains", cloneYAMLNode(chains))
		removeMappingKey(server, "proxy_chains")
	}
	if proxy := mappingValue(root, "proxy"); proxy != nil {
		moveNodePath(proxy, "additional", "trusted")
		moveNodePath(proxy, "client_ip_header", "ip_header")
	}
	if contact := mappingValue(root, "contact"); contact != nil {
		runtimeContactToCanonical(contact)
	}
	if notify := mappingValue(root, "notify"); notify != nil {
		runtimeNotifyToCanonical(notify)
	}
	if backup := mappingValue(root, "backup"); backup != nil {
		moveNodePath(backup, "encryption_password", "encryption.password")
	}
	if pid := configPathValue(server, "pidfile"); pid != nil {
		value := cloneYAMLNode(pid)
		if value.Kind == yaml.ScalarNode {
			value.Tag = "!!bool"
		}
		setConfigPath(server, "pid", value)
		removeConfigPath(server, "pidfile")
	}
	if value := mappingValue(server, "rate_limit"); value != nil {
		setMappingValue(root, "limit", cloneYAMLNode(value))
		removeMappingKey(server, "rate_limit")
	}
	if value := mappingValue(server, "limits"); value != nil {
		if limit := mappingValue(root, "limit"); limit == nil {
			setMappingValue(root, "limit", cloneYAMLNode(value))
		} else if limit.Kind == yaml.MappingNode {
			mergeMapping(limit, value)
		}
		removeMappingKey(server, "limits")
	}
	if metrics := mappingValue(server, "metrics"); metrics != nil {
		canonicalMetrics, logsMetrics := runtimeMetricsToCanonical(metrics)
		if logs := mappingValue(server, "logs"); logs != nil {
			mergeMapping(canonicalMetrics, runtimeLokiToCanonical(logs))
		}
		setMappingValue(root, "metrics", canonicalMetrics)
		if logs := mappingValue(server, "logs"); logs != nil {
			removeMappingPath(logs, "remote.loki")
		}
		removeMappingKey(server, "metrics")
		_ = logsMetrics
	}
	if value := mappingValue(server, "logs"); value != nil {
		setMappingValue(root, "log", runtimeLogToCanonical(value))
		removeMappingKey(server, "logs")
	}
	for _, key := range []string{"https_port", "user", "group", "cors", "auth", "image_proxy"} {
		removeMappingKey(server, key)
	}
	if len(server.Content) == 0 {
		removeMappingKey(root, "server")
	}
	return out, nil
}

func sanitizeCanonicalConfigLayer(node **yaml.Node, winners map[string]string, shadowed map[string]struct{}) error {
	discardLegacyCanonicalLogAliases(*node, winners)
	runtimeNode, err := canonicalToRuntimeConfig(*node)
	if err != nil {
		return err
	}
	sanitizeInvalidConfigTypes(runtimeNode, reflect.TypeOf(ServerConfig{}), "", winners, shadowed)
	normalizeRuntimeDirectoryPaths(runtimeNode, winners, shadowed, "configuration")
	canonicalNode, err := runtimeToCanonicalConfig(runtimeNode)
	if err != nil {
		return err
	}
	*node = canonicalNode
	return nil
}

func normalizeRuntimeDirectoryPaths(node *yaml.Node, winners map[string]string, shadowed map[string]struct{}, fallbackSource string) {
	root, err := mappingRoot(node)
	if err != nil {
		return
	}
	for _, entry := range []struct {
		key        string
		runtimeKey string
	}{
		{"data.dir", "data.dir"},
		{"log.dir", "server.logs.dir"},
		{"cache.dir", "server.cache.dir"},
		{"backup.dir", "server.backup.dir"},
	} {
		if _, overridden := shadowed[entry.key]; overridden {
			continue
		}
		value := configPathValue(root, entry.runtimeKey)
		if value == nil {
			continue
		}
		if value.Kind == yaml.ScalarNode && (value.Tag == "!!null" || value.Tag == "!!str" && strings.TrimSpace(value.Value) == "") {
			removeConfigPath(root, entry.runtimeKey)
			continue
		}
		source := winners[entry.key]
		if source == "" {
			source = fallbackSource
		}
		if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
			warnInvalidConfigValue(source, value.Line, entry.key, "invalid filesystem directory path; using the next lower configuration layer")
			removeConfigPath(root, entry.runtimeKey)
			continue
		}
		resolved, err := ResolveDirPath(value.Value)
		if err != nil {
			warnInvalidConfigValue(source, value.Line, entry.key, "invalid filesystem directory path; using the next lower configuration layer")
			removeConfigPath(root, entry.runtimeKey)
			continue
		}
		value.Value = filepath.Clean(resolved)
	}
}

func discardLegacyCanonicalLogAliases(node *yaml.Node, winners map[string]string) {
	root, err := mappingRoot(node)
	if err != nil {
		return
	}
	for _, path := range []string{
		"log.remote", "log.defaults",
		"log.access.format", "log.access.filename",
		"log.server.format", "log.server.filename",
		"log.error.format", "log.error.filename",
		"log.audit.format", "log.audit.filename",
		"log.security.format", "log.security.filename",
		"log.debug.format", "log.debug.filename",
	} {
		if value := configPathValue(root, path); value != nil {
			slog.Warn("unrecognized configuration key is ignored and preserved", "key", path, "source", winners[path], "line", value.Line)
			removeConfigPath(root, path)
		}
	}
}

func discardNonIdentityServerKeys(node *yaml.Node) []string {
	root, err := mappingRoot(node)
	if err != nil {
		return nil
	}
	server := mappingValue(root, "server")
	if server == nil || server.Kind != yaml.MappingNode {
		return nil
	}
	allowed := map[string]struct{}{
		"port": {}, "address": {}, "mode": {}, "fqdn": {}, "api_version": {},
		"pid": {}, "pidfile": {}, "daemonize": {}, "baseurl": {}, "token": {}, "https_port": {},
	}
	// canonicalToRuntimeConfig places root-level sections under ServerConfig
	// only on this private decode tree. They must survive runtime decoding even
	// though the persisted source schema keeps them at the YAML root.
	for _, runtimeName := range canonicalRuntimeSections {
		allowed[runtimeName] = struct{}{}
	}
	for _, section := range []string{"logs", "metrics", "rate_limit", "limits", "proxy_chains"} {
		allowed[section] = struct{}{}
	}
	var discarded []string
	for index := 0; index+1 < len(server.Content); {
		key := server.Content[index]
		if _, ok := allowed[key.Value]; ok {
			index += 2
			continue
		}
		discarded = append(discarded, "server."+key.Value)
		server.Content = append(server.Content[:index], server.Content[index+2:]...)
	}
	return discarded
}

func canonicalMetricsToRuntime(value *yaml.Node) (*yaml.Node, *yaml.Node) {
	out := cloneYAMLNode(value)
	if legacyToken := configPathValue(out, "loki.token"); legacyToken != nil && legacyToken.Kind != yaml.MappingNode {
		removeConfigPath(out, "loki.token")
		setConfigPath(out, "loki.token.push", cloneYAMLNode(legacyToken))
	}
	moveNodePath(out, "prometheus.token", "auth.tokens.prometheus")
	moveNodePath(out, "grafana.token", "auth.tokens.grafana")
	moveNodePath(out, "loki.token.pull", "auth.tokens.loki")
	moveNodePath(out, "allow_unauthenticated", "auth.allow_unauthenticated")
	logs := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, pair := range []struct{ source, target string }{
		{"loki.url", "remote.loki.push_url"},
		{"loki.enabled", "remote.loki.enabled"},
		{"loki.debug", "remote.loki.debug"},
		{"loki.tenant", "remote.loki.tenant_id"},
		{"loki.username", "remote.loki.auth.username"},
		{"loki.password", "remote.loki.auth.password"},
		{"loki.token.push", "remote.loki.auth.bearer_token"},
		{"loki.environment", "remote.loki.labels.environment"},
	} {
		moveNodePath(out, pair.source, pair.target)
		if value := configPathValue(out, pair.target); value != nil {
			setConfigPath(logs, pair.target, cloneYAMLNode(value))
			removeConfigPath(out, pair.target)
		}
	}
	return out, logs
}

func runtimeMetricsToCanonical(value *yaml.Node) (*yaml.Node, *yaml.Node) {
	out := cloneYAMLNode(value)
	moveNodePath(out, "auth.tokens.prometheus", "prometheus.token")
	moveNodePath(out, "auth.tokens.grafana", "grafana.token")
	moveNodePath(out, "auth.tokens.loki", "loki.token.pull")
	moveNodePath(out, "auth.allow_unauthenticated", "allow_unauthenticated")
	return out, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
}

func runtimeLokiToCanonical(logs *yaml.Node) *yaml.Node {
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, pair := range []struct{ source, target string }{
		{"remote.loki.push_url", "loki.url"},
		{"remote.loki.enabled", "loki.enabled"},
		{"remote.loki.debug", "loki.debug"},
		{"remote.loki.tenant_id", "loki.tenant"},
		{"remote.loki.auth.username", "loki.username"},
		{"remote.loki.auth.password", "loki.password"},
		{"remote.loki.auth.bearer_token", "loki.token.push"},
		{"remote.loki.labels.environment", "loki.environment"},
		{"auth.tokens.loki", "loki.token.pull"},
	} {
		if value := configPathValue(logs, pair.source); value != nil {
			setConfigPath(out, pair.target, cloneYAMLNode(value))
		}
	}
	return out
}

func removeMappingPath(node *yaml.Node, path string) { removeConfigPath(node, path) }

func canonicalContactToRuntime(contact *yaml.Node) {
	for _, role := range []string{"admin", "security", "abuse", "general"} {
		for _, transport := range []string{"telegram", "discord", "slack", "generic"} {
			moveNodePath(contact, role+".webhooks_"+transport, role+".webhooks."+transport)
			moveNodePath(contact, role+".webhooks_"+transport+"_secret", role+".webhooks."+transport+"_secret")
		}
	}
}

func runtimeContactToCanonical(contact *yaml.Node) {
	for _, role := range []string{"admin", "security", "abuse", "general"} {
		for _, transport := range []string{"telegram", "discord", "slack", "generic"} {
			moveNodePath(contact, role+".webhooks."+transport, role+".webhooks_"+transport)
			moveNodePath(contact, role+".webhooks."+transport+"_secret", role+".webhooks_"+transport+"_secret")
		}
	}
}

func canonicalNotifyToRuntime(notify *yaml.Node) {
	for _, rename := range []struct{ old, new string }{
		{"email.smtp_host", "email.smtp.host"},
		{"email.smtp_port", "email.smtp.port"},
		{"email.smtp_username", "email.smtp.username"},
		{"email.smtp_password", "email.smtp.password"},
		{"email.smtp_tls", "email.smtp.tls"},
		{"email.from_name", "email.from.name"},
		{"email.from_email", "email.from.email"},
		{"email.events_startup", "email.events.startup"},
		{"email.events_shutdown", "email.events.shutdown"},
		{"email.events_backup_complete", "email.events.backup_complete"},
		{"email.events_backup_failed", "email.events.backup_failed"},
		{"email.events_ssl_expiring", "email.events.ssl_expiring"},
		{"email.events_ssl_renewed", "email.events.ssl_renewed"},
		{"email.events_ssl_renewal_failed", "email.events.ssl_renewal_failed"},
		{"email.events_security_alert", "email.events.security_alert"},
		{"email.events_scheduler_error", "email.events.scheduler_error"},
		{"email.events_update_available", "email.events.update_available"},
		{"email.events_update_installed", "email.events.update_installed"},
		{"email.events_update_failed", "email.events.update_failed"},
		{"email.events_update_staged", "email.events.update_staged"},
		{"email.events_ip_blocked", "email.events.ip_blocked"},
	} {
		moveNodePath(notify, rename.old, rename.new)
	}
}

func runtimeNotifyToCanonical(notify *yaml.Node) {
	for _, rename := range []struct{ old, new string }{
		{"email.smtp.host", "email.smtp_host"},
		{"email.smtp.port", "email.smtp_port"},
		{"email.smtp.username", "email.smtp_username"},
		{"email.smtp.password", "email.smtp_password"},
		{"email.smtp.tls", "email.smtp_tls"},
		{"email.from.name", "email.from_name"},
		{"email.from.email", "email.from_email"},
		{"email.events.startup", "email.events_startup"},
		{"email.events.shutdown", "email.events_shutdown"},
		{"email.events.backup_complete", "email.events_backup_complete"},
		{"email.events.backup_failed", "email.events_backup_failed"},
		{"email.events.ssl_expiring", "email.events_ssl_expiring"},
		{"email.events.ssl_renewed", "email.events_ssl_renewed"},
		{"email.events.ssl_renewal_failed", "email.events_ssl_renewal_failed"},
		{"email.events.security_alert", "email.events_security_alert"},
		{"email.events.scheduler_error", "email.events_scheduler_error"},
		{"email.events.update_available", "email.events_update_available"},
		{"email.events.update_installed", "email.events_update_installed"},
		{"email.events.update_failed", "email.events_update_failed"},
		{"email.events.update_staged", "email.events_update_staged"},
		{"email.events.ip_blocked", "email.events_ip_blocked"},
	} {
		moveNodePath(notify, rename.old, rename.new)
	}
}

func canonicalLogToRuntime(value *yaml.Node) *yaml.Node {
	out := cloneYAMLNode(value)
	for _, kind := range []string{"access", "server", "error", "audit", "security", "debug"} {
		moveNodePath(out, kind+".type", kind+".format")
		moveNodePath(out, kind+".file", kind+".filename")
	}
	moveNodePath(out, "custom", "defaults.custom")
	moveNodePath(out, "rotate", "defaults.rotate")
	moveNodePath(out, "keep", "defaults.keep")
	moveNodePath(out, "syslog", "remote.syslog")
	moveNodePath(out, "remote.syslog.tls_verify_peer", "remote.syslog.tls.verify_peer")
	moveNodePath(out, "remote.syslog.tls_ca_file", "remote.syslog.tls.ca_file")
	moveNodePath(out, "remote.syslog.tls_client_cert_file", "remote.syslog.tls.client_cert_file")
	moveNodePath(out, "remote.syslog.tls_client_key_file", "remote.syslog.tls.client_key_file")
	return out
}

func runtimeLogToCanonical(value *yaml.Node) *yaml.Node {
	out := cloneYAMLNode(value)
	for _, kind := range []string{"access", "server", "error", "audit", "security", "debug"} {
		moveNodePath(out, kind+".format", kind+".type")
		moveNodePath(out, kind+".filename", kind+".file")
	}
	moveNodePath(out, "defaults.custom", "custom")
	moveNodePath(out, "defaults.rotate", "rotate")
	moveNodePath(out, "defaults.keep", "keep")
	moveNodePath(out, "remote.syslog", "syslog")
	moveNodePath(out, "syslog.tls.verify_peer", "syslog.tls_verify_peer")
	moveNodePath(out, "syslog.tls.ca_file", "syslog.tls_ca_file")
	moveNodePath(out, "syslog.tls.client_cert_file", "syslog.tls_client_cert_file")
	moveNodePath(out, "syslog.tls.client_key_file", "syslog.tls_client_key_file")
	return out
}

func mappingRoot(node *yaml.Node) (*yaml.Node, error) {
	if node == nil {
		return nil, fmt.Errorf("configuration is empty")
	}
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil, fmt.Errorf("configuration is empty")
		}
		node = node.Content[0]
	}
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("configuration root must be a mapping")
	}
	return node, nil
}

func scalarKey(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func setMappingValue(mapping *yaml.Node, key string, value *yaml.Node) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content[i+1] = value
			return
		}
	}
	mapping.Content = append(mapping.Content, scalarKey(key), value)
}

func mergeMapping(destination, source *yaml.Node) {
	for i := 0; i+1 < len(source.Content); i += 2 {
		key, value := source.Content[i], source.Content[i+1]
		if existing := mappingValue(destination, key.Value); existing != nil && existing.Kind == yaml.MappingNode && value.Kind == yaml.MappingNode {
			mergeMapping(existing, value)
			continue
		}
		setMappingValue(destination, key.Value, cloneYAMLNode(value))
	}
}

func moveNodePath(node *yaml.Node, source, destination string) {
	value := configPathValue(node, source)
	if value == nil {
		return
	}
	if configPathValue(node, destination) == nil {
		setConfigPath(node, destination, cloneYAMLNode(value))
	}
	removeConfigPath(node, source)
}
