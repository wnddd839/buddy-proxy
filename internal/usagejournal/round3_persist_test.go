package usagejournal

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJournalBackupRotationEnforces0600AndCopyFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy-usage.json")
	origLink := journalLinkFile
	origBackup := journalBackupWriteFile
	t.Cleanup(func() {
		journalLinkFile = origLink
		journalBackupWriteFile = origBackup
	})

	j1, err := Open(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	j1.Record(Entry{At: time.Now().UnixMilli(), ProxyRequestID: "seed-1", Model: "m", Ok: true})
	if err := j1.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(backupPath(path), 0o644); err != nil {
		t.Fatal(err)
	}

	j2, err := Open(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	j2.Record(Entry{At: time.Now().UnixMilli(), ProxyRequestID: "main-2", Model: "m", Ok: true})
	if err := j2.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, backupPath(path)} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode=%o want 600", p, info.Mode().Perm())
		}
	}
	mainInfo, _ := os.Stat(path)
	bakInfo, _ := os.Stat(backupPath(path))
	if os.SameFile(mainInfo, bakInfo) {
		t.Fatal("journal backup shares inode with main after rotation")
	}
	rawMain, _ := os.ReadFile(path)
	rawBak, _ := os.ReadFile(backupPath(path))
	if !strings.Contains(string(rawMain), "main-2") {
		t.Fatalf("main missing latest entry: %s", rawMain)
	}
	if !strings.Contains(string(rawBak), "seed-1") || strings.Contains(string(rawBak), "main-2") {
		t.Fatalf("backup did not hold previous version: %s", rawBak)
	}

	// Filesystems without hard-link support fall back to one copy while keeping
	// backup permissions and content semantics.
	journalLinkFile = func(string, string) error { return errors.New("hard links unsupported") }
	j2.Record(Entry{At: time.Now().UnixMilli(), ProxyRequestID: "copy-3", Model: "m", Ok: true})
	if err := j2.Flush(); err != nil {
		t.Fatalf("copy fallback Flush: %v", err)
	}
	rawMain, _ = os.ReadFile(path)
	rawBak, _ = os.ReadFile(backupPath(path))
	if !strings.Contains(string(rawMain), "copy-3") {
		t.Fatalf("main missing copy fallback entry: %s", rawMain)
	}
	if !strings.Contains(string(rawBak), "main-2") || strings.Contains(string(rawBak), "copy-3") {
		t.Fatalf("copy fallback backup did not hold previous version: %s", rawBak)
	}
	if info, _ := os.Stat(backupPath(path)); info.Mode().Perm() != 0o600 {
		t.Fatalf("copy fallback backup mode=%o want 600", info.Mode().Perm())
	}
	mainInfo, _ = os.Stat(path)
	bakInfo, _ = os.Stat(backupPath(path))
	if os.SameFile(mainInfo, bakInfo) {
		t.Fatal("copy fallback journal backup shares inode with main")
	}
	journalLinkFile = origLink
	if err := j2.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
