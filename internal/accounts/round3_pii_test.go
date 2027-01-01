package accounts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

var round3BadPII = []string{
	"alice!@example.com",
	"a&@example.com",
	"x$@example.com",
	"work alice!@example.com",
	"用户@example.com",
	"\"alice\"@example.com",
	"'alice'@example.com",
	"\"alice smith\"@example.com",
	"user@x",
	"user@xn--bcher-kva.de",
	"user@[192.168.1.1]",
	"user@192.168.1.1",
	"user@example。com",
	"alice@example。com",
	"(138)00138000",
	"138.0013.8000",
	"138/0013/8000",
	"138\u20150013\u20158000",
	"138\u20140013\u20148000",
	"138\u22120013\u22128000",
	"138\u00a00013\u00a08000",
	"138\u200b0013\u200b8000",
	"0138-0013-8000",
	"015800138000",
	"0158 0013 8000",
	"０１５８　００１３　８０００",
	"138·0013·8000",
	"电话015800138000",
	"abc13800138000",
	"call138-0013-8000",
	"138\n0013\n8000",
	"138\x000013\x008000",
	"1\n3800\n1\n38000",
}

var round3GoodPII = []string{
	"研发@腾讯",
	"release-1.3.8.0.0.1.3.8.0.0.0",
	"v1.2.3",
	"v1.38.0013.8000",
	"v138.0013.8000",
	"0.138.0013.8000",
	"1.138.0013.8000",
	"版本 2.0",
	"研发部 / 安全",
	"2024年年终奖",
	"2024-01-01",
	"2024/01/01",
	"20240101",
	"123456789",
	"1234567890123",
	"138001380001",
	"11111111-2222-3333-4444-555555555555",
	"正常昵称",
	"acc-0",
	"nick-0",
	"Profile Name",
}

func profileKeepsNickname(t *testing.T, value string) bool {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"uid": "u-1", "nickname": value})
	if err != nil {
		t.Fatal(err)
	}
	p, err := profile.Parse(payload, profile.FetchRequest{UserID: "u-1"}, true)
	if err != nil {
		t.Fatalf("profile.Parse(%q): %v", value, err)
	}
	return p.Nickname == value
}

func TestPIINewShapesAlignWithProfileAndAreIdempotent(t *testing.T) {
	for _, in := range round3BadPII {
		if !IsPIIIdentifier(in) {
			t.Errorf("IsPIIIdentifier(%q) = false, want true", in)
		}
		if profileKeepsNickname(t, in) {
			t.Errorf("profile kept PII %q while accounts flagged it", in)
		}
		masked := MaskPIIIdentifier(in)
		if masked == in {
			t.Errorf("MaskPIIIdentifier(%q) did not change", in)
		}
		if IsPIIIdentifier(masked) {
			t.Errorf("masked value %q still reported as raw PII", masked)
		}
		if again := MaskPIIIdentifier(masked); again != masked {
			t.Errorf("mask not idempotent: %q -> %q -> %q", in, masked, again)
		}
		if redacted := RedactPII(in); redacted == in || IsPIIIdentifier(redacted) {
			t.Errorf("RedactPII(%q)=%q not redacted/idempotent", in, redacted)
		}
		if got := SanitizeIdentityValue(in); got != "" {
			t.Errorf("SanitizeIdentityValue(%q)=%q want empty", in, got)
		}
		if got := SanitizeDisplayName(in); got != "" {
			t.Errorf("SanitizeDisplayName(%q)=%q want empty", in, got)
		}
		acc := Account{Profile: &profile.Profile{Identity: profile.Identity{UID: in}}, AuthStatus: AuthStatus{UserID: in}}
		if got := AccountHeaderUserID(acc); got != "" {
			t.Errorf("AccountHeaderUserID accepted PII uid %q -> %q", in, got)
		}
	}
	for _, in := range round3GoodPII {
		if IsPIIIdentifier(in) {
			t.Errorf("IsPIIIdentifier(%q) = true, want false", in)
		}
		if !profileKeepsNickname(t, in) {
			t.Errorf("profile dropped legal nickname %q while accounts accepted it", in)
		}
		if masked := MaskPIIIdentifier(in); masked != in {
			t.Errorf("MaskPIIIdentifier(%q)=%q changed non-PII", in, masked)
		}
		if redacted := RedactPII(in); redacted != in {
			t.Errorf("RedactPII(%q)=%q changed non-PII", in, redacted)
		}
		if got := SanitizeIdentityValue(in); got != in {
			t.Errorf("SanitizeIdentityValue(%q)=%q want unchanged", in, got)
		}
		if got := SanitizeDisplayName(in); got != in {
			t.Errorf("SanitizeDisplayName(%q)=%q want unchanged", in, got)
		}
		if got := AccountHeaderUserID(Account{AuthStatus: AuthStatus{UserID: in}}); got != in {
			t.Errorf("AccountHeaderUserID(%q)=%q want unchanged", in, got)
		}
	}
	for _, masked := range []string{"a***@example.com", "***@example.com", "work · a***@example.invalid", "138****8000", "\"a***\"@example.com"} {
		if IsPIIIdentifier(masked) {
			t.Errorf("already masked value %q reported as raw PII", masked)
		}
		if got := MaskPIIIdentifier(masked); got != masked {
			t.Errorf("MaskPIIIdentifier(%q)=%q changed masked value", masked, got)
		}
	}
}

