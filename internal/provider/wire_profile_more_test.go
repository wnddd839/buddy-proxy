package provider

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

var hex32Lower = regexp.MustCompile("^[0-9a-f]{32}$")

func TestWorkBuddyCLIIDsDeterministicAndShape(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	client.wire.startedMs = fixtureNowMs
	opts := ChatOptions{
		Model:   "m",
		Product: "workbuddy",
		Site:    "domestic",
		UserID:  "00000000-0000-4000-8000-000000000001",
		Messages: []map[string]any{
			{"role": "user", "content": "hello"},
		},
		ConversationID: "019a0c2c-7d38-7a10-8f2a-000000000001",
	}
	ids := client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs))
	if ids.ConversationID != "019a0c2c-7d38-7a10-8f2a-000000000001" {
		t.Fatalf("ConversationID=%s", ids.ConversationID)
	}
	if ids.ContextWindowID != "019a0c2c-7d38-709f-8808-f68b5f38f7c0" {
		t.Fatalf("ContextWindowID=%s", ids.ContextWindowID)
	}
	if ids.TraceID != "de350a733128540ea05ce6c2c4a9b0ee" {
		t.Fatalf("TraceID=%s", ids.TraceID)
	}
	if ids.ParentSpanID != "7c1ba40eaf6141c2" {
		t.Fatalf("ParentSpanID=%s", ids.ParentSpanID)
	}
	if !hex32Lower.MatchString(ids.ConversationRequestID) || !hex32Lower.MatchString(ids.MessageID) {
		t.Fatalf("ids not 32 lowercase hex: %+v", ids)
	}
	if ids.ConversationRequestID[12] != '7' || ids.MessageID[12] != '7' {
		t.Fatalf("ids not UUIDv7 shape: req=%s msg=%s", ids.ConversationRequestID, ids.MessageID)
	}
	if ids.RootRequestID != ids.ConversationRequestID {
		t.Fatalf("RootRequestID=%s want %s", ids.RootRequestID, ids.ConversationRequestID)
	}
	if !regexp.MustCompile("^[0-9a-f]{16}$").MatchString(ids.ParentSpanID) || !regexp.MustCompile("^[0-9a-f]{16}$").MatchString(ids.SpanID) {
		t.Fatalf("span ids malformed: %+v", ids)
	}
	if len(ids.SpanID) != 16 {
		t.Fatalf("span length=%d", len(ids.SpanID))
	}
}

