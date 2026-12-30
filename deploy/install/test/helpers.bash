# Shared helpers of the installer tests (TASK-0117, SPEC-0012 AC-07).
#
# The tests run as root in a disposable container of each supported
# distribution (Ubuntu 24.04/26.04, Debian 12/13) without systemd:
#
#   docker run --rm -v "$PWD":/src -w /src ubuntu:24.04 bash -c \
#     'apt-get update -qq && apt-get install -y -qq bats >/dev/null && bats deploy/install/test'
#
# A test sources a script without its last line (`main "$@"`), points every
# path variable into a temporary root and puts stubs for the package
# manager, systemd, PostgreSQL, halvo and halvod first in PATH. Signatures
# are real: the release fixtures are signed with a throwaway minisign key
# made with OpenSSL, and the scripts verify them with OpenSSL.

REPO_ROOT="$(cd "$BATS_TEST_DIRNAME/../../.." && pwd)"
INSTALL_DIR="$REPO_ROOT/deploy/install"
COMPOSE_DIR="$REPO_ROOT/deploy/compose"

# require_container refuses to run on a developer machine: the tests create
# users, files owned by root and stubs of system tools.
require_container() {
	if [[ "$(id -u)" != 0 || ! (-e /.dockerenv || -e /run/.containerenv) ]]; then
		echo "run the installer tests as root in a disposable container (see helpers.bash)" >&2
		return 1
	fi
	if ! command -v openssl >/dev/null 2>&1; then
		DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openssl >/dev/null 2>&1 ||
			{ echo "openssl is needed (apt-get install openssl)" >&2; return 1; }
	fi
	getent group halvo >/dev/null || groupadd --system halvo
	getent passwd halvo >/dev/null || useradd --system --gid halvo --no-create-home --shell /usr/sbin/nologin halvo
}

# fail prints a message and fails the test.
fail() {
	printf '%s\n' "$*" >&2
	return 1
}

assert_contains() {
	[[ "$1" == *"$2"* ]] || fail "expected to contain: $2"$'\n'"actual: $1"
}

refute_contains() {
	[[ "$1" != *"$2"* ]] || fail "expected not to contain: $2"$'\n'"actual: $1"
}

# setup_root creates the temporary root T and the stub directory.
setup_root() {
	T="$BATS_TEST_TMPDIR/root"
	STUBS="$BATS_TEST_TMPDIR/stubs"
	STUBLOG="$T/stub.log"
	REAL_OPENSSL="$(command -v openssl)"
	mkdir -p "$T"/{etc/apt/sources.list.d,etc/apt/keyrings,var/log,var/lib,var/tmp,run,proc,sys/fs/cgroup,run/systemd/system,dpkg,pg/roles,pg/db,release,usr/bin,usr/share/halvo,snap/bin} "$STUBS"
	: >"$STUBLOG"
	: >"$T/etc/apt/sources.list"
	cat >"$T/etc/os-release" <<'EOF'
PRETTY_NAME="Ubuntu 24.04.3 LTS"
NAME="Ubuntu"
VERSION_ID="24.04"
VERSION_CODENAME=noble
ID=ubuntu
EOF
	printf 'MemTotal:        4030000 kB\nMemFree:          200000 kB\n' >"$T/proc/meminfo"
	printf 'cpuset cpu io memory pids\n' >"$T/sys/fs/cgroup/cgroup.controllers"
	export T STUBS STUBLOG REAL_OPENSSL
	export ARCH_OUT=amd64 ID_U=0 DF_AVAIL_KIB=104857600 BUSY_PORTS="" SYSTEMCTL_ACTIVE=1 SETUP_RC=0 FS_TYPE=ext4 FS_OPTIONS=rw,relatime
	export RELEASE_BASE="https://releases.test" PANEL_HEALTH_RC=0 PANEL_TRUSTED_RC=0
	make_stubs
	PATH="$STUBS:$PATH"
}

