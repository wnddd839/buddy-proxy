package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

// 本文件验证 strip 档在「消息规整」层面的行为，覆盖三种档位的差异。
//
// 三档语义（改动后仍必须成立）：
//   keep  : system 原样，剥都不剥
//   fold  : system 折叠进 user 的 <client_instructions>
//   strip : system/assistant 原位保留，只删掉命中的已知指纹
//           （开头身份句 + 任意位置的段落指纹）
//
// 关键边界：剥空的 system 必须**保留为空消息**，不能丢弃。
// 丢弃会让 global 站触发「首条不是 system → 补 canonical」的兜底注入，
// 等于网关偷偷改了客户端语义。

func TestStripModeRemovesIdentityKeepsRest(t *testing.T) {
	in := []map[string]any{
		{"role": "system", "content": testDSHSentence + "\n\nYou have access to tools."},
		{"role": "user", "content": "hi"},
	}
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	report := &StripReport{}

	out := EnsureUpstreamMessagesWith(in, true, cfg, report)

	if len(out) != 2 {
		t.Fatalf("应保留 2 条消息，实际 %d", len(out))
	}
	if out[0]["role"] != "system" {
		t.Fatalf("首条仍应是 system，实际 %v", out[0]["role"])
	}
	got := out[0]["content"].(string)
	if got != "You have access to tools." {
		t.Fatalf("应只删身份句，实际 %q", got)
	}
	if !report.Stripped {
		t.Fatal("report 应标记已剥离")
	}
	if report.Bytes != len(testDSHSentence)+2 {
		t.Fatalf("删除字节数应为 %d，实际 %d", len(testDSHSentence)+2, report.Bytes)
	}
}

// TestStripModeKeepsEmptySystemMessage 是最重要的一条边界：
// 剥空的 system 必须保留（content 为空串），不能整条丢弃。
func TestStripModeKeepsEmptySystemMessage(t *testing.T) {
	in := []map[string]any{
		{"role": "system", "content": testDSHSentence},
		{"role": "user", "content": "hi"},
	}
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	out := EnsureUpstreamMessagesWith(in, true, cfg, &StripReport{})

	if len(out) != 2 {
		t.Fatalf("剥空的 system 不应被丢弃，应保留 2 条，实际 %d: %v", len(out), out)
	}
	if out[0]["role"] != "system" {
		t.Fatalf("首条应是空 system，实际 %v", out[0]["role"])
	}
	if got, _ := out[0]["content"].(string); got != "" {
		t.Fatalf("content 应为空串，实际 %q", got)
	}
}

// TestStripModeLeavesOtherModesUntouched 校验 keep 档不做剥离。
func TestStripModeLeavesOtherModesUntouched(t *testing.T) {
	in := []map[string]any{
		{"role": "system", "content": testClaudeSentence},
		{"role": "user", "content": "hi"},
	}
	// keep 档：cfg 为 nil
	out := EnsureUpstreamMessagesWith(in, true, nil, nil)
	if out[0]["content"] != testClaudeSentence {
		t.Fatalf("keep 档不得改动 system，实际 %q", out[0]["content"])
	}
	// strip 配置存在但 Enabled=false 时也不得剥离
	out2 := EnsureUpstreamMessagesWith(in, true, &StripConfig{Enabled: false, Rules: RulesForSite("domestic")}, nil)
	if out2[0]["content"] != testClaudeSentence {
		t.Fatalf("Enabled=false 时不得剥离，实际 %q", out2[0]["content"])
	}
}

// TestStripModeTouchesSystemAndAssistantButNotUser 锁住上游的扫描面：
// 11128 会扫 system 与 assistant 正文，**不扫 user**。所以：
//   - user 里的同样文字必须原样保留（删了就是丢用户内容）；
//   - assistant 里的指纹必须剥掉，否则整段会话会永久 502（折叠也救不了）。
func TestStripModeTouchesSystemAndAssistantButNotUser(t *testing.T) {
	in := []map[string]any{
		{"role": "user", "content": testClaudeSentence},
		{"role": "assistant", "content": testClaudeSentence + "\n\nHere is the answer."},
	}
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	report := &StripReport{}
	out := EnsureUpstreamMessagesWith(in, true, cfg, report)
	if !report.Stripped || report.Bytes == 0 {
		t.Fatal("assistant 的指纹应被剥离")
	}
	if out[0]["content"] != testClaudeSentence {
		t.Fatalf("user 内容不得改动，实际 %q", out[0]["content"])
	}
	asst, _ := out[1]["content"].(string)
	if strings.Contains(asst, "Claude Code") {
		t.Fatalf("assistant 指纹未被剥离: %q", asst)
	}
	if !strings.Contains(asst, "Here is the answer.") {
		t.Fatalf("剥离不得吞掉后续正文: %q", asst)
	}
}

