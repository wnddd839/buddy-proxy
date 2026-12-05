package provider

import (
	"strings"
	"testing"
)

// Claude Code 新版把一行计费头原样拼进 system 的最前面，且版本号随发布变化：
//
//	x-anthropic-billing-header: cc_version=2.1.332.972; cc_entrypoint=cli;
//
// 后面有时跟句点加换行（主对话），有时直接粘着正文（权限判定请求）。
// 上游 11128 的竞品 CLI 指纹扫描命中它 —— 2026-11-30 的失败转储里
// 6/6 份被拦请求的 system 都以它开头，且黑名单里的旧身份句一个都不在。
const (
	billingHeaderV409 = "x-anthropic-billing-header: cc_version=2.1.332.409; cc_entrypoint=cli;"
	billingHeaderV972 = "x-anthropic-billing-header: cc_version=2.1.332.972; cc_entrypoint=cli;"
	// 版本号以字母结尾是真实形态（2026-11-30 07:39 的失败转储）。只认数字的
	// 实现对它整条漏剥 —— 第一版就是这么错的，而当时的样本恰好都是纯数字。
	billingHeaderV68a = "x-anthropic-billing-header: cc_version=2.1.332.68a; cc_entrypoint=cli;"
)

// stripCfg 是生产在 global 站点上挂的剥离配置。
func stripCfgForSite(site string) *StripConfig {
	return &StripConfig{
		Enabled:        true,
		Rules:          RulesForSite(site),
		Contains:       ContainsForSite(site),
		SystemContains: SystemContainsForSite(site),
	}
}

func TestStripBillingHeaderPrefix(t *testing.T) {
	cases := []struct {
		name   string
		site   string
		system string
	}{
		{"主对话 · 句点换行", "global", billingHeaderV409 + ".\nYou are an agent working with the user toward their goals."},
		{"主对话 · 国内站", "domestic", billingHeaderV409 + ".\nYou are an agent working with the user toward their goals."},
		{"权限判定 · 直接粘正文", "global", billingHeaderV972 + "You are a security monitor for autonomous AI agents."},
		{"权限判定 · 国内站", "domestic", billingHeaderV972 + "You are a security monitor for autonomous AI agents."},
		{"字母版本 · 句点换行", "global", billingHeaderV68a + ".\nYou are an agent working with the user toward their goals."},
		{"字母版本 · 直接粘正文", "domestic", billingHeaderV68a + "You are a security monitor for autonomous AI agents."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := []map[string]any{
				{"role": "system", "content": c.system},
				{"role": "user", "content": "hi"},
			}
			report := &StripReport{}
			out := EnsureUpstreamMessagesWithReplay(in, true, stripCfgForSite(c.site), report, true)

			if !report.Stripped || report.SystemBytes == 0 {
				t.Fatalf("计费头应被剥掉: %+v", report)
			}
			got, _ := out[0]["content"].(string)
			lower := strings.ToLower(got)
			if strings.Contains(lower, "anthropic") || strings.Contains(lower, "billing-header") || strings.Contains(lower, "cc_entrypoint") {
				t.Fatalf("计费头残留: %q", got[:min(len(got), 120)])
			}
			// 正文必须从第一句的开头原样开始：不留句点、分号或换行。
			if !strings.HasPrefix(got, "You are ") {
				t.Fatalf("正文开头被污染: %q", got[:min(len(got), 80)])
			}
		})
	}
}

// 不得误伤：只是提到这个词、但不在开头的文本一个字节都不能动。
func TestStripBillingHeaderDoesNotTouchNonPrefix(t *testing.T) {
	for _, site := range []string{"global", "domestic"} {
		for _, system := range []string{
			"Here is a header I saw: " + billingHeaderV972,
			"Contact support at billing-header@example.com",
			"You are a helpful assistant.",
			"",
		} {
			in := []map[string]any{{"role": "system", "content": system}, {"role": "user", "content": "hi"}}
			report := &StripReport{}
			out := EnsureUpstreamMessagesWithReplay(in, true, stripCfgForSite(site), report, true)
			if report.Stripped {
				t.Errorf("site=%s system=%.40q 不应被剥离: %+v", site, system, report)
			}
			if system == "" {
				continue // 空 system 本来就会被丢弃，没有可比的出站消息
			}
			if got, _ := out[0]["content"].(string); got != system {
				t.Errorf("site=%s 内容被改: %.40q -> %.40q", site, system, got)
			}
		}
	}
}

// 剥掉计费头后，紧随其后的旧身份句（如果有）也要继续剥 —— 循环剥离不得被打断。
func TestStripBillingHeaderThenLegacyIdentity(t *testing.T) {
	system := billingHeaderV972 + "You are Claude Code, Anthropic's official CLI for Claude. You are an interactive CLI tool."
	in := []map[string]any{{"role": "system", "content": system}, {"role": "user", "content": "hi"}}
	report := &StripReport{}
	out := EnsureUpstreamMessagesWithReplay(in, true, stripCfgForSite("global"), report, true)
	got, _ := out[0]["content"].(string)
	if !strings.HasPrefix(got, "You are an interactive CLI tool.") {
		t.Fatalf("两句都应被剥掉: %q", got)
	}
}

// 快路径与重建路径同口径：命中计费头的 system 不得被原样复用。
func TestStripBillingHeaderFastPathFallsBack(t *testing.T) {
	cfg := stripCfgForSite("global")
	in := []map[string]any{
		{"role": "system", "content": billingHeaderV972 + "You are a security monitor."},
		{"role": "user", "content": "hi"},
	}
	if canReuseMessages(in, true, cfg, true) {
		t.Fatal("命中计费头的 system 不得走快路径")
	}
}
