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
# user (999), the panel's by its user (65532). Nothing is printed or logged.
set -euo pipefail
umask 077

SECRETS_DIR="$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/secrets"
POSTGRES_UID=999
PANEL_UID=65532

die() {
	printf 'Error: %s\n' "$*" >&2
	exit 1
}

random_hex() {
	od -An -tx1 -N 32 /dev/urandom | tr -d ' \n'
}

# put NAME UID writes standard input to NAME only if NAME does not exist.
put() {
	local target="$SECRETS_DIR/$1" tmp
	if [[ -e "$target" || -L "$target" ]]; then
		cat >/dev/null
		return 0
	fi
	tmp=$(mktemp "$SECRETS_DIR/.$1.XXXXXXXX")
	cat >"$tmp"
	chown "$2:$2" -- "$tmp"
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
