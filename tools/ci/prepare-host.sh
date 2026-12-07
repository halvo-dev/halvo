#!/usr/bin/env bash
# Prepare the CI machine, before any fixture containers or userns changes.
# The hosted image's Docker can lag halvod's security minimum (T-C02).
set -euo pipefail
cd "$(dirname "$0")/../.."

# Only disposable GitHub hosts contain these unused, preinstalled SDKs.
# Restic suites otherwise exhaust their small root disk while linking tests.
# Never clean a developer machine or the persistent self-hosted runner.
if [ "${GITHUB_ACTIONS:-}" = true ] && [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ]; then
  sudo rm -rf -- /usr/share/dotnet /usr/local/lib/android /opt/ghc /opt/hostedtoolcache/CodeQL
fi

minimum=$(sed -n 's/^const MinDockerVersion = "\([0-9.]*\)"$/\1/p' internal/daemon/platform/host.go)
test -n "$minimum"
compatible() {
  # Debian's revision ordering would otherwise accept 29.4.3-rc.1.
  [[ "$1" =~ ^[0-9]+\.[0-9]+\.[0-9]+ ]] && [[ "$1" != "$minimum"-* ]] &&
    dpkg --compare-versions "$1" ge "$minimum"
}
current=$(docker version --format '{{.Server.Version}}' 2>/dev/null || true)
if compatible "$current"; then
  echo "Docker $current satisfies halvod's minimum $minimum"
  df -h /
  exit 0
fi

# Docker's signed Ubuntu repository, with the key scoped to this source only.
# Upgrading the engine preserves the normal seccomp/AppArmor defaults.
os_id=$(sed -n 's/^ID=//p' /etc/os-release | tr -d '"')
codename=$(sed -n 's/^VERSION_CODENAME=//p' /etc/os-release | tr -d '"')
test "$os_id" = ubuntu
test -n "$codename"
sudo install -d -m 0755 /etc/apt/keyrings
curl --fail --silent --show-error --proto '=https' \
  https://download.docker.com/linux/ubuntu/gpg | sudo tee /etc/apt/keyrings/docker.asc > /dev/null
sudo chmod 0644 /etc/apt/keyrings/docker.asc
printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu %s stable\n' \
  "$(dpkg --print-architecture)" "$codename" | sudo tee /etc/apt/sources.list.d/docker.list > /dev/null
sudo apt-get update
# Hosted images can ship Ubuntu's docker.io or Microsoft's moby packages.
# Remove only installed conflicting packages before installing upstream Docker.
conflicts=()
for package in docker.io docker-compose-v2 docker-compose docker-buildx containerd runc moby-engine moby-cli moby-containerd moby-runc moby-buildx moby-compose; do
  if grep -qx 'install ok installed' < <(dpkg-query -W -f='${Status}' "$package" 2>/dev/null); then
    conflicts+=("$package")
  fi
done
if ((${#conflicts[@]})); then
  sudo env DEBIAN_FRONTEND=noninteractive apt-get remove -y "${conflicts[@]}"
fi
sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
  docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
# prepare-host.sh, docker-userns.sh and docker-userland-proxy.sh restart
# dockerd within seconds of each other (and of the package installation);
# docker.service's start limit (3 starts per 60 s) would refuse the next.
sudo systemctl reset-failed docker.service
sudo systemctl restart docker
current=$(docker version --format '{{.Server.Version}}')
compatible "$current"
echo "Docker $current satisfies halvod's minimum $minimum"
df -h /
