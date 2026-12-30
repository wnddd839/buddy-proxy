package systemprompt

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeStoreFixture(t *testing.T, dir, date string, models ...string) string {
	t.Helper()
	path := filepath.Join(dir, "proxy-systemprompt-"+date+".jsonl")
	raw := ""
	for i, model := range models {
		line, _ := json.Marshal(Event{At: int64(1000 + i), Form: "keep", Status: 200, Model: model})
		raw += string(line) + "\n"
	}
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStoreReadCachesParsedFileAndInvalidatesOnFileChange(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := writeStoreFixture(t, dir, "20261115", "old-a", "old-b")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	_, total, err := s.Read("20261115", 0, 0)
	if err != nil || total != 2 {
		t.Fatalf("first read total=%d err=%v", total, err)
	}
	s.cacheMu.Lock()
	_, cached := s.parsedCache["20261115"]
	s.cacheMu.Unlock()
	if !cached {
		t.Fatal("Read must populate parsed cache")
	}

	// Same size + same mtime => cache hit (reparse would see the new model).
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(mustReadFile(t, path), "old-", "new-")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	events, total, err := s.Read("20261115", 0, 0)
	if err != nil || total != 2 || events[0].Model != "old-b" {
		t.Fatalf("expected cache hit with old model, total=%d events=%+v err=%v", total, events, err)
	}

	// mtime change alone invalidates the cache.
	if err := os.Chtimes(path, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	events, _, err = s.Read("20261115", 0, 0)
	if err != nil || len(events) != 2 || events[0].Model != "new-b" {
		t.Fatalf("mtime invalidation failed: events=%+v err=%v", events, err)
	}

	// Size change alone (preserving mtime) also invalidates.
	info, _ = os.Stat(path)
	writeStoreFixture(t, dir, "20261115", "fresh-a", "fresh-b", "fresh-c")
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	events, total, err = s.Read("20261115", 0, 0)
	if err != nil || total != 3 || events[0].Model != "fresh-c" {
		t.Fatalf("size invalidation failed: total=%d events=%+v err=%v", total, events, err)
	}
}

func TestStoreReadAfterAsyncFlushIsVisibleWithCache(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 11, 15, 10, 0, 0, 0, time.Local).UnixMilli()
	if err := s.Append(Event{At: at, Form: "keep", Status: 200, Model: "first"}); err != nil {
		t.Fatal(err)
	}
	_, total, err := s.Read("20261115", 0, 0)
	if err != nil || total != 1 {
		t.Fatalf("after first append total=%d err=%v", total, err)
	}
	// Append only enqueues asynchronously; the next Read must flush before
	// checking the cache key so the new event is visible immediately.
	if err := s.Append(Event{At: at + 1, Form: "keep", Status: 200, Model: "second"}); err != nil {
		t.Fatal(err)
	}
	events, total, err := s.Read("20261115", 0, 0)
	if err != nil || total != 2 || events[0].Model != "second" {
		t.Fatalf("flush visibility failed: total=%d events=%+v err=%v", total, events, err)
	}
	stats, err := s.StatsForDate("20261115")
	if err != nil || stats.Total != 2 {
		t.Fatalf("stats after flush: %+v err=%v", stats, err)
	}
}

func TestStoreStatsForDateSharesCacheAndInvalidates(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := writeStoreFixture(t, dir, "20261115", "a", "b")
	info, _ := os.Stat(path)
	stats, err := s.StatsForDate("20261115")
	if err != nil || stats.Total != 2 {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
	s.cacheMu.Lock()
	_, cached := s.parsedCache["20261115"]
	s.cacheMu.Unlock()
	if !cached {
		t.Fatal("StatsForDate must populate parsed cache")
	}
	// Same size/mtime edit: Read should reuse the parsed cache from Stats.
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(mustReadFile(t, path), `"a"`, `"z"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	events, _, err := s.Read("20261115", 0, 0)
	if err != nil || len(events) != 2 || events[1].Model != "a" {
		t.Fatalf("shared cache hit expected old model, events=%+v err=%v", events, err)
	}
	if err := os.Chtimes(path, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	stats, err = s.StatsForDate("20261115")
	if err != nil || stats.Total != 2 {
		t.Fatalf("changed stats=%+v err=%v", stats, err)
	}
	events, _, _ = s.Read("20261115", 0, 0)
	if len(events) != 2 || events[1].Model != "z" {
		t.Fatalf("file change should invalidate cache, events=%+v", events)
	}
}

func TestStoreParsedCacheIsBounded(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := 0; i < parsedCacheMaxEntries+8; i++ {
		date := time.Date(2026, 1, 1+i, 10, 0, 0, 0, time.Local).Format(storeDateLayout)
		writeStoreFixture(t, dir, date, fmt.Sprintf("m-%d", i))
		if _, total, err := s.Read(date, 0, 0); err != nil || total != 1 {
			t.Fatalf("date %s total=%d err=%v", date, total, err)
		}
	}
	s.cacheMu.Lock()
	n := len(s.parsedCache)
	s.cacheMu.Unlock()
	if n > parsedCacheMaxEntries {
		t.Fatalf("cache entries=%d exceeds bound %d", n, parsedCacheMaxEntries)
	}
	// A single file larger than the event budget is served but not cached.
	s.storeParsedFile("20261220", 1, 1, make([]Event, parsedCacheMaxEvents+1))
	s.cacheMu.Lock()
	_, oversizedCached := s.parsedCache["20261220"]
	s.cacheMu.Unlock()
	if oversizedCached {
		t.Fatal("oversized event file must not be cached")
	}
}

func TestStorePruneDropsOldParsedCacheEntries(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local)
	oldDate := now.Add(-72 * time.Hour).Format(storeDateLayout)
	newDate := now.Add(-2 * time.Hour).Format(storeDateLayout)
	writeStoreFixture(t, dir, oldDate, "old")
	writeStoreFixture(t, dir, newDate, "new")
	if _, _, err := s.Read(oldDate, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Read(newDate, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(now); err != nil {
		t.Fatal(err)
	}
	s.cacheMu.Lock()
	_, oldCached := s.parsedCache[oldDate]
	_, newCached := s.parsedCache[newDate]
	s.cacheMu.Unlock()
	if oldCached {
		t.Fatalf("pruned date %s still cached", oldDate)
	}
	if !newCached {
		t.Fatalf("kept date %s unexpectedly evicted", newDate)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
