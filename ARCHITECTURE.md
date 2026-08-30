# altserve architecture

Self-hosted [AltStore](https://altstore.io) source server served over Tailscale
Funnel, with CLI tooling to add/push/list apps. One command deploys it and
reaches devices anywhere, not just the local network.

## Packages

```text
cmd/altserve        entrypoint (cobra CLI + daemon in one binary)
internal/cli        command tree: init, serve, app, daemon, funnel, up/down/status, version
internal/daemon     foreground server runner + launchd/systemd lifecycle
internal/server     HTTP layer: /source.json, IPAs, icons, /healthz, landing page
internal/source     AltStore source JSON builder (the wire contract)
internal/ipa        IPA parsing: Info.plist metadata, privacy keys, icon
internal/state      on-disk state dir: config, app registry, stored IPAs, locks
internal/ts         tsnet wrapper: join tailnet, Funnel/tailnet TLS, URL discovery
```

## State directory

One directory is the whole product's persistence. The CLI and the daemon both
operate on it directly — **no RPC between them**. The daemon publishes
`status.json` as the only handoff (so `up`/`status` can report live state).

```text
<state dir>/                         # macOS: ~/Library/Application Support/altserve
  config.json                        # source name/id, tsnet hostname, base URL, funnel flag
  status.json                        # daemon-published: pid, mode, url, funnel, apps, startedAt
  daemon.pid                         # pid of the running daemon
  daemon.lock                        # process-lifetime flock (single instance)
  state.lock                         # short flock serializing CLI mutations
  apps/<bundleID>/
    meta.json                        # app metadata + newest-first build list
    icon.png
    builds/<version>+<build>/app.ipa # the stored artifact
```

Path segments derived from user input (bundle ids, versions) are sanitized to
`[a-zA-Z0-9._-]` before touching the filesystem, and HTTP routes resolve files
only through `state.BuildPathFromSegment` (regex-guarded, must match a
registered build), so a URL can never address an arbitrary path.

## Request flow

`/source.json` is **regenerated on every request** from the registry. That is
what makes the funnel URL story trivial: the base URL is injected at serve time
from (in priority order) the config's `baseURL` override, the tsnet node's
funnel URL, or the request's own scheme+host (`--local` mode needs no config at
all). Absolute download/icon URLs always match whatever URL AltStore used to
fetch the source.

```text
AltStore ─ GET /source.json ─▶ server ─▶ source.Build(cfg, apps, baseURL)
              │                              └─ versions[] newest-first, exact AltStore schema
              ▼
   GET /apps/<bundleID>/builds/<seg>/app.ipa  ─▶ http.ServeContent (Range/206)
   GET /icons/<bundleID>.png                  ─▶ icon file
```

## Serving modes

| mode | config | listener |
| --- | --- | --- |
| `local` | `serve --local` | plain HTTP on `:8080` (dev/testing) |
| `tailnet` | `funnelEnabled=false` | tsnet `ListenTLS(":443")` — tailnet devices only |
| `funnel` | `funnelEnabled=true` | tsnet `ListenFunnel(":443")` — tailnet **and** public internet |

`altserve up` = init-if-missing → `daemon install` (launchd/systemd) → `daemon
start` → poll `status.json` for the funnel URL → print URL + QR code.

## AltStore format notes

- Targets the **AltStore Classic** source schema (current docs): apps carry a
  `versions[]` array, order = newest first, `downloadURL` must end in `.ipa`.
- `appPermissions` (entitlements + `NS*UsageDescription` privacy keys) is
  **required** by AltStore and validated against the downloaded IPA — a
  mismatch blocks install. Privacy keys are extracted from Info.plist
  automatically; entitlements currently come from the `--entitlements` CLI
  override (automatic extraction from `embedded.mobileprovision`/code
  signatures is an open research item).
- Dates are RFC3339; `size` is the stored IPA's byte length; `minOSVersion`
  gates updates by device.

## Deliberate tradeoffs

- Single binary, shared state dir, no HTTP API for management — keeps the CLI
  trivial and the daemon stateless between requests.
- Source generated per request rather than cached — cheap at this scale and
  eliminates staleness bugs around funnel toggles.
- Icon extraction is best-effort (largest PNG in the bundle); asset-catalog
  (`.car`) builds fall back to `--icon` on `app add`.
- The macOS status bar entry lives in `internal/tray`: systray behind a
  darwin build tag (a no-op elsewhere, so Linux/CI builds never link AppKit).
  It must run on the main goroutine because AppKit's `[NSApp run]` requires
  it, so on macOS the serve command runs the daemon in a goroutine and the
  tray on main. The tray drives Funnel through the daemon's in-process
  `Control` (persist + listener swap, no restart).
