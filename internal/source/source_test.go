package source

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/michaelkuc6/alt-serve/internal/state"
)

var update = flag.Bool("update", false, "update golden files")

func TestGoldenSource(t *testing.T) {
	cfg, apps := fixtureApps()

	got := Build(cfg, apps, "https://altserve.tail1234.ts.net/")
	data, err := Encode(got)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	golden := filepath.Join("testdata", "source.golden.json")
	if *update {
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden: %v (re-run with -update)", err)
	}
	if !bytes.Equal(data, want) {
		t.Errorf("golden mismatch\n--- got ---\n%s\n--- want ---\n%s", data, want)
	}
}

func TestBaseURLTrailingSlash(t *testing.T) {
	cfg, apps := fixtureApps()

	withSlash, err := Encode(Build(cfg, apps, "https://altserve.tail1234.ts.net/"))
	if err != nil {
		t.Fatal(err)
	}
	withoutSlash, err := Encode(Build(cfg, apps, "https://altserve.tail1234.ts.net"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(withSlash, withoutSlash) {
		t.Errorf("base URL trailing slash changed output\n--- with ---\n%s\n--- without ---\n%s", withSlash, withoutSlash)
	}
}

func TestUnsanitizableBuildSkipped(t *testing.T) {
	cfg := state.Config{SourceName: "S", SourceID: "com.s"}
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	apps := []*state.App{
		{
			Name:             "Three",
			BundleIdentifier: "com.example.three",
			Builds: []state.Build{
				// ".." sanitizes to "..", which BuildSegment rejects.
				{Version: "..", BuildVersion: "1", Date: t0, Size: 1},
				{Version: "1.0", BuildVersion: "10", Date: t0.Add(time.Hour), Size: 2},
			},
		},
	}

	out := Build(cfg, apps, "https://x.ts.net")
	if len(out.Apps) != 1 {
		t.Fatalf("expected 1 app, got %d", len(out.Apps))
	}
	app := out.Apps[0]
	if len(app.Versions) != 1 {
		t.Fatalf("expected 1 version (invalid build skipped), got %d", len(app.Versions))
	}
	v := app.Versions[0]
	if v.Version != "1.0" || v.DownloadURL != "https://x.ts.net/apps/com.example.three/builds/1.0+10/app.ipa" {
		t.Errorf("unexpected surviving version: %+v", v)
	}
}

func fixtureApps() (state.Config, []*state.App) {
	cfg := state.Config{
		SourceName: "Test Source",
		SourceID:   "com.test.source",
	}
	t1 := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	apps := []*state.App{
		{
			Name:             "Example One",
			BundleIdentifier: "com.example.one",
			Description:      "The first example app.",
			HasIcon:          true,
			Privacy:          map[string]string{"NSCameraUsageDescription": "Uses camera"},
			Entitlements:     []string{"get-task-allow"},
			Builds: []state.Build{
				{Version: "2.0", BuildVersion: "20", MinOSVersion: "15.0", Date: t1, Size: 2048, Notes: "New UI"},
				{Version: "1.0", BuildVersion: "10", Date: t0, Size: 1024},
			},
		},
		{
			Name:             "Example Two",
			BundleIdentifier: "com.example.two",
			Builds: []state.Build{
				{Version: "0.5", BuildVersion: "5", Date: t0.Add(-24 * time.Hour), Size: 512},
			},
		},
	}
	return cfg, apps
}
