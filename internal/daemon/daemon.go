// Package daemon runs the altserve HTTP server as a foreground process and
// manages its OS service integration: a launchd LaunchAgent on macOS and a
// systemd user unit on Linux.
//
// The daemon and the CLI share the state directory: the daemon serves what
// the CLI writes, and exposes its own liveness via <stateDir>/daemon.pid and
// <stateDir>/status.json so the CLI's up/status commands work without RPC.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/michaelkuc6/alt-serve/internal/server"
	"github.com/michaelkuc6/alt-serve/internal/state"
	"github.com/michaelkuc6/alt-serve/internal/ts"
)

// Options configures Run.
type Options struct {
	StateDir string
	Local    bool // --local: plain HTTP on Port, no tailscale at all
	Port     int  // local-mode port (default 8080)
	// FunnelOverride, when non-nil, overrides config.FunnelEnabled for this
	// run only (per-invocation funnel on/off without persisting).
	FunnelOverride *bool
	// Verbose re-enables tsnet's full diagnostic logging; quiet by default.
	Verbose bool
}

// Control lets a UI (the macOS status-bar tray) drive a running daemon
// in-process: toggling Funnel persists the config and switches the HTTPS
// listener live, with no process restart.
type Control struct {
	mu       sync.Mutex
	store    *state.Store
	local    bool
	funnel   bool
	switchCh chan bool // buffered 1; nil in local mode (no listener to switch)
}

// NewControl builds a control bound to the daemon's state store. It must be
// passed to RunWithControl for the switch channel to be consumed.
func NewControl(store *state.Store, local bool) *Control {
	return &Control{
		store:    store,
		local:    local,
		switchCh: make(chan bool, 1),
	}
}

// SetFunnel persists the new funnel setting and, outside local mode, asks the
// serve loop to switch listeners. Latest-wins: a stale pending switch is
// drained so a rapid double-toggle converges on the final value.
func (c *Control) SetFunnel(on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg, err := c.store.Config()
	if err != nil {
		return err
	}
	cfg.FunnelEnabled = on
	if err := c.store.SaveConfig(cfg); err != nil {
		return err
	}
	c.funnel = on
	if !c.local {
		select {
		case <-c.switchCh: // drain a stale pending switch
		default:
		}
		c.switchCh <- on
	}
	return nil
}

// Status is what the daemon writes to <stateDir>/status.json.
type Status struct {
	Pid       int    `json:"pid"`
	Mode      string `json:"mode"` // "funnel" | "tailnet" | "local"
	URL       string `json:"url"`  // resolved base URL ("" when none)
	Funnel    bool   `json:"funnel"`
	Apps      int    `json:"apps"`
	StartedAt string `json:"startedAt"` // RFC3339
}

// Run serves until ctx is cancelled. See RunWithControl.
func Run(ctx context.Context, opts Options) error {
	return RunWithControl(ctx, opts, nil)
}

