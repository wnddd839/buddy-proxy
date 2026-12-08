package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type planFirstTransport struct {
	mu        sync.Mutex
	responses []string
	bodies    []string
	calls     int
}

func (t *planFirstTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.Contains(req.URL.Path, "chat/completions") {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{}}`)),
			Request:    req,
		}, nil
	}
	t.mu.Lock()
	idx := t.calls
	t.calls++
	raw := ""
	if idx < len(t.responses) {
		raw = t.responses[idx]
	}
	if req.Body != nil {
		if b, err := io.ReadAll(req.Body); err == nil {
			t.bodies = append(t.bodies, string(b))
		}
	}
	t.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(raw)),
		Request:    req,
	}, nil
}

// 端到端：带工具请求开启 Plan-First 后必须打两次上游，第二段消息里带计划。
func TestPlanFirstRunsTwoStageRequest(t *testing.T) {
	const planSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"goal\\\":\\\"改 README\\\",\\\"allowed_files\\\":[\\\"README.md\\\"],\\\"steps\\\":[\\\"读\\\"],\\\"done_when\\\":\\\"ok\\\"}\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	const finalSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"

	srv := systemPromptTestServer(t)
	srv.Svc.SetPlanFirst(true)
	tr := &planFirstTransport{responses: []string{planSSE, finalSSE}}
	srv.Svc.Provider.HTTP = &http.Client{Transport: tr}

	opts := planTestOpts()
	opts.Site = "domestic"
	opts.SessionKey = "plan-first-e2e"
	opts.RequestID = "req-plan"

	res, err := srv.completeWithRequestedSearch(context.Background(), opts, false)
	if err != nil {
		t.Fatalf("两段式请求失败: %v", err)
	}
	if res.Turn.Text != "done" {
		t.Fatalf("最终回答=%q", res.Turn.Text)
	}
	tr.mu.Lock()
	calls := tr.calls
	bodies := append([]string{}, tr.bodies...)
	tr.mu.Unlock()
	if calls != 2 {
		t.Fatalf("应两次上游调用，实际 %d", calls)
	}
	if !strings.Contains(bodies[0], `"tool_choice":"none"`) {
		t.Fatalf("计划段必须关闭工具调用: %s", bodies[0])
	}
	if !strings.Contains(bodies[1], "allowed_files") {
		t.Fatalf("执行段缺少计划消息: %s", bodies[1])
	}
}

// 计划段返回非法 JSON 时必须 fail-open：只打一次上游，原消息不变。
func TestPlanFirstFailsOpenOnInvalidPlan(t *testing.T) {
	const badSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"not a plan\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	const finalSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"

	srv := systemPromptTestServer(t)
	srv.Svc.SetPlanFirst(true)
	tr := &planFirstTransport{responses: []string{badSSE, finalSSE}}
	srv.Svc.Provider.HTTP = &http.Client{Transport: tr}

	opts := planTestOpts()
	opts.Site = "domestic"
	opts.SessionKey = "plan-first-fallback"
	opts.RequestID = "req-fallback"

	res, err := srv.completeWithRequestedSearch(context.Background(), opts, false)
	if err != nil {
		t.Fatalf("fail-open 请求失败: %v", err)
	}
	if res.Turn.Text != "done" {
		t.Fatalf("最终回答=%q", res.Turn.Text)
	}
	tr.mu.Lock()
	calls := tr.calls
	bodies := append([]string{}, tr.bodies...)
	tr.mu.Unlock()
	if calls != 2 {
		t.Fatalf("计划失败后应只再打一次执行段，实际 %d 次", calls)
	}
	if len(bodies) < 2 || strings.Contains(bodies[1], "allowed_files") {
		t.Fatalf("fail-open 执行段不应带计划消息: %v", bodies)
	}
}

func TestPlanFirstRejectsTruncatedPlan(t *testing.T) {
	const truncatedSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"goal\\\":\\\"改 README\\\",\\\"allowed_files\\\":[\\\"README.md\\\"],\\\"steps\\\":[\\\"读\\\"],\\\"done_when\\\":\\\"ok\\\"}\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"length\"}]}\n\n" +
		"data: [DONE]\n\n"
	const finalSSE2 = "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"

	srv := systemPromptTestServer(t)
	srv.Svc.SetContextCalibration(true)
	tr := &planFirstTransport{responses: []string{truncatedSSE, finalSSE2}}
	srv.Svc.Provider.HTTP = &http.Client{Transport: tr}

	opts := planTestOpts()
	opts.Site = "domestic"
	opts.SessionKey = "plan-first-truncated"
	opts.RequestID = "req-truncated"
	res, err := srv.completeWithRequestedSearch(context.Background(), opts, false)
	if err != nil || res.Turn.Text != "done" {
		t.Fatalf("err=%v text=%q", err, res.Turn.Text)
	}
	tr.mu.Lock()
	calls := tr.calls
	bodies := append([]string{}, tr.bodies...)
	tr.mu.Unlock()
	if calls != 2 {
		t.Fatalf("截断计划应 fail-open 只打执行段，实际 %d 次", calls)
	}
	if len(bodies) < 2 || strings.Contains(bodies[1], "allowed_files") {
		t.Fatalf("截断计划不应注入执行段: %v", bodies)
	}
}
