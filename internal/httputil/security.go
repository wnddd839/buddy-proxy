package httputil

import "net/http"

// SetAdminSecurityHeaders applies hardening headers to admin console and admin
// API responses (including 401/403 error responses).
//
// The admin console is a self-contained HTML document with inline module
// scripts and styles, so the CSP intentionally only pins frame-ancestors,
// base-uri, form-action and object-src instead of restricting script/style.
func SetAdminSecurityHeaders(h http.Header) {
	if h == nil {
		return
	}
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'self'; form-action 'self'; object-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
}
