#!/usr/bin/env bats
# The panel installer end to end with stubbed system tools (SPEC-0012 D18,
# D19, D31, D33, D42, D43, D45(7); AC-07; TASK-0117 AC 1–5).

load helpers

setup() {
	require_container
	setup_root
	make_key
	make_release 1.2.3
	load_script install.sh
}

# Task: TASK-0515 AC-02
@test "the panel installer installs a pinned rc from beta without a stable index" {
	rm "$T/release/channels/stable.json" "$T/release/channels/stable.json.sigs"
	make_release 1.0.0-rc.1 beta
	run_main --channel stable
	[ "$status" -eq 1 ]
	assert_contains "$output" "--channel beta"
	[ ! -e "$T/dpkg/halvo" ]
	run_main --channel beta --version 1.0.0-rc.1
	[ "$status" -eq 0 ] || fail "$output"
	[ "$(cat "$T/dpkg/halvo")" = '1.0.0~rc.1' ]
	grep -qx 'HALVO_INITIAL_UPDATE_CHANNEL=beta' "$ETC_DIR/halvo.env"
	grep -q '"channels":{"beta":' "$UPDATE_DIR/private/index-state.json"
}

# Task: TASK-0515 AC-03
@test "panel reruns refuse an upgrade before APT, systemd or PostgreSQL can change anything" {
	run_main
	[ "$status" -eq 0 ] || fail "$output"
	make_release 1.2.4
	# Force a base-tools repair if the guard runs too late.
	rm "$T/dpkg/curl"
	for target in explicit latest; do
		: >"$STUBLOG"
		args=()
		if [[ "$target" == explicit ]]; then args=(--version 1.2.4); fi
		run_main "${args[@]}"
		[ "$status" -eq 1 ]
		assert_contains "$output" "halvo 1.2.3 differs from requested 1.2.4"
		assert_contains "$output" "halvo update apply"
		assert_contains "$output" "--channel stable --version 1.2.3"
		[ "$(cat "$T/dpkg/halvo")" = 1.2.3 ]
		[ ! -e "$T/dpkg/curl" ]
		if grep -E '^(apt-get |systemctl (start|restart|enable) |runuser )' "$STUBLOG"; then
			fail "a refused rerun invoked a mutating command"
		fi
	done
	make_release 1.2.3
	: >"$STUBLOG"
	run_main --version 1.2.3
	[ "$status" -eq 0 ] || fail "$output"
	[ -e "$T/dpkg/curl" ]
	assert_contains "$output" "halvo 1.2.3 is installed already"
}

# Task: TASK-0515 AC-03
@test "an interrupted prerelease install points to and accepts a same-version repair" {
	make_release 1.0.0-rc.1 beta
	set_knob MIGRATE_RC=1
	run_main --channel beta --version 1.0.0-rc.1
	[ "$status" -eq 1 ]
	assert_contains "$output" "halvo migrate failed"
	[ "$(cat "$T/dpkg/halvo")" = '1.0.0~rc.1' ]
	: >"$T/knobs"

	make_release 1.0.0-rc.2 beta
	run_main --channel beta
	[ "$status" -eq 1 ]
	assert_contains "$output" "differs from requested 1.0.0-rc.2"
	assert_contains "$output" "--channel beta --version 1.0.0-rc.1"
	[ "$(cat "$T/dpkg/halvo")" = '1.0.0~rc.1' ]

	make_release 1.0.0-rc.1 beta
	run_main --channel beta --version 1.0.0-rc.1
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "halvo 1.0.0~rc.1 is installed already"
	run_main --channel beta
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "halvo 1.0.0~rc.1 is installed already"
	[ "$(cat "$T/dpkg/halvo")" = '1.0.0~rc.1' ]
}

@test "fresh PostgreSQL and the verified panel use one apt transaction" {
	run_main
	[ "$status" -eq 0 ] || fail "$output"
	[ "$(grep -Ec 'apt-get install .* (postgresql-18|[^ ]*/halvo\.deb)( |$)' "$STUBLOG")" -eq 1 ]
	grep -Eq 'apt-get install .* postgresql-18 postgresql-client-18 [^ ]*/halvo\.deb' "$STUBLOG"
}

