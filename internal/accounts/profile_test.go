package accounts

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestAccountsJSONWithoutProfileRemainsCompatible(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	legacy := `{"version":1,"provider":"codebuddy","nextIndex":0,"accounts":[{"id":"a1","provider":"codebuddy","label":"legacy","enabled":true,"source":"pool","site":"domestic","baseUrl":"https://www.workbuddy.cn","internetEnvironment":"domestic","transport":"protocol_direct","authType":"bearer","bearerToken":"tok-legacy","authStatus":{"userId":"u-legacy"},"createdAt":1,"updatedAt":1}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := NewPool(path)
	defer pool.Close()
	store, err := pool.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(store.Accounts) != 1 || store.Accounts[0].Profile != nil {
		t.Fatalf("legacy load = %+v", store.Accounts)
	}
	sum := SummarizeAccount(store.Accounts[0])
	if sum.ProfileFetchedAt != 0 || sum.AccountType != "" || sum.EnterpriseName != "" || sum.HasAvatar {
		t.Fatalf("legacy summary leaked profile fields: %+v", sum)
	}
}

func TestApplyProfilePersistsUpdatesAndExposesSummary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	acc, _, err := pool.Upsert(CreateAccount(Account{
		Label: "my custom label", Site: "global", BearerToken: "tok-profile-secret",
		AuthStatus: AuthStatus{UserID: "u-1"},
	}))
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	fresh := profile.Profile{
		FetchedAt: 111,
		Identity: profile.Identity{
			UID: "u-1", Nickname: "昵称", HasAvatar: true,
			Type: "enterprise", AccountType: "enterprise",
			EnterpriseID: "ent-1", EnterpriseName: "企业一", DepartmentFullName: "研发部",
			PhoneMasked: "138****0000", EmailMasked: "a***@b.com",
			HasOneID: true, HasWechat: true, IsEnterprise: true,
		},
	}
	fresh.Identities = []profile.Identity{fresh.Identity}
	fresh.Accounts = []profile.Identity{fresh.Identity}
	saved, _, err := pool.ApplyProfile(acc.ID, fresh)
	if err != nil {
		t.Fatalf("ApplyProfile: %v", err)
	}
	if saved.Profile == nil || saved.Profile.FetchedAt != 111 || saved.Profile.UID != "u-1" || saved.Profile.PhoneMasked != "138****0000" || saved.Profile.EmailMasked != "a***@b.com" || !saved.Profile.HasAvatar {
		t.Fatalf("saved profile = %+v", saved.Profile)
	}
	if saved.AuthStatus.UserID != "u-1" || saved.AuthStatus.UserNickname != "昵称" {
		t.Errorf("authStatus = %+v", saved.AuthStatus)
	}
	if saved.EnterpriseID != "ent-1" || saved.TenantID != "ent-1" || saved.DepartmentFullName != "研发部" {
		t.Errorf("filled identity fields = ent:%q tenant:%q dept:%q", saved.EnterpriseID, saved.TenantID, saved.DepartmentFullName)
	}
	if saved.Label != "my custom label" {
		t.Errorf("custom label overwritten: %q", saved.Label)
	}
	sum := SummarizeAccount(saved)
	if sum.ProfileFetchedAt != 111 || sum.AccountType != "enterprise" || sum.EnterpriseName != "企业一" || !sum.HasAvatar || sum.Nickname != "昵称" || !sum.IsEnterprise {
		t.Fatalf("summary = %+v", sum)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"profile"`) || !strings.Contains(string(raw), `"phoneMasked":"138****0000"`) {
		t.Fatalf("persisted file missing profile: %s", raw)
	}
	for _, forbidden := range []string{"13800130000", "a@b.com", "\"uin\"", "uinMasked", "phoneNumber", "wechatOpenId", "oneidAccountId", "uniqueUserId", "AVATAR-SIGNED"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("accounts.json leaked %q: %s", forbidden, raw)
		}
	}

	// Reload from disk to verify persistence.
	pool2 := NewPool(path)
	defer pool2.Close()
	store, err := pool2.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Accounts) != 1 || store.Accounts[0].Profile == nil || store.Accounts[0].Profile.Nickname != "昵称" || store.Accounts[0].Profile.FetchedAt != 111 {
		t.Fatalf("reloaded account = %+v", store.Accounts)
	}
	if len(store.Accounts[0].Profile.Identities) != 1 || len(store.Accounts[0].Profile.Accounts) != 1 {
		t.Fatalf("reloaded identities = %+v", store.Accounts[0].Profile)
	}

	// Empty/unknown fresh fields must not erase cached values; fetchedAt advances.
	empty := profile.Profile{FetchedAt: 222, Identity: profile.Identity{UID: "u-1"}}
	saved2, _, err := pool.ApplyProfile(acc.ID, empty)
	if err != nil {
		t.Fatalf("ApplyProfile empty: %v", err)
	}
	if saved2.Profile.FetchedAt != 222 || saved2.Profile.Nickname != "昵称" || saved2.Profile.EnterpriseID != "ent-1" || saved2.Profile.PhoneMasked != "138****0000" || saved2.Profile.EmailMasked != "a***@b.com" {
		t.Fatalf("empty refresh overwrote old profile: %+v", saved2.Profile)
	}

	// Re-importing a credential snapshot must preserve the cached profile.
	reimported, _, err := pool.Upsert(CreateAccount(Account{
		Site: "global", BearerToken: "tok-profile-secret", AuthStatus: AuthStatus{UserID: "u-1"},
	}))
	if err != nil {
		t.Fatalf("reimport: %v", err)
	}
	if reimported.Profile == nil || reimported.Profile.Nickname != "昵称" {
		t.Fatalf("reimport dropped profile: %+v", reimported.Profile)
	}
}

func TestApplyProfileRejectsUIDMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: "u-1"}}))
	if err != nil {
		t.Fatal(err)
	}
	first := profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: "u-1", Nickname: "old"}}
	if _, _, err := pool.ApplyProfile(acc.ID, first); err != nil {
		t.Fatal(err)
	}
	_, _, err = pool.ApplyProfile(acc.ID, profile.Profile{FetchedAt: 2, Identity: profile.Identity{UID: "u-2", Nickname: "evil"}})
	if !errors.Is(err, ErrProfileIdentityMismatch) {
		t.Fatalf("mismatch err = %v", err)
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if store.Accounts[0].AuthStatus.UserID != "u-1" || store.Accounts[0].Profile == nil || store.Accounts[0].Profile.UID != "u-1" || store.Accounts[0].Profile.Nickname != "old" || store.Accounts[0].Profile.FetchedAt != 1 {
		t.Fatalf("mismatch overwrote account: %+v", store.Accounts[0])
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "evil") {
		t.Fatalf("mismatch wrote to disk: %s", raw)
	}
}

func TestApplyProfileConcurrentAndCloneDeepCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: "u-c"}}))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := profile.Profile{FetchedAt: int64(100 + i), Identity: profile.Identity{UID: "u-c", Nickname: "n", HasOneID: true}}
			p.Identities = []profile.Identity{p.Identity}
			p.Accounts = []profile.Identity{p.Identity}
			_, _, err := pool.ApplyProfile(acc.ID, p)
			if err != nil && !errors.Is(err, ErrProfileStale) {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ApplyProfile: %v", err)
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Accounts) != 1 || store.Accounts[0].Profile == nil || store.Accounts[0].Profile.FetchedAt != 115 {
		t.Fatalf("concurrent result = %+v", store.Accounts)
	}
	// CloneAccount must detach Profile slices.
	clone := CloneAccount(store.Accounts[0])
	clone.Profile.Identities[0].Nickname = "mutated"
	again, _ := pool.Read()
	if again.Accounts[0].Profile != nil && len(again.Accounts[0].Profile.Identities) > 0 && again.Accounts[0].Profile.Identities[0].Nickname == "mutated" {
		t.Fatalf("CloneAccount shared profile slices")
	}
}
func TestApplyProfileAcceptsLegacyAuthUserIDOnFirstFetch(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	for _, legacy := range []string{"user@example.com", "13800130000", "legacy-name"} {
		t.Run(legacy, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "accounts.json")
			pool := NewPool(path)
			defer pool.Close()
			acc, _, err := pool.Upsert(CreateAccount(Account{
				Label: "custom-label", Site: "global", BearerToken: "tok",
				AuthStatus: AuthStatus{UserID: legacy, UserName: "legacy-username"},
			}))
			if err != nil {
				t.Fatal(err)
			}
			fresh := profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "new-nick"}}
			saved, _, err := pool.ApplyProfile(acc.ID, fresh)
			if err != nil {
				t.Fatalf("first fetch with legacy uid failed: %v", err)
			}
			if saved.Profile == nil || saved.Profile.UID != uid {
				t.Fatalf("profile uid = %+v", saved.Profile)
			}
			if saved.AuthStatus.UserID != legacy || saved.AuthStatus.UserName != "legacy-username" || saved.Label != "custom-label" {
				t.Fatalf("legacy identity/label overwritten: %+v label=%q", saved.AuthStatus, saved.Label)
			}
			if saved.AuthStatus.UserNickname != "new-nick" {
				t.Fatalf("nickname not updated: %+v", saved.AuthStatus)
			}
		})
	}
}

