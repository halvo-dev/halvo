#!/usr/bin/env bash
# Shared source of draft/full matrices and path decisions for both workflows.
set -euo pipefail

install_scripts=true
daemon_root=true
e2e=true
distro='["ubuntu:24.04","ubuntu:26.04","debian:12","debian:13"]'
root_matrix='[{"userns":"off","userland_proxy":"on"},{"userns":"on","userland_proxy":"off"}]'
tier_matrix='[{"data_fs":"xfs-prjquota","userns":"on"},{"data_fs":"ext4-noproject","userns":"off"}]'
egg_userns='["off","on"]'

if [[ "${GITHUB_EVENT_NAME:?}" == pull_request ]]; then
  draft=$(jq -er '.pull_request.draft | if type == "boolean" then tostring else error("missing PR draft flag") end' "${GITHUB_EVENT_PATH:?}")
  if [[ "$draft" == true ]]; then
    base=$(jq -er '.pull_request.base.sha' "$GITHUB_EVENT_PATH")
    if [[ ! "$base" =~ ^[0-9a-f]{40,64}$ ]]; then
      echo "Invalid PR base commit" >&2
      exit 1
    fi
    # Materialize before reading: a failed git diff must fail the plan instead
    # of silently skipping jobs. NUL records preserve arbitrary Git filenames.
    changes=$(mktemp)
    trap 'rm -f "$changes"' EXIT
    git diff --no-renames --name-only -z "$base...HEAD" -- > "$changes"
    install_scripts=false
    daemon_root=false
    e2e=false
    while IFS= read -r -d '' path; do
      case "$path" in
        deploy/install/*|packaging/*|test/install/*|deploy/compose/*.sh|.github/workflows/scripts/*.sh|Taskfile.yml|taskfiles/*|tools/release/ci-plan.sh) install_scripts=true ;;
      esac
      case "$path" in
        # The systemd suites also build halvo and halvod, so panel sources and
        # generated bindings are inputs even when the daemon itself is unchanged.
        internal/*|cmd/*|gen/*|contracts/*|deploy/*|go.mod|go.sum|Taskfile.yml|taskfiles/*|.github/*|tools/ci/*|tools/accheck/*|tools/binaries/*|tools/release/ci-plan.sh) daemon_root=true ;;
      esac
      case "$path" in
        internal/*|cmd/*|gen/*|contracts/*|web/*|test/e2e/*|test/images/*|test/eggs/*|go.mod|go.sum|Taskfile.yml|taskfiles/*|package.json|pnpm-lock.yaml|pnpm-workspace.yaml|.nvmrc|tools/ci/*|tools/accheck/*|tools/binaries/*|tools/release/ci-plan.sh|.github/*) e2e=true ;;
      esac
    done < "$changes"
    distro='["ubuntu:24.04"]'
    root_matrix='[{"userns":"off","userland_proxy":"on"}]'
    tier_matrix='[{"data_fs":"xfs-prjquota","userns":"on"}]'
    egg_userns='["off"]'
  fi
fi

printf '%s\n' \
  "install_scripts=$install_scripts" "daemon_root=$daemon_root" "e2e=$e2e" \
  "distro=$distro" "root_matrix=$root_matrix" "tier_matrix=$tier_matrix" "egg_userns=$egg_userns"