# point_paths rewrites the path variables of a sourced script into T.
point_paths() {
	OS_RELEASE_FILE="$T/etc/os-release"
	MEMINFO_FILE="$T/proc/meminfo"
	CGROUP_CONTROLLERS_FILE="$T/sys/fs/cgroup/cgroup.controllers"
	SYSTEMD_RUN_DIR="$T/run/systemd/system"
	APT_SOURCES_DIR="$T/etc/apt/sources.list.d"
	APT_SOURCES_LIST="$T/etc/apt/sources.list"
	APT_KEYRINGS_DIR="$T/etc/apt/keyrings"
	ETC_DIR="$T/etc/halvo"
	CRED_DIR="$T/etc/halvo/credentials"
	STATE_DIR="$T/var/lib/halvo"
	WORK_PARENT="$T/var/tmp"
	DPKG_DIR="$T/var/lib/dpkg"
	PROC_LOCKS_FILE="$T/proc/locks"
	UPDATE_DIR="$T/var/lib/halvo-update"
	RUN_DIR="$T/run"
	PGDG_KEY_FILE="$T/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc"
	PANEL_LOG_DIR="$T/var/log/halvo"
	DOCKER_KEY_FILE="$T/etc/apt/keyrings/docker.asc"
	DOCKER_DAEMON_JSON="$T/etc/docker/daemon.json"
	PANEL_TRUST_DIR="$T/etc/halvo/panel-trust"
	SNAP_DOCKER="$T/snap/bin/docker"
	UFW_CONF_FILE="$T/etc/ufw/ufw.conf"
	UFW_DEFAULTS_FILE="$T/etc/default/ufw"
	UFW_RULES_FILES=("$T/etc/ufw/user.rules" "$T/etc/ufw/user6.rules")
	HALVO_BIN="$STUBS/halvo"
	HALVOD_BIN="$STUBS/halvod"
	DEFAULT_SERVERS_DIR="$T/var/lib/halvo/servers"
	OPT_SERVERS_DIR="$DEFAULT_SERVERS_DIR"
	DEFAULT_RELEASE_URL="$RELEASE_BASE"
	OPT_RELEASE_URL="$RELEASE_BASE"
	HALVO_RELEASE_KEYS=("$(cat "$BATS_TEST_TMPDIR/key/pub")")
	export ETC_DIR CRED_DIR STATE_DIR
}

# load_script NAME sources deploy/install/NAME without its last line and
# without its top-level strict mode (run_main applies it).
load_script() {
	local f="$INSTALL_DIR/$1"
	[[ "$(tail -n 1 "$f")" == 'main "$@"' ]] || fail "$1 must end with main \"\$@\""
	# shellcheck disable=SC1090
	source <(sed -e '$d' -e 's/^set -euo pipefail$/: strict mode in run_main/' "$f")
	INSTALL_LOG="$T/var/log/install.log"
	point_paths
	if [[ "$1" == node.sh ]]; then
		# SPEC-0012 D53: halvod's own state root, separate from the panel's.
		DAEMON_STATE_DIR="$T/var/lib/halvod"
		DEFAULT_SERVERS_DIR="$DAEMON_STATE_DIR/servers"
		OPT_SERVERS_DIR="$DEFAULT_SERVERS_DIR"
		export DAEMON_STATE_DIR
		DAEMON_UPDATE_DIR="$DAEMON_STATE_DIR"
		INDEX_STATE="$DAEMON_UPDATE_DIR/update-index-state.json"
		TTY_DEVICE="$T/no-tty"
		DAEMON_TLS_DIR="$T/etc/halvo/halvod-tls"
		ROOTLESS_HOME="$T/var/lib/halvo-docker"
		ROOTLESS_MARKER="$DAEMON_STATE_DIR/.docker-rootless-by-halvo"
		SYSTEMD_UNIT_DIR="$T/etc/systemd/system"
		MODULES_LOAD_DIR="$T/etc/modules-load.d"
	else
		INDEX_STATE="$UPDATE_DIR/private/index-state.json"
	fi
}

# run_main ARGS... runs the loaded script's main as the script does (strict
# mode) in bats' run subshell, so exit and traps stay there.
run_main() {
	run strict main "$@"
}

strict() {
	set -euo pipefail
	"$@"
}

# set_knob NAME=VALUE sets a stub knob that survives env -i.
set_knob() {
	printf '%s\n' "$1" >>"$T/knobs"
}

