#!/usr/bin/env bash
# PostgreSQL init script of the Compose deployment (SPEC-0012 D14, D43;
# TASK-0117). The postgres image runs it once, as postgres, on an empty data
# directory (/docker-entrypoint-initdb.d/): it creates the owner login
# halvo_owner (owns the schemas and roles; used only by `halvo migrate`),
# the runtime login halvo (no CREATEROLE) and the database halvo owned by
# halvo_owner. The passwords come from the secrets ./init.sh wrote and reach
# psql on standard input only.
set -euo pipefail

SECRETS_DIR=/run/secrets

read_password() {
	local pw
	pw=$(head -c 128 -- "$SECRETS_DIR/$1")
	if [[ ! "$pw" =~ ^[0-9a-f]{64}$ ]]; then
		echo "halvo: $SECRETS_DIR/$1 is missing or malformed; run ./init.sh" >&2
		exit 1
	fi
	printf '%s' "$pw"
}

main() {
	local owner runtime
	owner=$(read_password halvo-owner-password)
	runtime=$(read_password halvo-password)
	{
		printf '\\set owner_pw %s\n\\set runtime_pw %s\n' "$owner" "$runtime"
		cat <<'SQL'
CREATE ROLE halvo_owner WITH LOGIN CREATEROLE NOSUPERUSER NOCREATEDB NOINHERIT PASSWORD :'owner_pw';
CREATE ROLE halvo WITH LOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB NOINHERIT PASSWORD :'runtime_pw';
CREATE DATABASE halvo OWNER halvo_owner;
SQL
	} | psql -X -q -v ON_ERROR_STOP=1 --username "${POSTGRES_USER:-postgres}" --dbname "${POSTGRES_DB:-postgres}"
}

main "$@"
