package server

import (
	"net/http"
	"testing"
)

func TestAdminProfileRefreshRejectsConcurrentInFlight(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc := seedProfileServerAccount(t, srv)
	if !srv.beginProfileRefresh(acc.ID) {
		t.Fatal("failed to acquire refresh guard")
	}
	defer srv.endProfileRefresh(acc.ID)
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["code"] != "refresh_in_progress" {
		t.Fatalf("code=%v body=%v", body["code"], body)
	}
}

func TestAdminProfileEmptyKeepsCacheAndReturnsProfileEmptyCode(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc := seedProfileServerAccount(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, profileSuccessBody), nil
	})}
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("initial refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, `{"code":0,"data":{"accounts":[]}}`), nil
	})}
	rec = doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("empty profile status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["code"] != "profile_empty" {
		t.Fatalf("code=%v body=%v", body["code"], body)
	}
	prof, ok := body["profile"].(map[string]any)
	if !ok || prof["uid"] != "u-1" {
		t.Fatalf("cached profile should be preserved: %v", body)
	}
}

func TestAdminBackfillRejectsConcurrentRun(t *testing.T) {
	srv := testServer(t, false, "", "")
	seedProfileServerAccount(t, srv)
	srv.backfillMu.Lock()
	defer srv.backfillMu.Unlock()
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/backfill-profiles", "{}", false, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["code"] != "backfill_in_progress" {
		t.Fatalf("code=%v body=%v", body["code"], body)
	}
}
