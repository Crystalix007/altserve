// Package server implements the HTTP layer that serves the AltStore source,
// stored IPAs, icons, a health endpoint, and a landing page. The source is
// regenerated per request so URLs always reflect the current base URL
// (funnel URL / tailnet URL / explicit override).
package server

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/michaelkuc6/alt-serve/internal/source"
	"github.com/michaelkuc6/alt-serve/internal/state"
)

// Options configures the server.
type Options struct {
	// BaseURL is called per request to get the absolute base URL for
	// generated links (e.g. https://altserve.tail1234.ts.net). When it
	// returns an empty string, the server derives scheme+host from the
	// request itself (https when r.TLS != nil, else http) so --local mode
	// works without any config.
	BaseURL func() string
	// Version is shown on the landing page and in /healthz.
	Version string
}

type server struct {
	store *state.Store
	opts  Options
}

// New builds the handler.
func New(store *state.Store, opts Options) http.Handler {
	return &server{store: store, opts: opts}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	p := r.URL.Path
	switch {
	case p == "/source.json":
		s.serveSource(w, r)
	case p == "/healthz":
		s.serveHealthz(w, r)
	case p == "/":
		s.serveIndex(w, r)
	case strings.HasPrefix(p, "/icons/"):
		if id, ok := singleSegment(strings.TrimPrefix(p, "/icons/"), ".png"); ok {
			s.serveIcon(w, r, id)
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case strings.HasPrefix(p, "/apps/"):
		if bundleID, segment, ok := parseAppPath(p); ok {
			s.serveIPA(w, r, bundleID, segment)
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

// baseURL returns the absolute base URL for generated links: the per-request
// override when set, otherwise scheme+host derived from the request.
func (s *server) baseURL(r *http.Request) string {
	if s.opts.BaseURL != nil {
		if b := s.opts.BaseURL(); b != "" {
			return strings.TrimRight(b, "/")
		}
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *server) serveSource(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.Config()
	if err != nil {
		log.Printf("altserve: source: config: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	apps, err := s.store.Apps()
	if err != nil {
		log.Printf("altserve: source: apps: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	data, err := source.Encode(source.Build(cfg, apps, s.baseURL(r)))
	if err != nil {
		log.Printf("altserve: source: encode: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	// no-store: a caching intermediary must never serve a stale or poisoned
	// /source.json (the URL generation depends on the request Host).
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(data)
}

type healthz struct {
	OK     bool   `json:"ok"`
	Apps   int    `json:"apps"`
	Funnel bool   `json:"funnel"`
	URL    string `json:"url"`
}

func (s *server) serveHealthz(w http.ResponseWriter, r *http.Request) {
	apps, err := s.store.Apps()
	n := 0
	if err == nil {
		n = len(apps)
	}
	cfg, _ := s.store.Config()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, healthz{
		OK:     true,
		Apps:   n,
		Funnel: cfg.FunnelEnabled,
		URL:    s.baseURL(r),
	})
}

func (s *server) serveIcon(w http.ResponseWriter, r *http.Request, bundleID string) {
	if _, err := s.store.GetApp(bundleID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "icon not found"})
		return
	}
	iconPath := s.store.IconPath(bundleID)
	if iconPath == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "icon not found"})
		return
	}
	f, err := s.openContained(iconPath)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "icon not found"})
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	w.Header().Set("Content-Type", "image/png")
	http.ServeContent(w, r, "icon.png", info.ModTime(), f)
}

func (s *server) serveIPA(w http.ResponseWriter, r *http.Request, bundleID, segment string) {
	ipaPath, err := s.store.BuildPathFromSegment(bundleID, segment)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "app not found"})
		return
	}
	f, err := s.openContained(ipaPath)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "app not found"})
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "app.ipa", info.ModTime(), f)
}

// openContained opens path refusing symlinks that resolve outside the state
// dir: a compromised state dir must not be able to turn arbitrary
// operator-readable files into public downloads over the funnel.
func (s *server) openContained(path string) (*os.File, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	base := s.store.Dir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	if real != base && !strings.HasPrefix(real, base+string(os.PathSeparator)) {
		return nil, fmt.Errorf("refusing to serve %s: resolves outside the state dir", path)
	}
	return os.Open(real)
}

func (s *server) serveIndex(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.Config()
	if err != nil {
		cfg = state.Config{}
	}
	apps, err := s.store.Apps()
	if err != nil {
		apps = nil
	}
	base := s.baseURL(r)

	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html><head><meta charset=\"utf-8\"><title>")
	b.WriteString(html.EscapeString(cfg.SourceName))
	b.WriteString("</title></head><body>\n<h1>")
	b.WriteString(html.EscapeString(cfg.SourceName))
	b.WriteString("</h1>\n")
	if base != "" {
		sourceURL := base + "/source.json"
		b.WriteString(`<p>Add this source in AltStore: <a href="`)
		b.WriteString(html.EscapeString(sourceURL))
		b.WriteString(`">`)
		b.WriteString(html.EscapeString(sourceURL))
		b.WriteString("</a></p>\n")
	}
	b.WriteString("<table border=\"1\" cellpadding=\"6\"><tr><th>App</th><th>Bundle ID</th><th>Latest version</th><th>Builds</th></tr>\n")
	for _, a := range apps {
		latest := "—"
		if len(a.Builds) > 0 {
			latest = a.Builds[0].Version + " (" + a.Builds[0].BuildVersion + ")"
		}
		b.WriteString("<tr><td>")
		b.WriteString(html.EscapeString(a.Name))
		b.WriteString("</td><td>")
		b.WriteString(html.EscapeString(a.BundleIdentifier))
		b.WriteString("</td><td>")
		b.WriteString(html.EscapeString(latest))
		b.WriteString("</td><td>")
		fmt.Fprintf(&b, "%d", len(a.Builds))
		b.WriteString("</td></tr>\n")
	}
	b.WriteString("</table>\n</body></html>\n")

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(b.String()))
}

// singleSegment validates one path segment that must carry a fixed suffix
// (e.g. ".png"): non-empty, no '/' (a decoded %2F), no leading '.'.
func singleSegment(rest, suffix string) (string, bool) {
	if !strings.HasSuffix(rest, suffix) {
		return "", false
	}
	seg := strings.TrimSuffix(rest, suffix)
	if seg == "" || strings.Contains(seg, "/") || strings.HasPrefix(seg, ".") {
		return "", false
	}
	return seg, true
}

// parseAppPath parses "/apps/<bundleID>/builds/<segment>/app.ipa". Any extra
// segment (including a '/' smuggled in via %2F) fails the parse, so only
// paths that exactly match a build route reach the store lookup.
func parseAppPath(p string) (bundleID, segment string, ok bool) {
	parts := strings.Split(strings.TrimPrefix(p, "/apps/"), "/")
	if len(parts) != 4 || parts[1] != "builds" || parts[3] != "app.ipa" {
		return "", "", false
	}
	bundleID, segment = parts[0], parts[2]
	if bundleID == "" || segment == "" ||
		strings.HasPrefix(bundleID, ".") || strings.HasPrefix(segment, ".") {
		return "", "", false
	}
	return bundleID, segment, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
