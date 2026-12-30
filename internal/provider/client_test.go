package provider_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestResolveProtocolDirectImageEndpoint(t *testing.T) {
	got := provider.ResolveProtocolDirectImageEndpoint(provider.ChatOptions{
		Site:        "domestic",
		Product:     "workbuddy",
		APIEndpoint: "https://copilot.tencent.com/v2/chat/completions",
	}, "/v2/images/generations")
	if got != "https://copilot.tencent.com/v2/images/generations" {
		t.Fatalf("endpoint=%s", got)
	}
}

func TestResolveProtocolDirectBillingEndpoint(t *testing.T) {
	opts := provider.ChatOptions{
		Site:        "domestic",
		APIEndpoint: "https://copilot.tencent.com/v2/chat/completions",
	}
	got := provider.ResolveProtocolDirectBillingEndpoint(opts, "/v2/billing/meter/daily-checkin")
	want := "https://copilot.tencent.com/v2/billing/meter/daily-checkin"
	if got != want {
		t.Fatalf("billing endpoint=%s want=%s", got, want)
	}

	opts.APIEndpoint = "https://copilot.tencent.com/v2"
	got = provider.ResolveProtocolDirectBillingEndpoint(opts, "/v2/billing/meter/daily-checkin")
	want = "https://copilot.tencent.com/v2/billing/meter/daily-checkin"
	if got != want {
		t.Fatalf("dedup billing endpoint=%s want=%s", got, want)
	}
}

func TestResolveProtocolDirectDomestic(t *testing.T) {
	opts := provider.ChatOptions{
		Site:    "domestic",
		BaseURL: "https://www.codebuddy.cn",
		Domain:  "www.codebuddy.cn", // portal host must not win over chat endpoint
	}
	endpoint := provider.ResolveProtocolDirectEndpoint(opts)
	if endpoint != "https://copilot.tencent.com/v2/chat/completions" {
		t.Fatalf("unexpected endpoint: %s", endpoint)
	}
	domain := provider.ResolveProtocolDirectDomain(opts)
	if domain != "copilot.tencent.com" {
		t.Fatalf("unexpected domain: %s", domain)
	}
}

func TestAccountSiteBeatsProxyBaseURL(t *testing.T) {
	// Domestic account must stay on CN chat host even if process BaseURL is global
	// (overseas VPS / VPN / mis-set CODEBUDDY_BASE_URL).
	domestic := provider.ChatOptions{
		Site:        "domestic",
		BaseURL:     "https://www.codebuddy.ai",
		APIEndpoint: "https://www.codebuddy.ai/v2/chat/completions",
	}
	if provider.RegionOf(domestic) != "domestic" {
		t.Fatalf("region=%s", provider.RegionOf(domestic))
	}
	if got := provider.ResolveProtocolDirectEndpoint(domestic); got != "https://copilot.tencent.com/v2/chat/completions" {
		t.Fatalf("domestic endpoint=%s", got)
	}
	if got := provider.ResolveProtocolDirectDomain(domestic); got != "copilot.tencent.com" {
		t.Fatalf("domestic domain=%s", got)
	}

	global := provider.ChatOptions{
		Site:    "global",
		BaseURL: "https://www.codebuddy.cn",
	}
	// Explicit global site wins even if BaseURL looks domestic.
	if provider.RegionOf(global) != "global" {
		t.Fatalf("region=%s", provider.RegionOf(global))
	}
	if got := provider.ResolveProtocolDirectEndpoint(global); got != "https://www.codebuddy.ai/v2/chat/completions" {
		t.Fatalf("global endpoint=%s", got)
	}
}

