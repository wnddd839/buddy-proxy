package gateway

import (
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/systemprompt"
)

// Service.Close 必须关闭 systemprompt Store：异步写队列只有这样才会在优雅退出前 flush，
// 关闭后继续 Append 也应被拒绝。
func TestServiceCloseClosesSystemPromptStore(t *testing.T) {
	store, err := systemprompt.OpenStore(t.TempDir(), 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{SystemPromptStore: store}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := store.Append(systemprompt.Event{At: time.Now().UnixMilli(), Status: 200}); err == nil {
		t.Fatal("Append after Service.Close should fail on closed store")
	}
}
