#!/bin/sh
# The real CLI must fail for the intended finding, not a missing dependency,
# scanner outage, configuration error or unrelated fixture failure.
set -eu
mkdir -p .task/release-gates/fixtures
expect_failure() {
  fixture=$1
  expected=$2
  shift 2
  log=".task/release-gates/fixtures/$fixture.log"
  if "$@" > "$log" 2>&1; then
    echo "$fixture: violation unexpectedly passed" >&2
    exit 1
  fi
  if ! grep -F "$expected" "$log" > /dev/null; then
    cat "$log" >&2
    echo "$fixture: failed without the intended diagnosis" >&2
    exit 1
  fi
  printf '%s: rejected (%s)\n' "$fixture" "$expected"
}
expect_failure license GPL-2.0-only go run ./tools/licaudit audit -inventory tools/licaudit/testdata/disallowed.json
expect_failure sbom GPL-2.0-only go run ./tools/licaudit sbom -inventory tools/licaudit/testdata/disallowed.json
expect_failure repro 'non-reproducible output' go run ./tools/licaudit repro -first tools/licaudit/testdata/nonrepro/first -second tools/licaudit/testdata/nonrepro/second
expect_failure vuln 'reachable vulnerability GO-2022-1059' go run ./tools/licaudit vuln -root tools/licaudit/testdata/vulnerable
expect_failure a11y button-name pnpm --dir test/e2e exec playwright test --config a11y/violation.config.ts
