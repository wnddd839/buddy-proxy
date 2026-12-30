package checkin_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/checkin"
)

func TestLogAppendAndRead(t *testing.T) {
	dir := t.TempDir()
	l := checkin.OpenLog(filepath.Join(dir, "proxy-checkin-log.json"))

	if err := l.Append(checkin.Entry{
		AccountID: "a1", Day: "2026-11-06", At: time.Now().UnixMilli(),
		OK: true, Credits: 100,
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	entries, err := l.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(entries) != 1 || entries[0].AccountID != "a1" || !entries[0].OK {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

func TestLogPrunesOlderThan48h(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy-checkin-log.json")
	l := checkin.OpenLog(path)

	now := time.Now()
	old := now.Add(-49 * time.Hour).UnixMilli()
	keep := now.Add(-47 * time.Hour).UnixMilli()

	if err := l.Append(checkin.Entry{AccountID: "old", At: old, Day: "2026-11-04"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(checkin.Entry{AccountID: "keep", At: keep, Day: "2026-11-05"}); err != nil {
		t.Fatal(err)
	}

	entries, err := l.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].AccountID != "keep" {
		t.Fatalf("expected only 'keep', got %+v", entries)
	}
}

func TestLogKeepsBoundaryAtExactly48h(t *testing.T) {
	dir := t.TempDir()
	l := checkin.OpenLog(filepath.Join(dir, "log.json"))
	// Append recomputes the cutoff from time.Now(); leave a small margin so the
	// exact-boundary case cannot age out between these two clock reads.
	boundary := time.Now().Add(-checkin.Retention + 2*time.Second).UnixMilli()
	if err := l.Append(checkin.Entry{AccountID: "edge", At: boundary}); err != nil {
		t.Fatal(err)
	}
	entries, _ := l.Read()
	if len(entries) != 1 {
		t.Fatalf("boundary entry must be kept, got %d", len(entries))
	}
}

func TestLogCount48h(t *testing.T) {
	dir := t.TempDir()
	l := checkin.OpenLog(filepath.Join(dir, "log.json"))
	now := time.Now()
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-27", At: now.Add(-1 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-26", At: now.Add(-25 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-25", At: now.Add(-40 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-23", At: now.Add(-60 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "y", Day: "2026-12-27", At: now.Add(-1 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-27", At: now.Add(-2 * time.Hour).UnixMilli(), OK: false})

	if got := l.Count48h("x", now); got != 2 {
		t.Fatalf("Count48h: want 2 (48h 内去重自然日且封顶 2), got %d", got)
	}
	if got := l.Count48h("y", now); got != 1 {
		t.Fatalf("Count48h(y): want 1, got %d", got)
	}
	if got := l.Count48h("none", now); got != 0 {
		t.Fatalf("Count48h(none): want 0, got %d", got)
	}
}

// 同一北京时间自然日内的多次成功（包括 Already 重复手动签到）只能算一天；
// N/2 不能因为重复点击或自动+手动叠加而虚高。
func TestLogCount48hDedupesSameDay(t *testing.T) {
	dir := t.TempDir()
	l := checkin.OpenLog(filepath.Join(dir, "log.json"))
	now := time.Now()
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-27", At: now.Add(-1 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-27", At: now.Add(-50 * time.Minute).UnixMilli(), OK: true, Already: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-27", At: now.Add(-40 * time.Minute).UnixMilli(), OK: true, Already: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-26", At: now.Add(-25 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-26", At: now.Add(-24 * time.Hour).UnixMilli(), OK: true})
	if got := l.Count48h("x", now); got != 2 {
		t.Fatalf("Count48h duplicate/Already entries: want 2 distinct days, got %d", got)
	}
}

func TestLogTodayReturnsLastEntry(t *testing.T) {
	dir := t.TempDir()
	l := checkin.OpenLog(filepath.Join(dir, "log.json"))
	now := time.Now()
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-11-06", At: now.Add(-2 * time.Hour).UnixMilli(), OK: false})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-11-06", At: now.Add(-1 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-11-05", At: now.Add(-30 * time.Hour).UnixMilli(), OK: true})

	e, ok := l.Today("x", "2026-11-06")
	if !ok || !e.OK {
		t.Fatalf("Today should return the last entry, got ok=%v entry=%+v", ok, e)
	}
	if _, ok := l.Today("x", "2026-11-07"); ok {
		t.Fatal("Today 对不存在的日期应返回 false")
	}
}

// 48 小时窗口可能横跨三个北京时间自然日；UI 的分母固定是 2（N/2），
// 所以成功自然日数必须封顶为 2，不能出现 3/2。
func TestLogCount48hCapsAtTwoAcrossThreeNaturalDays(t *testing.T) {
	dir := t.TempDir()
	l := checkin.OpenLog(filepath.Join(dir, "log.json"))
	now := time.Now()
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-25", At: now.Add(-40 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-26", At: now.Add(-25 * time.Hour).UnixMilli(), OK: true})
	_ = l.Append(checkin.Entry{AccountID: "x", Day: "2026-12-27", At: now.Add(-1 * time.Hour).UnixMilli(), OK: true})
	if got := l.Count48h("x", now); got != 2 {
		t.Fatalf("Count48h across 3 natural days: want capped 2, got %d", got)
	}
}

// 签到日志不得落盘或返回带 user:pass 的出口凭据；只保留形态/主机信息。
func TestLogRedactsEgressCredentialsOnAppend(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.json")
	l := checkin.OpenLog(path)
	if err := l.Append(checkin.Entry{
		AccountID: "x", Day: "2026-12-27", At: time.Now().UnixMilli(), OK: true,
		Egress: "socks5h://alice:s3cret@1.2.3.4:1080",
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"alice", "s3cret"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("log file leaked credential %q: %s", secret, raw)
		}
	}
	entries, err := l.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	if strings.Contains(entries[0].Egress, "alice") || strings.Contains(entries[0].Egress, "s3cret") {
		t.Fatalf("Read leaked credentials: %q", entries[0].Egress)
	}
	if !strings.Contains(entries[0].Egress, "1.2.3.4:1080") {
		t.Fatalf("redacted egress should retain host: %q", entries[0].Egress)
	}
}

func TestLogRedactsMessagePIIOnAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.json")
	l := checkin.OpenLog(path)
	if err := l.Append(checkin.Entry{
		AccountID: "x", Day: "2026-12-27", At: time.Now().UnixMilli(), OK: false,
		Message: "failed for alice@example.com phone 13800138000",
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"alice@example.com", "13800138000"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("log file leaked PII %q: %s", secret, raw)
		}
	}
	entries, err := l.Read()
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries=%+v err=%v", entries, err)
	}
	for _, secret := range []string{"alice@example.com", "13800138000"} {
		if strings.Contains(entries[0].Message, secret) {
			t.Fatalf("Read leaked PII %q: %q", secret, entries[0].Message)
		}
	}
}

// 历史日志里已经落盘的明文凭据在读取时也不能泄露，并应顺手清洗回磁盘。
func TestLogRedactsHistoricalEgressOnReadAndAppend(t *testing.T) {
	for _, mode := range []string{"read", "append"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "log.json")
			now := time.Now().UnixMilli()
			rawFile := `{"version":1,"entries":[{"accountId":"x","day":"2026-12-27","at":` +
				fmtInt64(now) + `,"ok":true,"egress":"http://olduser:oldpass@10.0.0.1:8080"}]}`
			if err := os.WriteFile(path, []byte(rawFile), 0o600); err != nil {
				t.Fatal(err)
			}
			l := checkin.OpenLog(path)
			var entries []checkin.Entry
			var err error
			if mode == "read" {
				entries, err = l.Read()
			} else {
				if err = l.Append(checkin.Entry{AccountID: "y", Day: "2026-12-27", At: now, OK: true}); err == nil {
					entries, err = l.Read()
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) == 0 {
				t.Fatal("expected entries")
			}
			for _, e := range entries {
				if strings.Contains(e.Egress, "olduser") || strings.Contains(e.Egress, "oldpass") {
					t.Fatalf("historical egress leaked: %q", e.Egress)
				}
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "olduser") || strings.Contains(string(raw), "oldpass") {
				t.Fatalf("historical credentials remained on disk: %s", raw)
			}
		})
	}
}

func fmtInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func TestLogFileMode0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits do not describe Windows ACLs")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "log.json")
	l := checkin.OpenLog(path)
	if err := l.Append(checkin.Entry{AccountID: "x", At: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("want 0600, got %o", perm)
	}
}

func TestLogConcurrentAppendKeepsFileValid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.json")
	l := checkin.OpenLog(path)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_ = l.Append(checkin.Entry{AccountID: "c", At: time.Now().UnixMilli(), OK: true})
		}(i)
	}
	wg.Wait()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("并发写入后文件必须是完整 JSON: %v", err)
	}
	entries, err := l.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 20 {
		t.Fatalf("20 次并发 append 应全部落盘，got %d", len(entries))
	}
}

