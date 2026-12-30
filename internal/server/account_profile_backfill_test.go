package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestAdminBackfillProfilesEndpoint(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	for _, item := range []struct {
		token    string
		disabled bool
	}{{"t1", false}, {"t2", false}, {"t3", true}} {
		acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
			Label: item.token, Site: "domestic", BearerToken: item.token, Enabled: !item.disabled,
			AuthStatus: accounts.AuthStatus{UserID: "legacy-" + item.token},
		}))
		if err != nil {
			t.Fatal(err)
		}
		if item.disabled {
			if _, _, err := srv.Svc.Pool.SetEnabled(acc.ID, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "t2" {
			return profileResponse(500, `{"secret":"UPSTREAM-SECRET"}`), nil
		}
		return profileResponse(200, `{"code":0,"data":{"accounts":[{"uid":"uid-`+token+`","nickname":"nick-`+token+`"}]}}`), nil
	})}
	path := "/direct-admin/api/codebuddy/accounts/backfill-profiles"
	if rec := doProfileReq(t, srv, http.MethodPost, path, `{"limit":1}`, false, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doProfileReq(t, srv, http.MethodPost, path, `{"limit":1}`, true, "https://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec := doProfileReq(t, srv, http.MethodPost, path, `{"limit":1}`, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("limit status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != true || body["attempted"] != float64(1) || body["updated"] != float64(1) || body["failed"] != float64(0) || body["skipped"] != float64(0) {
		t.Fatalf("limit body=%v", body)
	}
	if strings.Contains(rec.Body.String(), "t1") || strings.Contains(rec.Body.String(), "uid-") || strings.Contains(rec.Body.String(), "UPSTREAM-SECRET") {
		t.Fatalf("backfill response leaked account details: %s", rec.Body.String())
	}
	store, _ := srv.Svc.Pool.Read()
	var a1, a2 accounts.Account
	for _, a := range store.Accounts {
		switch a.BearerToken {
		case "t1":
			a1 = a
		case "t2":
			a2 = a
		}
	}
	if a1.Profile == nil || a1.Profile.UID != "uid-t1" || a1.IdentityGuard.VerifiedAt == 0 {
		t.Fatalf("a1 profile not backfilled: %+v", a1.Profile)
	}
	if a2.Profile != nil {
		t.Fatalf("a2 should not have profile after limit=1: %+v", a2.Profile)
	}
	// Full backfill (no body): a1 refreshed, a2 fails, a3 disabled skipped.
	rec = doProfileReq(t, srv, http.MethodPost, path, "", true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("full status=%d body=%s", rec.Code, rec.Body.String())
	}
	body = map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != true || body["attempted"] != float64(2) || body["updated"] != float64(1) || body["failed"] != float64(1) || body["skipped"] != float64(1) {
		t.Fatalf("full body=%v", body)
	}
}

func TestAdminBackfillProfilesCanceledContext(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	if _, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{Label: "a", Site: "domestic", BearerToken: "tok"})); err != nil {
		t.Fatal(err)
	}
	upstreamCalls := 0
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		upstreamCalls++
		return profileResponse(200, `{}`), nil
	})}
	req := httptestRequest(t, http.MethodPost, "/direct-admin/api/codebuddy/accounts/backfill-profiles", "")
	req.SetBasicAuth("admin", "admin-pass")
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("canceled status=%d body=%s", rec.Code, rec.Body.String())
	}
	if upstreamCalls != 0 {
		t.Fatalf("canceled context still called upstream %d times", upstreamCalls)
	}
	body := decodeProfileJSON(t, rec)
	if body["ok"] != false || body["canceled"] != true || body["unprocessed"] != float64(1) || body["code"] != "backfill_canceled" {
		t.Fatalf("canceled body=%v", body)
	}
}

func TestAdminBackfillProfilesDetectsSameUIDIdentityDrift(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	uid := "11111111-2222-3333-4444-555555555555"
	acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "drift", Site: "global", BearerToken: "tok-drift",
		EnterpriseID: "ent-1", DepartmentFullName: "研发部",
		AuthStatus: accounts.AuthStatus{UserID: uid},
		Profile: &profile.Profile{FetchedAt: 10, Identity: profile.Identity{
			UID: uid, Nickname: "old", Type: "enterprise", AccountType: "enterprise",
			EnterpriseID: "ent-1", DepartmentFullName: "研发部", IDP: "wecom",
		}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, `{"code":0,"data":{"accounts":[{"uid":"`+uid+`","nickname":"evil","type":"personal","accountType":"personal","enterpriseId":"ent-2","departmentFullName":"新部门","idp":"okta"}]}}`), nil
	})}
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/backfill-profiles", "", true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["ok"] != true || body["attempted"] != float64(1) || body["updated"] != float64(0) || body["failed"] != float64(1) {
		t.Fatalf("body=%v", body)
	}
	if strings.Contains(rec.Body.String(), "evil") || strings.Contains(rec.Body.String(), "ent-2") {
		t.Fatalf("backfill response leaked upstream: %s", rec.Body.String())
	}
	store, _ := srv.Svc.Pool.Read()
	got := store.Accounts[0]
	if got.ID != acc.ID || got.Profile == nil || got.Profile.Nickname != "old" || got.Profile.Type != "enterprise" || got.Profile.EnterpriseID != "ent-1" || got.Profile.DepartmentFullName != "研发部" || got.Profile.IDP != "wecom" {
		t.Fatalf("drift overwrote cached profile: %+v", got.Profile)
	}
	if got.EnterpriseID != "ent-1" || got.EnterpriseID != got.Profile.EnterpriseID || got.DepartmentFullName != "研发部" {
		t.Fatalf("account fields diverged: %+v", got)
	}
	if got.IdentityGuard.DriftAt == 0 || len(got.IdentityGuard.DriftFields) != 4 {
		t.Fatalf("guard=%+v", got.IdentityGuard)
	}
}

func httptestRequest(t *testing.T, method, path, body string) *http.Request {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, "http://127.0.0.1:32126"+path, nil)
	} else {
		r = httptest.NewRequest(method, "http://127.0.0.1:32126"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	r.Host = "127.0.0.1:32126"
	return r
}
