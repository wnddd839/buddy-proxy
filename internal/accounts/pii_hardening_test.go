package accounts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestSubstringPIIDetectionAndMasking(t *testing.T) {
	cases := []struct {
		in        string
		wantPII   bool
		forbidden []string
	}{
		{"work · audit.label@example.invalid", true, []string{"audit.label@example.invalid"}},
		{"Alice <alice@example.com>", true, []string{"alice@example.com"}},
		{"张三 13800138000", true, []string{"13800138000"}},
		{"13800138000 (work)", true, []string{"13800138000"}},
		{"tel: +86 138-0013-8000", true, []string{"138-0013-8000", "13800138000"}},
		{"联络：ａｌｉｃｅ＠ｅｘａｍｐｌｅ．ｃｏｍ", true, []string{"ａｌｉｃｅ＠ｅｘａｍｐｌｅ．ｃｏｍ", "alice@example.com"}},
		{"电话 １３８００１３８０００", true, []string{"１３８００１３８０００", "13800138000"}},
		{"work · a***@example.invalid", false, nil},
		{"138****8000", false, nil},
		{"2024-01-01", false, nil},
		{"20240101", false, nil},
		{"1234567890123", false, nil},
		{"11111111-2222-3333-4444-555555555555", false, nil},
	}
	for _, tc := range cases {
		if got := IsPIIIdentifier(tc.in); got != tc.wantPII {
			t.Errorf("IsPIIIdentifier(%q)=%v want %v", tc.in, got, tc.wantPII)
		}
		masked := MaskPIIIdentifier(tc.in)
		if tc.wantPII {
			if masked == tc.in {
				t.Errorf("MaskPIIIdentifier(%q) did not change", tc.in)
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(masked, bad) {
					t.Errorf("MaskPIIIdentifier(%q)=%q still contains %q", tc.in, masked, bad)
				}
			}
			if again := MaskPIIIdentifier(masked); again != masked {
				t.Errorf("mask not idempotent: %q -> %q -> %q", tc.in, masked, again)
			}
			if IsPIIIdentifier(masked) {
				t.Errorf("masked value %q still reported as raw PII", masked)
			}
		} else if masked != tc.in {
			t.Errorf("MaskPIIIdentifier(%q)=%q changed non-PII", tc.in, masked)
		}
	}
	if got := MaskPIIIdentifier("张三 13800138000"); got != "张三 138****8000" {
		t.Fatalf("embedded phone mask=%q", got)
	}
	if got := MaskPIIIdentifier("work · audit.label@example.invalid"); got != "work · a***@example.invalid" {
		t.Fatalf("embedded email mask=%q", got)
	}
}

func TestSummaryAndLastErrorRedactEmbeddedPII(t *testing.T) {
	acc := CreateAccount(Account{
		Label: "work · audit.label@example.invalid", Site: "global", BearerToken: "tok",
		AuthStatus: AuthStatus{
			UserID:       "u-safe",
			UserName:     "张三 13800138000",
			UserNickname: "13700137000 (work)",
		},
		LastError: "upstream failed: work · audit.label@example.invalid / 13800138000",
	})
	sum := SummarizeAccount(acc)
	raw, _ := json.Marshal(sum)
	for _, forbidden := range []string{"audit.label@example.invalid", "13800138000", "13700137000"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("summary JSON leaked %q: %s", forbidden, raw)
		}
	}
	// Guard against raw LastError even if a caller bypasses NormalizeAccount.
	legacy := acc
	legacy.LastError = "err alice@example.com 13900139000"
	legacySum := SummarizeAccount(legacy)
	legacyRaw, _ := json.Marshal(legacySum)
	for _, forbidden := range []string{"alice@example.com", "13900139000"} {
		if strings.Contains(string(legacyRaw), forbidden) {
			t.Fatalf("summary leaked raw legacy LastError %q: %s", forbidden, legacyRaw)
		}
	}
}

