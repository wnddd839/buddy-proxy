// Package atomicwrite writes files via temp + rename with the data flushed
// to disk before the rename.
//
// temp+rename alone only protects against process crashes: on NTFS the rename
// metadata can reach the journal while the file contents are still in the OS
// write-back cache, so a power loss in that window leaves a file whose length
// is correct but whose contents are zeroes.
//
// The temp file is created in the same directory with a random, unique name
// using O_CREATE|O_EXCL (and O_NOFOLLOW on Unix), so concurrent writers never
// share a temp file and a pre-planted symlink cannot redirect the write. The
// file is synced before the rename, so a crash or power loss leaves either the
// old file or the complete new one.
package atomicwrite

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// syncFile is indirected so tests can assert the sync happens before rename.
var syncFile = func(f *os.File) error { return f.Sync() }

// syncDir is indirected so tests can assert the parent directory is fsynced
// after the rename. On platforms where directory fsync is unsupported it is a
// no-op.
var syncDir = syncDirPath

// Write writes data to path atomically and durably: the temporary file is
// synced (FlushFileBuffers on Windows) before it is renamed over the target.
// The target's directory must exist.
func Write(path string, data []byte, perm os.FileMode) error {
	if path == "" {
		return os.ErrInvalid
	}
	dir, base := filepath.Dir(path), filepath.Base(path)
	var f *os.File
	var tmp string
	for attempt := 0; attempt < 32; attempt++ {
		var suffix [12]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return err
		}
		tmp = filepath.Join(dir, "."+base+".tmp-"+hex.EncodeToString(suffix[:]))
		var err error
		f, err = openExclusiveNoFollow(tmp, perm)
		if err == nil {
			break
		}
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return err
	}
	if f == nil {
		return fmt.Errorf("atomicwrite: cannot allocate unique temp file for %s", path)
	}
	cleanup := func() { _ = os.Remove(tmp) }

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := syncFile(f); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if err := replaceFile(tmp, path); err != nil {
		cleanup()
		return err
	}
	// The rename itself is only durable once the directory entry has been
	// flushed as well; without this a power loss can lose the new name even
	// though the file data was synced.
	if err := syncDir(dir); err != nil {
		// The target has already been replaced. Directory fsync is unsupported
		// on some filesystems/platforms; treat those as success rather than
		// reporting a failed write that actually landed.
		if !isUnsupportedDirSyncErr(err) {
			return err
		}
	}
	return nil
}
