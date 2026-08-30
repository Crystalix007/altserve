package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelkuc6/alt-serve/internal/daemon"
	"github.com/michaelkuc6/alt-serve/internal/ipa"
	"github.com/michaelkuc6/alt-serve/internal/state"
)

func newAppCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "app",
		Short: "Manage apps in the source",
	}
	c.AddCommand(newAppAddCmd(), newAppPushCmd(), newAppListCmd(), newAppInfoCmd(), newAppRemoveCmd())
	return c
}

func newAppAddCmd() *cobra.Command {
	var name, developer, subtitle, description, iconPath, entitlements, notes string
	var certify bool
	c := &cobra.Command{
		Use:   "add <app.ipa>",
		Short: "Add a new app from an IPA",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ex, err := ipa.Extract(args[0])
			if err != nil {
				return err
			}
			id := ex.Metadata.BundleIdentifier
			store, err := openStore(cmd)
			if err != nil {
				return err
			}
			if _, err := store.GetApp(id); err == nil {
				return fmt.Errorf("app %q already exists; use 'altserve app push' to add a build", id)
			}
			if err := checkSecrets(cmd, args[0], certify, publicServing(store)); err != nil {
				return err
			}
			appName := ex.Metadata.Name
			if name != "" {
				appName = name
			}
			app := &state.App{
				Name:             appName,
				BundleIdentifier: id,
				DeveloperName:    developer,
				Subtitle:         subtitle,
				Description:      description,
				Privacy:          ex.Metadata.Privacy,
				Entitlements:     splitCSV(entitlements),
			}
			icon, err := resolveIcon(ex.Icon, iconPath)
			if err != nil {
				return err
			}
			return store.WithLock(func() error {
				// The existence check and the writes share the lock so two
				// concurrent adds can't both pass the check.
				if _, err := store.GetApp(id); err == nil {
					return fmt.Errorf("app %q already exists; use 'altserve app push' to add a build", id)
				}
				if err := store.AddApp(app); err != nil {
					return err
				}
				if len(icon) > 0 {
					if err := store.WriteIcon(id, icon); err != nil {
						return err
					}
				}
				if err := store.AddBuild(id, state.Build{
					Version:            ex.Metadata.Version,
					BuildVersion:       ex.Metadata.BuildVersion,
					MinOSVersion:       ex.Metadata.MinimumOSVersion,
					Date:               time.Now(),
					Notes:              notes,
					CertifiedNoSecrets: certify,
				}, args[0], false); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "added %s (%s) v%s (%s)\n",
					cleanTerm(appName), cleanTerm(id), ex.Metadata.Version, ex.Metadata.BuildVersion)
				return nil
			})
		},
	}
	c.Flags().StringVar(&name, "name", "", "display name (default: from IPA)")
	c.Flags().StringVar(&developer, "developer", "", "developer name")
	c.Flags().StringVar(&subtitle, "subtitle", "", "short subtitle")
	c.Flags().StringVar(&description, "description", "", "full description")
	c.Flags().StringVar(&iconPath, "icon", "", "icon PNG file (default: largest PNG from IPA)")
	c.Flags().StringVar(&entitlements, "entitlements", "", "comma-separated entitlements override")
	c.Flags().StringVar(&notes, "notes", "", "release notes for this build")
	c.Flags().BoolVar(&certify, "certify-no-secrets", false, "certify that this IPA contains no secrets you are unwilling to publish (recorded on the build; required to override scan findings on a public source)")
	return c
}