func TestApplyProfileRejectsUUIDShapedLegacyMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	legacyUUID := "11111111-2222-3333-4444-555555555555"
	otherUUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: legacyUUID}}))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = pool.ApplyProfile(acc.ID, profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: otherUUID, Nickname: "evil"}})
	if !errors.Is(err, ErrProfileIdentityMismatch) {
		t.Fatalf("uuid legacy mismatch err = %v", err)
	}
	store, _ := pool.Read()
	if store.Accounts[0].Profile != nil || store.Accounts[0].AuthStatus.UserID != legacyUUID {
		t.Fatalf("mismatch should not write profile: %+v", store.Accounts[0])
	}
}

func TestApplyProfileExistingProfileUIDMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	oldUID := "11111111-2222-3333-4444-555555555555"
	newUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: "user@example.com"}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := pool.ApplyProfile(acc.ID, profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: oldUID, Nickname: "old"}}); err != nil {
		t.Fatal(err)
	}
	_, _, err = pool.ApplyProfile(acc.ID, profile.Profile{FetchedAt: 20, Identity: profile.Identity{UID: newUID, Nickname: "new"}})
	if !errors.Is(err, ErrProfileIdentityMismatch) {
		t.Fatalf("existing profile uid mismatch err = %v", err)
	}
}

func TestApplyProfileFetchedAtMonotonic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	uid := "11111111-2222-3333-4444-555555555555"
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	newer := profile.Profile{FetchedAt: 200, Identity: profile.Identity{UID: uid, Nickname: "newer"}}
	if saved, _, err := pool.ApplyProfile(acc.ID, newer); err != nil || saved.Profile.FetchedAt != 200 {
		t.Fatalf("seed ApplyProfile: %v %+v", err, saved.Profile)
	}
	older := profile.Profile{FetchedAt: 100, Identity: profile.Identity{UID: uid, Nickname: "older"}}
	saved, _, err := pool.ApplyProfile(acc.ID, older)
	if !errors.Is(err, ErrProfileStale) {
		t.Fatalf("stale ApplyProfile err = %v want ErrProfileStale", err)
	}
	if saved.Profile == nil || saved.Profile.FetchedAt != 200 || saved.Profile.Nickname != "newer" {
		t.Fatalf("stale snapshot overwrote newer cache: %+v", saved.Profile)
	}
	store, _ := pool.Read()
	if store.Accounts[0].Profile.FetchedAt != 200 || store.Accounts[0].Profile.Nickname != "newer" {
		t.Fatalf("store overwritten by stale snapshot: %+v", store.Accounts[0].Profile)
	}
	fresher := profile.Profile{FetchedAt: 300, Identity: profile.Identity{UID: uid, Nickname: "fresher"}}
	saved, _, err = pool.ApplyProfile(acc.ID, fresher)
	if err != nil || saved.Profile.FetchedAt != 300 || saved.Profile.Nickname != "fresher" {
		t.Fatalf("fresher snapshot not applied: %v %+v", err, saved.Profile)
	}
}

