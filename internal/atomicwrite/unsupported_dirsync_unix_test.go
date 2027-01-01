//go:build !windows

package atomicwrite

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWriteIgnoresUnsupportedDirSyncErrors(t *testing.T) {
	orig := syncDir
	t.Cleanup(func() { syncDir = orig })
	for _, unsupported := range []error{syscall.EINVAL, syscall.ENOTSUP} {
		dir := t.TempDir()
		path := filepath.Join(dir, "sync-unsupported.json")
		syncDir = func(string) error { return unsupported }
		if err := Write(path, []byte("new"), 0o600); err != nil {
			t.Fatalf("Write with unsupported dir sync %v: %v", unsupported, err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != "new" {
			t.Fatalf("content=%q err=%v", got, err)
		}
		if temps := tempEntries(t, dir, path); len(temps) != 0 {
			t.Fatalf("temp leftovers: %v", temps)
		}
	}
}
