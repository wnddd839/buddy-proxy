package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/modelroute"
)

const (
	planFirstTimeout     = 25 * time.Second
	planFirstMaxTokens   = 16384
	planFirstMinTokens   = 1024
	planFirstInstruction = `只输出一个 JSON 计划，不要调用工具，不要输出其它文本：
{"goal":"...","allowed_files":["..."],"steps":["..."],"done_when":"..."}`
)

type planJSON struct {
	Goal         string   `json:"goal"`
	AllowedFiles []string `json:"allowed_files"`
	Steps        []string `json:"steps"`
	DoneWhen     string   `json:"done_when"`
}

// planFirstEligible 判断这次请求是否值得先跑一次计划段。
func (s *Server) planFirstEligible(opts gateway.CompleteOptions) bool {
	if s == nil || s.Svc == nil {
		return false
	}
	cfg := s.Svc.Config()
	if !cfg.PlanFirst {
		return false
	}
	if len(opts.Messages) == 0 || !hasNonEmptyTools(opts.Tools) {
		return false
	}
	// required 在思考模式下会被官方 API 直接 400；不浪费一次计划调用。
	switch strings.ToLower(strings.TrimSpace(fmt.Sprint(opts.ToolChoice))) {
	case "none", "required":
		return false
	}
	if modelroute.IsSessionTitleRequest(opts.Messages) {
		return false
	}
	if opts.RetryDepth != 0 {
		return false
	}
	if opts.MaxCompletionTokens > 0 && opts.MaxCompletionTokens < planFirstMinTokens {
		return false
	}
	if thinkingDisabled(opts) {
		return false
	}
	return true
}

func thinkingDisabled(opts gateway.CompleteOptions) bool {
	if opts.Thinking == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(fmt.Sprint(opts.Thinking["type"]))) {
	case "disabled", "none", "off":
		return true
	}
	return false
}

func hasNonEmptyTools(tools any) bool {
	switch v := tools.(type) {
	case nil:
		return false
	case []map[string]any:
		return len(v) > 0
	case []any:
		return len(v) > 0
	default:
		return true
	}
}

// buildPlanOpts 构造计划段请求：不流式、不带任何回调、独立 outcome、
// 只出计划、低档思考、单独预算。
func buildPlanOpts(opts gateway.CompleteOptions, effort string) gateway.CompleteOptions {
	plan := opts
	plan.Stream = false
	plan.OnDelta = nil
	plan.OnThinkingDelta = nil
	plan.OnEvent = nil
	plan.DeliverToolDeltas = false
	plan.SystemOutcome = &gateway.SystemPromptOutcome{}
	plan.RequestID = opts.RequestID + "-plan"
	plan.ToolChoice = "none"
	plan.ReasoningEffort = effort
	plan.Reasoning = nil
	plan.Thinking = nil
	plan.MaxCompletionTokens = planFirstMaxTokens
	msgs := make([]map[string]any, 0, len(opts.Messages)+1)
	msgs = append(msgs, opts.Messages...)
	msgs = append(msgs, map[string]any{"role": "user", "content": planFirstInstruction})
	plan.Messages = msgs
	return plan
}

// validatePlan 解析并校验计划 JSON；允许 ```json 围栏。
func validatePlan(text string) (planJSON, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return planJSON{}, false
	}
	if strings.HasPrefix(text, "```") {
		if i := strings.Index(text, "\n"); i >= 0 {
			text = text[i+1:]
		}
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "```"))
	}
	var plan planJSON
	if err := json.Unmarshal([]byte(text), &plan); err != nil {
		return planJSON{}, false
	}
	if strings.TrimSpace(plan.Goal) == "" || len(plan.AllowedFiles) == 0 {
		return planJSON{}, false
	}
	return plan, true
}

// applyPlanFirst 先跑计划段；任何失败都原样返回，交给普通单段请求。
func (s *Server) applyPlanFirst(ctx context.Context, opts gateway.CompleteOptions) gateway.CompleteOptions {
	effort := s.Svc.Config().PlanFirstEffort
	if effort == "" {
		effort = "low"
	}
	planOpts := buildPlanOpts(opts, effort)
	planCtx, cancel := context.WithTimeout(ctx, planFirstTimeout)
	defer cancel()
	res, err := s.Svc.CompleteFromPool(planCtx, planOpts)
	if err != nil || len(res.Turn.ToolUses) > 0 {
		return opts
	}
	if _, ok := validatePlan(res.Turn.Text); !ok {
		return opts
	}

	origModel := opts.Model
	if res.RoutedModel != "" {
		opts.Model = res.RoutedModel
		// 只有真的发生了路由才置 RoutedFrom：否则会让用量记录误报 routedModel。
		opts.RoutedFrom = origModel
	}
	if res.Account.Site != "" {
		opts.Site = res.Account.Site
	}
	opts.AccountID = res.AccountID

	assistant := map[string]any{"role": "assistant", "content": res.Turn.Text}
	if res.Turn.Thinking != "" {
		assistant["reasoning_content"] = res.Turn.Thinking
	}
	msgs := make([]map[string]any, 0, len(opts.Messages)+2)
	msgs = append(msgs, opts.Messages...)
	msgs = append(msgs, assistant, map[string]any{
		"role": "user", "content": "按 PLAN_JSON 执行；写文件前核对 allowed_files",
	})
	opts.Messages = msgs
	return opts
}
