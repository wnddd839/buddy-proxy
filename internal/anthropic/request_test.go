package anthropic

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeRequest(t *testing.T, body string) *MessagesRequest {
	t.Helper()
	var req MessagesRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return &req
}

// system 数组应压成单条 system 消息，块之间以换行分隔
// （与 claude-proxy 的 extractSystemPrompt 同口径）。
func TestToChatSystemBlocks(t *testing.T) {
	req := decodeRequest(t, `{
		"model":"auto","max_tokens":10,
		"system":[{"type":"text","text":"You are Claude Code.","cache_control":{"type":"ephemeral"}},
		          {"type":"text","text":" Be brief."}],
		"messages":[{"role":"user","content":"hi"}]
	}`)
	chat := req.ToChat()
	if len(chat.Messages) != 2 {
		t.Fatalf("messages = %d, want 2: %+v", len(chat.Messages), chat.Messages)
	}
	want := "You are Claude Code.\n Be brief."
	if chat.Messages[0]["role"] != "system" || chat.Messages[0]["content"] != want {
		t.Fatalf("system = %q, want %q", chat.Messages[0]["content"], want)
	}
}

// 相邻块不得粘连：没有分隔符会把 "…for Claude." 和 "You are…" 拼成
// "…for Claude.You are…"，改变正文边界。
func TestToChatSystemBlocksNotGlued(t *testing.T) {
	req := decodeRequest(t, `{
		"model":"auto","max_tokens":10,
		"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."},
		          {"type":"text","text":"You are an agent working with the user."}],
		"messages":[{"role":"user","content":"hi"}]
	}`)
	chat := req.ToChat()
	got, _ := chat.Messages[0]["content"].(string)
	if strings.Contains(got, "Claude.You") {
		t.Fatalf("相邻块被粘连: %q", got)
	}
	if !strings.Contains(got, "Claude.\nYou are an agent") {
		t.Fatalf("块之间应有一个换行: %q", got)
	}
}

// tool_use → assistant.tool_calls；tool_result → tool 消息，且排在正文之前。
func TestToChatToolRoundTrip(t *testing.T) {
	req := decodeRequest(t, `{
		"model":"auto","max_tokens":10,
		"tools":[{"name":"get_weather","description":"weather","input_schema":{"type":"object"}}],
		"tool_choice":{"type":"auto"},
		"messages":[
			{"role":"user","content":"weather in Paris?"},
			{"role":"assistant","content":[
				{"type":"text","text":"Let me check."},
				{"type":"tool_use","id":"toolu_01","name":"get_weather","input":{"city":"Paris"}}]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"toolu_01","content":[{"type":"text","text":"18C"}]},
				{"type":"text","text":"thanks"}]}
		]
	}`)
	chat := req.ToChat()
	if len(chat.Messages) != 4 {
		t.Fatalf("messages = %d, want 4: %+v", len(chat.Messages), chat.Messages)
	}
	asst := chat.Messages[1]
	if asst["role"] != "assistant" || asst["content"] != "Let me check." {
		t.Fatalf("assistant wrong: %+v", asst)
	}
	calls, _ := asst["tool_calls"].([]map[string]any)
	if len(calls) != 1 || calls[0]["id"] != "toolu_01" {
		t.Fatalf("tool_calls = %+v", asst["tool_calls"])
	}
	fn, _ := calls[0]["function"].(map[string]any)
	if fn["name"] != "get_weather" || fn["arguments"] != `{"city":"Paris"}` {
		t.Fatalf("tool call wrong: %+v", calls[0])
	}
	tool := chat.Messages[2]
	if tool["role"] != "tool" || tool["tool_call_id"] != "toolu_01" || tool["content"] != "18C" {
		t.Fatalf("tool result wrong: %+v", tool)
	}
	if last := chat.Messages[3]; last["role"] != "user" || last["content"] != "thanks" {
		t.Fatalf("trailing user text wrong: %+v", last)
	}
	if len(chat.Tools) != 1 || chat.ToolChoice != "auto" {
		t.Fatalf("tools=%+v choice=%v", chat.Tools, chat.ToolChoice)
	}
}

func TestReasoningEffort(t *testing.T) {
	cases := map[string]string{
		`{"thinking":{"type":"disabled"}}`:                     "",
		`{"thinking":{"type":"enabled","budget_tokens":800}}`:  "low",
		`{"thinking":{"type":"enabled","budget_tokens":4000}}`: "medium",
		`{"thinking":{"type":"adaptive"}}`:                     "high",
		`{"output_config":{"effort":"max"}}`:                   "max",
	}
	for body, want := range cases {
		if got := decodeRequest(t, body).reasoningEffort(); got != want {
			t.Errorf("%s: effort = %q, want %q", body, got, want)
		}
	}
}
