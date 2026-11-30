# Third-party notices

ui-airconnect's own code is released under the MIT License (see `LICENSE`).
The container image it builds also includes, or is built on, the following
third-party components. Each one stays under its own license.

## AirConnect

- Project: https://github.com/philippe44/AirConnect
- Included as: the prebuilt `aircast` and `airupnp` binaries, installed at
  `/usr/bin/aircast-docker` and `/usr/bin/airupnp-docker`
- License: MIT

```
(c) Philippe, philippe_44@outlook.com

This is under MIT license (https://mit-license.org)

This program uses 3rd party software that is licensed by their
author under their own conditions.
```

AirConnect itself bundles more third-party libraries under their own terms.
See the upstream repository for details.

## LinuxServer.io Ubuntu base image

- Project: https://github.com/linuxserver/docker-baseimage-ubuntu
- Included as: the runtime base image (`ghcr.io/linuxserver/baseimage-ubuntu:noble`),
  including s6-overlay and Ubuntu packages
- License: GPL-3.0 for the LinuxServer.io base image repository. Bundled
  components (Ubuntu packages, s6-overlay, OpenSSL and others) keep their own
  licenses. Their notices can be found in the image under
  `/usr/share/doc/*/copyright`.

## docker-airconnect (original project)

- Project: https://github.com/1activegeek/docker-airconnect by Shawn Mix (1activegeek)
- Relationship: ui-airconnect began as a fork of this repository. Most of it
  has since been rewritten: the Dockerfile, s6 services, init hook, CI and
  documentation are new, and the dashboard was added. The service launch
  scripts still follow the original's structure and environment-variable
  interface (`AIRCAST_VAR`, `AIRUPNP_VAR`, `kill`).
- License: the original repository has **no license file**. ui-airconnect's
  MIT License therefore applies only to the work in this fork and does not
  claim to relicense any of the original author's code.

## Build-time only (not shipped in the image)

- Go toolchain (`golang:1-alpine`): BSD-3-Clause
- Alpine Linux, curl, jq, unzip (used only to download and unpack AirConnect):
  their respective licenses
