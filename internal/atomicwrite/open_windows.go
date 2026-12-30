//go:build windows

package atomicwrite

import (
	"errors"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	winErrAccessDenied     syscall.Errno = 5
	winErrSharingViolation syscall.Errno = 32
)

var renameLocks [64]sync.Mutex

// Windows has no O_NOFOLLOW; O_EXCL/CREATE_NEW still refuses to open an
// existing symlink or reparse point at the temp path.
func openExclusiveNoFollow(name string, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
}

// replaceFile serializes concurrent in-process renames to the same target on
// Windows and retries transient sharing/access-denied errors from NTFS/readers.
func replaceFile(tmp, dst string) error {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(filepath.Clean(dst))))
	mu := &renameLocks[h.Sum32()%uint32(len(renameLocks))]
	mu.Lock()
	defer mu.Unlock()

	var err error
	for attempt := 0; attempt < 12; attempt++ {
		err = os.Rename(tmp, dst)
		if err == nil {
			return nil
		}
		var errno syscall.Errno
		if !errors.As(err, &errno) || (errno != winErrAccessDenied && errno != winErrSharingViolation) {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 5 * time.Millisecond)
	}
	return err
}
