package provider

import (
	"strings"
	"testing"
)

// 重复出现超过旧 256 轮上限的指纹必须一次调用就剥干净，不能残留触发上游 11128。
func TestStripBlockedContainsRemovesAllRepeatedOccurrences(t *testing.T) {
	rules := ContainsForSite("domestic")
	if len(rules) == 0 || rules[0] == "" {
		t.Fatal("missing domestic contains rules")
	}
	input := strings.TrimSpace(strings.Repeat(rules[0]+" ", 300))
	got, removed, hit := stripBlockedContains(input, rules)
	if !hit {
		t.Fatal("expected hit")
	}
	if removed != len(input)-len(got) {
		t.Fatalf("removed=%d want %d", removed, len(input)-len(got))
	}
	norm := normalizeOnly(got, len(got)*2+16)
	for _, rule := range rules {
		if rule != "" && strings.Contains(norm, rule) {
			t.Fatalf("residual rule %q after strip (input repeated 300x)", rule)
		}
	}
	again, removed2, hit2 := stripBlockedContains(got, rules)
	if hit2 || removed2 != 0 || again != got {
		t.Fatalf("not idempotent: %q -> %q", got, again)
	}
}

// U+023A/U+023E 小写后 UTF-8 由 2 字节变 3 字节；按 len(s) 截断归一化串会让
// 尾部的规则指纹漏剥。
func TestStripBlockedContainsHandlesLowercaseByteExpansion(t *testing.T) {
	rules := ContainsForSite("domestic")
	prefix := strings.Repeat("Ⱥ", 500)
	input := prefix + rules[0] + " tail"
	got, removed, hit := stripBlockedContains(input, rules)
	if !hit {
		t.Fatal("rule after byte-expanding runes was not stripped")
	}
	if removed != len(rules[0]) {
		t.Fatalf("removed=%d want %d (only the rule)", removed, len(rules[0]))
	}
	if !strings.HasPrefix(got, prefix) || !strings.HasSuffix(got, " tail") {
		t.Fatalf("context damaged: %q", got)
	}
	if strings.Contains(normalizeOnly(got, len(got)*2+16), rules[0]) {
		t.Fatalf("rule remains after strip: %q", got)
	}
}

// 删掉中间段后前后拼接可能组成新命中，必须继续迭代直到稳定。
func TestStripBlockedContainsRepeatsUntilStable(t *testing.T) {
	got, removed, hit := stripBlockedContains("aabb", []string{"ab"})
	if !hit || got != "" || removed != 4 {
		t.Fatalf("got=%q removed=%d hit=%v, want empty/4/true", got, removed, hit)
	}
}
