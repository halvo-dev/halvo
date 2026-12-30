#!/usr/bin/env bash
# Nested-VM regression run of SPEC-0012 (D25, D38(13), D38(14), D43, D47(4), D60;
# AC-09; TASK-0119): an Ubuntu 24.04 cloud image boots under KVM, installs
# the panel with the one command from artifacts built and signed in the
# same run, completes the wizard through the API, enrolls itself as a node
# with node.sh --local, asserts the hard 120-second panel gate and 900-second
# Paper regression ceiling, reports the separate nonblocking 300-second
# Paper target, and then updates the panel and the daemon
# (with Paper running) and rolls a broken release back. A tampered package,
# an expired index and downgrades are refused end to end.
#
#   fresh-vm.sh build WORK   build and sign the run's artifacts (Go, pnpm,
#                            and dpkg-deb or Docker)
#   fresh-vm.sh run WORK     boot the VM and run the scenario (KVM, qemu,
#                            cloud-image-utils, ssh, curl)
#   fresh-vm.sh all WORK     both (the CI job)
#   fresh-vm.sh remote WORK  run the scenario against an existing host
#                            (TASK-0250; see "Remote mode" below)
#   fresh-vm.sh trust WORK   trust the persistent test CA on an existing
#                            remote install (once; TASK-0276)
#   fresh-vm.sh update WORK  update an existing remote install in place
#                            (TASK-0276; see "Update mode" below)
#   fresh-vm.sh prune WORK   remove the run's large outputs and keep its
#                            logs and report (TASK-0316; `all` does it)
#
# The run's minisign key is generated in WORK/key by `build`, compiled into
# the test binaries only through the git-ignored
# internal/shared/release/zz_testkeys.go (-tags halvo_testkeys, D32; the
# file is removed again) and never leaves WORK; `run` needs no private key.
# The binaries are also built with halvo_e2e, whose only effect here is
# HALVO_UPDATE_TEST_ORIGINS: the guest reaches the run's release host at
# the slirp host address 10.0.2.2, which the release builds' safehttp
# clients refuse (D38(13)). Production keys are never touched (S-16,
# ADR-0024).
#
# Settings (environment): HALVO_FRESH_VM_CACHE (cloud image cache, default
# ~/.cache/halvo-fresh-vm), HALVO_FRESH_VM_CPUS (4), HALVO_FRESH_VM_MEM_MIB
# (5120), HALVO_FRESH_VM_SSH_PORT (10022), HALVO_FRESH_VM_PANEL_PORT
# (10443), HALVO_FRESH_VM_RELEASE_PORT (10444).
#
# Disk space (TASK-0316): `build` refuses to start with less than
# HALVO_FRESH_VM_MIN_FREE_MIB (6144) free under WORK, `run` with less than
# that minus the build's 1024 MiB: a full disk otherwise stalls the guest
# mid-run. `all` prunes WORK after the run (HALVO_FRESH_VM_KEEP_BUILD=1
# keeps it): the binaries, packages, release site, VM files and keys go,
# artifacts/ (logs, report) and build.env stay. `run` alone keeps the
# build, which `run` may reuse; evidence.py prunes after its record.
#
# Ubuntu mirror (TASK-0316): HALVO_FRESH_VM_APT_MIRROR (an http(s) URL of
# an Ubuntu archive mirror, default empty: the image's archive.ubuntu.com
# and security.ubuntu.com) is written into the guest's apt sources through
# cloud-init for the main and the security pockets. Before the scenario,
# the host downloads one index from the mirror the guest will use and the
# report's measurement conditions name the mirror and that throughput, so
# a slow mirror is told apart from a slow install.
#
# Remote mode (TASK-0250): `remote` runs the same scenario against an
# existing, freshly installed amd64 host instead of the nested VM. Build for
# it with HALVO_FRESH_VM_ORIGIN_IP=127.0.0.1 and the host's codename in
# HALVO_FRESH_VM_DISTRO (noble, resolute, ...): the release host keeps
# running on this machine and reaches the host through an ssh reverse
# tunnel, so the host sees the origin on its own loopback. Settings:
# HALVO_FRESH_VM_TARGET (user@host, root or passwordless sudo),
# HALVO_FRESH_VM_SSH_KEY (its private key), HALVO_FRESH_VM_PANEL_URL (the
# panel as this machine reaches it, default https://<host>),
# HALVO_FRESH_VM_HANDOVER (the host file for the root admin's login, default
# /root/halvo-handover.txt, 0600), HALVO_FRESH_VM_SKIP_UPDATES=1 (leave out
# the update/rollback steps), HALVO_FRESH_VM_SERVER_CPU (Paper's CPU limit in
# percent, default 100 per vCPU of the host). The host keeps no ingress
# shaping and nothing but what the installers install, the test CA's trust
# while the scenario runs, and the test-origin drop-ins (inert once the
# tunnel is gone).
#
# Rootless Docker (TASK-0585): HALVO_FRESH_VM_DOCKER_MODE=rootless installs
# the node with --docker-mode rootless, in `run` and in `remote`. Without a KVM
# host, test/install/rootless.sh starts a container that `remote` takes as its
# host; HALVO_FRESH_VM_ARCH=arm64 builds for one on an arm64 machine (default
# amd64; `run` boots amd64 only).
#
# Persistent test key (TASK-0276): HALVO_FRESH_VM_KEY_DIR names a directory
# outside the repository (0700) that keeps the minisign test key across
# builds. `build` reuses the key in it, or creates it there on first use,
# so a later build can update what an earlier one installed. Such builds
# number their releases 0.91.N, 0.91.N+1, 0.91.N+2 from the counter file
# last-patch in that directory: every build is newer than the last one and
# than the 0.90.x scenario. Their packages accept updates from 0.90.0 on.
# The key stays a test key (halvo_testkeys builds only); production keys
# are never touched.
#
# The release host's TLS CA persists in the same directory (ca/, two
# years); each build gets a new server certificate from it. A host trusts
# it through $PERSISTENT_CA: `remote` with a key directory writes it and
# keeps it, and `trust WORK` installs it on an existing install and
# restarts halvo and halvod once (Go reads the system roots once per
# process). The file is test only; removing it undoes the trust.
#
# Update mode (TASK-0276): `update` takes a build made with the same
# HALVO_FRESH_VM_KEY_DIR and updates the host's panel and daemon to the
# build's second release through the panel API, as an operator updates in
# place: users, data, the node certificate and the running Paper server
# stay, and nothing restarts outside the update itself. It requires the
# persistent CA's trust on the host, signs in with the handover file of
# the remote run (read into memory over ssh, never printed), and checks
# that the handover login still signs in afterwards. Settings as in remote
# mode (TARGET, SSH_KEY, PANEL_URL, HANDOVER).
set -euo pipefail

