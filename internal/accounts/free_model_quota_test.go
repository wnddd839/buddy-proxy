package accounts

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFreeModelBypassesQuotaFloorAndQuotaCooldown(t *testing.T) {
	p := NewPool(t.TempDir() + "/accounts.json")
	defer p.Close()
	now := time.Now().UnixMilli()
	rem5 := 5.0
	acc, _, err := p.Upsert(CreateAccount(Account{
		Label: "low", BearerToken: "tok", Site: "domestic",
		QuotaRemaining: &rem5, QuotaCheckedAt: now, QuotaResetAt: now + 3600_000,
	}))
	if err != nil {
		t.Fatal(err)
	}
	p.SetQuotaFloor(20)

	if _, err := p.Select(SelectOptions{Site: "domestic", Model: "paid"}); !errors.Is(err, ErrNoAccounts) || !strings.Contains(err.Error(), SkipQuotaFloor) {
		t.Fatalf("paid model should still be blocked by quota floor, got %v", err)
	}
	if _, err := p.Select(SelectOptions{Site: "domestic", Model: "paid", AccountID: acc.ID}); !errors.Is(err, ErrQuotaBelowFloor) {
		t.Fatalf("pinned paid model should be blocked, got %v", err)
	}
	if !UsableForModelEx(acc, now, "free", 20, true) || UsableForModelEx(acc, now, "paid", 20, false) {
		t.Fatalf("UsableForModelEx free/paid mismatch")
	}
	for _, prefer := range []bool{false, true} {
		sel, err := p.Select(SelectOptions{Site: "domestic", Model: "free", PreferQuota: prefer, FreeModel: true})
		if err != nil || sel.Account.ID != acc.ID {
			t.Fatalf("free model PreferQuota=%v should select below-floor account: sel=%+v err=%v", prefer, sel, err)
		}
		if sel.BypassedCooldown {
			t.Fatalf("free model below-floor selection should not be cooldown fallback")
		}
	}
	if sel, err := p.Select(SelectOptions{Site: "domestic", Model: "free", AccountID: acc.ID, CheckCooldown: true, FreeModel: true}); err != nil || sel.Account.ID != acc.ID {
		t.Fatalf("pinned free model should bypass floor: sel=%+v err=%v", sel, err)
	}

	// Quota-exhausted + quota-source cooldown: paid blocked, free allowed, and
	// a free success (credit=0) must not clear the quota cooldown snapshot.
	zero := 0.0
	reset := now + 3600_000
	qacc, _, err := p.Upsert(CreateAccount(Account{
		Label: "exhausted", BearerToken: "tok2", Site: "global",
		QuotaRemaining: &zero, QuotaCheckedAt: now, QuotaResetAt: reset,
		CooldownUntil: reset, CooldownSource: CooldownSourceQuota,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Select(SelectOptions{Site: "global", Model: "paid", CheckCooldown: true}); !errors.Is(err, ErrNoAccounts) {
		t.Fatalf("quota-blocked account must not serve paid model, got %v", err)
	}
	sel, err := p.Select(SelectOptions{Site: "global", Model: "free", CheckCooldown: true, FreeModel: true})
	if err != nil || sel.Account.ID != qacc.ID {
		t.Fatalf("free model should bypass quota-blocked/quota-cooldown account: sel=%+v err=%v", sel, err)
	}
	if err := p.MarkResult(sel, true, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	store, err := p.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range store.Accounts {
		if a.ID != qacc.ID {
			continue
		}
		if !QuotaBlocked(a, time.Now().UnixMilli()) || a.CooldownUntil != reset || a.CooldownSource != CooldownSourceQuota {
			t.Fatalf("free success must preserve quota block/cooldown: %+v", a)
		}
	}
	if _, err := p.Select(SelectOptions{Site: "global", Model: "paid", CheckCooldown: true}); !errors.Is(err, ErrNoAccounts) {
		t.Fatalf("paid model must remain blocked after free success, got %v", err)
	}
}

func TestPaidCreditZeroSuccessStillClearsQuotaCooldown(t *testing.T) {
	p := NewPool(t.TempDir() + "/accounts.json")
	defer p.Close()
	zero := 0.0
	now := time.Now().UnixMilli()
	reset := now + 3600_000
	acc, _, err := p.Upsert(CreateAccount(Account{
		Label: "q", BearerToken: "tok", Site: "global",
		QuotaRemaining: &zero, QuotaCheckedAt: now, QuotaResetAt: reset,
		CooldownUntil: reset, CooldownSource: CooldownSourceQuota,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.MarkResult(Selection{Source: "pool", Account: acc, BypassedCooldown: true, FreeModel: false, Model: "paid"}, true, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	store, err := p.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range store.Accounts {
		if a.ID != acc.ID {
			continue
		}
		if a.CooldownUntil != 0 || a.CooldownSource != "" {
			t.Fatalf("non-free credit=0 success should clear cooldown as before: %+v", a)
		}
		if !QuotaBlocked(a, time.Now().UnixMilli()) {
			t.Fatal("quota snapshot should remain blocked")
		}
	}
}
