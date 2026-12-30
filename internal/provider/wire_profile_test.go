package provider

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

const fixtureNowMs int64 = 1761140833592

type capturedRequest struct {
	header http.Header
	body   []byte
	url    string
}

type wireCapture struct {
	mu       sync.Mutex
	requests []capturedRequest
	respond  func(req *http.Request, body []byte) (*http.Response, error)
}

func (w *wireCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	h := make(http.Header, len(req.Header))
	for k, v := range req.Header {
		h[k] = append([]string(nil), v...)
	}
	w.mu.Lock()
	w.requests = append(w.requests, capturedRequest{header: h, body: body, url: req.URL.String()})
	w.mu.Unlock()
	if w.respond != nil {
		return w.respond(req, body)
	}
	return sseOK(req), nil
}

func (w *wireCapture) snapshot() []capturedRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]capturedRequest, len(w.requests))
	copy(out, w.requests)
	return out
}

func sseOK(req *http.Request) *http.Response {
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func newWireTestClient(cfg config.Config, cap *wireCapture) *Client {
	c := NewClient(cfg)
	c.HTTP = &http.Client{Transport: cap}
	c.wire.startedMs = fixtureNowMs
	return c
}

func readFixtureBody(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("parse fixture %s: %v", name, err)
	}
	return out
}

func decodeRequestPayload(t *testing.T, req capturedRequest) (map[string]any, []byte) {
	t.Helper()
	raw := req.body
	if v, ok := req.header["Content-Encoding"]; ok && len(v) == 1 && v[0] == "gzip" {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		raw, err = io.ReadAll(zr)
		_ = zr.Close()
		if err != nil {
			t.Fatalf("gunzip body: %v", err)
		}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("parse request body %q: %v", string(raw), err)
	}
	return out, raw
}

func assertJSONEqual(t *testing.T, label string, got, want any) {
	t.Helper()
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if !bytes.Equal(gb, wb) {
		t.Fatalf("%s mismatch:\n got=%s\nwant=%s", label, gb, wb)
	}
}

func assertHeadersExact(t *testing.T, got http.Header, want map[string]string) {
	t.Helper()
	gotFlat := make(map[string]string, len(got))
	for k, v := range got {
		if len(v) != 1 {
			t.Fatalf("header %q has %d values: %v", k, len(v), v)
		}
		gotFlat[k] = v[0]
	}
	if !reflect.DeepEqual(gotFlat, want) {
		for k, v := range want {
			if gotFlat[k] != v {
				t.Errorf("header %q=%q want %q", k, gotFlat[k], v)
			}
		}
		for k, v := range gotFlat {
			if _, ok := want[k]; !ok {
				t.Errorf("unexpected header %q=%q", k, v)
			}
		}
		t.Fatalf("headers mismatch: got %d headers, want %d", len(gotFlat), len(want))
	}
}

func assertNoForbiddenHeaders(t *testing.T, got http.Header) {
	t.Helper()
	for k := range got {
		lower := strings.ToLower(k)
		if wireNoSendHeaders[lower] || strings.HasPrefix(lower, "x-no-") || strings.HasPrefix(lower, "x-wb-") || strings.HasPrefix(lower, "x-expert-") {
			t.Fatalf("forbidden header sent: %q=%q", k, got.Get(k))
		}
	}
}

func headerValueExact(h http.Header, name string) (string, bool) {
	v, ok := h[name]
	if !ok || len(v) == 0 {
		return "", false
	}
	return v[0], true
}

func wireIDsForA() *WireIDs {
	return &WireIDs{
		ConversationID:        "019a0c2c-7d38-7a10-8f2a-000000000001",
		ConversationRequestID: "019a0c2c7d387a108f2a0000000002",
		MessageID:             "019a0c2c7d387a108f2a0000000003",
		RootRequestID:         "019a0c2c7d387a108f2a0000000002",
		TraceID:               "de350a733128540ea05ce6c2c4a9b0ee",
		ParentSpanID:          "7c1ba40eaf6141c2",
		SpanID:                "2222222222222222",
		ContextWindowID:       "019a0c2c-7d38-709f-8808-f68b5f38f7c0",
		ClientSendTimeMs:      fixtureNowMs,
	}
}

func optionsA() ChatOptions {
	return ChatOptions{
		Model:               "deepseek-v4.1-flash",
		Product:             "workbuddy",
		Site:                "domestic",
		UserID:              "00000000-0000-4000-8000-000000000001",
		BearerToken:         "<REDACTED>",
		KeepSystem:          true,
		Stream:              true,
		ReasoningEffort:     "high",
		MaxCompletionTokens: 4096,
		Messages: []map[string]any{
			{"role": "system", "content": "You are a helpful assistant."},
			{"role": "user", "content": "hello"},
		},
		WireIDs: wireIDsForA(),
	}
}

