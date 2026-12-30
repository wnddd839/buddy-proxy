package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
)

func TestAdminBackfillProfilesRunsConcurrently(t *testing.T) {
	srv := testServer(t, false, "", "")
	for _, token := range []string{"tc1", "tc2"} {
		if _, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
			Label: token, Site: "domestic", BearerToken: token,
			AuthStatus: accounts.AuthStatus{UserID: "legacy-" + token},
		})); err != nil {
			t.Fatal(err)
		}
	}
	entered := make(chan string, 2)
	release := make(chan struct{})
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		entered <- token
		<-release
		return profileResponse(200, `{"code":0,"data":{"accounts":[{"uid":"uid-`+token+`","nickname":"nick-`+token+`"}]}}`), nil
	})}
	req := httptestRequest(t, http.MethodPost, "/direct-admin/api/codebuddy/accounts/backfill-profiles", "{}")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		srv.HTTP.Handler.ServeHTTP(rec, req)
		close(done)
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("backfill did not run two fetches concurrently")
		}
	}
	close(release)
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("backfill did not finish")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["attempted"] != float64(2) || body["updated"] != float64(2) || body["failed"] != float64(0) {
		t.Fatalf("body=%v", body)
	}
}