# The guest image (docs/licenses.md, recorded by TASK-0117 for this run).
IMAGE_URL="https://cloud-images.ubuntu.com/releases/noble/release-20261017/ubuntu-24.04-server-cloudimg-amd64.img"
IMAGE_SHA256="04e8f2461a16a44e78a370284471f29616cdd9baf1893df25807b71f985b6c94"
# dpkg-deb where the build host has none (the halvo_systemd fixture's image).
REPACK_IMAGE="ubuntu:24.04@sha256:562111b88caa79c71391c0c4d3c2114a7d5c35915c20561fd893cb1e07929e6b"
# The run's three releases: installed, update target, broken (rollback).
VERSIONS=(0.90.0 0.90.1 0.90.2)
# The oldest release the packages update from (VERSIONS[0] unless a
# persistent key numbers the releases, see above).
MIN_UPGRADE_FROM=""
KEY_DIR=${HALVO_FRESH_VM_KEY_DIR:-}
# Where a host keeps the persistent test CA's trust (TASK-0276, test only;
# remove the file and run update-ca-certificates --fresh to undo it).
PERSISTENT_CA=/usr/local/share/ca-certificates/halvo-test-release-ca.crt
# The Paper egg of the importer corpus (TASK-0017), served by the local index.
PAPER_EGG="internal/panel/eggs/importer/testdata/corpus/pelican-eggs-minecraft--java--paper--pterodactyl-egg-paper.json"

SRC=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
CPUS=${HALVO_FRESH_VM_CPUS:-4}
MEM_MIB=${HALVO_FRESH_VM_MEM_MIB:-5120}
SSH_PORT=${HALVO_FRESH_VM_SSH_PORT:-10022}
PANEL_PORT=${HALVO_FRESH_VM_PANEL_PORT:-10443}
RELEASE_PORT=${HALVO_FRESH_VM_RELEASE_PORT:-10444}
CACHE=${HALVO_FRESH_VM_CACHE:-$HOME/.cache/halvo-fresh-vm}
# The throwaway guest disk's cache mode (TASK-0261). On halvo-test the guest
# runs three virtualization levels deep, and every guest flush (dpkg's
# unpack, PostgreSQL commits) reached the outermost storage: virtio-blk
# saturated and the node's apt-install took ~150 s instead of ~40 s.
# "unsafe" keeps guest writes in this host's page cache; the overlay is
# deleted after the run, so nothing relies on its durability. The report's
# measurement conditions name the mode; "writeback" restores qemu's default.
DISK_CACHE=${HALVO_FRESH_VM_DISK_CACHE:-unsafe}
# The free space a whole build and run needs under WORK (TASK-0316): the
# build's binaries, packages and release site take ~0.8 GiB, the guest's
# copy-on-write overlay grows to several GiB (PostgreSQL, Docker, Java and
# Paper); the run alone needs this minus BUILD_MIB.
MIN_FREE_MIB=${HALVO_FRESH_VM_MIN_FREE_MIB:-6144}
BUILD_MIB=1024
# The guest's Ubuntu mirror (empty: the image's default); see above.
APT_MIRROR=${HALVO_FRESH_VM_APT_MIRROR:-}
# The package distribution the build targets (the nested image is noble).
DISTRO=${HALVO_FRESH_VM_DISTRO:-noble}
# The packages' architecture and the node's Docker (TASK-0585), see above.
ARCH=${HALVO_FRESH_VM_ARCH:-amd64}
DOCKER_MODE=${HALVO_FRESH_VM_DOCKER_MODE:-root}
# The release host as the guest sees it: the slirp host address (the
# nested VM's view of this host's loopback) or 127.0.0.1 (a remote host
# through the ssh reverse tunnel).
ORIGIN_IP=${HALVO_FRESH_VM_ORIGIN_IP:-10.0.2.2}
ORIGIN="https://$ORIGIN_IP:$RELEASE_PORT"

# Progress goes to stderr: helpers such as cloud_image return values on stdout.
say() { printf '[fresh-vm %s] %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
die() {
	printf '[fresh-vm] error: %s\n' "$*" >&2
	exit 1
}
need() {
	local c
	for c in "$@"; do
		command -v "$c" >/dev/null || die "$c is missing"
	done
}

# need_space MIB fails early when WORK's file system has less than MIB
# MiB free (TASK-0316: a full disk stalls the guest mid-run instead).
need_space() {
	local free
	[[ "$MIN_FREE_MIB" =~ ^[0-9]+$ ]] || die "HALVO_FRESH_VM_MIN_FREE_MIB must be a number of MiB"
	free=$(df -Pk -- "$WORK" | awk 'NR == 2 {print int($4 / 1024)}')
	((free >= $1)) || die "only $free MiB free on the file system of $WORK, the run needs at least $1 MiB (HALVO_FRESH_VM_MIN_FREE_MIB=$MIN_FREE_MIB); remove old run outputs (fresh-vm.sh prune OLD_WORK) or choose another WORK"
	say "disk: $free MiB free under $WORK (needs $1 MiB)"
}

# prune removes WORK's large outputs and keeps artifacts/ (logs, report,
# console and guest diagnostics) and build.env (TASK-0316).
prune() {
	[[ -d "$WORK/artifacts" || -f "$WORK/build.env" ]] || die "$WORK does not look like a fresh-vm work directory"
	local before e
	before=$(du -sm -- "$WORK" | cut -f1)
	for e in "$WORK"/* "$WORK"/.[!.]*; do
		[[ -e "$e" || -L "$e" ]] || continue
		case ${e##*/} in artifacts | build.env) continue ;; esac
		rm -rf -- "$e"
	done
	say "pruned $WORK: $before MiB → $(du -sm -- "$WORK" | cut -f1) MiB (kept artifacts/ and build.env)"
}

# --- build ---------------------------------------------------------------

TESTKEYS="$SRC/internal/shared/release/zz_testkeys.go"

remove_testkeys() {
	rm -f -- "$TESTKEYS"
}

# repack SKELETON BINARY VERSION OUT [broken] runs repack-deb.sh natively
# or in the pinned Ubuntu container.
repack() {
	if command -v dpkg-deb >/dev/null; then
		"$SRC/test/install/repack-deb.sh" "$@"
		return
	fi
	need docker
	local args=() a
	for a in "$@"; do
		args+=("${a/#$WORK//work}")
	done
	docker run --rm --network none -v "$WORK":/work -v "$SRC/test/install":/tools:ro \
		"$REPACK_IMAGE" bash /tools/repack-deb.sh "${args[@]}"
}

