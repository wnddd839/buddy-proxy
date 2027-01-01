package accounts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func seedPoolAccount(t *testing.T, pool *Pool, label, token string) Account {
	t.Helper()
	acc, _, err := pool.Upsert(CreateAccount(Account{Label: label, Site: "global", BearerToken: token}))
	if err != nil {
		t.Fatalf("upsert %s: %v", label, err)
	}
	return acc
}

func waitUntil(t *testing.T, timeout time.Duration, what string, fn func() bool) {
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

func readRawStoreFile(t *testing.T, path string) Store {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var store Store
	if err := json.Unmarshal(raw, &store); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return store
}

func localAccountIDs(store Store) []string {
	ids := make([]string, 0, len(store.Accounts))
	for _, acc := range store.Accounts {
		ids = append(ids, acc.ID)
	}
	return ids
}

func TestDeleteFailureTombstonePreventsMergeResurrectionAndAbsorbsExternalAdd(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origWrite := poolWriteFile
	t.Cleanup(func() {
		poolWriteFile = origWrite
		_ = pool.Close()
	})
	a := seedPoolAccount(t, pool, "a", "tok-a")
	b := seedPoolAccount(t, pool, "b", "tok-b")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}

	var fail atomic.Bool
	fail.Store(true)
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path && fail.Load() {
			return errors.New("ENOSPC")
		}
		return origWrite(name, data, perm)
	}
	if _, err := pool.Delete(a.ID); err == nil {
		t.Fatal("expected Delete persist failure")
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if storeHasAccountID(store, a.ID) {
		t.Fatal("deleted account still in memory")
	}

	// External edit adds C while the main file still contains the stale A.
	disk := readRawStoreFile(t, path)
	if !storeHasAccountID(disk, a.ID) {
		t.Fatal("precondition: disk should still contain A after failed Delete")
	}
	extern := CreateAccount(Account{ID: "external-c", Label: "external-c", Site: "global", BearerToken: "tok-c"})
	disk.Accounts = append(disk.Accounts, extern)
	payload, err := json.Marshal(disk)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(payload, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	// Recover the disk without any new Pool write call; the retry loop must
	// flush, keep A deleted and absorb external C.
	fail.Store(false)
	waitUntil(t, 5*time.Second, "background retry flush", func() bool {
		onDisk, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		var got Store
		if json.Unmarshal(onDisk, &got) != nil {
			return false
		}
		if storeHasAccountID(got, a.ID) || !storeHasAccountID(got, b.ID) || !storeHasAccountID(got, "external-c") {
			return false
		}
		mem, err := pool.Read()
		if err != nil {
			return false
		}
		return !storeHasAccountID(mem, a.ID) && storeHasAccountID(mem, b.ID) && storeHasAccountID(mem, "external-c")
	})
	store, err = pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if storeHasAccountID(store, a.ID) || !storeHasAccountID(store, "external-c") {
		t.Fatalf("memory after recovery wrong: %v", localAccountIDs(store))
	}
	if _, err := os.Stat(pool.deletedMarkerPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deletion marker should be cleared after durable write, err=%v", err)
	}
}

func TestDeleteFailureTombstoneSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origWrite := poolWriteFile
	t.Cleanup(func() { poolWriteFile = origWrite })
	a := seedPoolAccount(t, pool, "a", "tok-a")
	_ = seedPoolAccount(t, pool, "b", "tok-b")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}

	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			return errors.New("read-only filesystem")
		}
		return origWrite(name, data, perm)
	}
	if _, err := pool.Delete(a.ID); err == nil {
		t.Fatal("expected Delete write failure")
	}
	if _, err := os.Stat(pool.deletedMarkerPath()); err != nil {
		t.Fatalf("expected durable deletion marker: %v", err)
	}
	// Simulate the process ending while the main file is still stale.
	if err := pool.Close(); err == nil {
		t.Fatal("expected Close to report the still-failing flush")
	}
	poolWriteFile = origWrite

	restarted := NewPool(path)
	t.Cleanup(func() { _ = restarted.Close() })
	store, err := restarted.Read()
	if err != nil {
		t.Fatal(err)
	}
	if storeHasAccountID(store, a.ID) {
		t.Fatal("deleted account resurrected after restart from stale main file")
	}
	waitUntil(t, 5*time.Second, "startup repair flush", func() bool {
		onDisk, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		var got Store
		if json.Unmarshal(onDisk, &got) != nil {
			return false
		}
		return !storeHasAccountID(got, a.ID)
	})
}

