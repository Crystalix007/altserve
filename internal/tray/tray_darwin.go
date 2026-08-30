//go:build darwin

// The macOS status-bar menu. Run must be called from the main goroutine:
// fyne.io/systray's darwin loop calls [NSApp run], which AppKit requires on
// the main thread. The daemon itself runs alongside in a goroutine (see the
// serve command).
package tray

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/systray"

	"github.com/michaelkuc6/alt-serve/internal/daemon"
	"github.com/michaelkuc6/alt-serve/internal/state"
)

//go:embed icon.png
var iconPNG []byte

// Run blocks until the tray quits, then cancels the daemon. It must run on
// the main goroutine (AppKit requirement).
func Run(ctx context.Context, opts Options) error {
	var (
		liveItem   *systray.MenuItem
		funnelItem *systray.MenuItem
		copyURL    *systray.MenuItem
		openURL    *systray.MenuItem
		openState  *systray.MenuItem
		quitItem   *systray.MenuItem
	)

	systray.Run(func() {
		systray.SetIcon(iconPNG)
		systray.SetTemplateIcon(iconPNG, iconPNG) // monochrome glyph: adapts to dark/light menu bar
		systray.SetTooltip("altserve " + opts.Version)

		systray.AddMenuItem("altserve: personal AltStore source", "") // static title, clickable (not dimmed)
		liveItem = systray.AddMenuItem("starting…", "")
		liveItem.Disable()
		systray.AddSeparator()
		funnelItem = systray.AddMenuItem("Funnel: …", "Serve to the public internet via Tailscale Funnel")
		copyURL = systray.AddMenuItem("Copy source URL", "")
		openURL = systray.AddMenuItem("Open source URL", "")
		openState = systray.AddMenuItem("Open state directory", "")
		systray.AddSeparator()
		quitItem = systray.AddMenuItem("Quit altserve", "")

		go handleClicks(opts, funnelItem, copyURL, openURL, openState, quitItem)
		go refreshLoop(opts, liveItem, funnelItem)
		go monitor(opts)
	}, func() {
		if opts.Cancel != nil {
			opts.Cancel()
		}
	})
	return nil
}

// monitor quits the tray when the daemon exits. The daemon exits on its own
// error or on context cancellation (SIGINT in the terminal), so this one
// signal covers both paths; quitting the tray from the menu calls
// opts.Cancel, which stops the daemon and closes DaemonDone in turn.
func monitor(opts Options) {
	<-opts.DaemonDone
	systray.Quit()
}

func handleClicks(opts Options, funnelItem, copyURL, openURL, openState, quitItem *systray.MenuItem) {
	go func() {
		for range funnelItem.ClickedCh {
			cfg, err := opts.Store.Config()
			if err != nil {
				continue
			}
			if err := opts.Control.SetFunnel(!cfg.FunnelEnabled); err != nil {
				fmt.Fprintln(os.Stderr, "altserve: toggle funnel:", err)
			}
		}
	}()
	go func() {
		for range copyURL.ClickedCh {
			if u := sourceURL(opts.Store); safeURL(u) {
				copyToClipboard(u)
			}
		}
	}()
	go func() {
		for range openURL.ClickedCh {
			if u := sourceURL(opts.Store); safeURL(u) {
				_ = exec.Command("open", u).Run()
			}
		}
	}()
	go func() {
		for range openState.ClickedCh {
			_ = exec.Command("open", opts.Store.Dir()).Run()
		}
	}()
	go func() {
		for range quitItem.ClickedCh {
			// Cancel the daemon BEFORE quitting: fyne's darwin quit path
			// ([NSApp stop:]) ends the run loop without ever invoking the
			// onExit callback, so relying on onExit left the daemon running
			// and the process — and its status item — alive forever.
			if opts.Cancel != nil {
				opts.Cancel()
			}
			systray.Quit()
		}
	}()
}

// refreshLoop keeps the live status line and the Funnel toggle label
// current. The static title line above them never changes.
func refreshLoop(opts Options, liveItem, funnelItem *systray.MenuItem) {
	refresh(opts, liveItem, funnelItem)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		refresh(opts, liveItem, funnelItem)
	}
}

func refresh(opts Options, liveItem, funnelItem *systray.MenuItem) {
	st, _ := readStatus(filepath.Join(opts.Store.Dir(), "status.json"))
	if st == nil {
		liveItem.SetTitle("not serving")
		return
	}
	label := "not serving"
	if st.URL != "" {
		label = fmt.Sprintf("%s · %s", st.Mode, strings.TrimSuffix(st.URL, "/"))
	}
	liveItem.SetTitle(cleanLabel(label))
	if st.Funnel {
		funnelItem.SetTitle("Funnel: on")
	} else {
		funnelItem.SetTitle("Funnel: off")
	}
}

func sourceURL(store *state.Store) string {
	st, _ := readStatus(filepath.Join(store.Dir(), "status.json"))
	if st == nil || st.URL == "" {
		return ""
	}
	return strings.TrimRight(st.URL, "/") + "/source.json"
}

func copyToClipboard(s string) {
	cmd := exec.Command("pbcopy")
	cmd.Stdin = strings.NewReader(s)
	_ = cmd.Run()
}

// safeURL gates the tray's open/copy actions on http(s): a crafted
// status.json must not be able to launch arbitrary URL schemes in the
// operator's GUI session.
func safeURL(u string) bool {
	p, err := url.Parse(u)
	return err == nil && (p.Scheme == "http" || p.Scheme == "https")
}

// cleanLabel strips control characters from strings shown in the menu.
func cleanLabel(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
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
