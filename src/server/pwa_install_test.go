package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

func TestPWAInstallActionIsHelpOnlyAndStatic(t *testing.T) {
	server := newTestServer(t)
	for _, page := range []struct {
		path          string
		wantInstallUI bool
	}{
		{path: "/", wantInstallUI: false},
		{path: "/server/help", wantInstallUI: true},
	} {
		request := newHTMLPageRequest(http.MethodGet, page.path, nil)
		response := httptest.NewRecorder()
		server.setupRoutes().ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want %d", page.path, response.Code, http.StatusOK)
		}

		body := response.Body.String()
		if !page.wantInstallUI {
			for _, forbidden := range []string{`id="install"`, `data-install-action`, `data-pwa-install`, "Install app"} {
				if strings.Contains(body, forbidden) {
					t.Errorf("GET %s contains install UI %q", page.path, forbidden)
				}
			}
			continue
		}

		document, err := xhtml.Parse(strings.NewReader(body))
		if err != nil {
			t.Fatalf("parse %s: %v", page.path, err)
		}
		section := findHTMLNode(document, "section", "id", "install")
		if section == nil {
			t.Fatal("Help page is missing its install section")
		}
		main := findHTMLTag(document, "main")
		if main == nil || !htmlNodeContains(main, section) {
			t.Fatal("install section is not inside the Help page main element")
		}
		if hasHTMLAttribute(section, "hidden", "") {
			t.Fatal("install section must show static instructions without JavaScript")
		}
		if !strings.Contains(" "+htmlNodeAttributeValue(section, "class")+" ", " install-card ") {
			t.Fatal("install section is missing the install-card class")
		}

		buttonCount := 0
		var inspect func(*xhtml.Node)
		inspect = func(node *xhtml.Node) {
			if node.Type == xhtml.ElementNode && node.Data == "button" && hasHTMLAttribute(node, "data-install-action", "") {
				buttonCount++
				if !hasHTMLAttribute(node, "hidden", "") {
					t.Error("install action must be hidden until beforeinstallprompt")
				}
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				inspect(child)
			}
		}
		inspect(section)
		if buttonCount != 1 {
			t.Fatalf("Help page has %d install actions, want exactly one", buttonCount)
		}
		if findHTMLNode(section, "ol", "class", "install-steps") == nil {
			t.Fatal("Help install section is missing its server-rendered browser steps")
		}
		if findHTMLTag(section, "dialog") != nil {
			t.Fatal("Help install section must not use a dialog")
		}
	}
}

func htmlNodeContains(parent, target *xhtml.Node) bool {
	for child := parent.FirstChild; child != nil; child = child.NextSibling {
		if child == target || htmlNodeContains(child, target) {
			return true
		}
	}
	return false
}
