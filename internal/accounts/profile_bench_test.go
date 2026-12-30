package accounts

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func benchProfile(identities int, uid string) *profile.Profile {
	ids := make([]profile.Identity, identities)
	for i := range ids {
		ids[i] = profile.Identity{
			UID: uid, Nickname: fmt.Sprintf("nick-%d", i), Type: "enterprise", AccountType: "enterprise",
			EnterpriseID: fmt.Sprintf("ent-%d", i%3), EnterpriseName: "Example Enterprise",
			DepartmentFullName: "Engineering / Platform", IDP: "wecom", SSODomain: "sso.example.com",
			HasSSO: true, HasIDP: true, LastLogin: "1730000000000",
		}
	}
	return profile.Normalize(&profile.Profile{FetchedAt: 1730000000000, Identity: ids[0], Identities: ids, Accounts: ids})
}

func benchPool(b *testing.B, n, identities int) (*Pool, []Account) {
	b.Helper()
	pool := NewPool(filepath.Join(b.TempDir(), "accounts.json"))
	b.Cleanup(func() { _ = pool.Close() })
	for i := 0; i < n; i++ {
		uid := fmt.Sprintf("u-%d", i)
		if _, _, err := pool.Upsert(CreateAccount(Account{
			Label: fmt.Sprintf("acc-%d", i), Site: "domestic", BearerToken: fmt.Sprintf("tok-%d", i),
			AuthStatus: AuthStatus{UserID: uid}, Profile: benchProfile(identities, uid),
		})); err != nil {
			b.Fatal(err)
		}
	}
	store, err := pool.Read()
	if err != nil {
		b.Fatal(err)
	}
	return pool, store.Accounts
}

func BenchmarkProfileSelect100x20(b *testing.B) {
	pool, _ := benchPool(b, 100, 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := pool.Select(SelectOptions{Site: "domestic"}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProfileSummarizeStore100x20(b *testing.B) {
	_, accounts := benchPool(b, 100, 20)
	store := Store{Accounts: accounts}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = SummarizeStore(store, "/tmp/x")
	}
}

func BenchmarkProfileApplyProfile100x20(b *testing.B) {
	pool, accounts := benchPool(b, 100, 20)
	target := accounts[0]
	fresh := benchProfile(20, target.Profile.UID)
	b.ReportAllocs()
	b.ResetTimer()
	base := int64(1730000000000)
	for i := 0; i < b.N; i++ {
		f := *fresh
		f.FetchedAt = base + int64(i) + 1
		if _, _, err := pool.ApplyProfile(target.ID, f); err != nil {
			b.Fatal(err)
		}
	}
}
