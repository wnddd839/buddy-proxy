package accounts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/atomicwrite"
)

var (
	// ErrStoreCorrupt reports that accounts.json exists but cannot be safely
	// interpreted (invalid JSON, null/missing accounts, or every account lost
	// its credentials). The pool fails closed instead of overwriting it.
	ErrStoreCorrupt = errors.New("accounts store is corrupt or empty")
	// ErrPoolClosed is returned by mutating operations after Close.
	ErrPoolClosed = errors.New("account pool is closed")
	// ErrIdentityGuardDegraded reports that a durable identity-drift safety
	// record could not be persisted, so automatic selection is refused.
	ErrIdentityGuardDegraded = errors.New("account pool identity guard degraded")
)

// poolAuxWriteFile writes auxiliary safety/backup files (identity drift marker,
// deletion tombstone, backup fallback). It is separate from poolWriteFile so
// tests can inject main-file faults while the small safety marker still lands,
// mirroring a target-file-specific failure.
var poolAuxWriteFile = atomicwrite.Write

// poolLinkFile is indirected so tests can exercise the copy fallback used on
// filesystems without hard-link support.
var poolLinkFile = os.Link

// poolWarnf surfaces sidecar degradation without failing the pool. Tests may
// override it to silence or assert warnings.
var poolWarnf = func(format string, args ...any) { log.Printf(format, args...) }

const (
	driftMarkerSuffix      = ".identity-drift.json"
	deletedMarkerSuffix    = ".deleted.json"
	fetchedAtSidecarSuffix = ".fetched-at.json"
)

type driftMarkerFile struct {
	Version  int                 `json:"version"`
	Accounts []driftMarkerRecord `json:"accounts"`
}

type driftMarkerRecord struct {
	ID    string        `json:"id"`
	Guard IdentityGuard `json:"guard"`
}

type deletedMarkerFile struct {
	Version int      `json:"version"`
	IDs     []string `json:"ids"`
}

// decodeStoreStrict validates the raw accounts.json shape before NormalizeStore
// can silently discard data. Explicit {"accounts":[]} remains a valid empty
// store; null/accounts:null/missing accounts and a non-empty raw array that
// normalizes to zero accounts are rejected.
func decodeStoreStrict(data []byte) (Store, error) {
	trim := bytes.TrimSpace(data)
	if len(trim) == 0 {
		return Store{}, errors.New("empty file")
	}
	if trim[0] != '{' {
		return Store{}, errors.New("top-level value is not an object")
	}
	var shape struct {
		Version   int             `json:"version"`
		Provider  string          `json:"provider"`
		NextIndex int             `json:"nextIndex"`
		Accounts  json.RawMessage `json:"accounts"`
	}
	if err := json.Unmarshal(trim, &shape); err != nil {
		return Store{}, err
	}
	rawAccounts := bytes.TrimSpace(shape.Accounts)
	if len(rawAccounts) == 0 || bytes.Equal(rawAccounts, []byte("null")) || rawAccounts[0] != '[' {
		return Store{}, errors.New("missing, null or non-array accounts")
	}
	var accounts []Account
	if err := json.Unmarshal(rawAccounts, &accounts); err != nil {
		return Store{}, err
	}
	store := NormalizeStore(Store{
		Version:   shape.Version,
		Provider:  shape.Provider,
		NextIndex: shape.NextIndex,
		Accounts:  accounts,
	})
	if len(accounts) > 0 && len(store.Accounts) == 0 {
		return Store{}, errors.New("all accounts are missing credentials")
	}
	return store, nil
}

func backupPathFor(path string) string { return path + ".bak" }

// ensurePoolBackup creates an independent last-good copy only when none exists
// yet (legacy stores or the very first write). Existing backups are never
// rewritten on load, so a read path performs no full-file backup writes.
func ensurePoolBackup(main string, data []byte) {
	if main == "" || len(data) == 0 {
		return
	}
	bak := backupPathFor(main)
	if _, err := os.Stat(bak); err == nil {
		ensureBackupPerm(bak)
		return
	}
	if err := poolAuxWriteFile(bak, data, 0o600); err != nil {
		poolWarnf("accounts: create initial backup %s failed: %v", bak, err)
		return
	}
	ensureBackupPerm(bak)
}

