#!/usr/bin/env bash
# Exercise the release settings against a local gh fake, with jq for JSON checks.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/halvo-release-settings.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
export PATH="$work:$PATH"
export FAKE_GH_LOG="$work/requests"

cat >"$work/gh" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail

[[ $# -ge 7 && "$1" == api && "$2" == --hostname && "$3" == github.com &&
   "$4" == -H && "$5" == 'Accept: application/vnd.github+json' &&
   "$6" == -H && "$7" == 'X-GitHub-Api-Version: 2026-03-10' ]]
shift 7
method=GET
input=0
paginate=0
query=
while [[ "$1" != -- ]]; do
  case "$1" in
    --method) method=$2; shift ;;
    --input) [[ "$2" == - ]]; input=1; shift ;;
    --paginate) paginate=1 ;;
    --jq) query=$2; shift ;;
    *) exit 99 ;;
  esac
  shift
done
shift
[[ $# -eq 1 ]]
printf '%s %s\n' "$method" "$1" >>"$FAKE_GH_LOG"
if ((input)); then
  jq -c . >>"$FAKE_GH_LOG"
fi

base=repos/example/halvo
policies="$base/environments/release/deployment-branch-policies"
case "$method $1" in
  "GET $base")
    case "$FAKE_GH_STATE" in
      private) response='{"private":true}' ;;
      unreadable)
        printf 'gh: Not Found (HTTP 404)\n' >&2
        exit 1
        ;;
      *) response='{"private":false}' ;;
    esac
    ;;
  'GET users/release-owner')
    if [[ "$FAKE_GH_STATE" == reviewer_error ]]; then
      exit 77
    fi
    response='{"id":42}'
    ;;
  "GET $base/rulesets?includes_parents=false")
    [[ $paginate == 1 ]]
    case "$FAKE_GH_STATE" in
      existing) response='[{"name":"unrelated","id":8},{"name":"release tags","id":19}]' ;;
      duplicate_ruleset) response='[{"name":"release tags","id":19},{"name":"release tags","id":20}]' ;;
      *) response='[{"name":"unrelated","id":8}]' ;;
    esac
    ;;
  "GET $policies")
    [[ $paginate == 1 ]]
    case "$FAKE_GH_STATE" in
      existing) response='{"branch_policies":[{"id":5,"name":"v*","type":"tag"},{"id":6,"name":"v*","type":"branch"},{"id":7,"name":"channels","type":"tag"}]}' ;;
      invalid_policy_id) response='{"branch_policies":[{"id":"invalid","name":"main","type":"branch"}]}' ;;
      *) response='{"branch_policies":[]}' ;;
    esac
    ;;
  "GET $base/actions/variables")
    [[ $paginate == 1 ]]
    response='{"variables":[{"name":"UNRELATED"}]}'
    if [[ "$FAKE_GH_STATE" == existing ]]; then
      response='{"variables":[{"name":"HALVO_IMAGE_REPOSITORY"}]}'
    fi
    ;;
  "PUT $base/environments/release" | "PUT $base/actions/permissions/workflow" | \
    "POST $policies" | "POST $base/rulesets" | "PUT $base/rulesets/19" | \
    "POST $base/actions/variables" | "PATCH $base/actions/variables/HALVO_IMAGE_REPOSITORY")
    [[ $input == 1 ]]
    exit
    ;;
  "DELETE $policies/6" | "DELETE $policies/7")
    [[ $input == 0 ]]
    exit
    ;;
  *) exit 99 ;;
esac
jq -r "$query" <<<"$response"
BASH
chmod +x "$work/gh"
[[ $(command -v gh) == "$work/gh" ]]

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

run() {
  local expected=$1 state=$2 code=0
  shift 2
  : >"$FAKE_GH_LOG"
  FAKE_GH_STATE=$state "$here/release-settings.sh" "$@" >"$work/output" 2>&1 || code=$?
  if [[ "$code" != "$expected" ]]; then
    cat "$work/output" >&2
    fail "exit $code, expected $expected for $*"
  fi
}

contains() {
  grep -Fq -- "$2" "$1" || fail "missing '$2' in ${1##*/}"
}

request_body() {
  local file=$1 request=$2 filter=$3
  awk -v request="$request" '$0 == request {getline; print; exit}' "$file" |
    jq -es "length == 1 and (.[0] | $filter)" >/dev/null || fail "$request has an unexpected JSON body"
}

base=repos/example/halvo
environment="$base/environments/release"
policies="$environment/deployment-branch-policies"
rulesets="$base/rulesets"
permissions="$base/actions/permissions/workflow"
variables="$base/actions/variables"
image=ghcr.io/example/halvo.panel-v1
args=(--repo example/halvo --reviewer release-owner --image-repository "$image")
log=$FAKE_GH_LOG
out="$work/output"

check_environment() {
  request_body "$1" "PUT $environment" ". == {
    reviewers: [{type: \"User\", id: $2}], prevent_self_review: false,
    deployment_branch_policy: {protected_branches: false, custom_branch_policies: true}
  }"
}

check_ruleset() {
  request_body "$1" "$2" '. == {
    name: "release tags", target: "tag", enforcement: "active",
    bypass_actors: [{actor_type: "RepositoryRole", actor_id: 5, bypass_mode: "always"}],
    conditions: {ref_name: {include: ["refs/tags/v*"], exclude: []}},
    rules: [{type: "creation"}, {type: "update", parameters: {update_allows_fetch_and_merge: false}}, {type: "deletion"}]
  }'
}