func TestRecordIdentityDriftSurvivesRestartAfterMainWriteFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	uid := "11111111-2222-3333-4444-555555555555"
	pool := NewPool(path)
	origWrite := poolWriteFile
	t.Cleanup(func() { poolWriteFile = origWrite })
	drifted, _, err := pool.Upsert(CreateAccount(Account{
		Label: "drifted", Site: "global", BearerToken: "tok-a", AuthStatus: AuthStatus{UserID: uid},
		Profile: &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uid, Nickname: "old"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	healthy := seedPoolAccount(t, pool, "healthy", "tok-b")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}

	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			return errors.New("ENOSPC")
		}
		return origWrite(name, data, perm)
	}
	if _, _, err := pool.RecordIdentityDrift(drifted.ID, []string{"uid"}, "uid mismatch"); err == nil {
		t.Fatal("expected main persist failure")
	}
	if _, err := os.Stat(pool.driftMarkerPath()); err != nil {
		t.Fatalf("expected durable identity drift marker: %v", err)
	}
	if err := pool.Close(); err == nil {
		t.Fatal("expected Close error while disk still failing")
	}
	poolWriteFile = origWrite

	restarted := NewPool(path)
	t.Cleanup(func() { _ = restarted.Close() })
	store, err := restarted.Read()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, acc := range store.Accounts {
		if acc.ID == drifted.ID {
			found = true
			if acc.IdentityGuard.DriftAt == 0 || len(acc.IdentityGuard.DriftFields) != 1 || acc.IdentityGuard.DriftFields[0] != "uid" {
				t.Fatalf("drift lost across restart: %+v", acc.IdentityGuard)
			}
		}
	}
	if !found {
		t.Fatal("drifted account missing after restart")
	}
	sel, err := restarted.Select(SelectOptions{Site: "global", Model: "m"})
	if err != nil || sel.Account.ID != healthy.ID {
		t.Fatalf("auto selection after restart picked %+v err=%v; want healthy %s", sel.Account, err, healthy.ID)
	}
	waitUntil(t, 5*time.Second, "drift repair persisted", func() bool {
		onDisk := readRawStoreFile(t, path)
		for _, acc := range onDisk.Accounts {
			if acc.ID == drifted.ID && acc.IdentityGuard.DriftAt > 0 {
				return true
			}
		}
		return false
	})
	cleared, _, err := restarted.ApplyProfile(drifted.ID, profile.Profile{FetchedAt: 2, Identity: profile.Identity{UID: uid, Nickname: "new"}})
	if err != nil {
		t.Fatalf("ApplyProfile clear drift: %v", err)
	}
	if cleared.IdentityGuard.DriftAt != 0 {
		t.Fatalf("drift not cleared: %+v", cleared.IdentityGuard)
	}
}

func TestRecordIdentityDriftDegradedWhenBothWritesFail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origWrite := poolWriteFile
	origAux := poolAuxWriteFile
	t.Cleanup(func() {
		poolWriteFile = origWrite
		poolAuxWriteFile = origAux
		_ = pool.Close()
	})
	a := seedPoolAccount(t, pool, "a", "tok-a")
	healthy := seedPoolAccount(t, pool, "b", "tok-b")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	poolWriteFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	poolAuxWriteFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	if _, _, err := pool.RecordIdentityDrift(a.ID, []string{"uid"}, "mismatch"); err == nil {
		t.Fatal("expected persist error")
	}
	if _, err := pool.Select(SelectOptions{Site: "global", Model: "m"}); !errors.Is(err, ErrIdentityGuardDegraded) {
		t.Fatalf("auto select in degraded mode err=%v want ErrIdentityGuardDegraded", err)
	}
	// Explicit selection remains possible for an operator.
	if _, err := pool.Select(SelectOptions{AccountID: a.ID, Site: "global", Model: "m"}); err != nil {
		t.Fatalf("explicit selection failed: %v", err)
	}
	poolWriteFile = origWrite
	poolAuxWriteFile = origAux
	if err := pool.Flush(); err != nil {
		t.Fatalf("recovery Flush: %v", err)
	}
	if _, err := pool.Select(SelectOptions{Site: "global", Model: "m"}); err != nil {
		t.Fatalf("auto select after recovery: %v", err)
	}
	if sel, _ := pool.Select(SelectOptions{Site: "global", Model: "m"}); sel.Account.ID != healthy.ID {
		t.Fatalf("drifted account selected after recovery: %+v", sel.Account)
	}
}

