package anthropic

import (
	"encoding/json"
	"strings"
	"sync/atomic"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

var toolUseSeq atomic.Uint64

// newToolUseID 为缺少 id 的 tool_use 生成一个占位 id。
func newToolUseID() string {
	return "toolu_proxy_" + jsonUint(toolUseSeq.Add(1))
}

func jsonUint(v uint64) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// appendMessage 把一条 Anthropic 消息展开为 chat 消息。
//
// 一条 assistant 消息可能同时含 text 与 tool_use：合并为一条带 tool_calls 的
// assistant 消息。一条 user 消息里的 tool_result 则拆成独立的 tool 消息，
// 并且排在同条消息的正文之前。
func appendMessage(messages []map[string]any, msg Message) []map[string]any {
	role := strings.ToLower(strings.TrimSpace(msg.Role))
	if role != "user" && role != "assistant" {
		return messages
	}
	blocks, ok := msg.Content.([]any)
	if !ok {
		if text, isText := msg.Content.(string); isText {
			if text == "" {
				return messages
			}
			return append(messages, map[string]any{"role": role, "content": text})
		}
		if role == "assistant" {
			return messages
		}
		// 非常规形态不丢内容：按 JSON 文本交给上游。
		raw, _ := json.Marshal(msg.Content)
		return append(messages, map[string]any{"role": role, "content": string(raw)})
	}

	var (
		texts     []string
		images    []any
		toolCalls []map[string]any
		toolMsgs  []map[string]any
	)
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ := strings.ToLower(strings.TrimSpace(blockString(block, "type")))
		switch typ {
		case "text":
			texts = append(texts, blockString(block, "text"))
		case "thinking", "redacted_thinking":
			// 历史 thinking 不回放：上游 chat 没有对应字段，签名也无法校验。
		case "image":
			if part := imagePart(block); part != nil {
				images = append(images, part)
			}
		case "document":
			texts = append(texts, documentText(block))
		case "tool_use":
			toolCalls = append(toolCalls, map[string]any{
				"id":   firstNonEmpty(blockString(block, "id"), newToolUseID()),
				"type": "function",
				"function": map[string]any{
					"name":      blockString(block, "name"),
					"arguments": mustJSON(block["input"]),
				},
			})
		case "tool_result":
			toolMsgs = append(toolMsgs, toolResultMessage(block))
		}
	}

	// tool_result 必须紧跟发起调用的 assistant 消息，先于同条 user 消息里的正文。
	messages = append(messages, toolMsgs...)

	text := strings.Join(texts, "")
	switch {
	case len(toolCalls) > 0:
		messages = append(messages, map[string]any{
			"role":       "assistant",
			"content":    text,
			"tool_calls": toolCalls,
		})
	case len(text) > 0 && len(images) > 0:
		parts := append([]any{map[string]any{"type": "text", "text": text}}, images...)
		messages = append(messages, map[string]any{"role": role, "content": parts})
	case len(text) > 0:
		messages = append(messages, map[string]any{"role": role, "content": text})
	case len(images) > 0:
		messages = append(messages, map[string]any{"role": role, "content": images})
	case len(toolMsgs) == 0 && role == "user":
		// 空消息：补占位，避免上游拒绝空内容。
		messages = append(messages, map[string]any{"role": role, "content": "(empty message)"})
	}
	return messages
}

// toolResultMessage 把 tool_result 块转成 chat tool 消息。
// 图片块保留在内容数组里，由 provider.PromoteToolImages 上移为 user 图片消息。
func toolResultMessage(block map[string]any) map[string]any {
	content, _ := block["content"].([]any)
	var (
		texts  []string
		parts  []any
		hasImg bool
	)
	for _, raw := range content {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(blockString(part, "type"))) {
		case "text":
			texts = append(texts, blockString(part, "text"))
		case "image":
			if image := imagePart(part); image != nil {
				hasImg = true
				parts = append(parts, image)
			}
		}
	}
	msg := map[string]any{
		"role":         "tool",
		"tool_call_id": blockString(block, "tool_use_id"),
	}
	switch {
	case block["content"] == nil:
		msg["content"] = ""
	case len(content) > 0 && hasImg:
		// 文本留在 tool 消息里，图片由 PromoteToolImages 上移。
		if len(texts) > 0 {
			parts = append([]any{map[string]any{"type": "text", "text": strings.Join(texts, "\n")}}, parts...)
		}
		msg["content"] = parts
	case len(content) > 0:
		// 只有文本的数组压成单个字符串。
		msg["content"] = strings.Join(texts, "\n")
	default:
		msg["content"] = provider.NormalizeToolOutput(block["content"])
	}
	if isError, _ := block["is_error"].(bool); isError {
		msg["content"] = "Error: " + anyToString(msg["content"])
	}
	return msg
}

func anyToString(v any) string {
	s, ok := v.(string)
	if !ok {
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	return s
}

// imagePart 把 Anthropic image 块转成 chat image_url part。
func imagePart(block map[string]any) map[string]any {
	source, _ := block["source"].(map[string]any)
	if source == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(blockString(source, "type"))) {
	case "base64":
		data := blockString(source, "data")
		mediaType := firstNonEmpty(blockString(source, "media_type"), blockString(source, "mediaType"))
		if data == "" || mediaType == "" {
			return nil
		}
		return map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": "data:" + mediaType + ";base64," + data,
			},
		}
	case "url":
		if url := blockString(source, "url"); url != "" {
			return map[string]any{
				"type":      "image_url",
				"image_url": map[string]any{"url": url},
			}
		}
	}
	return nil
}

func mustJSON(v any) string {
	if v == nil {
		return "{}"
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(raw)
}
