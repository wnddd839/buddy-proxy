package profile

import "testing"

func TestRound3PhoneBoundaryAndVersionPrefix(t *testing.T) {
	for _, v := range []string{"v138.0013.8000", "138001380001", "1380013800000000"} {
		if containsPhoneLike(v) {
			t.Fatalf("false positive phone for %q", v)
		}
	}
	for _, v := range []string{"13800138000", "+86 138 0013 8000", "138.0013.8000"} {
		if !containsPhoneLike(v) {
			t.Fatalf("missed phone for %q", v)
		}
	}
}
