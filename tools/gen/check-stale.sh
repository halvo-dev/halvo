#!/bin/sh
# Reproduce a tracked orphan without changing the real Git index or HEAD.
set -eu

cd "$(git rev-parse --show-toplevel)"
stale=gen/proto/codegen_check_obsolete.pb.go
if [ -e "$stale" ]; then
  echo "Refusing to overwrite $stale" >&2
  exit 1
fi
scratch=$(mktemp -d tools/gen/.gencheck-XXXXXX)
trap 'rm -f "$stale"; rm -rf "$scratch"' EXIT HUP INT TERM
export GIT_INDEX_FILE="$PWD/$scratch/index"
git read-tree HEAD
printf '// Code generated for the stale-output check; DO NOT EDIT.\n' > "$stale"
git add -- "$stale"

if task gen:check > "$scratch/output" 2>&1; then
  cat "$scratch/output"
  echo "gen:check accepted a tracked obsolete output" >&2
  exit 1
fi
cat "$scratch/output"
test ! -e "$stale"
# A generation failure must not masquerade as a successful stale-file check.
test "$(git diff --name-status -- gen/)" = "$(printf 'D\t%s' "$stale")"
echo "PASS: gen:check rejected and removed the tracked obsolete output."
