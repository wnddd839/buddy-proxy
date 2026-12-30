package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/billing"
	"github.com/wnddd839/codebuddy-proxy/internal/checkin"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/modelroute"
)

func assertAdminSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if got := h.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options=%q want DENY", got)
	}
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options=%q want nosniff", got)
	}
	if got := h.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy=%q want no-referrer", got)
	}
	if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("Content-Security-Policy=%q missing frame-ancestors 'none'", csp)
	}
	if cc := h.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control=%q missing no-store", cc)
	}
}

func TestAdminSecurityHeadersOnPageAndAPI(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")

	t.Run("page unauthorized 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/", nil)
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		assertAdminSecurityHeaders(t, rec.Header())
	})

	t.Run("page authorized 200", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/", nil)
		req.SetBasicAuth("admin", "admin-pass")
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		assertAdminSecurityHeaders(t, rec.Header())
	})

	t.Run("api unauthorized 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status", nil)
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		assertAdminSecurityHeaders(t, rec.Header())
	})

	t.Run("api cross-origin 403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-site", strings.NewReader(`{"site":"global"}`))
		req.Host = "127.0.0.1:32126"
		req.SetBasicAuth("admin", "admin-pass")
		req.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		assertAdminSecurityHeaders(t, rec.Header())
	})
}

func doAdminPostFull(t *testing.T, srv *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, "http://127.0.0.1:32126"+path, nil)
	} else {
		req = httptest.NewRequest(method, "http://127.0.0.1:32126"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Host = "127.0.0.1:32126"
	req.Header.Set("Origin", "http://127.0.0.1:32126")
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	return rec
}

func TestAdminPoolRoutingRejectsBadJSONAndIncompleteBodies(t *testing.T) {
	srv := testServerCfg(t, config.Config{Site: "domestic", Product: "workbuddy"})
	if srv.Svc.ActivePoolSite() != "domestic" || srv.Svc.ActiveProduct() != "workbuddy" {
		t.Fatalf("unexpected initial routing: site=%q product=%q", srv.Svc.ActivePoolSite(), srv.Svc.ActiveProduct())
	}
	badBodies := []string{"", "{", "{}", "null", `{"site":""}`, `{"product":""}`, `{"site":"garbage"}`, `{"product":"garbage"}`, `{"site":123}`, `{"product":123}`}
	for _, path := range []string{"/direct-admin/api/pool-site", "/direct-admin/api/pool-product"} {
		for _, body := range badBodies {
			rec := doAdminPostFull(t, srv, http.MethodPost, path, body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s body=%q: status=%d want 400 body=%s", path, body, rec.Code, rec.Body.String())
			}
			if srv.Svc.ActivePoolSite() != "domestic" || srv.Svc.ActiveProduct() != "workbuddy" {
				t.Fatalf("%s body=%q changed routing: site=%q product=%q", path, body, srv.Svc.ActivePoolSite(), srv.Svc.ActiveProduct())
			}
		}
	}
	if rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/pool-site", `{"site":"global"}`); rec.Code != http.StatusOK {
		t.Fatalf("valid pool-site status=%d body=%s", rec.Code, rec.Body.String())
	}
	if srv.Svc.ActivePoolSite() != "global" {
		t.Fatalf("site switch did not apply: %q", srv.Svc.ActivePoolSite())
	}
	if rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/pool-product", `{"product":"codebuddy"}`); rec.Code != http.StatusOK {
		t.Fatalf("valid pool-product status=%d body=%s", rec.Code, rec.Body.String())
	}
	if srv.Svc.ActiveProduct() != "codebuddy" {
		t.Fatalf("product switch did not apply: %q", srv.Svc.ActiveProduct())
	}
}

