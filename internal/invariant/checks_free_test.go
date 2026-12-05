package invariant

import (
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/decision"
)

func TestI13ReportsRevokedFreeModel(t *testing.T) {
	reg := DefaultRegistry()
	rec := decision.Record{
		Kind:     decision.KindFreeModel,
		At:       1796000000000,
		Site:     "global",
		Model:    "deepseek-v4.1-flash",
		FreeFrom: "free",
		FreeTo:   "paid",
	}
	fs := reg.Run(rec, nil)
	if len(fs) != 1 || fs[0].Invariant != "I13" {
		t.Fatalf("I13 未命中: %+v", fs)
	}
	if fs[0].Severity != SeverityViolation {
		t.Fatalf("免费撤销必须是 violation，实际 %q", fs[0].Severity)
	}
	if fs[0].Subject != "global/deepseek-v4.1-flash" {
		t.Fatalf("subject 不对: %q", fs[0].Subject)
	}
}

func TestI13ReportsGoneModel(t *testing.T) {
	reg := DefaultRegistry()
	fs := reg.Run(decision.Record{
		Kind:     decision.KindFreeModel,
		At:       1,
		Site:     "domestic",
		Model:    "hy4flash-free",
		FreeFrom: "free",
		FreeTo:   "gone",
	}, nil)
	if len(fs) != 1 || fs[0].Invariant != "I13" {
		t.Fatalf("下线未命中 I13: %+v", fs)
	}
	if got := fs[0].Detail; got == "" {
		t.Fatal("detail 不能为空")
	}
}

// 恢复免费、收费模型变贵、非 free_model 记录都不应触发 I13。
func TestI13IgnoresNonRevocations(t *testing.T) {
	reg := DefaultRegistry()
	cases := []decision.Record{
		{Kind: decision.KindFreeModel, Site: "g", Model: "m", FreeFrom: "paid", FreeTo: "free"},
		{Kind: decision.KindFreeModel, Site: "g", Model: "m", FreeFrom: "free", FreeTo: "free"},
		{Kind: decision.KindFreeModel, Site: "g", Model: "m", FreeFrom: "gone", FreeTo: "free"},
		{Kind: decision.KindRequest, Site: "g", Model: "m", FreeFrom: "free", FreeTo: "paid"},
	}
	for i, c := range cases {
		if fs := reg.Run(c, nil); len(fs) != 0 {
			t.Fatalf("case %d 不应命中: %+v", i, fs)
		}
	}
}
