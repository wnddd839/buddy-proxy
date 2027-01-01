package usagejournal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/atomicwrite"
)

// journalWriteFile is indirected for fault-injection tests.
var journalWriteFile = atomicwrite.Write

// journalBackupWriteFile writes the independent last-good backup.
var journalBackupWriteFile = atomicwrite.Write

// journalLinkFile is indirected so tests can exercise the copy fallback on
// filesystems without hard-link support.
var journalLinkFile = os.Link

const (
	snapshotVersion      = 1
	usageRetentionDays   = 90
	journalFlushDebounce = 250 * time.Millisecond
	journalRetryBase     = 100 * time.Millisecond
	journalRetryMax      = 5 * time.Second
)

type dayBucketDisk struct {
	Requests         int64   `json:"requests"`
	Failed           int64   `json:"failed"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	CachedTokens     int64   `json:"cachedTokens"`
	Credits          float64 `json:"credits"`
	CreditRows       int64   `json:"creditRows"`
}

type fileSnapshot struct {
	Version int                      `json:"version"`
	Entries []Entry                  `json:"entries"`
	ByDay   map[string]dayBucketDisk `json:"byDay"`
}

// Open loads or creates a journal persisted at path (empty path = in-memory only).
func Open(path string, capacity int) (*Journal, error) {
	j := New(capacity)
	path = strings.TrimSpace(path)
	if path == "" {
		return j, nil
	}
	j.path = path
	j.persist = true
	j.stopCh = make(chan struct{})
	j.wakeCh = make(chan struct{}, 1)
	j.doneCh = make(chan struct{})
	if err := j.load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	go j.flushLoop()
	return j, nil
}

func (j *Journal) load() error {
	raw, err := os.ReadFile(j.path)
	if err != nil {
		return err
	}
	snap, err := decodeSnapshotStrict(raw)
	if err != nil {
		return fmt.Errorf("usagejournal: refusing corrupt snapshot %s (last-good backup: %s): %w", j.path, backupPath(j.path), err)
	}
	if snap.Version <= 0 {
		snap.Version = 1
	}
	j.entries = snap.Entries
	if len(j.entries) > j.capacity {
		j.entries = j.entries[len(j.entries)-j.capacity:]
	}
	j.byDay = map[string]dayBucket{}
	for day, b := range snap.ByDay {
		j.byDay[day] = dayBucket{
			Requests:         b.Requests,
			Failed:           b.Failed,
			PromptTokens:     b.PromptTokens,
			CompletionTokens: b.CompletionTokens,
			CachedTokens:     b.CachedTokens,
			Credits:          b.Credits,
			CreditRows:       b.CreditRows,
		}
	}
	j.pruneRetention(journalNow().In(beijingLocation))
	if len(j.entries) > 0 || len(j.byDay) > 0 {
		ensureJournalBackup(j.path, raw)
	}
	return nil
}

// decodeSnapshotStrict rejects null/missing top-level collections so a
// damaged or half-written file can never be silently treated as an empty
// journal and then overwritten by the next flush.
func decodeSnapshotStrict(raw []byte) (fileSnapshot, error) {
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 {
		return fileSnapshot{}, errors.New("empty snapshot")
	}
	if trim[0] != '{' {
		return fileSnapshot{}, errors.New("snapshot is not a JSON object")
	}
	var shape struct {
		Entries json.RawMessage `json:"entries"`
		ByDay   json.RawMessage `json:"byDay"`
	}
	if err := json.Unmarshal(trim, &shape); err != nil {
		return fileSnapshot{}, err
	}
	entriesRaw := bytes.TrimSpace(shape.Entries)
	byDayRaw := bytes.TrimSpace(shape.ByDay)
	if len(entriesRaw) == 0 || bytes.Equal(entriesRaw, []byte("null")) || entriesRaw[0] != '[' {
		return fileSnapshot{}, errors.New("missing, null or non-array entries")
	}
	if len(byDayRaw) == 0 || bytes.Equal(byDayRaw, []byte("null")) || byDayRaw[0] != '{' {
		return fileSnapshot{}, errors.New("missing, null or non-object byDay")
	}
	var snap fileSnapshot
	if err := json.Unmarshal(trim, &snap); err != nil {
		return fileSnapshot{}, err
	}
	return snap, nil
}

func backupPath(path string) string { return path + ".bak" }

// ensureJournalBackup creates an independent last-good copy only when none
// exists yet; steady-state writes rotate the previous main inode via hard link.
func ensureJournalBackup(main string, data []byte) {
	if main == "" || len(data) == 0 {
		return
	}
	bak := backupPath(main)
	if _, err := os.Stat(bak); err == nil {
		ensureJournalBackupPerm(bak)
		return
	}
	if err := journalBackupWriteFile(bak, data, 0o600); err == nil {
		ensureJournalBackupPerm(bak)
	}
}

func ensureJournalBackupPerm(path string) {
	_ = os.Chmod(path, 0o600)
}

type journalBackupRotation struct {
	bak        string
	tmp        string
	linked     bool
	copied     bool
	firstWrite bool
}

func beginJournalBackupRotation(main string) journalBackupRotation {
	if main == "" {
		return journalBackupRotation{}
	}
	bak := backupPath(main)
	if _, err := os.Stat(main); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return journalBackupRotation{bak: bak, firstWrite: true}
		}
		return journalBackupRotation{bak: bak}
	}
	tmp := bak + ".tmp"
	_ = os.Remove(tmp)
	if err := journalLinkFile(main, tmp); err != nil {
		// One copy fallback for filesystems that cannot hard-link; steady-state
		// rotation keeps using the link path.
		if data, readErr := os.ReadFile(main); readErr == nil && len(data) > 0 {
			if writeErr := journalBackupWriteFile(tmp, data, 0o600); writeErr == nil {
				return journalBackupRotation{bak: bak, tmp: tmp, copied: true}
			}
		}
		return journalBackupRotation{bak: bak}
	}
	return journalBackupRotation{bak: bak, tmp: tmp, linked: true}
}

func (r journalBackupRotation) commit(payload []byte) {
	if r.bak == "" {
		return
	}
	if r.linked || r.copied {
		if err := os.Rename(r.tmp, r.bak); err != nil {
			_ = os.Remove(r.tmp)
		} else {
			ensureJournalBackupPerm(r.bak)
		}
		return
	}
	if r.firstWrite && len(payload) > 0 {
		if _, err := os.Stat(r.bak); err == nil {
			ensureJournalBackupPerm(r.bak)
			return
		}
		if err := journalBackupWriteFile(r.bak, payload, 0o600); err == nil {
			ensureJournalBackupPerm(r.bak)
		}
	}
}

func (r journalBackupRotation) abort() {
	if r.linked || r.copied {
		_ = os.Remove(r.tmp)
	}
}

func (j *Journal) markDirty() {
	if !j.persist {
		return
	}
	j.dirty = true
	j.kickFlush()
}

func (j *Journal) kickFlush() {
	if j.wakeCh == nil {
		return
	}
	select {
	case j.wakeCh <- struct{}{}:
	default:
	}
}

// Flush writes the journal to disk when dirty. persistMu is held across the
// whole snapshot+write operation so concurrent Flush calls are serialized and
// a second caller cannot return before an earlier write has landed.
func (j *Journal) Flush() error {
	if j == nil || !j.persist {
		return nil
	}
	j.persistMu.Lock()
	defer j.persistMu.Unlock()
	j.mu.Lock()
	if !j.dirty {
		j.mu.Unlock()
		return nil
	}
	snap := j.snapshotLocked()
	j.dirty = false
	j.mu.Unlock()
	if err := j.writeDiskLocked(snap); err != nil {
		j.mu.Lock()
		j.dirty = true
		j.mu.Unlock()
		return err
	}
	return nil
}

// Close stops the flush loop and writes pending data.
func (j *Journal) Close() error {
	if j == nil || !j.persist {
		return nil
	}
	j.closeOnce.Do(func() {
		close(j.stopCh)
		<-j.doneCh
		j.mu.Lock()
		j.closed = true
		j.mu.Unlock()
		j.closeErr = j.Flush()
	})
	return j.closeErr
}

func (j *Journal) flushLoop() {
	defer close(j.doneCh)
	retryDelay := journalRetryBase
	var retryTimer *time.Timer
	var retryC <-chan time.Time
	stopRetry := func() {
		if retryTimer == nil {
			return
		}
		if !retryTimer.Stop() {
			select {
			case <-retryTimer.C:
			default:
			}
		}
		retryTimer = nil
		retryC = nil
	}
	armRetry := func() {
		stopRetry()
		retryTimer = time.NewTimer(retryDelay)
		retryC = retryTimer.C
		retryDelay *= 2
		if retryDelay > journalRetryMax {
			retryDelay = journalRetryMax
		}
	}
	drainWake := func() {
		for {
			select {
			case <-j.wakeCh:
			default:
				return
			}
		}
	}
	for {
		select {
		case <-j.stopCh:
			stopRetry()
			_ = j.Flush()
			return
		case <-j.wakeCh:
			stopRetry()
			retryDelay = journalRetryBase
			timer := time.NewTimer(journalFlushDebounce)
			select {
			case <-timer.C:
			case <-j.stopCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				stopRetry()
				_ = j.Flush()
				return
			}
			drainWake()
			if err := j.Flush(); err != nil && j.hasDirty() {
				armRetry()
			} else {
				stopRetry()
				retryDelay = journalRetryBase
			}
		case <-retryC:
			retryTimer = nil
			retryC = nil
			if err := j.Flush(); err != nil && j.hasDirty() {
				armRetry()
			} else {
				stopRetry()
				retryDelay = journalRetryBase
			}
		}
	}
}

func (j *Journal) hasDirty() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.dirty
}

func (j *Journal) snapshotLocked() fileSnapshot {
	j.pruneRetention(journalNow().In(beijingLocation))
	byDay := map[string]dayBucketDisk{}
	for day, b := range j.byDay {
		byDay[day] = dayBucketDisk{
			Requests:         b.Requests,
			Failed:           b.Failed,
			PromptTokens:     b.PromptTokens,
			CompletionTokens: b.CompletionTokens,
			CachedTokens:     b.CachedTokens,
			Credits:          b.Credits,
			CreditRows:       b.CreditRows,
		}
	}
	entries := append([]Entry(nil), j.entries...)
	return fileSnapshot{Version: snapshotVersion, Entries: entries, ByDay: byDay}
}

// writeDiskLocked requires persistMu to be held by the caller.
func (j *Journal) writeDiskLocked(snap fileSnapshot) error {
	if !j.dirReady {
		if err := os.MkdirAll(filepath.Dir(j.path), 0o700); err != nil {
			return err
		}
		j.dirReady = true
	}
	payload, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	rot := beginJournalBackupRotation(j.path)
	if err := journalWriteFile(j.path, payload, 0o600); err != nil {
		rot.abort()
		return err
	}
	rot.commit(payload)
	return nil
}

func retentionStart(now time.Time) time.Time {
	startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return startOfDay.AddDate(0, 0, -usageRetentionDays)
}

func (j *Journal) pruneRetention(now time.Time) {
	if j == nil || len(j.byDay) == 0 {
		return
	}
	cutoff := retentionStart(now).Format(time.DateOnly)
	for day := range j.byDay {
		if day < cutoff {
			delete(j.byDay, day)
		}
	}
}
