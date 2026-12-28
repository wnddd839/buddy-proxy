package provider

import (
	"strings"
	"testing"
)

// fold 正常工作时会把 system 位换成内置人设并把原 system 折进首条 user，
// 出站条数（1 system + 1 user）与入站完全一致 —— 不能因此误报「折叠未生效」。
func TestDryRunFoldWithSystemDoesNotWarn(t *testing.T) {
	res := DryRun(DryRunOptions{
		Messages:   claudeMessages(),
		Site:       "domestic",
		KeepSystem: false,
	})
	for _, w := range res.Warnings {
		if strings.Contains(w, "折叠") || strings.Contains(strings.ToLower(w), "fold") {
			t.Fatalf("正常 fold 不应告警：%+v", res.Warnings)
		}
	}
}

// 客户端本来就没给 system 时，fold 确实没有内容可折，提示仍然保留。
func TestDryRunFoldWithoutSystemWarns(t *testing.T) {
	res := DryRun(DryRunOptions{
		Messages:   []map[string]any{{"role": "user", "content": "hi"}},
		Site:       "domestic",
		KeepSystem: false,
	})
	found := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "没有 system") {
			found = true
		}
	}
	if !found {
		t.Fatalf("没有 system 的 fold 应给出提示：%+v", res.Warnings)
	}
}
