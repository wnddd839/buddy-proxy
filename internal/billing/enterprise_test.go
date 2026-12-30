package billing

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

type enterpriseRecordedRequest struct {
	Path   string
	Method string
	Header http.Header
	Body   string
}

func newBillingTestClient(t *testing.T, srv *httptest.Server) (*provider.Client, *httptest.Server) {
	t.Helper()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
	client := provider.NewClient(config.Config{})
	client.HTTP = srv.Client()
	return client, srv
}

func enterpriseTestAccount() accounts.Account {
	return accounts.Account{
		ID:                 "ent-1",
		Label:              "企业账号",
		Site:               "domestic",
		Enabled:            true,
		BearerToken:        "ent-token",
		EnterpriseID:       " ent-1 ",
		TenantID:           "tenant-9",
		DepartmentFullName: "研发部",
		AuthStatus:         accounts.AuthStatus{UserID: "legacy-uid"},
		Profile: &profile.Profile{Identity: profile.Identity{
			UID:          "profile-uid",
			IsEnterprise: true,
			EnterpriseID: "ent-1",
		}},
	}
}

func TestEnterpriseUsageV2PathHeadersAndParsing(t *testing.T) {
	var mu sync.Mutex
	var requests []enterpriseRecordedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, enterpriseRecordedRequest{Path: r.URL.Path, Method: r.Method, Header: r.Header.Clone(), Body: strings.TrimSpace(string(raw))})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v2/billing/meter/get-enterprise-user-usage" {
			_, _ = w.Write([]byte(`{"code":0,"data":{"Data":{"credit":250,"limitNum":1000,"cycleEndTime":"2026-12-31T23:59:59+08:00"}}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	client := provider.NewClient(config.Config{})
	client.HTTP = srv.Client()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)

	usage, err := FetchAccountUsage(context.Background(), client, enterpriseTestAccount(), config.Config{})
	if err != nil {
		t.Fatalf("FetchAccountUsage: %v", err)
	}
	if !usage.Enterprise || !usage.OK || usage.Provider != "codebuddy" {
		t.Fatalf("usage meta=%+v", usage)
	}
	if usage.Endpoint != srv.URL+"/v2/billing/meter/get-enterprise-user-usage" {
		t.Fatalf("endpoint=%q", usage.Endpoint)
	}
	if usage.Notify != nil {
		t.Fatalf("enterprise usage must skip notify: %+v", usage.Notify)
	}
	c := usage.Credits
	if c.Remaining == nil || *c.Remaining != 750 || c.Total == nil || *c.Total != 1000 || c.Used == nil || *c.Used != 250 {
		t.Fatalf("credits=%+v rem=%v total=%v used=%v", c, c.Remaining, c.Total, c.Used)
	}
	if c.Unlimited || c.Percent == nil || *c.Percent != 25 {
		t.Fatalf("unlimited=%v percent=%v", c.Unlimited, c.Percent)
	}
	if c.PackageName != "企业积分" || len(c.Packages) != 1 || c.Packages[0].PackageName != "企业积分" {
		t.Fatalf("package=%+v packages=%+v", c.PackageName, c.Packages)
	}
	if c.CycleEndTime != "2026-12-31T23:59:59+08:00" || c.Packages[0].ExpiresAt <= 0 {
		t.Fatalf("cycle=%q expires=%d", c.CycleEndTime, c.Packages[0].ExpiresAt)
	}
	if got := QuotaStateFromUsage(usage, testTime2026()); got.ResetAt <= 0 {
		t.Fatalf("quota resetAt=%d", got.ResetAt)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("expected exactly one upstream request (no notify, no bare fallback), got %+v", requests)
	}
	req := requests[0]
	if req.Method != http.MethodPost || req.Path != "/v2/billing/meter/get-enterprise-user-usage" || req.Body != "{}" {
		t.Fatalf("request=%+v", req)
	}
	wantHeaders := map[string]string{
		"Authorization":     "Bearer ent-token",
		"Accept":            "application/json",
		"Content-Type":      "application/json",
		"X-Requested-With":  "XMLHttpRequest",
		"X-Enterprise-Id":   "ent-1",
		"X-Tenant-Id":       "tenant-9",
		"X-User-Id":         "profile-uid",
		"X-Department-Info": "研发部",
	}
	for key, want := range wantHeaders {
		if got := req.Header.Get(key); got != want {
			t.Fatalf("header %s=%q want %q", key, got, want)
		}
	}
}

func TestEnterpriseUsageFallbackToBarePathOn404Or405(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			var headers []http.Header
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				headers = append(headers, r.Header.Clone())
				mu.Unlock()
				if r.URL.Path == "/v2/billing/meter/get-enterprise-user-usage" {
					w.WriteHeader(status)
					return
				}
				if r.URL.Path == "/billing/meter/get-enterprise-user-usage" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"Data":{"used_num":40,"limit_num":100}}`))
					return
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()
			client := provider.NewClient(config.Config{})
			client.HTTP = srv.Client()
			t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)

			acct := accounts.Account{ID: "ent-1", Site: "domestic", BearerToken: "tok", EnterpriseID: "ent-1", AuthStatus: accounts.AuthStatus{UserID: "uid-1"}}
			usage, err := FetchAccountCredits(context.Background(), client, acct, config.Config{})
			if err != nil {
				t.Fatalf("FetchAccountCredits: %v", err)
			}
			if !usage.Enterprise || usage.Endpoint != srv.URL+"/billing/meter/get-enterprise-user-usage" {
				t.Fatalf("usage=%+v", usage)
			}
			if usage.Credits.Remaining == nil || *usage.Credits.Remaining != 60 || usage.Credits.Total == nil || *usage.Credits.Total != 100 || usage.Credits.Used == nil || *usage.Credits.Used != 40 {
				t.Fatalf("credits=%+v", usage.Credits)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(paths) != 2 || paths[0] != "/v2/billing/meter/get-enterprise-user-usage" || paths[1] != "/billing/meter/get-enterprise-user-usage" {
				t.Fatalf("paths=%v", paths)
			}
			if headers[1].Get("X-Tenant-Id") != "ent-1" || headers[1].Get("X-Enterprise-Id") != "ent-1" || headers[1].Get("X-User-Id") != "uid-1" {
				t.Fatalf("fallback headers=%v", headers[1])
			}
		})
	}
}