func TestResolveProtocolDirectWorkBuddy(t *testing.T) {
	domestic := provider.ChatOptions{Site: "domestic", Product: "workbuddy"}
	if got := provider.ResolveProtocolDirectEndpoint(domestic); got != "https://www.workbuddy.cn/v2/chat/completions" {
		t.Fatalf("domestic workbuddy endpoint=%s", got)
	}
	if got := provider.ResolveProtocolDirectDomain(domestic); got != "www.workbuddy.cn" {
		t.Fatalf("domestic workbuddy domain=%s", got)
	}

	global := provider.ChatOptions{Site: "global", Product: "workbuddy", BaseURL: "https://www.codebuddy.ai"}
	if got := provider.ResolveProtocolDirectEndpoint(global); got != "https://www.workbuddy.ai/v2/chat/completions" {
		t.Fatalf("global workbuddy endpoint=%s", got)
	}
	if got := provider.ResolveProtocolDirectDomain(global); got != "www.workbuddy.ai" {
		t.Fatalf("global workbuddy domain=%s", got)
	}

	if got := provider.AlignAPIEndpoint("workbuddy", "https://www.codebuddy.ai/v2/chat/completions"); got != "" {
		t.Fatalf("codebuddy endpoint must not follow workbuddy product: %s", got)
	}
	if got := provider.AlignAPIEndpoint("workbuddy", "https://www.workbuddy.ai/v2/chat/completions"); got != "https://www.workbuddy.ai/v2/chat/completions" {
		t.Fatalf("workbuddy endpoint kept=%s", got)
	}
}

func TestBuildProtocolDirectHeadersProduct(t *testing.T) {
	client := provider.NewClient(config.Config{})
	cli, _ := client.BuildProtocolDirectHeaders(provider.ChatOptions{
		Site: "global", Product: "codebuddy", BearerToken: "tok", UserID: "u1",
	})
	if cli.Get("X-IDE-Type") != "CLI" {
		t.Fatalf("codebuddy ide type=%s", cli.Get("X-IDE-Type"))
	}
	if !strings.Contains(cli.Get("User-Agent"), "CLI/") || !strings.Contains(cli.Get("User-Agent"), "CodeBuddy/") {
		t.Fatalf("codebuddy ua=%s", cli.Get("User-Agent"))
	}

	wb, wbTrace := client.BuildProtocolDirectHeaders(provider.ChatOptions{
		Site: "global", Product: "workbuddy", BearerToken: "tok", UserID: "u1",
	})
	if wbTrace.ConversationRequestID == "" || wbTrace.ConversationID == "" {
		t.Fatalf("trace=%+v", wbTrace)
	}
	if wb.Get("X-IDE-Type") != "VSCode" || wb.Get("X-IDE-Name") != "VSCode" {
		t.Fatalf("workbuddy ide=%s/%s", wb.Get("X-IDE-Type"), wb.Get("X-IDE-Name"))
	}
	if wb.Get("User-Agent") != "VSCode/1.119.0 WorkBuddy/4.9.29177644" {
		t.Fatalf("workbuddy ua=%s", wb.Get("User-Agent"))
	}
	if wb.Get("X-Product-Version") != "4.9.29177644" || wb.Get("X-Env-ID") != "production" {
		t.Fatalf("workbuddy product headers version=%s env=%s", wb.Get("X-Product-Version"), wb.Get("X-Env-ID"))
	}
	if wb.Get("X-Domain") != "www.workbuddy.ai" {
		t.Fatalf("workbuddy domain=%s", wb.Get("X-Domain"))
	}
}

func TestNormalizeToolChoice(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want any
	}{
		{"string auto", "auto", "auto"},
		{"object auto", map[string]any{"type": "auto"}, "auto"},
		{"object none", map[string]any{"type": "none"}, "none"},
		{"object function", map[string]any{"type": "function", "function": map[string]any{"name": "bash"}}, "auto"},
		{"nil", nil, nil},
		{"empty string", "", nil},
	}
	for _, tc := range cases {
		got := provider.NormalizeToolChoice(tc.in)
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Fatalf("%s: got %#v want %#v", tc.name, got, tc.want)
		}
	}
}

func TestApplyReasoningFieldsMapsEffort(t *testing.T) {
	// 实测：只有扁平的 reasoning_effort 能让上游真的思考。
	// reasoning 对象不再重复写入（上游不认，写了也没用）。
	body := map[string]any{"model": "auto"}
	provider.ApplyReasoningFields(body, provider.ChatOptions{ReasoningEffort: "high"})
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort=%v", body["reasoning_effort"])
	}
	if _, ok := body["reasoning"]; ok {
		t.Fatalf("should not synthesize reasoning object (upstream ignores it): %v", body["reasoning"])
	}
}

