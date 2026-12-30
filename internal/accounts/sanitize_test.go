package accounts

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestSanitizeIdentitiesRollbackOnPersistFailureAndRetry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	origWrite := poolWriteFile
	defer func() {
		_ = pool.Close()
		poolWriteFile = origWrite
	}()
	uid := "11111111-2222-3333-4444-555555555555"
	acc, _, err := pool.Upsert(CreateAccount(Account{
		Label: "alice@example.com", Site: "global", BearerToken: "tok-a",
		AuthStatus: AuthStatus{UserID: uid},
		Profile:    &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uid, Nickname: ""}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	originalUpdatedAt := acc.UpdatedAt
	before, _ := os.ReadFile(path)
	poolWriteFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	res, _, err := pool.SanitizeIdentities(false)
	if err == nil {
		t.Fatal("expected persist failure")
	}
	if res.OK || res.DryRun || res.Updated != 1 {
		t.Fatalf("result = %+v", res)
	}
	store, readErr := pool.Read()
	if readErr != nil {
		t.Fatal(readErr)
	}
	var got Account
	for _, a := range store.Accounts {
		if a.ID == acc.ID {
			got = a
		}
	}
	if got.Label != "alice@example.com" || got.UpdatedAt != originalUpdatedAt {
		t.Fatalf("memory not rolled back after persist failure: label=%q updatedAt=%d want %d", got.Label, got.UpdatedAt, originalUpdatedAt)
	}
	afterFail, _ := os.ReadFile(path)
	if string(before) != string(afterFail) {
		t.Fatal("failed persist changed accounts.json")
	}
	// Restore writer and retry: cleanup succeeds and persists.
	poolWriteFile = origWrite
	res2, _, err := pool.SanitizeIdentities(false)
	if err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if res2.Updated != 1 {
		t.Fatalf("retry result = %+v", res2)
	}
	store2, _ := pool.Read()
	var got2 Account
	for _, a := range store2.Accounts {
		if a.ID == acc.ID {
			got2 = a
		}
	}
	if got2.Label != "a***@example.com" {
		t.Fatalf("retry did not persist masked label: %q", got2.Label)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "alice@example.com") || !strings.Contains(string(raw), "a***@example.com") {
		t.Fatalf("retried accounts.json = %s", raw)
	}
}

func TestSanitizeIdentitiesMaskingIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	uidA := "11111111-2222-3333-4444-555555555555"
	uidB := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	uidC := "cccccccc-dddd-eeee-ffff-111111111111"
	// No safe Profile.Nickname: label email stays masked, then stays untouched.
	a, _, err := pool.Upsert(CreateAccount(Account{
		Label: "alice@example.com", Site: "global", BearerToken: "tok-a",
		AuthStatus: AuthStatus{UserID: uidA},
		Profile:    &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uidA, Nickname: ""}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	// Phone label gets masked to 138****8000 and is not PII afterwards.
	b, _, err := pool.Upsert(CreateAccount(Account{
		Label: "13800138000", Site: "global", BearerToken: "tok-b",
		AuthStatus: AuthStatus{UserID: uidB},
		Profile:    &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uidB, Nickname: ""}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	// PII Profile.Nickname is masked once too.
	c, _, err := pool.Upsert(CreateAccount(Account{
		Label: "自定义标签", Site: "global", BearerToken: "tok-c",
		AuthStatus: AuthStatus{UserID: uidC},
		Profile:    &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uidC, Nickname: "bob@example.com"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a legacy/directly-injected raw profile that bypassed the
	// profile-layer PII filter; SanitizeIdentities must still mask it.
	pool.mu.Lock()
	for i := range pool.mem.Accounts {
		if pool.mem.Accounts[i].ID == c.ID && pool.mem.Accounts[i].Profile != nil {
			pool.mem.Accounts[i].Profile.Nickname = "bob@example.com"
		}
	}
	pool.mu.Unlock()
	first, _, err := pool.SanitizeIdentities(false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Updated != 3 {
		t.Fatalf("first pass = %+v", first)
	}
	store, _ := pool.Read()
	labels := map[string]string{}
	nicknames := map[string]string{}
	for _, acc := range store.Accounts {
		labels[acc.ID] = acc.Label
		if acc.Profile != nil {
			nicknames[acc.ID] = acc.Profile.Nickname
		}
	}
	if labels[a.ID] != "a***@example.com" || labels[b.ID] != "138****8000" || labels[c.ID] != "自定义标签" {
		t.Fatalf("masks = %v", labels)
	}
	if nicknames[c.ID] != "b***@example.com" {
		t.Fatalf("profile nickname mask = %q", nicknames[c.ID])
	}
	second, _, err := pool.SanitizeIdentities(false)
	if err != nil {
		t.Fatal(err)
	}
	if second.Updated != 0 || len(second.Changes) != 0 {
		t.Fatalf("second pass not idempotent: %+v", second)
	}
	third, _, err := pool.SanitizeIdentities(true)
	if err != nil || third.Updated != 0 || len(third.Changes) != 0 {
		t.Fatalf("dry-run after sanitize not idempotent: %+v err=%v", third, err)
	}
}

func TestSanitizeIdentitiesCleansDisplayFieldsWhenPIISkippedForProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	acc, _, err := pool.Upsert(CreateAccount(Account{
		Label: "alice@example.com", Site: "global", BearerToken: "tok-display",
		AuthStatus: AuthStatus{
			UserID: "user2@example.com", UserName: "13800138000", UserNickname: "bob@example.com",
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := pool.SanitizeIdentities(false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 || res.Skipped != 1 || res.NeedsProfile != 1 {
		t.Fatalf("result = %+v", res)
	}
	store, _ := pool.Read()
	got := store.Accounts[0]
	if got.ID != acc.ID || got.AuthStatus.UserID != "user2@example.com" {
		t.Fatalf("PII UserID must stay protected while profile is missing: %+v", got.AuthStatus)
	}
	if got.AuthStatus.UserName != "" || got.AuthStatus.UserNickname != "" || got.Label != "a***@example.com" {
		t.Fatalf("display fields not cleaned: userName=%q nickname=%q label=%q", got.AuthStatus.UserName, got.AuthStatus.UserNickname, got.Label)
	}
	raw, _ := os.ReadFile(path)
	for _, forbidden := range []string{"alice@example.com", "13800138000", "bob@example.com"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("display PII %q persisted: %s", forbidden, raw)
		}
	}
}