func TestApplyProfileRejectsNonUIDIdentityConflicts(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	cases := []struct {
		name   string
		fresh  profile.Identity
		fields string
	}{
		{"type", profile.Identity{UID: uid, Type: "personal", AccountType: "personal"}, "type"},
		{"enterpriseId", profile.Identity{UID: uid, Type: "enterprise", AccountType: "enterprise", EnterpriseID: "ent-2"}, "enterpriseId"},
		{"department", profile.Identity{UID: uid, Type: "enterprise", AccountType: "enterprise", EnterpriseID: "ent-1", DepartmentFullName: "部门二"}, "departmentFullName"},
		{"idp", profile.Identity{UID: uid, Type: "enterprise", AccountType: "enterprise", EnterpriseID: "ent-1", DepartmentFullName: "部门一", IDP: "okta"}, "idp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "accounts.json")
			pool := NewPool(path)
			defer pool.Close()
			acc, _, err := pool.Upsert(CreateAccount(Account{
				Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid},
				EnterpriseID: "ent-1", DepartmentFullName: "部门一",
				Profile: &profile.Profile{FetchedAt: 10, Identity: profile.Identity{
					UID: uid, Type: "enterprise", AccountType: "enterprise",
					EnterpriseID: "ent-1", DepartmentFullName: "部门一", IDP: "wecom",
				}},
			}))
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = pool.ApplyProfile(acc.ID, profile.Profile{FetchedAt: 20, Identity: tc.fresh})
			if !errors.Is(err, ErrProfileIdentityMismatch) {
				t.Fatalf("err = %v want ErrProfileIdentityMismatch (%s)", err, tc.fields)
			}
			store, _ := pool.Read()
			got := store.Accounts[0]
			if got.Profile == nil || got.Profile.FetchedAt != 10 || got.Profile.Nickname != "" || got.Profile.EnterpriseID != "ent-1" || got.EnterpriseID != "ent-1" || got.Profile.Type != "enterprise" {
				t.Fatalf("conflict overwrote cached identity: %+v", got)
			}
		})
	}
}

func TestApplyProfileNoChangeSkipsPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	uid := "11111111-2222-3333-4444-555555555555"
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	fresh := profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "n"}}
	if _, _, err := pool.ApplyProfile(acc.ID, fresh); err != nil {
		t.Fatal(err)
	}
	writes := 0
	origWrite := poolWriteFile
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error { writes++; return origWrite(name, data, perm) }
	defer func() { poolWriteFile = origWrite }()
	if _, _, err := pool.ApplyProfile(acc.ID, fresh); err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Fatalf("unchanged ApplyProfile wrote disk %d times", writes)
	}
	// Same content with a newer FetchedAt still skips the disk write while
	// advancing fetchedAt monotonically in memory.
	newer := fresh
	newer.FetchedAt = 20
	saved, _, err := pool.ApplyProfile(acc.ID, newer)
	if err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Fatalf("same-content newer FetchedAt wrote disk %d times", writes)
	}
	if saved.Profile == nil || saved.Profile.FetchedAt != 20 {
		t.Fatalf("no-op refresh did not advance fetchedAt monotonically: %+v", saved.Profile)
	}
}

func TestApplyProfileNeverWritesPIINickname(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	uid := "11111111-2222-3333-4444-555555555555"
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	for i, bad := range []string{"alice@example.com", "13800130000"} {
		fresh := profile.Profile{FetchedAt: int64(10 + i), Identity: profile.Identity{UID: uid, Nickname: bad}}
		fresh.Identities = []profile.Identity{fresh.Identity}
		fresh.Accounts = []profile.Identity{fresh.Identity}
		saved, _, err := pool.ApplyProfile(acc.ID, fresh)
		if err != nil {
			t.Fatalf("ApplyProfile: %v", err)
		}
		if strings.Contains(saved.Profile.Nickname, bad) || strings.Contains(saved.AuthStatus.UserNickname, bad) {
			t.Fatalf("PII nickname %q written: profile=%q auth=%q", bad, saved.Profile.Nickname, saved.AuthStatus.UserNickname)
		}
		for _, id := range saved.Profile.Identities {
			if strings.Contains(id.Nickname, bad) {
				t.Fatalf("PII nickname %q written into identity: %+v", bad, id)
			}
		}
	}
	raw, _ := os.ReadFile(path)
	for _, bad := range []string{"alice@example.com", "13800130000"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("accounts.json leaked PII nickname %q", bad)
		}
	}
}

