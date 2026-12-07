#!/usr/bin/env bash
# Configure the public repository before its first release (docs/release.md).
# Only Jonas runs --apply with repository administrator access.
#
# Usage: release-settings.sh [--apply] [--repo OWNER/NAME] --reviewer LOGIN
#                            [--image-repository ghcr.io/OWNER/NAME]
#
# The default repository is halvo-dev/halvo. A dry run prints the requests
# without contacting GitHub. --apply requires gh and refuses private repos.
# Exit status: 0 success, 1 request or repository error, 2 usage error.
set -euo pipefail
export LC_ALL=C

repo=halvo-dev/halvo
reviewer=
image_repository=
apply=0

usage() {
  sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//' >&2
  exit "${1:-2}"
}

die() {
  printf '%s\n' "$1" >&2
  exit "${2:-1}"
}

while (($#)); do
  case "$1" in
    --apply) apply=1 ;;
    --repo) [[ $# -ge 2 ]] || usage; repo=$2; shift ;;
    --reviewer) [[ $# -ge 2 ]] || usage; reviewer=$2; shift ;;
    --image-repository)
      [[ ${2:-} =~ ^ghcr\.io/[a-z0-9-]+/[a-z0-9._-]+$ ]] || die 'invalid --image-repository' 2
      image_repository=$2
      shift
      ;;
    -h | --help) usage 0 ;;
    *) printf 'unknown argument: %s\n' "$1" >&2; usage ;;
  esac
  shift
done

[[ "$repo" =~ ^[A-Za-z0-9]+(-[A-Za-z0-9]+)*/[A-Za-z0-9_.-]+$ && "$repo" != */. && "$repo" != */.. ]] || die 'invalid --repo' 2
[[ -n "$reviewer" ]] || die '--reviewer is required' 2
[[ "$reviewer" =~ ^[A-Za-z0-9]+(-[A-Za-z0-9]+)*$ ]] || die 'invalid --reviewer' 2

base="repos/$repo"
environment="$base/environments/release"
policies="$environment/deployment-branch-policies"
rulesets="$base/rulesets"
ruleset_list="$rulesets?includes_parents=false"
workflow_permissions="$base/actions/permissions/workflow"
variables="$base/actions/variables"
variable_name=HALVO_IMAGE_REPOSITORY
variable_body=$(printf '{"name":"%s","value":"%s"}' "$variable_name" "$image_repository")
tag_policy='{"name":"v*","type":"tag"}'
workflow_permissions_body='{"default_workflow_permissions":"read","can_approve_pull_request_reviews":false}'

# GitHub's built-in repository admin role has ID 5.
printf -v tag_ruleset '%s' \
  '{"name":"release tags","target":"tag","enforcement":"active",' \
  '"bypass_actors":[{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"always"}],' \
  '"conditions":{"ref_name":{"include":["refs/tags/v*"],"exclude":[]}},' \
  '"rules":[{"type":"creation"},{"type":"update","parameters":{"update_allows_fetch_and_merge":false}},{"type":"deletion"}]}'

environment_body() {
  printf '{"reviewers":[{"type":"User","id":%s}],"prevent_self_review":false,"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}\n' "$1"
}