func TestEnterpriseUsageDoesNotRetryOtherPathOnAuthRateOrServerErrors(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"code":` + itoa(status) + `,"msg":"upstream rejected"}`))
			}))
			defer srv.Close()
			client := provider.NewClient(config.Config{})
			client.HTTP = srv.Client()
			t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
			acct := accounts.Account{ID: "ent-1", Site: "domestic", BearerToken: "tok", EnterpriseID: "ent-1", AuthStatus: accounts.AuthStatus{UserID: "uid-1"}}
			usage, err := FetchAccountCredits(context.Background(), client, acct, config.Config{})
			if err == nil {
				t.Fatalf("status %d must fail, got usage=%+v", status, usage)
			}
			if usage.Enterprise || usage.Credits.Remaining != nil || usage.Credits.Total != nil || usage.Credits.Used != nil {
				t.Fatalf("failed enterprise query must not invent credits: %+v", usage)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(paths) != 1 || paths[0] != "/v2/billing/meter/get-enterprise-user-usage" {
				t.Fatalf("status %d must not retry bare path, paths=%v", status, paths)
			}
		})
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func testTime2026() (out time.Time) {
	out, _ = time.Parse(time.RFC3339, "2026-12-28T00:00:00+08:00")
	return out
}

func TestEnterpriseUsageParsingVariants(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		remaining float64
		total     float64
		used      float64
		unlimited bool
		cycleEnd  string
	}{
		{"flat credit is used and limitNum is total", `{"credit":800,"limitNum":500}`, 0, 500, 800, false, ""},
		{"data envelope with limit -1 unlimited", `{"code":0,"data":{"credit":10,"limitNum":-1,"cycleResetTime":"2027-01-01 00:00:00"}}`, 0, -1, 10, true, "2027-01-01 00:00:00"},
		{"uppercase Data with snake_case and strings", `{"code":0,"Data":{"used_num":"30","limit_num":"200"}}`, 170, 200, 30, false, ""},
		{"double envelope data.Data", `{"code":0,"data":{"Data":{"credit":5,"limitNum":10}}}`, 5, 10, 5, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			client := provider.NewClient(config.Config{})
			client.HTTP = srv.Client()
			t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
			acct := accounts.Account{ID: "ent-1", Site: "domestic", BearerToken: "tok", EnterpriseID: "ent-1", AuthStatus: accounts.AuthStatus{UserID: "uid-1"}}
			usage, err := FetchAccountCredits(context.Background(), client, acct, config.Config{})
			if err != nil {
				t.Fatalf("FetchAccountCredits: %v", err)
			}
			c := usage.Credits
			if c.Remaining == nil || *c.Remaining != tc.remaining || c.Total == nil || *c.Total != tc.total || c.Used == nil || *c.Used != tc.used {
				t.Fatalf("credits=%+v rem=%v total=%v used=%v", c, c.Remaining, c.Total, c.Used)
			}
			if c.Unlimited != tc.unlimited {
				t.Fatalf("unlimited=%v want %v", c.Unlimited, tc.unlimited)
			}
			if c.PackageName != "企业积分" || len(c.Packages) != 1 || c.Packages[0].PackageName != "企业积分" {
				t.Fatalf("package=%q packages=%+v", c.PackageName, c.Packages)
			}
			if tc.unlimited {
				if c.Label != "不限量 / 不限量" || c.Display != "剩余 不限量 Credits" {
					t.Fatalf("unlimited labels=%q/%q", c.Label, c.Display)
				}
			}
			if c.CycleEndTime != tc.cycleEnd || c.Packages[0].CycleEndTime != tc.cycleEnd {
				t.Fatalf("cycle=%q pkg=%q want %q", c.CycleEndTime, c.Packages[0].CycleEndTime, tc.cycleEnd)
			}
			if tc.cycleEnd != "" && ParseBillingTimeMillis(c.CycleEndTime) == 0 {
				t.Fatalf("cycle end must be parseable: %q", c.CycleEndTime)
			}
		})
	}
}

func TestEnterpriseUsageMissingOrInvalidFieldsReturnsError(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"empty object", `{}`},
		{"empty data", `{"code":0,"data":{}}`},
		{"null data", `{"code":0,"data":null}`},
		{"missing limit", `{"code":0,"data":{"credit":10}}`},
		{"missing used", `{"code":0,"data":{"limitNum":100}}`},
		{"null used", `{"credit":null,"limitNum":100}`},
		{"invalid used", `{"credit":"abc","limitNum":100}`},
		{"business error code", `{"code":123,"msg":"企业不存在"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			client := provider.NewClient(config.Config{})
			client.HTTP = srv.Client()
			t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
			acct := accounts.Account{ID: "ent-1", Site: "domestic", BearerToken: "tok", EnterpriseID: "ent-1", AuthStatus: accounts.AuthStatus{UserID: "uid-1"}}
			usage, err := FetchAccountCredits(context.Background(), client, acct, config.Config{})
			if err == nil {
				t.Fatalf("missing/invalid fields must error, got usage=%+v", usage)
			}
			if usage.Enterprise {
				t.Fatalf("failed query must not be marked enterprise ok: %+v", usage)
			}
			if usage.Credits.Remaining != nil || usage.Credits.Total != nil || usage.Credits.Used != nil {
				t.Fatalf("missing fields must never become 0: %+v", usage.Credits)
			}
			if tc.name == "business error code" && (strings.Contains(err.Error(), "企业不存在") || !strings.Contains(err.Error(), "123")) {
				t.Fatalf("business error should surface stable code, not upstream msg: %v", err)
			}
		})
	}
}

