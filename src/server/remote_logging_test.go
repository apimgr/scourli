package server

import (
	"reflect"
	"testing"
)

func TestConfiguredLogSecretsFindsNestedSecretFields(t *testing.T) {
	configuration := struct {
		Remote struct {
			Auth struct {
				Username string `yaml:"username"`
				Password string `yaml:"password"`
			} `yaml:"auth"`
		} `yaml:"remote"`
		Contact struct {
			Operator struct {
				Webhooks map[string]string `yaml:"webhooks"`
			} `yaml:"operator"`
		} `yaml:"contact"`
		LetsEncrypt struct {
			DNS struct {
				Credentials map[string]string `yaml:"credentials"`
			} `yaml:"dns"`
		} `yaml:"letsencrypt"`
		APIKey         string            `yaml:"api_key"`
		DisplayName    string            `yaml:"display_name"`
	}{}
	configuration.Remote.Auth.Username = "collector-user"
	configuration.Remote.Auth.Password = "collector-password"
	configuration.LetsEncrypt.DNS.Credentials = map[string]string{"cloud": "dns-secret"}
	configuration.Contact.Operator.Webhooks = map[string]string{"slack": "https://hooks.example.test/private"}
	configuration.APIKey = "nvd-api-secret"
	configuration.DisplayName = "Search App"

	got := configuredLogSecrets(reflect.ValueOf(configuration), "")
	want := []string{"collector-user", "collector-password", "https://hooks.example.test/private", "dns-secret", "nvd-api-secret"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("configuredLogSecrets() = %#v, want %#v", got, want)
	}
}
