package provider

import (
	"fmt"
	"testing"
)

func TestNormalizeDeepSeekEffort(t *testing.T) {
	cases := map[string]string{
		"":        "",
		"minimal": "low",
		"low":     "low",
		"medium":  "high",
		"high":    "high",
		"xhigh":   "high",
		"max":     "max",
		"ultra":   "max",
		"none":    "none",
		"bogus":   "",
	}
	for in, want := range cases {
		if got := NormalizeDeepSeekEffort(in); got != want {
			t.Fatalf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestApplyReasoningFieldsOfficialDefaults(t *testing.T) {
	body := map[string]any{}
	ApplyReasoningFields(body, ChatOptions{OfficialStrict: true})
	if got := body["thinking"]; fmtSprint(got) != "map[type:enabled]" {
		t.Fatalf("默认应 thinking enabled，实际 %v", got)
	}
	if body["reasoning_effort"] != "high" {
		t.Fatalf("默认 effort 应为 high，实际 %v", body["reasoning_effort"])
	}
}

func TestApplyReasoningFieldsOfficialRespectsDisabled(t *testing.T) {
	body := map[string]any{}
	ApplyReasoningFields(body, ChatOptions{
		OfficialStrict:  true,
		Thinking:        map[string]any{"type": "disabled"},
		ReasoningEffort: "max",
	})
	if fmtSprint(body["thinking"]) != "map[type:disabled]" {
		t.Fatalf("thinking 应为 disabled，实际 %v", body["thinking"])
	}
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("thinking disabled 时不应发 effort: %v", body["reasoning_effort"])
	}
}

func TestApplyReasoningFieldsOfficialReasoningObject(t *testing.T) {
	body := map[string]any{}
	ApplyReasoningFields(body, ChatOptions{
		OfficialStrict: true,
		Reasoning:      map[string]any{"effort": "max"},
	})
	if body["reasoning_effort"] != "max" {
		t.Fatalf("对象 effort 应转为扁平 max，实际 %v", body["reasoning_effort"])
	}
	if _, ok := body["reasoning"]; ok {
		t.Fatalf("严格模式不应发 reasoning 对象: %v", body["reasoning"])
	}
}

func TestApplyReasoningFieldsOfficialEffortNone(t *testing.T) {
	body := map[string]any{}
	ApplyReasoningFields(body, ChatOptions{OfficialStrict: true, ReasoningEffort: "none"})
	if body["reasoning_effort"] != "none" {
		t.Fatalf("effort none 应透传，实际 %v", body["reasoning_effort"])
	}
	if _, ok := body["thinking"]; ok {
		t.Fatalf("effort none 不应自动加 thinking: %v", body["thinking"])
	}
}

func TestValidateOfficialToolChoice(t *testing.T) {
	// 默认思考 + required → 报错。
	if err := ValidateOfficialToolChoice(ChatOptions{OfficialStrict: true, ToolChoice: "required"}); err == nil {
		t.Fatal("required + 默认思考应报错")
	}
	// 显式关闭思考 + required → 允许。
	if err := ValidateOfficialToolChoice(ChatOptions{
		OfficialStrict: true, ToolChoice: "required",
		Thinking: map[string]any{"type": "disabled"},
	}); err != nil {
		t.Fatalf("关闭思考后 required 应允许: %v", err)
	}
	// 指定函数对象 + 默认思考 → 报错。
	if err := ValidateOfficialToolChoice(ChatOptions{
		OfficialStrict: true,
		ToolChoice:     map[string]any{"type": "function"},
	}); err == nil {
		t.Fatal("指定函数 + 默认思考应报错")
	}
	// 非严格模式不拦。
	if err := ValidateOfficialToolChoice(ChatOptions{ToolChoice: "required"}); err != nil {
		t.Fatalf("非严格模式不应拦: %v", err)
	}
}

func TestNormalizeToolChoiceOfficialPreservesObject(t *testing.T) {
	obj := map[string]any{"type": "function", "function": map[string]any{"name": "read"}}
	if got := NormalizeToolChoiceOfficial(obj); fmtSprint(got) != fmtSprint(obj) {
		t.Fatalf("对象应原样保留: %v", got)
	}
}

func fmtSprint(v any) string {
	return fmt.Sprint(v)
}
