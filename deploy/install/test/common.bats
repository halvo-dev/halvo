#!/usr/bin/env bats
# Static rules of the shipped scripts (SPEC-0012 D7, D31; S-12; TASK-0117
# AC 2, negative case 1).

load helpers

SCRIPTS=(install/install.sh install/node.sh compose/init.sh compose/postgres-init.sh)

common_block() {
	sed -n '/^# ---- common begin/,/^# ---- common end/p' "$INSTALL_DIR/$1"
}

@test "phase timing preserves failures and does not print command arguments" {
	local s
	for s in install.sh node.sh; do
		run bash -c 'source <(sed "\$d" "$1"); timed_step package false sensitive-argument || exit $?' _ "$INSTALL_DIR/$s"
		[ "$status" -eq 1 ] || fail "$s: $output"
		refute_contains "$output" sensitive-argument
	done
}

# AC: SPEC-0012 AC-07
@test "main \"\$@\" is the last line of every script (a truncated download does nothing)" {
	local s
	for s in "${SCRIPTS[@]}"; do
		[ "$(tail -n 1 "$REPO_ROOT/deploy/$s")" = 'main "$@"' ] || fail "$s"
		# Nothing but definitions before it: no top-level command runs.
		run bash -c 'source <(sed "\$d" "$1") && echo sourced' _ "$REPO_ROOT/deploy/$s"
		[ "$status" -eq 0 ] || fail "$s: $output"
		[ "$output" = sourced ] || fail "$s printed: $output"
	done
}

# AC: SPEC-0012 AC-07
@test "install.sh and node.sh share one byte-identical common block" {
	[ -n "$(common_block install.sh)" ]
	[ "$(common_block install.sh)" = "$(common_block node.sh)" ]
}

# AC: SPEC-0012 AC-07
@test "no eval, no sourced input, no OpenPGP tooling, no Halvo APT repository" {
	local s
	for s in "${SCRIPTS[@]}"; do
		run grep -nE '(^|[^a-z_])eval([^a-z_]|$)' "$REPO_ROOT/deploy/$s"
		[ "$status" -eq 1 ] || fail "$s: $output"
		run grep -nE '^[[:space:]]*(source|\.)[[:space:]]+[^<]' "$REPO_ROOT/deploy/$s"
		[ "$status" -eq 1 ] || fail "$s: $output"
	done
	# The same rule as tools/release check (D31, D46(1)) over the whole tree
	# (the tool names are assembled so this file passes it too).
	run grep -rniE "(^|[^a-z0-9_.-])(g""pg2?|g""pgv|apt-k""ey|apt-ftp""archive|repr""epro|dpkg-scan""packages|dpkg-s""ig|debs""ign)([^a-z0-9_.-]|\$)|InRel""ease|Release\\.g""pg" "$INSTALL_DIR"
	[ "$status" -eq 1 ] || fail "$output"
	run grep -nE 'deb .*halvo|URIs: .*halvo' "$INSTALL_DIR/install.sh" "$INSTALL_DIR/node.sh"
	[ "$status" -eq 1 ] || fail "$output"
}

# AC: SPEC-0012 AC-07
@test "user values reach programs only as --flag=value or after --" {
	# Every halvod call with a user value uses the = form.
	run grep -nE '"\$HALVOD_BIN" [a-z-]+ .*--(panel|token-file) "' "$INSTALL_DIR/node.sh"
	[ "$status" -eq 1 ] || fail "$output"
	grep -q -- '--panel="$OPT_PANEL" --token-file="$WORK/token"' "$INSTALL_DIR/node.sh"
	# curl gets every URL through --url (continuation lines joined).
	run awk '/\\$/ { line = line $0; next } { line = line $0; if (line ~ /(^|[ \t(])curl -/ && line !~ /^[ \t]*#/ && line !~ /</ && line !~ /--url "/) print FILENAME ": " line; line = "" }' \
		"$INSTALL_DIR/install.sh" "$INSTALL_DIR/node.sh"
	[ -z "$output" ] || fail "$output"
}

# AC: SPEC-0012 AC-07
# Task: TASK-0334 AC-02
@test "the release key lists hold exactly the production keys of keys.go (D4)" {
	local want go s
	# Slot 1 is Jonas's first production key (key ID FA2FB7405E648E08); slot
	# 2 is empty. The reviewed commit that changes a slot updates this line.
	want='HALVO_RELEASE_KEYS=("RWQIjmReQLcv+gPVH4b95fePHaZfUPZPcgv7u5q04vXu7uTVfC/cOE39")'
	go=$(grep -oE 'mustParsePublicKey\("[A-Za-z0-9+/=]+"\)' "$REPO_ROOT/internal/shared/release/keys.go" |
		sed -E 's/^mustParsePublicKey\(("[^"]+")\)$/\1/' | paste -sd ' ' -)
	[ "HALVO_RELEASE_KEYS=($go)" = "$want" ] || fail "keys.go slots: $go"
	for s in install.sh node.sh; do
		[ "$(grep -c '^HALVO_RELEASE_KEYS=' "$INSTALL_DIR/$s")" -eq 1 ] || fail "$s: not exactly one key list"
		grep -qxF "$want" "$INSTALL_DIR/$s" || fail "$s: $(grep '^HALVO_RELEASE_KEYS=' "$INSTALL_DIR/$s")"
	done
}

# AC: SPEC-0012 AC-07
@test "the pinned repository keys are the expected ones" {
	# Fingerprints checked with gnupg when the keys were pinned; the bytes
	# must not change unnoticed.
	local pgdg docker
	pgdg=$(sed -n "/^pgdg_key() {/,/^}/p" "$INSTALL_DIR/install.sh" | sed '1,2d;$d' | sed '$d' | sha256sum | cut -d' ' -f1)
	docker=$(sed -n "/^docker_key() {/,/^}/p" "$INSTALL_DIR/node.sh" | sed '1,2d;$d' | sed '$d' | sha256sum | cut -d' ' -f1)
	[ "$pgdg" = 0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76 ] || fail "pgdg $pgdg"
	[ "$docker" = 1500c1f56fa9e26b9b8f42452a553675796ade0807cdce11975eb98170b3a570 ] || fail "docker $docker"
}
