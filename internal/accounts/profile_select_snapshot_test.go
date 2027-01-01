package accounts

import (
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestSelectSnapshotProfileMutationsDoNotAffectPool(t *testing.T) {
	p := NewPool(t.TempDir() + "/accounts.json")
	t.Cleanup(func() { _ = p.Close() })
	uid := "11111111-2222-3333-4444-555555555555"
	ids := []profile.Identity{
		{UID: uid, Nickname: "one", Type: "personal", AccountType: "personal"},
		{UID: uid, Nickname: "two", Type: "enterprise", AccountType: "enterprise", EnterpriseID: "ent-1"},
	}
	loggedIn := true
	quota := 5.0
	acc, _, err := p.Upsert(CreateAccount(Account{
		Label: "snap", Site: "global", BearerToken: "tok",
		AuthStatus:     AuthStatus{UserID: uid, LoggedIn: &loggedIn},
		QuotaRemaining: &quota,
		ModelCooldowns: map[string]int64{"m": 1},
		IdentityGuard:  IdentityGuard{VerifiedAt: 1, DriftAt: 1, DriftFields: []string{"uid"}},
		Profile:        &profile.Profile{FetchedAt: 1, Identity: ids[0], Identities: ids, Accounts: ids},
	}))
	if err != nil {
		t.Fatal(err)
	}
	sel, err := p.Select(SelectOptions{Site: "global", AccountID: acc.ID})
	if err != nil {
		t.Fatal(err)
	}
	if sel.Account.Profile == nil {
		t.Fatal("profile missing")
	}
	sel.Account.Profile.Nickname = "mutated"
	sel.Account.Profile.Identities[0].Nickname = "mutated"
	sel.Account.Profile.Accounts[0].Nickname = "mutated"
	if sel.Account.AuthStatus.LoggedIn != nil {
		*sel.Account.AuthStatus.LoggedIn = false
	}
	if sel.Account.QuotaRemaining != nil {
		*sel.Account.QuotaRemaining = 0
	}
	sel.Account.ModelCooldowns["m"] = 0
	sel.Account.IdentityGuard.DriftFields[0] = "mutated"
	store, err := p.Read()
	if err != nil {
		t.Fatal(err)
	}
	gotAcc := store.Accounts[0]
	got := gotAcc.Profile
	if got == nil || got.Nickname != "one" || got.Identities[0].Nickname != "one" || got.Accounts[0].Nickname != "one" {
		t.Fatalf("pool profile was mutated through selection snapshot: %+v", got)
	}
	if gotAcc.AuthStatus.LoggedIn == nil || !*gotAcc.AuthStatus.LoggedIn || gotAcc.QuotaRemaining == nil || *gotAcc.QuotaRemaining != 5 || gotAcc.ModelCooldowns["m"] != 1 || gotAcc.IdentityGuard.DriftFields[0] != "uid" {
		t.Fatalf("pool account snapshot fields mutated: %+v", gotAcc)
	}
}
