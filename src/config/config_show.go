package config

import (
	"bytes"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// RenderConfigWithSources returns the effective configuration as YAML with a
// source comment above every value. Sensitive values are always redacted.
func RenderConfigWithSources(cfg *ServerConfig, options ProcessOptions) ([]byte, error) {
	if cfg == nil {
		return nil, fmt.Errorf("server configuration is unavailable")
	}

	cfg.mu.RLock()
	node, err := configNodeFromServer(cfg)
	winners := cloneConfigSources(cfg.configWinners)
	runtimeOverrides := make(map[string]bool, len(cfg.runtimeOverrides))
	for key, enabled := range cfg.runtimeOverrides {
		runtimeOverrides[key] = enabled
	}
	cfg.mu.RUnlock()
	if err != nil {
		return nil, fmt.Errorf("encode effective configuration: %w", err)
	}
	if len(node.Content) == 0 {
		return nil, fmt.Errorf("effective configuration is empty")
	}
	root := node
	if node.Kind == yaml.DocumentNode {
		root = node.Content[0]
	}
	applyConfigShowProcessOptions(root, runtimeOverrides, options)
	annotateConfigSources(root, "", winners, runtimeOverrides, options)

	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(root); err != nil {
		return nil, fmt.Errorf("encode sourced configuration: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("finish sourced configuration: %w", err)
	}
	return output.Bytes(), nil
}

func applyConfigShowProcessOptions(root *yaml.Node, runtimeOverrides map[string]bool, options ProcessOptions) {
	if options.Mode != "" {
		replaceConfigPath(root, "server.mode", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: options.Mode})
		runtimeOverrides["server.mode"] = true
	}
	if options.Port != "" {
		if port, httpsPort, err := ParsePortValue(options.Port); err == nil {
			replaceConfigPath(root, "server.port", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(port)})
			if httpsPort > 0 {
				replaceConfigPath(root, "server.https_port", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(httpsPort)})
			} else {
				removeConfigPath(root, "server.https_port")
			}
			runtimeOverrides["server.port"] = true
		}
	}
	for _, override := range []struct{ path, value string }{
		{path: "server.address", value: options.Address},
		{path: "server.baseurl", value: options.BaseURL},
	} {
		if override.value == "" {
			continue
		}
		replaceConfigPath(root, override.path, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: override.value})
		runtimeOverrides[override.path] = true
	}
}

func annotateConfigSources(node *yaml.Node, path string, winners map[string]string, runtimeOverrides map[string]bool, options ProcessOptions) {
	if node.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode := node.Content[index]
		valueNode := node.Content[index+1]
		valuePath := keyNode.Value
		if path != "" {
			valuePath = path + "." + valuePath
		}
		if valueNode.Kind == yaml.MappingNode && len(valueNode.Content) > 0 {
			annotateConfigSources(valueNode, valuePath, winners, runtimeOverrides, options)
			continue
		}
		if configShowSensitivePath(valuePath) {
			redactConfigNode(valueNode)
		} else if isConfigShowSecretURL(valuePath, valueNode) {
			valueNode.Value = redactConfigURL(valueNode.Value)
		}
		keyNode.HeadComment = "source: " + configValueSource(valuePath, winners, runtimeOverrides, options)
	}
}

func isConfigShowSecretURL(path string, value *yaml.Node) bool {
	if configSecretURLPath(path, value) {
		return true
	}
	if path != "cache.url" || value == nil || value.Kind != yaml.ScalarNode {
		return false
	}
	return configSecretURLPath("server.cache.url", value)
}

func configShowSensitivePath(path string) bool {
	if configSecretPath(path) {
		return true
	}
	lower := strings.ToLower(path)
	for _, marker := range []string{".password", ".secret", ".api_key", ".api_token", ".webhook", ".token"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func configValueSource(path string, winners map[string]string, runtimeOverrides map[string]bool, options ProcessOptions) string {
	if runtimeOverrides[path] {
		if configCLIOverridesPath(path, options) {
			return "flag"
		}
		return "environment"
	}
	if winner := winners[path]; winner != "" {
		base := filepath.Base(winner)
		if base == "secrets.yml" {
			return "secrets.yml"
		}
		if strings.Contains(filepath.ToSlash(winner), "/server.d/") {
			return "drop-in: " + base
		}
		return "server.yml"
	}
	return "default"
}

func configCLIOverridesPath(path string, options ProcessOptions) bool {
	switch path {
	case "server.mode":
		return options.Mode != ""
	case "server.port":
		return options.Port != ""
	case "server.address":
		return options.Address != ""
	case "server.baseurl":
		return options.BaseURL != ""
	case "server.debug.enabled":
		return options.DebugSet
	default:
		return false
	}
}

func redactConfigNode(node *yaml.Node) {
	if node.Kind == yaml.MappingNode {
		for index := 0; index+1 < len(node.Content); index += 2 {
			redactConfigNode(node.Content[index+1])
		}
		return
	}
	if node.Kind == yaml.SequenceNode {
		for _, child := range node.Content {
			redactConfigNode(child)
		}
		return
	}
	node.Value = "********"
	node.Tag = "!!str"
}

func redactConfigURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "********"
	}
	if user := parsed.User; user != nil {
		username := user.Username()
		if _, hasPassword := user.Password(); hasPassword || username != "" {
			parsed.User = url.UserPassword(username, "********")
		}
	}
	query := parsed.Query()
	for key, values := range query {
		switch strings.ToLower(key) {
		case "password", "pwd", "token", "authtoken", "jwt":
			for index := range values {
				values[index] = "********"
			}
			query[key] = values
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}
