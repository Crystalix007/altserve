# altserve

Self-hosted [AltStore](https://altstore.io) source server over **Tailscale
Funnel** — with a CLI to add apps, push builds, and list what's published.
One command deploys it as a background daemon and prints a URL (and QR code)
that works on any device with internet, not just your LAN.

## Quickstart

```sh
go build -o altserve ./cmd/altserve

# 1. Point Tailscale at the machine: Funnel must be enabled for the node
#    (https://login.tailscale.com/admin/servers).

# 2. One-command deploy — installs the daemon, starts it, prints the source URL + QR.
#    The first run logs a Tailscale auth link; open it once (key cached in
#    <state>/tsnet):
./altserve up

# 3. Add an app from a local IPA (metadata, icon, privacy keys extracted automatically):
./altserve app add build/MyApp.ipa

# 4. Push a new build whenever you rebuild (same bundle id required):
./altserve app push build/MyApp-2.0.ipa --notes "fixed the crash"

# 5. In AltStore on the device: Sources → add → paste the URL `altserve up` printed.
```

The daemon serves `/source.json` (the source), the IPAs, icons, and a landing
page — over Funnel at `https://<hostname>.<tailnet>.ts.net`. Devices without
Tailscale installed can install apps from it; AltStore re-signs them with the
user's own Apple ID.

## Commands

| command | what it does |
|---|---|
| `altserve up` | one-command deploy: install + start daemon, wait for Funnel, print URL + QR |
| `altserve down` | stop the daemon (state kept) |
| `altserve status` | daemon running? mode, URL, funnel, app count |
| `altserve init` | create the state dir + default config |
| `altserve serve [--local] [--port N] [--funnel] [--verbose]` | run the daemon in the foreground; `--funnel[=false]` overrides the configured setting for this run only; `--verbose` re-enables tsnet's full diagnostics |
| `altserve app add <app.ipa> [--name] [--developer] [--description] [--icon] [--entitlements] [--notes] [--certify-no-secrets]` | register a new app + first build |
| `altserve app push <app.ipa> [--force] [--notes] [--certify-no-secrets]` | add a new build of an existing app |
| `altserve app list [--json]` | what's published |
| `altserve app info <bundleID> [--json]` | details incl. per-build sha256 |
| `altserve app remove <bundleID> [--yes]` | remove an app |
| `altserve daemon install/uninstall/start/stop/status` | launchd / systemd lifecycle |
| `altserve funnel on/off` | toggle public Funnel persistently (restarts the daemon service) |

Global flags: `--state-dir` (default `~/Library/Application Support/altserve`
on macOS, `$XDG_DATA_HOME/altserve` elsewhere; `ALTSERVE_STATE_DIR` env wins)
and `--json`.

## Local development (no Tailscale)

```sh
./altserve init
./altserve app add build/MyApp.ipa
./altserve serve --local --port 8080
# AltStore on a device on your LAN can add: http://<mac-ip>:8080/source.json
```

## How it works

- One binary, one state directory, no RPC: the CLI writes files the daemon
  serves; `/source.json` is regenerated per request with the current base URL,
  so Funnel toggles never leave stale links.
- The daemon runs as a LaunchAgent (macOS) or systemd user unit (Linux),
  managed by `altserve daemon …`.
- IPA ingestion extracts bundle id, versions, min iOS version, name, privacy
  usage descriptions, and the largest icon PNG from the archive.
- See `ARCHITECTURE.md` for the package layout and design decisions.

## macOS status bar

On macOS, `altserve serve` (foreground or via the LaunchAgent) shows a
menu-bar icon with:

- a live status line — mode + source URL (e.g. `funnel ·
  https://altserve.tail1234.ts.net/`)
- **Funnel on/off** — persists to config and swaps the HTTPS listener live,
  no restart
- Copy source URL, Open source URL, Open state directory
- Quit — shuts the daemon down cleanly

`make app` builds a proper `altserve.app` (LSUIElement, no Dock icon) with a
generated icon; the menu bar works from the plain binary too.

## Security

- **Funnel = public.** With Funnel enabled, `https://<hostname>.<tailnet>.ts.net/`
  is reachable from anywhere on the internet. The URL is the only gate: the
  AltStore source protocol has no authentication, so anyone with the URL can
  fetch `/source.json` and download **every IPA** in the source. Treat the URL
  as a capability token — don't share it.
- **IPAs can leak secrets.** Apps commonly embed credentials: hardcoded API
  keys / tokens in the binary (AWS, Google, OpenAI, GitHub, Stripe…) and
  `embedded.mobileprovision` (team identifier, device UDIDs). All of it is
  extractable by unzipping a downloaded IPA.
- **Reachability-gated guardrails:** with Funnel **off** (tailnet-only),
  `app add` / `app push` run no secret ceremony at all — IPAs are visible
  only to tailnet peers, so the scan is noise. With Funnel **on** (public),
  the scan runs and high-signal findings (private keys,
  AWS/Google/GitHub/Stripe…) **block the push** unless you pass
  `--certify-no-secrets` — an explicit assertion recorded per build (see
  `app info`) as an audit trail; a certified-but-flagged IPA still prints
  the "you certified, but the scan found…" contradiction. The effective
  mode comes from the running daemon (so `serve --funnel` counts) or the
  persisted config. The daemon also logs a warning when it starts with
  Funnel on, and `funnel on` / `up` print one.
- **Prefer tailnet-only for private dev apps** (`funnel off`): devices need
  Tailscale installed, but only tailnet members can reach the source. Remove
  apps from the source entirely with `app remove` when they shouldn't be
  published at all.
- **Default posture:** Funnel is off by default (`funnelEnabled` absent from
  config); enabling it is always an explicit act.
- **Local hardening:** the state dir tree is created `0700` and files `0600`
  (IPAs, metadata, logs, and the tsnet node state are operator-only); the
  HTTP server sets connection timeouts to blunt slowloris/connection
  exhaustion on the public listener; `/source.json` and `/healthz` are
  served `Cache-Control: no-store`; pushed IPAs and icons are served
  symlink-contained (a compromised state dir can't turn local files into
  public downloads); the daemon and CLI validate `baseURL` and service-unit
  paths before use.

## Limitations & troubleshooting

- **Free Apple ID quotas**: at most **3 installed apps** per device, **10 app
  IDs per 7 days**, and installed apps need re-signing after **7 days**
  (AltStore does this automatically when the source is reachable). Install
  failures with error 1009 mean the App ID quota is exhausted.
- **Funnel pre-requisite**: Funnel must be enabled for the node in the
  Tailscale admin console; without it `serve` reports the error and tells you
  where to enable it.
- **First-run authentication**: by default the daemon authenticates
  interactively — its first run logs a login URL
  (<https://login.tailscale.com/a/…>) in the terminal, or in
  `<state>/logs/daemon.err.log` when started via `up`. Open it once; the node
  key is cached in `<state>/tsnet` and every later launch is automatic. On a
  headless box where you can't open a browser, set `TS_AUTHKEY` (a
  pre-authorized key from the admin console) in the daemon's environment
  instead — e.g. in the LaunchAgent/systemd unit. `TSNET_FORCE_LOGIN=1`
  forces a fresh login; wipe `<state>/tsnet` or delete the node in the admin
  console to re-enroll.
- **Quiet logs by default**: tsnet's diagnostic chatter is suppressed — the
  auth link and altserve's own one-liners are all that's logged. Run
  `serve --verbose` for the full tsnet dump (for a service daemon, add
  `--verbose` to the unit's arguments).
- **Entitlements**: AltStore validates `appPermissions` against the IPA and
  refuses to install on mismatch. Privacy keys are extracted automatically; if
  an install fails on entitlements, add them explicitly:
  `altserve app add MyApp.ipa --entitlements get-task-allow,aps-environment`.
- **Icons**: modern Xcode builds pack icons into asset catalogs (`.car`), which
  are not parseable yet — pass `--icon icon.png` to set one manually.
- The source URL is **public** while Funnel is on — anyone with the link can
  download the listed IPAs (normal for AltStore sources). Use `funnel off` for
  tailnet-only reachability.
