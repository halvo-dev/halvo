#!/usr/bin/env bash
# Regression test of scripts/split/export.sh's verification (TASK-0324 B2, B3).
# In a temporary clone of SRC_COMMIT (default HEAD) it commits one defect at a
# time and requires the export to fail on it:
#   host     a public Markdown file names an internal host from the private
#            host list: `repocheck public -require-hosts` must fail, not skip;
#   aliases  the history aliases are emptied: the `git log --follow`
#            comparison must report the lost history of the renamed files;
#   marker   the private tree carries the public-mode marker .halvo-public
#            (TASK-0335): the export must refuse it.
# The build/test verification is skipped (HALVO_SPLIT_VERIFY=0); the history,
# gitleaks and repocheck checks always run. Needs git filter-repo.
#
# Usage: scripts/split/export-test.sh [SRC_COMMIT]
set -euo pipefail

REPO=$(git rev-parse --show-toplevel)
SRC=$(git -C "$REPO" rev-parse --verify "${1:-HEAD}^{commit}")
WORK=$(cd "$(mktemp -d "${TMPDIR:-/tmp}/halvo-export-test.XXXXXX")" && pwd -P)
trap 'rm -rf "$WORK"' EXIT
export GIT_AUTHOR_NAME="Export test" GIT_AUTHOR_EMAIL="export-test@example.invalid"
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
export HALVO_SPLIT_VERIFY=0

failed=0
# expect_failure NAME PATTERN: export the clone's HEAD; the export must exit 1
# and its output must contain PATTERN.
expect_failure() {
  local name=$1 pattern=$2 code=0 pid watchdog
  (cd "$WORK/src" && HALVO_SPLIT_LOG_DIR="$WORK/$name.logs" exec scripts/split/export.sh HEAD "$WORK/$name.public" "$WORK/$name.internal") \
    >"$WORK/$name.out" 2>&1 &
  pid=$!
  # Bound every export (round 2 spun in a bash 3.2 read loop): kill the
  # export and its children after HALVO_EXPORT_TEST_TIMEOUT seconds.
  (
    sleep "${HALVO_EXPORT_TEST_TIMEOUT:-1800}"
    echo "export-test: $name export exceeded ${HALVO_EXPORT_TEST_TIMEOUT:-1800}s, killed" >>"$WORK/$name.out"
    pkill -TERM -P "$pid" 2>/dev/null
    kill -TERM "$pid" 2>/dev/null
  ) &
  watchdog=$!
  wait "$pid" || code=$?
  pkill -TERM -P "$watchdog" 2>/dev/null || true
  kill "$watchdog" 2>/dev/null || true
  wait "$watchdog" 2>/dev/null || true
  if [[ $code == 1 ]] && grep -rqF -- "$pattern" "$WORK/$name.out" "$WORK/$name.logs"; then
    echo "ok ($name): the export fails on it"
  else
    echo "FAIL ($name): exit $code, want 1 with \"$pattern\"" >&2
    tail -n 30 "$WORK/$name.out" >&2
    failed=1
  fi
}

git clone -q --no-local --no-checkout "$REPO" "$WORK/src"
git -C "$WORK/src" checkout -q -B export-test "$SRC"

# host: a planted internal host in a public document.
host=$(sed -e 's/#.*//' -e '/^$/d' -e '/^md:/d' -e 's/[[:space:]]*$//' "$WORK/src/scripts/split/internal-hosts.txt" | head -n 1)
[[ -n "$host" ]] || { echo "export-test: no host in the host list" >&2; exit 2; }
printf '# Planted\n\nDeploy to %s first.\n' "$host" >"$WORK/src/docs/planted-host.md"
git -C "$WORK/src" add docs/planted-host.md
git -C "$WORK/src" commit -qm "test: planted internal host"
expect_failure host "docs/planted-host.md:3: internal host or path"

# aliases: without the history aliases the renamed product documents lose
# their history before the rename.
git -C "$WORK/src" checkout -q -B export-test "$SRC"
sed -i.bak -e '/^[^#]/d' "$WORK/src/scripts/split/private-history-aliases.txt"
rm -f "$WORK/src/scripts/split/private-history-aliases.txt.bak"
git -C "$WORK/src" commit -qam "test: no history aliases"
expect_failure aliases "history of docs/01-halvo-overview.md"

# marker: the public-mode marker committed to the private tree.
git -C "$WORK/src" checkout -q -B export-test "$SRC"
printf 'planted\n' >"$WORK/src/.halvo-public"
git -C "$WORK/src" add .halvo-public
git -C "$WORK/src" commit -qm "test: public marker in the private tree"
expect_failure marker "carries .halvo-public; only the public export may"

exit "$failed"
