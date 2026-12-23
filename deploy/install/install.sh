#!/usr/bin/env bash
# Halvo panel installer (SPEC-0012 D7, D18, D19, D31, D33, D42, D43; TASK-0117).
#
#   curl -fsSL https://get.halvo.dev/install.sh | sudo bash -s -- [options]
#
# Checks the system, installs PostgreSQL 18 from the PostgreSQL project's
# repository, downloads the signed manifest and the halvo .deb, verifies
# both against the built-in release keys and installs the verified local
# file (no Halvo APT repository, D31). It creates the owner and the runtime
# database login (D43), the configuration files (only if missing, D42),
# migrates, starts the panel, reports an active ufw or firewalld that blocks
# its ports (audit J-10; changed only with --open-firewall) and prints the
# setup code to this terminal only (D19). Every step is logged to /var/log/halvo-install.log without secrets.
#
# To check this script before running it (D7):
#   curl -fsSLO https://get.halvo.dev/releases/<version>/install.sh
#   curl -fsSLO https://get.halvo.dev/releases/<version>/install.sh.minisig
#   minisign -Vm install.sh -P <Halvo release key>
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
# keys as internal/shared/release/keys.go, entered by Jonas in a reviewed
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

# pgdg_key prints the signing key of apt.postgresql.org (fingerprint
# B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8), pinned here instead of fetched.
pgdg_key() {
	cat <<'KEY'
-----BEGIN PGP PUBLIC KEY BLOCK-----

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
=DA1T
-----END PGP PUBLIC KEY BLOCK-----
KEY
}

# ---- panel installer

INSTALL_LOG="/var/log/halvo-install.log"
APT_SOURCES_LIST="/etc/apt/sources.list"
CRED_DIR="/etc/halvo/credentials"
# The panel package's state root (SPEC-0012 D53; halvod has its own).
STATE_DIR="/var/lib/halvo"
PGDG_KEY_FILE="/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc"
PG_MAJOR=18
UPDATE_DIR="/var/lib/halvo-update"
# The root update helper's index state (D38(8), D50).
INDEX_STATE="$UPDATE_DIR/private/index-state.json"
RUN_DIR="/run"
HALVO_BIN="/usr/bin/halvo"

OPT_RELEASE_URL=$DEFAULT_RELEASE_URL
OPT_CHANNEL=$DEFAULT_CHANNEL
OPT_VERSION=""
OPT_HTTP_PORT=80
OPT_HTTPS_PORT=443
OPT_ACME_EMAIL=""
OPT_PUBLIC_URL=""
PACKAGE_INSTALLED=0

usage() {
	cat <<'EOF'
Halvo panel installer (one command, then the setup wizard in the browser).

  curl -fsSL https://get.halvo.dev/install.sh | sudo bash -s -- [<option>...]

Options:
  --http-port PORT       HTTP port for ACME and redirects (default 80)
  --https-port PORT      HTTPS port of the panel (default 443)
  --public-url URL       public https URL of the panel (optional; the wizard sets the domain)
  --acme-email EMAIL     contact address for Let's Encrypt (optional)
  --open-firewall        allow the HTTPS and HTTP ports in an active ufw or firewalld;
                         without it the script only prints the commands
  --release-url URL      download host (default the Halvo download host)
  --channel stable|beta  release channel (default stable)
  --version VERSION      install this version instead of the channel's latest
  --verify-sigstore      also check the package's Sigstore provenance (needs cosign)
  --help                 show this help

The script installs PostgreSQL 18 from the PostgreSQL project's repository
and the signed Halvo package, creates the database logins, starts the panel
and prints the one-time setup code. Re-running it is safe: it keeps existing
configuration, credentials and data. Docker is not installed on the panel
host; to run game servers here, add this server as a node in the wizard.
EOF
}

