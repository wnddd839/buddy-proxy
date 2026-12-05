package gateway

import (
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/freeguard"
	"github.com/wnddd839/codebuddy-proxy/internal/models"
)

// 管理台标注：free / revoked / 空（一直收费），以及下线单独列出。
func TestAnnotateFreeStatusAndFreeGone(t *testing.T) {
	zero, paid := 0.0, 0.03
	svc := &Service{freeGuard: freeguard.New()}

	svc.observeFreeCatalog("global", []models.Model{
		{ModelID: "still-free", CreditMultiplier: &zero},
		{ModelID: "now-paid", CreditMultiplier: &zero},
		{ModelID: "always-paid", CreditMultiplier: &paid},
		{ModelID: "vanished", CreditMultiplier: &zero},
	})
	svc.observeFreeCatalog("global", []models.Model{
		{ModelID: "still-free", CreditMultiplier: &zero},
		{ModelID: "now-paid", CreditMultiplier: &paid},
		{ModelID: "always-paid", CreditMultiplier: &paid},
	})

	src := []models.Model{
		{ModelID: "still-free"},
		{ModelID: "now-paid"},
		{ModelID: "always-paid"},
	}
	annotated := svc.annotateFreeStatus("global", models.ListResult{Models: src})

	want := map[string]string{
		"still-free":  "free",
		"now-paid":    "revoked",
		"always-paid": "",
	}
	for _, m := range annotated.Models {
		if got := m.FreeStatus; got != want[m.ModelID] {
			t.Fatalf("%s 标注应为 %q，实际 %q", m.ModelID, want[m.ModelID], got)
		}
	}
	// 标注必须返回副本，不能污染调用方切片（缓存里存的是原始编目）。
	if src[0].FreeStatus != "" {
		t.Fatalf("原始切片被改写: %+v", src[0])
	}

	gone := svc.FreeGone("global")
	if len(gone) != 1 || gone[0].ModelID != "vanished" {
		t.Fatalf("下线模型应单独列出，实际 %+v", gone)
	}
	if gone[0].Status != freeguard.StatusGone {
		t.Fatalf("状态应为 gone，实际 %q", gone[0].Status)
	}
}

// 没有 freeGuard 时必须是安全空实现。
func TestAnnotateFreeStatusNilGuard(t *testing.T) {
	svc := &Service{}
	listed := models.ListResult{Models: []models.Model{{ModelID: "m"}}}
	out := svc.annotateFreeStatus("global", listed)
	if len(out.Models) != 1 || out.Models[0].FreeStatus != "" {
		t.Fatalf("nil freeGuard 应原样返回: %+v", out)
	}
	if got := svc.FreeGone("global"); got != nil {
		t.Fatalf("nil freeGuard 的 FreeGone 应为 nil，实际 %+v", got)
	}
}
