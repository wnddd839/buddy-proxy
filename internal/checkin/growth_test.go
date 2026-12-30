package checkin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func growthTestRunner(t *testing.T, dir string, store accounts.Store, redeem, activity bool) *Runner {
	t.Helper()
	pool := checkinTestPool(t, dir, store)
	file := Open(filepath.Join(dir, "proxy-checkin.json"))
	if err := file.Write(Store{Rules: []Rule{}}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{CheckinGrowthRedeem: redeem, CheckinGrowthActivity: activity}
	return NewRunner(file, OpenLog(filepath.Join(dir, "proxy-checkin-log.json")), pool, provider.NewClient(config.Config{}), nil, func() config.Config { return cfg })
}

func growthTestAccount(id, site, token string) accounts.Account {
	domain := "www.codebuddy.ai"
	if site == "domestic" {
		domain = "www.codebuddy.cn"
	}
	return accounts.Account{
		ID: id, Site: site, Domain: domain, Enabled: true, BearerToken: token,
		AuthStatus: accounts.AuthStatus{UserID: "u-" + id},
	}
}

func TestGrowthRedeemRetriesLockedAndSettlesAvailableTiers(t *testing.T) {
	oldPause := growthAccountPause
	growthAccountPause = 0
	defer func() { growthAccountPause = oldPause }()
	var streakCalls, redeemCalls atomic.Int64
	var available atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/v2/activity/growth/streak" || r.URL.Path == "/activity/growth/streak"):
			streakCalls.Add(1)
			status := "locked"
			if available.Load() {
				status = "available"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"streak":            map[string]any{"days": 7},
				"redemption_status": map[string]any{"tier_7d_status": status, "tier_14d_status": "locked", "tier_28d_status": "locked"},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/activity/growth/redeem":
			redeemCalls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["tier"] != "7d" || strings.TrimSpace(fmt.Sprint(body["client_token"])) == "" {
				t.Errorf("redeem body=%v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"credit_granted": 50, "energy_granted": 2}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", upstream.URL)

	dir := t.TempDir()
	r := growthTestRunner(t, dir, accounts.Store{Accounts: []accounts.Account{growthTestAccount("a1", "global", "tok-1")}}, true, false)
	now := time.Now()
	r.growthTick(t.Context(), now)
	if streakCalls.Load() != 1 || redeemCalls.Load() != 0 {
		t.Fatalf("locked tier tick: streak=%d redeem=%d", streakCalls.Load(), redeemCalls.Load())
	}
	available.Store(true)
	r.growthTick(t.Context(), now.Add(time.Minute))
	if streakCalls.Load() != 2 || redeemCalls.Load() != 1 {
		t.Fatalf("available tier tick: streak=%d redeem=%d", streakCalls.Load(), redeemCalls.Load())
	}
	r.growthTick(t.Context(), now.Add(2*time.Minute))
	if streakCalls.Load() != 2 || redeemCalls.Load() != 1 {
		t.Fatalf("settled account must not be retried: streak=%d redeem=%d", streakCalls.Load(), redeemCalls.Load())
	}
	state, err := r.readGrowthState()
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	st := state.Capabilities[growthCapRedeem]["global"]
	if st.Day == "" || st.ScopeSize != 1 || len(st.DoneAccountIDs) != 1 || st.DoneAccountIDs[0] != "a1" {
		t.Fatalf("growth state=%+v", st)
	}
}

func TestGrowthActivityActivatesAndSkipsAlreadyActive(t *testing.T) {
	oldPause := growthAccountPause
	growthAccountPause = 0
	defer func() { growthAccountPause = oldPause }()
	var activated1 atomic.Bool
	var conversations, heatmapCalls atomic.Int64
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/v2/activity/growth/heatmap" || r.URL.Path == "/activity/growth/heatmap"):
			heatmapCalls.Add(1)
			active := false
			score := 0
			if strings.Contains(r.Header.Get("Authorization"), "tok-2") || activated1.Load() {
				active = true
				score = 2
			}
			if strings.Contains(r.Header.Get("Authorization"), "tok-2") {
				score = 3
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"today": map[string]any{"date": "2026-12-27", "is_active": active, "score": score}}})
		case r.Method == http.MethodPost && r.URL.Path == "/console/as/conversations/":
			conversations.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"id": "conv-1", "session": map[string]any{"link": srv.URL + "/api/v1/acp", "token": "st", "sessionId": "sid"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/acp":
			w.Header().Set("Acp-Connection-Id", "conn-1")
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/acp":
			var rpc struct {
				ID int `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			if rpc.ID == 2 {
				activated1.Store(true)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(fmt.Sprintf("data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{}}\n\n", rpc.ID)))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/acp":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)

	dir := t.TempDir()
	store := accounts.Store{Accounts: []accounts.Account{
		growthTestAccount("a1", "global", "tok-1"),
		growthTestAccount("a2", "global", "tok-2"),
	}}
	r := growthTestRunner(t, dir, store, false, true)
	r.growthTick(t.Context(), time.Now())
	if conversations.Load() != 1 || !activated1.Load() {
		t.Fatalf("activity tick: conversations=%d activated=%v", conversations.Load(), activated1.Load())
	}
	state, err := r.readGrowthState()
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	st := state.Capabilities[growthCapActivity]["global"]
	if st.ScopeSize != 2 || len(st.DoneAccountIDs) != 2 {
		t.Fatalf("activity state=%+v", st)
	}
	before := heatmapCalls.Load()
	r.growthTick(t.Context(), time.Now().Add(time.Minute))
	if conversations.Load() != 1 || heatmapCalls.Load() != before {
		t.Fatalf("second tick should be no-op: conversations=%d heatmap %d->%d", conversations.Load(), before, heatmapCalls.Load())
	}
}
