//go:build !unix

package daemon

import "os"

// acquireLock is a no-op fallback for platforms without flock: the lock file
// is still created, but no real exclusion happens.
func acquireLock(lockPath string) (*os.File, error) {
	return os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
}