parse_args() {
	while (($# > 0)); do
		case "$1" in
		--help | -h)
			usage
			exit 0
			;;
		--verify-sigstore)
			OPT_VERIFY_SIGSTORE=1
			shift
			;;
		--open-firewall)
			OPT_OPEN_FIREWALL=1
			shift
			;;
		--http-port | --https-port | --public-url | --acme-email | --release-url | --channel | --version)
			(($# >= 2)) || die "$1 needs a value"
			case "$1" in
			--http-port) OPT_HTTP_PORT=$2 ;;
			--https-port) OPT_HTTPS_PORT=$2 ;;
			--public-url) OPT_PUBLIC_URL=$2 ;;
			--acme-email) OPT_ACME_EMAIL=$2 ;;
			--release-url) OPT_RELEASE_URL=$2 ;;
			--channel) OPT_CHANNEL=$2 ;;
			--version) OPT_VERSION=$2 ;;
			esac
			shift 2
			;;
		*) die "unknown option '$1' (see --help)" ;;
		esac
	done
	valid_port "$OPT_HTTP_PORT" || die "--http-port must be a port number (1-65535)"
	valid_port "$OPT_HTTPS_PORT" || die "--https-port must be a port number (1-65535)"
	[[ "$OPT_HTTP_PORT" != "$OPT_HTTPS_PORT" ]] || die "--http-port and --https-port must differ"
	valid_https_url "$OPT_RELEASE_URL" || die "--release-url must be an https URL"
	valid_channel "$OPT_CHANNEL" || die "--channel must be stable or beta"
	[[ -z "$OPT_VERSION" ]] || valid_version "$OPT_VERSION" || die "--version must be a release version such as 1.2.3"
	[[ -z "$OPT_PUBLIC_URL" ]] || valid_https_url "$OPT_PUBLIC_URL" || die "--public-url must be an https URL"
	[[ -z "$OPT_ACME_EMAIL" || "$OPT_ACME_EMAIL" =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$ ]] ||
		die "--acme-email must be an email address"
	return 0
}

panel_running() {
	systemctl is-active --quiet halvo.service 2>/dev/null
}

check_ports() {
	local p flag
	if panel_running; then
		return 0
	fi
	for p in "$OPT_HTTP_PORT" "$OPT_HTTPS_PORT"; do
		flag=--https-port
		[[ "$p" == "$OPT_HTTP_PORT" ]] && flag=--http-port
		if port_busy "$p"; then
			die "port $p is in use by another program; stop it or choose another port with $flag"
		fi
	done
}

# install_postgres adds the PostgreSQL project's repository (PGDG) with its
# pinned signing key and installs PostgreSQL 18 (D18), together with the
# verified panel when needed. An existing PGDG source is kept.
install_postgres() {
	local packages=("postgresql-$PG_MAJOR" "postgresql-client-$PG_MAJOR") install_panel=0
	if pkg_installed "postgresql-$PG_MAJOR"; then
		say "PostgreSQL $PG_MAJOR is installed already"
		return 0
	fi
	if ! grep -rqs 'apt.postgresql.org' -- "$APT_SOURCES_DIR" "$APT_SOURCES_LIST"; then
		say "Adding the PostgreSQL repository (apt.postgresql.org)"
		mkdir -p -- "$(dirname -- "$PGDG_KEY_FILE")"
		pgdg_key >"$WORK/pgdg.asc"
		install -m 0644 -o root -g root -- "$WORK/pgdg.asc" "$PGDG_KEY_FILE"
		cat >"$WORK/pgdg.sources" <<EOF
# PostgreSQL project repository (PGDG), added by the Halvo installer.
Types: deb
URIs: https://apt.postgresql.org/pub/repos/apt
Suites: $OS_CODENAME-pgdg
Components: main
Architectures: $ARCH
Signed-By: $PGDG_KEY_FILE
EOF
		install -m 0644 -o root -g root -- "$WORK/pgdg.sources" "$APT_SOURCES_DIR/pgdg.sources"
	fi
	say "Installing PostgreSQL $PG_MAJOR"
	apt_update
	# One dependency resolution/configure/trigger pass for a fresh host.
	# Configuration is written before this call, and the local package was
	# already verified. Recheck expiry immediately before installing it.
	if ! package_current halvo; then
		check_index_fresh
		packages+=("$REL_DEB")
		install_panel=1
		say "Installing the verified halvo $REL_VERSION with PostgreSQL $PG_MAJOR"
	fi
	apt_install "${packages[@]}"
	if ((install_panel == 1)); then
		PACKAGE_INSTALLED=1
	fi
}

