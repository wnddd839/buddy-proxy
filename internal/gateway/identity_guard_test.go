package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

type identityRT func(*http.Request) (*http.Response, error)

func (f identityRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func identityJSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newIdentityTestService(t *testing.T) *Service {
	t.Helper()
	svc := New(config.Config{Site: "global", AccountsPath: filepath.Join(t.TempDir(), "accounts.json")},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func TestVerifyRefreshedIdentitySuccessClearsDrift(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	saved, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "a", Site: "global", BearerToken: "tok-new", RefreshToken: "rt-new",
		EnterpriseID: "ent-1", DepartmentFullName: "研发",
		AuthStatus: accounts.AuthStatus{UserID: "legacy@example.com"},
		Profile: &profile.Profile{FetchedAt: 10, Identity: profile.Identity{
			UID: uid, Nickname: "old", Type: "enterprise", AccountType: "enterprise",
			EnterpriseID: "ent-1", DepartmentFullName: "研发", IDP: "wecom",
		}},
		IdentityGuard: accounts.IdentityGuard{VerifiedAt: 100, DriftAt: 50, DriftFields: []string{"uid"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var got *http.Request
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		got = r.Clone(context.Background())
		body := `{"code":0,"data":{"accounts":[{"uid":"` + uid + `","nickname":"new","type":"enterprise","enterpriseId":"ent-1","departmentFullName":"研发","idp":"wecom"}]}}`
		return identityJSONResp(200, body), nil
	})}
	verified, _, err := svc.VerifyRefreshedIdentity(context.Background(), saved)
	if err != nil {
		t.Fatalf("VerifyRefreshedIdentity: %v", err)
	}
	if got == nil || got.Header.Get("Authorization") != "Bearer tok-new" || got.Header.Get("X-User-Id") != uid {
		t.Fatalf("verification request = %v", got)
	}
	if verified.Profile == nil || verified.Profile.Nickname != "new" || verified.Profile.UID != uid {
		t.Fatalf("profile not updated: %+v", verified.Profile)
	}
	if verified.IdentityGuard.DriftAt != 0 || len(verified.IdentityGuard.DriftFields) != 0 || verified.IdentityGuard.VerifiedAt == 0 {
		t.Fatalf("guard not cleared/verified: %+v", verified.IdentityGuard)
	}
}

func TestVerifyRefreshedIdentityFetchFailureKeepsState(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	saved, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "a", Site: "global", BearerToken: "tok", RefreshToken: "rt",
		Profile: &profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "old"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		calls++
		return identityJSONResp(500, `{"secret":"SRV-SECRET"}`), nil
	})}
	got, _, err := svc.VerifyRefreshedIdentity(context.Background(), saved)
	if err != nil {
		t.Fatalf("fetch failure must not return error: %v", err)
	}
	if got.IdentityGuard.DriftAt != 0 || got.IdentityGuard.VerifiedAt != 0 || len(got.IdentityGuard.DriftFields) != 0 {
		t.Fatalf("fetch failure marked drift/verified: %+v", got.IdentityGuard)
	}
	if got.Profile == nil || got.Profile.UID != uid || got.Profile.Nickname != "old" || got.BearerToken != "tok" {
		t.Fatalf("fetch failure mutated state: %+v", got)
	}
	if calls != 2 {
		t.Fatalf("profile GET retry calls = %d want 2", calls)
	}
}

