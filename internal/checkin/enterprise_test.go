package checkin

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestSyncDomesticRulesSkipsEnterpriseAccounts(t *testing.T) {
	dir := t.TempDir()
	pool := checkinTestPool(t, dir, accounts.Store{Accounts: []accounts.Account{
		{ID: "p1", Site: "domestic", Enabled: true, BearerToken: "tok"},
		{ID: "e1", Site: "domestic", Enabled: true, BearerToken: "tok", EnterpriseID: "ent-1"},
	}})
	file := Open(filepath.Join(dir, "proxy-checkin.json"))
	if err := file.Write(Store{Rules: []Rule{{AccountID: "e1", Enabled: true, Mode: "fixed", Start: "09:00"}}}); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(file, OpenLog(filepath.Join(dir, "log.json")), pool, provider.NewClient(config.Config{}), nil, func() config.Config { return config.Config{} })
	if err := r.SyncDomesticRules(); err != nil {
		t.Fatalf("SyncDomesticRules: %v", err)
	}
	store, err := file.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Rules) != 1 || store.Rules[0].AccountID != "p1" {
		t.Fatalf("enterprise account must not get an auto checkin rule: %+v", store.Rules)
	}
}

func TestRunnerDueSkipsEnterpriseWithoutUpstream(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"active":true,"today_checked_in":false,"credit":100}}`))
	}))
	defer upstream.Close()
	dir := t.TempDir()
	enterprise := accounts.Account{
		ID: "e1", Site: "domestic", Enabled: true, BearerToken: "tok", EnterpriseID: "ent-1",
		APIEndpoint: upstream.URL + "/v2/chat/completions", AuthStatus: accounts.AuthStatus{UserID: "uid-1"},
	}
	pool := checkinTestPool(t, dir, accounts.Store{Accounts: []accounts.Account{enterprise}})
	file := Open(filepath.Join(dir, "proxy-checkin.json"))
	if err := file.Write(Store{Rules: []Rule{{AccountID: "e1", Enabled: true, Mode: "fixed", Start: "09:00"}}}); err != nil {
		t.Fatal(err)
	}
	logStore := OpenLog(filepath.Join(dir, "log.json"))
	r := NewRunner(file, logStore, pool, provider.NewClient(config.Config{}), nil, func() config.Config {
		return config.Config{CheckinAuto: true}
	})
	now := time.Now().In(beijing)
	at := time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, beijing)
	r.due(t.Context(), at.Add(-time.Second), at.Add(time.Second))
	if calls.Load() != 0 {
		t.Fatalf("enterprise checkin rule must make zero upstream calls, got %d", calls.Load())
	}
	entries, err := logStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("enterprise checkin must not be logged as attempted: %+v", entries)
	}
}

func TestGrowthSkipsEnterpriseAccountsWithoutUpstream(t *testing.T) {
	oldPause := growthAccountPause
	growthAccountPause = 0
	defer func() { growthAccountPause = oldPause }()

	var mu sync.Mutex
	var auths []string
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/v2/activity/growth/streak" || r.URL.Path == "/activity/growth/streak"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"streak":{"days":1},"redemption_status":{"tier_7d_status":"locked","tier_14d_status":"locked","tier_28d_status":"locked"}}}`))
		case r.Method == http.MethodGet && (r.URL.Path == "/v2/activity/growth/heatmap" || r.URL.Path == "/activity/growth/heatmap"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"today":{"date":"2026-12-28","is_active":true,"score":2}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", upstream.URL)

	personal := growthTestAccount("p1", "global", "tok-personal")
	enterprise := growthTestAccount("e1", "global", "tok-enterprise")
	enterprise.EnterpriseID = "ent-1"
	enterprise.TenantID = "tenant-1"
	dir := t.TempDir()
	r := growthTestRunner(t, dir, accounts.Store{Accounts: []accounts.Account{personal, enterprise}}, true, true)
	r.growthTick(t.Context(), time.Now())

	mu.Lock()
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	if len(gotAuths) == 0 {
		t.Fatalf("personal growth requests missing")
	}
	for _, auth := range gotAuths {
		if strings.Contains(auth, "tok-enterprise") {
			t.Fatalf("enterprise account reached consumer growth upstream: auths=%v", gotAuths)
		}
	}
	state, err := r.readGrowthState()
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	for _, cap := range []string{growthCapRedeem, growthCapActivity} {
		st := state.Capabilities[cap]["global"]
		if st.ScopeSize != 1 {
			t.Fatalf("%s scope must exclude enterprise account: %+v", cap, st)
		}
	}

	// Only an enterprise account: growth must not touch the network at all.
	before := calls.Load()
	dir2 := t.TempDir()
	r2 := growthTestRunner(t, dir2, accounts.Store{Accounts: []accounts.Account{enterprise}}, true, true)
	r2.growthTick(t.Context(), time.Now())
	if calls.Load() != before {
		t.Fatalf("enterprise-only growth tick made %d upstream calls", calls.Load()-before)
	}
}
