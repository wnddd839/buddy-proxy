package accounts_test

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
)

func TestPoolViewAndForEachExposeReadOnlyState(t *testing.T) {
	pool := accounts.NewPool(filepath.Join(t.TempDir(), "accounts.json"))
	t.Cleanup(func() { _ = pool.Close() })
	for i := 0; i < 3; i++ {
		if _, _, err := pool.Upsert(accounts.CreateAccount(accounts.Account{
			Label: fmt.Sprintf("a%d", i), BearerToken: fmt.Sprintf("tok-view-%d", i), Site: "domestic",
		})); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	if err := pool.View(func(store accounts.Store) {
		for _, acc := range store.Accounts {
			seen = append(seen, acc.Label)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 3 || seen[0] != "a0" || seen[2] != "a2" {
		t.Fatalf("View saw %v", seen)
	}
	var walked []string
	if err := pool.ForEachAccount(func(acc accounts.Account) bool {
		walked = append(walked, acc.Label)
		return len(walked) < 2
	}); err != nil {
		t.Fatal(err)
	}
	if len(walked) != 2 || walked[0] != "a0" || walked[1] != "a1" {
		t.Fatalf("ForEachAccount early stop walked %v", walked)
	}
	var retained accounts.Account
	if err := pool.ForEachAccount(func(acc accounts.Account) bool {
		if acc.Label == "a1" {
			retained = accounts.CloneAccount(acc)
			return false
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if retained.ModelCooldowns != nil {
		retained.ModelCooldowns["m"] = 1
	}
	if retained.ID == "" {
		t.Fatal("missing retained account")
	}
}

func TestPoolReadSemanticsUnchangedByView(t *testing.T) {
	pool := accounts.NewPool(filepath.Join(t.TempDir(), "accounts.json"))
	t.Cleanup(func() { _ = pool.Close() })
	if _, _, err := pool.Upsert(accounts.CreateAccount(accounts.Account{Label: "one", BearerToken: "tok-read-one", Site: "domestic"})); err != nil {
		t.Fatal(err)
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	store.Accounts[0].Label = "mutated"
	if store.Accounts[0].ModelCooldowns == nil {
		store.Accounts[0].ModelCooldowns = map[string]int64{}
	}
	store.Accounts[0].ModelCooldowns["x"] = 9
	if err := pool.View(func(live accounts.Store) {
		if live.Accounts[0].Label != "one" {
			t.Fatalf("mutating Read snapshot leaked into pool: %q", live.Accounts[0].Label)
		}
		if len(live.Accounts[0].ModelCooldowns) != 0 {
			t.Fatalf("mutating Read snapshot map leaked into pool: %v", live.Accounts[0].ModelCooldowns)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPoolViewConcurrentWithWrites(t *testing.T) {
	pool := accounts.NewPool(filepath.Join(t.TempDir(), "accounts.json"))
	t.Cleanup(func() { _ = pool.Close() })
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _, _ = pool.Upsert(accounts.CreateAccount(accounts.Account{
				Label: fmt.Sprintf("c%d", i), BearerToken: fmt.Sprintf("tok-conc-%d", i), Site: "domestic",
			}))
		}
	}()
	for i := 0; i < 100; i++ {
		if err := pool.View(func(store accounts.Store) {
			for _, acc := range store.Accounts {
				_ = acc.ID
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}

func TestPoolReadConcurrentWithMarkResult(t *testing.T) {
	pool := accounts.NewPool(filepath.Join(t.TempDir(), "accounts.json"))
	t.Cleanup(func() { _ = pool.Close() })
	acc, _, err := pool.Upsert(accounts.CreateAccount(accounts.Account{Label: "r", BearerToken: "tok-read-race", Site: "domestic"}))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			_ = pool.MarkResult(accounts.Selection{Source: "pool", Account: acc, Model: "m"}, true, "", 0, 0)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			store, err := pool.Read()
			if err != nil {
				t.Errorf("Read: %v", err)
				return
			}
			if len(store.Accounts) != 1 || store.Accounts[0].ID != acc.ID {
				t.Errorf("Read snapshot = %+v", store.Accounts)
				return
			}
		}
	}()
	wg.Wait()
}