show_request() {
  printf '%s %s\n' "$1" "$2"
  if [[ $# -eq 3 ]]; then
    printf '%s\n' "$3"
  fi
}

api() {
  gh api --hostname github.com -H 'Accept: application/vnd.github+json' \
    -H 'X-GitHub-Api-Version: 2026-03-10' "$@" || return 1
}

write_request() {
  local method=$1 endpoint=$2
  show_request "$method" "$endpoint"
  if [[ $# -eq 3 ]]; then
    printf '%s\n' "$3" | api --method "$method" --input - -- "$endpoint" >/dev/null
  else
    api --method "$method" -- "$endpoint" >/dev/null
  fi
}

if ((apply == 0)); then
  printf 'Dry run for %s. Apply-time lookups fill in IDs and select conditional requests.\n\n' "$repo"
  show_request GET "$base"
  show_request GET "users/$reviewer"
  show_request GET "$ruleset_list"
  if [[ -n "$image_repository" ]]; then
    show_request GET "$variables"
  fi
  printf '\nReviewer ID 0 is a placeholder for %s.\n' "$reviewer"
  show_request PUT "$environment" "$(environment_body 0)"
  show_request GET "$policies"
  printf '\nFor each deployment policy other than the v* tag policy:\n'
  show_request DELETE "$policies/{policy_id}"
  printf '\nIf the v* tag policy is missing:\n'
  show_request POST "$policies" "$tag_policy"
  printf '\nIf the release tags ruleset is missing:\n'
  show_request POST "$rulesets" "$tag_ruleset"
  printf '\nIf the release tags ruleset exists:\n'
  show_request PUT "$rulesets/{ruleset_id}" "$tag_ruleset"
  printf '\n'
  show_request PUT "$workflow_permissions" "$workflow_permissions_body"
  if [[ -n "$image_repository" ]]; then
    printf '\nIf %s is missing:\n' "$variable_name"
    show_request POST "$variables" "$variable_body"
    printf '\nIf %s exists:\n' "$variable_name"
    show_request PATCH "$variables/$variable_name" "$variable_body"
  fi
else
  command -v gh >/dev/null || die 'gh is not installed'
  if ! private=$(api --jq .private -- "$base") || [[ "$private" != false ]]; then
    die "$repo is private or unreadable. Use the public repository."
  fi

  reviewer_id=$(api --jq .id -- "users/$reviewer")
  [[ "$reviewer_id" =~ ^[1-9][0-9]*$ ]] || die "No user ID found for $reviewer"
  ruleset_id=$(api --paginate --jq '.[] | select(.name == "release tags") | .id' -- "$ruleset_list")
  [[ -z "$ruleset_id" || "$ruleset_id" =~ ^[1-9][0-9]*$ ]] || die 'Expected at most one release tags ruleset with a valid ID'
  if [[ -n "$image_repository" ]]; then
    existing_variable=$(api --paginate --jq '.variables[] | select(.name == "HALVO_IMAGE_REPOSITORY") | .name' -- "$variables")
  fi

  write_request PUT "$environment" "$(environment_body "$reviewer_id")"
  current_policies=$(api --paginate --jq '.branch_policies[] | if .name == "v*" and .type == "tag" then "keep" else .id end' -- "$policies")
  has_tag_policy=0
  while IFS= read -r policy; do
    case "$policy" in
      '') ;;
      keep) has_tag_policy=1 ;;
      *)
        [[ "$policy" =~ ^[1-9][0-9]*$ ]] || die 'Invalid deployment policy ID'
        write_request DELETE "$policies/$policy"
        ;;
    esac
  done <<<"$current_policies"
  if ((has_tag_policy == 0)); then
    write_request POST "$policies" "$tag_policy"
  fi

  if [[ -z "$ruleset_id" ]]; then
    write_request POST "$rulesets" "$tag_ruleset"
  else
    write_request PUT "$rulesets/$ruleset_id" "$tag_ruleset"
  fi
  write_request PUT "$workflow_permissions" "$workflow_permissions_body"
  if [[ -n "$image_repository" ]]; then
    if [[ -z "$existing_variable" ]]; then
      write_request POST "$variables" "$variable_body"
    else
      write_request PATCH "$variables/$variable_name" "$variable_body"
    fi
  fi
  printf '\nApplied release settings to %s.\n' "$repo"
fi

if [[ -z "$image_repository" ]]; then
  printf '\n%s is still open. Pass --image-repository once the image name is decided.\n' "$variable_name"
fi
printf '\nManual GHCR step once the package exists. In Package settings > Manage Actions access,\nlimit Actions access to %s and give it write access for the release workflow.\n' "$repo"
