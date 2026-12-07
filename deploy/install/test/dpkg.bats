#!/usr/bin/env bats
# Both installers stop before their first apt-get when an earlier dpkg run
# was interrupted, and wait for (instead of misreporting) a dpkg lock held
# by another package manager (TASK-0251).

load helpers

PANEL=https://panel.example.com
TOKEN=hnt_0123456789abcdefghijklmnop

setup() {
	require_container
	setup_root
	make_key
	mkdir -p "$T/var/lib/dpkg/updates"
	: >"$T/var/lib/dpkg/lock"
	: >"$T/var/lib/dpkg/lock-frontend"
	: >"$T/proc/locks"
}

# A valid dpkg journal entry, as dpkg writes it for a status change.
valid_entry() {
	printf 'Package: libc-bin\nStatus: install ok unpacked\nArchitecture: amd64\nVersion: 2.39-0ubuntu8\n\n' >"$T/var/lib/dpkg/updates/$1"
}

# A zero-filled entry, as found on a broken provider image.
zeroed_entry() {
	head -c 4096 /dev/zero >"$T/var/lib/dpkg/updates/$1"
}

# hold_lock FILE PID writes a /proc/locks line for FILE's inode.
hold_lock() {
	printf '1: POSIX  ADVISORY  WRITE %s 08:01:%s 0 EOF\n' "$2" "$(stat -c %i "$T/var/lib/dpkg/$1")" >>"$T/proc/locks"
}

# assert_nothing_changed: no apt-get ran, no file was written outside the log.
assert_nothing_changed() {
	run grep -E '^(apt-get|systemctl|runuser|curl|halvo|halvod) ' "$STUBLOG"
	[ "$status" -eq 1 ] || fail "ran: $output"
	[ -z "$(ls -A "$T/dpkg")" ] || fail "installed: $(ls "$T/dpkg")"
	[ -z "$(ls -A "$T/var/tmp")" ] || fail "work dir left: $(ls "$T/var/tmp")"
	[ -z "$(ls -A "$T/etc/apt/sources.list.d")" ] || fail "apt source added"
	[ ! -e "$T/etc/halvo" ] || fail "/etc/halvo created"
	[ ! -e "$T/var/lib/halvo" ] || fail "/var/lib/halvo created"
	[ ! -e "$T/var/lib/halvod" ] || fail "/var/lib/halvod created"
}

@test "a clean dpkg state passes in both installers" {
	local s
	for s in install.sh node.sh; do
		load_script "$s"
		run check_dpkg_state
		[ "$status" -eq 0 ] || fail "$s empty updates/: $output"
		[ -z "$output" ] || fail "$s printed: $output"
		# dpkg's own temporary file is no journal entry (apt ignores it too).
		: >"$T/var/lib/dpkg/updates/tmp.i"
		run check_dpkg_state
		[ "$status" -eq 0 ] || fail "$s tmp.i: $output"
		rm "$T/var/lib/dpkg/updates/tmp.i"
		rmdir "$T/var/lib/dpkg/updates"
		run check_dpkg_state
		[ "$status" -eq 0 ] || fail "$s no updates/: $output"
		mkdir "$T/var/lib/dpkg/updates"
	done
}

@test "a pending journal entry stops both installers with dpkg_interrupted and the fix" {
	local s
	valid_entry 0001
	valid_entry 0002
	for s in install.sh node.sh; do
		load_script "$s"
		run check_dpkg_state
		[ "$status" -eq 1 ] || fail "$s: $output"
		assert_contains "$output" "Error: an earlier dpkg run was interrupted (dpkg_interrupted)"
		assert_contains "$output" "$T/var/lib/dpkg/updates/ holds 2 unfinished journal file(s) (0001 ... 0002)"
		assert_contains "$output" "nothing was changed. Fix: run 'sudo dpkg --configure -a', then this script again."
		# The image hint is conditional: no file here is zero-filled.
		assert_contains "$output" "If that fails with \"parsing file"
		refute_contains "$output" "of these files contain only zero bytes"
	done
}

@test "a zero-filled journal entry names the broken provider image" {
	local s
	valid_entry 0090
	zeroed_entry 0091
	zeroed_entry 0132
	for s in install.sh node.sh; do
		load_script "$s"
		run check_dpkg_state
		[ "$status" -eq 1 ] || fail "$s: $output"
		assert_contains "$output" "(dpkg_interrupted)"
		assert_contains "$output" "3 unfinished journal file(s) (0090 ... 0132)"
		assert_contains "$output" "sudo dpkg --configure -a"
		assert_contains "$output" "2 of these files contain only zero bytes: the server image is broken"
		assert_contains "$output" "parsing file $T/var/lib/dpkg/updates/0091"
		assert_contains "$output" "reinstall the server from a different image or ask the hosting provider"
	done
}

