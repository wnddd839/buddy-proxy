package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

const (
	backfillProfileTimeout = 6 * time.Second
	backfillMaxDuration    = 2 * time.Minute
	backfillDefaultWorkers = 2
	backfillMaxWorkers     = 4
)

// handleAccountsBackfillProfiles backfills WorkBuddy profiles for existing
// accounts with bounded concurrency. It never returns account PII, only
// aggregate counters.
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
		Limit       int `json:"limit"`
		Concurrency int `json:"concurrency"`
	}
	if err := s.readOptionalAdminJSON(r, &body); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是合法 JSON"})
		return
	}
	if body.Limit < 0 {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "limit 不能为负数（0 表示全部账号）"})
		return
	}
	workers := body.Concurrency
	if workers <= 0 {
		workers = backfillDefaultWorkers
	}
	if workers > backfillMaxWorkers {
		workers = backfillMaxWorkers
	}
	store, err := s.Svc.Pool.Read()
	if err != nil {
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "failed to read account pool"})
		return
	}
	type backfillResult struct {
		OK          bool   `json:"ok"`
		Code        string `json:"code,omitempty"`
		Attempted   int    `json:"attempted"`
		Updated     int    `json:"updated"`
		Failed      int    `json:"failed"`
		Skipped     int    `json:"skipped"`
		Unprocessed int    `json:"unprocessed,omitempty"`
		Canceled    bool   `json:"canceled,omitempty"`
		TimedOut    bool   `json:"timed_out,omitempty"`
	}
	result := backfillResult{OK: true}
	candidates := make([]accounts.Account, 0)
	for _, account := range store.Accounts {
		if !account.Enabled || !accounts.HasCredentials(account) {
			result.Skipped++
			continue
		}
		if body.Limit > 0 && len(candidates) >= body.Limit {
			break
		}
		candidates = append(candidates, account)
	}
	if len(candidates) == 0 {
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	}
	workCtx, cancel := context.WithTimeout(r.Context(), backfillMaxDuration)
	defer cancel()
	var mu sync.Mutex
	jobs := make(chan accounts.Account)
	var wg sync.WaitGroup
	worker := func() {
		defer wg.Done()
		for account := range jobs {
			if workCtx.Err() != nil {
				continue
			}
			mu.Lock()
			result.Attempted++
			mu.Unlock()
			updated, failed, skipped := s.backfillOneAccount(workCtx, account)
			mu.Lock()
			if updated {
				result.Updated++
			}
			if failed {
				result.Failed++
			}
			if skipped {
				result.Skipped++
			}
			mu.Unlock()
		}
	}
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go worker()
	}
dispatch:
	for _, account := range candidates {
		select {
		case jobs <- account:
		case <-workCtx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()
	if remaining := len(candidates) - result.Attempted; remaining > 0 {
		result.Unprocessed = remaining
		result.Canceled = true
	}
	if err := r.Context().Err(); err != nil {
		result.Canceled = true
		result.OK = false
		result.Code = "backfill_canceled"
		if errors.Is(err, context.DeadlineExceeded) {
			result.TimedOut = true
			result.Code = "backfill_timeout"
		}
	} else if errors.Is(workCtx.Err(), context.DeadlineExceeded) {
		result.Canceled = true
		result.TimedOut = true
		result.OK = false
		result.Code = "backfill_timeout"
	}
	httputil.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) backfillOneAccount(parent context.Context, account accounts.Account) (updated, failed, skipped bool) {
	ctx, cancel := context.WithTimeout(parent, backfillProfileTimeout)
	fetched, fetchErr := s.Svc.FetchAccountProfile(ctx, account)
	cancel()
	if fetchErr != nil {
		if isProfileUIDMismatch(fetchErr) {
			fields := []string{"identity"}
			if _, _, derr := s.Svc.Pool.RecordIdentityDrift(account.ID, fields, "profile identity mismatch during backfill"); derr == nil && s.Svc.Log != nil {
				s.Svc.Log.Warn("codebuddy identity drift detected during profile backfill", "accountId", account.ID, "fields", strings.Join(fields, ","))
			}
		}
		return false, true, false
	}
	if fields := gateway.IdentityDriftFields(account, fetched); len(fields) > 0 {
		_, _, derr := s.Svc.Pool.RecordIdentityDrift(account.ID, fields, "identity mismatch during profile backfill")
		if derr == nil && s.Svc.Log != nil {
			s.Svc.Log.Warn("codebuddy identity drift detected during profile backfill", "accountId", account.ID, "fields", strings.Join(fields, ","))
		}
		return false, true, false
	}
	if _, _, applyErr := s.Svc.Pool.ApplyProfile(account.ID, fetched); applyErr != nil {
		if errors.Is(applyErr, accounts.ErrProfileStale) {
			return false, false, true
		}
		if errors.Is(applyErr, accounts.ErrProfileIdentityMismatch) {
			fields := gateway.IdentityDriftFields(account, fetched)
			if len(fields) == 0 {
				fields = []string{"identity"}
			}
			_, _, _ = s.Svc.Pool.RecordIdentityDrift(account.ID, fields, "profile identity mismatch during backfill")
		}
		return false, true, false
	}
	return true, false, false
}

func isProfileUIDMismatch(err error) bool {
	var pe *profile.Error
	if errors.As(err, &pe) && pe != nil && pe.Code == profile.CodeIdentityMismatch {
		return true
	}
	return errors.Is(err, accounts.ErrProfileIdentityMismatch)
}
