package billing

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func uidProfile(uid string) *profile.Profile {
	return &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uid}}
}

func TestCheckinUsesProfileUIDAndNeverLegacyPII(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	cases := []struct {
		name       string
		account    accounts.Account
		wantHeader string
		wantOK     bool
		wantCalls  int
	}{
		{
			name: "profile-uid-wins-over-legacy-email",
			account: accounts.Account{ID: "a1", Site: "global", Enabled: true, BearerToken: "tok",
				AuthStatus: accounts.AuthStatus{UserID: "user@example.com", UserName: "13800130000"},
				Profile:    uidProfile(uid)},
			wantHeader: uid, wantOK: true, wantCalls: 2,
		},
		{
			name: "profile-uid-only",
			account: accounts.Account{ID: "a2", Site: "global", Enabled: true, BearerToken: "tok",
				Profile: uidProfile(uid)},
			wantHeader: uid, wantOK: true, wantCalls: 2,
		},
		{
			name: "legacy-pii-refused",
			account: accounts.Account{ID: "a3", Site: "global", Enabled: true, BearerToken: "tok",
				AuthStatus: accounts.AuthStatus{UserID: "13800130000", UserName: "user@example.com", UserNickname: "nick"}},
			wantHeader: "", wantOK: false, wantCalls: 0,
		},
		{
			name: "nickname-only-not-sent",
			account: accounts.Account{ID: "a4", Site: "global", Enabled: true, BearerToken: "tok",
				AuthStatus: accounts.AuthStatus{UserName: "nickname", UserNickname: "nick"}},
			wantHeader: "", wantOK: false, wantCalls: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			var calls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				calls++
				seen = append(seen, r.Header.Get("X-User-Id"))
				mu.Unlock()
				switch r.URL.Path {
				case "/v2/billing/meter/checkin-activity-status":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"active": true, "today_checked_in": false}})
				case "/v2/billing/meter/daily-checkin":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"credit": 100, "streak_days": 1}})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			acct := tc.account
			acct.APIEndpoint = srv.URL + "/v2/chat/completions"
			client := provider.NewClient(config.Config{})
			client.HTTP = srv.Client()
			res := DailyCheckinForAccount(t.Context(), client, acct, config.Config{})
			if res.OK != tc.wantOK {
				t.Fatalf("OK=%v want %v res=%+v", res.OK, tc.wantOK, res)
			}
			mu.Lock()
			gotCalls, gotSeen := calls, append([]string(nil), seen...)
			mu.Unlock()
			if gotCalls != tc.wantCalls {
				t.Fatalf("upstream calls=%d want %d", gotCalls, tc.wantCalls)
			}
			for _, h := range gotSeen {
				if tc.wantHeader != "" && h != tc.wantHeader {
					t.Fatalf("X-User-Id=%q want %q", h, tc.wantHeader)
				}
				for _, forbidden := range []string{"user@example.com", "13800130000", "nickname", "nick"} {
					if h == forbidden {
						t.Fatalf("sent PII/nickname X-User-Id=%q", h)
					}
				}
			}
		})
	}
}

func TestGrowthUsesProfileUIDAndNeverLegacyPII(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	cases := []struct {
		name       string
		account    accounts.Account
		wantHeader string
	}{
		{"profile-uid-wins", accounts.Account{ID: "g1", AuthStatus: accounts.AuthStatus{UserID: "user@example.com", UserName: "nick"}, Profile: uidProfile(uid)}, uid},
		{"profile-uid-only", accounts.Account{ID: "g2", Profile: uidProfile(uid)}, uid},
		{"legacy-pii-not-sent", accounts.Account{ID: "g3", AuthStatus: accounts.AuthStatus{UserID: "13800130000", UserName: "nick", UserNickname: "nick"}}, ""},
		{"nickname-only-not-sent", accounts.Account{ID: "g4", AuthStatus: accounts.AuthStatus{UserName: "nickname", UserNickname: "nick"}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var headers []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				headers = append(headers, r.Header.Get("X-User-Id"))
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"streak": map[string]any{"days": 1}}})
			}))
			defer upstream.Close()
			t.Setenv("CODEBUDDY_BILLING_BASE_URL", upstream.URL)
			acct := tc.account
			acct.Site = "global"
			acct.Domain = "www.codebuddy.ai"
			acct.Enabled = true
			acct.BearerToken = "tok"
			client := provider.NewClient(config.Config{})
			client.HTTP = upstream.Client()
			if _, err := FetchGrowthStreak(context.Background(), client, acct, config.Config{Site: "global"}); err != nil {
				t.Fatalf("FetchGrowthStreak: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(headers) == 0 {
				t.Fatal("no growth request captured")
			}
			for _, h := range headers {
				if h != tc.wantHeader {
					t.Fatalf("X-User-Id=%q want %q", h, tc.wantHeader)
				}
			}
		})
	}
}

func TestPersonalNotifyUsesProfileUIDAndNeverLegacyPII(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	cases := []struct {
		name       string
		account    accounts.Account
		wantHeader string
	}{
		{"profile-uid-wins", accounts.Account{ID: "n1", Site: "global", BearerToken: "tok", AuthStatus: accounts.AuthStatus{UserID: "user@example.com", UserName: "nick"}, Profile: uidProfile(uid)}, uid},
		{"profile-uid-only", accounts.Account{ID: "n2", Site: "global", BearerToken: "tok", Profile: uidProfile(uid)}, uid},
		{"legacy-pii-never-sent", accounts.Account{ID: "n3", Site: "global", BearerToken: "tok", AuthStatus: accounts.AuthStatus{UserID: "13800130000", UserName: "user@example.com", UserNickname: "nick"}}, "anonymous"},
		{"nickname-only-never-sent", accounts.Account{ID: "n4", Site: "global", BearerToken: "tok", AuthStatus: accounts.AuthStatus{UserName: "nickname", UserNickname: "nick"}}, "anonymous"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var notifyHeaders []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/billing/meter/get-user-resource":
					_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CapacityRemain":30,"CapacitySize":100,"CapacityUsed":70,"CapacityType":1,"PackageName":"Basic"}]}}}}`))
				case "/v2/billing/meter/get-dosage-notify":
					mu.Lock()
					notifyHeaders = append(notifyHeaders, r.Header.Get("X-User-Id"))
					mu.Unlock()
					_, _ = w.Write([]byte(`{"code":0,"data":{"dosageNotifyCode":1,"dosageNotifyZh":"接近额度"}}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			client := provider.NewClient(config.Config{})
			client.HTTP = srv.Client()
			t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
			acct := tc.account
			acct.BaseURL = srv.URL
			if _, err := FetchAccountUsage(context.Background(), client, acct, config.Config{}); err != nil {
				t.Fatalf("FetchAccountUsage: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(notifyHeaders) == 0 {
				t.Fatal("notify request missing")
			}
			for _, h := range notifyHeaders {
				if h != tc.wantHeader {
					t.Fatalf("notify X-User-Id=%q want %q", h, tc.wantHeader)
				}
			}
		})
	}
}
