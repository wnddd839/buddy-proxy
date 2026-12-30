package atomicwrite

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// tempEntries 返回目录中除目标文件外的临时文件（隐藏文件名）。
func tempEntries(t *testing.T, dir, target string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Name() != filepath.Base(target) {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestFileWritesAndReplaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")

	if err := Write(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "first" {
		t.Fatalf("content=%q", got)
	}

	if err := Write(path, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second" {
		t.Fatalf("content=%q", got)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("expected no temp leftovers, got %v", names)
	}
}

func TestFileSyncsBeforeRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ordered.json")

	var order []string
	orig := syncFile
	syncFile = func(f *os.File) error {
		// At sync time the temp file must exist and the target must not yet
		// carry the new content.
		temps := tempEntries(t, dir, path)
		if len(temps) != 1 {
			t.Fatalf("expected exactly one temp at sync time, got %v", temps)
		}
		if cur, err := os.ReadFile(path); err == nil && string(cur) == "new" {
			t.Fatal("target updated before sync")
		}
		order = append(order, "sync")
		return orig(f)
	}
	t.Cleanup(func() { syncFile = orig })

	if err := Write(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(order) != 1 {
		t.Fatalf("expected exactly one sync, got %v", order)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "new" {
		t.Fatalf("content=%q", got)
	}
}

func TestFileSyncErrorPreservesOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keep.json")
	if err := Write(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	orig := syncFile
	syncFile = func(f *os.File) error { return errors.New("sync failed") }
	t.Cleanup(func() { syncFile = orig })

	if err := Write(path, []byte("new"), 0o600); err == nil {
		t.Fatal("expected error")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old" {
		t.Fatalf("old content must survive a failed write, got %q", got)
	}
	if temps := tempEntries(t, dir, path); len(temps) != 0 {
		t.Fatalf("temp must be cleaned up, got %v", temps)
	}
}

func TestFileSyncsParentDirAfterRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dir-sync.json")
	if err := Write(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	orig := syncDir
	called := 0
	syncDir = func(got string) error {
		called++
		if got != dir {
			t.Fatalf("syncDir(%q) want %q", got, dir)
		}
		if cur, err := os.ReadFile(path); err != nil || string(cur) != "new" {
			t.Fatalf("target not renamed before dir sync: %q err=%v", cur, err)
		}
		if temps := tempEntries(t, dir, path); len(temps) != 0 {
			t.Fatalf("temp leftovers before dir sync: %v", temps)
		}
		return orig(got)
	}
	t.Cleanup(func() { syncDir = orig })

	if err := Write(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("syncDir called %d times, want 1", called)
	}
}

func TestFileDirSyncErrorIsReturned(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dir-sync-err.json")
	orig := syncDir
	syncDir = func(string) error { return errors.New("dir sync failed") }
	t.Cleanup(func() { syncDir = orig })
	if err := Write(path, []byte("new"), 0o600); err == nil {
		t.Fatal("expected directory sync error")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
		t.Fatalf("renamed file must remain after dir sync failure: %q err=%v", got, err)
	}
	if temps := tempEntries(t, dir, path); len(temps) != 0 {
		t.Fatalf("temp leftovers: %v", temps)
	}
}

func TestFileEmptyPath(t *testing.T) {
	if err := Write("", []byte("x"), 0o600); err == nil {
		t.Fatal("expected error for empty path")
	}
}

func TestFilePerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not carry POSIX permission bits")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "perm.json")
	if err := Write(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("perm=%v want no group/other bits", info.Mode().Perm())
	}
}

// 旧实现固定写 path+".tmp" 且跟随符号链接：预置该符号链接即可覆盖任意文件。
func TestFileDoesNotFollowLegacyTempSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks requires privileges on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("victim"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyTmp := path + ".tmp"
	if err := os.Symlink(victim, legacyTmp); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "victim" {
		t.Fatalf("legacy temp symlink was followed: victim=%q err=%v", got, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "safe" {
		t.Fatalf("target not replaced: %q err=%v", got, err)
	}
	_ = os.Remove(legacyTmp)
	if temps := tempEntries(t, dir, path); len(temps) != 0 {
		t.Fatalf("temp leftovers: %v", temps)
	}
}

// 并发写同一目标不得因固定临时文件名而互相截断/丢失。
func TestFileConcurrentWritesAreAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "concurrent.json")
	const writers = 8
	payloads := make([][]byte, writers)
	for i := range payloads {
		payloads[i] = []byte(strings.Repeat(string(rune('a'+i)), 4096))
	}
	var wg sync.WaitGroup
	errCh := make(chan error, writers*20)
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				if err := Write(path, payloads[i], 0o600); err != nil {
					errCh <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent write failed: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	valid := false
	for _, p := range payloads {
		if string(got) == string(p) {
			valid = true
			break
		}
	}
	if !valid {
		t.Fatalf("corrupted concurrent output: len=%d prefix=%q", len(got), got[:min(len(got), 16)])
	}
	if temps := tempEntries(t, dir, path); len(temps) != 0 {
		t.Fatalf("temp leftovers: %v", temps)
	}
}
