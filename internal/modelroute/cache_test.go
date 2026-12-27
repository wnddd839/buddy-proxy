package modelroute

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 配置未变化时 Read 应命中只读缓存，不再反复读盘+JSON 解析。
func TestFileReadUsesCacheUntilFileChanges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "r.json")
	f := Open(path)
	want := Store{
		Rules:      []Rule{{FromSite: "domestic", Match: "m1", Site: "global", Target: "t1"}},
		TitleRoute: &TitleRoute{Enabled: true, Domestic: "lite"},
	}
	if err := f.Write(want); err != nil {
		t.Fatal(err)
	}
	// Chain 预热缓存；第二次 Read 不应重新读盘（此处用 chmod 000 验证）。
	if chain := f.Chain("domestic", "m1"); len(chain) != 1 || chain[0].Target != "t1" {
		t.Fatalf("chain=%+v", chain)
	}
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	got, err := f.Read()
	if err != nil {
		t.Fatalf("cached Read should not touch file contents: %v", err)
	}
	if len(got.Rules) != 1 || got.Rules[0].Target != "t1" || got.TitleRoute == nil || got.TitleRoute.Domestic != "lite" {
		t.Fatalf("cached store mismatch: %+v", got)
	}
}

func TestFileReadInvalidatesOnWriteAndExternalChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "r.json")
	f := Open(path)
	if err := f.Write(Store{Rules: []Rule{{FromSite: "domestic", Match: "a", Site: "global", Target: "old"}}}); err != nil {
		t.Fatal(err)
	}
	if store, err := f.Read(); err != nil || store.Rules[0].Target != "old" {
		t.Fatalf("first read: %+v err=%v", store, err)
	}
	// 显式 Write 必须立即失效缓存（即使 mtime 粒度相同）。
	if err := f.Write(Store{Rules: []Rule{{FromSite: "domestic", Match: "a", Site: "global", Target: "newer"}}}); err != nil {
		t.Fatal(err)
	}
	if store, err := f.Read(); err != nil || store.Rules[0].Target != "newer" {
		t.Fatalf("write did not invalidate cache: %+v err=%v", store, err)
	}
	// 外部改写（mtime/size 变化）也必须被观察到。
	raw := []byte(`{"version":1,"rules":[{"fromSite":"domestic","match":"a","site":"global","target":"external-long-target"}]}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	newer := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, newer, newer); err != nil {
		t.Fatal(err)
	}
	if store, err := f.Read(); err != nil || store.Rules[0].Target != "external-long-target" {
		t.Fatalf("external change not picked up: %+v err=%v", store, err)
	}
}

func TestFileReadReturnsCopyNotCacheAlias(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.json")
	f := Open(path)
	if err := f.Write(Store{Rules: []Rule{{FromSite: "domestic", Match: "a", Site: "global", Target: "t"}}}); err != nil {
		t.Fatal(err)
	}
	store, err := f.Read()
	if err != nil {
		t.Fatal(err)
	}
	store.Rules[0].Target = "mutated"
	again, err := f.Read()
	if err != nil {
		t.Fatal(err)
	}
	if again.Rules[0].Target != "t" {
		t.Fatalf("caller mutation poisoned cache: %+v", again.Rules)
	}
}
