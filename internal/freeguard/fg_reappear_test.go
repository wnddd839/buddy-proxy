package freeguard

import "testing"

// 曾消失的模型重新出现在编目里、但上游没给倍率：存在是事实，
// 不能继续按 gone 阻断；价格未知时保留上一轮结论。
func TestGoneModelReappearingWithUnknownPriceIsNotGone(t *testing.T) {
	s := New()
	s.Observe("global", []Model{{ModelID: "m", CreditMultiplier: ptr(0)}})
	s.Observe("global", nil)
	if revoked, _ := s.Revoked("global", "m"); !revoked {
		t.Fatal("下线后应阻断")
	}

	s.Observe("global", []Model{{ModelID: "m"}})
	if revoked, _ := s.Revoked("global", "m"); revoked {
		t.Fatal("重新出现后不应再按 gone 阻断")
	}
	if st, _ := s.Lookup("global", "m"); st != StatusFree {
		t.Fatalf("价格未知应保留上一轮 free 结论，实际 %v", st)
	}

	// 下一次给出明确收费倍率时，仍要判定为撤销。
	s.Observe("global", []Model{{ModelID: "m", CreditMultiplier: ptr(0.03)}})
	if revoked, _ := s.Revoked("global", "m"); !revoked {
		t.Fatal("重新出现后改为收费仍必须阻断")
	}
}
