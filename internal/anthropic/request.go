package anthropic

import (
	"encoding/json"
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

// ToChat 把 Messages 请求翻译成 Chat Completions 形态。
func (r *MessagesRequest) ToChat() ChatRequest {
	out := ChatRequest{ReasoningEffort: r.reasoningEffort()}
	if system := systemText(r.System); system != "" {
		out.Messages = append(out.Messages, map[string]any{"role": "system", "content": system})
	}
	for _, msg := range r.Messages {
		out.Messages = appendMessage(out.Messages, msg)
	}
	// 工具结果里的图片上移为紧随其后的 user 图片消息（上游 tool 角色只保证接受文本）。
	out.Messages = provider.PromoteToolImages(out.Messages)

	for _, tool := range r.Tools {
		if tool.IsWebSearchTool() {
			out.HostedSearch = true
			continue
		}
		// 只透传自定义 function 工具；其余服务端工具（code_execution 等）丢弃。
		typ := strings.ToLower(strings.TrimSpace(tool.Type))
		if typ != "" && typ != "custom" {
			continue
		}
		if fn := toChatTool(tool); fn != nil {
			out.Tools = append(out.Tools, fn)
		}
	}
	out.ToolChoice = chatToolChoice(r.ToolChoice)
	return out
}

// reasoningEffort 把 thinking / output_config.effort 收敛为上游 reasoning_effort。
//
//   - thinking.type=disabled → ""（不发字段；部分模型拒绝显式的 off）
//   - output_config.effort 优先（显式档位）
//   - budget_tokens：≤1024 low，≤8192 medium，其余 high（与 new-api 同口径）
//   - enabled / adaptive 且未给预算 → high
func (r *MessagesRequest) reasoningEffort() string {
	var thinking *Thinking
	if r.Thinking != nil {
		thinking = r.Thinking
	}
	effort := outputConfigEffort(r.OutputConfig)
	if thinking == nil {
		return effort
	}
	switch strings.ToLower(strings.TrimSpace(thinking.Type)) {
	case "disabled":
		return ""
	case "enabled", "adaptive", "":
	default:
		effort = firstNonEmpty(effort, "high")
		return effort
	}
	if effort != "" {
		return effort
	}
	if thinking.BudgetTokens > 0 {
		switch {
		case thinking.BudgetTokens <= 1024:
			return "low"
		case thinking.BudgetTokens <= 8192:
			return "medium"
		default:
			return "high"
		}
	}
	if thinking.BudgetTokens == 0 && strings.EqualFold(strings.TrimSpace(thinking.Type), "enabled") {
		// enabled 但没给预算：按默认档 high。
		return "high"
	}
	return "high"
}

// outputConfigEffort 读取 output_config.effort（部分客户端用它传显式档位）。
func outputConfigEffort(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var cfg struct {
		Effort string `json:"effort"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	effort := strings.ToLower(strings.TrimSpace(cfg.Effort))
	switch effort {
	case "high", "low", "medium", "max", "xhigh", "minimal", "none", "off":
		return effort
	}
	return ""
}

// chatToolChoice 把 Anthropic tool_choice 翻译成 chat tool_choice。
//
// {type:"auto"} → "auto"；{type:"any"} → "required"；{type:"tool",name} 上游不接受
// 强制函数对象，退回 auto（与 chat 入口的 NormalizeToolChoice 同策略）。
func chatToolChoice(choice any) any {
	m, ok := choice.(map[string]any)
	if !ok {
		return nil
	}
	typ, _ := m["type"].(string)
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "auto":
		return "auto"
	case "any":
		return "required"
	case "none":
		return "none"
	case "tool":
		// 上游不接受强制函数对象，退回 auto 以保持 tools 可用。
		return "auto"
	}
	return nil
}

// systemText 把 string 或 [{type:"text"}] 形态的 system 压成单个字符串。
func systemText(system any) string {
	switch v := system.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		// 块之间用换行拼接，与 claude-proxy 的 extractSystemPrompt
		// （strings.Join(parts, "\n")）保持一致。直接粘连会让相邻块粘成
		// "…for Claude.You are an agent…"，改变正文边界。
		parts := make([]string, 0, len(v))
		for _, raw := range v {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			typ := strings.ToLower(strings.TrimSpace(blockString(block, "type")))
			if typ != "" && typ != "text" {
				continue
			}
			text := blockString(block, "text")
			if text == "" {
				continue
			}
			parts = append(parts, text)
		}
		return strings.Join(parts, "\n")
	default:
		raw, _ := json.Marshal(v)
		return string(raw)
	}
}

// documentText 提取 document 块里可直接当文本使用的内容（source.type=text）；
// 其余形态（base64 PDF 等）没有对应的 chat 文本，返回空串即丢弃。
func documentText(block map[string]any) string {
	source, _ := block["source"].(map[string]any)
	if source == nil {
		return ""
	}
	if !strings.EqualFold(strings.TrimSpace(blockString(source, "type")), "text") {
		return ""
	}
	data, _ := source["data"].(string)
	return data
}

// toChatTool 把 Anthropic 自定义工具转成 chat function 工具。
func toChatTool(tool Tool) map[string]any {
	if strings.TrimSpace(tool.Name) == "" {
		return nil
	}
	schema := tool.InputSchema
	if schema == nil {
		schema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        tool.Name,
			"description": tool.Description,
			"parameters":  schema,
		},
	}
}

func blockString(block map[string]any, key string) string {
	s, _ := block[key].(string)
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
