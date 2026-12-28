package server

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/systemprompt"
)

// The events handler must see events queued asynchronously (flushed before
// cache lookup) and keep serving them on repeated requests.
func TestSystemPromptEventsSeesAsyncFlushedEventsWithCache(t *testing.T) {
	srv := systemPromptTestServer(t)
	date := time.Now().Format("20060102")
	get := func() (int, []systemprompt.Event) {
		rec := doAdminRequest(t, srv, http.MethodGet, "/direct-admin/api/system-prompt/events?date="+date+"&page=1&size=50", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Events []systemprompt.Event `json:"events"`
			Total  int                  `json:"total"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.Total, payload.Events
	}
	if total, _ := get(); total != 0 {
		t.Fatalf("initial total=%d want 0", total)
	}
	now := time.Now().UnixMilli()
	srv.Svc.RecordSystemPromptEvent(systemprompt.Event{At: now, Form: "keep", Status: 200, Model: "m1"})
	srv.Svc.RecordSystemPromptEvent(systemprompt.Event{At: now + 1, Form: "fold", Status: 502, ErrorCode: "11128"})
	if total, events := get(); total != 2 || len(events) != 2 || events[0].Status != 502 {
		t.Fatalf("after append total=%d events=%+v", total, events)
	}
	if total, _ := get(); total != 2 {
		t.Fatalf("repeated read total=%d want 2", total)
	}
}
