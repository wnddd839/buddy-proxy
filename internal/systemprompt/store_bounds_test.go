package systemprompt

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStoreMemoryOnlyTrimmedToRecent(t *testing.T) {
	s, err := OpenStore("", 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	date := time.Date(2026, 11, 15, 10, 0, 0, 0, time.Local)
	at := date.UnixMilli()
	total := 10000 + 150
	for i := 0; i < total; i++ {
		if err := s.Append(Event{At: at + int64(i), Model: fmt.Sprintf("m-%d", i), Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	events, n, err := s.Read("20261115", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 10000 || len(events) != 10000 {
		t.Fatalf("memory store should keep recent 10000 events, got total=%d len=%d", n, len(events))
	}
	if events[0].Model != fmt.Sprintf("m-%d", total-1) {
		t.Fatalf("newest=%q", events[0].Model)
	}
	if events[len(events)-1].Model != "m-150" {
		t.Fatalf("oldest kept=%q want m-150", events[len(events)-1].Model)
	}
	if dates := s.Dates(); len(dates) != 1 || dates[0] != "20261115" {
		t.Fatalf("dates=%v", dates)
	}
}

func TestStoreMemoryOnlyTrimRemovesEmptyDates(t *testing.T) {
	s, _ := OpenStore("", 7*24*time.Hour)
	defer s.Close()
	old := time.Date(2026, 11, 14, 10, 0, 0, 0, time.Local).UnixMilli()
	recent := time.Date(2026, 11, 15, 10, 0, 0, 0, time.Local).UnixMilli()
	// 旧日期全部被后续事件挤出内存后，Dates 不应再报告旧日期。
	for i := 0; i < 100; i++ {
		_ = s.Append(Event{At: old, Model: "old", Status: 200})
	}
	for i := 0; i < 10000; i++ {
		_ = s.Append(Event{At: recent, Model: "new", Status: 200})
	}
	if dates := s.Dates(); len(dates) != 1 || dates[0] != "20261115" {
		t.Fatalf("empty old date should be dropped from Dates, got %v", dates)
	}
}

// 持久模式写盘必须异步：磁盘不可写时 Append 仍立即接受，不阻塞请求路径；
// 后台写失败通过 IsPersistent 暴露。
func TestStoreAsyncAppendDoesNotBlockOnDiskFailure(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	s.writeFn = func(string, []byte) error { return os.ErrPermission }
	done := make(chan error, 1)
	go func() { done <- s.Append(Event{At: time.Now().UnixMilli(), Status: 200}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("async Append should accept the event before disk write: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Append blocked on disk IO")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s.IsPersistent() {
		t.Fatal("write failure must mark store non-persistent")
	}
}

func TestStoreCloseFlushesAcceptedWrites(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 15, 10, 0, 0, 0, time.Local).UnixMilli()
	const n = 300
	for i := 0; i < n; i++ {
		if err := s.Append(Event{At: at, Model: fmt.Sprintf("m-%d", i), Status: 200}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "proxy-systemprompt-20261115.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("line %d invalid: %v", lines, err)
		}
		lines++
	}
	if lines != n {
		t.Fatalf("Close should flush all %d accepted writes, got %d", n, lines)
	}
}

func TestStoreQueueBoundedAndFlushKeepsAcceptedWrites(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	written := 0
	s.writeFn = func(date string, line []byte) error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		mu.Lock()
		written++
		mu.Unlock()
		return nil
	}
	at := time.Date(2026, 11, 15, 10, 0, 0, 0, time.Local).UnixMilli()
	if err := s.Append(Event{At: at, Status: 200}); err != nil {
		t.Fatal(err)
	}
	<-started // 写协程已被第一项占住，阻塞中
	accepted := 1
	var fullErr error
	for i := 0; i < storeWriteQueueLimit+10; i++ {
		err := s.Append(Event{At: at, Model: "q", Status: 200})
		if err != nil {
			fullErr = err
			break
		}
		accepted++
	}
	if fullErr == nil {
		t.Fatal("queue should be bounded and reject overflow instead of growing without limit")
	}
	if accepted != 1+storeWriteQueueLimit {
		t.Fatalf("accepted=%d want %d", accepted, 1+storeWriteQueueLimit)
	}
	close(release)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := written
	mu.Unlock()
	if got != accepted {
		t.Fatalf("all %d accepted writes must reach writer on Close, got %d", accepted, got)
	}
}
