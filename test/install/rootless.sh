#!/usr/bin/env bash
# A machine with systemd in a container, for a node with a rootless Docker
# (SPEC-0017 D15, TASK-0585). It needs Docker with privileged containers and
# nothing of the machine that runs it.
#
#   rootless.sh daemon [IMAGE]    node.sh sets up its rootless Docker in the
#                                 container, then the tests with the build tag
#                                 halvo_rootless run against it (Go)
#   rootless.sh install WORK      the whole path on a fresh Ubuntu 24.04: build
#                                 the packages, install panel and node, run
#                                 Paper, update and roll back (`fresh-vm.sh
#                                 build` and `remote`); WORK/artifacts keeps
#                                 the report and the logs (Go, pnpm, Node.js)
#   rootless.sh up NAME KEY.pub [IMAGE]
#                                 start the container as a fresh host for
#                                 `fresh-vm.sh remote`, with root's ssh key, and
#                                 print its address
#   rootless.sh down NAME         remove it
#
# IMAGE is ubuntu:24.04 (default), ubuntu:26.04, debian:12 or debian:13.
#
# A container is not a server: the kernel, its modules and AppArmor are the ones
# of the machine that runs it. On Linux node.sh loads the modules of that machine.
# The boot and Ubuntu's limit on user namespaces are only proven on a virtual
# machine.
set -euo pipefail

SRC=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
TAG=halvo-rootless-host
SUBNET=${HALVO_ROOTLESS_SUBNET:-10.85.2.0/24}

say() { printf '[rootless %s] %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
die() {
	printf '[rootless] error: %s\n' "$*" >&2
	exit 1
}

# host_image IMAGE builds the host: what a server image has, and what the
# scenario itself uses (ssh, python3, xfsprogs, iproute2).
host_image() {
	local ref
	ref="$TAG:$(tr -c 'a-z0-9\n' '-' <<<"$1")"
	docker build -q -t "$ref" --build-arg "BASE=$1" - >/dev/null <<'EOF2'
ARG BASE
FROM $BASE
RUN set -e; export DEBIAN_FRONTEND=noninteractive; \
	apt_get() { apt-get -qq -o Acquire::Retries=5 -o Acquire::http::Timeout=30 "$@"; }; \
	apt_get update --error-on=any; \
	apt_get install -y systemd systemd-sysv dbus libpam-systemd \
		ca-certificates curl openssl iproute2 iputils-ping kmod nftables openssh-server procps python3 sudo xfsprogs >/dev/null; \
	if systemctl cat ssh.socket >/dev/null 2>&1; then systemctl disable ssh.socket; fi; \
	systemctl enable ssh.service; rm -f /etc/ssh/ssh_host_*
# The mounts of a server are shared, and its first ports privileged; Docker
# starts a container with neither. Without the modules of the machine (see up)
# they are part of the kernel, which /lib/modules does not say. halvod refuses
# to run as the service of a host where Docker left its mark of a container.
CMD ["sh", "-c", "rm -f /.dockerenv && mount --make-rshared / && sysctl -qw net.ipv4.ip_unprivileged_port_start=1024 && if [ ! -e /lib/modules/$(uname -r) ]; then mkdir -p /lib/modules/$(uname -r) && printf 'kernel/net/%s.ko\\n' netfilter/nf_tables bridge/br_netfilter >/lib/modules/$(uname -r)/modules.builtin; fi && ssh-keygen -A >/dev/null && exec /sbin/init"]
EOF2
	printf '%s' "$ref"
}

up() { # NAME IMAGE
	local ref i modules=()
	ref=$(host_image "$2")
	if [[ -d "/lib/modules/$(uname -r)" ]]; then modules=(-v /lib/modules:/lib/modules:ro); fi
	# The default network of the machine's Docker is often the one that the
	# rootless Docker uses for itself, and would hide the address of the host.
	docker network create --subnet "$SUBNET" "$1" >/dev/null
	# Docker keeps its images below /var/lib, which must not be an overlay.
	docker run -d --name "$1" --network "$1" --hostname rootless-host --privileged --cgroupns=private \
		--tmpfs /run --tmpfs /run/lock --tmpfs /tmp:exec -v /var/lib ${modules[@]+"${modules[@]}"} "$ref" >/dev/null
	for ((i = 0; i < 60; i++)); do
		case $(docker exec "$1" systemctl is-system-running 2>/dev/null) in
		running | degraded) return 0 ;;
		esac
		sleep 1
	done
	die "$1 did not start"
}

remove_daemon() {
	docker rm -f -v "$name" >/dev/null 2>&1 || true
	docker network rm "$name" >/dev/null 2>&1 || true
	rm -rf -- "$work"
}

