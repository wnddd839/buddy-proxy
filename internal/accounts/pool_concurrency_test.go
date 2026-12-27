package accounts_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
)

// 并发写操作不能在磁盘上留下旧快照：内存最终值必须与落盘值一致，
// 否则重启后被新数据覆盖的配额/计数/凭据更新会丢失。
func TestPoolConcurrentUpdateAccountPersistsLatestSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := accounts.NewPool(path)
	account, _, err := pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "one", Site: "domestic", BearerToken: "token-one",
	}))
	if err != nil {
		t.Fatal(err)
	}
	const workers = 16
	const perWorker = 50
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			for range perWorker {
				if _, _, err := pool.UpdateAccount(account.ID, func(a accounts.Account) accounts.Account {
					a.SuccessRequests++
					return a
				}); err != nil {
					errCh <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("UpdateAccount: %v", err)
	}
	want := int64(workers * perWorker)
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Accounts[0].SuccessRequests; got != want {
		t.Fatalf("in-memory successRequests=%d, want %d", got, want)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var onDisk accounts.Store
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("disk json: %v", err)
	}
	if len(onDisk.Accounts) != 1 {
		t.Fatalf("disk accounts=%d, want 1", len(onDisk.Accounts))
	}
	if got := onDisk.Accounts[0].SuccessRequests; got != want {
		t.Fatalf("stale snapshot persisted: disk successRequests=%d, want %d", got, want)
	}
	reopened := accounts.NewPool(path)
	t.Cleanup(func() { _ = reopened.Close() })
	readback, err := reopened.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := readback.Accounts[0].SuccessRequests; got != want {
		t.Fatalf("reopened successRequests=%d, want %d", got, want)
	}
}

// 异步 MarkResult 与同步 UpdateAccount / Flush 并发时也不能丢更新。
func TestPoolConcurrentSyncAndAsyncWritesKeepLatest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := accounts.NewPool(path)
	account, _, err := pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "one", Site: "domestic", BearerToken: "token-one",
	}))
	if err != nil {
		t.Fatal(err)
	}
	const updateWorkers = 4
	const markWorkers = 4
	const perWorker = 40
	var wg sync.WaitGroup
	var failed atomic.Int64
	for range updateWorkers {
		wg.Go(func() {
			for range perWorker {
				if _, _, err := pool.UpdateAccount(account.ID, func(a accounts.Account) accounts.Account {
					a.SuccessRequests++
					return a
				}); err != nil {
					failed.Add(1)
					return
				}
			}
		})
	}
	for range markWorkers {
		wg.Go(func() {
			for range perWorker {
				sel, err := pool.Select(accounts.SelectOptions{Site: "domestic"})
				if err != nil {
					failed.Add(1)
					return
				}
				if err := pool.MarkResult(sel, true, "", 0, 0); err != nil {
					failed.Add(1)
					return
				}
			}
		})
	}
	wg.Go(func() {
		for range 30 {
			_ = pool.Flush()
		}
	})
	wg.Wait()
	if n := failed.Load(); n != 0 {
		t.Fatalf("concurrent ops failed: %d", n)
	}
	want := int64((updateWorkers + markWorkers) * perWorker)
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Accounts[0].SuccessRequests; got != want {
		t.Fatalf("in-memory successRequests=%d, want %d", got, want)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var onDisk accounts.Store
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("disk json: %v", err)
	}
	if got := onDisk.Accounts[0].SuccessRequests; got != want {
		t.Fatalf("stale snapshot persisted: disk successRequests=%d, want %d", got, want)
	}
}
