#!/usr/bin/env bash
# Install Playwright's Chromium and its Ubuntu packages on a CI machine, and
# the further browsers named as arguments (webkit, firefox).
# `playwright install --with-deps` starts apt-get through sudo. A time limit
# of this user cannot stop that root process, and it would keep apt's lock
# from the next attempt (TASK-0626). So apt-install.sh installs the packages
# with root's limits, and only the browser download is limited here.
set -euo pipefail
cd "$(dirname "$0")/../.."
playwright=(pnpm --dir test/e2e exec playwright)
browsers=(chromium "$@")

# The dry run asks apt what is missing, so apt needs its package lists first.
bash tools/ci/apt-install.sh --update
# It exits with 1 both for missing packages and for errors; only its two
# known answers count, and the list must be complete.
answer=$("${playwright[@]}" install-deps --dry-run "${browsers[@]}") || true
if ! grep -qx 'All system dependencies are installed\.' <<< "$answer"; then
  count=$(sed -n 's/^Missing system dependencies (\([0-9]*\)):$/\1/p' <<< "$answer")
  packages=()
  while read -r package; do
    packages+=("$package")
  done < <(sed -nE 's/^  ([a-z0-9][a-z0-9+.:-]*)$/\1/p' <<< "$answer")
  if [ -z "$count" ] || ((count == 0 || count != ${#packages[@]})); then
    echo "cannot read Playwright's list of packages:" >&2
    printf '%s\n' "$answer" >&2
    exit 1
  fi
  bash tools/ci/apt-install.sh "${packages[@]}"
fi

# The download of Chromium took 103 s at most in the 1506 steps
# apt-install.sh names. Each browser has its own three attempts.
for browser in "${browsers[@]}"; do
  for attempt in 1 2 3; do
    if timeout -k 10 180 "${playwright[@]}" install "$browser"; then
      continue 2
    fi
    echo "$browser download attempt $attempt failed" >&2
  done
  exit 1
done