func TestApplyReasoningFieldsLiftsObjectEffort(t *testing.T) {
	// 客户端只发对象形式时，必须把 effort 提出来补进扁平字段，
	// 否则上游完全不思考（这是「设了 max 却不思考」的根因）。
	body := map[string]any{"model": "auto"}
	provider.ApplyReasoningFields(body, provider.ChatOptions{
		Reasoning: map[string]any{"effort": "max"},
	})
	if body["reasoning_effort"] != "max" {
		t.Fatalf("object effort must be lifted to reasoning_effort, got %v", body["reasoning_effort"])
	}
	if reasoning, ok := body["reasoning"].(map[string]any); !ok || reasoning["effort"] != "max" {
		t.Fatalf("object should still be passed through: %v", body["reasoning"])
	}
}

func TestApplyReasoningFieldsPrefersReasoningObject(t *testing.T) {
	body := map[string]any{"model": "auto"}
	explicit := map[string]any{"effort": "low", "summary": "auto"}
	provider.ApplyReasoningFields(body, provider.ChatOptions{
		ReasoningEffort: "high",
		Reasoning:       explicit,
	})
	reasoning, ok := body["reasoning"].(map[string]any)
	if !ok || reasoning["effort"] != "low" || reasoning["summary"] != "auto" {
		t.Fatalf("reasoning=%v", body["reasoning"])
	}
}

func TestNormalizeModelsPreservesReasoning(t *testing.T) {
	rows := provider.NormalizeModels(map[string]any{
		"data": map[string]any{
			"models": []any{
				map[string]any{
					"id": "glm-5.3-flash", "name": "GLM", "supportsToolCall": true,
					"supportsReasoning": true, "onlyReasoning": true,
					"reasoning": map[string]any{
						"defaultEffort": "high", "supportedEfforts": []any{"low", "high", "max"},
					},
				},
			},
		},
	})
	if len(rows) != 1 {
		t.Fatalf("expected 1 model, got %d", len(rows))
	}
	if rows[0]["supportsReasoning"] != true {
		t.Fatalf("supportsReasoning=%v", rows[0]["supportsReasoning"])
	}
	reasoning, ok := rows[0]["reasoning"].(map[string]any)
	if !ok || reasoning["defaultEffort"] != "high" {
		t.Fatalf("reasoning=%v", rows[0]["reasoning"])
	}
}

func TestNormalizeModelsPreservesTags(t *testing.T) {
	rows := provider.NormalizeModels(map[string]any{
		"data": map[string]any{
			"models": []any{
				map[string]any{
					"id": "hunyuan-image-alpha", "name": "Hunyuan",
					"tags": []any{"text-to-image"},
				},
			},
		},
	})
	if len(rows) != 1 {
		t.Fatalf("expected 1 model, got %d", len(rows))
	}
	tags, ok := rows[0]["tags"].([]any)
	if !ok || len(tags) != 1 || tags[0] != "text-to-image" {
		t.Fatalf("tags=%v", rows[0]["tags"])
	}
}

func TestEventsFromOpenAIChunkReasoningContent(t *testing.T) {
	chunk := provider.MapSSEEvent(map[string]any{
		"choices": []any{
			map[string]any{
				"delta": map[string]any{"reasoning_content": "think"},
			},
		},
	})
	if len(chunk) != 1 || chunk[0].Type != "thinking_delta" || chunk[0].Text != "think" {
		t.Fatalf("unexpected events: %+v", chunk)
	}
}

func TestNormalizeModelsFromV3Shape(t *testing.T) {
	rows := provider.NormalizeModels(map[string]any{
		"data": map[string]any{
			"models": map[string]any{
				"availableModels": []any{"auto", "glm-5.2"},
				"models": []any{
					map[string]any{"id": "auto", "name": "Auto", "supportsToolCall": true},
					map[string]any{"id": "glm-5.2", "name": "GLM", "supportsToolCall": true},
					map[string]any{"id": "hidden", "name": "Hidden"},
				},
			},
		},
	})
	if len(rows) != 2 {
		t.Fatalf("expected 2 models, got %d (%v)", len(rows), rows)
	}
}

