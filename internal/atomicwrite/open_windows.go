//go:build windows

package atomicwrite

import "os"

// Windows has no O_NOFOLLOW; O_EXCL/CREATE_NEW still refuses to open an
// existing symlink or reparse point at the temp path.
func openExclusiveNoFollow(name string, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
}