func expectedHeadersA() map[string]string {
	return map[string]string{
		"Accept":                      "application/json",
		"Content-Type":                "application/json",
		"Content-Encoding":            "gzip",
		"x-stainless-arch":            "arm64",
		"x-stainless-lang":            "js",
		"x-stainless-os":              "MacOS",
		"x-stainless-package-version": "7.39.0",
		"x-stainless-retry-count":     "0",
		"x-stainless-runtime":         "node",
		"x-stainless-runtime-version": "v22.21.1",
		"X-Conversation-ID":           "019a0c2c-7d38-7a10-8f2a-000000000001",
		"X-Agent-Intent":              "craft",
		"X-Agent-Runtime":             "local-agent",
		"X-Client-Version":            "5.13.2",
		"X-Client-Platform":           "macos",
		"X-Client-Product":            "WorkBuddy",
		"X-Private-Data":              "true",
		"X-IDE-Name":                  "WorkBuddy",
		"X-IDE-Type":                  "WorkBuddy",
		"X-IDE-Version":               "5.13.2",
		"X-Domain":                    "www.workbuddy.cn",
		"Authorization":               "Bearer <REDACTED>",
		"X-User-Id":                   "00000000-0000-4000-8000-000000000001",
		"X-Auth-Method":               "bearer",
		"X-Userinfo":                  "eyJ1aW4iOiIwMDAwMDAwMC0wMDAwLTQwMDAtODAwMC0wMDAwMDAwMDAwMDEiLCJ0b2tlbl9zb3VyY2UiOiJiZWFyZXIifQ==",
		"X-Request-ID":                "019a0c2c7d387a108f2a0000000003",
		"X-Conversation-Message-ID":   "019a0c2c7d387a108f2a0000000003",
		"X-Conversation-Request-ID":   "019a0c2c7d387a108f2a0000000002",
		"X-Root-Request-ID":           "019a0c2c7d387a108f2a0000000002",
		"X-Agent-Type":                "main",
		"X-Agent-Core":                "agent-cli",
		"X-Feature-Module":            "local-task",
		"baggage":                     "buddyId=,buddyName=,workbuddy.prompt_request_id=de350a733128540ea05ce6c2c4a9b0ee,workbuddy.client_send_time=1761140833592,codebuddy.session_id=019a0c2c-7d38-7a10-8f2a-000000000001,workbuddy.client_platform=pc,codebuddy.conversation_request_id=019a0c2c7d387a108f2a0000000002,x-agent-intent=craft",
		"X-Agent-Purpose":             "conversation",
		"traceparent":                 "00-de350a733128540ea05ce6c2c4a9b0ee-2222222222222222-01",
		"b3":                          "de350a733128540ea05ce6c2c4a9b0ee-2222222222222222-1-7c1ba40eaf6141c2",
		"X-B3-TraceId":                "de350a733128540ea05ce6c2c4a9b0ee",
		"X-B3-ParentSpanId":           "7c1ba40eaf6141c2",
		"X-B3-SpanId":                 "2222222222222222",
		"X-B3-Sampled":                "1",
		"X-Trace-ID":                  "de350a733128540ea05ce6c2c4a9b0ee",
		"X-Product":                   "SaaS",
		"User-Agent":                  "WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0",
	}
}

func TestWorkBuddyCLIFixtureA_CNMainStep0(t *testing.T) {
	cap := &wireCapture{}
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
	opts := optionsA()
	res, err := client.Complete(context.Background(), opts)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.Trace.ConversationID != opts.WireIDs.ConversationID || res.Trace.ConversationRequestID != opts.WireIDs.ConversationRequestID || res.Trace.MessageID != opts.WireIDs.MessageID {
		t.Fatalf("trace=%+v", res.Trace)
	}
	reqs := cap.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests=%d", len(reqs))
	}
	req := reqs[0]
	if req.url != "https://www.workbuddy.cn/v2/chat/completions" {
		t.Fatalf("url=%s", req.url)
	}
	if string(req.header["Content-Encoding"][0]) != "gzip" {
		t.Fatalf("Content-Encoding=%v", req.header["Content-Encoding"])
	}
	assertHeadersExact(t, req.header, expectedHeadersA())
	assertNoForbiddenHeaders(t, req.header)

	body, raw := decodeRequestPayload(t, req)
	want := readFixtureBody(t, "wire_fixture_a_body.json")
	assertJSONEqual(t, "fixture A body", body, want)
	// body_decoded_is_canonical：解压后的原始字节应等于 canonical compact 无转义 JSON。
	canon, _ := marshalJSONNoEscape(body)
	if string(canon) != string(raw) {
		t.Fatalf("fixture A body not canonical:\n got=%s\nwant=%s", raw, canon)
	}
}