func TestFlushLoopRetriesWithBackoffAfterRecovery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origWrite := poolWriteFile
	t.Cleanup(func() {
		poolWriteFile = origWrite
		_ = pool.Close()
	})
	a := seedPoolAccount(t, pool, "a", "tok-a")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	sel, err := pool.Select(SelectOptions{Site: "global", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}

	var fail atomic.Bool
	fail.Store(true)
	failed := make(chan struct{}, 1)
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path && fail.Load() {
			select {
			case failed <- struct{}{}:
			default:
			}
			return errors.New("temporary disk failure")
		}
		return origWrite(name, data, perm)
	}
	if err := pool.MarkResult(sel, true, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	select {
	case <-failed:
	case <-time.After(2 * time.Second):
		t.Fatal("background flush did not attempt write")
	}
	// Recover disk; no new Pool write call. Retry loop must self-heal.
	fail.Store(false)
	waitUntil(t, 5*time.Second, "automatic retry persist", func() bool {
		onDisk := readRawStoreFile(t, path)
		for _, acc := range onDisk.Accounts {
			if acc.ID == a.ID && acc.SuccessRequests == 1 {
				return true
			}
		}
		return false
	})
}

func TestCloseReturnsFirstErrorAndRejectsMutations(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origWrite := poolWriteFile
	t.Cleanup(func() { poolWriteFile = origWrite })
	a := seedPoolAccount(t, pool, "a", "tok-a")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	sel, err := pool.Select(SelectOptions{Site: "global", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			return errors.New("disk full")
		}
		return origWrite(name, data, perm)
	}
	if err := pool.MarkResult(sel, true, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	err1 := pool.Close()
	if err1 == nil {
		t.Fatal("Close must return the final flush error")
	}
	err2 := pool.Close()
	if err2 == nil || err2.Error() != err1.Error() {
		t.Fatalf("second Close=%v want first error %v", err2, err1)
	}
	if err := pool.MarkResult(sel, true, "", 0, 0); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("MarkResult after Close err=%v", err)
	}
	if _, err := pool.Delete(a.ID); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("Delete after Close err=%v", err)
	}
	if _, _, err := pool.UpdateAccount(a.ID, func(x Account) Account { return x }); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("UpdateAccount after Close err=%v", err)
	}
	if _, err := pool.Select(SelectOptions{Site: "global"}); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("Select after Close err=%v", err)
	}
	if _, err := pool.Read(); err != nil {
		t.Fatalf("Read after Close should still work: %v", err)
	}
}