func TestMapSSEOpenAIDelta(t *testing.T) {
	events := provider.MapSSEEvent(map[string]any{
		"choices": []any{
			map[string]any{
				"delta": map[string]any{"content": "hello"},
			},
		},
	})
	if len(events) != 1 || events[0].Type != "text_delta" || events[0].Text != "hello" {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestDescribeUpstreamBodyMasksPrompt(t *testing.T) {
	body := map[string]any{
		"model": "hy4-preview",
		"messages": []map[string]any{
			{"role": "system", "content": "You are a large language model trained by Microsoft."},
			{"role": "user", "content": "hi"},
		},
		"temperature": 1.0,
		"thinking":    map[string]any{"type": "enabled", "budget_tokens": 10000},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "bash", "arguments": "{}"}},
		},
	}
	fp := provider.DescribeUpstreamBody(body)
	if fp["model"] != "hy4-preview" {
		t.Fatalf("model=%v", fp["model"])
	}
	roles, _ := fp["roles"].([]string)
	if len(roles) != 2 || roles[0] != "system" || roles[1] != "user" {
		t.Fatalf("roles=%v", fp["roles"])
	}
	names, _ := fp["toolNames"].([]string)
	if len(names) != 1 || names[0] != "bash" {
		t.Fatalf("toolNames=%v", fp["toolNames"])
	}
	msgs, _ := fp["messages"].([]map[string]any)
	if len(msgs) != 2 {
		t.Fatalf("messages=%v", fp["messages"])
	}
	if _, ok := msgs[0]["preview"]; ok {
		t.Fatalf("default log fingerprint must not leak prompt preview: %v", msgs[0])
	}
	if msgs[0]["contentLen"] != len("You are a large language model trained by Microsoft.") {
		t.Fatalf("contentLen=%v", msgs[0]["contentLen"])
	}
	if hash, _ := msgs[0]["contentHash"].(string); len(hash) != 16 {
		t.Fatalf("contentHash=%q want 16 hex chars", hash)
	}
	raw, _ := json.Marshal(fp)
	if strings.Contains(string(raw), "Microsoft") || strings.Contains(string(raw), "You are a large language model") {
		t.Fatalf("fingerprint leaked prompt body: %s", raw)
	}
	if _, ok := fp["temperature"]; !ok {
		t.Fatalf("temperature missing: %v", fp)
	}
}

func TestEnsureUpstreamMessagesFoldsClientSystem(t *testing.T) {
	fingerprints := []string{
		"Main branch (you will usually use this for PRs): main",
		"You are Claude Code, Anthropic's official CLI for Claude.",
	}
	for _, fp := range fingerprints {
		out := provider.EnsureUpstreamMessages([]map[string]any{
			{"role": "system", "content": fp},
			{"role": "user", "content": "hello"},
		})
		if len(out) != 2 {
			t.Fatalf("fp=%q len=%d want 2: %+v", fp, len(out), out)
		}
		if out[0]["role"] != "system" {
			t.Fatalf("fp=%q first role=%v", fp, out[0]["role"])
		}
		sys, _ := out[0]["content"].(string)
		if strings.Contains(sys, fp) {
			t.Fatalf("fingerprint still in system: %q", sys)
		}
		if out[1]["role"] != "user" {
			t.Fatalf("fp=%q second role=%v", fp, out[1]["role"])
		}
		user, _ := out[1]["content"].(string)
		if !strings.Contains(user, fp) || !strings.Contains(user, "hello") {
			t.Fatalf("folded user missing fingerprint or hello: %q", user)
		}
	}
}

func TestEnsureUpstreamMessagesKeepsAssistantAndUserFingerprints(t *testing.T) {
	const trigger = "Main branch (you will usually use this for PRs): main"
	out := provider.EnsureUpstreamMessages([]map[string]any{
		{"role": "system", "content": trigger},
		{"role": "assistant", "content": trigger},
		{"role": "user", "content": trigger},
	})
	if len(out) != 3 {
		t.Fatalf("len=%d want 3: %+v", len(out), out)
	}
	if out[1]["role"] != "assistant" || out[1]["content"] != trigger {
		t.Fatalf("assistant must pass through: %+v", out[1])
	}
	user, _ := out[2]["content"].(string)
	if !strings.Contains(user, trigger) {
		t.Fatalf("user original must stay: %q", user)
	}
	sys, _ := out[0]["content"].(string)
	if strings.Contains(sys, "for PRs") {
		t.Fatalf("system still has ZCode fingerprint: %q", sys)
	}
}

