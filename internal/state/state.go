// Package state owns the on-disk state directory shared by the altserve CLI
// and daemon: configuration, the app registry (metadata + builds), and the
// stored IPA files.
//
// Layout under the state dir:
//
//	config.json
//	apps/<bundleID>/meta.json
//	apps/<bundleID>/icon.png
//	apps/<bundleID>/builds/<version>+<build>/app.ipa
//
// All mutations are atomic: data is written to a temp file in the target
// directory and renamed into place, so concurrent readers (the daemon serving
// the source) never observe torn files. Path segments derived from user input
// are sanitized to prevent traversal.
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Config is the persisted altserve configuration.
type Config struct {
	SourceName    string `json:"sourceName"`
	SourceID      string `json:"sourceID"`
	Hostname      string `json:"hostname"`
	BaseURL       string `json:"baseURL,omitempty"`
	FunnelEnabled bool   `json:"funnelEnabled,omitempty"`
}

// DefaultConfig returns sensible defaults. SourceID is derived from the
// machine hostname so it is stable per machine.
func DefaultConfig() Config {
	host, err := os.Hostname()
	if err != nil {
		host = "altserve"
	}
	seg, err := sanitize(host)
	if err != nil {
		seg = "altserve"
	}
	return Config{
		SourceName: "AltServe",
		Hostname:   "altserve",
		SourceID:   "com.altserve." + seg,
	}
}

// Build describes a single stored IPA build of an app.
type Build struct {
	Version            string    `json:"version"`
	BuildVersion       string    `json:"buildVersion"`
	MinOSVersion       string    `json:"minOSVersion,omitempty"`
	Date               time.Time `json:"date"`
	Size               int64     `json:"size"`
	SHA256             string    `json:"sha256"`
	Notes              string    `json:"notes,omitempty"`
	CertifiedNoSecrets bool      `json:"certifiedNoSecrets,omitempty"`
}

// App is the registry entry for one app, including all of its builds.
type App struct {
	Name             string            `json:"name"`
	BundleIdentifier string            `json:"bundleIdentifier"`
	DeveloperName    string            `json:"developerName,omitempty"`
	Subtitle         string            `json:"subtitle,omitempty"`
	Description      string            `json:"description,omitempty"`
	TintColor        string            `json:"tintColor,omitempty"`
	Privacy          map[string]string `json:"privacy,omitempty"`
	Entitlements     []string          `json:"entitlements,omitempty"`
	HasIcon          bool              `json:"hasIcon,omitempty"`
	Builds           []Build           `json:"builds"` // newest first
}

// Store is a handle on a state directory.
type Store struct {
	dir string
}

// Open creates the state directory tree if needed and returns a Store.
// It is idempotent.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("state: empty state dir")
	}
	if err := privateDir(filepath.Join(dir, "apps")); err != nil {
		return nil, fmt.Errorf("state: create %s: %w", dir, err)
	}
	// Harden pre-existing trees created by older versions with looser modes.
	_ = os.Chmod(dir, 0o700)
	return &Store{dir: dir}, nil
}

// DefaultDir returns the platform default state directory. $ALTSERVE_STATE_DIR
// wins when set (used by tests and the CLI --state-dir override).
func DefaultDir() (string, error) {
	if d := os.Getenv("ALTSERVE_STATE_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("state: home dir: %w", err)
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "altserve"), nil
	}
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "altserve"), nil
	}
	return filepath.Join(home, ".local", "share", "altserve"), nil
}

// Dir returns the state directory this Store operates on.
func (s *Store) Dir() string { return s.dir }

// Config returns the persisted config, or a zero Config when config.json has
// not been written yet (no error).
func (s *Store) Config() (Config, error) {
	data, err := os.ReadFile(s.configPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Config{}, nil
		}
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, fmt.Errorf("state: parse %s: %w", s.configPath(), err)
	}
	return c, nil
}

