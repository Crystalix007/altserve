// Package tray hosts the macOS status-bar entry for the altserve daemon.
//
// The systray cgo dependency is only linked on darwin builds: tray_darwin.go
// carries the real menu while tray_other.go is a no-op, so Linux/CI builds
// never touch AppKit or require a C toolchain at link time for the tray.
package tray

import (
	"context"

	"github.com/michaelkuc6/alt-serve/internal/state"
)

// Control is the surface the tray uses to drive the running daemon.
// *daemon.Control satisfies it.
type Control interface {
	SetFunnel(bool) error
}

// Options configures the tray.
type Options struct {
	Store      *state.Store
	Control    Control
	Cancel     context.CancelFunc // stops the daemon when the tray quits
	DaemonDone <-chan struct{}    // closed when the daemon goroutine exits
	Version    string
}