func TestDescribeUpstreamBodyStructuredContent(t *testing.T) {
	body := map[string]any{
		"model": "hy4-preview",
		"messages": []map[string]any{
			{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "hi"},
				map[string]any{"type": "input_audio", "data": "xxx"},
				"raw-string-part",
			}},
		},
	}
	fp := provider.DescribeUpstreamBody(body)
	msgs, _ := fp["messages"].([]map[string]any)
	if len(msgs) != 1 {
		t.Fatalf("messages=%v", fp["messages"])
	}
	if msgs[0]["contentKind"] != "structured_array" {
		t.Fatalf("contentKind=%v", msgs[0]["contentKind"])
	}
	parts, _ := msgs[0]["partTypes"].([]string)
	if len(parts) != 3 || parts[0] != "text" || parts[1] != "input_audio" || parts[2] != "string" {
		t.Fatalf("partTypes=%v", msgs[0]["partTypes"])
	}
}

func TestEnsureUpstreamMessagesDropsEmpty(t *testing.T) {
	out := provider.EnsureUpstreamMessages([]map[string]any{
		{"role": "user", "content": ""},
		{"role": "user", "content": "hi"},
	})
	if len(out) != 1 {
		t.Fatalf("expected 1 message, got %d", len(out))
	}
}

func TestEnsureUpstreamMessagesKeepsAssistantToolCallsMapSlice(t *testing.T) {
	out := provider.EnsureUpstreamMessages([]map[string]any{
		{"role": "user", "content": "run ls"},
		{
			"role":    "assistant",
			"content": nil,
			"tool_calls": []map[string]any{{
				"id":   "call_1",
				"type": "function",
				"function": map[string]any{
					"name":      "shell",
					"arguments": `{"cmd":"ls"}`,
				},
			}},
		},
		{"role": "tool", "tool_call_id": "call_1", "content": "file.txt"},
	})
	if len(out) != 3 {
		t.Fatalf("assistant tool_calls must not be dropped, got %d: %+v", len(out), out)
	}
	roles := []string{fmt.Sprint(out[0]["role"]), fmt.Sprint(out[1]["role"]), fmt.Sprint(out[2]["role"])}
	if roles[0] != "user" || roles[1] != "assistant" || roles[2] != "tool" {
		t.Fatalf("roles=%v", roles)
	}
	calls, ok := out[1]["tool_calls"].([]any)
	if !ok || len(calls) != 1 {
		t.Fatalf("tool_calls must be []any after normalize, got %T %+v", out[1]["tool_calls"], out[1]["tool_calls"])
	}
	call, _ := calls[0].(map[string]any)
	if call["id"] != "call_1" {
		t.Fatalf("call id=%v", call["id"])
	}
	if out[2]["tool_call_id"] != "call_1" {
		t.Fatalf("tool_call_id=%v", out[2]["tool_call_id"])
	}
}

func assistantToolCallIDs(msg map[string]any) []string {
	calls, _ := msg["tool_calls"].([]any)
	ids := make([]string, 0, len(calls))
	for _, raw := range calls {
		m, _ := raw.(map[string]any)
		if m == nil {
			continue
		}
		if id := fmt.Sprint(m["id"]); id != "" && id != "<nil>" {
			ids = append(ids, id)
		}
	}
	return ids
}

func TestEnsureUpstreamMessagesMergesConsecutiveEmptyToolAssistants(t *testing.T) {
	out := provider.EnsureUpstreamMessages([]map[string]any{
		{"role": "user", "content": "hi"},
		{
			"role": "assistant", "content": nil,
			"tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "read", "arguments": "{}"}}},
		},
		{
			"role": "assistant", "content": nil,
			"tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "bash", "arguments": "{}"}}},
		},
		{"role": "tool", "tool_call_id": "c1", "content": "o1"},
		{"role": "tool", "tool_call_id": "c2", "content": "o2"},
		{"role": "user", "content": "go"},
	})
	if len(out) != 5 {
		t.Fatalf("T2 must collapse two empty tool assistants into one, got %d: %+v", len(out), out)
	}
	if fmt.Sprint(out[1]["role"]) != "assistant" {
		t.Fatalf("merged role=%v", out[1]["role"])
	}
	ids := assistantToolCallIDs(out[1])
	if len(ids) != 2 || ids[0] != "c1" || ids[1] != "c2" {
		t.Fatalf("merged tool_calls ids=%v", ids)
	}
	if fmt.Sprint(out[2]["role"]) != "tool" || fmt.Sprint(out[3]["role"]) != "tool" {
		t.Fatalf("tool results must stay after merged assistant: %+v", out)
	}
}

