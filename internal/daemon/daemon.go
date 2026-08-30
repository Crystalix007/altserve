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

// Run serves until ctx is cancelled. It opens the state store (writing a
// default config when none exists), takes a process-lifetime exclusive lock
// on <stateDir>/daemon.lock so a second daemon cannot start, serves HTTP,
// maintains daemon.pid and status.json, and shuts down gracefully on cancel.
func Run(ctx context.Context, opts Options) error {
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

	mode := "tailnet"
	if opts.Local {
		mode = "local"
	} else if funnel {
		mode = "funnel"
	}

	var tsrv *ts.Server
	if !opts.Local {
		tsrv = ts.New(cfg, opts.StateDir)
		tsrv.Logf = log.Printf
	}
	resolver := &baseResolver{cfgBase: cfg.BaseURL, tsrv: tsrv}

	handler := server.New(store, server.Options{
		BaseURL: resolver.resolve,
		Version: "dev",
	})

	var ln net.Listener
	if opts.Local {
		ln, err = net.Listen("tcp", fmt.Sprintf(":%d", opts.Port))
		if err != nil {
			return fmt.Errorf("daemon: listen on :%d: %w", opts.Port, err)
		}
	} else {
		if err := tsrv.Up(ctx); err != nil {
			return err
		}
		if funnel {
			ln, err = tsrv.ListenFunnel(ctx, ":443")
		} else {
			ln, err = tsrv.ListenTLS(ctx, ":443")
		}
		if err != nil {
			return err
		}
	}

	httpServer := &http.Server{Handler: handler}

	pidPath := filepath.Join(opts.StateDir, "daemon.pid")
	if err := os.WriteFile(pidPath, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644); err != nil {
		return fmt.Errorf("daemon: write pid file: %w", err)
	}
	defer os.Remove(pidPath)

	status := &Status{
		Pid:       os.Getpid(),
		Mode:      mode,
		Funnel:    funnel,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	statusPath := filepath.Join(opts.StateDir, "status.json")
	writeStatus := func() {
		status.URL = resolver.resolve()
		if apps, err := store.Apps(); err == nil {
			status.Apps = len(apps)
		}
		if data, err := json.MarshalIndent(status, "", "  "); err == nil {
			_ = os.WriteFile(statusPath, append(data, '\n'), 0o644)
		}
	}
	writeStatus()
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

	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(ln) }()
	log.Printf("altserve: serving (%s mode)", mode)

	select {
	case <-ctx.Done():
		close(stopTicker)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("altserve: shutdown: %v", err)
		}
		if tsrv != nil {
			_ = tsrv.Close()
		}
		return nil
	case err := <-serveErr:
		close(stopTicker)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("daemon: serve: %w", err)
		}
		return nil
	}
}

// baseResolver memoizes the resolved base URL. In ts mode the first
// successful FunnelURL lookup is cached; while the node is still connecting
// it returns "" so the HTTP layer falls back to request-derived URLs.
type baseResolver struct {
	cfgBase string // explicit override from config
	tsrv    *ts.Server

	mu     sync.Mutex
	cached string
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
	if r.cached != "" {
		return r.cached
	}
	if u, err := r.tsrv.FunnelURL(context.Background()); err == nil {
		r.cached = u
	}
	return r.cached
}
