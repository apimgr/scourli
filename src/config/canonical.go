package config

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// canonicalRuntimeSections maps canonical root sections to runtime fields.
// The file tree stays canonical; this mapping applies only to private copies.
var canonicalRuntimeSections = map[string]string{
	"ssl": "ssl", "compression": "compression",
	"security": "security", "restore": "restore", "backup": "backup", "compliance": "compliance",
	"maintenance": "maintenance", "update": "update", "debug": "debug",
	"healthz": "healthz", "geoip": "geoip", "contact": "contact",
	"tracking": "tracking", "tor": "tor", "i2p": "i2p",
	"notify": "notifications", "page": "pages", "token": "tokens",
	"proxy": "trusted_proxies", "url_detection": "url_detection", "i18n": "i18n",
}

func canonicalConfigPath(path string) string {
	for canonical, runtimeName := range canonicalRuntimeSections {
		prefix := "server." + runtimeName
		if path == prefix || strings.HasPrefix(path, prefix+".") {
			return canonical + strings.TrimPrefix(path, prefix)
		}
	}
	for runtimeName, canonical := range map[string]string{
		"logs": "logging", "rate_limit": "limit", "limits": "limit", "proxy_chains": "proxy.chains",
	} {
		prefix := "server." + runtimeName
		if path == prefix || strings.HasPrefix(path, prefix+".") {
			return canonical + strings.TrimPrefix(path, prefix)
		}
	}
	for runtimeName, canonical := range map[string]string{
		"token": "operator_token", "baseurl": "base_path", "pidfile": "pid_file",
	} {
		prefix := "server." + runtimeName
		if path == prefix || strings.HasPrefix(path, prefix+".") {
			return "server." + canonical + strings.TrimPrefix(path, prefix)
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
	// Runtime cache settings are synthesized only from canonical cache.dir and
	// db.cache.*. A directly supplied server.cache is not a public config path.
	if legacyRuntimeCache := mappingValue(server, "cache"); legacyRuntimeCache != nil {
		setMappingValue(runtimeRoot, "__unknown_server_cache", cloneYAMLNode(legacyRuntimeCache))
		removeMappingKey(server, "cache")
	}
	if cache := mappingValue(runtimeRoot, "cache"); cache != nil {
		if cache.Kind != yaml.MappingNode {
			setMappingValue(runtimeRoot, "__unknown_root_cache", cloneYAMLNode(cache))
			removeMappingKey(runtimeRoot, "cache")
			cache = nil
		}
		if cache == nil {
			goto cacheDone
		}
		unknown := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if dir := mappingValue(cache, "dir"); dir != nil {
			serverCache := mappingValue(server, "cache")
			if serverCache == nil {
				serverCache = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				setMappingValue(server, "cache", serverCache)
			}
			setMappingValue(serverCache, "dir", cloneYAMLNode(dir))
		}
		for index := 0; index+1 < len(cache.Content); index += 2 {
			if cache.Content[index].Value != "dir" {
				unknown.Content = append(unknown.Content, cloneYAMLNode(cache.Content[index]), cloneYAMLNode(cache.Content[index+1]))
			}
		}
		if len(unknown.Content) > 0 {
			setMappingValue(runtimeRoot, "__unknown_root_cache", unknown)
		}
		removeMappingKey(runtimeRoot, "cache")
	}
cacheDone:
	if dbCache := configPathValue(runtimeRoot, "db.cache"); dbCache != nil {
		if dbCache.Kind != yaml.MappingNode {
			setMappingValue(runtimeRoot, "__unknown_db_cache", cloneYAMLNode(dbCache))
			removeConfigPath(runtimeRoot, "db.cache")
			dbCache = nil
		}
		if dbCache == nil {
			goto dbCacheDone
		}
		serverCache := mappingValue(server, "cache")
		if serverCache == nil {
			serverCache = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setMappingValue(server, "cache", serverCache)
		}
		for _, pair := range []struct{ from, to string }{
			{"type", "type"}, {"url", "url"}, {"host", "host"}, {"port", "port"},
			{"user", "username"}, {"password", "password"}, {"db", "db"},
			{"pool_size", "pool_size"}, {"timeout", "timeout"}, {"key_prefix", "prefix"},
		} {
			if value := mappingValue(dbCache, pair.from); value != nil {
				setMappingValue(serverCache, pair.to, cloneYAMLNode(value))
			}
		}
		if tls := mappingValue(dbCache, "tls"); tls != nil {
			if tls.Kind != yaml.MappingNode {
				setMappingValue(runtimeRoot, "__unknown_db_cache_tls", cloneYAMLNode(tls))
			}
			unknownTLS := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			if mode := mappingValue(tls, "mode"); mode != nil {
				modeValue := strings.ToLower(strings.TrimSpace(mode.Value))
				setMappingValue(serverCache, "tls_mode", cloneYAMLNode(mode))
				setMappingValue(serverCache, "tls", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(modeValue != "off")})
				setMappingValue(serverCache, "tls_skip_verify", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(modeValue == "require")})
			}
			for _, pair := range []struct{ from, to string }{{"ca", "tls_ca"}, {"cert", "tls_cert"}, {"key", "tls_key"}} {
				if value := mappingValue(tls, pair.from); value != nil {
					setMappingValue(serverCache, pair.to, cloneYAMLNode(value))
				}
			}
			for index := 0; index+1 < len(tls.Content); index += 2 {
				key := tls.Content[index].Value
				if key != "mode" && key != "ca" && key != "cert" && key != "key" {
					unknownTLS.Content = append(unknownTLS.Content, cloneYAMLNode(tls.Content[index]), cloneYAMLNode(tls.Content[index+1]))
				}
			}
			if len(unknownTLS.Content) > 0 {
				setMappingValue(runtimeRoot, "__unknown_db_cache_tls", unknownTLS)
			}
		}
		unknownCache := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		knownCacheKeys := map[string]struct{}{"type": {}, "url": {}, "host": {}, "port": {}, "user": {}, "password": {}, "db": {}, "pool_size": {}, "timeout": {}, "key_prefix": {}, "tls": {}}
		for index := 0; index+1 < len(dbCache.Content); index += 2 {
			if _, ok := knownCacheKeys[dbCache.Content[index].Value]; !ok {
				unknownCache.Content = append(unknownCache.Content, cloneYAMLNode(dbCache.Content[index]), cloneYAMLNode(dbCache.Content[index+1]))
			}
		}
		if len(unknownCache.Content) > 0 {
			setMappingValue(runtimeRoot, "__unknown_db_cache", unknownCache)
		}
		removeConfigPath(runtimeRoot, "db.cache")
	}
dbCacheDone:
	if db := mappingValue(runtimeRoot, "db"); db != nil {
		moveNodePath(db, "user", "username")
		moveNodePath(db, "tls.mode", "sslmode")
		moveNodePath(db, "tls.ca", "ssl_ca")
		moveNodePath(db, "tls.cert", "ssl_cert")
		moveNodePath(db, "tls.key", "ssl_key")
	}
	if proxy := mappingValue(runtimeRoot, "proxy"); proxy != nil && proxy.Kind == yaml.MappingNode {
		if chains := mappingValue(proxy, "chains"); chains != nil {
			setMappingValue(server, "proxy_chains", cloneYAMLNode(chains))
			removeMappingKey(proxy, "chains")
		}
	}
	if pid := mappingValue(server, "pid_file"); pid != nil {
		setMappingValue(server, "pidfile", cloneYAMLNode(pid))
		removeMappingKey(server, "pid_file")
	}
	moveNodePath(server, "operator_token", "token")
	moveNodePath(server, "base_path", "baseurl")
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
	if pages := mappingValue(server, "pages"); pages != nil {
		canonicalPageContactToRuntime(mappingValue(pages, "contact"))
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
	}
	if backup := mappingValue(server, "backup"); backup != nil {
		moveNodePath(backup, "encryption.password", "encryption_password")
	}
	if value := mappingValue(root, "metric"); value != nil {
		metrics, logs := canonicalMetricsToRuntime(value)
		setMappingValue(server, "metrics", metrics)
		if existing := mappingValue(server, "logs"); existing == nil {
			setMappingValue(server, "logs", logs)
		} else if existing.Kind == yaml.MappingNode {
			mergeMapping(existing, logs)
		}
		removeMappingKey(runtimeRoot, "metrics")
	}
	if value := mappingValue(root, "logging"); value != nil {
		logs := canonicalLogToRuntime(value)
		if existing := mappingValue(server, "logs"); existing == nil {
			setMappingValue(server, "logs", logs)
		} else if existing.Kind == yaml.MappingNode {
			mergeMapping(existing, logs)
		}
		removeMappingKey(runtimeRoot, "logging")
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
	if cache := mappingValue(server, "cache"); cache != nil {
		if dir := mappingValue(cache, "dir"); dir != nil {
			setConfigPath(root, "cache.dir", cloneYAMLNode(dir))
		}
		backend := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, pair := range []struct{ from, to string }{
			{"type", "type"}, {"url", "url"}, {"host", "host"}, {"port", "port"},
			{"username", "user"}, {"password", "password"}, {"db", "db"},
			{"pool_size", "pool_size"}, {"timeout", "timeout"}, {"prefix", "key_prefix"},
		} {
			if value := mappingValue(cache, pair.from); value != nil {
				setMappingValue(backend, pair.to, cloneYAMLNode(value))
			}
		}
		tls := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if value := mappingValue(cache, "tls_mode"); value != nil && strings.TrimSpace(value.Value) != "" {
			setMappingValue(tls, "mode", cloneYAMLNode(value))
		} else if value := mappingValue(cache, "tls"); value != nil {
			mode := "off"
			if strings.EqualFold(value.Value, "true") {
				mode = "require"
			}
			setMappingValue(tls, "mode", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: mode})
		}
		for _, pair := range []struct{ from, to string }{{"tls_ca", "ca"}, {"tls_cert", "cert"}, {"tls_key", "key"}} {
			if value := mappingValue(cache, pair.from); value != nil {
				setMappingValue(tls, pair.to, cloneYAMLNode(value))
			}
		}
		if len(tls.Content) > 0 {
			setMappingValue(backend, "tls", tls)
		}
		if len(backend.Content) > 0 {
			setConfigPath(root, "db.cache", backend)
		}
		removeMappingKey(server, "cache")
	}
	for section, runtimeName := range canonicalRuntimeSections {
		if value := mappingValue(server, runtimeName); value != nil {
			setMappingValue(root, section, cloneYAMLNode(value))
			removeMappingKey(server, runtimeName)
		}
	}
	if pages := mappingValue(root, "page"); pages != nil {
		runtimePageContactToCanonical(mappingValue(pages, "contact"))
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
	}
	if backup := mappingValue(root, "backup"); backup != nil {
		moveNodePath(backup, "encryption_password", "encryption.password")
	}
	if pid := configPathValue(server, "pidfile"); pid != nil {
		value := cloneYAMLNode(pid)
		if value.Kind == yaml.ScalarNode {
			value.Tag = "!!bool"
		}
		setConfigPath(server, "pid_file", value)
		removeConfigPath(server, "pidfile")
	}
	moveNodePath(server, "token", "operator_token")
	moveNodePath(server, "baseurl", "base_path")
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
		setMappingValue(root, "metric", canonicalMetrics)
		if logs := mappingValue(server, "logs"); logs != nil {
			removeMappingPath(logs, "remote.loki")
		}
		removeMappingKey(server, "metrics")
		_ = logsMetrics
	}
	if value := mappingValue(server, "logs"); value != nil {
		setMappingValue(root, "logging", runtimeLogToCanonical(value))
		removeMappingKey(server, "logs")
	}
	for _, key := range []string{"https_port", "user", "group", "cors", "auth", "image_proxy"} {
		removeMappingKey(server, key)
	}
	if db := mappingValue(root, "db"); db != nil {
		moveNodePath(db, "username", "user")
		moveNodePath(db, "sslmode", "tls.mode")
		moveNodePath(db, "ssl_ca", "tls.ca")
		moveNodePath(db, "ssl_cert", "tls.cert")
		moveNodePath(db, "ssl_key", "tls.key")
	}
	if len(server.Content) == 0 {
		removeMappingKey(root, "server")
	}
	return out, nil
}

