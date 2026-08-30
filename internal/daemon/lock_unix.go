//go:build unix

package daemon

import (
	"os"
	"syscall"
)

// acquireLock takes an exclusive, non-blocking flock on lockPath. The
// returned file's Close releases the lock; holding it for the daemon's
// process lifetime is what enforces single-instance semantics.
func acquireLock(lockPath string) (*os.File, error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