func TestWorkBuddyCLIStabilityRetryAndToolStep(t *testing.T) {
	cap := &wireCapture{}
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
	opts := ChatOptions{
		Model:       "m",
		Product:     "workbuddy",
		Site:        "domestic",
		UserID:      "00000000-0000-4000-8000-000000000001",
		BearerToken: "tok",
		KeepSystem:  true,
		Messages: []map[string]any{
			{"role": "system", "content": "sys"},
			{"role": "user", "content": "hello"},
		},
	}
	run := func(o ChatOptions) (capturedRequest, map[string]any) {
		t.Helper()
		if _, err := client.Complete(context.Background(), o); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		req := cap.snapshot()[len(cap.snapshot())-1]
		body, _ := decodeRequestPayload(t, req)
		return req, body
	}
	hval := func(h http.Header, k string) string {
		if v, ok := h[k]; ok && len(v) > 0 {
			return v[0]
		}
		return ""
	}
	metaOf := func(body map[string]any) string {
		return body["extra_vars"].(map[string]any)["harnessMetadata"].(string)
	}

	req1, body1 := run(opts)
	reqRetry, bodyRetry := run(opts)
	for _, k := range []string{"X-Conversation-ID", "X-Conversation-Request-ID", "X-Conversation-Message-ID", "X-Request-ID", "X-Root-Request-ID", "X-Trace-ID", "traceparent", "b3", "baggage"} {
		if hval(req1.header, k) != hval(reqRetry.header, k) || hval(req1.header, k) == "" {
			t.Fatalf("retry changed %s: %q vs %q", k, hval(req1.header, k), hval(reqRetry.header, k))
		}
	}
	if metaOf(body1) != metaOf(bodyRetry) {
		t.Fatalf("retry changed harnessMetadata: %s vs %s", metaOf(body1), metaOf(bodyRetry))
	}
	if hval(req1.header, "X-Request-ID") != hval(req1.header, "X-Conversation-Message-ID") {
		t.Fatal("X-Request-ID must equal X-Conversation-Message-ID")
	}
	if hval(req1.header, "X-Root-Request-ID") != hval(req1.header, "X-Conversation-Request-ID") {
		t.Fatal("X-Root-Request-ID must equal X-Conversation-Request-ID")
	}

	// 工具续步：同轮新消息 id、stepIndex+1、previous=上一步 messageId、initiator=agent。
	step2 := opts
	step2.Messages = append(append([]map[string]any{}, opts.Messages...),
		map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "read", "arguments": "{}"}}}},
		map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "ok"},
	)
	req2, body2 := run(step2)
	if hval(req2.header, "X-Conversation-ID") != hval(req1.header, "X-Conversation-ID") {
		t.Fatal("tool step changed conversation id")
	}
	if hval(req2.header, "X-Conversation-Request-ID") != hval(req1.header, "X-Conversation-Request-ID") {
		t.Fatal("tool step changed turn/request id")
	}
	if hval(req2.header, "X-Conversation-Message-ID") == hval(req1.header, "X-Conversation-Message-ID") {
		t.Fatal("tool step must allocate a new message id")
	}
	if hval(req2.header, "X-Trace-ID") != hval(req1.header, "X-Trace-ID") || hval(req2.header, "X-B3-ParentSpanId") != hval(req1.header, "X-B3-ParentSpanId") {
		t.Fatal("tool step changed session trace/parent span")
	}
	if hval(req2.header, "X-B3-SpanId") == hval(req1.header, "X-B3-SpanId") {
		t.Fatal("tool step must use a new span id")
	}
	var meta2 struct {
		StepIndex int `json:"stepIndex"`
		Previous  *struct {
			ConversationMessageID string `json:"conversationMessageId"`
		} `json:"previous"`
		ContextWindowID string `json:"contextWindowId"`
	}
	var meta1 struct {
		ContextWindowID string `json:"contextWindowId"`
	}
	_ = json.Unmarshal([]byte(metaOf(body1)), &meta1)
	if err := json.Unmarshal([]byte(metaOf(body2)), &meta2); err != nil {
		t.Fatalf("parse harnessMetadata: %v", err)
	}
	if meta2.StepIndex != 1 {
		t.Fatalf("stepIndex=%d want 1", meta2.StepIndex)
	}
	if meta2.Previous == nil || meta2.Previous.ConversationMessageID != hval(req1.header, "X-Conversation-Message-ID") {
		t.Fatalf("previous=%+v want %s", meta2.Previous, hval(req1.header, "X-Conversation-Message-ID"))
	}
	if meta2.ContextWindowID != meta1.ContextWindowID {
		t.Fatal("contextWindowId must stay stable across tool steps")
	}
	extra2 := body2["extra_vars"].(map[string]any)
	if extra2["initiator"] != "agent" {
		t.Fatalf("tool step initiator=%v", extra2["initiator"])
	}

	// 新用户轮：新 turn/request/message、stepIndex=0、无 previous、会话/链路保持。
	step3 := step2
	step3.Messages = append(append([]map[string]any{}, step2.Messages...),
		map[string]any{"role": "assistant", "content": "done"},
		map[string]any{"role": "user", "content": "next question"},
	)
	req3, body3 := run(step3)
	if hval(req3.header, "X-Conversation-ID") != hval(req1.header, "X-Conversation-ID") {
		t.Fatal("new user turn must keep conversation id")
	}
	if hval(req3.header, "X-Conversation-Request-ID") == hval(req1.header, "X-Conversation-Request-ID") {
		t.Fatal("new user turn must allocate a new request/turn id")
	}
	if hval(req3.header, "X-Trace-ID") != hval(req1.header, "X-Trace-ID") || hval(req3.header, "X-B3-ParentSpanId") != hval(req1.header, "X-B3-ParentSpanId") {
		t.Fatal("new turn must keep session trace/parent")
	}
	if strings.Contains(metaOf(body3), "\"previous\"") || strings.Contains(metaOf(body3), "\"stepIndex\":0") == false {
		t.Fatalf("new turn harnessMetadata unexpected: %s", metaOf(body3))
	}
}

