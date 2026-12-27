package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/billing"
)

func globalCheckinAccount(id string) accounts.Account {
	a := checkinAccount(id)
	a.Site = "global"
	return a
}

func TestCheckinConfigAutoAddsDomesticRuleAndIgnoresGlobal(t *testing.T) {
	srv, _, _ := checkinTestServer(t, []accounts.Account{checkinAccount("a1"), globalCheckinAccount("g1")})
	rec := doAdminGet(t, srv, "/direct-admin/api/checkin-config")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Rules []struct {
			AccountID string `json:"accountId"`
			Enabled   bool   `json:"enabled"`
			Mode      string `json:"mode"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Rules) != 1 || body.Rules[0].AccountID != "a1" || !body.Rules[0].Enabled || body.Rules[0].Mode != "human" {
		t.Fatalf("rules=%+v", body.Rules)
	}
	persisted, err := srv.Checkin.Rules()
	if err != nil || len(persisted.Rules) != 1 || persisted.Rules[0].AccountID != "a1" {
		t.Fatalf("persisted=%+v err=%v", persisted.Rules, err)
	}
}

func TestAccountSummarySyncAddsDomesticRule(t *testing.T) {
	srv, _, _ := checkinTestServer(t, []accounts.Account{checkinAccount("a1"), globalCheckinAccount("g1")})
	rec := doAdminGet(t, srv, "/direct-admin/api/codebuddy/accounts")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	persisted, err := srv.Checkin.Rules()
	if err != nil || len(persisted.Rules) != 1 || persisted.Rules[0].AccountID != "a1" || !persisted.Rules[0].Enabled {
		t.Fatalf("persisted=%+v err=%v", persisted.Rules, err)
	}
}

type singleCheckinStubTransport func(*http.Request) (*http.Response, error)

func (f singleCheckinStubTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestManualSingleAccountCheckinEndpoint(t *testing.T) {
	srv, logStore, _ := checkinTestServer(t, []accounts.Account{checkinAccount("a1"), globalCheckinAccount("g1")})
	srv.Svc.Provider.HTTP = &http.Client{Transport: singleCheckinStubTransport(func(req *http.Request) (*http.Response, error) {
		body := `{"code":0,"data":{"active":true,"today_checked_in":false,"streak_days":2,"today_credit":100}}`
		if strings.Contains(req.URL.Path, "daily-checkin") {
			body = `{"code":0,"data":{"credit":100}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	for _, id := range []string{"a1", "g1"} {
		rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/checkin", fmt.Sprintf(`{"accountId":%q}`, id))
		if rec.Code != http.StatusOK {
			t.Fatalf("single checkin %s: status=%d body=%s", id, rec.Code, rec.Body.String())
		}
		var res billing.CheckinBatchResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		if len(res.Results) != 1 || res.Results[0].AccountID != id || !res.Results[0].OK || res.Results[0].RewardCredits != 100 {
			t.Fatalf("single %s result=%+v", id, res)
		}
		entries, _ := logStore.Read()
		found := false
		for _, e := range entries {
			if e.AccountID == id && e.OK {
				found = true
			}
		}
		if !found {
			t.Fatalf("single %s not recorded in log: %+v", id, entries)
		}
	}
	rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/checkin", `{"accountId":"missing"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing account status=%d body=%s", rec.Code, rec.Body.String())
	}
}
