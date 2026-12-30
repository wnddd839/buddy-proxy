package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestAdminSanitizeIdentitiesEndpoint(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	uid := "11111111-2222-3333-4444-555555555555"
	piiAcc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "alice@example.com", Site: "global", BearerToken: "tok-a",
		AuthStatus: accounts.AuthStatus{UserID: "alice@example.com", UserName: "13800138000", UserNickname: "13800138000"},
		Profile:    &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uid, Nickname: "干净昵称"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	skipAcc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "clean-label", Site: "global", BearerToken: "tok-b",
		AuthStatus: accounts.AuthStatus{UserID: "needprofile@example.com"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	keepAcc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "自定义标签", Site: "global", BearerToken: "tok-c",
		AuthStatus: accounts.AuthStatus{UserID: "u-normal", UserName: "普通昵称"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	path := "/direct-admin/api/codebuddy/accounts/sanitize-identities"
	if rec := doProfileReq(t, srv, http.MethodPost, path, `{"confirm":true}`, false, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doProfileReq(t, srv, http.MethodPost, path, `{"confirm":true}`, true, "https://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doProfileReq(t, srv, http.MethodPost, path, `{"dryRun":true,"confirm":true}`, true, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("mutually exclusive status=%d body=%s", rec.Code, rec.Body.String())
	}
	rawBefore, err := os.ReadFile(filepath.Join(filepath.Dir(srv.Svc.Pool.Path()), "accounts.json"))
	if err != nil {
		rawBefore, err = os.ReadFile(srv.Svc.Pool.Path())
	}
	if err != nil {
		t.Fatal(err)
	}
	// Default is dry-run: reports changes but leaves disk untouched.
	rec := doProfileReq(t, srv, http.MethodPost, path, `{}`, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != true || body["dryRun"] != true || body["scanned"] != float64(3) || body["updated"] != float64(1) || body["skipped"] != float64(1) {
		t.Fatalf("dry-run body=%v", body)
	}
	changes, ok := body["changes"].([]any)
	if !ok || len(changes) != 1 {
		t.Fatalf("changes=%v", body["changes"])
	}
	first := changes[0].(map[string]any)
	if first["accountId"] != piiAcc.ID {
		t.Fatalf("change accountId=%v want %s", first["accountId"], piiAcc.ID)
	}
	for _, raw := range []string{"alice@example.com", "13800138000", "needprofile@example.com"} {
		if strings.Contains(rec.Body.String(), raw) {
			t.Fatalf("response leaked %q: %s", raw, rec.Body.String())
		}
	}
	rawAfterDry, _ := os.ReadFile(srv.Svc.Pool.Path())
	if string(rawBefore) != string(rawAfterDry) {
		t.Fatal("dry-run modified accounts.json")
	}
	// Confirm persists in one shot.
	rec = doProfileReq(t, srv, http.MethodPost, path, `{"confirm":true}`, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm status=%d body=%s", rec.Code, rec.Body.String())
	}
	body = map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != true || body["dryRun"] != false || body["updated"] != float64(1) || body["skipped"] != float64(1) {
		t.Fatalf("confirm body=%v", body)
	}
	raw, err := os.ReadFile(srv.Svc.Pool.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"alice@example.com", "13800138000"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("accounts.json still contains %q: %s", forbidden, raw)
		}
	}
	if !strings.Contains(string(raw), uid) || !strings.Contains(string(raw), "干净昵称") || !strings.Contains(string(raw), "自定义标签") {
		t.Fatalf("accounts.json missing sanitized/kept values: %s", raw)
	}
	store, _ := srv.Svc.Pool.Read()
	for _, a := range store.Accounts {
		switch a.ID {
		case piiAcc.ID:
			if a.AuthStatus.UserID != uid || a.AuthStatus.UserName != "干净昵称" || a.AuthStatus.UserNickname != "干净昵称" || a.Label != "a***@example.com" {
				t.Fatalf("sanitized account = %+v label=%q", a.AuthStatus, a.Label)
			}
		case skipAcc.ID:
			if a.AuthStatus.UserID != "needprofile@example.com" {
				t.Fatalf("skipped account mutated: %+v", a.AuthStatus)
			}
		case keepAcc.ID:
			if a.Label != "自定义标签" || a.AuthStatus.UserID != "u-normal" || a.AuthStatus.UserName != "普通昵称" {
				t.Fatalf("non-PII account mutated: %+v label=%q", a.AuthStatus, a.Label)
			}
		}
	}
}

func TestAdminSanitizeIdentitiesPersistFailureRollsBackAndRetry(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	uid := "11111111-2222-3333-4444-555555555555"
	acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "alice@example.com", Site: "global", BearerToken: "tok-a",
		AuthStatus: accounts.AuthStatus{UserID: "alice@example.com"},
		Profile:    &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uid, Nickname: "干净昵称"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	path := "/direct-admin/api/codebuddy/accounts/sanitize-identities"
	// Replace accounts.json with a directory so atomic rename fails.
	accountsPath := srv.Svc.Pool.Path()
	if err := os.Remove(accountsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(accountsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := doProfileReq(t, srv, http.MethodPost, path, `{"confirm":true}`, true, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("persist failure status=%d body=%s", rec.Code, rec.Body.String())
	}
	store, err := srv.Svc.Pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	var got accounts.Account
	for _, a := range store.Accounts {
		if a.ID == acc.ID {
			got = a
		}
	}
	if got.AuthStatus.UserID != "alice@example.com" || got.Label != "alice@example.com" {
		t.Fatalf("memory not rolled back after HTTP 500: %+v label=%q", got.AuthStatus, got.Label)
	}
	// Remove the blocking directory and retry: succeeds and persists.
	if err := os.Remove(accountsPath); err != nil {
		t.Fatal(err)
	}
	rec = doProfileReq(t, srv, http.MethodPost, path, `{"confirm":true}`, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("retry status=%d body=%s", rec.Code, rec.Body.String())
	}
	store, _ = srv.Svc.Pool.Read()
	for _, a := range store.Accounts {
		if a.ID == acc.ID {
			got = a
		}
	}
	if got.AuthStatus.UserID != uid || got.Label != "a***@example.com" {
		t.Fatalf("retry not sanitized: %+v label=%q", got.AuthStatus, got.Label)
	}
	raw, err := os.ReadFile(accountsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "alice@example.com") || !strings.Contains(string(raw), uid) {
		t.Fatalf("retried accounts.json = %s", raw)
	}
}
