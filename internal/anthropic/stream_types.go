package anthropic

// StreamEvent 是一条 Anthropic SSE 事件：event 名 + data 负载。
type StreamEvent struct {
	Event string
	Data  any
}

// startMessage 是 message_start 里的 message 对象。
type startMessage struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Role    string `json:"role"`
	Model   string `json:"model"`
	Content []any  `json:"content"`
	Usage   Usage  `json:"usage"`
}

type messageStartEvent struct {
	Type    string        `json:"type"`
	Message *startMessage `json:"message"`
}

type contentBlockStartEvent struct {
	Type         string `json:"type"`
	Index        int    `json:"index"`
	ContentBlock any    `json:"content_block"`
}

type contentBlockDeltaEvent struct {
	Type  string `json:"type"`
	Index int    `json:"index"`
	Delta any    `json:"delta"`
}

type contentBlockStopEvent struct {
	Type  string `json:"type"`
	Index int    `json:"index"`
}

type stopDeltaBody struct {
	StopReason   string  `json:"stop_reason"`
	StopSequence *string `json:"stop_sequence"`
}

type outputUsageBody struct {
	OutputTokens int `json:"output_tokens"`
}

type messageDeltaEvent struct {
	Type  string           `json:"type"`
	Delta *stopDeltaBody   `json:"delta"`
	Usage *outputUsageBody `json:"usage"`
}

type messageStopEvent struct {
	Type string `json:"type"`
}

type thinkingDelta struct {
	Type     string `json:"type"`
	Thinking string `json:"thinking"`
}

type textDelta struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type inputJSONDelta struct {
	Type        string `json:"type"`
	PartialJSON string `json:"partial_json"`
}

type textBlockStart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type thinkingBlockStart struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
}

type toolUseBlockStart struct {
	Type  string         `json:"type"`
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}
