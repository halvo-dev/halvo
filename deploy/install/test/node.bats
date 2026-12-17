#!/usr/bin/env bats
# The node installer end to end with stubbed system tools (SPEC-0012 D22,
# D31, D42; SPEC-0004 § Behavior 14; AC-07; TASK-0117 negative cases).

load helpers

PANEL=https://panel.example.com
TOKEN=hnt_0123456789abcdefghijklmnop

setup() {
	require_container
	setup_root
	make_key
	make_release 1.2.3
	load_script node.sh
}

# Task: TASK-0421 AC-03
@test "doctor failure aborts the full installer without reporting a running node" {
	set_knob DOCTOR_RC=2
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "halvod doctor failed"
	refute_contains "$output" "halvod is running"
	run grep -q -- '---- finished' "$INSTALL_LOG"
	[ "$status" -eq 1 ]
}

# Task: TASK-0347 AC-01
@test "self-update defaults to enabled and accepts either explicit value on install" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	grep -qx 'HALVOD_SELF_UPDATE=enabled' "$ETC_DIR/halvod.env"
	SYSTEMCTL_ACTIVE=0
	local value
	for value in disabled enabled; do
		rm "$ETC_DIR/halvod.env"
		: >"$STUBLOG"
		run_main --panel "$PANEL" --self-update "$value"
		[ "$status" -eq 0 ] || fail "$output"
		grep -qx "HALVOD_SELF_UPDATE=$value" "$ETC_DIR/halvod.env"
		grep -q 'systemctl restart halvod.service' "$STUBLOG"
	done
}

# Task: TASK-0347 AC-01
@test "self-update re-runs preserve metadata and restart whenever the flag is explicit" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	SYSTEMCTL_ACTIVE=0
	printf '# operator setting\nHALVOD_LOG_LEVEL=debug\nHALVOD_SELF_UPDATE=enabled\n' >>"$ETC_DIR/halvod.env"
	local before value
	before=$(grep -v '^HALVOD_SELF_UPDATE=' "$ETC_DIR/halvod.env")
	for value in disabled enabled; do
		: >"$STUBLOG"
		run_main --panel "$PANEL" --self-update "$value"
		[ "$status" -eq 0 ] || fail "$output"
		[ "$(grep -c '^HALVOD_SELF_UPDATE=' "$ETC_DIR/halvod.env")" -eq 1 ]
		grep -qx "HALVOD_SELF_UPDATE=$value" "$ETC_DIR/halvod.env"
		[ "$before" = "$(grep -v '^HALVOD_SELF_UPDATE=' "$ETC_DIR/halvod.env")" ]
		[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvod.env")" = "600 root:root" ]
		grep -q 'systemctl restart halvod.service' "$STUBLOG"
		: >"$STUBLOG"
		run_main --panel "$PANEL" --self-update "$value"
		[ "$status" -eq 0 ] || fail "$output"
		grep -q 'systemctl restart halvod.service' "$STUBLOG"
	done
	run_main --panel "$PANEL" --self-update disabled
	[ "$status" -eq 0 ] || fail "$output"
	: >"$STUBLOG"
	run_main --panel "$PANEL"
	[ "$status" -eq 0 ] || fail "$output"
	grep -qx 'HALVOD_SELF_UPDATE=disabled' "$ETC_DIR/halvod.env"
	run grep -q 'systemctl restart halvod.service' "$STUBLOG"
	[ "$status" -eq 1 ]
}

# Task: TASK-0347 AC-01
@test "an explicit self-update retry restarts after the first run dies with the env already changed" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	SYSTEMCTL_ACTIVE=0
	: >"$STUBLOG"
	# Fail after write_daemon_env but before start_daemon. The override lives
	# only in this run's subshell, so the retry uses the real install step.
	failed_install() {
		install_docker() { die "injected failure after env write"; }
		main --panel "$PANEL" --self-update disabled
	}
	run strict failed_install
	[ "$status" -eq 1 ]
	assert_contains "$output" 'injected failure after env write'
	grep -qx 'HALVOD_SELF_UPDATE=disabled' "$ETC_DIR/halvod.env"
	run grep -q 'systemctl restart halvod.service' "$STUBLOG"
	[ "$status" -eq 1 ]
	run_main --panel "$PANEL" --self-update disabled
	[ "$status" -eq 0 ] || fail "$output"
	grep -q 'systemctl restart halvod.service' "$STUBLOG"
}

# Task: TASK-0347 AC-01
@test "self-update adds its setting to an existing env and refuses a symbolic link" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	sed -i '/^HALVOD_SELF_UPDATE=/d' "$ETC_DIR/halvod.env"
	run_main --panel "$PANEL" --self-update disabled
	[ "$status" -eq 0 ] || fail "$output"
	grep -qx 'HALVOD_SELF_UPDATE=disabled' "$ETC_DIR/halvod.env"
	mv "$ETC_DIR/halvod.env" "$T/operator-env"
	ln -s "$T/operator-env" "$ETC_DIR/halvod.env"
	run_main --panel "$PANEL" --self-update enabled
	[ "$status" -eq 1 ]
	assert_contains "$output" 'refusing the symbolic link'
	grep -qx 'HALVOD_SELF_UPDATE=disabled' "$T/operator-env"
}

# Task: TASK-0347 AC-01
@test "self-update rejects invalid and missing values before installing anything" {
	local value
	for value in on true ENABLED '' 'disabled; touch /tmp/halvo-injected'; do
		run_main --panel "$PANEL" --token "$TOKEN" --self-update "$value"
		[ "$status" -eq 1 ]
		assert_contains "$output" '--self-update must be enabled or disabled'
		[ ! -e "$ETC_DIR/halvod.env" ]
		[ ! -s "$STUBLOG" ]
	done
	run_main --panel "$PANEL" --token "$TOKEN" --self-update
	[ "$status" -eq 1 ]
	assert_contains "$output" '--self-update needs a value'
}

