package billing

import (
	"testing"
)

func TestOfficialUsageAndBillingBaseURL(t *testing.T) {
	if got := OfficialUsageURL("domestic"); got != "https://www.codebuddy.cn/profile/plan" {
		t.Fatalf("domestic usage=%q", got)
	}
	if got := OfficialUsageURL("global"); got != "https://www.codebuddy.ai/profile/plan" {
		t.Fatalf("global usage=%q", got)
	}
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", "")
	if got := BillingBaseURL("domestic"); got != "https://www.codebuddy.cn" {
		t.Fatalf("domestic billing=%q", got)
	}
	t.Setenv("CODEBUDDY_BILLING_BASE_URL", "https://billing.example/")
	if got := BillingBaseURL("domestic"); got != "https://billing.example" {
		t.Fatalf("override billing=%q", got)
	}
}

func TestMapDosageNotify(t *testing.T) {
	n := mapDosageNotify(map[string]any{"dosageNotifyCode": float64(0)})
	if n.Level != "ok" || n.DosageNotifyCode != 0 {
		t.Fatalf("notify=%+v", n)
	}
	n = mapDosageNotify(map[string]any{"dosageNotifyCode": float64(3)})
	if n.Level != "bad" {
		t.Fatalf("exhausted=%+v", n)
	}
	n = mapDosageNotify(map[string]any{"dosageNotifyCode": float64(99), "dosageNotifyZh": "自定义"})
	if n.Level != "warn" || n.DosageNotifyZh != "自定义" {
		t.Fatalf("custom=%+v", n)
	}
}

func TestSummarizeResourceAccounts(t *testing.T) {
	credits := summarizeResourceAccounts([]any{
		map[string]any{
			"CapacityRemain": float64(30),
			"CapacitySize":   float64(100),
			"CapacityUsed":   float64(70),
			"CapacityType":   float64(1),
			"PackageName":    "Basic",
			"OriginUnit":     "credits",
		},
	})
	if credits.Remaining == nil || *credits.Remaining != 30 {
		t.Fatalf("remaining=%v", credits.Remaining)
	}
	if credits.Total == nil || *credits.Total != 100 {
		t.Fatalf("total=%v", credits.Total)
	}
	if len(credits.Packages) != 1 {
		t.Fatalf("packages=%d", len(credits.Packages))
	}
}

func TestSummarizeResourceAccountsSkipsPointPackages(t *testing.T) {
	credits := summarizeResourceAccounts([]any{
		map[string]any{"PackageName": "基础积分", "CapacityUnit": "credits", "CapacityRemain": float64(500), "CapacitySize": float64(500)},
		map[string]any{"PackageName": "Buddy AI体验版资源点包", "CapacityUnit": "point", "CapacityRemain": float64(15000), "CapacitySize": float64(15000)},
		map[string]any{"PackageName": "奖励积分", "CapacityUnit": "credits", "CapacityRemain": float64(1500), "CapacitySize": float64(1500)},
		map[string]any{"PackageName": "赠送积分", "CapacityUnit": "credits", "CapacityRemain": float64(100), "CapacitySize": float64(100)},
	})
	if credits.Remaining == nil || *credits.Remaining != 2100 {
		t.Fatalf("remaining=%v", credits.Remaining)
	}
	if credits.Total == nil || *credits.Total != 2100 {
		t.Fatalf("total=%v", credits.Total)
	}
	if len(credits.Packages) != 3 {
		t.Fatalf("packages=%d", len(credits.Packages))
	}
	for _, pkg := range credits.Packages {
		if pkg.Unit != "credits" {
			t.Fatalf("non-credit package leaked: %+v", pkg)
		}
	}
}

func TestSummarizeResourceAccountsLegacyUnitDefaultsToCredits(t *testing.T) {
	credits := summarizeResourceAccounts([]any{
		map[string]any{"CapacityRemain": float64(42), "CapacitySize": float64(100)},
	})
	if credits.Remaining == nil || *credits.Remaining != 42 || len(credits.Packages) != 1 {
		t.Fatalf("legacy package not counted: %+v", credits)
	}
	if credits.Packages[0].Unit != "credits" {
		t.Fatalf("unit=%q", credits.Packages[0].Unit)
	}
}

func TestSummarizeResourceAccountsOnlyPointPackages(t *testing.T) {
	credits := summarizeResourceAccounts([]any{
		map[string]any{"CapacityUnit": "point", "CapacityRemain": float64(-1), "CapacitySize": float64(-1)},
	})
	if credits.Unlimited {
		t.Fatal("point package must not mark credits unlimited")
	}
	if credits.Remaining == nil || *credits.Remaining != 0 || credits.Total == nil || *credits.Total != 0 {
		t.Fatalf("remaining=%v total=%v", credits.Remaining, credits.Total)
	}
	if len(credits.Packages) != 0 {
		t.Fatalf("packages=%d", len(credits.Packages))
	}
}

func TestIsCreditResourceUnitVariants(t *testing.T) {
	cases := []struct {
		name   string
		item   map[string]any
		credit bool
	}{
		{"credits", map[string]any{"CapacityUnit": "credits"}, true},
		{"uppercase and spaces", map[string]any{"CapacityUnit": " Credits "}, true},
		{"origin fallback", map[string]any{"OriginUnit": "credits"}, true},
		{"missing unit", map[string]any{}, true},
		{"explicit nil", map[string]any{"CapacityUnit": nil}, true},
		{"empty capacity unit falls back to origin point", map[string]any{"CapacityUnit": " ", "OriginUnit": "point"}, false},
		{"empty capacity unit falls back to origin credits", map[string]any{"CapacityUnit": "", "OriginUnit": "credits"}, true},
		{"explicit nil falls back to origin point", map[string]any{"CapacityUnit": nil, "OriginUnit": "point"}, false},
		{"point", map[string]any{"CapacityUnit": "point"}, false},
		{"point wins over origin", map[string]any{"CapacityUnit": "point", "OriginUnit": "credits"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCreditResource(tc.item); got != tc.credit {
				t.Fatalf("isCreditResource=%v want %v", got, tc.credit)
			}
		})
	}
}

func TestFormatNumber(t *testing.T) {
	if got := formatNumber(12); got != "12" {
		t.Fatalf("int=%q", got)
	}
	if got := formatNumber(12.5); got != "12.5" {
		t.Fatalf("float=%q", got)
	}
}
