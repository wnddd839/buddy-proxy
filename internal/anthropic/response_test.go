package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestResponseFromTurn(t *testing.T) {
	turn := provider.Turn{
		Thinking:   "hmm",
		Text:       "hello",
		ToolUses:   []provider.ToolUse{{ID: "call_1", Name: "read", Input: map[string]any{"p": "x"}}},
		StopReason: "tool_use",
		Usage:      provider.Usage{PromptTokens: 100, CompletionTokens: 7, CacheReadInputTokens: 60},
	}
	resp := ResponseFromTurn(turn, "msg_1", "auto")
	if len(resp.Content) != 3 {
		t.Fatalf("content = %+v", resp.Content)
	}
	if _, ok := resp.Content[0].(ThinkingBlock); !ok {
		t.Fatalf("thinking must be first: %T", resp.Content[0])
	}
	tool, ok := resp.Content[2].(ToolUseBlock)
	if !ok || tool.ID != "toolu_1" || tool.Name != "read" {
		t.Fatalf("tool block wrong: %+v", resp.Content[2])
	}
	if resp.StopReason != "tool_use" {
		t.Fatalf("stop_reason = %q", resp.StopReason)
	}
	// Anthropic 口径：input_tokens 不含 cache_read。
	if resp.Usage.InputTokens != 40 || resp.Usage.CacheReadInputTokens != 60 || resp.Usage.OutputTokens != 7 {
		t.Fatalf("usage wrong: %+v", resp.Usage)
	}
}

func TestStreamSequence(t *testing.T) {
	b := NewStreamBuilder("msg_1", "auto")
	var events []StreamEvent
	events = append(events, b.Start(Usage{InputTokens: 12})...)
	events = append(events, b.Thinking("th")...)
	events = append(events, b.Text("he")...)
	events = append(events, b.Text("llo")...)
	events = append(events, b.Tool("toolu_1", "read", map[string]any{"p": "x"})...)
	events = append(events, b.Finish(provider.Turn{Text: "hello", ToolUses: []provider.ToolUse{{ID: "toolu_1", Name: "read", Input: map[string]any{"p": "x"}}}, StopReason: "tool_use", Usage: provider.Usage{CompletionTokens: 5}})...)

	var names []string
	for _, ev := range events {
		names = append(names, ev.Event)
		raw, err := json.Marshal(ev.Data)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"type":"`+ev.Event+`"`) {
			t.Errorf("data.type mismatch for %s: %s", ev.Event, raw)
		}
	}
	want := strings.Join([]string{
		"message_start",
		"content_block_start", "content_block_delta", // thinking
		"content_block_start", "content_block_delta", "content_block_delta", // text
		"content_block_start", "content_block_delta", // tool_use
		"content_block_stop", "content_block_stop", "content_block_stop",
		"message_delta", "message_stop",
	}, ",")
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("sequence:\n got %s\nwant %s", got, want)
	}
	// 已完整下发的工具参数不得在 Finish 里重复。
	args := 0
	for _, ev := range events {
		d, ok := ev.Data.(contentBlockDeltaEvent)
		if !ok {
			continue
		}
		if j, isJSON := d.Delta.(inputJSONDelta); isJSON && j.PartialJSON != "" {
			args++
		}
	}
	if args != 1 {
		t.Fatalf("tool argument deltas = %d, want 1", args)
	}
}

// 复现：上游按 OpenAI 形态分片下发工具调用，只有首片带 id/name，后续片只有
// index。修复前每个后续片都被当成新工具开块，块名落成占位的 "tool"，
// 客户端报 "No such tool available: tool"。
func TestStreamToolDeltasWithIndexOnlyFragments(t *testing.T) {
	b := NewStreamBuilder("msg_1", "auto")
	var events []StreamEvent
	events = append(events, b.Start(Usage{})...)
	events = append(events, b.ToolDelta("call_1", "Read", "", 0)...)
	events = append(events, b.ToolDelta("", "", `{"file_`, 0)...)
	events = append(events, b.ToolDelta("", "", `path":"a"}`, 0)...)
	events = append(events, b.Finish(provider.Turn{
		ToolUses:   []provider.ToolUse{{ID: "call_1", Name: "Read", Input: map[string]any{"file_path": "a"}}},
		StopReason: "tool_use",
	})...)

	var (
		starts   []toolUseBlockStart
		args     string
		stopSeen int
	)
	for _, ev := range events {
		switch d := ev.Data.(type) {
		case contentBlockStartEvent:
			if block, ok := d.ContentBlock.(toolUseBlockStart); ok {
				starts = append(starts, block)
			}
		case contentBlockDeltaEvent:
			if j, ok := d.Delta.(inputJSONDelta); ok {
				args += j.PartialJSON
			}
		case contentBlockStopEvent:
			stopSeen++
		}
	}
	if len(starts) != 1 {
		t.Fatalf("tool_use blocks = %d, want exactly 1: %+v", len(starts), starts)
	}
	if starts[0].Name != "Read" || starts[0].ID != "toolu_1" {
		t.Fatalf("block identity wrong (this is the 'No such tool available: tool' bug): %+v", starts[0])
	}
	if want := `{"file_path":"a"}`; args != want {
		t.Fatalf("arguments = %q, want %q", args, want)
	}
	if stopSeen != 1 {
		t.Fatalf("content_block_stop = %d, want 1", stopSeen)
	}
}
