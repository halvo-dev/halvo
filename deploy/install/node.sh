#!/usr/bin/env bash
# Halvo node installer (SPEC-0012 D7, D22, D31, D42; SPEC-0004 § Behavior 14;
# TASK-0117).
#
#   curl -fsSL https://get.halvo.dev/node.sh | sudo bash -s -- --panel <url> [--fingerprint <sha256>] [--token-file <file> | --token <token>] [--local]
#     [--tls-cert <file> --tls-key <file> | --tls-acme-domain <name>] [--public-host <host>] [--open-firewall]
#     [--docker-mode rootless]
#
# Checks the system, refuses Docker from snap, installs Docker CE from
# Docker's repository only if no Docker is present (then halvod setup-docker
# --fresh-install), downloads the signed manifest and the halvod .deb,
# verifies both against the built-in release keys and installs the verified
# local file (no Halvo APT repository, D31), sets up the data-path TLS
# certificate (D52: given files, ACME, or a self-signed certificate for the
# node's public host), enrolls with the one-time token (asked for on the
# terminal unless --token-file is given; with --fingerprint halvod pins the
# panel's certificate itself, TASK-0186), starts halvod, reports an active
# ufw or firewalld that blocks the data path or SFTP (audit J-10; changed
# only with --open-firewall) and prints `halvod doctor` once halvod is ready. An
# existing Docker and its daemon.json are never changed; no device is formatted.
# Every step is logged to /var/log/halvo-node-install.log without secrets.
#
# With --docker-mode rootless (SPEC-0017 D15, TASK-0585; only on a server
# without Docker) the same Docker CE runs as the user halvo-docker instead of
# root, and halvod is set up for it.
#
# To check this script before running it (D7):
#   curl -fsSLO https://get.halvo.dev/releases/<version>/node.sh
#   curl -fsSLO https://get.halvo.dev/releases/<version>/node.sh.minisig
#   minisign -Vm node.sh -P <Halvo release key>
#
# Nothing runs before the last line, so a truncated download does nothing.
set -euo pipefail
umask 022

# ---- common begin (identical in install.sh and node.sh; test/common.bats checks it)
#
# Everything below up to "common end" is shared by both installers. Paths
# are plain variables so the tests can point them into a temporary
# directory; nothing here reads the environment for a path.

# Minisign public keys of the release signers (SPEC-0012 D3, D4): the same
# keys as internal/shared/release/keys.go, entered in a reviewed
# commit (slot 1: key ID CDE318EA2269FB9C; `tools/release check` compares
# the lists). Empty slots: the installer refuses, as the binaries do
# (release_keys_missing).
HALVO_RELEASE_KEYS=("RWSc+2ki6hjjzXhiXUmAf6W/RVmIv8raYLcuok8Ntj66gHMIvLKe/giI")

DEFAULT_RELEASE_URL="https://get.halvo.dev"

# Release downloads follow at most RELEASE_MAX_REDIRECTS HTTPS redirects, and
# only to these hosts (ADR-0041): get.halvo.dev redirects to the GitHub
# Release assets of the public repository. The hosts are untrusted transport;
# trust comes from the minisign signatures (D3, D4).
RELEASE_REDIRECT_HOSTS=(github.com objects.githubusercontent.com release-assets.githubusercontent.com)
RELEASE_MAX_REDIRECTS=3
DEFAULT_CHANNEL="stable"

# Bounds of D3 and the .sigs documents.
MAX_INDEX_BYTES=262144
MAX_MANIFEST_BYTES=1048576
MAX_SIGS_BYTES=16384
MAX_ARTIFACT_BYTES=536870912

OS_RELEASE_FILE="/etc/os-release"
MEMINFO_FILE="/proc/meminfo"
CGROUP_CONTROLLERS_FILE="/sys/fs/cgroup/cgroup.controllers"
SYSTEMD_RUN_DIR="/run/systemd/system"
APT_SOURCES_DIR="/etc/apt/sources.list.d"
ETC_DIR="/etc/halvo"
WORK_PARENT="/var/tmp"
DPKG_DIR="/var/lib/dpkg"
PROC_LOCKS_FILE="/proc/locks"
# How long the installer waits for another package manager (TASK-0251).
DPKG_LOCK_WAIT_SECONDS=600

LOG_FILE=""
WORK=""
OS_ID=""
OS_VERSION=""
OS_CODENAME=""
ARCH=""

# say prints a line to the terminal and appends it to the log. Callers
# never pass a secret.
say() {
	printf '%s\n' "$*"
	log_only "$*"
}

log_only() {
	if [[ -n "$LOG_FILE" && -w "$LOG_FILE" ]]; then
		printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" >>"$LOG_FILE"
	fi
}

warn() {
	printf 'Warning: %s\n' "$*" >&2
	log_only "warning: $*"
}

# timed_step records only a fixed phase name and elapsed seconds, never
# command arguments or output (which may contain credentials).
timed_step() {
	local name=$1 started=$SECONDS
	shift
	"$@"
	local rc=$?
	say "Phase $name: $((SECONDS - started))s"
	return "$rc"
}

# die aborts with a clear message; the log keeps the details of the step.
die() {
	printf 'Error: %s\n' "$*" >&2
	log_only "error: $*"
	if [[ -n "$LOG_FILE" ]]; then
		printf 'Details: %s\n' "$LOG_FILE" >&2
	fi
	exit 1
}

# PRIVATE_DIRS are directories with copies of secrets (the panel's
# migrate credentials); cleanup removes them on every exit.
PRIVATE_DIRS=()

cleanup() {
	local d
	for d in "${PRIVATE_DIRS[@]}"; do
		[[ -z "$d" || ! -d "$d" ]] || rm -rf -- "$d"
	done
	if [[ -n "$WORK" && -d "$WORK" ]]; then
		rm -rf -- "$WORK"
	fi
}

# init_log creates the root-only log (0600) once and keeps appending.
init_log() {
	LOG_FILE=$1
	if [[ -L "$LOG_FILE" ]]; then
		die "refusing the symbolic link $LOG_FILE"
	fi
	if [[ ! -e "$LOG_FILE" ]]; then
		(umask 077 && : >"$LOG_FILE")
	fi
	chmod 0600 -- "$LOG_FILE"
	log_only "---- started (pid $$)"
}

# run_logged runs a command with its output in the log only.
run_logged() {
	log_only "run: $*"
	"$@" >>"$LOG_FILE" 2>&1
}

make_work_dir() {
	WORK=$(mktemp -d "$WORK_PARENT/halvo-install.XXXXXXXX")
	chmod 0700 -- "$WORK"
	# A signal ends the script through exit, so the EXIT trap cleans up.
	trap cleanup EXIT
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM
}

# require_release_keys refuses before anything changes while the key slots
# are empty (D4: release_keys_missing, as the binaries do).
require_release_keys() {
	if ((${#HALVO_RELEASE_KEYS[@]} == 0)); then
		die "this installer has no built-in release keys yet (release_keys_missing): no signed Halvo release exists; nothing was changed"
	fi
}

require_root() {
	if [[ "$(id -u)" != 0 ]]; then
		die "run this script as root, for example: curl -fsSL <url> | sudo bash -s -- [options]"
	fi
}

# os_release_value reads KEY=value from os-release without sourcing it.
os_release_value() {
	local line
	line=$(grep -E "^$1=" -- "$OS_RELEASE_FILE" | head -n 1) || true
	line=${line#*=}
	line=${line#\"}
	line=${line%\"}
	printf '%s' "$line"
}

SUPPORTED_SYSTEMS="Ubuntu 24.04, Ubuntu 26.04, Debian 12, Debian 13"

check_os() {
	if [[ ! -r "$OS_RELEASE_FILE" ]]; then
		die "unsupported operating system ($OS_RELEASE_FILE missing); supported: $SUPPORTED_SYSTEMS"
	fi
	OS_ID=$(os_release_value ID)
	OS_VERSION=$(os_release_value VERSION_ID)
	case "$OS_ID:$OS_VERSION" in
	ubuntu:24.04) OS_CODENAME=noble ;;
	ubuntu:26.04) OS_CODENAME=resolute ;;
	debian:12) OS_CODENAME=bookworm ;;
	debian:13) OS_CODENAME=trixie ;;
	*) die "unsupported operating system '$OS_ID $OS_VERSION'; supported: $SUPPORTED_SYSTEMS" ;;
	esac
	say "System: $OS_ID $OS_VERSION ($OS_CODENAME)"
}

check_arch() {
	ARCH=$(dpkg --print-architecture 2>/dev/null) || ARCH=""
	case "$ARCH" in
	amd64 | arm64) ;;
	*) die "unsupported architecture '${ARCH:-unknown}'; supported: amd64, arm64" ;;
	esac
}

check_systemd() {
	if [[ ! -d "$SYSTEMD_RUN_DIR" ]]; then
		die "systemd is not running; Halvo needs a system booted with systemd (containers without systemd are not supported)"
	fi
}

# check_cgroup2: Halvo needs the unified cgroup hierarchy (D-SYS-15,
# ADR-0025).
check_cgroup2() {
	if [[ ! -f "$CGROUP_CONTROLLERS_FILE" ]]; then
		die "cgroup v2 is not active. Fix: add systemd.unified_cgroup_hierarchy=1 to GRUB_CMDLINE_LINUX in /etc/default/grub, run update-grub, reboot, then run this script again"
	fi
}

# check_memory MIN_MIB compares MemTotal with the minimum.
check_memory() {
	local kib
	kib=$(awk '$1 == "MemTotal:" { print $2 }' "$MEMINFO_FILE" 2>/dev/null) || kib=""
	if [[ ! "$kib" =~ ^[0-9]+$ ]]; then
		die "cannot read the memory size from $MEMINFO_FILE"
	fi
	if ((kib < $1 * 1024)); then
		die "not enough memory: $((kib / 1024)) MiB, at least $1 MiB are needed"
	fi
}

# check_disk PATH MIN_GIB checks the free space of the filesystem that
# holds PATH (or its nearest existing parent).
check_disk() {
	local dir=$1 kib
	while [[ ! -e "$dir" ]]; do
		dir=$(dirname -- "$dir")
	done
	kib=$(df -Pk -- "$dir" | awk 'NR == 2 { print $4 }') || kib=""
	if [[ ! "$kib" =~ ^[0-9]+$ ]]; then
		die "cannot read the free disk space of $dir"
	fi
	if ((kib < $2 * 1024 * 1024)); then
		die "not enough free disk space on $dir: $((kib / 1024 / 1024)) GiB, at least $2 GiB are needed"
	fi
}

valid_port() {
	[[ "$1" =~ ^[0-9]{1,5}$ ]] && (($1 >= 1 && $1 <= 65535))
}

# port_busy PORT reports a TCP listener on PORT.
port_busy() {
	command -v ss >/dev/null 2>&1 || die "ss (iproute2) is missing; cannot check port $1"
	[[ -n "$(ss -Hltn "sport = :$1" 2>/dev/null)" ]]
}

