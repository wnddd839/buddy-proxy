package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestWriteChatErrorMapsToolChoiceConflictTo400(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Server{}).writeChatError(rec, http.StatusBadGateway, provider.ErrToolChoiceConflictsWithThinking)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("应返回 400，实际 %d", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "tool_choice_conflicts_with_thinking") {
		t.Fatalf("缺少错误码: %s", body)
	}
}
