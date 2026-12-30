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
	acc, _, err := p.Upsert(CreateAccount(Account{
		Label: "snap", Site: "global", BearerToken: "tok",
		AuthStatus: AuthStatus{UserID: uid},
		Profile:    &profile.Profile{FetchedAt: 1, Identity: ids[0], Identities: ids, Accounts: ids},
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
	store, err := p.Read()
	if err != nil {
		t.Fatal(err)
	}
	got := store.Accounts[0].Profile
	if got == nil || got.Nickname != "one" || got.Identities[0].Nickname != "one" {
		t.Fatalf("pool profile was mutated through selection snapshot: %+v", got)
	}
}