func TestNormalizeAccountPersonalEnterpriseID(t *testing.T) {
	now := int64(1000)
	acc := NormalizeAccount(Account{
		Site: "domestic", BearerToken: "tok", EnterpriseID: " personal ", TenantID: "tenant-9", DepartmentFullName: "遗留部门",
		AuthStatus: AuthStatus{UserID: "u-1"},
	}, now)
	if acc.EnterpriseID != "" || acc.TenantID != "" || acc.DepartmentFullName != "" {
		t.Fatalf("personal enterprise not normalized: ent=%q tenant=%q dept=%q", acc.EnterpriseID, acc.TenantID, acc.DepartmentFullName)
	}
	acc2 := NormalizeAccount(Account{Site: "domestic", BearerToken: "tok", EnterpriseID: "ent-1", TenantID: "personal", AuthStatus: AuthStatus{UserID: "u-1"}}, now)
	if acc2.EnterpriseID != "ent-1" || acc2.TenantID != "ent-1" {
		t.Fatalf("enterprise fallback after personal tenant failed: ent=%q tenant=%q", acc2.EnterpriseID, acc2.TenantID)
	}
	store := NormalizeStore(Store{Accounts: []Account{{ID: "a", Site: "global", BearerToken: "tok", EnterpriseID: "PERSONAL", TenantID: "personal", AuthStatus: AuthStatus{UserID: "u"}}}})
	if len(store.Accounts) != 1 || store.Accounts[0].EnterpriseID != "" || store.Accounts[0].TenantID != "" {
		t.Fatalf("NormalizeStore personal not normalized: %+v", store.Accounts)
	}
}

