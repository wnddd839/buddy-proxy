package profile

import "testing"

func TestRound3PhoneBoundaryAndVersionPrefix(t *testing.T) {
	for _, v := range []string{"v138.0013.8000", "v1.38.0013.8000", "138001380001", "1380013800000000"} {
		if containsPhoneLike(v) {
			t.Fatalf("false positive phone for %q", v)
		}
	}
	for _, v := range []string{"13800138000", "+86 138 0013 8000", "138.0013.8000", "abc13800138000", "call138-0013-8000"} {
		if !containsPhoneLike(v) {
			t.Fatalf("missed phone for %q", v)
		}
	}
	for _, v := range []string{"0.138.0013.8000", "1.138.0013.8000"} {
		if containsPhoneLike(v) {
			t.Fatalf("dotted non-phone token false positive for %q", v)
		}
	}
	for _, v := range []string{"138\n0013\n8000", "138\x000013\x008000", "1\n3800\n1\n38000"} {
		if !isPIIIdentifier(v) {
			t.Fatalf("control-normalized phone missed for %q", v)
		}
	}
}
