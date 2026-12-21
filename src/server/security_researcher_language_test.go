package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/config"
)

func TestSecurityResearcherLanguageUsesCookieHeaderAndConfiguredFallback(t *testing.T) {
	server := &Server{
		config:      &config.ServerConfig{},
		i18nManager: i18n.NewManager("fr", []string{"en", "fr", "de"}),
	}
	server.config.Server.I18n.DefaultLanguage = "fr"
	tests := []struct {
		name   string
		url    string
		cookie string
		accept string
		want   string
	}{
		{name: "cookie before query and header", url: "/submit?lang=de", cookie: "fr-CA", accept: "de-DE,de;q=0.9", want: "fr"},
		{name: "best supported header before query", url: "/submit?lang=fr", accept: "de-DE,de;q=0.9", want: "de"},
		{name: "configured default", url: "/submit?lang=de", accept: "es", want: "fr"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("POST", test.url, nil)
			if test.cookie != "" {
				request.AddCookie(&http.Cookie{Name: "lang", Value: test.cookie})
			}
			request.Header.Set("Accept-Language", test.accept)
			if got := server.securityResearcherLanguage(request); got != test.want {
				t.Fatalf("securityResearcherLanguage() = %q, want %q", got, test.want)
			}
		})
	}
}
