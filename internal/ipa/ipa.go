// Package ipa parses iOS .ipa archives and extracts the metadata AltStore
// needs to publish an app in a source.
package ipa

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"howett.net/plist"
)

// Metadata is the subset of Info.plist data AltStore needs.
type Metadata struct {
	Name             string            // CFBundleDisplayName, fallback CFBundleName
	BundleIdentifier string            // CFBundleIdentifier
	Version          string            // CFBundleShortVersionString
	BuildVersion     string            // CFBundleVersion
	MinimumOSVersion string            // CFBundleMinimumOSVersion
	Privacy          map[string]string // every NS*UsageDescription key -> its string value
}

// Extracted is the result of parsing one IPA.
type Extracted struct {
	Metadata Metadata
	Icon     []byte // PNG bytes of the app icon, best effort; nil if none found
}

// usageDescriptionRE matches the Info.plist keys describing privacy
// permissions (e.g. NSCameraUsageDescription, NSLocationWhenInUseUsageDescription).
var usageDescriptionRE = regexp.MustCompile(`^NS.+UsageDescription$`)

// Extract parses the IPA at path.
//
// Errors: not a valid zip, no Payload/*.app directory, missing/malformed
// Info.plist, missing CFBundleIdentifier, missing CFBundleShortVersionString.
func Extract(path string) (*Extracted, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(f, fi.Size())
	if err != nil {
		return nil, fmt.Errorf("ipa %s: not a valid zip archive: %w", path, err)
	}

	appDir, infoPlist := findAppBundle(zr)
	if appDir == "" {
		return nil, fmt.Errorf("ipa %s: no Payload/*.app directory found", path)
	}
	if infoPlist == nil {
		return nil, fmt.Errorf("ipa %s: %s contains no Info.plist", path, appDir)
	}

	var raw []byte
	if err := readZipFile(infoPlist, &raw); err != nil {
		return nil, fmt.Errorf("ipa %s: read Info.plist: %w", path, err)
	}

	var plistData map[string]any
	if _, err := plist.Unmarshal(raw, &plistData); err != nil {
		return nil, fmt.Errorf("ipa %s: parse Info.plist: %w", path, err)
	}

	md := Metadata{
		BundleIdentifier: plistString(plistData, "CFBundleIdentifier"),
		Version:          plistString(plistData, "CFBundleShortVersionString"),
		BuildVersion:     plistString(plistData, "CFBundleVersion"),
		MinimumOSVersion: plistString(plistData, "CFBundleMinimumOSVersion"),
		Name:             plistString(plistData, "CFBundleDisplayName"),
	}
	if md.Name == "" {
		md.Name = plistString(plistData, "CFBundleName")
	}
	if md.BundleIdentifier == "" {
		return nil, fmt.Errorf("ipa %s: Info.plist missing CFBundleIdentifier", path)
	}
	if md.Version == "" {
		return nil, fmt.Errorf("ipa %s: Info.plist missing CFBundleShortVersionString", path)
	}
	md.Privacy = extractPrivacy(plistData)

	icon, err := largestIcon(zr, appDir)
	if err != nil {
		return nil, fmt.Errorf("ipa %s: extract icon: %w", path, err)
	}

	return &Extracted{Metadata: md, Icon: icon}, nil
}

// findAppBundle locates the app bundle under Payload/ (picking the first in
// sorted order if there are several) and returns its directory prefix plus
// the Info.plist entry inside it, if present.
func findAppBundle(zr *zip.Reader) (string, *zip.File) {
	seen := make(map[string]bool)
	var apps []string
	infoByApp := make(map[string]*zip.File)

	for _, f := range zr.File {
		name := f.Name
		if !strings.HasPrefix(name, "Payload/") {
			continue
		}
		rest := strings.TrimPrefix(name, "Payload/")
		slash := strings.Index(rest, "/")
		var appDir string
		if slash > 0 {
			appDir = "Payload/" + rest[:slash]
		}
		if !strings.HasSuffix(appDir, ".app") {
			continue
		}
		if !seen[appDir] {
			seen[appDir] = true
			apps = append(apps, appDir)
		}
		if rest[slash+1:] == "Info.plist" {
			infoByApp[appDir] = f
		}
	}

	if len(apps) == 0 {
		return "", nil
	}
	sort.Strings(apps)
	return apps[0], infoByApp[apps[0]]
}

// largestIcon returns the bytes of the largest PNG anywhere inside the app
// bundle, or nil when the bundle contains no PNGs (e.g. an asset catalog only).
func largestIcon(zr *zip.Reader, appDir string) ([]byte, error) {
	prefix := appDir + "/"
	var best []byte
	for _, f := range zr.File {
		name := f.Name
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if !strings.EqualFold(path.Ext(path.Base(name)), ".png") {
			continue
		}
		var data []byte
		if err := readZipFile(f, &data); err != nil {
			return nil, err
		}
		if len(data) > len(best) {
			best = data
		}
	}
	return best, nil
}

func readZipFile(f *zip.File, dst *[]byte) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, rc); err != nil {
		return err
	}
	*dst = buf.Bytes()
	return nil
}

func plistString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// extractPrivacy collects the NS*UsageDescription keys from Info.plist into a
// key -> description map, skipping non-string values. Returns nil when none.
func extractPrivacy(m map[string]any) map[string]string {
	var keys []string
	for k := range m {
		if usageDescriptionRE.MatchString(k) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)

	privacy := make(map[string]string, len(keys))
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			privacy[k] = s
		}
	}
	if len(privacy) == 0 {
		return nil
	}
	return privacy
}