valid_https_url() {
	[[ "$1" =~ ^https://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?(/[A-Za-z0-9._~-]+)*/?$ ]]
}

valid_version() {
	[[ "$1" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$ ]]
}

valid_channel() {
	[[ "$1" == stable || "$1" == beta ]]
}

pkg_installed() {
	dpkg-query -W -f='${Status}' "$1" 2>/dev/null | grep -q 'install ok installed'
}

pkg_version() {
	dpkg-query -W -f='${Version}' "$1" 2>/dev/null || true
}

package_current() {
	local installed
	installed=$(pkg_version "$1")
	[[ -n "$installed" ]] && pkg_installed "$1" && dpkg --compare-versions "$installed" eq "$(deb_version)"
}

apt_update() {
	timed_step apt-update run_logged env DEBIAN_FRONTEND=noninteractive apt-get update -q -o DPkg::Lock::Timeout="$DPKG_LOCK_WAIT_SECONDS" ||
		die "apt-get update failed"
}

try_apt_install() {
	timed_step apt-install run_logged env DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends \
		-o DPkg::Lock::Timeout="$DPKG_LOCK_WAIT_SECONDS" \
		-o Dpkg::Options::=--force-confold "$@"
}

apt_install() {
	try_apt_install "$@" ||
		die "installing $* failed"
}

# ensure_base_tools installs what the installer itself uses, from the
# distribution.
ensure_base_tools() {
	local missing=() p
	for p in ca-certificates curl openssl iproute2; do
		pkg_installed "$p" || missing+=("$p")
	done
	if ((${#missing[@]} > 0)); then
		say "Installing ${missing[*]} from the distribution"
		apt_update
		apt_install "${missing[@]}"
	fi
}

# ---- dpkg state (TASK-0251)
#
# Some provider images ship with an interrupted dpkg run: apt then fails at
# the first apt-get with an error that does not say what is wrong. The check
# reads dpkg's journal directory, as apt does for "dpkg was interrupted": a
# file with an all-digit name in updates/ is an unfinished dpkg transaction.
# It needs no process, no lock and still works when dpkg itself cannot
# parse the journal. While another package manager holds the dpkg lock its
# journal is legitimately non-empty, so the check first waits for the lock
# (seen in /proc/locks by the lock files' inode numbers). It never repairs.

# dpkg_lock_holder prints the PID of a process that holds a dpkg lock.
dpkg_lock_holder() {
	local f inode inodes=() line fields=()
	for f in "$DPKG_DIR/lock-frontend" "$DPKG_DIR/lock"; do
		[[ -e "$f" ]] || continue
		inode=$(stat -c %i -- "$f" 2>/dev/null) || continue
		inodes+=("$inode")
	done
	((${#inodes[@]} > 0)) && [[ -r "$PROC_LOCKS_FILE" ]] || return 1
	while read -r line; do
		# "1: POSIX ADVISORY WRITE 1234 08:01:131090 0 EOF"; blocked
		# waiters ("1: -> POSIX ...") do not hold the lock.
		[[ "$line" != *"->"* ]] || continue
		read -r -a fields <<<"$line"
		((${#fields[@]} >= 6)) || continue
		for inode in "${inodes[@]}"; do
			if [[ "${fields[5]##*:}" == "$inode" ]]; then
				printf '%s\n' "${fields[4]}"
				return 0
			fi
		done
	done <"$PROC_LOCKS_FILE"
	return 1
}

# wait_dpkg_lock waits up to DPKG_LOCK_WAIT_SECONDS for another package
# manager (often unattended-upgrades right after the first boot).
wait_dpkg_lock() {
	local pid waited=0
	pid=$(dpkg_lock_holder) || return 0
	say "Another package manager (pid $pid, e.g. unattended-upgrades) is running; waiting up to $((DPKG_LOCK_WAIT_SECONDS / 60)) minutes for it to finish"
	while pid=$(dpkg_lock_holder); do
		if ((waited >= DPKG_LOCK_WAIT_SECONDS)); then
			die "another package manager (pid $pid) still holds the dpkg lock after $((DPKG_LOCK_WAIT_SECONDS / 60)) minutes (dpkg_locked); wait until it has finished (ps -p $pid) and run this script again; nothing was changed"
		fi
		sleep 5
		waited=$((waited + 5))
	done
}

# zero_filled FILE succeeds when FILE is non-empty and has only zero bytes.
zero_filled() {
	[[ -s "$1" ]] && (($(tr -d '\000' <"$1" | head -c 1 | wc -c) == 0))
}

# check_dpkg_state stops before the first apt-get when dpkg was
# interrupted (dpkg_interrupted), with the fix; it changes nothing.
check_dpkg_state() {
	local f name pending=() zeroed=()
	wait_dpkg_lock
	[[ -d "$DPKG_DIR/updates" ]] || return 0
	for f in "$DPKG_DIR/updates"/*; do
		name=${f##*/}
		[[ -f "$f" && "$name" =~ ^[0-9]+$ ]] || continue
		pending+=("$name")
		if zero_filled "$f"; then
			zeroed+=("$name")
		fi
	done
	((${#pending[@]} > 0)) || return 0
	local msg="an earlier dpkg run was interrupted (dpkg_interrupted): $DPKG_DIR/updates/ holds ${#pending[@]} unfinished journal file(s) (${pending[0]}"
	((${#pending[@]} == 1)) || msg+=" ... ${pending[-1]}"
	msg+="), so apt-get cannot install anything; nothing was changed. Fix: run 'sudo dpkg --configure -a', then this script again."
	if ((${#zeroed[@]} > 0)); then
		msg+=" ${#zeroed[@]} of these files contain only zero bytes: the server image is broken (dpkg --configure -a then fails with \"parsing file $DPKG_DIR/updates/${zeroed[0]}\"); reinstall the server from a different image or ask the hosting provider for a fixed one."
	else
		msg+=" If that fails with \"parsing file $DPKG_DIR/updates/...\" and those files contain only zero bytes, the server image is broken: reinstall it from a different image or ask the hosting provider."
	fi
	die "$msg"
}

# write_once TARGET MODE SOURCE [GROUP] installs SOURCE as TARGET (owner
# root, group GROUP, default root) only if TARGET does not exist (SPEC-0012
# D42: operator configuration is never overwritten). It links a private
# copy into place, which fails if TARGET appeared meanwhile. Returns 1 when
# TARGET was kept.
write_once() {
	local target=$1 mode=$2 source=$3 group=${4:-root} tmp
	if [[ -e "$target" || -L "$target" ]]; then
		return 1
	fi
	tmp="$target.halvo-install.$$"
	rm -f -- "$tmp"
	install -m "$mode" -o root -g "$group" -- "$source" "$tmp"
	ln -- "$tmp" "$target" 2>/dev/null || true
	rm -f -- "$tmp"
	if [[ ! -e "$target" ]]; then
		die "could not create $target"
	fi
	return 0
}

# ensure_dir PATH MODE creates a root-owned directory; a symbolic link is
# refused, never followed.
ensure_dir() {
	if [[ -L "$1" ]]; then
		die "refusing the symbolic link $1"
	fi
	if [[ ! -d "$1" ]]; then
		mkdir -m "$2" -- "$1"
		chown root:root -- "$1"
	fi
}

random_hex() {
	od -An -tx1 -N "$1" /dev/urandom | tr -d ' \n'
}

file_size() {
	wc -c <"$1" | tr -d ' '
}

sha256_of() {
	sha256sum -- "$1" | awk '{ print $1 }'
}

now_epoch() {
	date -u +%s
}

# rfc3339_epoch converts a UTC RFC 3339 time of a verified document.
rfc3339_epoch() {
	[[ "$1" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$ ]] || return 1
	date -u -d "$1" +%s
}

# json_flat FILE prints every scalar of a JSON document as "path<TAB>value"
# (strings without their quotes, escapes kept) and the length of every array
# as "path.#<TAB>n". Object keys must be plain identifiers; duplicates,
# control characters in strings and trailing data are refused (exit 2).
json_flat() {
	awk '
	function fail(m) { print "json: " m > "/dev/stderr"; bad = 1; exit 2 }
	function ws() {
		while (pos <= n) {
			ch = substr(s, pos, 1)
			if (ch == " " || ch == "\t" || ch == "\n" || ch == "\r") pos++
			else break
		}
	}
	function str(   start, c) {
		pos++
		start = pos
		for (;;) {
			if (pos > n) fail("unterminated string")
			c = substr(s, pos, 1)
			if (c == "\\") { pos += 2; continue }
			if (c == "\"") break
			if (c < " ") fail("control character in a string")
			pos++
		}
		pos++
		return substr(s, start, pos - start - 1)
	}
	function value(path, depth,   c, v) {
		if (depth > 16) fail("too deep")
		ws()
		c = substr(s, pos, 1)
		if (c == "{") object(path, depth)
		else if (c == "[") array(path, depth)
		else if (c == "\"") { v = str(); print path "\t" v }
		else if (match(substr(s, pos, 64), /^(true|false|null|-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?)/)) {
			print path "\t" substr(s, pos, RLENGTH)
			pos += RLENGTH
		} else fail("unexpected character at " pos)
	}
	function object(path, depth,   key, c, p) {
		pos++
		ws()
		if (substr(s, pos, 1) == "}") { pos++; return }
		for (;;) {
			ws()
			if (substr(s, pos, 1) != "\"") fail("object key expected")
			key = str()
			if (key !~ /^[A-Za-z0-9_]+$/) fail("unsupported key")
			p = (path == "" ? key : path "." key)
			if (p in seen) fail("duplicate key " p)
			seen[p] = 1
			ws()
			if (substr(s, pos, 1) != ":") fail("colon expected")
			pos++
			value(p, depth + 1)
			ws()
			c = substr(s, pos, 1)
			pos++
			if (c == ",") continue
			if (c == "}") return
			fail("comma or } expected")
		}
	}
	function array(path, depth,   i, c) {
		pos++
		ws()
		i = 0
		if (substr(s, pos, 1) == "]") { pos++; print path ".#\t0"; return }
		for (;;) {
			value(path "." i, depth + 1)
			i++
			ws()
			c = substr(s, pos, 1)
			pos++
			if (c == ",") continue
			if (c == "]") { print path ".#\t" i; return }
			fail("comma or ] expected")
		}
	}
	{ s = s $0 "\n" }
	END {
		if (bad) exit 2
		n = length(s)
		pos = 1
		ws()
		if (substr(s, pos, 1) != "{") fail("a JSON object is required")
		value("", 0)
		ws()
		if (pos <= n) fail("trailing data")
	}' "$1"
}

# json_get FLAT KEY prints the value of KEY from json_flat output.
json_get() {
	awk -F '\t' -v k="$2" '$1 == k { print substr($0, length(k) + 2); found = 1; exit } END { exit !found }' "$1"
}

# json_unescape prints a JSON string body with its escapes resolved; only
# \" \\ \/ \t and \u0020 to \u007e occur in Halvo's signed documents, anything
# else is refused.
json_unescape() {
	local s=$1 out="" hex ch
	while [[ "$s" == *\\* ]]; do
		out+=${s%%\\*}
		s=${s#*\\}
		case "${s:0:1}" in
		'"' | \\ | /)
			out+=${s:0:1}
			s=${s:1}
			;;
		t)
			out+=$'\t'
			s=${s:1}
			;;
		u)
			hex=${s:1:4}
			[[ "$hex" =~ ^00([2-6][0-9A-Fa-f]|7[0-9A-Ea-e])$ ]] || return 1
			printf -v ch '%b' "\\x${hex:2:2}"
			out+=$ch
			s=${s:5}
			;;
		*) return 1 ;;
		esac
	done
	printf '%s' "$out$s"
}

hex_of() {
	od -An -tx1 -v | tr -d ' \n'
}

# b64_decode VALUE FILE LEN decodes standard base64 of exactly LEN bytes.
b64_decode() {
	[[ "$1" =~ ^[A-Za-z0-9+/]+={0,2}$ ]] || return 1
	printf '%s' "$1" | base64 -d >"$2" 2>/dev/null || return 1
	[[ "$(file_size "$2")" == "$3" ]]
}

# ed25519_verify RAWKEY MSG SIG verifies with OpenSSL (pure Ed25519).
ed25519_verify() {
	local der="$WORK/key.der"
	{
		printf '\060\052\060\005\006\003\053\145\160\003\041\000'
		cat -- "$1"
	} >"$der"
	openssl pkeyutl -verify -pubin -keyform DER -inkey "$der" -rawin -in "$2" -sigfile "$3" >/dev/null 2>&1
}

# minisign_verify FILE SIGS succeeds if at least one minisign "ED"
# (BLAKE2b-512 prehashed Ed25519) signature in the .sigs document verifies,
# together with its global signature, under a built-in key (SPEC-0012 D1,
# D3). Legacy "Ed" signatures and unknown key IDs never count.
minisign_verify() {
	local file=$1 sigs=$2 flat="$WORK/sigs.flat" n i alg kid sig tc gsig id key
	require_release_keys
	if (($(file_size "$sigs") > MAX_SIGS_BYTES)); then
		return 1
	fi
	json_flat "$sigs" >"$flat" 2>>"$LOG_FILE" || return 1
	n=$(json_get "$flat" signatures.#) || return 1
	[[ "$n" =~ ^[1-8]$ ]] || return 1
	openssl dgst -blake2b512 -binary -out "$WORK/prehash" -- "$file" || return 1
	for ((i = 0; i < n; i++)); do
		alg=$(json_get "$flat" "signatures.$i.alg") || continue
		[[ "$alg" == minisign-ed25519 ]] || continue
		kid=$(json_get "$flat" "signatures.$i.key_id") || return 1
		sig=$(json_get "$flat" "signatures.$i.signature") || return 1
		tc=$(json_get "$flat" "signatures.$i.trusted_comment") || return 1
		gsig=$(json_get "$flat" "signatures.$i.global_signature") || return 1
		[[ "$kid" =~ ^[0-9A-Fa-f]{16}$ ]] || return 1
		b64_decode "$sig" "$WORK/sig.blob" 74 || return 1
		b64_decode "$gsig" "$WORK/gsig" 64 || return 1
		tc=$(json_unescape "$tc") || return 1
		[[ "$(head -c 2 "$WORK/sig.blob")" == ED ]] || continue
		id=$(head -c 10 "$WORK/sig.blob" | tail -c 8 | hex_of)
		# key_id is the little-endian ID printed as a big-endian number.
		[[ "$(reverse_hex "$id")" == "$(printf '%s' "$kid" | tr 'A-F' 'a-f')" ]] || return 1
		tail -c 64 "$WORK/sig.blob" >"$WORK/sig"
		for key in "${HALVO_RELEASE_KEYS[@]}"; do
			b64_decode "$key" "$WORK/pub.blob" 42 || continue
			[[ "$(head -c 2 "$WORK/pub.blob")" == Ed ]] || continue
			[[ "$(head -c 10 "$WORK/pub.blob" | tail -c 8 | hex_of)" == "$id" ]] || continue
			tail -c 32 "$WORK/pub.blob" >"$WORK/pub"
			ed25519_verify "$WORK/pub" "$WORK/prehash" "$WORK/sig" || continue
			{
				cat -- "$WORK/sig"
				printf '%s' "$tc"
			} >"$WORK/global.msg"
			ed25519_verify "$WORK/pub" "$WORK/global.msg" "$WORK/gsig" || continue
			return 0
		done
	done
	return 1
}

reverse_hex() {
	local h=$1 out=""
	while [[ -n "$h" ]]; do
		out="${h:0:2}$out"
		h=${h:2}
	done
	printf '%s' "$out"
}

# redirect_allowed URL succeeds if URL is https without user info and its
# host (port 443 or none) is on RELEASE_REDIRECT_HOSTS.
redirect_allowed() {
	local host h
	[[ "$1" =~ ^https://([A-Za-z0-9.-]+(:[0-9]{1,5})?)(/[^[:space:]]*)?$ ]] || return 1
	host=$(printf '%s' "${BASH_REMATCH[1]}" | tr '[:upper:]' '[:lower:]')
	host=${host%:443}
	for h in "${RELEASE_REDIRECT_HOSTS[@]}"; do
		[[ "$host" == "$h" ]] && return 0
	done
	return 1
}

# fetch URL OUT MAX downloads one file over HTTPS, at most MAX bytes. It
# follows redirects itself (curl never does): at most RELEASE_MAX_REDIRECTS,
# each to an allowed https host (redirect_allowed). The cap holds while the
# body streams (TASK-0337 AC-03): curl before 8.4 ignores --max-filesize
# without a Content-Length, so the body goes through head -c MAX+1, curl
# fails on the closed pipe (pipefail) and MAX+1 bytes are refused below.
# curl's messages and the redirect target go to stderr (%{stderr}), apart
# from the body; the target is the last line, after "redirect:".
fetch() {
	local url=$1 next hops=0 report
	local -
	set -o pipefail
	while :; do
		log_only "fetch: $url"
		if ! report=$({ curl -fsS --proto '=https' --tlsv1.2 --retry 3 --connect-timeout 15 --max-time 900 \
			--max-filesize "$3" -o - -w '%{stderr}\nredirect:%{redirect_url}' --url "$url" 2>&3 |
			head -c "$(($3 + 1))" >"$2"; } 3>&1); then
			[[ -z "$report" ]] || printf '%s\n' "$report" >>"$LOG_FILE"
			if (($(file_size "$2") > $3)); then
				log_only "fetch: $url is larger than $3 bytes"
			fi
			return 1
		fi
		next=${report##*$'\n'}
		[[ "$report" != *$'\n'* || -z "${report%$'\n'*}" ]] || printf '%s\n' "${report%$'\n'*}" >>"$LOG_FILE"
		if [[ "$next" != redirect:* ]]; then
			log_only "fetch: curl reported no redirect target for $url"
			return 1
		fi
		next=${next#redirect:}
		[[ -n "$next" ]] || break
		if ((hops >= RELEASE_MAX_REDIRECTS)); then
			log_only "fetch: more than $RELEASE_MAX_REDIRECTS redirects"
			return 1
		fi
		if ! redirect_allowed "$next"; then
			log_only "fetch: refused a redirect to a host that is not a release host: $next"
			return 1
		fi
		hops=$((hops + 1))
		url=$next
	done
	if (($(file_size "$2") > $3)); then
		log_only "fetch: $url is larger than $3 bytes"
		return 1
	fi
}

# fetch_signed URL NAME MAX [HINT] fetches URL and URL.sigs into the work directory
# and verifies the signature.
fetch_signed() {
	fetch "$1" "$WORK/$2" "$3" || die "cannot download $1${4:+. $4}"
	fetch "$1.sigs" "$WORK/$2.sigs" "$MAX_SIGS_BYTES" || die "cannot download $1.sigs"
	minisign_verify "$WORK/$2" "$WORK/$2.sigs" ||
		die "the signature of $1 does not verify with Halvo's release keys; no Halvo, PostgreSQL or Docker package was installed"
}

REL_VERSION=""
REL_DEB=""
REL_MANIFEST=""
REL_INDEX_EXPIRES=0
REL_INDEX_ISSUED=""
REL_INDEX_SHA256=""
REL_CHANNEL=""

# Longest validity of a channel index (D2).
MAX_INDEX_VALIDITY=$((30 * 86400))

# INDEX_STATE is the stored high-water mark of the accepted index (D2,
# D38(8)) of the component this script installs; empty: none.
INDEX_STATE=""

# check_index_fresh refuses an index that has expired since it was verified
# (D48(1), D49(4): rechecked immediately before installing).
check_index_fresh() {
	(($(now_epoch) < REL_INDEX_EXPIRES)) ||
		die "the update information expired during the installation (channel index expired); run the script again"
}

# check_index_state CHANNEL ISSUED refuses an index older than the last
# accepted one in INDEX_STATE (D2: issued_at only moves forward). A missing
# state is the first use; an unreadable one is not trusted.
check_index_state() {
	local flat="$WORK/state.flat" stored
	[[ -n "$INDEX_STATE" ]] && [[ -e "$INDEX_STATE" || -L "$INDEX_STATE" ]] || return 0
	[[ -f "$INDEX_STATE" && ! -L "$INDEX_STATE" ]] || die "$INDEX_STATE is not a regular file; the update state is not trusted"
	json_flat "$INDEX_STATE" >"$flat" 2>>"$LOG_FILE" || die "$INDEX_STATE is malformed; the update state is not trusted"
	stored=$(json_get "$flat" "channels.$1.issued_at") || return 0
	stored=$(rfc3339_epoch "$stored") || die "$INDEX_STATE is malformed; the update state is not trusted"
	(($2 >= stored)) || die "the channel index is older than the last accepted one (a freeze or rollback attack?); nothing was changed"
}

# seed_index_state stores the accepted index as the first high-water mark
# in the format of internal/shared/release (D38(8), D48(3)) when the
# component has none yet. An existing state is never changed.
seed_index_state() {
	[[ -n "$INDEX_STATE" && ! -e "$INDEX_STATE" && ! -L "$INDEX_STATE" ]] || return 0
	printf '{"schema":1,"channels":{"%s":{"issued_at":"%s","index_sha256":"%s"}}}\n' \
		"$REL_CHANNEL" "$REL_INDEX_ISSUED" "$REL_INDEX_SHA256" >"$WORK/index-state.json"
	install -m 0600 -o root -g root -- "$WORK/index-state.json" "$INDEX_STATE"
}

# Sigstore provenance (D5), only with --verify-sigstore: the keyless
# signature of release.yml at the release tag. It is an extra check, never
# the trust root (minisign is). The repository is the public one the
# releases are built in (ADR-0041).
OPT_VERIFY_SIGSTORE=0
SIGSTORE_REPOSITORY="halvo-dev/halvo"
SIGSTORE_ISSUER="https://token.actions.githubusercontent.com"

# sigstore_verify URL FILE checks FILE against the cosign bundle at
# URL.sigstore.json.
sigstore_verify() {
	command -v cosign >/dev/null 2>&1 || die "--verify-sigstore needs cosign (https://docs.sigstore.dev); install it or leave the option out"
	fetch "$1.sigstore.json" "$WORK/bundle.sigstore.json" "$MAX_SIGS_BYTES" || die "cannot download $1.sigstore.json"
	run_logged cosign verify-blob --bundle "$WORK/bundle.sigstore.json" \
		--certificate-identity "https://github.com/$SIGSTORE_REPOSITORY/.github/workflows/release.yml@refs/tags/v$REL_VERSION" \
		--certificate-oidc-issuer "$SIGSTORE_ISSUER" -- "$2" ||
		die "the Sigstore provenance of $(basename -- "$1") does not verify; no Halvo, PostgreSQL or Docker package was installed"
	say "Verified the Sigstore provenance (release.yml at v$REL_VERSION)"
}

# release_resolve BASE CHANNEL VERSION PACKAGE verifies the signed channel
# index and manifest (D1–D3, D38(8), D48), selects the .deb of PACKAGE for
# this system and downloads and verifies it (D31). An empty VERSION is the
# index's latest. Sets REL_VERSION, REL_MANIFEST and REL_DEB.
release_resolve() {
	local base=${1%/} channel=$2 want=$3 package=$4 flat="$WORK/index.flat" mflat="$WORK/manifest.flat"
	local now issued expires n i v msha="" art="" name kind os arch distro url size sha fallback="" hint=""
	if [[ "$channel" == stable ]]; then
		hint="If no stable release has been published, use the versioned installer with --channel beta --version VERSION"
	fi
	fetch_signed "$base/channels/$channel.json" index.json "$MAX_INDEX_BYTES" "$hint"
	json_flat "$WORK/index.json" >"$flat" 2>>"$LOG_FILE" || die "the channel index is malformed"
	[[ "$(json_get "$flat" schema)" == 1 && "$(json_get "$flat" channel)" == "$channel" ]] ||
		die "the channel index is not the $channel index"
	now=$(now_epoch)
	issued=$(rfc3339_epoch "$(json_get "$flat" issued_at)") || die "the channel index has no valid issued_at"
	expires=$(rfc3339_epoch "$(json_get "$flat" expires_at)") || die "the channel index has no valid expires_at"
	((now < expires)) || die "the update information is outdated (channel index expired); try again later"
	((issued <= now + 86400)) || die "the channel index is dated in the future; check this server's clock"
	((expires > issued && expires - issued <= MAX_INDEX_VALIDITY)) ||
		die "the channel index is valid for more than 30 days or expires before it was issued"
	check_index_state "$channel" "$issued"
	REL_INDEX_EXPIRES=$expires
	REL_INDEX_ISSUED=$(json_get "$flat" issued_at)
	REL_INDEX_SHA256=$(sha256_of "$WORK/index.json")
	REL_CHANNEL=$channel
	if [[ -z "$want" ]]; then
		want=$(json_get "$flat" latest) || die "the channel index names no latest release"
	fi
	valid_version "$want" || die "invalid release version '$want'"
	n=$(json_get "$flat" releases.#) || die "the channel index lists no releases"
	for ((i = 0; i < n; i++)); do
		v=$(json_get "$flat" "releases.$i.version") || continue
		if [[ "$v" == "$want" ]]; then
			msha=$(json_get "$flat" "releases.$i.manifest_sha256") || true
			break
		fi
	done
	[[ "$msha" =~ ^[0-9a-f]{64}$ ]] || die "version $want is not listed in the $channel channel"
	fetch_signed "$base/releases/$want/manifest.json" manifest.json "$MAX_MANIFEST_BYTES"
	[[ "$(sha256_of "$WORK/manifest.json")" == "$msha" ]] || die "the manifest of $want does not match the channel index"
	json_flat "$WORK/manifest.json" >"$mflat" 2>>"$LOG_FILE" || die "the manifest is malformed"
	[[ "$(json_get "$mflat" schema)" == 1 && "$(json_get "$mflat" product)" == halvo &&
		"$(json_get "$mflat" version)" == "$want" && "$(json_get "$mflat" channel)" == "$channel" ]] ||
		die "the manifest does not describe Halvo $want ($channel)"
	n=$(json_get "$mflat" artifacts.#) || die "the manifest lists no artifacts"
	for ((i = 0; i < n; i++)); do
		name=$(json_get "$mflat" "artifacts.$i.name") || continue
		kind=$(json_get "$mflat" "artifacts.$i.kind") || continue
		os=$(json_get "$mflat" "artifacts.$i.os") || continue
		arch=$(json_get "$mflat" "artifacts.$i.arch") || continue
		distro=$(json_get "$mflat" "artifacts.$i.distro") || distro=""
		[[ "$kind" == deb && "$os" == linux && "$arch" == "$ARCH" && "$name" == "${package}_"* ]] || continue
		if [[ "$distro" == "$OS_CODENAME" ]]; then
			art=$i
			break
		fi
		if [[ -z "$distro" && -z "$fallback" ]]; then
			fallback=$i
		fi
	done
	art=${art:-$fallback}
	[[ -n "$art" ]] || die "release $want has no $package package for $OS_CODENAME/$ARCH (update_unsupported_platform)"
	url=$(json_get "$mflat" "artifacts.$art.url") || die "the manifest entry has no url"
	size=$(json_get "$mflat" "artifacts.$art.size") || die "the manifest entry has no size"
	sha=$(json_get "$mflat" "artifacts.$art.sha256") || die "the manifest entry has no sha256"
	[[ "$url" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$ && "$url" != *..* ]] ||
		die "the manifest entry has an invalid url"
	if [[ ! "$size" =~ ^[0-9]+$ ]] || ((size <= 0 || size > MAX_ARTIFACT_BYTES)); then
		die "the manifest entry has an invalid size"
	fi
	[[ "$sha" =~ ^[0-9a-f]{64}$ ]] || die "the manifest entry has an invalid sha256"
	REL_VERSION=$want
	# shellcheck disable=SC2034 # the panel installer seeds its update cache with it
	REL_MANIFEST="$WORK/manifest.json"
	REL_DEB="$WORK/$package.deb"
	say "Downloading $package $want"
	fetch "$base/releases/$want/$url" "$REL_DEB" "$size" ||
		die "cannot download the $package package, or it is larger than its signed manifest says; no Halvo, PostgreSQL or Docker package was installed"
	[[ "$(file_size "$REL_DEB")" == "$size" && "$(sha256_of "$REL_DEB")" == "$sha" ]] ||
		die "the downloaded $package package does not match its signed manifest; no Halvo, PostgreSQL or Docker package was installed"
	say "Verified $package $want (signed manifest, SHA-256 $sha)"
	if ((OPT_VERIFY_SIGSTORE == 1)); then
		sigstore_verify "$base/releases/$want/$url" "$REL_DEB"
	fi
}

# refuse_downgrade PACKAGE stops before anything changes when a newer
# version is installed (D3: downgrades only through the update rollback).
# deb_version is REL_VERSION as the package writes it (nfpm's semver
# schema: the prerelease separator "-" becomes "~").
deb_version() {
	printf '%s' "${REL_VERSION/-/\~}"
}

refuse_downgrade() {
	local installed
	installed=$(pkg_version "$1")
	if [[ -n "$installed" ]] && pkg_installed "$1" && dpkg --compare-versions "$installed" gt "$(deb_version)"; then
		die "$1 $installed is newer than $REL_VERSION; downgrades go through the update rollback, not the installer"
	fi
}

# install_package PACKAGE installs the verified REL_DEB unless that version
# is installed already. Returns 0 when it installed something.
install_package() {
	refuse_downgrade "$1"
	if package_current "$1"; then
		say "$1 $(deb_version) is installed already"
		return 1
	fi
	check_index_fresh
	say "Installing $1 $REL_VERSION"
	apt_install "$REL_DEB"
	return 0
}

# ---- firewall diagnosis (audit J-10)
#
# Both installers report an active ufw or firewalld that does not allow the
# ports they configured, with the exact allow commands. Only --open-firewall
# changes the firewall, and the change is verified like every other step.
UFW_CONF_FILE="/etc/ufw/ufw.conf"
UFW_DEFAULTS_FILE="/etc/default/ufw"
UFW_RULES_FILES=("/etc/ufw/user.rules" "/etc/ufw/user6.rules")
OPT_OPEN_FIREWALL=0
FIREWALL_MANAGER=""

# env_value KEY FILE prints the value of the last KEY= line of FILE without
# its quotes (envfile allows one pair); returns 1 without such a line.
env_value() {
	local v
	[[ -f "$2" ]] || return 1
	v=$(grep -E "^$1=" -- "$2" | tail -n 1) || return 1
	[[ -n "$v" ]] || return 1
	v=${v#"$1"=}
	if [[ "$v" == \"*\" || "$v" == \'*\' ]]; then
		v=${v:1:${#v}-2}
	fi
	printf '%s' "$v"
}

# listen_port ADDR prints the port of a listen address ([host]:port); a
# loopback listener is unreachable from outside and prints nothing.
listen_port() {
	local host=${1%:*} port=${1##*:}
	if [[ "$1" != *:* ]] || ! valid_port "$port"; then
		return 1
	fi
	host=${host#[}
	host=${host%]}
	case "$host" in
	127.* | ::1 | ::ffff:127.* | localhost) return 1 ;;
	esac
	printf '%s' "$port"
}

# firewall_manager prints ufw or firewalld when one of them is active.
firewall_manager() {
	if command -v ufw >/dev/null 2>&1 && [[ "$(env_value ENABLED "$UFW_CONF_FILE")" == yes ]]; then
		printf 'ufw'
	elif command -v firewall-cmd >/dev/null 2>&1 && [[ "$(firewall-cmd --state 2>/dev/null)" == running ]]; then
		printf 'firewalld'
	fi
}

# port_listed PORT FIELD reports whether ufw's port field ("any", "22",
# "80,443", "8000:9000") covers PORT.
port_listed() {
	local item lo hi items
	if [[ "$2" == any ]]; then
		return 0
	fi
	IFS=, read -ra items <<<"$2"
	for item in "${items[@]}"; do
		lo=${item%%:*}
		hi=${item##*:}
		if [[ "$lo" =~ ^[0-9]{1,5}$ && "$hi" =~ ^[0-9]{1,5}$ ]] && ((10#$lo <= $1 && $1 <= 10#$hi)); then
			return 0
		fi
	done
	return 1
}

# ufw_allows PORT reads the "### tuple ###" comments ufw keeps in its
# rules files: an inbound allow or limit rule for TCP admits PORT. Deny
# rules ordered before it are not considered.
ufw_allows() {
	local f action proto dport rest
	if [[ "$(env_value DEFAULT_INPUT_POLICY "$UFW_DEFAULTS_FILE")" == ACCEPT ]]; then
		return 0
	fi
	for f in "${UFW_RULES_FILES[@]}"; do
		[[ -r "$f" ]] || continue
		while read -r action proto dport _ _ _ rest; do
			[[ ("$action" == allow || "$action" == limit) && ("$proto" == tcp || "$proto" == any) ]] || continue
			[[ " $rest " == *" in "* || " $rest " == *" in_"* ]] || continue
			if port_listed "$1" "$dport"; then
				return 0
			fi
		done < <(sed -n 's/^### tuple ### //p' -- "$f")
	done
	return 1
}

# firewalld_allows PORT asks the running firewalld (its default zone).
firewalld_allows() {
	if firewall-cmd --query-port="$1/tcp" >/dev/null 2>&1; then
		return 0
	fi
	case "$1" in
	80) firewall-cmd --query-service=http >/dev/null 2>&1 ;;
	443) firewall-cmd --query-service=https >/dev/null 2>&1 ;;
	*) return 1 ;;
	esac
}

firewall_allows() {
	case "$1" in
	ufw) ufw_allows "$2" ;;
	firewalld) firewalld_allows "$2" ;;
	*) return 1 ;;
	esac
}

# port_list PORT... prints "443/tcp, 80/tcp".
port_list() {
	local out="" p
	for p in "$@"; do
		out+="${out:+, }$p/tcp"
	done
	printf '%s' "$out"
}

# firewall_commands MANAGER PORT... prints the allow commands, one per
# line. firewalld gets the permanent and the runtime rule and no --reload.
firewall_commands() {
	local manager=$1 p args=""
	shift
	if [[ "$manager" == ufw ]]; then
		for p in "$@"; do
			printf 'sudo ufw allow %s/tcp\n' "$p"
		done
		return 0
	fi
	for p in "$@"; do
		args+=" --add-port=$p/tcp"
	done
	printf 'sudo firewall-cmd --permanent%s\nsudo firewall-cmd%s\n' "$args" "$args"
}

# firewall_open MANAGER PORT... runs the commands of firewall_commands.
firewall_open() {
	local manager=$1 p args=()
	shift
	if [[ "$manager" == ufw ]]; then
		for p in "$@"; do
			run_logged ufw allow "$p/tcp" || return 1
		done
		return 0
	fi
	for p in "$@"; do
		args+=("--add-port=$p/tcp")
	done
	run_logged firewall-cmd --permanent "${args[@]}" && run_logged firewall-cmd "${args[@]}"
}

# check_firewall PORT... reports the TCP ports an active ufw or firewalld
# does not allow, with the commands to allow them; with --open-firewall it
# runs them and verifies the result. It sets FIREWALL_MANAGER.
check_firewall() {
	local missing=() p line list
	FIREWALL_MANAGER=$(firewall_manager)
	if [[ -z "$FIREWALL_MANAGER" || $# -eq 0 ]]; then
		log_only "firewall: no active ufw or firewalld, or no public port"
		return 0
	fi
	for p in "$@"; do
		firewall_allows "$FIREWALL_MANAGER" "$p" || missing+=("$p")
	done
	if ((${#missing[@]} == 0)); then
		say "Firewall: $FIREWALL_MANAGER is active and allows $(port_list "$@")"
		return 0
	fi
	list=$(port_list "${missing[@]}")
	if ((OPT_OPEN_FIREWALL == 1)); then
		firewall_open "$FIREWALL_MANAGER" "${missing[@]}" ||
			die "cannot open $list in $FIREWALL_MANAGER (--open-firewall)"
		for p in "${missing[@]}"; do
			firewall_allows "$FIREWALL_MANAGER" "$p" ||
				die "$FIREWALL_MANAGER still does not allow $p/tcp after --open-firewall; allow it yourself and run this script again"
		done
		say "Firewall: $FIREWALL_MANAGER now allows $list (--open-firewall)"
		return 0
	fi
	warn "$FIREWALL_MANAGER is active and does not allow $list; this script changes the firewall only with --open-firewall. To allow the ports, run:"
	while IFS= read -r line; do
		say "  $line"
	done < <(firewall_commands "$FIREWALL_MANAGER" "${missing[@]}")
	say "  (or run this script again with --open-firewall)"
}
# ---- common end

# docker_key prints the signing key of download.docker.com (fingerprint
# 9DC858229FC7DD38854AE2D88D81803C0EBFCD88), pinned here instead of fetched.
docker_key() {
	cat <<'KEY'
-----BEGIN PGP PUBLIC KEY BLOCK-----

mQINBFit2ioBEADhWpZ8/wvZ6hUTiXOwQHXMAlaFHcPH9hAtr4F1y2+OYdbtMuth
lqqwp028AqyY+PRfVMtSYMbjuQuu5byyKR01BbqYhuS3jtqQmljZ/bJvXqnmiVXh
38UuLa+z077PxyxQhu5BbqntTPQMfiyqEiU+BKbq2WmANUKQf+1AmZY/IruOXbnq
L4C1+gJ8vfmXQt99npCaxEjaNRVYfOS8QcixNzHUYnb6emjlANyEVlZzeqo7XKl7
UrwV5inawTSzWNvtjEjj4nJL8NsLwscpLPQUhTQ+7BbQXAwAmeHCUTQIvvWXqw0N
cmhh4HgeQscQHYgOJjjDVfoY5MucvglbIgCqfzAHW9jxmRL4qbMZj+b1XoePEtht
ku4bIQN1X5P07fNWzlgaRL5Z4POXDDZTlIQ/El58j9kp4bnWRCJW0lya+f8ocodo
vZZ+Doi+fy4D5ZGrL4XEcIQP/Lv5uFyf+kQtl/94VFYVJOleAv8W92KdgDkhTcTD
G7c0tIkVEKNUq48b3aQ64NOZQW7fVjfoKwEZdOqPE72Pa45jrZzvUFxSpdiNk2tZ
XYukHjlxxEgBdC/J3cMMNRE1F4NCA3ApfV1Y7/hTeOnmDuDYwr9/obA8t016Yljj
q5rdkywPf4JF8mXUW5eCN1vAFHxeg9ZWemhBtQmGxXnw9M+z6hWwc6ahmwARAQAB
tCtEb2NrZXIgUmVsZWFzZSAoQ0UgZGViKSA8ZG9ja2VyQGRvY2tlci5jb20+iQI3
BBMBCgAhBQJYrefAAhsvBQsJCAcDBRUKCQgLBRYCAwEAAh4BAheAAAoJEI2BgDwO
v82IsskP/iQZo68flDQmNvn8X5XTd6RRaUH33kXYXquT6NkHJciS7E2gTJmqvMqd
tI4mNYHCSEYxI5qrcYV5YqX9P6+Ko+vozo4nseUQLPH/ATQ4qL0Zok+1jkag3Lgk
jonyUf9bwtWxFp05HC3GMHPhhcUSexCxQLQvnFWXD2sWLKivHp2fT8QbRGeZ+d3m
6fqcd5Fu7pxsqm0EUDK5NL+nPIgYhN+auTrhgzhK1CShfGccM/wfRlei9Utz6p9P
XRKIlWnXtT4qNGZNTN0tR+NLG/6Bqd8OYBaFAUcue/w1VW6JQ2VGYZHnZu9S8LMc
FYBa5Ig9PxwGQOgq6RDKDbV+PqTQT5EFMeR1mrjckk4DQJjbxeMZbiNMG5kGECA8
g383P3elhn03WGbEEa4MNc3Z4+7c236QI3xWJfNPdUbXRaAwhy/6rTSFbzwKB0Jm
ebwzQfwjQY6f55MiI/RqDCyuPj3r3jyVRkK86pQKBAJwFHyqj9KaKXMZjfVnowLh
9svIGfNbGHpucATqREvUHuQbNnqkCx8VVhtYkhDb9fEP2xBu5VvHbR+3nfVhMut5
G34Ct5RS7Jt6LIfFdtcn8CaSas/l1HbiGeRgc70X/9aYx/V/CEJv0lIe8gP6uDoW
FPIZ7d6vH+Vro6xuWEGiuMaiznap2KhZmpkgfupyFmplh0s6knymuQINBFit2ioB
EADneL9S9m4vhU3blaRjVUUyJ7b/qTjcSylvCH5XUE6R2k+ckEZjfAMZPLpO+/tF
M2JIJMD4SifKuS3xck9KtZGCufGmcwiLQRzeHF7vJUKrLD5RTkNi23ydvWZgPjtx
Q+DTT1Zcn7BrQFY6FgnRoUVIxwtdw1bMY/89rsFgS5wwuMESd3Q2RYgb7EOFOpnu
w6da7WakWf4IhnF5nsNYGDVaIHzpiqCl+uTbf1epCjrOlIzkZ3Z3Yk5CM/TiFzPk
z2lLz89cpD8U+NtCsfagWWfjd2U3jDapgH+7nQnCEWpROtzaKHG6lA3pXdix5zG8
eRc6/0IbUSWvfjKxLLPfNeCS2pCL3IeEI5nothEEYdQH6szpLog79xB9dVnJyKJb
VfxXnseoYqVrRz2VVbUI5Blwm6B40E3eGVfUQWiux54DspyVMMk41Mx7QJ3iynIa
1N4ZAqVMAEruyXTRTxc9XW0tYhDMA/1GYvz0EmFpm8LzTHA6sFVtPm/ZlNCX6P1X
zJwrv7DSQKD6GGlBQUX+OeEJ8tTkkf8QTJSPUdh8P8YxDFS5EOGAvhhpMBYD42kQ
pqXjEC+XcycTvGI7impgv9PDY1RCC1zkBjKPa120rNhv/hkVk/YhuGoajoHyy4h7
ZQopdcMtpN2dgmhEegny9JCSwxfQmQ0zK0g7m6SHiKMwjwARAQABiQQ+BBgBCAAJ
BQJYrdoqAhsCAikJEI2BgDwOv82IwV0gBBkBCAAGBQJYrdoqAAoJEH6gqcPyc/zY
1WAP/2wJ+R0gE6qsce3rjaIz58PJmc8goKrir5hnElWhPgbq7cYIsW5qiFyLhkdp
YcMmhD9mRiPpQn6Ya2w3e3B8zfIVKipbMBnke/ytZ9M7qHmDCcjoiSmwEXN3wKYI
mD9VHONsl/CG1rU9Isw1jtB5g1YxuBA7M/m36XN6x2u+NtNMDB9P56yc4gfsZVES
KA9v+yY2/l45L8d/WUkUi0YXomn6hyBGI7JrBLq0CX37GEYP6O9rrKipfz73XfO7
JIGzOKZlljb/D9RX/g7nRbCn+3EtH7xnk+TK/50euEKw8SMUg147sJTcpQmv6UzZ
cM4JgL0HbHVCojV4C/plELwMddALOFeYQzTif6sMRPf+3DSj8frbInjChC3yOLy0
6br92KFom17EIj2CAcoeq7UPhi2oouYBwPxh5ytdehJkoo+sN7RIWua6P2WSmon5
U888cSylXC0+ADFdgLX9K2zrDVYUG1vo8CX0vzxFBaHwN6Px26fhIT1/hYUHQR1z
VfNDcyQmXqkOnZvvoMfz/Q0s9BhFJ/zU6AgQbIZE/hm1spsfgvtsD1frZfygXJ9f
irP+MSAI80xHSf91qSRZOj4Pl3ZJNbq4yYxv0b1pkMqeGdjdCYhLU+LZ4wbQmpCk
SVe2prlLureigXtmZfkqevRz7FrIZiu9ky8wnCAPwC7/zmS18rgP/17bOtL4/iIz
QhxAAoAMWVrGyJivSkjhSGx1uCojsWfsTAm11P7jsruIL61ZzMUVE2aM3Pmj5G+W
9AcZ58Em+1WsVnAXdUR//bMmhyr8wL/G1YO1V3JEJTRdxsSxdYa4deGBBY/Adpsw
24jxhOJR+lsJpqIUeb999+R8euDhRHG9eFO7DRu6weatUJ6suupoDTRWtr/4yGqe
dKxV3qQhNLSnaAzqW/1nA3iUB4k7kCaKZxhdhDbClf9P37qaRW467BLCVO/coL3y
Vm50dwdrNtKpMBh3ZpbB1uJvgi9mXtyBOMJ3v8RZeDzFiG8HdCtg9RvIt/AIFoHR
H3S+U79NT6i0KPzLImDfs8T7RlpyuMc4Ufs8ggyg9v3Ae6cN3eQyxcK3w0cbBwsh
/nQNfsA6uu+9H7NhbehBMhYnpNZyrHzCmzyXkauwRAqoCbGCNykTRwsur9gS41TQ
M8ssD1jFheOJf3hODnkKU+HKjvMROl1DK7zdmLdNzA1cvtZH/nCC9KPj1z8QC47S
xx+dTZSx4ONAhwbS/LN3PoKtn8LPjY9NP9uDWI+TWYquS2U+KHDrBDlsgozDbs/O
jCxcpDzNmXpWQHEtHU7649OXHP7UeNST1mCUCH5qdank0V1iejF6/CfTFU4MfcrG
YT90qFF93M3v01BbxP+EIY2/9tiIPbrd
=0YYh
-----END PGP PUBLIC KEY BLOCK-----
KEY
}

# ---- node installer

INSTALL_LOG="/var/log/halvo-node-install.log"
APT_KEYRINGS_DIR="/etc/apt/keyrings"
DOCKER_KEY_FILE="$APT_KEYRINGS_DIR/docker.asc"
DOCKER_DAEMON_JSON="/etc/docker/daemon.json"
SNAP_DOCKER="/snap/bin/docker"
# Before TASK-0186 node.sh trusted a pinned panel certificate through this
# directory and SSL_CERT_DIR in halvod.env; halvod now pins it itself
# (/var/lib/halvod/panel.pem), and cleanup_panel_trust removes the old
# setting once halvod holds the pin.
PANEL_TRUST_DIR="/etc/halvo/panel-trust"
SYSTEM_CERT_DIR="/etc/ssl/certs"
HALVOD_BIN="/usr/bin/halvod"
# halvod's own state root (SPEC-0012 D53: 0700 root, separate from the
# panel's /var/lib/halvo, so panel and node can share a host).
DAEMON_STATE_DIR="/var/lib/halvod"
DEFAULT_SERVERS_DIR="$DAEMON_STATE_DIR/servers"

OPT_PANEL=""
OPT_TOKEN=""
OPT_TOKEN_FILE=""
TTY_DEVICE="/dev/tty"
# The update directory of halvod (--update-dir default, the state root) and
# its index state (D38(8)).
DAEMON_UPDATE_DIR="$DAEMON_STATE_DIR"
INDEX_STATE="$DAEMON_UPDATE_DIR/update-index-state.json"
OPT_FINGERPRINT=""
OPT_LOCAL=0
OPT_RELEASE_URL=$DEFAULT_RELEASE_URL
OPT_CHANNEL=$DEFAULT_CHANNEL
OPT_VERSION=""
OPT_SELF_UPDATE=""
OPT_SERVERS_DIR=$DEFAULT_SERVERS_DIR
# Data-path TLS (SPEC-0012 D52): files, an ACME domain, or (neither) a
# self-signed certificate for the public host in DAEMON_TLS_DIR.
OPT_TLS_CERT=""
OPT_TLS_KEY=""
OPT_TLS_ACME_DOMAIN=""
OPT_PUBLIC_HOST=""
DAEMON_TLS_DIR="/etc/halvo/halvod-tls"
PACKAGE_INSTALLED=0
# The rootless Docker (--docker-mode rootless): its user, that user's home with
# the images, and the marker that this script set it up.
OPT_DOCKER_MODE=""
ROOTLESS_USER="halvo-docker"
ROOTLESS_HOME="/var/lib/halvo-docker"
ROOTLESS_UID=""
ROOTLESS_MARKER="$DAEMON_STATE_DIR/.docker-rootless-by-halvo"
ROOTLESS_PACKAGES=(docker-ce-rootless-extras uidmap slirp4netns dbus-user-session)
# The services of a Docker that runs as root.
ROOT_RUNTIME_UNITS=(docker.service docker.socket containerd.service)
SYSTEMD_UNIT_DIR="/etc/systemd/system"
MODULES_LOAD_DIR="/etc/modules-load.d"
SUBUID_FILE="/etc/subuid"
SUBGID_FILE="/etc/subgid"

usage() {
	cat <<'EOF'
Halvo node installer: installs Docker (only if absent) and the signed
halvod package and enrolls this server with the panel.

  curl -fsSL https://get.halvo.dev/node.sh | sudo bash -s -- --panel <url> [--fingerprint <sha256>] [options]

The script asks for the one-time enrollment token on the terminal (not
shown); the panel's node page shows the token and the full command.

Options:
  --panel URL            panel address, https://host[:port] (required)
  --fingerprint SHA256   pin the panel's self-signed certificate; halvod then trusts exactly
                         that certificate (the node page shows it in the command)
  --token-file FILE      file (mode 0600) with the one-time enrollment token from the panel
                         (1 h, single use) instead of the terminal prompt
  --token TOKEN          the token on the command line (visible to other users in ps; prefer
                         the prompt or --token-file)
  --local                the panel runs on this server: skip the reachability check over the public address
  --servers-dir DIR      server data directory (default /var/lib/halvod/servers)
  --tls-cert FILE        data-path TLS certificate (PEM, with --tls-key)
  --tls-key FILE         its private key
  --tls-acme-domain NAME obtain the data-path certificate for NAME from Let's Encrypt;
                         halvod then listens on port 443 (TLS-ALPN-01)
  --public-host HOST     the node's public IP address or DNS name: the name of the
                         self-signed data-path certificate made without the TLS options
                         (default: the first address of `hostname -I`)
  --open-firewall        allow the data-path and SFTP ports in an active ufw or firewalld;
                         without it the script only prints the commands
  --docker-mode root|rootless
                         rootless runs Docker as the user halvo-docker instead of root; only on a
                         server without Docker (default root; differences:
                         docs/operator/rootless.md). A re-run keeps the mode of the node
  --release-url URL      download host (default the Halvo download host)
  --channel stable|beta  release channel (default stable)
  --version VERSION      install this version instead of the channel's latest
  --self-update enabled|disabled
                         allow node updates from the panel (default enabled on install;
                         on re-run keep the existing setting unless this option is given;
                         an explicit option always restarts halvod)
  --verify-sigstore      also check the package's Sigstore provenance (needs cosign)
  --help                 show this help

An existing Docker installation and its /etc/docker/daemon.json are never
changed. Re-running the script is safe; an enrolled node stays enrolled, and
an existing TLS setting in /etc/halvo/halvod.env is kept.
EOF
}

parse_args() {
	while (($# > 0)); do
		case "$1" in
		--help | -h)
			usage
			exit 0
			;;
		--local)
			OPT_LOCAL=1
			shift
			;;
		--verify-sigstore)
			OPT_VERIFY_SIGSTORE=1
			shift
			;;
		--open-firewall)
			OPT_OPEN_FIREWALL=1
			shift
			;;
		--panel | --token | --token-file | --fingerprint | --servers-dir | --release-url | --channel | --version | --self-update | \
			--tls-cert | --tls-key | --tls-acme-domain | --public-host | --docker-mode)
			(($# >= 2)) || die "$1 needs a value"
			case "$1" in
			--panel) OPT_PANEL=${2%/} ;;
			--token) OPT_TOKEN=$2 ;;
			--token-file) OPT_TOKEN_FILE=$2 ;;
			--fingerprint) OPT_FINGERPRINT=$2 ;;
			--servers-dir) OPT_SERVERS_DIR=${2%/} ;;
			--release-url) OPT_RELEASE_URL=$2 ;;
			--channel) OPT_CHANNEL=$2 ;;
			--version) OPT_VERSION=$2 ;;
			--self-update)
				[[ "$2" == enabled || "$2" == disabled ]] || die "--self-update must be enabled or disabled"
				OPT_SELF_UPDATE=$2
				;;
			--tls-cert) OPT_TLS_CERT=$2 ;;
			--tls-key) OPT_TLS_KEY=$2 ;;
			--tls-acme-domain) OPT_TLS_ACME_DOMAIN=$2 ;;
			--public-host) OPT_PUBLIC_HOST=$2 ;;
			--docker-mode)
				[[ "$2" == root || "$2" == rootless ]] || die "--docker-mode must be root or rootless"
				OPT_DOCKER_MODE=$2
				;;
			esac
			shift 2
			;;
		*) die "unknown option '$1' (see --help)" ;;
		esac
	done
	[[ -n "$OPT_PANEL" ]] || die "--panel is required (the panel shows the full command on the node page)"
	[[ "$OPT_PANEL" =~ ^https://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$ ||
		"$OPT_PANEL" =~ ^https://\[[0-9A-Fa-f:]+\](:[0-9]{1,5})?$ ]] ||
		die "--panel must be https://host[:port] without a path"
	[[ -z "$OPT_TOKEN" || -z "$OPT_TOKEN_FILE" ]] || die "--token and --token-file exclude each other"
	if [[ -n "$OPT_TOKEN_FILE" ]]; then
		OPT_TOKEN=$(read_token_file "$OPT_TOKEN_FILE")
	elif [[ -n "$OPT_TOKEN" ]]; then
		warn "--token is visible to other users of this server while the script runs; prefer --token-file"
	elif [[ -z "$(enrolled_marker)" ]]; then
		OPT_TOKEN=$(prompt_token)
	fi
	[[ -n "$OPT_TOKEN" || -n "$(enrolled_marker)" ]] || die "an enrollment token is required for a new node (--token-file FILE)"
	[[ -z "$OPT_TOKEN" || "$OPT_TOKEN" =~ ^[!-~]{16,4096}$ ]] || die "the enrollment token is not valid"
	if [[ -n "$OPT_FINGERPRINT" ]]; then
		OPT_FINGERPRINT=$(normalize_fingerprint "$OPT_FINGERPRINT") ||
			die "--fingerprint must be a SHA-256 fingerprint (64 hex digits, colons allowed)"
	fi
	[[ "$OPT_SERVERS_DIR" =~ ^/[A-Za-z0-9._/-]+$ && "$OPT_SERVERS_DIR" != *..* ]] ||
		die "--servers-dir must be an absolute path"
	valid_https_url "$OPT_RELEASE_URL" || die "--release-url must be an https URL"
	valid_channel "$OPT_CHANNEL" || die "--channel must be stable or beta"
	[[ -z "$OPT_VERSION" ]] || valid_version "$OPT_VERSION" || die "--version must be a release version such as 1.2.3"
	check_tls_options
	return 0
}

# check_tls_options validates the data-path TLS options (D52): files or an
# ACME domain, never both.
check_tls_options() {
	local f
	[[ -z "$OPT_TLS_CERT" && -z "$OPT_TLS_KEY" ]] || [[ -n "$OPT_TLS_CERT" && -n "$OPT_TLS_KEY" ]] ||
		die "--tls-cert and --tls-key go together"
	[[ -z "$OPT_TLS_ACME_DOMAIN" || -z "$OPT_TLS_CERT" ]] ||
		die "--tls-acme-domain and --tls-cert/--tls-key exclude each other"
	for f in "$OPT_TLS_CERT" "$OPT_TLS_KEY"; do
		[[ -n "$f" ]] || continue
		[[ "$f" =~ ^/[A-Za-z0-9._/-]+$ && "$f" != *..* ]] || die "--tls-cert and --tls-key must be absolute paths"
		[[ -f "$f" ]] || die "$f does not exist or is not a file"
	done
	if [[ -n "$OPT_TLS_ACME_DOMAIN" ]]; then
		OPT_TLS_ACME_DOMAIN=$(lower_host "$OPT_TLS_ACME_DOMAIN")
		valid_dns_name "$OPT_TLS_ACME_DOMAIN" ||
			die "--tls-acme-domain must be a DNS name such as node1.example.com (no IP address, wildcard or port)"
	fi
	if [[ -n "$OPT_PUBLIC_HOST" ]]; then
		OPT_PUBLIC_HOST=$(lower_host "$OPT_PUBLIC_HOST")
		OPT_PUBLIC_HOST=${OPT_PUBLIC_HOST#[}
		OPT_PUBLIC_HOST=${OPT_PUBLIC_HOST%]}
		valid_ipv4 "$OPT_PUBLIC_HOST" || valid_ipv6 "$OPT_PUBLIC_HOST" || valid_dns_name "$OPT_PUBLIC_HOST" ||
			die "--public-host must be an IP address or a DNS name"
	fi
	# The ACME certificate names exactly the ACME domain (D52, D38(12)).
	[[ -z "$OPT_TLS_ACME_DOMAIN" || -z "$OPT_PUBLIC_HOST" || "$OPT_PUBLIC_HOST" == "$OPT_TLS_ACME_DOMAIN" ]] ||
		die "--public-host $OPT_PUBLIC_HOST differs from --tls-acme-domain $OPT_TLS_ACME_DOMAIN: the ACME certificate names only that domain, so browsers must use it (leave --public-host out)"
	return 0
}

# check_tls_files checks --tls-cert/--tls-key before anything changes (review
# L1): a readable PEM certificate, an unencrypted PEM key that belongs to it,
# and, with --public-host, a certificate that names that host. A broken pair
# would make halvod restart-loop. Runs after ensure_base_tools (openssl).
# The key reaches openssl only as a path.
check_tls_files() {
	local cert=$OPT_TLS_CERT key=$OPT_TLS_KEY a b
	[[ -n "$cert" ]] || return 0
	[[ -r "$cert" && -r "$key" ]] || die "--tls-cert and --tls-key must be readable by root"
	a=$(openssl x509 -in "$cert" -noout -pubkey 2>>"$LOG_FILE") ||
		die "--tls-cert $cert is not a PEM certificate"
	b=$(openssl pkey -in "$key" -passin pass: -pubout 2>>"$LOG_FILE") ||
		die "--tls-key $key is not an unencrypted PEM private key (halvod cannot ask for a passphrase)"
	[[ "$a" == "$b" ]] || die "--tls-key $key does not belong to --tls-cert $cert"
	if [[ "$(stat -c '%a' -- "$key")" =~ [1-7]$|[1-7].$ ]]; then
		warn "--tls-key $key is readable by group or others; chmod 0600 it"
	fi
	if [[ -n "$OPT_PUBLIC_HOST" ]] && ! cert_names "$cert" "$OPT_PUBLIC_HOST"; then
		warn "--tls-cert $cert does not name --public-host $OPT_PUBLIC_HOST; browsers that reach the node by that host will refuse it"
	fi
	return 0
}

# cert_names CERT HOST reports whether CERT is valid for HOST (IP or name).
cert_names() {
	if valid_ipv4 "$2" || valid_ipv6 "$2"; then
		openssl x509 -in "$1" -noout -checkip "$2" 2>/dev/null | grep -q 'does match'
	else
		openssl x509 -in "$1" -noout -checkhost "$2" 2>/dev/null | grep -q 'does match'
	fi
}

# lower_host prints a host name in lower case without a trailing dot.
lower_host() {
	printf '%s' "${1%.}" | tr '[:upper:]' '[:lower:]'
}

valid_ipv4() {
	[[ "$1" =~ ^(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])(\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])){3}$ ]]
}

valid_ipv6() {
	[[ "$1" == *:* && "$1" =~ ^[0-9a-f:]{2,39}$ && "$1" != *:::* ]]
}

# valid_dns_name: a lower-case name of at least two labels whose last
# label is not numeric (so no IPv4 address, valid or not).
valid_dns_name() {
	((${#1} <= 253)) && [[ ! "${1##*.}" =~ ^[0-9]+$ ]] &&
		[[ "$1" =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]]
}

# read_token_file prints the token from FILE: a regular file, not a
# symbolic link, readable by its owner only, at most 4 KiB; first line.
read_token_file() {
	local f=$1 t
	[[ "$f" == /* ]] || f="$PWD/$f"
	[[ -f "$f" && ! -L "$f" ]] || die "--token-file $1 is not a regular file"
	[[ "$(stat -c '%a' -- "$f")" =~ ^[0-7]00$ ]] || die "--token-file $1 must not be readable by group or others (chmod 0600)"
	(($(wc -c <"$f") <= 4096)) || die "--token-file $1 is larger than 4 KiB"
	t=$(head -n 1 -- "$f")
	printf '%s' "${t%$'\r'}"
}

# prompt_token asks for the token on the terminal (not echoed); the script
# itself arrives on standard input when piped from curl.
prompt_token() {
	local t
	if ! { exec 3<"$TTY_DEVICE"; } 2>/dev/null; then
		die "an enrollment token is required for a new node: pass --token-file FILE (no terminal to ask on)"
	fi
	printf 'Enrollment token (from the panel, not shown): ' >&2
	IFS= read -rs t <&3 || t=""
	printf '\n' >&2
	exec 3<&-
	printf '%s' "$t"
}

normalize_fingerprint() {
	local f
	f=$(printf '%s' "$1" | tr -d ':' | tr 'a-f' 'A-F')
	[[ "$f" =~ ^[0-9A-F]{64}$ ]] || return 1
	printf '%s' "$f"
}

# enrolled_marker prints the enrollment state file when halvod is enrolled.
enrolled_marker() {
	if [[ -f "$DAEMON_STATE_DIR/node.json" && -f "$DAEMON_STATE_DIR/node.key" ]]; then
		printf '%s' "$DAEMON_STATE_DIR/node.json"
	fi
}

# check_docker_snap refuses Docker from snap (D-SYS-14): its confinement
# breaks Halvo's mounts and quotas.
check_docker_snap() {
	if [[ -e "$SNAP_DOCKER" ]] || { command -v snap >/dev/null 2>&1 && snap list docker >/dev/null 2>&1; }; then
		die "Docker from snap is not supported. Fix: sudo snap remove --purge docker, then run this command again (Halvo installs Docker CE)"
	fi
}

docker_present() {
	command -v dockerd >/dev/null 2>&1 || command -v docker >/dev/null 2>&1 || pkg_installed docker-ce || pkg_installed docker.io
}

# check_docker_mode settles --docker-mode before anything is changed. The mode
# of a node never changes: its servers' files belong to the user IDs of one
# Docker. A rootless Docker is set up only by this script, never beside another
# Docker and never on top of one.
check_docker_mode() {
	local env="$ETC_DIR/halvod.env" mode=""
	if [[ -e "$env" ]]; then
		mode=$(env_value HALVOD_DOCKER_MODE "$env") || mode=root
	elif [[ -n "$(enrolled_marker)" ]]; then
		mode=root
	fi
	if [[ -n "$mode" && -n "$OPT_DOCKER_MODE" && "$mode" != "$OPT_DOCKER_MODE" ]]; then
		die "this node is set up with --docker-mode $mode, which cannot be changed. For a node with --docker-mode $OPT_DOCKER_MODE use a new server"
	fi
	OPT_DOCKER_MODE=${mode:-${OPT_DOCKER_MODE:-root}}
	[[ "$OPT_DOCKER_MODE" == rootless ]] || return 0
	check_root_runtime
	# The user gets rights and a home that the images go to: never one that
	# somebody else made, whose password, keys or files would stay.
	[[ ! -e "$ROOTLESS_MARKER" ]] || return 0
	if getent passwd "$ROOTLESS_USER" >/dev/null || getent group "$ROOTLESS_USER" >/dev/null; then
		die "the user or group $ROOTLESS_USER exists already, but this script did not create it. Remove it (userdel $ROOTLESS_USER), or use a new server"
	fi
	if [[ -e "$ROOTLESS_HOME" || -L "$ROOTLESS_HOME" ]]; then
		die "$ROOTLESS_HOME exists already, but this script did not create it. Remove or rename it, or use a new server"
	fi
}

# check_root_runtime refuses a Docker or containerd of somebody else, because
# the rootless mode takes their services away. What belongs to an earlier run
# of this script is masked.
check_root_runtime() {
	local unit state found="" advice="Use a new server, or run this command without --docker-mode rootless"
	for unit in "${ROOT_RUNTIME_UNITS[@]}"; do
		state=$(systemctl is-active "$unit" 2>/dev/null) || true
		[[ "$state" != active && "$state" != activating && "$state" != reloading ]] ||
			die "--docker-mode rootless needs a server without Docker and containerd, and $unit runs here. $advice"
	done
	if docker_present; then
		found=Docker
	elif command -v containerd >/dev/null 2>&1 || pkg_installed containerd.io || pkg_installed containerd; then
		found=containerd
	fi
	[[ -n "$found" ]] || return 0
	[[ -e "$ROOTLESS_MARKER" ]] ||
		die "--docker-mode rootless needs a server without Docker and containerd, and $found is installed here. $advice"
	for unit in "${ROOT_RUNTIME_UNITS[@]}"; do
		state=$(systemctl is-enabled "$unit" 2>/dev/null) || true
		[[ "$state" == masked ]] ||
			die "$found was installed or enabled here after an earlier run with --docker-mode rootless: $unit is not masked. If nothing else uses it: sudo systemctl mask --now ${ROOT_RUNTIME_UNITS[*]}, then run this command again"
	done
}

# taken_ids prints the users and groups of this server and the entries of FILES
# as name:first:count.
taken_ids() {
	getent passwd | awk -F: '{ print $1 ":" $3 ":1"; print $1 ":" $4 ":1" }' || return 1
	getent group | awk -F: '{ print $1 ":" $3 ":1" }' || return 1
	cat -- "$@" 2>/dev/null || true
}

# free_subid_range prints the first ID of a range of 65536 subordinate IDs that
# is free in standard input, the output of taken_ids.
free_subid_range() {
	awk -F: '
		BEGIN { next_id = 100000 }
		$2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ && $2 + $3 > next_id { next_id = $2 + $3 }
		END {
			next_id = int((next_id + 65535) / 65536) * 65536
			if (next_id + 65536 > 2147483647) exit 1
			printf "%d", next_id
		}'
}

# subid_ranges FILE counts the ranges of the rootless Docker's user in FILE.
subid_ranges() {
	awk -F: -v user="$ROOTLESS_USER" '$1 == user { n++ } END { print n + 0 }' "$1" 2>/dev/null || printf 0
}

# create_rootless_user creates the user that Docker runs as, with one range of
# subordinate IDs, which become the users in the containers.
create_rootless_user() {
	local first
	# Before Docker, so that a run that fails in between can be repeated.
	: >"$ROOTLESS_MARKER" || die "cannot record the rootless Docker"
	if ! getent passwd "$ROOTLESS_USER" >/dev/null; then
		run_logged useradd --system --user-group --create-home --home-dir "$ROOTLESS_HOME" --shell /usr/sbin/nologin -- "$ROOTLESS_USER" ||
			die "cannot create the user $ROOTLESS_USER"
		say "Created the user $ROOTLESS_USER for Docker"
	fi
	ROOTLESS_UID=$(getent passwd "$ROOTLESS_USER" | cut -d: -f3) || die "cannot read the user $ROOTLESS_USER"
	[[ "$ROOTLESS_UID" =~ ^[1-9][0-9]*$ ]] || die "the user $ROOTLESS_USER must not be root"
	run_logged chmod 0700 -- "$ROOTLESS_HOME" || die "cannot protect $ROOTLESS_HOME"
	if [[ "$(subid_ranges "$SUBUID_FILE")" == 0 && "$(subid_ranges "$SUBGID_FILE")" == 0 ]]; then
		first=$(taken_ids "$SUBUID_FILE" "$SUBGID_FILE" | free_subid_range) || die "no free range of 65536 IDs beside the users, the groups, $SUBUID_FILE and $SUBGID_FILE"
		run_logged usermod --add-subuids "$first-$((first + 65535))" --add-subgids "$first-$((first + 65535))" -- "$ROOTLESS_USER" ||
			die "cannot give $ROOTLESS_USER a range of IDs"
	fi
	[[ "$(subid_ranges "$SUBUID_FILE")" == 1 && "$(subid_ranges "$SUBGID_FILE")" == 1 ]] ||
		die "$ROOTLESS_USER needs exactly one range in $SUBUID_FILE and in $SUBGID_FILE"
}

# mask_root_docker keeps the Docker that runs as root from starting with its
# package. None runs now, see check_root_runtime.
mask_root_docker() {
	run_logged systemctl mask "${ROOT_RUNTIME_UNITS[@]}" ||
		die "cannot mask the services of the Docker that runs as root"
}

# as_rootless runs a command as the user of the rootless Docker. Root never
# writes below that user's home.
as_rootless() {
	runuser -u "$ROOTLESS_USER" -- env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME="$ROOTLESS_HOME" \
		XDG_RUNTIME_DIR="/run/user/$ROOTLESS_UID" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$ROOTLESS_UID/bus" "$@"
}

# write_unit TARGET installs standard input as a file of systemd.
write_unit() {
	cat >"$WORK/unit"
	ensure_dir "$(dirname -- "$1")" 0755
	[[ ! -L "$1" ]] || die "refusing the symbolic link $1"
	install -m 0644 -o root -g root -- "$WORK/unit" "$1"
}

# setup_rootless_docker starts Docker as the user halvo-docker, also after a
# restart of the server, and makes halvod wait for it.
setup_rootless_docker() {
	local module
	say "Setting up Docker as the user $ROOTLESS_USER"
	# The firewall of the containers' network, and the filter for its bridge,
	# without which Docker does not start when the userland proxy is off. A user
	# without rights cannot load a module.
	write_unit "$MODULES_LOAD_DIR/halvo-rootless.conf" <<<$'nf_tables\nbr_netfilter'
	for module in nf_tables br_netfilter; do
		run_logged modprobe "$module" || warn "cannot load the kernel module $module"
	done
	# Without the controllers the limits of servers would have no effect.
	write_unit "$SYSTEMD_UNIT_DIR/user@$ROOTLESS_UID.service.d/halvo.conf" <<'EOF'
# The Halvo node installer: controllers for the limits of servers.
[Service]
Delegate=cpu cpuset io memory pids
EOF
	write_unit "$SYSTEMD_UNIT_DIR/halvod.service.d/halvo-rootless.conf" <<EOF
# The Halvo node installer: Docker runs as the user $ROOTLESS_USER.
[Unit]
After=user@$ROOTLESS_UID.service
Wants=user@$ROOTLESS_UID.service
EOF
	run_logged systemctl daemon-reload || die "systemctl daemon-reload failed"
	run_logged loginctl enable-linger "$ROOTLESS_USER" || die "cannot start Docker with the server (loginctl enable-linger)"
	run_logged systemctl start "user@$ROOTLESS_UID.service" || die "cannot start the services of $ROOTLESS_USER"
	# Without the userland proxy servers see the addresses of the players. The
	# drivers are the ones halvod accepts.
	run_logged as_rootless sh -eu <<'SCRIPT' || die "cannot write the settings of Docker"
umask 077
mkdir -p "$HOME/.config/docker" "$HOME/.config/systemd/user/docker.service.d"
[ -e "$HOME/.config/docker/daemon.json" ] || printf '{\n  "userland-proxy": false\n}\n' >"$HOME/.config/docker/daemon.json"
cat >"$HOME/.config/systemd/user/docker.service.d/halvo.conf" <<'EOF'
# The Halvo node installer: the network drivers that halvod accepts.
[Service]
Environment=DOCKERD_ROOTLESS_ROOTLESSKIT_NET=slirp4netns DOCKERD_ROOTLESS_ROOTLESSKIT_PORT_DRIVER=builtin
EOF
SCRIPT
	run_logged as_rootless dockerd-rootless-setuptool.sh install ||
		die "Docker cannot run as $ROOTLESS_USER on this server; $LOG_FILE says why. Correct it and run this command again"
}

all_installed() {
	local p
	for p in "$@"; do
		pkg_installed "$p" || return 1
	done
}

# install_docker installs Docker CE and the verified daemon together only
# if no Docker is present (D22). It returns 1 when Docker was already there.
install_docker() {
	local distro=$OS_ID
	local packages=(docker-ce docker-ce-cli containerd.io) install_daemon=0 apt_rc=0
	if [[ "$OPT_DOCKER_MODE" == rootless ]]; then
		packages+=("${ROOTLESS_PACKAGES[@]}")
		mask_root_docker
	fi
	if { [[ "$OPT_DOCKER_MODE" == root ]] && docker_present; } || { [[ "$OPT_DOCKER_MODE" == rootless ]] && all_installed "${packages[@]}"; }; then
		say "Docker is installed already; it is not changed"
		return 1
	fi
	say "Installing Docker CE from download.docker.com"
	mkdir -p -- "$APT_KEYRINGS_DIR"
	chmod 0755 -- "$APT_KEYRINGS_DIR"
	docker_key >"$WORK/docker.asc"
	install -m 0644 -o root -g root -- "$WORK/docker.asc" "$DOCKER_KEY_FILE"
	cat >"$WORK/docker.sources" <<EOF
# Docker CE repository, added by the Halvo node installer.
Types: deb
URIs: https://download.docker.com/linux/$distro
Suites: $OS_CODENAME
Components: stable
Architectures: $ARCH
Signed-By: $DOCKER_KEY_FILE
EOF
	install -m 0644 -o root -g root -- "$WORK/docker.sources" "$APT_SOURCES_DIR/docker.sources"
	apt_update
	if ! package_current halvod; then
		check_index_fresh
		packages+=("$REL_DEB")
		install_daemon=1
		say "Installing the verified halvod $REL_VERSION with Docker CE"
	fi
	try_apt_install "${packages[@]}" || apt_rc=$?
	# APT may have installed Docker before halvod's postinst failed. Keep
	# that provenance so a retry still applies the fresh-Docker security
	# settings instead of treating our partial install as an existing one.
	if [[ "$OPT_DOCKER_MODE" == root ]] && docker_present; then
		: >"$DAEMON_STATE_DIR/.docker-installed-by-halvo" || die "cannot record the fresh Docker installation"
	fi
	((apt_rc == 0)) || die "installing ${packages[*]} failed"
	if ((install_daemon == 1)); then
		PACKAGE_INSTALLED=1
	fi
	return 0
}

# setup_fresh_docker checks the settings of a Docker this script installed
# and restores missing defaults (SPEC-0004 § Behavior 14.1).
setup_fresh_docker() {
	local configured="$DAEMON_STATE_DIR/.docker-configured-by-halvo" before="" after
	if [[ ! -e "$DAEMON_STATE_DIR/.docker-installed-by-halvo" && ! -e "$configured" ]]; then
		return 0
	fi
	if [[ -f "$configured" && ! -s "$configured" ]]; then
		before=$(stat -c '%d:%i' -- "$DOCKER_DAEMON_JSON" 2>/dev/null) || before=""
	fi
	# Preserve provenance and require a restart on retry if interrupted between
	# the atomic config replacement and a successful Docker restart.
	if [[ -e "$configured" ]]; then
		printf 'pending\n' >"$configured" || die "cannot record pending Docker configuration"
	fi
	run_logged "$HALVOD_BIN" setup-docker --fresh-install --config="$DOCKER_DAEMON_JSON" || die "halvod setup-docker failed"
	after=$(stat -c '%d:%i' -- "$DOCKER_DAEMON_JSON") || die "cannot inspect Docker configuration"
	if [[ "$before" != "$after" ]]; then
		say "Applying Halvo's Docker settings ($DOCKER_DAEMON_JSON)"
		run_logged systemctl restart docker.service || die "cannot restart Docker"
	fi
	: >"$configured" || die "cannot record Docker configuration"
}

# panel_host_port prints host and port of --panel.
panel_authority() {
	local a=${OPT_PANEL#https://}
	printf '%s' "$a"
}

# check_panel checks the fingerprint (--fingerprint) and that the panel
# answers (skipped with --local, D22). The pinned certificate stays in
# $WORK; halvod enroll --fingerprint checks and stores it itself.
check_panel() {
	local authority host port connect fp pinned=""
	authority=$(panel_authority)
	if [[ "$authority" == \[* ]]; then
		host=${authority%%]*}
		host=${host#[}
		port=${authority#*]}
		port=${port#:}
	else
		host=${authority%%:*}
		port=${authority#"$host"}
		port=${port#:}
	fi
	port=${port:-443}
	if [[ -n "$OPT_FINGERPRINT" ]]; then
		connect="$host:$port"
		[[ "$host" != *:* ]] || connect="[$host]:$port"
		((OPT_LOCAL == 0)) || connect="127.0.0.1:$port"
		openssl s_client -connect "$connect" -servername "$host" </dev/null 2>>"$LOG_FILE" |
			openssl x509 -outform PEM >"$WORK/panel.pem" 2>>"$LOG_FILE" ||
			die "cannot read the panel's certificate from $connect"
		fp=$(openssl x509 -in "$WORK/panel.pem" -outform DER | sha256sum | awk '{ print $1 }' | tr 'a-f' 'A-F')
		[[ "$fp" == "$OPT_FINGERPRINT" ]] ||
			die "the panel's certificate fingerprint does not match --fingerprint; nothing was changed. Check the address and the fingerprint the panel's node page shows"
		say "The panel's certificate matches the pinned fingerprint"
		pinned="$WORK/panel.pem"
	fi
	if ((OPT_LOCAL == 1)); then
		say "Skipping the panel reachability check (--local)"
		return 0
	fi
	if curl -fsS --max-time 10 -o /dev/null --url "$OPT_PANEL/health/live" 2>>"$LOG_FILE"; then
		:
	elif [[ -n "$pinned" ]]; then
		curl -fsS --max-time 10 -o /dev/null --cacert "$pinned" --url "$OPT_PANEL/health/live" 2>>"$LOG_FILE" ||
			die "the panel at $OPT_PANEL does not answer (checked $OPT_PANEL/health/live)"
	else
		die "the panel at $OPT_PANEL does not answer or its certificate is not trusted; check the address and the firewall, or pass --fingerprint for a self-signed certificate (the panel's node page shows the command with it)"
	fi
	say "The panel answers at $OPT_PANEL"
}

# write_daemon_env writes /etc/halvo/halvod.env before the package is
# installed (D42: only if missing, never overwritten): the release source
# (never the channel, D49(2)), the non-default paths and the data-path TLS
# setting (D52). An existing file gets a missing TLS setting and, only with
# --self-update, the explicitly requested self-update setting (TASK-0347).
write_daemon_env() {
	local env="$ETC_DIR/halvod.env"
	ensure_dir "$ETC_DIR" 0755
	[[ ! -L "$env" ]] || die "refusing the symbolic link $env"
	if [[ -e "$env" ]] && tls_configured "$env"; then
		: >"$WORK/halvod-tls.env"
	else
		daemon_tls_env "$env" >"$WORK/halvod-tls.env"
	fi
	{
		printf '# Halvo Daemon settings (SPEC-0012 D42, SPEC-0014 D52), kept on re-run\n'
		printf '# except explicit --self-update. Every halvod flag has a HALVOD_<FLAG>\n'
		printf '# form; secrets do not belong here (use credential files).\n'
		printf 'HALVOD_RELEASE_URL=%s\n' "$OPT_RELEASE_URL"
		[[ "$OPT_SERVERS_DIR" == "$DEFAULT_SERVERS_DIR" ]] || printf 'HALVOD_SERVERS_DIR=%s\n' "$OPT_SERVERS_DIR"
		if [[ "$OPT_DOCKER_MODE" == rootless ]]; then
			printf 'HALVOD_DOCKER_MODE=rootless\n'
			printf 'HALVOD_DOCKER_HOST=unix:///run/user/%s/docker.sock\n' "$ROOTLESS_UID"
		fi
		cat -- "$WORK/halvod-tls.env"
		printf 'HALVOD_SELF_UPDATE=%s\n' "${OPT_SELF_UPDATE:-enabled}"
	} >"$WORK/halvod.env"
	if write_once "$env" 0600 "$WORK/halvod.env"; then
		say "Created $env"
	else
		say "Kept the existing $env"
		if [[ -n "$OPT_SELF_UPDATE" ]]; then
			set_daemon_self_update "$env"
		fi
		if [[ -s "$WORK/halvod-tls.env" ]]; then
			append_env "$env" "$WORK/halvod-tls.env"
			say "Added the data-path TLS setting to $env"
		elif [[ -n "$OPT_TLS_CERT$OPT_TLS_ACME_DOMAIN" ]]; then
			warn "$env has a TLS setting already; it is kept and --tls-cert/--tls-key/--tls-acme-domain are not applied"
		elif [[ -n "$OPT_PUBLIC_HOST" ]]; then
			if grep -qx "HALVOD_TLS_CERT=$DAEMON_TLS_DIR/halvod.crt" -- "$env"; then
				warn_unnamed_public_host
			else
				warn "$env has its own TLS setting; --public-host $OPT_PUBLIC_HOST is not applied"
			fi
		fi
	fi
	print_daemon_fingerprint "$env"
}

# set_daemon_self_update changes only HALVOD_SELF_UPDATE, preserving the
# owner and mode. Duplicate assignments are removed so the value is unambiguous.
set_daemon_self_update() {
	local env=$1 tmp="$1.halvo-install.$$"
	if [[ "$(grep -c '^HALVOD_SELF_UPDATE=' -- "$env")" == 1 ]] &&
		grep -qx "HALVOD_SELF_UPDATE=$OPT_SELF_UPDATE" -- "$env"; then
		return 0
	fi
	rm -f -- "$tmp"
	cp -p -- "$env" "$tmp"
	awk '!/^HALVOD_SELF_UPDATE=/' "$env" >"$tmp"
	printf 'HALVOD_SELF_UPDATE=%s\n' "$OPT_SELF_UPDATE" >>"$tmp"
	mv -f -- "$tmp" "$env"
	say "Set self-update to $OPT_SELF_UPDATE in $env"
}

# tls_configured FILE reports a data-path TLS setting in FILE.
tls_configured() {
	grep -Eq '^HALVOD_TLS_(CERT|KEY|ACME_DOMAIN)=' -- "$1"
}

# append_env TARGET EXTRA appends EXTRA to TARGET through a copy with the
# same owner and mode, renamed into place.
append_env() {
	local tmp="$1.halvo-install.$$"
	rm -f -- "$tmp"
	cp -p -- "$1" "$tmp"
	[[ -z "$(tail -c 1 -- "$tmp")" ]] || printf '\n' >>"$tmp"
	cat -- "$2" >>"$tmp"
	mv -f -- "$tmp" "$1"
}

# daemon_tls_env EXISTING prints the TLS lines of halvod.env (D52):
# --tls-cert/--tls-key as given; --tls-acme-domain with the listener on
# port 443 (unless EXISTING sets it); otherwise the self-signed
# certificate, created if missing.
daemon_tls_env() {
	local listen=""
	if [[ -n "$OPT_TLS_CERT" ]]; then
		printf 'HALVOD_TLS_CERT=%s\nHALVOD_TLS_KEY=%s\n' "$OPT_TLS_CERT" "$OPT_TLS_KEY"
		return 0
	fi
	if [[ -n "$OPT_TLS_ACME_DOMAIN" ]]; then
		listen=$(env_listen "$1")
		if [[ -n "$listen" && "$listen" != *:443 ]]; then
			die "--tls-acme-domain needs halvod on port 443 (TLS-ALPN-01), but $1 sets HALVOD_LISTEN=${listen}; change it or use --tls-cert/--tls-key"
		fi
		if [[ -z "$listen" ]] && port_busy 443; then
			die "--tls-acme-domain needs port 443 for halvod, but it is in use; free it or use --tls-cert/--tls-key"
		fi
		printf 'HALVOD_TLS_ACME_DOMAIN=%s\n' "$OPT_TLS_ACME_DOMAIN"
		[[ -n "$listen" ]] || printf 'HALVOD_LISTEN=:443\n'
		return 0
	fi
	daemon_self_signed
	printf 'HALVOD_TLS_CERT=%s\nHALVOD_TLS_KEY=%s\n' "$DAEMON_TLS_DIR/halvod.crt" "$DAEMON_TLS_DIR/halvod.key"
}

# env_listen FILE prints the value of the last HALVOD_LISTEN line of FILE
# without its quotes (envfile allows one pair); empty without one.
env_listen() {
	env_value HALVOD_LISTEN "$1" || true
}

# public_host prints --public-host or this server's first address (the
# enrollment does not tell the node the public URL the panel has for it;
# the panel's install command passes --public-host).
public_host() {
	local h=$OPT_PUBLIC_HOST
	if [[ -z "$h" ]]; then
		h=$(hostname -I 2>/dev/null | awk '{ print $1 }') || h=""
		[[ -n "$h" ]] || return 1
		warn "no --public-host given: the data-path certificate names $h, the first address of hostname -I. If browsers reach this node by another address or a DNS name (the host of its public URL on the panel), run this script with --public-host <host> instead"
	fi
	printf '%s' "$h"
}

# daemon_self_signed creates the self-signed data-path certificate (D52:
# ECDSA P-256, 10 years, SAN the public host) in DAEMON_TLS_DIR (0700 root;
# key 0600, certificate 0644) unless the pair exists. The key is written
# under umask 077 into the private work directory and never appears on a
# command line or in the log. Messages go to standard error: standard
# output is the env lines.
daemon_self_signed() {
	local cert="$DAEMON_TLS_DIR/halvod.crt" key="$DAEMON_TLS_DIR/halvod.key" host san
	ensure_dir "$DAEMON_TLS_DIR" 0700
	if [[ -e "$cert" || -e "$key" || -L "$cert" || -L "$key" ]]; then
		[[ -f "$cert" && -f "$key" && ! -L "$cert" && ! -L "$key" ]] ||
			die "$DAEMON_TLS_DIR holds an incomplete certificate pair; remove it, or pass --tls-cert and --tls-key"
		say "Kept the existing data-path certificate $cert" >&2
		[[ -z "$OPT_PUBLIC_HOST" ]] || warn_unnamed_public_host
		return 0
	fi
	host=$(public_host) || die "cannot find an address of this server for the data-path certificate; pass --public-host <IP or DNS name>"
	if valid_ipv4 "$host" || valid_ipv6 "$host"; then
		san="IP:$host"
	else
		san="DNS:$host"
	fi
	cat >"$WORK/halvod-tls.cnf" <<CNF
[req]
distinguished_name = dn
x509_extensions = v3
prompt = no
[dn]
CN = Halvo node (self-signed)
[v3]
basicConstraints = critical,CA:FALSE
keyUsage = critical,digitalSignature
extendedKeyUsage = serverAuth
subjectKeyIdentifier = hash
subjectAltName = $san
CNF
	(umask 077 && run_logged openssl req -x509 -config "$WORK/halvod-tls.cnf" -newkey ec -pkeyopt ec_paramgen_curve:P-256 \
		-nodes -days 3650 -keyout "$WORK/halvod.key" -out "$WORK/halvod.crt") ||
		die "cannot create the data-path certificate"
	chmod 0700 -- "$DAEMON_TLS_DIR"
	install -m 0600 -o root -g root -- "$WORK/halvod.key" "$key"
	install -m 0644 -o root -g root -- "$WORK/halvod.crt" "$cert"
	rm -f -- "$WORK/halvod.key"
	say "Created a self-signed data-path certificate for $host ($cert)" >&2
}

# warn_unnamed_public_host warns when the kept self-signed certificate does
# not name --public-host, with the way to replace it (review L2).
warn_unnamed_public_host() {
	local cert="$DAEMON_TLS_DIR/halvod.crt"
	[[ -f "$cert" ]] && ! cert_names "$cert" "$OPT_PUBLIC_HOST" || return 0
	warn "the existing data-path certificate $cert does not name --public-host $OPT_PUBLIC_HOST; to replace it, delete $DAEMON_TLS_DIR and the HALVOD_TLS_* lines of $ETC_DIR/halvod.env, then run this script again"
}

# print_daemon_fingerprint ENV prints the SHA-256 of the self-signed
# data-path certificate when ENV uses it (one-time browser trust, D52).
print_daemon_fingerprint() {
	local cert="$DAEMON_TLS_DIR/halvod.crt" fp port
	grep -qx "HALVOD_TLS_CERT=$cert" -- "$1" && [[ -f "$cert" ]] || return 0
	fp=$(openssl x509 -in "$cert" -outform DER | sha256sum | awk '{ print toupper($1) }' | sed -e 's/../&:/g' -e 's/:$//')
	port=$(env_listen "$1")
	port=${port##*:}
	say "Data-path certificate (self-signed) SHA-256: $fp"
	say "  Browsers ask once to trust it: open the node's public URL (for example https://<public host>:${port:-8443}/) and accept the certificate if this fingerprint matches."
}

# check_servers_dir: server files need a case-sensitive filesystem (two
# files may differ only in case); project quotas are recommended
# (SPEC-0004 § Behavior 14.2, 14.3). Nothing is formatted.
check_servers_dir() {
	local dir=$OPT_SERVERS_DIR probe fstype options quoted
	while [[ ! -d "$dir" ]]; do
		dir=$(dirname -- "$dir")
	done
	probe=$(mktemp -d "$dir/.halvo-case.XXXXXXXX")
	: >"$probe/a"
	if [[ -e "$probe/A" ]]; then
		rm -rf -- "$probe"
		die "$dir is on a case-insensitive filesystem; server files need a case-sensitive one (for example ext4 or XFS). Choose another --servers-dir"
	fi
	rm -rf -- "$probe"
	fstype=$(findmnt -n -o FSTYPE -T "$dir" 2>/dev/null) || fstype=""
	options=$(findmnt -n -o OPTIONS -T "$dir" 2>/dev/null) || options=""
	if [[ ! ("$fstype" == xfs && ",$options," == *,prjquota,*) && ! ("$fstype" == ext4 && ",$options," == *,prjquota,*) ]]; then
		quoted=$(printf '%s' "$OPT_SERVERS_DIR" | sed "s/'/'\"'\"'/g")
		quoted="'$quoted'"
		cat <<EOF
Recommendation: $dir is on ${fstype:-an unknown filesystem} without project quotas,
so disk limits are measured instead of enforced. For hard limits, use a
dedicated volume (this script never formats a device):
  sudo mkfs.xfs /dev/<device>
  echo '/dev/<device> $OPT_SERVERS_DIR xfs prjquota,nosuid,nodev 0 2' | sudo tee -a /etc/fstab
  sudo mkdir -p -- $quoted && sudo mount $quoted && sudo chown 0:0 -- $quoted && sudo chmod 0700 -- $quoted && sudo systemctl restart halvod
EOF
		log_only "recommended a project-quota data volume for $dir ($fstype)"
	fi
	if [[ -d /var/lib/docker && "$(stat -c %d -- /var/lib/docker 2>/dev/null)" == "$(stat -c %d -- / 2>/dev/null)" ]]; then
		say "Recommendation: put /var/lib/docker on its own filesystem (optional)."
	fi
}

# enroll registers the node once with the one-time token. The token reaches
# halvod only through a 0600 file, never its argv or the log.
enroll() {
	local env=(PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root) args rc=0
	if [[ -n "$(enrolled_marker)" ]]; then
		say "This node is enrolled already; the token is not used"
		return 0
	fi
	(umask 077 && printf '%s\n' "$OPT_TOKEN" >"$WORK/token")
	args=(enroll --panel="$OPT_PANEL" --token-file="$WORK/token")
	[[ -z "$OPT_FINGERPRINT" ]] || args+=(--fingerprint="$OPT_FINGERPRINT")
	say "Enrolling with $OPT_PANEL"
	run_logged env -i "${env[@]}" "$HALVOD_BIN" "${args[@]}" || rc=$?
	rm -f -- "$WORK/token"
	# halvod enroll's exit codes (TASK-0186): 3 the certificate is not
	# trusted or not the pinned one, 4 the panel refused the token.
	case "$rc" in
	0) ;;
	3)
		if [[ -n "$OPT_FINGERPRINT" ]]; then
			die "enrollment failed: the panel's certificate does not match --fingerprint; the token was not used. Check the address and the fingerprint on the panel's node page"
		fi
		die "enrollment failed: the panel certificate is not trusted; pass --fingerprint (shown on the node page). The token was not used"
		;;
	4) die "enrollment failed: the panel rejected the token (it is valid once for 1 hour); create a new one on the panel's node page and run this command again" ;;
	*) die "enrollment failed: the panel did not answer or its answer was lost; check the address and the network and run this command again (if the node page shows the token as used, create a new one there)" ;;
	esac
}

# cleanup_panel_trust removes the pre-TASK-0186 panel trust (PANEL_TRUST_DIR
# and its SSL_CERT_DIR line in halvod.env) once halvod holds its own pin,
# or when no enrolled node uses it. An enrolled node without its own pin
# keeps it until it is re-enrolled with --fingerprint.
cleanup_panel_trust() {
	local envfile="$ETC_DIR/halvod.env" line="SSL_CERT_DIR=$SYSTEM_CERT_DIR:$PANEL_TRUST_DIR" node
	if [[ ! -e "$PANEL_TRUST_DIR" && ! -L "$PANEL_TRUST_DIR" ]] && ! grep -qxF -- "$line" "$envfile" 2>/dev/null; then
		return 0
	fi
	node=$(enrolled_marker)
	if [[ -n "$node" ]] && ! grep -q '"panel_fingerprint"' -- "$node"; then
		warn "this node trusts the panel through $PANEL_TRUST_DIR (an older node.sh); halvod now pins the panel itself: re-enroll with halvod enroll --force --fingerprint <sha256> to move the pin, then remove $PANEL_TRUST_DIR"
		return 0
	fi
	if [[ -f "$envfile" && ! -L "$envfile" ]] && grep -qxF -- "$line" "$envfile"; then
		local tmp="$envfile.halvo-install.$$"
		rm -f -- "$tmp"
		cp -p -- "$envfile" "$tmp"
		grep -vxF -- "$line" "$envfile" >"$tmp" || true
		mv -f -- "$tmp" "$envfile"
		say "Removed the old panel trust setting from $envfile"
	fi
	if [[ -d "$PANEL_TRUST_DIR" && ! -L "$PANEL_TRUST_DIR" ]]; then
		# The old layout wrote only panel.pem. Never follow symlinks or
		# remove operator-owned files or unknown directory contents.
		local cert="$PANEL_TRUST_DIR/panel.pem"
		if [[ -f "$cert" && ! -L "$cert" && "$(stat -c %u -- "$cert")" == 0 ]]; then
			rm -f -- "$cert"
		fi
		if rmdir -- "$PANEL_TRUST_DIR" 2>/dev/null; then
			say "Removed the old panel trust directory $PANEL_TRUST_DIR"
		else
			warn "Leaving the old panel trust directory $PANEL_TRUST_DIR: it contains files not owned by the old installer; inspect it manually"
		fi
	elif [[ -e "$PANEL_TRUST_DIR" || -L "$PANEL_TRUST_DIR" ]]; then
		warn "Leaving the old panel trust directory $PANEL_TRUST_DIR: it is not a regular directory; inspect it manually"
	fi
}

start_daemon() {
	run_logged systemctl daemon-reload || die "systemctl daemon-reload failed"
	run_logged systemctl enable halvod.service || die "cannot enable halvod.service"
	# A previous run may have written the env and failed before this step.
	# Explicit configuration must reach the running daemon even on that retry.
	if ((PACKAGE_INSTALLED == 1)) || [[ -n "$OPT_SELF_UPDATE" ]] || ! systemctl is-active --quiet halvod.service 2>/dev/null; then
		run_logged systemctl restart halvod.service || die "cannot start halvod.service (journalctl -u halvod.service)"
	fi
}

# wait_daemon waits for startup (including the quota probes) to reach the
# API listener. Type=simple systemd units are active before that point.
# Match the listener to MainPID, so an unrelated service cannot pass.
# Otherwise it returns 1 with the reason in DAEMON_PROBLEM.
DAEMON_PROBLEM=""
wait_daemon() {
	local addr port pid listeners attempt
	addr=$(env_listen "$ETC_DIR/halvod.env")
	port=${addr##*:}
	port=${port:-8443}
	if ! valid_port "$port"; then
		DAEMON_PROBLEM="invalid halvod API listen port: $port"
		return 1
	fi
	for ((attempt = 0; attempt < 120; attempt++)); do
		pid=$(systemctl show --property=MainPID --value halvod.service 2>/dev/null) || pid=0
		if [[ "$pid" =~ ^[1-9][0-9]*$ ]] && systemctl is-active --quiet halvod.service 2>/dev/null; then
			listeners=$(ss -Hltnp "sport = :$port" 2>/dev/null) || listeners=""
			if [[ "$listeners" == *",pid=$pid,"* ]] && systemctl is-active --quiet halvod.service 2>/dev/null; then
				return 0
			fi
		fi
		sleep 1
	done
	DAEMON_PROBLEM="halvod did not become ready on port $port within 120s; run sudo halvod doctor and journalctl -u halvod.service --no-pager to diagnose startup"
	return 1
}

# check_node_firewall checks halvod's data-path and SFTP ports (audit J-10)
# as halvod.env configures them; HALVOD_SFTP_LISTEN= disables SFTP.
check_node_firewall() {
	local file="$ETC_DIR/halvod.env" ports=() addr p
	for addr in "$(env_value HALVOD_LISTEN "$file" || printf ':8443')" "$(env_value HALVOD_SFTP_LISTEN "$file" || printf ':2022')"; do
		p=$(listen_port "$addr") || continue
		[[ " ${ports[*]} " == *" $p "* ]] || ports+=("$p")
	done
	check_firewall "${ports[@]}"
	if [[ "$OPT_DOCKER_MODE" == rootless ]]; then
		[[ -z "$FIREWALL_MANAGER" ]] || say "  Game ports: a rootless Docker does not open them in $FIREWALL_MANAGER; allow the ports of your servers there."
	elif [[ "$FIREWALL_MANAGER" == ufw ]]; then
		say "  Game ports: Docker publishes each server's allocations itself, so they bypass ufw; ufw rules neither open nor block them (operator guide: Security hardening)."
	fi
}

run_doctor() {
	local rc=0 results=()
	say ""
	say "halvod doctor:"
	local env=(PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root)
	env -i "${env[@]}" "$HALVOD_BIN" doctor 2>&1 | tee -a "$LOG_FILE" || results=("${PIPESTATUS[@]}")
	rc=${results[0]:-0}
	if ((${results[1]:-0} != 0)); then
		die "cannot record halvod doctor output in $LOG_FILE"
	fi
	if ((rc > 1)); then
		die "halvod doctor failed (see above); correct the failures and run this installer again"
	elif ((rc == 1)); then
		say "halvod doctor reported warnings (see above); the panel's node page shows the same checks."
	fi
}

# check_daemon runs the doctor when halvod is ready, because only the running
# daemon knows some of the answers, such as whether servers can use its network
# (TASK-0729). The doctor also runs when halvod does not become ready: it can
# often name the reason. Only a node that passes both is reported as running.
check_daemon() {
	local ready=1
	timed_step daemon-health wait_daemon || ready=0
	timed_step doctor run_doctor
	((ready == 1)) || die "$DAEMON_PROBLEM"
	say "halvod is running"
}

print_uninstall_hint() {
	local flags=""
	[[ "$OPT_SERVERS_DIR" == "$DEFAULT_SERVERS_DIR" ]] || flags=" --servers-dir=$OPT_SERVERS_DIR"
	say ""
	say "To remove halvod later: sudo halvod uninstall$flags   (keeps server data unless --purge)"
}

main() {
	parse_args "$@"
	require_root
	require_release_keys
	init_log "$INSTALL_LOG"
	check_os
	check_arch
	check_systemd
	check_cgroup2
	check_memory 2048
	check_disk "$DAEMON_STATE_DIR" 5
	check_docker_snap
	check_docker_mode
	# Before the first apt-get and before anything is changed (TASK-0251).
	check_dpkg_state
	make_work_dir
	timed_step base-tools ensure_base_tools
	check_tls_files
	check_panel
	# D53: the node never creates or changes the panel's /var/lib/halvo.
	ensure_dir "$DAEMON_STATE_DIR" 0700
	check_servers_dir
	# Everything is verified before Docker's repository or Docker CE is
	# added (review F2).
	timed_step release-verification release_resolve "$OPT_RELEASE_URL" "$OPT_CHANNEL" "$OPT_VERSION" halvod
	refuse_downgrade halvod
	[[ "$OPT_DOCKER_MODE" == root ]] || create_rootless_user
	write_daemon_env
	timed_step docker-and-daemon-packages install_docker || true
	if ((PACKAGE_INSTALLED == 0)) && install_package halvod; then
		PACKAGE_INSTALLED=1
	fi
	seed_index_state
	if [[ "$OPT_DOCKER_MODE" == rootless ]]; then
		timed_step docker-configuration setup_rootless_docker
	else
		timed_step docker-configuration setup_fresh_docker
	fi
	timed_step enrollment enroll
	cleanup_panel_trust
	timed_step daemon-start start_daemon
	timed_step firewall check_node_firewall
	check_daemon
	print_uninstall_hint
	log_only "---- finished"
}

main "$@"