func sanitizeCanonicalConfigLayer(node **yaml.Node, winners map[string]string, shadowed map[string]struct{}) error {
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
		{"logging.dir", "server.logs.dir"},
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
		"pid": {}, "pidfile": {}, "daemonize": {}, "baseurl": {}, "https_port": {}, "token": {},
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
	allowed["cache"] = struct{}{}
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
	moveNodePath(out, "prometheus.token", "auth.tokens.prometheus")
	moveNodePath(out, "grafana.token", "auth.tokens.grafana")
	moveNodePath(out, "loki.status_token", "auth.tokens.loki")
	moveNodePath(out, "allow_unauthenticated", "auth.allow_unauthenticated")
	logs := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, pair := range []struct{ source, target string }{
		{"loki.url", "remote.loki.push_url"},
		{"loki.debug", "remote.loki.debug"},
		{"loki.tenant", "remote.loki.tenant_id"},
		{"loki.user", "remote.loki.auth.username"},
		{"loki.password", "remote.loki.auth.password"},
		{"loki.push_token", "remote.loki.auth.bearer_token"},
		{"loki.environment", "remote.loki.labels.environment"},
		{"loki.batch_size", "remote.loki.batch_size"},
		{"loki.flush_interval", "remote.loki.flush_interval"},
		{"loki.queue_capacity", "remote.loki.queue_capacity"},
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
		{"remote.loki.auth.username", "loki.user"},
		{"remote.loki.auth.password", "loki.password"},
		{"remote.loki.auth.bearer_token", "loki.push_token"},
		{"remote.loki.labels.environment", "loki.environment"},
		{"remote.loki.batch_size", "loki.batch_size"},
		{"remote.loki.flush_interval", "loki.flush_interval"},
		{"remote.loki.queue_capacity", "loki.queue_capacity"},
		{"auth.tokens.loki", "loki.status_token"},
	} {
		if value := configPathValue(logs, pair.source); value != nil {
			setConfigPath(out, pair.target, cloneYAMLNode(value))
		}
	}
	return out
}

