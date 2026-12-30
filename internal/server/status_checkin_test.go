package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/checkin"
)

func TestInjectCheckinSummaryMatchesLogSemantics(t *testing.T) {
	srv, logStore, _ := checkinTestServer(t, []accounts.Account{checkinAccount("a1"), checkinAccount("a2")})
	now := time.Now()
	day := now.In(checkinTimezone()).Format("2006-01-02")
	yesterday := now.In(checkinTimezone()).AddDate(0, 0, -1).Format("2006-01-02")
	twoDaysAgo := now.In(checkinTimezone()).AddDate(0, 0, -2).Format("2006-01-02")
	entries := []checkin.Entry{
		{AccountID: "a1", Day: twoDaysAgo, At: now.Add(-50 * time.Hour).UnixMilli(), RanAt: now.Add(-50 * time.Hour).UnixMilli(), OK: true},
		{AccountID: "a1", Day: yesterday, At: now.Add(-23 * time.Hour).UnixMilli(), RanAt: now.Add(-23 * time.Hour).UnixMilli(), OK: true},
		{AccountID: "a1", Day: day, At: now.Add(-2 * time.Hour).UnixMilli(), RanAt: now.Add(-2 * time.Hour).UnixMilli(), OK: true},
		{AccountID: "a1", Day: day, At: now.Add(-1 * time.Hour).UnixMilli(), RanAt: now.Add(-1 * time.Hour).UnixMilli(), OK: true, Already: true},
		{AccountID: "a2", Day: day, At: now.Add(-3 * time.Hour).UnixMilli(), RanAt: now.Add(-3 * time.Hour).UnixMilli(), OK: false, Message: "boom"},
		{AccountID: "a2", Day: day, At: now.Add(-1 * time.Hour).UnixMilli(), RanAt: now.Add(-1 * time.Hour).UnixMilli(), OK: true, Already: true},
		{AccountID: "orphan", Day: day, At: now.UnixMilli(), RanAt: now.UnixMilli(), OK: true},
	}
	for _, entry := range entries {
		if err := logStore.Append(entry); err != nil {
			t.Fatal(err)
		}
	}
	store, err := srv.Svc.Pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	summary := accounts.SummarizeStoreForSite(store, srv.Svc.Pool.Path(), "domestic")
	srv.injectCheckinSummary(&summary)
	got := map[string]struct {
		today string
		count int
	}{}
	for _, item := range summary.Accounts {
		got[item.ID] = struct {
			today string
			count int
		}{item.CheckinToday, item.CheckinCount48h}
	}
	checkNow := time.Now()
	refDay := checkNow.In(checkinTimezone()).Format("2006-01-02")
	for _, id := range []string{"a1", "a2"} {
		wantCount := logStore.Count48h(id, checkNow)
		wantToday := "none"
		if entry, found := logStore.Today(id, refDay); found {
			switch {
			case entry.OK && entry.Already:
				wantToday = "already"
			case entry.OK:
				wantToday = "done"
			default:
				wantToday = "failed"
			}
		}
		if got[id].today != wantToday || got[id].count != wantCount {
			t.Fatalf("account %s got today=%q count=%d, want today=%q count=%d", id, got[id].today, got[id].count, wantToday, wantCount)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/direct-admin/api/status", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status code=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Accounts accounts.StoreSummary `json:"accounts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	for _, item := range payload.Accounts.Accounts {
		if item.ID == "a2" && (item.CheckinToday != "already" || item.CheckinCount48h != 1) {
			t.Fatalf("status payload a2 today=%q count=%d", item.CheckinToday, item.CheckinCount48h)
		}
	}
}