func TestVerifyRefreshedIdentityRecordsFieldNamesOnly(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	saved, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "a", Site: "global", BearerToken: "tok", RefreshToken: "rt",
		EnterpriseID: "ent-1", DepartmentFullName: "部门一",
		Profile: &profile.Profile{FetchedAt: 10, Identity: profile.Identity{
			UID: uid, Nickname: "old", Type: "enterprise", AccountType: "enterprise",
			EnterpriseID: "ent-1", DepartmentFullName: "部门一", IDP: "wecom",
		}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		return identityJSONResp(200, `{"code":0,"data":{"accounts":[{"uid":"`+uid+`","nickname":"evil","type":"personal","accountType":"personal","enterpriseId":"ent-2","enterprise":{"name":"新企业"},"departmentFullName":"部门二","idp":"okta"}]}}`), nil
	})}
	got, store, err := svc.VerifyRefreshedIdentity(context.Background(), saved)
	if err != nil {
		t.Fatal(err)
	}
	if got.IdentityGuard.DriftAt == 0 || len(got.IdentityGuard.DriftFields) != 4 {
		t.Fatalf("guard = %+v", got.IdentityGuard)
	}
	want := []string{"type", "enterpriseId", "departmentFullName", "idp"}
	for i, f := range want {
		if got.IdentityGuard.DriftFields[i] != f {
			t.Fatalf("fields = %v want %v", got.IdentityGuard.DriftFields, want)
		}
	}
	if got.Profile == nil || got.Profile.Nickname != "old" || got.Profile.EnterpriseID != "ent-1" || got.Profile.Type != "enterprise" || got.Profile.DepartmentFullName != "部门一" || got.Profile.IDP != "wecom" {
		t.Fatalf("drift overwrote profile: %+v", got.Profile)
	}
	if got.BearerToken != "tok" || got.RefreshToken != "rt" {
		t.Fatalf("drift lost tokens: %+v", got)
	}
	if len(store.Accounts) != 1 || store.Accounts[0].IdentityGuard.DriftAt == 0 {
		t.Fatalf("store not updated: %+v", store.Accounts)
	}
}

func TestVerifyRefreshedIdentityUIDMismatchRecordsDrift(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	other := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	saved, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "a", Site: "global", BearerToken: "tok", RefreshToken: "rt",
		Profile: &profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "old"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		return identityJSONResp(200, `{"code":0,"data":{"accounts":[{"uid":"`+other+`","nickname":"evil"}]}}`), nil
	})}
	got, _, err := svc.VerifyRefreshedIdentity(context.Background(), saved)
	if err != nil {
		t.Fatal(err)
	}
	if got.IdentityGuard.DriftAt == 0 || len(got.IdentityGuard.DriftFields) != 1 || got.IdentityGuard.DriftFields[0] != "identity" {
		t.Fatalf("guard = %+v", got.IdentityGuard)
	}
	if got.Profile == nil || got.Profile.UID != uid || got.Profile.Nickname != "old" || got.BearerToken != "tok" {
		t.Fatalf("uid mismatch mutated account: %+v", got)
	}
}

func TestVerifyRefreshedIdentityLegacyFirstPull(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	saved, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "legacy", Site: "global", BearerToken: "tok", RefreshToken: "rt",
		AuthStatus: accounts.AuthStatus{UserID: "user@example.com", UserName: "legacy"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		return identityJSONResp(200, `{"code":0,"data":{"accounts":[{"uid":"`+uid+`","nickname":"新昵称"}]}}`), nil
	})}
	got, _, err := svc.VerifyRefreshedIdentity(context.Background(), saved)
	if err != nil {
		t.Fatal(err)
	}
	if got.IdentityGuard.DriftAt != 0 || got.IdentityGuard.VerifiedAt == 0 {
		t.Fatalf("legacy first pull guard = %+v", got.IdentityGuard)
	}
	if got.Profile == nil || got.Profile.UID != uid || got.Profile.Nickname != "新昵称" || got.AuthStatus.UserID != "user@example.com" {
		t.Fatalf("legacy first pull account = %+v", got)
	}
}

