package gateway

import (
	"errors"
	"net/http"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

// 流级失败发生在上游已回 200 并开始/完成流之后，不是「建连/首内容前断流」，
// 不能压成 Status=0 被面板标成「传输失败」。
func TestSystemPromptErrorStatusStreamFailuresNotTransport(t *testing.T) {
	for _, msg := range []string{
		"CodeBuddy chat completion stream after delivering content: read tcp 127.0.0.1:14080: i/o timeout",
		"CodeBuddy chat completion stream truncated after delivering content: unexpected EOF",
		"CodeBuddy chat completion stream stalled after delivering content: context deadline exceeded",
		"CodeBuddy chat completion stream: SSE line exceeds limit: exceeds 16777216 bytes",
		"CodeBuddy chat completion stream: SSE event data exceeds 67108864 bytes: SSE line exceeds limit",
		"CodeBuddy chat completion upstream aborted with empty completed turn (finish=\"stop\") [region=global site=global]",
		"CodeBuddy upstream truncated tool call arguments",
		"CodeBuddy upstream error",
	} {
		status, code := systemPromptErrorStatus(errors.New(msg))
		if status != http.StatusBadGateway || code != "" {
			t.Fatalf("流级失败应为 (502, \"\")，实际 (%d, %q)：%q", status, code, msg)
		}
	}
}

// 真正没拿到响应（建连失败 / 首内容前断流）仍保持 Status=0。
func TestSystemPromptErrorStatusTransportBeforeContentStillZero(t *testing.T) {
	for _, msg := range []string{
		"CodeBuddy chat completion transport error: dial tcp 127.0.0.1:443: connection refused [region=domestic site=domestic]",
		"CodeBuddy chat completion stream reset before first content: EOF",
		"CodeBuddy chat completion stream stalled before first content: context deadline exceeded",
		"CodeBuddy chat completion stream ended without terminal event before first content: unexpected EOF",
	} {
		status, code := systemPromptErrorStatus(errors.New(msg))
		if status != 0 || code != "" {
			t.Fatalf("传输/首内容前失败应为 (0, \"\")，实际 (%d, %q)：%q", status, code, msg)
		}
	}
}

// ChatError 自带 HTTP 状态时直接采用，不依赖错误文本正则。
func TestSystemPromptErrorStatusUsesChatErrorStatus(t *testing.T) {
	err := &provider.ChatError{Status: http.StatusTooManyRequests, Msg: "rate limited (code 6004)"}
	status, code := systemPromptErrorStatus(err)
	if status != http.StatusTooManyRequests || code != "6004" {
		t.Fatalf("ChatError 状态应透传，实际 (%d, %q)", status, code)
	}
}

// 裸 5 位码边界收紧：端口、URL 路径、key=value、连字符 ID、小数等都不该被当成错误码。
func TestUpstreamErrorCodeTightBoundaries(t *testing.T) {
	for _, msg := range []string{
		"port=14080",
		"path/14080/v2/chat",
		"req-14080",
		"maxTokens=10000",
		"latency 11134.5ms",
		"id=11134-abc",
		"http://127.0.0.1/14080/v2/chat/completions",
		"query?port=18090&timeout=12000",
	} {
		if got := upstreamErrorCode(msg); got != "" {
			t.Fatalf("不应把 %q 里的数字当成错误码，实际提取 %q", msg, got)
		}
		status, code := systemPromptErrorStatus(errors.New(msg))
		if status != 0 || code != "" {
			t.Fatalf("非错误码文本应为 (0, \"\")，实际 (%d, %q)：%q", status, code, msg)
		}
	}
}

// 收紧边界的同时保留真实上游裸码的常见分隔形态。
func TestUpstreamErrorCodeBoundaryKeepsRealCodes(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		code string
	}{
		{"upstream invoke error 11134 [model=auto]", "11134"},
		{"CodeBuddy upstream error (11134)", "11134"},
		{"错误码11134。", "11134"},
		{"upstream invoke error 12345, retry later", "12345"},
	} {
		if got := upstreamErrorCode(tc.msg); got != tc.code {
			t.Fatalf("应提取 %q，实际 %q：%q", tc.code, got, tc.msg)
		}
	}
}
