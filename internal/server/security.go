package server

import (
	"net/http"
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
)

// adminSecurityHeaders wraps the mux so that every /direct-admin response
// (page, API, OAuth pages, 401/403/404) carries anti-clickjacking and
// response-hardening headers.
func adminSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAdminPath(r.URL.Path) {
			httputil.SetAdminSecurityHeaders(w.Header())
		}
		next.ServeHTTP(w, r)
	})
}

func isAdminPath(path string) bool {
	return path == "/direct-admin" || strings.HasPrefix(path, "/direct-admin/")
}