func TestCompleteFromPoolSwitchesAwayFromDriftedRefreshedAccount(t *testing.T) {
	svc := newIdentityTestService(t)
	uidA := "11111111-2222-3333-4444-555555555555"
	accA, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "a", Site: "global", BearerToken: "tok-a-old", RefreshToken: "rt-a-old",
		TokenExpiresAt: time.Now().Add(-time.Minute).UnixMilli(), QuotaUnlimited: true,
		Profile: &profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uidA, Nickname: "A"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	accB, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "b", Site: "global", BearerToken: "tok-b", QuotaUnlimited: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var chatTokens []string
	svc.OAuth.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		path := r.URL.Path
		switch {
		case strings.Contains(path, "token/refresh"):
			return identityJSONResp(200, `{"code":0,"data":{"accessToken":"tok-a-new","refreshToken":"rt-a-new","expiresIn":3600}}`), nil
		case strings.Contains(path, "/v2/plugin/accounts"):
			return identityJSONResp(200, `{"code":0,"data":{"accounts":[{"uid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee","nickname":"evil"}]}}`), nil
		case strings.Contains(path, "chat/completions"):
			mu.Lock()
			chatTokens = append(chatTokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			mu.Unlock()
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))}, nil
		default:
			return identityJSONResp(200, `{"code":1,"msg":"no fixture"}`), nil
		}
	})}
	svc.Provider.HTTP = svc.OAuth.HTTP
	res, err := svc.CompleteFromPool(context.Background(), CompleteOptions{
		Model: "auto", Messages: []map[string]any{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		t.Fatalf("CompleteFromPool: %v", err)
	}
	if res.AccountID != accB.ID {
		t.Fatalf("served by %s want healthy %s", res.AccountID, accB.ID)
	}
	mu.Lock()
	tokens := append([]string{}, chatTokens...)
	mu.Unlock()
	if len(tokens) != 1 || tokens[0] != "tok-b" {
		t.Fatalf("chat tokens = %v", tokens)
	}
	store, _ := svc.Pool.Read()
	var gotA accounts.Account
	for _, a := range store.Accounts {
		if a.ID == accA.ID {
			gotA = a
		}
	}
	if gotA.BearerToken != "tok-a-new" || gotA.RefreshToken != "rt-a-new" {
		t.Fatalf("new token lost after drift: %+v", gotA)
	}
	if gotA.Profile == nil || gotA.Profile.UID != uidA || gotA.Profile.Nickname != "A" {
		t.Fatalf("drift overwrote profile: %+v", gotA.Profile)
	}
	if gotA.IdentityGuard.DriftAt == 0 || len(gotA.IdentityGuard.DriftFields) == 0 || gotA.IdentityGuard.DriftFields[0] != "identity" {
		t.Fatalf("drift not persisted: %+v", gotA.IdentityGuard)
	}
	// Explicit AccountID request must return a clear error, not use the account.
	_, err = svc.CompleteFromPool(context.Background(), CompleteOptions{
		AccountID: accA.ID, Model: "auto", Messages: []map[string]any{{"role": "user", "content": "hi"}},
	})
	if !errors.Is(err, ErrIdentityDrift) {
		t.Fatalf("explicit drift request err = %v want ErrIdentityDrift", err)
	}
	if res.AccountID != accB.ID {
		t.Fatalf("unexpected account %s", res.AccountID)
	}
}

func TestCompleteFromPoolRefreshCheckFailureKeepsNewToken(t *testing.T) {
	svc := newIdentityTestService(t)
	acc, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "a", Site: "global", BearerToken: "tok-old", RefreshToken: "rt-old",
		TokenExpiresAt: time.Now().Add(-time.Minute).UnixMilli(), QuotaUnlimited: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var chatTokens []string
	tr := identityRT(func(r *http.Request) (*http.Response, error) {
		path := r.URL.Path
		switch {
		case strings.Contains(path, "token/refresh"):
			return identityJSONResp(200, `{"code":0,"data":{"accessToken":"tok-new","refreshToken":"rt-new","expiresIn":3600}}`), nil
		case strings.Contains(path, "/v2/plugin/accounts"):
			return identityJSONResp(503, `{"msg":"busy"}`), nil
		case strings.Contains(path, "chat/completions"):
			mu.Lock()
			chatTokens = append(chatTokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			mu.Unlock()
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))}, nil
		default:
			return identityJSONResp(200, `{"code":1,"msg":"no fixture"}`), nil
		}
	})
	svc.OAuth.HTTP = &http.Client{Transport: tr}
	svc.Provider.HTTP = svc.OAuth.HTTP
	res, err := svc.CompleteFromPool(context.Background(), CompleteOptions{
		Model: "auto", Messages: []map[string]any{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		t.Fatalf("CompleteFromPool: %v", err)
	}
	if res.AccountID != acc.ID {
		t.Fatalf("served by %s want %s", res.AccountID, acc.ID)
	}
	mu.Lock()
	tokens := append([]string{}, chatTokens...)
	mu.Unlock()
	if len(tokens) != 1 || tokens[0] != "tok-new" {
		t.Fatalf("chat tokens = %v want new token", tokens)
	}
	store, _ := svc.Pool.Read()
	got := store.Accounts[0]
	if got.BearerToken != "tok-new" || got.RefreshToken != "rt-new" {
		t.Fatalf("new tokens not kept: %+v", got)
	}
	if got.IdentityGuard.DriftAt != 0 {
		t.Fatalf("fetch failure must not mark drift: %+v", got.IdentityGuard)
	}
}

func TestChatOptionsFromAccountUsesEffectiveUserID(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	acc := accounts.Account{
		Site: "global", BearerToken: "tok", AuthStatus: accounts.AuthStatus{UserID: "email@example.com"},
		Profile: &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uid}},
	}
	opts := svc.chatOptionsFromAccount(acc, CompleteOptions{Model: "auto"})
	if opts.UserID != uid {
		t.Fatalf("chat UserID = %q want Profile.UID %q", opts.UserID, uid)
	}
	acc.Profile = nil
	if opts = svc.chatOptionsFromAccount(acc, CompleteOptions{Model: "auto"}); opts.UserID != "" {
		t.Fatalf("PII legacy UserID must not be sent outbound: got %q", opts.UserID)
	}
	acc.AuthStatus.UserID = "legacy-non-pii-sub"
	if opts = svc.chatOptionsFromAccount(acc, CompleteOptions{Model: "auto"}); opts.UserID != "legacy-non-pii-sub" {
		t.Fatalf("non-PII legacy fallback UserID = %q", opts.UserID)
	}
}

