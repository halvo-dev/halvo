#!/usr/bin/env bash
# Each job owns a fresh directory, even when it switches between sudo and
# the runner user. Root writes readable TSV files inside this runner-owned dir.
# The optional argument names another variable for a second directory of the
# same job (TASK-0431: the systemd step's results, artifact ac-results-systemd).
set -euo pipefail
name="${1:-AC_RESULTS_DIR}"
if [[ ! "$name" =~ ^AC_[A-Z]+_RESULTS_DIR$|^AC_RESULTS_DIR$ ]]; then
  echo "ac-results.sh: not a results directory variable: $name" >&2
  exit 2
fi
results=$(mktemp -d "${RUNNER_TEMP:?}/halvo-ac-results.XXXXXX")
echo "$name=$results" >> "${GITHUB_ENV:?}"
