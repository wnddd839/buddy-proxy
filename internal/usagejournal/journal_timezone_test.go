package usagejournal

import (
	"testing"
	"time"
)

// usage 明细/汇总按日分桶与日窗口必须统一为北京时间（UTC+8），
// 与签到保持同一口径，不随进程本地时区（Docker 默认 UTC）漂移。
func TestJournalUsesBeijingTimezoneForDayWindowAndBuckets(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = oldLocal })
	oldNow := journalNow
	// 2025-12-31 16:30 UTC = 2026-01-01 00:30 北京时间。
	fixedNow := time.Date(2025, 12, 31, 16, 30, 0, 0, time.UTC)
	journalNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { journalNow = oldNow })

	j := New(10)
	// 15:30 UTC = 北京 2025-12-31 23:30（前一日）。
	j.Record(Entry{At: time.Date(2025, 12, 31, 15, 30, 0, 0, time.UTC).UnixMilli(), ProxyRequestID: "before-midnight", Model: "hy3", PromptTokens: 10})
	// 16:10 UTC = 北京 2026-01-01 00:10（北京自然日当天）。
	j.Record(Entry{At: time.Date(2025, 12, 31, 16, 10, 0, 0, time.UTC).UnixMilli(), ProxyRequestID: "after-midnight", Model: "hy4", PromptTokens: 20})

	if j.byDay["2026-01-01"].Requests != 1 || j.byDay["2025-12-31"].Requests != 1 {
		t.Fatalf("byDay buckets must use Beijing date, got %+v", j.byDay)
	}
	view := j.Query(Query{Range: "day", Limit: 10})
	if view.RequestsTotal != 1 || len(view.Requests) != 1 || view.Requests[0].ProxyRequestID != "after-midnight" {
		t.Fatalf("day window must start at Beijing midnight, got total=%d rows=%+v", view.RequestsTotal, view.Requests)
	}
	if len(view.Series) == 0 || time.UnixMilli(view.Series[0].At).UTC().Format(time.RFC3339) != "2025-12-31T16:00:00Z" {
		t.Fatalf("day series must anchor at Beijing midnight, got %+v", view.Series)
	}
}