// ensureBackupPerm keeps rotated backups private even when the previous main
// file was created by an older build with a wider mode (for example 0644).
func ensureBackupPerm(path string) {
	if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		poolWarnf("accounts: chmod backup %s failed: %v", path, err)
	}
}

// poolBackupRotation implements O(1) backup rotation: hard-link the old main
// inode to <bak>.tmp before the main rename, then atomically rename the link
// over <bak> after the main write succeeds. The backup gets the old version as
// an independent inode; no payload bytes are copied on steady-state writes.
type poolBackupRotation struct {
	bak        string
	tmp        string
	linked     bool
	copied     bool
	firstWrite bool
}

func beginPoolBackupRotation(main string) poolBackupRotation {
	if main == "" {
		return poolBackupRotation{}
	}
	bak := backupPathFor(main)
	if _, err := os.Stat(main); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return poolBackupRotation{bak: bak, firstWrite: true}
		}
		poolWarnf("accounts: stat main for backup rotation %s failed: %v", main, err)
		return poolBackupRotation{bak: bak}
	}
	tmp := bak + ".tmp"
	_ = os.Remove(tmp)
	if err := poolLinkFile(main, tmp); err != nil {
		// Filesystems without hard-link support still get one fallback copy of
		// the old main file; the steady-state link path stays copy-free.
		data, readErr := poolReadFile(main)
		if readErr == nil && len(data) > 0 {
			if writeErr := poolAuxWriteFile(tmp, data, 0o600); writeErr == nil {
				return poolBackupRotation{bak: bak, tmp: tmp, copied: true}
			}
		}
		poolWarnf("accounts: link backup rotation %s -> %s failed: %v", main, tmp, err)
		return poolBackupRotation{bak: bak}
	}
	return poolBackupRotation{bak: bak, tmp: tmp, linked: true}
}

func (r poolBackupRotation) commit(payload []byte) {
	if r.bak == "" {
		return
	}
	if r.linked || r.copied {
		if err := os.Rename(r.tmp, r.bak); err != nil {
			poolWarnf("accounts: commit backup rotation %s failed: %v", r.bak, err)
			_ = os.Remove(r.tmp)
		} else {
			ensureBackupPerm(r.bak)
		}
		return
	}
	if r.firstWrite && len(payload) > 0 {
		if _, err := os.Stat(r.bak); err == nil {
			ensureBackupPerm(r.bak)
			return
		}
		if err := poolAuxWriteFile(r.bak, payload, 0o600); err != nil {
			poolWarnf("accounts: create initial backup %s failed: %v", r.bak, err)
		} else {
			ensureBackupPerm(r.bak)
		}
	}
}

func (r poolBackupRotation) abort() {
	if r.linked || r.copied {
		_ = os.Remove(r.tmp)
	}
}

func (p *Pool) fetchedAtSidecarPath() string {
	if p.path == "" {
		return ""
	}
	return p.path + fetchedAtSidecarSuffix
}

// quarantineSidecar moves a damaged sidecar aside so it no longer blocks the
// pool. Best effort: the caller still applies its in-memory fail-safe even if
// the rename fails.
func (p *Pool) quarantineSidecar(path string, reason error) {
	if path == "" {
		return
	}
	target := path + ".corrupt"
	if _, err := os.Stat(target); err == nil {
		target = fmt.Sprintf("%s.corrupt-%d", path, time.Now().UnixNano())
	}
	if err := os.Rename(path, target); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			poolWarnf("accounts: corrupt sidecar %s (quarantine failed: %v): %v", path, err, reason)
		}
		return
	}
	poolWarnf("accounts: quarantined corrupt sidecar %s -> %s: %v", path, target, reason)
}

func readFetchedAtSidecar(path string) (map[string]int64, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || trim[0] != '{' {
		return nil, errors.New("fetched-at sidecar is not a JSON object")
	}
	out := map[string]int64{}
	if err := json.Unmarshal(trim, &out); err != nil {
		return nil, err
	}
	for id, ts := range out {
		if id == "" || ts <= 0 {
			delete(out, id)
		}
	}
	return out, nil
}

