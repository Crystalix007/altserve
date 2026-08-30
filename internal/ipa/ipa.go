// Package ipa parses iOS .ipa archives and extracts the metadata AltStore
// needs to publish an app in a source.
package ipa

import (
	"archive/zip"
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

// Caps bounding hostile input during IPA ingestion. Real IPAs have
// Info.plist < 1 MiB, icons < 30 MiB, and secrets live in small files, so
// these are generous while keeping a crafted build from exhausting memory or
// CPU (zip bombs, giant plists, metadata amplification into /source.json).
const (
	maxInfoPlist = 16 << 20 // 16 MiB
	maxIconSize  = 32 << 20 // 32 MiB per icon entry
	maxEntrySize = 64 << 20 // 64 MiB per entry elsewhere (secret scan)
	maxTotalRead = 1 << 30  // 1 GiB total decompressed across read entries
	maxPrivacy   = 64       // privacy key count
)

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
	raw, err = readBounded(infoPlist, maxInfoPlist)
	if err != nil {
		return nil, fmt.Errorf("ipa %s: read Info.plist: %w", path, err)
	}

	var plistData map[string]any
	if err := unmarshalPlist(raw, &plistData); err != nil {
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
	// Bound attacker-controlled metadata before it persists into meta.json
	// and is amplified on every public /source.json request.
	md.Name = truncateString(md.Name, 256)
	md.Version = truncateString(md.Version, 64)
	md.BuildVersion = truncateString(md.BuildVersion, 64)
	md.MinimumOSVersion = truncateString(md.MinimumOSVersion, 64)
	md.Privacy = capPrivacy(md.Privacy)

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

// largestIcon returns the bytes of the largest PNG inside the app bundle
// (capped), or nil when the bundle contains no readable PNG (e.g. an asset
// catalog only).
func largestIcon(zr *zip.Reader, appDir string) ([]byte, error) {
	prefix := appDir + "/"
	var best []byte
	var total uint64
	for _, f := range zr.File {
		name := f.Name
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if !strings.EqualFold(path.Ext(path.Base(name)), ".png") {
			continue
		}
		if f.UncompressedSize64 > maxIconSize {
			continue
		}
		if total+f.UncompressedSize64 > maxTotalRead {
			break
		}
		total += f.UncompressedSize64
		data, err := readBounded(f, maxIconSize)
		if err != nil {
			continue
		}
		if len(data) > len(best) {
			best = data
		}
	}
	return best, nil
}

// readBounded reads a zip entry fully but refuses to decompress more than max
// bytes. The central-directory UncompressedSize64 is checked first so huge
// entries are rejected without decompression, and a LimitReader guards
// against unreliable size fields.
func readBounded(entry *zip.File, max uint64) ([]byte, error) {
	if entry.UncompressedSize64 > max {
		return nil, fmt.Errorf("zip entry %s: %d bytes uncompressed exceeds limit %d", entry.Name, entry.UncompressedSize64, max)
	}
	rc, err := entry.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if uint64(len(data)) > max {
		return nil, fmt.Errorf("zip entry %s: exceeds limit %d bytes", entry.Name, max)
	}
	return data, nil
}

// unmarshalPlist wraps howett.net/plist: v1.0.1 re-panics runtime errors
// (OOM, makeslice, stack exhaustion) on hostile input, which would otherwise
// crash the CLI; convert any panic into an error instead.
func unmarshalPlist(raw []byte, v *map[string]any) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("plist parse panicked: %v", r)
		}
	}()
	_, err = plist.Unmarshal(raw, v)
	return err
}

// truncateString caps s at max runes (byte-safe for UTF-8).
func truncateString(s string, max int) string {
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}

// capPrivacy bounds the privacy key count and value sizes extracted from a
// hostile Info.plist.
func capPrivacy(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string)
	for k, v := range m {
		if len(out) >= maxPrivacy {
			break
		}
		out[truncateString(k, 128)] = truncateString(v, 4096)
	}
	return out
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
