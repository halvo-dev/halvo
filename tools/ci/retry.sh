#!/usr/bin/env bash
# Run a command that downloads on a CI machine: tools/ci/retry.sh <command>...
# Each of three attempts gets 150 s (TASK-0626). Playwright's Chromium and its
# Ubuntu packages take 14 s on average, 75 s at most (11 green runs, 2026-12).
set -euo pipefail
if (($# == 0)); then
  echo "usage: retry.sh <command>..." >&2
  exit 2
fi
for attempt in 1 2 3; do
  if timeout -k 10 150 "$@"; then
    exit 0
  fi
  echo "attempt $attempt failed: $*" >&2
  # The limit can stop dpkg halfway; the next attempt needs a clean state.
  sudo dpkg --configure -a
done
exit 1