@test "the combined PostgreSQL transaction rechecks the signed index expiry" {
	apt_update() { REL_INDEX_EXPIRES=1; }
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "expired during the installation"
	[ ! -e "$T/dpkg/halvo" ]
	[ ! -e "$T/dpkg/postgresql-18" ]
}

@test "repairing PostgreSQL does not reinstall a current panel" {
	run_main
	[ "$status" -eq 0 ] || fail "$output"
	rm "$T/dpkg/postgresql-18"
	: >"$STUBLOG"
	run_main
	[ "$status" -eq 0 ] || fail "$output"
	[ -e "$T/dpkg/postgresql-18" ]
	run grep -E 'apt-get install .* /[^ ]*/halvo\.deb' "$STUBLOG"
	[ "$status" -eq 1 ]
}

# AC: SPEC-0012 AC-07
@test "a fresh install verifies, installs, creates two logins and prints the setup code" {
	run_main
	[ "$status" -eq 0 ]
	local out=$output
	# PGDG with the pinned key, then the verified local package (D31).
	grep -q 'URIs: https://apt.postgresql.org/pub/repos/apt' "$T/etc/apt/sources.list.d/pgdg.sources"
	grep -q "Signed-By: $PGDG_KEY_FILE" "$T/etc/apt/sources.list.d/pgdg.sources"
	grep -q 'BEGIN PGP PUBLIC KEY BLOCK' "$PGDG_KEY_FILE"
	grep -q "apt-get install .* postgresql-18 postgresql-client-18" "$STUBLOG"
	grep -Eq "apt-get install .* $T/var/tmp/halvo-install\.[A-Za-z0-9]+/halvo\.deb" "$STUBLOG"
	[ "$(cat "$T/dpkg/halvo")" = 1.2.3 ]
	# Two logins (D43): owner with CREATEROLE, runtime without.
	[ "$(cat "$T/pg/roles/halvo_owner")" = "LOGIN CREATEROLE NOSUPERUSER NOCREATEDB NOINHERIT" ]
	[ "$(cat "$T/pg/roles/halvo")" = "LOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB NOINHERIT" ]
	[ -e "$T/pg/db/halvo" ]
	grep -q 'CREATE DATABASE halvo OWNER halvo_owner;' "$T/pg/stdin.log"
	# Credentials 0600 root, the configuration without secrets (D42).
	[ "$(stat -c '%a %U' "$CRED_DIR")" = "700 root" ]
	for f in database-url database-owner-url; do
		[ "$(stat -c '%a %U:%G' "$CRED_DIR/$f")" = "600 root:root" ]
	done
	grep -Eq '^postgres://halvo:[0-9a-f]{64}@127\.0\.0\.1:5432/halvo$' "$CRED_DIR/database-url"
	grep -Eq '^postgres://halvo_owner:[0-9a-f]{64}@127\.0\.0\.1:5432/halvo$' "$CRED_DIR/database-owner-url"
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvo.env")" = "640 root:halvo" ]
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/update.env")" = "600 root:root" ]
	[ "$(stat -c '%a' "$ETC_DIR")" = 755 ]
	[ "$(stat -c '%a %U:%G' "$PANEL_LOG_DIR")" = "700 halvo:halvo" ]
	grep -qx 'HALVO_LISTEN=:443' "$ETC_DIR/halvo.env"
	grep -qx 'HALVO_HTTP_LISTEN=:80' "$ETC_DIR/halvo.env"
	grep -qx 'HALVO_TLS_AUTO=true' "$ETC_DIR/halvo.env"
	grep -qx "HALVO_UPDATE_BASE_URL=$RELEASE_BASE" "$ETC_DIR/halvo.env"
	run grep -E 'postgres://|DATABASE|MASTER_KEY|PASSWORD' "$ETC_DIR/halvo.env" "$ETC_DIR/update.env"
	[ "$status" -eq 1 ]
	grep -qx "HALVO_UPDATE_BASE_URL=$RELEASE_BASE" "$ETC_DIR/update.env"
	grep -qx 'HALVO_UPDATE_HEALTH_URL=https://127.0.0.1:443' "$ETC_DIR/update.env"
	# The update cache holds the verified package (D50, TASK-0114 F12(5)).
	[ "$(stat -c '%a' "$UPDATE_DIR")" = 755 ]
	[ "$(stat -c '%a' "$UPDATE_DIR/private")" = 700 ]
	[ "$(stat -c '%a' "$UPDATE_DIR/private/cache")" = 700 ]
	cmp "$T/release/releases/1.2.3/halvo_1.2.3_noble_amd64.deb" "$UPDATE_DIR/private/cache/1.2.3.deb"
	cmp "$T/release/releases/1.2.3/manifest.json" "$UPDATE_DIR/private/cache/1.2.3.manifest.json"
	cmp "$T/release/releases/1.2.3/manifest.json.sigs" "$UPDATE_DIR/private/cache/1.2.3.manifest.json.sigs"
	[ "$(stat -c '%a' "$UPDATE_DIR/private/cache/1.2.3.deb")" = 600 ]
	# Migration as halvo from a private credential directory (D43).
	grep -q 'runuser -u halvo -- env -i .* migrate' "$STUBLOG"
	[ "$(head -n 1 "$T/migrate.dir")" = "700 halvo" ]
	[ "$(tail -n 1 "$T/migrate.dir")" = "400 halvo" ]
	refute_contains "$(cat "$T/migrate.env")" "HALVO_DATABASE"
	[ -z "$(ls -A "$T/run" | grep halvo-migrate || true)" ]
	# Service, setup code on the terminal, D33 steps.
	grep -q 'systemctl enable halvo.service halvo-update.path halvo-update-recover.service' "$STUBLOG"
	grep -q 'systemctl restart halvo.service' "$STUBLOG"
	assert_contains "$out" "Open the setup wizard: https://192.0.2.10/setup"
	assert_contains "$out" "Setup code: K7Q2-M9X4-PW3D"
	assert_contains "$out" "sudo halvo recovery init"
	assert_contains "$out" "sudo halvo master-key export --out"
	# Docker is not installed on a panel-only host.
	run grep -E 'docker' "$STUBLOG"
	[ "$status" -eq 1 ]
}

