package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelkuc6/alt-serve/internal/daemon"
	"github.com/michaelkuc6/alt-serve/internal/state"
	"github.com/michaelkuc6/alt-serve/internal/tray"
)

func newInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Initialize the state directory and default config",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := openStore(cmd)
			if err != nil {
				return err
			}
			cfg, err := ensureConfig(store)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "state dir: %s\n", store.Dir())
			fmt.Fprintf(cmd.OutOrStdout(), "source id: %s\n", cfg.SourceID)
			fmt.Fprintln(cmd.OutOrStdout(), "add apps with: altserve app add <app.ipa>")
			return nil
		},
	}
}

func newServeCmd() *cobra.Command {
	var local bool
	var port int
	var funnel bool
	var verbose bool
	c := &cobra.Command{
		Use:   "serve",
		Short: "Run the server in the foreground (used by the daemon service)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := stateDir(cmd)
			if err != nil {
				return err
			}
			store, err := state.Open(dir)
			if err != nil {
				return err
			}
			if _, err := ensureConfig(store); err != nil {
				return err
			}
			var funnelOverride *bool
			if cmd.Flags().Changed("funnel") {
				funnelOverride = &funnel
			}
			opts := daemon.Options{
				StateDir:       dir,
				Local:          local,
				Port:           port,
				FunnelOverride: funnelOverride,
				Verbose:        verbose,
			}
			ctx, stop := signalContext(cmd.Context())
			defer stop()
			if runtime.GOOS != "darwin" {
				return daemon.Run(ctx, opts)
			}
			// The status-bar tray must own the main goroutine (AppKit
			// requires [NSApp run] on the main thread), so on macOS the
			// daemon runs alongside it in a goroutine. Quitting the tray
			// cancels the shared context, which shuts the daemon down.
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			ctrl := daemon.NewControl(store, local)
			daemonErr := make(chan error, 1)
			daemonDone := make(chan struct{})
			go func() {
				daemonErr <- daemon.RunWithControl(runCtx, opts, ctrl)
				close(daemonDone)
			}()
			if err := tray.Run(runCtx, tray.Options{
				Store:      store,
				Control:    ctrl,
				Cancel:     cancel,
				DaemonDone: daemonDone,
				Version:    version,
			}); err != nil {
				return err
			}
			// The tray cancels runCtx on quit, so the daemon should exit
			// promptly; bound the wait so a pathological shutdown can never
			// keep the process (and its status item) alive.
			select {
			case err := <-daemonErr:
				return err
			case <-time.After(10 * time.Second):
				return fmt.Errorf("daemon did not exit after tray quit")
			}
		},
	}
	c.Flags().BoolVar(&local, "local", false, "plain HTTP on --port without tailscale (dev/testing)")
	c.Flags().IntVar(&port, "port", 8080, "local-mode listen port")
	c.Flags().BoolVar(&funnel, "funnel", false, "serve via public Tailscale Funnel; overrides the configured funnel setting for this run only (does not persist); pass --funnel=false to force tailnet-only")
	c.Flags().BoolVar(&verbose, "verbose", false, "enable tsnet's full diagnostic logging (quiet by default)")
	return c
}

// signalContext returns a context cancelled on SIGINT/SIGTERM so the daemon
// shuts down gracefully.
func signalContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}
