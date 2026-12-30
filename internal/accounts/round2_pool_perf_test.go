package accounts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

func TestPoolBackupRotationO1AndIndependent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origMain := poolWriteFile
	origAux := poolAuxWriteFile
	origWarn := poolWarnf
	t.Cleanup(func() {
		_ = pool.Close()
		poolWriteFile = origMain
		poolAuxWriteFile = origAux
		poolWarnf = origWarn
	})
	var mainWrites, mainBytes, bakWrites, bakBytes int
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			mainWrites++
			mainBytes += len(data)
		}
		return origMain(name, data, perm)
	}
	poolAuxWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == backupPathFor(path) {
			bakWrites++
			bakBytes += len(data)
		}
		return origAux(name, data, perm)
	}
	poolWarnf = func(string, ...any) {}

	acc, _, err := pool.Upsert(CreateAccount(Account{Label: "one", Site: "global", BearerToken: "token-one"}))
	if err != nil {
		t.Fatal(err)
	}
	// First write may copy the initial payload once to create .bak.
	if mainWrites != 1 || bakWrites != 1 || bakBytes != mainBytes {
		t.Fatalf("first write mainWrites=%d {%d bytes} bakWrites=%d {%d bytes}", mainWrites, mainBytes, bakWrites, bakBytes)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	fileSize := info.Size()

	mainWrites, mainBytes, bakWrites, bakBytes = 0, 0, 0, 0
	for i := 0; i < 5; i++ {
		acc, _, err = pool.UpdateAccount(acc.ID, func(a Account) Account { a.SuccessRequests++; return a })
		if err != nil {
			t.Fatal(err)
		}
	}
	if mainWrites != 5 || bakWrites != 0 {
		t.Fatalf("steady-state writes: main=%d backup=%d want main=5 backup=0", mainWrites, bakWrites)
	}
	if mainBytes != int(fileSize)*5 {
		t.Fatalf("main bytes=%d want %d (1x file per update)", mainBytes, int(fileSize)*5)
	}
	mainInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	bakInfo, err := os.Stat(backupPathFor(path))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(mainInfo, bakInfo) {
		t.Fatal("backup must be an independent inode")
	}
	if wrong, _ := os.ReadFile(backupPathFor(path)); !strings.Contains(string(wrong), `"successRequests":4`) {
		t.Fatalf("backup should hold the previous version, got %s", wrong)
	}
	if cur, _ := os.ReadFile(path); !strings.Contains(string(cur), `"successRequests":5`) {
		t.Fatalf("main should hold the latest version, got %s", cur)
	}

	// Loading must not rewrite an existing backup.
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	bakWrites = 0
	reopened := NewPool(path)
	if _, err := reopened.Read(); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if bakWrites != 0 {
		t.Fatalf("load rewrote backup %d times", bakWrites)
	}

	// A backup failure must not fail the main write (steady-state link path).
	pool = NewPool(path)
	acc2, err := pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	tmpDir := backupPathFor(path) + ".tmp"
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "blocker"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)
	if _, _, err := pool.UpdateAccount(acc2.Accounts[0].ID, func(a Account) Account { a.SuccessRequests++; return a }); err != nil {
		t.Fatalf("backup failure affected main write: %v", err)
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), `"successRequests":6`) {
		t.Fatalf("main update lost after backup failure: %s", raw)
	}
}