func (p *Pool) driftMarkerPath() string {
	if p.path == "" {
		return ""
	}
	return p.path + driftMarkerSuffix
}
func (p *Pool) deletedMarkerPath() string {
	if p.path == "" {
		return ""
	}
	return p.path + deletedMarkerSuffix
}

func readDeletedMarker(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || trim[0] != '{' {
		return nil, errors.New("deletion marker is not a JSON object")
	}
	var file deletedMarkerFile
	if err := json.Unmarshal(trim, &file); err != nil {
		return nil, err
	}
	if file.Version > 1 {
		return nil, fmt.Errorf("unsupported deletion marker version %d", file.Version)
	}
	out := make([]string, 0, len(file.IDs))
	for _, id := range file.IDs {
		if id != "" {
			out = append(out, id)
		}
	}
	return out, nil
}

func readDriftMarker(path string) (map[string]IdentityGuard, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || trim[0] != '{' {
		return nil, errors.New("identity drift marker is not a JSON object")
	}
	var file driftMarkerFile
	if err := json.Unmarshal(trim, &file); err != nil {
		return nil, err
	}
	if file.Version > 1 {
		return nil, fmt.Errorf("unsupported identity drift marker version %d", file.Version)
	}
	out := make(map[string]IdentityGuard, len(file.Accounts))
	for _, rec := range file.Accounts {
		if rec.ID == "" || rec.Guard.DriftAt <= 0 {
			continue
		}
		out[rec.ID] = normalizeIdentityGuard(rec.Guard)
	}
	return out, nil
}

func (p *Pool) writeDeletedMarkerLocked(ids []string) error {
	path := p.deletedMarkerPath()
	if path == "" {
		return nil
	}
	if len(ids) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	ids = append([]string(nil), ids...)
	sort.Strings(ids)
	payload, err := json.Marshal(deletedMarkerFile{Version: 1, IDs: ids})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return poolAuxWriteFile(path, payload, 0o600)
}

// syncDeletedMarker persists the current in-memory deletion tombstones. It is
// called before/after a Delete's main write so a crash or restart can still
// honor a deletion whose main-file update failed.
func (p *Pool) syncDeletedMarker() error {
	if p == nil || p.path == "" {
		return nil
	}
	p.auxMu.Lock()
	defer p.auxMu.Unlock()
	p.mu.Lock()
	ids := make([]string, 0, len(p.deletedIDs))
	for id := range p.deletedIDs {
		ids = append(ids, id)
	}
	p.mu.Unlock()
	return p.writeDeletedMarkerLocked(ids)
}

