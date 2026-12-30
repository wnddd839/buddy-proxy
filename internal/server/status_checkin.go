package server

import (
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/checkin"
)

// checkinLogSummary is a single-read snapshot of the check-in log used to fill
// per-account summary fields. It mirrors checkin.Log.Count48h and Today so the
// /status response semantics stay identical while avoiding 2 file reads per
// account on every poll.
type checkinLogSummary struct {
	today   map[string]checkin.Entry
	count48 map[string]int
}

func buildCheckinLogSummary(entries []checkin.Entry, now time.Time, day string) checkinLogSummary {
	cutoff := now.Add(-checkin.Retention).UnixMilli()
	days := make(map[string]map[string]struct{})
	today := make(map[string]checkin.Entry)
	for _, e := range entries {
		if e.OK && e.ExecutedAt() >= cutoff {
			d := strings.TrimSpace(e.Day)
			if d == "" {
				d = time.UnixMilli(e.ExecutedAt()).In(checkinTimezone()).Format("2006-01-02")
			}
			seen := days[e.AccountID]
			if seen == nil {
				seen = make(map[string]struct{}, 2)
				days[e.AccountID] = seen
			}
			seen[d] = struct{}{}
		}
		if e.Day != day {
			continue
		}
		if best, ok := today[e.AccountID]; !ok || e.ExecutedAt() >= best.ExecutedAt() {
			today[e.AccountID] = e
		}
	}
	counts := make(map[string]int, len(days))
	for accountID, seen := range days {
		n := len(seen)
		if n > 2 {
			n = 2
		}
		counts[accountID] = n
	}
	return checkinLogSummary{today: today, count48: counts}
}
