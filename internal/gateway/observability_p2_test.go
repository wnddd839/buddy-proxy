package gateway

import (
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/watch"
)

func newWatchTestMonitor() *watch.Monitor {
	cfg := watch.DefaultConfig()
	cfg.Enabled = true
	cfg.Window = 5
	cfg.Baseline = 5
	cfg.MinSample = 2
	return watch.New(cfg, nil, nil)
}

// 标题改写会在网关内清掉 reasoning 字段（轻量模型不接受这些字段），
// 客户端原始请求却带着 reasoning_effort —— 这类样本不是「上游思考消失」，
// 必须作为 ReasoningOptional 从缺失率分母里排除。
func TestRecordChatMarksTitleRewriteReasoningOptional(t *testing.T) {
	mon := newWatchTestMonitor()
	svc := &Service{Watch: mon}
	svc.RecordChat(ChatRecordInput{
		Started:            time.Now(),
		Model:              "deepseek-v4.1-flash",
		Ok:                 true,
		ReasoningRequested: true,
		ReasoningEffort:    "high",
		TitleRewrite:       true,
		Usage:              provider.Usage{PromptTokens: 10, CompletionTokens: 20},
	})
	st := mon.Evaluate(t.Context())
	if st.Metrics.ReasoningAsked != 0 || st.Metrics.ReasoningMissed != 0 {
		t.Fatalf("标题改写请求不应计入推理缺失率：%+v", st.Metrics)
	}
}

// 客户端要求了档位，但实际发往上游的 reasoning_effort 为空（网关主动清掉），
// 上游本来就不会被要求产出推理，同样不应算「推理缺失」。
func TestRecordChatDroppedUpstreamReasoningIsOptional(t *testing.T) {
	mon := newWatchTestMonitor()
	svc := &Service{Watch: mon}
	svc.RecordChat(ChatRecordInput{
		Started:            time.Now(),
		Model:              "deepseek-v4.1-flash",
		Ok:                 true,
		ReasoningRequested: true,
		ReasoningEffort:    "high",
		ReasoningTier:      "",
		Usage:              provider.Usage{PromptTokens: 10, CompletionTokens: 20},
	})
	st := mon.Evaluate(t.Context())
	if st.Metrics.ReasoningAsked != 0 || st.Metrics.ReasoningMissed != 0 {
		t.Fatalf("未向上游发出 reasoning_effort 的样本不应计入缺失率：%+v", st.Metrics)
	}
}

// 反向保护：真正向上游发过 reasoning_effort 却没回 reasoning_tokens，仍然必须计入。
func TestRecordChatCountsReasoningWhenSentUpstream(t *testing.T) {
	mon := newWatchTestMonitor()
	svc := &Service{Watch: mon}
	svc.RecordChat(ChatRecordInput{
		Started:            time.Now(),
		Model:              "deepseek-v4.1-flash",
		Ok:                 true,
		ReasoningRequested: true,
		ReasoningEffort:    "high",
		ReasoningTier:      "high",
		Usage:              provider.Usage{PromptTokens: 10, CompletionTokens: 20},
	})
	st := mon.Evaluate(t.Context())
	if st.Metrics.ReasoningAsked != 1 || st.Metrics.ReasoningMissed != 1 {
		t.Fatalf("已向上游要求推理却缺失时仍应计入：%+v", st.Metrics)
	}
}
