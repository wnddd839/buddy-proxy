package accounts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestDeleteLastAccountWritesValidEmptyArrayStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origWarn := poolWarnf
	poolWarnf = func(string, ...any) {}
	t.Cleanup(func() { poolWarnf = origWarn })
	acc := seedPoolAccount(t, pool, "only", "tok-only")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Delete(acc.ID); err != nil {
		t.Fatalf("delete last account: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "\"accounts\":null") {
		t.Fatalf("empty store serialized accounts as null: %s", raw)
	}
	if !strings.Contains(string(raw), "\"accounts\":[]") {
		t.Fatalf("empty store missing empty accounts array: %s", raw)
	}
	if _, err := decodeStoreStrict(raw); err != nil {
		t.Fatalf("strict decode rejected empty store: %v (%s)", err, raw)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("close after delete last: %v", err)
	}

	reopened := NewPool(path)
	t.Cleanup(func() { _ = reopened.Close() })
	store, err := reopened.Read()
	if err != nil {
		t.Fatalf("reopen after deleting last account: %v", err)
	}
	if len(store.Accounts) != 0 {
		t.Fatalf("reopened accounts=%d want 0", len(store.Accounts))
	}

	if cloneStore(Store{}).Accounts == nil {
		t.Fatal("cloneStore(Store{}) returned nil accounts")
	}
	emptyJSON, err := json.Marshal(EmptyStore())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(emptyJSON), "\"accounts\":[]") {
		t.Fatalf("EmptyStore JSON = %s", emptyJSON)
	}

	writePath := filepath.Join(t.TempDir(), "accounts.json")
	writer := NewPool(writePath)
	t.Cleanup(func() { _ = writer.Close() })
	if _, err := writer.Write(Store{Version: 1, Provider: "codebuddy"}); err != nil {
		t.Fatalf("Write empty store: %v", err)
	}
	written, err := os.ReadFile(writePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(written), "\"accounts\":null") || !strings.Contains(string(written), "\"accounts\":[]") {
		t.Fatalf("Write empty store JSON = %s", written)
	}
	if _, err := decodeStoreStrict(written); err != nil {
		t.Fatalf("Write empty store not strict-decodable: %v", err)
	}
}

func TestApplyProfileNoopSidecarFailureFallsBackToDurableMainWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	uid := "11111111-2222-3333-4444-555555555555"
	pool := NewPool(path)
	origMain := poolWriteFile
	origAux := poolAuxWriteFile
	origWarn := poolWarnf
	t.Cleanup(func() {
		poolWriteFile = origMain
		poolAuxWriteFile = origAux
		poolWarnf = origWarn
	})
	poolWarnf = func(string, ...any) {}
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	base := profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "n"}}
	if _, _, err := pool.ApplyProfile(acc.ID, base); err != nil {
		t.Fatal(err)
	}
	var mainWrites, sidecarFailures int
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			mainWrites++
		}
		return origMain(name, data, perm)
	}
	poolAuxWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == pool.fetchedAtSidecarPath() {
			sidecarFailures++
			return errors.New("sidecar disk full")
		}
		return origAux(name, data, perm)
	}
	newer := base
	newer.FetchedAt = 20
	saved, _, err := pool.ApplyProfile(acc.ID, newer)
	if err != nil {
		t.Fatalf("ApplyProfile fallback: %v", err)
	}
	if saved.Profile == nil || saved.Profile.FetchedAt != 20 {
		t.Fatalf("saved FetchedAt=%v want 20", saved.Profile)
	}
	if sidecarFailures == 0 {
		t.Fatal("sidecar failure was not exercised")
	}
	if mainWrites != 1 {
		t.Fatalf("fallback main writes=%d want 1", mainWrites)
	}
	rawMain, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawMain), "\"fetchedAt\":20") {
		t.Fatalf("fallback did not persist fetchedAt in main: %s", rawMain)
	}
	poolWriteFile = origMain
	poolAuxWriteFile = origAux
	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened := NewPool(path)
	t.Cleanup(func() { _ = reopened.Close() })
	store, err := reopened.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range store.Accounts {
		if a.ID == acc.ID {
			if a.Profile == nil || a.Profile.FetchedAt != 20 {
				t.Fatalf("restart rolled FetchedAt back: %+v", a.Profile)
			}
			return
		}
	}
	t.Fatal("account missing after restart")
}

func TestApplyProfileNoopSidecarAndMainFailureRollsBack(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	uid := "11111111-2222-3333-4444-555555555555"
	pool := NewPool(path)
	origMain := poolWriteFile
	origAux := poolAuxWriteFile
	origWarn := poolWarnf
	t.Cleanup(func() {
		poolWriteFile = origMain
		poolAuxWriteFile = origAux
		poolWarnf = origWarn
		_ = pool.Close()
	})
	poolWarnf = func(string, ...any) {}
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	base := profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "n"}}
	if _, _, err := pool.ApplyProfile(acc.ID, base); err != nil {
		t.Fatal(err)
	}
	var fail atomic.Bool
	fail.Store(true)
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path && fail.Load() {
			return errors.New("main disk full")
		}
		return origMain(name, data, perm)
	}
	poolAuxWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == pool.fetchedAtSidecarPath() && fail.Load() {
			return errors.New("sidecar disk full")
		}
		return origAux(name, data, perm)
	}
	newer := base
	newer.FetchedAt = 20
	if _, _, err := pool.ApplyProfile(acc.ID, newer); err == nil {
		t.Fatal("expected error when both sidecar and main writes fail")
	}
	store, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range store.Accounts {
		if a.ID == acc.ID {
			if a.Profile == nil || a.Profile.FetchedAt != 10 {
				t.Fatalf("in-memory FetchedAt advanced after both writes failed: %+v", a.Profile)
			}
		}
	}
	fail.Store(false)
	if err := pool.Flush(); err != nil {
		t.Fatalf("Flush after recovery: %v", err)
	}
	rawMain, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawMain), "\"fetchedAt\":20") {
		t.Fatalf("failed fallback wrote advanced fetchedAt: %s", rawMain)
	}
}

