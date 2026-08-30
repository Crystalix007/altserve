// Package cli implements the altserve command-line interface.
//
// The CLI and the daemon share the state directory: every command reads or
// writes files under the state dir, and none of them call the daemon over
// HTTP. The daemon publishes its own liveness to <stateDir>/daemon.pid and
// <stateDir>/status.json, which up/status read.
package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/michaelkuc6/alt-serve/internal/state"
)

// version is injected at build time via -ldflags.
var version = "dev"

// Execute runs the root command and returns its error.
func Execute() error {
	return newRootCmd().Execute()
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "altserve",
		Short:        "AltStore source server over Tailscale funnel",
		SilenceUsage: true,
	}
	root.PersistentFlags().String("state-dir", "", "state directory (default: $ALTSERVE_STATE_DIR or the platform default)")
	root.PersistentFlags().Bool("json", false, "machine-readable JSON output")
	root.AddCommand(
		newInitCmd(),
		newServeCmd(),
		newAppCmd(),
		newDaemonCmd(),
		newFunnelCmd(),
		newUpCmd(),
		newDownCmd(),
		newStatusCmd(),
		newVersionCmd(),
	)
	return root
}

// stateDir resolves the state directory: the --state-dir flag, then
// $ALTSERVE_STATE_DIR, then the platform default.
func stateDir(cmd *cobra.Command) (string, error) {
	if v, _ := cmd.Flags().GetString("state-dir"); v != "" {
		return v, nil
	}
	if v := os.Getenv("ALTSERVE_STATE_DIR"); v != "" {
		return v, nil
	}
	return state.DefaultDir()
}

// openStore opens the state store at the resolved state directory.
func openStore(cmd *cobra.Command) (*state.Store, error) {
	dir, err := stateDir(cmd)
	if err != nil {
		return nil, err
	}
	return state.Open(dir)
}

func jsonOut(cmd *cobra.Command) bool {
	v, _ := cmd.Flags().GetBool("json")
	return v
}

// ensureConfig writes a default config when none exists yet.
func ensureConfig(store *state.Store) (state.Config, error) {
	cfg, err := store.Config()
	if err != nil {
		return state.Config{}, err
	}
	if cfg.SourceName == "" {
		cfg = state.DefaultConfig()
		if err := store.WithLock(func() error { return store.SaveConfig(cfg) }); err != nil {
			return state.Config{}, err
		}
	}
	return cfg, nil
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintln(cmd.OutOrStdout(), version)
		},
	}
}
