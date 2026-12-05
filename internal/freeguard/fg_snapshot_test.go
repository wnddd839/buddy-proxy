package freeguard

import "testing"

func TestSnapshotIncludesGoneAndSkipsAlwaysPaid(t *testing.T) {
	s := New()
	s.Observe("global", []Model{
		{ModelID: "still-free", CreditMultiplier: ptr(0)},
		{ModelID: "vanished", CreditMultiplier: ptr(0)},
		{ModelID: "always-paid", CreditMultiplier: ptr(0.5)},
	})
	s.Observe("global", []Model{
		{ModelID: "still-free", CreditMultiplier: ptr(0)},
		{ModelID: "always-paid", CreditMultiplier: ptr(0.5)},
	})

	got := map[string]Status{}
	for _, e := range s.Snapshot("global") {
		got[e.ModelID] = e.Status
	}
	if got["still-free"] != StatusFree {
		t.Fatalf("仍免费条目缺失或状态不对: %+v", got)
	}
	if got["vanished"] != StatusGone {
		t.Fatalf("下线条目缺失或状态不对: %+v", got)
	}
	if _, ok := got["always-paid"]; ok {
		t.Fatalf("从未免费的模型不该进快照: %+v", got)
	}
}

func TestSnapshotIsSiteScoped(t *testing.T) {
	s := New()
	s.Observe("global", []Model{{ModelID: "m", CreditMultiplier: ptr(0)}})
	if len(s.Snapshot("domestic")) != 0 {
		t.Fatal("另一站点的免费条目不得混入")
	}
}

func TestSnapshotNilReceiver(t *testing.T) {
	var s *State
	if got := s.Snapshot("global"); got != nil {
		t.Fatalf("nil State 应返回 nil，实际 %+v", got)
	}
}