func removeMappingPath(node *yaml.Node, path string) { removeConfigPath(node, path) }

func removeMappingKey(mapping *yaml.Node, key string) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			mapping.Content = append(mapping.Content[:index], mapping.Content[index+2:]...)
			return
		}
	}
}

func setConfigPath(document *yaml.Node, dottedPath string, value *yaml.Node) {
	parts := strings.Split(dottedPath, ".")
	if len(parts) == 0 || parts[len(parts)-1] == "" || value == nil {
		return
	}
	current := configYAMLRoot(document)
	if current == nil || current.Kind != yaml.MappingNode {
		return
	}
	for _, part := range parts[:len(parts)-1] {
		next := mappingValue(current, part)
		if next == nil {
			next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setMappingValue(current, part, next)
		}
		if next.Kind != yaml.MappingNode {
			return
		}
		current = next
	}
	setMappingValue(current, parts[len(parts)-1], cloneYAMLNode(value))
}

func removeConfigPath(document *yaml.Node, dottedPath string) bool {
	parts := strings.Split(dottedPath, ".")
	if len(parts) == 0 || parts[len(parts)-1] == "" {
		return false
	}
	current := configYAMLRoot(document)
	parents := make([]*yaml.Node, 0, len(parts))
	keys := make([]string, 0, len(parts))
	for _, part := range parts[:len(parts)-1] {
		if current == nil || current.Kind != yaml.MappingNode {
			return false
		}
		parents = append(parents, current)
		keys = append(keys, part)
		current = mappingValue(current, part)
	}
	if current == nil || current.Kind != yaml.MappingNode || mappingValue(current, parts[len(parts)-1]) == nil {
		return false
	}
	removeMappingKey(current, parts[len(parts)-1])
	for index := len(parents) - 1; index >= 0; index-- {
		child := mappingValue(parents[index], keys[index])
		if child == nil || child.Kind != yaml.MappingNode || len(child.Content) > 0 {
			break
		}
		removeMappingKey(parents[index], keys[index])
	}
	return true
}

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