# failed MESSAGE ends the run with what Docker and the kernel said; the
# container is gone afterwards.
failed() {
	docker exec "$name" journalctl --no-pager -n 100 _SYSTEMD_USER_UNIT=docker.service >&2 || true
	docker exec "$name" dmesg 2>/dev/null | tail -n 40 >&2 || true
	die "$1"
}

daemon() {
	local arch
	name="$TAG-$$"
	command -v go >/dev/null || die "go is missing"
	work=$(mktemp -d)
	trap remove_daemon EXIT
	arch=$(docker version --format '{{.Server.Arch}}')
	say "tests for linux/$arch"
	(cd "$SRC" && env GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go test -c -tags halvo_rootless -o "$work/platform.test" ./internal/daemon/platform &&
		env GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -o "$work/leaveproject" ./internal/daemon/platform/testdata/leaveproject)
	say "host $1"
	up "$name" "$1"
	sed '$d' "$SRC/deploy/install/node.sh" >"$work/node-functions.sh"
	docker cp -q "$work/." "$name:/root/"
	say "node.sh: a rootless Docker"
	docker exec -i "$name" bash -s <<'EOF2' || failed "node.sh could not set up the rootless Docker"
source /root/node-functions.sh
OPT_DOCKER_MODE=rootless
init_log /root/node.log
trap '[[ $? == 0 ]] || tail -n 60 /root/node.log' EXIT
check_os
check_arch
make_work_dir
ensure_dir "$DAEMON_STATE_DIR" 0700
create_rootless_user
# Without halvod, which the tests replace.
package_current() { true; }
install_docker
setup_rootless_docker
runuser -u halvo-docker -- env XDG_RUNTIME_DIR="/run/user/$ROOTLESS_UID" docker --host "unix:///run/user/$ROOTLESS_UID/docker.sock" pull -q alpine:3
EOF2
	say "the tests of the daemon"
	docker exec "$name" sh -euc '
		mkdir -p /etc/halvo /var/lib/halvo-tests
		# The quota test mounts a disk image. A container has only the loop
		# devices that existed when it started, and the kernel may pick a new one.
		for i in $(seq 0 63); do [ -b "/dev/loop$i" ] || mknod "/dev/loop$i" b 7 "$i"; done
		cd /var/lib/halvo-tests
		HALVO_ROOTLESS_DOCKER="unix:///run/user/$(id -u halvo-docker)/docker.sock" HALVO_ROOTLESS_ATTACKER=/root/leaveproject /root/platform.test -test.v -test.timeout 10m -test.run "^Test(Attack)?RealRootless"' ||
		failed "the tests failed on $1"
	say "passed on $1"
}

authorize() { # NAME KEY.pub: root's ssh key; prints the address
	docker exec -i "$1" sh -euc 'umask 077; mkdir -p /root/.ssh; cat >/root/.ssh/authorized_keys' <"$2"
	docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$1"
}

whole_install() { # WORK
	local address
	name="$TAG-$$"
	# Only the login to the container, outside WORK/artifacts.
	work=$(mktemp -d)
	trap remove_daemon EXIT
	export HALVO_FRESH_VM_DOCKER_MODE=rootless HALVO_FRESH_VM_ORIGIN_IP=127.0.0.1 HALVO_FRESH_VM_DISTRO=noble
	HALVO_FRESH_VM_ARCH=$(docker version --format '{{.Server.Arch}}')
	export HALVO_FRESH_VM_ARCH
	"$SRC/test/install/fresh-vm.sh" build "$1"
	ssh-keygen -q -t ed25519 -N '' -f "$work/id"
	up "$name" ubuntu:24.04
	address=$(authorize "$name" "$work/id.pub")
	HALVO_FRESH_VM_TARGET="root@$address" HALVO_FRESH_VM_SSH_KEY="$work/id" "$SRC/test/install/fresh-vm.sh" remote "$1"
	say "passed"
}

case "${1:-}" in
daemon) daemon "${2:-ubuntu:24.04}" ;;
install)
	(($# == 2)) || die "usage: rootless.sh install WORK"
	whole_install "$2"
	;;
up)
	(($# >= 3)) || die "usage: rootless.sh up NAME KEY.pub [IMAGE]"
	up "$2" "${4:-ubuntu:24.04}"
	authorize "$2" "$3"
	;;
down)
	(($# == 2)) || die "usage: rootless.sh down NAME"
	docker rm -f -v "$2" >/dev/null
	docker network rm "$2" >/dev/null
	;;
*) die "usage: rootless.sh daemon [IMAGE] | install WORK | up NAME KEY.pub [IMAGE] | down NAME" ;;
esac