func TestPersonalUsageKeepsConsumerPathAndNotify(t *testing.T) {
	for _, entID := range []string{"", "personal"} {
		t.Run("enterpriseId="+entID, func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/billing/meter/get-user-resource":
					_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CapacityRemain":30,"CapacitySize":100,"CapacityUsed":70,"CapacityType":1,"PackageName":"Basic"}]}}}}`))
				case "/v2/billing/meter/get-dosage-notify":
					_, _ = w.Write([]byte(`{"code":0,"data":{"dosageNotifyCode":1,"dosageNotifyZh":"接近额度"}}`))
				case "/v2/billing/meter/get-enterprise-user-usage", "/billing/meter/get-enterprise-user-usage":
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"code":500,"msg":"personal path must not call enterprise endpoint"}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			client := provider.NewClient(config.Config{})
			client.HTTP = srv.Client()
			t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
			acct := accounts.Account{
				ID: "p-1", Site: "global", BaseURL: srv.URL, BearerToken: "personal-token",
				EnterpriseID: entID, AuthStatus: accounts.AuthStatus{UserID: "uid-p"},
			}
			usage, err := FetchAccountUsage(context.Background(), client, acct, config.Config{})
			if err != nil {
				t.Fatalf("FetchAccountUsage: %v", err)
			}
			if usage.Enterprise {
				t.Fatalf("personal account must not be marked enterprise: %+v", usage)
			}
			if usage.Endpoint != srv.URL+"/billing/meter/get-user-resource" {
				t.Fatalf("endpoint=%q", usage.Endpoint)
			}
			if usage.Credits.Remaining == nil || *usage.Credits.Remaining != 30 || usage.Credits.PackageName != "Basic" {
				t.Fatalf("personal credits=%+v", usage.Credits)
			}
			if usage.Notify == nil || usage.Notify.DosageNotifyCode != 1 {
				t.Fatalf("personal notify must stay intact: %+v", usage.Notify)
			}
			mu.Lock()
			defer mu.Unlock()
			hasPersonal, hasNotify := false, false
			for _, path := range paths {
				if path == "/v2/billing/meter/get-enterprise-user-usage" || path == "/billing/meter/get-enterprise-user-usage" {
					t.Fatalf("personal account called enterprise endpoint: %v", paths)
				}
				if path == "/billing/meter/get-user-resource" {
					hasPersonal = true
				}
				if path == "/v2/billing/meter/get-dosage-notify" {
					hasNotify = true
				}
			}
			if !hasPersonal || !hasNotify {
				t.Fatalf("personal path/notify missing: %v", paths)
			}
		})
	}
}

