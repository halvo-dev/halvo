#!/usr/bin/env bash
# Prepare the CI machine, before any fixture containers or userns changes.
# The hosted image's Docker can lag halvod's security minimum (T-C02).
set -euo pipefail
cd "$(dirname "$0")/../.."

# Only disposable GitHub hosts contain these unused, preinstalled SDKs.
# Deleting them takes about 90 s, so it happens only when the suites would not
# fit (TASK-0626). Measured on 20 hosted jobs of 2026-12-25: 85 to 89 GiB free
# without the cleanup, 78 to 84 GiB after the suite. The limit is several
# times the 7 GiB a suite keeps, because it needs more while it runs.
# Never clean a developer machine or the persistent self-hosted runner.
min_free_gib=40
if [ "${GITHUB_ACTIONS:-}" = true ] && [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ]; then
  df -h /
  free_gib=$(($(df -Pk / | awk 'NR == 2 { print $4 }') / 1024 / 1024))
  if ((free_gib < min_free_gib)); then
    echo "$free_gib GiB free, less than $min_free_gib GiB: removing unused SDKs"
    sudo rm -rf -- /usr/share/dotnet /usr/local/lib/android /opt/ghc /opt/hostedtoolcache/CodeQL
  fi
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
# A file, not a pipe: when a transfer breaks, curl starts again and truncates
# the file, but a pipe would keep the first part.
key=$(mktemp)
curl --fail --silent --show-error --proto '=https' \
  --connect-timeout 10 --max-time 30 --retry 3 --retry-all-errors \
  -o "$key" https://download.docker.com/linux/ubuntu/gpg
sudo install -m 0644 "$key" /etc/apt/keyrings/docker.asc
rm -f -- "$key"
printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu %s stable\n' \
  "$(dpkg --print-architecture)" "$codename" | sudo tee /etc/apt/sources.list.d/docker.list > /dev/null
# Every download has a time limit and three attempts (TASK-0626); the
# installation below needs no network, so nothing interrupts dpkg. The limits
# let a slow mirror finish; apt-install.sh says what they are based on.
packages=(docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin)
apt=(apt-get -o Acquire::Retries=2 -o Acquire::http::Timeout=20 -o Acquire::https::Timeout=20)
for attempt in 1 2 3; do
  if sudo timeout -k 10 90 "${apt[@]}" update &&
    sudo timeout -k 10 240 "${apt[@]}" install --download-only -y --no-install-recommends "${packages[@]}"; then
    break
  fi
  if ((attempt == 3)); then
    echo "Docker package downloads failed three times" >&2
    exit 1
  fi
  echo "apt download attempt $attempt failed; retrying" >&2
  sleep $((5 * attempt))
done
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
sudo env DEBIAN_FRONTEND=noninteractive "${apt[@]}" install --no-download -y --no-install-recommends "${packages[@]}"
# prepare-host.sh, docker-userns.sh and docker-userland-proxy.sh restart
# dockerd within seconds of each other (and of the package installation);
# docker.service's start limit (3 starts per 60 s) would refuse the next.
sudo systemctl reset-failed docker.service
sudo systemctl restart docker
current=$(docker version --format '{{.Server.Version}}')
compatible "$current"
echo "Docker $current satisfies halvod's minimum $minimum"
df -h /
