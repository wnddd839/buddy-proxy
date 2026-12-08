package server

import (
	"encoding/json"
	"net/http"
	"testing"
)

type contextCalibrationState struct {
	OK                       bool   `json:"ok"`
	Mode                     string `json:"mode"`
	Strip                    *bool  `json:"strip"`
	StripAssistant           *bool  `json:"stripAssistant"`
	EchoUser                 *bool  `json:"echoUser"`
	ContextCalibration       *bool  `json:"contextCalibration"`
	ContextCalibrationEffort string `json:"contextCalibrationEffort"`
	DeepSeekOfficialStrict   *bool  `json:"deepSeekOfficialStrict"`
}

func readContextCalibrationState(t *testing.T, srv *Server) contextCalibrationState {
	t.Helper()
	rec := doAdminRequest(t, srv, http.MethodGet, "/direct-admin/api/system-prompt", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET 状态码 %d: %s", rec.Code, rec.Body.String())
	}
	var got contextCalibrationState
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSystemPromptDeepSeekOfficialStrictAPIRoundTrip(t *testing.T) {
	srv := systemPromptTestServer(t)
	got := readContextCalibrationState(t, srv)
	if got.DeepSeekOfficialStrict == nil {
		t.Fatal("缺少 deepSeekOfficialStrict 字段")
	}
	rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/system-prompt",
		`{"deepSeekOfficialStrict":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("开启失败 %d: %s", rec.Code, rec.Body.String())
	}
	got = readContextCalibrationState(t, srv)
	if got.DeepSeekOfficialStrict == nil || !*got.DeepSeekOfficialStrict {
		t.Fatalf("开启后应为 true，实际 %v", got.DeepSeekOfficialStrict)
	}
	if rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/system-prompt",
		`{"deepSeekOfficialStrict":false}`); rec.Code != http.StatusOK {
		t.Fatalf("关闭失败 %d", rec.Code)
	}
	got = readContextCalibrationState(t, srv)
	if got.DeepSeekOfficialStrict == nil || *got.DeepSeekOfficialStrict {
		t.Fatalf("关闭后应为 false，实际 %v", got.DeepSeekOfficialStrict)
	}
}

func TestSystemPromptContextCalibrationAPIRoundTrip(t *testing.T) {
	srv := systemPromptTestServer(t)

	got := readContextCalibrationState(t, srv)
	if got.ContextCalibration == nil || *got.ContextCalibration {
		t.Fatalf("默认应关闭，实际 %v", got.ContextCalibration)
	}
	if got.ContextCalibrationEffort != "low" {
		t.Fatalf("默认 effort 应为 low，实际 %q", got.ContextCalibrationEffort)
	}

	rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/system-prompt",
		`{"contextCalibration":true,"contextCalibrationEffort":"high"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("开启失败 %d: %s", rec.Code, rec.Body.String())
	}
	got = readContextCalibrationState(t, srv)
	if got.ContextCalibration == nil || !*got.ContextCalibration {
		t.Fatalf("开启后 GET 应读到 true，实际 %v", got.ContextCalibration)
	}
	if got.ContextCalibrationEffort != "high" {
		t.Fatalf("effort 应为 high，实际 %q", got.ContextCalibrationEffort)
	}

	if rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/system-prompt",
		`{"contextCalibration":false}`); rec.Code != http.StatusOK {
		t.Fatalf("关闭失败 %d", rec.Code)
	}
	got = readContextCalibrationState(t, srv)
	if got.ContextCalibration == nil || *got.ContextCalibration {
		t.Fatalf("关闭后应为 false，实际 %v", got.ContextCalibration)
	}
}

// 旧面板字段 planFirst 仍应能开关新的 contextCalibration。
func TestSystemPromptContextCalibrationLegacyAlias(t *testing.T) {
	srv := systemPromptTestServer(t)
	if rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/system-prompt",
		`{"planFirst":true,"planFirstEffort":"max"}`); rec.Code != http.StatusOK {
		t.Fatalf("旧字段 POST 失败 %d: %s", rec.Code, rec.Body.String())
	}
	got := readContextCalibrationState(t, srv)
	if got.ContextCalibration == nil || !*got.ContextCalibration {
		t.Fatalf("旧字段应映射到 contextCalibration，实际 %v", got.ContextCalibration)
	}
	if got.ContextCalibrationEffort != "max" {
		t.Fatalf("旧字段 effort 应映射，实际 %q", got.ContextCalibrationEffort)
	}
}

// 只改上下文校准不能影响 mode / strip / stripAssistant / echoUser。
func TestSystemPromptContextCalibrationKeepsOtherSwitches(t *testing.T) {
	srv := systemPromptTestServer(t)

	if rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/system-prompt",
		`{"mode":"keep","strip":true,"stripAssistant":false,"echoUser":true}`); rec.Code != http.StatusOK {
		t.Fatalf("预设失败 %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/system-prompt",
		`{"contextCalibration":true}`); rec.Code != http.StatusOK {
		t.Fatalf("改上下文校准失败 %d", rec.Code)
	}

	got := readContextCalibrationState(t, srv)
	if got.Mode != "keep" {
		t.Errorf("mode 被覆写成 %q", got.Mode)
	}
	if got.Strip == nil || !*got.Strip {
		t.Errorf("strip 被覆写成 %v", got.Strip)
	}
	if got.StripAssistant == nil || *got.StripAssistant {
		t.Errorf("stripAssistant 被覆写成 %v", got.StripAssistant)
	}
	if got.EchoUser == nil || !*got.EchoUser {
		t.Errorf("echoUser 被覆写成 %v", got.EchoUser)
	}
}

func TestSystemPromptContextCalibrationRejectsInvalidEffort(t *testing.T) {
	srv := systemPromptTestServer(t)
	for _, body := range []string{
		`{"contextCalibrationEffort":"none"}`,
		`{"contextCalibration":true,"contextCalibrationEffort":"bogus"}`,
	} {
		rec := doAdminRequest(t, srv, http.MethodPost, "/direct-admin/api/system-prompt", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%s 应 400，实际 %d: %s", body, rec.Code, rec.Body.String())
		}
	}
}