# write_stub NAME creates an executable stub from standard input; every
# call appends "NAME ARGS" to $STUBLOG.
write_stub() {
	{
		printf '#!/usr/bin/env bash\n'
		# The scripts run some commands under env -i: the stubs carry their
		# own copy of the test root.
		printf 'T=%q STUBLOG=%q\n' "$T" "$STUBLOG"
		printf ': "${ETC_DIR:=$T/etc/halvo}" "${CRED_DIR:=$T/etc/halvo/credentials}" "${STATE_DIR:=$T/var/lib/halvo}" "${DAEMON_STATE_DIR:=$T/var/lib/halvod}"\n'
		# Knobs that must survive env -i (set_knob).
		printf '[[ ! -f "$T/knobs" ]] || source "$T/knobs"\n'
		printf 'printf "%%s\\n" "%s $*" >>"$STUBLOG"\n' "$1"
		cat
	} >"$STUBS/$1"
	chmod +x "$STUBS/$1"
}

make_stubs() {
	write_stub id <<'STUB'
if [[ "${1:-}" == -u ]]; then echo "$ID_U"; else exec /usr/bin/id "$@"; fi
STUB
	write_stub dpkg <<'STUB'
case "$1" in
--print-architecture) echo "$ARCH_OUT" ;;
--compare-versions) exec /usr/bin/dpkg "$@" ;;
*) exit 0 ;;
esac
STUB
	write_stub dpkg-query <<'STUB'
pkg=${!#}
[[ -f "$T/dpkg/$pkg" ]] || exit 1
case "$*" in
*Status*) printf 'install ok installed' ;;
*Version*) cat "$T/dpkg/$pkg" ;;
esac
STUB
	write_stub apt-get <<'STUB'
[[ "${APT_FAIL:-}" != "$1" ]] || exit 100
[[ "$1" == install ]] || exit 0
for a in "$@"; do
	case "$a" in
	-* | install) ;;
	*.deb)
		# A dependency or network failure of the package install.
		[[ "${APT_FAIL_DEB:-}" != 1 ]] || exit 100
		pkg=$(sed -n 's/^package=//p' "$a")
		ver=$(sed -n 's/^version=//p' "$a")
		printf '%s' "$ver" >"$T/dpkg/$pkg"
		if [[ "$pkg" == halvo ]]; then
			# postinst (TASK-0113): master key and configuration only if missing.
			mkdir -p "$CRED_DIR"
			[[ -e "$CRED_DIR/master.key" ]] || { head -c 32 /dev/urandom >"$CRED_DIR/master.key"; chmod 0600 "$CRED_DIR/master.key"; }
			[[ -e "$ETC_DIR/halvo.env" ]] || printf '# template\n' >"$ETC_DIR/halvo.env"
			[[ -e "$ETC_DIR/update.env" ]] || printf 'HALVO_UPDATE_BASE_URL=https://get.halvo.dev\n' >"$ETC_DIR/update.env"
		fi
		if [[ "$pkg" == halvod ]]; then
			[[ -e "$ETC_DIR/halvod.env" ]] || printf '# template\n' >"$ETC_DIR/halvod.env"
		fi
		;;
	*) printf '1.0' >"$T/dpkg/$a" ;;
	esac
done
STUB
	write_stub systemctl <<'STUB'
case "$1" in
is-active)
	# A successful restart transitions the fake service to active.
	[[ -f "$T/halvod-started" || "$SYSTEMCTL_ACTIVE" == 0 ]] || exit 3 ;;
show) echo 1234 ;;
restart)
	case "${2:-}" in
	halvod.service) touch "$T/halvod-started" ;;
	docker.service) exit "${DOCKER_RESTART_RC:-0}" ;;
	esac
	;;
*) exit 0 ;;
esac
STUB
	write_stub ss <<'STUB'
if [[ "$1" == -Hltnp ]]; then
	echo 'LISTEN 0 4096 *:8443 *:* users:(("halvod",pid=1234,fd=5))'
	exit 0
fi
for p in $BUSY_PORTS; do
	if [[ "${2:-}" == "sport = :$p" ]]; then echo "LISTEN 0 4096 0.0.0.0:$p 0.0.0.0:*"; fi
