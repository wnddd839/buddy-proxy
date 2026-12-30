package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func growthTestClient() *provider.Client { return provider.NewClient(config.Config{}) }

func growthTestAccount(site string) accounts.Account {
	return accounts.Account{
		ID:          "a1",
		Site:        site,
		Domain:      map[string]string{"global": "www.codebuddy.ai", "domestic": "www.codebuddy.cn"}[site],
		Enabled:     true,
		BearerToken: "token-1",
		AuthStatus:  accounts.AuthStatus{UserID: "user-1"},
	}
}

func TestFetchGrowthStreakAndRedeemTiers(t *testing.T) {
	var mu sync.Mutex
	var tokens []string
	var tiers []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v2/activity/growth/streak":
			if r.Header.Get("Authorization") != "Bearer token-1" {
				t.Errorf("Authorization=%q", r.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"streak":            map[string]any{"days": 7, "next_tier": "14d", "next_tier_remaining": 7},
				"redemption_status": map[string]any{"tier_7d_status": "available", "tier_14d_status": "locked", "tier_28d_status": "available"},
				"makeup_cards":      map[string]any{"balance": 2},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/activity/growth/redeem":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode redeem body: %v", err)
			}
			tier := strings.TrimSpace(body["tier"].(string))
			token := strings.TrimSpace(body["client_token"].(string))
			if token == "" {
				t.Error("redeem must carry client_token")
			}
			mu.Lock()
			tiers = append(tiers, tier)
			tokens = append(tokens, token)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"credit_granted": 42, "energy_granted": 2}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", upstream.URL)

	acct := growthTestAccount("global")
	cfg := config.Config{Site: "global"}
	streak, err := FetchGrowthStreak(context.Background(), growthTestClient(), acct, cfg)
	if err != nil {
		t.Fatalf("FetchGrowthStreak: %v", err)
	}
	if streak.Days != 7 || len(streak.AvailableTiers) != 2 || streak.AvailableTiers[0] != "7d" || streak.AvailableTiers[1] != "28d" {
		t.Fatalf("streak=%+v", streak)
	}
	if streak.MakeupCardBalance != 2 {
		t.Fatalf("makeup=%d", streak.MakeupCardBalance)
	}

	r1, err := RedeemGrowthTier(context.Background(), growthTestClient(), acct, cfg, "7d")
	if err != nil {
		t.Fatalf("RedeemGrowthTier: %v", err)
	}
	if r1.Credit != 42 || r1.Energy != 2 || r1.Tier != "7d" {
		t.Fatalf("redeem=%+v", r1)
	}
	if _, err := RedeemGrowthTier(context.Background(), growthTestClient(), acct, cfg, "28d"); err != nil {
		t.Fatalf("second redeem: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tokens) != 2 || tokens[0] == tokens[1] {
		t.Fatalf("client_token must be present and distinct: %v", tokens)
	}
	if len(tiers) != 2 || tiers[0] != "7d" || tiers[1] != "28d" {
		t.Fatalf("tiers=%v", tiers)
	}
}

func TestFetchGrowthStreakBareFallback(t *testing.T) {
	var v2Calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v2/activity/growth/streak" {
			v2Calls.Add(1)
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/activity/growth/streak" {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"streak": map[string]any{"days": 1}}})
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", upstream.URL)
	streak, err := FetchGrowthStreak(context.Background(), growthTestClient(), growthTestAccount("global"), config.Config{})
	if err != nil || streak.Days != 1 || v2Calls.Load() != 1 {
		t.Fatalf("streak=%+v err=%v v2calls=%d", streak, err, v2Calls.Load())
	}
}