@test "fresh Docker and the verified daemon use one apt transaction" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	[ "$(grep -Ec 'apt-get install .* (docker-ce|[^ ]*/halvod\.deb)( |$)' "$STUBLOG")" -eq 1 ]
	grep -Eq 'apt-get install .* docker-ce docker-ce-cli containerd.io [^ ]*/halvod\.deb' "$STUBLOG"
}

@test "the combined Docker transaction rechecks the signed index expiry" {
	apt_update() { REL_INDEX_EXPIRES=1; }
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "expired during the installation"
	[ ! -e "$T/dpkg/halvod" ]
	[ ! -e "$T/dpkg/docker-ce" ]
}

@test "repairing Docker does not reinstall a current daemon" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	rm "$T/dpkg/docker-ce"
	: >"$STUBLOG"
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	[ -e "$T/dpkg/docker-ce" ]
	run grep -E 'apt-get install .* /[^ ]*/halvod\.deb' "$STUBLOG"
	[ "$status" -eq 1 ]
}

@test "a partial combined install still configures Halvo's fresh Docker on retry" {
	APT_FAIL_DEB=1 run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	[ -e "$T/dpkg/docker-ce" ]
	[ ! -e "$T/dpkg/halvod" ]
	[ -e "$DAEMON_STATE_DIR/.docker-installed-by-halvo" ]
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	grep -q 'halvod setup-docker --fresh-install' "$STUBLOG"
	[ -e "$DAEMON_STATE_DIR/.docker-configured-by-halvo" ]
}

existing_docker() {
	write_stub docker <<'STUB'
exit 0
STUB
	write_stub dockerd <<'STUB'
exit 0
STUB
	mkdir -p "$T/etc/docker"
	printf '{"log-driver": "local"}\n' >"$T/etc/docker/daemon.json"
}

# AC: SPEC-0012 AC-07
@test "a fresh node gets Docker CE, Halvo's Docker settings, halvod, enrollment and doctor" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	grep -q 'URIs: https://download.docker.com/linux/ubuntu' "$T/etc/apt/sources.list.d/docker.sources"
	grep -q 'Suites: noble' "$T/etc/apt/sources.list.d/docker.sources"
	grep -q "Signed-By: $DOCKER_KEY_FILE" "$T/etc/apt/sources.list.d/docker.sources"
	grep -q 'BEGIN PGP PUBLIC KEY BLOCK' "$DOCKER_KEY_FILE"
	grep -q 'apt-get install .* docker-ce docker-ce-cli containerd.io' "$STUBLOG"
	[ "$(cat "$T/dpkg/halvod")" = 1.2.3 ]
	# setup-docker --fresh-install runs after halvod is installed and before
	# the enrollment, then Docker restarts (§ Behavior 14.1).
	local deb setup restart enroll
	deb=$(grep -n 'apt-get install .*halvod\.deb' "$STUBLOG" | cut -d: -f1)
	setup=$(grep -n 'halvod setup-docker --fresh-install' "$STUBLOG" | cut -d: -f1)
	restart=$(grep -n 'systemctl restart docker.service' "$STUBLOG" | cut -d: -f1)
	enroll=$(grep -n 'halvod enroll' "$STUBLOG" | cut -d: -f1)
	((deb < setup && setup < restart && restart < enroll)) || fail "order: deb $deb, setup-docker $setup, restart $restart, enroll $enroll"
	grep -q "halvod enroll --panel=$PANEL --token-file=" "$STUBLOG"
	[ "$(cat "$T/enroll.token")" = "$TOKEN" ]
	grep -q 'systemctl enable halvod.service' "$STUBLOG"
	grep -q 'systemctl restart halvod.service' "$STUBLOG"
	assert_contains "$output" "halvod doctor:"
	assert_contains "$output" "quota: measured (warning)"
	assert_contains "$output" "sudo halvod uninstall"
	# halvod.env (D42): the release source, never the channel, 0600 root.
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvod.env")" = "600 root:root" ]
	grep -qx "HALVOD_RELEASE_URL=$RELEASE_BASE" "$ETC_DIR/halvod.env"
	run grep -Ei 'channel|HALVOD_ARGS' "$ETC_DIR/halvod.env"
	[ "$status" -eq 1 ]
	run grep -riE '^(URIs|deb).*halvo' "$T/etc/apt"
	[ "$status" -eq 1 ]
}

# AC: SPEC-0012 AC-07
@test "a node-only host keeps its state in /var/lib/halvod and never creates /var/lib/halvo (SPEC-0012 D53)" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	[ "$(stat -c '%a %U:%G' "$T/var/lib/halvod")" = "700 root:root" ]
	[ -f "$T/var/lib/halvod/node.json" ] && [ -f "$T/var/lib/halvod/.docker-installed-by-halvo" ]
	[ ! -e "$T/var/lib/halvo" ]
	refute_contains "$(cat "$ETC_DIR/halvod.env")" "HALVOD_SERVERS_DIR"
}

