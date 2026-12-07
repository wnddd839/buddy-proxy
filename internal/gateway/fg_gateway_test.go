package gateway

import (
	"errors"
	"net/http"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/freeguard"
)

func ptrF(v float64) *float64 { return &v }

// seedFreeGuard 直接往 freeguard 里灌一份「上一轮编目」。
func seedFreeGuard(t *testing.T, svc *Service, site string, ms ...freeguard.Model) {
	t.Helper()
	if svc.freeGuard == nil {
		t.Fatalf("freeGuard 未初始化")
	}
	svc.freeGuard.Observe(site, ms)
}

// 曾经免费，现在收费 → 必须阻断，且不能真的打到上游。
func TestFreeGuardBlocksRevoked(t *testing.T) {
	var hits int
	transport := &headerCapturingTransport{onChat: func(*http.Request) { hits++ }}
	svc, _, _ := newConversationTestService(t, transport)

	seedFreeGuard(t, svc, "domestic", freeguard.Model{ModelID: "m-free", CreditMultiplier: ptrF(0)})
	seedFreeGuard(t, svc, "domestic", freeguard.Model{ModelID: "m-free", CreditMultiplier: ptrF(0.03)})

	_, err := svc.CompleteFromPool(t.Context(), CompleteOptions{
		Model:    "m-free",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	})
	if !errors.Is(err, freeguard.ErrFreeRevoked) {
		t.Fatalf("应阻断并返回 ErrFreeRevoked，实际 %v", err)
	}
	if hits != 0 {
		t.Fatalf("阻断后不应调用上游，实际 %d 次", hits)
	}
}

// 曾经免费，现在从编目消失 → 阻断。
func TestFreeGuardBlocksGone(t *testing.T) {
	transport := &headerCapturingTransport{}
	svc, _, _ := newConversationTestService(t, transport)

	seedFreeGuard(t, svc, "domestic", freeguard.Model{ModelID: "m-gone", CreditMultiplier: ptrF(0)})
	seedFreeGuard(t, svc, "domestic") // 空编目 → 下线

	if _, err := svc.CompleteFromPool(t.Context(), CompleteOptions{
		Model:    "m-gone",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	}); !errors.Is(err, freeguard.ErrFreeRevoked) {
		t.Fatalf("下线应阻断，实际 %v", err)
	}
}

// 从未观测过的模型必须放行（未知 ≠ 撤销）。
func TestFreeGuardAllowsUnknownModel(t *testing.T) {
	var hits int
	transport := &headerCapturingTransport{onChat: func(*http.Request) { hits++ }}
	svc, _, _ := newConversationTestService(t, transport)

	if _, err := svc.CompleteFromPool(t.Context(), CompleteOptions{
		Model:    "never-seen",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	}); err != nil {
		t.Fatalf("未知模型必须放行，实际 %v", err)
	}
	if hits == 0 {
		t.Fatal("未知模型应真的打到上游")
	}
}

// 恢复免费 → 阻断必须自动解除。
func TestFreeGuardAllowsRestored(t *testing.T) {
	var hits int
	transport := &headerCapturingTransport{onChat: func(*http.Request) { hits++ }}
	svc, _, _ := newConversationTestService(t, transport)

	seedFreeGuard(t, svc, "domestic", freeguard.Model{ModelID: "m", CreditMultiplier: ptrF(0)})
	seedFreeGuard(t, svc, "domestic", freeguard.Model{ModelID: "m", CreditMultiplier: ptrF(0.03)})
	seedFreeGuard(t, svc, "domestic", freeguard.Model{ModelID: "m", CreditMultiplier: ptrF(0)})

	if _, err := svc.CompleteFromPool(t.Context(), CompleteOptions{
		Model:    "m",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	}); err != nil {
		t.Fatalf("恢复免费后应放行，实际 %v", err)
	}
	if hits == 0 {
		t.Fatal("恢复后应真的打到上游")
	}
}

// 一直收费的模型不受影响。
func TestFreeGuardIgnoresPaidModel(t *testing.T) {
	var hits int
	transport := &headerCapturingTransport{onChat: func(*http.Request) { hits++ }}
	svc, _, _ := newConversationTestService(t, transport)

	seedFreeGuard(t, svc, "domestic", freeguard.Model{ModelID: "m-paid", CreditMultiplier: ptrF(0.5)})

	if _, err := svc.CompleteFromPool(t.Context(), CompleteOptions{
		Model:    "m-paid",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	}); err != nil {
		t.Fatalf("一直收费的模型必须放行，实际 %v", err)
	}
	if hits == 0 {
		t.Fatal("应真的打到上游")
	}
}

// 站点隔离：国际站免费被撤销，不应影响国内站同名模型。
func TestFreeGuardSiteIsolation(t *testing.T) {
	var hits int
	transport := &headerCapturingTransport{onChat: func(*http.Request) { hits++ }}
	svc, _, _ := newConversationTestService(t, transport)

	seedFreeGuard(t, svc, "global", freeguard.Model{ModelID: "m", CreditMultiplier: ptrF(0)})
	seedFreeGuard(t, svc, "global", freeguard.Model{ModelID: "m", CreditMultiplier: ptrF(0.03)})

	if _, err := svc.CompleteFromPool(t.Context(), CompleteOptions{
		Model:    "m",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	}); err != nil {
		t.Fatalf("跨站点不应互相影响，实际 %v", err)
	}
	if hits == 0 {
		t.Fatal("应真的打到上游")
	}
}