func TestUsageResultEnterpriseJSONField(t *testing.T) {
	for _, tc := range []struct {
		name       string
		enterprise bool
		wantKey    bool
	}{
		{"enterprise usage exposes enterprise=true", true, true},
		{"personal usage omits enterprise", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(UsageResult{OK: true, Enterprise: tc.enterprise})
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantKey {
				if !strings.Contains(string(raw), `"enterprise":true`) {
					t.Fatalf("enterprise flag missing from JSON: %s", raw)
				}
			} else if strings.Contains(string(raw), `"enterprise"`) {
				t.Fatalf("personal JSON must omit enterprise: %s", raw)
			}
		})
	}
}

func TestEnterpriseCheckinSkipsWithoutUpstream(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"active":true,"today_checked_in":false}}`))
	}))
	defer srv.Close()
	client := provider.NewClient(config.Config{})
	client.HTTP = srv.Client()
	acct := enterpriseTestAccount()
	acct.APIEndpoint = srv.URL + "/v2/chat/completions"
	acct.Profile = nil
	acct.AuthStatus.UserID = "uid-1"

	if activity, endpoint, err := FetchCheckinActivity(context.Background(), client, acct, config.Config{}); err == nil || activity.Active || endpoint != "" {
		t.Fatalf("enterprise activity must skip: activity=%+v endpoint=%q err=%v", activity, endpoint, err)
	}
	result := DailyCheckinForAccount(context.Background(), client, acct, config.Config{})
	if result.OK || result.Supported || !strings.Contains(result.Message, "企业账号无消费者签到") {
		t.Fatalf("enterprise daily checkin=%+v", result)
	}
	if result.Endpoint != "" {
		t.Fatalf("enterprise checkin must not report an upstream endpoint: %q", result.Endpoint)
	}

	store := accounts.Store{Accounts: []accounts.Account{acct}}
	single, err := RunAccountCheckin(context.Background(), client, store, config.Config{}, acct.ID)
	if err != nil {
		t.Fatalf("RunAccountCheckin: %v", err)
	}
	if !single.OK || single.Summary.Total != 1 || single.Summary.Unsupported != 1 || single.Summary.Skipped != 0 || single.Summary.Failed != 0 || len(single.Results) != 1 {
		t.Fatalf("single enterprise batch=%+v", single)
	}
	if single.Results[0].Supported || !strings.Contains(single.Results[0].Message, "企业账号无消费者签到") {
		t.Fatalf("single enterprise result=%+v", single.Results[0])
	}

	pool := RunPoolCheckin(context.Background(), client, store, config.Config{}, "domestic")
	if !pool.OK || pool.Summary.Total != 1 || pool.Summary.Unsupported != 1 || pool.Summary.Failed != 0 || len(pool.Results) != 1 {
		t.Fatalf("pool enterprise batch=%+v", pool)
	}
	if pool.Results[0].Supported || !strings.Contains(pool.Results[0].Message, "企业账号无消费者签到") {
		t.Fatalf("pool enterprise result=%+v", pool.Results[0])
	}
	if calls.Load() != 0 {
		t.Fatalf("enterprise checkin must make zero upstream calls, got %d", calls.Load())
	}
}

func TestRunPoolCheckinSkipsEnterpriseWhilePersonalCheckinWorks(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/billing/meter/checkin-activity-status":
			_, _ = w.Write([]byte(`{"code":0,"data":{"active":true,"today_checked_in":false}}`))
		case "/v2/billing/meter/daily-checkin":
			_, _ = w.Write([]byte(`{"code":0,"data":{"credit":100}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := provider.NewClient(config.Config{})
	client.HTTP = srv.Client()

	personal := testCheckinAccountWithID(srv.URL, "domestic", "personal-1")
	personal.BearerToken = "personal-token"
	personal.Site = "global"
	enterprise := enterpriseTestAccount()
	enterprise.ID = "enterprise-1"
	enterprise.BearerToken = "enterprise-token"
	enterprise.Site = "global"
	enterprise.APIEndpoint = srv.URL + "/v2/chat/completions"
	enterprise.Profile = nil
	enterprise.AuthStatus.UserID = "enterprise-uid"
	store := accounts.Store{Accounts: []accounts.Account{personal, enterprise}}

	if eligible := eligibleCheckinAccounts(store, "global"); len(eligible) != 1 || eligible[0].ID != "personal-1" {
		t.Fatalf("eligible must exclude enterprise: %+v", eligible)
	}
	out := RunPoolCheckin(context.Background(), client, store, config.Config{}, "global")
	if !out.OK || out.Summary.Total != 2 || out.Summary.CheckedIn != 1 || out.Summary.Unsupported != 1 || out.Summary.Failed != 0 {
		t.Fatalf("summary=%+v results=%+v", out.Summary, out.Results)
	}
	if len(out.Results) != 2 {
		t.Fatalf("results=%+v", out.Results)
	}
	if !out.Results[0].OK || out.Results[0].AccountID != "personal-1" || out.Results[0].RewardCredits != 100 {
		t.Fatalf("personal result=%+v", out.Results[0])
	}
	if out.Results[1].AccountID != "enterprise-1" || out.Results[1].Supported || !strings.Contains(out.Results[1].Message, "企业账号无消费者签到") {
		t.Fatalf("enterprise result=%+v", out.Results[1])
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 {
		t.Fatalf("expected only two personal checkin calls, got paths=%v auths=%v", paths, auths)
	}
	for i, auth := range auths {
		if auth != "Bearer personal-token" {
			t.Fatalf("call %d used unexpected auth %q (paths=%v)", i, auth, paths)
		}
	}
}

func TestEnterpriseGrowthFunctionsMakeZeroUpstreamCalls(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	defer srv.Close()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
	client := provider.NewClient(config.Config{})
	client.HTTP = srv.Client()
	acct := enterpriseTestAccount()
	cfg := config.Config{Site: "domestic"}

	if _, err := FetchGrowthStreak(context.Background(), client, acct, cfg); err == nil || !strings.Contains(err.Error(), "企业账号") {
		t.Fatalf("streak err=%v", err)
	}
	if _, err := FetchGrowthToday(context.Background(), client, acct, cfg); err == nil || !strings.Contains(err.Error(), "企业账号") {
		t.Fatalf("today err=%v", err)
	}
	if _, err := RedeemGrowthTier(context.Background(), client, acct, cfg, "7d"); err == nil || !strings.Contains(err.Error(), "企业账号") {
		t.Fatalf("redeem err=%v", err)
	}
	act := ActivateGrowthToday(context.Background(), client, acct, cfg, DefaultGrowthACPModel("domestic"))
	if act.Status != "unsupported" || !strings.Contains(act.Reason, "企业账号") {
		t.Fatalf("activate=%+v", act)
	}
	if calls.Load() != 0 {
		t.Fatalf("enterprise growth must make zero upstream calls, got %d", calls.Load())
	}
}