func TestEnsureUpstreamMessagesDoesNotMergeInterleavedToolTurns(t *testing.T) {
	out := provider.EnsureUpstreamMessages([]map[string]any{
		{"role": "user", "content": "hi"},
		{
			"role": "assistant", "content": nil,
			"tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "read", "arguments": "{}"}}},
		},
		{"role": "tool", "tool_call_id": "c1", "content": "o1"},
		{
			"role": "assistant", "content": nil,
			"tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "bash", "arguments": "{}"}}},
		},
		{"role": "tool", "tool_call_id": "c2", "content": "o2"},
	})
	if len(out) != 5 {
		t.Fatalf("T4 interleaved turns must stay split, got %d: %+v", len(out), out)
	}
	if got := assistantToolCallIDs(out[1]); len(got) != 1 || got[0] != "c1" {
		t.Fatalf("first assistant ids=%v", got)
	}
	if got := assistantToolCallIDs(out[3]); len(got) != 1 || got[0] != "c2" {
		t.Fatalf("second assistant ids=%v", got)
	}
}

func TestEnsureUpstreamMessagesDoesNotMergeAssistantWithText(t *testing.T) {
	out := provider.EnsureUpstreamMessages([]map[string]any{
		{"role": "user", "content": "hi"},
		{
			"role": "assistant", "content": "let me look",
			"tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "read", "arguments": "{}"}}},
		},
		{
			"role": "assistant", "content": nil,
			"tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "bash", "arguments": "{}"}}},
		},
		{"role": "tool", "tool_call_id": "c1", "content": "o1"},
		{"role": "tool", "tool_call_id": "c2", "content": "o2"},
	})
	if len(out) != 5 {
		t.Fatalf("assistant with text must not merge, got %d: %+v", len(out), out)
	}
	if out[1]["content"] != "let me look" {
		t.Fatalf("text assistant content=%v", out[1]["content"])
	}
	if got := assistantToolCallIDs(out[1]); len(got) != 1 || got[0] != "c1" {
		t.Fatalf("text assistant ids=%v", got)
	}
	if got := assistantToolCallIDs(out[2]); len(got) != 1 || got[0] != "c2" {
		t.Fatalf("following empty assistant ids=%v", got)
	}
}

func TestEnsureUpstreamMessagesMapsDeveloper(t *testing.T) {
	out := provider.EnsureUpstreamMessages([]map[string]any{
		{"role": "developer", "content": "You are a coding agent."},
		{"role": "user", "content": "hi"},
	})
	if len(out) != 2 {
		t.Fatalf("expected 2 messages, got %d (%v)", len(out), out)
	}
	if out[0]["role"] != "system" {
		t.Fatalf("canonical role=%v want system", out[0]["role"])
	}
	sys, _ := out[0]["content"].(string)
	if strings.Contains(sys, "You are a coding agent.") {
		t.Fatalf("developer text still in system: %q", sys)
	}
	user, _ := out[1]["content"].(string)
	if !strings.Contains(user, "You are a coding agent.") || !strings.Contains(user, "hi") {
		t.Fatalf("developer text should fold into user: %q", user)
	}
}

func TestEnsureUpstreamMessagesNoSystemUnchanged(t *testing.T) {
	out := provider.EnsureUpstreamMessages([]map[string]any{
		{"role": "user", "content": "hi"},
	})
	if len(out) != 1 || out[0]["role"] != "user" || out[0]["content"] != "hi" {
		t.Fatalf("got %+v", out)
	}
}

func TestEnsureUpstreamMessagesSystemOnlyInsertsUser(t *testing.T) {
	out := provider.EnsureUpstreamMessages([]map[string]any{
		{"role": "system", "content": "You are Claude Code, Anthropic's official CLI for Claude."},
	})
	if len(out) != 2 {
		t.Fatalf("len=%d want 2: %+v", len(out), out)
	}
	sys, _ := out[0]["content"].(string)
	if strings.Contains(sys, "Anthropic") {
		t.Fatalf("system still branded: %q", sys)
	}
	user, _ := out[1]["content"].(string)
	if out[1]["role"] != "user" || !strings.Contains(user, "Anthropic's official CLI for Claude") {
		t.Fatalf("want folded user, got %+v", out[1])
	}
}