// TestStripModeHandlesMultipleSystems 校验任意一条 system 命中都会被剥。
func TestStripModeHandlesMultipleSystems(t *testing.T) {
	in := []map[string]any{
		{"role": "system", "content": "Always be concise."},
		{"role": "system", "content": testDSHSentence},
		{"role": "user", "content": "hi"},
	}
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	out := EnsureUpstreamMessagesWith(in, true, cfg, &StripReport{})

	if len(out) != 3 {
		t.Fatalf("应保留 3 条，实际 %d", len(out))
	}
	if out[0]["content"] != "Always be concise." {
		t.Fatalf("未命中的 system 不得改动，实际 %q", out[0]["content"])
	}
	if got, _ := out[1]["content"].(string); got != "" {
		t.Fatalf("命中的 system 应被剥空，实际 %q", got)
	}
}

// TestStripModeDeveloperRole 校验 developer 被归一成 system 后同样剥离。
func TestStripModeDeveloperRole(t *testing.T) {
	in := []map[string]any{
		{"role": "developer", "content": testDSHSentence},
		{"role": "user", "content": "hi"},
	}
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	out := EnsureUpstreamMessagesWith(in, true, cfg, &StripReport{})
	if out[0]["role"] != "system" {
		t.Fatalf("developer 应归一为 system，实际 %v", out[0]["role"])
	}
	if got, _ := out[0]["content"].(string); got != "" {
		t.Fatalf("developer 内容也应被剥离，实际 %q", got)
	}
}

// TestStripModeStructuredContent 校验数组形态只动 text part，图片不动。
func TestStripModeStructuredContent(t *testing.T) {
	imgPart := map[string]any{
		"type":      "image_url",
		"image_url": map[string]any{"url": "data:image/png;base64,AAA"},
	}
	in := []map[string]any{
		{
			"role": "system",
			"content": []any{
				map[string]any{"type": "text", "text": testDSHSentence},
				imgPart,
			},
		},
		{"role": "user", "content": "hi"},
	}
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	out := EnsureUpstreamMessagesWith(in, true, cfg, &StripReport{})

	parts, ok := out[0]["content"].([]any)
	if !ok {
		t.Fatalf("结构化 content 应保持数组形态，实际 %T", out[0]["content"])
	}
	if len(parts) != 2 {
		t.Fatalf("part 数应不变（2），实际 %d", len(parts))
	}
	textPart := parts[0].(map[string]any)
	if got, _ := textPart["text"].(string); got != "" {
		t.Fatalf("text part 应被剥空，实际 %q", got)
	}
	if parts[1].(map[string]any)["type"] != "image_url" {
		t.Fatal("图片 part 不得改动")
	}
}

// TestStripModeSiteRouting 校验站点分流在规整层也成立。
func TestStripModeSiteRouting(t *testing.T) {
	in := []map[string]any{
		{"role": "system", "content": testDSHSentence},
		{"role": "user", "content": "hi"},
	}
	// global 站不该剥 DeepSeek 句
	cfgGlobal := &StripConfig{Enabled: true, Rules: RulesForSite("global")}
	reportGlobal := &StripReport{}
	outGlobal := EnsureUpstreamMessagesWith(in, true, cfgGlobal, reportGlobal)
	if reportGlobal.Stripped {
		t.Fatal("global 站不应剥 DeepSeek 身份句")
	}
	if outGlobal[0]["content"] != testDSHSentence {
		t.Fatalf("global 站内容不得改动，实际 %q", outGlobal[0]["content"])
	}

	// domestic 站该剥
	cfgDom := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	reportDom := &StripReport{}
	EnsureUpstreamMessagesWith(in, true, cfgDom, reportDom)
	if !reportDom.Stripped {
		t.Fatal("domestic 站应剥 DeepSeek 身份句")
	}
}

// TestStripModeIdempotentAcrossCalls 校验同一输入多次规整得到同样结果
// （幂等性保证会话键与上游 cache 稳定）。
func TestStripModeIdempotentAcrossCalls(t *testing.T) {
	in := []map[string]any{
		{"role": "system", "content": testClaudeSentence + "\n\nrules"},
		{"role": "user", "content": "hi"},
	}
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	a := EnsureUpstreamMessagesWith(in, true, cfg, &StripReport{})
	b := EnsureUpstreamMessagesWith(in, true, cfg, &StripReport{})
	if a[0]["content"] != b[0]["content"] {
		t.Fatalf("幂等性破坏：%q != %q", a[0]["content"], b[0]["content"])
	}
}

