package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

const backfillProfileTimeout = 6 * time.Second

// handleAccountsBackfillProfiles sequentially backfills WorkBuddy profiles for
// existing accounts. It never returns account PII, only aggregate counters.
func (s *Server) handleAccountsBackfillProfiles(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.Svc == nil || s.Svc.Pool == nil {
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "account pool unavailable"})
		return
	}
	if !s.backfillMu.TryLock() {
		httputil.WriteJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "profile backfill already running", "code": "backfill_in_progress"})
		return
	}
	defer s.backfillMu.Unlock()
	var body struct {
		Limit int `json:"limit"`
	}
	if err := s.readOptionalAdminJSON(r, &body); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是合法 JSON"})
		return
	}
	if body.Limit < 0 {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "limit 不能为负数（0 表示全部账号）"})
		return
	}
	store, err := s.Svc.Pool.Read()
	if err != nil {
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "failed to read account pool"})
		return
	}
	type backfillResult struct {
		OK        bool `json:"ok"`
		Attempted int  `json:"attempted"`
		Updated   int  `json:"updated"`
		Failed    int  `json:"failed"`
		Skipped   int  `json:"skipped"`
	}
	result := backfillResult{OK: true}
	for _, account := range store.Accounts {
		if r.Context().Err() != nil {
			break
		}
		if !account.Enabled || !accounts.HasCredentials(account) {
			result.Skipped++
			continue
		}
		if body.Limit > 0 && result.Attempted >= body.Limit {
			break
		}
		result.Attempted++
		ctx, cancel := context.WithTimeout(r.Context(), backfillProfileTimeout)
		fetched, fetchErr := s.Svc.FetchAccountProfile(ctx, account)
		cancel()
		if fetchErr != nil {
			if isProfileUIDMismatch(fetchErr) {
				fields := []string{"identity"}
				if _, _, derr := s.Svc.Pool.RecordIdentityDrift(account.ID, fields, "profile identity mismatch during backfill"); derr == nil && s.Svc.Log != nil {
					s.Svc.Log.Warn("codebuddy identity drift detected during profile backfill", "accountId", account.ID, "fields", strings.Join(fields, ","))
				}
			}
			result.Failed++
			continue
		}
		if fields := gateway.IdentityDriftFields(account, fetched); len(fields) > 0 {
			_, _, derr := s.Svc.Pool.RecordIdentityDrift(account.ID, fields, "identity mismatch during profile backfill")
			if derr == nil && s.Svc.Log != nil {
				s.Svc.Log.Warn("codebuddy identity drift detected during profile backfill", "accountId", account.ID, "fields", strings.Join(fields, ","))
			}
			result.Failed++
			continue
		}
		if _, _, applyErr := s.Svc.Pool.ApplyProfile(account.ID, fetched); applyErr != nil {
			if errors.Is(applyErr, accounts.ErrProfileStale) {
				result.Skipped++
				continue
			}
			if errors.Is(applyErr, accounts.ErrProfileIdentityMismatch) {
				fields := gateway.IdentityDriftFields(account, fetched)
				if len(fields) == 0 {
					fields = []string{"identity"}
				}
				_, _, _ = s.Svc.Pool.RecordIdentityDrift(account.ID, fields, "profile identity mismatch during backfill")
			}
			result.Failed++
			continue
		}
		result.Updated++
	}
	httputil.WriteJSON(w, http.StatusOK, result)
}

func isProfileUIDMismatch(err error) bool {
	var pe *profile.Error
	if errors.As(err, &pe) && pe != nil && pe.Code == profile.CodeIdentityMismatch {
		return true
	}
	return errors.Is(err, accounts.ErrProfileIdentityMismatch)
}
