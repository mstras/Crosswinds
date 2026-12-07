<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/crosswind-lockup-dark.svg">
    <img src="assets/brand/crosswind-lockup-light.svg" alt="Crosswind" height="72">
  </picture>
</p>

<p align="center">
  <b>Send AirPlay audio to Chromecast, UPnP &amp; Sonos, and see every speaker it reaches.</b>
</p>

<p align="center">
  <a href="https://github.com/mstras/crosswind/actions/workflows/build.yml"><img src="https://github.com/mstras/crosswind/actions/workflows/build.yml/badge.svg" alt="Build"></a>
  <a href="https://github.com/mstras/crosswind/releases/latest"><img src="https://img.shields.io/github/v/release/mstras/crosswind" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT License"></a>
</p>

**Crosswind** runs [AirConnect](https://github.com/philippe44/AirConnect) by [philippe44](https://github.com/philippe44) in a container, with a **web dashboard** on top. AirConnect makes your Chromecast, UPnP/DLNA and Sonos speakers show up as AirPlay targets. Crosswind shows whether that bridge is running and which devices are connected, playing, or available on your network, and it can restart the bridge on its own when a speaker drops off.

> **Formerly `ui-airconnect`.** Same project, new name. See [Migrating from ui-airconnect](#migrating-from-ui-airconnect).

## About this fork

**Crosswind is a new, independently maintained project.** It is not the original `1activegeek/airconnect` image, and it is not maintained by its author. Report issues here, not upstream.

It began as a fork of [**docker-airconnect**](https://github.com/1activegeek/docker-airconnect) by [Shawn Mix (1activegeek)](https://github.com/1activegeek). For years that project was a reliable, always-current AirConnect image. Its contributors brought it to s6-overlay v3 and multi-arch builds, including [vandemjh](https://github.com/vandemjh), who refactored it to the s6 launch format. The `AIRCAST_VAR` / `AIRUPNP_VAR` / `kill` interface comes from that project and is kept here, so existing compose files keep working. If you find this useful, consider [supporting the original author](https://ko-fi.com/shawnmix) too.

The bridge itself is [**AirConnect**](https://github.com/philippe44/AirConnect) by [philippe44](https://github.com/philippe44). This image only packages his prebuilt binaries. Bugs in how AirPlay audio reaches your speakers belong in his repository.

What's different here: a web dashboard, a healthcheck, image tags that match the bundled AirConnect version, a rewritten build and CI, and images published to GHCR (`ghcr.io/mstras/crosswind`) instead of Docker Hub.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/dashboard-dark.png">
  <img src="docs/dashboard.png" alt="Crosswind dashboard">
</picture>

## Quick start

AirConnect relies on multicast discovery (mDNS/SSDP), so the container **must use host networking**.

```yaml
services:
  crosswind:
    image: ghcr.io/mstras/crosswind:latest
    container_name: crosswind
    network_mode: host
    environment:
      - TZ=America/New_York
      - DASHBOARD_PASSWORD=change-me   # turns on the sign-in page
      # - DASHBOARD_PORT=8089
      # - AIRUPNP_VAR=kill          # only bridge Chromecast devices
      # - AIRCAST_VAR=-x /config/aircast.xml
    volumes:
      - ./config:/config
    restart: unless-stopped
```

Then open **http://&lt;docker-host&gt;:8089**.

```bash
docker run -d --name crosswind --net=host ghcr.io/mstras/crosswind:latest
```

## Dashboard

| Section | What it shows |
| --- | --- |
| Overall status | **Active**, **Degraded** (one service down), or **Not running** |
| Services | Status, uptime, memory, PID, restarts, and launch arguments for AirCast (Chromecast) and AirUPnP (UPnP/Sonos) |
| Devices | Every device AirConnect has bridged to AirPlay, its live state (**Playing**, **Paused**, **Connecting**, **Ready**), its IP address, and the AirPlay name it shows up as |
| Not bridged | Cast and UPnP devices found on the network that AirConnect is *not* bridging. This usually means the service is disabled or the device is excluded in the config |
| Restart | A **Restart** button on each service card, confirmed inline on the card. AirConnect then rediscovers every device |
| Auto-restart | Restarts a service on its own when a device keeps showing up on the network but stays unbridged (see below), with a history of recent restarts |
| Logs | The last 300 lines from each service, refreshed live |

Where the data comes from:

- **Bridged devices and play state:** each service's output is piped through `s6-log` to `/var/log/airconnect/<service>`. It still also goes to `docker logs`. The dashboard follows those logs.
- **Devices on the network:** a scan every `DISCOVERY_INTERVAL` seconds. Chromecasts are found over mDNS (`_googlecast._tcp`), UPnP/Sonos renderers over SSDP, and this host's AirPlay targets over mDNS (`_raop._tcp`). Scans use ephemeral ports, so they never compete with AirConnect for ports 1900 or 5353. **Scan network** runs a scan right away.

### API

| Endpoint | Description |
| --- | --- |
| `GET /api/status` | Full status as JSON: services, devices, summary, and discovery |
| `GET /api/logs?service=aircast\|airupnp&lines=N` | Recent log lines |
| `POST /api/scan` | Start a network scan |
| `POST /api/services/{aircast\|airupnp}/restart` | Restart a service (rate-limited to once every 10 seconds) |
| `GET /login`, `POST /login`, `POST /logout` | Sign-in and sign-out (when a password is set) |
| `GET /healthz` | `200` when every enabled service is running, `503` otherwise. Always public; details only when signed in |

The image also has a Docker `HEALTHCHECK` (`crosswind healthcheck`), so `docker ps` and Dockhand/Portainer show the container as unhealthy if AirConnect dies.

### Restarting when devices drop off

Sometimes AirConnect loses track of a speaker: it's still on the network, but it's gone from AirPlay. Restarting the service makes AirConnect rediscover everything. You can do that by hand with the **Restart** button on each service card, or let the watchdog do it for you:

- After every network scan, the watchdog counts how many scans in a row each device has been **seen on the network but not bridged**.
- When a device reaches `AUTO_RESTART_SCANS` (default 3, about 3 minutes), the service responsible for it (AirCast for Chromecasts, AirUPnP for UPnP/Sonos) is restarted.
- It never restarts during the first `AUTO_RESTART_GRACE` seconds after a start, and never while anything on that service is playing, paused or connecting.
- After an automatic restart, it waits `AUTO_RESTART_COOLDOWN` before trying again. If the restart didn't bridge the device, the wait doubles each time, up to 6 hours. A device AirConnect will never bridge therefore can't cause a restart loop.
- Devices you have deliberately excluded in AirConnect's config can be listed in `AUTO_RESTART_IGNORE`.

The dashboard's **Auto-restart** panel shows the watchdog's state and the last few restarts, and the reason for each. Unbridged devices show how many scans they have been missing. Auto-restart needs network scanning (`DISCOVERY_INTERVAL` greater than 0).

### Sign-in

Set `DASHBOARD_PASSWORD` to protect the dashboard with a sign-in page:

```yaml
    environment:
      - DASHBOARD_USERNAME=admin        # optional, default "admin"
      - DASHBOARD_PASSWORD=change-me
      # or read the password from a Docker secret / file:
      # - DASHBOARD_PASSWORD_FILE=/run/secrets/airconnect_password
```

<img src="docs/login.png" alt="Sign-in page" width="520">

- **Sessions:** after signing in you get a signed, `HttpOnly`, `SameSite=Strict` cookie. It lasts 12 hours, or 30 days if you tick "Keep me signed in". The cookie is marked `Secure` when the request came over HTTPS, either directly or through a proxy that sends `X-Forwarded-Proto: https`.
- **Staying signed in:** the signing key is saved to `/config/.dashboard-secret`, so sessions survive container restarts. Changing the username or password signs everyone out.
- **Brute-force protection:** after 5 failed attempts, sign-in from that IP is locked for 5 minutes. Cross-site form and API posts are rejected.
- **Health checks:** `/healthz` stays reachable without signing in so uptime monitors keep working, but it only reports `{"healthy": true|false}` until you sign in. The Docker healthcheck doesn't use HTTP, so it isn't affected.

Without a password, the dashboard stays open and shows a warning banner saying so. Running it behind a reverse proxy with its own auth (Authelia, Authentik, etc.) works either way.

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `AIRCAST_VAR` | *(unset)* | Extra arguments for `aircast` (Chromecast). Set to `kill` to disable the service |
| `AIRUPNP_VAR` | *(unset)* | Extra arguments for `airupnp` (UPnP/Sonos). Set to `kill` to disable the service. **If you set this, add `-l 1000:2000` yourself** (the default for Sonos/HEOS) |
| `DASHBOARD_ENABLED` | `true` | Set to `false` to turn off the dashboard |
| `DASHBOARD_PORT` | `8089` | Dashboard port on the host |
| `DASHBOARD_BIND` | *(all)* | Address the dashboard listens on, e.g. `192.168.1.10` |
| `DASHBOARD_PASSWORD` | *(unset)* | Turns on the sign-in page. Unset means no login |
| `DASHBOARD_PASSWORD_FILE` | *(unset)* | Read the password from a file (Docker secrets). Overrides `DASHBOARD_PASSWORD` |
| `DASHBOARD_USERNAME` | `admin` | Sign-in username |
| `DASHBOARD_SECRET` | *(generated)* | Key used to sign session cookies. By default a random key is generated and kept in `/config/.dashboard-secret` |
| `DISCOVERY_INTERVAL` | `60` | Seconds between network scans (minimum 10). `0` disables scanning and auto-restart |
| `AUTO_RESTART` | `true` | Restart a service automatically when devices stay unbridged. `false` leaves only the manual button |
| `AUTO_RESTART_SCANS` | `3` | Consecutive scans a device must be seen but unbridged before a restart |
| `AUTO_RESTART_GRACE` | `300` | Seconds after a service starts before auto-restart may act |
| `AUTO_RESTART_COOLDOWN` | `900` | Minimum seconds between automatic restarts of a service. Doubles, up to 6 hours, when a restart doesn't help |
| `AUTO_RESTART_IGNORE` | *(none)* | Comma-separated device names to never restart for, e.g. `Bedroom TV,Garage Sonos` |
| `TZ` | `Etc/UTC` | Timezone for log timestamps |

`-Z` (non-interactive) is always passed. With no variable set, `aircast` runs as `-Z` and `airupnp` as `-Z -l 1000:2000`.

### AirConnect options

```
  -b <address>        network address to bind to
  -c <mp3[:<rate>]|flc[:0..9]|wav>    audio format sent to player
  -x <config file>    read config from file (default is ./config.xml)
  -i <config file>    discover players, save <config file> and exit
  -I                  auto save config at every network scan
  -l <[rtp][:http][:f]>    RTP and HTTP latency (ms), ':f' forces silence fill
  -r                  let timing reference drift (no click)
  -f <logfile>        write debug to logfile
  -d <log>=<level>    set logging level, logs: all|raop|main|util|cast, level: error|warn|info|debug|sdebug
```

See the [AirConnect README](https://github.com/philippe44/AirConnect) for the full reference.

> Avoid `-f <logfile>`. It sends AirConnect's output to a file instead of stdout, so the dashboard can no longer see devices or play state.

## Migrating from ui-airconnect

Nothing about how the container behaves has changed. Only the name is different.

1. Change the image to `ghcr.io/mstras/crosswind:latest` (or `:v1`). Releases are still published under `ghcr.io/mstras/ui-airconnect` for now, so existing installs keep updating, but that name will be retired in a future release.
2. Optionally rename the container or service to `crosswind`.
3. **Environment variables are unchanged.** `AIRCAST_VAR`, `AIRUPNP_VAR`, `DASHBOARD_*`, `AUTO_RESTART*` and `/config` all work as before.
4. **You'll be asked to sign in once.** The session cookie was renamed, so existing dashboard sessions end after the upgrade.
5. **Old command name still works.** The binary is now `crosswind` (for example `docker exec crosswind crosswind healthcheck`), and `/app/airconnect-dashboard` remains as an alias.

GitHub redirects the old repository URL to this one.

## Brand assets

The logo, icons and social card are in [`assets/brand/`](assets/brand):

| File | Use |
| --- | --- |
| `crosswind-mark.svg` | App icon / favicon (gradient tile) |
| `crosswind-glyph.svg` | Single-color mark (uses `currentColor`) |
| `crosswind-lockup-light.svg` / `-dark.svg` | Icon + wordmark for light and dark backgrounds |
| `crosswind-wordmark.svg` | Wordmark only (uses `currentColor`) |
| `crosswind-icon-{16,32,180,512,1024}.png` | Raster icons |
| `crosswind-social-preview.png` | 1280×640 GitHub social preview |

The wordmark is set in Inter Display SemiBold and converted to outlines, so the SVGs don't depend on installed fonts. The colors are `#2f6fed` → `#16b8c9`.

## Versions and tags

| Tag | Meaning |
| --- | --- |
| `latest` | Newest Crosswind release with the newest AirConnect, rebuilt weekly from `master` |
| `v1.0.0`, `v1.0`, `v1` | Crosswind releases (this project's version, with a `v` prefix) |
| `1.12.4` (etc.) | Pinned to that exact AirConnect release (AirConnect's version, no prefix) |
| `<branch>` / `pr-N` / `sha-xxxxxxx` | Development builds |

To build a specific AirConnect release, run the **Build** workflow manually and fill in `airconnect_version`, or build it locally:

```bash
docker buildx build --build-arg AIRCONNECT_VERSION=1.12.4 -t airconnect:1.12.4 .
```

Images are built for `linux/amd64` and `linux/arm64`.

## Troubleshooting

```bash
docker logs -f crosswind                   # both services, live
docker exec crosswind crosswind healthcheck
curl -s http://localhost:8089/api/status | jq
```

To run AirConnect interactively with debug logging:

```bash
docker exec -it crosswind bash
aircast-docker -d all=debug        # or airupnp-docker
```

Restart the container afterwards so the supervised instances start cleanly.

## Development

```bash
cd dashboard
go test ./...
# Run against a log directory without Docker:
LOG_DIR=/tmp/airconnect-logs DISCOVERY_INTERVAL=0 go run . serve
```

Layout:

```
Dockerfile                    multi-stage: Go dashboard → AirConnect fetch → LinuxServer Ubuntu base
dashboard/                    Go source for the dashboard (stdlib only) + embedded web UI
root/app/init.sh              s6 stage2 hook: disables services, then chains to docker-mods
root/etc/s6-overlay/s6-rc.d/  svc-aircast, svc-airupnp, svc-dashboard + log-* pipelines
```

## Changelog

**v1.3.0 (2026-12-07):** Renamed from **ui-airconnect** to **Crosswind**, with a new logo and icons, an image at `ghcr.io/mstras/crosswind` (still published under the old name too), a `crosswind` command, and branding throughout the dashboard and sign-in page.

**Unreleased:** Restart buttons for each service and an auto-restart watchdog for devices that stay unbridged (`AUTO_RESTART*`), with restart history in the dashboard.

**v1.1.0 (2026-11-30):** Optional sign-in page for the dashboard (`DASHBOARD_PASSWORD`), with signed session cookies, "keep me signed in", lockout after repeated failures, CSRF protection and a sign-out button. Without a password, the dashboard shows a banner warning that it is open.

**v1.0.0 (2026-11-30):** First release of ui-airconnect as a new fork
- New web dashboard with service status, bridged and available devices, live play state, and logs; JSON API; Docker healthcheck.
- Dockerfile is now multi-stage. The requested AirConnect version is actually honored, so version tags match their binaries. Removed `libssl-dev` and `unzip` from the runtime image and clean apt lists. Base image now comes from `ghcr.io/linuxserver/baseimage-ubuntu:noble`.
- s6: each service now has a logger pipeline, depends on `init-services`, and drops the unused `up` files. `AIRCAST_VAR=kill` and `AIRUPNP_VAR=kill` can now both be set (previously only one took effect). LinuxServer docker-mods keep working.
- CI: one workflow pushing to GHCR with `GITHUB_TOKEN`, using metadata/build-push actions, GHA cache, SBOM and provenance. Added lint and test jobs (gofmt, vet, `go test -race`, shellcheck, hadolint) and Dependabot. The unsafe `pull_request_target` workflow, which ran PR code with Docker Hub secrets, has been removed.

Changes before the fork (2021–2025) are in the [original project's changelog](https://github.com/1activegeek/docker-airconnect#changelog).

## License

Crosswind's own code (the dashboard, Dockerfile, s6 services, scripts and docs) is released under the [MIT License](LICENSE).

The image also includes third-party software that keeps its own license:

| Component | License |
| --- | --- |
| [AirConnect](https://github.com/philippe44/AirConnect) binaries (`aircast`, `airupnp`) | MIT, © philippe44 |
| [LinuxServer.io Ubuntu base image](https://github.com/linuxserver/docker-baseimage-ubuntu) (s6-overlay, Ubuntu packages) | GPL-3.0 for the base image; bundled packages under their own licenses |

The original [docker-airconnect](https://github.com/1activegeek/docker-airconnect) repository has no license file, so this project's MIT License covers only the work done in this fork. See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) for details. Both files are also included in the image at `/usr/share/doc/crosswind/`.