// writeDriftMarkerEntry durably records one drifted account in the independent
// marker file before accounts.json is updated.
func (p *Pool) writeDriftMarkerEntry(id string, guard IdentityGuard) error {
	if id == "" || guard.DriftAt <= 0 {
		return nil
	}
	if p.path == "" {
		return nil
	}
	p.auxMu.Lock()
	defer p.auxMu.Unlock()
	path := p.driftMarkerPath()
	existing := map[string]IdentityGuard{}
	if raw, err := os.ReadFile(path); err == nil {
		trim := bytes.TrimSpace(raw)
		if len(trim) > 0 {
			var file driftMarkerFile
			if err := json.Unmarshal(trim, &file); err != nil {
				p.markDriftMarkerDegraded()
				p.quarantineSidecar(path, fmt.Errorf("read existing drift marker: %w", err))
				file = driftMarkerFile{}
			} else if file.Version > 1 {
				p.markDriftMarkerDegraded()
				p.quarantineSidecar(path, fmt.Errorf("unsupported drift marker version %d", file.Version))
				file = driftMarkerFile{}
			}
			for _, rec := range file.Accounts {
				if rec.ID != "" && rec.Guard.DriftAt > 0 {
					existing[rec.ID] = normalizeIdentityGuard(rec.Guard)
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	existing[id] = normalizeIdentityGuard(guard)
	ids := make([]string, 0, len(existing))
	for k := range existing {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	records := make([]driftMarkerRecord, 0, len(ids))
	for _, k := range ids {
		records = append(records, driftMarkerRecord{ID: k, Guard: existing[k]})
	}
	payload, err := json.Marshal(driftMarkerFile{Version: 1, Accounts: records})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return poolAuxWriteFile(path, payload, 0o600)
}

// markDriftMarkerDegraded makes automatic selection fail closed whenever a
// damaged drift marker is quarantined and its lost safety records can no
// longer be trusted. Caller must not hold p.mu.
func (p *Pool) markDriftMarkerDegraded() {
	p.mu.Lock()
	p.degraded = true
	p.driftMarkerDegraded = true
	p.mu.Unlock()
}

// reconcileDriftMarkerLocked drops marker records that are now reflected in
// the successfully written store (either the account has the drift guard or a
// later verification). Caller must hold p.auxMu.
func (p *Pool) reconcileDriftMarkerLocked(written Store) {
	path := p.driftMarkerPath()
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		return
	}
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 {
		return
	}
	var file driftMarkerFile
	if err := json.Unmarshal(trim, &file); err != nil {
		p.markDriftMarkerDegraded()
		p.quarantineSidecar(path, fmt.Errorf("reconcile corrupt drift marker: %w", err))
		return
	}
	if file.Version > 1 {
		p.markDriftMarkerDegraded()
		p.quarantineSidecar(path, fmt.Errorf("reconcile unsupported drift marker version %d", file.Version))
		return
	}
	byID := make(map[string]Account, len(written.Accounts))
	for _, acc := range written.Accounts {
		byID[acc.ID] = acc
	}
	kept := make([]driftMarkerRecord, 0, len(file.Accounts))
	for _, rec := range file.Accounts {
		if rec.ID == "" || rec.Guard.DriftAt <= 0 {
			continue
		}
		acc, exists := byID[rec.ID]
		if !exists {
			continue // account deleted: marker no longer needed
		}
		g := acc.IdentityGuard
		if g.DriftAt >= rec.Guard.DriftAt {
			continue // drift persisted in main store
		}
		if g.VerifiedAt > rec.Guard.DriftAt {
			continue // verified after the marker was recorded
		}
		kept = append(kept, rec)
	}
	if len(kept) == 0 {
		_ = os.Remove(path)
		return
	}
	payload, err := json.Marshal(driftMarkerFile{Version: 1, Accounts: kept})
	if err != nil {
		return
	}
	payload = append(payload, '\n')
	_ = poolAuxWriteFile(path, payload, 0o600)
}

// afterWrite runs the post-write state reconciliation shared by persist and
// persistSnapshot. Caller must NOT hold p.mu/p.auxMu.
func (p *Pool) afterWrite(written, snap Store, snapGen uint64, disk Store, diskRead bool) {
	p.auxMu.Lock()
	defer p.auxMu.Unlock()

	p.mu.Lock()
	if snapGen > p.persistedGen {
		p.persistedGen = snapGen
	}
	p.degraded = false
	if diskRead {
		// Absorb disk-only accounts that were not in the snapshot and are not
		// tombstoned. Snap-only accounts deleted in memory are never revived.
		snapIDs := make(map[string]struct{}, len(snap.Accounts))
		for _, acc := range snap.Accounts {
			snapIDs[acc.ID] = struct{}{}
		}
		index := make(map[string]struct{}, len(p.mem.Accounts))
		for _, acc := range p.mem.Accounts {
			index[acc.ID] = struct{}{}
		}
		for _, acc := range disk.Accounts {
			if acc.ID == "" || !HasCredentials(acc) {
				continue
			}
			if _, existed := snapIDs[acc.ID]; existed {
				continue
			}
			if _, tombstoned := p.deletedIDs[acc.ID]; tombstoned {
				continue
			}
			if _, exists := index[acc.ID]; exists {
				continue
			}
			index[acc.ID] = struct{}{}
			p.mem.Accounts = append(p.mem.Accounts, cloneAccount(acc))
		}
		p.loaded = true
	}
	writtenIDs := make(map[string]struct{}, len(written.Accounts))
	for _, acc := range written.Accounts {
		if acc.ID != "" {
			writtenIDs[acc.ID] = struct{}{}
		}
	}
	for id := range p.deletedIDs {
		if _, stillOnDisk := writtenIDs[id]; !stillOnDisk {
			delete(p.deletedIDs, id)
		}
	}
	// Fetched-at overrides that are now persisted in the main store no longer
	// need the lightweight sidecar entry.
	for id := range p.fetchedAt {
		if _, present := writtenIDs[id]; !present {
			delete(p.fetchedAt, id)
		}
	}
	for _, acc := range written.Accounts {
		if acc.ID == "" || acc.Profile == nil {
			continue
		}
		if ts, ok := p.fetchedAt[acc.ID]; ok && ts <= acc.Profile.FetchedAt {
			delete(p.fetchedAt, acc.ID)
		}
	}
	remainingFetched := make(map[string]int64, len(p.fetchedAt))
	for id, ts := range p.fetchedAt {
		remainingFetched[id] = ts
	}
	remainingDeleted := make([]string, 0, len(p.deletedIDs))
	for id := range p.deletedIDs {
		remainingDeleted = append(remainingDeleted, id)
	}
	p.mu.Unlock()

	_ = p.writeDeletedMarkerLocked(remainingDeleted)
	p.cleanupFetchedAtSidecarLocked(remainingFetched)
	p.reconcileDriftMarkerLocked(written)
}

func storeContainsID(store Store, id string) bool {
	for _, acc := range store.Accounts {
		if acc.ID == id {
			return true
		}
	}
	return false
}

// cleanupFetchedAtSidecarLocked removes the sidecar once all overrides have
// been folded into accounts.json, or refreshes it with the remaining entries.
// Caller must hold p.auxMu and NOT p.mu.
func (p *Pool) cleanupFetchedAtSidecarLocked(overrides map[string]int64) {
	path := p.fetchedAtSidecarPath()
	if path == "" {
		return
	}
	if len(overrides) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			poolWarnf("accounts: remove folded fetched-at sidecar failed: %v", err)
		}
		return
	}
	if _, err := os.Stat(path); err != nil {
		return
	}
	payload, err := json.Marshal(overrides)
	if err != nil {
		poolWarnf("accounts: marshal fetched-at sidecar failed: %v", err)
		return
	}
	payload = append(payload, '\n')
	if err := poolAuxWriteFile(path, payload, 0o600); err != nil {
		poolWarnf("accounts: rewrite fetched-at sidecar failed: %v", err)
	}
}

// flushFetchedAtSidecar atomically persists the bookkeeping FetchedAt
// overrides without touching accounts.json. Caller must NOT hold p.mu/auxMu.
func (p *Pool) flushFetchedAtSidecar() error {
	path := p.fetchedAtSidecarPath()
	if path == "" {
		return nil
	}
	p.auxMu.Lock()
	defer p.auxMu.Unlock()
	p.mu.Lock()
	if len(p.fetchedAt) == 0 {
		p.mu.Unlock()
		return nil
	}
	overrides := make(map[string]int64, len(p.fetchedAt))
	for id, ts := range p.fetchedAt {
		overrides[id] = ts
	}
	p.mu.Unlock()
	payload, err := json.Marshal(overrides)
	if err != nil {
		poolWarnf("accounts: marshal fetched-at sidecar failed: %v", err)
		return err
	}
	payload = append(payload, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		poolWarnf("accounts: mkdir for fetched-at sidecar failed: %v", err)
		return err
	}
	if err := poolAuxWriteFile(path, payload, 0o600); err != nil {
		poolWarnf("accounts: write fetched-at sidecar failed: %v", err)
		return err
	}
	return nil
}

// retryAuxMarkers is called by the flush retry loop so deletion tombstones and
// drift markers are re-attempted synchronously before the main store write.
func (p *Pool) retryAuxMarkers() {
	if p == nil || p.path == "" {
		return
	}
	if err := p.syncDeletedMarker(); err != nil {
		poolWarnf("accounts: retry deletion marker failed: %v", err)
	}
	type driftEntry struct {
		id    string
		guard IdentityGuard
	}
	p.mu.Lock()
	entries := make([]driftEntry, 0)
	for _, acc := range p.mem.Accounts {
		if acc.ID != "" && acc.IdentityGuard.DriftAt > 0 {
			entries = append(entries, driftEntry{id: acc.ID, guard: normalizeIdentityGuard(acc.IdentityGuard)})
		}
	}
	p.mu.Unlock()
	for _, entry := range entries {
		if err := p.writeDriftMarkerEntry(entry.id, entry.guard); err != nil {
			poolWarnf("accounts: retry drift marker for %s failed: %v", entry.id, err)
		}
	}
}
