package server

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestProfilePreferredNamePriorityAndNotPersisted(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "custom", Site: "global", BearerToken: "tok",
		DisplayName: "本地姓名", EnterpriseUserName: "企业姓名",
		AuthStatus: accounts.AuthStatus{UserID: "u-1"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	body := `{"code":0,"data":{"accounts":[{"uid":"u-1","nickname":"资料昵称","displayName":"上游展示名","enterpriseUserName":"上游企业名"}]}}`
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, body), nil
	})}
	path := "/direct-admin/api/codebuddy/accounts/" + acc.ID + "/profile"
	rec := doProfileReq(t, srv, http.MethodPost, path+"/refresh", "", false, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
	check := func(want, wantSource string) {
		t.Helper()
		r := doProfileReq(t, srv, http.MethodGet, path, "", false, "")
		if r.Code != http.StatusOK {
			t.Fatalf("get status=%d body=%s", r.Code, r.Body.String())
		}
		j := decodeProfileJSON(t, r)
		prof, _ := j["profile"].(map[string]any)
		if prof["preferredName"] != want || prof["preferredNameSource"] != wantSource {
			t.Fatalf("preferredName=%v source=%v want %q/%q", prof["preferredName"], prof["preferredNameSource"], want, wantSource)
		}
	}
	check("本地姓名", "displayName")
	// Local display name takes priority and is not persisted in Profile JSON.
	if err := srv.Svc.Pool.View(func(store accounts.Store) {
		for _, a := range store.Accounts {
			if a.ID == acc.ID && a.Profile != nil {
				if a.Profile.PreferredName != "" || a.Profile.PreferredNameSource != "" {
					t.Fatalf("preferredName must be response-only, got %q/%q", a.Profile.PreferredName, a.Profile.PreferredNameSource)
				}
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	_, _, err = srv.Svc.Pool.UpdateAccount(acc.ID, func(a accounts.Account) accounts.Account {
		a.DisplayName = ""
		return a
	})
	if err != nil {
		t.Fatal(err)
	}
	check("企业姓名", "enterpriseUserName")
	_, _, err = srv.Svc.Pool.UpdateAccount(acc.ID, func(a accounts.Account) accounts.Account {
		a.EnterpriseUserName = ""
		return a
	})
	if err != nil {
		t.Fatal(err)
	}
	check("上游展示名", "displayName")
	var prof *profile.Profile
	_ = srv.Svc.Pool.View(func(store accounts.Store) {
		for _, a := range store.Accounts {
			if a.ID == acc.ID {
				prof = a.Profile
			}
		}
	})
	if prof == nil || prof.PreferredName != "" {
		t.Fatalf("stored profile leaked response preferredName: %+v", prof)
	}
	rawDisk, err := os.ReadFile(srv.Svc.Pool.Path())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawDisk), "preferredName") || strings.Contains(string(rawDisk), "preferredNameSource") {
		t.Fatalf("accounts.json must not persist response-only preferredName fields")
	}
}
