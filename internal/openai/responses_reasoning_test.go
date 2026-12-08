package openai

import (
	"encoding/json"
	"testing"
)

// 官方规则：带 tools 的请求，历史 reasoning item 必须回放为
// chat assistant 的 reasoning_content。这里验证 Responses 入站转换。
func TestResponsesReplaysReasoningItem(t *testing.T) {
	raw := `{
		"model":"auto",
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"run ls"}]},
			{"type":"reasoning","id":"rs_1","content":[{"type":"reasoning_text","text":"需要先列目录"}]},
			{"type":"function_call","call_id":"call_1","name":"shell","arguments":"{\"cmd\":\"ls\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"file.txt"}
		]
	}`
	var req ResponsesRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	messages, _, _ := req.ToMessages()
	if len(messages) != 3 {
		t.Fatalf("messages=%d: %+v", len(messages), messages)
	}
	assistant := messages[1]
	if assistant["role"] != "assistant" {
		t.Fatalf("assistant=%+v", assistant)
	}
	if assistant["reasoning_content"] != "需要先列目录" {
		t.Fatalf("reasoning_content=%v", assistant["reasoning_content"])
	}
}

// 有些客户端只发 summary[].summary_text（DeepSeek 官方 summary 通常为空）。
func TestResponsesReasoningSummaryFallback(t *testing.T) {
	raw := `{"model":"auto","input":[
		{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"摘要思考"}]},
		{"type":"function_call","call_id":"call_1","name":"shell","arguments":"{}"}
	]}`
	var req ResponsesRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	messages, _, _ := req.ToMessages()
	if len(messages) != 1 {
		t.Fatalf("messages=%d: %+v", len(messages), messages)
	}
	if messages[0]["reasoning_content"] != "摘要思考" {
		t.Fatalf("summary fallback 失败: %+v", messages[0])
	}
}

// reasoning 不能跨越 user/tool 串到后面无关的 assistant。
func TestResponsesReasoningDoesNotCrossUser(t *testing.T) {
	raw := `{"model":"auto","input":[
		{"type":"reasoning","id":"rs_1","content":[{"type":"reasoning_text","text":"旧思考"}]},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"新问题"}]}
	]}`
	var req ResponsesRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	messages, _, _ := req.ToMessages()
	for _, m := range messages {
		if m["role"] == "assistant" {
			t.Fatalf("reasoning 不应跨 user 挂到 assistant: %+v", m)
		}
	}
}

// 没有 reasoning item 时不能凭空造字段。
func TestResponsesMissingReasoningStaysMissing(t *testing.T) {
	raw := `{"model":"auto","input":[
		{"type":"function_call","call_id":"call_1","name":"shell","arguments":"{}"}
	]}`
	var req ResponsesRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	messages, _, _ := req.ToMessages()
	if _, ok := messages[0]["reasoning_content"]; ok {
		t.Fatal("没有 reasoning item 时不能凭空造字段")
	}
}
