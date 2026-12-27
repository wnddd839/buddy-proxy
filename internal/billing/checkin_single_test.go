package billing

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

func TestRunAccountCheckinSingleAccount(t *testing.T) {
	var calls []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/billing/meter/checkin-activity-status":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"active": true, "today_checked_in": false, "streak_days": 3, "today_credit": 100}})
		case "/v2/billing/meter/daily-checkin":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"credit": 100}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	acct := accounts.Account{ID: "a1", Site: "global", Enabled: true, BearerToken: "tok", AuthStatus: accounts.AuthStatus{UserID: "u1"}, APIEndpoint: upstream.URL + "/v2/chat/completions"}
	store := accounts.Store{Accounts: []accounts.Account{acct}}
	res, err := RunAccountCheckin(context.Background(), growthTestClient(), store, config.Config{}, "a1")
	if err != nil {
		t.Fatalf("RunAccountCheckin: %v", err)
	}
	if len(res.Results) != 1 || !res.Results[0].OK || res.Results[0].RewardCredits != 100 || !res.OK {
		t.Fatalf("result=%+v", res)
	}
	if len(calls) < 2 {
		t.Fatalf("expected activity + checkin calls, got %v", calls)
	}
	if _, err := RunAccountCheckin(context.Background(), growthTestClient(), store, config.Config{}, "missing"); !errors.Is(err, ErrCheckinAccountNotFound) {
		t.Fatalf("missing account err=%v", err)
	}
	disabled := acct
	disabled.ID = "a2"
	disabled.Enabled = false
	store.Accounts = append(store.Accounts, disabled)
	if _, err := RunAccountCheckin(context.Background(), growthTestClient(), store, config.Config{}, "a2"); !errors.Is(err, ErrCheckinAccountUnavailable) {
		t.Fatalf("disabled account err=%v", err)
	}
}