func TestApplyProfileNoopUsesFetchedAtSidecar(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	uid := "11111111-2222-3333-4444-555555555555"
	pool := NewPool(path)
	origMain := poolWriteFile
	origAux := poolAuxWriteFile
	origWarn := poolWarnf
	var mainWrites, sidecarWrites int
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			mainWrites++
		}
		return origMain(name, data, perm)
	}
	poolAuxWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == pool.fetchedAtSidecarPath() {
			sidecarWrites++
		}
		return origAux(name, data, perm)
	}
	poolWarnf = func(string, ...any) {}
	t.Cleanup(func() {
		_ = pool.Close()
		poolWriteFile = origMain
		poolAuxWriteFile = origAux
		poolWarnf = origWarn
	})
	acc, _, err := pool.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	base := profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "n"}}
	if _, _, err := pool.ApplyProfile(acc.ID, base); err != nil {
		t.Fatal(err)
	}
	mainWrites, sidecarWrites = 0, 0
	newer := base
	newer.FetchedAt = 20
	saved, _, err := pool.ApplyProfile(acc.ID, newer)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Profile == nil || saved.Profile.FetchedAt != 20 {
		t.Fatalf("in-memory fetchedAt=%v want 20", saved.Profile)
	}
	if mainWrites != 0 {
		t.Fatalf("no-op refresh rewrote accounts.json %d times", mainWrites)
	}
	if sidecarWrites != 1 {
		t.Fatalf("no-op refresh sidecar writes=%d want 1", sidecarWrites)
	}
	rawSidecar, err := os.ReadFile(pool.fetchedAtSidecarPath())
	if err != nil {
		t.Fatal(err)
	}
	var sidecar map[string]int64
	if err := json.Unmarshal(rawSidecar, &sidecar); err != nil || sidecar[acc.ID] != 20 {
		t.Fatalf("sidecar=%s err=%v", rawSidecar, err)
	}
	if rawMain, _ := os.ReadFile(path); !strings.Contains(string(rawMain), `"fetchedAt":10`) {
		t.Fatalf("main should not be rewritten on no-op: %s", rawMain)
	}
	// Repeating the same timestamp is a true no-op (no sidecar write).
	sidecarWrites = 0
	if _, _, err := pool.ApplyProfile(acc.ID, newer); err != nil {
		t.Fatal(err)
	}
	if sidecarWrites != 0 {
		t.Fatalf("unchanged FetchedAt wrote sidecar %d times", sidecarWrites)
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
				t.Fatalf("restart lost sidecar fetchedAt: %+v", a.Profile)
			}
			return
		}
	}
	t.Fatal("account missing after restart")
}