func TestWorkBuddyCLIFixtureB_GLToolStep1(t *testing.T) {
	ids := &WireIDs{
		ConversationID:        "019a0c2c-7d38-7a10-8f2a-000000000021",
		ConversationRequestID: "019a0c2c7d387a108f2a0000000022",
		MessageID:             "019a0c2c7d387a108f2a0000000025",
		RootRequestID:         "019a0c2c7d387a108f2a0000000022",
		PreviousMessageID:     "019a0c2c7d387a108f2a0000000023",
		TraceID:               "e0e98dc923ec9c9cad61f01049de0559",
		ParentSpanID:          "05c78d245c59e543",
		SpanID:                "3333333333333333",
		ContextWindowID:       "019a0c2c-7d38-7aca-a1f4-16835ece12f3",
		ClientSendTimeMs:      fixtureNowMs,
		StepIndex:             1,
	}
	opts := ChatOptions{
		Model:       "glm-5.3",
		Product:     "workbuddy",
		Site:        "global",
		UserID:      "00000000-0000-4000-8000-000000000002",
		BearerToken: "<REDACTED>",
		KeepSystem:  true,
		Stream:      true,
		Messages: []map[string]any{
			{"role": "user", "content": "hi"},
			{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "read", "arguments": "{}"}}}},
			{"role": "tool", "tool_call_id": "call_1", "content": "ok"},
		},
		WireIDs: ids,
	}
	// 文档 fixture B 的 messages 首条不是 system；仓库现有 Complete 对 global 会补 canonical system，
	// 因此这里单独验证 decorator 的 body 逐字段结果，headers 走真实 Complete 路径。
	body := map[string]any{
		"model":          "glm-5.3",
		"messages":       opts.Messages,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	ApplyReasoningFields(body, opts)
	decorateWorkBuddyCLIBody(body, opts, *ids, "global", false)
	wantBody := readFixtureBody(t, "wire_fixture_b_body.json")
	assertJSONEqual(t, "fixture B body", body, wantBody)

	cap := &wireCapture{}
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	reqs := cap.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests=%d", len(reqs))
	}
	wantHeaders := expectedHeadersB()
	assertHeadersExact(t, reqs[0].header, wantHeaders)
	assertNoForbiddenHeaders(t, reqs[0].header)
}

func expectedHeadersB() map[string]string {
	return map[string]string{
		"Accept":                      "application/json",
		"Content-Type":                "application/json",
		"Content-Encoding":            "gzip",
		"x-stainless-arch":            "arm64",
		"x-stainless-lang":            "js",
		"x-stainless-os":              "MacOS",
		"x-stainless-package-version": "7.39.0",
		"x-stainless-retry-count":     "0",
		"x-stainless-runtime":         "node",
		"x-stainless-runtime-version": "v22.21.1",
		"X-Conversation-ID":           "019a0c2c-7d38-7a10-8f2a-000000000021",
		"X-Agent-Intent":              "craft",
		"X-Agent-Runtime":             "local-agent",
		"X-Client-Version":            "5.13.4",
		"X-Client-Platform":           "macos",
		"X-Client-Product":            "workbuddy-ai",
		"X-Private-Data":              "true",
		"X-IDE-Name":                  "WorkBuddy",
		"X-IDE-Type":                  "WorkBuddy",
		"X-IDE-Version":               "5.13.4",
		"X-Domain":                    "www.workbuddy.ai",
		"Authorization":               "Bearer <REDACTED>",
		"X-User-Id":                   "00000000-0000-4000-8000-000000000002",
		"X-Auth-Method":               "bearer",
		"X-Userinfo":                  "eyJ1aW4iOiIwMDAwMDAwMC0wMDAwLTQwMDAtODAwMC0wMDAwMDAwMDAwMDIiLCJ0b2tlbl9zb3VyY2UiOiJiZWFyZXIifQ==",
		"X-Request-ID":                "019a0c2c7d387a108f2a0000000025",
		"X-Conversation-Message-ID":   "019a0c2c7d387a108f2a0000000025",
		"X-Conversation-Request-ID":   "019a0c2c7d387a108f2a0000000022",
		"X-Root-Request-ID":           "019a0c2c7d387a108f2a0000000022",
		"X-Agent-Type":                "main",
		"X-Agent-Core":                "agent-cli",
		"X-Feature-Module":            "local-task",
		"baggage":                     "buddyId=,buddyName=,workbuddy.prompt_request_id=e0e98dc923ec9c9cad61f01049de0559,workbuddy.client_send_time=1761140833592,codebuddy.session_id=019a0c2c-7d38-7a10-8f2a-000000000021,workbuddy.client_platform=pc,codebuddy.conversation_request_id=019a0c2c7d387a108f2a0000000022,x-agent-intent=craft",
		"X-Agent-Purpose":             "conversation",
		"traceparent":                 "00-e0e98dc923ec9c9cad61f01049de0559-3333333333333333-01",
		"b3":                          "e0e98dc923ec9c9cad61f01049de0559-3333333333333333-1-05c78d245c59e543",
		"X-B3-TraceId":                "e0e98dc923ec9c9cad61f01049de0559",
		"X-B3-ParentSpanId":           "05c78d245c59e543",
		"X-B3-SpanId":                 "3333333333333333",
		"X-B3-Sampled":                "1",
		"X-Trace-ID":                  "e0e98dc923ec9c9cad61f01049de0559",
		"X-Product":                   "SaaS",
		"User-Agent":                  "WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0",
	}
}

