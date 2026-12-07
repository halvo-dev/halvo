#!/usr/bin/env bash
# Turns Docker's userns-remap on or off on a CI runner (ADR-0028) and checks
# that `docker info` reports the requested state. Used by the daemon root
# tests and the E2E jobs (SPEC-0002 AC-41, SPEC-0004 AC-41, AC-45).
# Usage: docker-userns.sh on|off   (needs sudo and jq)
set -euo pipefail

want="${1:-}"
if [ "$want" != "on" ] && [ "$want" != "off" ]; then
  echo "usage: $0 on|off" >&2
  exit 2
fi

conf=/etc/docker/daemon.json
current='{}'
if sudo test -s "$conf"; then current="$(sudo cat "$conf")"; fi
if [ "$want" = "on" ]; then
  printf '%s' "$current" | jq '. + {"userns-remap": "default"}' | sudo tee "$conf" > /dev/null
else
  printf '%s' "$current" | jq 'del(."userns-remap")' | sudo tee "$conf" > /dev/null
fi
sudo systemctl restart docker

options="$(docker info --format '{{json .SecurityOptions}}')"
echo "Docker security options: $options"
remapped=no
if grep -q 'name=userns' <<< "$options"; then remapped=yes; fi
if [ "$want" = "on" ] && [ "$remapped" != "yes" ]; then echo "userns-remap is not active" >&2; exit 1; fi
if [ "$want" = "off" ] && [ "$remapped" != "no" ]; then echo "userns-remap is still active" >&2; exit 1; fi
