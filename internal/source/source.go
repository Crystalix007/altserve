// Package source renders the AltStore source JSON (AltStore Classic
// format: apps with a versions array, newest first) from the state
// registry. The HTTP server calls Build + Encode per request with the
// current base URL, so URLs always match the live funnel/tailnet address.
package source

import (
	"encoding/json"
	"net/url"
	"time"

	"github.com/michaelkuc6/alt-serve/internal/state"
)

// Version is one published build of an app, as consumed by AltStore.
type Version struct {
	Version              string `json:"version"`
	BuildVersion         string `json:"buildVersion"`
	MarketingVersion     string `json:"marketingVersion,omitempty"`
	Date                 string `json:"date"` // RFC3339 UTC
	LocalizedDescription string `json:"localizedDescription,omitempty"`
	DownloadURL          string `json:"downloadURL"`
	Size                 int64  `json:"size"`
	MinOSVersion         string `json:"minOSVersion,omitempty"`
}

// Permissions lists the app's entitlements and privacy usage descriptions.
// AltStore validates these against the downloaded IPA and refuses to
// install on mismatch, so they must match what the IPA declares.
type Permissions struct {
	Entitlements []string          `json:"entitlements,omitempty"`
	Privacy      map[string]string `json:"privacy,omitempty"`
}

// App is one app listing in the source.
type App struct {
	Name                 string       `json:"name"`
	BundleIdentifier     string       `json:"bundleIdentifier"`
	DeveloperName        string       `json:"developerName,omitempty"`
	Subtitle             string       `json:"subtitle,omitempty"`
	LocalizedDescription string       `json:"localizedDescription,omitempty"`
	IconURL              string       `json:"iconURL,omitempty"`
	TintColor            string       `json:"tintColor,omitempty"`
	Versions             []Version    `json:"versions"`
	AppPermissions       *Permissions `json:"appPermissions,omitempty"`
}

// News is an optional source news item. Not yet populated by the CLI.
type News struct {
	Title      string `json:"title"`
	Identifier string `json:"identifier"`
	Caption    string `json:"caption,omitempty"`
	Date       string `json:"date"` // RFC3339 UTC
}

// Source is the top-level AltStore source document.
type Source struct {
	Name        string `json:"name"`
	Identifier  string `json:"identifier"`
	Subtitle    string `json:"subtitle,omitempty"`
	Description string `json:"description,omitempty"`
	IconURL     string `json:"iconURL,omitempty"`
	TintColor   string `json:"tintColor,omitempty"`
	Nsfw        bool   `json:"nsfw,omitempty"`
	Apps        []App  `json:"apps"`
	News        []News `json:"news,omitempty"`
}

// Build renders the source from the registry. baseURL is trimmed of any
// trailing '/'. Apps whose builds cannot produce a download URL are kept
// with an empty Versions slice (do not drop the app).
func Build(cfg state.Config, apps []*state.App, baseURL string) *Source {
	base := baseURL
	for len(base) > 0 && base[len(base)-1] == '/' {
		base = base[:len(base)-1]
	}

	out := &Source{
		Name:       cfg.SourceName,
		Identifier: cfg.SourceID,
		Apps:       make([]App, 0, len(apps)),
		News:       []News{},
	}

	for _, a := range apps {
		app := App{
			Name:                 a.Name,
			BundleIdentifier:     a.BundleIdentifier,
			DeveloperName:        a.DeveloperName,
			Subtitle:             a.Subtitle,
			LocalizedDescription: a.Description,
			TintColor:            a.TintColor,
			Versions:             make([]Version, 0, len(a.Builds)),
		}
		if a.HasIcon {
			app.IconURL = base + "/icons/" + url.PathEscape(a.BundleIdentifier) + ".png"
		}
		if len(a.Entitlements) > 0 || len(a.Privacy) > 0 {
			perms := &Permissions{
				Entitlements: a.Entitlements,
				Privacy:      a.Privacy,
			}
			if perms.Entitlements == nil {
				perms.Entitlements = []string{}
			}
			app.AppPermissions = perms
		}
		for _, b := range a.Builds {
			seg, err := state.BuildSegment(b.Version, b.BuildVersion)
			if err != nil {
				continue // unsanitizable version/build: not addressable on disk
			}
			app.Versions = append(app.Versions, Version{
				Version:              b.Version,
				BuildVersion:         b.BuildVersion,
				Date:                 b.Date.UTC().Format(time.RFC3339),
				LocalizedDescription: b.Notes,
				DownloadURL:          base + "/apps/" + url.PathEscape(a.BundleIdentifier) + "/builds/" + url.PathEscape(seg) + "/app.ipa",
				Size:                 b.Size,
				MinOSVersion:         b.MinOSVersion,
			})
		}
		out.Apps = append(out.Apps, app)
	}
	return out
}

// Encode returns indented JSON with a trailing newline.
func Encode(s *Source) ([]byte, error) {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