// SaveConfig persists the config atomically. BaseURL, when set, must be an
// absolute http(s) URL: it flows into every downloadURL/iconURL served by
// /source.json and into the tray's "open" command, so arbitrary schemes are
// rejected here.
func (s *Store) SaveConfig(c Config) error {
	if c.BaseURL != "" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("state: baseURL %q is not an absolute http(s) URL", c.BaseURL)
		}
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(s.configPath(), append(data, '\n'))
}

// Apps returns all registered apps sorted by name.
func (s *Store) Apps() ([]*App, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "apps"))
	if err != nil {
		return nil, fmt.Errorf("state: list apps: %w", err)
	}
	var apps []*App
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		app, err := s.GetApp(e.Name())
		if err != nil {
			continue // corrupt or leftover dir (e.g. crash between MkdirAll and writeMeta): don't take the whole source down
		}
		apps = append(apps, app)
	}
	sort.Slice(apps, func(i, j int) bool { return apps[i].Name < apps[j].Name })
	return apps, nil
}

// GetApp returns the app with the given bundle identifier. The returned error
// wraps fs.ErrNotExist when the app is absent.
func (s *Store) GetApp(bundleID string) (*App, error) {
	meta, err := s.metaPath(bundleID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(meta)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("state: app %q: %w", bundleID, fs.ErrNotExist)
		}
		return nil, err
	}
	var app App
	if err := json.Unmarshal(data, &app); err != nil {
		return nil, fmt.Errorf("state: parse %s: %w", meta, err)
	}
	if app.Builds == nil {
		app.Builds = []Build{}
	}
	return &app, nil
}

// AddApp registers a new app. It errors if an app with the same bundle
// identifier already exists.
func (s *Store) AddApp(a *App) error {
	if a == nil || a.BundleIdentifier == "" {
		return errors.New("state: app requires a bundle identifier")
	}
	if _, err := s.GetApp(a.BundleIdentifier); err == nil {
		return fmt.Errorf("state: app %q already exists", a.BundleIdentifier)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	dir, err := s.appDir(a.BundleIdentifier)
	if err != nil {
		return err
	}
	if err := privateDir(filepath.Join(dir, "builds")); err != nil {
		return err
	}
	if a.Builds == nil {
		a.Builds = []Build{}
	}
	return s.writeMeta(a)
}

// UpdateApp overwrites the metadata of an existing app. It errors when the
// app is absent.
func (s *Store) UpdateApp(a *App) error {
	if _, err := s.GetApp(a.BundleIdentifier); err != nil {
		return err
	}
	return s.writeMeta(a)
}

// RemoveApp deletes the app directory, including all of its builds.
func (s *Store) RemoveApp(bundleID string) error {
	dir, err := s.appDir(bundleID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("state: app %q: %w", bundleID, fs.ErrNotExist)
		}
		return err
	}
	return os.RemoveAll(dir)
}