# TASK-0119 fresh-VM finding: after `node.sh --local` on the panel's host the
# panel user could not create /var/lib/halvo/update-index ("permission
# denied") because halvod had narrowed /var/lib/halvo to 0700.
# AC: SPEC-0012 AC-07
@test "panel and node on one host leave /var/lib/halvo 0755 root and the panel's directories reachable by halvo (SPEC-0012 D53)" {
	# The panel package's directories (packaging/deb/halvo/postinst).
	install -d -m 0755 -o root -g root "$T/var/lib/halvo"
	local d
	for d in update-index panel tls acme backup-gateways backup-gateway-state; do
		install -d -m 0700 -o halvo -g halvo "$T/var/lib/halvo/$d"
	done
	install -d -m 0750 -o halvo -g halvo "$T/var/lib/halvo/update-requests"
	run_main --panel "$PANEL" --token "$TOKEN" --local
	[ "$status" -eq 0 ]
	[ "$(stat -c '%a %U:%G' "$T/var/lib/halvo")" = "755 root:root" ]
	for d in update-index panel tls acme backup-gateways backup-gateway-state; do
		[ "$(stat -c '%a %U:%G' "$T/var/lib/halvo/$d")" = "700 halvo:halvo" ]
	done
	[ "$(stat -c '%a %U:%G' "$T/var/lib/halvo/update-requests")" = "750 halvo:halvo" ]
	# The node's state is in its own root, nothing of it in the panel's.
	[ "$(stat -c '%a %U:%G' "$T/var/lib/halvod")" = "700 root:root" ]
	[ -f "$T/var/lib/halvod/node.json" ]
	[ -z "$(find "$T/var/lib/halvo" -mindepth 1 -maxdepth 1 ! -name 'update-*' ! -name panel ! -name tls ! -name acme ! -name 'backup-gateway*')" ]
	# The panel user reaches and writes its own update-index (the test
	# root's ancestors are opened for traversal, as / and /var/lib are).
	d=$(dirname -- "$T/var/lib/halvo")
	while [[ "$d" != / ]]; do
		chmod o+x -- "$d"
		d=$(dirname -- "$d")
	done
	local setpriv
	setpriv=$(PATH=/usr/bin:/usr/sbin:/bin:/sbin command -v setpriv)
	"$setpriv" --reuid=halvo --regid=halvo --init-groups -- mkdir "$T/var/lib/halvo/update-index/probe"
	"$setpriv" --reuid=halvo --regid=halvo --init-groups -- touch "$T/var/lib/halvo/update-index/index-state.json"
	run "$setpriv" --reuid=halvo --regid=halvo --init-groups -- ls "$T/var/lib/halvod"
	[ "$status" -ne 0 ]
}

# AC: SPEC-0012 AC-07
@test "the enrollment token never reaches argv, the log or the environment" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	refute_contains "$(cat "$STUBLOG")" "$TOKEN"
	refute_contains "$(cat "$T/var/log/install.log")" "$TOKEN"
	refute_contains "$(cat "$T/enroll.env")" "TOKEN"
	[ -z "$(find "$T/var/tmp" -name token)" ]
}

# AC: SPEC-0012 AC-07
# Task: TASK-0620 AC-03
@test "an existing Docker and its daemon.json are never changed" {
	existing_docker
	local before
	before=$(sha256sum "$T/etc/docker/daemon.json")
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	assert_contains "$output" "Docker is installed already; it is not changed"
	# The doctor's warnings are shown instead (§ Behavior 14.1).
	assert_contains "$output" "halvod doctor reported warnings"
	[ "$before" = "$(sha256sum "$T/etc/docker/daemon.json")" ]
	[ ! -e "$T/etc/apt/sources.list.d/docker.sources" ]
	run grep -E 'setup-docker|docker-ce|restart docker' "$STUBLOG"
	[ "$status" -eq 1 ]
}

# Task: TASK-0620 AC-02
@test "stale Docker markers cannot skip missing Halvo settings" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	local config
	for config in absent '{}' '{"userns-remap":"default"}' '{"userland-proxy":false}'; do
		if [[ "$config" == absent ]]; then
			rm "$DOCKER_DAEMON_JSON"
		else
			printf '%s\n' "$config" >"$DOCKER_DAEMON_JSON"
		fi
		: >"$STUBLOG"
		run_main --panel "$PANEL"
		[ "$status" -eq 0 ] || fail "$output"
		grep -q 'halvod setup-docker --fresh-install' "$STUBLOG"
		grep -q 'systemctl restart docker.service' "$STUBLOG"
		grep -q '"userns-remap":"default"' "$DOCKER_DAEMON_JSON"
		grep -q '"userland-proxy":false' "$DOCKER_DAEMON_JSON"
	done
}

# Task: TASK-0620 AC-02
@test "repair retries restart Docker when the first restart fails after writing its settings" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	rm "$DOCKER_DAEMON_JSON"
	set_knob DOCKER_RESTART_RC=1
	run_main --panel "$PANEL"
	[ "$status" -eq 1 ]
	assert_contains "$output" 'cannot restart Docker'
	[ -f "$DOCKER_DAEMON_JSON" ]
	set_knob DOCKER_RESTART_RC=0
	: >"$STUBLOG"
	run_main --panel "$PANEL"
	[ "$status" -eq 0 ] || fail "$output"
	grep -q 'systemctl restart docker.service' "$STUBLOG"
}

# AC: SPEC-0012 AC-07
@test "a re-run keeps the enrollment, halvod.env and Docker" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	printf 'HALVOD_LOG_LEVEL=debug\n' >>"$ETC_DIR/halvod.env"
	local before
	before=$(sha256sum "$ETC_DIR/halvod.env" "$T/var/lib/halvod/node.json" "$DOCKER_DAEMON_JSON")
	: >"$STUBLOG"
	SYSTEMCTL_ACTIVE=0 run_main --panel "$PANEL"
	[ "$status" -eq 0 ]
	[ "$before" = "$(sha256sum "$ETC_DIR/halvod.env" "$T/var/lib/halvod/node.json" "$DOCKER_DAEMON_JSON")" ]
	assert_contains "$output" "This node is enrolled already"
	assert_contains "$output" "halvod 1.2.3 is installed already"
	run grep -E 'enroll|apt-get install|systemctl restart' "$STUBLOG"
	[ "$status" -eq 1 ]
}

