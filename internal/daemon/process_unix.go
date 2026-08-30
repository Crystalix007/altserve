//go:build unix

package daemon

import "syscall"

// processAlive reports whether a process with the given pid exists, using
// signal 0 (no signal is actually delivered).
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}
