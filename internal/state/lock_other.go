//go:build !unix

package state

import "os"

// withLock is a no-op fallback for platforms without flock: the lock file is
// still created, but no real exclusion happens.
func withLock(lockPath string, fn func() error) error {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	return fn()
}
