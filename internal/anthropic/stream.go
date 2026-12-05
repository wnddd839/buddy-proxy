package anthropic

import (
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

// StreamBuilder 把上游增量翻译成 Anthropic Messages 的 SSE 事件序列。
//
// 事件顺序是 Claude Code 严格依赖的：
//
//	message_start → content_block_start/delta/stop（逐块）→ message_delta → message_stop
//
// 块顺序固定 thinking → text → tool_use：thinking 必须是首块。
// 调用方负责串行化（server 层在同一把锁下调用）。
type StreamBuilder struct {
	id    string
	model string

	started       bool
	thinkingOpen  bool
	thinkingIndex int
	textOpen      bool
	textIndex     int
	nextIndex     int

	// toolIndex 按 provider 的工具 id 记已开场的块索引。
	toolIndex map[string]int
	// toolArgs 记已下发的参数串，Finish 时只补发差额。
	toolArgs map[string]string
	// indexKey 把上游的 tool_calls[].index 关联到所属的块。
	indexKey map[int]string
	// pendingArgs 暂存「块尚未开场」时的参数增量：名字未知前不能开场
	// （否则块名会落成占位的 "tool"），拿到名字时一并补发。
	pendingArgs map[string]string
	// opened 记哪些键已开场（块索引 0 也是合法值，不能用零值判断）。
	opened map[string]bool
}

// NewStreamBuilder 创建事件构建器。
func NewStreamBuilder(id, model string) *StreamBuilder {
	return &StreamBuilder{
		id:          id,
		model:       model,
		toolIndex:   map[string]int{},
		toolArgs:    map[string]string{},
		indexKey:    map[int]string{},
		pendingArgs: map[string]string{},
		opened:      map[string]bool{},
	}
}

// Start 返回 message_start（只发一次）。usage 是最终用量，output 部分被清零。
func (b *StreamBuilder) Start(usage Usage) []StreamEvent {
	if b.started {
		return nil
	}
	b.started = true
	head := usage
	head.OutputTokens = 0
	return []StreamEvent{{
		Event: "message_start",
		Data: messageStartEvent{
			Type: "message_start",
			Message: &startMessage{
				ID:      b.id,
				Type:    "message",
				Role:    "assistant",
				Model:   b.model,
				Content: []any{},
				Usage:   head,
			},
		},
	}}
}

func startEvent(index int, block any) StreamEvent {
	return StreamEvent{Event: "content_block_start", Data: contentBlockStartEvent{
		Type: "content_block_start", Index: index, ContentBlock: block,
	}}
}

func deltaEvent(index int, delta any) StreamEvent {
	return StreamEvent{Event: "content_block_delta", Data: contentBlockDeltaEvent{
		Type: "content_block_delta", Index: index, Delta: delta,
	}}
}

func stopEvent(index int) StreamEvent {
	return StreamEvent{Event: "content_block_stop", Data: contentBlockStopEvent{
		Type: "content_block_stop", Index: index,
	}}
}

// Thinking 推送一段思考增量。
func (b *StreamBuilder) Thinking(delta string) []StreamEvent {
	if delta == "" {
		return nil
	}
	var events []StreamEvent
	if !b.thinkingOpen {
		index := b.nextIndex
		b.nextIndex++
		b.thinkingOpen = true
		b.thinkingIndex = index
		events = append(events, startEvent(index, thinkingBlockStart{Type: "thinking"}))
	}
	return append(events, deltaEvent(b.thinkingIndex, thinkingDelta{Type: "thinking_delta", Thinking: delta}))
}

// Text 推送一段正文增量。
func (b *StreamBuilder) Text(delta string) []StreamEvent {
	if delta == "" {
		return nil
	}
	var events []StreamEvent
	if !b.textOpen {
		index := b.nextIndex
		b.nextIndex++
		b.textOpen = true
		b.textIndex = index
		events = append(events, startEvent(index, textBlockStart{Type: "text"}))
	}
	return append(events, deltaEvent(b.textIndex, textDelta{Type: "text_delta", Text: delta}))
}

// Tool 推送一个完整的 tool_use（上游以完整事件到达时使用）。
func (b *StreamBuilder) Tool(id, name string, input map[string]any) []StreamEvent {
	key := b.resolveKey(id, name, -1)
	events, index := b.openTool(key, id, name)
	return append(events, b.emitArgs(key, index, mustJSON(input))...)
}

// ToolDelta 推送一段工具参数增量（上游分片到达时使用）。
//
// OpenAI 形态只有首片带 id/name，后续片只有 index。名字未知前不开场，
// 否则块名会落成占位的 "tool"，客户端会报 No such tool available: tool。
// 这类调用全部留到 Finish，用回合里的真实 id/name 一次性完整下发。
func (b *StreamBuilder) ToolDelta(id, name, argsDelta string, index int) []StreamEvent {
	key := b.resolveKey(id, name, index)
	if key == "" || b.opened[key] == false {
		return nil
	}
	return b.emitArgs(key, b.toolIndex[key], argsDelta)
}

// resolveKey 找到这次增量所属的块；空串表示无法确定。
func (b *StreamBuilder) resolveKey(id, name string, index int) string {
	if id != "" {
		return "id:" + id
	}
	if key, ok := b.indexKey[index]; ok {
		return key
	}
	return ""
}

// emitArgs 下发一段参数并记账；空串不发。
func (b *StreamBuilder) emitArgs(key string, index int, args string) []StreamEvent {
	if args == "" {
		return nil
	}
	b.toolArgs[key] += args
	return []StreamEvent{deltaEvent(index, inputJSONDelta{Type: "input_json_delta", PartialJSON: args})}
}

// openTool 开场一个 tool_use 块；若该块已开场则返回空事件。
// name 为空时不开场（返回 index=-1），调用方须暂存参数等名字到达。
func (b *StreamBuilder) openTool(key, id, name string) ([]StreamEvent, int) {
	if index, ok := b.toolIndex[key]; ok {
		return nil, index
	}
	if name == "" {
		return nil, -1
	}
	index := b.nextIndex
	b.nextIndex++
	b.toolIndex[key] = index
	b.opened[key] = true
	return []StreamEvent{startEvent(index, toolUseBlockStart{
		Type: "tool_use", ID: toolUseIDOf(id), Name: name, Input: map[string]any{},
	})}, index
}

func (b *StreamBuilder) toolKey(id, name string) string {
	if id != "" {
		return "id:" + id
	}
	return "name:" + name
}

// Finish 发出尚未下发的工具调用、收尾块事件、message_delta 与 message_stop。
//
// turn 是上游完整回合。流式阶段没有下发的工具调用（分片只带 index、名字未知，
// 或非流式上游）在这里用回合里的真实 id/name 完整下发；已下发过的只补差额。
func (b *StreamBuilder) Finish(turn provider.Turn) []StreamEvent {
	var events []StreamEvent
	for _, tool := range turn.ToolUses {
		key := b.toolKey(tool.ID, tool.Name)
		if key == "name:" || key == "id:" {
			continue
		}
		startEvents, index := b.openTool(key, tool.ID, tool.Name)
		events = append(events, startEvents...)
		if index < 0 {
			continue
		}
		full := mustJSON(tool.Input)
		sent := b.toolArgs[key]
		if sent != "" && strings.HasPrefix(full, sent) {
			full = full[len(sent):]
		}
		events = append(events, b.emitArgs(key, index, full)...)
	}
	// 已开场块的收尾顺序与开场一致。
	for i := 0; i < b.nextIndex; i++ {
		events = append(events, stopEvent(i))
	}
	events = append(events, StreamEvent{Event: "message_delta", Data: messageDeltaEvent{
		Type:  "message_delta",
		Delta: &stopDeltaBody{StopReason: StopReasonFromTurn(turn)},
		Usage: &outputUsageBody{OutputTokens: turn.Usage.CompletionTokens},
	}})
	events = append(events, StreamEvent{Event: "message_stop", Data: messageStopEvent{Type: "message_stop"}})
	return events
}

// toolUseIDOf 规范化工具调用 id。
func toolUseIDOf(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return newToolUseID()
	}
	if strings.HasPrefix(id, "toolu_") {
		return id
	}
	return "toolu_" + strings.TrimPrefix(id, "call_")
}
