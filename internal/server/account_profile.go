package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func (s *Server) findAccountForProfile(id string) (accounts.Account, accounts.Store, error) {
	store, err := s.Svc.Pool.Read()
	if err != nil {
		return accounts.Account{}, accounts.Store{}, err
	}
	for _, item := range store.Accounts {
		if item.ID == id {
			return item, store, nil
		}
	}
	return accounts.Account{}, store, accounts.ErrAccountNotFound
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
		"profile":   selected.Profile,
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
			"profile":   selected.Profile,
		})
		return
	}
	fetched, err := s.Svc.FetchAccountProfile(r.Context(), selected)
	if err != nil {
		if isProfileUIDMismatch(err) {
			_, _, _ = s.Svc.Pool.RecordIdentityDrift(selected.ID, []string{"uid"}, "manual profile refresh uid mismatch")
		}
		s.writeProfileRefreshError(w, selected, err)
		return
	}
	saved, store, err := s.Svc.Pool.ApplyProfile(selected.ID, fetched)
	if err != nil {
		if errors.Is(err, accounts.ErrProfileIdentityMismatch) {
			_, _, _ = s.Svc.Pool.RecordIdentityDrift(selected.ID, []string{"uid"}, "manual profile refresh uid mismatch")
			s.writeProfileRefreshError(w, selected, &profile.Error{
				Code:       profile.CodeIdentityMismatch,
				HTTPStatus: http.StatusConflict,
				Message:    "WorkBuddy profile uid does not match the account identity",
			})
			return
		}
		s.writeProfileRefreshError(w, selected, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"accountId": saved.ID,
		"profile":   saved.Profile,
		"account":   accounts.SummarizeAccount(saved),
		"accounts":  s.summarizeStore(store, s.Svc.Pool.Path()),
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
	if errors.Is(err, accounts.ErrProfileIdentityMismatch) {
		message = "WorkBuddy profile uid does not match the account identity"
	}
	payload := map[string]any{
		"ok":        false,
		"error":     message,
		"code":      code,
		"accountId": selected.ID,
		"profile":   selected.Profile,
	}
	if upstreamStatus > 0 {
		payload["upstreamStatus"] = upstreamStatus
	}
	if selected.Profile != nil {
		payload["warning"] = "profile refresh failed; returning cached profile"
	}
	httputil.WriteJSON(w, status, payload)
}
