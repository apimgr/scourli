package server

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
)

func (s *Server) dualPortHTTPHandler(application http.Handler, httpsPort int) http.Handler {
	return s.overlayURLContext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, overlay := httputil.OverlayURLFromRequest(r)
		if strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/") || isLoopbackPeer(r.RemoteAddr) || overlay {
			application.ServeHTTP(w, r)
			return
		}
		target, ok := s.httpsRedirectURL(r, httpsPort)
		if !ok {
			localizedHTTPError(w, r, http.StatusBadRequest, "errors.bad_request")
			return
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	}))
}

func (s *Server) httpsRedirectURL(r *http.Request, httpsPort int) (string, bool) {
	if r == nil || r.URL == nil || httpsPort < 1 || httpsPort > 65535 {
		return "", false
	}
	requestHost := httputil.GetHostFromRequest(r)
	if requestHost == "" && s != nil && s.config != nil {
		requestHost = s.config.Server.FQDN
	}
	host, ok := normalizeHTTPSRedirectHost(requestHost)
	if !ok && s != nil && s.config != nil {
		host, ok = normalizeHTTPSRedirectHost(s.config.Server.FQDN)
	}
	if !ok {
		return "", false
	}
	if httpsPort != 443 {
		host = net.JoinHostPort(host, strconv.Itoa(httpsPort))
	} else if net.ParseIP(host) != nil && strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	target := url.URL{Scheme: "https", Host: host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery, ForceQuery: r.URL.ForceQuery}
	return target.String(), true
}

func normalizeHTTPSRedirectHost(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "/?#@ \t\r\n") {
		return "", false
	}
	host := raw
	if parsed, _, err := net.SplitHostPort(raw); err == nil {
		host = parsed
	} else if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]")
	} else if strings.Count(raw, ":") == 1 {
		return "", false
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return "", false
	}
	if net.ParseIP(host) == nil && !config.IsValidHost(host, false, config.ProjectName) {
		return "", false
	}
	return host, true
}

func isLoopbackPeer(remoteAddress string) bool {
	peer := remoteAddress
	if host, _, err := net.SplitHostPort(remoteAddress); err == nil {
		peer = host
	}
	address := net.ParseIP(strings.Trim(peer, "[]"))
	return address != nil && address.IsLoopback()
}