go_build() { # VERSION OUTDIR
	local commit date
	commit=$(git -C "$SRC" rev-parse HEAD)
	date=$(git -C "$SRC" show -s --format=%cI HEAD)
	(cd "$SRC" && env GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" \
		go build -trimpath -buildvcs=false -tags halvo_testkeys,halvo_e2e \
		-ldflags "-s -w -X github.com/halvo/halvo/internal/shared/version.Version=v$1 -X github.com/halvo/halvo/internal/shared/version.Commit=$commit -X github.com/halvo/halvo/internal/shared/version.Date=$date" \
		-o "$2/" ./cmd/halvo ./cmd/halvod)
}

# script_copy SCRIPT OUT writes a copy of an install script whose key slots
# hold only the run's public key: the production list is replaced, never
# appended to (TASK-0117: tests set the keys, there is no injection path in
# the released script; TASK-0334: the shipped list holds the production key).
script_copy() {
	local pub
	pub=$(tail -n 1 "$WORK/key/key.pub")
	[[ "$pub" =~ ^[A-Za-z0-9+/=]+$ ]] || die "$WORK/key/key.pub: no public key line"
	[[ "$(grep -c '^HALVO_RELEASE_KEYS=(.*)$' "$1")" == 1 ]] || die "$1: no single HALVO_RELEASE_KEYS line"
	sed "s|^HALVO_RELEASE_KEYS=(.*)\$|HALVO_RELEASE_KEYS=(\"$pub\")|" "$1" >"$2"
	[[ "$(grep '^HALVO_RELEASE_KEYS=' "$2")" == "HALVO_RELEASE_KEYS=(\"$pub\")" ]] || die "$2: the key list is not exactly the run's test key"
}

# persistent_key copies the key of $KEY_DIR into the build (creating it
# there on first use) and numbers the build's releases from its counter.
persistent_key() {
	[[ "$KEY_DIR" == /* ]] || die "HALVO_FRESH_VM_KEY_DIR must be an absolute path"
	case "$KEY_DIR/" in "$SRC"/*) die "HALVO_FRESH_VM_KEY_DIR must be outside the repository" ;; esac
	(
		umask 077
		mkdir -p "$KEY_DIR"
		chmod 0700 "$KEY_DIR"
		if [[ ! -f "$KEY_DIR/key/key.pub" ]]; then
			say "creating the persistent test key in $KEY_DIR/key"
			"$fv" keygen -dir "$KEY_DIR/key"
		fi
		chmod 0700 "$KEY_DIR/key"
		chmod 0600 "$KEY_DIR"/key/*
		cp -Rp "$KEY_DIR/key" "$WORK/key"
	)
	local n=0
	[[ ! -f "$KEY_DIR/last-patch" ]] || n=$(<"$KEY_DIR/last-patch")
	[[ "$n" =~ ^[0-9]+$ ]] || die "$KEY_DIR/last-patch is not a number"
	VERSIONS=("0.91.$((n + 1))" "0.91.$((n + 2))" "0.91.$((n + 3))")
	printf '%s\n' "$((n + 3))" >"$KEY_DIR/last-patch"
	MIN_UPGRADE_FROM=0.90.0
	say "persistent test key $(tail -n 1 "$WORK/key/key.pub" | cut -c1-12)…, releases ${VERSIONS[*]}"
}

build() {
	need go pnpm git
	local v rel fv
	[[ ! -e "$TESTKEYS" ]] || die "$TESTKEYS exists; remove it first (it must never be committed)"
	rm -rf -- "$WORK"
	mkdir -p "$WORK"/{bin,skel,site/scripts,site/eggs,phases,artifacts}
	need_space "$MIN_FREE_MIB"
	fv="$WORK/bin/freshvm-build"
	say "driver"
	(cd "$SRC" && go build -o "$fv" ./test/install/freshvm &&
		env CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$WORK/bin/freshvm" ./test/install/freshvm)
	cp "$SRC/web/app/src/features/nodes/install-command.ts" "$WORK/bin/install-command.ts"
	if [[ -n "$KEY_DIR" ]]; then
		persistent_key
	else
		"$fv" keygen -dir "$WORK/key"
	fi
	[[ -n "$MIN_UPGRADE_FROM" ]] || MIN_UPGRADE_FROM=${VERSIONS[0]}
	if [[ -n "$KEY_DIR" ]]; then
		"$fv" tlscert -dir "$WORK/tls" -ip "$ORIGIN_IP" -ca-dir "$KEY_DIR/ca"
	else
		"$fv" tlscert -dir "$WORK/tls" -ip "$ORIGIN_IP"
	fi

	say "test keys and the SPA"
	trap remove_testkeys EXIT
	(cd "$SRC/tools/release" && go run . testkeys -out "$TESTKEYS" "$WORK/key/key.pub")
	pnpm --dir "$SRC/web/app" run build >"$WORK/artifacts/spa-build.log" 2>&1 || die "the SPA build failed ($WORK/artifacts/spa-build.log)"
	mkdir -p "$SRC/internal/panel/webui/dist"
	git -C "$SRC" clean -fdXq -- internal/panel/webui/dist
	cp -R "$SRC/web/app/dist/." "$SRC/internal/panel/webui/dist/"

	say "package skeletons (tools/release build, $ARCH, $DISTRO)"
	# GitHub release downloads fail now and then (seen twice on 2026-12-01);
	# retry the verified fetch instead of failing the whole build.
	local try
	for try in 1 2 3; do
		(cd "$SRC" && go run ./tools/binaries fetch -platform "linux/$ARCH" -dir "$WORK/backup-bin/linux_$ARCH") && break
		[[ $try == 3 ]] && die "fetching the backup binaries failed three times"
		say "backup binary fetch failed (attempt $try), retrying"
		sleep $((try * 10))
	done
	(cd "$SRC/tools/release" && go run . build -src ../.. -out "$WORK/skel" -version "${VERSIONS[0]}" -arches "$ARCH" \
		-distros "$DISTRO" -images=false -webui=false -backup-binaries "$WORK/backup-bin" -min-upgrade-from "$MIN_UPGRADE_FROM" >/dev/null)

	for v in "${VERSIONS[@]}"; do
		say "release $v"
		go_build "$v" "$WORK/bin/$v"
		rel="$WORK/site/rel/releases/$v"
		mkdir -p "$rel"
		local broken=""
		[[ "$v" != "${VERSIONS[2]}" ]] || broken=broken
		repack "$WORK/skel/releases/${VERSIONS[0]}/halvo_${VERSIONS[0]}_${DISTRO}_${ARCH}.deb" "$WORK/bin/$v/halvo" "$v" "$rel/halvo_${v}_${DISTRO}_${ARCH}.deb" $broken
		repack "$WORK/skel/releases/${VERSIONS[0]}/halvod_${VERSIONS[0]}_${DISTRO}_${ARCH}.deb" "$WORK/bin/$v/halvod" "$v" "$rel/halvod_${v}_${DISTRO}_${ARCH}.deb" $broken
		cp "$SRC/deploy/install/install.sh" "$SRC/deploy/install/node.sh" "$rel/"
		(cd "$SRC/tools/release" && go run . assemble -src ../.. -dir "$WORK/site/rel" -version "$v" -min-upgrade-from "$MIN_UPGRADE_FROM" >/dev/null)
		"$fv" sign -key "$WORK/key" "$rel/manifest.json"
	done
	rm -f "$WORK"/site/rel/channels/*
	remove_testkeys
	trap - EXIT

	say "channel indexes"
	local m0="$WORK/site/rel/releases/${VERSIONS[0]}/manifest.json"
	local m1="$WORK/site/rel/releases/${VERSIONS[1]}/manifest.json"
	local m2="$WORK/site/rel/releases/${VERSIONS[2]}/manifest.json"
	# issued_at grows from phase to phase (D2: monotonic); 29 days of validity.
	"$fv" channel -key "$WORK/key" -out "$WORK/phases/install/stable.json" -latest "${VERSIONS[0]}" \
		-release "${VERSIONS[0]}=$m0" -issued -3m -expires 696h
	"$fv" channel -key "$WORK/key" -out "$WORK/phases/update/stable.json" -latest "${VERSIONS[1]}" \
		-release "${VERSIONS[0]}=$m0" -release "${VERSIONS[1]}=$m1" -issued -2m -expires 696h
	"$fv" channel -key "$WORK/key" -out "$WORK/phases/broken/stable.json" -latest "${VERSIONS[2]}" \
		-release "${VERSIONS[0]}=$m0" -release "${VERSIONS[1]}=$m1" -release "${VERSIONS[2]}=$m2" -issued -1m -expires 696h
	mkdir -p "$WORK/site/rel/channels"

	say "negative layouts: a tampered package, an expired index"
	local t="$WORK/site/tampered/releases/${VERSIONS[0]}"
	mkdir -p "$t" "$WORK/site/expired/releases"
	cp "$m0" "$m0.sigs" "$t/"
	local deb="$t/halvo_${VERSIONS[0]}_${DISTRO}_${ARCH}.deb"
	cp "$WORK/site/rel/releases/${VERSIONS[0]}/halvo_${VERSIONS[0]}_${DISTRO}_${ARCH}.deb" "$t/"
	# Same size, one byte changed in the middle: only the SHA-256 differs.
	local size off
	size=$(wc -c <"$deb")
	off=$((size / 2))
	printf '\x00' | dd of="$deb" bs=1 seek="$off" conv=notrunc status=none
	printf '\x01' | dd of="$deb" bs=1 seek="$((off + 1))" conv=notrunc status=none
	"$fv" channel -key "$WORK/key" -out "$WORK/site/tampered/channels/stable.json" -latest "${VERSIONS[0]}" \
		-release "${VERSIONS[0]}=$m0" -issued -4m -expires 696h
	ln -s "../../rel/releases/${VERSIONS[0]}" "$WORK/site/expired/releases/${VERSIONS[0]}"
	"$fv" channel -key "$WORK/key" -out "$WORK/site/expired/channels/stable.json" -latest "${VERSIONS[0]}" \
		-release "${VERSIONS[0]}=$m0" -issued -960h -expires -264h

	say "install scripts with the run's key, egg index"
	script_copy "$SRC/deploy/install/install.sh" "$WORK/site/scripts/install.sh"
	script_copy "$SRC/deploy/install/node.sh" "$WORK/site/scripts/node.sh"
	cp "$SRC/$PAPER_EGG" "$WORK/site/eggs/paper.json"
	"$fv" eggindex -key "$WORK/key" -out "$WORK/site/eggs/index.json" -issued -1m -expires 696h \
		-egg "paper=$WORK/site/eggs/paper.json=$ORIGIN/eggs/paper.json=PTDL_v2=Paper"
	{
		printf 'VERSIONS=%s\n' "$(
			IFS=,
			echo "${VERSIONS[*]}"
		)"
		printf 'ARCH=%s\n' "$ARCH"
		printf 'DISTRO=%s\nORIGIN=%s\nKEY_DIR=%s\n' "$DISTRO" "$ORIGIN" "$KEY_DIR"
	} >"$WORK/build.env"
	say "built into $WORK"
}

# --- run -----------------------------------------------------------------

QEMU_PID=""
SERVE_PID=""

stop_all() {
	if [[ -n "$QEMU_PID" ]] && kill -0 "$QEMU_PID" 2>/dev/null; then
		kill "$QEMU_PID" 2>/dev/null || true
	fi
	if [[ -n "$SERVE_PID" ]] && kill -0 "$SERVE_PID" 2>/dev/null; then
		kill "$SERVE_PID" 2>/dev/null || true
	fi
	if [[ -f "$WORK/vm/disk.qcow2" ]]; then
		say "guest overlay at the end: $(du -m -- "$WORK/vm/disk.qcow2" | cut -f1) MiB on disk (deleted)"
	fi
	rm -f -- "$WORK/vm/disk.qcow2"
}

cloud_image() {
	local img
	img="$CACHE/$(basename "$IMAGE_URL")"
	mkdir -p "$CACHE"
	if [[ ! -f "$img" ]] || ! echo "$IMAGE_SHA256  $img" | sha256sum -c --status; then
		say "downloading the Ubuntu 24.04 cloud image"
		curl -fsSL --proto '=https' --retry 3 -o "$img.part" --url "$IMAGE_URL"
		echo "$IMAGE_SHA256  $img.part" | sha256sum -c --status || die "the cloud image does not match its pinned SHA-256"
		mv "$img.part" "$img"
	fi
	printf '%s' "$img"
}

write_seed() {
	local d="$WORK/vm" ca
	ca=$(sed 's/^/      /' "$WORK/tls/ca.pem")
	cat >"$d/user-data" <<EOF
#cloud-config
hostname: halvo-fresh-vm
ssh_pwauth: false
# The harness logs in over ssh ~80 times; pam_motd would run
# landscape-sysinfo (5-10 s of a vCPU each) beside the timed install and
# Paper's start (TASK-0261). Test guest only; the installers never see it.
bootcmd:
  - sed -i 's/^session[[:space:]]\+optional[[:space:]]\+pam_motd\.so/# &/' /etc/pam.d/sshd
users:
  - name: halvo-test
    shell: /bin/bash
    sudo: "ALL=(ALL) NOPASSWD:ALL"
    ssh_authorized_keys:
      - $(cat "$d/id.pub")
ca_certs:
  trusted:
    - |
$ca
EOF
	if [[ -n "$APT_MIRROR" ]]; then
		cat >>"$d/user-data" <<EOF
# HALVO_FRESH_VM_APT_MIRROR (TASK-0316): the image's archive.ubuntu.com and
# security.ubuntu.com replaced by this mirror; the installers are unchanged.
apt:
  primary:
    - arches: [default]
      uri: $APT_MIRROR
  security:
    - arches: [default]
      uri: $APT_MIRROR
EOF
	fi
	printf 'instance-id: halvo-fresh-vm-%s\nlocal-hostname: halvo-fresh-vm\n' "$(date +%s)" >"$d/meta-data"
	cloud-localds "$d/seed.img" "$d/user-data" "$d/meta-data"
}

write_ssh_wrapper() {
	cat >"$WORK/vm/vm-ssh" <<EOF
#!/usr/bin/env bash
# Runs the script on stdin as root in the guest (written by fresh-vm.sh).
exec ssh -q -i '$WORK/vm/id' -p $SSH_PORT -o BatchMode=yes -o StrictHostKeyChecking=no \\
	-o UserKnownHostsFile=/dev/null -o ServerAliveInterval=15 halvo-test@127.0.0.1 \\
	'f=\$(mktemp); cat > "\$f"; sudo bash "\$f" </dev/null; rc=\$?; rm -f "\$f"; exit \$rc'
EOF
	chmod 0700 "$WORK/vm/vm-ssh"
}

collect() {
	say "collecting guest diagnostics into $WORK/artifacts"
	"$WORK/vm/vm-ssh" >"$WORK/artifacts/guest-diagnostics.txt" 2>&1 <<'EOF' || true
set +e
for u in halvo halvod halvo-update halvo-update-recover docker; do
  # River's periodic producer lines would push everything else out.
  echo "===== journal $u"; journalctl -u "$u" --no-pager | grep -v 'Producer job counts' | tail -n 400
done
for f in /var/log/halvo-install.log /var/log/halvo-node-install.log /var/lib/halvo-update/public/state.json; do
  echo "===== $f"; tail -n 300 "$f"
done
echo "===== packages"; dpkg-query -W halvo halvod postgresql-18 docker-ce
# The dpkg/apt step timeline (TASK-0261): where package installs spend time.
echo "===== /var/log/dpkg.log (unpack, configure, triggers)"; grep -E ' (startup|unpack|configure|trigproc) ' /var/log/dpkg.log
echo "===== /var/log/apt/term.log (steps)"; grep -E '^(Log (started|ended)|Commandline|Unpacking|Setting up|Processing triggers)' /var/log/apt/term.log
echo "===== apt timers and unattended-upgrades"
journalctl --no-pager -o short-iso -u apt-daily.service -u apt-daily-upgrade.service -u unattended-upgrades.service | tail -n 40
tail -n 40 /var/log/unattended-upgrades/unattended-upgrades.log
echo "===== vmstat every 5 s"; journalctl --no-pager -o cat -u halvo-fresh-vm-vmstat.service
echo "===== update runs"
(cd / && runuser -u postgres -- psql -X -At -d halvo -c "SELECT id, target, state, step, failed_step, error_code, command_id, epoch, from_version, to_version, created_at, updated_at FROM updates.runs ORDER BY created_at")
echo "===== daemon update state"; ls -la /var/lib/halvod 2>&1 | head -40
for f in /var/lib/halvod/update-state.json /var/lib/halvod/update/update-state.json; do [ -f "$f" ] && { echo "--- $f"; cat "$f"; }; done
systemctl list-units --all --no-pager 'halvod-update*'
journalctl --no-pager -n 200 -u 'halvod-update*'
echo "===== halvod environment"; systemctl show halvod -p Environment -p EnvironmentFiles --no-pager
echo "===== state directories"; ls -la /var/lib/halvo /var/lib/halvod /var/lib/halvo-update /var/log/halvo
grep -n 'halvo_dir ' /var/lib/dpkg/info/halvo.postinst
pid=$(systemctl show -p MainPID --value halvo)
[ "${pid:-0}" != 0 ] && nsenter -t "$pid" -m -- ls -la /var/lib/halvo
# A node with a rootless Docker (TASK-0585) names its socket.
DOCKER_HOST=$(sed -n 's/^HALVOD_DOCKER_HOST=//p' /etc/halvo/halvod.env); export DOCKER_HOST
[ -z "$DOCKER_HOST" ] || { echo "===== rootless Docker"; journalctl --no-pager -n 300 _SYSTEMD_USER_UNIT=docker.service; }
echo "===== containers"; docker ps -a
echo "===== docker events"
docker events --since 0 --until "$(date +%s)" --format '{{.TimeNano}} {{.Type}} {{.Action}} {{json .Actor.Attributes}}'
tc -s qdisc show dev halvo-rate
for c in $(docker ps -aq); do
  echo "===== docker logs $c"; docker logs --tail 200 "$c" 2>&1
done
for d in /var/lib/halvod/servers/*/ /var/lib/halvo/servers/*/; do
  [ -d "$d" ] || continue
  echo "===== server dir $d"; ls -la "$d"
  for f in eula.txt logs/latest.log; do [ -f "$d$f" ] && { echo "--- $f"; tail -n 100 "$d$f"; }; done
done
EOF
}

run() {
	need_space $((MIN_FREE_MIB - BUILD_MIB))
	need qemu-system-x86_64 qemu-img cloud-localds ssh ssh-keygen curl sha256sum node
	[[ -r /dev/kvm && -w /dev/kvm ]] || die "/dev/kvm is not usable: the run needs KVM (D38(14)), never TCG"
	[[ -f "$WORK/build.env" ]] || die "$WORK has no build; run: fresh-vm.sh build $WORK"
	build_matches noble "https://10.0.2.2:$RELEASE_PORT"
	[[ "$(built_arch)" == amd64 ]] || die "$WORK was built for $(built_arch); the nested VM is amd64"
	[[ -z "$APT_MIRROR" || "$APT_MIRROR" =~ ^https?://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~/-]*)?$ ]] ||
		die "HALVO_FRESH_VM_APT_MIRROR must be a plain http(s) URL of an Ubuntu mirror"
	local img versions rc=0
	versions=$(sed -n 's/^VERSIONS=//p' "$WORK/build.env")
	img=$(cloud_image)
	rm -rf -- "$WORK/vm"
	mkdir -p "$WORK/vm" "$WORK/artifacts" "$WORK/site/rel/channels"
	trap stop_all EXIT
	ssh-keygen -q -t ed25519 -N '' -f "$WORK/vm/id"
	write_seed
	write_ssh_wrapper
	qemu-img create -q -f qcow2 -F qcow2 -b "$img" "$WORK/vm/disk.qcow2" 40G

	say "release host on 127.0.0.1:$RELEASE_PORT ($ORIGIN in the guest)"
	"$WORK/bin/freshvm" serve -root "$WORK/site" -addr "127.0.0.1:$RELEASE_PORT" \
		-cert "$WORK/tls/server.pem" -key "$WORK/tls/server.key" -log "$WORK/artifacts/release-host.log" &
	SERVE_PID=$!

	say "booting Ubuntu 24.04 under KVM ($CPUS vCPUs, $MEM_MIB MiB)"
	qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp "$CPUS" -m "$MEM_MIB" \
		-drive "file=$WORK/vm/disk.qcow2,if=virtio,format=qcow2,cache=$DISK_CACHE" \
		-drive "file=$WORK/vm/seed.img,if=virtio,format=raw" \
		-netdev "user,id=n0,hostfwd=tcp:127.0.0.1:$SSH_PORT-:22,hostfwd=tcp:127.0.0.1:$PANEL_PORT-:443" \
		-device virtio-net-pci,netdev=n0 -display none -serial "file:$WORK/artifacts/console.log" \
		-pidfile "$WORK/vm/qemu.pid" -daemonize
	QEMU_PID=$(cat "$WORK/vm/qemu.pid")
	local i
	for i in $(seq 1 120); do
		if "$WORK/vm/vm-ssh" <<<'cloud-init status --wait >/dev/null; true' 2>/dev/null; then
			break
		fi
		((i < 120)) || die "the guest did not come up (console: $WORK/artifacts/console.log)"
		sleep 5
	done
	"$WORK/vm/vm-ssh" <<'EOF'
. /etc/os-release
echo "guest: $PRETTY_NAME, $(nproc) vCPUs, $(free -m | awk '/Mem:/{print $2}') MiB"
dpkg-query -W docker-ce postgresql-18 halvo 2>&1 | sed 's/^/  /'
true
EOF

	local conditions
	conditions="host: $(nproc) CPUs, load $(cut -d' ' -f1-3 /proc/loadavg); guest: $CPUS vCPUs, $MEM_MIB MiB; ingress: 100 Mbit/s IFB/TBF, 1 MiB burst, 100 ms queue limit; guest disk cache=$DISK_CACHE (throwaway overlay); no dynamic motd on harness logins; cold guest caches; $(mirror_probe)"
	say "scenario ($conditions)"
	"$WORK/bin/freshvm" flow -ssh "$WORK/vm/vm-ssh" -panel "https://127.0.0.1:$PANEL_PORT" -origin "$ORIGIN" \
		-site "$WORK/site" -phases "$WORK/phases" -versions "$versions" \
		-log "$WORK/artifacts/guest-commands.log" -report "$WORK/artifacts/report.md" -conditions "$conditions" \
		-node-ui-module "$WORK/bin/install-command.ts" -docker-mode "$DOCKER_MODE" || rc=$?
	say "scenario done (exit $rc, host load $(cut -d' ' -f1-3 /proc/loadavg))"
	if ((rc != 0)); then
		collect
	fi
	cat "$WORK/artifacts/report.md"
	return "$rc"
}

# mirror_probe names the guest's Ubuntu mirror and how fast this host
# downloads one of its indexes (TASK-0316). The guest's apt-get update
# fetches ~40 MB from it inside the timed path: at 0.5 MB/s instead of
# 4 MB/s that alone adds over a minute.
mirror_probe() {
	local base=${APT_MIRROR:-http://archive.ubuntu.com/ubuntu} out
	out=$(curl -fsS -o /dev/null -m 30 -w '%{size_download} %{time_total}' \
		--url "${base%/}/dists/noble-updates/main/binary-amd64/Packages.xz" 2>/dev/null) || out=""
	if [[ -n "$out" ]]; then
		awk -v m="${APT_MIRROR:-image default archive.ubuntu.com}" '{printf "ubuntu mirror: %s (host probe: %.1f MB in %.1f s, %.2f MB/s)", m, $1 / 1e6, $2, ($2 > 0 ? $1 / $2 / 1e6 : 0)}' <<<"$out"
	else
		printf 'ubuntu mirror: %s (host probe failed or took over 30 s)' "${APT_MIRROR:-image default archive.ubuntu.com}"
	fi
}

# build_matches DISTRO ORIGIN refuses a build made for another target (a
# build.env without the keys predates them and is the nested default).
build_matches() {
	local d o
	d=$(sed -n 's/^DISTRO=//p' "$WORK/build.env")
	o=$(sed -n 's/^ORIGIN=//p' "$WORK/build.env")
	[[ "${d:-noble}" == "$1" ]] || die "$WORK was built for $d, this target needs $1 (HALVO_FRESH_VM_DISTRO=$1 fresh-vm.sh build)"
	[[ "${o:-https://10.0.2.2:$RELEASE_PORT}" == "$2" ]] || die "$WORK was built for the origin $o, this target needs $2"
}

built_arch() {
	local a
	a=$(sed -n 's/^ARCH=//p' "$WORK/build.env")
	printf '%s' "${a:-amd64}"
}

# --- remote --------------------------------------------------------------

TUNNEL_PID=""

stop_remote() {
	local p
	for p in "$TUNNEL_PID" "$SERVE_PID"; do
		if [[ -n "$p" ]] && kill -0 "$p" 2>/dev/null; then
			kill "$p" 2>/dev/null || true
		fi
	done
	rm -rf -- "$WORK/site/probe"
}

host_cpus() { getconf _NPROCESSORS_ONLN 2>/dev/null || sysctl -n hw.ncpu; }
host_load() {
	if [[ -r /proc/loadavg ]]; then
		cut -d' ' -f1-3 /proc/loadavg
	else
		sysctl -n vm.loadavg | tr -d '{}' | awk '{print $1, $2, $3}'
	fi
}

write_remote_wrapper() {
	local target=$1 key=$2
	mkdir -p "$WORK/vm"
	cat >"$WORK/vm/vm-ssh" <<EOF
#!/usr/bin/env bash
# Runs the script on stdin as root on $target (written by fresh-vm.sh remote).
exec ssh -q -i '$key' -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new \\
	-o ServerAliveInterval=15 '$target' \\
	'f=\$(mktemp); cat > "\$f"; if [ "\$(id -u)" = 0 ]; then bash "\$f" </dev/null; else sudo -n bash "\$f" </dev/null; fi; rc=\$?; rm -f "\$f"; exit \$rc'
EOF
	chmod 0700 "$WORK/vm/vm-ssh"
}

# remote_conditions measures the host and its link before the scenario: the
# hardware, the load, the download speed from the distribution mirror and
# deb.debian.org, and the tunnel's throughput (a 64 MiB probe from this
# machine). It prints one line for the report and keeps the details.
remote_conditions() {
	local probe="$WORK/site/probe" out
	mkdir -p "$probe"
	head -c 67108864 /dev/urandom >"$probe/64MiB.bin"
	out=$("$WORK/vm/vm-ssh" <<EOF
set -u
. /etc/os-release
cpu=\$(lscpu | sed -n 's/^Model name: *//p' | head -n 1)
mem=\$(free -m | awk '/Mem:/{print \$2}')
disk=\$(df -h --output=size,fstype / | awk 'NR == 2 {print \$1, \$2}')
echo "host=\$PRETTY_NAME, kernel \$(uname -r), \$(uname -m), \$(nproc) vCPU (\$cpu), \$mem MiB RAM, / \$disk, KVM \$(test -e /dev/kvm && echo yes || echo no), load \$(cut -d' ' -f1-3 /proc/loadavg)"
speed() { # URL: MB/s over at most 20 s (a timeout still reports the rate so far)
  curl -s -o /dev/null --max-time 20 -w '%{speed_download} %{size_download}' --url "\$1" | awk '{printf "%.1f MB/s (%.0f MB)", \$1 / 1e6, \$2 / 1e6}'
}
mirror=\$(awk '/^URIs:/ {print \$2; exit}' /etc/apt/sources.list.d/ubuntu.sources 2>/dev/null)
mirror=\${mirror:-http://archive.ubuntu.com/ubuntu}
mirror=\${mirror%/}
echo "mirror=\$mirror \$(speed "\$mirror/dists/\$VERSION_CODENAME/Contents-amd64.gz")"
echo "debian=https://deb.debian.org \$(speed https://deb.debian.org/debian/dists/trixie/main/Contents-amd64.gz)"
echo "tunnel=$ORIGIN \$(curl -s -o /dev/null --max-time 120 -w '%{speed_download} %{size_download}' --url '$ORIGIN/probe/64MiB.bin' | awk '{printf "%.1f MB/s (%.0f MB)", \$1 / 1e6, \$2 / 1e6}')"
EOF
	)
	rm -rf -- "$probe"
	printf '%s\n' "$out" >"$WORK/artifacts/remote-conditions.txt"
	printf '%s' "$out" | tr '\n' ';' | sed 's/;/; /g; s/; $//'
}

remote() {
	need ssh curl node
	local target=${HALVO_FRESH_VM_TARGET:-} key=${HALVO_FRESH_VM_SSH_KEY:-}
	[[ -n "$target" && -n "$key" ]] || die "remote needs HALVO_FRESH_VM_TARGET (user@host) and HALVO_FRESH_VM_SSH_KEY"
	[[ -r "$key" ]] || die "$key is not readable"
	[[ -f "$WORK/build.env" ]] || die "$WORK has no build; run: HALVO_FRESH_VM_ORIGIN_IP=127.0.0.1 HALVO_FRESH_VM_DISTRO=<codename> fresh-vm.sh build $WORK"
	local host=${target#*@} versions distro rc=0
	local panel=${HALVO_FRESH_VM_PANEL_URL:-https://$host}
	local handover=${HALVO_FRESH_VM_HANDOVER:-/root/halvo-handover.txt}
	versions=$(sed -n 's/^VERSIONS=//p' "$WORK/build.env")
	distro=$(sed -n 's/^DISTRO=//p' "$WORK/build.env")
	# The host reaches the release host on its own loopback (the tunnel).
	ORIGIN="https://127.0.0.1:$RELEASE_PORT"
	build_matches "$distro" "$ORIGIN"
	mkdir -p "$WORK/artifacts" "$WORK/site/rel/channels"
	write_remote_wrapper "$target" "$key"

	say "preflight on $target"
	local pre
	pre=$("$WORK/vm/vm-ssh" <<'EOF'
set -u
. /etc/os-release
echo "codename=$VERSION_CODENAME arch=$(dpkg --print-architecture)"
for p in halvo halvod postgresql-18 docker-ce; do
  if dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q 'install ok installed'; then echo "installed=$p"; fi
done
apt-get check >/dev/null 2>&1 || echo "apt=broken"
# A fresh host often runs its first apt-daily/unattended-upgrades now; the
# installers do not wait for the dpkg lock, so the scenario does.
for i in $(seq 1 120); do
  systemctl is-active --quiet apt-daily.service apt-daily-upgrade.service unattended-upgrades-oneshot.service 2>/dev/null || break
  sleep 5
done
EOF
	) || die "preflight on $target failed: $pre"
	grep -q "^codename=$distro arch=$(built_arch)\$" <<<"$pre" || die "$target is not $distro/$(built_arch) (the build's target): $pre"
	! grep -q '^installed=' <<<"$pre" || die "$target is not fresh: $(grep '^installed=' <<<"$pre" | tr '\n' ' ')"
	! grep -q '^apt=broken' <<<"$pre" || die "apt-get check fails on $target (an interrupted dpkg?); repair the host first"

	trap stop_remote EXIT
	say "release host on 127.0.0.1:$RELEASE_PORT, reverse tunnel to $ORIGIN on $host"
	"$WORK/bin/freshvm-build" serve -root "$WORK/site" -addr "127.0.0.1:$RELEASE_PORT" \
		-cert "$WORK/tls/server.pem" -key "$WORK/tls/server.key" -log "$WORK/artifacts/release-host.log" &
	SERVE_PID=$!
	ssh -N -q -i "$key" -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new \
		-o ExitOnForwardFailure=yes -o ServerAliveInterval=15 -o ServerAliveCountMax=4 \
		-R "127.0.0.1:$RELEASE_PORT:127.0.0.1:$RELEASE_PORT" "$target" &
	TUNNEL_PID=$!
	local ca_file=/usr/local/share/ca-certificates/halvo-fresh-vm-test-ca.crt
	if [[ -n "$(sed -n 's/^KEY_DIR=//p' "$WORK/build.env")" ]]; then
		ca_file=$PERSISTENT_CA
		say "trusting the persistent test CA on $host (stays: later builds update in place)"
	else
		say "trusting the run's throwaway CA on $host while the scenario runs"
	fi
	"$WORK/vm/vm-ssh" <<EOF
set -eu
cat > $ca_file <<'PEM'
$(cat "$WORK/tls/ca.pem")
PEM
update-ca-certificates >/dev/null
for i in \$(seq 1 30); do
  curl -fsS -o /dev/null --url '$ORIGIN/scripts/install.sh' && exit 0
  sleep 1
done
echo "the release host is not reachable through the tunnel" >&2
exit 1
EOF

	local conditions cpu=${HALVO_FRESH_VM_SERVER_CPU:-}
	conditions="this machine: $(host_cpus) CPUs, load $(host_load); $(remote_conditions); no ingress shaping; release artifacts through the ssh reverse tunnel"
	[[ -n "$cpu" ]] || cpu=$(($("$WORK/vm/vm-ssh" <<<'nproc') * 100))
	local skip=false
	[[ "${HALVO_FRESH_VM_SKIP_UPDATES:-}" != 1 ]] || skip=true
	say "scenario ($conditions)"
	"$WORK/bin/freshvm-build" flow -remote -shape=false -skip-updates="$skip" -handover "$handover" -server-cpu "$cpu" \
		-public-url "${HALVO_FRESH_VM_PUBLIC_URL:-}" \
		-ssh "$WORK/vm/vm-ssh" -panel "$panel" -origin "$ORIGIN" \
		-site "$WORK/site" -phases "$WORK/phases" -versions "$versions" \
		-log "$WORK/artifacts/guest-commands.log" -report "$WORK/artifacts/report.md" -conditions "$conditions" \
		-node-ui-module "$WORK/bin/install-command.ts" -docker-mode "$DOCKER_MODE" || rc=$?
	say "scenario done (exit $rc, load here $(host_load))"
	if ((rc != 0)); then
		collect
	fi
	say "removing the test CA's trust on $host"
	"$WORK/vm/vm-ssh" <<<'set -eu; rm -f /usr/local/share/ca-certificates/halvo-fresh-vm-test-ca.crt; update-ca-certificates --fresh >/dev/null' ||
		say "warning: the test CA is still trusted on $host"
	{
		printf 'panel %s: HTTP %s\n' "$panel" "$(curl -k -sS -o /dev/null -w '%{http_code}' --max-time 20 --url "$panel/" || true)"
		printf 'Paper %s:25565 from here: %s\n' "$host" "$(nc -z -w 10 "$host" 25565 >/dev/null 2>&1 && echo open || echo closed)"
	} | tee "$WORK/artifacts/remote-checks.txt" >&2
	cat "$WORK/artifacts/report.md"
	return "$rc"
}

# --- trust and update (TASK-0276) -----------------------------------------

# trust installs the persistent test CA of a key-directory build on an
# existing install and restarts halvo and halvod once, so the running
# processes load it. Needed once per host (or after a CA change).
trust() {
	local target=${HALVO_FRESH_VM_TARGET:-} key=${HALVO_FRESH_VM_SSH_KEY:-}
	[[ -n "$target" && -n "$key" ]] || die "trust needs HALVO_FRESH_VM_TARGET (user@host) and HALVO_FRESH_VM_SSH_KEY"
	[[ -f "$WORK/build.env" ]] || die "$WORK has no build"
	[[ -n "$(sed -n 's/^KEY_DIR=//p' "$WORK/build.env")" ]] || die "$WORK was built without HALVO_FRESH_VM_KEY_DIR"
	write_remote_wrapper "$target" "$key"
	say "trusting the persistent test CA on ${target#*@} ($PERSISTENT_CA) and restarting halvo and halvod"
	"$WORK/vm/vm-ssh" <<EOS
set -eu
cat > $PERSISTENT_CA <<'PEM'
$(cat "$WORK/tls/ca.pem")
PEM
chmod 0644 $PERSISTENT_CA
update-ca-certificates >/dev/null
systemctl restart halvo halvod
for i in \$(seq 1 60); do
  systemctl is-active --quiet halvo halvod && exit 0
  sleep 1
done
echo "halvo or halvod did not come back" >&2
exit 1
EOS
}


update() {
	need ssh curl nc
	local target=${HALVO_FRESH_VM_TARGET:-} key=${HALVO_FRESH_VM_SSH_KEY:-}
	[[ -n "$target" && -n "$key" ]] || die "update needs HALVO_FRESH_VM_TARGET (user@host) and HALVO_FRESH_VM_SSH_KEY"
	[[ -r "$key" ]] || die "$key is not readable"
	[[ -f "$WORK/build.env" ]] || die "$WORK has no build"
	[[ -n "$(sed -n 's/^KEY_DIR=//p' "$WORK/build.env")" ]] ||
		die "$WORK was built without HALVO_FRESH_VM_KEY_DIR: its key cannot update an installed host"
	local host=${target#*@} versions distro rc=0 to
	local panel=${HALVO_FRESH_VM_PANEL_URL:-https://$host}
	local handover=${HALVO_FRESH_VM_HANDOVER:-/root/halvo-handover.txt}
	versions=$(sed -n 's/^VERSIONS=//p' "$WORK/build.env")
	distro=$(sed -n 's/^DISTRO=//p' "$WORK/build.env")
	to=$(cut -d, -f2 <<<"$versions")
	ORIGIN="https://127.0.0.1:$RELEASE_PORT"
	build_matches "$distro" "$ORIGIN"
	mkdir -p "$WORK/artifacts" "$WORK/site/rel/channels"
	write_remote_wrapper "$target" "$key"

	say "preflight on $target"
	local pre
	pre=$("$WORK/vm/vm-ssh" <<<"for p in halvo halvod; do dpkg-query -W -f='\${Package} \${Version}\n' \"\$p\" 2>/dev/null || echo \"missing=\$p\"; done") ||
		die "preflight on $target failed: $pre"
	! grep -q '^missing=' <<<"$pre" || die "$target has no Halvo install to update: $pre"
	say "installed: $(tr '\n' ' ' <<<"$pre")→ $to"

	trap stop_remote EXIT
	say "release host on 127.0.0.1:$RELEASE_PORT, reverse tunnel to $ORIGIN on $host"
	"$WORK/bin/freshvm-build" serve -root "$WORK/site" -addr "127.0.0.1:$RELEASE_PORT" \
		-cert "$WORK/tls/server.pem" -key "$WORK/tls/server.key" -log "$WORK/artifacts/release-host.log" &
	SERVE_PID=$!
	ssh -N -q -i "$key" -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new \
		-o ExitOnForwardFailure=yes -o ServerAliveInterval=15 -o ServerAliveCountMax=4 \
		-R "127.0.0.1:$RELEASE_PORT:127.0.0.1:$RELEASE_PORT" "$target" &
	TUNNEL_PID=$!
	say "checking the persistent test CA's trust on $host"
	"$WORK/vm/vm-ssh" <<EOS || die "$host does not trust this build's CA in $PERSISTENT_CA; run fresh-vm.sh trust $WORK once"
set -eu
cmp -s $PERSISTENT_CA - <<'PEM'
$(cat "$WORK/tls/ca.pem")
PEM
for i in \$(seq 1 30); do
  curl -fsS -o /dev/null --url '$ORIGIN/scripts/install.sh' && exit 0
  sleep 1
done
echo "the release host is not reachable through the tunnel" >&2
exit 1
EOS

	say "update to $to"
	"$WORK/bin/freshvm-build" update -ssh "$WORK/vm/vm-ssh" -panel "$panel" -handover "$handover" \
		-site "$WORK/site" -phases "$WORK/phases" -version "$to" \
		-log "$WORK/artifacts/update-commands.log" -report "$WORK/artifacts/update-report.md" \
		-conditions "this machine: $(host_cpus) CPUs, load $(host_load); release artifacts through the ssh reverse tunnel" || rc=$?
	say "update done (exit $rc)"
	{
		printf 'panel %s: HTTP %s\n' "$panel" "$(curl -k -sS -o /dev/null -w '%{http_code}' --max-time 20 --url "$panel/" || true)"
		printf 'Paper %s:25565 from here: %s\n' "$host" "$(nc -z -w 10 "$host" 25565 >/dev/null 2>&1 && echo open || echo closed)"
		"$WORK/vm/vm-ssh" <<<"dpkg-query -W -f='\${Package} \${Version}\n' halvo halvod"
	} | tee "$WORK/artifacts/update-checks.txt" >&2
	if [[ -f "$WORK/artifacts/update-report.md" ]]; then
		cat "$WORK/artifacts/update-report.md"
	fi
	return "$rc"
}

main() {
	(($# == 2)) || die "usage: fresh-vm.sh build|run|all|remote|trust|update|prune WORK"
	WORK=$(mkdir -p "$2" && cd "$2" && pwd)
	case $1 in
	build) build ;;
	run) run ;;
	all)
		build
		# A separate process keeps errexit in force inside run (a function
		# on the left of || would run without it) and its EXIT trap stops
		# qemu before the prune.
		local rc=0
		bash "${BASH_SOURCE[0]}" run "$WORK" || rc=$?
		[[ "${HALVO_FRESH_VM_KEEP_BUILD:-}" == 1 ]] || prune
		return "$rc"
		;;
	remote) remote ;;
	trust) trust ;;
	update) update ;;
	prune) prune ;;
	*) die "usage: fresh-vm.sh build|run|all|remote|trust|update|prune WORK" ;;
	esac
}

main "$@"