check_image() {
  request_body "$1" "$2" ". == {name: \"HALVO_IMAGE_REPOSITORY\", value: \"$image\"}"
}

# Task: TASK-0461 AC-01
# Task: TASK-0461 AC-07
run 0 unused "${args[@]}"
[[ ! -s "$log" ]] || fail 'dry run invoked gh'
contains "$out" "GET $base"
contains "$out" 'GET users/release-owner'
contains "$out" "GET $rulesets?includes_parents=false"
contains "$out" "GET $policies"
contains "$out" "DELETE $policies/{policy_id}"
contains "$out" "GET $variables"
check_environment "$out" 0
request_body "$out" "POST $policies" '. == {type: "tag", name: "v*"}'
check_ruleset "$out" "POST $rulesets"
check_ruleset "$out" "PUT $rulesets/{ruleset_id}"
request_body "$out" "PUT $permissions" '. == {default_workflow_permissions: "read", can_approve_pull_request_reviews: false}'
check_image "$out" "POST $variables"
check_image "$out" "PATCH $variables/HALVO_IMAGE_REPOSITORY"

run 1 private --apply "${args[@]}"
contains "$out" 'is private or unreadable'
[[ $(cat "$log") == "GET $base" ]] || fail 'private repo triggered an extra request'

run 1 unreadable --apply "${args[@]}"
contains "$out" 'example/halvo is private or unreadable. Use the public repository.'
[[ $(cat "$log") == "GET $base" ]] || fail 'unreadable repo triggered an extra request'

run 1 reviewer_error --apply "${args[@]}"
[[ $(cat "$log") == "GET $base"$'\nGET users/release-owner' ]] || fail 'reviewer lookup failure triggered an extra request'

run 2 unused --apply --reviewer release-owner --image-repository ghcr.io/Example/halvo
contains "$out" 'invalid --image-repository'
[[ ! -s "$log" ]] || fail 'invalid image name triggered an API call'
run 2 unused --reviewer release-owner --image-repository ''
contains "$out" 'invalid --image-repository'
run 2 unused --apply
contains "$out" '--reviewer is required'
[[ ! -s "$log" ]] || fail 'missing reviewer triggered an API call'
run 0 unused --help
contains "$out" 'Usage: release-settings.sh [--apply] [--repo OWNER/NAME] --reviewer LOGIN'
contains "$out" '[--image-repository ghcr.io/OWNER/NAME]'
[[ ! -s "$log" ]] || fail 'help invoked gh'

# Task: TASK-0461 AC-02
# Task: TASK-0461 AC-03
# Task: TASK-0461 AC-04
# Task: TASK-0461 AC-05
run 0 fresh --apply "${args[@]}"
check_environment "$log" 42
request_body "$log" "POST $policies" '. == {type: "tag", name: "v*"}'
check_ruleset "$log" "POST $rulesets"
request_body "$log" "PUT $permissions" '. == {default_workflow_permissions: "read", can_approve_pull_request_reviews: false}'
check_image "$log" "POST $variables"

run 0 existing --apply "${args[@]}"
check_environment "$log" 42
contains "$log" "DELETE $policies/6"
contains "$log" "DELETE $policies/7"
check_ruleset "$log" "PUT $rulesets/19"
check_image "$log" "PATCH $variables/HALVO_IMAGE_REPOSITORY"
if grep -q '^POST ' "$log"; then
  fail 'existing policy, ruleset or variable was recreated'
fi

lookups=$(printf '%s\n' "GET $base" 'GET users/release-owner' "GET $rulesets?includes_parents=false")
run 1 duplicate_ruleset --apply "${args[@]}"
contains "$out" 'Expected at most one release tags ruleset with a valid ID'
[[ $(cat "$log") == "$lookups" ]] || fail 'duplicate rulesets triggered an extra request'

run 1 invalid_policy_id --apply --repo example/halvo --reviewer release-owner
contains "$out" 'Invalid deployment policy ID'
expected_requests=$(printf '%s\n' "$lookups" "PUT $environment" "GET $policies")
[[ $(grep -E '^(GET|PUT|POST|PATCH|DELETE) ' "$log") == "$expected_requests" ]] || fail 'invalid policy ID triggered an extra request'

run 0 existing --apply --repo example/halvo --reviewer release-owner
contains "$out" 'HALVO_IMAGE_REPOSITORY is still open'
if grep -q '/actions/variables' "$log"; then
  fail 'omitting the image name triggered a variable request'
fi

# Task: TASK-0461 AC-06
run 0 unused --reviewer release-owner
contains "$out" 'GET repos/halvo-dev/halvo'
contains "$out" 'HALVO_IMAGE_REPOSITORY is still open'
contains "$out" 'Package settings > Manage Actions access'
contains "$out" 'limit Actions access to halvo-dev/halvo and give it write access for the release workflow'
[[ ! -s "$log" ]] || fail 'default dry run invoked gh'

# Task: TASK-0461 AC-08
guide="$here/../../docs/dev/public-repository.md"
contains "$guide" 'scripts/split/release-settings.sh --reviewer'
contains "$guide" 'scripts/split/release-settings.sh --apply --reviewer'
contains "$guide" 'Manage Actions access'

echo 'release-settings tests passed'
