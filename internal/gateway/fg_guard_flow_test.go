package gateway

import (
	"errors"
	"net/http"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/freeguard"
	"github.com/wnddd839/codebuddy-proxy/internal/modelroute"
	"github.com/wnddd839/codebuddy-proxy/internal/models"
)

// 守卫按目标 (site, model) 去重：路由跳转/标题改写换了目标必须再查；
// 同一目标的重试不能被二次检查夹断；固定账号也要查。
func TestCheckFreeGuardRechecksChangedTarget(t *testing.T) {
	zero, paid := 0.0, 0.03
	svc := &Service{freeGuard: freeguard.New()}
	svc.freeGuard.Observe("domestic", []freeguard.Model{
		{ModelID: "ok", CreditMultiplier: &zero},
		{ModelID: "revoked", CreditMultiplier: &zero},
	})
	svc.freeGuard.Observe("domestic", []freeguard.Model{
		{ModelID: "ok", CreditMultiplier: &zero},
		{ModelID: "revoked", CreditMultiplier: &paid},
	})

	opts := CompleteOptions{Model: "ok", Site: "domestic"}
	if err := svc.checkFreeGuard(&opts); err != nil {
		t.Fatalf("仍免费的模型应放行: %v", err)
	}

	// 同一目标的重试不重复检查：在途请求链不能被夹断。
	svc.freeGuard.Observe("domestic", []freeguard.Model{
		{ModelID: "ok", CreditMultiplier: &paid},
		{ModelID: "revoked", CreditMultiplier: &paid},
	})
	if err := svc.checkFreeGuard(&opts); err != nil {
		t.Fatalf("同一目标的重试不应被二次检查夹断: %v", err)
	}

	// 路由/标题改写换了目标：即使 RetryDepth>0 也必须检查。
	hop := opts
	hop.Model = "revoked"
	hop.RetryDepth = 3
	if err := svc.checkFreeGuard(&hop); !errors.Is(err, freeguard.ErrFreeRevoked) {
		t.Fatalf("跳转到已撤销模型必须阻断，实际 %v", err)
	}

	// 固定账号也要检查：账号绑定不改变「模型已经开始收费」的事实。
	fixed := CompleteOptions{Model: "revoked", Site: "domestic", FixedAccount: true}
	if err := svc.checkFreeGuard(&fixed); !errors.Is(err, freeguard.ErrFreeRevoked) {
		t.Fatalf("固定账号请求也必须阻断，实际 %v", err)
	}
}

// v0.9.1 的同站多目标备用链（#82）：第二跳落到已撤销的免费模型时，
// 守卫必须仍在递归里生效，不能因为 RetryDepth>0 就放行。
func TestFreeGuardBlocksDeferredRouteHopToRevokedModel(t *testing.T) {
	svc := routeFixture(t, []modelroute.Rule{
		{FromSite: "domestic", Match: "hy4free", Site: "domestic", Target: "alias-1",
			Mode: modelroute.ModeOnExhausted},
		{FromSite: "domestic", Match: "hy4free", Site: "domestic", Target: "revoked-free",
			Mode: modelroute.ModeOnExhausted},
	})
	tr := svc.Provider.HTTP.Transport.(*scriptedChatTransport)
	tr.byAuth["token-d1"] = http.StatusTooManyRequests

	zero, paid := 0.0, 0.03
	svc.freeGuard.Observe("domestic", []freeguard.Model{
		{ModelID: "revoked-free", CreditMultiplier: &zero},
	})
	svc.freeGuard.Observe("domestic", []freeguard.Model{
		{ModelID: "revoked-free", CreditMultiplier: &paid},
	})

	err := completeModelOnce(t, svc, "hy4free")
	if !errors.Is(err, freeguard.ErrFreeRevoked) {
		t.Fatalf("备用链第二跳落到已撤销模型必须阻断，实际 %v", err)
	}
	// 第一跳确实打了上游（429）；第二跳在选号之前就被守卫挡住。
	if got := sentTokens(t, svc); len(got) != 1 || got[0] != "token-d1" {
		t.Fatalf("第二跳不应触达上游，实际调用=%v", got)
	}
}

// 只有完整编目能喂给 freeguard；回退/兜底列表会把真实模型误判下线。
func TestShouldFeedFreeGuardOnlyCompleteCatalogs(t *testing.T) {
	cases := []struct {
		source string
		want   bool
	}{
		{"v3_config", true},
		{"console", true},
		{"upstream", false},
		{"site_catalog", false},
		{"no_credentials", false},
	}
	for _, c := range cases {
		out := models.ListResult{OK: true, ModelsSource: c.source, Models: []models.Model{{ModelID: "auto"}}}
		if got := shouldFeedFreeGuard(out); got != c.want {
			t.Fatalf("%s: got %v want %v", c.source, got, c.want)
		}
	}
	if shouldFeedFreeGuard(models.ListResult{OK: false, ModelsSource: "v3_config", Models: []models.Model{{ModelID: "m"}}}) {
		t.Fatal("OK=false 不能喂")
	}
	if shouldFeedFreeGuard(models.ListResult{OK: true, ModelsSource: "v3_config"}) {
		t.Fatal("空列表不能喂")
	}
}
