package accounts

import (
	"strings"
	"testing"
)

func TestSanitizeDisplayNameAndAccountDisplayFields(t *testing.T) {
	if got := SanitizeDisplayName("  张三  "); got != "张三" {
		t.Fatalf("trim = %q", got)
	}
	if got := SanitizeDisplayName("alice@example.com"); got != "" {
		t.Fatalf("email PII should be dropped: %q", got)
	}
	if got := SanitizeDisplayName("138 0013 0000"); got != "" {
		t.Fatalf("phone PII should be dropped: %q", got)
	}
	if got := SanitizeDisplayName("bad\nname"); got != "" {
		t.Fatalf("control char should be dropped: %q", got)
	}
	long := strings.Repeat("名", 120)
	if got := SanitizeDisplayName(long); len([]rune(got)) != 100 {
		t.Fatalf("long display name len = %d", len([]rune(got)))
	}
	acc := NormalizeAccount(Account{
		Label: "x", Site: "global", BearerToken: "tok",
		EnterpriseID: "personal", TenantID: "tenant-9", DepartmentFullName: "部门",
		DisplayName: " 张三 ", EnterpriseUserName: "alice@example.com",
	}, 1000)
	if acc.DisplayName != "张三" || acc.EnterpriseUserName != "" {
		t.Fatalf("display fields = %q/%q", acc.DisplayName, acc.EnterpriseUserName)
	}
	if acc.TenantID != "" || acc.DepartmentFullName != "" || acc.EnterpriseID != "" {
		t.Fatalf("personal enterprise fields leaked: ent=%q tenant=%q dept=%q", acc.EnterpriseID, acc.TenantID, acc.DepartmentFullName)
	}
	acc2 := NormalizeAccount(Account{Label: "y", Site: "global", BearerToken: "tok", DisplayName: long, EnterpriseUserName: "企业名"}, 1000)
	if len([]rune(acc2.DisplayName)) != 100 || acc2.EnterpriseUserName != "企业名" {
		t.Fatalf("normalize display fields = %d/%q", len([]rune(acc2.DisplayName)), acc2.EnterpriseUserName)
	}
}
