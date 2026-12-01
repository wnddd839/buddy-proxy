// Package anthropic 实现 Anthropic Messages API 与内部 Chat Completions 形态之间的
// 双向翻译，供 /v1/messages 入口使用。
//
// 映射规则参考 new-api 的同类转换（system → system 消息、tool_use →
// assistant.tool_calls、tool_result → tool 消息、thinking → reasoning_effort），
// 代码为本项目独立实现（new-api 为 AGPL-3，本仓库为 BSD-3，不复制其源码）。
package anthropic

import (
	"encoding/json"
	"strings"
)

// MessagesRequest 覆盖 Anthropic Messages API 的常用请求字段。
type MessagesRequest struct {
	Model         string            `json:"model"`
	System        any               `json:"system"` // string 或 [{type:"text",text}] 数组
	Messages      []Message         `json:"messages"`
	MaxTokens     int               `json:"max_tokens"`
	Stream        bool              `json:"stream"`
	StopSequences []string          `json:"stop_sequences"`
	Temperature   *float64          `json:"temperature"`
	TopP          *float64          `json:"top_p"`
	TopK          *float64          `json:"top_k"`
	Tools         []Tool            `json:"tools"`
	ToolChoice    any               `json:"tool_choice"`
	Thinking      *Thinking         `json:"thinking"`
	OutputConfig  json.RawMessage   `json:"output_config"`
	Metadata      map[string]string `json:"metadata"`
}

// Message 是一条对话消息；content 为 string 或内容块数组。
type Message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// Thinking 是扩展思考配置。
type Thinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens"`
}

// Tool 同时覆盖自定义工具（input_schema）与服务端工具（如 web_search）。
type Tool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
	MaxUses     int            `json:"max_uses"`
}

// IsWebSearchTool 报告 tool 是否为 Anthropic 的服务端联网搜索工具
// （type 形如 web_search_20250305 / web_fetch_20250910）。
func (t Tool) IsWebSearchTool() bool {
	typ := strings.ToLower(strings.TrimSpace(t.Type))
	return strings.HasPrefix(typ, "web_search") || strings.HasPrefix(typ, "web_fetch")
}

// ChatRequest 是翻译后的 Chat Completions 形态。
type ChatRequest struct {
	Messages        []map[string]any
	Tools           []map[string]any
	ToolChoice      any
	ReasoningEffort string
	// HostedSearch 表示客户端声明了 Anthropic 服务端联网搜索工具，
	// 由代理在服务端执行搜索（与 Chat / Responses 的内置搜索同一闭环）。
	HostedSearch bool
}