// AddBuild copies the IPA at ipaPath into the app's build directory and
// inserts the build into the registry newest-first (by Date; on ties the new
// build comes first). Size and SHA256 are computed from the copied file. The
// IPA file is written before meta.json is updated so a crash never leaves
// metadata pointing at a missing file.
//
// If a build with the same version and buildVersion already exists,
// overwrite=true replaces its entry and file in place; otherwise AddBuild
// returns an error.
func (s *Store) AddBuild(bundleID string, b Build, ipaPath string, overwrite bool) error {
	app, err := s.GetApp(bundleID)
	if err != nil {
		return err
	}
	if b.Version == "" || b.BuildVersion == "" {
		return errors.New("state: build requires version and buildVersion")
	}
	seg, err := BuildSegment(b.Version, b.BuildVersion)
	if err != nil {
		return err
	}
	// sanitize can alias distinct raw values to one segment; reject a segment
	// that would collide with a different registered build's location.
	for _, existing := range app.Builds {
		seg2, err := BuildSegment(existing.Version, existing.BuildVersion)
		if err != nil {
			continue
		}
		if seg2 == seg && (existing.Version != b.Version || existing.BuildVersion != b.BuildVersion) {
			return fmt.Errorf("state: build segment %q for app %q collides with existing build %s (%s) after sanitization", seg, bundleID, existing.Version, existing.BuildVersion)
		}
	}
	dir, err := s.appDir(bundleID)
	if err != nil {
		return err
	}
	buildDir := filepath.Join(dir, "builds", seg)
	dest := filepath.Join(buildDir, "app.ipa")

	idx := -1
	for i, existing := range app.Builds {
		if existing.Version == b.Version && existing.BuildVersion == b.BuildVersion {
			idx = i
			break
		}
	}
	if idx >= 0 && !overwrite {
		return fmt.Errorf("state: build %s (%s) for app %q already exists; overwrite to replace",
			b.Version, b.BuildVersion, bundleID)
	}

	if err := privateDir(buildDir); err != nil {
		return err
	}
	if err := copyFile(ipaPath, dest); err != nil {
		return fmt.Errorf("state: copy IPA for %q: %w", bundleID, err)
	}
	sum, err := SHA256File(dest)
	if err != nil {
		return err
	}
	info, err := os.Stat(dest)
	if err != nil {
		return err
	}
	b.Size = info.Size()
	b.SHA256 = sum
	if b.Date.IsZero() {
		b.Date = time.Now()
	}

	if idx >= 0 {
		app.Builds[idx] = b
	} else {
		insert := len(app.Builds)
		for i, existing := range app.Builds {
			if !b.Date.Before(existing.Date) {
				insert = i
				break
			}
		}
		app.Builds = append(app.Builds, Build{})
		copy(app.Builds[insert+1:], app.Builds[insert:])
		app.Builds[insert] = b
	}
	return s.writeMeta(app)
}

// RemoveBuild deletes one build directory and its registry entry. It errors
// when the build is absent.
func (s *Store) RemoveBuild(bundleID, version, buildVersion string) error {
	app, err := s.GetApp(bundleID)
	if err != nil {
		return err
	}
	idx := -1
	for i, existing := range app.Builds {
		if existing.Version == version && existing.BuildVersion == buildVersion {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("state: build %s (%s) not found for app %q", version, buildVersion, bundleID)
	}
	seg, err := BuildSegment(version, buildVersion)
	if err != nil {
		return err
	}
	dir, err := s.appDir(bundleID)
	if err != nil {
		return err
	}
	buildDir := filepath.Join(dir, "builds", seg)

	app.Builds = append(app.Builds[:idx], app.Builds[idx+1:]...)
	if err := s.writeMeta(app); err != nil {
		return err
	}
	return os.RemoveAll(buildDir)
}

// BuildIPAPath returns the absolute path of the stored IPA for a build, or ""
// when the inputs cannot be sanitized into a safe path.
func (s *Store) BuildIPAPath(bundleID, version, buildVersion string) string {
	seg, err := BuildSegment(version, buildVersion)
	if err != nil {
		return ""
	}
	dir, err := s.appDir(bundleID)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "builds", seg, "app.ipa")
}

// segmentRe matches a canonical build segment "<version>+<build>" where each
// side is a sanitized path segment. It guards HTTP route lookups so a URL can
// never address a file outside the build directories.
var segmentRe = regexp.MustCompile(`^[A-Za-z0-9._-]+\+[A-Za-z0-9._-]+$`)

// IconPath returns the absolute path of the app's icon file, or "" when the
// bundle id cannot be sanitized into a safe path.
func (s *Store) IconPath(bundleID string) string {
	dir, err := s.appDir(bundleID)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "icon.png")
}

// BuildPathFromSegment resolves the canonical URL segment "<version>+<build>"
// to the stored IPA path for the app. It errors when the segment is malformed
// or matches no registered build, so arbitrary files can never be served.
func (s *Store) BuildPathFromSegment(bundleID, segment string) (string, error) {
	if !segmentRe.MatchString(segment) {
		return "", fmt.Errorf("state: malformed build segment %q", segment)
	}
	app, err := s.GetApp(bundleID)
	if err != nil {
		return "", err
	}
	for _, b := range app.Builds {
		seg, err := buildSegment(b.Version, b.BuildVersion)
		if err != nil {
			continue
		}
		if seg == segment {
			return s.BuildIPAPath(bundleID, b.Version, b.BuildVersion), nil
		}
	}
	return "", fmt.Errorf("state: build segment %q not found for app %q", segment, bundleID)
}

