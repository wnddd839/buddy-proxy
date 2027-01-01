package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
)

func TestAdminBackfillProfilesTimeoutCountsUnprocessed(t *testing.T) {
	srv := testServer(t, false, "", "")
	for _, token := range []string{"tt1", "tt2"} {
		if _, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
			Label: token, Site: "domestic", BearerToken: token,
			AuthStatus: accounts.AuthStatus{UserID: "legacy-" + token},
		})); err != nil {
			t.Fatal(err)
		}
	}
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	req := httptestRequest(t, http.MethodPost, "/direct-admin/api/codebuddy/accounts/backfill-profiles", `{"concurrency":1}`)
	ctx, cancel := context.WithTimeout(req.Context(), 80*time.Millisecond)
	defer cancel()
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["ok"] != false || body["timed_out"] != true || body["canceled"] != true || body["code"] != "backfill_timeout" || body["attempted"] != float64(1) || body["unprocessed"] != float64(1) {
		t.Fatalf("timeout body=%v", body)
	}
}