# AC: SPEC-0012 AC-07
@test "no Halvo APT source is written and no OpenPGP tool runs" {
	run_main
	[ "$status" -eq 0 ]
	[ "$(ls "$T/etc/apt/sources.list.d")" = pgdg.sources ]
	run grep -riE '^(URIs|deb).*halvo' "$T/etc/apt"
	[ "$status" -eq 1 ]
	run grep -E "^(g""pg|g""pgv|apt-k""ey) " "$STUBLOG"
	[ "$status" -eq 1 ]
}

# AC: SPEC-0012 AC-07
@test "secrets never reach argv, the log or the terminal; the setup code stays off the log" {
	run_main
	[ "$status" -eq 0 ]
	local owner runtime log
	owner=$(sed -E 's|^postgres://halvo_owner:([0-9a-f]+)@.*|\1|' "$CRED_DIR/database-owner-url")
	runtime=$(sed -E 's|^postgres://halvo:([0-9a-f]+)@.*|\1|' "$CRED_DIR/database-url")
	log=$(cat "$T/var/log/install.log")
	for secret in "$owner" "$runtime" "postgres://"; do
		refute_contains "$(cat "$STUBLOG")" "$secret"
		refute_contains "$log" "$secret"
		refute_contains "$output" "$secret"
	done
	# The passwords reached psql on standard input only.
	grep -q "\\\\set pw $owner" "$T/pg/stdin.log"
	grep -q "PASSWORD :'pw'" "$T/pg/stdin.log"
	refute_contains "$log" "K7Q2-M9X4-PW3D"
	assert_contains "$log" "setup code issued"
	[ "$(stat -c '%a' "$T/var/log/install.log")" = 600 ]
}

# AC: SPEC-0012 AC-07
@test "the setup URL never carries the code" {
	run_main
	[ "$status" -eq 0 ]
	local line
	line=$(grep 'Open the setup wizard' <<<"$output")
	refute_contains "$line" "K7Q2"
	refute_contains "$line" "?"
	refute_contains "$line" "#"
}

