package billing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

// 上游 200 但缺 Accounts/资源字段时，绝不能把余额当成 0：调用方（冷却/刷新）
// 会把 0 写入账号池并触发 5 小时额度冷却，进而封锁整池。
func TestFetchAccountCreditsMissingAccountsReturnsError(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"missing nested Accounts", `{"code":0,"data":{"Response":{"Data":{}}}}`},
		{"missing data", `{"code":0,"data":{}}`},
		{"null Accounts", `{"code":0,"data":{"Response":{"Data":{"Accounts":null}}}}`},
		{"empty Accounts", `{"code":0,"data":{"Response":{"Data":{"Accounts":[]}}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
			client := provider.NewClient(config.Config{})
			client.HTTP = srv.Client()
			account := accounts.Account{ID: "a1", Site: "domestic", BearerToken: "tok"}
			usage, err := FetchAccountCredits(context.Background(), client, account, config.Config{})
			if err == nil {
				t.Fatalf("缺失资源字段必须返回明确错误，got usage=%+v", usage)
			}
			if usage.Credits.Remaining != nil && *usage.Credits.Remaining == 0 {
				t.Fatalf("不能返回 0 余额: %+v", usage.Credits)
			}
		})
	}
}

func TestFetchAccountCreditsPresentAccountsStillWorks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CapacityRemain":30,"CapacitySize":100,"CapacityUsed":70,"CapacityType":1,"PackageName":"Basic"}]}}}}`))
	}))
	defer srv.Close()
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
	client := provider.NewClient(config.Config{})
	client.HTTP = srv.Client()
	account := accounts.Account{ID: "a1", Site: "domestic", BearerToken: "tok"}
	usage, err := FetchAccountCredits(context.Background(), client, account, config.Config{})
	if err != nil {
		t.Fatalf("FetchAccountCredits: %v", err)
	}
	if usage.Credits.Remaining == nil || *usage.Credits.Remaining != 30 {
		t.Fatalf("remaining=%v want 30", usage.Credits.Remaining)
	}
}

// summarizeResourceAccounts 在没有任何有效套餐条目时只能表示未知（nil），
// 不能伪造 0 余额。
func TestSummarizeResourceAccountsEmptyIsUnknown(t *testing.T) {
	for _, items := range [][]any{nil, {}, {map[string]any{"unexpected": 1}}} {
		credits := summarizeResourceAccounts(items)
		if credits.Remaining != nil || credits.Total != nil || credits.Used != nil {
			t.Fatalf("empty resource items must stay unknown, got remaining=%v total=%v used=%v packages=%d",
				credits.Remaining, credits.Total, credits.Used, len(credits.Packages))
		}
	}
}

func TestFetchAccountCreditsPointPackagesEndToEnd(t *testing.T) {
	t.Run("point only returns zero credits without error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"Buddy AI体验版资源点包","CapacityUnit":"point","CapacityRemain":15000,"CapacitySize":15000}]}}}}`))
		}))
		defer srv.Close()
		t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
		client := provider.NewClient(config.Config{})
		client.HTTP = srv.Client()
		usage, err := FetchAccountCredits(context.Background(), client, accounts.Account{ID: "a1", Site: "domestic", BearerToken: "tok"}, config.Config{})
		if err != nil {
			t.Fatalf("FetchAccountCredits: %v", err)
		}
		if usage.Credits.Unlimited || usage.Credits.Remaining == nil || *usage.Credits.Remaining != 0 || len(usage.Credits.Packages) != 0 {
			t.Fatalf("unexpected credits: %+v", usage.Credits)
		}
	})

	t.Run("mixed credits and point skips point package", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"基础积分","CapacityUnit":"credits","CapacityRemain":500,"CapacitySize":500},{"PackageName":"资源点包","CapacityUnit":"point","CapacityRemain":15000,"CapacitySize":15000}]}}}}`))
		}))
		defer srv.Close()
		t.Setenv("CODEBUDDY_BILLING_BASE_URL", srv.URL)
		client := provider.NewClient(config.Config{})
		client.HTTP = srv.Client()
		usage, err := FetchAccountCredits(context.Background(), client, accounts.Account{ID: "a1", Site: "domestic", BearerToken: "tok"}, config.Config{})
		if err != nil {
			t.Fatalf("FetchAccountCredits: %v", err)
		}
		if usage.Credits.Remaining == nil || *usage.Credits.Remaining != 500 || len(usage.Credits.Packages) != 1 {
			t.Fatalf("unexpected credits: %+v", usage.Credits)
		}
	})
}
