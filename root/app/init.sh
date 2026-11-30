#!/usr/bin/with-contenv bash
# shellcheck shell=bash
# s6-overlay stage2 hook (S6_STAGE2_HOOK). Runs before the service database
# is compiled, so services can be dropped from the "user" bundle here.

contents=/etc/s6-overlay/s6-rc.d/user/contents.d

is_off() {
  case "${1,,}" in
    false|0|no|off|kill) return 0 ;;
    *) return 1 ;;
  esac
}

disable() {
  rm -f -- "${contents}/svc-$1" "${contents}/log-$1"
  echo "[init] $1 disabled"
}

# Each service is checked on its own, so both can be disabled independently.
[[ "${AIRCAST_VAR:-}" == "kill" ]] && disable aircast
[[ "${AIRUPNP_VAR:-}" == "kill" ]] && disable airupnp
is_off "${DASHBOARD_ENABLED:-true}" && disable dashboard

# The LinuxServer base image uses this hook for docker-mods; keep it working.
if [[ -x /docker-mods ]]; then
  exec /docker-mods
fi
