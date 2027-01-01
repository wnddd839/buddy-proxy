package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

const (
	// identityVerifyTimeout bounds the WorkBuddy identity check after a token refresh.
	identityVerifyTimeout = 5 * time.Second
	// loginProfileTimeout bounds the optional profile fetch right after OAuth login.
	loginProfileTimeout = 6 * time.Second
)

// ErrIdentityDrift reports that the refreshed credential no longer matches
// the account's bound WorkBuddy identity. The new token is kept; the account
// is excluded from automatic routing until the user refreshes/re-authenticates.
var ErrIdentityDrift = errors.New("account identity drift detected")

func isProfileIdentityMismatch(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, accounts.ErrProfileIdentityMismatch) {
		return true
	}
	var pe *profile.Error
	if errors.As(err, &pe) && pe != nil && pe.Code == profile.CodeIdentityMismatch {
		return true
	}
	return false
}

func sanitizeProfileError(err error) string {
	if err == nil {
		return ""
	}
	var pe *profile.Error
	if errors.As(err, &pe) && pe != nil {
		if strings.TrimSpace(pe.Message) != "" {
			return pe.Message
		}
		return pe.Code
	}
	return "profile request failed"
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// IdentityDriftFields compares the locally bound identity with the freshly
// fetched profile. Empty/unknown values on either side never count as drift;
// oneidAccountId is intentionally not compared because its raw value is never
// stored. Server-side manual refresh/backfill uses the same helper as the
// automatic post-refresh verification path.
func IdentityDriftFields(account accounts.Account, fetched profile.Profile) []string {
	return accounts.ProfileIdentityDriftFields(account, fetched)
}

// identityDriftFieldsOrFallback returns the concrete drifted field names, or a
// generic "identity" marker when no fetched profile is available to compare.
func identityDriftFieldsOrFallback(account accounts.Account, fetched profile.Profile) []string {
	if fields := IdentityDriftFields(account, fetched); len(fields) > 0 {
		return fields
	}
	return []string{"identity"}
}

// VerifyRefreshedIdentity calls the WorkBuddy profile API with the account's
// current (newly saved) token and reconciles the response with the bound
// identity. The token is already persisted before this runs; API/timeout
// failures keep the old state and only log a sanitized warning. A confirmed
// mismatch records only field names on IdentityGuard.DriftFields and never
// overwrites the cached Profile.
func (s *Service) VerifyRefreshedIdentity(ctx context.Context, account accounts.Account) (accounts.Account, accounts.Store, error) {
	if s == nil || s.Pool == nil || !accounts.HasCredentials(account) {
		return account, accounts.Store{}, nil
	}
	verifyCtx, cancel := context.WithTimeout(ctx, identityVerifyTimeout)
	defer cancel()
	fetched, err := s.FetchAccountProfile(verifyCtx, account)
	if err != nil {
		if isProfileIdentityMismatch(err) {
			fields := identityDriftFieldsOrFallback(account, profile.Profile{})
			const mismatchErr = "identity mismatch after token refresh"
			saved, store, derr := s.Pool.RecordIdentityDrift(account.ID, fields, mismatchErr)
			if saved.ID == "" {
				saved = markAccountIdentityDrift(account, fields, mismatchErr)
			}
			if derr != nil && s.Log != nil {
				s.Log.Warn("codebuddy identity drift persist failed; keeping in-memory drift", "accountId", account.ID, "error", derr.Error())
			}
			if s.Log != nil {
				s.Log.Warn("codebuddy identity drift detected after token refresh", "accountId", account.ID, "fields", joinDriftFields(fields))
			}
			return saved, store, derr
		}
		if s.Log != nil {
			s.Log.Warn("codebuddy identity check skipped after token refresh", "accountId", account.ID, "error", sanitizeProfileError(err))
		}
		return account, accounts.Store{}, nil
	}
	if fields := IdentityDriftFields(account, fetched); len(fields) > 0 {
		saved, store, derr := s.Pool.RecordIdentityDrift(account.ID, fields, "identity mismatch after token refresh")
		if saved.ID == "" {
			saved = markAccountIdentityDrift(account, fields, "identity mismatch after token refresh")
		}
		if derr != nil && s.Log != nil {
			s.Log.Warn("codebuddy identity drift persist failed; keeping in-memory drift", "accountId", account.ID, "error", derr.Error())
		}
		if s.Log != nil {
			s.Log.Warn("codebuddy identity drift detected after token refresh", "accountId", account.ID, "fields", joinDriftFields(fields))
		}
		return saved, store, derr
	}
	saved, store, aerr := s.Pool.ApplyProfile(account.ID, fetched)
	if aerr != nil {
		if errors.Is(aerr, accounts.ErrProfileStale) {
			return saved, store, nil
		}
		if errors.Is(aerr, accounts.ErrProfileIdentityMismatch) {
			fields := identityDriftFieldsOrFallback(account, fetched)
			const mismatchErr = "identity mismatch after token refresh"
			drifted, dstore, derr := s.Pool.RecordIdentityDrift(account.ID, fields, mismatchErr)
			if drifted.ID == "" {
				drifted = markAccountIdentityDrift(account, fields, mismatchErr)
			}
			if s.Log != nil {
				s.Log.Warn("codebuddy identity drift detected after token refresh", "accountId", account.ID, "fields", joinDriftFields(fields))
			}
			return drifted, dstore, derr
		}
		if s.Log != nil {
			s.Log.Warn("codebuddy identity profile update failed after token refresh", "accountId", account.ID, "error", aerr.Error())
		}
		return account, accounts.Store{}, nil
	}
	return saved, store, nil
}

// refreshOAuthProfileBestEffort fetches the WorkBuddy profile once after an
// OAuth login/import and persists it. Failures are logged as sanitized
// warnings and never block the login itself.
func (s *Service) refreshOAuthProfileBestEffort(ctx context.Context, account accounts.Account) accounts.Account {
	if s == nil || s.Pool == nil || !accounts.HasCredentials(account) {
		return account
	}
	pctx, cancel := context.WithTimeout(ctx, loginProfileTimeout)
	defer cancel()
	fetched, err := s.FetchAccountProfile(pctx, account)
	if err != nil {
		if isProfileIdentityMismatch(err) {
			fields := identityDriftFieldsOrFallback(account, profile.Profile{})
			const mismatchErr = "identity mismatch after login"
			saved, _, derr := s.Pool.RecordIdentityDrift(account.ID, fields, mismatchErr)
			if saved.ID == "" {
				saved = markAccountIdentityDrift(account, fields, mismatchErr)
			}
			if derr != nil && s.Log != nil {
				s.Log.Warn("codebuddy identity drift persist failed; keeping in-memory drift", "accountId", account.ID, "error", derr.Error())
			}
			if s.Log != nil {
				s.Log.Warn("codebuddy identity drift detected after login", "accountId", account.ID, "fields", joinDriftFields(fields))
			}
			account = saved
		}
		if s.Log != nil {
			s.Log.Warn("codebuddy profile fetch after login skipped", "accountId", account.ID, "error", sanitizeProfileError(err))
		}
		return account
	}
	saved, _, aerr := s.Pool.ApplyProfile(account.ID, fetched)
	if aerr != nil {
		if errors.Is(aerr, accounts.ErrProfileStale) {
			return saved
		}
		if errors.Is(aerr, accounts.ErrProfileIdentityMismatch) {
			fields := identityDriftFieldsOrFallback(account, fetched)
			const mismatchErr = "identity mismatch after login"
			drifted, _, derr := s.Pool.RecordIdentityDrift(account.ID, fields, mismatchErr)
			if drifted.ID == "" {
				drifted = markAccountIdentityDrift(account, fields, mismatchErr)
			}
			if derr != nil && s.Log != nil {
				s.Log.Warn("codebuddy identity drift persist failed; keeping in-memory drift", "accountId", account.ID, "error", derr.Error())
			}
			if s.Log != nil {
				s.Log.Warn("codebuddy identity drift detected after login", "accountId", account.ID, "fields", joinDriftFields(fields))
			}
			return drifted
		}
		if s.Log != nil {
			s.Log.Warn("codebuddy profile apply after login failed", "accountId", account.ID, "error", aerr.Error())
		}
		return account
	}
	return saved
}

// markAccountIdentityDrift returns a local copy marked as drifted when the
// pool could not persist (or already returned) the drift marker.
func markAccountIdentityDrift(account accounts.Account, fields []string, lastErr string) accounts.Account {
	out := accounts.CloneAccount(account)
	if len(fields) == 0 {
		fields = []string{"identity"}
	}
	out.IdentityGuard.DriftAt = time.Now().UnixMilli()
	out.IdentityGuard.DriftFields = append([]string(nil), fields...)
	if len(fields) == 0 {
		out.IdentityGuard.DriftFields = []string{"identity"}
	}
	out.IdentityGuard.LastError = lastErr
	return out
}

func joinDriftFields(fields []string) string {
	if len(fields) == 0 {
		return "unknown"
	}
	return strings.Join(fields, ",")
}

func driftError(accountID string, fields []string) error {
	return fmt.Errorf("%w: account=%s fields=%s", ErrIdentityDrift, accountID, joinDriftFields(fields))
}
