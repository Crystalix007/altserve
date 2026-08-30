package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/michaelkuc6/alt-serve/internal/source"
	"github.com/michaelkuc6/alt-serve/internal/state"
)

// tinyPNG is a valid 1x1 transparent PNG.
const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

func pngBytes(t *testing.T) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(tinyPNG)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newTestStore(t *testing.T) *state.Store {
	t.Helper()
	st, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConfig(state.Config{SourceName: "Test Server", SourceID: "com.test.server"}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddApp(&state.App{Name: "TestApp", BundleIdentifier: "com.example.test"}); err != nil {
		t.Fatal(err)
	}
	ipa1 := filepath.Join(st.Dir(), "v1.ipa")
	ipa2 := filepath.Join(st.Dir(), "v2.ipa")
	if err := os.WriteFile(ipa1, []byte("IPA-ONE-CONTENT"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ipa2, []byte("IPA-TWO-LONGER-CONTENT"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.AddBuild("com.example.test", state.Build{Version: "1.0", BuildVersion: "10", Date: now.Add(-time.Hour)}, ipa1, false); err != nil {
		t.Fatal(err)
	}
	if err := st.AddBuild("com.example.test", state.Build{Version: "2.0", BuildVersion: "20", Date: now}, ipa2, false); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteIcon("com.example.test", pngBytes(t)); err != nil {
		t.Fatal(err)
	}
	return st
}

const testBase = "https://altserve.tail1234.ts.net"

func TestSourceJSON(t *testing.T) {
	st := newTestStore(t)
	ts := httptest.NewServer(New(st, Options{BaseURL: func() string { return testBase + "/" }}))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/source.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var src source.Source
	if err := json.NewDecoder(resp.Body).Decode(&src); err != nil {
		t.Fatal(err)
	}
	if src.Name != "Test Server" {
		t.Fatalf("source name = %q", src.Name)
	}
	if len(src.Apps) != 1 {
		t.Fatalf("apps = %d, want 1", len(src.Apps))
	}
	app := src.Apps[0]
	if app.BundleIdentifier != "com.example.test" {
		t.Fatalf("bundleIdentifier = %q", app.BundleIdentifier)
	}
	if app.IconURL != testBase+"/icons/com.example.test.png" {
		t.Fatalf("iconURL = %q", app.IconURL)
	}
	if len(app.Versions) != 2 {
		t.Fatalf("versions = %d, want 2", len(app.Versions))
	}
	// Newest first.
	if app.Versions[0].Version != "2.0" {
		t.Fatalf("first version = %q, want 2.0", app.Versions[0].Version)
	}
	want := testBase + "/apps/com.example.test/builds/2.0+20/app.ipa"
	if app.Versions[0].DownloadURL != want {
		t.Fatalf("downloadURL = %q, want %q", app.Versions[0].DownloadURL, want)
	}
	if app.Versions[0].Size == 0 {
		t.Fatal("size = 0")
	}
}

func TestHealthz(t *testing.T) {
	st := newTestStore(t)
	ts := httptest.NewServer(New(st, Options{BaseURL: func() string { return testBase }}))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var h healthz
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		t.Fatal(err)
	}
	if !h.OK || h.Apps != 1 || h.Funnel || h.URL != testBase {
		t.Fatalf("healthz = %+v", h)
	}
}

func TestHealthzFunnelFlag(t *testing.T) {
	st := newTestStore(t)
	cfg, _ := st.Config()
	cfg.FunnelEnabled = true
	if err := st.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(st, Options{BaseURL: func() string { return testBase }}))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var h healthz
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		t.Fatal(err)
	}
	if !h.Funnel {
		t.Fatal("funnel = false, want true")
	}
}

func TestIcon(t *testing.T) {
	st := newTestStore(t)
	ts := httptest.NewServer(New(st, Options{BaseURL: func() string { return testBase }}))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/icons/com.example.test.png")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) == 0 {
		t.Fatal("empty icon body")
	}

	resp, err = http.Get(ts.URL + "/icons/com.example.missing.png")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown icon status = %d, want 404", resp.StatusCode)
	}
}