func TestActivateGrowthTodayACPSessionFlow(t *testing.T) {
	oldAttempts, oldInterval := growthVerifyAttempts, growthVerifyInterval
	growthVerifyAttempts, growthVerifyInterval = 2, 5*time.Millisecond
	defer func() { growthVerifyAttempts, growthVerifyInterval = oldAttempts, oldInterval }()

	var activated atomic.Bool
	var conversations atomic.Int64
	var acpGets, acpPosts, acpDeletes atomic.Int64
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v2/activity/growth/heatmap":
			if r.Header.Get("X-Domain") != "www.codebuddy.ai" {
				t.Errorf("growth heatmap X-Domain=%q", r.Header.Get("X-Domain"))
			}
			active := activated.Load()
			score := 0
			if active {
				score = 2
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"today": map[string]any{
				"date": "2026-12-27", "is_active": active, "score": score,
			}}})
		case r.Method == http.MethodPost && r.URL.Path == "/console/as/conversations/":
			conversations.Add(1)
			if r.Header.Get("X-CodeBuddy-Request") != "1" || r.Header.Get("X-Client-Platform") != "web" || r.Header.Get("Authorization") != "Bearer token-1" {
				t.Errorf("console headers mismatch: req=%q platform=%q auth=%q", r.Header.Get("X-CodeBuddy-Request"), r.Header.Get("X-Client-Platform"), r.Header.Get("Authorization"))
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["model"] != "deepseek-v4.1-flash" || body["prompt"] != "你好" {
				t.Errorf("console body=%v", body)
			}
			if _, ok := body["plugins"]; !ok {
				t.Error("console body should include empty plugins on first attempt")
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"id":      "conv-1",
				"session": map[string]any{"link": srv.URL + "/api/v1/acp", "token": "session-token", "sessionId": "sess-1"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/acp":
			acpGets.Add(1)
			if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") || r.Header.Get("Authorization") != "Bearer session-token" {
				t.Errorf("ACP SSE headers Accept=%q Auth=%q", r.Header.Get("Accept"), r.Header.Get("Authorization"))
			}
			w.Header().Set("Acp-Connection-Id", "conn-123")
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/acp":
			acpPosts.Add(1)
			if r.Header.Get("Acp-Connection-Id") != "conn-123" {
				t.Errorf("ACP RPC connection header=%q", r.Header.Get("Acp-Connection-Id"))
			}
			var rpc struct {
				JSONRPC string         `json:"jsonrpc"`
				ID      int            `json:"id"`
				Method  string         `json:"method"`
				Params  map[string]any `json:"params"`
			}
			if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
				t.Errorf("decode rpc: %v", err)
			}
			if rpc.ID == 2 {
				if rpc.Method != "session/prompt" || rpc.Params["sessionId"] != "sess-1" {
					t.Errorf("prompt rpc=%+v", rpc)
				}
				activated.Store(true)
			}
			if rpc.ID == 1 && rpc.Method != "initialize" {
				t.Errorf("initialize rpc=%+v", rpc)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			respID := 2
			if rpc.ID == 1 {
				respID = 1
			}
			_, _ = w.Write([]byte(fmt.Sprintf("data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{}}\n\n", respID)))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/acp":
			acpDeletes.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)

	acct := growthTestAccount("global")
	cfg := config.Config{Site: "global"}
	res := ActivateGrowthToday(context.Background(), growthTestClient(), acct, cfg, DefaultGrowthACPModel("global"))
	if res.Status != "activated" || res.Score != 2 || res.ConversationID != "conv-1" {
		t.Fatalf("activate result=%+v", res)
	}
	if acpGets.Load() != 1 || acpPosts.Load() != 2 || acpDeletes.Load() != 1 || conversations.Load() != 1 {
		t.Fatalf("calls: get=%d post=%d del=%d conv=%d", acpGets.Load(), acpPosts.Load(), acpDeletes.Load(), conversations.Load())
	}
	again := ActivateGrowthToday(context.Background(), growthTestClient(), acct, cfg, DefaultGrowthACPModel("global"))
	if again.Status != "already-active" {
		t.Fatalf("second activate result=%+v", again)
	}
	if conversations.Load() != 1 {
		t.Fatalf("already-active account must not start a new console conversation")
	}
}

func TestActivateGrowthMissingConnectionHeaderFails(t *testing.T) {
	oldAttempts, oldInterval := growthVerifyAttempts, growthVerifyInterval
	growthVerifyAttempts, growthVerifyInterval = 1, time.Millisecond
	defer func() { growthVerifyAttempts, growthVerifyInterval = oldAttempts, oldInterval }()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/activity/growth/heatmap":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"today": map[string]any{"is_active": false, "score": 0}}})
		case r.URL.Path == "/console/as/conversations/":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "c1", "session": map[string]any{"link": srv.URL + "/acp", "token": "t", "sessionId": "s"}}})
		case r.URL.Path == "/acp" && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusOK) // 故意缺少 acp-connection-id
		case r.URL.Path == "/acp" && r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
	res := ActivateGrowthToday(context.Background(), growthTestClient(), growthTestAccount("global"), config.Config{}, "deepseek-v4.1-flash")
	if res.Status != "failed" || !strings.Contains(res.Reason, "acp-connection-id") {
		t.Fatalf("result=%+v", res)
	}
}
