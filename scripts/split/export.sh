#!/usr/bin/env bash
# Export one commit of the private Halvo repository as the two repositories of
# the public/internal split (TASK-0324):
#
#   OUT_PUBLIC    halvo-dev/halvo: the commit's tree without the private paths
#                 of scripts/split/private-paths.txt, with the slim public
#                 files of scripts/split/public/ installed, internal-notes/
#                 ignored and the public-mode marker .halvo-public added
#                 (TASK-0335), as ONE fresh commit ("Initial public commit").
#   OUT_INTERNAL  halvo-dev/halvo-internal: only the private paths, with their
#                 history up to SRC_COMMIT (git filter-repo), at their
#                 original paths. Clone it into ./internal-notes/ of a public
#                 working copy.
#
# Then it verifies both (see verify_public, verify_internal). It never pushes
# and never calls gh; creating the GitHub repositories is a separate, manual
# step.
#
# Usage: scripts/split/export.sh SRC_COMMIT OUT_PUBLIC OUT_INTERNAL
#
# Environment:
#   GIT_AUTHOR_NAME, GIT_AUTHOR_EMAIL  author of the public commit (required);
#                       the committer defaults to the author
#   HALVO_SPLIT_LOG_DIR  verification logs (default: OUT_PUBLIC.logs)
#   HALVO_SPLIT_VERIFY   "0" skips the build/test/lint verification (the
#                        history, file-list and gitleaks checks always run)
#
# Exit status: 0 exported and verified; 1 a verification failed; 2 usage or
# export error; 3 git filter-repo is missing (public export still verified).
set -euo pipefail

die() { echo "export.sh: $*" >&2; exit 2; }
log() { echo "== $*"; }

