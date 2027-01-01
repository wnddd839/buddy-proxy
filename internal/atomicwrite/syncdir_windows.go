//go:build windows

package atomicwrite

// syncDirPath is a no-op on Windows: directory handles cannot be flushed via
// os.File.Sync without administrator privileges/extra APIs.
func syncDirPath(string) error { return nil }

func isUnsupportedDirSyncErr(error) bool { return false }
