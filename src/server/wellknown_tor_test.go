package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/common/httputil"
)

func TestTorSecurityTxtUsesOnlyOverlayContacts(t *testing.T) {
	server := newTestServer(t)
	server.config.Server.Pages.Contact.Enabled = true
	server.config.Server.Tor.ContactEmail = "tor@example.test"
	server.config.Web.Security.ReportURL = "https://security.example.test/report"
	server.config.Server.Contact.Security.Email = "security@example.test"
	request := httptest.NewRequest(http.MethodGet, "http://searchexample.onion/.well-known/security.txt", nil)
	request.Host = "searchexample.onion"
	request = httputil.WithOverlayURLContext(request, request.Host, "", false)
	response := httptest.NewRecorder()

	server.handleSecurityTxtEnhanced(response, request)

	body := response.Body.String()
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", response.Code, body)
	}
	if !strings.HasPrefix(body, "Contact: http://searchexample.onion/server/contact?security_id=") {
		t.Fatalf("Tor contact form is not the first contact: %s", body)
	}
	if !strings.Contains(body, "Contact: mailto:tor@example.test\n") || !strings.Contains(body, "Policy: http://searchexample.onion/server/security/policy\n") {
		t.Fatalf("Tor contact email or policy URL is missing: %s", body)
	}
	for _, forbidden := range []string{"security.example.test", "security@example.test", "Preferred-Languages:", "Canonical:"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("Tor security.txt contains %q: %s", forbidden, body)
		}
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestTorSecurityTxtUsesEmailAloneWhenContactFormDisabled(t *testing.T) {
	server := newTestServer(t)
	server.config.Server.Pages.Contact.Enabled = false
	server.config.Server.Tor.ContactEmail = "tor@example.test"
	request := httptest.NewRequest(http.MethodGet, "http://searchexample.onion/.well-known/security.txt", nil)
	request.Host = "searchexample.onion"
	request = httputil.WithOverlayURLContext(request, request.Host, "", false)
	response := httptest.NewRecorder()

	server.handleSecurityTxtEnhanced(response, request)

	body := response.Body.String()
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", response.Code, body)
	}
	if got, want := strings.Count(body, "Contact:"), 1; got != want || !strings.Contains(body, "Contact: mailto:tor@example.test\n") {
		t.Fatalf("Tor Contact lines = %d, want one Tor email: %s", got, body)
	}
}

func TestTorSecurityTxtReturnsNotFoundWithoutContact(t *testing.T) {
	server := newTestServer(t)
	server.config.Server.Pages.Contact.Enabled = false
	server.config.Server.Tor.ContactEmail = ""
	request := httptest.NewRequest(http.MethodGet, "http://searchexample.onion/.well-known/security.txt", nil)
	request.Host = "searchexample.onion"
	request = httputil.WithOverlayURLContext(request, request.Host, "", false)
	response := httptest.NewRecorder()

	server.handleSecurityTxtEnhanced(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "Contact:") {
		t.Fatalf("contact was emitted without an overlay-safe contact: %s", response.Body.String())
	}
}
