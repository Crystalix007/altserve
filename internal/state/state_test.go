package state

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustOpen(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func writeFakeIPA(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "app.ipa")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustAddApp(t *testing.T, s *Store, bundleID string) *App {
	t.Helper()
	a := &App{Name: "App " + bundleID, BundleIdentifier: bundleID}
	if err := s.AddApp(a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestDefaultDirEnv(t *testing.T) {
	t.Setenv("ALTSERVE_STATE_DIR", "/tmp/altserve-test-dir")
	got, err := DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tmp/altserve-test-dir" {
		t.Fatalf("DefaultDir() = %q, want env override", got)
	}
}

func TestConfigRoundTrip(t *testing.T) {
	s := mustOpen(t)

	// Absent config reads as the zero value, not an error.
	c, err := s.Config()
	if err != nil {
		t.Fatal(err)
	}
	if c != (Config{}) {
		t.Fatalf("zero config expected, got %+v", c)
	}

	want := Config{
		SourceName:    "My Source",
		SourceID:      "com.example.source",
		Hostname:      "altserve",
		BaseURL:       "https://altserve.tail1234.ts.net",
		FunnelEnabled: true,
	}
	if err := s.SaveConfig(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Config()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("config round-trip mismatch: got %+v, want %+v", got, want)
	}
}

func TestAppLifecycle(t *testing.T) {
	s := mustOpen(t)

	if _, err := s.GetApp("com.a.beta"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("GetApp on empty store: err = %v, want fs.ErrNotExist", err)
	}

	mustAddApp(t, s, "com.a.beta")
	if err := s.AddApp(&App{Name: "dup", BundleIdentifier: "com.a.beta"}); err == nil {
		t.Fatal("expected error for duplicate bundle identifier")
	}

	mustAddApp(t, s, "com.a.alpha")

	apps, err := s.Apps()
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 {
		t.Fatalf("Apps() len = %d, want 2", len(apps))
	}
	// Sorted by Name: "App com.a.alpha" < "App com.a.beta".
	if apps[0].BundleIdentifier != "com.a.alpha" || apps[1].BundleIdentifier != "com.a.beta" {
		t.Fatalf("Apps() not sorted by name: %v", apps)
	}

	// Update existing app.
	app, err := s.GetApp("com.a.beta")
	if err != nil {
		t.Fatal(err)
	}
	app.Description = "an app"
	if err := s.UpdateApp(app); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetApp("com.a.beta")
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != "an app" {
		t.Fatalf("updated description = %q, want %q", got.Description, "an app")
	}

	// Update missing app errors.
	if err := s.UpdateApp(&App{BundleIdentifier: "com.a.missing"}); err == nil {
		t.Fatal("expected error updating a missing app")
	}

	if err := s.RemoveApp("com.a.beta"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetApp("com.a.beta"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("GetApp after remove: err = %v, want fs.ErrNotExist", err)
	}
	if err := s.RemoveApp("com.a.beta"); err == nil {
		t.Fatal("expected error removing an already-removed app")
	}
}

func TestAddBuild(t *testing.T) {
	s := mustOpen(t)
	mustAddApp(t, s, "com.a")
	ipa := writeFakeIPA(t, "fake-ipa-bytes-1")

	// Builds on a missing app error.
	if err := s.AddBuild("com.missing", Build{Version: "1.0", BuildVersion: "1"}, ipa, false); err == nil {
		t.Fatal("expected error adding a build to a missing app")
	}

	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b1 := Build{Version: "1.0", BuildVersion: "1", Date: t1, Notes: "first"}
	if err := s.AddBuild("com.a", b1, ipa, false); err != nil {
		t.Fatal(err)
	}

	p := s.BuildIPAPath("com.a", "1.0", "1")
	if p == "" {
		t.Fatal("BuildIPAPath returned empty for valid build")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("stored IPA missing: %v", err)
	}
	if string(data) != "fake-ipa-bytes-1" {
		t.Fatalf("stored IPA content = %q", data)
	}
	sum, err := SHA256File(p)
	if err != nil {
		t.Fatal(err)
	}
	app, err := s.GetApp("com.a")
	if err != nil {
		t.Fatal(err)
	}
	if len(app.Builds) != 1 {
		t.Fatalf("builds len = %d, want 1", len(app.Builds))
	}
	b := app.Builds[0]
	if b.Size != int64(len("fake-ipa-bytes-1")) {
		t.Fatalf("size = %d, want %d", b.Size, len("fake-ipa-bytes-1"))
	}
	if b.SHA256 != sum {
		t.Fatalf("sha256 = %s, want %s", b.SHA256, sum)
	}
	if b.MinOSVersion != "" || b.Notes != "first" {
		t.Fatalf("unexpected build fields: %+v", b)
	}

	// Newest-first insertion: add a newer build, an older build, then a tie.
	t2 := t1.Add(24 * time.Hour)
	if err := s.AddBuild("com.a", Build{Version: "2.0", BuildVersion: "2", Date: t2}, ipa, false); err != nil {
		t.Fatal(err)
	}
	t0 := t1.Add(-24 * time.Hour)
	if err := s.AddBuild("com.a", Build{Version: "0.9", BuildVersion: "9", Date: t0}, ipa, false); err != nil {
		t.Fatal(err)
	}
	if err := s.AddBuild("com.a", Build{Version: "2.1", BuildVersion: "3", Date: t2}, ipa, false); err != nil {
		t.Fatal(err)
	}

	app, err = s.GetApp("com.a")
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"2.1", "2.0", "1.0", "0.9"}
	if len(app.Builds) != len(wantOrder) {
		t.Fatalf("builds len = %d, want %d", len(app.Builds), len(wantOrder))
	}
	for i, w := range wantOrder {
		if app.Builds[i].Version != w {
			t.Fatalf("builds[%d].Version = %s, want %s (order: %v)", i, app.Builds[i].Version, w, wantOrder)
		}
	}

	// Duplicate version+build without overwrite errors.
	if err := s.AddBuild("com.a", Build{Version: "2.0", BuildVersion: "2", Date: t2}, ipa, false); err == nil {
		t.Fatal("expected error for duplicate build without overwrite")
	}

	// Overwrite replaces the entry and the file in place.
	if err := s.AddBuild("com.a", Build{Version: "2.0", BuildVersion: "2", Date: t2}, writeFakeIPA(t, "new-content"), true); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(s.BuildIPAPath("com.a", "2.0", "2"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new-content" {
		t.Fatalf("overwritten IPA content = %q, want %q", data, "new-content")
	}
}

func TestRemoveBuild(t *testing.T) {
	s := mustOpen(t)
	mustAddApp(t, s, "com.a")
	ipa := writeFakeIPA(t, "x")
	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := s.AddBuild("com.a", Build{Version: "1.0", BuildVersion: "1", Date: t1}, ipa, false); err != nil {
		t.Fatal(err)
	}
	if err := s.AddBuild("com.a", Build{Version: "2.0", BuildVersion: "2", Date: t1}, ipa, false); err != nil {
		t.Fatal(err)
	}

	if err := s.RemoveBuild("com.a", "1.0", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.BuildIPAPath("com.a", "1.0", "1")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("build dir still present after RemoveBuild: %v", err)
	}
	app, err := s.GetApp("com.a")
	if err != nil {
		t.Fatal(err)
	}
	if len(app.Builds) != 1 || app.Builds[0].Version != "2.0" {
		t.Fatalf("builds after remove = %+v", app.Builds)
	}

	if err := s.RemoveBuild("com.a", "9.9", "9"); err == nil {
		t.Fatal("expected error removing a missing build")
	}
}

func TestIconLifecycle(t *testing.T) {
	s := mustOpen(t)
	mustAddApp(t, s, "com.a")

	if err := s.WriteIcon("com.a", []byte("png-bytes")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(s.Dir(), "apps", "com.a", "icon.png"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "png-bytes" {
		t.Fatalf("icon content = %q", data)
	}
	app, _ := s.GetApp("com.a")
	if !app.HasIcon {
		t.Fatal("HasIcon not set after WriteIcon")
	}

	if err := s.RemoveIcon("com.a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), "apps", "com.a", "icon.png")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("icon still present after RemoveIcon: %v", err)
	}
	app, _ = s.GetApp("com.a")
	if app.HasIcon {
		t.Fatal("HasIcon not cleared after RemoveIcon")
	}
	// Removing again is a no-op, not an error.
	if err := s.RemoveIcon("com.a"); err != nil {
		t.Fatal(err)
	}
	// WriteIcon on a missing app errors.
	if err := s.WriteIcon("com.missing", []byte("x")); err == nil {
		t.Fatal("expected error writing icon for missing app")
	}
}

func TestPathTraversal(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Hostile bundle identifiers must be sanitized into a single safe segment.
	for _, id := range []string{"../evil", "a/b", "..\\..\\win"} {
		if err := s.AddApp(&App{Name: "x", BundleIdentifier: id}); err != nil {
			t.Fatalf("AddApp(%q): %v", id, err)
		}
		if _, err := s.GetApp(id); err != nil {
			t.Fatalf("GetApp(%q): %v", id, err)
		}
	}
	// Everything stays under the store dir: no sibling "evil" at the store
	// root, no traversal into the store's parent.
	if _, err := os.Stat(filepath.Join(dir, "evil")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("path escape detected at %s: %v", filepath.Join(dir, "evil"), err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("path escape detected at %s: %v", filepath.Join(filepath.Dir(dir), "evil"), err)
	}

	// Hostile version strings in build segments stay inside the store too.
	ipa := writeFakeIPA(t, "x")
	if err := s.AddBuild("a/b", Build{Version: "1.0/..", BuildVersion: "1"}, ipa, false); err != nil {
		t.Fatal(err)
	}
	p := s.BuildIPAPath("a/b", "1.0/..", "1")
	if p == "" {
		t.Fatal("BuildIPAPath returned empty")
	}
	if !strings.HasPrefix(p, filepath.Clean(dir)+string(os.PathSeparator)) {
		t.Fatalf("build path escapes store dir: %s", p)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("stored build IPA missing at %s: %v", p, err)
	}
}

func TestBuildSegment(t *testing.T) {
	seg, err := BuildSegment("1.0", "42")
	if err != nil {
		t.Fatal(err)
	}
	if seg != "1.0+42" {
		t.Fatalf("BuildSegment = %q, want %q", seg, "1.0+42")
	}

	// Hostile components are sanitized into a single safe path component.
	for _, tc := range [][2]string{{"1.0/..", "1"}, {"/", "x"}, {"a b", "c"}} {
		seg, err := BuildSegment(tc[0], tc[1])
		if err != nil {
			t.Fatalf("BuildSegment(%q, %q): %v", tc[0], tc[1], err)
		}
		if strings.ContainsAny(seg, `/\`) {
			t.Fatalf("segment %q contains a path separator", seg)
		}
		if filepath.Base(seg) != seg {
			t.Fatalf("segment %q is not a single path component", seg)
		}
	}

	// Components that sanitize to an empty string, "." or ".." are rejected.
	for _, tc := range [][2]string{{"", "1"}, {"1", ""}, {"..", ".."}, {".", "."}, {"1", ".."}} {
		if _, err := BuildSegment(tc[0], tc[1]); err == nil {
			t.Fatalf("BuildSegment(%q, %q): expected error", tc[0], tc[1])
		}
	}
}

func TestRemoveAppRemovesTree(t *testing.T) {
	s := mustOpen(t)
	mustAddApp(t, s, "com.a")
	ipa := writeFakeIPA(t, "x")
	if err := s.AddBuild("com.a", Build{Version: "1.0", BuildVersion: "1", Date: time.Now()}, ipa, false); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteIcon("com.a", []byte("png")); err != nil {
		t.Fatal(err)
	}

	appDir := filepath.Join(s.Dir(), "apps", "com.a")
	if err := s.RemoveApp("com.a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(appDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("app dir still present after RemoveApp: %v", err)
	}
	if _, err := s.GetApp("com.a"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("GetApp after RemoveApp: %v, want fs.ErrNotExist", err)
	}
}

func TestWithLock(t *testing.T) {
	s := mustOpen(t)
	calls := 0
	for i := 0; i < 2; i++ {
		if err := s.WithLock(func() error {
			calls++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("fn calls = %d, want 2", calls)
	}

	// Errors from fn propagate.
	if err := s.WithLock(func() error { return errors.New("boom") }); err == nil {
		t.Fatal("expected propagated error from fn")
	}
}

func TestAddBuildSegmentCollision(t *testing.T) {
	s := mustOpen(t)
	app := &App{Name: "t", BundleIdentifier: "com.example.t"}
	if err := s.AddApp(app); err != nil {
		t.Fatal(err)
	}
	ipa := filepath.Join(t.TempDir(), "a.ipa")
	if err := os.WriteFile(ipa, []byte("ipa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.AddBuild("com.example.t", Build{Version: "1.0-2", BuildVersion: "1", Date: time.Now()}, ipa, false); err != nil {
		t.Fatal(err)
	}
	// "1.0/2" sanitizes to "1.0-2": must collide, not silently alias to the
	// same on-disk location as the registered build.
	if err := s.AddBuild("com.example.t", Build{Version: "1.0/2", BuildVersion: "1", Date: time.Now()}, ipa, false); err == nil {
		t.Fatal("expected segment collision error")
	}
}

func TestSaveConfigRejectsBadBaseURL(t *testing.T) {
	s := mustOpen(t)
	if err := s.SaveConfig(Config{SourceName: "t", BaseURL: "file:///etc/passwd"}); err == nil {
		t.Fatal("expected non-http(s) baseURL to be rejected")
	}
	if err := s.SaveConfig(Config{SourceName: "t", BaseURL: "https://altserve.tail1234.ts.net"}); err != nil {
		t.Fatalf("valid baseURL rejected: %v", err)
	}
}
