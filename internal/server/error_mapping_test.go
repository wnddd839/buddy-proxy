package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func decodeErrorBody(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON body: %v: %s", err, rec.Body.String())
	}
	msg, _ := body["error"].(string)
	return msg
}

func assertNoInternalLeak(t *testing.T, body, storePath string) {
	t.Helper()
	for _, bad := range []string{storePath, filepath.Dir(storePath), "/home/", "/tmp/", "accounts.json", ".bak", ".deleted.json", ".identity-drift.json", ".fetched-at.json", ".corrupt"} {
		if bad != "" && strings.Contains(body, bad) {
			t.Fatalf("response leaked internal detail %q: %s", bad, body)
		}
	}
}

func TestAccountErrorClassificationSafeMessages(t *testing.T) {
	path := "/home/example/private/accounts.json"
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"not found", accounts.ErrAccountNotFound, http.StatusNotFound},
		{"no credentials", accounts.ErrNoCredentials, http.StatusBadRequest},
		{"disabled", accounts.ErrAccountDisabled, http.StatusConflict},
		{"cooling down", accounts.ErrAccountCoolingDown, http.StatusConflict},
		{"quota floor", accounts.ErrQuotaBelowFloor, http.StatusConflict},
		{"pool closed", accounts.ErrPoolClosed, http.StatusServiceUnavailable},
		{"store corrupt", errors.Join(accounts.ErrStoreCorrupt, errors.New("refusing to load "+path+".bak")), http.StatusServiceUnavailable},
		{"identity guard", accounts.ErrIdentityGuardDegraded, http.StatusServiceUnavailable},
		{"unknown internal", errors.New("open " + path + ".tmp: permission denied"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, message := accountErrorClassification(tc.err)
			if status != tc.want {
				t.Fatalf("status=%d want %d", status, tc.want)
			}
			assertNoInternalLeak(t, message, path)
		})
	}
}

func TestSanitizeClientErrorRedactsPathsAndStoreFiles(t *testing.T) {
	err := errors.New("open /home/example/private/accounts.json.tmp: permission denied; refusing to load /tmp/run/accounts.json (last-good backup: /tmp/run/accounts.json.bak)")
	got := sanitizeClientError(err)
	assertNoInternalLeak(t, got, "/home/example/private/accounts.json")
	if !strings.Contains(got, "permission denied") {
		t.Fatalf("non-sensitive context lost: %s", got)
	}
	// Account store failures return a fixed generic message instead of paths.
	wrapped := errors.Join(accounts.ErrStoreCorrupt, err)
	if got := sanitizeClientError(wrapped); got != "account store is unavailable" {
		t.Fatalf("store corrupt sanitized=%q", got)
	}
}

func TestAccountMutationErrorsDoNotLeakPaths(t *testing.T) {
	t.Run("delete missing returns 404", func(t *testing.T) {
		srv := testServer(t, false, "", "")
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, httptestRequest(t, http.MethodDelete, "/direct-admin/api/codebuddy/accounts/missing-id", ""))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := decodeErrorBody(t, rec); got != "account not found" {
			t.Fatalf("error=%q", got)
		}
	})

	t.Run("set enabled missing returns 404", func(t *testing.T) {
		srv := testServer(t, false, "", "")
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, httptestRequest(t, http.MethodPost, "/direct-admin/api/codebuddy/accounts/missing-id/enable", "{}"))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("closed pool returns 503", func(t *testing.T) {
		srv := testServer(t, false, "", "")
		acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
			Label: "closed", Site: "domestic", BearerToken: "tok-closed", Enabled: true,
		}))
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.Svc.Pool.Close(); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ method, path string }{
			{http.MethodDelete, "/direct-admin/api/codebuddy/accounts/" + acc.ID},
			{http.MethodPost, "/direct-admin/api/codebuddy/accounts/" + acc.ID + "/disable"},
		} {
			rec := httptest.NewRecorder()
			srv.HTTP.Handler.ServeHTTP(rec, httptestRequest(t, tc.method, tc.path, ""))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s %s status=%d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			assertNoInternalLeak(t, rec.Body.String(), srv.Svc.Pool.Path())
		}
	})

	t.Run("write failure returns 500 without path", func(t *testing.T) {
		srv := testServer(t, false, "", "")
		acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
			Label: "write-fail", Site: "domestic", BearerToken: "tok-write", Enabled: true,
		}))
		if err != nil {
			t.Fatal(err)
		}
		storePath := srv.Svc.Pool.Path()
		if err := os.Remove(storePath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(storePath, 0o700); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, httptestRequest(t, http.MethodDelete, "/direct-admin/api/codebuddy/accounts/"+acc.ID, ""))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := decodeErrorBody(t, rec); got != "internal server error" {
			t.Fatalf("error=%q", got)
		}
		assertNoInternalLeak(t, rec.Body.String(), storePath)
	})

	t.Run("corrupt store returns 503 on reads and mutations", func(t *testing.T) {
		dir := t.TempDir()
		storePath := filepath.Join(dir, "accounts.json")
		if err := os.WriteFile(storePath, []byte("{not-valid-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		srv := testServerCfg(t, config.Config{AccountsPath: storePath, Site: "domestic"})
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/direct-admin/api/codebuddy/accounts"},
			{http.MethodGet, "/direct-admin/api/codebuddy/status"},
			{http.MethodDelete, "/direct-admin/api/codebuddy/accounts/any-id"},
			{http.MethodPost, "/direct-admin/api/codebuddy/accounts/any-id/enable"},
		} {
			rec := httptest.NewRecorder()
			srv.HTTP.Handler.ServeHTTP(rec, httptestRequest(t, tc.method, tc.path, ""))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s %s status=%d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			assertNoInternalLeak(t, rec.Body.String(), storePath)
		}
		// Chat path must also fail closed with a sanitized 503 instead of
		// echoing the corrupt-store path.
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, httptestRequest(t, http.MethodPost, "/v1/chat/completions", `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("chat status=%d body=%s", rec.Code, rec.Body.String())
		}
		assertNoInternalLeak(t, rec.Body.String(), storePath)
	})
}

func TestWriteChatErrorMapsPoolStoreFailureTo503(t *testing.T) {
	s := &Server{}
	rec := httptest.NewRecorder()
	s.writeChatError(rec, http.StatusBadGateway, errors.Join(accounts.ErrStoreCorrupt, errors.New("refusing to load /tmp/secret/accounts.json.bak")))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	assertNoInternalLeak(t, rec.Body.String(), "/tmp/secret/accounts.json")
	// Upstream business status/Retry-After contract must stay intact.
	rec = httptest.NewRecorder()
	s.writeChatError(rec, http.StatusBadGateway, &provider.ChatError{Status: http.StatusTooManyRequests, RetryAfter: "7", Msg: "rate limited 429"})
	if rec.Code != http.StatusBadGateway || rec.Header().Get("Retry-After") != "7" || !strings.Contains(rec.Body.String(), "429") {
		t.Fatalf("business contract broken: status=%d retry=%q body=%s", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
}
