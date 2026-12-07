#!/usr/bin/env bats
# The Compose deployment (SPEC-0012 D14, D43, D45(4); AC-07; TASK-0117 AC 4):
# init.sh secrets, the PostgreSQL init script and the compose file.

load helpers

setup() {
	require_container
	C="$BATS_TEST_TMPDIR/compose"
	mkdir -p "$C"
	cp "$COMPOSE_DIR/init.sh" "$COMPOSE_DIR/postgres-init.sh" "$C/"
}

# AC: SPEC-0012 AC-07
@test "init.sh generates every secret once, owned by the container users, 0400" {
	run bash "$C/init.sh"
	[ "$status" -eq 0 ]
	[ "$(stat -c '%a %U' "$C/secrets")" = "700 root" ]
	local f
	for f in postgres-password halvo-owner-password halvo-password; do
		[ "$(stat -c '%a %u' "$C/secrets/$f")" = "400 999" ]
		grep -Eqx '[0-9a-f]{64}' "$C/secrets/$f"
	done
	for f in database-url database-owner-url master.key; do
		[ "$(stat -c '%a %u' "$C/secrets/$f")" = "400 65532" ]
	done
	[ "$(wc -c <"$C/secrets/master.key")" -eq 32 ]
	grep -qx "postgres://halvo:$(cat "$C/secrets/halvo-password")@postgres:5432/halvo" "$C/secrets/database-url"
	grep -qx "postgres://halvo_owner:$(cat "$C/secrets/halvo-owner-password")@postgres:5432/halvo" "$C/secrets/database-owner-url"
	# Two different logins with different passwords (D43).
	[ "$(cat "$C/secrets/halvo-password")" != "$(cat "$C/secrets/halvo-owner-password")" ]
	# Nothing secret on the terminal.
	refute_contains "$output" "$(cat "$C/secrets/halvo-password")"
	refute_contains "$output" "postgres://"
}

