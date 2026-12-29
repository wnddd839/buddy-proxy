package accounts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestAccountEffectiveUserIDPrefersProfileUID(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	acc := Account{AuthStatus: AuthStatus{UserID: "legacy@example.com"}}
	if got := AccountEffectiveUserID(acc); got != "legacy@example.com" {
		t.Fatalf("legacy fallback = %q", got)
	}
	acc.Profile = &profile.Profile{Identity: profile.Identity{UID: uid}}
	if got := AccountEffectiveUserID(acc); got != uid {
		t.Fatalf("profile uid = %q want %q", got, uid)
	}
}

func TestSelectSkipsIdentityDriftAndAllowsExplicit(t *testing.T) {
	pool := newObserverPool(t)
	drifted := CreateAccount(Account{
		Label: "drift", BearerToken: "tok-drift", Site: "global",
		IdentityGuard: IdentityGuard{DriftAt: 100, DriftFields: []string{"uid"}, VerifiedAt: 50},
	})
	healthy := CreateAccount(Account{Label: "ok", BearerToken: "tok-ok", Site: "global"})
	for _, acc := range []Account{drifted, healthy} {
		if _, _, err := pool.Upsert(acc); err != nil {
			t.Fatal(err)
		}
	}
	if UsableForModel(drifted, time.Now().UnixMilli(), "", 0) {
		t.Fatal("drifted account must not be usable for automatic selection")
	}
	obs := &fakeObserver{}
	pool.SetObserver(obs)
	sel, err := pool.Select(SelectOptions{Site: "global", Model: "m", RequestID: "r-drift"})
	if err != nil {
		t.Fatal(err)
	}
	if sel.Account.ID != healthy.ID {
		t.Fatalf("selected %s want healthy %s", sel.Account.ID, healthy.ID)
	}
	if len(obs.selection) != 1 || obs.selection[0].Skipped[SkipIdentityDrift] != 1 {
		t.Fatalf("expected identity_drift skip reason: %+v", obs.selection)
	}

	// PreferQuota fast path must skip drifted accounts too.
	high := 100.0
	for _, id := range []string{drifted.ID, healthy.ID} {
		if _, _, err := pool.UpdateAccount(id, func(a Account) Account {
			a.QuotaRemaining = &high
			a.QuotaCheckedAt = time.Now().UnixMilli()
			a.QuotaResetAt = time.Now().Add(time.Hour).UnixMilli()
			return a
		}); err != nil {
			t.Fatal(err)
		}
	}
	sel2, err := pool.Select(SelectOptions{Site: "global", Model: "m", PreferQuota: true})
	if err != nil || sel2.Account.ID != healthy.ID {
		t.Fatalf("prefer quota picked %+v err=%v", sel2.Account, err)
	}

	// Explicit AccountID (FixedAccount path) is still allowed by Select.
	exp, err := pool.Select(SelectOptions{AccountID: drifted.ID, Site: "global", Model: "m"})
	if err != nil || exp.Account.ID != drifted.ID {
		t.Fatalf("explicit select = %+v err=%v", exp, err)
	}

	// Only drifted left -> ErrNoAccounts with identity_drift count.
	if _, err := pool.Select(SelectOptions{Site: "global", Model: "m", ExcludeIDs: []string{healthy.ID}}); !errors.Is(err, ErrNoAccounts) || !strings.Contains(err.Error(), SkipIdentityDrift+"=1") {
		t.Fatalf("expected identity_drift in error, got %v", err)
	}
}

func TestSummarizeAccountMasksPIIAndExposesIdentityGuard(t *testing.T) {
	acc := CreateAccount(Account{
		Label: "user@example.com", Site: "global", BearerToken: "tok",
		AuthStatus: AuthStatus{
			UserID: "13800130000", UserName: "user@example.com", UserNickname: "user@example.com",
		},
	})
	acc.IdentityGuard = IdentityGuard{VerifiedAt: 111, DriftAt: 222, DriftFields: []string{"uid", "type"}}
	sum := SummarizeAccount(acc)
	if sum.UserID != "138****0000" || sum.UserName != "u***@example.com" || sum.UserNickname != "u***@example.com" || sum.Label != "u***@example.com" {
		t.Fatalf("summary PII not masked: %+v", sum)
	}
	if !sum.IdentityDrift || sum.IdentityVerifiedAt != 111 || len(sum.IdentityDriftFields) != 2 {
		t.Fatalf("summary guard fields = %+v", sum)
	}
	raw, _ := json.Marshal(sum)
	for _, forbidden := range []string{"13800130000", "user@example.com", "avatarUrl"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("summary JSON leaked %q: %s", forbidden, raw)
		}
	}
	// Raw account storage must stay untouched.
	if acc.AuthStatus.UserID != "13800130000" || acc.AuthStatus.UserName != "user@example.com" {
		t.Fatalf("raw account mutated: %+v", acc.AuthStatus)
	}
	// Non-PII identifiers pass through unchanged.
	plain := SummarizeAccount(CreateAccount(Account{Site: "global", BearerToken: "t", AuthStatus: AuthStatus{UserID: "u-1", UserName: "正常昵称"}}))
	if plain.UserID != "u-1" || plain.UserName != "正常昵称" || plain.IdentityDrift {
		t.Fatalf("plain summary = %+v", plain)
	}
}