# AC: SPEC-0012 AC-07
@test "a failed enrollment names its cause: certificate, token or network (TASK-0186 AC-03)" {
	# 3: halvod enroll could not trust the panel's certificate.
	set_knob ENROLL_RC=3
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "enrollment failed: the panel certificate is not trusted; pass --fingerprint (shown on the node page)"
	refute_contains "$output" "create a new one"
	refute_contains "$output" "$TOKEN"
	# 3 with a pin: the certificate is not the pinned one.
	make_panel_cert
	run_main --panel "$PANEL" --token "$TOKEN" --fingerprint "$(cat "$BATS_TEST_TMPDIR/panel.fp")"
	[ "$status" -eq 1 ]
	assert_contains "$output" "does not match --fingerprint; the token was not used"
	refute_contains "$output" "create a new one"
	# 4: the panel refused the token.
	set_knob ENROLL_RC=4
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "enrollment failed: the panel rejected the token (it is valid once for 1 hour); create a new one"
	# anything else: no answer or a lost answer.
	set_knob ENROLL_RC=1
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "enrollment failed: the panel did not answer or its answer was lost"
	refute_contains "$output" "$TOKEN"
	[ -z "$(find "$T/var/tmp" -name token)" ]
}

# AC: SPEC-0012 AC-07
@test "an unreachable panel aborts before anything is installed; --local skips the check" {
	PANEL_HEALTH_RC=7 run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "the panel at $PANEL does not answer"
	[ ! -e "$T/dpkg/halvod" ]
	[ ! -e "$T/etc/apt/sources.list.d/docker.sources" ]
	PANEL_HEALTH_RC=7 run_main --panel "$PANEL" --token "$TOKEN" --local
	[ "$status" -eq 0 ]
	assert_contains "$output" "Skipping the panel reachability check (--local)"
}

# make_panel_cert creates a self-signed panel certificate (PANEL_CERT, the
# s_client stub serves it) and its fingerprint as `halvo setup code` prints
# it in $BATS_TEST_TMPDIR/panel.fp.
make_panel_cert() {
	export PANEL_CERT="$BATS_TEST_TMPDIR/panel.pem"
	"$REAL_OPENSSL" req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=panel.example.com \
		-keyout "$BATS_TEST_TMPDIR/panel.key" -out "$BATS_TEST_TMPDIR/panel.pem" -days 30 2>/dev/null
	"$REAL_OPENSSL" x509 -in "$PANEL_CERT" -outform DER | sha256sum | cut -d' ' -f1 | tr 'a-f' 'A-F' | sed 's/../&:/g; s/:$//' >"$BATS_TEST_TMPDIR/panel.fp"
}

# AC: SPEC-0012 AC-07
@test "a pinned self-signed panel certificate is checked and handed to halvod enroll --fingerprint (TASK-0186)" {
	make_panel_cert
	local fp hex
	fp=$(cat "$BATS_TEST_TMPDIR/panel.fp")
	hex=$(printf '%s' "$fp" | tr -d ':')
	PANEL_TRUSTED_RC=60 run_main --panel "$PANEL" --token "$TOKEN" --fingerprint "$fp"
	[ "$status" -eq 0 ]
	assert_contains "$output" "matches the pinned fingerprint"
	assert_contains "$output" "The panel answers at $PANEL"
	grep -q "halvod enroll --panel=$PANEL --token-file=.* --fingerprint=$hex\$" "$STUBLOG"
	# halvod holds the pin; node.sh no longer installs a trust directory
	# or SSL_CERT_DIR.
	[ ! -e "$T/etc/halvo/panel-trust" ]
	run grep -q '^SSL_CERT_DIR=' "$ETC_DIR/halvod.env"
	[ "$status" -eq 1 ]
	[ ! -s "$T/enroll.trust" ]
	grep -q "\"panel_fingerprint\":\"$hex\"" "$T/var/lib/halvod/node.json"
}

# AC: SPEC-0012 AC-07
@test "the panel's install line works without a token on argv: --fingerprint plus the prompt (TASK-0186 AC-02)" {
	make_panel_cert
	printf '%s\n' "$TOKEN" >"$T/tty"
	TTY_DEVICE="$T/tty"
	PANEL_TRUSTED_RC=60 run_main --panel "$PANEL" --fingerprint "$(cat "$BATS_TEST_TMPDIR/panel.fp")" --public-host node1.example.com
	[ "$status" -eq 0 ]
	assert_contains "$output" "Enrollment token (from the panel, not shown)"
	refute_contains "$output" "visible to other users"
	refute_contains "$output" "$TOKEN"
	refute_contains "$(cat "$STUBLOG")" "$TOKEN"
	[ "$(cat "$T/enroll.token")" = "$TOKEN" ]
}

