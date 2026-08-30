//go:build !darwin

package tray

import "context"

// Run is a no-op on non-macOS platforms; the CLI never calls it there.
func Run(ctx context.Context, opts Options) error { return nil }
