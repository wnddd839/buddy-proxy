package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

// 端到端：第一轮上游返回 reasoning + tool_call，网关缓存；
// 第二轮客户端历史里有 tool_call 但没有 reasoning_content，网关必须补回去。
func TestCompleteFromPoolHydratesReasoningFromCache(t *testing.T) {
	svc := New(config.Config{Site: "domestic", AccountsPath: t.TempDir() + "/accounts.json"},
		slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })
	if _, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "cache", Site: "domestic", BearerToken: "token-cache", Enabled: true,
	})); err != nil {
		t.Fatal(err)
	}

	const sse = "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"先读文件\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read\",\"arguments\":\"{}\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n"
	transport := &scriptedChatTransport{rawBodyByAuth: map[string]string{"token-cache": sse}}
	svc.Provider.HTTP = &http.Client{Transport: transport}
	tools := []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":       "read",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}}

	_, err := svc.CompleteFromPool(context.Background(), CompleteOptions{
		Model: "auto", SessionKey: "conv-cache", Tools: tools,
		Messages: []map[string]any{{"role": "user", "content": "q"}},
	})
	if err != nil {
		t.Fatalf("first call: %v", err)
	}

	_, err = svc.CompleteFromPool(context.Background(), CompleteOptions{
		Model: "auto", SessionKey: "conv-cache", Tools: tools,
		Messages: []map[string]any{
			{"role": "user", "content": "q"},
			{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": "call_1", "type": "function",
				"function": map[string]any{"name": "read", "arguments": "{}"},
			}}},
			{"role": "tool", "tool_call_id": "call_1", "content": "ok"},
		},
	})
	if err != nil {
		t.Fatalf("second call: %v", err)
	}

	bodies := transport.snapshotBodies()
	if len(bodies) < 2 {
		t.Fatalf("captured %d bodies", len(bodies))
	}
	if !strings.Contains(bodies[1], `"reasoning_content":"先读文件"`) {
		t.Fatalf("second body missing hydrated reasoning_content: %s", bodies[1])
	}
}
