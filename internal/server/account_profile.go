package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

// profileForResponse overlays the response-only preferredName fields on a
// cloned profile. Priority: local displayName → local enterpriseUserName →
// profile displayName → profile enterpriseUserName → nickname. PII-shaped
// values are never used as display names.
func profileForResponse(account accounts.Account) *profile.Profile {
	if account.Profile == nil {
		return nil
	}
	p := profile.Clone(account.Profile)
	if p == nil {
		return nil
	}
	candidates := []struct{ value, source string }{
		{account.DisplayName, "displayName"},
		{account.EnterpriseUserName, "enterpriseUserName"},
		{p.DisplayName, "displayName"},
		{p.EnterpriseUserName, "enterpriseUserName"},
		{p.Nickname, "nickname"},
	}
	for _, c := range candidates {
		v := strings.TrimSpace(c.value)
		if v == "" || accounts.IsPIIIdentifier(v) {
			continue
		}
		p.PreferredName = v
		p.PreferredNameSource = c.source
		break
	}
	return p
}

func (s *Server) findAccountForProfile(id string) (accounts.Account, accounts.Store, error) {
	var selected accounts.Account
	found := false
	err := s.Svc.Pool.View(func(store accounts.Store) {
		for _, item := range store.Accounts {
			if item.ID == id {
				selected = accounts.CloneAccount(item)
				found = true
				return
			}
		}
	})
	if err != nil {
		return accounts.Account{}, accounts.Store{}, err
	}
	if !found {
		return accounts.Account{}, accounts.Store{}, accounts.ErrAccountNotFound
	}
	return selected, accounts.Store{}, nil
}

func (s *Server) beginProfileRefresh(id string) bool {
	if s == nil || strings.TrimSpace(id) == "" {
		return false
	}
	s.profileRefreshMu.Lock()
	defer s.profileRefreshMu.Unlock()
	if s.profileRefreshInFlight == nil {
		s.profileRefreshInFlight = make(map[string]struct{})
	}
	if _, exists := s.profileRefreshInFlight[id]; exists {
		return false
	}
	s.profileRefreshInFlight[id] = struct{}{}
	return true
}

func (s *Server) endProfileRefresh(id string) {
	if s == nil {
		return
	}
	s.profileRefreshMu.Lock()
	delete(s.profileRefreshInFlight, id)
	s.profileRefreshMu.Unlock()
}

// handleAccountProfileGet returns the cached sanitized profile and never
// calls the upstream WorkBuddy API.
func (s *Server) handleAccountProfileGet(w http.ResponseWriter, r *http.Request, id string) {
	selected, _, err := s.findAccountForProfile(id)
	if err != nil {
		if errors.Is(err, accounts.ErrAccountNotFound) {
			httputil.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
			return
		}
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "failed to read account pool"})
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"accountId": selected.ID,
		"profile":   profileForResponse(selected),
	})
}

// handleAccountProfileRefresh fetches the WorkBuddy profile API, validates the
// identity and persists the sanitized profile. Upstream errors are returned as
// explicit JSON errors (with the cached profile when available).
func (s *Server) handleAccountProfileRefresh(w http.ResponseWriter, r *http.Request, id string) {
	selected, _, err := s.findAccountForProfile(id)
	if err != nil {
		if errors.Is(err, accounts.ErrAccountNotFound) {
			httputil.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
			return
		}
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "failed to read account pool"})
		return
	}
	if !accounts.HasCredentials(selected) {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"ok":        false,
			"error":     "account has no credentials",
			"code":      profile.CodeNoCredentials,
			"accountId": selected.ID,
			"profile":   profileForResponse(selected),
		})
		return
	}
	if !s.beginProfileRefresh(selected.ID) {
		httputil.WriteJSON(w, http.StatusConflict, map[string]any{
			"ok":        false,
			"error":     "profile refresh already in progress",
			"code":      "refresh_in_progress",
			"accountId": selected.ID,
			"profile":   profileForResponse(selected),
		})
		return
	}
	defer s.endProfileRefresh(selected.ID)
	fetched, err := s.Svc.FetchAccountProfile(r.Context(), selected)
	if err != nil {
		if isProfileUIDMismatch(err) {
			fields := []string{"identity"}
			updated, _, _ := s.Svc.Pool.RecordIdentityDrift(selected.ID, fields, "manual profile refresh identity mismatch")
			if updated.ID == "" {
				updated = selected
			}
			s.writeProfileIdentityDrift(w, selected, updated, fields)
			return
		}
		s.writeProfileRefreshError(w, selected, err)
		return
	}
	if fields := gateway.IdentityDriftFields(selected, fetched); len(fields) > 0 {
		updated, _, _ := s.Svc.Pool.RecordIdentityDrift(selected.ID, fields, "manual profile refresh identity mismatch")
		if updated.ID == "" {
			updated = selected
		}
		s.writeProfileIdentityDrift(w, selected, updated, fields)
		return
	}
	saved, store, err := s.Svc.Pool.ApplyProfile(selected.ID, fetched)
	if err != nil {
		if errors.Is(err, accounts.ErrProfileStale) {
			if saved.ID == "" {
				saved = selected
			}
			httputil.WriteJSON(w, http.StatusOK, map[string]any{
				"ok":        true,
				"stale":     true,
				"updated":   false,
				"warning":   "cached profile is newer; refresh skipped",
				"accountId": saved.ID,
				"profile":   profileForResponse(saved),
				"account":   accounts.SummarizeAccount(saved),
				"accounts":  s.summarizeStore(store, s.Svc.Pool.Path()),
			})
			return
		}
		if errors.Is(err, accounts.ErrProfileIdentityMismatch) {
			fields := gateway.IdentityDriftFields(selected, fetched)
			if len(fields) == 0 {
				fields = []string{"identity"}
			}
			updated, _, _ := s.Svc.Pool.RecordIdentityDrift(selected.ID, fields, "manual profile refresh identity mismatch")
			if updated.ID == "" {
				updated = selected
			}
			s.writeProfileIdentityDrift(w, selected, updated, fields)
			return
		}
		s.writeProfileRefreshError(w, selected, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"accountId": saved.ID,
		"profile":   profileForResponse(saved),
		"account":   accounts.SummarizeAccount(saved),
		"accounts":  s.summarizeStore(store, s.Svc.Pool.Path()),
	})
}