func TestLogJSONShape(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.json")
	l := checkin.OpenLog(path)
	_ = l.Append(checkin.Entry{
		AccountID: "a1", Day: "2026-11-06", At: 1793952000000,
		OK: true, Already: false, Credits: 100, Message: "", Egress: "socks5h://127.0.0.1:18143", Degraded: false,
	})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if _, ok := doc["version"]; !ok {
		t.Fatal("missing version field")
	}
	if _, ok := doc["entries"]; !ok {
		t.Fatal("missing entries field")
	}
}

func TestLogCapsAt200Entries(t *testing.T) {
	dir := t.TempDir()
	l := checkin.OpenLog(filepath.Join(dir, "log.json"))
	now := time.Now()
	for i := 0; i < 210; i++ {
		if err := l.Append(checkin.Entry{
			AccountID: "cap", At: now.Add(-time.Duration(i) * time.Minute).UnixMilli(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := l.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 200 {
		t.Fatalf("应最多保留 200 条，实际 %d", len(entries))
	}
}

func TestLogReadMissingFile(t *testing.T) {
	l := checkin.OpenLog(filepath.Join(t.TempDir(), "nope.json"))
	entries, err := l.Read()
	if err != nil {
		t.Fatalf("文件不存在应返回空切片与 nil，got err=%v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("want empty, got %+v", entries)
	}
	if got := l.Count48h("x", time.Now()); got != 0 {
		t.Fatalf("want 0, got %d", got)
	}
}