# AC: SPEC-0012 AC-07
@test "the old panel trust directory goes once halvod holds the pin, and stays for an unpinned enrolled node" {
	local line="SSL_CERT_DIR=/etc/ssl/certs:$T/etc/halvo/panel-trust"
	# An enrolled node from an older node.sh: no pin of its own, so the
	# old trust stays and the script says how to move the pin.
	mkdir -p "$T/etc/halvo/panel-trust" "$T/var/lib/halvod" "$ETC_DIR"
	chmod 0700 "$T/var/lib/halvod"
	: >"$T/etc/halvo/panel-trust/panel.pem"
	printf 'HALVOD_RELEASE_URL=%s\n%s\nHALVOD_TLS_CERT=%s\n' "$RELEASE_BASE" "$line" "$T/etc/halvo/halvod-tls/halvod.crt" >"$ETC_DIR/halvod.env"
	chmod 0600 "$ETC_DIR/halvod.env"
	echo "{}" >"$T/var/lib/halvod/node.json"
	: >"$T/var/lib/halvod/node.key"
	run_main --panel "$PANEL"
	[ "$status" -eq 0 ]
	assert_contains "$output" "trusts the panel through $T/etc/halvo/panel-trust"
	assert_contains "$output" "halvod enroll --force --fingerprint"
	[ -e "$T/etc/halvo/panel-trust/panel.pem" ]
	grep -qxF "$line" "$ETC_DIR/halvod.env"
	# Re-enrolled with a pin: the old trust and its env line are removed;
	# the rest of halvod.env and its mode stay.
	rm -f "$T/var/lib/halvod/node.json" "$T/var/lib/halvod/node.key"
	make_panel_cert
	PANEL_TRUSTED_RC=60 run_main --panel "$PANEL" --token "$TOKEN" --fingerprint "$(cat "$BATS_TEST_TMPDIR/panel.fp")"
	[ "$status" -eq 0 ]
	assert_contains "$output" "Removed the old panel trust directory"
	[ ! -e "$T/etc/halvo/panel-trust" ]
	run grep -qxF "$line" "$ETC_DIR/halvod.env"
	[ "$status" -eq 1 ]
	grep -qx "HALVOD_RELEASE_URL=$RELEASE_BASE" "$ETC_DIR/halvod.env"
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvod.env")" = "600 root:root" ]
	# A further re-run has nothing left to clean.
	run_main --panel "$PANEL"
	[ "$status" -eq 0 ]
	refute_contains "$output" "panel trust"
}

# AC: SPEC-0012 AC-07
@test "old panel trust cleanup preserves unknown content, symlinks and non-root files" {
	local trust="$T/etc/halvo/panel-trust"
	mkdir -p "$trust/operator-subdir"
	: >"$trust/panel.pem"
	printf 'operator data\n' >"$trust/keep-me"
	printf 'nested data\n' >"$trust/operator-subdir/keep-me"
	run cleanup_panel_trust
	[ "$status" -eq 0 ]
	[ ! -e "$trust/panel.pem" ]
	[ "$(cat "$trust/keep-me")" = "operator data" ]
	[ "$(cat "$trust/operator-subdir/keep-me")" = "nested data" ]
	assert_contains "$output" "Leaving the old panel trust directory"

	printf 'external certificate\n' >"$T/external.pem"
	ln -s "$T/external.pem" "$trust/panel.pem"
	run cleanup_panel_trust
	[ "$status" -eq 0 ]
	[ -L "$trust/panel.pem" ]
	[ "$(cat "$T/external.pem")" = "external certificate" ]
	assert_contains "$output" "Leaving the old panel trust directory"
	rm -- "$trust/panel.pem"
	: >"$trust/panel.pem"
	chown halvo:halvo "$trust/panel.pem"
	run cleanup_panel_trust
	[ "$status" -eq 0 ]
	[ "$(stat -c '%U' "$trust/panel.pem")" = "halvo" ]
	assert_contains "$output" "Leaving the old panel trust directory"

	# The trust directory itself must not be followed if it is a symlink.
	mv -- "$trust" "$T/operator-trust"
	ln -s "$T/operator-trust" "$trust"
	run cleanup_panel_trust
	[ "$status" -eq 0 ]
	[ -L "$trust" ]
	[ -e "$T/operator-trust/panel.pem" ]
	assert_contains "$output" "Leaving the old panel trust directory"
}

# AC: SPEC-0012 AC-07
@test "a fingerprint mismatch aborts before anything changes" {
	make_panel_cert
	run_main --panel "$PANEL" --token "$TOKEN" --fingerprint "$(printf '%064d' 0)"
	[ "$status" -eq 1 ]
	assert_contains "$output" "fingerprint does not match --fingerprint; nothing was changed"
	[ ! -e "$T/dpkg/halvod" ]
	[ ! -e "$ETC_DIR/halvod.env" ]
	[ ! -e "$T/etc/halvo/panel-trust" ]
}

# AC: SPEC-0012 AC-07
@test "a custom servers directory reaches halvod.env and the uninstall hint" {
	mkdir -p "$T/srv"
	run_main --panel "$PANEL" --token "$TOKEN" --servers-dir "$T/srv/halvo"
	[ "$status" -eq 0 ]
	grep -qx "HALVOD_SERVERS_DIR=$T/srv/halvo" "$ETC_DIR/halvod.env"
	assert_contains "$output" "sudo halvod uninstall --servers-dir=$T/srv/halvo"
}

# AC: SPEC-0012 AC-07
@test "Debian gets Docker's Debian repository" {
	printf 'ID=debian\nVERSION_ID="13"\n' >"$T/etc/os-release"
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	grep -q 'URIs: https://download.docker.com/linux/debian' "$T/etc/apt/sources.list.d/docker.sources"
	grep -q 'Suites: trixie' "$T/etc/apt/sources.list.d/docker.sources"
	[ "$(cat "$T/dpkg/halvod")" = 1.2.3 ]
}

# AC: SPEC-0012 AC-07
@test "verification stops before Docker's repository or Docker CE is added (review F2)" {
	printf '\n' >>"$T/release/releases/1.2.3/manifest.json"
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "does not verify"
	[ ! -e "$T/etc/apt/sources.list.d/docker.sources" ]
	[ ! -e "$DOCKER_KEY_FILE" ]
	[ ! -e "$T/dpkg/docker-ce" ]
	[ ! -e "$T/var/lib/halvod/.docker-installed-by-halvo" ]
	HALVO_RELEASE_KEYS=()
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "release_keys_missing"
	[ ! -e "$T/dpkg/docker-ce" ]
}

