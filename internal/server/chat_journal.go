package server

import (
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

func (s *Server) newProxyRequestID() string {
	return strutil.RandomHex(16)
}

func (s *Server) recordChatJournal(
	started time.Time,
	proxyID string,
	opts gateway.CompleteOptions,
	publicModel string,
	stream bool,
	ok bool,
	errMsg string,
	usage provider.Usage,
	result *gateway.CompleteResult,
) {
	if s == nil || s.Svc == nil {
		return
	}
	// 显式传 thinking:{type:disabled} 时，别把不思考误判成退化。
	reasoningRequested := provider.ReasoningRequested(provider.ChatOptions{
		ReasoningEffort: opts.ReasoningEffort, Reasoning: opts.Reasoning, Thinking: opts.Thinking,
	})

	input := gateway.ChatRecordInput{
		Started:        started,
		ProxyRequestID: proxyID,
		SessionKey:     opts.SessionKey,
		SessionLabel:   opts.SessionLabel,
		Model:          strutil.First(publicModel, opts.Model, "auto"),
		// 实际发给上游的模型：与客户端请求的不同时才有意义（标题改写 / 模型路由）。
		RoutedModel: func() string {
			if opts.RoutedFrom != "" && opts.Model != "" {
				return opts.Model
			}
			return ""
		}(),
		Stream: stream,
		Ok:     ok,
		// 成功但没有结果的记录来自客户端取消，仍记账，但不作为完成样本监测。
		Canceled:           ok && result == nil,
		ErrMsg:             strings.TrimSpace(errMsg),
		Usage:              usage,
		ReasoningRequested: reasoningRequested,
		ReasoningEffort:    effectiveEffort(opts.ReasoningEffort, opts.Reasoning),
	}
	if result != nil {
		input.Trace = result.Trace
		input.Account = result.Account
		input.AccountID = result.AccountID
		input.RoutedModel = result.RoutedModel
	}
	// system 形态由 CompleteFromPool 回填到共享指针里；同一行用量明细能显示
	// keep / fold / fold(降级)，与 06 面板按 ProxyRequestID 互查。
	if outcome := opts.SystemOutcome; outcome != nil {
		input.SystemForm = outcome.Form
		input.SystemFp = outcome.Fingerprint
		input.SystemDegraded = outcome.Degraded
		input.SystemStripped = outcome.Stripped
		input.StripScope = outcome.StripScope
		input.IO = outcome.IO
		// OutObserved 是「出站确实发生过」的显式证据（provider 在构造出站
		// payload 之后置位）。没有它，I3/I4 分不开「没发」与「发出去但丢光了」。
		if outcome.IO != nil {
			input.OutObserved = outcome.IO.OutObserved
			attempts := outcome.IO.UpstreamReasoningEfforts
			if reasoningRequested && len(attempts) > 0 {
				input.ReasoningTier = attempts[len(attempts)-1]
			}
		}
	}
	if result != nil {
		input.UpstreamModel = result.UpstreamModel
	}
	// 分词器指纹挂在 SystemOutcome.IO 上（CompleteFromPool 每轮共享同一指针）。
	if outcome := opts.SystemOutcome; outcome != nil {
		input.Tok = outcome.IO
	}
	// 带 tools 的请求：prompt_tokens 含工具定义，入站字符数不含 ⇒
	// I10/I11 的比例判据会被虚高污染，必须标记。
	input.HasTools = opts.Tools != nil
	// system 被复制进 user 时同理（分子多一份 system 长度）。
	input.SystemEchoed = s.Svc.TokFingerprintEchoed()
	input.TitleRewrite = opts.RoutedFrom != "" && opts.TitleRewrite
	input.UsageSource = usage.Source
	s.Svc.RecordChat(input)
}

// effectiveEffort 取客户端实际生效的档位：扁平字段优先，其次对象里的 effort。
// 与 provider.ApplyReasoningFields 的取值顺序保持一致。
func effectiveEffort(flat string, obj map[string]any) string {
	if v := strings.TrimSpace(flat); v != "" {
		return v
	}
	if obj != nil {
		if raw, ok := obj["effort"]; ok {
			if s, ok := raw.(string); ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
