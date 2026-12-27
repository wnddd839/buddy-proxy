package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

// 单行 SSE 必须有上限：上游发一条永不换行的超大 data 行时不能无限吃内存。
// 上限应足够容纳大工具参数（常见单帧整段 write 参数），但拒绝病态行。
func TestReadSSERejectsOversizedSingleLine(t *testing.T) {
	c := &Client{}
	huge := strings.Repeat("x", 17<<20)
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"" + huge + "\"}}]}\n\n"
	_, err := c.readSSE(strings.NewReader(body), ChatOptions{})
	if err == nil {
		t.Fatal("expected oversized SSE line to fail safely")
	}
	if !strings.Contains(err.Error(), "SSE line") || !strings.Contains(err.Error(), "exceed") {
		t.Fatalf("error should explain line limit, got %v", err)
	}
}

// 大但合理的单行（例如整段工具参数在一个 chunk 里）必须继续正常解析。
func TestReadSSEAcceptsLargeSingleLineToolArgs(t *testing.T) {
	c := &Client{}
	args := `{"content":"` + strings.Repeat("z", 2<<20) + `"}`
	frame := map[string]any{
		"choices": []any{map[string]any{"delta": map[string]any{
			"tool_calls": []any{map[string]any{
				"index": 0, "id": "call_big",
				"function": map[string]any{"name": "write", "arguments": args},
			}},
		}}},
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	body := "data: " + string(raw) + "\n\ndata: [DONE]\n\n"
	result, err := c.readSSE(strings.NewReader(body), ChatOptions{})
	if err != nil {
		t.Fatalf("readSSE: %v", err)
	}
	if len(result.Turn.ToolUses) != 1 || result.Turn.ToolUses[0].Name != "write" {
		t.Fatalf("tool uses = %+v", result.Turn.ToolUses)
	}
	if got := result.Turn.ToolUses[0].Input["content"]; got != strings.Repeat("z", 2<<20) {
		t.Fatalf("tool content length=%d want %d", len(got.(string)), 2<<20)
	}
}

// 多 chunk 的正文/思考/工具参数必须逐字节拼回完整结果（防止 Builder 重构改变语义）。
func TestReadSSEMultiChunkAccumulatesTextThinkingAndToolArgs(t *testing.T) {
	c := &Client{}
	var body strings.Builder
	var wantText, wantThinking strings.Builder
	for i := 0; i < 400; i++ {
		text := strings.Repeat("a", 128) + string(rune('A'+i%26))
		thinking := strings.Repeat("t", 64) + string(rune('a'+i%26))
		wantText.WriteString(text)
		wantThinking.WriteString(thinking)
		frame := map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
			"content": text, "reasoning_content": thinking,
		}}}}
		raw, _ := json.Marshal(frame)
		body.WriteString("data: ")
		body.Write(raw)
		body.WriteString("\n\n")
	}
	args := `{"command":"` + strings.Repeat("echo hi; ", 400) + `"}`
	for i := 0; i < len(args); i += 37 {
		end := i + 37
		if end > len(args) {
			end = len(args)
		}
		frame := map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
			"tool_calls": []any{map[string]any{
				"index": 0, "id": "call_1", "function": map[string]any{"name": "bash", "arguments": args[i:end]},
			}},
		}}}}
		raw, _ := json.Marshal(frame)
		body.WriteString("data: ")
		body.Write(raw)
		body.WriteString("\n\n")
	}
	body.WriteString("data: [DONE]\n\n")
	result, err := c.readSSE(strings.NewReader(body.String()), ChatOptions{})
	if err != nil {
		t.Fatalf("readSSE: %v", err)
	}
	if result.Turn.Text != wantText.String() {
		t.Fatalf("text mismatch: got %d bytes want %d", len(result.Turn.Text), wantText.Len())
	}
	if result.Turn.Thinking != wantThinking.String() {
		t.Fatalf("thinking mismatch: got %d bytes want %d", len(result.Turn.Thinking), wantThinking.Len())
	}
	if len(result.Turn.ToolUses) != 1 {
		t.Fatalf("tool uses=%+v", result.Turn.ToolUses)
	}
	if got := result.Turn.ToolUses[0].Input["command"]; got != strings.Repeat("echo hi; ", 400) {
		t.Fatalf("command mismatch: %v", got)
	}
}