func canonicalLogToRuntime(value *yaml.Node) *yaml.Node {
	out := cloneYAMLNode(value)
	for _, pair := range []struct{ canonical, runtime string }{
		{"access_log", "access"}, {"server_log", "server"}, {"error_log", "error"},
		{"audit_log", "audit"}, {"security_log", "security"}, {"debug_log", "debug"},
	} {
		moveNodePath(out, pair.canonical, pair.runtime)
		moveNodePath(out, pair.runtime+".file", pair.runtime+".filename")
		moveNodePath(out, pair.runtime+".pattern", pair.runtime+".custom")
	}
	moveNodePath(out, "rotate", "defaults.rotate")
	moveNodePath(out, "retention", "defaults.keep")
	moveNodePath(out, "audit_log.retention", "audit.keep")
	moveNodePath(out, "syslog", "remote.syslog")
	moveNodePath(out, "remote.syslog.debug", "remote.syslog.forward_debug")
	moveNodePath(out, "remote.syslog.tls.verify", "remote.syslog.tls.verify_peer")
	moveNodePath(out, "remote.syslog.tls.ca", "remote.syslog.tls.ca_file")
	moveNodePath(out, "remote.syslog.tls.cert", "remote.syslog.tls.client_cert_file")
	moveNodePath(out, "remote.syslog.tls.key", "remote.syslog.tls.client_key_file")
	for _, path := range []string{"remote.syslog.enabled", "remote.syslog.app_name", "access_log.enabled", "audit_log.enabled", "audit_logging.compress", "debug_log.enabled", "server_log.format", "error_log.format", "debug_log.format"} {
		removeConfigPath(out, path)
	}
	return out
}

