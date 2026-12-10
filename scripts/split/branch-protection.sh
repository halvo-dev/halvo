#!/usr/bin/env bash
# Apply the required protection of `main` to the public Halvo repository
# (threat model T-L03, ADR-0045 section 6). The settings are the ones in
# docs/release/branch-protection.md and `mainProtection` in
# tools/release/protection.go; keep all three equal.
#
# The private repository is on GitHub Free, where branch protection returns
# HTTP 403. The public repository created by the split is protected instead,
# and releases come from there.
#
# After merging the S-16 gate and before requiring its check, the
# coordinator allows pull_request_target in the Actions event policy. Target
# .github/workflows/s16-review.yml if file targeting is available. A
# repository-wide allowance covers all pull_request_target workflows on main.
# The release forkguard rejects other uses of the trigger and the .github/**
# gate requires code-owner review for workflow changes.
#
# Usage: branch-protection.sh [--apply] [--repo OWNER/NAME] [--branch NAME]
#
# Without --apply it only prints the requests it would send (no network).
# With --apply it refuses a private repository, sends the requests through
# `gh api` and then asks you to run the read-only checker:
#   cd tools/release && go run . protection --repo OWNER/NAME
#
# Exit status: 0 done (or dry run printed); 1 a request failed or the
# repository is private; 2 usage error.
set -euo pipefail

repo="halvo-dev/halvo"
branch="main"
apply=0

usage() {
  sed -n '2,/^set -euo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//' >&2
  exit "${1:-2}"
}

while (($#)); do
  case "$1" in
    --apply) apply=1 ;;
    --repo) [[ $# -ge 2 ]] || usage; repo="$2"; shift ;;
    --branch) [[ $# -ge 2 ]] || usage; branch="$2"; shift ;;
    -h | --help) usage 0 ;;
    *) echo "unknown argument: $1" >&2; usage ;;
  esac
  shift
done

[[ "$repo" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { echo "invalid --repo: $repo" >&2; exit 2; }
[[ "$branch" =~ ^[A-Za-z0-9_./-]+$ ]] || { echo "invalid --branch: $branch" >&2; exit 2; }

# Solo mode (2026-12-07): a pull request is required, but no approval, and
# the two release-evidence checks are left out until rc.1. See "Stricter
# mode" in docs/release/branch-protection.md.
# Required status checks are CI job names in .github/workflows.
# app_id 15368 is GitHub Actions: only a check run from a workflow counts,
# not a commit status that any token with statuses:write could post.
read -r -d '' protection <<'JSON' || true
{
  "required_status_checks": {
    "strict": false,
    "checks": [
      {"context": "lint and test", "app_id": 15368},
      {"context": "web checks", "app_id": 15368},
      {"context": "task scope", "app_id": 15368},
      {"context": "in-repo branch", "app_id": 15368},
      {"context": "s16 review", "app_id": 15368}
    ]
  },
  "enforce_admins": true,
  "required_pull_request_reviews": {
    "dismiss_stale_reviews": true,
    "require_code_owner_reviews": false,
    "required_approving_review_count": 0
  },
  "restrictions": null,
  "allow_force_pushes": false,
  "allow_deletions": false
}
JSON

base="repos/$repo/branches/$branch/protection"

if ((apply == 0)); then
  echo "dry run: nothing is sent; rerun with --apply to change $repo"
  echo
  echo "PUT $base"
  echo "$protection"
  echo
  echo "POST $base/required_signatures"
  exit 0
fi

command -v gh >/dev/null || { echo "gh is not installed" >&2; exit 1; }

private=$(gh api "repos/$repo" --jq .private)
if [[ "$private" != "false" ]]; then
  echo "$repo is private (or unreadable); this script is for the public repository" >&2
  exit 1
fi

echo "PUT $base"
gh api --method PUT "$base" -H "Accept: application/vnd.github+json" --input - <<<"$protection" >/dev/null
echo "POST $base/required_signatures"
gh api --method POST "$base/required_signatures" -H "Accept: application/vnd.github+json" >/dev/null

echo "applied. Verify read-only:"
echo "  cd tools/release && go run . protection --repo $repo --branch $branch"