func TestRefreshOAuthProfileBestEffortSetsVerifiedAt(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	saved, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "oauth", Site: "global", BearerToken: "tok", RefreshToken: "rt",
		AuthStatus: accounts.AuthStatus{UserID: "user@example.com"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		return identityJSONResp(200, `{"code":0,"data":{"accounts":[{"uid":"`+uid+`","nickname":"昵称"}]}}`), nil
	})}
	updated := svc.refreshOAuthProfileBestEffort(context.Background(), saved)
	if updated.Profile == nil || updated.Profile.UID != uid || updated.Profile.Nickname != "昵称" || updated.IdentityGuard.VerifiedAt == 0 || updated.IdentityGuard.DriftAt != 0 {
		t.Fatalf("login profile best-effort = %+v guard=%+v", updated.Profile, updated.IdentityGuard)
	}
	// Failure is non-blocking and keeps account unchanged.
	acc2, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "fail", Site: "global", BearerToken: "tok2", AuthStatus: accounts.AuthStatus{UserID: "user2@example.com"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		return identityJSONResp(503, `{}`), nil
	})}
	got := svc.refreshOAuthProfileBestEffort(context.Background(), acc2)
	if got.ID != acc2.ID || got.Profile != nil || got.IdentityGuard.DriftAt != 0 || got.BearerToken != "tok2" {
		t.Fatalf("failed login profile fetch mutated account: %+v", got)
	}
}

