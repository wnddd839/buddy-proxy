//go:build !windows

package atomicwrite

import (
	"os"
	"syscall"
)

// openExclusiveNoFollow creates a brand-new file without following a symlink
// at the final path component. O_EXCL also rejects a pre-existing symlink.
func openExclusiveNoFollow(name string, perm os.FileMode) (*os.File, error) {
	fd, err := syscall.Open(name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW, uint32(perm.Perm()))
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}

func replaceFile(tmp, dst string) error {
	return os.Rename(tmp, dst)
}
