package server

import (
	"net/http"

	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
)

// handleAccountsSanitizeIdentities cleans legacy raw email/phone values from
// account identity/display fields. It is a no-op unless {"confirm":true} is
// sent; dry-run is the default and never persists.
func (s *Server) handleAccountsSanitizeIdentities(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.Svc == nil || s.Svc.Pool == nil {
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "account pool unavailable"})
		return
	}
	var body struct {
		DryRun  *bool `json:"dryRun"`
		Confirm bool  `json:"confirm"`
	}
	if err := s.readOptionalAdminJSON(r, &body); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是合法 JSON"})
		return
	}
	if body.Confirm && body.DryRun != nil && *body.DryRun {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "dryRun 与 confirm 不能同时生效"})
		return
	}
	dryRun := !body.Confirm
	result, _, err := s.Svc.Pool.SanitizeIdentities(dryRun)
	if err != nil {
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "failed to persist sanitized accounts"})
		return
	}
	result.OK = true
	result.DryRun = dryRun
	httputil.WriteJSON(w, http.StatusOK, result)
}
