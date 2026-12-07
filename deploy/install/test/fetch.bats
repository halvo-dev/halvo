#!/usr/bin/env bats
# fetch enforces the size cap while the body streams (TASK-0337 AC-03):
# curl before 8.4 ignores --max-filesize without a Content-Length, so the
# body goes through head -c MAX+1 and anything larger is refused. The curl
# stub ignores --max-filesize, like such a curl.

load helpers

setup() {
	require_container
	setup_root
	make_key
}

# use SCRIPT loads install.sh or node.sh with a work directory and log.
use() {
	load_script "$1"
	WORK="$BATS_TEST_TMPDIR/work"
	mkdir -p "$WORK"
	LOG_FILE="$T/var/log/install.log"
	: >"$LOG_FILE"
}

# capped_fetch is fetch with a 1 MiB file size limit, so a broken cap fails
# the test instead of filling the disk.
capped_fetch() {
	(
		ulimit -f 1024
		fetch "$@"
	)
}

# Task: TASK-0337 AC-03
@test "fetch stops an endless body without Content-Length at the cap (install.sh, node.sh)" {
	local script
	for script in install.sh node.sh; do
		use "$script"
		export CURL_ENDLESS=/endless
		run capped_fetch "$RELEASE_BASE/endless" "$WORK/out" 4096
		unset CURL_ENDLESS
		[ "$status" -ne 0 ] || fail "$script: accepted an endless body"
		[ "$(file_size "$WORK/out")" -le 4097 ] || fail "$script: wrote $(file_size "$WORK/out") bytes"
		grep -q "endless is larger than 4096 bytes" "$LOG_FILE" || fail "$script: $(cat "$LOG_FILE")"
	done
}

# Task: TASK-0337 AC-03
@test "fetch accepts exactly MAX bytes and refuses MAX+1 (install.sh, node.sh)" {
	local script
	head -c 1000 /dev/urandom >"$T/release/blob"
	for script in install.sh node.sh; do
		use "$script"
		fetch "$RELEASE_BASE/blob" "$WORK/blob" 1000 || fail "$script: refused exactly MAX bytes"
		cmp "$T/release/blob" "$WORK/blob"
		run fetch "$RELEASE_BASE/blob" "$WORK/blob" 999
		[ "$status" -ne 0 ] || fail "$script: accepted MAX+1 bytes"
		[ "$(file_size "$WORK/blob")" -eq 1000 ]
		grep -q "blob is larger than 999 bytes" "$LOG_FILE"
	done
}

# Task: TASK-0337 AC-03
@test "fetch takes the redirect target from the last line of curl's messages and logs the rest" {
	load_script install.sh
	WORK="$BATS_TEST_TMPDIR/work"
	mkdir -p "$WORK"
	LOG_FILE="$T/var/log/install.log"
	: >"$LOG_FILE"
	export RELEASE_ASSET_BASES="https://objects.githubusercontent.com"
	printf 'payload\n' >"$T/release/x.json"
	mkdir -p "$T/redirect/${RELEASE_BASE#https://}"
	printf 'https://objects.githubusercontent.com/x.json' >"$T/redirect/${RELEASE_BASE#https://}/x.json"
	CURL_WARN="transient problem, retrying" fetch "$RELEASE_BASE/x.json" "$WORK/x.json" 100 || fail "$(cat "$LOG_FILE")"
	[ "$(cat "$WORK/x.json")" = payload ]
	grep -q '^https://objects.githubusercontent.com/x.json$' "$T/curl-urls.log"
	grep -q '^Warning: transient problem, retrying$' "$LOG_FILE"
}

# Task: TASK-0337 AC-03
@test "a failing download logs curl's message and fails" {
	load_script node.sh
	WORK="$BATS_TEST_TMPDIR/work"
	mkdir -p "$WORK"
	LOG_FILE="$T/var/log/install.log"
	: >"$LOG_FILE"
	run fetch "$RELEASE_BASE/missing.json" "$WORK/missing.json" 100
	[ "$status" -ne 0 ]
	grep -q "fetch: $RELEASE_BASE/missing.json" "$LOG_FILE"
}
