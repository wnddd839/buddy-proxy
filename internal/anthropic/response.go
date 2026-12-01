package anthropic

import (
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

// ErrorResponse 是 Anthropic 的错误响应。
type ErrorResponse struct {
	Type  string      `json:"type"`
	Error ErrorDetail `json:"error"`
}

// Usage 是 Anthropic 形态的用量。
//
// Anthropic 的 input_tokens **不含**缓存读取部分，这里保持该口径：
// input = 总 prompt - cache_read，cache_read 单列。
type Usage struct {
	InputTokens              int `json:"input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	OutputTokens             int `json:"output_tokens"`
}

// UsageFromProvider 把内部用量转成 Anthropic 口径。
func UsageFromProvider(u provider.Usage) Usage {
	prompt := u.PromptTokens
	cached := u.CachedTokens()
	if prompt < cached {
		// 上游把 cached 报得比 prompt 还大时（少见），不产生负的 input。
		prompt = cached
	}
	return Usage{
		InputTokens:              prompt - cached,
		CacheCreationInputTokens: u.CacheCreationInputTokens,
		CacheReadInputTokens:     cached,
		OutputTokens:             u.CompletionTokens,
	}
}

// TextBlock 是响应里的文本内容块。
type TextBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ThinkingBlock 是响应里的思考内容块。
type ThinkingBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
}

// ToolUseBlock 是响应里的工具调用内容块。
type ToolUseBlock struct {
	Type  string         `json:"type"`
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

// ResponseMessage 是非流式 Messages 响应。
type ResponseMessage struct {
	ID           string  `json:"id"`
	Type         string  `json:"type"`
	Role         string  `json:"role"`
	Model        string  `json:"model"`
	Content      []any   `json:"content"`
	StopReason   string  `json:"stop_reason"`
	StopSequence *string `json:"stop_sequence"`
	Usage        Usage   `json:"usage"`
}

// ErrorBody 是 Anthropic 形态的错误响应。
type ErrorBody struct {
	Type  string      `json:"type"`
	Error ErrorDetail `json:"error"`
}

// ErrorDetail 是错误明细。
type ErrorDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// NewError 构造 Anthropic 形态的错误体。
func NewError(typ, message string) ErrorBody {
	return ErrorBody{Type: "error", Error: ErrorDetail{Type: typ, Message: message}}
}

// NewErrorResponse 构造非流式响应对象。
func NewResponse(id, model string) ResponseMessage {
	return ResponseMessage{
		ID:      id,
		Type:    "message",
		Role:    "assistant",
		Model:   model,
		Content: make([]any, 0, 1),
	}
}

// StopReasonFromTurn 把内部 stop reason 翻成 Anthropic 的 stop_reason。
func StopReasonFromTurn(turn provider.Turn) string {
	switch strings.ToLower(strings.TrimSpace(turn.StopReason)) {
	case "length", "max_tokens":
		return "max_tokens"
	case "content_filter", "refusal":
		return "refusal"
	case "tool_use", "tool_calls":
		return "tool_use"
	case "stop_sequence":
		return "stop_sequence"
	}
	if len(turn.ToolUses) > 0 {
		return "tool_use"
	}
	return "end_turn"
}

// ResponseFromTurn 由完整回合构造非流式响应。
//
// 块顺序固定为 thinking → text → tool_use：Anthropic 规范要求 thinking 块
// 必须是 assistant 消息的首块。
func ResponseFromTurn(turn provider.Turn, id, model string) ResponseMessage {
	resp := NewResponse(id, model)
	if turn.Thinking != "" {
		resp.Content = append(resp.Content, ThinkingBlock{Type: "thinking", Thinking: turn.Thinking})
	}
	if turn.Text != "" {
		resp.Content = append(resp.Content, TextBlock{Type: "text", Text: turn.Text})
	}
	for _, tool := range turn.ToolUses {
		resp.Content = append(resp.Content, ToolUseBlock{
			Type:  "tool_use",
			ID:    toolUseID(tool),
			Name:  strutil.First(tool.Name, "tool"),
			Input: tool.Input,
		})
	}
	if len(resp.Content) == 0 {
		resp.Content = append(resp.Content, TextBlock{Type: "text", Text: ""})
	}
	resp.StopReason = StopReasonFromTurn(turn)
	resp.Usage = UsageFromProvider(turn.Usage)
	return resp
}

func toolUseID(tool provider.ToolUse) string {
	if id := strutil.First(tool.ID, ""); id != "" {
		if strings.HasPrefix(strings.ToLower(id), "toolu_") {
			return id
		}
		return "toolu_" + strings.TrimPrefix(id, "call_")
	}
	return newToolUseID()
}