func runtimeLogToCanonical(value *yaml.Node) *yaml.Node {
	out := cloneYAMLNode(value)
	for _, pair := range []struct{ runtime, canonical string }{
		{"access", "access_log"}, {"server", "server_log"}, {"error", "error_log"},
		{"audit", "audit_log"}, {"security", "security_log"}, {"debug", "debug_log"},
	} {
		moveNodePath(out, pair.runtime, pair.canonical)
		moveNodePath(out, pair.canonical+".filename", pair.canonical+".file")
		moveNodePath(out, pair.canonical+".custom", pair.canonical+".pattern")
	}
	moveNodePath(out, "defaults.rotate", "rotate")
	moveNodePath(out, "defaults.keep", "retention")
	moveNodePath(out, "remote.syslog", "syslog")
	moveNodePath(out, "syslog.forward_debug", "syslog.debug")
	moveNodePath(out, "syslog.tls.verify_peer", "syslog.tls.verify")
	moveNodePath(out, "syslog.tls.ca_file", "syslog.tls.ca")
	moveNodePath(out, "syslog.tls.client_cert_file", "syslog.tls.cert")
	moveNodePath(out, "syslog.tls.client_key_file", "syslog.tls.key")
	for _, path := range []string{"file", "format", "defaults.custom", "access.enabled", "audit.enabled", "audit.compress", "debug.enabled", "server.format", "error.format", "debug.format", "remote.syslog.enabled", "remote.syslog.app_name"} {
		removeConfigPath(out, path)
	}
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

func canonicalPageContactToRuntime(contact *yaml.Node) {
	if contact == nil || contact.Kind != yaml.MappingNode {
		return
	}
	captcha := mappingValue(contact, "captcha")
	if captcha == nil || captcha.Kind != yaml.MappingNode {
		return
	}
	removeMappingKey(contact, "captcha")
	for _, field := range []struct{ from, to string }{
		{"provider", "captcha"}, {"site_key", "captcha_site_key"}, {"secret_key", "captcha_secret_key"},
	} {
		if value := mappingValue(captcha, field.from); value != nil {
			setMappingValue(contact, field.to, cloneYAMLNode(value))
		}
	}
}

func runtimePageContactToCanonical(contact *yaml.Node) {
	if contact == nil || contact.Kind != yaml.MappingNode {
		return
	}
	if captchaValue := mappingValue(contact, "captcha"); captchaValue != nil && captchaValue.Kind == yaml.MappingNode {
		return
	}
	captcha := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, field := range []struct{ from, to string }{
		{"captcha", "provider"}, {"captcha_site_key", "site_key"}, {"captcha_secret_key", "secret_key"},
	} {
		if value := mappingValue(contact, field.from); value != nil {
			setMappingValue(captcha, field.to, cloneYAMLNode(value))
			removeMappingKey(contact, field.from)
		}
	}
	if len(captcha.Content) > 0 {
		setMappingValue(contact, "captcha", captcha)
	}
}