func TestAdminMalformedJSONRejectedAcrossHandlers(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "probe", Site: "domestic", BearerToken: "token-probe", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "u-probe"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		method, path, body string
	}{
		{http.MethodDelete, "/direct-admin/api/client-config/bound-keys", `{"key":`},
		{http.MethodPost, "/direct-admin/api/codebuddy/oauth/start", `{"site":`},
		{http.MethodPost, "/direct-admin/api/codebuddy/checkin", `not-json`},
		{http.MethodPost, "/direct-admin/api/codebuddy/test", `not-json`},
		{http.MethodPost, "/direct-admin/api/codebuddy/accounts/" + acc.ID + "/test", `not-json`},
		{http.MethodPost, "/direct-admin/api/checkin-config", `not-json`},
	}
	for _, tc := range cases {
		rec := doAdminPostFull(t, srv, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s %s malformed JSON: status=%d want 400 body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminCheckinConfigRejectsEmptyObjectWithoutRules(t *testing.T) {
	srv, _, _ := checkinTestServer(t, []accounts.Account{checkinAccount("a1")})
	save := `{"auto":true,"rules":[{"accountId":"a1","enabled":true,"start":"09:00","mode":"fixed"}]}`
	if rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/checkin-config", save); rec.Code != http.StatusOK {
		t.Fatalf("initial save status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/checkin-config", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty object status=%d want 400 body=%s", rec.Code, rec.Body.String())
	}
	store, err := srv.Checkin.Rules()
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Rules) != 1 || store.Rules[0].AccountID != "a1" || store.Rules[0].Start != "09:00" {
		t.Fatalf("rules after rejected empty save = %+v", store.Rules)
	}
	if !srv.Checkin.Auto() {
		t.Fatal("rejected empty save must not change auto")
	}
}

func TestAdminCheckinConfigRollsBackRulesWhenEnvWriteFails(t *testing.T) {
	srv, _, _ := checkinTestServer(t, []accounts.Account{checkinAccount("a1")})
	prior := checkin.Store{Rules: []checkin.Rule{{AccountID: "a1", Enabled: true, Start: "08:00", Mode: "fixed"}}}
	if err := srv.Checkin.SetRules(prior); err != nil {
		t.Fatal(err)
	}
	envPath := config.ResolveEnvFilePath()
	if err := os.Remove(envPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// .env 路径变成目录会让 SetAuto 的 UpsertEnvFile 失败。
	if err := os.Mkdir(envPath, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"auto":true,"rules":[{"accountId":"a1","enabled":true,"start":"10:00","mode":"fixed"}]}`
	rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/checkin-config", body)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("failing env write: status=%d want 500 body=%s", rec.Code, rec.Body.String())
	}
	store, err := srv.Checkin.Rules()
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Rules) != 1 || store.Rules[0].Start != "08:00" {
		t.Fatalf("rules not rolled back after env failure: %+v", store.Rules)
	}
	if srv.Checkin.Auto() {
		t.Fatal("auto flag must not stay enabled after failed save")
	}
}

func TestAdminCheckinConfigConcurrentSyncDoesNotOverwriteSave(t *testing.T) {
	accts := make([]accounts.Account, 0, 24)
	rules := make([]checkin.Rule, 0, 24)
	for i := 0; i < 24; i++ {
		id := fmt.Sprintf("a%02d", i)
		accts = append(accts, checkinAccount(id))
		rules = append(rules, checkin.Rule{AccountID: id, Enabled: true, Start: "09:00", Mode: "fixed"})
	}
	srv, _, _ := checkinTestServer(t, accts)
	rawBody, err := json.Marshal(map[string]any{"auto": true, "rules": rules})
	if err != nil {
		t.Fatal(err)
	}
	body := string(rawBody)
	for round := 0; round < 30; round++ {
		if err := srv.Checkin.SetRules(checkin.Store{Rules: []checkin.Rule{}}); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan string, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			rec := doAdminGet(t, srv, "/direct-admin/api/checkin-config")
			if rec.Code != http.StatusOK {
				errs <- fmt.Sprintf("GET status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/checkin-config", body)
			if rec.Code != http.StatusOK {
				errs <- fmt.Sprintf("POST status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
		close(start)
		wg.Wait()
		close(errs)
		for msg := range errs {
			t.Fatalf("round %d: %s", round, msg)
		}
		store, err := srv.Checkin.Rules()
		if err != nil {
			t.Fatal(err)
		}
		if len(store.Rules) != len(rules) {
			t.Fatalf("round %d: rules=%d want %d", round, len(store.Rules), len(rules))
		}
		for _, rule := range store.Rules {
			if rule.AccountID == "a00" && (rule.Mode != "fixed" || rule.Start != "09:00") {
				t.Fatalf("round %d: auto-sync overwrote saved rule: %+v", round, rule)
			}
		}
	}
}

func TestAdminModelRoutesConcurrentPartialUpdates(t *testing.T) {
	srv := testServer(t, false, "", "")
	const rulesBody = `{"rules":[{"fromSite":"domestic","match":"gpt-5","site":"global","target":"glm-5","mode":"always"}]}`
	const titleBody = `{"titleRoute":{"enabled":true,"domestic":"hy4-flash-free"}}`
	for round := 0; round < 50; round++ {
		if err := srv.ModelRoutes.Write(modelroute.Store{Version: 1, Rules: []modelroute.Rule{}}); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan string, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/model-routes", rulesBody)
			if rec.Code != http.StatusOK {
				errs <- fmt.Sprintf("rules POST status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/model-routes", titleBody)
			if rec.Code != http.StatusOK {
				errs <- fmt.Sprintf("title POST status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
		close(start)
		wg.Wait()
		close(errs)
		for msg := range errs {
			t.Fatal(msg)
		}
		store, err := srv.ModelRoutes.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(store.Rules) != 1 {
			t.Fatalf("round %d: partial update lost rules: %+v", round, store)
		}
		if store.TitleRoute == nil || !store.TitleRoute.Enabled {
			t.Fatalf("round %d: partial update lost titleRoute: %+v", round, store)
		}
	}
}

func TestAdminCheckinLogMasksEgressCredentials(t *testing.T) {
	srv, logStore, _ := checkinTestServer(t, []accounts.Account{checkinAccount("a1")})
	if err := os.MkdirAll(logStore.Path()[0:strings.LastIndex(logStore.Path(), "/")], 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `{"version":1,"entries":[{"accountId":"a1","day":"2026-12-27","at":1700000000000,"ok":true,"egress":"socks5h://alice:supersecret@127.0.0.1:8080"}]}`
	if err := os.WriteFile(logStore.Path(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := doAdminGet(t, srv, "/direct-admin/api/checkin-log")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "supersecret") || strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("checkin-log leaked proxy credentials: %s", rec.Body.String())
	}
	var payload struct {
		Entries []checkin.Entry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Entries) != 1 || !strings.Contains(payload.Entries[0].Egress, "@127.0.0.1:8080") || strings.Contains(payload.Entries[0].Egress, "alice") {
		t.Fatalf("egress not redacted: %+v", payload.Entries)
	}
}

func TestRecordCheckinBatchMasksEgressCredentials(t *testing.T) {
	acct := checkinAccount("a1")
	acct.Proxy = "socks5h://bob:topsecret@127.0.0.1:9090"
	srv, logStore, _ := checkinTestServer(t, []accounts.Account{acct})
	srv.recordCheckinBatch(billing.CheckinBatchResult{Results: []billing.CheckinResult{{AccountID: "a1", OK: true}}})
	entries, err := logStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries=%d", len(entries))
	}
	if strings.Contains(entries[0].Egress, "topsecret") || strings.Contains(entries[0].Egress, "bob") || !strings.Contains(entries[0].Egress, "@127.0.0.1:9090") {
		t.Fatalf("recorded egress leaked credentials: %q", entries[0].Egress)
	}
}