func TestWorkBuddyCLIAccountIsolation(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	conv := "019a0c2c-7d38-7a10-8f2a-0000000000aa"
	optsA := ChatOptions{
		Model:          "m",
		Product:        "workbuddy",
		Site:           "domestic",
		UserID:         "00000000-0000-4000-8000-000000000001",
		ConversationID: conv,
		Messages:       []map[string]any{{"role": "user", "content": "hello"}},
	}
	optsB := optsA
	optsB.UserID = "00000000-0000-4000-8000-000000000002"
	idsA := client.resolveWireIDs(optsA, time.UnixMilli(fixtureNowMs))
	idsB := client.resolveWireIDs(optsB, time.UnixMilli(fixtureNowMs))
	if idsA.ConversationID != conv {
		t.Fatalf("first owner must keep conversation id: %s", idsA.ConversationID)
	}
	for label, pair := range map[string][2]string{
		"conversation": {idsA.ConversationID, idsB.ConversationID},
		"request":      {idsA.ConversationRequestID, idsB.ConversationRequestID},
		"message":      {idsA.MessageID, idsB.MessageID},
		"root":         {idsA.RootRequestID, idsB.RootRequestID},
		"trace":        {idsA.TraceID, idsB.TraceID},
		"parent":       {idsA.ParentSpanID, idsB.ParentSpanID},
		"span":         {idsA.SpanID, idsB.SpanID},
		"context":      {idsA.ContextWindowID, idsB.ContextWindowID},
	} {
		if pair[0] == pair[1] || pair[1] == "" {
			t.Fatalf("account isolation failed for %s: A=%q B=%q", label, pair[0], pair[1])
		}
	}
	// 同账号回查保持稳定（B 的派生值不因重复调用变化）。
	idsB2 := client.resolveWireIDs(optsB, time.UnixMilli(fixtureNowMs))
	if idsB2 != idsB {
		t.Fatalf("second account not stable:\n%+v\n%+v", idsB, idsB2)
	}

	// 无显式会话 ID 时按 (uid, 会话指纹) 派生，换号也必须不同。
	noConv := optsA
	noConv.ConversationID = ""
	noConvB := optsB
	noConvB.ConversationID = ""
	if a, b := client.resolveWireIDs(noConv, time.UnixMilli(fixtureNowMs)), client.resolveWireIDs(noConvB, time.UnixMilli(fixtureNowMs)); a.ConversationID == b.ConversationID {
		t.Fatal("derived conversation id must differ across accounts")
	}
}

