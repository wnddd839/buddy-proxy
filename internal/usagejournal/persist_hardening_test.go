package usagejournal

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/atomicwrite"
)

func waitJournal(t *testing.T, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if fn() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestConcurrentFlushSerializedAfterWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy-usage.json")
	j, err := Open(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	orig := journalWriteFile
	t.Cleanup(func() { journalWriteFile = orig })
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	journalWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			once.Do(func() {
				close(started)
				<-release
			})
		}
		return orig(name, data, perm)
	}
	j.Record(Entry{At: time.Now().UnixMilli(), ProxyRequestID: "p1", Model: "m", Ok: true})
	first := make(chan error, 1)
	go func() { first <- j.Flush() }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first Flush did not enter write")
	}
	second := make(chan error, 1)
	go func() { second <- j.Flush() }()
	select {
	case err := <-second:
		t.Fatalf("second Flush returned early before first write completed: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first Flush: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("second Flush: %v", err)
	}
	journalWriteFile = orig
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), "p1") {
		t.Fatalf("persisted file missing record: err=%v body=%s", err, raw)
	}
}

func TestFlushFailureRetriesAutomaticallyAfterRecovery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy-usage.json")
	j, err := Open(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	orig := journalWriteFile
	t.Cleanup(func() {
		journalWriteFile = orig
		_ = j.Close()
	})
	var fail atomic.Bool
	fail.Store(true)
	failed := make(chan struct{}, 1)
	journalWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path && fail.Load() {
			select {
			case failed <- struct{}{}:
			default:
			}
			return errors.New("temporary disk failure")
		}
		return orig(name, data, perm)
	}
	j.Record(Entry{At: time.Now().UnixMilli(), ProxyRequestID: "retry-1", Model: "m", Ok: true})
	select {
	case <-failed:
	case <-time.After(2 * time.Second):
		t.Fatal("background Flush did not fail as expected")
	}
	fail.Store(false)
	waitJournal(t, 5*time.Second, "journal retry persist", func() bool {
		raw, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(raw), "retry-1")
	})
}

func TestCloseReturnsFirstErrorAndPostCloseRecordPersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy-usage.json")
	j, err := Open(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	orig := journalWriteFile
	t.Cleanup(func() { journalWriteFile = orig })
	journalWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			return errors.New("disk full")
		}
		return orig(name, data, perm)
	}
	j.Record(Entry{At: time.Now().UnixMilli(), ProxyRequestID: "before-close", Model: "m", Ok: true})
	err1 := j.Close()
	if err1 == nil {
		t.Fatal("Close must report final flush error")
	}
	err2 := j.Close()
	if err2 == nil || err2.Error() != err1.Error() {
		t.Fatalf("second Close=%v want first error %v", err2, err1)
	}
	journalWriteFile = orig
	j.Record(Entry{At: time.Now().UnixMilli(), ProxyRequestID: "after-close", Model: "m", Ok: true})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("post-close record was not persisted: %v", err)
	}
	if !strings.Contains(string(raw), "after-close") {
		t.Fatalf("post-close record missing: %s", raw)
	}
}

func TestCorruptNullOrNullCollectionsFailClosedWithBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy-usage.json")
	j1, err := Open(path, 20)
	if err != nil {
		t.Fatal(err)
	}
	j1.Record(Entry{At: time.Now().UnixMilli(), ProxyRequestID: "good-1", Model: "m", Ok: true})
	if err := j1.Close(); err != nil {
		t.Fatal(err)
	}
	backup := backupPath(path)
	bak, err := os.ReadFile(backup)
	if err != nil || len(bak) == 0 {
		t.Fatalf("last-good backup missing: err=%v len=%d", err, len(bak))
	}

	corrupt := []byte("{\"version\":1,\"entries\":[")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, 20); err == nil {
		t.Fatal("corrupt snapshot opened successfully")
	}
	if got, _ := os.ReadFile(path); string(got) != string(corrupt) {
		t.Fatal("failed Open modified corrupt snapshot")
	}
	// Recovery from the independent backup.
	if err := os.WriteFile(path, bak, 0o600); err != nil {
		t.Fatal(err)
	}
	j2, err := Open(path, 20)
	if err != nil {
		t.Fatalf("recovered Open: %v", err)
	}
	if view := j2.View("day", 20, 0); view.RequestsTotal != 1 || view.Requests[0].ProxyRequestID != "good-1" {
		t.Fatalf("recovered journal lost record: %+v", view.Requests)
	}
	if err := j2.Close(); err != nil {
		t.Fatal(err)
	}

	bads := []string{
		"null",
		"{}",
		"{\"version\":1,\"entries\":null,\"byDay\":{}}",
		"{\"version\":1,\"entries\":[],\"byDay\":null}",
		"[]",
	}
	for i, body := range bads {
		p := filepath.Join(t.TempDir(), "proxy-usage.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(p, 20); err == nil {
			t.Fatalf("bad case %d (%s) opened successfully", i, body)
		}
		if got, _ := os.ReadFile(p); string(got) != body {
			t.Fatalf("bad case %d modified original file: %q", i, got)
		}
	}
}

func TestWriteDiskUsesAtomicwriteWithBackupHook(t *testing.T) {
	// Ensure backup writer is wired through the atomicwrite-backed hook and
	// does not share an inode with the main file.
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy-usage.json")
	origBackup := journalBackupWriteFile
	calls := 0
	journalBackupWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == backupPath(path) {
			calls++
		}
		return atomicwrite.Write(name, data, perm)
	}
	t.Cleanup(func() { journalBackupWriteFile = origBackup })
	j, err := Open(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	j.Record(Entry{At: time.Now().UnixMilli(), ProxyRequestID: "bak-1", Model: "m", Ok: true})
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Fatal("backup writer not called")
	}
	mainInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	bakInfo, err := os.Stat(backupPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(mainInfo, bakInfo) {
		t.Fatal("backup must be an independent inode")
	}
}
