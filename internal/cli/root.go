// Package cli implements the altserve command-line interface.
//
// Stub: the full command tree is implemented in the CLI milestone.
package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// version is injected at build time via -ldflags.
var version = "dev"

// Execute runs the root command and returns its error.
func Execute() error {
	root := &cobra.Command{
		Use:   "altserve",
		Short: "AltStore source server over Tailscale funnel",
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	root.AddCommand(versionCmd())
	return root.Execute()
}

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println(version)
		},
	}
}
