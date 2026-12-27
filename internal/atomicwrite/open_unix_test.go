//go:build !windows

package atomicwrite

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenExclusiveNoFollowRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	link := filepath.Join(dir, "link")
	if err := os.WriteFile(victim, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if f, err := openExclusiveNoFollow(link, 0o600); err == nil {
		f.Close()
		t.Fatal("expected symlink to be rejected")
	}
	if got, _ := os.ReadFile(victim); string(got) != "x" {
		t.Fatalf("victim modified: %q", got)
	}
}