func TestLegacyAvatarURLRemovedOnNextPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	legacy := `{"version":1,"provider":"codebuddy","nextIndex":0,"accounts":[{"id":"a1","provider":"codebuddy","label":"legacy","enabled":true,"source":"pool","site":"global","baseUrl":"https://www.codebuddy.ai","internetEnvironment":"public","transport":"protocol_direct","authType":"bearer","bearerToken":"tok-legacy","authStatus":{"userId":"u-legacy"},"profile":{"fetchedAt":1,"uid":"u-legacy","nickname":"旧昵称","avatarUrl":"https://cdn.example/a.png?token=AVATAR-SECRET","hasAvatar":true},"createdAt":1,"updatedAt":1}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := NewPool(path)
	defer pool.Close()
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Accounts) != 1 || store.Accounts[0].Profile == nil || !store.Accounts[0].Profile.HasAvatar {
		t.Fatalf("legacy avatar load = %+v", store.Accounts)
	}
	// Any persist must drop avatarUrl while keeping hasAvatar.
	if _, _, err := pool.ApplyProfile("a1", profile.Profile{FetchedAt: 2, Identity: profile.Identity{UID: "u-legacy", Nickname: "新昵称", HasAvatar: true}}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "avatarUrl") || strings.Contains(string(raw), "AVATAR-SECRET") {
		t.Fatalf("avatarUrl persisted after refresh: %s", raw)
	}
	if !strings.Contains(string(raw), `"hasAvatar":true`) {
		t.Fatalf("hasAvatar missing after persist: %s", raw)
	}
}

func TestRecordIdentityDriftKeepsProfileAndToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	uid := "11111111-2222-3333-4444-555555555555"
	acc := CreateAccount(Account{
		Label: "a", Site: "global", BearerToken: "tok-new", RefreshToken: "rt-new",
		AuthStatus: AuthStatus{UserID: "legacy@example.com"},
		Profile:    &profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "old", EnterpriseID: "ent-1"}},
	})
	saved, _, err := pool.Upsert(acc)
	if err != nil {
		t.Fatal(err)
	}
	updated, _, err := pool.RecordIdentityDrift(saved.ID, []string{"type", "uid", "bogus"}, "drift")
	if err != nil {
		t.Fatal(err)
	}
	if updated.IdentityGuard.DriftAt == 0 || len(updated.IdentityGuard.DriftFields) != 2 || updated.IdentityGuard.DriftFields[0] != "uid" || updated.IdentityGuard.DriftFields[1] != "type" {
		t.Fatalf("guard = %+v", updated.IdentityGuard)
	}
	if updated.Profile == nil || updated.Profile.UID != uid || updated.Profile.Nickname != "old" || updated.BearerToken != "tok-new" || updated.RefreshToken != "rt-new" {
		t.Fatalf("drift mutated profile/token: %+v", updated)
	}
	// Successful ApplyProfile clears drift and marks VerifiedAt.
	cleared, _, err := pool.ApplyProfile(saved.ID, profile.Profile{FetchedAt: 20, Identity: profile.Identity{UID: uid, Nickname: "new", EnterpriseID: "ent-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.IdentityGuard.DriftAt != 0 || len(cleared.IdentityGuard.DriftFields) != 0 || cleared.IdentityGuard.VerifiedAt == 0 {
		t.Fatalf("apply did not clear drift: %+v", cleared.IdentityGuard)
	}
}

func TestApplyProfileRollsBackOnPersistFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	uid := "11111111-2222-3333-4444-555555555555"
	acc, _, err := pool.Upsert(CreateAccount(Account{
		Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid},
		Profile: &profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "old"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	origWrite := poolWriteFile
	poolWriteFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	t.Cleanup(func() { poolWriteFile = origWrite })
	if _, _, err := pool.ApplyProfile(acc.ID, profile.Profile{FetchedAt: 20, Identity: profile.Identity{UID: uid, Nickname: "new"}}); err == nil {
		t.Fatal("expected persist failure")
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if store.Accounts[0].Profile == nil || store.Accounts[0].Profile.Nickname != "old" || store.Accounts[0].Profile.FetchedAt != 10 {
		t.Fatalf("memory not rolled back: %+v", store.Accounts[0].Profile)
	}
}