func TestFetchedAtSidecarCorruptIsQuarantined(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	uid := "11111111-2222-3333-4444-555555555555"
	seed := NewPool(path)
	acc, _, err := seed.Upsert(CreateAccount(Account{Site: "global", BearerToken: "tok", AuthStatus: AuthStatus{UserID: uid}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := seed.ApplyProfile(acc.ID, profile.Profile{FetchedAt: 10, Identity: profile.Identity{UID: uid, Nickname: "n"}}); err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	sidecarPath := path + fetchedAtSidecarSuffix
	if err := os.WriteFile(sidecarPath, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	origWarn := poolWarnf
	poolWarnf = func(string, ...any) {}
	t.Cleanup(func() { poolWarnf = origWarn })
	pool := NewPool(path)
	defer pool.Close()
	store, err := pool.Read()
	if err != nil {
		t.Fatalf("corrupt fetched-at sidecar blocked pool: %v", err)
	}
	if len(store.Accounts) != 1 || store.Accounts[0].Profile == nil || store.Accounts[0].Profile.FetchedAt != 10 {
		t.Fatalf("unexpected store after sidecar quarantine: %+v", store.Accounts)
	}
	if _, err := os.Stat(sidecarPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt sidecar still at original path: %v", err)
	}
	if _, err := os.Stat(sidecarPath + ".corrupt"); err != nil {
		t.Fatalf("corrupt sidecar not quarantined: %v", err)
	}
	if _, err := pool.Select(SelectOptions{Site: "global", Model: "m"}); err != nil {
		t.Fatalf("auto select blocked by fetched-at sidecar: %v", err)
	}
}

func TestMaskAndRedactPIIFastPathAllocs(t *testing.T) {
	plain := []string{"正常昵称", "acc-0", "nick-0", "2024-01-01", "11111111-2222-3333-4444-555555555555", "Profile Name", "研发部 / 平台"}
	for _, s := range plain {
		if got := testing.AllocsPerRun(100, func() { _ = MaskPIIIdentifier(s) }); got != 0 {
			t.Errorf("MaskPIIIdentifier(%q) allocs=%v want 0", s, got)
		}
		if got := testing.AllocsPerRun(100, func() { _ = IsPIIIdentifier(s) }); got != 0 {
			t.Errorf("IsPIIIdentifier(%q) allocs=%v want 0", s, got)
		}
		if got := testing.AllocsPerRun(100, func() { _ = RedactPII(s) }); got != 0 {
			t.Errorf("RedactPII(%q) allocs=%v want 0", s, got)
		}
		if IsPIIIdentifier(s) || MaskPIIIdentifier(s) != s || RedactPII(s) != s {
			t.Errorf("fast path changed non-PII %q", s)
		}
	}
	// Full-width and embedded shapes must still be detected/masked.
	for _, s := range []string{"联络：ａｌｉｃｅ＠ｅｘａｍｐｌｅ．ｃｏｍ", "张三 13800138000", "tel: +86 138-0013-8000", "work · audit.label@example.invalid"} {
		if !IsPIIIdentifier(s) {
			t.Errorf("IsPIIIdentifier(%q)=false", s)
		}
		if masked := MaskPIIIdentifier(s); masked == s || IsPIIIdentifier(masked) {
			t.Errorf("MaskPIIIdentifier(%q)=%q not idempotent", s, masked)
		}
	}
}

func TestNormalizeAccountPersonalEnterpriseVariantsClearTenantAndDepartment(t *testing.T) {
	personal := []string{"personal", " PERSONAL ", "personal\u200b", "per\u200bsonal", "personal\u0000", "ＰＥＲＳＯＮＡＬ", "ｐｅｒｓｏｎａｌ", "personal　", "　personal\u200b\u0000", "personal\n", "per sonal"}
	for _, variant := range personal {
		acc := NormalizeAccount(Account{
			Label: "a", Site: "global", BearerToken: "tok",
			EnterpriseID: variant, TenantID: "tenant-9", DepartmentFullName: "研发部",
		}, 1000)
		if acc.EnterpriseID != "" || acc.TenantID != "" || acc.DepartmentFullName != "" {
			t.Errorf("personal variant %q left enterprise=%q tenant=%q dept=%q", variant, acc.EnterpriseID, acc.TenantID, acc.DepartmentFullName)
		}
	}
	corp := NormalizeAccount(Account{Label: "a", Site: "global", BearerToken: "tok", EnterpriseID: " personal-corp ", TenantID: "tenant-9", DepartmentFullName: "研发部"}, 1000)
	if corp.EnterpriseID != "personal-corp" || corp.TenantID != "tenant-9" || corp.DepartmentFullName != "研发部" {
		t.Fatalf("non-personal enterprise altered: %+v", corp)
	}
	corpNoTenant := NormalizeAccount(Account{Label: "a", Site: "global", BearerToken: "tok", EnterpriseID: "ent-1"}, 1000)
	if corpNoTenant.EnterpriseID != "ent-1" || corpNoTenant.TenantID != "ent-1" {
		t.Fatalf("non-personal tenant default broken: %+v", corpNoTenant)
	}
}

func TestSanitizeProfileIdentityFieldsLegacyPII(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	acc := CreateAccount(Account{
		ID: "legacy-profile", Label: "legacy", Site: "global", BearerToken: "tok",
		AuthStatus: AuthStatus{UserID: uid},
	})
	// Assign the raw profile after CreateAccount normalizes, emulating a
	// directly injected/legacy profile that bypassed profile-layer filtering.
	acc.Profile = &profile.Profile{
		FetchedAt: 1,
		Identity: profile.Identity{
			UID: uid, Nickname: "bob@example.com",
			DisplayName:        "Alice <alice@example.com>",
			EnterpriseUserName: "13800138000",
		},
		Identities: []profile.Identity{{
			UID: uid, Nickname: "work · audit.label@example.invalid",
			DisplayName:        "张三 13800138000",
			EnterpriseUserName: "ｂｏｂ＠ｅｘａｍｐｌｅ．ｃｏｍ",
		}},
	}
	cleaned, fields, _ := SanitizeAccountIdentities(acc)
	if len(fields) == 0 {
		t.Fatal("no fields sanitized")
	}
	raw, _ := json.Marshal(cleaned.Profile)
	for _, forbidden := range []string{"bob@example.com", "alice@example.com", "13800138000", "audit.label@example.invalid", "ｂｏｂ＠", "ａｌｉｃｅ＠"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("profile still leaked %q: %s", forbidden, raw)
		}
	}
	if _, again, _ := SanitizeAccountIdentities(cleaned); len(again) != 0 {
		t.Fatalf("profile sanitize not idempotent: %v", again)
	}
}

func TestRecordIdentityDriftRedactsLastErrorInMarkerAndStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origWrite := poolWriteFile
	origWarn := poolWarnf
	var fail atomic.Bool
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path && fail.Load() {
			return errors.New("ENOSPC")
		}
		return origWrite(name, data, perm)
	}
	poolWarnf = func(string, ...any) {}
	t.Cleanup(func() {
		_ = pool.Close()
		poolWriteFile = origWrite
		poolWarnf = origWarn
	})
	acc := seedPoolAccount(t, pool, "a", "tok-a")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	rawErr := "identity mismatch at alice@example.com / 13800138000"
	if _, _, err := pool.RecordIdentityDrift(acc.ID, []string{"uid"}, rawErr); err == nil {
		t.Fatal("expected main persist failure")
	}
	markerRaw, err := os.ReadFile(pool.driftMarkerPath())
	if err != nil {
		t.Fatalf("drift marker missing: %v", err)
	}
	for _, forbidden := range []string{"alice@example.com", "13800138000"} {
		if strings.Contains(string(markerRaw), forbidden) {
			t.Fatalf("drift marker leaked %q: %s", forbidden, markerRaw)
		}
	}
	drifts, err := readDriftMarker(pool.driftMarkerPath())
	if err != nil {
		t.Fatal(err)
	}
	if guard := drifts[acc.ID]; guard.LastError == "" || strings.Contains(guard.LastError, "alice@example.com") || strings.Contains(guard.LastError, "13800138000") {
		t.Fatalf("drift marker guard LastError=%q", guard.LastError)
	}
	fail.Store(false)
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	rawMain, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"alice@example.com", "13800138000"} {
		if strings.Contains(string(rawMain), forbidden) {
			t.Fatalf("accounts.json leaked drift LastError %q: %s", forbidden, rawMain)
		}
	}
	// MarkResult LastError also redacts full-width/embedded substrings before persist.
	sel, err := pool.Select(SelectOptions{Site: "global", Model: "m", AccountID: acc.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.MarkResult(sel, false, "upstream: ａｌｉｃｅ＠ｅｘａｍｐｌｅ．ｃｏｍ / +86 138-0013-8000", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	rawMain, _ = os.ReadFile(path)
	for _, forbidden := range []string{"ａｌｉｃｅ＠", "alice@example.com", "13800138000", "138-0013-8000"} {
		if strings.Contains(string(rawMain), forbidden) {
			t.Fatalf("accounts.json leaked MarkResult PII %q: %s", forbidden, rawMain)
		}
	}
}

func TestCorruptDeletedMarkerQuarantinesAndDisablesMerge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	seed := NewPool(path)
	a := seedPoolAccount(t, seed, "a", "tok-a")
	_ = seedPoolAccount(t, seed, "b", "tok-b")
	if err := seed.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	marker := path + deletedMarkerSuffix
	if err := os.WriteFile(marker, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	origWarn := poolWarnf
	poolWarnf = func(string, ...any) {}
	t.Cleanup(func() { poolWarnf = origWarn })
	pool := NewPool(path)
	defer pool.Close()
	store, err := pool.Read()
	if err != nil {
		t.Fatalf("corrupt deletion marker blocked Read: %v", err)
	}
	if len(store.Accounts) != 2 {
		t.Fatalf("accounts=%d want 2", len(store.Accounts))
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt deletion marker still present: %v", err)
	}
	if _, err := os.Stat(marker + ".corrupt"); err != nil {
		t.Fatalf("corrupt deletion marker not quarantined: %v", err)
	}
	if !pool.mergeDisabled {
		t.Fatal("merge not disabled after corrupt deletion marker")
	}
	external := CreateAccount(Account{ID: "external-c", Label: "external-c", Site: "global", BearerToken: "tok-c"})
	disk := readRawStoreFile(t, path)
	disk.Accounts = append(disk.Accounts, external)
	payload, err := json.Marshal(disk)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(payload, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	sel, err := pool.Select(SelectOptions{Site: "global", Model: "m"})
	if err != nil || sel.Account.ID != a.ID {
		t.Fatalf("auto select=%+v err=%v", sel.Account, err)
	}
	if err := pool.MarkResult(sel, true, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	disk = readRawStoreFile(t, path)
	if storeHasAccountID(disk, "external-c") {
		t.Fatal("merge resurrected/absorbed external account while deletion marker degraded")
	}
	if !storeHasAccountID(disk, a.ID) {
		t.Fatal("existing account lost after degraded flush")
	}
}

func TestCorruptDriftMarkerQuarantinesAndAutoSelectDegraded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	seed := NewPool(path)
	a := seedPoolAccount(t, seed, "a", "tok-a")
	b := seedPoolAccount(t, seed, "b", "tok-b")
	if err := seed.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	marker := path + driftMarkerSuffix
	if err := os.WriteFile(marker, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	origWarn := poolWarnf
	poolWarnf = func(string, ...any) {}
	t.Cleanup(func() { poolWarnf = origWarn })
	pool := NewPool(path)
	defer pool.Close()
	store, err := pool.Read()
	if err != nil {
		t.Fatalf("corrupt drift marker blocked Read: %v", err)
	}
	if len(store.Accounts) != 2 {
		t.Fatalf("accounts=%d want 2", len(store.Accounts))
	}
	if _, err := os.Stat(marker + ".corrupt"); err != nil {
		t.Fatalf("corrupt drift marker not quarantined: %v", err)
	}
	if _, err := pool.Select(SelectOptions{Site: "global", Model: "m"}); !errors.Is(err, ErrIdentityGuardDegraded) {
		t.Fatalf("auto select err=%v want ErrIdentityGuardDegraded", err)
	}
	if _, err := pool.Select(SelectOptions{AccountID: a.ID, Site: "global", Model: "m"}); err != nil {
		t.Fatalf("explicit select failed: %v", err)
	}
	// Management operations stay usable and must not silently re-enable auto select.
	if _, _, err := pool.UpdateAccount(b.ID, func(acc Account) Account { acc.Label = "managed"; return acc }); err != nil {
		t.Fatalf("management update failed: %v", err)
	}
	if _, err := pool.Select(SelectOptions{Site: "global", Model: "m"}); !errors.Is(err, ErrIdentityGuardDegraded) {
		t.Fatalf("auto select recovered without resolving corrupt drift marker: %v", err)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	// Restart after quarantine is the recovery path.
	reopened := NewPool(path)
	defer reopened.Close()
	if _, err := reopened.Select(SelectOptions{Site: "global", Model: "m"}); err != nil {
		t.Fatalf("auto select after restart: %v", err)
	}
}

func TestFlushLoopRetriesDeletedMarkerBeforeMainRecovery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origMain := poolWriteFile
	origAux := poolAuxWriteFile
	origWarn := poolWarnf
	t.Cleanup(func() {
		_ = pool.Close()
		poolWriteFile = origMain
		poolAuxWriteFile = origAux
		poolWarnf = origWarn
	})
	poolWarnf = func(string, ...any) {}
	a := seedPoolAccount(t, pool, "a", "tok-a")
	_ = seedPoolAccount(t, pool, "b", "tok-b")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	var mainFail, auxFail atomic.Bool
	mainFail.Store(true)
	auxFail.Store(true)
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path && mainFail.Load() {
			return errors.New("ENOSPC")
		}
		return origMain(name, data, perm)
	}
	poolAuxWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == pool.deletedMarkerPath() && auxFail.Load() {
			return errors.New("aux full")
		}
		return origAux(name, data, perm)
	}
	if _, err := pool.Delete(a.ID); err == nil {
		t.Fatal("expected Delete persist failure")
	}
	auxFail.Store(false)
	// Main still failing: the retry loop must still persist the tombstone marker.
	waitUntil(t, 5*time.Second, "deletion marker retry", func() bool {
		ids, err := readDeletedMarker(pool.deletedMarkerPath())
		if err != nil {
			return false
		}
		for _, id := range ids {
			if id == a.ID {
				return true
			}
		}
		return false
	})
	mainFail.Store(false)
	waitUntil(t, 5*time.Second, "main recovery after marker retry", func() bool {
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

func TestFlushLoopRetriesDriftMarkerBeforeMainRecovery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	pool := NewPool(path)
	origMain := poolWriteFile
	origAux := poolAuxWriteFile
	origWarn := poolWarnf
	t.Cleanup(func() {
		_ = pool.Close()
		poolWriteFile = origMain
		poolAuxWriteFile = origAux
		poolWarnf = origWarn
	})
	poolWarnf = func(string, ...any) {}
	acc := seedPoolAccount(t, pool, "a", "tok-a")
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	var mainFail, auxFail atomic.Bool
	mainFail.Store(true)
	auxFail.Store(true)
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path && mainFail.Load() {
			return errors.New("ENOSPC")
		}
		return origMain(name, data, perm)
	}
	poolAuxWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == pool.driftMarkerPath() && auxFail.Load() {
			return errors.New("aux full")
		}
		return origAux(name, data, perm)
	}
	if _, _, err := pool.RecordIdentityDrift(acc.ID, []string{"uid"}, "mismatch alice@example.com 13800138000"); err == nil {
		t.Fatal("expected persist failure")
	}
	auxFail.Store(false)
	waitUntil(t, 5*time.Second, "drift marker retry", func() bool {
		drifts, err := readDriftMarker(pool.driftMarkerPath())
		if err != nil {
			return false
		}
		_, ok := drifts[acc.ID]
		return ok
	})
	mainFail.Store(false)
	waitUntil(t, 5*time.Second, "main drift recovery", func() bool {
		onDisk := readRawStoreFile(t, path)
		for _, got := range onDisk.Accounts {
			if got.ID == acc.ID && got.IdentityGuard.DriftAt > 0 {
				return true
			}
		}
		return false
	})
}

func TestPoolWriteEnsureLoadedTombstonesPreexistingAccounts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.json")
	seed := NewPool(path)
	a := seedPoolAccount(t, seed, "a", "tok-a")
	if err := seed.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	pool := NewPool(path)
	origWrite := poolWriteFile
	origWarn := poolWarnf
	poolWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if name == path {
			return errors.New("ENOSPC")
		}
		return origWrite(name, data, perm)
	}
	poolWarnf = func(string, ...any) {}
	t.Cleanup(func() {
		_ = pool.Close()
		poolWriteFile = origWrite
		poolWarnf = origWarn
	})
	b := CreateAccount(Account{Label: "b", Site: "global", BearerToken: "tok-b"})
	if _, err := pool.Write(Store{Version: 1, Provider: "codebuddy", Accounts: []Account{b}}); err == nil {
		t.Fatal("expected Write persist failure")
	}
	if _, ok := pool.deletedIDs[a.ID]; !ok {
		t.Fatal("Write did not ensureLoaded/tombstone pre-existing account")
	}
	poolWriteFile = origWrite
	if err := pool.Flush(); err != nil {
		t.Fatal(err)
	}
	disk := readRawStoreFile(t, path)
	if storeHasAccountID(disk, a.ID) {
		t.Fatal("pre-existing account resurrected after Write failure + Flush")
	}
	if !storeHasAccountID(disk, b.ID) {
		t.Fatal("new account missing after recovery")
	}
}