func TestWorkBuddyCLIBodyDecoratorEdges(t *testing.T) {
	ids := *wireIDsForA()
	region := "domestic"
	decorate := func(body map[string]any, opts ChatOptions, reg string, growth bool) map[string]any {
		decorateWorkBuddyCLIBody(body, opts, ids, reg, growth)
		return body
	}

	t.Run("max_completion_tokens translation", func(t *testing.T) {
		b := decorate(map[string]any{"max_tokens": 4096, "max_completion_tokens": 100, "messages": []any{}}, ChatOptions{}, region, false)
		if b["max_tokens"] != 4096 {
			t.Fatalf("explicit max_tokens must win: %v", b["max_tokens"])
		}
		if _, ok := b["max_completion_tokens"]; ok {
			t.Fatal("max_completion_tokens alias must be removed")
		}
		b2 := decorate(map[string]any{"max_completion_tokens": 100, "messages": []any{}}, ChatOptions{}, region, false)
		if b2["max_tokens"] != 100 {
			t.Fatalf("alias not translated: %v", b2["max_tokens"])
		}
		if _, ok := b2["max_completion_tokens"]; ok {
			t.Fatal("alias must be removed")
		}
	})

	t.Run("cache_retention", func(t *testing.T) {
		b := decorate(map[string]any{"messages": []any{}}, ChatOptions{}, region, false)
		if b["cache_retention"] != "long" {
			t.Fatalf("cache_retention=%v", b["cache_retention"])
		}
		b2 := decorate(map[string]any{"cache_retention": "short", "messages": []any{}}, ChatOptions{}, region, false)
		if b2["cache_retention"] != "short" {
			t.Fatalf("explicit cache_retention overwritten: %v", b2["cache_retention"])
		}
	})

	t.Run("reasoning_summary matrix", func(t *testing.T) {
		cases := []struct {
			name string
			body map[string]any
			want bool
		}{
			{"effort high", map[string]any{"reasoning_effort": "high"}, true},
			{"effort none", map[string]any{"reasoning_effort": "none"}, true},
			{"effort alt", map[string]any{"reasoningEffort": "low"}, true},
			{"reasoning effort", map[string]any{"reasoning": map[string]any{"effort": "max"}}, true},
			{"thinking enabled", map[string]any{"thinking": map[string]any{"type": "enabled"}}, true},
			{"thinking disabled", map[string]any{"thinking": map[string]any{"type": "disabled"}}, false},
			{"none", map[string]any{}, false},
		}
		for _, tc := range cases {
			tc.body["messages"] = []any{}
			decorate(tc.body, ChatOptions{}, region, false)
			_, ok := tc.body["reasoning_summary"]
			if ok != tc.want {
				t.Fatalf("%s: has reasoning_summary=%v want %v", tc.name, ok, tc.want)
			}
		}
		b := decorate(map[string]any{"reasoning_effort": "high", "reasoning_summary": "concise", "messages": []any{}}, ChatOptions{}, region, false)
		if b["reasoning_summary"] != "concise" {
			t.Fatalf("explicit reasoning_summary overwritten: %v", b["reasoning_summary"])
		}
	})

	t.Run("existing extra_vars preserved", func(t *testing.T) {
		b := map[string]any{
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
			"extra_vars": map[string]any{
				"harnessMetadata": "custom",
				"initiator":       "custom",
				"interactionType": "custom",
				"caller":          "v",
			},
		}
		decorate(b, ChatOptions{}, region, false)
		extra := b["extra_vars"].(map[string]any)
		if extra["harnessMetadata"] != "custom" || extra["initiator"] != "custom" || extra["interactionType"] != "custom" || extra["caller"] != "v" {
			t.Fatalf("existing extra_vars overwritten: %v", extra)
		}
	})

	t.Run("initiator and interactionType", func(t *testing.T) {
		cases := []struct {
			name     string
			messages any
			init     string
			hasInit  bool
			hasInter bool
		}{
			{"user", []map[string]any{{"role": "user", "content": "hi"}}, "user", true, true},
			{"assistant", []map[string]any{{"role": "assistant", "content": "hi"}}, "agent", true, true},
			{"tool", []map[string]any{{"role": "tool", "content": "ok"}}, "agent", true, true},
			{"system", []map[string]any{{"role": "system", "content": "s"}}, "agent", true, true},
			{"empty", []map[string]any{}, "", false, false},
		}
		for _, tc := range cases {
			b := map[string]any{"messages": tc.messages}
			decorate(b, ChatOptions{}, region, false)
			extra := b["extra_vars"].(map[string]any)
			v, ok := extra["initiator"]
			if ok != tc.hasInit || (ok && v != tc.init) {
				t.Fatalf("%s initiator=%v ok=%v", tc.name, v, ok)
			}
			_, ok = extra["interactionType"]
			if ok != tc.hasInter {
				t.Fatalf("%s interactionType ok=%v want %v", tc.name, ok, tc.hasInter)
			}
		}
	})

	t.Run("growthEvent merge rules", func(t *testing.T) {
		opts := ChatOptions{Model: "gpt-5.5", ModelDisplayName: "GPT-5.5"}
		msgs := []map[string]any{{"role": "user", "content": "hi"}}
		// 旧 code 事件被替换，其他事件保留。
		b := map[string]any{
			"messages": msgs,
			"extra_vars": map[string]any{
				"growthEvent": "[{\"eventCode\":\"other\",\"id\":\"x\"},{\"eventCode\":\"chat_request_send\",\"id\":\"old-conv\"}]",
			},
		}
		decorate(b, opts, "global", true)
		raw := b["extra_vars"].(map[string]any)["growthEvent"].(string)
		var events []map[string]any
		if err := json.Unmarshal([]byte(raw), &events); err != nil {
			t.Fatalf("growthEvent json: %v", err)
		}
		if len(events) != 2 || events[0]["eventCode"] != "other" || events[1]["eventCode"] != "chat_request_send" || events[1]["id"] != ids.ConversationID {
			t.Fatalf("growthEvent merge=%v", events)
		}
		// 相同 id 不重复追加。
		b2 := map[string]any{
			"messages": msgs,
			"extra_vars": map[string]any{
				"growthEvent": "[{\"eventCode\":\"chat_request_send\",\"id\":\"" + ids.ConversationID + "\"}]",
			},
		}
		decorate(b2, opts, "global", true)
		raw2 := b2["extra_vars"].(map[string]any)["growthEvent"].(string)
		if strings.Count(raw2, "chat_request_send") != 1 {
			t.Fatalf("duplicate growthEvent appended: %s", raw2)
		}
		// flag 关闭、末尾非 user、CN 都不写。
		for name, setup := range map[string]func() (map[string]any, string, bool){
			"flag off": func() (map[string]any, string, bool) { return map[string]any{"messages": msgs}, "global", false },
			"tool tail": func() (map[string]any, string, bool) {
				return map[string]any{"messages": []map[string]any{{"role": "tool", "content": "ok"}}}, "global", true
			},
			"cn": func() (map[string]any, string, bool) { return map[string]any{"messages": msgs}, "domestic", true },
		} {
			body, reg, grow := setup()
			decorate(body, opts, reg, grow)
			if _, ok := body["extra_vars"].(map[string]any)["growthEvent"]; ok {
				t.Fatalf("%s must not add growthEvent", name)
			}
		}
	})

	t.Run("input length UTF-16", func(t *testing.T) {
		if got := utf16Length("😀"); got != 2 {
			t.Fatalf("emoji utf16 len=%d", got)
		}
		if got := userInputLength("跑一下测试"); got != 5 {
			t.Fatalf("cn len=%d", got)
		}
		arr := []any{
			map[string]any{"type": "text", "text": "a😀"},
			map[string]any{"type": "image"},
			map[string]any{"text": "中"},
		}
		if got := userInputLength(arr); got != 4 {
			t.Fatalf("array len=%d", got)
		}
	})
}