# AC: SPEC-0012 AC-07
@test "the token comes from a 0600 file or the terminal, never only from argv (review F4)" {
	printf '%s\n' "$TOKEN" >"$T/token"
	chmod 0644 "$T/token"
	run_main --panel "$PANEL" --token-file "$T/token"
	[ "$status" -eq 1 ]
	assert_contains "$output" "must not be readable by group or others"
	chmod 0600 "$T/token"
	run_main --panel "$PANEL" --token-file "$T/token"
	[ "$status" -eq 0 ]
	[ "$(cat "$T/enroll.token")" = "$TOKEN" ]
	refute_contains "$output" "visible to other users"
	refute_contains "$(cat "$STUBLOG")" "$TOKEN"
	run_main --panel "$PANEL" --token "$TOKEN" --token-file "$T/token"
	[ "$status" -eq 1 ]
	assert_contains "$output" "exclude each other"
}

# AC: SPEC-0012 AC-07
@test "without a token the script asks on the terminal, or names --token-file" {
	run_main --panel "$PANEL"
	[ "$status" -eq 1 ]
	assert_contains "$output" "pass --token-file FILE"
	printf '%s\n' "$TOKEN" >"$T/tty"
	TTY_DEVICE="$T/tty"
	run_main --panel "$PANEL"
	[ "$status" -eq 0 ]
	assert_contains "$output" "Enrollment token (from the panel, not shown)"
	[ "$(cat "$T/enroll.token")" = "$TOKEN" ]
	# --token still works (D22) but warns.
	rm -f "$T/var/lib/halvod/node.json"
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	assert_contains "$output" "--token is visible to other users"
}

# AC: SPEC-0012 AC-07
@test "halvod doctor runs without a panel trust setting; the node's index state is seeded" {
	make_panel_cert
	PANEL_TRUSTED_RC=60 run_main --panel "$PANEL" --token "$TOKEN" --fingerprint "$(cat "$BATS_TEST_TMPDIR/panel.fp")"
	[ "$status" -eq 0 ]
	[ ! -s "$T/doctor.trust" ]
	[ "$(stat -c '%a %U' "$T/var/lib/halvod")" = "700 root" ]
	[ "$(stat -c '%a %U' "$T/var/lib/halvod/update-index-state.json")" = "600 root" ]
}

# --- data-path TLS (SPEC-0012 D52) ---

# env_without_root prints halvod.env with the test root removed, the form
# of fixtures/halvod-env (internal/daemon/platform/config parses those).
env_without_root() {
	sed "s|$T||g" "$ETC_DIR/halvod.env"
}

# cert_fp prints a certificate's SHA-256 as node.sh prints it.
cert_fp() {
	"$REAL_OPENSSL" x509 -in "$1" -outform DER | sha256sum | cut -d' ' -f1 | tr 'a-f' 'A-F' | sed 's/../&:/g; s/:$//'
}

# AC: SPEC-0012 AC-07
@test "a fresh node gets a self-signed data-path certificate for its public address" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	local dir="$T/etc/halvo/halvod-tls" text
	# Without --public-host the fallback is announced with the fix.
	assert_contains "$output" "Warning: no --public-host given: the data-path certificate names 192.0.2.10"
	assert_contains "$output" "run this script with --public-host <host>"
	diff <(env_without_root) "$BATS_TEST_DIRNAME/fixtures/halvod-env/self-signed.env"
	[ "$(stat -c '%a %U:%G' "$dir")" = "700 root:root" ]
	[ "$(stat -c '%a %U:%G' "$dir/halvod.key")" = "600 root:root" ]
	[ "$(stat -c '%a %U:%G' "$dir/halvod.crt")" = "644 root:root" ]
	text=$("$REAL_OPENSSL" x509 -in "$dir/halvod.crt" -noout -text)
	# SAN = the first address of hostname -I (192.0.2.10), ECDSA P-256,
	# 10 years, a server certificate that is no CA.
	assert_contains "$text" "IP Address:192.0.2.10"
	refute_contains "$text" "DNS:"
	assert_contains "$text" "ASN1 OID: prime256v1"
	assert_contains "$text" "CA:FALSE"
	assert_contains "$text" "TLS Web Server Authentication"
	"$REAL_OPENSSL" x509 -in "$dir/halvod.crt" -noout -checkend $((3649 * 86400)) >/dev/null
	run "$REAL_OPENSSL" x509 -in "$dir/halvod.crt" -noout -checkend $((3651 * 86400))
	[ "$status" -eq 1 ]
	cmp <("$REAL_OPENSSL" x509 -in "$dir/halvod.crt" -noout -pubkey) <("$REAL_OPENSSL" pkey -in "$dir/halvod.key" -pubout)
	# The fingerprint is printed; the key is in no log and on no command line.
	run_main --panel "$PANEL" --token "$TOKEN"
	assert_contains "$output" "Data-path certificate (self-signed) SHA-256: $(cert_fp "$dir/halvod.crt")"
	local body
	body=$(sed -n '2p' "$dir/halvod.key")
	refute_contains "$(cat "$T/var/log/install.log" "$STUBLOG")" "$body"
	[ -z "$(find "$T/var/tmp" -name 'halvod.key')" ]
}

