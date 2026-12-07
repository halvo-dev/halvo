#!/usr/bin/env bash
# Self-test of the gitleaks allowlists in .gitleaks.toml (TASK-0324 B1).
#
# (a) Every file that an allowlist names, as it is in ROOT, scans clean.
# (b) A planted real-looking secret (a GitHub token, an AWS access key ID, a
#     freshly generated OpenSSH private key, and a generic API key with a new
#     value) in a copy of each of those files is found, as is a GitHub token
#     on a go.sum checksum line. The allowlists may only hide their exact
#     known values, never a file or a line.
#
# The planted values are generated at run time, so this script itself holds
# nothing a scanner would flag.
#
# Usage: scripts/split/gitleaks-selftest.sh [ROOT]   (default: the repository)
# Exit status: 0 both halves hold; 1 an allowlist is too wide or too narrow;
# 2 usage or tool error.
set -euo pipefail

ROOT=$(cd "${1:-$(git rev-parse --show-toplevel)}" && pwd -P)
CONFIG="$ROOT/.gitleaks.toml"
[[ -f "$CONFIG" ]] || { echo "gitleaks-selftest: $CONFIG missing" >&2; exit 2; }
command -v gitleaks >/dev/null || { echo "gitleaks-selftest: gitleaks missing" >&2; exit 2; }
command -v ssh-keygen >/dev/null || { echo "gitleaks-selftest: ssh-keygen missing" >&2; exit 2; }

# The files the allowlists name (each must exist).
FILES=(
  deploy/install/test/dpkg.bats
  deploy/install/test/firewall.bats
  deploy/install/test/node.bats
  internal/daemon/api/console_activity_test.go
  internal/shared/binaries/notices/rclone-1.76.0.txt
  internal/shared/logredact/logredact_test.go
  test/e2e/harness/scheddb.test.ts
  test/e2e/harness/smtpsink.test.ts
  tools/gen/testdata/spec0009-baseline-hashes.json
  tools/gen/toolchain.sum
  tools/release/repro_test.go
  web/app/e2e/schedules-databases.mock.spec.ts
  web/app/src/features/account/email-confirm.test.tsx
  web/app/src/features/account/ssh-keys.test.tsx
  web/app/src/features/auth/account-setup.test.tsx
  web/app/src/features/auth/password-reset.test.tsx
  web/app/src/features/databases/server-databases-page.test.tsx
  web/app/src/features/webhooks/webhooks.test.tsx
)

WORK=$(cd "$(mktemp -d "${TMPDIR:-/tmp}/halvo-gitleaks-selftest.XXXXXX")" && pwd -P)
trap 'rm -rf "$WORK"' EXIT

findings() { # DIR -> number of findings
  local report="$WORK/report.json"
  rm -f "$report"
  gitleaks dir "$1" --config "$CONFIG" --no-banner --log-level error --exit-code 0 --report-path "$report" >/dev/null
  python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1])) or []))' "$report"
}

rand() { # N ALPHABET -> N random characters of ALPHABET
  python3 -c 'import secrets,sys; print("".join(secrets.choice(sys.argv[2]) for _ in range(int(sys.argv[1]))), end="")' "$1" "$2"
}

ALNUM=ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789
failed=0

# (a) the known false positives pass.
mkdir -p "$WORK/known"
for f in "${FILES[@]}"; do
  [[ -f "$ROOT/$f" ]] || { echo "gitleaks-selftest: $f missing in $ROOT" >&2; exit 2; }
  mkdir -p "$WORK/known/$(dirname "$f")"
  cp "$ROOT/$f" "$WORK/known/$f"
done
n=$(findings "$WORK/known")
if [[ "$n" != 0 ]]; then
  echo "FAIL (a): $n findings in the allowlisted files as they are" >&2
  failed=1
else
  echo "ok (a): ${#FILES[@]} allowlisted files scan clean"
fi

# (b) planted secrets are found in every allowlisted file.
ssh-keygen -q -t ed25519 -N '' -C selftest -f "$WORK/key" >/dev/null
pat="$(printf 'gh%s_' p)$(rand 36 "$ALNUM")"
aws="$(printf 'AK%s' IA)$(rand 16 ABCDEFGHIJKLMNOPQRSTUVWXYZ234567)"
generic="$(rand 40 "$ALNUM")"
plant() { # KIND FILE -> appends the secret in a form that fits any text file
  case "$1" in
    github) printf '\ngithub_token = "%s"\n' "$pat" ;;
    aws) printf '\naws_access_key_id = "%s"\n' "$aws" ;;
    pem) printf '\n'; cat "$WORK/key" ;;
    generic) printf '\nconst API_TOKEN = "%s";\n' "$generic" ;;
  esac >>"$2"
}
for f in "${FILES[@]}"; do
  for kind in github aws pem generic; do
    dir="$WORK/planted-$kind"
    rm -rf "$dir"
    mkdir -p "$dir/$(dirname "$f")"
    cp "$ROOT/$f" "$dir/$f"
    plant "$kind" "$dir/$f"
    n=$(findings "$dir")
    if [[ "$n" == 0 ]]; then
      echo "FAIL (b): a planted $kind secret in $f is not found" >&2
      failed=1
    fi
  done
done
[[ $failed == 1 ]] || echo "ok (b): planted github/aws/pem/generic secrets found in each of ${#FILES[@]} files"

# A token on a checksum line of a go.sum file is found.
dir="$WORK/planted-h1"
mkdir -p "$dir/tools/gen"
{
  cat "$ROOT/tools/gen/toolchain.sum"
  printf 'example.com/mod v1.0.0 h1:%s= %s\n' "$(rand 43 "$ALNUM")" "$pat"
} >"$dir/tools/gen/toolchain.sum"
if [[ "$(findings "$dir")" == 0 ]]; then
  echo "FAIL (b): a token on an h1: checksum line is not found" >&2
  failed=1
else
  echo "ok (b): a token on an h1: checksum line is found"
fi

exit "$failed"