func TestWorkBuddyCLINoHTMLEscape(t *testing.T) {
	run := func(cfg config.Config) []byte {
		cap := &wireCapture{}
		client := newWireTestClient(cfg, cap)
		opts := ChatOptions{
			Model:      "m",
			Product:    "workbuddy",
			Site:       "domestic",
			UserID:     "u1",
			KeepSystem: true,
			Messages: []map[string]any{
				{"role": "system", "content": "sys"},
				{"role": "user", "content": "<a>&b"},
			},
		}
		if _, err := client.Complete(context.Background(), opts); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		req := cap.snapshot()[0]
		raw := req.body
		if v, ok := req.header["Content-Encoding"]; ok && len(v) == 1 && v[0] == "gzip" {
			zr, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			raw, _ = io.ReadAll(zr)
			_ = zr.Close()
		}
		return raw
	}
	wbRaw := run(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WireGzipDisabled: true})
	if !strings.Contains(string(wbRaw), "<a>&b") {
		t.Fatalf("workbuddy-cli must not HTML-escape: %s", wbRaw)
	}
	if strings.Contains(string(wbRaw), "\\u003c") || strings.Contains(string(wbRaw), "\\u0026") {
		t.Fatalf("workbuddy-cli escaped HTML: %s", wbRaw)
	}
	legacyRaw := run(config.Config{})
	if !strings.Contains(string(legacyRaw), "\\u003c") {
		t.Fatalf("legacy output must stay byte-identical (json.Marshal escaping): %s", legacyRaw)
	}
}