done
exit 0
STUB
	write_stub df <<'STUB'
printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 200000000 1000 %s 1%% /\n' "$DF_AVAIL_KIB"
STUB
	write_stub findmnt <<'STUB'
case "$*" in
*FSTYPE*) echo "$FS_TYPE" ;;
*OPTIONS*) echo "$FS_OPTIONS" ;;
esac
STUB
	write_stub hostname <<'STUB'
echo "192.0.2.10 2001:db8::10"
STUB
	write_stub pg_lsclusters <<'STUB'
echo "18  main    5432 online postgres /var/lib/postgresql/18/main /var/log/postgresql/postgresql-18-main.log"
STUB
	write_stub sleep <<'STUB'
exit 0
STUB
	# runuser: psql as postgres works on a file-based role store; any
	# other command runs.
	write_stub runuser <<'STUB'
user=$2
shift 3
if [[ "$user" == postgres && "$1" == psql ]]; then
	args="$*"
	if [[ "$args" == *"pg_roles WHERE rolname = '"* ]]; then
		r=${args##*rolname = \'}
		r=${r%%\'*}
		if [[ -e "$T/pg/roles/$r" ]]; then echo 1; fi
		exit 0
	fi
	if [[ "$args" == *"pg_database WHERE datname = 'halvo'"* ]]; then
		if [[ -e "$T/pg/db/halvo" ]]; then echo 1; fi
		exit 0
	fi
	sql=$(cat)
	printf '%s\n' "$sql" >>"$T/pg/stdin.log"
	if [[ "$sql" =~ (CREATE|ALTER)\ ROLE\ ([a-z_]+)\ WITH\ ([A-Z ]+[A-Z]) ]]; then
		attrs=${BASH_REMATCH[3]}
		printf '%s\n' "${attrs% PASSWORD}" >"$T/pg/roles/${BASH_REMATCH[2]}"
	fi
	if [[ "$sql" == *"CREATE DATABASE halvo OWNER halvo_owner"* ]]; then : >"$T/pg/db/halvo"; fi
	exit 0
fi
exec "$@"
STUB
	write_stub halvo <<'STUB'
case "$1 ${2:-}" in
"migrate ")
	env | cut -d= -f1 | sort | tr '\n' ' ' >"$T/migrate.env"
	ls -d "$T"/run/halvo-migrate.* >"$T/migrate.during" 2>/dev/null || true
	if [[ -n "${MIGRATE_SIGNAL:-}" ]]; then kill "-$MIGRATE_SIGNAL" "$PPID"; exit 0; fi
	[[ "${MIGRATE_RC:-0}" == 0 ]] || exit "$MIGRATE_RC"
	for f in database-url database-owner-url master.key; do
		[[ -r "$CREDENTIALS_DIRECTORY/$f" ]] || { echo "missing $f" >&2; exit 1; }
	done
	stat -c '%a %U' "$CREDENTIALS_DIRECTORY" "$CREDENTIALS_DIRECTORY/database-owner-url" >"$T/migrate.dir"
	echo "migrated"
	;;
"setup code")
	if [[ "${SETUP_RC:-0}" != 0 ]]; then echo "setup_completed" >&2; exit "$SETUP_RC"; fi
	echo "Open the setup wizard: ${HALVO_PUBLIC_URL:-${HALVO_INITIAL_PUBLIC_URL:-https://SERVER-ADDRESS}}/setup"
	echo "Setup code: K7Q2-M9X4-PW3D (valid until 2026-11-27T12:00:00Z)"
	echo '{"msg":"setup code issued"}' >&2
	;;
*) exit 0 ;;
esac
STUB
	write_stub halvod <<'STUB'