# pg_port prints the port of the PostgreSQL 18 main cluster and starts it
# when it is down.
pg_port() {
	local line
	line=$(pg_lsclusters -h "$PG_MAJOR" main 2>/dev/null | head -n 1) || line=""
	[[ -n "$line" ]] || die "PostgreSQL $PG_MAJOR has no main cluster (pg_lsclusters)"
	if [[ "$(awk '{ print $4 }' <<<"$line")" != online ]]; then
		run_logged systemctl start "postgresql@$PG_MAJOR-main.service" || die "cannot start PostgreSQL $PG_MAJOR"
	fi
	awk '{ print $3 }' <<<"$line"
}

# psql_admin runs SQL from standard input as the postgres superuser.
psql_admin() {
	runuser -u postgres -- psql -X -q -v ON_ERROR_STOP=1 -p "$PG_PORT" -d postgres "$@"
}

role_exists() {
	[[ "$(psql_admin -tA -c "SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = '$1'" 2>>"$LOG_FILE")" == 1 ]]
}

# url_password prints the password of a credential file we wrote
# (postgres://login:<hex>@…).
url_password() {
	local u
	u=$(head -c 4096 -- "$1")
	u=${u#postgres://*:}
	u=${u%%@*}
	[[ "$u" =~ ^[0-9a-f]{64}$ ]] || return 1
	printf '%s' "$u"
}

# ensure_login LOGIN ATTRIBUTES CREDENTIAL creates the database login with a
# random password in its own credential file (0600 root, D43). An existing
# credential file and role are kept; a missing one of the two is recreated
# from the other.
ensure_login() {
	local login=$1 attrs=$2 cred="$CRED_DIR/$3" pw="" verb=CREATE
	if [[ -e "$cred" ]]; then
		pw=$(url_password "$cred") || die "$cred was not written by this installer; fix or remove it and run the script again"
		if role_exists "$login"; then
			# Keep the password; enforce the attributes (no CREATEROLE on the
			# runtime login, D43).
			printf 'ALTER ROLE %s WITH %s;\n' "$login" "$attrs" | psql_admin >>"$LOG_FILE" 2>&1 ||
				die "cannot update the database login $login"
			say "Database login $login kept"
			return 0
		fi
	fi
	if [[ -z "$pw" ]]; then
		pw=$(random_hex 32)
	fi
	if role_exists "$login"; then
		verb=ALTER
	fi
	# The password travels on standard input only, never in argv or the log.
	printf '\\set pw %s\n%s ROLE %s WITH %s PASSWORD :%s;\n' "$pw" "$verb" "$login" "$attrs" "'pw'" |
		psql_admin >>"$LOG_FILE" 2>&1 || die "cannot create the database login $login"
	if [[ ! -e "$cred" ]]; then
		(umask 077 && printf 'postgres://%s:%s@127.0.0.1:%s/halvo\n' "$login" "$pw" "$PG_PORT" >"$WORK/cred")
		write_once "$cred" 0600 "$WORK/cred" || true
		rm -f -- "$WORK/cred"
	fi
	say "Database login $login ready (password in $cred)"
}

setup_database() {
	PG_PORT=$(pg_port)
	[[ "$PG_PORT" =~ ^[0-9]+$ ]] || die "cannot read the PostgreSQL port"
	ensure_dir "$ETC_DIR" 0755
	ensure_dir "$CRED_DIR" 0700
	chmod 0700 -- "$CRED_DIR"
	# Owner login (owns the schemas and roles, used only by halvo migrate)
	# and runtime login (no CREATEROLE), SPEC-0012 D43.
	ensure_login halvo_owner "LOGIN CREATEROLE NOSUPERUSER NOCREATEDB NOINHERIT" database-owner-url
	ensure_login halvo "LOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB NOINHERIT" database-url
	if [[ "$(psql_admin -tA -c "SELECT 1 FROM pg_catalog.pg_database WHERE datname = 'halvo'" 2>>"$LOG_FILE")" != 1 ]]; then
		printf 'CREATE DATABASE halvo OWNER halvo_owner;\n' | psql_admin >>"$LOG_FILE" 2>&1 ||
			die "cannot create the database halvo"
		say "Database halvo created"
	fi
}

# write_config writes /etc/halvo/halvo.env and /etc/halvo/update.env before
# the package is installed, so the package's postinst keeps them. Both are
# created only if missing and never overwritten (D42); neither holds a
# secret or a database URL. Without --public-url, HALVO_INITIAL_PUBLIC_URL
# seeds app.public_url from the first IPv4 address without locking it.
write_config() {
	local public_url health_certs
	public_url=$(panel_url)
	ensure_dir "$ETC_DIR" 0755
	{
		printf '# Halvo Panel configuration (SPEC-0012 D42), written once by install.sh.\n'
		printf '# The installer never overwrites this file. Secrets and database URLs\n'
		printf '# are credential files in /etc/halvo/credentials/, not here.\n'
		printf 'HALVO_LISTEN=:%s\n' "$OPT_HTTPS_PORT"
		printf 'HALVO_HTTP_LISTEN=:%s\n' "$OPT_HTTP_PORT"
		printf 'HALVO_TLS_AUTO=true\n'
		printf 'HALVO_UPDATE_BASE_URL=%s\n' "$OPT_RELEASE_URL"
		if [[ -z "$(pkg_version halvo)" ]]; then
			printf 'HALVO_INITIAL_UPDATE_CHANNEL=%s\n' "$REL_CHANNEL"
		fi
		[[ -z "$public_url" ]] || printf 'HALVO_INITIAL_PUBLIC_URL=%s\n' "$public_url"
		[[ -z "$OPT_ACME_EMAIL" ]] || printf 'HALVO_ACME_EMAIL=%s\n' "$OPT_ACME_EMAIL"
	} >"$WORK/halvo.env"
	# The panel reads the file as its own user (SPEC-0014 D52, D72: 0640
	# root:halvo), so the group exists before the file; the package's
	# postinst reuses it.
	if ! getent group halvo >/dev/null; then
		run_logged groupadd --system halvo || die "cannot create the group halvo"
	fi
	if write_once "$ETC_DIR/halvo.env" 0640 "$WORK/halvo.env" halvo; then
		say "Created $ETC_DIR/halvo.env"
	else
		say "Kept the existing $ETC_DIR/halvo.env"
		# Never changed (D42); halvo serve does not start without it.
		if [[ -f "$ETC_DIR/halvo.env" && ! -L "$ETC_DIR/halvo.env" ]] && ! grep -Eq '^HALVO_(INITIAL_)?PUBLIC_URL=.' -- "$ETC_DIR/halvo.env"; then
			say "Warning: $ETC_DIR/halvo.env has no initial public URL; the panel needs app.public_url in the database."
			say "  For a new database, add HALVO_INITIAL_PUBLIC_URL=${public_url:-https://panel.example.com} and run: sudo systemctl restart halvo.service"
		fi
	fi
	health_certs=$(health_cert_paths)
	{
		printf '# Root update helper configuration (SPEC-0012 D29, D42), written once by\n'
		printf '# install.sh. Only the root helper reads it.\n'
		printf 'HALVO_UPDATE_BASE_URL=%s\n' "$OPT_RELEASE_URL"
		printf 'HALVO_UPDATE_HEALTH_URL=https://127.0.0.1:%s\n' "$OPT_HTTPS_PORT"
		[[ -z "$health_certs" ]] || printf 'HALVO_UPDATE_HEALTH_CERTS=%s\n' "$health_certs"
	} >"$WORK/update.env"
	if write_once "$ETC_DIR/update.env" 0600 "$WORK/update.env"; then
		say "Created $ETC_DIR/update.env"
	else
		say "Kept the existing $ETC_DIR/update.env"
		if [[ -n "$health_certs" && -f "$ETC_DIR/update.env" && ! -L "$ETC_DIR/update.env" ]] &&
			! grep -q '^HALVO_UPDATE_HEALTH_CERTS=' -- "$ETC_DIR/update.env"; then
			say "Warning: $ETC_DIR/halvo.env sets its own TLS files, but $ETC_DIR/update.env does not name them;"
			say "  every update would roll back at its health check. Add: HALVO_UPDATE_HEALTH_CERTS=$health_certs"
		fi
	fi
}

# halvo_env_value KEY prints KEY's value from a kept halvo.env (one pair of
# quotes removed), or nothing. halvo.env is never sourced.
halvo_env_value() {
	local f="$ETC_DIR/halvo.env" line v
	[[ -f "$f" && ! -L "$f" ]] || return 0
	line=$(grep -E "^$1=" -- "$f" | tail -n 1) || return 0
	v=${line#*=}
	if [[ "$v" == \"*\" || "$v" == \'*\' ]]; then
		v=${v:1:${#v}-2}
	fi
	printf '%s' "$v"
}

# health_cert_paths prints HALVO_UPDATE_HEALTH_CERTS for a kept halvo.env
# that sets its own TLS files (HALVO_TLS_CERT_FILE, HALVO_TLS_DIR,
# HALVO_ACME_DIR), or nothing for the default locations. The root helper
# never reads halvo.env (SPEC-0012 D29, D42) and pins the health probe to
# exactly these certificates (TASK-0337). A value with whitespace or a '#'
# (a trailing comment) is refused rather than guessed at (TASK-0341).
health_cert_paths() {
	local cert dir acme p
	cert=$(halvo_env_value HALVO_TLS_CERT_FILE)
	dir=$(halvo_env_value HALVO_TLS_DIR)
	acme=$(halvo_env_value HALVO_ACME_DIR)
	[[ -n "$cert$dir$acme" ]] || return 0
	for p in "$cert" "$dir" "$acme"; do
		if [[ -n "$p" && ("$p" != /* || "$p" == *..* || "$p" == *,* || "$p" == *[[:space:]]* || "$p" == *'#'*) ]]; then
			say "Warning: $ETC_DIR/halvo.env has a TLS path that is not a plain absolute path: $p" >&2
			return 0
		fi
	done
	printf '%s' "${cert:+$cert,}${dir:-/var/lib/halvo/tls},${acme:-/var/lib/halvo/acme}"
}

PANEL_LOG_DIR="/var/log/halvo"

# ensure_panel_log_dir keeps the panel's log directory (SPEC-0010 D34, D50:
# 0700, owned by the panel user): the unit lists it in ReadWritePaths=, so
# the panel does not start without it.
# postinst creates it; this repairs a removed one and changes nothing else.
ensure_panel_log_dir() {
	if [[ ! -e "$PANEL_LOG_DIR" && ! -L "$PANEL_LOG_DIR" ]]; then
		install -d -m 0700 -o halvo -g halvo -- "$PANEL_LOG_DIR"
		say "Created $PANEL_LOG_DIR"
	fi
}

# repair_env_group gives halvo.env the panel's group when an earlier,
# interrupted run of an older installer left it root:root 0640 (before
# the group existed): the panel could not read it and would not start. Any
# other owner, group or mode is the operator's and stays.
repair_env_group() {
	local f="$ETC_DIR/halvo.env"
	if [[ -f "$f" && ! -L "$f" && "$(stat -c '%a %U:%G' -- "$f")" == "640 root:root" ]]; then
		chgrp halvo -- "$f"
		say "Gave $f the group halvo (SPEC-0014 D72)"
	fi
}

# seed_update_cache keeps the verified package and its signed manifest as
# the update helper's rollback target (TASK-0114 F12(5), SPEC-0012 D50).
seed_update_cache() {
	local cache="$UPDATE_DIR/private/cache"
	ensure_dir "$UPDATE_DIR" 0755
	ensure_dir "$UPDATE_DIR/private" 0700
	ensure_dir "$cache" 0700
	if [[ ! -e "$cache/$REL_VERSION.deb" ]]; then
		install -m 0600 -o root -g root -- "$REL_MANIFEST" "$cache/$REL_VERSION.manifest.json"
		install -m 0600 -o root -g root -- "$REL_MANIFEST.sigs" "$cache/$REL_VERSION.manifest.json.sigs"
		install -m 0600 -o root -g root -- "$REL_DEB" "$cache/$REL_VERSION.deb"
		say "Kept halvo $REL_VERSION in the update cache"
	fi
	seed_index_state
}

# run_migrate runs `halvo migrate` as the panel user. The owner URL reaches
# it only as a credential file in a private directory (D43), never in argv,
# the environment or the log.
# The directory is created 0700 root, registered for cleanup (every exit,
# die and HUP/INT/TERM included) before the first secret is copied, and
# handed to the panel user only once it is complete.
run_migrate() {
	local dir f
	for f in database-url database-owner-url master.key; do
		[[ -f "$CRED_DIR/$f" && ! -L "$CRED_DIR/$f" ]] || die "$CRED_DIR/$f is missing"
	done
	dir=$(mktemp -d "$RUN_DIR/halvo-migrate.XXXXXXXX")
	PRIVATE_DIRS+=("$dir")
	chmod 0700 -- "$dir"
	for f in database-url database-owner-url master.key; do
		install -m 0400 -o halvo -g halvo -- "$CRED_DIR/$f" "$dir/$f"
	done
	chown halvo:halvo -- "$dir"
	say "Migrating the database"
	run_logged runuser -u halvo -- env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/ \
		CREDENTIALS_DIRECTORY="$dir" "$HALVO_BIN" migrate || die "halvo migrate failed"
	rm -rf -- "$dir"
}

start_panel() {
	run_logged systemctl daemon-reload || die "systemctl daemon-reload failed"
	run_logged systemctl enable halvo.service halvo-update.path halvo-update-recover.service ||
		die "cannot enable the Halvo units"
	if ((PACKAGE_INSTALLED == 1)) || ! panel_running; then
		run_logged systemctl restart halvo.service || die "cannot start halvo.service (journalctl -u halvo.service)"
	fi
	run_logged systemctl start halvo-update.path || die "cannot start halvo-update.path"
	local i
	for ((i = 0; i < 60; i++)); do
		if curl -fsSk --max-time 5 -o /dev/null --url "https://127.0.0.1:$OPT_HTTPS_PORT/health/live" 2>/dev/null; then
			say "The panel is running"
			return 0
		fi
		sleep 1
	done
	die "the panel did not become healthy within 60 s (journalctl -u halvo.service)"
}

# check_public_url stops before anything is installed when a new halvo.env
# would have no HALVO_PUBLIC_URL: no --public-url and no IPv4 address.
check_public_url() {
	if [[ -n "$OPT_PUBLIC_URL" || -e "$ETC_DIR/halvo.env" || -L "$ETC_DIR/halvo.env" ]]; then
		return 0
	fi
	valid_https_url "$(panel_url)" ||
		die "cannot find an IPv4 address of this server for the panel URL; pass --public-url https://<host>"
}

# panel_url prints the URL the operator opens: --public-url, else
# HALVO_PUBLIC_URL of halvo.env, else this server's first address.
panel_url() {
	local u addr
	u=$OPT_PUBLIC_URL
	if [[ -z "$u" && -r "$ETC_DIR/halvo.env" ]]; then
		u=$(grep -E '^HALVO_PUBLIC_URL=' -- "$ETC_DIR/halvo.env" | tail -n 1) || u=""
		u=${u#HALVO_PUBLIC_URL=}
		valid_https_url "$u" || u=""
	fi
	if [[ -z "$u" ]]; then
		addr=$(hostname -I 2>/dev/null | awk '{ print $1 }') || addr=""
		if [[ "$addr" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
			u="https://$addr"
			[[ "$OPT_HTTPS_PORT" == 443 ]] || u="$u:$OPT_HTTPS_PORT"
		fi
	fi
	printf '%s' "$u"
}

# check_panel_firewall checks the panel's HTTPS and HTTP ports (audit
# J-10) as halvo.env configures them.
check_panel_firewall() {
	local file="$ETC_DIR/halvo.env" ports=() addr p
	for addr in "$(env_value HALVO_LISTEN "$file" || printf ':%s' "$OPT_HTTPS_PORT")" "$(env_value HALVO_HTTP_LISTEN "$file" || printf ':%s' "$OPT_HTTP_PORT")"; do
		p=$(listen_port "$addr") || continue
		[[ " ${ports[*]} " == *" $p "* ]] || ports+=("$p")
	done
	check_firewall "${ports[@]}"
}

# print_setup_code runs `halvo setup code`: the URL without the code, the
# code and the certificate fingerprint go to the terminal only, never to
# the log (D19, D45(7)).
print_setup_code() {
	local rc=0
	say ""
	local env=(PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root CREDENTIALS_DIRECTORY="$CRED_DIR") url
	url=$(panel_url)
	# Only the printed URL depends on it; halvo prints a placeholder without.
	if valid_https_url "$url"; then
		env+=(HALVO_PUBLIC_URL="$url")
	fi
	env -i "${env[@]}" "$HALVO_BIN" setup code 2>>"$LOG_FILE" || rc=$?
	if ((rc != 0)); then
		say "No setup code was issued (exit $rc). If the setup is complete, sign in as usual;"
		say "otherwise run: sudo halvo setup code --regenerate"
	fi
}

print_next_steps() {
	cat <<'EOF'

When the wizard asks for them, run these on this server (D33):
  sudo halvo recovery init                 (the recovery words, shown once on this terminal)
  sudo halvo master-key export --out /root/halvo-master.key
Store both offline. Diagnostics: sudo halvo doctor
EOF
	log_only "printed the recovery and master-key steps"
}

# A version change must use the updater's preflight, dump and rollback
# journal. Check the recorded dpkg version even after a partial install.
refuse_version_change() {
	local requested=$1 installed repair_version repair_channel=stable
	installed=$(pkg_version halvo)
	if [[ -n "$installed" ]] && ! dpkg --compare-versions "$installed" eq "${requested/-/\~}"; then
		repair_version=${installed/\~/-}
		if valid_version "$repair_version"; then
			if [[ "$repair_version" == *-* ]]; then repair_channel=beta; fi
			say "To repair the installation, run the installer again with --channel $repair_channel --version $repair_version"
		fi
		die "halvo $installed differs from requested $requested. Start upgrades on the panel's Updates page (which runs halvo update apply). To roll back the last update, run: sudo halvo update rollback"
	fi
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
	check_memory 900
	check_disk "$STATE_DIR" 5
	# Before the first apt-get and before anything is changed (TASK-0251).
	check_dpkg_state
	make_work_dir
	if [[ -n "$OPT_VERSION" ]]; then
		refuse_version_change "$OPT_VERSION"
	elif [[ -n "$(pkg_version halvo)" ]]; then
		# Resolve an unpinned rerun before APT can repair any base tools.
		# A host that needs those tools repaired can pin its installed version.
		timed_step release-verification release_resolve "$OPT_RELEASE_URL" "$OPT_CHANNEL" "$OPT_VERSION" halvo
		refuse_version_change "$REL_VERSION"
	fi
	timed_step base-tools ensure_base_tools
	check_ports
	check_public_url
	# Everything is verified before a third-party repository or package is
	# added (review F2): only the distribution's base tools come first.
	if [[ -z "$REL_VERSION" ]]; then
		timed_step release-verification release_resolve "$OPT_RELEASE_URL" "$OPT_CHANNEL" "$OPT_VERSION" halvo
	fi
	refuse_version_change "$REL_VERSION"
	write_config
	repair_env_group
	timed_step postgres-and-panel-packages install_postgres
	refuse_version_change "$REL_VERSION"
	if ((PACKAGE_INSTALLED == 0)) && install_package halvo; then
		PACKAGE_INSTALLED=1
	fi
	ensure_panel_log_dir
	seed_update_cache
	timed_step database-logins setup_database
	timed_step migrations run_migrate
	timed_step panel-start-and-tls start_panel
	timed_step firewall check_panel_firewall
	print_setup_code
	print_next_steps
	log_only "---- finished"
}

main "$@"
