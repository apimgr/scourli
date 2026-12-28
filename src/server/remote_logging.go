package server

import (
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/logging"
)

func configureRemoteLogging(manager *logging.Manager, cfg *config.ServerConfig) error {
	remote := cfg.Server.Logs.Remote
	flushInterval, err := time.ParseDuration(remote.Loki.FlushInterval)
	if remote.Loki.Enabled && err != nil {
		return err
	}
	options := logging.RemoteOptions{
		Loki: logging.LokiRemoteOptions{
			Enabled:       remote.Loki.Enabled,
			ForwardDebug:  remote.Loki.Debug,
			PushURL:       remote.Loki.PushURL,
			TenantID:      remote.Loki.TenantID,
			AuthType:      remote.Loki.Auth.Type,
			BearerToken:   remote.Loki.Auth.BearerToken,
			Username:      remote.Loki.Auth.Username,
			Password:      remote.Loki.Auth.Password,
			Service:       remote.Loki.Labels.Service,
			Environment:   remote.Loki.Labels.Environment,
			BatchSize:     remote.Loki.BatchSize,
			FlushInterval: flushInterval,
			QueueCapacity: remote.Loki.QueueCapacity,
		},
		Syslog: logging.SyslogRemoteOptions{
			Enabled:      remote.Syslog.Enabled,
			ForwardDebug: remote.Syslog.ForwardDebug,
			Address:      remote.Syslog.Address,
			Transport:    remote.Syslog.Transport,
			AppName:      remote.Syslog.AppName,
			Facility:     remote.Syslog.Facility,
			VerifyPeer:   remote.Syslog.TLS.VerifyPeer,
			CAFile:       remote.Syslog.TLS.CAFile,
			ClientCert:   remote.Syslog.TLS.ClientCertFile,
			ClientKey:    remote.Syslog.TLS.ClientKeyFile,
			ConfigDir:    config.GetConfigDir(),
		},
		Secrets: configuredLogSecrets(reflect.ValueOf(cfg), ""),
	}
	return manager.ConfigureRemote(options)
}

func configuredLogSecrets(value reflect.Value, key string) []string {
	if !value.IsValid() {
		return nil
	}
	for value.Kind() == reflect.Interface || value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return nil
		}
		value = value.Elem()
	}
	switch value.Kind() {
	case reflect.String:
		text := value.String()
		if isSensitiveConfigKey(key) && text != "" {
			return []string{text}
		}
		if strings.Contains(strings.ToLower(key), "url") {
			parsed, err := url.Parse(text)
			if err == nil && parsed.User != nil {
				username := parsed.User.Username()
				password, hasPassword := parsed.User.Password()
				secrets := []string{}
				if username != "" {
					secrets = append(secrets, username)
				}
				if hasPassword && password != "" {
					secrets = append(secrets, password)
				}
				return secrets
			}
		}
	case reflect.Struct:
		var secrets []string
		typeOfValue := value.Type()
		for index := 0; index < value.NumField(); index++ {
			field := typeOfValue.Field(index)
			if !field.IsExported() {
				continue
			}
			fieldName := strings.Split(field.Tag.Get("yaml"), ",")[0]
			if fieldName == "" || fieldName == "-" {
				fieldName = field.Name
			}
			fieldPath := fieldName
			if key != "" {
				fieldPath = key + "." + fieldName
			}
			secrets = append(secrets, configuredLogSecrets(value.Field(index), fieldPath)...)
		}
		return secrets
	case reflect.Map:
		var secrets []string
		iterator := value.MapRange()
		for iterator.Next() {
			secrets = append(secrets, configuredLogSecrets(iterator.Value(), key+"."+iterator.Key().String())...)
		}
		return secrets
	case reflect.Slice, reflect.Array:
		var secrets []string
		for index := 0; index < value.Len(); index++ {
			secrets = append(secrets, configuredLogSecrets(value.Index(index), key)...)
		}
		return secrets
	}
	return nil
}

func isSensitiveConfigKey(key string) bool {
	lower := strings.ToLower(key)
	path := "." + lower
	for _, marker := range []string{"secret", "password", "token", "credential", "client_key", "private_key", "api_key", "dns_credentials"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if strings.Contains(path, ".contact.") && strings.Contains(path, ".webhooks.") {
		return true
	}
	return strings.Contains(path, ".auth.") && strings.HasSuffix(path, ".username")
}
