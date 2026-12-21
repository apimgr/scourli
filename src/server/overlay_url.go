package server

import (
	"net/http"

	"github.com/apimgr/scourli/src/common/httputil"
)

func overlayURLContextMiddleware(next http.Handler, addresses func() (torAddress, i2pAddress string, i2pEnabled bool, httpPort, httpsPort int, baseURL string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		torAddress, i2pAddress, i2pEnabled, httpPort, httpsPort, baseURL := addresses()
		request := httputil.WithOverlayURLContext(r, torAddress, i2pAddress, i2pEnabled)
		request = httputil.WithServerBaseURLContext(request, baseURL)
		next.ServeHTTP(w, httputil.WithServerURLPorts(request, httpPort, httpsPort))
	})
}
