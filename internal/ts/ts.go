// Package ts wraps tailscale.com/tsnet for the altserve daemon: joining the
// tailnet, serving HTTPS via Funnel (tailnet + public internet) or
// tailnet-only TLS, and discovering the node's funnel URL for the source JSON
// and the 'up' command.
//
// Authentication is optional: with no TS_AUTHKEY set, the first run prints an
// interactive login URL (via tsnet's UserLogf) to add the node to the
// tailnet. The node key is then cached in the tsnet state dir
// (<stateDir>/tsnet), so subsequent launches authenticate automatically.
// TSNET_FORCE_LOGIN=1 forces a fresh login; an OAuth client secret via
// TS_CLIENT_SECRET also works.
package ts

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"

	"tailscale.com/tsnet"

	"github.com/michaelkuc6/alt-serve/internal/state"
)

// Server wraps a tsnet server.
type Server struct {
	// Logf receives tsnet's verbose diagnostic stream (backend, wireguard,
	// control-plane chatter). Quiet by default — pass the daemon's --verbose
	// flag to re-enable it. Errors still surface through returned errors.
	Logf func(format string, args ...any)
	// UserLogf receives tsnet's user-facing messages: the first-run
	// interactive login URL and login state changes. Always on (defaults to
	// log.Printf) so the authentication link is never swallowed by the quiet
	// diagnostic stream.
	UserLogf func(format string, args ...any)

	srv     *tsnet.Server
	setup   error // fatal setup failure (e.g. tsnet state dir not creatable)
	started bool  // tsnet server fully started; Close is only safe afterwards
	closed  bool
}

// New creates the wrapper. The tsnet state directory <stateDir>/tsnet is
// created up front because tsnet requires it to already exist. The tailnet
// hostname comes from cfg.Hostname. A failure to create the state directory
// is captured and surfaces from the first operation instead of here.
func New(cfg state.Config, stateDir string) *Server {
	dir := filepath.Join(stateDir, "tsnet")
	quiet := func(string, ...any) {}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return &Server{
			Logf:     quiet,
			UserLogf: log.Printf,
			setup:    fmt.Errorf("tailscale: create state dir %s: %w", dir, err),
		}
	}
	// Harden a pre-existing dir; tsnet skips its own 0700 hardening when the
	// dir is not named "tailscale", so altserve must own the mode.
	_ = os.Chmod(dir, 0o700)
	return &Server{
		Logf:     quiet,
		UserLogf: log.Printf,
		srv: &tsnet.Server{
			Hostname: cfg.Hostname,
			Dir:      dir,
		},
	}
}

// Up connects to the tailnet and blocks until the node is running. On failure
// the error includes actionable guidance for authentication.
func (s *Server) Up(ctx context.Context) error {
	if s.setup != nil {
		return s.setup
	}
	s.srv.Logf = s.Logf
	s.srv.UserLogf = s.UserLogf
	// On first run (no auth key, no cached node key) Up blocks while waiting
	// for the user to open the printed authentication URL; the node key is
	// then cached in the tsnet state dir so later launches skip login.
	if _, err := s.srv.Up(ctx); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("tailscale: join tailnet: %w (on first run, open the authentication URL printed above; alternatively set TS_AUTHKEY or TS_CLIENT_SECRET; then ensure the node is approved in the admin console)", err)
		}
		return fmt.Errorf("tailscale: join tailnet: %w (open the printed authentication URL on first run, or set TS_AUTHKEY / TS_CLIENT_SECRET; ensure the node is approved in the admin console)", err)
	}
	s.started = true
	return nil
}

// ListenFunnel returns a TLS listener on addr (e.g. ":443") that accepts
// connections from the tailnet and the public internet via Funnel. Funnel
// must be enabled for this node in the admin console, and only supports tcp
// on ports 443, 8443 and 10000.
//
// The ctx parameter is kept for API stability; the underlying tsnet API has
// no context (funnel listens are configured directly on the node).
func (s *Server) ListenFunnel(ctx context.Context, addr string) (net.Listener, error) {
	if s.setup != nil {
		return nil, s.setup
	}
	if s.closed {
		return nil, fmt.Errorf("tailscale: server closed")
	}
	s.srv.Logf = s.Logf
	s.srv.UserLogf = s.UserLogf
	ln, err := s.srv.ListenFunnel("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tailscale: enable funnel on %s: %w (enable Funnel for this node at https://login.tailscale.com/admin/servers; funnel supports tcp on ports 443, 8443 and 10000)", addr, err)
	}
	s.started = true
	return ln, nil
}

// ListenTLS returns a TLS listener on addr for tailnet-only HTTPS.
//
// The ctx parameter is kept for API stability; the underlying tsnet API has
// no context.
func (s *Server) ListenTLS(ctx context.Context, addr string) (net.Listener, error) {
	if s.setup != nil {
		return nil, s.setup
	}
	if s.closed {
		return nil, fmt.Errorf("tailscale: server closed")
	}
	s.srv.Logf = s.Logf
	s.srv.UserLogf = s.UserLogf
	ln, err := s.srv.ListenTLS("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tailscale: listen on %s: %w", addr, err)
	}
	s.started = true
	return ln, nil
}

// DNSName returns the node's MagicDNS name without the trailing dot
// (e.g. "altserve.tail1234.ts.net"), or "" when the node has no DNS name yet.
func (s *Server) DNSName(ctx context.Context) (string, error) {
	if s.srv == nil {
		return "", s.setup
	}
	lc, err := s.srv.LocalClient()
	if err != nil {
		return "", fmt.Errorf("tailscale: local client: %w", err)
	}
	st, err := lc.Status(ctx)
	if err != nil {
		return "", fmt.Errorf("tailscale: status: %w", err)
	}
	if st.Self == nil || st.Self.DNSName == "" {
		return "", nil
	}
	return strings.TrimSuffix(st.Self.DNSName, "."), nil
}

// FunnelURL returns "https://<dnsname>/", or "" when the node has no DNS
// name yet.
func (s *Server) FunnelURL(ctx context.Context) (string, error) {
	name, err := s.DNSName(ctx)
	if err != nil {
		return "", err
	}
	if name == "" {
		return "", nil
	}
	return "https://" + name + "/", nil
}

// Close shuts the tsnet server down. tsnet only permits Close after the
// server has started, so a never-started server is a no-op. Safe to call
// more than once.
func (s *Server) Close() error {
	if s.closed || !s.started {
		return nil
	}
	s.closed = true
	return s.srv.Close()
}