[[ $# -eq 3 ]] || die "usage: scripts/split/export.sh SRC_COMMIT OUT_PUBLIC OUT_INTERNAL"
: "${GIT_AUTHOR_NAME:?set GIT_AUTHOR_NAME for the public commit}"
: "${GIT_AUTHOR_EMAIL:?set GIT_AUTHOR_EMAIL for the public commit}"
export GIT_COMMITTER_NAME="${GIT_COMMITTER_NAME:-$GIT_AUTHOR_NAME}"
export GIT_COMMITTER_EMAIL="${GIT_COMMITTER_EMAIL:-$GIT_AUTHOR_EMAIL}"

REPO=$(git rev-parse --show-toplevel)
SRC=$(git -C "$REPO" rev-parse --verify --quiet "$1^{commit}") || die "$1 is not a commit"
for out in "$2" "$3"; do
  [[ ! -e "$out" ]] || [[ -z "$(ls -A "$out")" ]] || die "$out exists and is not empty"
done
mkdir -p "$2" "$3"
OUT_PUBLIC=$(cd "$2" && pwd -P)
OUT_INTERNAL=$(cd "$3" && pwd -P)
case "$OUT_PUBLIC/" in "$REPO"/*) die "OUT_PUBLIC must be outside the repository" ;; esac
case "$OUT_INTERNAL/" in "$REPO"/*) die "OUT_INTERNAL must be outside the repository" ;; esac
LOG_DIR="${HALVO_SPLIT_LOG_DIR:-$OUT_PUBLIC.logs}"
mkdir -p "$LOG_DIR"
LOG_DIR=$(cd "$LOG_DIR" && pwd -P)
# The physical path: on macOS $TMPDIR is behind the /var -> /private/var
# symlink, and go's -overlay paths (TestTestKeysBuild) must match go env.
WORK=$(cd "$(mktemp -d "${TMPDIR:-/tmp}/halvo-split.XXXXXX")" && pwd -P)
trap 'rm -rf "$WORK"' EXIT

# The private list of the exported commit, without comments and blank lines;
# a trailing "/" marks a directory.
git -C "$REPO" show "$SRC:scripts/split/private-paths.txt" \
  | sed -e 's/#.*//' -e 's/[[:space:]]*$//' -e '/^$/d' >"$WORK/private-paths"
[[ -s "$WORK/private-paths" ]] || die "no private paths in scripts/split/private-paths.txt"
while IFS= read -r p; do
  case "$p" in
    /* | *..* | *'*'* | *'?'* | *'['*) die "private path $p is not a plain repository-relative path" ;;
  esac
done <"$WORK/private-paths"
sed 's:/*$::' "$WORK/private-paths" >"$WORK/filter-paths"
# Earlier names of private files (filter-repo does not follow renames).
git -C "$REPO" show "$SRC:scripts/split/private-history-aliases.txt" \
  | sed -e 's/#.*//' -e 's/[[:space:]]*$//' -e '/^$/d' >"$WORK/aliases" \
  || die "no scripts/split/private-history-aliases.txt in $SRC"
while IFS= read -r p; do
  case "$p" in
    /* | *..* | *'*'* | *'?'* | *'['* | */) die "history alias $p is not a plain file path" ;;
  esac
done <"$WORK/aliases"
cat "$WORK/aliases" >>"$WORK/filter-paths"

failed=0
fail() { echo "FAIL: $*" >&2; failed=1; }

# ---- 1. public repository ---------------------------------------------------
log "public tree of $SRC into $OUT_PUBLIC"
git -C "$REPO" archive --format=tar "$SRC" | tar -x -C "$OUT_PUBLIC"
while IFS= read -r p; do
  rm -rf -- "${OUT_PUBLIC:?}/${p%/}"
done <"$WORK/private-paths"
# The slim public replacements (AGENTS.md, CONTRIBUTING.md).
cp -R "$OUT_PUBLIC/scripts/split/public/." "$OUT_PUBLIC/"
# The public-mode marker (TASK-0335): only this script creates it. Without it
# repocheck tasks/scope and releasecheck fail when the internal notes are
# missing; with it they print "internal notes not present: ... skipped".
# A marker in SRC itself is a verification failure (verify_public).
rm -rf -- "${OUT_PUBLIC:?}/.halvo-public"
printf '%s\n' \
  '# Marks the public Halvo repository (written by scripts/split/export.sh).' \
  '# Checks that need the internal notes of the maintainers skip here; elsewhere they fail.' \
  >"$OUT_PUBLIC/.halvo-public"
if ! grep -qx 'internal-notes/' "$OUT_PUBLIC/.gitignore" 2>/dev/null; then
  printf '\n# Maintainer notes (halvo-internal), cloned here; never committed.\ninternal-notes/\n' >>"$OUT_PUBLIC/.gitignore"
fi
git -C "$OUT_PUBLIC" init -q -b main
git -C "$OUT_PUBLIC" add -A
git -C "$OUT_PUBLIC" commit -q -m "Initial public commit"
log "public: $(git -C "$OUT_PUBLIC" rev-parse HEAD), $(git -C "$OUT_PUBLIC" ls-files | wc -l | tr -d ' ') files"

# ---- 2. internal repository -------------------------------------------------
internal=1
if command -v git-filter-repo >/dev/null 2>&1; then
  log "internal history of the private paths into $OUT_INTERNAL"
  rmdir "$OUT_INTERNAL"
  git clone -q --no-local --no-checkout "$REPO" "$OUT_INTERNAL"
  git -C "$OUT_INTERNAL" update-ref refs/heads/main "$SRC"
  git -C "$OUT_INTERNAL" symbolic-ref HEAD refs/heads/main
  # Only main (= SRC) is exported: no other branch, tag or remote ref.
  git -C "$OUT_INTERNAL" for-each-ref --format='%(refname)' \
    | { grep -vx 'refs/heads/main' || true; } \
    | while IFS= read -r ref; do git -C "$OUT_INTERNAL" update-ref -d "$ref"; done
  git -C "$OUT_INTERNAL" remote remove origin
  git -C "$OUT_INTERNAL" filter-repo --quiet --force --paths-from-file "$WORK/filter-paths" >"$LOG_DIR/filter-repo.log" 2>&1
  git -C "$OUT_INTERNAL" checkout -q main
  log "internal: $(git -C "$OUT_INTERNAL" rev-list --count main) commits, $(git -C "$OUT_INTERNAL" ls-files | wc -l | tr -d ' ') files"
else
  internal=0
  echo "skipped: git-filter-repo missing (install it; export.sh never installs tools)" >&2
fi

# ---- 3. verification --------------------------------------------------------
# run NAME CMD...: run a step, log its output to LOG_DIR/NAME.log.
run() {
  local name=$1
  shift
  log "$name: $*"
  if "$@" >"$LOG_DIR/$name.log" 2>&1; then
    echo "   ok ($name)"
  else
    fail "$name (exit $?, log $LOG_DIR/$name.log)"
    tail -n 20 "$LOG_DIR/$name.log" >&2 || true
  fi
}

# go test without Docker: the packages whose test binaries do not link
# testcontainers; Docker-backed suites run in CI (task test).
go_test_no_docker() {
  local pkgs
  # A package is out when any of its test variants (internal or external
  # test package) links testcontainers.
  pkgs=$(go list -test -f '{{if .ForTest}}{{.ForTest}} {{join .Deps " "}}{{end}}' ./... \
    | awk '{ seen[$1] = 1; if ($0 ~ /testcontainers-go/) docker[$1] = 1 }
           END { for (p in seen) if (!(p in docker)) print p }' | sort)
  # shellcheck disable=SC2086 # one argument per package
  DOCKER_HOST=unix:///nonexistent/docker.sock go test -short -count=1 $pkgs
}

verify_public() {
  local clone="$WORK/public-clone"
  git clone -q "$OUT_PUBLIC" "$clone"
  # No private path in the public history (one commit, but check all refs).
  # A private file with a slim public replacement (AGENTS.md) must hold
  # exactly the replacement.
  while IFS= read -r p; do
    if [[ -f "$OUT_PUBLIC/scripts/split/public/$p" ]]; then
      git -C "$OUT_PUBLIC" show "HEAD:$p" | cmp -s - "$OUT_PUBLIC/scripts/split/public/$p" \
        || fail "public $p is not the slim replacement"
    elif [[ -n "$(git -C "$OUT_PUBLIC" log --all --oneline -- "${p%/}")" ]]; then
      fail "public history contains private path $p"
    fi
  done <"$WORK/private-paths"
  [[ "$(git -C "$OUT_PUBLIC" rev-list --all --count)" == 1 ]] || fail "public repository has more than one commit"
  [[ "$(git -C "$OUT_PUBLIC" log -1 --format=%s)" == "Initial public commit" ]] || fail "public commit message"
  # The private repository never carries the marker: there it would turn a
  # deleted task directory into a skip.
  if git -C "$REPO" cat-file -e "$SRC:.halvo-public" 2>/dev/null; then
    fail "$SRC carries .halvo-public; only the public export may"
  fi
  # The public tree carries the marker as a regular file, so the internal-notes
  # checks skip there instead of failing (TASK-0335).
  [[ "$(git -C "$OUT_PUBLIC" ls-tree HEAD -- .halvo-public | awk '{ print $1 }')" == 100644 ]] \
    || fail "public commit lacks the regular file .halvo-public"
  run gitleaks-selftest "$clone/scripts/split/gitleaks-selftest.sh" "$clone"
  run gitleaks-dir gitleaks dir "$clone" --config "$clone/.gitleaks.toml" --redact --no-banner --report-path "$LOG_DIR/gitleaks-dir.json"
  run gitleaks-git gitleaks git "$OUT_PUBLIC" --config "$clone/.gitleaks.toml" --redact --no-banner --report-path "$LOG_DIR/gitleaks-git.json"
  # The host list is private, so the public tree lacks it: give repocheck the
  # list of SRC in a notes directory outside OUT_PUBLIC and make a missing
  # list an error, never a skip (B2).
  mkdir -p "$WORK/notes/scripts/split"
  git -C "$REPO" show "$SRC:scripts/split/internal-hosts.txt" >"$WORK/notes/scripts/split/internal-hosts.txt" \
    || fail "no scripts/split/internal-hosts.txt in $SRC"
  (
    cd "$clone"
    unset HALVO_INTERNAL_DIR
    run repocheck-public env HALVO_INTERNAL_DIR="$WORK/notes" go run ./tools/repocheck public -require-hosts
    # Without notes the marker turns the task checks into a skip (exit 0).
    run repocheck-tasks-public go run ./tools/repocheck tasks
    grep -qx 'internal notes not present: repocheck tasks skipped' "$LOG_DIR/repocheck-tasks-public.log" \
      || fail "repocheck tasks did not skip in the public export (log $LOG_DIR/repocheck-tasks-public.log)"
    if [[ "${HALVO_SPLIT_VERIFY:-1}" != 0 ]]; then
      run go-build go build ./...
      run go-test-no-docker go_test_no_docker
      run pnpm-install pnpm install --frozen-lockfile
      run web-typecheck pnpm --dir web/app run typecheck
      run web-lint pnpm --dir web/app run lint
      run web-vitest pnpm --dir web/app run test
      run harness-unit node --test "test/e2e/harness/*.test.ts"
      run task-lint task lint
    fi
    exit "$failed"
  ) || failed=1
}

# outside_private FILE...: print the paths of FILE (one per line, or
# "<file>\t<path>" pairs) that lie neither under a private entry nor are a
# history alias. One awk pass: no nested read loops (bash 3.2 on macOS
# breaks the outer loop's stdin when a function returns from a redirected
# inner loop, which spun forever in round 2).
outside_private() {
  awk -F'\t' '
    FILENAME == ARGV[1] { priv[$0] = 1; next }
    FILENAME == ARGV[2] { alias[$0] = 1; next }
    $0 != "" {
      path = (NF > 1) ? $2 : $1
      ok = (path in alias)
      for (p in priv) {
        if (substr(p, length(p)) == "/") { if (index(path, p) == 1) ok = 1 }
        else if (path == p) ok = 1
      }
      if (!ok) print
    }' "$WORK/private-paths" "$WORK/aliases" "$@"
}

verify_internal() {
  # Every tracked file lies under a private path, every private path has a
  # file, and no commit of the history touches anything but private paths
  # and their earlier names (private-history-aliases.txt).
  git -C "$OUT_INTERNAL" ls-files >"$WORK/internal-files"
  git -C "$OUT_INTERNAL" log --all --format= --name-only | sed '/^$/d' | sort -u >"$WORK/internal-history"
  local line
  outside_private "$WORK/internal-files" "$WORK/internal-history" | sort -u >"$WORK/internal-public"
  while IFS= read -r line; do
    fail "internal repository has a public path: $line"
  done <"$WORK/internal-public"
  local p
  while IFS= read -r p; do
    case "$p" in
      */) grep -q "^$p" "$WORK/internal-files" || fail "internal repository lacks $p" ;;
      *) grep -qxF "$p" "$WORK/internal-files" || fail "internal repository lacks $p" ;;
    esac
  done <"$WORK/private-paths"
  # The tree equals the private part of SRC.
  local want
  # shellcheck disable=SC2046 # one pathspec per private path, none with spaces
  want=$(git -C "$REPO" ls-tree -r --name-only "$SRC" -- $(cat "$WORK/filter-paths") | sort)
  [[ "$want" == "$(sort "$WORK/internal-files")" ]] || fail "internal tree differs from the private paths of $SRC"
  # Every private file keeps its whole history, across renames (B3): each
  # name that `git log --follow` reports for it in SRC is a private path or a
  # history alias, so filter-repo kept it. (Comparing commit counts between
  # the two repositories is not stable: --follow's copy detection picks a
  # different source among the kept task files after the filter.)
  local f
  : >"$WORK/follow-names"
  while IFS= read -r f; do
    git -C "$REPO" log --follow --name-only --format= "$SRC" -- "$f" \
      | awk -v f="$f" 'NF { print f "\t" $0 }' | sort -u >>"$WORK/follow-names"
  done <"$WORK/internal-files"
  outside_private "$WORK/follow-names" >"$WORK/follow-missing"
  while IFS="$(printf '\t')" read -r f p; do
    fail "history of $f reaches $p, which is neither a private path nor in private-history-aliases.txt"
  done <"$WORK/follow-missing"
  [[ -s "$WORK/follow-missing" ]] || echo "   ok (follow history of $(wc -l <"$WORK/internal-files" | tr -d ' ') private files is private or aliased)"
}

log "verify public"
verify_public
if [[ $internal == 1 ]]; then
  log "verify internal"
  verify_internal
fi
log "logs: $LOG_DIR"
if [[ $failed != 0 ]]; then
  echo "export.sh: verification failed" >&2
  exit 1
fi
if [[ $internal == 0 ]]; then
  exit 3
fi
log "exported and verified"
