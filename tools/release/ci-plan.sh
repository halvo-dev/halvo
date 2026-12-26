#!/usr/bin/env bash
# The matrices of ci.yml and e2e-eggs.yml: every leg, or one leg for a draft.
# Which jobs run at all is the plan of tools/ci/testselect
# (docs/dev/ci-selection.md).
set -euo pipefail

distro='["ubuntu:24.04","ubuntu:26.04","debian:12","debian:13"]'
root_matrix='[{"userns":"off","userland_proxy":"on"},{"userns":"on","userland_proxy":"off"}]'
tier_matrix='[{"data_fs":"xfs-prjquota","userns":"on"},{"data_fs":"ext4-noproject","userns":"off"}]'
egg_userns='["off","on"]'

if [[ "${GITHUB_EVENT_NAME:?}" == pull_request ]]; then
  draft=$(jq -er '.pull_request.draft | if type == "boolean" then tostring else error("missing PR draft flag") end' "${GITHUB_EVENT_PATH:?}")
  if [[ "$draft" == true ]]; then
    distro='["ubuntu:24.04"]'
    root_matrix='[{"userns":"off","userland_proxy":"on"}]'
    tier_matrix='[{"data_fs":"xfs-prjquota","userns":"on"}]'
    egg_userns='["off"]'
  fi
fi

printf '%s\n' \
  "distro=$distro" "root_matrix=$root_matrix" "tier_matrix=$tier_matrix" "egg_userns=$egg_userns"