# AC: SPEC-0012 AC-07
@test "--public-host names the self-signed certificate (DNS or IPv6)" {
	run_main --panel "$PANEL" --token "$TOKEN" --public-host Node1.Example.COM
	[ "$status" -eq 0 ]
	local text
	text=$("$REAL_OPENSSL" x509 -in "$T/etc/halvo/halvod-tls/halvod.crt" -noout -text)
	assert_contains "$text" "DNS:node1.example.com"
	refute_contains "$text" "IP Address"
	rm -rf "$T/etc/halvo" "$T/var/lib/halvod/node.json"
	run_main --panel "$PANEL" --token "$TOKEN" --public-host '[2001:db8::42]'
	[ "$status" -eq 0 ]
	assert_contains "$("$REAL_OPENSSL" x509 -in "$T/etc/halvo/halvod-tls/halvod.crt" -noout -text)" "IP Address:2001:DB8:0:0:0:0:0:42"
	for bad in 'node 1' 'http://x' '-x.example.com' '300.1.1.1'; do
		run_main --panel "$PANEL" --token "$TOKEN" --public-host "$bad"
		[ "$status" -eq 1 ]
		assert_contains "$output" "--public-host must be an IP address or a DNS name"
	done
}

# AC: SPEC-0012 AC-07
@test "a re-run keeps the TLS setting and the certificate files" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	local before
	before=$(sha256sum "$ETC_DIR/halvod.env" "$T/etc/halvo/halvod-tls/halvod.crt" "$T/etc/halvo/halvod-tls/halvod.key")
	run_main --panel "$PANEL" --public-host other.example.com
	[ "$status" -eq 0 ]
	[ "$before" = "$(sha256sum "$ETC_DIR/halvod.env" "$T/etc/halvo/halvod-tls/halvod.crt" "$T/etc/halvo/halvod-tls/halvod.key")" ]
	# Review L2: a --public-host the kept certificate does not name is said,
	# with the way to replace it; one it names is not.
	assert_contains "$output" "does not name --public-host other.example.com; to replace it, delete $T/etc/halvo/halvod-tls"
	run_main --panel "$PANEL" --public-host 192.0.2.10
	[ "$status" -eq 0 ]
	refute_contains "$output" "does not name --public-host"
	assert_contains "$output" "Data-path certificate (self-signed) SHA-256: $(cert_fp "$T/etc/halvo/halvod-tls/halvod.crt")"
	# Options on a node with a TLS setting are not applied, and say so.
	run_main --panel "$PANEL" --tls-acme-domain node1.example.com
	[ "$status" -eq 0 ]
	assert_contains "$output" "has a TLS setting already; it is kept"
	[ "$before" = "$(sha256sum "$ETC_DIR/halvod.env" "$T/etc/halvo/halvod-tls/halvod.crt" "$T/etc/halvo/halvod-tls/halvod.key")" ]
}

# AC: SPEC-0012 AC-07
@test "an existing halvod.env without TLS gets only the missing TLS setting" {
	mkdir -p "$ETC_DIR"
	printf 'HALVOD_RELEASE_URL=%s\nHALVOD_LOG_LEVEL=debug' "$RELEASE_BASE" >"$ETC_DIR/halvod.env"
	chmod 0640 "$ETC_DIR/halvod.env"
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	assert_contains "$output" "Added the data-path TLS setting"
	assert_contains "$output" "https://<public host>:8443/"
	[ "$(stat -c '%a %U:%G' "$ETC_DIR/halvod.env")" = "640 root:root" ]
	diff "$ETC_DIR/halvod.env" - <<EOF
HALVOD_RELEASE_URL=$RELEASE_BASE
HALVOD_LOG_LEVEL=debug
HALVOD_TLS_CERT=$T/etc/halvo/halvod-tls/halvod.crt
HALVOD_TLS_KEY=$T/etc/halvo/halvod-tls/halvod.key
EOF
	# An operator's own certificate pair in the directory is kept.
	rm "$ETC_DIR/halvod.env"
	local before
	before=$(sha256sum "$T/etc/halvo/halvod-tls/halvod.crt")
	run_main --panel "$PANEL"
	[ "$status" -eq 0 ]
	assert_contains "$output" "Kept the existing data-path certificate"
	[ "$before" = "$(sha256sum "$T/etc/halvo/halvod-tls/halvod.crt")" ]
	# Half a pair is refused with the fix.
	rm "$ETC_DIR/halvod.env" "$T/etc/halvo/halvod-tls/halvod.key"
	run_main --panel "$PANEL"
	[ "$status" -eq 1 ]
	assert_contains "$output" "holds an incomplete certificate pair"
}

# make_pair NAME HOST [OPENSSL ARGS] creates $T/srv/tls/NAME.crt and
# NAME.key (0600) for HOST.
make_pair() {
	local name=$1 host=$2
	shift 2
	mkdir -p "$T/srv/tls"
	"$REAL_OPENSSL" req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=$host" -addext "subjectAltName=DNS:$host" \
		-keyout "$T/srv/tls/$name.key" -out "$T/srv/tls/$name.crt" "$@" 2>/dev/null
	chmod 0600 "$T/srv/tls/$name.key"
}

# AC: SPEC-0012 AC-07
@test "the trust hint names the configured data port (review N1)" {
	mkdir -p "$ETC_DIR"
	printf 'HALVOD_LISTEN=":9443"\n' >"$ETC_DIR/halvod.env"
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ]
	assert_contains "$output" "https://<public host>:9443/"
}

# AC: SPEC-0012 AC-07
@test "--tls-cert/--tls-key are written as given; no self-signed certificate is made" {
	make_pair node node1.example.com -days 30
	run_main --panel "$PANEL" --token "$TOKEN" --tls-cert "$T/srv/tls/node.crt" --tls-key "$T/srv/tls/node.key" --public-host node1.example.com
	[ "$status" -eq 0 ]
	diff <(env_without_root) "$BATS_TEST_DIRNAME/fixtures/halvod-env/files.env"
	[ ! -e "$T/etc/halvo/halvod-tls" ]
	refute_contains "$output" "Data-path certificate (self-signed)"
	refute_contains "$output" "does not name"
	refute_contains "$output" "readable by group"
	refute_contains "$output" "no --public-host given"
}