// RunWithControl serves until ctx is cancelled: it opens the state store
// (writing a default config when none exists), takes a process-lifetime
// exclusive lock on <stateDir>/daemon.lock so a second daemon cannot start,
// serves HTTP (local, funnel, or tailnet-only), maintains daemon.pid and
// status.json, and shuts down gracefully on cancel. When ctrl is non-nil its
// switch channel is consumed so Funnel can be toggled live.
func RunWithControl(ctx context.Context, opts Options, ctrl *Control) error {
	if opts.StateDir == "" {
		return errors.New("daemon: empty state dir")
	}
	if opts.Port == 0 {
		opts.Port = 8080
	}
	store, err := state.Open(opts.StateDir)
	if err != nil {
		return fmt.Errorf("daemon: open state dir: %w", err)
	}
	cfg, err := store.Config()
	if err != nil {
		return fmt.Errorf("daemon: read config: %w", err)
	}
	if cfg.BaseURL != "" {
		u, perr := url.Parse(cfg.BaseURL)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("daemon: config baseURL %q is not an absolute http(s) URL", cfg.BaseURL)
		}
	}
	if cfg.SourceName == "" {
		cfg = state.DefaultConfig()
		if err := store.SaveConfig(cfg); err != nil {
			return fmt.Errorf("daemon: write default config: %w", err)
		}
	}

	lock, err := acquireLock(filepath.Join(opts.StateDir, "daemon.lock"))
	if err != nil {
		return fmt.Errorf("daemon: single-instance lock: %w (is another daemon running?)", err)
	}
	defer lock.Close()

	funnel := cfg.FunnelEnabled
	if opts.FunnelOverride != nil {
		funnel = *opts.FunnelOverride
	}
	if funnel && !opts.Local {
		log.Printf("altserve: WARNING: Funnel is ON — /source.json and every stored IPA are publicly downloadable by anyone with the URL")
	}

	var tsrv *ts.Server
	if !opts.Local {
		tsrv = ts.New(cfg, opts.StateDir)
		if opts.Verbose {
			tsrv.Logf = log.Printf
		}
	}
	resolver := &baseResolver{cfgBase: cfg.BaseURL, tsrv: tsrv}

	handler := server.New(store, server.Options{
		BaseURL: resolver.resolve,
		Version: "dev",
	})

	pidPath := filepath.Join(opts.StateDir, "daemon.pid")
	if err := os.WriteFile(pidPath, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600); err != nil {
		return fmt.Errorf("daemon: write pid file: %w", err)
	}
	defer os.Remove(pidPath)

	status := &Status{
		Pid:       os.Getpid(),
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	statusPath := filepath.Join(opts.StateDir, "status.json")
	var statusMu sync.Mutex
	writeStatus := func() {
		statusMu.Lock()
		status.URL = resolver.resolve()
		if apps, err := store.Apps(); err == nil {
			status.Apps = len(apps)
		}
		data, err := json.MarshalIndent(status, "", "  ")
		statusMu.Unlock()
		if err == nil {
			_ = atomicFileWrite(statusPath, append(data, '\n'))
		}
	}
	updateMode := func(mode string, f bool) {
		statusMu.Lock()
		status.Mode = mode
		status.Funnel = f
		statusMu.Unlock()
	}

	stopTicker := make(chan struct{})
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				writeStatus()
			case <-stopTicker:
				return
			}
		}
	}()

	if opts.Local {
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", opts.Port))
		if err != nil {
			close(stopTicker)
			return fmt.Errorf("daemon: listen on :%d: %w", opts.Port, err)
		}
		updateMode("local", false)
		writeStatus()
		log.Printf("altserve: WARNING: local mode binds :%d on all interfaces with no authentication — the source and all IPAs are reachable by anyone on the connected network", opts.Port)
		log.Printf("altserve: serving (local mode)")
		httpServer := newHTTPServer(handler)
		serveErr := make(chan error, 1)
		go func() { serveErr <- httpServer.Serve(ln) }()
		select {
		case <-ctx.Done():
			close(stopTicker)
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpServer.Shutdown(shutdownCtx)
			return nil
		case err := <-serveErr:
			close(stopTicker)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("daemon: serve: %w", err)
			}
			return nil
		}
	}

	// Tailscale mode: a switchable serve loop so a Funnel toggle from the
	// tray (or any Control) swaps the HTTPS listener without a restart.
	if ctrl == nil {
		ctrl = NewControl(store, false)
	}
	ctrl.mu.Lock()
	ctrl.funnel = funnel
	ctrl.mu.Unlock()

	// Publish the intended mode before joining the tailnet: the CLI's
	// secret-scan gate (publicServing) reads status.json, and 'serve
	// --funnel' must not look private during the join window.
	m := "tailnet"
	if funnel {
		m = "funnel"
	}
	updateMode(m, funnel)
	writeStatus()

	if err := tsrv.Up(ctx); err != nil {
		close(stopTicker)
		return err
	}
	for {
		var ln net.Listener
		if funnel {
			ln, err = tsrv.ListenFunnel(ctx, ":443")
		} else {
			ln, err = tsrv.ListenTLS(ctx, ":443")
		}
		if err != nil {
			close(stopTicker)
			return err
		}
		httpServer := newHTTPServer(handler)
		serveErr := make(chan error, 1)
		go func(hs *http.Server, l net.Listener) { serveErr <- hs.Serve(l) }(httpServer, ln)

		mode := "tailnet"
		if funnel {
			mode = "funnel"
		}
		updateMode(mode, funnel)
		writeStatus()
		log.Printf("altserve: serving (%s mode)", mode)

		reopen := false
		for !reopen {
			select {
			case <-ctx.Done():
				close(stopTicker)
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = httpServer.Shutdown(shutdownCtx)
				_ = tsrv.Close()
				return nil
			case err := <-serveErr:
				if err != nil && !errors.Is(err, http.ErrServerClosed) {
					close(stopTicker)
					return fmt.Errorf("daemon: serve: %w", err)
				}
				reopen = true // listener closed (e.g. by a switch); reopen below
			case newFunnel := <-ctrl.switchCh:
				if newFunnel == funnel {
					continue // duplicate toggle; keep serving
				}
				funnel = newFunnel
				_ = httpServer.Close() // stop Serve; loop reopens in the new mode
				reopen = true
			}
		}
	}
}

// newHTTPServer builds the HTTP server with connection timeouts: the Funnel
// listener is reachable from the public internet, and with zero timeouts a
// client could hold connections open indefinitely (slowloris / connection
// exhaustion). WriteTimeout is generous so multi-hundred-MB IPA downloads
// stream to completion.
func newHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

// atomicFileWrite writes data to path via a private temp file + rename, so
// status.json is never observed torn by readers.
func atomicFileWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// baseResolver memoizes the resolved base URL for a short TTL. In ts mode the
// funnel URL is re-resolved periodically so a node rename or re-enrollment
// (new DNS name) doesn't leave status.json and source.json pointing at a
// stale host forever; while the node is still connecting it returns "" so the
// HTTP layer falls back to request-derived URLs.
type baseResolver struct {
	cfgBase string // explicit override from config
	tsrv    *ts.Server

	mu       sync.Mutex
	cached   string
	cachedAt time.Time
}

func (r *baseResolver) resolve() string {
	if r.cfgBase != "" {
		return r.cfgBase
	}
	if r.tsrv == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cached != "" && time.Since(r.cachedAt) < 30*time.Second {
		return r.cached
	}
	if u, err := r.tsrv.FunnelURL(context.Background()); err == nil && u != "" {
		r.cached = u
		r.cachedAt = time.Now()
	}
	return r.cached
}