func TestWorkBuddyCLIFixtureC_GLGrowthEvent(t *testing.T) {
	ids := &WireIDs{
		ConversationID:        "019a0c2c-7d38-7a10-8f2a-000000000011",
		ConversationRequestID: "019a0c2c7d387a108f2a0000000012",
		MessageID:             "019a0c2c7d387a108f2a0000000013",
		RootRequestID:         "019a0c2c7d387a108f2a0000000012",
		TraceID:               "8b070c632e087c2ef94fc09d4c98e428",
		ParentSpanID:          "55897841004dc72a",
		SpanID:                "4444444444444444",
		ContextWindowID:       "019a0c2c-7d38-726b-9ebe-de85c35113a7",
		ClientSendTimeMs:      fixtureNowMs,
	}
	opts := ChatOptions{
		Model:            "gpt-5.5",
		ModelDisplayName: "GPT-5.5",
		Product:          "workbuddy",
		Site:             "global",
		UserID:           "00000000-0000-4000-8000-000000000001",
		BearerToken:      "<REDACTED>",
		KeepSystem:       true,
		Stream:           true,
		ExtraVars:        map[string]any{"callerKey": "kept"},
		Messages: []map[string]any{
			{"role": "system", "content": "You are a helpful assistant."},
			{"role": "user", "content": "跑一下测试"},
		},
		WireIDs: ids,
	}
	cap := &wireCapture{}
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WireGrowthEvent: true}, cap)
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	reqs := cap.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests=%d", len(reqs))
	}
	body, _ := decodeRequestPayload(t, reqs[0])
	wantBody := readFixtureBody(t, "wire_fixture_c_body.json")
	assertJSONEqual(t, "fixture C body", body, wantBody)
	assertHeadersExact(t, reqs[0].header, expectedHeadersC())
}

func expectedHeadersC() map[string]string {
	h := expectedHeadersB()
	h["X-Conversation-ID"] = "019a0c2c-7d38-7a10-8f2a-000000000011"
	h["X-User-Id"] = "00000000-0000-4000-8000-000000000001"
	h["X-Userinfo"] = "eyJ1aW4iOiIwMDAwMDAwMC0wMDAwLTQwMDAtODAwMC0wMDAwMDAwMDAwMDEiLCJ0b2tlbl9zb3VyY2UiOiJiZWFyZXIifQ=="
	h["X-Request-ID"] = "019a0c2c7d387a108f2a0000000013"
	h["X-Conversation-Message-ID"] = "019a0c2c7d387a108f2a0000000013"
	h["X-Conversation-Request-ID"] = "019a0c2c7d387a108f2a0000000012"
	h["X-Root-Request-ID"] = "019a0c2c7d387a108f2a0000000012"
	h["baggage"] = "buddyId=,buddyName=,workbuddy.prompt_request_id=8b070c632e087c2ef94fc09d4c98e428,workbuddy.client_send_time=1761140833592,codebuddy.session_id=019a0c2c-7d38-7a10-8f2a-000000000011,workbuddy.client_platform=pc,codebuddy.conversation_request_id=019a0c2c7d387a108f2a0000000012,x-agent-intent=craft"
	h["traceparent"] = "00-8b070c632e087c2ef94fc09d4c98e428-4444444444444444-01"
	h["b3"] = "8b070c632e087c2ef94fc09d4c98e428-4444444444444444-1-55897841004dc72a"
	h["X-B3-TraceId"] = "8b070c632e087c2ef94fc09d4c98e428"
	h["X-B3-ParentSpanId"] = "55897841004dc72a"
	h["X-B3-SpanId"] = "4444444444444444"
	h["X-Trace-ID"] = "8b070c632e087c2ef94fc09d4c98e428"
	return h
}

func TestWorkBuddyCLINoGrowthEventOnCN(t *testing.T) {
	cap := &wireCapture{}
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WireGrowthEvent: true}, cap)
	opts := optionsA()
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	body, _ := decodeRequestPayload(t, cap.snapshot()[0])
	extra := body["extra_vars"].(map[string]any)
	if _, ok := extra["growthEvent"]; ok {
		t.Fatalf("CN must not add growthEvent: %v", extra["growthEvent"])
	}
}

