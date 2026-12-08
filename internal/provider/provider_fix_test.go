package provider

import "testing"

func TestEffectiveToolChoiceMapsRequiredWhenThinking(t *testing.T) {
	if got := EffectiveToolChoice("required", ChatOptions{ReasoningEffort: "high"}); got != "auto" {
		t.Fatalf("thinking + required 应降级 auto，实际 %v", got)
	}
	if got := EffectiveToolChoice("required", ChatOptions{}); got != "required" {
		t.Fatalf("非思考模式应保留 required，实际 %v", got)
	}
	if got := EffectiveToolChoice("required", ChatOptions{
		Thinking:        map[string]any{"type": "disabled"},
		ReasoningEffort: "high",
	}); got != "required" {
		t.Fatalf("显式关闭思考时应保留 required，实际 %v", got)
	}
	if got := EffectiveToolChoice("auto", ChatOptions{ReasoningEffort: "max"}); got != "auto" {
		t.Fatalf("auto 不应被改写，实际 %v", got)
	}
}

func TestMergeConsecutiveToolAssistantsKeepsLaterReasoning(t *testing.T) {
	msgs := []map[string]any{
		{"role": "assistant", "content": nil, "reasoning_content": "t1", "tool_calls": []any{
			map[string]any{"id": "call_1", "type": "function"},
		}},
		{"role": "assistant", "content": nil, "reasoning_content": "t2", "tool_calls": []any{
			map[string]any{"id": "call_2", "type": "function"},
		}},
	}
	out := mergeConsecutiveToolAssistants(msgs)
	if len(out) != 1 {
		t.Fatalf("应合并成一条，实际 %d", len(out))
	}
	calls := asAnySlice(out[0]["tool_calls"])
	if len(calls) != 2 {
		t.Fatalf("tool_calls 应保留 2 个，实际 %d", len(calls))
	}
	if got := out[0]["reasoning_content"]; got != "t1\nt2" {
		t.Fatalf("后一条 thinking 丢了: %v", got)
	}
}
