//go:build !unix

package daemon

// processAlive is a best-effort fallback for platforms without signal 0
// (Windows is not a supported daemon target): treat any recorded pid as
// alive so status at least reports the pid file.
func processAlive(pid int) bool { return true }
