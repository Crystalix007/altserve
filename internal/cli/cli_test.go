package cli

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"howett.net/plist"

	"github.com/michaelkuc6/alt-serve/internal/state"
)

// runCLI executes the root command with a fixed --state-dir and returns its
// combined output.
func runCLI(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--state-dir", dir}, args...))
	root.SetContext(context.Background())
	err := root.Execute()
	return out.String(), err
}

// writeFixtureIPA builds a minimal IPA zip with a binary-plist Info.plist.
func writeFixtureIPA(t *testing.T, path, bundleID, version, build string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := plist.Marshal(map[string]any{
		"CFBundleIdentifier":         bundleID,
		"CFBundleShortVersionString": version,
		"CFBundleVersion":            build,
		"CFBundleDisplayName":        "T",
	}, plist.BinaryFormat)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("Payload/T.app/Info.plist")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInit(t *testing.T) {
	dir := t.TempDir()
	out, err := runCLI(t, dir, "init")
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if !strings.Contains(out, "state dir:") {
		t.Errorf("output missing state dir: %q", out)
	}
	store, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := store.Config()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SourceName == "" {
		t.Errorf("config not written: %+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Errorf("config.json missing: %v", err)
	}
	// Idempotent.
	if _, err := runCLI(t, dir, "init"); err != nil {
		t.Fatalf("init again: %v", err)
	}
}

func TestAppAddList(t *testing.T) {
	dir := t.TempDir()
	ipaPath := filepath.Join(t.TempDir(), "T.ipa")
	writeFixtureIPA(t, ipaPath, "com.example.t", "1.0", "1")

	out, err := runCLI(t, dir, "app", "add", ipaPath)
	if err != nil {
		t.Fatalf("add: %v (%s)", err, out)
	}
	if !strings.Contains(out, "com.example.t") {
		t.Errorf("add output missing bundle id: %q", out)
	}

	out, err = runCLI(t, dir, "app", "list", "--json")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(out, "com.example.t") {
		t.Errorf("list --json missing app: %q", out)
	}

	out, err = runCLI(t, dir, "app", "list")
	if err != nil {
		t.Fatalf("list table: %v", err)
	}
	if !strings.Contains(out, "com.example.t") || !strings.Contains(out, "v1.0 (1)") {
		t.Errorf("list table missing app/version: %q", out)
	}

	if _, err := runCLI(t, dir, "app", "add", ipaPath); err == nil {
		t.Errorf("duplicate add should error")
	}
}

func TestAppPush(t *testing.T) {
	dir := t.TempDir()
	tmp := t.TempDir()
	ipa1 := filepath.Join(tmp, "T1.ipa")
	ipa2 := filepath.Join(tmp, "T2.ipa")
	ipa3 := filepath.Join(tmp, "T3.ipa")
	writeFixtureIPA(t, ipa1, "com.example.t", "1.0", "1")
	writeFixtureIPA(t, ipa2, "com.example.t", "2.0", "2")
	writeFixtureIPA(t, ipa3, "com.other.x", "1.0", "1")

	if _, err := runCLI(t, dir, "app", "add", ipa1); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, dir, "app", "push", ipa2)
	if err != nil {
		t.Fatalf("push: %v (%s)", err, out)
	}
	if !strings.Contains(out, "2.0") {
		t.Errorf("push output missing version: %q", out)
	}

	// Same version without --force errors.
	if _, err := runCLI(t, dir, "app", "push", ipa2); err == nil {
		t.Errorf("push duplicate without --force should error")
	}
	// With --force succeeds.
	if _, err := runCLI(t, dir, "app", "push", "--force", ipa2); err != nil {
		t.Fatalf("push --force: %v", err)
	}
	// Different bundle id errors.
	if _, err := runCLI(t, dir, "app", "push", ipa3); err == nil {
		t.Errorf("push with different bundle id should error")
	}
}

func TestAppRemove(t *testing.T) {
	dir := t.TempDir()
	ipaPath := filepath.Join(t.TempDir(), "T.ipa")
	writeFixtureIPA(t, ipaPath, "com.example.t", "1.0", "1")
	if _, err := runCLI(t, dir, "app", "add", ipaPath); err != nil {
		t.Fatal(err)
	}

	out, err := runCLI(t, dir, "app", "remove", "--yes", "com.example.t")
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !strings.Contains(out, "removed") {
		t.Errorf("remove output: %q", out)
	}
	out, err = runCLI(t, dir, "app", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "com.example.t") {
		t.Errorf("app still listed after remove: %q", out)
	}

	// Without --yes and a non-terminal stdin the command must error.
	if _, err := runCLI(t, dir, "app", "remove", "com.example.t"); err == nil {
		t.Errorf("remove without --yes on non-tty stdin should error")
	}
}

func TestStatus(t *testing.T) {
	dir := t.TempDir()
	out, err := runCLI(t, dir, "status")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out, "not running") {
		t.Errorf("status output: %q", out)
	}
	// --json shape parses.
	out, err = runCLI(t, dir, "status", "--json")
	if err != nil {
		t.Fatalf("status --json: %v", err)
	}
	if !strings.Contains(out, "\"running\"") {
		t.Errorf("status --json missing running key: %q", out)
	}
}

func TestAppAddCertifyNoSecrets(t *testing.T) {
	dir := t.TempDir()
	ipaPath := filepath.Join(t.TempDir(), "cert.ipa")
	writeFixtureIPA(t, ipaPath, "com.example.cert", "1.0", "1")
	if _, err := runCLI(t, dir, "app", "add", ipaPath, "--certify-no-secrets"); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, dir, "app", "info", "com.example.cert", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"certifiedNoSecrets": true`) {
		t.Errorf("build not marked certified: %s", out)
	}
}