func TestWorkBuddyCLIGrowthEventDefaultOffOnGL(t *testing.T) {
	cap := &wireCapture{}
	// 默认 config（WireGrowthEvent 零值=false）：GL 用户发言也不得补 growthEvent（P2-5）。
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
	opts := optionsA()
	opts.Site = "global"
	opts.UserID = "00000000-0000-4000-8000-000000000001"
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	body, _ := decodeRequestPayload(t, cap.snapshot()[0])
	extra := body["extra_vars"].(map[string]any)
	if _, ok := extra["growthEvent"]; ok {
		t.Fatalf("default (off) must not emit growthEvent: %v", extra["growthEvent"])
	}
}

func TestWorkBuddyCLIPromptCacheKeyPolicy(t *testing.T) {
	cap := &wireCapture{}
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
	opts := optionsA()
	opts.PromptCacheKey = "client-sess-1"
	opts.ExtraFields = map[string]any{"prompt_cache_retention": "1h", "custom_field": "kept"}
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	body, _ := decodeRequestPayload(t, cap.snapshot()[0])
	if _, ok := body["prompt_cache_key"]; ok {
		t.Fatalf("default policy must not pass through prompt_cache_key: %v", body["prompt_cache_key"])
	}
	if _, ok := body["prompt_cache_retention"]; ok {
		t.Fatal("prompt_cache_retention must be removed")
	}
	if body["custom_field"] != "kept" {
		t.Fatalf("client extra field lost: %v", body["custom_field"])
	}

	// Fixture D2 派生值。
	if got := derivePromptCacheKey("00000000-0000-4000-8000-000000000002", "client-sess-1", fixtureNowMs); got != "019a0c2c-7d38-7cfc-9d82-9205b935cd19" {
		t.Fatalf("derivePromptCacheKey=%s", got)
	}

	// 可选透传：对任意外部显式键都按 (uid, clientKey) 确定性派生，不依赖 first-owner 内存归属。
	pcap := &wireCapture{}
	pclient := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WirePromptCacheKeyPassthrough: true}, pcap)
	uidA := "00000000-0000-4000-8000-000000000001"
	if got := pclient.outboundPromptCacheKey(uidA, "client-sess-1"); got != "019a0c2c-7d38-7b9a-bf2e-3af390a475bf" {
		t.Fatalf("uidA derived key=%s", got)
	}
	if got := pclient.outboundPromptCacheKey("00000000-0000-4000-8000-000000000002", "client-sess-1"); got != "019a0c2c-7d38-7cfc-9d82-9205b935cd19" {
		t.Fatalf("isolated key=%s", got)
	}
	if got := pclient.outboundPromptCacheKey(uidA, "client-sess-1"); got != "019a0c2c-7d38-7b9a-bf2e-3af390a475bf" {
		t.Fatalf("same uid+key not stable=%s", got)
	}
	// 未知/空输入不生成键。
	if got := pclient.outboundPromptCacheKey("", "client-sess-1"); got != "" {
		t.Fatalf("empty uid key=%q", got)
	}
	if got := pclient.outboundPromptCacheKey(uidA, ""); got != "" {
		t.Fatalf("empty client key=%q", got)
	}
	// 模拟进程重启/多实例：全新 Client（不同 startedMs、空内存）仍得到相同派生值且保持跨账号隔离。
	restarted := NewClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WirePromptCacheKeyPassthrough: true})
	restarted.wire.startedMs = fixtureNowMs + 999999
	if got := restarted.outboundPromptCacheKey(uidA, "client-sess-1"); got != "019a0c2c-7d38-7b9a-bf2e-3af390a475bf" {
		t.Fatalf("restart changed uidA key=%s", got)
	}
	if got := restarted.outboundPromptCacheKey("00000000-0000-4000-8000-000000000002", "client-sess-1"); got == "019a0c2c-7d38-7b9a-bf2e-3af390a475bf" || got != "019a0c2c-7d38-7cfc-9d82-9205b935cd19" {
		t.Fatalf("restart isolation failed=%s", got)
	}
	// uidA 在真实 Complete 中同样输出派生键而不是原值。
	optsAForPck := optionsA()
	optsAForPck.PromptCacheKey = "client-sess-1"
	if _, err := pclient.Complete(context.Background(), optsAForPck); err != nil {
		t.Fatalf("uidA passthrough Complete: %v", err)
	}
	bodyA, _ := decodeRequestPayload(t, pcap.snapshot()[0])
	if bodyA["prompt_cache_key"] != "019a0c2c-7d38-7b9a-bf2e-3af390a475bf" {
		t.Fatalf("uidA prompt_cache_key=%v", bodyA["prompt_cache_key"])
	}
	optsB := optionsA()
	optsB.UserID = "00000000-0000-4000-8000-000000000002"
	optsB.PromptCacheKey = "client-sess-1"
	if _, err := pclient.Complete(context.Background(), optsB); err != nil {
		t.Fatalf("passthrough Complete: %v", err)
	}
	bodyB, _ := decodeRequestPayload(t, pcap.snapshot()[1])
	if bodyB["prompt_cache_key"] != "019a0c2c-7d38-7cfc-9d82-9205b935cd19" {
		t.Fatalf("isolated prompt_cache_key=%v", bodyB["prompt_cache_key"])
	}
	// 无显式键时绝不自动补。
	optsNoKey := optionsA()
	if _, err := client.Complete(context.Background(), optsNoKey); err != nil {
		t.Fatal(err)
	}
	bodyNoKey, _ := decodeRequestPayload(t, cap.snapshot()[1])
	if _, ok := bodyNoKey["prompt_cache_key"]; ok {
		t.Fatal("prompt_cache_key must stay absent when client did not send it")
	}
}