func TestWorkBuddyCLIGzipFallbackAndDisable(t *testing.T) {
	if !isGzipParseFailure(415, nil) {
		t.Fatal("415 must trigger fallback")
	}
	if !isGzipParseFailure(400, []byte("{\"code\":11101,\"message\":\"gzip parse failed\"}")) {
		t.Fatal("400+11101+gzip must trigger fallback")
	}
	if isGzipParseFailure(400, []byte("{\"code\":11101,\"message\":\"bad model\"}")) {
		t.Fatal("unrelated 400 must not trigger gzip fallback")
	}
	if isGzipParseFailure(400, []byte("{\"code\":11102,\"message\":\"gzip\"}")) {
		t.Fatal("400 without 11101 must not trigger gzip fallback")
	}
	if isGzipParseFailure(500, []byte("gzip")) {
		t.Fatal("500 must not trigger gzip fallback")
	}

	cap := &wireCapture{}
	calls := 0
	cap.respond = func(req *http.Request, body []byte) (*http.Response, error) {
		calls++
		if req.Header.Get("Content-Encoding") == "gzip" {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Status:     "400 Bad Request",
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader("{\"code\":11101,\"message\":\"gzip parse failed\"}")),
				Request:    req,
			}, nil
		}
		return sseOK(req), nil
	}
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
	opts := ChatOptions{
		Model:      "m",
		Product:    "workbuddy",
		Site:       "domestic",
		UserID:     "u1",
		KeepSystem: true,
		Messages:   []map[string]any{{"role": "user", "content": "hi"}},
	}
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("first Complete should fallback to plaintext: %v", err)
	}
	reqs := cap.snapshot()
	if len(reqs) != 2 || calls != 2 {
		t.Fatalf("expected gzip attempt + plaintext retry, got requests=%d calls=%d", len(reqs), calls)
	}
	if reqs[0].header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("first attempt should be gzip: %v", reqs[0].header)
	}
	if _, ok := reqs[1].header["Content-Encoding"]; ok {
		t.Fatal("fallback retry must be plaintext")
	}
	if !client.gzipDisabled.Load() {
		t.Fatal("gzip fallback should be remembered")
	}
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("second Complete: %v", err)
	}
	reqs = cap.snapshot()
	if len(reqs) != 3 {
		t.Fatalf("second request should not retry; requests=%d", len(reqs))
	}
	if _, ok := reqs[2].header["Content-Encoding"]; ok {
		t.Fatal("subsequent requests must skip gzip after fallback")
	}

	// 配置显式关闭 gzip。
	ccap := &wireCapture{}
	cclient := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WireGzipDisabled: true}, ccap)
	if _, err := cclient.Complete(context.Background(), opts); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	creq := ccap.snapshot()[0]
	if _, ok := creq.header["Content-Encoding"]; ok {
		t.Fatal("WireGzipDisabled must send plaintext without Content-Encoding")
	}
	body, _ := decodeRequestPayload(t, creq)
	if body["cache_retention"] != "long" {
		t.Fatalf("decorator not applied: %v", body)
	}
}

func TestWorkBuddyCLIHTTP2Switch(t *testing.T) {
	def := NewClient(config.Config{})
	if def.base == nil || !def.base.ForceAttemptHTTP2 {
		t.Fatal("default transport must keep ForceAttemptHTTP2=true")
	}
	off := NewClient(config.Config{WireHTTP2Disabled: true})
	if off.base.ForceAttemptHTTP2 {
		t.Fatal("WireHTTP2Disabled must disable ForceAttemptHTTP2")
	}
	if off.base.TLSNextProto == nil || len(off.base.TLSNextProto) != 0 {
		t.Fatal("WireHTTP2Disabled must set empty non-nil TLSNextProto")
	}
	if off.base.TLSClientConfig == nil || len(off.base.TLSClientConfig.NextProtos) != 1 || off.base.TLSClientConfig.NextProtos[0] != "http/1.1" {
		t.Fatalf("ALPN must be http/1.1: %+v", off.base.TLSClientConfig)
	}
}

func TestWireHeaderNamesDiagnosticsDoNotLeakValues(t *testing.T) {
	wb := WorkBuddyCLIHeaderNames()
	need := []string{"x-stainless-arch", "X-Request-ID", "X-Agent-Core", "X-Userinfo", "baggage", "traceparent", "b3", "X-Private-Data"}
	for _, name := range need {
		found := false
		for _, got := range wb {
			if got == name {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("diagnostic header list missing %q", name)
		}
	}
	for _, name := range wb {
		if wireNoSendHeaders[strings.ToLower(name)] || strings.HasPrefix(strings.ToLower(name), "x-wb-") || strings.HasPrefix(strings.ToLower(name), "x-expert-") {
			t.Fatalf("diagnostic list includes forbidden header %q", name)
		}
		if strings.Contains(name, " ") || strings.Contains(name, "Bearer") || strings.Contains(name, "eyJ") || strings.Contains(name, "REDACTED") {
			t.Fatalf("diagnostic header list leaked a value: %q", name)
		}
	}
	if got := WireHeaderNames("bogus"); !reflect.DeepEqual(got, LegacyHeaderNames()) {
		t.Fatal("unknown profile must return legacy header names")
	}
	if got := WireHeaderNames("workbuddy-cli"); !reflect.DeepEqual(got, WorkBuddyCLIHeaderNames()) {
		t.Fatal("workbuddy-cli must return wire header names")
	}
}

func BenchmarkDecorateWorkBuddyCLIBody(b *testing.B) {
	ids := *wireIDsForA()
	opts := optionsA()
	base := map[string]any{
		"model":          "deepseek-v4.1-flash",
		"messages":       opts.Messages,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		body := make(map[string]any, len(base))
		for k, v := range base {
			body[k] = v
		}
		decorateWorkBuddyCLIBody(body, opts, ids, "domestic", false)
	}
}