func newAppPushCmd() *cobra.Command {
	var force bool
	var iconPath, notes string
	var certify bool
	c := &cobra.Command{
		Use:   "push <app.ipa>",
		Short: "Push a new build of an existing app",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ex, err := ipa.Extract(args[0])
			if err != nil {
				return err
			}
			id := ex.Metadata.BundleIdentifier
			store, err := openStore(cmd)
			if err != nil {
				return err
			}
			return store.WithLock(func() error {
				app, err := store.GetApp(id)
				if err != nil {
					return fmt.Errorf("no app with bundle id %q; add it first with 'altserve app add'", cleanTerm(id))
				}
				if err := checkSecrets(cmd, args[0], certify, publicServing(store)); err != nil {
					return err
				}
				if err := store.AddBuild(id, state.Build{
					Version:            ex.Metadata.Version,
					BuildVersion:       ex.Metadata.BuildVersion,
					MinOSVersion:       ex.Metadata.MinimumOSVersion,
					Date:               time.Now(),
					Notes:              notes,
					CertifiedNoSecrets: certify,
				}, args[0], force); err != nil {
					return err
				}
				if !app.HasIcon {
					icon, err := resolveIcon(ex.Icon, iconPath)
					if err != nil {
						return err
					}
					if len(icon) > 0 {
						if err := store.WriteIcon(id, icon); err != nil {
							return err
						}
					}
				}
				fmt.Fprintf(cmd.OutOrStdout(), "pushed %s v%s (%s)\n",
					cleanTerm(app.Name), ex.Metadata.Version, ex.Metadata.BuildVersion)
				return nil
			})
		},
	}
	c.Flags().BoolVar(&force, "force", false, "replace an existing build with the same version")
	c.Flags().StringVar(&iconPath, "icon", "", "icon PNG file (only used when the app has no icon yet)")
	c.Flags().StringVar(&notes, "notes", "", "release notes for this build")
	c.Flags().BoolVar(&certify, "certify-no-secrets", false, "certify that this IPA contains no secrets you are unwilling to publish (recorded on the build; required to override scan findings on a public source)")
	return c
}

func newAppListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List apps in the source",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := openStore(cmd)
			if err != nil {
				return err
			}
			apps, err := store.Apps()
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				data, err := json.MarshalIndent(apps, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(data))
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tBUNDLE ID\tVERSION\tBUILDS\tSIZE\tUPDATED")
			for _, a := range apps {
				latest := "—"
				size := int64(0)
				updated := ""
				if len(a.Builds) > 0 {
					b := a.Builds[0]
					latest = fmt.Sprintf("v%s (%s)", b.Version, b.BuildVersion)
					size = b.Size
					updated = b.Date.Format("2006-01-02 15:04")
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n",
					cleanTerm(a.Name), cleanTerm(a.BundleIdentifier), latest, len(a.Builds), humanSize(size), updated)
			}
			return w.Flush()
		},
	}
}

func newAppInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info <bundleID>",
		Short: "Show an app's details and builds",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := openStore(cmd)
			if err != nil {
				return err
			}
			app, err := store.GetApp(args[0])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				data, err := json.MarshalIndent(app, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(data))
				return nil
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "name: %s\n", cleanTerm(app.Name))
			fmt.Fprintf(w, "id: %s\n", cleanTerm(app.BundleIdentifier))
			if app.DeveloperName != "" {
				fmt.Fprintf(w, "developer: %s\n", cleanTerm(app.DeveloperName))
			}
			if app.Subtitle != "" {
				fmt.Fprintf(w, "subtitle: %s\n", cleanTerm(app.Subtitle))
			}
			if app.Description != "" {
				fmt.Fprintf(w, "description: %s\n", cleanTerm(app.Description))
			}
			if len(app.Entitlements) > 0 {
				fmt.Fprintf(w, "entitlements: %s\n", cleanTerm(strings.Join(app.Entitlements, ", ")))
			}
			keys := make([]string, 0, len(app.Privacy))
			for k := range app.Privacy {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(w, "privacy: %s = %s\n", cleanTerm(k), cleanTerm(app.Privacy[k]))
			}
			for _, b := range app.Builds {
				fmt.Fprintf(w, "build v%s (%s) %s %s", b.Version, b.BuildVersion,
					b.Date.Format("2006-01-02 15:04"), humanSize(b.Size))
				if b.Notes != "" {
					fmt.Fprintf(w, " %q", b.Notes)
				}
				if b.CertifiedNoSecrets {
					fmt.Fprintf(w, " certified: no secrets")
				}
				fmt.Fprintf(w, " sha256 %s\n", b.SHA256)
			}
			return nil
		},
	}
}

func newAppRemoveCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "remove <bundleID>",
		Short: "Remove an app and all of its builds",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if !yes {
				fi, err := os.Stdin.Stat()
				if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
					return errors.New("removing an app needs confirmation: pass --yes (stdin is not a terminal)")
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Remove %s? [y/N] ", cleanTerm(id))
				line, err := bufio.NewReader(os.Stdin).ReadString('\n')
				if err != nil {
					return err
				}
				if !strings.EqualFold(strings.TrimSpace(line), "y") {
					fmt.Fprintln(cmd.OutOrStdout(), "aborted")
					return nil
				}
			}
			store, err := openStore(cmd)
			if err != nil {
				return err
			}
			return store.WithLock(func() error {
				if err := store.RemoveApp(id); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", cleanTerm(id))
				return nil
			})
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "skip the confirmation prompt")
	return c
}

// publicServing reports whether pushes are effectively public: the live
// daemon's funnel state when one is running (covers 'serve --funnel'
// transient runs), else the persisted config.
func publicServing(store *state.Store) bool {
	alive := daemon.ForegroundPid(store.Dir()) != 0
	if !alive {
		if s, err := daemon.ServiceRunning(); err == nil {
			alive = s
		}
	}
	if alive {
		if st, err := readStatus(filepath.Join(store.Dir(), "status.json")); err == nil {
			return st.Funnel
		}
	}
	cfg, err := store.Config()
	if err != nil {
		return false
	}
	return cfg.FunnelEnabled
}

// checkSecrets enforces the reachability-aware secret policy:
//
//   - private source (tailnet-only): no ceremony — the scan is skipped and
//     certification is never needed.
//   - public source (Funnel on): the scan runs; high-signal findings block
//     the push unless the operator certifies with --certify-no-secrets, in
//     which case the contradiction is surfaced but the assertion stands.
//
// It must be called before any state mutation so a blocked push leaves the
// registry untouched.
func checkSecrets(cmd *cobra.Command, ipaPath string, certified, public bool) error {
	if !public {
		return nil
	}
	findings, err := ipa.ScanSecrets(ipaPath)
	if err != nil || len(findings) == 0 {
		return nil
	}
	if !certified {
		fmt.Fprintln(cmd.OutOrStdout(), "SECURITY: refusing push — the source is publicly reachable (Funnel on) and this IPA contains:")
		for _, f := range findings {
			fmt.Fprintf(cmd.OutOrStdout(), "  - %s\n", f)
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Remove the secrets, or push with --certify-no-secrets to record that you accept the exposure.")
		return errors.New("potential secrets in a publicly reachable IPA; use --certify-no-secrets to override")
	}
	fmt.Fprintln(cmd.OutOrStdout(), "SECURITY: you certified this IPA contains no secrets, but the scan found:")
	for _, f := range findings {
		fmt.Fprintf(cmd.OutOrStdout(), "  - %s\n", f)
	}
	fmt.Fprintln(cmd.OutOrStdout(), "NOTE: certification recorded — double-check these findings before publishing.")
	return nil
}

// cleanTerm strips control characters from values printed to a terminal, so
// IPA metadata (bundle ids, display names) can't inject ANSI escapes or fake
// prompts into operator output.
func cleanTerm(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// resolveIcon returns the icon bytes: the --icon file when given, otherwise
// the icon extracted from the IPA.
func resolveIcon(extracted []byte, iconPath string) ([]byte, error) {
	if iconPath != "" {
		data, err := os.ReadFile(iconPath)
		if err != nil {
			return nil, fmt.Errorf("read icon: %w", err)
		}
		return data, nil
	}
	return extracted, nil
}

// splitCSV splits a comma-separated flag value into trimmed entries; returns
// nil for an empty value.
func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
