#!/usr/bin/env bash
# Generates the secrets of the Compose deployment into ./secrets/ (SPEC-0012
# D14, D43, D45(4); TASK-0117). Run it once as root before the first
# `docker compose up -d`; a re-run keeps every existing file.
#
#   postgres-password      PostgreSQL superuser (postgres container only)
#   halvo-owner-password   owner login halvo_owner (postgres init script)
#   halvo-password         runtime login halvo (postgres init script)
#   database-owner-url     owner URL for `halvo migrate` (migrate only)
#   database-url           runtime URL of the panel
#   master.key             the panel's 32-byte master key
#
# The files are 0400: the PostgreSQL ones owned by the postgres image's
# user (999), the panel's by its user (65532). A Docker with userns-remap
# runs both users under shifted host IDs, so the files get those owners
# (TASK-0701); a re-run corrects them. No secret is printed or logged.
set -euo pipefail
umask 077

SECRETS_DIR="$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/secrets"
POSTGRES_UID=999
PANEL_UID=65532
# The host IDs of root in the containers (find_user_remap).
UID_SHIFT=0
GID_SHIFT=0

die() {
	printf 'Error: %s\n' "$*" >&2
	exit 1
}

random_hex() {
	od -An -tx1 -N 32 /dev/urandom | tr -d ' \n'
}

# find_user_remap reads the shift of the container users from Docker. With
# userns-remap, Docker keeps its data in <data root>/<uid>.<gid>, named after
# the host IDs that root in a container has.
find_user_remap() {
	local info
	command -v docker >/dev/null || return 0
	if ! info=$(docker info --format '{{range .SecurityOptions}}{{println .}}{{end}}{{.DockerRootDir}}' 2>/dev/null); then
		printf 'Docker does not answer. If it uses userns-remap, start it and run init.sh again.\n' >&2
		return 0
	fi
	grep -qE '^name=userns(,|$)' <<<"$info" || return 0
	[[ "${info##*/}" =~ ^([0-9]{1,10})\.([0-9]{1,10})$ ]] ||
		die "Docker uses userns-remap, but its data directory does not name the host IDs: ${info##*$'\n'}"
	UID_SHIFT=${BASH_REMATCH[1]}
	GID_SHIFT=${BASH_REMATCH[2]}
	printf 'Docker uses userns-remap: the secret files get the host IDs of the container users.\n'
}

# put NAME UID writes standard input to NAME only if NAME does not exist, and
# gives the file to the container user UID.
put() {
	local target="$SECRETS_DIR/$1" owner="$((UID_SHIFT + $2)):$((GID_SHIFT + $2))" tmp
	if [[ -e "$target" || -L "$target" ]]; then
		cat >/dev/null
		[[ -L "$target" ]] || chown "$owner" -- "$target"
		return 0
	fi
	tmp=$(mktemp "$SECRETS_DIR/.$1.XXXXXXXX")
	cat >"$tmp"
	chown "$owner" -- "$tmp"
	chmod 0400 -- "$tmp"
	mv -n -- "$tmp" "$target"
	rm -f -- "$tmp"
	printf 'Created secrets/%s\n' "$1"
}

# password NAME prints the hex password of NAME (written by this script).
password() {
	local pw
	pw=$(head -c 128 -- "$SECRETS_DIR/$1")
	[[ "$pw" =~ ^[0-9a-f]{64}$ ]] || die "secrets/$1 was not written by init.sh; remove it and run init.sh again"
	printf '%s' "$pw"
}

main() {
	(($# == 0)) || die "usage: sudo ./init.sh"
	[[ "$(id -u)" == 0 ]] || die "run as root (sudo ./init.sh): the secret files get the containers' users"
	[[ ! -L "$SECRETS_DIR" ]] || die "refusing the symbolic link $SECRETS_DIR"
	mkdir -p -- "$SECRETS_DIR"
	# Whoever owns the directory could swap the files in it.
	[[ "$(stat -c '%u' -- "$SECRETS_DIR")" == 0 ]] || die "$SECRETS_DIR is not owned by root; remove it or chown root:root it"
	chmod 0700 -- "$SECRETS_DIR"
	find_user_remap
	local name owner runtime
	for name in postgres-password halvo-owner-password halvo-password; do
		random_hex | put "$name" "$POSTGRES_UID"
	done
	head -c 32 /dev/urandom | put master.key "$PANEL_UID"
	owner=$(password halvo-owner-password)
	runtime=$(password halvo-password)
	printf 'postgres://halvo_owner:%s@postgres:5432/halvo\n' "$owner" | put database-owner-url "$PANEL_UID"
	printf 'postgres://halvo:%s@postgres:5432/halvo\n' "$runtime" | put database-url "$PANEL_UID"
	printf 'Secrets are in %s. Keep a copy of master.key offline: without it the\n' "$SECRETS_DIR"
	printf 'encrypted secrets in the database cannot be read.\n'
}

main "$@"
