#!/usr/bin/env bash
# TASK-0226: build the pinned git that the denylist oracle
# (internal/daemon/fs/denylist_oracle_test.go) compares against, and print
# the directory holding its binary. Ubuntu 24.04's git 2.43.0 strips a
# pattern's literal prefix before wildmatch ("a**/*/" then matches the
# directory "ab"), against gitignore(5); git 2.52.0 fixed it
# (jk/match-pathname-fix). The oracle refuses a git with the defect.
# Only the git binary is built (no gettext, Tcl/Tk, Perl, Python, curl,
# expat, OpenSSL or Rust); it needs make, a C compiler and zlib's headers.
# Usage: tools/ci/oracle-git.sh <work-directory>
set -euo pipefail

version=2.56.1
sha256=f0b0bf89264b9bd2e1c640363e7529643989da76281600473c50745cd34a607f
work=${1:?usage: oracle-git.sh <work-directory>}
src="$work/git-$version"

if [ ! -x "$src/git" ] || [ "$("$src/git" --version)" != "git version $version" ]; then
  mkdir -p -- "$work"
  rm -rf -- "$src" "$work/git.tar.xz"
  curl --fail --silent --show-error --location --proto '=https' \
    --connect-timeout 10 --max-time 60 --retry 3 --retry-all-errors -o "$work/git.tar.xz" \
    "https://cdn.kernel.org/pub/software/scm/git/git-$version.tar.xz"
  echo "$sha256  $work/git.tar.xz" | sha256sum -c - >&2
  tar -xJf "$work/git.tar.xz" -C "$work"
  rm -f -- "$work/git.tar.xz"
  make -C "$src" -j"$(nproc)" NO_GETTEXT=YesPlease NO_TCLTK=YesPlease NO_PERL=YesPlease \
    NO_PYTHON=YesPlease NO_CURL=YesPlease NO_EXPAT=YesPlease NO_OPENSSL=YesPlease NO_RUST=YesPlease git >&2
fi
test "$("$src/git" --version)" = "git version $version"
printf '%s\n' "$src"
