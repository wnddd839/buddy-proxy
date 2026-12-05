package server

import (
	"context"

	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/openai"
)

// completeMessagesWithSearch 处理声明了 Anthropic 服务端联网搜索工具的请求。
//
// 上游 chat 不支持服务端工具，代理把它桥接成内部 function，由模型决定是否
// 搜索；调用时在代理内执行官方搜索并回填结果，再跑一轮出最终答案。与
// Responses 的内置搜索是同一条闭环（见 prepareBuiltinSearch 的说明）。
func (s *Server) completeMessagesWithSearch(
	ctx context.Context,
	opts gateway.CompleteOptions,
	hostedSearch bool,
) (gateway.CompleteResult, error) {
	if !hostedSearch {
		return s.Svc.CompleteFromPool(ctx, opts)
	}
	searchCtx, cancel := context.WithTimeout(ctx, responsesSearchOverallTimeout)
	defer cancel()
	// 与 completeWithRequestedSearch 相同：每轮搜索用独立 outcome，把最终一轮的
	// 形态写回调用方共享的指针，成功 / 失败路径的用量明细都能拿到回填值。
	roundOpts, result, err := s.prepareBuiltinSearch(searchCtx, opts, opts.Site)
	if opts.SystemOutcome != nil && roundOpts.SystemOutcome != nil {
		*opts.SystemOutcome = *roundOpts.SystemOutcome
	}
	if err != nil {
		return gateway.CompleteResult{}, err
	}
	return *result, nil
}

// messagesTools 把 Anthropic 工具列表交给 openai.ChatSearchTools 收敛：
// 声明了服务端搜索时追加内部搜索 function，返回 (tools, 是否执行搜索闭环)。
func messagesTools(tools []map[string]any, hostedSearch bool, choice any) (any, bool, error) {
	var raw any
	if len(tools) > 0 {
		raw = tools
	}
	return openai.ChatSearchTools(raw, hostedSearch, choice)
}
