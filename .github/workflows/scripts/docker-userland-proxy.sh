#!/usr/bin/env bash
# Turns dockerd's userland proxy on or off on a CI runner (SPEC-0005 D56) and
# checks that /etc/docker/daemon.json carries the requested value after the
# restart. The daemon root suite itself verifies the effective setting
# (SPEC-0004 § 5) against HALVO_EXPECT_USERLAND_PROXY and fails on a mismatch.
# Usage: docker-userland-proxy.sh on|off   (needs sudo and jq)
set -euo pipefail

want="${1:-}"
if [ "$want" != "on" ] && [ "$want" != "off" ]; then
  echo "usage: $0 on|off" >&2
  exit 2
fi

conf=/etc/docker/daemon.json
current='{}'
if sudo test -s "$conf"; then current="$(sudo cat "$conf")"; fi
value=false
if [ "$want" = "on" ]; then value=true; fi
printf '%s' "$current" | jq --argjson v "$value" '. + {"userland-proxy": $v}' | sudo tee "$conf" > /dev/null
sudo systemctl restart docker
docker info > /dev/null

got="$(sudo jq -r '."userland-proxy"' "$conf")"
echo "daemon.json userland-proxy: $got"
if [ "$got" != "$value" ]; then echo "userland-proxy is not $value in $conf" >&2; exit 1; fi
if pgrep -a dockerd | grep -q -- '--userland-proxy'; then
  echo "dockerd has a --userland-proxy flag that overrides $conf" >&2
  exit 1
fi