// TestStripModeDoesNotMutateInput 校验不修改调用方传入的原始 messages
// （sessionpin 用原始内容算会话键，若被就地改写会导致键漂移）。
func TestStripModeDoesNotMutateInput(t *testing.T) {
	original := testDSHSentence + "\n\nrules"
	in := []map[string]any{
		{"role": "system", "content": original},
		{"role": "user", "content": "hi"},
	}
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	EnsureUpstreamMessagesWith(in, true, cfg, &StripReport{})
	if in[0]["content"] != original {
		t.Fatalf("不得就地改写调用方入参，实际 %q", in[0]["content"])
	}
}

// TestStripModeDoesNotMutateStructuredInput 校验多模态结构化 []any（text + image）
// 场景下绝不原地修改调用方切片或底层 part map。
func TestStripModeDoesNotMutateStructuredInput(t *testing.T) {
	originalText := testDSHSentence + "\n\nrules"
	textPart := map[string]any{"type": "text", "text": originalText}
	imgPart := map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAA"}}
	parts := []any{textPart, imgPart}
	in := []map[string]any{
		{"role": "system", "content": parts},
		{"role": "user", "content": "hi"},
	}
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
	report := &StripReport{}
	out := EnsureUpstreamMessagesWith(in, true, cfg, report)
	if !report.Stripped {
		t.Fatal("结构化 system 应命中剥离")
	}
	// 原入参 map 与切片必须原封不动
	if textPart["text"] != originalText {
		t.Fatalf("不得原地修改入参 textPart，实际 %q", textPart["text"])
	}
	if origSlice, ok := in[0]["content"].([]any); !ok || origSlice[0].(map[string]any)["text"] != originalText {
		t.Fatalf("不得原地修改入参 []any 切片，实际 %#v", in[0]["content"])
	}
	// 返回的副本应已剥离且保留图片 part
	outParts, ok := out[0]["content"].([]any)
	if !ok || len(outParts) != 2 {
		t.Fatalf("返回结构异常：%#v", out[0]["content"])
	}
	if outParts[0].(map[string]any)["text"] != "rules" {
		t.Fatalf("剥离后文本应为 rules，实际 %q", outParts[0].(map[string]any)["text"])
	}
	if outParts[1].(map[string]any)["type"] != "image_url" {
		t.Fatalf("非文本 part 应保留：%#v", outParts[1])
	}
}

// TestStripModeReportBytesMatchesActualRemoval 校验报告的字节数与实际差值一致。
func TestStripModeReportBytesMatchesActualRemoval(t *testing.T) {
	cases := []string{
		testDSHSentence,
		testDSHSentence + "\n\nrest",
		testClaudeSentence + "\nrest",
	}
	for _, content := range cases {
		in := []map[string]any{
			{"role": "system", "content": content},
			{"role": "user", "content": "hi"},
		}
		cfg := &StripConfig{Enabled: true, Rules: RulesForSite("domestic")}
		report := &StripReport{}
		out := EnsureUpstreamMessagesWith(in, true, cfg, report)
		got, _ := out[0]["content"].(string)
		if report.Bytes != len(content)-len(got) {
			t.Fatalf("报告字节数 %d != 实际差值 %d (输入 %q)", report.Bytes, len(content)-len(got), content)
		}
	}
}

// TestStripModeEmptyRulesDisables 校验空规则不会误伤（防御性）。
func TestStripModeEmptyRulesDisables(t *testing.T) {
	in := []map[string]any{
		{"role": "system", "content": testClaudeSentence},
		{"role": "user", "content": "hi"},
	}
	cfg := &StripConfig{Enabled: true, Rules: nil}
	report := &StripReport{}
	out := EnsureUpstreamMessagesWith(in, true, cfg, report)
	if report.Stripped {
		t.Fatal("空规则时不得剥离")
	}
	if !strings.Contains(out[0]["content"].(string), "Claude Code") {
		t.Fatal("内容不得改动")
	}
}

// 身份句不在 system 开头（Claude Code 的 system 首块是环境信息）时也必须剥掉。
//
// 2026-11-30 线上实测：原生 /v1/messages 路径上每个请求首试都被 11128 拦掉再
// 折叠重试，剥离零命中 —— 开头规则够不着拼接在后面的身份句。
func TestStripIdentityAnywhereInSystem(t *testing.T) {
	const identity = "You are Claude Code, Anthropic's official CLI for Claude."
	cfg := &StripConfig{
		Enabled:        true,
		Rules:          RulesForSite("global"),
		SystemContains: SystemContainsForSite("global"),
	}
	in := []map[string]any{
		// 首块不是身份句：开头规则不命中。
		{"role": "system", "content": "You are an interactive CLI tool.\n\n" + identity + "\n\nHere is useful information about the environment."},
		{"role": "user", "content": "hi"},
	}
	report := &StripReport{}
	out := EnsureUpstreamMessagesWith(in, true, cfg, report)

	if !report.Stripped || report.SystemBytes == 0 {
		t.Fatalf("system 里的身份句应被剥掉: %+v", report)
	}
	got, _ := out[0]["content"].(string)
	if strings.Contains(got, "Claude Code") {
		t.Fatalf("身份句仍在出站 system 里: %q", got)
	}
	for _, keep := range []string{"You are an interactive CLI tool.", "information about the environment"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("前后文被误删，缺 %q: %q", keep, got)
		}
	}
}