func TestCorruptNullOrEmptyStoreFailsClosedAndKeepsBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	seed := NewPool(path)
	a := seedPoolAccount(t, seed, "a", "tok-a")
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	backup := backupPathFor(path)
	bak, err := os.ReadFile(backup)
	if err != nil {
		t.Fatalf("last-good backup missing after write: %v", err)
	}
	if len(bak) == 0 {
		t.Fatal("backup empty")
	}

	corrupt := []byte("{\"version\":1,\"accounts\":[{\"id\":\"a\"")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	p := NewPool(path)
	defer p.Close()
	if _, err := p.Read(); !errors.Is(err, ErrStoreCorrupt) {
		t.Fatalf("corrupt Read err=%v want ErrStoreCorrupt", err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(corrupt) {
		t.Fatal("fail-closed read modified the corrupt file")
	}
	if _, _, err := p.Upsert(CreateAccount(Account{Label: "x", Site: "global", BearerToken: "tok-x"})); !errors.Is(err, ErrStoreCorrupt) {
		t.Fatalf("Upsert on corrupt store err=%v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(corrupt) {
		t.Fatal("failed Upsert overwrote corrupt file")
	}
	// Recovery path: restore the independent last-good backup.
	if err := os.WriteFile(path, bak, 0o600); err != nil {
		t.Fatal(err)
	}
	recovered := NewPool(path)
	defer recovered.Close()
	store, err := recovered.Read()
	if err != nil {
		t.Fatalf("recovered Read: %v", err)
	}
	if !storeHasAccountID(store, a.ID) {
		t.Fatalf("backup did not recover account: %v", localAccountIDs(store))
	}

	bads := []string{
		"null",
		"{\"version\":1,\"provider\":\"codebuddy\",\"nextIndex\":0,\"accounts\":null}",
		"{\"version\":1,\"provider\":\"codebuddy\",\"nextIndex\":0}",
		"{\"version\":1,\"provider\":\"codebuddy\",\"nextIndex\":0,\"accounts\":[{\"id\":\"no-cred\",\"label\":\"x\",\"site\":\"global\"}]}",
	}
	for i, body := range bads {
		casePath := filepath.Join(t.TempDir(), "accounts.json")
		if err := os.WriteFile(casePath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		bp := NewPool(casePath)
		if _, err := bp.Read(); !errors.Is(err, ErrStoreCorrupt) {
			t.Fatalf("case %d Read err=%v want ErrStoreCorrupt", i, err)
		}
		// A background/flush attempt must not replace the original bytes.
		_ = bp.Flush()
		if got, _ := os.ReadFile(casePath); string(got) != body {
			t.Fatalf("case %d original file overwritten: %q", i, got)
		}
		_ = bp.Close()
	}
}

func TestFlushDoesNotOverwriteExternallyCorruptedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origWrite := poolWriteFile
	t.Cleanup(func() {
		poolWriteFile = origWrite
		_ = pool.Close()
	})
	a := seedPoolAccount(t, pool, "a", "tok-a")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	sel, err := pool.Select(SelectOptions{Site: "global", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	corrupt := []byte("{broken")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pool.MarkResult(sel, true, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := pool.Flush(); !errors.Is(err, ErrStoreCorrupt) {
		t.Fatalf("Flush over corrupt file err=%v want ErrStoreCorrupt", err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(corrupt) {
		t.Fatalf("corrupt file overwritten: %q", got)
	}
	if !storeHasAccountID(mustReadPool(t, pool), a.ID) {
		t.Fatal("account lost from memory")
	}
	// Restore valid file so cleanup Close does not report a stored error.
	_ = os.WriteFile(path, []byte("{\"version\":1,\"provider\":\"codebuddy\",\"nextIndex\":0,\"accounts\":[{\"id\":\"a\",\"provider\":\"codebuddy\",\"label\":\"a\",\"enabled\":true,\"site\":\"global\",\"bearerToken\":\"tok-a\",\"createdAt\":1,\"updatedAt\":1}]}"), 0o600)
}

func mustReadPool(t *testing.T, p *Pool) Store {
	t.Helper()
	store, err := p.Read()
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestApplyProfileNoopFetchedAtPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	uid := "11111111-2222-3333-4444-555555555555"
	pool := NewPool(path)
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	fresh := profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "n"}}
	if _, _, err := pool.ApplyProfile(acc.ID, fresh); err != nil {
		t.Fatal(err)
	}
	newer := fresh
	newer.FetchedAt = 20
	saved, _, err := pool.ApplyProfile(acc.ID, newer)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Profile == nil || saved.Profile.FetchedAt != 20 {
		t.Fatalf("in-memory fetchedAt=%v want 20", saved.Profile)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := NewPool(path)
	defer reopened.Close()
	store, err := reopened.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range store.Accounts {
		if a.ID == acc.ID {
			if a.Profile == nil || a.Profile.FetchedAt != 20 {
				t.Fatalf("restart rolled fetchedAt back: %+v", a.Profile)
			}
			return
		}
	}
	t.Fatal("account missing after restart")
}

func TestPoolAuxMarkerHelpersSerialized(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	const writers = 8
	ids := make([]string, writers)
	errs := make([]error, writers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		ids[i] = "acct-" + string(rune('a'+i))
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = pool.writeDriftMarkerEntry(ids[i], IdentityGuard{DriftAt: int64(i + 1), DriftFields: []string{"uid"}})
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writeDriftMarkerEntry(%s): %v", ids[i], err)
		}
	}
	drifts, err := readDriftMarker(pool.driftMarkerPath())
	if err != nil {
		t.Fatalf("drift marker invalid after concurrent writes: %v", err)
	}
	if len(drifts) != writers {
		t.Fatalf("drift marker has %d records, want %d: %+v", len(drifts), writers, drifts)
	}
	for i, id := range ids {
		guard, ok := drifts[id]
		if !ok {
			t.Fatalf("drift marker missing %s: %+v", id, drifts)
		}
		if guard.DriftAt != int64(i+1) {
			t.Fatalf("%s DriftAt=%d want %d", id, guard.DriftAt, i+1)
		}
		if len(guard.DriftFields) != 1 || guard.DriftFields[0] != "uid" {
			t.Fatalf("%s DriftFields=%v want [uid]", id, guard.DriftFields)
		}
	}
}

func TestPoolAuxMarkerWriteErrorReturned(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origAux := poolAuxWriteFile
	t.Cleanup(func() {
		poolAuxWriteFile = origAux
		_ = pool.Close()
	})
	sentinel := errors.New("injected drift marker write failure")
	poolAuxWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == pool.driftMarkerPath() {
			return sentinel
		}
		return origAux(name, data, perm)
	}
	if err := pool.writeDriftMarkerEntry("acct-a", IdentityGuard{DriftAt: 1, DriftFields: []string{"uid"}}); !errors.Is(err, sentinel) {
		t.Fatalf("writeDriftMarkerEntry err=%v want %v", err, sentinel)
	}
}