func TestWorkBuddyCLIHeaderMatrix(t *testing.T) {
	baseOpts := func() ChatOptions {
		return ChatOptions{
			Model:       "m",
			Product:     "workbuddy",
			Site:        "domestic",
			UserID:      "u1",
			BearerToken: "tok",
			Messages:    []map[string]any{{"role": "user", "content": "hi"}},
		}
	}
	build := func(cfg config.Config, opts ChatOptions) http.Header {
		client := NewClient(cfg)
		client.wire.startedMs = fixtureNowMs
		h, _ := client.BuildProtocolDirectHeaders(opts)
		return h
	}

	t.Run("CN personal default", func(t *testing.T) {
		h := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, baseOpts())
		if v, _ := headerValueExact(h, "X-Private-Data"); v != "true" {
			t.Fatalf("private data=%q", v)
		}
		if _, ok := headerValueExact(h, "X-Enterprise-Id"); ok {
			t.Fatal("personal must not send X-Enterprise-Id")
		}
		if _, ok := headerValueExact(h, "X-Tenant-Id"); ok {
			t.Fatal("personal must not send X-Tenant-Id")
		}
		if _, ok := headerValueExact(h, "X-Department-Info"); ok {
			t.Fatal("personal must not send X-Department-Info")
		}
		if _, ok := headerValueExact(h, "X-Device-Token"); ok {
			t.Fatal("no device token configured")
		}
		if _, ok := headerValueExact(h, "X-Stainless-Timeout"); ok {
			t.Fatal("X-Stainless-Timeout off by default")
		}
		raw, _ := base64.StdEncoding.DecodeString(h["X-Userinfo"][0])
		if string(raw) != "{\"uin\":\"u1\",\"token_source\":\"bearer\"}" {
			t.Fatalf("X-Userinfo=%s", raw)
		}
		assertNoForbiddenHeaders(t, h)
	})

	t.Run("enterprise headers", func(t *testing.T) {
		opts := baseOpts()
		opts.EnterpriseID = "ent-1"
		opts.TenantID = "tenant-1"
		opts.DepartmentFullName = "Dept/A"
		h := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WirePrivateDataMode: config.WirePrivateDataFalse}, opts)
		if h["X-Enterprise-Id"][0] != "ent-1" || h["X-Tenant-Id"][0] != "tenant-1" || h["X-Department-Info"][0] != "Dept/A" {
			t.Fatalf("enterprise headers=%v", h)
		}
		if h["X-Private-Data"][0] != "true" {
			t.Fatal("enterprise must always send X-Private-Data true")
		}
		raw, _ := base64.StdEncoding.DecodeString(h["X-Userinfo"][0])
		if string(raw) != "{\"uin\":\"u1\",\"owner_uin\":\"ent-1\",\"token_source\":\"bearer\"}" {
			t.Fatalf("enterprise X-Userinfo=%s", raw)
		}
		// tenant 缺省回落 enterprise id；空 department 不发。
		opts.TenantID = ""
		opts.DepartmentFullName = ""
		h2 := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, opts)
		if h2["X-Tenant-Id"][0] != "ent-1" {
			t.Fatalf("tenant fallback=%q", h2["X-Tenant-Id"][0])
		}
		if _, ok := headerValueExact(h2, "X-Department-Info"); ok {
			t.Fatal("empty department must not be sent")
		}
	})

	t.Run("private data modes", func(t *testing.T) {
		cases := []struct {
			mode, site string
			enterprise bool
			want       string
		}{
			{config.WirePrivateDataFalse, "domestic", false, "false"},
			{config.WirePrivateDataFalse, "global", false, "false"},
			{config.WirePrivateDataOfficial, "domestic", false, "false"},
			{config.WirePrivateDataOfficial, "global", false, "true"},
			{config.WirePrivateDataOfficial, "domestic", true, "true"},
			{config.WirePrivateDataTrue, "domestic", false, "true"},
			{"unknown", "global", false, "true"},
		}
		for _, tc := range cases {
			opts := baseOpts()
			opts.Site = tc.site
			if tc.enterprise {
				opts.EnterpriseID = "ent"
			}
			h := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WirePrivateDataMode: tc.mode}, opts)
			if h["X-Private-Data"][0] != tc.want {
				t.Fatalf("mode=%s site=%s enterprise=%v got=%s want=%s", tc.mode, tc.site, tc.enterprise, h["X-Private-Data"][0], tc.want)
			}
		}
	})

	t.Run("windows platform", func(t *testing.T) {
		h := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WirePlatform: config.WirePlatformWindowsX64}, baseOpts())
		if h["X-Client-Platform"][0] != "windows" || h["x-stainless-os"][0] != "Windows" || h["x-stainless-arch"][0] != "x64" {
			t.Fatalf("windows platform headers wrong: %v", h)
		}
	})

	t.Run("stainless timeout opt-in", func(t *testing.T) {
		h := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WireEmitStainlessTimeout: true}, baseOpts())
		if v, ok := headerValueExact(h, "X-Stainless-Timeout"); !ok || v != "1200" {
			t.Fatalf("X-Stainless-Timeout=%q ok=%v", v, ok)
		}
	})

	t.Run("missing uid does not fabricate anonymous", func(t *testing.T) {
		opts := baseOpts()
		opts.UserID = ""
		h := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, opts)
		if _, ok := headerValueExact(h, "X-User-Id"); ok {
			t.Fatal("missing uid must not send X-User-Id")
		}
		if _, ok := headerValueExact(h, "X-Userinfo"); ok {
			t.Fatal("missing uid must not send X-Userinfo")
		}
		if _, ok := headerValueExact(h, "X-Auth-Method"); !ok {
			t.Fatal("X-Auth-Method must still be sent")
		}
	})

	t.Run("device token only when supplied", func(t *testing.T) {
		opts := baseOpts()
		opts.DeviceToken = "v3:real-token"
		opts.ExtraHeaders = map[string]string{
			"X-Device-Token-Error": "fake-error",
			"X-Device-Token":       "spoofed-token",
			"x-stainless-arch":     "spoofed-arch",
			"x-stainless-os":       "Linux",
			"x-stainless-foo":      "injected",
			"X-Stainless-Timeout":  "999",
			"Origin":               "https://evil.example",
			"Referer":              "https://evil.example",
			"Accept-Language":      "zh-CN",
			"X-Requested-With":     "XMLHttpRequest",
			"X-Product-Version":    "9.9.9",
			"X-Env-ID":             "production",
			"X-Device-Id":          "device-id",
			"X-Session-ID":         "session",
			"X-Request-ID":         "spoofed",
			"User-Agent":           "spoofed",
			"X-Debug":              "allowed",
		}
		h := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, opts)
		if v, ok := headerValueExact(h, "X-Device-Token"); !ok || v != "v3:real-token" {
			t.Fatalf("X-Device-Token=%q ok=%v", v, ok)
		}
		if _, ok := headerValueExact(h, "X-Device-Token-Error"); ok {
			t.Fatal("never send X-Device-Token-Error")
		}
		if _, ok := headerValueExact(h, "X-Debug"); !ok {
			t.Fatal("non-critical ExtraHeaders should be kept")
		}
		if h["X-Request-ID"][0] == "spoofed" || h["User-Agent"][0] == "spoofed" {
			t.Fatal("wire-critical headers must not be overridden by ExtraHeaders")
		}
		if h["x-stainless-arch"][0] != "arm64" || h["x-stainless-os"][0] != "MacOS" {
			t.Fatalf("x-stainless-* must not be overridden by ExtraHeaders: %v", h)
		}
		if _, ok := headerValueExact(h, "x-stainless-foo"); ok {
			t.Fatal("ExtraHeaders must not inject x-stainless-* headers")
		}
		if _, ok := headerValueExact(h, "X-Stainless-Timeout"); ok {
			t.Fatal("ExtraHeaders must not inject X-Stainless-Timeout")
		}
		assertNoForbiddenHeaders(t, h)
	})

	t.Run("device token cannot be injected via ExtraHeaders", func(t *testing.T) {
		opts := baseOpts()
		opts.ExtraHeaders = map[string]string{
			"X-Device-Token": "injected-token",
		}
		h := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, opts)
		if _, ok := headerValueExact(h, "X-Device-Token"); ok {
			t.Fatalf("X-Device-Token must only come from opts.DeviceToken: %v", h["X-Device-Token"])
		}
	})

	t.Run("codebuddy product keeps legacy", func(t *testing.T) {
		opts := baseOpts()
		opts.Product = "codebuddy"
		h := build(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, opts)
		if h.Get("X-IDE-Type") != "CLI" || h.Get("X-Requested-With") != "XMLHttpRequest" {
			t.Fatalf("codebuddy should stay legacy: %v", h)
		}
		if _, ok := headerValueExact(h, "x-stainless-arch"); ok {
			t.Fatal("codebuddy must not get workbuddy-cli headers")
		}
	})
}

