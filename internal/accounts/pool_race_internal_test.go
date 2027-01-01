package accounts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func readPoolDiskStore(t *testing.T, path string) Store {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var store Store
	if err := json.Unmarshal(raw, &store); err != nil {
		t.Fatalf("disk json: %v", err)
	}
	return store
}

func storeHasAccountID(store Store, id string) bool {
	for _, a := range store.Accounts {
		if a.ID == id {
			return true
		}
	}
	return false
}

// 用可控的 readDisk 阻塞点复现：Flush 拿到旧快照后，同步 UpdateAccount
// 写入更新的快照；旧实现随后用旧快照覆盖磁盘且 dirty 保持 false。
func TestFlushConcurrentUpdatePersistsNewerSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	acc, _, err := pool.Upsert(CreateAccount(Account{Label: "one", Site: "domestic", BearerToken: "token-one"}))
	if err != nil {
		t.Fatal(err)
	}
	sel, err := pool.Select(SelectOptions{Site: "domestic", AccountID: acc.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.MarkResult(sel, true, "", 0, 0); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	oldRead := poolReadFile
	poolReadFile = func(name string) ([]byte, error) {
		if name == path {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		return oldRead(name)
	}
	t.Cleanup(func() { poolReadFile = oldRead })

	// Force the disk mtime to differ so Flush performs its merge readDisk
	// (unchanged mtime/size now skips the redundant read).
	if info, statErr := os.Stat(path); statErr == nil {
		_ = os.Chtimes(path, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second))
	}
	flushDone := make(chan error, 1)
	go func() { flushDone <- pool.Flush() }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Flush 未进入 readDisk")
	}

	updateDone := make(chan error, 1)
	go func() {
		_, _, err := pool.UpdateAccount(acc.ID, func(a Account) Account {
			a.SuccessRequests++
			return a
		})
		updateDone <- err
	}()
	// 旧实现里同步写不等待 persistMu，会先完成；新实现会等 Flush 释放写锁。
	updateFinished := false
	select {
	case err := <-updateDone:
		if err != nil {
			t.Fatal(err)
		}
		updateFinished = true
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-flushDone; err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if !updateFinished {
		select {
		case err := <-updateDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("UpdateAccount 未完成")
		}
	}

	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Accounts[0].SuccessRequests; got != 2 {
		t.Fatalf("in-memory successRequests=%d, want 2", got)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	onDisk := readPoolDiskStore(t, path)
	if got := onDisk.Accounts[0].SuccessRequests; got != 2 {
		t.Fatalf("stale snapshot persisted: disk successRequests=%d, want 2", got)
	}
}

// Flush 期间并发删除账号：Flush 合并旧快照时不得把已删除账号复活。
func TestFlushConcurrentDeleteDoesNotResurrect(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	one, _, err := pool.Upsert(CreateAccount(Account{Label: "one", Site: "domestic", BearerToken: "token-one"}))
	if err != nil {
		t.Fatal(err)
	}
	two, _, err := pool.Upsert(CreateAccount(Account{Label: "two", Site: "domestic", BearerToken: "token-two"}))
	if err != nil {
		t.Fatal(err)
	}
	sel, err := pool.Select(SelectOptions{Site: "domestic", AccountID: one.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.MarkResult(sel, true, "", 0, 0); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	oldRead := poolReadFile
	poolReadFile = func(name string) ([]byte, error) {
		if name == path {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		return oldRead(name)
	}
	t.Cleanup(func() { poolReadFile = oldRead })

	// Force the disk mtime to differ so Flush performs its merge readDisk
	// (unchanged mtime/size now skips the redundant read).
	if info, statErr := os.Stat(path); statErr == nil {
		_ = os.Chtimes(path, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second))
	}
	flushDone := make(chan error, 1)
	go func() { flushDone <- pool.Flush() }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Flush 未进入 readDisk")
	}

	deleteDone := make(chan error, 1)
	go func() {
		_, err := pool.Delete(one.ID)
		deleteDone <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		store, err := pool.Read()
		if err != nil {
			t.Fatal(err)
		}
		if !storeHasAccountID(store, one.ID) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Delete 未从内存移除账号")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	if err := <-flushDone; err != nil {
		t.Fatalf("Flush: %v", err)
	}
	select {
	case err := <-deleteDone:
		if err != nil {
			t.Fatalf("Delete: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Delete 未完成")
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if storeHasAccountID(store, one.ID) {
		t.Fatalf("deleted account resurrected in memory: %+v", store.Accounts)
	}
	if !storeHasAccountID(store, two.ID) {
		t.Fatalf("remaining account missing in memory: %+v", store.Accounts)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	onDisk := readPoolDiskStore(t, path)
	if storeHasAccountID(onDisk, one.ID) {
		t.Fatalf("deleted account resurrected on disk: %+v", onDisk.Accounts)
	}
	if !storeHasAccountID(onDisk, two.ID) {
		t.Fatalf("remaining account missing on disk: %+v", onDisk.Accounts)
	}
}