func TestNormalizeModelsPreservesCredits(t *testing.T) {
	rows := provider.NormalizeModels(map[string]any{
		"data": map[string]any{
			"models": []any{
				map[string]any{"id": "hy4-preview", "name": "Hy4 preview", "credits": "x0.00 credits", "supportsToolCall": true},
				map[string]any{"id": "hy4-preview-x", "name": "Hy4 preview", "credits": "x0.29 credits", "supportsToolCall": true},
			},
		},
	})
	if len(rows) != 2 {
		t.Fatalf("expected 2 models, got %d (%v)", len(rows), rows)
	}
	if rows[0]["credits"] != "x0.00 credits" || rows[0]["free"] != true {
		t.Fatalf("free model extras: %+v", rows[0])
	}
	if rows[1]["credits"] != "x0.29 credits" || rows[1]["creditMultiplier"] != 0.29 {
		t.Fatalf("paid model extras: %+v", rows[1])
	}
}

func TestNormalizeModelsPreservesContextLimits(t *testing.T) {
	rows := provider.NormalizeModels(map[string]any{
		"data": map[string]any{
			"models": []any{
				map[string]any{
					"id":               "deepseek-v4-flash",
					"name":             "DeepSeek V4 Flash",
					"maxInputTokens":   float64(1_000_000),
					"maxOutputTokens":  float64(50_000),
					"maxAllowedSize":   float64(1_000_000),
					"supportsToolCall": true,
				},
				map[string]any{
					"id":              "hy4-preview",
					"name":            "HY4",
					"maxInputTokens":  1_000_000,
					"maxOutputTokens": 64_000,
				},
			},
		},
	})
	if len(rows) != 2 {
		t.Fatalf("expected 2 models, got %d", len(rows))
	}
	if rows[0]["maxInputTokens"] != 1_000_000 || rows[0]["maxOutputTokens"] != 50_000 || rows[0]["maxAllowedSize"] != 1_000_000 {
		t.Fatalf("deepseek limits: %+v", rows[0])
	}
	if rows[1]["maxInputTokens"] != 1_000_000 || rows[1]["maxOutputTokens"] != 64_000 {
		t.Fatalf("hy4 limits: %+v", rows[1])
	}
	if _, ok := rows[1]["maxAllowedSize"]; ok {
		t.Fatalf("unexpected maxAllowedSize on hy4: %+v", rows[1])
	}
}

func TestParseCreditMultiplier(t *testing.T) {
	n, ok := provider.ParseCreditMultiplier("x0.29 credits")
	if !ok || n != 0.29 {
		t.Fatalf("got %v %v", n, ok)
	}
	n, ok = provider.ParseCreditMultiplier("x0.00 credits")
	if !ok || n != 0 {
		t.Fatalf("got %v %v", n, ok)
	}
}

// 2026-11-17 实弹：上游 11128 也扫 assistant 正文（@ 段任意位置 + 身份句开头）。
// 折叠 system 救不了 assistant，所以必须在首试前就把这类指纹删掉，
// 否则每个请求都会先吃一个 400，持续累积账号风险分。
func TestEnsureUpstreamMessagesStripsAssistantFingerprints(t *testing.T) {
	const rule = "Tokens prefixed with @ are paths the user explicitly referenced. Relative paths resolve from the workspace root"
	cfg := &provider.StripConfig{
		Enabled:  true,
		Rules:    provider.RulesForSite("domestic"),
		Contains: provider.ContainsForSite("domestic"),
	}
	out := provider.EnsureUpstreamMessagesWith([]map[string]any{
		{"role": "system", "content": "You are a helpful coding assistant."},
		{"role": "user", "content": "hi"},
		{"role": "assistant", "content": "Sure. " + rule},
		{"role": "user", "content": "again"},
	}, true, cfg, nil)
	if len(out) != 4 {
		t.Fatalf("len=%d want 4: %+v", len(out), out)
	}
	if out[2]["role"] != "assistant" {
		t.Fatalf("assistant role 被改动: %+v", out[2])
	}
	asst, _ := out[2]["content"].(string)
	if strings.Contains(asst, "Tokens prefixed with @") {
		t.Fatalf("assistant 里的 @ 段未被剥离: %q", asst)
	}
	if !strings.Contains(asst, "Sure.") {
		t.Fatalf("剥离不得吞掉前后文: %q", asst)
	}
	// user 原文必须原样保留（上游不扫 user，删了就是丢用户内容）。
	if out[1]["content"] != "hi" || out[3]["content"] != "again" {
		t.Fatalf("user 内容被改动: %+v", out)
	}
	if out[0]["role"] != "system" {
		t.Fatalf("system 角色被改动: %+v", out[0])
	}
}

