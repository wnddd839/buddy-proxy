package accounts

import (
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
)

// EditAccounts is the bulk-import transaction: every candidate is validated
// and applied sequentially, but the pool is persisted only once for the whole
// batch.
func TestEditAccountsPersistsWholeBatchOnce(t *testing.T) {
	path := t.TempDir() + "/accounts.json"
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })

	var writes atomic.Int32
	origWrite := poolWriteFile
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			writes.Add(1)
		}
		return origWrite(name, data, perm)
	}
	t.Cleanup(func() { poolWriteFile = origWrite })

	const n = 250
	store, err := pool.EditAccounts(func(b *AccountBatch) error {
		for i := 0; i < n; i++ {
			saved, err := b.Upsert(CreateAccount(Account{
				Label:       fmt.Sprintf("bulk-%d", i),
				BearerToken: fmt.Sprintf("eyJhbGciOiJIUzI1NiJ9.e30.bulk-%d", i),
				Site:        "domestic",
				AuthStatus:  AuthStatus{UserID: fmt.Sprintf("bulk-user-%d", i)},
			}))
			if err != nil {
				t.Fatalf("upsert %d: %v", i, err)
			}
			if saved.ID == "" {
				t.Fatalf("upsert %d returned empty id", i)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("batch import must persist once, got %d writes", got)
	}
	if len(store.Accounts) != n {
		t.Fatalf("returned store has %d accounts, want %d", len(store.Accounts), n)
	}
	read, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Accounts) != n {
		t.Fatalf("pool has %d accounts, want %d", len(read.Accounts), n)
	}
	onDisk := readPoolDiskStore(t, path)
	if len(onDisk.Accounts) != n {
		t.Fatalf("disk has %d accounts, want %d", len(onDisk.Accounts), n)
	}
}

func TestEditAccountsUpdateAndUpsertShareOnePersist(t *testing.T) {
	path := t.TempDir() + "/accounts.json"
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	seed, _, err := pool.Upsert(CreateAccount(Account{Label: "seed", BearerToken: "eyJhbGciOiJIUzI1NiJ9.e30.seed", Site: "domestic"}))
	if err != nil {
		t.Fatal(err)
	}

	var writes atomic.Int32
	origWrite := poolWriteFile
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			writes.Add(1)
		}
		return origWrite(name, data, perm)
	}
	t.Cleanup(func() { poolWriteFile = origWrite })

	updated, err := pool.EditAccounts(func(b *AccountBatch) error {
		saved, err := b.UpdateAccount(seed.ID, func(a Account) Account {
			a.Label = "updated"
			return a
		})
		if err != nil {
			return err
		}
		if saved.Label != "updated" {
			t.Fatalf("saved label=%q", saved.Label)
		}
		if _, err := b.Upsert(CreateAccount(Account{Label: "new", BearerToken: "eyJhbGciOiJIUzI1NiJ9.e30.new", Site: "domestic"})); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("writes=%d want 1", got)
	}
	if len(updated.Accounts) != 2 {
		t.Fatalf("accounts=%d want 2", len(updated.Accounts))
	}
	if updated.Accounts[0].Label != "updated" {
		t.Fatalf("label=%q", updated.Accounts[0].Label)
	}
}

func TestEditAccountsValidationFailureDoesNotAbortOthers(t *testing.T) {
	path := t.TempDir() + "/accounts.json"
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	var writes atomic.Int32
	origWrite := poolWriteFile
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			writes.Add(1)
		}
		return origWrite(name, data, perm)
	}
	t.Cleanup(func() { poolWriteFile = origWrite })

	store, err := pool.EditAccounts(func(b *AccountBatch) error {
		if _, err := b.Upsert(Account{Label: "missing-credentials"}); !errors.Is(err, ErrNoCredentials) {
			t.Fatalf("invalid upsert err=%v want ErrNoCredentials", err)
		}
		if _, err := b.Upsert(CreateAccount(Account{Label: "good", BearerToken: "eyJhbGciOiJIUzI1NiJ9.e30.good", Site: "domestic"})); err != nil {
			t.Fatal(err)
		}
		if _, err := b.UpdateAccount("missing-id", func(a Account) Account { return a }); err == nil {
			t.Fatal("missing id update should fail")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("writes=%d want 1", got)
	}
	if len(store.Accounts) != 1 || store.Accounts[0].Label != "good" {
		t.Fatalf("unexpected store: %+v", store.Accounts)
	}
}

func TestEditAccountsCallbackErrorRollsBack(t *testing.T) {
	path := t.TempDir() + "/accounts.json"
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	var writes atomic.Int32
	origWrite := poolWriteFile
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			writes.Add(1)
		}
		return origWrite(name, data, perm)
	}
	t.Cleanup(func() { poolWriteFile = origWrite })

	_, err := pool.EditAccounts(func(b *AccountBatch) error {
		if _, err := b.Upsert(CreateAccount(Account{Label: "rolled-back", BearerToken: "eyJhbGciOiJIUzI1NiJ9.e30.rb", Site: "domestic"})); err != nil {
			return err
		}
		return errors.New("abort batch")
	})
	if err == nil {
		t.Fatal("expected callback error")
	}
	if got := writes.Load(); got != 0 {
		t.Fatalf("failed batch must not persist, writes=%d", got)
	}
	read, _ := pool.Read()
	if len(read.Accounts) != 0 {
		t.Fatalf("failed batch leaked accounts: %+v", read.Accounts)
	}
}
