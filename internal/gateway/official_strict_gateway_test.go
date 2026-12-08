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

// 严格官方模式：默认 thinking enabled + high、只发 max_tokens、tools 非空。
func TestOfficialStrictBody(t *testing.T) {
	svc := New(config.Config{Site: "domestic", AccountsPath: t.TempDir() + "/accounts.json"},
		slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })
	if _, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "strict", Site: "domestic", BearerToken: "token-strict", Enabled: true,
	})); err != nil {
		t.Fatal(err)
	}
	transport := &scriptedChatTransport{}
	svc.Provider.HTTP = &http.Client{Transport: transport}
	svc.SetDeepSeekOfficialStrict(true)

	tools := []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":       "read",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}}
	_, err := svc.CompleteFromPool(context.Background(), CompleteOptions{
		Model:               "auto",
		SessionKey:          "conv-strict",
		Tools:               tools,
		MaxCompletionTokens: 2048,
		Messages:            []map[string]any{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	bodies := transport.snapshotBodies()
	if len(bodies) == 0 {
		t.Fatal("没有捕获到上游 body")
	}
	body := bodies[0]
	for _, want := range []string{`"thinking":{"type":"enabled"}`, `"reasoning_effort":"high"`, `"max_tokens":2048`} {
		if !strings.Contains(body, want) {
			t.Fatalf("body 缺少 %s: %s", want, body)
		}
	}
	if strings.Contains(body, "max_completion_tokens") {
		t.Fatalf("严格模式不应发 max_completion_tokens: %s", body)
	}
	if strings.Contains(body, `"reasoning":`) {
		t.Fatalf("严格模式不应发 reasoning 对象: %s", body)
	}
}