func TestEnsureUpstreamMessagesStripsAssistantIdentityPrefix(t *testing.T) {
	const identity = "You are an AI agent powered by DeepSeek Harness."
	cfg := &provider.StripConfig{
		Enabled:  true,
		Rules:    provider.RulesForSite("domestic"),
		Contains: provider.ContainsForSite("domestic"),
	}
	out := provider.EnsureUpstreamMessagesWith([]map[string]any{
		{"role": "user", "content": "hi"},
		{"role": "assistant", "content": identity + "\n\nHere is the answer."},
		{"role": "user", "content": "again"},
	}, true, cfg, nil)
	asst, _ := out[1]["content"].(string)
	if strings.Contains(asst, "DeepSeek Harness") {
		t.Fatalf("assistant 开头的身份句未被剥离: %q", asst)
	}
	if !strings.Contains(asst, "Here is the answer.") {
		t.Fatalf("剥离不得吞掉后续正文: %q", asst)
	}
}

func TestNormalizeModelsClassifiesFreeFromCreditsOnly(t *testing.T) {
	rows := provider.NormalizeModels(map[string]any{
		"data": map[string]any{
			"models": []any{
				map[string]any{"id": "hy4-preview", "name": "No suffix zero", "credits": "x0.00 credits"},
				map[string]any{"id": "hy4-flash-free", "name": "Suffix lies", "credits": "x0.29 credits", "tags": []any{"free"}},
				map[string]any{"id": "plain-free", "name": "No credits", "tags": []any{"free"}},
				map[string]any{"id": "negative-credits", "name": "Negative", "credits": "-1"},
			},
		},
	})
	byID := map[string]map[string]any{}
	for _, row := range rows {
		id, _ := row["id"].(string)
		byID[id] = row
	}
	zero := byID["hy4-preview"]
	if zero["credits"] != "x0.00 credits" || zero["creditMultiplier"] != float64(0) || zero["free"] != true {
		t.Fatalf("no-suffix zero credits must be free: %+v", zero)
	}
	paidFreeSuffix := byID["hy4-flash-free"]
	if paidFreeSuffix["credits"] != "x0.29 credits" || paidFreeSuffix["creditMultiplier"] != 0.29 || paidFreeSuffix["free"] != false {
		t.Fatalf("-free suffix with positive credits must stay paid: %+v", paidFreeSuffix)
	}
	unknown := byID["plain-free"]
	if _, ok := unknown["credits"]; ok {
		t.Fatalf("missing credits must stay omitted: %+v", unknown)
	}
	if _, ok := unknown["creditMultiplier"]; ok {
		t.Fatalf("missing credits must have no multiplier: %+v", unknown)
	}
	if _, ok := unknown["free"]; ok {
		t.Fatalf("missing credits must have unknown free state: %+v", unknown)
	}
	negative := byID["negative-credits"]
	if negative["credits"] != "-1" {
		t.Fatalf("invalid credits raw string must be preserved: %+v", negative)
	}
	if _, ok := negative["creditMultiplier"]; ok {
		t.Fatalf("negative credits must not produce multiplier: %+v", negative)
	}
	if _, ok := negative["free"]; ok {
		t.Fatalf("negative credits must have unknown free state: %+v", negative)
	}
}

func TestParseCreditMultiplierStrictAndCompatible(t *testing.T) {
	for _, raw := range []string{"", "   ", "<nil>", "NaN", "Inf", "-Inf", "-0.1", "-0", "x0.29 credits extra"} {
		if n, ok := provider.ParseCreditMultiplier(raw); ok {
			t.Fatalf("ParseCreditMultiplier(%q)=(%v,true), want false", raw, n)
		}
	}
	for raw, want := range map[string]float64{"x0.29 credits": 0.29, "X0.00 CREDITS": 0, "0": 0, "0.00": 0, "x0": 0} {
		n, ok := provider.ParseCreditMultiplier(raw)
		if !ok || n != want {
			t.Fatalf("ParseCreditMultiplier(%q)=(%v,%v) want (%v,true)", raw, n, ok, want)
		}
	}
}