func TestApplyProfileSecondRefreshAppliesBoolFlipAndExplicitUnbind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	acc, _, err := pool.Upsert(CreateAccount(Account{
		Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: "u-1"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	body1 := `{"uid":"u-1","nickname":"n","isAdmin":true,"type":"enterprise","accountType":"enterprise","enterpriseId":"ent-1","idp":"wecom","ssoDomain":"sso.example.com","avatarUrl":"https://cdn/a.png","wechatOpenId":"wx","mpOpenId":"mp","oneidAccountId":"oid"}`
	parsed1, err := profile.Parse([]byte(body1), profile.FetchRequest{UserID: "u-1", Now: func() time.Time { return time.UnixMilli(10) }}, false)
	if err != nil {
		t.Fatalf("Parse first: %v", err)
	}
	saved1, _, err := pool.ApplyProfile(acc.ID, parsed1)
	if err != nil {
		t.Fatalf("ApplyProfile first: %v", err)
	}
	if !saved1.Profile.IsAdmin || saved1.Profile.IDP != "wecom" || !saved1.Profile.HasIDP || !saved1.Profile.HasSSO || !saved1.Profile.HasAvatar || !saved1.Profile.HasWechat || !saved1.Profile.HasMP || !saved1.Profile.HasOneID {
		t.Fatalf("first profile = %+v", saved1.Profile)
	}
	body2 := `{"uid":"u-1","nickname":"n","isAdmin":false,"type":"enterprise","accountType":"enterprise","enterpriseId":"ent-1","idp":"","ssoDomain":"","avatarUrl":"","wechatOpenId":"","mpOpenId":"","oneidAccountId":""}`
	parsed2, err := profile.Parse([]byte(body2), profile.FetchRequest{UserID: "u-1", Prior: saved1.Profile, Now: func() time.Time { return time.UnixMilli(20) }}, false)
	if err != nil {
		t.Fatalf("Parse second: %v", err)
	}
	if parsed2.IsAdmin || parsed2.IDP != "" || parsed2.HasIDP || parsed2.HasSSO || parsed2.SSODomain != "" || parsed2.HasAvatar || parsed2.HasWechat || parsed2.HasMP || parsed2.HasOneID {
		t.Fatalf("second parsed profile fields = %+v", parsed2.Identity)
	}
	saved2, _, err := pool.ApplyProfile(acc.ID, parsed2)
	if err != nil {
		t.Fatalf("ApplyProfile second: %v", err)
	}
	if saved2.Profile.IsAdmin || saved2.Profile.IDP != "" || saved2.Profile.HasIDP || saved2.Profile.HasSSO || saved2.Profile.SSODomain != "" || saved2.Profile.HasAvatar || saved2.Profile.HasWechat || saved2.Profile.HasMP || saved2.Profile.HasOneID {
		t.Fatalf("second applied profile did not apply explicit bool/unbind: %+v", saved2.Profile)
	}
	for _, id := range saved2.Profile.Identities {
		if id.IsAdmin || id.IDP != "" || id.HasIDP || id.HasSSO || id.HasAvatar || id.HasWechat || id.HasMP || id.HasOneID {
			t.Fatalf("second applied identity did not apply explicit bool/unbind: %+v", id)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"isAdmin":true`) || strings.Contains(string(raw), `"idp":"wecom"`) {
		t.Fatalf("persisted profile kept stale presence fields: %s", raw)
	}
}

func TestApplyProfileRollbackOnPersistFailureWithConcurrentGeneration(t *testing.T) {
	for _, mode := range []string{"MarkResult", "UpdateAccount"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "accounts.json")
			pool := NewPool(path)
			defer pool.Close()
			uid := "11111111-2222-3333-4444-555555555555"
			target, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok-target", AuthStatus: AuthStatus{UserID: uid}}))
			if err != nil {
				t.Fatal(err)
			}
			other, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok-other", AuthStatus: AuthStatus{UserID: "other-user"}}))
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := pool.ApplyProfile(target.ID, profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "old-profile"}}); err != nil {
				t.Fatal(err)
			}
			origWrite := poolWriteFile
			t.Cleanup(func() { poolWriteFile = origWrite })
			var once sync.Once
			var updateDone chan struct{}
			poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
				if strings.Contains(string(data), "failed-profile") {
					once.Do(func() {
						switch mode {
						case "MarkResult":
							_ = pool.MarkResult(Selection{Source: "pool", Account: other, Model: "m"}, true, "", 0, 0)
						case "UpdateAccount":
							started := make(chan struct{})
							updateDone = make(chan struct{})
							go func() {
								defer close(updateDone)
								_, _, _ = pool.UpdateAccount(other.ID, func(a Account) Account {
									close(started)
									a.Label = "updated-other"
									return a
								})
							}()
							<-started
						}
					})
					return errors.New("disk full")
				}
				return origWrite(name, data, perm)
			}
			_, _, err = pool.ApplyProfile(target.ID, profile.Profile{FetchedAt: 20, Identity: profile.Identity{UID: uid, Nickname: "failed-profile"}})
			if err == nil {
				t.Fatal("ApplyProfile succeeded despite write failure")
			}
			if updateDone != nil {
				<-updateDone
			}
			poolWriteFile = origWrite
			store, err := pool.Read()
			if err != nil {
				t.Fatal(err)
			}
			for _, acc := range store.Accounts {
				if acc.ID == target.ID && (acc.Profile == nil || acc.Profile.Nickname != "old-profile" || acc.Profile.FetchedAt != 10) {
					t.Fatalf("failed profile remained in memory: %+v", acc.Profile)
				}
			}
			if err := pool.Flush(); err != nil {
				t.Fatalf("Flush: %v", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "failed-profile") {
				t.Fatalf("failed profile was flushed to disk: %s", raw)
			}
			if !strings.Contains(string(raw), "old-profile") {
				t.Fatalf("old profile missing from disk: %s", raw)
			}
			if mode == "UpdateAccount" && !strings.Contains(string(raw), "updated-other") {
				t.Fatalf("concurrent UpdateAccount was lost: %s", raw)
			}
		})
	}
}