func TestVerifyRefreshedIdentityKeepsDriftWhenRecordFails(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	other := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	acc := accounts.Account{
		ID: "missing-account", Site: "global", BearerToken: "tok",
		Profile: &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uid, Nickname: "old"}},
	}
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		return identityJSONResp(200, `{"code":0,"data":{"accounts":[{"uid":"`+other+`","nickname":"evil"}]}}`), nil
	})}
	got, _, err := svc.VerifyRefreshedIdentity(context.Background(), acc)
	if got.IdentityGuard.DriftAt == 0 || len(got.IdentityGuard.DriftFields) == 0 || got.IdentityGuard.DriftFields[0] != "identity" {
		t.Fatalf("drift marker lost when record failed: %+v err=%v", got.IdentityGuard, err)
	}
	if got.Profile == nil || got.Profile.UID != uid || got.Profile.Nickname != "old" {
		t.Fatalf("profile overwritten: %+v", got.Profile)
	}
}

func TestRefreshOAuthProfileBestEffortRecordsIdentityDriftFields(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	saved, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "oauth", Site: "global", BearerToken: "tok", RefreshToken: "rt",
		EnterpriseID: "ent-1", DepartmentFullName: "部门一",
		AuthStatus: accounts.AuthStatus{UserID: "user@example.com"},
		Profile: &profile.Profile{FetchedAt: 10, Identity: profile.Identity{
			UID: uid, Nickname: "old", Type: "enterprise", AccountType: "enterprise",
			EnterpriseID: "ent-1", DepartmentFullName: "部门一", IDP: "wecom",
		}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		return identityJSONResp(200, `{"code":0,"data":{"accounts":[{"uid":"`+uid+`","nickname":"evil","type":"personal","accountType":"personal","enterpriseId":"ent-2","departmentFullName":"部门二","idp":"okta"}]}}`), nil
	})}
	got := svc.refreshOAuthProfileBestEffort(context.Background(), saved)
	if got.IdentityGuard.DriftAt == 0 || len(got.IdentityGuard.DriftFields) != 4 {
		t.Fatalf("guard = %+v want mismatch fields recorded", got.IdentityGuard)
	}
	want := []string{"type", "enterpriseId", "departmentFullName", "idp"}
	for i, f := range want {
		if got.IdentityGuard.DriftFields[i] != f {
			t.Fatalf("fields = %v want %v", got.IdentityGuard.DriftFields, want)
		}
	}
	if got.Profile == nil || got.Profile.UID != uid || got.Profile.Nickname != "old" || got.Profile.Type != "enterprise" || got.Profile.EnterpriseID != "ent-1" {
		t.Fatalf("drift overwrote cached profile: %+v", got.Profile)
	}
}

func TestRefreshOAuthProfileBestEffortFetchMismatchFallsBackToIdentity(t *testing.T) {
	svc := newIdentityTestService(t)
	uid := "11111111-2222-3333-4444-555555555555"
	other := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	saved, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "oauth", Site: "global", BearerToken: "tok", RefreshToken: "rt",
		AuthStatus: accounts.AuthStatus{UserID: "user@example.com"},
		Profile:    &profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "old"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		return identityJSONResp(200, `{"code":0,"data":{"accounts":[{"uid":"`+other+`","nickname":"evil"}]}}`), nil
	})}
	got := svc.refreshOAuthProfileBestEffort(context.Background(), saved)
	if got.IdentityGuard.DriftAt == 0 || len(got.IdentityGuard.DriftFields) != 1 || got.IdentityGuard.DriftFields[0] != "identity" {
		t.Fatalf("guard = %+v want fallback identity field", got.IdentityGuard)
	}
	if got.Profile == nil || got.Profile.UID != uid || got.Profile.Nickname != "old" {
		t.Fatalf("mismatch modified cached profile: %+v", got.Profile)
	}
}