@test "the panel installer installs nothing when dpkg was interrupted" {
	make_release 1.2.3
	load_script install.sh
	valid_entry 0001
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "(dpkg_interrupted)"
	assert_nothing_changed
	zeroed_entry 0002
	: >"$STUBLOG"
	run_main
	[ "$status" -eq 1 ]
	assert_contains "$output" "the server image is broken"
	assert_nothing_changed
}

@test "the node installer installs nothing when dpkg was interrupted" {
	make_release 1.2.3
	load_script node.sh
	valid_entry 0001
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "(dpkg_interrupted)"
	assert_nothing_changed
	zeroed_entry 0002
	: >"$STUBLOG"
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 1 ]
	assert_contains "$output" "the server image is broken"
	assert_nothing_changed
}

@test "a held dpkg lock is waited for, not reported as an interrupted dpkg" {
	local s
	# A running apt (unattended-upgrades) has a journal entry in flight;
	# "sleep" lets it finish: the lock is released and the journal folded in.
	write_stub sleep <<'STUB'
: >"$T/proc/locks"
rm -f "$T/var/lib/dpkg/updates"/[0-9]*
STUB
	for s in install.sh node.sh; do
		load_script "$s"
		valid_entry 0007
		hold_lock lock-frontend 4242
		run check_dpkg_state
		[ "$status" -eq 0 ] || fail "$s: $output"
		assert_contains "$output" "Another package manager (pid 4242, e.g. unattended-upgrades) is running; waiting up to 10 minutes"
		refute_contains "$output" dpkg_interrupted
	done
}

@test "a dpkg lock that stays held stops with dpkg_locked, not dpkg_interrupted" {
	local s n
	for s in install.sh node.sh; do
		load_script "$s"
		: >"$T/proc/locks"
		: >"$STUBLOG"
		valid_entry 0007
		# A blocked waiter on the frontend lock does not hold it.
		printf '1: -> POSIX  ADVISORY  WRITE 99 08:01:%s 0 EOF\n' "$(stat -c %i "$T/var/lib/dpkg/lock-frontend")" >>"$T/proc/locks"
		hold_lock lock 4343
		DPKG_LOCK_WAIT_SECONDS=60 run check_dpkg_state
		[ "$status" -eq 1 ] || fail "$s: $output"
		assert_contains "$output" "another package manager (pid 4343) still holds the dpkg lock after 1 minutes (dpkg_locked)"
		assert_contains "$output" "nothing was changed"
		refute_contains "$output" dpkg_interrupted
		# The wait is bounded: 60 s in 5 s steps.
		n=$(grep -c '^sleep 5$' "$STUBLOG")
		[ "$n" -eq 12 ] || fail "$s slept $n times"
	done
}

@test "a lock on an unrelated file is not a dpkg lock" {
	load_script install.sh
	: >"$T/other"
	printf '1: POSIX  ADVISORY  WRITE 77 08:01:%s 0 EOF\n' "$(stat -c %i "$T/other")" >"$T/proc/locks"
	run check_dpkg_state
	[ "$status" -eq 0 ] || fail "$output"
	[ -z "$output" ] || fail "$output"
}

@test "every apt-get of both installers waits for the dpkg lock" {
	local s n m
	for s in install.sh node.sh; do
		# Calls, not messages or comments that name apt-get.
		n=$(grep -E '(^|[^-])apt-get (update|install)' "$INSTALL_DIR/$s" | grep -cvE '^[[:space:]]*#|"apt-get')
		m=$(grep -A1 -E '(^|[^-])apt-get (update|install)' "$INSTALL_DIR/$s" | grep -c 'DPkg::Lock::Timeout="\$DPKG_LOCK_WAIT_SECONDS"')
		[ "$n" -eq 2 ] && [ "$m" -eq 2 ] || fail "$s: $n apt-get calls, $m with a lock timeout"
	done
}

@test "the dpkg check runs before the work directory and the first apt-get" {
	local s
	for s in install.sh node.sh; do
		run bash -c "sed -n '/^main() {/,/^}/p' \"\$1\" | grep -nE '^\s*(check_dpkg_state|make_work_dir|timed_step base-tools)'" _ "$INSTALL_DIR/$s"
		[ "${lines[0]##*:}" = $'\tcheck_dpkg_state' ] || fail "$s: $output"
	done
}
