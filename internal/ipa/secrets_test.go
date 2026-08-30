package ipa

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestIPA(t *testing.T, entries map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.ipa")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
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

func TestScanSecretsFindsAndLabels(t *testing.T) {
	path := writeTestIPA(t, map[string]string{
		"Payload/T.app/embedded.mobileprovision": "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFA\nAKIAIOSFODNN7EXAMPLE\n",
		"Payload/T.app/Info.plist":               "no secrets here, just plist",
	})
	findings, err := ScanSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(findings, "\n")
	for _, want := range []string{"private key", "AWS access key"} {
		if !strings.Contains(joined, want) {
			t.Errorf("findings missing %q:\n%s", want, joined)
		}
	}
	for _, f := range findings {
		if !strings.Contains(f, "embedded.mobileprovision") {
			t.Errorf("finding should name the entry: %s", f)
		}
	}
	if len(findings) != 2 {
		t.Errorf("want exactly 2 findings (one per pattern), got %d: %v", len(findings), findings)
	}
}

func TestScanSecretsClean(t *testing.T) {
	path := writeTestIPA(t, map[string]string{
		"Payload/T.app/Info.plist": "CFBundleIdentifier: com.example.t, nothing sensitive",
	})
	findings, err := ScanSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Errorf("clean IPA produced findings: %v", findings)
	}
}

func TestScanSecretsNotAZip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "junk.ipa")
	if err := os.WriteFile(path, []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ScanSecrets(path); err == nil {
		t.Fatal("expected error for non-zip input")
	}
}

func TestReadBoundedRejectsOversized(t *testing.T) {
	path := writeTestIPA(t, map[string]string{
		"Payload/T.app/big.bin": strings.Repeat("A", 100*1024),
	})
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(f, fi.Size())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readBounded(zr.File[0], 4096); err == nil {
		t.Fatal("expected oversized entry to be rejected before decompression")
	}
}

func TestMetadataCaps(t *testing.T) {
	if got := truncateString("abcdef", 3); got != "abc" {
		t.Errorf("truncateString = %q, want abc", got)
	}
	long := strings.Repeat("x", 9000)
	pr := capPrivacy(map[string]string{"k": long})
	if len(pr["k"]) != 4096 {
		t.Errorf("privacy value not capped: %d bytes", len(pr["k"]))
	}
}
