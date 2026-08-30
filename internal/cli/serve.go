package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/michaelkuc6/alt-serve/internal/daemon"
	"github.com/michaelkuc6/alt-serve/internal/state"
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
			ctx, stop := signalContext(cmd.Context())
			defer stop()
			return daemon.Run(ctx, daemon.Options{
				StateDir:       dir,
				Local:          local,
				Port:           port,
				FunnelOverride: funnelOverride,
			})
		},
	}
	c.Flags().BoolVar(&local, "local", false, "plain HTTP on --port without tailscale (dev/testing)")
	c.Flags().IntVar(&port, "port", 8080, "local-mode listen port")
	c.Flags().BoolVar(&funnel, "funnel", false, "serve via public Tailscale Funnel; overrides the configured funnel setting for this run only (does not persist); pass --funnel=false to force tailnet-only")
	return c
}

// signalContext returns a context cancelled on SIGINT/SIGTERM so the daemon
// shuts down gracefully.
func signalContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}