# Review L1: a pair halvod could not load is refused before anything
# changes; a pair that does not name --public-host, or a key readable by
# others, is warned about.
# AC: SPEC-0012 AC-07
@test "--tls-cert/--tls-key must be a readable, matching PEM pair" {
	make_pair node node1.example.com -days 30
	make_pair other other.example.com -days 30
	: >"$T/srv/tls/empty.crt"
	"$REAL_OPENSSL" pkey -in "$T/srv/tls/node.key" -aes256 -passout pass:pw-x9 -out "$T/srv/tls/encrypted.key" 2>/dev/null
	local -a cases=(
		"is not a PEM certificate|empty.crt|node.key"
		"does not belong to --tls-cert|other.crt|node.key"
		"is not an unencrypted PEM private key|node.crt|encrypted.key"
		"is not an unencrypted PEM private key|node.crt|empty.crt"
	)
	local c want cert key
	for c in "${cases[@]}"; do
		IFS='|' read -r want cert key <<<"$c"
		run_main --panel "$PANEL" --token "$TOKEN" --tls-cert "$T/srv/tls/$cert" --tls-key "$T/srv/tls/$key"
		[ "$status" -eq 1 ] || fail "accepted $cert $key"
		assert_contains "$output" "$want"
		[ ! -e "$T/dpkg/halvod" ]
		[ ! -e "$ETC_DIR/halvod.env" ]
	done
	chmod 0644 "$T/srv/tls/node.key"
	run_main --panel "$PANEL" --token "$TOKEN" --tls-cert "$T/srv/tls/node.crt" --tls-key "$T/srv/tls/node.key" --public-host 192.0.2.10
	[ "$status" -eq 0 ]
	assert_contains "$output" "is readable by group or others; chmod 0600 it"
	assert_contains "$output" "does not name --public-host 192.0.2.10"
}

# AC: SPEC-0012 AC-07
@test "--tls-acme-domain is written with the listener on port 443" {
	run_main --panel "$PANEL" --token "$TOKEN" --tls-acme-domain Node1.Example.COM
	[ "$status" -eq 0 ]
	diff <(env_without_root) "$BATS_TEST_DIRNAME/fixtures/halvod-env/acme.env"
	[ ! -e "$T/etc/halvo/halvod-tls" ]
	# Review L2: --public-host must be the ACME domain, which is all the
	# certificate names.
	rm "$ETC_DIR/halvod.env"
	run_main --panel "$PANEL" --tls-acme-domain node1.example.com --public-host 192.0.2.10
	[ "$status" -eq 1 ]
	assert_contains "$output" "differs from --tls-acme-domain node1.example.com"
	run_main --panel "$PANEL" --tls-acme-domain node1.example.com --public-host Node1.Example.com
	[ "$status" -eq 0 ]
	# Review N3: a quoted listener on 443 is accepted, as halvod reads it.
	printf 'HALVOD_LISTEN=":443"\n' >"$ETC_DIR/halvod.env"
	run_main --panel "$PANEL" --tls-acme-domain node1.example.com
	[ "$status" -eq 0 ]
	[ "$(cat "$ETC_DIR/halvod.env")" = $'HALVOD_LISTEN=":443"\nHALVOD_TLS_ACME_DOMAIN=node1.example.com' ]
	# Port 443 in use, or an existing listener on another port: refused
	# before halvod.env changes.
	rm "$ETC_DIR/halvod.env"
	BUSY_PORTS=443 run_main --panel "$PANEL" --tls-acme-domain node1.example.com
	[ "$status" -eq 1 ]
	assert_contains "$output" "needs port 443 for halvod, but it is in use"
	[ ! -e "$ETC_DIR/halvod.env" ]
	printf 'HALVOD_LISTEN=:8443\n' >"$ETC_DIR/halvod.env"
	run_main --panel "$PANEL" --tls-acme-domain node1.example.com
	[ "$status" -eq 1 ]
	assert_contains "$output" "sets HALVOD_LISTEN=:8443"
	[ "$(cat "$ETC_DIR/halvod.env")" = "HALVOD_LISTEN=:8443" ]
}

# AC: SPEC-0012 AC-07
@test "invalid TLS options are refused before anything changes" {
	mkdir -p "$T/srv/tls"
	: >"$T/srv/tls/node.crt"
	: >"$T/srv/tls/node.key"
	local -a cases=(
		"--tls-cert and --tls-key go together|--tls-cert $T/srv/tls/node.crt"
		"--tls-cert and --tls-key go together|--tls-key $T/srv/tls/node.key"
		"exclude each other|--tls-acme-domain node1.example.com --tls-cert $T/srv/tls/node.crt --tls-key $T/srv/tls/node.key"
		"must be a DNS name|--tls-acme-domain 192.0.2.10"
		"must be a DNS name|--tls-acme-domain 300.1.1.1"
		"must be a DNS name|--tls-acme-domain *.example.com"
		"must be a DNS name|--tls-acme-domain localhost"
		"does not exist or is not a file|--tls-cert $T/srv/tls/missing.crt --tls-key $T/srv/tls/node.key"
		"must be absolute paths|--tls-cert node.crt --tls-key $T/srv/tls/node.key"
	)
	local c want args
	for c in "${cases[@]}"; do
		want=${c%%|*}
		read -ra args <<<"${c#*|}"
		run_main --panel "$PANEL" --token "$TOKEN" "${args[@]}"
		[ "$status" -eq 1 ] || fail "accepted ${args[*]}"
		assert_contains "$output" "$want"
		[ ! -e "$T/dpkg/halvod" ]
		[ ! -e "$ETC_DIR/halvod.env" ]
	done
}