// WriteIcon stores PNG bytes as the app icon and marks the app as having an
// icon.
func (s *Store) WriteIcon(bundleID string, png []byte) error {
	app, err := s.GetApp(bundleID)
	if err != nil {
		return err
	}
	dir, err := s.appDir(bundleID)
	if err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(dir, "icon.png"), png); err != nil {
		return err
	}
	app.HasIcon = true
	return s.writeMeta(app)
}

// RemoveIcon deletes the app icon and clears the HasIcon flag. It is a no-op
// when no icon is stored.
func (s *Store) RemoveIcon(bundleID string) error {
	app, err := s.GetApp(bundleID)
	if err != nil {
		return err
	}
	dir, err := s.appDir(bundleID)
	if err != nil {
		return err
	}
	iconPath := filepath.Join(dir, "icon.png")
	if err := os.Remove(iconPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if app.HasIcon {
		app.HasIcon = false
		return s.writeMeta(app)
	}
	return nil
}

// SHA256File hashes a file's contents.
func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// WithLock takes an exclusive lock on <dir>/state.lock for the duration of fn,
// so concurrent CLI mutations of the same state dir don't race each other.
func (s *Store) WithLock(fn func() error) error {
	return withLock(filepath.Join(s.dir, "state.lock"), fn)
}

// BuildSegment returns the sanitized path segment for a build's directory,
// "<version>+<buildVersion>" with each component sanitized. It is the
// canonical mapping between a build and its on-disk directory, and the same
// segment is used in download URLs and HTTP routes.
func BuildSegment(version, buildVersion string) (string, error) {
	return buildSegment(version, buildVersion)
}

// --- helpers ---

// sanitize turns a user-supplied path segment into one that is safe to use as
// a single path component: only [a-zA-Z0-9._-] survive, everything else is
// replaced with '-'. Results that are empty, "." or ".." are rejected.
func sanitize(s string) (string, error) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := b.String()
	if out == "" || out == "." || out == ".." {
		return "", fmt.Errorf("state: %q is not a valid path segment", s)
	}
	return out, nil
}

// buildSegment joins sanitized version and buildVersion into one path segment.
func buildSegment(version, buildVersion string) (string, error) {
	v, err := sanitize(version)
	if err != nil {
		return "", err
	}
	b, err := sanitize(buildVersion)
	if err != nil {
		return "", err
	}
	return v + "+" + b, nil
}

func (s *Store) configPath() string { return filepath.Join(s.dir, "config.json") }

func (s *Store) appDir(bundleID string) (string, error) {
	seg, err := sanitize(bundleID)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.dir, "apps", seg), nil
}

func (s *Store) metaPath(bundleID string) (string, error) {
	dir, err := s.appDir(bundleID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "meta.json"), nil
}

func (s *Store) writeMeta(a *App) error {
	meta, err := s.metaPath(a.BundleIdentifier)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(meta, append(data, '\n'))
}

// atomicWrite writes data to a temp file in the destination directory and
// renames it into place.
func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := privateDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if f != nil {
			f.Close()
		}
		os.Remove(tmp) // no-op after a successful rename
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	f = nil
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// copyFile copies src to dst atomically (temp file + rename).
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := privateDir(filepath.Dir(dst)); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(dst), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer func() {
		if out != nil {
			out.Close()
		}
		os.Remove(tmp) // no-op after a successful rename
	}()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	out = nil
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// privateDir creates dir with mode 0700 and hardens it if it already exists,
// so the state tree — IPAs, metadata, and the tsnet node state — stays
// readable only by the operator on multi-user machines.
func privateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}