// 同一句身份句出现在 assistant 历史里时不得删除：那是模型自己说过的话，
// 只有 system 位才是上游 11128 的身份扫描面需要预处理的部分。
func TestStripIdentityAnywhereLeavesAssistantAlone(t *testing.T) {
	const identity = "You are Claude Code, Anthropic's official CLI for Claude."
	cfg := &StripConfig{
		Enabled:        true,
		Rules:          RulesForSite("global"),
		SystemContains: SystemContainsForSite("global"),
	}
	in := []map[string]any{
		{"role": "user", "content": "quote the identity"},
		// 非开头的 assistant 正文：开头规则不命中，验证 SystemContains 不外溢。
		{"role": "assistant", "content": "Sure, it says: " + identity},
	}
	report := &StripReport{}
	out := EnsureUpstreamMessagesWith(in, true, cfg, report)

	if report.Stripped {
		t.Fatalf("assistant 正文不应被 SystemContains 改动: %+v", report)
	}
	if got, _ := out[1]["content"].(string); got != "Sure, it says: "+identity {
		t.Fatalf("assistant 被改了: %q", got)
	}
}

// 没挂 SystemContains 的调用方（旧配置）行为必须不变。
func TestStripWithoutSystemContainsIsUnchanged(t *testing.T) {
	const identity = "You are Claude Code, Anthropic's official CLI for Claude."
	cfg := &StripConfig{Enabled: true, Rules: RulesForSite("global")}
	in := []map[string]any{
		{"role": "system", "content": "intro " + identity},
		{"role": "user", "content": "hi"},
	}
	report := &StripReport{}
	out := EnsureUpstreamMessagesWith(in, true, cfg, report)
	if report.Stripped {
		t.Fatalf("旧配置不应新增剥离行为: %+v", report)
	}
	if got, _ := out[0]["content"].(string); got != "intro "+identity {
		t.Fatalf("旧配置输出变了: %q", got)
	}
}

// 快路径不得绕过 SystemContains：canReuseMessages 与重建路径的判定必须同口径，
// 否则命中新规则的 system 会被原样复用（strip 未执行）。
func TestStripIdentityAnywhereFastPathAgreesWithRebuild(t *testing.T) {
	const identity = "You are Claude Code, Anthropic's official CLI for Claude."
	cfg := &StripConfig{
		Enabled:        true,
		Rules:          RulesForSite("global"),
		SystemContains: SystemContainsForSite("global"),
	}
	// 身份句在 system 非开头：旧规则下快路径会直接复用原 map。
	in := []map[string]any{
		{"role": "system", "content": "intro " + identity},
		{"role": "user", "content": "hi"},
	}
	if canReuseMessages(in, true, cfg, true) {
		t.Fatal("命中 SystemContains 的 system 不得走快路径")
	}
	report := &StripReport{}
	out := EnsureUpstreamMessagesWithReplay(in, true, cfg, report, true)
	if !report.Stripped {
		t.Fatalf("快路径判定回退后应实际剥离: %+v", report)
	}
	if got, _ := out[0]["content"].(string); strings.Contains(got, "Claude Code") {
		t.Fatalf("身份句仍在: %q", got)
	}

	// 数组形态（Claude Code 原生）：身份句在其中一个 text part 的非开头位置。
	parts := []any{
		map[string]any{"type": "text", "text": "intro " + identity},
		map[string]any{"type": "text", "text": "trailer"},
	}
	arrIn := []map[string]any{
		{"role": "system", "content": parts},
		{"role": "user", "content": "hi"},
	}
	arrReport := &StripReport{}
	arrOut := EnsureUpstreamMessagesWithReplay(arrIn, true, cfg, arrReport, true)
	if !arrReport.Stripped || arrReport.SystemBytes == 0 {
		t.Fatalf("数组形态 system 的身份句也应剥掉: %+v", arrReport)
	}
	raw, _ := json.Marshal(arrOut[0]["content"])
	if strings.Contains(string(raw), "Claude Code") {
		t.Fatalf("数组形态身份句仍在: %s", raw)
	}
	if !strings.Contains(string(raw), "intro") || !strings.Contains(string(raw), "trailer") {
		t.Fatalf("数组形态前后文被误删: %s", raw)
	}
}