func TestWorkBuddyCLILegacyGoldenRichByteForByte(t *testing.T) {
	// P3-4：覆盖 < > &、数字、tools/tool_choice、extra_vars/extra_fields、top_p/temperature 等，
	// 证明 legacy 字节级输出未受 WireProfile 改动影响（HTML 仍按 json.Marshal 转义）。
	cap := &wireCapture{}
	client := NewClient(config.Config{})
	client.HTTP = &http.Client{Transport: cap}
	temp := 0.25
	topP := 0.9
	opts := ChatOptions{
		Model:               "legacy-rich-model",
		Product:             "workbuddy",
		Site:                "domestic",
		UserID:              "u1",
		BearerToken:         "tok",
		KeepSystem:          true,
		Stream:              true,
		Temperature:         &temp,
		TopP:                &topP,
		ReasoningEffort:     "high",
		MaxCompletionTokens: 128,
		ToolChoice:          "auto",
		Tools: []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "calc",
					"description": "calc <b> & more",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"n": map[string]any{"type": "number", "description": "1 < n & n > 0"},
						},
						"required": []any{"n"},
					},
				},
			},
		},
		ExtraVars:   map[string]any{"callerKey": "<keep>&123", "numeric": 42},
		ExtraFields: map[string]any{"custom_number": 42, "extra_vars": map[string]any{"custom": "<x>&y"}},
		Messages: []map[string]any{
			{"role": "system", "content": "You are <helpful> & concise; version 2."},
			{"role": "user", "content": "<tag> a & b \"quoted\" 123"},
		},
	}
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	reqs := cap.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests=%d", len(reqs))
	}
	raw := reqs[0].body
	want, err := os.ReadFile(filepath.Join("testdata", "legacy_chat_rich_body.golden"))
	if err != nil {
		t.Fatalf("read legacy rich golden: %v", err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("legacy rich body changed:\n got=%s\nwant=%s", raw, want)
	}
	if !bytes.Contains(raw, []byte("\\u003c")) || !bytes.Contains(raw, []byte("\\u0026")) || !bytes.Contains(raw, []byte("\\u003e")) {
		t.Fatalf("legacy rich body should keep HTML escaping: %s", raw)
	}
	if bytes.Contains(raw, []byte("callerKey")) || bytes.Contains(raw, []byte("custom_number")) {
		t.Fatalf("legacy must not start merging workbuddy extra fields: %s", raw)
	}
}

