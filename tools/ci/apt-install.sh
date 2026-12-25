#!/usr/bin/env bash
# Install Ubuntu packages on a CI machine: tools/ci/apt-install.sh <package>...
# With --update instead of packages it only refreshes the package lists.
# Every download has a time limit and three attempts (TASK-0626): one apt
# mirror that stopped answering held a job until its 90-minute limit. The
# installation itself needs no network, so no time limit can interrupt dpkg.
#
# The limits must let a slow mirror finish. In 1506 browser steps (137 green
# runs, December 2026) 22.7 MB of packages took a few seconds, more than 150 s
# in 23 steps and 1151 s once, at 20 kB/s. apt continues a partial file, so
# the attempts add up: 3 x 450 s. The lists (15 MB) took up to 169 s in green
# runs, longer than one attempt; there too the attempts add up, to 3 x 90 s.
# timeout must run as root: a normal user's cannot stop apt-get.
#
# Hosted images name several mirrors by priority in apt-mirrors.txt, and apt
# starts every attempt with the first again. After a failed first attempt that
# mirror is left out, if there is another (TASK-0627).
set -euo pipefail
if (($# == 0)); then
  echo "usage: apt-install.sh --update | <package>..." >&2
  exit 2
fi

# The hosted image also lists Microsoft's repository; nothing here needs it.
lists=$(sudo grep -rl packages.microsoft.com /etc/apt/sources.list.d/ || true)
if [ -n "$lists" ]; then
  xargs -r sudo rm -f -- <<< "$lists"
fi

mirrors=${APT_MIRRORS:-/etc/apt/apt-mirrors.txt}
apt=(apt-get -o Acquire::Retries=2 -o Acquire::http::Timeout=20 -o Acquire::https::Timeout=20)
for attempt in 1 2 3; do
  if sudo timeout -k 10 90 "${apt[@]}" update; then
    if [ "$1" = --update ]; then
      exit 0
    fi
    if sudo timeout -k 10 450 "${apt[@]}" install --download-only -y --no-install-recommends "$@"; then
      break
    fi
  fi
  if ((attempt == 3)); then
    echo "apt downloads failed three times: $*" >&2
    exit 1
  fi
  echo "apt download attempt $attempt failed; retrying" >&2
  if ((attempt == 1)) && grep -qs 'priority:2' "$mirrors"; then
    sudo sed -i.bak '/priority:1[[:space:]]*$/d' "$mirrors" ||
      echo "cannot leave out the first mirror; retrying with the same list" >&2
  fi
  sleep $((5 * attempt))
done
sudo env DEBIAN_FRONTEND=noninteractive "${apt[@]}" install --no-download -y --no-install-recommends "$@"