case "$1" in
setup-docker)
	[[ "$2" == --fresh-install ]] || exit 2
	config=${3:-"--config=$T/etc/docker/daemon.json"}
	config=${config#--config=}
	settings='{"userns-remap":"default","userland-proxy":false}'
	if [[ -f "$config" && "$(cat "$config")" == "$settings" ]]; then exit 0; fi
	mkdir -p "$(dirname "$config")"
	printf '%s\n' "$settings" >"$config.new"
	mv "$config.new" "$config"
	;;
enroll)
	for a in "$@"; do
		case "$a" in --token-file=*) cp "${a#--token-file=}" "$T/enroll.token" ;; esac
	done
	env | cut -d= -f1 | sort | tr '\n' ' ' >"$T/enroll.env"
	env | grep '^SSL_CERT_DIR=' >"$T/enroll.trust" || true
	[[ "${ENROLL_RC:-0}" == 0 ]] || exit "$ENROLL_RC"
	# Like the pre-D53 halvod, the stub narrows the state directory it is
	# given (--state-dir, default halvod's own root), so a test sees
	# node.sh pointing halvod at the panel's /var/lib/halvo.
	state=$DAEMON_STATE_DIR
	for a in "$@"; do
		case "$a" in --state-dir=*) state=${a#--state-dir=} ;; esac
	done
	mkdir -p "$state"
	chmod 0700 "$state"
	# TASK-0186: halvod enroll --fingerprint keeps the pin in node.json.
	fp=""
	for a in "$@"; do
		case "$a" in --fingerprint=*) fp=${a#--fingerprint=} ;; esac
	done
	if [[ -n "$fp" ]]; then
		printf '{"panel_fingerprint":"%s"}\n' "$fp" >"$state/node.json"
	else
		echo "{}" >"$state/node.json"
	fi
	: >"$state/node.key"
	;;
doctor)
	env | grep '^SSL_CERT_DIR=' >"$T/doctor.trust" || true
	echo "docker: ok"
	echo "quota: measured (warning)"
	exit "${DOCTOR_RC:-1}"
	;;
*) exit 0 ;;
esac
STUB
	# curl: the release host is a directory below $T/release; the local
	# health check succeeds; the panel answers with PANEL_HEALTH_RC, and a
	# check without --cacert also needs a publicly trusted certificate.
	write_stub curl <<'STUB'
out="" url="" cacert="" wfmt=""
while (($# > 0)); do
	case "$1" in
	-o) out=$2; shift ;;
	--url) url=$2; shift ;;
	--cacert) cacert=$2; shift ;;
	-w) wfmt=$2; shift ;;
	--max-filesize | --max-time | --connect-timeout | --retry | --proto) shift ;;
	esac
	shift
done
printf '%s\n' "$url" >>"$T/curl-urls.log"
# fetch streams the body to stdout and asks for the redirect target on
# stderr (TASK-0337 AC-03); CURL_WARN adds a warning line before it.
[[ -z "${CURL_WARN:-}" ]] || printf 'Warning: %s\n' "$CURL_WARN" >&2
# A file below $T/redirect/<host>/<path> answers with a redirect to its content.
redir="$T/redirect/${url#https://}"
if [[ -f "$redir" ]]; then
	[[ "$out" == - && "${wfmt:-}" == '%{stderr}\nredirect:%{redirect_url}' ]] || exit 47
	printf '\nredirect:%s' "$(cat "$redir")" >&2
	exit 0
fi
# CURL_ENDLESS=<suffix>: a URL ending in it streams without end and
# without a Content-Length, which curl < 8.4 does not cap.
if [[ -n "${CURL_ENDLESS:-}" && "$url" == *"$CURL_ENDLESS" ]]; then
	cat /dev/zero
	exit $?
