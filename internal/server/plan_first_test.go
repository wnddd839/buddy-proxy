package server

import (
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/modelroute"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func planTestOpts() gateway.CompleteOptions {
	return gateway.CompleteOptions{
		Model: "auto",
		Messages: []map[string]any{
			{"role": "user", "content": "改一下 README"},
		},
		Tools: []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name":       "read",
				"parameters": map[string]any{"type": "object", "properties": map[string]any{}},
			},
		}},
	}
}

func TestPlanFirstEligible(t *testing.T) {
	srv := systemPromptTestServer(t)
	opts := planTestOpts()

	if srv.planFirstEligible(opts) {
		t.Fatal("默认关闭时不应触发")
	}
	srv.Svc.SetPlanFirst(true)
	if !srv.planFirstEligible(opts) {
		t.Fatal("开启且带工具时应触发")
	}

	cases := []struct {
		name string
		mod  func(*gateway.CompleteOptions)
	}{
		{"无工具", func(o *gateway.CompleteOptions) { o.Tools = nil }},
		{"tool_choice=none", func(o *gateway.CompleteOptions) { o.ToolChoice = "none" }},
		{"tool_choice=required", func(o *gateway.CompleteOptions) { o.ToolChoice = "required" }},
		{"标题请求", func(o *gateway.CompleteOptions) {
			o.Messages = []map[string]any{{"role": "user", "content": modelroute.SessionTitlePrefix + " []"}}
		}},
		{"重试链", func(o *gateway.CompleteOptions) { o.RetryDepth = 1 }},
		{"预算太小", func(o *gateway.CompleteOptions) { o.MaxCompletionTokens = 500 }},
		{"思考被关闭", func(o *gateway.CompleteOptions) {
			o.Thinking = map[string]any{"type": "disabled"}
		}},
		{"flat effort=none", func(o *gateway.CompleteOptions) { o.ReasoningEffort = "none" }},
		{"object effort=none", func(o *gateway.CompleteOptions) {
			o.Reasoning = map[string]any{"effort": "none"}
		}},
	}
	for _, c := range cases {
		o := planTestOpts()
		c.mod(&o)
		if srv.planFirstEligible(o) {
			t.Fatalf("%s: 不应触发", c.name)
		}
	}
}

func TestValidatePlan(t *testing.T) {
	valid := `{"goal":"改 README","allowed_files":["README.md"],"steps":["读","改"],"done_when":"测试通过"}`
	if p, ok := validatePlan(valid); !ok || p.Goal != "改 README" {
		t.Fatalf("valid plan rejected: %+v %v", p, ok)
	}
	fenced := "```json\n" + valid + "\n```"
	if _, ok := validatePlan(fenced); !ok {
		t.Fatal("fenced plan should pass")
	}
	for _, bad := range []string{
		"",
		"not json",
		`{"goal":"x","allowed_files":[],"steps":["s"],"done_when":"d"}`,
		`{"goal":"x","allowed_files":[""],"steps":["s"],"done_when":"d"}`,
		`{"goal":"x","allowed_files":["f"],"steps":[],"done_when":"d"}`,
		`{"goal":"x","allowed_files":["f"],"steps":["s"]}`,
		`{"steps":["x"]}`,
	} {
		if _, ok := validatePlan(bad); ok {
			t.Fatalf("bad plan accepted: %q", bad)
		}
	}
}

func TestBuildPlanOptsIsolatesCallbacksAndOutcome(t *testing.T) {
	opts := planTestOpts()
	opts.Stream = true
	opts.OnDelta = func(string) {}
	opts.OnThinkingDelta = func(string) {}
	opts.OnEvent = func(provider.Event) {}
	opts.DeliverToolDeltas = true
	opts.SystemOutcome = &gateway.SystemPromptOutcome{}
	opts.RequestID = "req-1"

	plan := buildPlanOpts(opts, "low")
	if plan.Stream || plan.OnDelta != nil || plan.OnThinkingDelta != nil ||
		plan.OnEvent != nil || plan.DeliverToolDeltas {
		t.Fatalf("计划段泄漏回调: %+v", plan)
	}
	if plan.SystemOutcome == opts.SystemOutcome {
		t.Fatal("计划段必须使用独立 SystemOutcome")
	}
	if plan.RequestID != "req-1-plan" {
		t.Fatalf("RequestID=%q", plan.RequestID)
	}
	if plan.ToolChoice != "none" || plan.ReasoningEffort != "low" ||
		plan.MaxCompletionTokens != planFirstMaxTokens {
		t.Fatalf("计划段参数不对: %+v", plan)
	}
	if len(plan.Messages) != len(opts.Messages)+1 {
		t.Fatalf("计划段消息数=%d", len(plan.Messages))
	}
	if len(opts.Messages) != 1 {
		t.Fatal("不能改写调用方消息切片")
	}
}

func TestPlanFirstCircuitBreaker(t *testing.T) {
	srv := systemPromptTestServer(t)
	srv.Svc.SetContextCalibration(true)
	opts := planTestOpts()
	if !srv.planFirstEligible(opts) {
		t.Fatal("开启后应 eligible")
	}
	for i := 0; i < planFirstFailureThreshold; i++ {
		srv.notePlanFirstResult(false)
	}
	if srv.planFirstEligible(opts) {
		t.Fatal("连续失败后应进入冷却")
	}
	srv.notePlanFirstResult(true)
	if !srv.planFirstEligible(opts) {
		t.Fatal("成功后应解除冷却")
	}
}
