package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestWriteChatErrorRedactsPIIAndBoundsSize(t *testing.T) {
	s := &Server{}
	rec := httptest.NewRecorder()
	err := &provider.ChatError{
		Status:     http.StatusTooManyRequests,
		RetryAfter: "9",
		Msg:        "CodeBuddy chat completion failed with 429: rate limited for audit.uid@example.invalid phone 13800138000 uin=1234567890123 enterpriseId=ent-secret tenantId=tenant-secret " + strings.Repeat("x", 10000),
	}
	s.writeChatError(rec, http.StatusBadGateway, err)
	if rec.Header().Get("Retry-After") != "9" {
		t.Fatalf("Retry-After=%q", rec.Header().Get("Retry-After"))
	}
	body := rec.Body.String()
	if len(body) > provider.MaxErrorBytes+2048 {
		t.Fatalf("response body too large: %d", len(body))
	}
	for _, bad := range []string{"audit.uid@example.invalid", "13800138000", "1234567890123", "ent-secret", "tenant-secret"} {
		if strings.Contains(body, bad) {
			t.Fatalf("PII leaked in response: %q body=%s", bad, body)
		}
	}
	if !strings.Contains(body, "429") {
		t.Fatalf("status contract lost: %s", body)
	}
}
