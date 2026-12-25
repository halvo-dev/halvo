#!/usr/bin/env bash
# Install Ubuntu packages on a CI machine: tools/ci/apt-install.sh <package>...
# Every download has a time limit and three attempts (TASK-0626): one apt
# mirror that stopped answering held a job until its 90-minute limit. The
# installation itself needs no network, so no time limit can interrupt dpkg.
set -euo pipefail
if (($# == 0)); then
  echo "usage: apt-install.sh <package>..." >&2
  exit 2
fi

# The hosted image also lists Microsoft's repository; nothing here needs it.
lists=$(sudo grep -rl packages.microsoft.com /etc/apt/sources.list.d/ || true)
if [ -n "$lists" ]; then
  xargs -r sudo rm -f -- <<< "$lists"
fi

apt=(apt-get -o Acquire::Retries=2 -o Acquire::http::Timeout=20 -o Acquire::https::Timeout=20)
for attempt in 1 2 3; do
  if sudo timeout -k 10 60 "${apt[@]}" update &&
    sudo timeout -k 10 60 "${apt[@]}" install --download-only -y --no-install-recommends "$@"; then
    break
  fi
  if ((attempt == 3)); then
    echo "apt downloads failed three times: $*" >&2
    exit 1
  fi
  echo "apt download attempt $attempt failed; retrying" >&2
  sleep $((5 * attempt))
done
sudo env DEBIAN_FRONTEND=noninteractive "${apt[@]}" install --no-download -y --no-install-recommends "$@"