func TestIPADownload(t *testing.T) {
	st := newTestStore(t)
	ts := httptest.NewServer(New(st, Options{BaseURL: func() string { return testBase }}))
	defer ts.Close()

	url := ts.URL + "/apps/com.example.test/builds/2.0+20/app.ipa"
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	const wantContent = "IPA-TWO-LONGER-CONTENT"
	if cl := resp.Header.Get("Content-Length"); cl != fmt.Sprint(len(wantContent)) {
		t.Fatalf("Content-Length = %q, want %d", cl, len(wantContent))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != wantContent {
		t.Fatalf("body = %q, want %q", body, wantContent)
	}

	// Range request.
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Range", "bytes=0-3")
	rangeResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer rangeResp.Body.Close()
	if rangeResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("range status = %d, want 206", rangeResp.StatusCode)
	}
	rangeBody, _ := io.ReadAll(rangeResp.Body)
	if string(rangeBody) != "IPA-" {
		t.Fatalf("range body = %q, want %q", rangeBody, "IPA-")
	}

	// Unknown build segment.
	resp, err = http.Get(ts.URL + "/apps/com.example.test/builds/9.9+99/app.ipa")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown build status = %d, want 404", resp.StatusCode)
	}
}

func TestIndex(t *testing.T) {
	st := newTestStore(t)
	ts := httptest.NewServer(New(st, Options{BaseURL: func() string { return testBase }}))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{"Test Server", "TestApp", "com.example.test", "2.0 (20)", testBase + "/source.json"} {
		if !strings.Contains(html, want) {
			t.Fatalf("landing page missing %q", want)
		}
	}
}

func TestDerivedBaseURL(t *testing.T) {
	st := newTestStore(t)
	ts := httptest.NewServer(New(st, Options{}))
	defer ts.Close()
	host := strings.TrimPrefix(ts.URL, "http://")

	resp, err := http.Get(ts.URL + "/source.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var src source.Source
	if err := json.NewDecoder(resp.Body).Decode(&src); err != nil {
		t.Fatal(err)
	}
	downloadURL := src.Apps[0].Versions[0].DownloadURL
	if !strings.HasPrefix(downloadURL, "http://"+host+"/") {
		t.Fatalf("downloadURL = %q, want prefix http://%s/", downloadURL, host)
	}

	resp, err = http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var h healthz
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		t.Fatal(err)
	}
	if h.URL != "http://"+host {
		t.Fatalf("healthz url = %q, want http://%s", h.URL, host)
	}
}

func TestTraversalRejected(t *testing.T) {
	st := newTestStore(t)
	ts := httptest.NewServer(New(st, Options{BaseURL: func() string { return testBase }}))
	defer ts.Close()

	for _, path := range []string{
		"/apps/..%2F..%2Fetc/builds/x/app.ipa",
		"/icons/..%2Fsecret.png",
		"/icons/.hidden.png",
		"/apps/com.example.test/builds/..%2F..%2Fetc/app.ipa",
	} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestUnknownRoute(t *testing.T) {
	st := newTestStore(t)
	ts := httptest.NewServer(New(st, Options{}))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/nope")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["error"] == "" {
		t.Fatal("404 body has no error field")
	}
}

func TestIconRequiresRegisteredApp(t *testing.T) {
	// An unregistered bundle id must 404 even if a stray icon.png exists in
	// the state dir.
	st := newTestStore(t)
	srv := httptest.NewServer(New(st, Options{}))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/icons/com.example.nope.png")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("icon for unregistered app: got %d, want 404", resp.StatusCode)
	}
}

func TestSourceNoStore(t *testing.T) {
	st := newTestStore(t)
	srv := httptest.NewServer(New(st, Options{}))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/source.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("source.json Cache-Control = %q, want no-store", cc)
	}
}