// writeProfileIdentityDrift returns a 409 with only safe field names and the
// updated account summary (including the persisted drift marker). The cached
// profile is returned unchanged and never overwritten by a drifted payload.
func (s *Server) writeProfileIdentityDrift(w http.ResponseWriter, selected, updated accounts.Account, fields []string) {
	if len(fields) == 0 {
		fields = []string{"identity"}
	}
	if updated.ID == "" {
		updated = selected
	}
	httputil.WriteJSON(w, http.StatusConflict, map[string]any{
		"ok":        false,
		"error":     "WorkBuddy profile identity does not match the account identity",
		"code":      profile.CodeIdentityMismatch,
		"accountId": selected.ID,
		"fields":    append([]string(nil), fields...),
		"profile":   profileForResponse(selected),
		"account":   accounts.SummarizeAccount(updated),
	})
}

func (s *Server) writeProfileRefreshError(w http.ResponseWriter, selected accounts.Account, err error) {
	status := http.StatusInternalServerError
	code := "profile_fetch_failed"
	upstreamStatus := 0
	var pe *profile.Error
	if errors.As(err, &pe) {
		switch pe.Code {
		case profile.CodeIdentityMismatch:
			status = http.StatusConflict
			code = profile.CodeIdentityMismatch
		case profile.CodeNoCredentials:
			status = http.StatusBadRequest
			code = profile.CodeNoCredentials
		case profile.CodeUpstreamHTTP:
			status = http.StatusBadGateway
			code = profile.CodeUpstreamHTTP
			upstreamStatus = pe.HTTPStatus
		case profile.CodeUpstreamError:
			status = http.StatusBadGateway
			code = profile.CodeUpstreamError
			upstreamStatus = pe.HTTPStatus
		default:
			status = http.StatusBadGateway
			code = pe.Code
		}
	}
	if errors.Is(err, accounts.ErrProfileIdentityMismatch) {
		status = http.StatusConflict
		code = profile.CodeIdentityMismatch
	}
	if strings.TrimSpace(code) == "" {
		code = "profile_fetch_failed"
	}
	// Unknown errors may contain internal details (paths, upstream bodies);
	// only expose the sanitized profile.Error message or a fixed fallback.
	message := "WorkBuddy profile refresh failed"
	if pe != nil && strings.TrimSpace(pe.Message) != "" {
		message = pe.Message
	}
	if errors.Is(err, accounts.ErrProfileIdentityMismatch) || (pe != nil && pe.Code == profile.CodeIdentityMismatch) {
		message = "WorkBuddy profile identity does not match the account identity"
	}
	payload := map[string]any{
		"ok":        false,
		"error":     message,
		"code":      code,
		"accountId": selected.ID,
		"profile":   profileForResponse(selected),
	}
	if upstreamStatus > 0 {
		payload["upstreamStatus"] = upstreamStatus
	}
	if selected.Profile != nil {
		payload["warning"] = "profile refresh failed; returning cached profile"
	}
	httputil.WriteJSON(w, status, payload)
}