# AC: SPEC-0012 AC-07
@test "a re-run keeps configuration, credentials, logins and the package" {
	run_main
	[ "$status" -eq 0 ]
	printf '# operator edit\nHALVO_LISTEN=:9443\n' >>"$ETC_DIR/halvo.env"
	printf 'HALVO_UPDATE_HEALTH_TIMEOUT=300\n' >>"$ETC_DIR/update.env"
	local before
	before=$(sha256sum "$ETC_DIR"/halvo.env "$ETC_DIR"/update.env "$CRED_DIR"/*)
	: >"$STUBLOG"
	: >"$T/pg/stdin.log"
	SYSTEMCTL_ACTIVE=0 run_main
	[ "$status" -eq 0 ]
	[ "$before" = "$(sha256sum "$ETC_DIR"/halvo.env "$ETC_DIR"/update.env "$CRED_DIR"/*)" ]
	assert_contains "$output" "Kept the existing $ETC_DIR/halvo.env"
	assert_contains "$output" "halvo 1.2.3 is installed already"
	assert_contains "$output" "Database login halvo_owner kept"
	run grep -E 'apt-get install|systemctl restart halvo.service' "$STUBLOG"
	[ "$status" -eq 1 ]
	run grep -E 'CREATE ROLE|PASSWORD|CREATE DATABASE' "$T/pg/stdin.log"
	[ "$status" -eq 1 ]
	# Attributes are enforced again (the runtime login never gains CREATEROLE).
	grep -q 'ALTER ROLE halvo WITH LOGIN NOSUPERUSER NOCREATEROLE' "$T/pg/stdin.log"
}

# AC: SPEC-0012 AC-07
@test "a lost credential file is recreated with a new password, a lost role from the file" {
	run_main
	[ "$status" -eq 0 ]
	local old
	old=$(cat "$CRED_DIR/database-url")
	rm "$CRED_DIR/database-url" "$T/pg/roles/halvo_owner"
	SYSTEMCTL_ACTIVE=0 run_main
	[ "$status" -eq 0 ]
	[ "$old" != "$(cat "$CRED_DIR/database-url")" ]
	grep -q 'ALTER ROLE halvo WITH LOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB NOINHERIT PASSWORD' "$T/pg/stdin.log"
	grep -q 'CREATE ROLE halvo_owner WITH' "$T/pg/stdin.log"
	[ -e "$T/pg/roles/halvo_owner" ]
}

# AC: SPEC-0012 AC-07
@test "a credential file not written by the installer stops it" {
	mkdir -p "$CRED_DIR"
	printf 'postgres://halvo:secret@db.example.com/halvo\n' >"$CRED_DIR/database-url"
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "$CRED_DIR/database-url was not written by this installer"
	refute_contains "$output" "secret@"
}

# AC: SPEC-0012 AC-07
@test "an existing halvo.env and update.env are never replaced" {
	mkdir -p "$ETC_DIR"
	printf 'HALVO_LISTEN=:7443\n' >"$ETC_DIR/halvo.env"
	chmod 0644 "$ETC_DIR/halvo.env"
	printf 'HALVO_UPDATE_BASE_URL=https://mirror.example.com\n' >"$ETC_DIR/update.env"
	chmod 0600 "$ETC_DIR/update.env"
	run_main
	[ "$status" -eq 0 ]
	[ "$(cat "$ETC_DIR/halvo.env")" = "HALVO_LISTEN=:7443" ]
	[ "$(stat -c '%a %G' "$ETC_DIR/halvo.env")" = "644 root" ]
	[ "$(cat "$ETC_DIR/update.env")" = "HALVO_UPDATE_BASE_URL=https://mirror.example.com" ]
	# A symbolic link in its place is kept too, never followed.
	rm "$ETC_DIR/halvo.env"
	ln -s "$T/elsewhere" "$ETC_DIR/halvo.env"
	SYSTEMCTL_ACTIVE=0 run_main
	[ "$status" -eq 0 ]
	[ ! -e "$T/elsewhere" ]
}

# Task: TASK-0337 AC-02
@test "a kept halvo.env with its own TLS files names them for the helper's health pin" {
	mkdir -p "$ETC_DIR"
	printf 'HALVO_LISTEN=:443\nHALVO_INITIAL_PUBLIC_URL=https://panel.example.com\nHALVO_TLS_CERT_FILE="/etc/ssl/halvo/panel.crt"\nHALVO_TLS_KEY_FILE=/etc/ssl/halvo/panel.key\nHALVO_TLS_DIR=/srv/halvo-tls\n' >"$ETC_DIR/halvo.env"
	chmod 0640 "$ETC_DIR/halvo.env"
	run_main
	[ "$status" -eq 0 ]
	grep -qx 'HALVO_UPDATE_HEALTH_CERTS=/etc/ssl/halvo/panel.crt,/srv/halvo-tls,/var/lib/halvo/acme' "$ETC_DIR/update.env" ||
		fail "$(cat "$ETC_DIR/update.env")"
	# A kept update.env without the key is not changed, only reported.
	printf 'HALVO_UPDATE_BASE_URL=https://get.halvo.dev\n' >"$ETC_DIR/update.env"
	chmod 0600 "$ETC_DIR/update.env"
	run_main
	[ "$status" -eq 0 ]
	[ "$(cat "$ETC_DIR/update.env")" = "HALVO_UPDATE_BASE_URL=https://get.halvo.dev" ]
	assert_contains "$output" "HALVO_UPDATE_HEALTH_CERTS=/etc/ssl/halvo/panel.crt,/srv/halvo-tls,/var/lib/halvo/acme"
}

# Task: TASK-0341 AC-03
@test "a halvo.env TLS path with whitespace or a trailing comment is not passed to the helper" {
	mkdir -p "$ETC_DIR"
	for v in '/srv/halvo-tls # own certificate' '"/srv/halvo tls"' '/srv/halvo-tls#x' "$(printf '/srv/halvo-tls\t')"; do
		rm -f "$ETC_DIR/update.env"
		printf 'HALVO_LISTEN=:443\nHALVO_TLS_DIR=%s\n' "$v" >"$ETC_DIR/halvo.env"
		chmod 0640 "$ETC_DIR/halvo.env"
		run_main
		[ "$status" -eq 0 ]
		! grep -q '^HALVO_UPDATE_HEALTH_CERTS=' "$ETC_DIR/update.env" || fail "$v: $(cat "$ETC_DIR/update.env")"
		assert_contains "$output" "not a plain absolute path"
	done
}

# Task: TASK-0337 AC-02
@test "the default automatic TLS needs no health certificate key" {
	run_main
	[ "$status" -eq 0 ]
	! grep -q '^HALVO_UPDATE_HEALTH_CERTS=' "$ETC_DIR/update.env"
}

# AC: SPEC-0012 AC-07
@test "custom ports, public URL and ACME contact reach the configuration" {
	run_main --https-port 8443 --http-port 8080 --public-url https://panel.example.com --acme-email ops@example.com
	[ "$status" -eq 0 ]
	grep -qx 'HALVO_LISTEN=:8443' "$ETC_DIR/halvo.env"
	grep -qx 'HALVO_HTTP_LISTEN=:8080' "$ETC_DIR/halvo.env"
	grep -qx 'HALVO_INITIAL_PUBLIC_URL=https://panel.example.com' "$ETC_DIR/halvo.env"
	grep -qx 'HALVO_ACME_EMAIL=ops@example.com' "$ETC_DIR/halvo.env"
	grep -qx 'HALVO_UPDATE_HEALTH_URL=https://127.0.0.1:8443' "$ETC_DIR/update.env"
	assert_contains "$output" "Open the setup wizard: https://panel.example.com/setup"
}

# AC: SPEC-0012 AC-07
@test "a fresh install seeds the detected URL without locking the DB setting" {
	run_main
	[ "$status" -eq 0 ]
	grep -qx 'HALVO_INITIAL_PUBLIC_URL=https://192.0.2.10' "$ETC_DIR/halvo.env"
	! grep -q '^HALVO_PUBLIC_URL=' "$ETC_DIR/halvo.env"
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvo.env")" = "640 root:halvo" ]
	assert_contains "$output" "Open the setup wizard: https://192.0.2.10/setup"
	# A non-default HTTPS port is part of the URL.
	rm "$ETC_DIR/halvo.env"
	SYSTEMCTL_ACTIVE=0 run_main --https-port 8443 --http-port 8080
	[ "$status" -eq 0 ]
	grep -qx 'HALVO_INITIAL_PUBLIC_URL=https://192.0.2.10:8443' "$ETC_DIR/halvo.env"
}

# AC: SPEC-0012 AC-07
@test "without --public-url and without an IPv4 address the install stops before PostgreSQL" {
	write_stub hostname <<'STUB'
echo "2001:db8::10"
STUB
	run_main
	[ "$status" -ne 0 ]
	assert_contains "$output" "pass --public-url https://"
	[ ! -e "$T/etc/apt/sources.list.d/pgdg.sources" ]
	[ ! -e "$ETC_DIR/halvo.env" ]
	# --public-url still works on such a host.
	run_main --public-url https://panel.example.com
	[ "$status" -eq 0 ]
	grep -qx 'HALVO_INITIAL_PUBLIC_URL=https://panel.example.com' "$ETC_DIR/halvo.env"
}

# AC: SPEC-0012 AC-07
@test "a kept halvo.env without HALVO_PUBLIC_URL is not changed, only reported" {
	mkdir -p "$ETC_DIR"
	printf 'HALVO_LISTEN=:443\nHALVO_TLS_AUTO=true\n' >"$ETC_DIR/halvo.env"
	chmod 0640 "$ETC_DIR/halvo.env"
	local before
	before=$(sha256sum "$ETC_DIR/halvo.env")
	run_main
	[ "$status" -eq 0 ]
	[ "$(sha256sum "$ETC_DIR/halvo.env")" = "$before" ]
	assert_contains "$output" "has no initial public URL"
	assert_contains "$output" "HALVO_INITIAL_PUBLIC_URL=https://192.0.2.10"
}

# AC: SPEC-0012 AC-07
@test "an issued setup is not an error on a re-run" {
	run_main
	[ "$status" -eq 0 ]
	set_knob SETUP_RC=1
	SYSTEMCTL_ACTIVE=0 run_main
	[ "$status" -eq 0 ]
	assert_contains "$output" "No setup code was issued"
	assert_contains "$output" "sudo halvo setup code --regenerate"
}

# AC: SPEC-0012 AC-07
@test "a newer installed package is never downgraded; a bad signature installs nothing" {
	printf '2.0.0' >"$T/dpkg/halvo"
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "halvo 2.0.0 differs from requested 1.2.3"
	rm "$T/dpkg/halvo"
	printf '\n' >>"$T/release/releases/1.2.3/manifest.json"
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "does not verify with Halvo's release keys; no Halvo, PostgreSQL or Docker package was installed"
	[ ! -e "$T/dpkg/halvo" ]
	[ ! -e "$ETC_DIR/halvo.env" ]
}

# AC: SPEC-0012 AC-07
@test "an existing PGDG source and PostgreSQL are kept" {
	printf 'deb [signed-by=/x.asc] https://apt.postgresql.org/pub/repos/apt noble-pgdg main\n' >"$T/etc/apt/sources.list.d/operator-pgdg.list"
	run_main
	[ "$status" -eq 0 ]
	[ ! -e "$T/etc/apt/sources.list.d/pgdg.sources" ]
	printf '18.1' >"$T/dpkg/postgresql-18"
	: >"$STUBLOG"
	SYSTEMCTL_ACTIVE=0 run_main
	[ "$status" -eq 0 ]
	assert_contains "$output" "PostgreSQL 18 is installed already"
	run grep 'apt-get install .*postgresql' "$STUBLOG"
	[ "$status" -eq 1 ]
}

# AC: SPEC-0012 AC-07
@test "a failing step aborts with a pointer to the log" {
	APT_FAIL=update run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "Error: apt-get update failed"
	assert_contains "$output" "Details: $T/var/log/install.log"
}

# AC: SPEC-0012 AC-07
@test "verification and empty key slots stop before PGDG or PostgreSQL is added (review F2)" {
	printf '\n' >>"$T/release/releases/1.2.3/manifest.json"
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "does not verify"
	[ ! -e "$T/etc/apt/sources.list.d/pgdg.sources" ]
	[ ! -e "$PGDG_KEY_FILE" ]
	[ ! -e "$T/dpkg/postgresql-18" ]
	[ ! -e "$T/dpkg/halvo" ]
	HALVO_RELEASE_KEYS=()
	: >"$STUBLOG"
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "release_keys_missing"
	[ ! -e "$T/etc/apt/sources.list.d/pgdg.sources" ]
	[ ! -e "$T/dpkg/postgresql-18" ]
	[ "$(cat "$STUBLOG")" = "id -u" ] || fail "commands ran: $(cat "$STUBLOG")"
	# A downgrade is refused before PostgreSQL too.
	rm -rf "$T/release"
	make_release 1.2.3
	HALVO_RELEASE_KEYS=("$(cat "$BATS_TEST_TMPDIR/key/pub")")
	printf '2.0.0' >"$T/dpkg/halvo"
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "sudo halvo update rollback"
	[ ! -e "$T/dpkg/postgresql-18" ]
}

# AC: SPEC-0012 AC-07
@test "a re-run after a failed first run gives halvo.env the panel's group (review F1)" {
	APT_FAIL_DEB=1 run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "installing"
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvo.env")" = "640 root:halvo" ]
	run_main
	[ "$status" -eq 0 ]
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvo.env")" = "640 root:halvo" ]
}

# AC: SPEC-0012 AC-07
@test "a halvo.env left root:root 0640 by an earlier failed run is repaired; other modes stay (review F1)" {
	mkdir -p "$ETC_DIR"
	printf '# Halvo Panel configuration (SPEC-0012 D42), written once by install.sh.\nHALVO_LISTEN=:443\n' >"$ETC_DIR/halvo.env"
	chown root:root "$ETC_DIR/halvo.env"
	chmod 0640 "$ETC_DIR/halvo.env"
	run_main
	[ "$status" -eq 0 ]
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvo.env")" = "640 root:halvo" ]
	assert_contains "$output" "Gave $ETC_DIR/halvo.env the group halvo"
	chmod 0600 "$ETC_DIR/halvo.env"
	chgrp root "$ETC_DIR/halvo.env"
	SYSTEMCTL_ACTIVE=0 run_main
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvo.env")" = "600 root:root" ]
}

# AC: SPEC-0012 AC-07
@test "the private migrate credentials are removed on failure and on signals (review F3)" {
	local sig
	set_knob MIGRATE_RC=1
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "halvo migrate failed"
	[ -s "$T/migrate.during" ]
	[ -z "$(ls -d "$T"/run/halvo-migrate.* 2>/dev/null)" ]
	for sig in TERM INT HUP; do
		: >"$T/knobs"
		set_knob "MIGRATE_SIGNAL=$sig"
		SYSTEMCTL_ACTIVE=0 run_main
		[ "$status" -ne 0 ]
		[ -z "$(ls -d "$T"/run/halvo-migrate.* 2>/dev/null)" ] || fail "$sig left $(ls -d "$T"/run/halvo-migrate.*)"
		[ -z "$(ls -d "$T"/var/tmp/halvo-install.* 2>/dev/null)" ]
	done
	# A missing credential stops before any secret is copied.
	: >"$T/knobs"
	rm "$CRED_DIR/master.key"
	SYSTEMCTL_ACTIVE=0 run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "master.key is missing"
	[ -z "$(ls -d "$T"/run/halvo-migrate.* 2>/dev/null)" ]
}

# AC: SPEC-0012 AC-07
@test "a fresh install seeds the helper's index state" {
	run_main
	[ "$status" -eq 0 ]
	[ "$(stat -c '%a %U' "$UPDATE_DIR/private/index-state.json")" = "600 root" ]
	grep -q '"channels":{"stable":{"issued_at":"' "$UPDATE_DIR/private/index-state.json"
}
