package gateway

import (
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestReasoningCacheRememberAndHydrate(t *testing.T) {
	c := newReasoningCache(16, time.Hour)
	c.now = func() time.Time { return time.Unix(1000, 0) }
	c.rememberTurn("s1", provider.Turn{
		Thinking: "先读文件",
		Text:     "我看一下",
		ToolUses: []provider.ToolUse{{ID: "call_1", Name: "read"}},
	}, "")

	msgs := []map[string]any{
		{"role": "assistant", "content": nil, "tool_calls": []any{
			map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "read", "arguments": "{}"}},
		}},
		{"role": "tool", "tool_call_id": "call_1", "content": "ok"},
	}
	c.hydrateMessages("s1", msgs, true)
	if msgs[0]["reasoning_content"] != "先读文件" {
		t.Fatalf("tool_call 对应的 thinking 未注入: %+v", msgs[0])
	}
}

func TestReasoningCacheContentKey(t *testing.T) {
	c := newReasoningCache(16, time.Hour)
	prev := map[string]any{"role": "user", "content": "问题"}
	c.rememberTurn("s1", provider.Turn{Thinking: "结论", Text: "最终回答"}, messageFingerprint(prev))
	msgs := []map[string]any{prev, {"role": "assistant", "content": "最终回答"}}
	c.hydrateMessages("s1", msgs, true)
	if msgs[1]["reasoning_content"] != "结论" {
		t.Fatalf("无 tool_call 的 assistant 未按内容+前文匹配: %+v", msgs[1])
	}
}

func TestReasoningCacheDuplicateTextDifferentPrev(t *testing.T) {
	c := newReasoningCache(16, time.Hour)
	prevA := map[string]any{"role": "tool", "tool_call_id": "call_a", "content": "A"}
	prevB := map[string]any{"role": "tool", "tool_call_id": "call_b", "content": "B"}
	c.rememberTurn("s1", provider.Turn{Thinking: "thoughtA", Text: "Done."}, messageFingerprint(prevA))
	c.rememberTurn("s1", provider.Turn{Thinking: "thoughtB", Text: "Done."}, messageFingerprint(prevB))

	msgs := []map[string]any{
		prevA, {"role": "assistant", "content": "Done."},
		prevB, {"role": "assistant", "content": "Done."},
	}
	c.hydrateMessages("s1", msgs, true)
	if msgs[1]["reasoning_content"] != "thoughtA" {
		t.Fatalf("第一处 Done. 注入了错误 thinking: %v", msgs[1]["reasoning_content"])
	}
	if msgs[3]["reasoning_content"] != "thoughtB" {
		t.Fatalf("第二处 Done. 注入了错误 thinking: %v", msgs[3]["reasoning_content"])
	}
}

func TestReasoningCacheDoesNotOverwrite(t *testing.T) {
	c := newReasoningCache(16, time.Hour)
	c.rememberTurn("s1", provider.Turn{Thinking: "缓存", ToolUses: []provider.ToolUse{{ID: "call_1"}}}, "")
	msgs := []map[string]any{{
		"role": "assistant", "reasoning_content": "客户端自带",
		"tool_calls": []any{map[string]any{"id": "call_1"}},
	}}
	c.hydrateMessages("s1", msgs, true)
	if msgs[0]["reasoning_content"] != "客户端自带" {
		t.Fatal("不能覆盖客户端已有字段")
	}
}

func TestReasoningCacheRequiresToolsAndSession(t *testing.T) {
	c := newReasoningCache(16, time.Hour)
	c.rememberTurn("s1", provider.Turn{Thinking: "t", ToolUses: []provider.ToolUse{{ID: "call_1"}}}, "")
	msgs := []map[string]any{{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_1"}}}}
	c.hydrateMessages("s1", msgs, false)
	if _, ok := msgs[0]["reasoning_content"]; ok {
		t.Fatal("不带 tools 的请求不该注入")
	}
	c.hydrateMessages("", msgs, true)
	if _, ok := msgs[0]["reasoning_content"]; ok {
		t.Fatal("无 session 不该注入")
	}
}

func TestReasoningCacheTTL(t *testing.T) {
	c := newReasoningCache(16, time.Minute)
	base := time.Unix(2000, 0)
	c.now = func() time.Time { return base }
	c.rememberTurn("s1", provider.Turn{Thinking: "t", ToolUses: []provider.ToolUse{{ID: "call_1"}}}, "")
	base = base.Add(2 * time.Minute)
	msgs := []map[string]any{{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_1"}}}}
	c.hydrateMessages("s1", msgs, true)
	if _, ok := msgs[0]["reasoning_content"]; ok {
		t.Fatal("过期条目不该注入")
	}
}

func TestReasoningCacheStats(t *testing.T) {
	c := newReasoningCache(16, time.Hour)
	c.rememberTurn("s1", provider.Turn{Thinking: "t", ToolUses: []provider.ToolUse{{ID: "call_1"}}}, "")
	msgs := []map[string]any{{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_1"}}}}
	c.hydrateMessages("s1", msgs, true)
	c.hydrateMessages("s1", []map[string]any{{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_2"}}}}, true)
	st := c.stats()
	if st.Hits != 1 || st.Misses != 1 || st.Entries == 0 || st.Bytes == 0 {
		t.Fatalf("stats=%+v", st)
	}
}

func TestReasoningCacheEvictsLeastRecentlyUsed(t *testing.T) {
	c := newReasoningCache(2, time.Hour)
	base := time.Unix(3000, 0)
	c.now = func() time.Time { return base }
	c.put("s1", "tool:a", "ta")
	base = base.Add(time.Second)
	c.put("s1", "tool:b", "tb")
	base = base.Add(time.Second)
	if _, ok := c.get("s1", "tool:a"); !ok {
		t.Fatal("a 应命中")
	}
	base = base.Add(time.Second)
	c.put("s1", "tool:c", "tc")
	if _, ok := c.get("s1", "tool:a"); !ok {
		t.Fatal("刚被读过的 a 不应被淘汰")
	}
	if _, ok := c.get("s1", "tool:b"); ok {
		t.Fatal("最久未使用的 b 应被淘汰")
	}
}

func TestReasoningCacheByteBudget(t *testing.T) {
	c := newReasoningCache(16, time.Hour)
	c.maxBytes = 10
	c.put("s1", "tool:a", "12345")
	c.put("s1", "tool:b", "67890")
	c.put("s1", "tool:c", "abcdefghij")
	if _, ok := c.get("s1", "tool:a"); ok {
		t.Fatal("超出字节预算时应淘汰旧条目")
	}
	if c.stats().Bytes > c.maxBytes {
		t.Fatalf("bytes=%d > max=%d", c.stats().Bytes, c.maxBytes)
	}
}

func TestReasoningCacheCloneMessages(t *testing.T) {
	in := []map[string]any{{"role": "user", "content": "x"}}
	out := cloneMessages(in)
	out[0]["content"] = "y"
	if in[0]["content"] != "x" {
		t.Fatal("cloneMessages 必须复制 map")
	}
}