func TestNormalizeAccountAndSanitizeIdentitiesNewPIIPaths(t *testing.T) {
	// Import/normalization path: PII display fields, label fallback and LastError
	// are sanitized; non-PII values survive.
	imported := CreateAccount(Account{
		Label: "", Site: "global", BearerToken: "tok-import",
		AuthStatus:         AuthStatus{UserID: "user@x", UserName: "用户@example.com"},
		DisplayName:        "\"alice\"@example.com",
		EnterpriseUserName: "138/0013/8000",
		LastError:          "upstream 用户@example.com 138\u00a00013\u00a08000",
	})
	if imported.DisplayName != "" || imported.EnterpriseUserName != "" {
		t.Fatalf("normalize kept PII display fields: %q/%q", imported.DisplayName, imported.EnterpriseUserName)
	}
	if imported.LastError == "" || IsPIIIdentifier(imported.LastError) {
		t.Fatalf("normalize LastError not redacted: %q", imported.LastError)
	}
	if IsPIIIdentifier(imported.Label) || strings.Contains(imported.Label, "用户@example.com") {
		t.Fatalf("label fallback used PII: %q", imported.Label)
	}
	legal := NormalizeAccount(Account{Label: "研发@腾讯", Site: "global", BearerToken: "tok", DisplayName: "v1.38.0013.8000"}, 1000)
	if legal.Label != "研发@腾讯" || legal.DisplayName != "v1.38.0013.8000" {
		t.Fatalf("normalize dropped legal values: label=%q display=%q", legal.Label, legal.DisplayName)
	}

	// OAuth/post-login profile path: fresh profile PII never lands in the store.
	uid := "11111111-2222-3333-4444-555555555555"
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok-oauth", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	applied, _, err := pool.ApplyProfile(acc.ID, profile.Profile{
		FetchedAt: 5,
		Identity:  profile.Identity{UID: uid, Nickname: "alice!@example.com", DisplayName: "用户@example.com"},
		Identities: []profile.Identity{
			{UID: uid, Nickname: "138.0013.8000"},
			{UID: uid, Nickname: "研发@腾讯"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Profile == nil || IsPIIIdentifier(applied.Profile.Nickname) || IsPIIIdentifier(applied.Profile.DisplayName) {
		t.Fatalf("ApplyProfile kept PII: %+v", applied.Profile)
	}
	if applied.AuthStatus.UserNickname != "" && IsPIIIdentifier(applied.AuthStatus.UserNickname) {
		t.Fatalf("ApplyProfile kept PII UserNickname: %q", applied.AuthStatus.UserNickname)
	}

	// Legacy/sanitize path: direct legacy profile injected into memory, plus
	// account label/auth fields with the new PII shapes.
	legacy, _, err := pool.Upsert(CreateAccount(Account{
		Label: "alice!@example.com", Site: "global", BearerToken: "tok-legacy",
		AuthStatus: AuthStatus{UserID: "user@x", UserName: "用户@example.com", UserNickname: "138.0013.8000"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	pool.mu.Lock()
	for i := range pool.mem.Accounts {
		if pool.mem.Accounts[i].ID != legacy.ID {
			continue
		}
		pool.mem.Accounts[i].DisplayName = "x$@example.com"
		pool.mem.Accounts[i].EnterpriseUserName = "138/0013/8000"
		pool.mem.Accounts[i].Profile = &profile.Profile{
			FetchedAt: 1,
			Identity: profile.Identity{
				UID:                uid,
				Nickname:           "a&@example.com",
				DisplayName:        "(138)00138000",
				EnterpriseUserName: "user@[192.168.1.1]",
			},
		}
	}
	pool.mu.Unlock()
	res, _, err := pool.SanitizeIdentities(false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Updated == 0 {
		t.Fatalf("sanitize result=%+v", res)
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	var cleaned Account
	for _, a := range store.Accounts {
		if a.ID == legacy.ID {
			cleaned = a
		}
	}
	if cleaned.Label != "a***@example.com" {
		t.Fatalf("legacy label=%q want masked", cleaned.Label)
	}
	if cleaned.AuthStatus.UserID != uid || cleaned.AuthStatus.UserName != "" || cleaned.AuthStatus.UserNickname != "" {
		t.Fatalf("legacy auth status not cleaned: %+v", cleaned.AuthStatus)
	}
	if cleaned.DisplayName != "" || cleaned.EnterpriseUserName != "" {
		t.Fatalf("legacy display fields not cleaned: %q/%q", cleaned.DisplayName, cleaned.EnterpriseUserName)
	}
	if cleaned.Profile == nil || IsPIIIdentifier(cleaned.Profile.Nickname) || IsPIIIdentifier(cleaned.Profile.DisplayName) || IsPIIIdentifier(cleaned.Profile.EnterpriseUserName) {
		t.Fatalf("legacy profile fields not cleaned: %+v", cleaned.Profile)
	}
	raw, _ := os.ReadFile(path)
	for _, forbidden := range []string{"alice!@example.com", "用户@example.com", "138.0013.8000", "a&@example.com", "(138)00138000", "user@[192.168.1.1]", "x$@example.com"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("accounts.json leaked %q: %s", forbidden, raw)
		}
	}
	res2, _, err := pool.SanitizeIdentities(false)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Updated != 0 || len(res2.Changes) != 0 {
		t.Fatalf("second sanitize not idempotent: %+v", res2)
	}
}

func TestAccountHeaderUserIDNewPIIAndMarkResultLastErrorRedaction(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	if got := AccountHeaderUserID(Account{
		Profile:    &profile.Profile{Identity: profile.Identity{UID: "用户@example.com"}},
		AuthStatus: AuthStatus{UserID: "u-safe-legacy"},
	}); got != "u-safe-legacy" {
		t.Fatalf("header fallback=%q want u-safe-legacy", got)
	}
	for _, bad := range []string{"alice!@example.com", "user@x", "\"alice\"@example.com", "138/0013/8000", "user@[192.168.1.1]"} {
		if got := AccountHeaderUserID(Account{Profile: &profile.Profile{Identity: profile.Identity{UID: bad}}, AuthStatus: AuthStatus{UserID: bad}}); got != "" {
			t.Errorf("header accepted PII %q -> %q", bad, got)
		}
	}
	if got := AccountHeaderUserID(Account{Profile: &profile.Profile{Identity: profile.Identity{UID: uid}}, AuthStatus: AuthStatus{UserID: "u-legacy"}}); got != uid {
		t.Fatalf("safe profile uid header=%q want %q", got, uid)
	}

	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	acc := seedPoolAccount(t, pool, "a", "tok-a")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	sel, err := pool.Select(SelectOptions{Site: "global", AccountID: acc.ID, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	errMsg := "upstream failed 用户@example.com / 138.0013.8000 / alice!@example.com / user@[192.168.1.1]"
	if err := pool.MarkResult(sel, false, errMsg, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	var got Account
	for _, a := range store.Accounts {
		if a.ID == acc.ID {
			got = a
		}
	}
	if got.LastError == "" || IsPIIIdentifier(got.LastError) {
		t.Fatalf("LastError not redacted in memory: %q", got.LastError)
	}
	for _, forbidden := range []string{"用户@example.com", "138.0013.8000", "alice!@example.com", "user@[192.168.1.1]"} {
		if strings.Contains(string(raw), forbidden) || strings.Contains(got.LastError, forbidden) {
			t.Fatalf("LastError leaked %q: file=%s mem=%q", forbidden, raw, got.LastError)
		}
	}
}