fi
for base in "$RELEASE_BASE" ${RELEASE_ASSET_BASES:-}; do
	if [[ "$url" == "$base"/* ]]; then
		src="$T/release/${url#"$base"/}"
		[[ -f "$src" ]] || exit 22
		if [[ "$out" == - ]]; then cat "$src"; else cp "$src" "$out"; fi
		[[ "${wfmt:-}" != '%{stderr}\nredirect:%{redirect_url}' ]] || printf '\nredirect:' >&2
		exit 0
	fi
done
if [[ "$url" == https://127.0.0.1:* ]]; then exit 0; fi
[[ "$PANEL_HEALTH_RC" == 0 ]] || exit "$PANEL_HEALTH_RC"
[[ -n "$cacert" ]] || exit "$PANEL_TRUSTED_RC"
exit 0
STUB
	# openssl: s_client prints PANEL_CERT; everything else is real.
	write_stub openssl <<'STUB'
if [[ "$1" == s_client ]]; then cat "$PANEL_CERT"; exit 0; fi
exec "$REAL_OPENSSL" "$@"
STUB
}

# ufw_stub [enabled] installs a ufw whose "allow PORT/tcp" writes the tuple
# comment ufw keeps in user.rules (unless the knob UFW_ALLOW_NOOP=1); with
# "enabled", ufw.conf says ENABLED=yes and the input policy is DROP.
ufw_stub() {
	mkdir -p "$T/etc/ufw" "$T/etc/default"
	: >"$T/etc/ufw/user.rules"
	: >"$T/etc/ufw/user6.rules"
	printf 'DEFAULT_INPUT_POLICY="DROP"\n' >"$T/etc/default/ufw"
	if [[ "${1:-}" == enabled ]]; then
		printf 'ENABLED=yes\nLOGLEVEL=low\n' >"$T/etc/ufw/ufw.conf"
	else
		printf 'ENABLED=no\n' >"$T/etc/ufw/ufw.conf"
	fi
	write_stub ufw <<'STUB'
if [[ "$1" == allow && "${UFW_ALLOW_NOOP:-0}" != 1 ]]; then
	p=${2%/tcp}
	printf '### tuple ### allow tcp %s 0.0.0.0/0 any 0.0.0.0/0 in\n' "$p" >>"$T/etc/ufw/user.rules"
fi
exit 0
STUB
}

# firewalld_stub [running] installs a firewall-cmd that keeps its runtime
# and permanent ports in $T/firewalld.{runtime,permanent}.
firewalld_stub() {
	: >"$T/firewalld.runtime"
	: >"$T/firewalld.permanent"
	set_knob "FIREWALLD_STATE=${1:-not-running}"
	write_stub firewall-cmd <<'STUB'
store="$T/firewalld.runtime"
for a in "$@"; do
	case "$a" in
	--state)
		if [[ "$FIREWALLD_STATE" == running ]]; then echo running; exit 0; fi
		echo "not running"; exit 252 ;;
	--permanent) store="$T/firewalld.permanent" ;;
	--reload) exit 0 ;;
	--query-port=*) grep -qx "${a#--query-port=}" "$T/firewalld.runtime" && { echo yes; exit 0; }; echo no; exit 1 ;;
	--query-service=*) grep -qx "service:${a#--query-service=}" "$T/firewalld.runtime" && { echo yes; exit 0; }; echo no; exit 1 ;;
	esac
done
for a in "$@"; do
	case "$a" in --add-port=*) [[ "${FIREWALLD_ADD_NOOP:-0}" == 1 ]] || printf '%s\n' "${a#--add-port=}" >>"$store" ;; esac
done
echo success
STUB
}

# --- release fixtures, signed with a throwaway minisign key ---

# make_key creates the key pair in $BATS_TEST_TMPDIR/key (pub is the
# minisign public key line: base64 of "Ed" + key ID + raw key).
make_key() {
	local k=${1:-$BATS_TEST_TMPDIR/key}
	mkdir -p "$k"
	"$REAL_OPENSSL" genpkey -algorithm ED25519 -out "$k/sk.pem" 2>/dev/null
	"$REAL_OPENSSL" pkey -in "$k/sk.pem" -pubout -outform DER 2>/dev/null | tail -c 32 >"$k/raw"
	head -c 8 /dev/urandom >"$k/id"
	{
		printf 'Ed'
		cat "$k/id" "$k/raw"
	} | base64 -w0 >"$k/pub"
	od -An -tx1 -v "$k/id" | tr -d ' \n' >"$k/id.hex"
}

# key_id_string prints the key ID as minisign does (big-endian hex).
key_id_string() {
	local h out=""
	h=$(cat "${SIGN_KEY:-$BATS_TEST_TMPDIR/key}/id.hex")
	while [[ -n "$h" ]]; do
		out="${h:0:2}$out"
		h=${h:2}
	done
	printf '%s' "$out" | tr 'a-f' 'A-F'
}

# sign FILE [ALG] writes FILE.sigs (one prehashed "ED" signature, or the
# given algorithm bytes, e.g. Ed for legacy).
sign() {
	local file=$1 alg=${2:-ED} k=${SIGN_KEY:-$BATS_TEST_TMPDIR/key} w="$BATS_TEST_TMPDIR/signwork" tc
	mkdir -p "$w"
	if [[ "$alg" == ED ]]; then
		"$REAL_OPENSSL" dgst -blake2b512 -binary -out "$w/msg" "$file"
	else
		cp "$file" "$w/msg"
	fi
	"$REAL_OPENSSL" pkeyutl -sign -inkey "$k/sk.pem" -rawin -in "$w/msg" -out "$w/sig"
	tc="timestamp:1763596800	file:$(basename "$file")	hashed"
	{
		cat "$w/sig"
		printf '%s' "$tc"
	} >"$w/gmsg"
	"$REAL_OPENSSL" pkeyutl -sign -inkey "$k/sk.pem" -rawin -in "$w/gmsg" -out "$w/gsig"
	printf '{\n  "signatures": [\n    {\n      "alg": "minisign-ed25519",\n      "key_id": "%s",\n      "signature": "%s",\n      "trusted_comment": "%s",\n      "global_signature": "%s"\n    }\n  ]\n}' \
		"$(key_id_string)" \
		"$({ printf '%s' "$alg"; cat "$k/id" "$w/sig"; } | base64 -w0)" \
		"${tc//	/\\t}" \
		"$(base64 -w0 <"$w/gsig")" >"$file.sigs"
}

iso() {
	date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ
}

# make_release VERSION [CHANNEL] builds a signed release below
# $T/release: index, manifest and one halvo and one halvod package per
# supported codename for amd64 and arm64. Variables tweak it:
# REL_ISSUED, REL_EXPIRES (epoch), REL_PRODUCT.
make_release() {
	local v=$1 ch=${2:-stable} r="$T/release" now arts="" sep="" pkg cn arch name sha size msha
	now=$(date -u +%s)
	mkdir -p "$r/channels" "$r/releases/$v"
	for pkg in halvo halvod; do
		for cn in noble resolute bookworm trixie; do
			for arch in amd64 arm64; do
				name="${pkg}_${v}_${cn}_${arch}.deb"
				printf 'package=%s\nversion=%s\ncodename=%s\narch=%s\n' "$pkg" "${v/-/\~}" "$cn" "$arch" >"$r/releases/$v/$name"
				sha=$(sha256sum "$r/releases/$v/$name" | cut -d' ' -f1)
				size=$(wc -c <"$r/releases/$v/$name" | tr -d ' ')
				arts+="$sep"$'\n    {\n'"      \"name\": \"$name\","$'\n'"      \"kind\": \"deb\","$'\n'"      \"os\": \"linux\","$'\n'"      \"arch\": \"$arch\","$'\n'"      \"distro\": \"$cn\","$'\n'"      \"url\": \"$name\","$'\n'"      \"size\": $size,"$'\n'"      \"sha256\": \"$sha\""$'\n    }'
				sep=","
			done
		done
	done
	cat >"$r/releases/$v/manifest.json" <<EOF
{
  "schema": 1,
  "product": "${REL_PRODUCT:-halvo}",
  "version": "$v",
  "channel": "${REL_MANIFEST_CHANNEL:-$ch}",
  "released_at": "$(iso "$now")",
  "min_upgrade_from": "0.1.0",
  "contract_version": "v1.9",
  "changelog": "Halvo $v\n\u003cfixes\u003e",
  "artifacts": [$arts
  ]
}
EOF
	sign "$r/releases/$v/manifest.json"
	msha=$(sha256sum "$r/releases/$v/manifest.json" | cut -d' ' -f1)
	cat >"$r/channels/$ch.json" <<EOF
{
  "schema": 1,
  "channel": "$ch",
  "latest": "$v",
  "releases": [
    {
      "version": "$v",
      "manifest_sha256": "$msha"
    }
  ],
  "issued_at": "$(iso "${REL_ISSUED:-$((now - 3600))}")",
  "expires_at": "$(iso "${REL_EXPIRES:-$((now + 86400 * 20))}")"
}
EOF
	sign "$r/channels/$ch.json"
}
