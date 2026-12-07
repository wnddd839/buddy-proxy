package freeguard

import "testing"

func ptr(v float64) *float64 { return &v }

func TestStatusFromMultiplier(t *testing.T) {
	cases := []struct {
		name string
		in   *float64
		want Status
	}{
		{"nil 是未知，不是免费", nil, StatusUnknown},
		{"明确 0 是免费", ptr(0), StatusFree},
		{"大于 0 是收费", ptr(0.03), StatusPaid},
	}
	for _, c := range cases {
		if got := StatusFromMultiplier(c.in); got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestObserveDetectsRevocationAndRemoval(t *testing.T) {
	s := New()
	s.Observe("global", []Model{
		{ModelID: "free-model", CreditMultiplier: ptr(0)},
		{ModelID: "gone-model", CreditMultiplier: ptr(0)},
		{ModelID: "paid-model", CreditMultiplier: ptr(0.03)},
	})

	changes := s.Observe("global", []Model{
		{ModelID: "free-model", CreditMultiplier: ptr(0.03)},
		{ModelID: "paid-model", CreditMultiplier: ptr(0.03)},
	})

	got := map[string]Status{}
	for _, c := range changes {
		got[c.ModelID] = c.To
	}
	if got["free-model"] != StatusPaid {
		t.Fatalf("免费转收费未检出: %+v", changes)
	}
	if got["gone-model"] != StatusGone {
		t.Fatalf("下线未检出: %+v", changes)
	}
	if _, ok := got["paid-model"]; ok {
		t.Fatalf("收费模型不应产生变化: %+v", changes)
	}
}

func TestUnknownNeverOverwritesKnown(t *testing.T) {
	s := New()
	s.Observe("global", []Model{{ModelID: "m", CreditMultiplier: ptr(0)}})

	// 第二轮上游没给倍率字段：未知不能把免费改成收费，也不能判定下线。
	changes := s.Observe("global", []Model{{ModelID: "m"}})
	if len(changes) != 0 {
		t.Fatalf("未知状态不应产生变化: %+v", changes)
	}
	if st, known := s.Lookup("global", "m"); !known || st != StatusFree {
		t.Fatalf("未知不应覆盖已知免费: %v %v", st, known)
	}
}

func TestLookupUnknownModel(t *testing.T) {
	s := New()
	if st, known := s.Lookup("global", "never-seen"); known || st != StatusUnknown {
		t.Fatalf("从未观测的模型必须是未知: %v %v", st, known)
	}
}

func TestRestoreFromGone(t *testing.T) {
	s := New()
	s.Observe("global", []Model{{ModelID: "m", CreditMultiplier: ptr(0)}})
	s.Observe("global", []Model{}) // 消失
	if st, _ := s.Lookup("global", "m"); st != StatusGone {
		t.Fatalf("应为 gone: %v", st)
	}
	changes := s.Observe("global", []Model{{ModelID: "m", CreditMultiplier: ptr(0)}})
	if len(changes) != 1 || changes[0].From != StatusGone || changes[0].To != StatusFree {
		t.Fatalf("恢复未检出: %+v", changes)
	}
	if st, _ := s.Lookup("global", "m"); st != StatusFree {
		t.Fatalf("恢复后应为 free: %v", st)
	}
}

func TestSitesAreIsolated(t *testing.T) {
	s := New()
	s.Observe("global", []Model{{ModelID: "m", CreditMultiplier: ptr(0)}})
	// 国内站没有这个模型，不能因此判定国际站的下线。
	changes := s.Observe("domestic", []Model{{ModelID: "other", CreditMultiplier: ptr(0)}})
	for _, c := range changes {
		if c.ModelID == "m" {
			t.Fatalf("另一站点的编目不应影响本站点: %+v", changes)
		}
	}
	if st, _ := s.Lookup("global", "m"); st != StatusFree {
		t.Fatalf("国际站状态被污染: %v", st)
	}
}

func TestNilReceiverIsSafe(t *testing.T) {
	var s *State
	if st, known := s.Lookup("global", "m"); known || st != StatusUnknown {
		t.Fatal("nil State 必须安全返回未知")
	}
	if changes := s.Observe("global", nil); changes != nil {
		t.Fatal("nil State 的 Observe 应返回 nil")
	}
}

func TestRevokedOnlyForPreviouslyFree(t *testing.T) {
	s := New()
	// 一直收费的模型：永远不该被判定撤销。
	s.Observe("global", []Model{{ModelID: "always-paid", CreditMultiplier: ptr(0.5)}})
	if revoked, _ := s.Revoked("global", "always-paid"); revoked {
		t.Fatal("一直收费的模型不得判定为撤销")
	}

	// 从未观测：不阻断。
	if revoked, _ := s.Revoked("global", "never"); revoked {
		t.Fatal("未知模型不得阻断")
	}

	// 曾免费 → 收费：阻断。
	s.Observe("global", []Model{{ModelID: "was-free", CreditMultiplier: ptr(0)}})
	if revoked, _ := s.Revoked("global", "was-free"); revoked {
		t.Fatal("仍免费时不得阻断")
	}
	s.Observe("global", []Model{{ModelID: "was-free", CreditMultiplier: ptr(0.03)}})
	revoked, reason := s.Revoked("global", "was-free")
	if !revoked || reason == "" {
		t.Fatalf("免费转收费必须阻断并给出原因: %v %q", revoked, reason)
	}

	// 曾免费 → 消失：阻断。
	s.Observe("global", []Model{{ModelID: "will-vanish", CreditMultiplier: ptr(0)}})
	s.Observe("global", []Model{{ModelID: "was-free", CreditMultiplier: ptr(0.03)}})
	if revoked, reason := s.Revoked("global", "will-vanish"); !revoked || reason == "" {
		t.Fatalf("下线必须阻断并给出原因: %v %q", revoked, reason)
	}

	// 恢复免费 → 解除阻断。
	s.Observe("global", []Model{
		{ModelID: "was-free", CreditMultiplier: ptr(0)},
		{ModelID: "will-vanish", CreditMultiplier: ptr(0)},
	})
	if revoked, _ := s.Revoked("global", "was-free"); revoked {
		t.Fatal("恢复免费后必须解除阻断")
	}
}
