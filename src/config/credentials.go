package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

func extractCredentialsFromFiles(path string) (bool, error) {
	main, err := yamlNodeFromConfig(path)
	if err != nil {
		return false, err
	}
	dropIns, err := configDropInPaths(path)
	if err != nil {
		return false, err
	}
	secretPath := filepath.Join(filepath.Dir(path), "secrets.yml")
	if isSymlinkPath(secretPath) {
		return false, nil
	}
	secretNode := emptyCredentialDocument()
	changedFiles := make(map[string]*yaml.Node)
	paths := append([]string{path}, dropIns...)
	for _, sourcePath := range paths {
		if isSymlinkPath(sourcePath) {
			continue
		}
		document := main
		if sourcePath != path {
			document, _, err = loadConfigSource(sourcePath, configSourceDropIn)
			if err != nil {
				return false, fmt.Errorf("read configuration file %s: %w", sourcePath, err)
			}
			if document == nil {
				continue
			}
		}
		before, err := yaml.Marshal(document)
		if err != nil {
			return false, fmt.Errorf("encode configuration file %s: %w", sourcePath, err)
		}
		moved := emptyCredentialDocument()
		extractCanonicalCredentials(document, moved)
		if hasConfigSecrets(moved) {
			mergeSecretNode(secretNode.Content[0], moved.Content[0])
		}
		after, err := yaml.Marshal(document)
		if err != nil {
			return false, fmt.Errorf("encode configuration file %s: %w", sourcePath, err)
		}
		if !bytes.Equal(before, after) {
			changedFiles[sourcePath] = document
		}
	}
	if len(changedFiles) == 0 {
		return false, nil
	}
	if existing, readErr := yamlNodeFromConfig(secretPath); readErr == nil {
		mergeSecretNode(secretNode.Content[0], existing.Content[0])
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return false, fmt.Errorf("read credentials file %s: %w", secretPath, readErr)
	}
	if err := writeYAMLAtomic(secretPath, secretNode, ".secrets.yml-*"); err != nil {
		return false, fmt.Errorf("write credentials file %s: %w", secretPath, err)
	}
	for sourcePath, document := range changedFiles {
		if err := writeYAMLAtomic(sourcePath, document, ".server-config.yml-*"); err != nil {
			return false, fmt.Errorf("remove credential from %s: %w", sourcePath, err)
		}
	}
	return true, nil
}

func isSymlinkPath(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func extractCanonicalCredentials(mainNode, secretNode *yaml.Node) {
	mainRoot, secretRoot := configYAMLRoot(mainNode), configYAMLRoot(secretNode)
	if mainRoot == nil || secretRoot == nil {
		return
	}
	var walk func(*yaml.Node, string, *yaml.Node) bool
	walk = func(current *yaml.Node, prefix string, secret *yaml.Node) bool {
		if current.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(current.Content); {
				key, value := current.Content[i], current.Content[i+1]
				path := key.Value
				if prefix != "" {
					path = prefix + "." + path
				}
				if canonicalCredentialPath(path) || canonicalCredentialURLPath(path, value) {
					secret.Content = append(secret.Content, cloneYAMLNode(key), cloneYAMLNode(value))
					current.Content = append(current.Content[:i], current.Content[i+2:]...)
					continue
				}
				child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				if walk(value, path, child) {
					mergeSecretMapping(secret, key, child)
				}
				i += 2
			}
			return len(secret.Content) > 0
		}
		if current.Kind == yaml.SequenceNode {
			found := false
			secret.Kind, secret.Tag = yaml.SequenceNode, "!!seq"
			for index, item := range current.Content {
				child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				if walk(item, fmt.Sprintf("%s.%d", prefix, index), child) {
					found = true
				}
				secret.Content = append(secret.Content, child)
			}
			return found
		}
		return false
	}
	walk(mainRoot, "", secretRoot)
}

func canonicalCredentialPath(path string) bool {
	switch path {
	case "server.operator_token", "security.encryption_key", "security.encryption_key_version",
		"notify.email.smtp.password", "db.password", "db.token", "db.cache.password",
		"page.contact.captcha.secret_key", "backup.encryption.password",
		"metric.prometheus.token", "metric.grafana.token", "metric.loki.push_token",
		"metric.loki.status_token", "metric.loki.user", "metric.loki.password",
		"search.safe.google_safe_browsing_api_key", "search.safe.phishtank_api_key",
		"search.widgets.tracking.api_key":
		return true
	}
	if strings.HasPrefix(path, "ssl.letsencrypt.dns.credentials.") {
		return path != "ssl.letsencrypt.dns.credentials.DNSUPDATE_TSIG_FILE"
	}
	parts := strings.Split(path, ".")
	if len(parts) >= 3 && parts[0] == "contact" && strings.HasPrefix(parts[len(parts)-1], "webhooks_") {
		return true
	}
	if len(parts) >= 4 && parts[0] == "webhooks" && strings.HasSuffix(parts[len(parts)-1], "_secret") {
		return true
	}
	if len(parts) == 6 && parts[0] == "proxy" && parts[1] == "chains" && parts[3] == "hops" {
		if _, err := strconv.Atoi(parts[4]); err == nil {
			return parts[5] == "username" || parts[5] == "password"
		}
		return false
	}
	return strings.HasSuffix(path, ".client_secret") || strings.HasSuffix(path, ".bind_password") ||
		strings.HasSuffix(path, "._secret") || strings.HasSuffix(path, ".password") ||
		strings.HasSuffix(path, ".token") || strings.HasSuffix(path, ".api_key") ||
		strings.HasSuffix(path, ".secret_key")
}

func canonicalCredentialURLPath(path string, value *yaml.Node) bool {
	if path != "db.url" && path != "db.cache.url" {
		return false
	}
	return configSecretURLPath("db.url", value)
}

func emptyCredentialDocument() *yaml.Node {
	return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
}