func TestFetchedAtSidecarCleanedAfterMainWriteFoldsOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	uid := "11111111-2222-3333-4444-555555555555"
	pool := NewPool(path)
	origWarn := poolWarnf
	poolWarnf = func(string, ...any) {}
	t.Cleanup(func() {
		poolWarnf = origWarn
		_ = pool.Close()
	})
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	base := profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "n"}}
	if _, _, err := pool.ApplyProfile(acc.ID, base); err != nil {
		t.Fatal(err)
	}
	newer := base
	newer.FetchedAt = 20
	if _, _, err := pool.ApplyProfile(acc.ID, newer); err != nil {
		t.Fatal(err)
	}
	sidecar := pool.fetchedAtSidecarPath()
	if _, err := os.Stat(sidecar); err != nil {
		t.Fatalf("sidecar missing after no-op refresh: %v", err)
	}
	if _, _, err := pool.UpdateAccount(acc.ID, func(a Account) Account { a.SuccessRequests++; return a }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sidecar); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("folded fetched-at sidecar was not cleaned up: err=%v", err)
	}
	rawMain, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawMain), "\"fetchedAt\":20") {
		t.Fatalf("main write did not fold fetchedAt: %s", rawMain)
	}
}

func TestPoolBackupRotationEnforces0600AndCopyFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	seed := NewPool(path)
	origLink := poolLinkFile
	origWarn := poolWarnf
	t.Cleanup(func() {
		poolLinkFile = origLink
		poolWarnf = origWarn
	})
	poolWarnf = func(string, ...any) {}
	acc := seedPoolAccount(t, seed, "one", "tok-one")
	if err := seed.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(backupPathFor(path), 0o644); err != nil {
		t.Fatal(err)
	}

	pool := NewPool(path)
	t.Cleanup(func() { _ = pool.Close() })
	if _, err := pool.Read(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pool.UpdateAccount(acc.ID, func(a Account) Account { a.SuccessRequests = 1; return a }); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, backupPathFor(path)} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode=%o want 600", p, info.Mode().Perm())
		}
	}
	mainInfo, _ := os.Stat(path)
	bakInfo, _ := os.Stat(backupPathFor(path))
	if os.SameFile(mainInfo, bakInfo) {
		t.Fatal("backup shares inode with main after rotation")
	}

	poolLinkFile = func(string, string) error { return errors.New("hard links unsupported") }
	if _, _, err := pool.UpdateAccount(acc.ID, func(a Account) Account { a.SuccessRequests = 2; return a }); err != nil {
		t.Fatalf("copy fallback update: %v", err)
	}
	rawMain, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawMain), "\"successRequests\":2") {
		t.Fatalf("main missing update after copy fallback: %s", rawMain)
	}
	rawBak, err := os.ReadFile(backupPathFor(path))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawBak), "\"successRequests\":1") {
		t.Fatalf("copy fallback backup did not hold previous version: %s", rawBak)
	}
	mainInfo, _ = os.Stat(path)
	bakInfo, _ = os.Stat(backupPathFor(path))
	if os.SameFile(mainInfo, bakInfo) {
		t.Fatal("copy fallback backup shares inode with main")
	}
	if info, _ := os.Stat(backupPathFor(path)); info.Mode().Perm() != 0o600 {
		t.Fatalf("copy fallback backup mode=%o want 600", info.Mode().Perm())
	}
	poolLinkFile = origLink
}

func TestCorruptDriftMarkerDuringRuntimeDegradesAutoSelect(t *testing.T) {
	origWarn := poolWarnf
	poolWarnf = func(string, ...any) {}
	t.Cleanup(func() { poolWarnf = origWarn })

	t.Run("write path", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "accounts.json")
		pool := NewPool(path)
		t.Cleanup(func() { _ = pool.Close() })
		a := seedPoolAccount(t, pool, "a", "tok-a")
		_ = seedPoolAccount(t, pool, "b", "tok-b")
		if err := pool.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pool.driftMarkerPath(), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := pool.RecordIdentityDrift(a.ID, []string{"uid"}, "uid mismatch"); err != nil {
			t.Fatalf("RecordIdentityDrift: %v", err)
		}
		if _, err := os.Stat(pool.driftMarkerPath() + ".corrupt"); err != nil {
			t.Fatalf("corrupt drift marker not quarantined: %v", err)
		}
		if _, err := pool.Select(SelectOptions{Site: "global", Model: "m"}); !errors.Is(err, ErrIdentityGuardDegraded) {
			t.Fatalf("auto select err=%v want ErrIdentityGuardDegraded", err)
		}
	})

	t.Run("reconcile path", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "accounts.json")
		pool := NewPool(path)
		t.Cleanup(func() { _ = pool.Close() })
		a := seedPoolAccount(t, pool, "a", "tok-a")
		_ = seedPoolAccount(t, pool, "b", "tok-b")
		if err := pool.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pool.driftMarkerPath(), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := pool.UpdateAccount(a.ID, func(acc Account) Account { acc.Label = "managed"; return acc }); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(pool.driftMarkerPath() + ".corrupt"); err != nil {
			t.Fatalf("corrupt drift marker not quarantined: %v", err)
		}
		if _, err := pool.Select(SelectOptions{Site: "global", Model: "m"}); !errors.Is(err, ErrIdentityGuardDegraded) {
			t.Fatalf("auto select err=%v want ErrIdentityGuardDegraded", err)
		}
	})
}
