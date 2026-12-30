//go:build !windows

package atomicwrite

import (
	"errors"
	"os"
	"syscall"
)

// syncDirPath fsyncs a directory so a completed rename is durable.
func syncDirPath(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// isUnsupportedDirSyncErr reports whether the platform/filesystem does not
// support fsync on a directory. In that case the rename has already happened,
// so reporting an error would make callers see a failure (and retry forever)
// for a write that actually succeeded.
func isUnsupportedDirSyncErr(err error) bool {
	return errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENOTSUP) ||
		errors.Is(err, syscall.EOPNOTSUPP)
}
