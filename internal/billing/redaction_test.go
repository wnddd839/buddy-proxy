package billing

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func assertNoLeak(t *testing.T, text string, forbidden ...string) {
	t.Helper()
	for _, bad := range forbidden {
		if strings.Contains(text, bad) {
			t.Fatalf("leaked %q in %q", bad, text)
		}
	}
}

func TestBillingErrorsRedactUpstreamBodies(t *testing.T) {
	secretBody := `{"code":123,"msg":"SECRET-MSG user@example.com 13800130000 token-abc","error_description":"SECRET-DESC"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(secretBody))
	}))
	defer srv.Close()
	client := provider.NewClient(config.Config{})
	client.HTTP = srv.Client()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
	personal := accounts.Account{ID: "p1", Site: "global", BaseURL: srv.URL, BearerToken: "tok", AuthStatus: accounts.AuthStatus{UserID: "uid-p"}}
	if _, err := FetchAccountUsage(context.Background(), client, personal, config.Config{}); err == nil {
		t.Fatal("expected business error")
	} else {
		assertNoLeak(t, err.Error(), "SECRET-MSG", "SECRET-DESC", "user@example.com", "13800130000", "token-abc")
		if !strings.Contains(err.Error(), "123") {
			t.Fatalf("error should carry stable code: %v", err)
		}
	}
	enterprise := accounts.Account{ID: "e1", Site: "domestic", BaseURL: srv.URL, BearerToken: "tok", EnterpriseID: "ent-1", AuthStatus: accounts.AuthStatus{UserID: "uid-e"}}
	if _, err := FetchAccountCredits(context.Background(), client, enterprise, config.Config{}); err == nil {
		t.Fatal("expected enterprise business error")
	} else {
		assertNoLeak(t, err.Error(), "SECRET-MSG", "SECRET-DESC", "user@example.com", "13800130000", "token-abc")
		if !strings.Contains(err.Error(), "123") {
			t.Fatalf("enterprise error should carry stable code: %v", err)
		}
	}
	// HTTP error responses must not expose upstream body/message either.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"msg":"SECRET-HTTP user@example.com","error_description":"SECRET-DESC"}`))
	}))
	defer httpSrv.Close()
	tp := provider.NewClient(config.Config{})
	tp.HTTP = httpSrv.Client()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", httpSrv.URL)
	tpAcc := accounts.Account{ID: "p2", Site: "global", BaseURL: httpSrv.URL, BearerToken: "tok", AuthStatus: accounts.AuthStatus{UserID: "uid-p"}}
	if _, err := FetchAccountUsage(context.Background(), tp, tpAcc, config.Config{}); err == nil {
		t.Fatal("expected HTTP error")
	} else {
		assertNoLeak(t, err.Error(), "SECRET-HTTP", "SECRET-DESC", "user@example.com")
	}
}

func TestCheckinResultRedactsLabelAndMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":401,"msg":"SECRET-MSG user@example.com 13800130000 token-abc","error_description":"SECRET-DESC"}`))
	}))
	defer srv.Close()
	acct := accounts.Account{
		ID: "a1", Label: "alice@example.com", Site: "global", Enabled: true, BearerToken: "tok",
		APIEndpoint: srv.URL + "/v2/chat/completions",
		AuthStatus:  accounts.AuthStatus{UserID: "user@example.com"},
		Profile:     uidProfile("11111111-2222-3333-4444-555555555555"),
	}
	client := provider.NewClient(config.Config{})
	client.HTTP = srv.Client()
	res := DailyCheckinForAccount(t.Context(), client, acct, config.Config{})
	if res.OK || res.Supported != true {
		t.Fatalf("res=%+v", res)
	}
	assertNoLeak(t, res.Label, "alice@example.com")
	if res.Label != "a***@example.com" {
		t.Fatalf("label=%q want masked", res.Label)
	}
	assertNoLeak(t, res.Message, "SECRET-MSG", "SECRET-DESC", "user@example.com", "13800130000", "token-abc")
	raw, _ := json.Marshal(res)
	assertNoLeak(t, string(raw), "SECRET-MSG", "SECRET-DESC", "alice@example.com", "user@example.com", "13800130000", "token-abc")
}

func TestGrowthErrorsRedactUpstreamBodies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":456,"msg":"SECRET-MSG user@example.com token-abc","error":"SECRET-ERR"}`))
	}))
	defer srv.Close()
	client := provider.NewClient(config.Config{})
	client.HTTP = srv.Client()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
	acct := accounts.Account{ID: "g1", Site: "global", Domain: "www.codebuddy.ai", Enabled: true, BearerToken: "tok", Profile: uidProfile("11111111-2222-3333-4444-555555555555")}
	if _, err := FetchGrowthStreak(context.Background(), client, acct, config.Config{}); err == nil {
		t.Fatal("expected growth error")
	} else {
		assertNoLeak(t, err.Error(), "SECRET-MSG", "SECRET-ERR", "user@example.com", "token-abc")
	}
	if _, err := RedeemGrowthTier(context.Background(), client, acct, config.Config{}, "7d"); err == nil {
		t.Fatal("expected redeem error")
	} else {
		assertNoLeak(t, err.Error(), "SECRET-MSG", "SECRET-ERR", "user@example.com", "token-abc")
	}
}
