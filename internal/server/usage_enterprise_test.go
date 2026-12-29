package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
)

func TestAdminAccountUsageExposesEnterpriseFlag(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "ent", Site: "domestic", BearerToken: "ent-token", Enabled: true,
		EnterpriseID: "ent-1", TenantID: "tenant-1", AuthStatus: accounts.AuthStatus{UserID: "u-1"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "get-enterprise-user-usage") {
			return profileResponse(200, `{"code":0,"data":{"Data":{"credit":250,"limitNum":1000,"cycleEndTime":"2026-12-31T23:59:59+08:00"}}}`), nil
		}
		return profileResponse(404, `{}`), nil
	})}
	rec := doProfileReq(t, srv, http.MethodGet, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/usage", "", false, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("usage status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["enterprise"] != true {
		t.Fatalf("usage response missing enterprise:true: %v", body)
	}
}
