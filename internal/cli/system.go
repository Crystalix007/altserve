package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mdp/qrterminal/v3"
	"github.com/spf13/cobra"

	"github.com/michaelkuc6/alt-serve/internal/daemon"
	"github.com/michaelkuc6/alt-serve/internal/state"
)

func newDaemonCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "daemon",
		Short: "Manage the background daemon service (launchd / systemd)",
	}
	c.AddCommand(
		&cobra.Command{
			Use:   "install",
			Short: "Install the OS service unit",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				dir, err := stateDir(cmd)
				if err != nil {
					return err
				}
				bin, err := os.Executable()
				if err != nil {
					return err
				}
				if err := daemon.Install(bin, dir); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "installed daemon service (binary %s, state %s)\n", bin, dir)
				return nil
			},
		},
		&cobra.Command{
			Use:   "uninstall",
			Short: "Remove the OS service unit and stop it",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := daemon.Uninstall(); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "daemon service uninstalled")
				return nil
			},
		},
		&cobra.Command{
			Use:   "start",
			Short: "Start the daemon service",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := daemon.Start(); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "daemon started")
				return nil
			},
		},
		&cobra.Command{
			Use:   "stop",
			Short: "Stop the daemon service",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := daemon.Stop(); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "daemon stopped")
				return nil
			},
		},
		&cobra.Command{
			Use:   "status",
			Short: "Show daemon service status",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return printStatus(cmd)
			},
		},
	)
	return c
}

func newFunnelCmd() *cobra.Command {
	c := &cobra.Command{
		Use:       "funnel <on|off>",
		Short:     "Enable or disable public funnel access (restarts the daemon)",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"on", "off"},
		RunE: func(cmd *cobra.Command, args []string) error {
			on := args[0] == "on"
			store, err := openStore(cmd)
			if err != nil {
				return err
			}
			cfg, err := ensureConfig(store)
			if err != nil {
				return err
			}
			cfg.FunnelEnabled = on
			if err := store.WithLock(func() error { return store.SaveConfig(cfg) }); err != nil {
				return err
			}
			if on {
				fmt.Fprintln(cmd.OutOrStdout(), "WARNING: Funnel makes the source and all IPAs publicly downloadable by anyone with the URL.")
			}
			service, err := daemon.ServiceRunning()
			if err != nil {
				return err
			}
			switch {
			case service:
				if err := daemon.Stop(); err != nil {
					return err
				}
				if err := daemon.Start(); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "funnel %s (daemon restarted)\n", args[0])
			case daemon.ForegroundPid(store.Dir()) != 0:
				fmt.Fprintf(cmd.OutOrStdout(), "funnel %s — the daemon is running as a foreground process; restart it manually (Ctrl-C, then 'altserve serve') for the change to take effect\n", args[0])
			default:
				fmt.Fprintf(cmd.OutOrStdout(), "funnel %s (daemon not running; takes effect on next start)\n", args[0])
			}
			return nil
		},
	}
	return c
}

func newUpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "up",
		Short: "One-command deploy: install and start the daemon, then print the source URL",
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
			bin, err := os.Executable()
			if err != nil {
				return err
			}
			if err := daemon.Install(bin, dir); err != nil {
				return err
			}
			if err := daemon.Start(); err != nil {
				return err
			}
			url, err := waitForURL(cmd.Context(), dir)
			if err != nil {
				return err
			}
			sourceURL := strings.TrimRight(url, "/") + "/source.json"
			fmt.Fprintf(cmd.OutOrStdout(), "Source URL: %s\n", sourceURL)
			qrterminal.GenerateHalfBlock(sourceURL, qrterminal.M, cmd.OutOrStdout())
			fmt.Fprintln(cmd.OutOrStdout(), "add this source in AltStore")
			if st, _ := readStatus(filepath.Join(dir, "status.json")); st != nil && st.Funnel {
				fmt.Fprintln(cmd.OutOrStdout(), "WARNING: Funnel is on — the source and its IPAs are publicly downloadable by anyone with the URL.")
			}
			return nil
		},
	}
}

func newDownCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "down",
		Short: "Stop the daemon (keeps the state directory)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := daemon.Stop(); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "daemon stopped (state kept)")
			return nil
		},
	}
}

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show daemon and source status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return printStatus(cmd)
		},
	}
}

// printStatus prints the daemon's running state plus status.json contents.
func printStatus(cmd *cobra.Command) error {
	dir, err := stateDir(cmd)
	if err != nil {
		return err
	}
	service, err := daemon.ServiceRunning()
	if err != nil {
		return err
	}
	fg := daemon.ForegroundPid(dir)
	running := service || fg != 0
	st, _ := readStatus(filepath.Join(dir, "status.json"))
	if jsonOut(cmd) {
		out := map[string]any{"running": running, "service": service, "foregroundPid": fg}
		if st != nil {
			out["status"] = st
		}
		data, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return nil
	}
	w := cmd.OutOrStdout()
	switch {
	case service:
		fmt.Fprintln(w, "daemon: running (service)")
	case fg != 0:
		fmt.Fprintf(w, "daemon: running (pid %d, foreground)\n", fg)
	default:
		fmt.Fprintln(w, "daemon: not running")
	}
	if st != nil {
		fmt.Fprintf(w, "mode: %s\n", st.Mode)
		if st.URL != "" {
			fmt.Fprintf(w, "url: %s\n", st.URL)
		}
		fmt.Fprintf(w, "funnel: %v\n", st.Funnel)
		fmt.Fprintf(w, "apps: %d\n", st.Apps)
		if st.StartedAt != "" {
			fmt.Fprintf(w, "started: %s\n", st.StartedAt)
		}
	}
	return nil
}

// waitForURL polls <stateDir>/status.json until the daemon reports a URL
// (up to 90s), returning an actionable error on timeout.
func waitForURL(ctx context.Context, dir string) (string, error) {
	statusPath := filepath.Join(dir, "status.json")
	deadline := time.Now().Add(90 * time.Second)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var last *daemon.Status
	for {
		if st, err := readStatus(statusPath); err == nil {
			last = st
			if st.URL != "" {
				return st.URL, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
			if time.Now().After(deadline) {
				logPath := filepath.Join(dir, "logs", "daemon.err.log")
				if last != nil {
					return "", fmt.Errorf("daemon not reporting a URL yet (mode %s); if this is the first run, open the authentication URL printed in %s (or set TS_AUTHKEY), and make sure Funnel is enabled for this node in the Tailscale admin console, then run 'altserve up' again", last.Mode, logPath)
				}
				return "", fmt.Errorf("daemon not reporting yet; if this is the first run, open the authentication URL printed in %s (or set TS_AUTHKEY), and make sure Funnel is enabled for this node in the Tailscale admin console, then run 'altserve up' again", logPath)
			}
		}
	}
}

func readStatus(path string) (*daemon.Status, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st daemon.Status
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}