# AC: SPEC-0012 AC-07
@test "a re-run of init.sh keeps every secret" {
	bash "$C/init.sh" >/dev/null
	local before
	before=$(sha256sum "$C"/secrets/*)
	run bash "$C/init.sh"
	[ "$status" -eq 0 ]
	[ "$before" = "$(sha256sum "$C"/secrets/*)" ]
	refute_contains "$output" "Created"
	# A missing URL is rebuilt from the kept password.
	rm "$C/secrets/database-url"
	bash "$C/init.sh" >/dev/null
	grep -qx "postgres://halvo:$(cat "$C/secrets/halvo-password")@postgres:5432/halvo" "$C/secrets/database-url"
}

# AC: SPEC-0012 AC-07
@test "init.sh refuses foreign files, a symlinked secrets directory and non-root" {
	mkdir -p "$C/secrets"
	printf 'hunter2\n' >"$C/secrets/halvo-password"
	run bash "$C/init.sh"
	[ "$status" -eq 1 ]
	assert_contains "$output" "secrets/halvo-password was not written by init.sh"
	# Nothing is derived from a foreign password.
	[ ! -e "$C/secrets/database-url" ]
	rm -rf "$C/secrets"
	mkdir "$BATS_TEST_TMPDIR/elsewhere"
	ln -s "$BATS_TEST_TMPDIR/elsewhere" "$C/secrets"
	run bash "$C/init.sh"
	[ "$status" -eq 1 ]
	assert_contains "$output" "refusing the symbolic link"
	rm "$C/secrets"
	# A secrets directory someone else owns is refused (they could swap files).
	mkdir "$C/secrets"
	chown 65534:65534 "$C/secrets"
	run bash "$C/init.sh"
	[ "$status" -eq 1 ]
	assert_contains "$output" "is not owned by root"
	rmdir "$C/secrets"
	mkdir -p "$BATS_TEST_TMPDIR/nonroot"
	printf '#!/bin/sh\necho 1000\n' >"$BATS_TEST_TMPDIR/nonroot/id"
	chmod +x "$BATS_TEST_TMPDIR/nonroot/id"
	PATH="$BATS_TEST_TMPDIR/nonroot:$PATH" run bash "$C/init.sh"
	[ "$status" -eq 1 ]
	assert_contains "$output" "run as root"
}

# AC: SPEC-0012 AC-07
@test "the PostgreSQL init script creates both logins with passwords on standard input" {
	bash "$C/init.sh" >/dev/null
	local stubs="$BATS_TEST_TMPDIR/stubs"
	mkdir -p "$stubs"
	printf '#!/usr/bin/env bash\nprintf "%%s\\n" "$*" >"%s/psql.args"\ncat >"%s/psql.stdin"\n' "$BATS_TEST_TMPDIR" "$BATS_TEST_TMPDIR" >"$stubs/psql"
	chmod +x "$stubs/psql"
	sed "s|^SECRETS_DIR=/run/secrets$|SECRETS_DIR=$C/secrets|" "$C/postgres-init.sh" >"$C/init-test.sh"
	PATH="$stubs:$PATH" POSTGRES_USER=postgres run bash "$C/init-test.sh"
	[ "$status" -eq 0 ]
	local sql args
	sql=$(cat "$BATS_TEST_TMPDIR/psql.stdin")
	args=$(cat "$BATS_TEST_TMPDIR/psql.args")
	assert_contains "$sql" "\\set owner_pw $(cat "$C/secrets/halvo-owner-password")"
	assert_contains "$sql" "\\set runtime_pw $(cat "$C/secrets/halvo-password")"
	assert_contains "$sql" "CREATE ROLE halvo_owner WITH LOGIN CREATEROLE NOSUPERUSER NOCREATEDB NOINHERIT PASSWORD :'owner_pw';"
	assert_contains "$sql" "CREATE ROLE halvo WITH LOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB NOINHERIT PASSWORD :'runtime_pw';"
	assert_contains "$sql" "CREATE DATABASE halvo OWNER halvo_owner;"
	refute_contains "$args" "$(cat "$C/secrets/halvo-password")"
	assert_contains "$args" "ON_ERROR_STOP=1"
	# A missing secret stops the first start instead of creating no login.
	rm "$C/secrets/halvo-password"
	PATH="$stubs:$PATH" run bash "$C/init-test.sh"
	[ "$status" -eq 1 ]
	assert_contains "$output" "run ./init.sh"
}

# AC: SPEC-0012 AC-07
@test "the compose file pins PostgreSQL, keeps secrets out and gives the owner login only to migrate" {
	local y="$COMPOSE_DIR/compose.yaml"
	grep -q 'image: postgres:18\.[0-9]*-trixie@sha256:[0-9a-f]\{64\}$' "$y"
	run grep -Ei '(password|secret|key|url)[a-z_]*: *[^ ]*[A-Za-z0-9]{24,}' "$y"
	[ "$status" -eq 1 ]
	run grep -E '^[^#]*(HALVO_DATABASE(_OWNER)?_URL|HALVO_MASTER_KEY|HALVO_DEPLOYMENT|HALVO_SELF_UPDATE)' "$y"
	[ "$status" -eq 1 ]
	grep -q 'command: \["migrate", "--backup-dir", "/var/lib/halvo/backups/db"\]' "$y"
	# database-owner-url appears as a secret of migrate and in the secrets
	# list, never under the panel service.
	local panel
	panel=$(sed -n '/^  panel:$/,/^[a-z]/p' "$y")
	refute_contains "$panel" "database-owner-url"
	assert_contains "$(sed -n '/^  migrate:$/,/^  panel:$/p' "$y")" "source: database-owner-url"
	grep -qx 'secrets/' "$COMPOSE_DIR/.gitignore"
	# The panel image is an exact version, never latest (review F7), and
	# both panel containers run read-only without capabilities.
	grep -Eq '^  image: \$\{HALVO_IMAGE:-halvo-panel:[0-9]+\.[0-9]+\.[0-9]+\}$' "$y"
	run grep -n '^[^#]*latest' "$y"
	[ "$status" -eq 1 ]
	grep -q '^  read_only: true$' "$y"
	grep -q '^  cap_drop: \[ALL\]$' "$y"
	grep -q 'no-new-privileges:true' "$y"
	# The rollback pipes the dump without a terminal (review F8).
	run grep -n 'compose run' "$COMPOSE_DIR/README.md"
	[ "$status" -eq 0 ]
	refute_contains "$(grep 'compose run' "$COMPOSE_DIR/README.md" | grep -v -- ' -T ' || true)" "compose run"
}

# AC: SPEC-0012 AC-07
@test "env.example documents HALVO_DATABASE_OWNER_URL without a value and holds no secret" {
	local e="$COMPOSE_DIR/env.example"
	grep -qx 'HALVO_DATABASE_OWNER_URL=' "$e"
	run grep -E '^[A-Z_]+=.+' "$e"
	[ "$status" -eq 1 ]
}