func TestMarkResultRedactsLastErrorBeforePersist(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	defer pool.Close()
	acc := seedPoolAccount(t, pool, "a", "tok-a")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	sel, err := pool.Select(SelectOptions{Site: "global", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	errMsg := "upstream error work · audit.label@example.invalid 13800138000"
	if err := pool.MarkResult(sel, false, errMsg, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, forbidden := range []string{"audit.label@example.invalid", "13800138000"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("accounts.json leaked LastError PII %q: %s", forbidden, raw)
		}
	}
	for _, a := range store.Accounts {
		if a.ID == acc.ID {
			for _, forbidden := range []string{"audit.label@example.invalid", "13800138000"} {
				if strings.Contains(a.LastError, forbidden) {
					t.Fatalf("memory LastError leaked %q: %q", forbidden, a.LastError)
				}
			}
			if a.LastError == "" {
				t.Fatal("LastError unexpectedly emptied")
			}
		}
	}
	sumRaw, _ := json.Marshal(SummarizeStore(store, path))
	for _, forbidden := range []string{"audit.label@example.invalid", "13800138000"} {
		if strings.Contains(string(sumRaw), forbidden) {
			t.Fatalf("summary response leaked %q: %s", forbidden, sumRaw)
		}
	}
}

func TestSanitizeIdentitiesCleansEmbeddedPIIAndIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	uid := "11111111-2222-3333-4444-555555555555"
	now := int64(1000)
	acc := Account{
		ID: "legacy-1", Provider: "codebuddy",
		Label: "work · audit.label@example.invalid", Enabled: true, Source: "pool",
		Site: "global", BaseURL: "https://www.codebuddy.ai", InternetEnvironment: "public",
		Transport: "protocol_direct", AuthType: "bearer", BearerToken: "tok-1",
		AuthStatus: AuthStatus{
			UserID:       uid,
			UserName:     "张三 13800138000",
			UserNickname: "13700137000 (work)",
		},
		Profile: &profile.Profile{
			FetchedAt: 1,
			Identity: profile.Identity{
				UID:      uid,
				Nickname: "联络：ａｌｉｃｅ＠ｅｘａｍｐｌｅ．ｃｏｍ",
			},
		},
		LastError: "upstream work · audit.label@example.invalid 13800138000",
		CreatedAt: now, UpdatedAt: now,
	}
	store := EmptyStore()
	store.Accounts = []Account{acc}
	raw, err := json.Marshal(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := NewPool(path)
	defer pool.Close()

	// MarkResult-style legacy LastError is normalized in memory; sanitize must
	// still persist cleanup for labels/display fields and report updates.
	res, _, err := pool.SanitizeIdentities(false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Updated == 0 {
		t.Fatalf("sanitize result=%+v want Updated>0", res)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rawDisk := string(onDisk)
	// No raw full markers may survive in accounts.json, including the
	// full-width/normalization variants.
	for _, forbidden := range []string{
		"audit.label@example.invalid", "13800138000", "13700137000", "ａｌｉｃｅ＠", "alice@example.com", "13800137000",
	} {
		if strings.Contains(rawDisk, forbidden) {
			t.Fatalf("accounts.json leaked %q: %s", forbidden, rawDisk)
		}
	}
	// Sanitized response must also leak nothing.
	sanitized, _ := pool.Read()
	respRaw, _ := json.Marshal(SummarizeStore(sanitized, path))
	for _, forbidden := range []string{"audit.label@example.invalid", "13800138000", "13700137000"} {
		if strings.Contains(string(respRaw), forbidden) {
			t.Fatalf("summary response leaked %q: %s", forbidden, respRaw)
		}
	}
	// Second pass is idempotent.
	second, _, err := pool.SanitizeIdentities(false)
	if err != nil {
		t.Fatal(err)
	}
	if second.Updated != 0 || len(second.Changes) != 0 {
		t.Fatalf("second sanitize not idempotent: %+v", second)
	}
	dry, _, err := pool.SanitizeIdentities(true)
	if err != nil || dry.Updated != 0 {
		t.Fatalf("dry sanitize after cleanup: %+v err=%v", dry, err)
	}
}
