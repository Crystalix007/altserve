package ipa

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"howett.net/plist"
)

// genPNG produces a deterministic PNG of the given size so fixtures are
// reproducible and byte-identical assertions are stable.
func genPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 7), G: uint8(y * 13), B: uint8((x + y) * 3), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func testInfoPlist() map[string]any {
	return map[string]any{
		"CFBundleIdentifier":         "com.example.TestApp",
		"CFBundleShortVersionString": "1.2.3",
		"CFBundleVersion":            "45",
		"CFBundleMinimumOSVersion":   "15.0",
		"CFBundleDisplayName":        "Test App",
		"CFBundleName":               "TestApp",
		"NSFooUsageDescription":      "Needs foo for testing",
		"CFBundlePackageType":        "APPL", // must not leak into Privacy
	}
}

// makeIPA writes a zip with the given entries to a temp dir and returns its path.
func makeIPA(t *testing.T, entries map[string][]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.ipa")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func marshalPlist(t *testing.T, v any, format int) []byte {
	t.Helper()
	data, err := plist.Marshal(v, format)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func binaryIPA(t *testing.T, entries map[string][]byte) map[string][]byte {
	t.Helper()
	entries["Payload/TestApp.app/Info.plist"] = marshalPlist(t, testInfoPlist(), plist.BinaryFormat)
	return entries
}

func TestExtractBinaryPlistWithIcons(t *testing.T) {
	small := genPNG(16, 16)
	big := genPNG(256, 256)
	if len(big) <= len(small) {
		t.Fatalf("test setup: big icon (%d bytes) must exceed small (%d)", len(big), len(small))
	}

	entries := binaryIPA(t, map[string][]byte{
		"Payload/TestApp.app/AppIcon60x60@2x.png": small,
		"Payload/TestApp.app/AppIcon60x60@3x.png": big,
	})
	got, err := Extract(makeIPA(t, entries))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}

	md := got.Metadata
	if md.Name != "Test App" {
		t.Errorf("Name = %q, want %q", md.Name, "Test App")
	}
	if md.BundleIdentifier != "com.example.TestApp" {
		t.Errorf("BundleIdentifier = %q, want %q", md.BundleIdentifier, "com.example.TestApp")
	}
	if md.Version != "1.2.3" {
		t.Errorf("Version = %q, want %q", md.Version, "1.2.3")
	}
	if md.BuildVersion != "45" {
		t.Errorf("BuildVersion = %q, want %q", md.BuildVersion, "45")
	}
	if md.MinimumOSVersion != "15.0" {
		t.Errorf("MinimumOSVersion = %q, want %q", md.MinimumOSVersion, "15.0")
	}
	wantPrivacy := map[string]string{"NSFooUsageDescription": "Needs foo for testing"}
	if len(md.Privacy) != len(wantPrivacy) {
		t.Errorf("Privacy = %v, want %v", md.Privacy, wantPrivacy)
	}
	for k, v := range wantPrivacy {
		if md.Privacy[k] != v {
			t.Errorf("Privacy[%q] = %q, want %q", k, md.Privacy[k], v)
		}
	}
	if _, ok := md.Privacy["CFBundlePackageType"]; ok {
		t.Error("Privacy unexpectedly contains CFBundlePackageType")
	}

	if !bytes.Equal(got.Icon, big) {
		t.Errorf("Icon = %d bytes, want the larger %d-byte PNG", len(got.Icon), len(big))
	}
}

func TestExtractAssetCatalogOnlyNoIcon(t *testing.T) {
	entries := binaryIPA(t, map[string][]byte{
		"Payload/TestApp.app/Assets.car": []byte("fake compiled asset catalog"),
	})
	got, err := Extract(makeIPA(t, entries))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got.Icon != nil {
		t.Errorf("Icon = %d bytes, want nil for asset-catalog-only bundle", len(got.Icon))
	}
	if got.Metadata.BundleIdentifier != "com.example.TestApp" {
		t.Errorf("BundleIdentifier = %q", got.Metadata.BundleIdentifier)
	}
}

func TestExtractXMLPlist(t *testing.T) {
	small := genPNG(16, 16)
	entries := map[string][]byte{
		"Payload/TestApp.app/AppIcon60x60@2x.png": small,
	}
	entries["Payload/TestApp.app/Info.plist"] = marshalPlist(t, testInfoPlist(), plist.XMLFormat)
	got, err := Extract(makeIPA(t, entries))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	md := got.Metadata
	if md.BundleIdentifier != "com.example.TestApp" || md.Version != "1.2.3" || md.Name != "Test App" {
		t.Errorf("metadata mismatch from XML plist: %+v", md)
	}
	if md.Privacy["NSFooUsageDescription"] != "Needs foo for testing" {
		t.Errorf("Privacy = %v", md.Privacy)
	}
	if !bytes.Equal(got.Icon, small) {
		t.Errorf("Icon mismatch (%d bytes)", len(got.Icon))
	}
}

func TestExtractErrors(t *testing.T) {
	t.Run("not a zip", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "notzip.ipa")
		if err := os.WriteFile(p, []byte("this is definitely not a zip archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Extract(p)
		if err == nil {
			t.Fatal("expected error for non-zip file")
		}
	})

	t.Run("missing Info.plist", func(t *testing.T) {
		entries := map[string][]byte{
			"Payload/TestApp.app/AppIcon60x60@2x.png": genPNG(16, 16),
		}
		_, err := Extract(makeIPA(t, entries))
		if err == nil || !strings.Contains(err.Error(), "Info.plist") {
			t.Fatalf("expected missing-Info.plist error, got %v", err)
		}
	})

	t.Run("no app bundle", func(t *testing.T) {
		entries := map[string][]byte{
			"Payload/README.txt": []byte("not an app"),
		}
		_, err := Extract(makeIPA(t, entries))
		if err == nil || !strings.Contains(err.Error(), ".app") {
			t.Fatalf("expected no-app-bundle error, got %v", err)
		}
	})

	t.Run("missing CFBundleIdentifier", func(t *testing.T) {
		info := testInfoPlist()
		delete(info, "CFBundleIdentifier")
		entries := map[string][]byte{
			"Payload/TestApp.app/Info.plist": marshalPlist(t, info, plist.BinaryFormat),
		}
		_, err := Extract(makeIPA(t, entries))
		if err == nil || !strings.Contains(err.Error(), "CFBundleIdentifier") {
			t.Fatalf("expected missing-identifier error, got %v", err)
		}
	})

	t.Run("missing CFBundleShortVersionString", func(t *testing.T) {
		info := testInfoPlist()
		delete(info, "CFBundleShortVersionString")
		entries := map[string][]byte{
			"Payload/TestApp.app/Info.plist": marshalPlist(t, info, plist.BinaryFormat),
		}
		_, err := Extract(makeIPA(t, entries))
		if err == nil || !strings.Contains(err.Error(), "CFBundleShortVersionString") {
			t.Fatalf("expected missing-version error, got %v", err)
		}
	})
}

func TestExtractNameFallback(t *testing.T) {
	info := testInfoPlist()
	delete(info, "CFBundleDisplayName")
	entries := map[string][]byte{
		"Payload/TestApp.app/Info.plist": marshalPlist(t, info, plist.BinaryFormat),
	}
	got, err := Extract(makeIPA(t, entries))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got.Metadata.Name != "TestApp" {
		t.Errorf("Name = %q, want CFBundleName fallback %q", got.Metadata.Name, "TestApp")
	}
}
