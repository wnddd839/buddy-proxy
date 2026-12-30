package accounts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlushHashDetectsSameSizeSameMtimeExternalChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	longLabel := strings.Repeat("A", 2000)
	if _, _, err := pool.Upsert(CreateAccount(Account{Label: longLabel, Site: "global", BearerToken: "tok"})); err != nil {
		t.Fatal(err)
	}
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	extra := CreateAccount(Account{ID: "disk-only-id", Label: "B", Site: "global", BearerToken: "tok-b"})
	diskStore := store
	diskStore.Accounts = append(append([]Account(nil), store.Accounts...), extra)
	raw, err := json.Marshal(diskStore)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	diff := len(raw) - len(orig)
	if diff <= 0 || diff >= len(longLabel) {
		t.Fatalf("unexpected size diff=%d", diff)
	}
	diskStore.Accounts[0].Label = strings.Repeat("A", len(longLabel)-diff)
	raw, err = json.Marshal(diskStore)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if len(raw) != len(orig) {
		t.Fatalf("size not equal: %d vs %d", len(raw), len(orig))
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	// Mark dirty without waking the background flush loop.
	pool.mu.Lock()
	pool.gen++
	pool.mu.Unlock()
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	after, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range after.Accounts {
		if a.ID == "disk-only-id" {
			found = true
		}
	}
	if !found {
		t.Fatal("Flush skipped read despite same-size same-mtime content change and lost external account")
	}
}