func TestWorkBuddyCLILegacyGoldenByteForByte(t *testing.T) {
	cap := &wireCapture{}
	client := NewClient(config.Config{})
	client.HTTP = &http.Client{Transport: cap}
	temp := 0.25
	opts := ChatOptions{
		Model:               "legacy-model",
		Product:             "workbuddy",
		Site:                "domestic",
		UserID:              "u1",
		BearerToken:         "tok",
		KeepSystem:          true,
		Stream:              true,
		Temperature:         &temp,
		ReasoningEffort:     "high",
		MaxCompletionTokens: 16,
		Messages: []map[string]any{
			{"role": "system", "content": "You are a helpful assistant."},
			{"role": "user", "content": "hi"},
		},
	}
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	reqs := cap.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests=%d", len(reqs))
	}
	raw := reqs[0].body
	want, err := os.ReadFile(filepath.Join("testdata", "legacy_chat_body.golden"))
	if err != nil {
		t.Fatalf("read legacy golden: %v", err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("legacy body changed:\n got=%s\nwant=%s", raw, want)
	}
	// 旧版混合头必须保持原样。
	if reqs[0].header.Get("User-Agent") != "VSCode/1.119.0 WorkBuddy/4.9.29177644" {
		t.Fatalf("legacy UA=%q", reqs[0].header.Get("User-Agent"))
	}
	if reqs[0].header.Get("X-IDE-Type") != "VSCode" || reqs[0].header.Get("X-Product-Version") != "4.9.29177644" || reqs[0].header.Get("X-Env-ID") != "production" {
		t.Fatalf("legacy headers changed: %v", reqs[0].header)
	}
	if reqs[0].header.Get("Accept") != "text/event-stream, application/json" || reqs[0].header.Get("X-Requested-With") != "XMLHttpRequest" {
		t.Fatalf("legacy accept/requested-with changed: %v", reqs[0].header)
	}
	if _, ok := reqs[0].header["Content-Encoding"]; ok {
		t.Fatal("legacy must not gzip")
	}
	if _, ok := reqs[0].header["x-stainless-arch"]; ok {
		t.Fatal("legacy must not send x-stainless headers")
	}
}
