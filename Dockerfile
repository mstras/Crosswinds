# syntax=docker/dockerfile:1

# AirConnect release to bundle: a tag such as "1.12.4", or "latest".
ARG AIRCONNECT_VERSION=latest

# ---------------------------------------------------------------------------
# Dashboard: static Go binary, cross-compiled on the build host (no QEMU).
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1-alpine AS dashboard
ARG TARGETOS
ARG TARGETARCH
ARG VCS_REF=dev
WORKDIR /src
COPY dashboard/ ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VCS_REF}" -o /out/crosswind .

# ---------------------------------------------------------------------------
# AirConnect binaries for the target architecture.
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM alpine:3 AS airconnect
ARG TARGETARCH
ARG AIRCONNECT_VERSION
SHELL ["/bin/ash", "-eo", "pipefail", "-c"]
# hadolint ignore=DL3018
RUN apk add --no-cache curl jq unzip
WORKDIR /tmp/airconnect
# "latest" is resolved through the /releases/latest redirect (no API rate
# limit); the GitHub API is only a fallback if the asset name ever changes.
RUN case "$TARGETARCH" in \
      amd64) arch=linux-x86_64 ;; \
      arm64) arch=linux-aarch64 ;; \
      *) echo "Unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    repo=https://github.com/philippe44/AirConnect; \
    tag="$AIRCONNECT_VERSION"; \
    if [ -z "$tag" ] || [ "$tag" = "latest" ]; then \
      tag="$(curl -fsSLo /dev/null -w '%{url_effective}' "$repo/releases/latest")"; \
      tag="${tag##*/}"; \
    fi; \
    echo "Fetching AirConnect $tag for $arch"; \
    if ! curl -fsSL -o airconnect.zip "$repo/releases/download/$tag/AirConnect-$tag.zip"; then \
      url="$(curl -fsSL "https://api.github.com/repos/philippe44/AirConnect/releases/tags/$tag" \
        | jq -r '[.assets[] | select(.name | endswith(".zip")) | .browser_download_url][0] // empty')"; \
      [ -n "$url" ] || { echo "No release zip found for $tag" >&2; exit 1; }; \
      curl -fsSL -o airconnect.zip "$url"; \
    fi; \
    unzip -j airconnect.zip "aircast-$arch" "airupnp-$arch" -d /out; \
    mv "/out/aircast-$arch" /out/aircast-docker; \
    mv "/out/airupnp-$arch" /out/airupnp-docker; \
    chmod 0755 /out/aircast-docker /out/airupnp-docker; \
    echo "$tag" > /out/AIRCONNECT_VERSION

# ---------------------------------------------------------------------------
# Runtime image
# ---------------------------------------------------------------------------
FROM ghcr.io/linuxserver/baseimage-ubuntu:noble

ARG VCS_REF
LABEL org.opencontainers.image.title="Crosswind" \
      org.opencontainers.image.description="AirPlay to Chromecast, UPnP and Sonos (AirConnect) with a live dashboard" \
      org.opencontainers.image.source="https://github.com/mstras/crosswind" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.revision="${VCS_REF}"

# S6_STAGE2_HOOK: our hook disables services, then chains to /docker-mods.
ENV S6_STAGE2_HOOK=/app/init.sh \
    DASHBOARD_ENABLED=true \
    DASHBOARD_PORT=8089 \
    DISCOVERY_INTERVAL=60

# AirConnect loads OpenSSL dynamically at runtime.
# hadolint ignore=DL3008
RUN apt-get update \
 && apt-get install -y --no-install-recommends libssl3t64 \
 && rm -rf /var/lib/apt/lists/* /tmp/* /var/tmp/*

COPY --from=airconnect /out/aircast-docker /out/airupnp-docker /usr/bin/
COPY --from=airconnect /out/AIRCONNECT_VERSION /app/AIRCONNECT_VERSION
COPY --from=dashboard /out/crosswind /app/crosswind
# `crosswind` on PATH; the old name stays as an alias for existing scripts.
RUN ln -s /app/crosswind /usr/local/bin/crosswind \
 && ln -s /app/crosswind /app/airconnect-dashboard
COPY root/ /
COPY LICENSE THIRD_PARTY_NOTICES.md /usr/share/doc/crosswind/

HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
  CMD ["/app/crosswind", "healthcheck"]

ENTRYPOINT ["/init"]
