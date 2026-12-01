package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// messagesUpstreamTransport 模拟上游：返回一段文本 + 一次工具调用，并记录收到的请求体。
type messagesUpstreamTransport struct {
	body string
	sent []string
}

func (t *messagesUpstreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	if !strings.Contains(req.URL.Path, "chat") {
		return &http.Response{StatusCode: http.StatusOK, Header: header,
			Body: io.NopCloser(strings.NewReader(`{"models":[],"data":{}}`)), Request: req}, nil
	}
	raw, _ := io.ReadAll(req.Body)
	t.sent = append(t.sent, string(raw))
	header.Set("Content-Type", "text/event-stream")
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: header,
		Body: io.NopCloser(strings.NewReader(t.body)), Request: req}, nil
}

const messagesToolSSE = "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"p\\\":\\\"x\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n" +
	"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":30,\"completion_tokens\":4,\"total_tokens\":34}}\n\ndata: [DONE]\n\n"

func messagesRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "secret-key") // Claude Code 用 x-api-key 而非 Bearer
	req.Header.Set("anthropic-version", "2023-06-01")
	return req
}

// 非流式：tool_use 必须翻译成 Anthropic 内容块，stop_reason=tool_use。
func TestMessagesNonStreamToolUse(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	seedBothSites(t, srv)
	transport := &messagesUpstreamTransport{body: messagesToolSSE}
	srv.Svc.Provider.HTTP = &http.Client{Transport: transport}

	body := `{"model":"auto","max_tokens":100,"system":"be brief","messages":[
		{"role":"user","content":[{"type":"text","text":"read x"}]}],
		"tools":[{"name":"read","input_schema":{"type":"object"}}]}`
	rec := doRequest(srv, messagesRequest(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Type       string `json:"type"`
		Role       string `json:"role"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type  string         `json:"type"`
			ID    string         `json:"id"`
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		} `json:"content"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v %s", err, rec.Body.String())
	}
	if resp.Type != "message" || resp.Role != "assistant" || resp.StopReason != "tool_use" {
		t.Fatalf("head wrong: %+v", resp)
	}
	if len(resp.Content) != 1 || resp.Content[0].Type != "tool_use" || resp.Content[0].ID != "toolu_1" ||
		resp.Content[0].Name != "read" || resp.Content[0].Input["p"] != "x" {
		t.Fatalf("content wrong: %+v", resp.Content)
	}
	if resp.Usage.InputTokens != 30 || resp.Usage.OutputTokens != 4 {
		t.Fatalf("usage wrong: %+v", resp.Usage)
	}
	// 上游收到的是 chat 形态：system 消息 + function 工具。
	up := transport.sent[0]
	if !strings.Contains(up, `"role":"system"`) || !strings.Contains(up, `"parameters"`) {
		t.Fatalf("upstream body not translated: %s", up)
	}
}

// 流式：事件序列必须是 message_start … message_delta → message_stop。
func TestMessagesStreamSequence(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	seedBothSites(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: &messagesUpstreamTransport{
		body: "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"th\"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"content\":\"hel\"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":2,\"total_tokens\":11}}\n\ndata: [DONE]\n\n",
	}}
	body := `{"model":"auto","max_tokens":50,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	rec := doRequest(srv, messagesRequest(body))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var names []string
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			names = append(names, v)
		}
	}
	got := strings.Join(names, ",")
	for _, want := range []string{
		"message_start,content_block_start,content_block_delta",       // thinking
		"content_block_start,content_block_delta,content_block_delta", // text
		"content_block_stop,content_block_stop,message_delta,message_stop",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("sequence missing %q:\n%s\nevents:\n%s", want, got, rec.Body.String())
		}
	}
	if !strings.Contains(rec.Body.String(), `"stop_reason":"end_turn"`) {
		t.Fatalf("missing end_turn:\n%s", rec.Body.String())
	}
}

// 鉴权失败与缺字段必须返回 Anthropic 错误形态。
func TestMessagesErrors(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/v1/messages", strings.NewReader(`{}`))
	req.Header.Set("x-api-key", "wrong")
	rec := doRequest(srv, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("auth: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doRequest(srv, messagesRequest(`{"model":"auto","max_tokens":5,"messages":[]}`))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request_error"`) {
		t.Fatalf("validation: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
